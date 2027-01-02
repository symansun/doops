package server

import (
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type agentObservationRow struct {
	agentserver.AgentResourceObservation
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
	resource      agentserver.TargetManifestResource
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

func mergeAgentResources(cluster string, declared []declaredAgentResource, observed []agentObservationRow, threshold int) []agentserver.TargetManifestResource {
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
	out := make([]agentserver.TargetManifestResource, 0, len(declared)+len(observed))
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
		r := agentserver.TargetManifestResource{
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

func boundTargetManifest(m *agentserver.TargetManifest) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data)+160 <= agentserver.TargetManifestMaxBytes {
		return nil
	}
	seen := make(map[string]int)
	m.Truncated = true
	m.Resources = slices.DeleteFunc(m.Resources, func(r agentserver.TargetManifestResource) bool { seen[r.Kind]++; return seen[r.Kind] > 50 })
	data, err = json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data)+160 > agentserver.TargetManifestMaxBytes {
		for i := range m.Resources {
			m.Resources[i].Attributes = nil
		}
		data, err = json.Marshal(m)
		if err != nil {
			return err
		}
		if len(data)+160 > agentserver.TargetManifestMaxBytes {
			return errors.New("manifest_metadata_too_large")
		}
	}
	return nil
}

func safeManifestAttrValue(v string) bool {
	return v != "" && len(v) <= 253 && agentserver.ValidManifestDisplayName(v) && !agentserver.CredentialScalarContainsInlineMaterial(v)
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
