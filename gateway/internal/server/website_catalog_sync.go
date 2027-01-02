package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const (
	maxWebsiteSyncItemsPerRun = 1000
	maxWebsiteSyncStaleReport = 50
)

// WebsiteSyncPayload is the declarative lossless sync payload emitted by
// website/reverse-proxy/ingress discovery plugins (capabilities.catalog_outputs: [website]).
// Writes go through businessInventoryStore into BusinessSystem.websites[] with zero new tables.
type WebsiteSyncPayload struct {
	Kind               string            `json:"kind,omitempty"`
	SourcePlugin       string            `json:"source_plugin,omitempty"`
	DryRun             bool              `json:"dry_run,omitempty"`
	SyncedAt           string            `json:"synced_at,omitempty"`
	DefaultOwner       string            `json:"default_owner,omitempty"`
	AuthoritativeScope bool              `json:"authoritative_scope,omitempty"`
	ScopeTag           string            `json:"scope_tag,omitempty"`
	Items              []WebsiteSyncItem `json:"items,omitempty"`
	Websites           []WebsiteSyncItem `json:"websites,omitempty"`
}

// WebsiteSyncItem describes one discovered website entry. Never contains credentials.
type WebsiteSyncItem struct {
	AssetID     string   `json:"asset_id,omitempty"`
	Name        string   `json:"name"`
	Owner       string   `json:"owner,omitempty"`
	URL         string   `json:"url,omitempty"`
	Scheme      string   `json:"scheme,omitempty"`
	Domain      string   `json:"domain,omitempty"`
	Path        string   `json:"path,omitempty"`
	Environment string   `json:"environment,omitempty"`
	Active      *bool    `json:"active,omitempty"`
	BindTarget  *bool    `json:"bind_target,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

// WebsiteSyncStats summarizes the outcome of a Gateway-side BusinessSystem website sync pass.
type WebsiteSyncStats struct {
	DryRun     bool     `json:"dry_run"`
	Discovered int      `json:"discovered"`
	Created    int      `json:"created"`
	Updated    int      `json:"updated"`
	Unchanged  int      `json:"unchanged"`
	Failed     int      `json:"failed"`
	StaleURLs  []string `json:"stale_urls,omitempty"`
	Errors     []string `json:"errors,omitempty"`
}

func decodeWebsiteSyncPayload(rawJSON []byte) *WebsiteSyncPayload {
	if len(rawJSON) == 0 {
		return nil
	}
	var peek struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(rawJSON, &peek) != nil {
		return nil
	}
	if k := strings.ToLower(strings.TrimSpace(peek.Kind)); k != "" && k != "website" {
		return nil
	}
	var payload WebsiteSyncPayload
	if json.Unmarshal(rawJSON, &payload) != nil {
		return nil
	}
	if len(payload.Items) == 0 && len(payload.Websites) > 0 {
		payload.Items = payload.Websites
	}
	return &payload
}

func parseWebsiteSyncFromArtifact(artifactJSON json.RawMessage) *WebsiteSyncPayload {
	if len(artifactJSON) == 0 {
		return nil
	}
	var wrapper struct {
		WebsiteSync *WebsiteSyncPayload `json:"website_sync"`
		CatalogSync *WebsiteSyncPayload `json:"catalog_sync"`
	}
	if json.Unmarshal(artifactJSON, &wrapper) != nil {
		return nil
	}
	if wrapper.WebsiteSync != nil {
		if len(wrapper.WebsiteSync.Items) == 0 && len(wrapper.WebsiteSync.Websites) > 0 {
			wrapper.WebsiteSync.Items = wrapper.WebsiteSync.Websites
		}
		return wrapper.WebsiteSync
	}
	if wrapper.CatalogSync != nil {
		k := strings.ToLower(strings.TrimSpace(wrapper.CatalogSync.Kind))
		if k == "" || k == "website" || len(wrapper.CatalogSync.Websites) > 0 {
			if len(wrapper.CatalogSync.Items) == 0 && len(wrapper.CatalogSync.Websites) > 0 {
				wrapper.CatalogSync.Items = wrapper.CatalogSync.Websites
			}
			return wrapper.CatalogSync
		}
	}
	return nil
}

func ingestWebsiteCatalogOutput(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	sk platformSkillRecord,
	target monitorTargetRef,
	runID string,
	trailer *WebsiteSyncPayload,
	item *monitorRunItemRecord,
) {
	if h == nil || item == nil || !skillDeclaresCatalogOutput(sk, "website") {
		return
	}
	payload := trailer
	if payload == nil {
		payload = parseWebsiteSyncFromArtifact(item.ArtifactJSON)
	}
	if payload == nil {
		return
	}
	if strings.TrimSpace(payload.SourcePlugin) == "" {
		payload.SourcePlugin = sk.Slug
	}
	store := resolveBusinessInventoryStore(h)
	if store == nil {
		return
	}
	ingestCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	stats, err := syncWebsiteCatalogItems(ingestCtx, store, auth, target, payload)
	cancel()
	if item.Evidence == nil {
		item.Evidence = map[string]any{}
	}
	if err != nil {
		log.Printf("[gateway] website catalog sync failed (%s/%s skill=%s run=%s): %v", target.Cluster, target.Instance, sk.Slug, runID, err)
		errText := agentserver.SanitizeSecretText(err.Error())
		item.Evidence["website_sync_error"] = errText
		item.Checks = append(item.Checks, api.MonitorInspectCheck{
			ID:       "catalog.website.sync",
			Name:     "网站资产动态同步",
			Category: "asset",
			Status:   "warning",
			Value:    "同步失败",
			Detail:   errText,
		})
		return
	}
	if !stats.DryRun && (stats.Created > 0 || stats.Updated > 0) {
		h.notifyResourceCatalogChange()
	}
	item.Evidence["website_sync_dry_run"] = stats.DryRun
	item.Evidence["website_sync_discovered"] = stats.Discovered
	item.Evidence["website_sync_created"] = stats.Created
	item.Evidence["website_sync_updated"] = stats.Updated
	item.Evidence["website_sync_unchanged"] = stats.Unchanged
	item.Evidence["website_sync_failed"] = stats.Failed
	item.Evidence["website_sync_stale"] = len(stats.StaleURLs)
	if len(stats.StaleURLs) > 0 {
		item.Evidence["website_sync_stale_urls"] = stats.StaleURLs
	}
	if len(stats.Errors) > 0 {
		item.Evidence["website_sync_errors"] = stats.Errors
	}

	syncStatus := "pass"
	syncValue := fmt.Sprintf("发现 %d · 新增 %d / 更新 %d / 未变 %d", stats.Discovered, stats.Created, stats.Updated, stats.Unchanged)
	if stats.DryRun {
		syncValue = fmt.Sprintf("预演发现 %d（零写入）", stats.Discovered)
	} else if stats.Failed > 0 {
		syncStatus = "warning"
		syncValue += fmt.Sprintf(" / 失败 %d", stats.Failed)
	}
	item.Checks = append(item.Checks, api.MonitorInspectCheck{
		ID:       "catalog.website.sync",
		Name:     "网站资产动态同步",
		Category: "asset",
		Status:   syncStatus,
		Value:    syncValue,
		Detail:   fmt.Sprintf("来源插件 %s，已通过 BusinessSystem.websites[] 幂等对账（绝不自动删除已有站点）", sanitizeCatalogAttrString(payload.SourcePlugin, 64)),
	})
	if len(stats.StaleURLs) > 0 {
		sample := stats.StaleURLs
		if len(sample) > 5 {
			sample = sample[:5]
		}
		item.Checks = append(item.Checks, api.MonitorInspectCheck{
			ID:       "catalog.website.stale",
			Name:     "疑似已下线网站入口（需人工确认）",
			Category: "asset",
			Status:   "warning",
			Value:    fmt.Sprintf("%d 个已登记站点未出现在本次发现中", len(stats.StaleURLs)),
			Detail:   "系统不会自动删除资产，请核实后按需通过 doops asset system website-remove 摘除：" + strings.Join(sample, "、"),
		})
	}
}

func normalizeWebsiteSyncURL(item WebsiteSyncItem) (scheme, domain, path string, ok bool) {
	if rawURL := strings.TrimSpace(item.URL); rawURL != "" {
		if agentserver.CredentialScalarContainsInlineMaterial(rawURL) {
			return "", "", "", false
		}
		u, err := url.Parse(rawURL)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", "", "", false
		}
		scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
		domain = strings.ToLower(strings.TrimSpace(u.Hostname()))
		if u.Port() != "" {
			// BusinessSystem.websites stores host-only domain (no port in catalogHost) unless standard default ports.
			if (scheme == "http" && u.Port() != "80") || (scheme == "https" && u.Port() != "443") {
				return "", "", "", false
			}
		}
		path = strings.TrimSpace(u.Path)
	} else {
		scheme = strings.ToLower(strings.TrimSpace(item.Scheme))
		domain = strings.ToLower(strings.TrimSpace(item.Domain))
		path = strings.TrimSpace(item.Path)
	}
	if path == "" {
		path = "/"
	}
	if (scheme != "http" && scheme != "https") || !agentserver.CatalogHost(domain) {
		return "", "", "", false
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, ", \t\r\n?#@\\%") || len(path) > 253 || !agentserver.InventoryMetadata(path) {
		return "", "", "", false
	}
	return scheme, domain, path, true
}

func sanitizeWebsiteLabel(raw, fallback string, maxRunes int) string {
	candidates := []string{raw, fallback}
	if maxRunes <= 0 || maxRunes > 79 {
		maxRunes = 79
	}
	for _, c := range candidates {
		s := strings.TrimSpace(c)
		if s == "" || agentserver.CredentialScalarContainsInlineMaterial(s) {
			continue
		}
		var b strings.Builder
		runeCount := 0
		for _, r := range s {
			if runeCount >= maxRunes {
				break
			}
			// Keep characters allowed by assetLabel: letters, digits, space, ._()（）/-
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
				r == ' ' || r == '.' || r == '_' || r == '(' || r == ')' || r == '（' || r == '）' || r == '/' || r == '-' ||
				r >= 0x80 && utf8.ValidRune(r) && !strings.ContainsRune("\u00a0\u200b\ufeff", r) {
				b.WriteRune(r)
				runeCount++
			} else {
				b.WriteByte('-')
				runeCount++
			}
		}
		cleaned := strings.Trim(b.String(), " ._-/")
		if cleaned != "" && agentserver.AssetLabel.MatchString(cleaned) && agentserver.InventoryMetadata(cleaned) && !agentserver.CredentialScalarContainsInlineMaterial(cleaned) {
			return cleaned
		}
	}
	return "site"
}

func sanitizeWebsiteOwner(candidates ...string) string {
	for _, c := range candidates {
		s := strings.TrimSpace(c)
		if s == "" || agentserver.CredentialScalarContainsInlineMaterial(s) {
			continue
		}
		if len(s) > 128 {
			s = agentserver.TruncateUTF8Head(s, 128)
		}
		s = strings.TrimSpace(s)
		if s != "" && agentserver.InventoryMetadata(s) {
			return s
		}
	}
	return "自动发现"
}

func sanitizeWebsiteTags(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		tag := strings.ToLower(strings.TrimSpace(item))
		if tag == "" || utf8.RuneCountInString(tag) > 32 || !machineTagPattern.MatchString(tag) || !agentserver.InventoryMetadata(tag) || agentserver.CredentialScalarContainsInlineMaterial(tag) {
			continue
		}
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
			if len(out) >= 20 {
				break
			}
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeWebsiteTags(existing, incoming []string) []string {
	if len(incoming) == 0 {
		return existing
	}
	combined := make([]string, 0, len(existing)+len(incoming))
	combined = append(combined, existing...)
	combined = append(combined, incoming...)
	return sanitizeWebsiteTags(combined)
}

func websiteRecordEqual(a, b inventoryBusinessWebsite) bool {
	return a.Name == b.Name &&
		a.Environment == b.Environment &&
		a.Scheme == b.Scheme &&
		a.Domain == b.Domain &&
		a.Path == b.Path &&
		a.Cluster == b.Cluster &&
		a.Instance == b.Instance &&
		slices.Equal(a.Tags, b.Tags)
}

func businessSystemMetaEqual(a, b inventoryBusinessSystem) bool {
	if a.AssetID != b.AssetID || a.Name != b.Name || a.Owner != b.Owner || a.Active != b.Active || len(a.Websites) != len(b.Websites) {
		return false
	}
	for i := range a.Websites {
		if !websiteRecordEqual(a.Websites[i], b.Websites[i]) {
			return false
		}
	}
	return true
}

func syncWebsiteCatalogItems(
	ctx context.Context,
	store businessInventoryStore,
	auth TokenAuth,
	target monitorTargetRef,
	payload *WebsiteSyncPayload,
) (WebsiteSyncStats, error) {
	if payload == nil {
		return WebsiteSyncStats{}, nil
	}
	items := payload.Items
	if len(items) == 0 && len(payload.Websites) > 0 {
		items = payload.Websites
	}
	if len(items) > maxWebsiteSyncItemsPerRun {
		items = items[:maxWebsiteSyncItemsPerRun]
	}
	stats := WebsiteSyncStats{
		DryRun:     payload.DryRun,
		Discovered: len(items),
	}
	if store == nil {
		return stats, errors.New("business_inventory_unavailable")
	}
	if strings.TrimSpace(auth.UserID) == "" || strings.TrimSpace(target.Cluster) == "" || strings.TrimSpace(target.Instance) == "" {
		return stats, errors.New("invalid_sync_context")
	}

	existingSystems, err := store.ListBusinessInventory(ctx, auth)
	if err != nil {
		return stats, err
	}

	byAssetID := make(map[string]inventoryBusinessSystem, len(existingSystems))
	usedIDs := make(map[string]bool, len(existingSystems))
	type siteLoc struct {
		assetID string
		index   int
	}
	bySiteKey := make(map[string]siteLoc, len(existingSystems))
	for _, sys := range existingSystems {
		byAssetID[sys.AssetID] = sys
		usedIDs[sys.AssetID] = true
		for idx, w := range sys.Websites {
			key := websiteCanonicalIdentity(w)
			if _, exists := bySiteKey[key]; !exists {
				bySiteKey[key] = siteLoc{assetID: sys.AssetID, index: idx}
			}
		}
	}

	seenSiteKeys := make(map[string]bool, len(items))
	defaultOwner := sanitizeWebsiteOwner(payload.DefaultOwner, payload.SourcePlugin, "自动发现")

	recordErr := func(msg string) {
		stats.Failed++
		if len(stats.Errors) < 8 {
			stats.Errors = append(stats.Errors, msg)
		}
	}

	for _, item := range items {
		scheme, domain, path, ok := normalizeWebsiteSyncURL(item)
		if !ok {
			recordErr("invalid_url:" + sanitizeCatalogAttrString(item.URL+item.Domain, 64))
			continue
		}
		siteKey := scheme + "://" + domain + path
		if seenSiteKeys[siteKey] {
			continue
		}
		seenSiteKeys[siteKey] = true

		activeVal := true
		if item.Active != nil {
			activeVal = *item.Active
		}
		bindTarget := activeVal
		if item.BindTarget != nil {
			bindTarget = *item.BindTarget
		}

		siteName := sanitizeWebsiteLabel(item.Name, domain, 79)
		envText := ""
		if strings.TrimSpace(item.Environment) != "" {
			envText = sanitizeWebsiteLabel(item.Environment, "", 60)
			if envText == "site" && strings.TrimSpace(item.Environment) != "site" {
				envText = ""
			}
		}
		syncTags := sanitizeWebsiteTags(item.Tags)
		if payload.ScopeTag != "" {
			syncTags = mergeWebsiteTags(syncTags, []string{payload.ScopeTag})
		}

		// Match existing system: prefer canonical website URL across ALL existing systems
		// (prevents creating duplicate site-<domain> when sys-<app> already owns the URL).
		var (
			matchedSys inventoryBusinessSystem
			matchedIdx = -1
			hasSystem  bool
		)
		if loc, found := bySiteKey[siteKey]; found {
			matchedSys = byAssetID[loc.assetID]
			matchedIdx = loc.index
			hasSystem = true
		} else if explicitID := strings.TrimSpace(item.AssetID); explicitID != "" && agentserver.SafeMachineID(explicitID) {
			if sys, found := byAssetID[explicitID]; found {
				matchedSys = sys
				hasSystem = true
			}
		} else {
			derivedID := legacyMigratedSiteAssetID(domain, siteKey, map[string]bool{})
			if sys, found := byAssetID[derivedID]; found {
				matchedSys = sys
				hasSystem = true
			}
		}

		if hasSystem {
			nextSys := matchedSys
			nextSys.Websites = append([]inventoryBusinessWebsite(nil), matchedSys.Websites...)
			isSingleSiteWithoutDeploys := len(matchedSys.Websites) <= 1 && len(matchedSys.Deployments) == 0

			if matchedIdx >= 0 && matchedIdx < len(nextSys.Websites) {
				curW := nextSys.Websites[matchedIdx]
				nextW := curW
				if envText != "" {
					nextW.Environment = envText
				}
				if len(syncTags) > 0 {
					nextW.Tags = mergeWebsiteTags(curW.Tags, syncTags)
				}
				// Protect existing target binding to another Agent; only attach when unbound,
				// or detach when disabled/bindTarget=false on this same target.
				if bindTarget && curW.Cluster == "" && curW.Instance == "" {
					nextW.Cluster = target.Cluster
					nextW.Instance = target.Instance
				} else if !bindTarget && curW.Cluster == target.Cluster && curW.Instance == target.Instance {
					nextW.Cluster = ""
					nextW.Instance = ""
				}
				nextSys.Websites[matchedIdx] = nextW
			} else {
				newW := inventoryBusinessWebsite{
					Name:        siteName,
					Environment: envText,
					Scheme:      scheme,
					Domain:      domain,
					Path:        path,
					Tags:        syncTags,
				}
				if bindTarget {
					newW.Cluster = target.Cluster
					newW.Instance = target.Instance
				}
				nextSys.Websites, _ = appendUniqueBusinessWebsite(nextSys.Websites, newW)
			}

			if strings.TrimSpace(nextSys.Owner) == "" {
				nextSys.Owner = sanitizeWebsiteOwner(item.Owner, defaultOwner)
			}
			if isSingleSiteWithoutDeploys && item.Active != nil {
				nextSys.Active = activeVal
			}

			if businessSystemMetaEqual(matchedSys, nextSys) {
				stats.Unchanged++
				continue
			}
			if payload.DryRun {
				stats.Updated++
				continue
			}

			expectedRev := matchedSys.Revision
			nextActive := nextSys.Active
			// Pass Deployments: nil so PostBusinessInventory preserves existing deployments & verified_at.
			_, err := store.PostBusinessInventory(ctx, auth, businessInventoryRequest{
				Action:           "update",
				ExpectedRevision: &expectedRev,
				System: &businessSystemInput{
					AssetID:     nextSys.AssetID,
					Name:        nextSys.Name,
					Owner:       nextSys.Owner,
					Active:      &nextActive,
					Deployments: nil,
					Websites:    nextSys.Websites,
				},
			}, nil)
			if err != nil {
				if p, ok := err.(machineInventoryProblem); ok && p.status == 403 {
					return stats, err
				}
				recordErr("update:" + nextSys.AssetID + ":" + agentserver.SanitizeSecretText(err.Error()))
				continue
			}
			nextSys.Revision++
			byAssetID[nextSys.AssetID] = nextSys
			for idx, w := range nextSys.Websites {
				bySiteKey[websiteCanonicalIdentity(w)] = siteLoc{assetID: nextSys.AssetID, index: idx}
			}
			stats.Updated++
			continue
		}

		// Create new BusinessSystem for newly discovered website.
		assetID := strings.TrimSpace(item.AssetID)
		if assetID == "" || !agentserver.SafeMachineID(assetID) || usedIDs[assetID] {
			assetID = legacyMigratedSiteAssetID(domain, siteKey, usedIDs)
		}
		owner := sanitizeWebsiteOwner(item.Owner, defaultOwner)
		newW := inventoryBusinessWebsite{
			Name:        siteName,
			Environment: envText,
			Scheme:      scheme,
			Domain:      domain,
			Path:        path,
			Tags:        syncTags,
		}
		if bindTarget {
			newW.Cluster = target.Cluster
			newW.Instance = target.Instance
		}
		if payload.DryRun {
			usedIDs[assetID] = true
			stats.Created++
			continue
		}
		createActive := activeVal
		_, err := store.PostBusinessInventory(ctx, auth, businessInventoryRequest{
			Action: "create",
			System: &businessSystemInput{
				AssetID:  assetID,
				Name:     siteName,
				Owner:    owner,
				Active:   &createActive,
				Websites: []inventoryBusinessWebsite{newW},
			},
		}, nil)
		if err != nil {
			if p, ok := err.(machineInventoryProblem); ok && p.status == 403 {
				return stats, err
			}
			recordErr("create:" + assetID + ":" + agentserver.SanitizeSecretText(err.Error()))
			continue
		}
		createdSys := inventoryBusinessSystem{
			AssetID:  assetID,
			Name:     siteName,
			Owner:    owner,
			Active:   createActive,
			Revision: 1,
			Websites: []inventoryBusinessWebsite{newW},
		}
		usedIDs[assetID] = true
		byAssetID[assetID] = createdSys
		bySiteKey[siteKey] = siteLoc{assetID: assetID, index: 0}
		stats.Created++
	}

	// Non-destructive stale detection: report active registered websites on this target
	// (optionally filtered by ScopeTag) that disappeared from an authoritative sync run.
	if payload.AuthoritativeScope && len(seenSiteKeys) > 0 {
		scopeTag := strings.ToLower(strings.TrimSpace(payload.ScopeTag))
		staleSet := make(map[string]bool)
		for _, sys := range byAssetID {
			if !sys.Active {
				continue
			}
			for _, w := range sys.Websites {
				if w.Cluster != target.Cluster || w.Instance != target.Instance {
					continue
				}
				if scopeTag != "" && !slices.Contains(w.Tags, scopeTag) {
					continue
				}
				key := websiteCanonicalIdentity(w)
				if !seenSiteKeys[key] {
					staleSet[key] = true
				}
			}
		}
		if len(staleSet) > 0 {
			staleList := make([]string, 0, len(staleSet))
			for u := range staleSet {
				staleList = append(staleList, u)
			}
			sort.Strings(staleList)
			if len(staleList) > maxWebsiteSyncStaleReport {
				staleList = staleList[:maxWebsiteSyncStaleReport]
			}
			stats.StaleURLs = staleList
		}
	}

	return stats, nil
}
