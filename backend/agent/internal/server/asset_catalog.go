package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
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
}

type catalogStoredValues struct {
	Details    map[string]string `json:"details,omitempty"`
	Attributes map[string]any    `json:"attributes,omitempty"`
}

var catalogAttributeKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,63}$`)

const (
	catalogMaxAttributeDepth   = 4
	catalogMaxAttributeEntries = 128
	catalogMaxStoredBytes      = 3072
)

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
	out := make(map[string]any, len(stored.Details)+len(stored.Attributes))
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

func sanitizeCatalogAttribute(value any, depth int, entries *int) (any, bool) {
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
		if len(value) > 253 || !inventoryMetadata(value) || credentialScalarContainsInlineMaterial(value) {
			return nil, false
		}
		return value, true
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			normalized, ok := sanitizeCatalogAttribute(item, depth+1, entries)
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
			normalized, ok := sanitizeCatalogAttribute(item, depth+1, entries)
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
	details := make(map[string]string, len(r.Details))
	attributes := make(map[string]any, len(r.Attributes)+len(r.Details))
	entries := 0
	for key, value := range r.Details {
		if fields[key] {
			details[key] = value
			continue
		}
		if !validCatalogAttributeKey(key) {
			return catalogStoredValues{}, false
		}
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries)
		if !ok {
			return catalogStoredValues{}, false
		}
		attributes[key] = normalized
	}
	for key, value := range r.Attributes {
		if fields[key] || !validCatalogAttributeKey(key) {
			return catalogStoredValues{}, false
		}
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries)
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
	return stored, err == nil && len(raw) <= catalogMaxStoredBytes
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
				flat := make(map[string]any, len(envelope.Details)+len(envelope.Attributes))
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
		normalized, ok := sanitizeCatalogAttribute(value, 0, &entries)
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
	"database":   {"engine", "host", "port", "database"},
	"website":    {"scheme", "domain", "path", "system_id"},
	"image":      {"registry", "repository", "version"},
	"repository": {"provider", "url", "default_branch", "credential_ref"},
}
var catalogOptionalFields = map[string]map[string]bool{
	"website":    {"system_id": true},
	"repository": {"credential_ref": true},
}
var assetLabel = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._()（）/-]{0,79}$`)
var hostPart = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
var repoPart = regexp.MustCompile("^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$")
var imageVersion = regexp.MustCompile("^([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|sha256:[a-f0-9]{64})$")
var gitBranchPart = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$")
var catalogCredRefPart = regexp.MustCompile("^[a-z0-9][a-z0-9._-]{0,127}$")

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
	case "website":
		u, err := url.ParseRequestURI(d["path"])
		if (d["scheme"] != "https" && d["scheme"] != "http") || !catalogHost(d["domain"]) || err != nil || !strings.HasPrefix(d["path"], "/") || strings.HasPrefix(d["path"], "//") || u.RawQuery != "" || strings.ContainsAny(d["path"], "?#@\\%") {
			return "", false
		}
		if sysID := d["system_id"]; sysID != "" && !safeMachineID(sysID) {
			return "", false
		}
		// Deduplicate websites by canonical scheme + domain + path (independent of optional system_id).
		parts = []string{d["scheme"], strings.ToLower(d["domain"]), d["path"]}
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

func (h *GatewayHub) resolvePluginCatalogSchema(ctx context.Context, auth TokenAuth, kind string) (*SkillPluginCatalogSchema, bool) {
	slug, schemaKey, ok := parsePluginCatalogKind(kind)
	if !ok || h == nil || h.skillsStore == nil {
		return nil, false
	}
	sk, err := h.skillsStore.GetPlatformSkill(ctx, auth, slug)
	if err != nil {
		return nil, false
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || strings.TrimSpace(sk.UIManifestError) != "" {
		return nil, false
	}
	for i := range manifest.CatalogSchemas {
		if manifest.CatalogSchemas[i].Key == schemaKey {
			sc := manifest.CatalogSchemas[i]
			return &sc, true
		}
	}
	return nil, false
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
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func (s *GatewayStore) catalogChange(ctx context.Context, a TokenAuth, action string, change func(*sql.Tx) error) error {
	id, err := s.StartAudit(AuditEvent{Action: GatewayAction(action), Session: "asset-catalog"}.withAuth(a))
	if err != nil {
		return assetIssue(503, "audit_unavailable")
	}
	err = func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = change(tx); err != nil {
			return err
		}
		if err = finishAuditWith(tx, id, AuditFinish{Status: "success"}); err != nil {
			return assetIssue(503, "audit_unavailable")
		}
		return tx.Commit()
	}()
	if err != nil {
		if e := s.FinishAudit(id, AuditFinish{Status: "error", Error: "catalog_change_rejected"}); e != nil {
			return assetIssue(503, "audit_unavailable")
		}
	}
	return err
}

func catalogVisiblePredicate(actor inventoryActor, userID string) (string, []any) {
	if !actor.active {
		return "0=1", nil
	}
	if actor.isAdmin {
		return "((r.cluster='' AND r.created_by=?) OR r.cluster<>'')", []any{userID}
	}
	return "((r.cluster='' AND r.created_by=?) OR (r.cluster<>'' AND EXISTS(SELECT 1 FROM grants g WHERE g.user_id=? AND g.cluster IN ('*',r.cluster) AND g.instance IN ('*',r.instance))))", []any{userID, userID}
}

type resourceCatalogStore interface {
	ListCatalogRows(ctx context.Context, auth TokenAuth, kind string, pluginSchema *SkillPluginCatalogSchema) ([]catalogRow, error)
	MutateCatalogRow(ctx context.Context, auth TokenAuth, op string, row catalogRow, stored catalogStoredValues, identity string) error
	QueryCatalogDetailsForTarget(ctx context.Context, cluster, instance string, kinds []string) (map[string][]map[string]string, error)
}

type sqlResourceCatalogStore struct {
	s *GatewayStore
}

func resolveResourceCatalogStore(h *GatewayHub) resourceCatalogStore {
	rt := hubRuntimeStore(h)
	if cs, ok := rt.(resourceCatalogStore); ok {
		return cs
	}
	if h != nil && h.store != nil {
		return sqlResourceCatalogStore{s: h.store}
	}
	if sqlStore, ok := rt.(*GatewayStore); ok && sqlStore != nil {
		return sqlResourceCatalogStore{s: sqlStore}
	}
	return nil
}

func (r sqlResourceCatalogStore) ListCatalogRows(ctx context.Context, a TokenAuth, kind string, pluginSchema *SkillPluginCatalogSchema) ([]catalogRow, error) {
	tx, err := r.s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	actor, err := resolveInventoryActor(ctx, tx, a)
	if err != nil {
		return nil, err
	}
	visSQL, visArgs := catalogVisiblePredicate(actor, a.UserID)
	qArgs := append([]any{kind}, visArgs...)
	rows, err := tx.QueryContext(ctx, "SELECT r.id,r.kind,r.name,r.environment,r.cluster,r.instance,r.details,r.revision FROM inventory_resource_catalog r WHERE r.kind=? AND "+visSQL+" ORDER BY r.name,r.id", qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []catalogRow{}
	for rows.Next() {
		var item catalogRow
		var details []byte
		if err = rows.Scan(&item.ID, &item.Kind, &item.Name, &item.Environment, &item.Cluster, &item.Instance, &details, &item.Revision); err != nil {
			break
		}
		stored, parseErr := catalogStoredValuesFromJSON(details, item.Kind, pluginSchema)
		if parseErr != nil {
			err = parseErr
			break
		}
		item.Details = stored.Details
		item.Attributes = stored.Attributes
		out = append(out, item)
	}
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r sqlResourceCatalogStore) MutateCatalogRow(ctx context.Context, a TokenAuth, op string, row catalogRow, stored catalogStoredValues, identity string) error {
	return r.s.catalogChange(ctx, a, "asset:catalog:"+op, func(tx *sql.Tx) error {
		actor, e := resolveInventoryActor(ctx, tx, a)
		if e != nil {
			return e
		}
		if op != "create" {
			var c, i string
			visSQL, visArgs := catalogVisiblePredicate(actor, a.UserID)
			qArgs := append([]any{row.ID, row.Kind, row.Revision}, visArgs...)
			e := tx.QueryRowContext(ctx, "SELECT r.cluster,r.instance FROM inventory_resource_catalog r WHERE r.id=? AND r.kind=? AND r.revision=? AND "+visSQL, qArgs...).Scan(&c, &i)
			if e == sql.ErrNoRows {
				return assetIssue(409, "record_conflict")
			}
			if e != nil {
				return e
			}
			if op == "delete" {
				_, e = tx.Exec("DELETE FROM inventory_resource_catalog WHERE id=?", row.ID)
				return e
			}
			if c != "" && (c != row.Cluster || i != row.Instance) {
				return assetIssue(409, "asset_target_immutable")
			}
		}
		if row.Cluster != "" {
			var exists bool
			if e := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_status s WHERE s.cluster=? AND s.instance=?)", row.Cluster, row.Instance).Scan(&exists); e != nil {
				return e
			}
			ok := false
			if exists {
				ok, e = actor.canUseTarget(ctx, tx, row.Cluster, row.Instance)
				if e != nil {
					return e
				}
			}
			if !ok {
				return assetIssue(403, "inventory_forbidden")
			}
		}
		b, _ := json.Marshal(catalogStoredValuesMap(stored))
		var res sql.Result
		if op == "create" {
			res, e = tx.Exec(gatewayUpsertSQL(gatewayUpsert{insert: "INSERT INTO inventory_resource_catalog(id,kind,cluster,instance,created_by,name,environment,details,identity_key,revision) VALUES(?,?,?,?,?,?,?,?,?,1)", doNothing: true}), row.ID, row.Kind, row.Cluster, row.Instance, a.UserID, row.Name, row.Environment, string(b), identity)
		} else {
			res, e = tx.Exec(gatewayUpdateIgnoreSQL(gatewayDialect(), "inventory_resource_catalog SET cluster=?,instance=?,name=?,environment=?,details=?,identity_key=?,revision=revision+1 WHERE id=?"), row.Cluster, row.Instance, row.Name, row.Environment, string(b), identity, row.ID)
		}
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e == nil && n != 1 {
			return assetIssue(409, "asset_identity_exists")
		}
		return e
	})
}

func (r sqlResourceCatalogStore) QueryCatalogDetailsForTarget(ctx context.Context, cluster, instance string, kinds []string) (map[string][]map[string]string, error) {
	if r.s == nil || len(kinds) == 0 || !r.s.tableExists(ctx, "inventory_resource_catalog") {
		return nil, nil
	}
	sortedKinds := append([]string(nil), kinds...)
	sort.Strings(sortedKinds)
	placeholders := strings.TrimRight(strings.Repeat("?,", len(sortedKinds)), ",")
	args := make([]any, 0, len(sortedKinds)+2)
	args = append(args, cluster, instance)
	for _, k := range sortedKinds {
		args = append(args, k)
	}
	rows, err := r.s.db.QueryContext(ctx,
		`SELECT kind, details FROM inventory_resource_catalog WHERE cluster=? AND instance=? AND kind IN (`+placeholders+`) ORDER BY kind, id LIMIT 160`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	detailsByKind := make(map[string][]map[string]string, len(sortedKinds))
	for rows.Next() {
		var kind string
		var rawDetails []byte
		if rows.Scan(&kind, &rawDetails) != nil {
			continue
		}
		var d map[string]string
		if json.Unmarshal(rawDetails, &d) != nil {
			continue
		}
		detailsByKind[kind] = append(detailsByKind[kind], d)
	}
	return detailsByKind, nil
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
		var pluginSchema *SkillPluginCatalogSchema
		if len(catalogFields[kind]) == 0 {
			var ok bool
			pluginSchema, ok = h.resolvePluginCatalogSchema(ctx, a, kind)
			if !ok {
				catalogHTTP(w, nil, assetIssue(400, "invalid_kind"))
				return
			}
		}
		out, err := store.ListCatalogRows(ctx, a, kind, pluginSchema)
		catalogHTTP(w, map[string]any{"records": out}, err)
	case "POST":
		var req struct {
			catalogRow
			Op string `json:"op"`
		}
		if !catalogDecode(w, r, &req) || !validCatalogOp(req.Op, req.ID, req.Revision) {
			catalogHTTP(w, nil, assetIssue(400, "invalid_record"))
			return
		}
		var pluginSchema *SkillPluginCatalogSchema
		if len(catalogFields[req.Kind]) == 0 {
			var ok bool
			pluginSchema, ok = h.resolvePluginCatalogSchema(ctx, a, req.Kind)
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
		if req.Op != "delete" && (!valid || !catalogText(req.Name, false) || !catalogText(req.Environment, true) || ((req.Cluster != "" || req.Instance != "") && (!monitorID(req.Cluster) || !monitorID(req.Instance)))) {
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
