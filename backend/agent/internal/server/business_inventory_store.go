package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type inventoryBusinessWebsite struct {
	Name        string   `json:"name" bson:"name"`
	Environment string   `json:"environment,omitempty" bson:"environment,omitempty"`
	Scheme      string   `json:"scheme" bson:"scheme"`
	Domain      string   `json:"domain" bson:"domain"`
	Path        string   `json:"path" bson:"path"`
	Cluster     string   `json:"cluster,omitempty" bson:"cluster,omitempty"`
	Instance    string   `json:"instance,omitempty" bson:"instance,omitempty"`
	Tags        []string `json:"tags,omitempty" bson:"tags,omitempty"`
}

type inventoryBusinessDeployment struct {
	Cluster     string `json:"cluster"`
	Instance    string `json:"instance"`
	Namespace   string `json:"namespace"`
	Application string `json:"application"`
	Database    string `json:"database"`
	VerifiedAt  string `json:"verified_at"`
}

type inventoryBusinessSystem struct {
	AssetID     string                        `json:"asset_id"`
	Name        string                        `json:"name"`
	Owner       string                        `json:"owner"`
	Active      bool                          `json:"active"`
	Revision    int64                         `json:"revision"`
	Deployments []inventoryBusinessDeployment `json:"deployments"`
	Websites    []inventoryBusinessWebsite    `json:"websites"`
}

func decodeBusinessWebsitesJSON(raw string) []inventoryBusinessWebsite {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return []inventoryBusinessWebsite{}
	}
	var out []inventoryBusinessWebsite
	if json.Unmarshal([]byte(trimmed), &out) != nil || len(out) == 0 {
		return []inventoryBusinessWebsite{}
	}
	clean := make([]inventoryBusinessWebsite, 0, len(out))
	for _, w := range out {
		w.Name = strings.TrimSpace(w.Name)
		w.Environment = strings.TrimSpace(w.Environment)
		w.Scheme = strings.ToLower(strings.TrimSpace(w.Scheme))
		w.Domain = strings.ToLower(strings.TrimSpace(w.Domain))
		w.Path = strings.TrimSpace(w.Path)
		if w.Path == "" {
			w.Path = "/"
		}
		w.Cluster = strings.TrimSpace(w.Cluster)
		w.Instance = strings.TrimSpace(w.Instance)
		if len(w.Tags) > 0 {
			if normTags, err := normalizeMachineTags(w.Tags); err == nil {
				w.Tags = normTags
			} else {
				w.Tags = nil
			}
		} else {
			w.Tags = nil
		}
		clean = append(clean, w)
	}
	return clean
}

func encodeBusinessWebsitesJSON(websites []inventoryBusinessWebsite) string {
	if len(websites) == 0 {
		return "[]"
	}
	b, err := json.Marshal(websites)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func websiteCanonicalIdentity(w inventoryBusinessWebsite) string {
	p := strings.TrimSpace(w.Path)
	if p == "" {
		p = "/"
	}
	return strings.ToLower(strings.TrimSpace(w.Scheme)) + "://" + strings.ToLower(strings.TrimSpace(w.Domain)) + p
}

func businessSiteManifestID(systemID string, w inventoryBusinessWebsite) string {
	sum := sha256.Sum256([]byte(systemID + "\x00" + websiteCanonicalIdentity(w)))
	return "site-" + hex.EncodeToString(sum[:8])
}

// Scope edges and websites before returning systems. Non-admins only see
// systems that have at least one permitted deployment or permitted website.
func listBusinessInventory(tx *sql.Tx, auth TokenAuth) ([]inventoryBusinessSystem, error) {
	ctx := context.Background()
	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return nil, err
	}
	if !actor.active {
		return []inventoryBusinessSystem{}, nil
	}
	pred, predArgs := actor.targetPredicate("d.cluster", "d.instance")
	args := append(append([]any{}, predArgs...), actor.isAdmin)
	rows, err := tx.Query(`SELECT s.asset_id,s.name,s.owner,s.active,s.revision,COALESCE(NULLIF(s.websites_json,''),'[]'),COALESCE(d.cluster,''),COALESCE(d.instance,''),
 COALESCE(d.namespace,''),COALESCE(d.application,''),COALESCE(d.database_name,''),COALESCE(d.verified_at,'')
 FROM inventory_business_systems s LEFT JOIN (
  SELECT d.* FROM inventory_business_deployments d WHERE `+pred+`
 ) AS d ON s.asset_id=d.asset_id
 WHERE d.asset_id IS NOT NULL OR ? OR COALESCE(NULLIF(s.websites_json,''),'[]')<>'[]'
 ORDER BY s.asset_id,d.cluster,d.instance,d.namespace,d.application,d.database_name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	allSystems := []inventoryBusinessSystem{}
	for rows.Next() {
		var s inventoryBusinessSystem
		var websitesJSON string
		var d inventoryBusinessDeployment
		if err := rows.Scan(&s.AssetID, &s.Name, &s.Owner, &s.Active, &s.Revision, &websitesJSON, &d.Cluster, &d.Instance, &d.Namespace, &d.Application, &d.Database, &d.VerifiedAt); err != nil {
			return nil, err
		}
		if len(allSystems) == 0 || allSystems[len(allSystems)-1].AssetID != s.AssetID {
			s.Deployments = []inventoryBusinessDeployment{}
			s.Websites = decodeBusinessWebsitesJSON(websitesJSON)
			allSystems = append(allSystems, s)
		}
		if d.Cluster != "" {
			last := &allSystems[len(allSystems)-1]
			last.Deployments = append(last.Deployments, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if actor.isAdmin {
		return allSystems, nil
	}
	targetCache := map[[2]string]bool{}
	filtered := make([]inventoryBusinessSystem, 0, len(allSystems))
	for _, s := range allSystems {
		visibleSites := make([]inventoryBusinessWebsite, 0, len(s.Websites))
		for _, w := range s.Websites {
			if w.Cluster == "" || w.Instance == "" {
				continue
			}
			key := [2]string{w.Cluster, w.Instance}
			allowed, cached := targetCache[key]
			if !cached {
				allowed, err = actor.canUseTarget(ctx, tx, w.Cluster, w.Instance)
				if err != nil {
					return nil, err
				}
				targetCache[key] = allowed
			}
			if allowed {
				visibleSites = append(visibleSites, w)
			}
		}
		s.Websites = visibleSites
		if len(s.Deployments) == 0 && len(s.Websites) == 0 {
			continue
		}
		filtered = append(filtered, s)
	}
	return filtered, nil
}

type businessSystemInput struct {
	AssetID     string                        `json:"asset_id"`
	Name        string                        `json:"name"`
	Owner       string                        `json:"owner"`
	Active      *bool                         `json:"active"`
	Deployments []inventoryBusinessDeployment `json:"deployments"`
	Websites    []inventoryBusinessWebsite    `json:"websites"`
}

func (in *businessSystemInput) validateAndNormalize() error {
	if !safeMachineID(in.AssetID) {
		return machineBadRequest("invalid_asset_id", "请填写有效的业务系统编号")
	}
	for _, v := range []string{in.Name, in.Owner} {
		if strings.TrimSpace(v) == "" || strings.TrimSpace(v) != v || len(v) > 256 || !inventoryMetadata(v) {
			return machineBadRequest("invalid_system_metadata", "系统名称和负责人须为有效的简短文本")
		}
	}
	if in.Active == nil {
		return machineBadRequest("invalid_active", "请指定业务系统是否在役")
	}
	for _, d := range in.Deployments {
		if !inventoryKeyPattern.MatchString(d.Cluster) || !inventoryKeyPattern.MatchString(d.Instance) || !inventoryMetadata(d.Cluster) || !inventoryMetadata(d.Instance) || !inventoryNamespacePattern.MatchString(d.Namespace) || !safeMachineID(d.Application) || (d.Database != "" && !safeMachineID(d.Database)) {
			return machineBadRequest("invalid_deployment", "请核对目标、命名空间、应用及数据库标识")
		}
		if d.VerifiedAt != "" {
			return machineBadRequest("invalid_verified_at", "核验时间由服务端记录")
		}
	}
	seenSites := make(map[string]bool, len(in.Websites))
	normalizedSites := make([]inventoryBusinessWebsite, 0, len(in.Websites))
	for _, w := range in.Websites {
		w.Name = strings.TrimSpace(w.Name)
		w.Environment = strings.TrimSpace(w.Environment)
		w.Scheme = strings.ToLower(strings.TrimSpace(w.Scheme))
		w.Domain = strings.ToLower(strings.TrimSpace(w.Domain))
		w.Path = strings.TrimSpace(w.Path)
		if w.Path == "" {
			w.Path = "/"
		}
		w.Cluster = strings.TrimSpace(w.Cluster)
		w.Instance = strings.TrimSpace(w.Instance)
		if w.Name == "" || len(w.Name) > 128 || !assetLabel.MatchString(w.Name) || !inventoryMetadata(w.Name) || credentialScalarContainsInlineMaterial(w.Name) {
			return machineBadRequest("invalid_website", "请填写有效的网站名称（不含控制字符或凭据内容）")
		}
		if w.Environment != "" && (len(w.Environment) > 64 || !assetLabel.MatchString(w.Environment) || !inventoryMetadata(w.Environment) || credentialScalarContainsInlineMaterial(w.Environment)) {
			return machineBadRequest("invalid_website", "网站环境标识格式无效")
		}
		u, err := url.ParseRequestURI(w.Path)
		if (w.Scheme != "http" && w.Scheme != "https") || !catalogHost(w.Domain) || err != nil || !strings.HasPrefix(w.Path, "/") || strings.HasPrefix(w.Path, "//") || u.RawQuery != "" || strings.ContainsAny(w.Path, ", \t\r\n?#@\\%") || len(w.Path) > 253 || !inventoryMetadata(w.Path) {
			return machineBadRequest("invalid_website", "请填写有效的网站协议（http/https）、域名与路径")
		}
		if (w.Cluster == "") != (w.Instance == "") {
			return machineBadRequest("invalid_website", "归属 Agent 的集群与实例须同时选择或同时留空")
		}
		if w.Cluster != "" && (!inventoryKeyPattern.MatchString(w.Cluster) || !inventoryKeyPattern.MatchString(w.Instance) || !inventoryMetadata(w.Cluster) || !inventoryMetadata(w.Instance)) {
			return machineBadRequest("invalid_website", "归属 Agent 目标标识无效")
		}
		if len(w.Tags) > 0 {
			cleanTags, tagErr := normalizeMachineTags(w.Tags)
			if tagErr != nil {
				return tagErr
			}
			for _, t := range cleanTags {
				if credentialScalarContainsInlineMaterial(t) {
					return machineBadRequest("invalid_tags", "网站标签不得包含凭据内容")
				}
			}
			w.Tags = cleanTags
		} else {
			w.Tags = nil
		}
		key := websiteCanonicalIdentity(w)
		if seenSites[key] {
			return machineBadRequest("duplicate_website", "同一业务系统内存在重复的网站入口（"+key+"）")
		}
		seenSites[key] = true
		normalizedSites = append(normalizedSites, w)
	}
	in.Websites = normalizedSites
	return nil
}

func saveBusinessSystem(ctx context.Context, tx *sql.Tx, auth TokenAuth, in businessSystemInput, expected *int64) (int64, error) {
	if err := in.validateAndNormalize(); err != nil {
		return 0, err
	}
	var revision int64
	err := tx.QueryRow(`SELECT revision FROM inventory_business_systems WHERE asset_id=?`, in.AssetID).Scan(&revision)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return 0, err
	case expected == nil && err == nil:
		return 0, machineInventoryProblem{409, "asset_id_exists", "该系统编号已登记"}
	case expected != nil && errors.Is(err, sql.ErrNoRows):
		return 0, machineInventoryProblem{404, "system_not_found", "业务系统不存在"}
	case expected != nil && revision != *expected:
		return 0, machineInventoryProblem{409, "revision_conflict", "系统已被修改，请重新读取后再编辑"}
	}
	for _, w := range in.Websites {
		if w.Cluster == "" {
			continue
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_status WHERE cluster=? AND instance=? AND archived_at='')`, w.Cluster, w.Instance).Scan(&exists); err != nil {
			return 0, err
		}
		if !exists {
			return 0, machineBadRequest("target_not_registered", "网站归属目标必须是已登记且未归档的 Agent 目标")
		}
	}
	websitesJSON := encodeBusinessWebsitesJSON(in.Websites)
	// The enclosing transaction already holds SQLite's write reservation.
	revision++
	if expected == nil {
		_, err = tx.Exec(`INSERT INTO inventory_business_systems(asset_id,name,owner,active,revision,websites_json) VALUES(?,?,?,?,?,?)`, in.AssetID, in.Name, in.Owner, *in.Active, revision, websitesJSON)
	} else {
		_, err = tx.Exec(`UPDATE inventory_business_systems SET name=?,owner=?,active=?,revision=?,websites_json=? WHERE asset_id=?`, in.Name, in.Owner, *in.Active, revision, websitesJSON, in.AssetID)
	}
	if err != nil {
		return 0, err
	}
	if in.Deployments != nil {
		if err := replaceBusinessDeployments(tx, in.AssetID, auth.UserID, in.Deployments); err != nil {
			return 0, err
		}
	}
	return revision, nil
}

func deleteBusinessSystem(tx *sql.Tx, assetID string, expectedRevision int64) error {
	var revision int64
	err := tx.QueryRow(`SELECT revision FROM inventory_business_systems WHERE asset_id=?`, assetID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return machineInventoryProblem{404, "system_not_found", "业务系统不存在"}
	}
	if err != nil {
		return err
	}
	if revision != expectedRevision {
		return machineInventoryProblem{409, "revision_conflict", "系统已被修改，请重新读取后再删除"}
	}
	if _, err := tx.Exec(`DELETE FROM inventory_business_deployments WHERE asset_id=?`, assetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM inventory_agent_assets WHERE kind='system' AND asset_id=?`, assetID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM inventory_business_systems WHERE asset_id=?`, assetID); err != nil {
		return err
	}
	return nil
}

func replaceBusinessDeployments(tx *sql.Tx, id, actor string, deployments []inventoryBusinessDeployment) error {
	rows, err := tx.Query(`SELECT cluster,instance,namespace,application,database_name FROM inventory_business_deployments WHERE asset_id=?`, id)
	if err != nil {
		return err
	}
	existing := map[inventoryBusinessDeployment]bool{}
	for rows.Next() {
		var d inventoryBusinessDeployment
		if err := rows.Scan(&d.Cluster, &d.Instance, &d.Namespace, &d.Application, &d.Database); err != nil {
			rows.Close()
			return err
		}
		existing[d] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	desired := map[inventoryBusinessDeployment]bool{}
	verifiedAt := formatTime(time.Now().UTC())
	for _, d := range deployments {
		if desired[d] {
			continue
		}
		desired[d] = true
		if existing[d] {
			continue
		}
		// The registered target is checked in the write transaction. The operator
		// attests the namespace, application and database relationship, not an Agent probe.
		res, err := tx.Exec(`INSERT INTO inventory_business_deployments(asset_id,cluster,instance,namespace,application,database_name,verified_at,verified_by)
   SELECT ?,cluster,instance,?,?,?,?,? FROM agent_status WHERE cluster=? AND instance=? AND archived_at=''`, id, d.Namespace, d.Application, d.Database, verifiedAt, actor, d.Cluster, d.Instance)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return machineBadRequest("target_not_registered", "部署来源必须是已登记且未归档的 Agent 目标")
		}
	}
	for d := range existing {
		if !desired[d] {
			if _, err := tx.Exec(`DELETE FROM inventory_business_deployments WHERE asset_id=? AND cluster=? AND instance=? AND namespace=? AND application=? AND database_name=?`, id, d.Cluster, d.Instance, d.Namespace, d.Application, d.Database); err != nil {
				return err
			}
		}
	}
	return nil
}

type legacyCatalogWebsiteRow struct {
	id, cluster, instance, createdBy, name, environment, rawDetails string
}

var legacySystemIDUnsafePattern = regexp.MustCompile(`[^A-Za-z0-9._:-]+`)

func legacyMigratedSiteAssetID(domain, legacyID string, used map[string]bool) string {
	base := "site-" + strings.Trim(legacySystemIDUnsafePattern.ReplaceAllString(strings.ToLower(domain), "-"), "._:-")
	if base == "site-" || !safeMachineID(base) {
		sum := sha256.Sum256([]byte(domain + ":" + legacyID))
		base = "site-" + hex.EncodeToString(sum[:6])
	}
	if len(base) > 96 {
		base = base[:96]
	}
	candidate := base
	if !used[candidate] {
		return candidate
	}
	sum := sha256.Sum256([]byte(legacyID))
	candidate = base + "-" + hex.EncodeToString(sum[:4])
	for len(candidate) > 128 {
		candidate = candidate[:128]
	}
	return candidate
}

func buildBusinessWebsiteFromLegacyCatalog(name, env, cluster, instance string, details map[string]string) inventoryBusinessWebsite {
	scheme := strings.ToLower(strings.TrimSpace(details["scheme"]))
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}
	domain := strings.ToLower(strings.TrimSpace(details["domain"]))
	p := strings.TrimSpace(details["path"])
	if p == "" {
		p = "/"
	}
	siteName := strings.TrimSpace(name)
	if siteName == "" {
		siteName = domain
	}
	return inventoryBusinessWebsite{
		Name:        siteName,
		Environment: strings.TrimSpace(env),
		Scheme:      scheme,
		Domain:      domain,
		Path:        p,
		Cluster:     strings.TrimSpace(cluster),
		Instance:    strings.TrimSpace(instance),
	}
}

func appendUniqueBusinessWebsite(list []inventoryBusinessWebsite, site inventoryBusinessWebsite) ([]inventoryBusinessWebsite, bool) {
	wantKey := websiteCanonicalIdentity(site)
	for _, existing := range list {
		if websiteCanonicalIdentity(existing) == wantKey {
			return list, false
		}
	}
	return append(list, site), true
}

func migrateLegacyCatalogWebsitesToBusinessSystemsSQL(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id,cluster,instance,created_by,name,environment,details FROM inventory_resource_catalog WHERE kind='website' ORDER BY id`)
	if err != nil {
		return err
	}
	var legacy []legacyCatalogWebsiteRow
	for rows.Next() {
		var r legacyCatalogWebsiteRow
		if err := rows.Scan(&r.id, &r.cluster, &r.instance, &r.createdBy, &r.name, &r.environment, &r.rawDetails); err != nil {
			_ = rows.Close()
			return err
		}
		legacy = append(legacy, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(legacy) == 0 {
		return tx.Commit()
	}

	usedIDs := map[string]bool{}
	existingRows, err := tx.QueryContext(ctx, `SELECT asset_id FROM inventory_business_systems`)
	if err != nil {
		return err
	}
	for existingRows.Next() {
		var id string
		if err := existingRows.Scan(&id); err != nil {
			_ = existingRows.Close()
			return err
		}
		usedIDs[id] = true
	}
	_ = existingRows.Close()

	for _, r := range legacy {
		var rawObj map[string]any
		details := map[string]string{}
		if json.Unmarshal([]byte(r.rawDetails), &rawObj) == nil {
			for k, v := range rawObj {
				if s, ok := v.(string); ok {
					details[k] = s
				}
			}
		}
		site := buildBusinessWebsiteFromLegacyCatalog(r.name, r.environment, r.cluster, r.instance, details)
		if !catalogHost(site.Domain) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_resource_catalog WHERE id=? AND kind='website'`, r.id); err != nil {
				return err
			}
			continue
		}
		sysID := strings.TrimSpace(details["system_id"])
		owner := strings.TrimSpace(r.createdBy)
		if owner == "" || !inventoryMetadata(owner) {
			owner = "admin"
		}
		sysName := strings.TrimSpace(r.name)
		if sysName == "" || !inventoryMetadata(sysName) {
			sysName = site.Domain
		}

		if sysID != "" && safeMachineID(sysID) && usedIDs[sysID] {
			var rev int64
			var rawSites string
			if err := tx.QueryRowContext(ctx, `SELECT revision, COALESCE(NULLIF(websites_json,''),'[]') FROM inventory_business_systems WHERE asset_id=?`, sysID).Scan(&rev, &rawSites); err != nil {
				return err
			}
			merged, changed := appendUniqueBusinessWebsite(decodeBusinessWebsitesJSON(rawSites), site)
			if changed {
				if _, err := tx.ExecContext(ctx, `UPDATE inventory_business_systems SET revision=?, websites_json=? WHERE asset_id=?`, rev+1, encodeBusinessWebsitesJSON(merged), sysID); err != nil {
					return err
				}
			}
		} else {
			newID := sysID
			if newID == "" || !safeMachineID(newID) || usedIDs[newID] {
				newID = legacyMigratedSiteAssetID(site.Domain, r.id, usedIDs)
			}
			usedIDs[newID] = true
			if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_business_systems(asset_id,name,owner,active,revision,websites_json) VALUES(?,?,?,?,?,?)`,
				newID, sysName, owner, 1, 1, encodeBusinessWebsitesJSON([]inventoryBusinessWebsite{site})); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_resource_catalog WHERE id=? AND kind='website'`, r.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
