package server

import (
	"crypto/sha256"

	"encoding/hex"
	"encoding/json"

	"net/url"
	"regexp"
	"strings"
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

// The enclosing transaction already holds SQLite's write reservation.

// The registered target is checked in the write transaction. The operator
// attests the namespace, application and database relationship, not an Agent probe.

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
