package server

import (
	"context"

	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"

	"strconv"
	"strings"
	"unicode"
)

type catalogRow struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Cluster     string `json:"cluster"`
	Instance    string `json:"instance"`
	// Details keeps the original stable catalog fields for existing clients.
	Details map[string]string `json:"details"`
	// Attributes carries arbitrary JSON-compatible asset fields. It is returned
	// separately so callers can render fields they do not know in advance.
	Attributes map[string]any `json:"attributes,omitempty"`
	Revision   int64          `json:"revision"`
	// Computed read-only credential status metadata (never persisted, never secret).
	CredentialStatus string `json:"credential_status,omitempty"`
	CredentialName   string `json:"credential_name,omitempty"`
}

type catalogStoredValues struct {
	Details    map[string]string `json:"details,omitempty"`
	Attributes map[string]any    `json:"attributes,omitempty"`
}

var catalogAttributeKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,63}$`)
var catalogProbePath = regexp.MustCompile(`^/[A-Za-z0-9._~/@-]{0,160}$`)

const (
	catalogMaxAttributeDepth           = 4
	catalogMaxAttributeEntries         = 128
	catalogMaxAttributeStringBytes     = 253
	catalogMaxVulnerabilityStringBytes = 2048
	catalogMaxStoredBytes              = 3072
	catalogMaxVulnerabilityBytes       = 8192
)

func catalogAttributeStringLimit(kind string) int {
	if kind == "vulnerability" {
		return catalogMaxVulnerabilityStringBytes
	}
	return catalogMaxAttributeStringBytes
}

func catalogAttributeTextAllowed(value string, allowNewline bool) bool {
	if !allowNewline {
		return inventoryMetadata(value)
	}
	return !machineSecretMarker.MatchString(value) &&
		!credentialScalarContainsInlineMaterial(value) &&
		strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) < 0
}

func catalogFieldsFor(kind string, schema *SkillPluginCatalogSchema) map[string]bool {
	fields := catalogFields[kind]
	if schema != nil {
		fields = make([]string, 0, len(schema.Fields))
		for _, field := range schema.Fields {
			fields = append(fields, field.Key)
		}
	}
	out := make(map[string]bool, len(fields))
	for _, field := range fields {
		out[field] = true
	}
	return out
}

func catalogIdentityDetails(kind string, values map[string]any, schema *SkillPluginCatalogSchema) map[string]string {
	fields := catalogFieldsFor(kind, schema)
	out := make(map[string]string, len(fields))
	for key := range fields {
		if value, ok := values[key].(string); ok {
			out[key] = value
		}
	}
	return out
}

func catalogStoredValuesMap(stored catalogStoredValues) map[string]any {
	out := map[string]any{}
	for key, value := range stored.Details {
		out[key] = value
	}
	for key, value := range stored.Attributes {
		out[key] = value
	}
	return out
}

func validCatalogAttributeKey(key string) bool {
	if strings.EqualFold(key, "details") || strings.EqualFold(key, "attributes") {
		return false
	}
	return catalogAttributeKey.MatchString(key) && inventoryMetadata(key) && !sensitivePluginAttrKey(key)
}

func sanitizeCatalogAttribute(value any, depth int, entries *int, maxStringBytes int, allowNewline bool) (any, bool) {
	if depth > catalogMaxAttributeDepth {
		return nil, false
	}
	*entries++
	if *entries > catalogMaxAttributeEntries {
		return nil, false
	}
	switch value := value.(type) {
	case nil, bool, float64:
		return value, true
	case string:
		if len(value) > maxStringBytes || !catalogAttributeTextAllowed(value, allowNewline) {
			return nil, false
		}
		return value, true
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			normalized, ok := sanitizeCatalogAttribute(item, depth+1, entries, maxStringBytes, allowNewline)
			if !ok {
				return nil, false
			}
			out[i] = normalized
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			if !validCatalogAttributeKey(key) {
				return nil, false
			}
			normalized, ok := sanitizeCatalogAttribute(item, depth+1, entries, maxStringBytes, allowNewline)
			if !ok {
				return nil, false
			}
			out[key] = normalized
		}
		return out, true
	default:
		return nil, false
	}
}

func catalogStoredValuesForWrite(r catalogRow, schema *SkillPluginCatalogSchema) (catalogStoredValues, bool) {
	fields := catalogFieldsFor(r.Kind, schema)
	maxStringBytes := catalogAttributeStringLimit(r.Kind)
	allowNewline := r.Kind == "vulnerability"
	details := make(map[string]string, len(r.Details))
	attributes := map[string]any{}
	entries := 0
	for key, value := range r.Details {
		if fields[key] {
			details[key] = value
			continue
		}
		if !validCatalogAttributeKey(key) {
			return catalogStoredValues{}, false
		}
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries, maxStringBytes, allowNewline)
		if !ok {
			return catalogStoredValues{}, false
		}
		attributes[key] = normalized
	}
	for key, value := range r.Attributes {
		if fields[key] || !validCatalogAttributeKey(key) {
			return catalogStoredValues{}, false
		}
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries, maxStringBytes, allowNewline)
		if !ok {
			return catalogStoredValues{}, false
		}
		if existing, exists := attributes[key]; exists {
			if !reflect.DeepEqual(existing, normalized) {
				return catalogStoredValues{}, false
			}
			continue
		}
		attributes[key] = normalized
	}
	stored := catalogStoredValues{Details: details, Attributes: attributes}
	if len(details) == 0 {
		stored.Details = nil
	}
	if len(attributes) == 0 {
		stored.Attributes = nil
	}
	raw, err := json.Marshal(catalogStoredValuesMap(stored))
	limit := catalogMaxStoredBytes
	if r.Kind == "vulnerability" {
		limit = catalogMaxVulnerabilityBytes
	}
	return stored, err == nil && len(raw) <= limit
}

func catalogStoredValuesFromJSON(raw []byte, kind string, schema *SkillPluginCatalogSchema) (catalogStoredValues, error) {
	var envelope struct {
		Details    map[string]string `json:"details"`
		Attributes map[string]any    `json:"attributes"`
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return catalogStoredValues{}, err
	}
	if detailsRaw, hasDetails := object["details"]; hasDetails && len(object) <= 2 {
		if attrsRaw, hasAttributes := object["attributes"]; hasAttributes {
			if (string(detailsRaw) == "null" || len(detailsRaw) == 0 || detailsRaw[0] == '{') &&
				(string(attrsRaw) == "null" || len(attrsRaw) == 0 || attrsRaw[0] == '{') {
				if err := json.Unmarshal(raw, &envelope); err != nil {
					return catalogStoredValues{}, err
				}
				flat := map[string]any{}
				for key, value := range envelope.Details {
					flat[key] = value
				}
				for key, value := range envelope.Attributes {
					if _, exists := flat[key]; exists {
						return catalogStoredValues{}, errors.New("duplicate_catalog_attribute")
					}
					flat[key] = value
				}
				flattened, err := json.Marshal(flat)
				if err != nil {
					return catalogStoredValues{}, err
				}
				return catalogStoredValuesFromJSON(flattened, kind, schema)
			}
		}
	}
	var flat map[string]any
	flat = make(map[string]any, len(object))
	for key, value := range object {
		var decoded any
		if err := json.Unmarshal(value, &decoded); err != nil {
			return catalogStoredValues{}, err
		}
		flat[key] = decoded
	}
	fields := catalogFieldsFor(kind, schema)
	maxStringBytes := catalogAttributeStringLimit(kind)
	allowNewline := kind == "vulnerability"
	stored := catalogStoredValues{Details: make(map[string]string), Attributes: make(map[string]any)}
	for key, value := range flat {
		if fields[key] {
			text, ok := value.(string)
			if !ok {
				continue
			}
			stored.Details[key] = text
			continue
		}
		if !validCatalogAttributeKey(key) {
			continue
		}
		entries := 0
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries, maxStringBytes, allowNewline)
		if !ok {
			continue
		}
		stored.Attributes[key] = normalized
		if text, ok := normalized.(string); ok {
			// Preserve the legacy response shape for clients that rendered
			// arbitrary string attributes through Details, while retaining the
			// value in Attributes so a read/write cycle cannot lose it.
			stored.Details[key] = text
		}
	}
	if len(stored.Details) == 0 {
		stored.Details = nil
	}
	if len(stored.Attributes) == 0 {
		stored.Attributes = nil
	}
	return stored, nil
}

var catalogFields = map[string][]string{
	"database":            {"engine", "host", "port", "database"},
	"image":               {"registry", "repository", "version"},
	"repository":          {"provider", "url", "default_branch", "credential_ref"},
	"vulnerability":       {"fingerprint", "severity", "status", "asset_name", "asset_kind", "source_type", "cve_id", "owner", "due_date"},
	"file_library_bucket": {"bucket", "prefix", "credential_ref", "endpoint", "path_style"},
}
var catalogOptionalFields = map[string]map[string]bool{
	"repository": {"credential_ref": true},
	"file_library_bucket": {
		"prefix":     true,
		"endpoint":   true,
		"path_style": true,
	},
	"vulnerability": {
		"asset_name": true,
		"asset_kind": true,
		"cve_id":     true,
		"owner":      true,
		"due_date":   true,
	},
}
var assetLabel = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._()（）/-]{0,79}$`)
var hostPart = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
var repoPart = regexp.MustCompile("^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$")
var imageVersion = regexp.MustCompile("^([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|sha256:[a-f0-9]{64})$")
var gitBranchPart = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$")
var catalogCredRefPart = regexp.MustCompile("^[a-z0-9][a-z0-9._-]{0,127}$")

func catalogVulnerabilitySeverity(s string) bool {
	switch s {
	case "critical", "high", "medium", "low", "info":
		return true
	default:
		return false
	}
}

func catalogVulnerabilityStatus(s string) bool {
	switch s {
	case "open", "triaged", "in_progress", "pending_verify", "closed", "waived":
		return true
	default:
		return false
	}
}

func catalogVulnerabilitySource(s string) bool {
	switch s {
	case "external_report", "internal_scan", "manual":
		return true
	default:
		return false
	}
}

func catalogVulnerabilityName(v string) bool {
	return v != "" && len(v) <= 200 && strings.TrimSpace(v) == v && inventoryMetadata(v) && !credentialScalarContainsInlineMaterial(v)
}

func catalogRepositoryProvider(s string) bool {
	switch s {
	case "GitHub", "GitLab", "CNB", "Gitea", "自建 Git":
		return true
	default:
		return false
	}
}

func catalogGitBranch(s string) bool {
	if !gitBranchPart.MatchString(s) {
		return false
	}
	if strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.Contains(s, "//") ||
		strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".") || strings.HasSuffix(s, ".lock") {
		return false
	}
	return true
}

func normalizeRepositoryURL(raw string) (string, bool) {
	if raw == "" || len(raw) > 253 || strings.TrimSpace(raw) != raw || !inventoryMetadata(raw) {
		return "", false
	}
	if credentialScalarContainsInlineMaterial(raw) || strings.ContainsAny(raw, " \t\r\n?#@\\") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Host
	port := ""
	if strings.Contains(host, ":") {
		h, p, err := net.SplitHostPort(host)
		if err != nil || !catalogPort(p) {
			return "", false
		}
		host, port = h, p
	}
	if !catalogHost(host) {
		return "", false
	}
	cleanPath := strings.TrimSuffix(u.Path, "/")
	if cleanPath == "" || !strings.HasPrefix(cleanPath, "/") || strings.Contains(cleanPath, "//") {
		return "", false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(cleanPath, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	canonicalHost := strings.ToLower(host)
	if port != "" {
		canonicalHost += ":" + port
	}
	canonicalPath := strings.TrimSuffix(cleanPath, ".git")
	if canonicalPath == "" || canonicalPath == "/" {
		return "", false
	}
	return "https://" + canonicalHost + canonicalPath, true
}

func catalogHost(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	if s == "" || len(s) > 253 {
		return false
	}
	for _, v := range strings.Split(s, ".") {
		if !hostPart.MatchString(v) {
			return false
		}
	}
	return true
}
func catalogPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n <= 65535 && strconv.Itoa(n) == s
}
func catalogIdentity(r catalogRow) (string, bool) {
	fields := catalogFields[r.Kind]
	d := r.Details
	if len(fields) == 0 || len(d) != len(fields) {
		return "", false
	}
	optional := catalogOptionalFields[r.Kind]
	parts := []string{}
	for _, f := range fields {
		v, exists := d[f]
		if !exists {
			return "", false
		}
		if v == "" {
			if !optional[f] {
				return "", false
			}
			parts = append(parts, "")
			continue
		}
		if len(v) > 253 || !inventoryMetadata(v) || strings.TrimSpace(v) != v || credentialScalarContainsInlineMaterial(v) {
			return "", false
		}
		parts = append(parts, v)
	}
	switch r.Kind {
	case "database":
		if !(d["engine"] == "PostgreSQL" || d["engine"] == "MySQL" || d["engine"] == "MongoDB") || !catalogHost(d["host"]) || !catalogPort(d["port"]) || !assetLabel.MatchString(d["database"]) {
			return "", false
		}
		parts[1] = strings.ToLower(parts[1])
	case "image":
		host := d["registry"]
		if strings.Contains(host, ":") {
			h, p, err := net.SplitHostPort(host)
			if err != nil || !catalogPort(p) {
				return "", false
			}
			host = h
		}
		if !catalogHost(host) || !repoPart.MatchString(d["repository"]) || !imageVersion.MatchString(d["version"]) {
			return "", false
		}
		parts[0] = strings.ToLower(parts[0])
	case "repository":
		canonicalURL, ok := normalizeRepositoryURL(d["url"])
		if !catalogRepositoryProvider(d["provider"]) || !ok || !catalogGitBranch(d["default_branch"]) {
			return "", false
		}
		if ref := d["credential_ref"]; ref != "" && !catalogCredRefPart.MatchString(ref) {
			return "", false
		}
		// Deduplicate repositories by canonical URL + branch (independent of provider label or credential_ref).
		parts = []string{canonicalURL, d["default_branch"]}
	case "vulnerability":
		if !catalogVulnerabilitySeverity(d["severity"]) || !catalogVulnerabilityStatus(d["status"]) || !catalogVulnerabilitySource(d["source_type"]) {
			return "", false
		}
		// Deduplicate vulnerabilities by normalized fingerprint (independent of status/owner/due_date mutations).
		parts = []string{strings.ToLower(d["fingerprint"])}
	}
	b, _ := json.Marshal(parts)
	return string(b), true
}

// parsePluginCatalogKind parses a plugin-owned catalog kind of the form
// "plugin:<skill-slug>:<schema-key>".
func parsePluginCatalogKind(kind string) (slug, schemaKey string, ok bool) {
	rest, has := strings.CutPrefix(strings.TrimSpace(kind), "plugin:")
	if !has {
		return "", "", false
	}
	slug, schemaKey, ok = strings.Cut(rest, ":")
	if !ok || !skillSlugPattern.MatchString(slug) || !pluginCatalogKeyPattern.MatchString(schemaKey) {
		return "", "", false
	}
	return slug, schemaKey, true
}

func validatePluginCatalogFieldValue(field SkillPluginCatalogField, raw string) (string, bool) {
	v := raw
	if v == "" || len(v) > 253 || !inventoryMetadata(v) || strings.TrimSpace(v) != v {
		return "", false
	}
	if credentialScalarContainsInlineMaterial(v) {
		return "", false
	}
	switch field.Type {
	case "domain":
		clean := strings.TrimSuffix(v, ".")
		if !catalogHost(clean) {
			return "", false
		}
		return strings.ToLower(clean), true
	case "host":
		clean := strings.TrimSuffix(v, ".")
		if !catalogHost(clean) {
			return "", false
		}
		return strings.ToLower(clean), true
	case "ip":
		ip := net.ParseIP(v)
		if ip == nil {
			return "", false
		}
		return ip.String(), true
	case "port":
		if !catalogPort(v) {
			return "", false
		}
		return v, true
	case "label":
		if !assetLabel.MatchString(v) {
			return "", false
		}
		return strings.ToLower(v), true
	case "enum":
		if !stringSliceContains(field.Options, v) {
			return "", false
		}
		return v, true
	case "path":
		if !catalogProbePath.MatchString(v) || strings.Contains(v, "..") || strings.Contains(v, "//") || strings.Contains(v, "://") {
			return "", false
		}
		return v, true
	default:
		return "", false
	}
}

func pluginCatalogIdentity(schema *SkillPluginCatalogSchema, r catalogRow) (string, bool) {
	if schema == nil || len(schema.Fields) == 0 || len(r.Details) != len(schema.Fields) {
		return "", false
	}
	parts := make([]string, 0, len(schema.Fields))
	for _, f := range schema.Fields {
		v, exists := r.Details[f.Key]
		if !exists {
			return "", false
		}
		norm, ok := validatePluginCatalogFieldValue(f, v)
		if !ok {
			return "", false
		}
		parts = append(parts, norm)
	}
	b, _ := json.Marshal(parts)
	return string(b), true
}

func (h *GatewayHub) resolvePluginCatalogSchema(ctx context.Context, auth TokenAuth, kind string) (*SkillPluginCatalogSchema, bool, bool) {
	slug, schemaKey, ok := parsePluginCatalogKind(kind)
	if !ok || h == nil || h.skillsStore == nil {
		return nil, false, false
	}
	sk, err := h.skillsStore.GetPlatformSkill(ctx, auth, slug)
	if err != nil {
		return nil, false, false
	}
	isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
	if !userCanAccessSkill(isAdmin, auth, sk) {
		return nil, true, false
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || strings.TrimSpace(sk.UIManifestError) != "" {
		return nil, false, false
	}
	for i := range manifest.CatalogSchemas {
		if manifest.CatalogSchemas[i].Key == schemaKey {
			sc := manifest.CatalogSchemas[i]
			return &sc, false, true
		}
	}
	return nil, false, false
}
func catalogText(v string, optional bool) bool {
	return optional && v == "" || assetLabel.MatchString(v) && inventoryMetadata(v)
}
func assetIssue(status int, code string) error { return machineInventoryProblem{status, code, code} }
func catalogHTTP(w http.ResponseWriter, result any, err error) {
	if err == nil {
		writeJSONHTTP(w, result)
		return
	}
	var p machineInventoryProblem
	if !errors.As(err, &p) {
		p = machineInventoryProblem{503, "asset_catalog_unavailable", "asset catalog unavailable"}
	}
	writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
}
func catalogDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

type resourceCatalogStore interface {
	ListCatalogRows(ctx context.Context, auth TokenAuth, kind string, pluginSchema *SkillPluginCatalogSchema) ([]catalogRow, error)
	MutateCatalogRow(ctx context.Context, auth TokenAuth, op string, row catalogRow, stored catalogStoredValues, identity string) error
	QueryCatalogDetailsForTarget(ctx context.Context, cluster, instance string, kinds []string) (map[string][]map[string]string, error)
}

func resolveResourceCatalogStore(h *GatewayHub) resourceCatalogStore {
	rt := hubRuntimeStore(h)
	if cs, ok := rt.(resourceCatalogStore); ok {
		return cs
	}

	return nil
}

func (h *GatewayHub) HandleResourceCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	a, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveResourceCatalogStore(h)
	if store == nil {
		catalogHTTP(w, nil, assetIssue(http.StatusNotImplemented, "asset_catalog_backend_unsupported"))
		return
	}
	ctx := r.Context()
	switch r.Method {
	case "GET":
		kind := r.URL.Query().Get("kind")
		if kind == "website" {
			catalogHTTP(w, nil, machineInventoryProblem{400, "catalog_website_retired", "网站已收敛至业务系统（/v1/assets/systems），不再作为独立资源目录维护"})
			return
		}
		var pluginSchema *SkillPluginCatalogSchema
		if len(catalogFields[kind]) == 0 {
			var forbidden, ok bool
			pluginSchema, forbidden, ok = h.resolvePluginCatalogSchema(ctx, a, kind)
			if forbidden {
				recordAuthForbidden(h.lifecycleStore, h.securityAudit, r, a, "", "", capabilityAdminRequiredCode)
				catalogHTTP(w, nil, machineInventoryProblem{http.StatusForbidden, capabilityAdminRequiredCode, capabilityAdminRequiredMessage})
				return
			}
			if !ok {
				catalogHTTP(w, nil, assetIssue(400, "invalid_kind"))
				return
			}
		}
		out, err := store.ListCatalogRows(ctx, a, kind, pluginSchema)
		if err == nil && (kind == "database" || kind == "repository") && len(out) > 0 {
			enrichCatalogRowsCredentialStatus(h, a, kind, out)
		}
		catalogHTTP(w, map[string]any{"records": out}, err)
	case "POST":
		var req struct {
			catalogRow
			Op string `json:"op"`
		}
		if !catalogDecode(w, r, &req) {
			catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
			return
		}
		if req.Kind == "website" {
			catalogHTTP(w, nil, machineInventoryProblem{400, "catalog_website_retired", "网站已收敛至业务系统（/v1/assets/systems），不再作为独立资源目录维护"})
			return
		}
		if !validCatalogOp(req.Op, req.ID, req.Revision) {
			catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
			return
		}
		var pluginSchema *SkillPluginCatalogSchema
		if len(catalogFields[req.Kind]) == 0 {
			var forbidden, ok bool
			pluginSchema, forbidden, ok = h.resolvePluginCatalogSchema(ctx, a, req.Kind)
			if forbidden {
				recordAuthForbidden(h.lifecycleStore, h.securityAudit, r, a, req.Cluster, req.Instance, capabilityAdminRequiredCode)
				catalogHTTP(w, nil, machineInventoryProblem{http.StatusForbidden, capabilityAdminRequiredCode, capabilityAdminRequiredMessage})
				return
			}
			if !ok {
				catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
				return
			}
		}
		var identity string
		var valid bool
		var stored catalogStoredValues
		if req.Op != "delete" {
			var ok bool
			stored, ok = catalogStoredValuesForWrite(req.catalogRow, pluginSchema)
			if !ok {
				catalogHTTP(w, nil, assetIssue(400, "invalid_asset_details"))
				return
			}
			values := catalogStoredValuesMap(stored)
			if pluginSchema != nil {
				identity, valid = pluginCatalogIdentity(pluginSchema, catalogRow{
					Kind: req.Kind, Details: catalogIdentityDetails(req.Kind, values, pluginSchema),
				})
			} else {
				identity, valid = catalogIdentity(catalogRow{
					Kind: req.Kind, Details: catalogIdentityDetails(req.Kind, values, nil),
				})
			}
		}
		validName := catalogText(req.Name, false)
		if req.Kind == "vulnerability" {
			validName = catalogVulnerabilityName(req.Name)
		}
		if req.Op != "delete" && (!valid || !validName || !catalogText(req.Environment, true) || ((req.Cluster != "" || req.Instance != "") && (!monitorID(req.Cluster) || !monitorID(req.Instance)))) {
			catalogHTTP(w, nil, assetIssue(400, "invalid_asset_details"))
			return
		}
		if req.Op == "create" {
			req.ID = randomHex(16)
		}
		err = store.MutateCatalogRow(ctx, a, req.Op, req.catalogRow, stored, identity)
		catalogHTTP(w, map[string]string{"id": req.ID}, err)
	default:
		catalogHTTP(w, nil, assetIssue(405, "method_not_allowed"))
	}
}
func validCatalogOp(op, id string, rev int64) bool {
	return op == "create" && id == "" && rev == 0 || (op == "update" || op == "delete") && monitorID(id) && rev > 0
}
