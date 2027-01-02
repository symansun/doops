package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"log"
	"net/url"
	"reflect"
	"strings"
	"time"
)

const (
	catalogSyncGZPrefix   = "<!--DOOPS_CATALOG_SYNC_GZ:"
	catalogSyncGZSuffix   = "-->"
	maxCatalogSyncGZBytes = 256 * 1024
	maxCatalogSyncRawJSON = 2 * 1024 * 1024
)

// RepositorySyncPayload is the declarative lossless sync payload emitted by
// repository discovery plugins (capabilities.catalog_outputs: [repository]).
type RepositorySyncPayload struct {
	SourcePlugin     string               `json:"source_plugin,omitempty"`
	DryRun           bool                 `json:"dry_run,omitempty"`
	SyncedAt         string               `json:"synced_at,omitempty"`
	OrgsScanned      int                  `json:"orgs_scanned,omitempty"`
	SubgroupsScanned int                  `json:"subgroups_scanned,omitempty"`
	FailedOrgs       []string             `json:"failed_orgs,omitempty"`
	RestrictedOrgs   []string             `json:"restricted_orgs,omitempty"`
	Items            []RepositorySyncItem `json:"items,omitempty"`
}

// RepositorySyncItem describes one discovered repository's metadata and
// immutable external identity. Never contains credential payloads.
type RepositorySyncItem struct {
	ExternalID    string `json:"external_id"`
	RepoID        string `json:"repo_id,omitempty"`
	Provider      string `json:"provider"`
	URL           string `json:"url"`
	DefaultBranch string `json:"default_branch,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
	Name          string `json:"name,omitempty"`
	Environment   string `json:"environment,omitempty"`
	OrgSlug       string `json:"org_slug,omitempty"`
	RepoPath      string `json:"repo_path,omitempty"`
	RepoStatus    string `json:"repo_status,omitempty"` // active | archived
	Visibility    string `json:"visibility,omitempty"`  // private | public | secret
	Language      string `json:"language,omitempty"`
	Description   string `json:"description,omitempty"`
}

// RepositorySyncStats summarizes the outcome of a Gateway-side repository
// catalog synchronization pass.
type RepositorySyncStats struct {
	DryRun         bool     `json:"dry_run"`
	Discovered     int      `json:"discovered"`
	Created        int      `json:"created"`
	Updated        int      `json:"updated"`
	Unchanged      int      `json:"unchanged"`
	Failed         int      `json:"failed"`
	FailedOrgs     []string `json:"failed_orgs,omitempty"`
	RestrictedOrgs []string `json:"restricted_orgs,omitempty"`
	Errors         []string `json:"errors,omitempty"`
}

func skillDeclaresCatalogOutput(sk platformSkillRecord, output string) bool {
	target := strings.ToLower(strings.TrimSpace(output))
	if target == "" {
		return false
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil {
		return false
	}
	for _, out := range manifest.Capabilities.CatalogOutputs {
		if strings.EqualFold(strings.TrimSpace(out), target) {
			return true
		}
	}
	return false
}

func cleanCatalogSyncSidecarsRaw(raw string) (string, [][]byte) {
	var payloads [][]byte
	cleaned := raw
	for len(payloads) < maxPluginCatalogInputs {
		start := strings.Index(cleaned, catalogSyncGZPrefix)
		if start < 0 {
			break
		}
		end := strings.Index(cleaned[start:], catalogSyncGZSuffix)
		if end < 0 {
			cleaned = strings.TrimRight(cleaned[:start], "\r\n ")
			break
		}
		b64 := strings.TrimSpace(cleaned[start+len(catalogSyncGZPrefix) : start+end])
		cleaned = strings.TrimRight(cleaned[:start]+cleaned[start+end+len(catalogSyncGZSuffix):], "\r\n ")

		compressed, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(compressed) == 0 || len(compressed) > maxCatalogSyncGZBytes {
			continue
		}
		zr, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			continue
		}
		rawJSON, err := io.ReadAll(io.LimitReader(zr, maxCatalogSyncRawJSON+1))
		_ = zr.Close()
		if err != nil || len(rawJSON) == 0 || len(rawJSON) > maxCatalogSyncRawJSON {
			continue
		}
		payloads = append(payloads, rawJSON)
	}
	return cleaned, payloads
}

func decodeRepositorySyncPayload(rawJSON []byte) *RepositorySyncPayload {
	if len(rawJSON) == 0 {
		return nil
	}
	var peek struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(rawJSON, &peek) != nil {
		return nil
	}
	if k := strings.ToLower(strings.TrimSpace(peek.Kind)); k != "" && k != "repository" {
		return nil
	}
	var payload RepositorySyncPayload
	if json.Unmarshal(rawJSON, &payload) != nil {
		return nil
	}
	return &payload
}

func cleanCatalogSyncSidecars(raw string) (string, *RepositorySyncPayload) {
	cleaned, rawPayloads := cleanCatalogSyncSidecarsRaw(raw)
	for _, rawJSON := range rawPayloads {
		if p := decodeRepositorySyncPayload(rawJSON); p != nil {
			return cleaned, p
		}
	}
	return cleaned, nil
}

func ingestSkillCatalogOutputsRaw(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	sk platformSkillRecord,
	target monitorTargetRef,
	runID string,
	rawPayloads [][]byte,
	item *monitorRunItemRecord,
) {
	if h == nil || item == nil {
		return
	}
	if skillDeclaresCatalogOutput(sk, "repository") {
		var repoPayload *RepositorySyncPayload
		for _, rawJSON := range rawPayloads {
			if p := decodeRepositorySyncPayload(rawJSON); p != nil {
				repoPayload = p
				break
			}
		}
		ingestSkillCatalogOutputs(ctx, h, auth, sk, target, runID, repoPayload, item)
	}
	if skillDeclaresCatalogOutput(sk, "website") {
		var webPayload *WebsiteSyncPayload
		for _, rawJSON := range rawPayloads {
			if p := decodeWebsiteSyncPayload(rawJSON); p != nil {
				webPayload = p
				break
			}
		}
		ingestWebsiteCatalogOutput(ctx, h, auth, sk, target, runID, webPayload, item)
	}
}

func parseRepositorySyncFromArtifact(artifactJSON json.RawMessage) *RepositorySyncPayload {
	if len(artifactJSON) == 0 {
		return nil
	}
	var wrapper struct {
		CatalogSync *RepositorySyncPayload `json:"catalog_sync"`
	}
	if json.Unmarshal(artifactJSON, &wrapper) != nil || wrapper.CatalogSync == nil {
		return nil
	}
	return wrapper.CatalogSync
}

func ingestSkillCatalogOutputs(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	sk platformSkillRecord,
	target monitorTargetRef,
	runID string,
	trailer *RepositorySyncPayload,
	item *monitorRunItemRecord,
) {
	if h == nil || item == nil || !skillDeclaresCatalogOutput(sk, "repository") {
		return
	}
	payload := trailer
	if payload == nil {
		payload = parseRepositorySyncFromArtifact(item.ArtifactJSON)
	}
	if payload == nil {
		return
	}
	if strings.TrimSpace(payload.SourcePlugin) == "" {
		payload.SourcePlugin = sk.Slug
	}
	store := resolveResourceCatalogStore(h)
	if store == nil {
		return
	}
	ingestCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	stats, err := syncRepositoryCatalogItems(ingestCtx, store, auth, target, payload)
	cancel()
	if item.Evidence == nil {
		item.Evidence = map[string]any{}
	}
	if err != nil {
		log.Printf("[gateway] repository catalog sync failed (%s/%s skill=%s run=%s): %v", target.Cluster, target.Instance, sk.Slug, runID, err)
		item.Evidence["catalog_sync_error"] = agentserver.SanitizeSecretText(err.Error())
		return
	}
	item.Evidence["catalog_sync_dry_run"] = stats.DryRun
	item.Evidence["catalog_sync_discovered"] = stats.Discovered
	item.Evidence["catalog_sync_created"] = stats.Created
	item.Evidence["catalog_sync_updated"] = stats.Updated
	item.Evidence["catalog_sync_unchanged"] = stats.Unchanged
	item.Evidence["catalog_sync_failed"] = stats.Failed
	if len(stats.FailedOrgs) > 0 {
		item.Evidence["catalog_sync_failed_orgs"] = stats.FailedOrgs
	}
	if len(stats.RestrictedOrgs) > 0 {
		item.Evidence["catalog_sync_restricted_orgs"] = stats.RestrictedOrgs
	}
}

func sanitizeCatalogAttrString(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if maxLen <= 0 || maxLen > 253 {
		maxLen = 253
	}
	if len(s) > maxLen {
		s = agentserver.TruncateUTF8Head(s, maxLen)
	}
	if !agentserver.InventoryMetadata(s) || agentserver.CredentialScalarContainsInlineMaterial(s) {
		return ""
	}
	return s
}

func normalizeCatalogRepoName(candidates ...string) string {
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(s) > 80 {
			s = agentserver.TruncateUTF8Head(s, 80)
		}
		if catalogText(s, false) {
			return s
		}
		// Strip disallowed characters while preserving readable path segments.
		var b strings.Builder
		for _, r := range s {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
				r == ' ' || r == '.' || r == '_' || r == '-' || r == '/' || r == '(' || r == ')' {
				b.WriteRune(r)
			} else {
				b.WriteRune('-')
			}
			if b.Len() >= 80 {
				break
			}
		}
		cleaned := strings.Trim(b.String(), " ._-/")
		if catalogText(cleaned, false) {
			return cleaned
		}
	}
	return "repo-" + agentserver.RandomHex(4)
}

func buildRepoExternalID(item RepositorySyncItem, canonicalURL string) string {
	if ext := sanitizeCatalogAttrString(item.ExternalID, 160); ext != "" {
		return ext
	}
	host := ""
	if u, err := url.Parse(canonicalURL); err == nil {
		host = strings.ToLower(u.Host)
	}
	provider := strings.ToLower(strings.TrimSpace(item.Provider))
	if provider == "" {
		provider = "git"
	}
	if rid := sanitizeCatalogAttrString(item.RepoID, 128); rid != "" {
		return provider + ":" + host + ":" + rid
	}
	return ""
}

func cloneRepoCatalogRowForCompare(row catalogRow) catalogRow {
	details := make(map[string]string, 4)
	for _, k := range catalogFields["repository"] {
		details[k] = row.Details[k]
	}
	attrs := make(map[string]any, len(row.Attributes))
	for k, v := range row.Attributes {
		if k == "last_synced_at" {
			continue
		}
		attrs[k] = v
	}
	if len(attrs) == 0 {
		attrs = nil
	}
	return catalogRow{
		Name:        row.Name,
		Environment: row.Environment,
		Cluster:     row.Cluster,
		Instance:    row.Instance,
		Details:     details,
		Attributes:  attrs,
	}
}

func syncRepositoryCatalogItems(
	ctx context.Context,
	store resourceCatalogStore,
	auth TokenAuth,
	target monitorTargetRef,
	payload *RepositorySyncPayload,
) (RepositorySyncStats, error) {
	if payload == nil {
		return RepositorySyncStats{}, nil
	}
	stats := RepositorySyncStats{
		DryRun:         payload.DryRun,
		Discovered:     len(payload.Items),
		FailedOrgs:     append([]string(nil), payload.FailedOrgs...),
		RestrictedOrgs: append([]string(nil), payload.RestrictedOrgs...),
	}
	if payload.DryRun {
		return stats, nil
	}
	if store == nil {
		return stats, errors.New("asset_catalog_unavailable")
	}
	if strings.TrimSpace(auth.UserID) == "" || strings.TrimSpace(target.Cluster) == "" || strings.TrimSpace(target.Instance) == "" {
		return stats, errors.New("invalid_sync_context")
	}

	existingRows, err := store.ListCatalogRows(ctx, auth, "repository", nil)
	if err != nil {
		return stats, err
	}

	byExternalID := make(map[string]catalogRow)
	byIdentity := make(map[string]catalogRow)
	for _, row := range existingRows {
		if row.Cluster != target.Cluster || row.Instance != target.Instance {
			continue
		}
		if ext, ok := row.Attributes["external_id"].(string); ok && strings.TrimSpace(ext) != "" {
			byExternalID[strings.TrimSpace(ext)] = row
		} else if ext := strings.TrimSpace(row.Details["external_id"]); ext != "" {
			byExternalID[ext] = row
		}
		if idKey, ok := catalogIdentity(catalogRow{
			Kind:    "repository",
			Details: catalogIdentityDetails("repository", catalogStoredValuesMap(catalogStoredValues{Details: row.Details}), nil),
		}); ok {
			byIdentity[idKey] = row
		}
	}

	syncedAt := sanitizeCatalogAttrString(payload.SyncedAt, 64)
	if syncedAt == "" {
		syncedAt = time.Now().UTC().Format(time.RFC3339)
	}
	sourcePlugin := sanitizeCatalogAttrString(payload.SourcePlugin, 64)
	if sourcePlugin == "" {
		sourcePlugin = "cnb"
	}

	seenBatch := make(map[string]bool, len(payload.Items))
	for _, item := range payload.Items {
		provider := strings.TrimSpace(item.Provider)
		if provider == "" {
			provider = "CNB"
		}
		canonicalURL, urlOK := agentserver.NormalizeRepositoryURL(strings.TrimSpace(item.URL))
		if !catalogRepositoryProvider(provider) || !urlOK {
			stats.Failed++
			continue
		}
		defaultBranch := strings.TrimSpace(item.DefaultBranch)
		if defaultBranch == "" {
			defaultBranch = "main"
		}
		if !agentserver.CatalogGitBranch(defaultBranch) {
			defaultBranch = "main"
		}
		credRef := strings.TrimSpace(item.CredentialRef)
		if credRef != "" && !catalogCredRefPart.MatchString(credRef) {
			stats.Failed++
			continue
		}

		extID := buildRepoExternalID(item, canonicalURL)
		dedupeKey := extID
		if dedupeKey == "" {
			dedupeKey = canonicalURL + "|" + defaultBranch
		}
		if seenBatch[dedupeKey] {
			continue
		}
		seenBatch[dedupeKey] = true

		// Match existing row: prefer immutable external_id (handles rename/migration),
		// then fall back to canonical URL + branch identity_key.
		var (
			existing catalogRow
			matched  bool
		)
		if extID != "" {
			existing, matched = byExternalID[extID]
		}
		if !matched {
			candidateID, ok := catalogIdentity(catalogRow{
				Kind: "repository",
				Details: map[string]string{
					"provider":       provider,
					"url":            canonicalURL,
					"default_branch": defaultBranch,
					"credential_ref": credRef,
				},
			})
			if ok {
				existing, matched = byIdentity[candidateID]
			}
		}

		syncedName := normalizeCatalogRepoName(item.RepoPath, item.Name, canonicalURL)
		repoStatus := strings.ToLower(strings.TrimSpace(item.RepoStatus))
		if repoStatus != "archived" {
			repoStatus = "active"
		}

		syncAttrs := map[string]any{
			"source_plugin":  sourcePlugin,
			"repo_status":    repoStatus,
			"synced_name":    syncedName,
			"last_synced_at": syncedAt,
		}
		if extID != "" {
			syncAttrs["external_id"] = extID
		}
		if v := sanitizeCatalogAttrString(item.RepoID, 128); v != "" {
			syncAttrs["repo_id"] = v
		}
		if v := sanitizeCatalogAttrString(item.OrgSlug, 128); v != "" {
			syncAttrs["org_slug"] = v
		}
		if v := sanitizeCatalogAttrString(item.RepoPath, 160); v != "" {
			syncAttrs["repo_path"] = v
		}
		if v := sanitizeCatalogAttrString(strings.ToLower(item.Visibility), 32); v != "" {
			syncAttrs["visibility"] = v
		}
		if v := sanitizeCatalogAttrString(item.Language, 64); v != "" {
			syncAttrs["language"] = v
		}
		if v := sanitizeCatalogAttrString(item.Description, 200); v != "" {
			syncAttrs["description"] = v
		}

		if matched {
			// Protect manually configured fields: Name (if user customized it),
			// Environment, default_branch, credential_ref, and any custom Attributes.
			nextName := existing.Name
			prevSyncedName, _ := existing.Attributes["synced_name"].(string)
			if strings.TrimSpace(nextName) == "" || (prevSyncedName != "" && nextName == prevSyncedName) {
				nextName = syncedName
			}
			nextEnv := existing.Environment
			if strings.TrimSpace(nextEnv) == "" && catalogText(strings.TrimSpace(item.Environment), true) {
				nextEnv = strings.TrimSpace(item.Environment)
			}
			nextBranch := strings.TrimSpace(existing.Details["default_branch"])
			if nextBranch == "" {
				nextBranch = defaultBranch
			}
			nextCredRef := strings.TrimSpace(existing.Details["credential_ref"])
			if nextCredRef == "" {
				nextCredRef = credRef
			}
			mergedAttrs := make(map[string]any, len(existing.Attributes)+len(syncAttrs))
			for k, v := range existing.Attributes {
				mergedAttrs[k] = v
			}
			for k, v := range syncAttrs {
				mergedAttrs[k] = v
			}

			updatedRow := catalogRow{
				ID:          existing.ID,
				Kind:        "repository",
				Name:        nextName,
				Environment: nextEnv,
				Cluster:     target.Cluster,
				Instance:    target.Instance,
				Details: map[string]string{
					"provider":       provider,
					"url":            canonicalURL,
					"default_branch": nextBranch,
					"credential_ref": nextCredRef,
				},
				Attributes: mergedAttrs,
				Revision:   existing.Revision,
			}

			if reflect.DeepEqual(cloneRepoCatalogRowForCompare(existing), cloneRepoCatalogRowForCompare(updatedRow)) {
				stats.Unchanged++
				continue
			}

			stored, ok := catalogStoredValuesForWrite(updatedRow, nil)
			if !ok {
				stats.Failed++
				continue
			}
			identity, idOK := catalogIdentity(catalogRow{
				Kind:    "repository",
				Details: updatedRow.Details,
			})
			if !idOK || !catalogText(updatedRow.Name, false) || !catalogText(updatedRow.Environment, true) {
				stats.Failed++
				continue
			}
			if err := store.MutateCatalogRow(ctx, auth, "update", updatedRow, stored, identity); err != nil {
				stats.Failed++
				continue
			}
			updatedRow.Revision++
			if extID != "" {
				byExternalID[extID] = updatedRow
			}
			byIdentity[identity] = updatedRow
			stats.Updated++
			continue
		}

		// Create new repository catalog entry.
		envVal := ""
		if candEnv := strings.TrimSpace(item.Environment); candEnv != "" && catalogText(candEnv, true) {
			envVal = candEnv
		}
		newRow := catalogRow{
			ID:          agentserver.RandomHex(16),
			Kind:        "repository",
			Name:        syncedName,
			Environment: envVal,
			Cluster:     target.Cluster,
			Instance:    target.Instance,
			Details: map[string]string{
				"provider":       provider,
				"url":            canonicalURL,
				"default_branch": defaultBranch,
				"credential_ref": credRef,
			},
			Attributes: syncAttrs,
		}
		stored, ok := catalogStoredValuesForWrite(newRow, nil)
		if !ok {
			stats.Failed++
			if len(stats.Errors) < 5 {
				stats.Errors = append(stats.Errors, "invalid_stored_values:"+syncedName)
			}
			continue
		}
		identity, idOK := catalogIdentity(catalogRow{
			Kind:    "repository",
			Details: newRow.Details,
		})
		if !idOK || !catalogText(newRow.Name, false) || !catalogText(newRow.Environment, true) {
			stats.Failed++
			if len(stats.Errors) < 5 {
				stats.Errors = append(stats.Errors, "invalid_identity_or_name:"+syncedName)
			}
			continue
		}
		if err := store.MutateCatalogRow(ctx, auth, "create", newRow, stored, identity); err != nil {
			stats.Failed++
			if len(stats.Errors) < 5 {
				stats.Errors = append(stats.Errors, "mutate_create:"+agentserver.SanitizeSecretText(err.Error()))
			}
			continue
		}
		newRow.Revision = 1
		if extID != "" {
			byExternalID[extID] = newRow
		}
		byIdentity[identity] = newRow
		stats.Created++
	}
	return stats, nil
}
