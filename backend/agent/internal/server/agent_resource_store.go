package server

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type agentObservationRow struct {
	agentResourceObservation
	seen   string
	misses int
}

func stringAttributes(values map[string]string) map[string]any {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

type declaredAgentResource struct {
	resource      targetManifestResource
	key, identity string
}

func observedManifestRef(kind, key, cluster string) string {
	if kind == "namespace" {
		return kind + "/" + cluster + "/" + key
	}
	return kind + "/" + key
}

func observationMissThreshold() (int, error) {
	value, ok := os.LookupEnv("DOOPS_AGENT_RESOURCE_MISS_THRESHOLD")
	if !ok {
		return 3, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 10000 {
		return 0, errors.New("invalid DOOPS_AGENT_RESOURCE_MISS_THRESHOLD")
	}
	return n, nil
}

// The first heartbeat on a replacement connection may still be pending.
// Keep its last known projection stable; freshness and ACK are per connection.

// Reserve the largest revision, digest and timestamp when calculating the transfer budget.

const agentObservationUpsertBatchSize = 150

func mergeAgentResources(cluster string, declared []declaredAgentResource, observed []agentObservationRow, threshold int) []targetManifestResource {
	byKey := make(map[string]agentObservationRow, len(observed))
	type identityEvidence struct {
		row  agentObservationRow
		live int
	}
	byIdentity := map[string]identityEvidence{}
	for _, o := range observed {
		byKey[o.Kind+"/"+o.Key] = o
		if o.Identity == "" || (o.Kind != "site" && o.Kind != "database") {
			continue
		}
		id := o.Kind + "/" + o.Identity
		e, exists := byIdentity[id]
		if !exists || o.misses < e.row.misses || o.misses == e.row.misses && o.seen > e.row.seen {
			e.row = o
		}
		if o.misses == 0 {
			e.live++
		}
		byIdentity[id] = e
	}
	registrations := map[string]int{}
	for _, d := range declared {
		if d.identity != "" {
			registrations[d.resource.Kind+"/"+d.identity]++
		}
	}
	used := map[string]bool{}
	out := make([]targetManifestResource, 0, len(declared)+len(observed))
	clusterVerified := false
	for _, d := range declared {
		r := d.resource
		r.Source = []string{"declared"}
		if r.State == "conflict" { // Several credentials share this target-local name.
			out = append(out, r)
			continue
		}
		r.State = "unverified"
		o, ok := byKey[r.Kind+"/"+d.key]
		ok = ok && d.key != "" && (r.Kind == "machine" || r.Kind == "cluster" || r.Kind == "namespace")
		if r.Kind == "site" || r.Kind == "database" {
			id := r.Kind + "/" + d.identity
			evidence, found := byIdentity[id]
			// A renamed discovery key may leave a missing row for the same endpoint.
			// Ambiguous live observations or catalog routes cannot identify one registration.
			ok = found && evidence.live <= 1 && registrations[id] == 1
			o = evidence.row
		}
		if ok && d.identity != "" {
			used[o.Kind+"/"+o.Key] = true
			r.Source = append(r.Source, "observed")
			r.ObservedAt, r.Count = o.seen, o.Count
			if len(o.Attributes) > 0 {
				merged := make(map[string]any, len(r.Attributes)+len(o.Attributes))
				for k, v := range r.Attributes {
					merged[k] = v
				}
				for k, v := range o.Attributes {
					merged[k] = v
				}
				r.Attributes = merged
			}
			r.Availability, r.AvailabilityReason = o.Availability, o.AvailabilityReason
			switch {
			case o.misses >= threshold:
				r.State, r.Reason = "lost", "连续完整观测中缺少该资源"
			case o.Identity == "":
				r.Reason = "观测缺少核验身份"
			case o.Identity != d.identity:
				r.State, r.Reason = "conflict", "现场身份与登记身份不一致"
			default:
				r.State = "verified"
				if r.Kind == "site" {
					r.Reason = "DoWeb 域名已匹配，协议和路径需单独核验"
				}
			}
			if r.Kind == "cluster" && d.key == "current" && r.State == "verified" && o.misses == 0 {
				clusterVerified = true
			}
		}
		out = append(out, r)
	}
	for _, o := range observed {
		if used[o.Kind+"/"+o.Key] || o.misses > 0 {
			continue
		}
		r := targetManifestResource{
			Ref:                observedManifestRef(o.Kind, o.Key, cluster),
			Kind:               o.Kind,
			Name:               o.Name,
			State:              "discovered",
			Source:             []string{"observed"},
			ObservedAt:         o.seen,
			Availability:       o.Availability,
			AvailabilityReason: o.AvailabilityReason,
			Count:              o.Count,
			Attributes:         o.Attributes,
		}
		r.CanRegister = o.Identity != "" && (o.Kind == "cluster" || o.Kind == "namespace" && clusterVerified)
		switch o.Kind {
		case "site":
			r.Ref = "site/observed/" + o.Key
			r.Reason = manualCatalogRegistration(r.Kind)
		case "database":
			r.Ref = "database/observed/" + o.Key
			if strings.Contains(o.Key, "/") {
				r.Ref = "database/endpoint/" + strings.ReplaceAll(o.Key, "/", ":")
			}
			r.Reason = manualCatalogRegistration(r.Kind)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

func boundTargetManifest(m *targetManifest) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data)+160 <= targetManifestMaxBytes {
		return nil
	}
	seen := make(map[string]int)
	m.Truncated = true
	m.Resources = slices.DeleteFunc(m.Resources, func(r targetManifestResource) bool { seen[r.Kind]++; return seen[r.Kind] > 50 })
	data, err = json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data)+160 > targetManifestMaxBytes {
		for i := range m.Resources {
			m.Resources[i].Attributes = nil
		}
		data, err = json.Marshal(m)
		if err != nil {
			return err
		}
		if len(data)+160 > targetManifestMaxBytes {
			return errors.New("manifest_metadata_too_large")
		}
	}
	return nil
}

// agentResourceAppliedPredicate is the WHERE clause of saveAgentResourceApplied.
// The UPDATE and its existence re-check share it verbatim so the two statements
// can never disagree about which rows count as an online, in-sync agent.
const agentResourceAppliedPredicate = `cluster=? AND instance=? AND manifest_revision=? AND EXISTS(SELECT 1 FROM agent_status a WHERE a.cluster=agent_resource_state.cluster AND a.instance=agent_resource_state.instance AND a.status='online' AND a.generation=? AND a.connected_at=?)`

// saveAgentResourceApplied records the manifest revision the agent confirmed.
//
// MySQL counts changed rows, not matched rows, for UPDATE: a heartbeat that
// already wrote the same applied_revision matches the row but changes nothing,
// so affected == 0 must not be read as "agent disconnected" (INT-61, which
// agent_resource_sync.go:72 then swallowed). A zero count is re-checked with an
// existence SELECT under the identical predicate in the same transaction; only a
// row that is really gone, offline, or on another generation/connection returns
// errResourceSyncDisconnected.

// declaredAgentResourcesSQL returns the statement declaredAgentResources runs.
// The seven unions repeat the target pair once per placeholder, in text order,
// so MySQL binds the same values SQLite used to bind by index; the INT-19 test
// executes this exact text against a real MySQL server.
func declaredAgentResourcesSQL() string {
	const (
		useColumn     = "use"
		keyColumn     = "key"
		database      = "json_array(json_extract(c.details,'$.engine'),json_extract(c.details,'$.host'),json_extract(c.details,'$.port'),json_extract(c.details,'$.database'))"
		grantUse      = "json_extract(g.scope_json,'$.use')"
		grantCluster  = "json_extract(g.scope_json,'$.cluster')"
		grantInstance = "json_extract(g.scope_json,'$.instance')"
	)
	return `SELECT kind,id,name,` + keyColumn + `,identity,credential_type,` + useColumn + ` FROM (
		SELECT 'machine' AS kind, m.asset_id AS id, m.name AS name, CASE WHEN b.host_sha256 IS NULL THEN '' ELSE 'host' END AS ` + keyColumn + `,
		 COALESCE(b.host_sha256,'') AS identity, '' AS credential_type, '' AS ` + useColumn + ` FROM inventory_machines m
		 LEFT JOIN machine_diagnostic_bindings b ON b.asset_id=m.asset_id AND b.cluster=m.cluster AND b.instance=m.instance AND b.cluster=? AND b.instance=?
		 WHERE (m.cluster=? AND m.instance=?) OR EXISTS (SELECT 1 FROM inventory_agent_assets a WHERE a.kind='machine' AND a.asset_id=m.asset_id AND a.cluster=? AND a.instance=?)
		UNION ALL SELECT 'cluster', c.asset_id, c.name, 'current', c.kube_system_uid, '', '' FROM cluster_inventory_sources c WHERE c.cluster=? AND c.instance=?
		UNION ALL SELECT 'cluster', a.asset_id, MIN(c.name), '', '', '', '' FROM inventory_agent_assets a JOIN cluster_inventory_sources c ON c.asset_id=a.asset_id
		 WHERE a.kind='cluster' AND a.cluster=? AND a.instance=? AND NOT EXISTS (SELECT 1 FROM cluster_inventory_sources n WHERE n.cluster=a.cluster AND n.instance=a.instance AND n.asset_id=a.asset_id) GROUP BY a.asset_id
		UNION ALL SELECT 'system', b.asset_id, b.name, '', '', '', '' FROM inventory_business_systems b WHERE
		 EXISTS (SELECT 1 FROM inventory_business_deployments d WHERE d.asset_id=b.asset_id AND d.cluster=? AND d.instance=?) OR
		 EXISTS (SELECT 1 FROM inventory_agent_assets a WHERE a.kind='system' AND a.asset_id=b.asset_id AND a.cluster=? AND a.instance=?)
		UNION ALL SELECT 'namespace', n.name, n.name, n.name, n.uid, '', '' FROM cluster_inventory_namespaces n WHERE n.cluster=? AND n.instance=?
		UNION ALL SELECT c.kind, c.id, c.name, '',
		 CASE c.kind WHEN 'database' THEN ` + database + ` ELSE '' END, '', ''
		 FROM inventory_resource_catalog c WHERE c.cluster=? AND c.instance=? AND c.kind IN ('database','image','repository')
		UNION ALL SELECT 'credential', c.name, c.name, c.id, '', c.type, ` + grantUse + ` FROM credentials c JOIN credential_grants g ON g.credential_id=c.id
		 WHERE c.state='active' AND g.state='active' AND ` + grantCluster + `=? AND ` + grantInstance + `=?
	) AS declared ORDER BY 1,2,4,7`
}

func safeManifestAttrValue(v string) bool {
	return v != "" && len(v) <= 253 && validManifestDisplayName(v) && !credentialScalarContainsInlineMaterial(v)
}

func sensitivePluginAttrKey(key string) bool {
	lower := strings.ToLower(key)
	for _, frag := range []string{"secret", "token", "password", "passwd", "apikey", "api_key", "cookie", "auth", "private"} {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

// enrichDeclaredResourceAttributes attaches strictly whitelisted non-secret
// operational metadata to declared manifest entries so the Agent and AI
// assistant can resolve asset coordinates from target.json without exposing
// secrets, raw credential IDs, arbitrary details keys, or database hosts.

// 1. Catalog entries (database/image/repository + plugin:<slug>:<key>).

// Deliberately omit host/port and unknown keys to keep RES-01 privacy boundaries intact.

// 2. Machine addresses for machines declared on this target.

// 3. Business system owners and per-target deployment summaries.

// 4. Non-secret credential descriptions (remarks) for credentials declared on this target.
