package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExternalPluginCNBInstallAndSyncLifecycle(t *testing.T) {
	store, hub, mux, adminTok, userTok := newPluginTestServer(t)
	ctx := context.Background()

	// 1. Clean core has no cnb plugin.
	initRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	if initRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/plugins = %d", initRec.Code)
	}
	if strings.Contains(initRec.Body.String(), `"skill.cnb"`) {
		t.Fatalf("clean DoOps Core must not pre-install skill.cnb")
	}

	// 2. Load plugins/cnb from repo and verify non-admin cannot install system plugin.
	cnbMD, cnbFiles := loadExternalPluginFixtureFromRepo(t, "cnb")
	forbid := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
		"action": "upsert", "slug": "cnb", "scope": "system", "category": "delivery",
		"skill_md": cnbMD, "files": cnbFiles,
	}, nil)
	if forbid.Code != http.StatusForbidden {
		t.Fatalf("non-admin system plugin install = %d, want 403", forbid.Code)
	}

	// 3. Admin installs cnb plugin.
	installRec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action": "upsert", "slug": "cnb", "scope": "system", "category": "delivery",
		"skill_md": cnbMD, "files": cnbFiles,
	}, nil)
	if installRec.Code != http.StatusOK {
		t.Fatalf("install cnb plugin = %d (%s)", installRec.Code, installRec.Body.String())
	}

	// 4. Verify GET /v1/plugins + auto-registered read-only MCP server.
	afterRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	var afterState PluginStateResponse
	if err := json.Unmarshal(afterRec.Body.Bytes(), &afterState); err != nil {
		t.Fatalf("unmarshal plugins: %v", err)
	}
	var cnbView *PluginView
	for i := range afterState.Plugins {
		if afterState.Plugins[i].ID == "skill.cnb" {
			cnbView = &afterState.Plugins[i]
			break
		}
	}
	if cnbView == nil || cnbView.Builtin || !cnbView.CanDelete || cnbView.Effective {
		t.Fatalf("unexpected skill.cnb view: %+v", cnbView)
	}
	if cnbView.Manifest == nil || len(cnbView.Manifest.CatalogSchemas) != 1 || cnbView.Manifest.MCPServer == nil {
		t.Fatalf("skill.cnb manifest incomplete: %+v", cnbView.Manifest)
	}
	if !slices.Equal(cnbView.Manifest.Capabilities.CatalogOutputs, []string{"repository"}) {
		t.Fatalf("unexpected catalog_outputs: %+v", cnbView.Manifest.Capabilities.CatalogOutputs)
	}
	cnbMCP, err := store.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, "cnb")
	if err != nil || !cnbMCP.Enabled || len(cnbMCP.ApplyTools) != 0 || !slices.Equal(cnbMCP.ReadTools, []string{"org_info", "list_subgroups", "list_org_repos"}) {
		t.Fatalf("auto-registered cnb MCP mismatch: rec=%+v err=%v", cnbMCP, err)
	}

	// 5. Enable skill.cnb and seed target + org config (plugin:cnb:org).
	enRec := doPluginRequest(t, mux, http.MethodPost, "/v1/admin/plugins", adminTok, map[string]any{
		"action": "set_plugin", "plugin_id": "skill.cnb", "enabled": true, "expected_revision": 0,
	}, nil)
	if enRec.Code != http.StatusOK {
		t.Fatalf("enable skill.cnb = %d (%s)", enRec.Code, enRec.Body.String())
	}

	target := monitorTargetRef{Cluster: "zheyin", Instance: "admin"}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO agent_status(cluster,instance,status,updated_at) VALUES(?,?,?,?)`,
		target.Cluster, target.Instance, "online", time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed agent_status: %v", err)
	}

	createOrg := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, map[string]any{
		"op":          "create",
		"kind":        "plugin:cnb:org",
		"name":        "浙江音乐学院",
		"environment": "生产",
		"cluster":     target.Cluster,
		"instance":    target.Instance,
		"details": map[string]string{
			"org_slug":         "zjcm",
			"base_url":         "cnb.cool",
			"include_sub_orgs": "true",
			"include_archived": "true",
			"enabled":          "true",
		},
	}, nil)
	if createOrg.Code != http.StatusOK {
		t.Fatalf("create plugin:cnb:org = %d (%s)", createOrg.Code, createOrg.Body.String())
	}

	cnbSkill, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "cnb")
	if err != nil {
		t.Fatalf("get cnb skill: %v", err)
	}
	envMap, counts := hub.resolveSkillCatalogInputs(ctx, cnbSkill, target)
	if envMap["DOOPS_PLUGIN_CNB_ORGS"] != "zjcm" || counts["plugin_catalog_org_count"] != 1 || !strings.Contains(envMap["DOOPS_PLUGIN_CNB_ORGS_JSON"], `"org_slug":"zjcm"`) {
		t.Fatalf("cnb org catalog env mismatch: env=%v counts=%v", envMap, counts)
	}

	// 6. Probe standalone stdio MCP server via ${SKILL_DIR}.
	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)
	materializeSkillForAgentRoot(t, skillsRoot, "cnb", cnbMD, cnbFiles)
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := probeMCPServer(probeCtx, agentMCPServerEntry{
		Name:            cnbMCP.Slug,
		Transport:       cnbMCP.Transport,
		Command:         cnbMCP.Command,
		Args:            cnbMCP.Args,
		ToolTimeoutSecs: cnbMCP.ToolTimeoutSecs,
	})
	if probe.Status != "ok" || len(probe.Tools) != 3 {
		t.Fatalf("cnb stdio MCP probe failed: status=%s err=%q tools=%d", probe.Status, probe.Error, len(probe.Tools))
	}

	// 7. Sync engine: first sync, idempotent repeat, rename via external_id,
	//    manual field protection, archived status sync, dry-run, and no-delete.
	var adminUserID string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM users WHERE is_admin=1 LIMIT 1`).Scan(&adminUserID); err != nil {
		t.Fatalf("query admin user id: %v", err)
	}
	adminAuth := TokenAuth{UserID: adminUserID}

	catalogStore := resolveResourceCatalogStore(hub)
	initialPayload := &RepositorySyncPayload{
		SourcePlugin: "cnb",
		SyncedAt:     "2026-12-13T10:00:00Z",
		Items: []RepositorySyncItem{
			{
				ExternalID:    "cnb:cnb.cool:2001",
				RepoID:        "2001",
				Provider:      "CNB",
				URL:           "https://cnb.cool/zjcm/security/skill",
				DefaultBranch: "main",
				CredentialRef: "git-cnb",
				OrgSlug:       "zjcm",
				RepoPath:      "zjcm/security/skill",
				RepoStatus:    "active",
				Visibility:    "private",
				Language:      "Shell",
			},
			{
				ExternalID:    "cnb:cnb.cool:2002",
				RepoID:        "2002",
				Provider:      "CNB",
				URL:           "https://cnb.cool/zjcm/qsdz/skill",
				DefaultBranch: "main",
				OrgSlug:       "zjcm",
				RepoPath:      "zjcm/qsdz/skill",
				RepoStatus:    "active",
				Visibility:    "private",
				Language:      "Go",
			},
		},
	}

	// Dry-run must not mutate inventory_resource_catalog.
	dryPayload := *initialPayload
	dryPayload.DryRun = true
	dryStats, err := syncRepositoryCatalogItems(ctx, catalogStore, adminAuth, target, &dryPayload)
	if err != nil || !dryStats.DryRun || dryStats.Created != 0 {
		t.Fatalf("dry run unexpected: stats=%+v err=%v", dryStats, err)
	}
	rowsAfterDry, _ := catalogStore.ListCatalogRows(ctx, adminAuth, "repository", nil)
	if len(rowsAfterDry) != 0 {
		t.Fatalf("dry run mutated catalog: %d rows", len(rowsAfterDry))
	}

	// First real sync creates 2 repos.
	s1, err := syncRepositoryCatalogItems(ctx, catalogStore, adminAuth, target, initialPayload)
	if err != nil || s1.Created != 2 || s1.Updated != 0 || s1.Unchanged != 0 || s1.Failed != 0 {
		t.Fatalf("first sync unexpected: stats=%+v err=%v", s1, err)
	}

	// Second sync with same data (even with new SyncedAt) must be idempotent!
	repeatPayload := *initialPayload
	repeatPayload.SyncedAt = "2026-12-13T11:00:00Z"
	s2, err := syncRepositoryCatalogItems(ctx, catalogStore, adminAuth, target, &repeatPayload)
	if err != nil || s2.Created != 0 || s2.Updated != 0 || s2.Unchanged != 2 || s2.Failed != 0 {
		t.Fatalf("repeat sync not idempotent: stats=%+v err=%v", s2, err)
	}

	// Simulate manual edits on repo 2001 (custom name, environment, default_branch, credential_ref).
	rows, err := catalogStore.ListCatalogRows(ctx, adminAuth, "repository", nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("list repository rows = %d, err=%v", len(rows), err)
	}
	var row2001 catalogRow
	for _, r := range rows {
		if r.Attributes["repo_id"] == "2001" {
			row2001 = r
			break
		}
	}
	if row2001.ID == "" || row2001.Revision != 1 {
		t.Fatalf("expected repo 2001 at revision 1, got %+v", row2001)
	}
	row2001.Name = "自定义安全技能库"
	row2001.Environment = "生产"
	row2001.Details["default_branch"] = "release"
	row2001.Details["credential_ref"] = "manual-git-cred"
	storedManual, ok := catalogStoredValuesForWrite(row2001, nil)
	if !ok {
		t.Fatal("manual update catalogStoredValuesForWrite failed")
	}
	idKeyManual, _ := catalogIdentity(catalogRow{Kind: "repository", Details: row2001.Details})
	if err := catalogStore.MutateCatalogRow(ctx, adminAuth, "update", row2001, storedManual, idKeyManual); err != nil {
		t.Fatalf("manual update failed: %v", err)
	}

	// Third sync: repo 2001 was renamed/migrated on CNB and archived; repo 2002 is omitted (must NOT be deleted!).
	thirdPayload := &RepositorySyncPayload{
		SourcePlugin: "cnb",
		SyncedAt:     "2026-12-13T12:00:00Z",
		Items: []RepositorySyncItem{
			{
				ExternalID:    "cnb:cnb.cool:2001",
				RepoID:        "2001",
				Provider:      "CNB",
				URL:           "https://cnb.cool/zjcm/security/skill-v2",
				DefaultBranch: "main",
				CredentialRef: "git-cnb",
				OrgSlug:       "zjcm",
				RepoPath:      "zjcm/security/skill-v2",
				RepoStatus:    "archived",
				Visibility:    "private",
				Language:      "Shell",
			},
		},
	}
	s3, err := syncRepositoryCatalogItems(ctx, catalogStore, adminAuth, target, thirdPayload)
	if err != nil || s3.Created != 0 || s3.Updated != 1 || s3.Failed != 0 {
		t.Fatalf("third sync unexpected: stats=%+v err=%v", s3, err)
	}

	rowsAfter3, err := catalogStore.ListCatalogRows(ctx, adminAuth, "repository", nil)
	if err != nil || len(rowsAfter3) != 2 {
		t.Fatalf("missing repo must NOT be deleted: got %d rows, err=%v", len(rowsAfter3), err)
	}
	var updated2001 catalogRow
	for _, r := range rowsAfter3 {
		if r.Attributes["repo_id"] == "2001" {
			updated2001 = r
			break
		}
	}
	if updated2001.Name != "自定义安全技能库" || updated2001.Environment != "生产" ||
		updated2001.Details["default_branch"] != "release" || updated2001.Details["credential_ref"] != "manual-git-cred" {
		t.Fatalf("manual fields overwritten on sync: %+v", updated2001)
	}
	if updated2001.Details["url"] != "https://cnb.cool/zjcm/security/skill-v2" || updated2001.Attributes["repo_status"] != "archived" {
		t.Fatalf("rename/archive not synced: %+v", updated2001)
	}

	// 8. Test trailer stripping + ingestSkillCatalogOutputs end-to-end.
	rawTrailerJSON, _ := json.Marshal(thirdPayload)
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(rawTrailerJSON)
	_ = gz.Close()
	rawOut := "## CNB\n```json\n{\"status\":\"pass\",\"summary\":\"ok\"}\n```\n" +
		catalogSyncGZPrefix + base64.StdEncoding.EncodeToString(gzBuf.Bytes()) + catalogSyncGZSuffix + "\n"
	cleaned, parsedTrailer := cleanCatalogSyncSidecars(rawOut)
	if strings.Contains(cleaned, catalogSyncGZPrefix) || parsedTrailer == nil || len(parsedTrailer.Items) != 1 {
		t.Fatalf("cleanCatalogSyncSidecars failed: cleaned=%q trailer=%+v", cleaned, parsedTrailer)
	}
	item := monitorRunItemRecord{Evidence: map[string]any{}}
	ingestSkillCatalogOutputs(ctx, hub, adminAuth, cnbSkill, target, "run_test_1", parsedTrailer, &item)
	if item.Evidence["catalog_sync_unchanged"] != 1 {
		t.Fatalf("expected catalog_sync_unchanged=1 in evidence, got %+v", item.Evidence)
	}
}
