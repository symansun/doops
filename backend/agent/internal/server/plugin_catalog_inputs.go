package server

// Generic, declarative catalog-input resolver registry for Skill-First L2+
// plugins (PLUGIN_ARCHITECTURE_SPEC.md / CAPABILITY_PLUGIN_INTEGRATION_SPEC.md).
//
// Core catalog_inputs expose the 4 built-in Core asset catalogs
// (website_urls, website_domains, database_refs, image_refs).
// Any plugin (installed or builtin) can ALSO declare its own domain-specific
// asset collections via `catalog_schemas[]` in plugin.yaml, stored in
// inventory_resource_catalog under kind="plugin:<slug>:<key>" and automatically
// injected into `DOOPS_PLUGIN_*` env vars — with zero hardcoded domain logic
// in DoOps Core.

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"time"
)

const maxPluginCatalogJSONBytes = 16 * 1024

type catalogInputSpec struct {
	Key           string
	EnvVar        string
	JSONEnvVar    string
	EvidenceKey   string
	MaxItems      int
	SourceKind    string
	Extract       func(details map[string]string) (string, bool)
	ExtractRow    func(details map[string]string) (map[string]string, bool)
	CustomResolve func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string
}

var catalogInputRegistry = map[string]catalogInputSpec{
	"website_urls": {
		Key:         "website_urls",
		EnvVar:      "DOOPS_INSPECT_URLS",
		EvidenceKey: "inspect_urls_count",
		MaxItems:    0, // 0 = 全部：巡检不得因输入条数上限漏掉已登记端点
		SourceKind:  "website",
		Extract:     extractCatalogWebsiteURL,
	},
	"website_domains": {
		Key:         "website_domains",
		EnvVar:      "DOOPS_INSPECT_DOMAINS",
		EvidenceKey: "inspect_domains_count",
		MaxItems:    24,
		SourceKind:  "website",
		Extract:     extractCatalogWebsiteDomain,
	},
	"database_refs": {
		Key:         "database_refs",
		EnvVar:      "DOOPS_CATALOG_DATABASES",
		EvidenceKey: "catalog_databases_count",
		MaxItems:    16,
		SourceKind:  "database",
		Extract:     extractCatalogDatabaseRef,
	},
	"image_refs": {
		Key:         "image_refs",
		EnvVar:      "DOOPS_CATALOG_IMAGES",
		EvidenceKey: "catalog_images_count",
		MaxItems:    16,
		SourceKind:  "image",
		Extract:     extractCatalogImageRef,
	},
	"image_registry_sources": {
		Key:         "image_registry_sources",
		EnvVar:      "DOOPS_IMAGE_REGISTRY_SOURCES",
		EvidenceKey: "catalog_image_registries_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			out := map[string]string{
				"DOOPS_IMAGE_SCAN_BUDGET_SECONDS": "42",
			}
			if h != nil && h.monitorStore != nil {
				for k, v := range h.monitorStore.ResolveImageDiscoveryEnvForTarget(ctx, cluster, instance) {
					out[k] = v
				}
			}
			return out
		},
	},
	"target_audit_sessions": {
		Key:         "target_audit_sessions",
		EnvVar:      "DOOPS_CATALOG_TARGET_AUDIT_SESSIONS",
		EvidenceKey: "catalog_audit_sessions_count",
		CustomResolve: func(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
			return resolveTargetAuditSessionsEnv(ctx, h, cluster, instance)
		},
	},
}

func resolveTargetAuditSessionsEnv(ctx context.Context, h *GatewayHub, cluster, instance string) map[string]string {
	out := map[string]string{
		"DOOPS_CATALOG_TARGET_AUDIT_SESSIONS": "[]",
	}
	if h == nil {
		return out
	}
	mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h))
	if !ok {
		return out
	}
	rows, err := queryMongoTargetAuditSessionsForTarget(ctx, mongoStore, cluster, instance, 24*time.Hour, 250)
	if err != nil || len(rows) == 0 {
		return out
	}
	if encoded := marshalCappedPluginCatalogJSON(rows, maxPluginCatalogJSONBytes); encoded != "" {
		out["DOOPS_CATALOG_TARGET_AUDIT_SESSIONS"] = encoded
	}
	return out
}

func isAllowedCatalogInput(key string) bool {
	_, ok := catalogInputRegistry[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

func allowedCatalogInputKeys() []string {
	keys := make([]string, 0, len(catalogInputRegistry))
	for k := range catalogInputRegistry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func extractCatalogWebsiteURL(d map[string]string) (string, bool) {
	scheme := strings.TrimSpace(d["scheme"])
	domain := strings.TrimSpace(d["domain"])
	p := strings.TrimSpace(d["path"])
	if (scheme != "http" && scheme != "https") || !catalogHost(domain) || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "", false
	}
	if strings.ContainsAny(p, ", \t\r\n?#@\\") {
		return "", false
	}
	candidate := scheme + "://" + domain + p
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.User != nil || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	return candidate, true
}

func extractCatalogWebsiteDomain(d map[string]string) (string, bool) {
	domain := strings.ToLower(strings.TrimSpace(d["domain"]))
	if !catalogHost(domain) || strings.ContainsAny(domain, ", \t\r\n?#@\\/") {
		return "", false
	}
	return domain, true
}

func extractCatalogDatabaseRef(d map[string]string) (string, bool) {
	engine := strings.ToLower(strings.TrimSpace(d["engine"]))
	host := strings.ToLower(strings.TrimSpace(d["host"]))
	port := strings.TrimSpace(d["port"])
	dbName := strings.TrimSpace(d["database"])
	if (engine != "postgresql" && engine != "mysql" && engine != "mongodb") ||
		!catalogHost(host) || !catalogPort(port) || !assetLabel.MatchString(dbName) {
		return "", false
	}
	ref := engine + "://" + host + ":" + port + "/" + dbName
	if strings.ContainsAny(ref, ", \t\r\n?#@\\") {
		return "", false
	}
	return ref, true
}

func extractCatalogImageRef(d map[string]string) (string, bool) {
	registry := strings.ToLower(strings.TrimSpace(d["registry"]))
	repo := strings.TrimSpace(d["repository"])
	ver := strings.TrimSpace(d["version"])
	if registry == "" || !repoPart.MatchString(repo) || !imageVersion.MatchString(ver) {
		return "", false
	}
	sep := ":"
	if strings.HasPrefix(ver, "sha256:") {
		sep = "@"
	}
	ref := registry + "/" + repo + sep + ver
	if strings.ContainsAny(ref, ", \t\r\n?#\\") {
		return "", false
	}
	return ref, true
}

// declaredCatalogInputsForSkill returns the deduplicated list of Core catalog
// input keys declared by a platform-installed or builtin system Skill. Custom
// personal skills never qualify for automatic fleet Core catalog injection.
func declaredCatalogInputsForSkill(sk platformSkillRecord) []string {
	if sk.Scope != "system" {
		return nil
	}
	var requested []string
	if manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON); manifest != nil && len(manifest.Capabilities.CatalogInputs) > 0 {
		requested = manifest.Capabilities.CatalogInputs
	}
	if len(requested) == 0 {
		return nil
	}
	out := make([]string, 0, len(requested))
	seen := make(map[string]bool, len(requested))
	for _, key := range requested {
		k := strings.ToLower(strings.TrimSpace(key))
		if _, ok := catalogInputRegistry[k]; !ok || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func skillDeclaresCatalogInput(sk platformSkillRecord, targetKey string) bool {
	want := strings.ToLower(strings.TrimSpace(targetKey))
	if want == "" {
		return false
	}
	for _, k := range declaredCatalogInputsForSkill(sk) {
		if k == want {
			return true
		}
	}
	return false
}

// resolveCatalogInputsForTarget performs a single batched query across the
// target's catalog entries for all requested Core catalog keys.
func (h *GatewayHub) resolveCatalogInputsForTarget(
	ctx context.Context,
	cluster, instance string,
	inputKeys []string,
) (map[string]string, map[string]int) {
	if len(inputKeys) == 0 {
		return nil, nil
	}
	mergedEnv := make(map[string]string)
	specs := make([]catalogInputSpec, 0, len(inputKeys))
	kindSet := make(map[string]bool, len(inputKeys))
	kinds := make([]string, 0, len(inputKeys))
	for _, rawKey := range inputKeys {
		spec, ok := catalogInputRegistry[strings.ToLower(strings.TrimSpace(rawKey))]
		if !ok {
			continue
		}
		if spec.CustomResolve != nil {
			for k, v := range spec.CustomResolve(ctx, h, cluster, instance) {
				mergedEnv[k] = v
			}
		}
		if spec.SourceKind == "" {
			continue
		}
		specs = append(specs, spec)
		if !kindSet[spec.SourceKind] {
			kindSet[spec.SourceKind] = true
			kinds = append(kinds, spec.SourceKind)
		}
	}
	if len(specs) > 0 && len(kinds) > 0 && resolveResourceCatalogStore(h) != nil {
		env, counts := h.queryCatalogSpecsForTarget(ctx, cluster, instance, kinds, specs)
		for k, v := range env {
			mergedEnv[k] = v
		}
		if len(mergedEnv) == 0 {
			return nil, nil
		}
		return mergedEnv, counts
	}
	if len(mergedEnv) == 0 {
		return nil, nil
	}
	return mergedEnv, nil
}

func (h *GatewayHub) resolvePluginCatalogSchemaInputs(
	ctx context.Context,
	sk platformSkillRecord,
	target monitorTargetRef,
) (map[string]string, map[string]int) {
	if resolveResourceCatalogStore(h) == nil || sk.Scope != "system" {
		return nil, nil
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || len(manifest.CatalogSchemas) == 0 {
		return nil, nil
	}
	specs := make([]catalogInputSpec, 0, len(manifest.CatalogSchemas))
	kinds := make([]string, 0, len(manifest.CatalogSchemas))
	for _, sc := range manifest.CatalogSchemas {
		var primaryField SkillPluginCatalogField
		found := false
		for _, f := range sc.Fields {
			if f.Key == sc.PrimaryField {
				primaryField = f
				found = true
				break
			}
		}
		if !found {
			continue
		}
		kind := "plugin:" + sk.Slug + ":" + sc.Key
		maxItems := sc.MaxItems
		if maxItems <= 0 {
			maxItems = 24
		}
		pf := primaryField
		fields := append([]SkillPluginCatalogField(nil), sc.Fields...)
		kinds = append(kinds, kind)
		specs = append(specs, catalogInputSpec{
			Key:         sc.Key,
			EnvVar:      sc.EnvVar,
			JSONEnvVar:  sc.EnvVar + "_JSON",
			EvidenceKey: "plugin_catalog_" + sc.Key + "_count",
			MaxItems:    maxItems,
			SourceKind:  kind,
			Extract: func(d map[string]string) (string, bool) {
				v, exists := d[pf.Key]
				if !exists {
					return "", false
				}
				norm, ok := validatePluginCatalogFieldValue(pf, v)
				if !ok || strings.ContainsAny(norm, ", \t\r\n?#@\\") {
					return "", false
				}
				return norm, true
			},
			ExtractRow: func(d map[string]string) (map[string]string, bool) {
				row := make(map[string]string, len(fields))
				for _, f := range fields {
					v, exists := d[f.Key]
					if !exists {
						return nil, false
					}
					norm, ok := validatePluginCatalogFieldValue(f, v)
					if !ok {
						return nil, false
					}
					row[f.Key] = norm
				}
				return row, true
			},
		})
	}
	if len(specs) == 0 {
		return nil, nil
	}
	return h.queryCatalogSpecsForTarget(ctx, target.Cluster, target.Instance, kinds, specs)
}

func resolveBusinessWebsiteDetailsForTarget(ctx context.Context, h *GatewayHub, cluster, instance string) []map[string]string {
	if h == nil {
		return nil
	}
	if mongoStore, ok := asMongoGatewayStore(hubRuntimeStore(h)); ok {
		rows, err := queryMongoBusinessWebsiteDetailsForTarget(ctx, mongoStore, cluster, instance)
		if err == nil {
			return rows
		}
	}
	return nil
}

func (h *GatewayHub) queryCatalogSpecsForTarget(
	ctx context.Context,
	cluster, instance string,
	kinds []string,
	specs []catalogInputSpec,
) (map[string]string, map[string]int) {
	catalogKinds := make([]string, 0, len(kinds))
	wantsWebsites := false
	for _, k := range kinds {
		if k == "website" {
			wantsWebsites = true
			continue
		}
		catalogKinds = append(catalogKinds, k)
	}
	detailsByKind := make(map[string][]map[string]string, len(kinds))
	if len(catalogKinds) > 0 {
		if store := resolveResourceCatalogStore(h); store != nil {
			if res, err := store.QueryCatalogDetailsForTarget(ctx, cluster, instance, catalogKinds); err == nil {
				for k, v := range res {
					detailsByKind[k] = v
				}
			}
		}
	}
	if wantsWebsites {
		if siteRows := resolveBusinessWebsiteDetailsForTarget(ctx, h, cluster, instance); len(siteRows) > 0 {
			detailsByKind["website"] = siteRows
		}
	}
	if len(detailsByKind) == 0 {
		return nil, nil
	}

	env := make(map[string]string, len(specs))
	counts := make(map[string]int, len(specs))
	for _, spec := range specs {
		rowsForKind := detailsByKind[spec.SourceKind]
		if len(rowsForKind) == 0 {
			continue
		}
		type extractedEntry struct {
			key string
			row map[string]string
		}
		entries := make([]extractedEntry, 0, spec.MaxItems)
		seen := make(map[string]bool, spec.MaxItems)
		for _, d := range rowsForKind {
			val, ok := spec.Extract(d)
			if !ok || seen[val] {
				continue
			}
			var row map[string]string
			if spec.ExtractRow != nil {
				r, rowOK := spec.ExtractRow(d)
				if !rowOK {
					continue
				}
				row = r
			}
			seen[val] = true
			entries = append(entries, extractedEntry{key: val, row: row})
			if spec.MaxItems > 0 && len(entries) >= spec.MaxItems {
				break
			}
		}
		if len(entries) > 0 {
			sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
			vals := make([]string, len(entries))
			for i, e := range entries {
				vals[i] = e.key
			}
			env[spec.EnvVar] = strings.Join(vals, ",")
			counts[spec.EvidenceKey] = len(vals)
			if spec.JSONEnvVar != "" && spec.ExtractRow != nil {
				rows := make([]map[string]string, 0, len(entries))
				for _, e := range entries {
					if e.row != nil {
						rows = append(rows, e.row)
					}
				}
				if encoded := marshalCappedPluginCatalogJSON(rows, maxPluginCatalogJSONBytes); encoded != "" {
					env[spec.JSONEnvVar] = encoded
				}
			}
		}
	}
	if len(env) == 0 {
		return nil, nil
	}
	return env, counts
}

// resolveSkillCatalogInputs resolves both Core catalog_inputs and plugin-owned
// catalog_schemas for a Skill execution on a target. Zero per-skill slug switches.
func (h *GatewayHub) resolveSkillCatalogInputs(
	ctx context.Context,
	sk platformSkillRecord,
	target monitorTargetRef,
) (map[string]string, map[string]int) {
	mergedEnv := make(map[string]string)
	mergedCounts := make(map[string]int)

	if keys := declaredCatalogInputsForSkill(sk); len(keys) > 0 {
		env, counts := h.resolveCatalogInputsForTarget(ctx, target.Cluster, target.Instance, keys)
		for k, v := range env {
			mergedEnv[k] = v
		}
		for k, v := range counts {
			mergedCounts[k] = v
		}
	}
	if pEnv, pCounts := h.resolvePluginCatalogSchemaInputs(ctx, sk, target); len(pEnv) > 0 {
		for k, v := range pEnv {
			mergedEnv[k] = v
		}
		for k, v := range pCounts {
			mergedCounts[k] = v
		}
	}
	if len(mergedEnv) == 0 {
		return nil, nil
	}
	return mergedEnv, mergedCounts
}

// marshalCappedPluginCatalogJSON serializes validated non-secret catalog rows
// into a compact JSON array bounded by maxBytes so shell command lines stay
// well below ARG_MAX on both target Agents and remote SSH hosts.
func marshalCappedPluginCatalogJSON(rows []map[string]string, maxBytes int) string {
	if len(rows) == 0 || maxBytes <= 2 {
		return ""
	}
	if b, err := json.Marshal(rows); err == nil && len(b) <= maxBytes {
		return string(b)
	}
	lo, hi := 0, len(rows)
	var best string
	for lo < hi {
		mid := (lo + hi + 1) / 2
		b, err := json.Marshal(rows[:mid])
		if err == nil && len(b) <= maxBytes {
			best = string(b)
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return best
}
