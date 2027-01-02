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
)

func boolPtr(v bool) *bool { return &v }

func encodeCatalogSyncSidecar(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal sidecar: %v", err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatalf("gzip sidecar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return catalogSyncGZPrefix + base64.StdEncoding.EncodeToString(buf.Bytes()) + catalogSyncGZSuffix
}

func TestWebsiteCatalogOutputPluginManifestValidation(t *testing.T) {
	validManifest := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.test-proxy
  name: 反向代理同步
  description: 发现并同步反代网站资产
  category: security
capabilities:
  target_modes:
    - kubernetes
    - linux
  catalog_outputs:
    - website
`
	m, _, err := parseSkillUIManifestYAML("test-proxy", validManifest)
	if err != nil {
		t.Fatalf("expected catalog_outputs=[website] to pass validation, got err=%v", err)
	}
	if !slices.Equal(m.Capabilities.CatalogOutputs, []string{"website"}) {
		t.Fatalf("unexpected catalog_outputs: %+v", m.Capabilities.CatalogOutputs)
	}

	invalidManifest := strings.Replace(validManifest, "- website", "- unknown_kind", 1)
	if _, _, err := parseSkillUIManifestYAML("test-proxy", invalidManifest); err == nil {
		t.Fatalf("expected unknown catalog_outputs entry to fail validation")
	}
}

func TestWebsiteCatalogSyncLifecycleAndGuardrails(t *testing.T) {
	store, hub, mux, adminTok, userTok := newPluginTestServer(t)
	ctx := context.Background()

	target := monitorTargetRef{Cluster: "prod-cluster", Instance: "admin"}
	otherTarget := monitorTargetRef{Cluster: "edge-cluster", Instance: "node-01"}
	for _, tgt := range []monitorTargetRef{target, otherTarget} {
		if err := store.MarkAgentOnline(AgentStatus{Cluster: tgt.Cluster, Instance: tgt.Instance}); err != nil {
			t.Fatalf("seed agent_status %v: %v", tgt, err)
		}
	}

	adminAuth, err := store.VerifyUserToken(adminTok)
	if err != nil {
		t.Fatalf("verify admin token: %v", err)
	}
	userAuth, err := store.VerifyUserToken(userTok)
	if err != nil {
		t.Fatalf("verify user token: %v", err)
	}

	// Install a system plugin declaring capabilities.catalog_outputs: [website].
	skillMD := "---\nname: test-proxy-sync\ndescription: Website sync test plugin\n---\n# Test\n"
	pluginYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.test-proxy-sync
  name: 反代资产同步
  description: 同步反代网站至 BusinessSystem
  category: security
capabilities:
  target_modes:
    - linux
    - kubernetes
  catalog_outputs:
    - website
`
	installRec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action":   "upsert",
		"slug":     "test-proxy-sync",
		"scope":    "system",
		"category": "security",
		"skill_md": skillMD,
		"files":    []map[string]string{{"path": "plugin.yaml", "content": pluginYAML}},
	}, nil)
	if installRec.Code != http.StatusOK {
		t.Fatalf("install plugin = %d (%s)", installRec.Code, installRec.Body.String())
	}
	sk, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "test-proxy-sync")
	if err != nil {
		t.Fatalf("get platform skill: %v", err)
	}

	bizStore := resolveBusinessInventoryStore(hub)

	// Pre-seed a manually maintained BusinessSystem (sys-secops) with a deployment
	// bound to otherTarget (edge-cluster/node-01) to verify zero duplication and
	// preservation of deployments/verified_at/owner/target binding.
	_, err = bizStore.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "sys-secops",
			Name:    "安全运营指挥看板",
			Owner:   "安全部",
			Active:  boolPtr(true),
			Deployments: []inventoryBusinessDeployment{{
				Cluster:     otherTarget.Cluster,
				Instance:    otherTarget.Instance,
				Namespace:   "secops",
				Application: "secops",
			}},
			Websites: []inventoryBusinessWebsite{{
				Name:        "安全运营指挥看板",
				Environment: "外网可见",
				Scheme:      "https",
				Domain:      "secops.example.org",
				Path:        "/",
				Cluster:     otherTarget.Cluster,
				Instance:    otherTarget.Instance,
				Tags:        []string{"核心业务"},
			}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed sys-secops: %v", err)
	}

	// Pre-seed an older reverse-proxy site that will later disappear from authoritative sync (stale check).
	_, err = bizStore.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "site-legacy.example.org",
			Name:    "已下线旧站",
			Owner:   "平台中心",
			Active:  boolPtr(true),
			Websites: []inventoryBusinessWebsite{{
				Name:        "已下线旧站",
				Environment: "仅内网访问",
				Scheme:      "https",
				Domain:      "legacy.example.org",
				Path:        "/",
				Cluster:     target.Cluster,
				Instance:    target.Instance,
				Tags:        []string{"反代"},
			}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed site-legacy: %v", err)
	}

	// 1. Dry-run must not mutate BusinessSystem records.
	dryPayload := &WebsiteSyncPayload{
		Kind:               "website",
		SourcePlugin:       "test-proxy-sync",
		DryRun:             true,
		AuthoritativeScope: true,
		ScopeTag:           "反代",
		Items: []WebsiteSyncItem{
			{Name: "门户应用", Owner: "网站", URL: "https://app-web.example.org/", Environment: "外网直接可见", Active: boolPtr(true), Tags: []string{"反代"}},
		},
	}
	dryStats, err := syncWebsiteCatalogItems(ctx, bizStore, adminAuth, target, dryPayload)
	if err != nil || !dryStats.DryRun || dryStats.Created != 1 || len(dryStats.StaleURLs) != 1 || dryStats.StaleURLs[0] != "https://legacy.example.org/" {
		t.Fatalf("dry-run unexpected: stats=%+v err=%v", dryStats, err)
	}
	systemsAfterDry, _ := bizStore.ListBusinessInventory(ctx, adminAuth)
	if len(systemsAfterDry) != 2 {
		t.Fatalf("dry-run mutated inventory: got %d systems", len(systemsAfterDry))
	}

	// 2. Non-admin caller must fail closed with 403 and zero mutations.
	nonAdminItem := monitorRunItemRecord{Evidence: map[string]any{}}
	nonAdminPayload := &WebsiteSyncPayload{
		Kind:         "website",
		SourcePlugin: "test-proxy-sync",
		Items:        []WebsiteSyncItem{{Name: "越权站点", URL: "https://forbid.example.org/", Active: boolPtr(true)}},
	}
	ingestWebsiteCatalogOutput(ctx, hub, userAuth, sk, target, "run_nonadmin", nonAdminPayload, &nonAdminItem)
	if !strings.Contains(stringFromAny(nonAdminItem.Evidence["website_sync_error"]), "platform administrator required") {
		t.Fatalf("expected non-admin sync to fail closed with forbidden, got evidence=%+v", nonAdminItem.Evidence)
	}

	// 3. End-to-end sidecar extraction + ingest with admin auth:
	//    - matches existing sys-secops by canonical URL (preserves deployments, owner, otherTarget binding, custom tag)
	//    - creates new active site (app-web) & disabled site (app-admin with bind_target=false)
	//    - rejects invalid/secret-containing URL without aborting valid items
	//    - detects stale site-legacy.example.org WITHOUT deleting it!
	realPayload := &WebsiteSyncPayload{
		Kind:               "website",
		SourcePlugin:       "test-proxy-sync",
		DefaultOwner:       "平台中心",
		AuthoritativeScope: true,
		ScopeTag:           "反代",
		Items: []WebsiteSyncItem{
			{
				Name:        "安全数据看板",
				Owner:       "运维组",
				URL:         "https://secops.example.org/",
				Environment: "仅内网访问",
				Active:      boolPtr(true),
				Tags:        []string{"反代", "信息系统"},
			},
			{
				Name:        "门户应用",
				Owner:       "网站",
				URL:         "https://app-web.example.org/",
				Environment: "外网直接可见",
				Active:      boolPtr(true),
				Tags:        []string{"反代", "网站"},
			},
			{
				Name:        "app-admin",
				Owner:       "平台中心",
				URL:         "https://app-admin.example.org/",
				Environment: "仅内网访问-已关闭",
				Active:      boolPtr(false),
				BindTarget:  boolPtr(false),
				Tags:        []string{"反代"},
			},
			{
				Name: "bad-url",
				URL:  "https://user:pass@bad.example.org/",
			},
		},
	}

	rawOut := "## 反代巡检\n```json\n{\"status\":\"pass\",\"summary\":\"ok\"}\n```\n" + encodeCatalogSyncSidecar(t, realPayload) + "\n"
	cleaned, rawPayloads := cleanCatalogSyncSidecarsRaw(rawOut)
	if strings.Contains(cleaned, catalogSyncGZPrefix) || len(rawPayloads) != 1 {
		t.Fatalf("sidecar stripping failed: cleaned=%q payloads=%d", cleaned, len(rawPayloads))
	}

	item := monitorRunItemRecord{Evidence: map[string]any{}}
	ingestSkillCatalogOutputsRaw(ctx, hub, adminAuth, sk, target, "run_sync_1", rawPayloads, &item)
	if item.Evidence["website_sync_created"] != 2 || item.Evidence["website_sync_updated"] != 1 || item.Evidence["website_sync_failed"] != 1 || item.Evidence["website_sync_stale"] != 1 {
		t.Fatalf("unexpected sync evidence: %+v", item.Evidence)
	}

	// Verify checks contain both sync summary and stale warning.
	hasSyncCheck, hasStaleCheck := false, false
	for _, c := range item.Checks {
		if c.ID == "catalog.website.sync" {
			hasSyncCheck = true
		}
		if c.ID == "catalog.website.stale" && c.Status == "warning" {
			hasStaleCheck = true
		}
	}
	if !hasSyncCheck || !hasStaleCheck {
		t.Fatalf("expected sync and stale checks, got %+v", item.Checks)
	}

	// Inspect persisted BusinessSystem state.
	systems, err := bizStore.ListBusinessInventory(ctx, adminAuth)
	if err != nil {
		t.Fatalf("list business inventory: %v", err)
	}
	byID := map[string]inventoryBusinessSystem{}
	for _, s := range systems {
		byID[s.AssetID] = s
	}
	if len(byID) != 4 {
		t.Fatalf("expected 4 systems (sys-secops, site-legacy, site-app-web, site-app-admin), got %d: %v", len(byID), byID)
	}
	// sys-secops: matched existing (no duplicate site-secops), preserved Owner/Deployments/VerifiedAt/otherTarget/custom tag, updated Environment & merged tags.
	secops := byID["sys-secops"]
	if secops.Owner != "安全部" || len(secops.Deployments) != 1 || secops.Deployments[0].VerifiedAt == "" ||
		secops.Websites[0].Cluster != otherTarget.Cluster || secops.Websites[0].Instance != otherTarget.Instance ||
		secops.Websites[0].Environment != "仅内网访问" || !slices.Contains(secops.Websites[0].Tags, "核心业务") || !slices.Contains(secops.Websites[0].Tags, "反代") {
		t.Fatalf("sys-secops invariants violated: %+v", secops)
	}
	// app-web: created active & bound to target.
	appWeb := byID["site-app-web.example.org"]
	if !appWeb.Active || len(appWeb.Websites) != 1 || appWeb.Websites[0].Cluster != target.Cluster || appWeb.Websites[0].Instance != target.Instance {
		t.Fatalf("site-app-web unexpected: %+v", appWeb)
	}
	// app-admin: created disabled & unbound so inspect-app-web won't false-alert.
	appAdmin := byID["site-app-admin.example.org"]
	if appAdmin.Active || len(appAdmin.Websites) != 1 || appAdmin.Websites[0].Cluster != "" || appAdmin.Websites[0].Instance != "" {
		t.Fatalf("site-app-admin unexpected: %+v", appAdmin)
	}
	// site-legacy: MUST NOT be deleted!
	if _, ok := byID["site-legacy.example.org"]; !ok {
		t.Fatalf("stale site-legacy was unexpectedly deleted")
	}

	// 4. Repeat sync must be 100% idempotent (0 created, 0 updated, 3 unchanged, revisions unchanged).
	itemRepeat := monitorRunItemRecord{Evidence: map[string]any{}}
	ingestSkillCatalogOutputsRaw(ctx, hub, adminAuth, sk, target, "run_sync_2", rawPayloads, &itemRepeat)
	if itemRepeat.Evidence["website_sync_created"] != 0 || itemRepeat.Evidence["website_sync_updated"] != 0 || itemRepeat.Evidence["website_sync_unchanged"] != 3 {
		t.Fatalf("repeat sync not idempotent: %+v", itemRepeat.Evidence)
	}

	// 5. Flip app-web to disabled (active=false, bind_target=false) -> updates single-site system cleanly.
	disablePayload := &WebsiteSyncPayload{
		Kind:         "website",
		SourcePlugin: "test-proxy-sync",
		Items: []WebsiteSyncItem{{
			Name:        "门户应用",
			URL:         "https://app-web.example.org/",
			Environment: "已停用",
			Active:      boolPtr(false),
			BindTarget:  boolPtr(false),
			Tags:        []string{"反代"},
		}},
	}
	disStats, err := syncWebsiteCatalogItems(ctx, bizStore, adminAuth, target, disablePayload)
	if err != nil || disStats.Updated != 1 || disStats.Failed != 0 {
		t.Fatalf("disable sync unexpected: stats=%+v err=%v", disStats, err)
	}
	systemsAfterDis, _ := bizStore.ListBusinessInventory(ctx, adminAuth)
	for _, s := range systemsAfterDis {
		if s.AssetID == "site-app-web.example.org" {
			if s.Active || s.Websites[0].Cluster != "" || s.Websites[0].Environment != "已停用" {
				t.Fatalf("expected disabled unbound app-web, got %+v", s)
			}
		}
	}
}

func stringFromAny(v any) string {
	s, _ := v.(string)
	return s
}

type fakeBusinessInventoryStore struct {
	systems map[string]inventoryBusinessSystem
	admins  map[string]bool
	writes  int
}

func newFakeBusinessInventoryStore(adminUserIDs ...string) *fakeBusinessInventoryStore {
	admins := map[string]bool{"system": true}
	for _, u := range adminUserIDs {
		admins[u] = true
	}
	return &fakeBusinessInventoryStore{
		systems: map[string]inventoryBusinessSystem{},
		admins:  admins,
	}
}

func (f *fakeBusinessInventoryStore) ListBusinessInventory(_ context.Context, _ TokenAuth) ([]inventoryBusinessSystem, error) {
	out := make([]inventoryBusinessSystem, 0, len(f.systems))
	for _, s := range f.systems {
		cp := s
		cp.Deployments = append([]inventoryBusinessDeployment(nil), s.Deployments...)
		cp.Websites = append([]inventoryBusinessWebsite(nil), s.Websites...)
		out = append(out, cp)
	}
	return out, nil
}

func (f *fakeBusinessInventoryStore) PostBusinessInventory(_ context.Context, auth TokenAuth, req businessInventoryRequest, parseErr error) (any, error) {
	if !f.admins[auth.UserID] {
		return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
	}
	if parseErr != nil {
		return nil, parseErr
	}
	in := *req.System
	if err := in.validateAndNormalize(); err != nil {
		return nil, err
	}
	cur, exists := f.systems[in.AssetID]
	switch req.Action {
	case "create":
		if exists {
			return nil, machineInventoryProblem{409, "asset_id_exists", "exists"}
		}
		deps := append([]inventoryBusinessDeployment(nil), in.Deployments...)
		for i := range deps {
			deps[i].VerifiedAt = "2026-12-31T08:00:00Z"
		}
		f.systems[in.AssetID] = inventoryBusinessSystem{
			AssetID:     in.AssetID,
			Name:        in.Name,
			Owner:       in.Owner,
			Active:      *in.Active,
			Revision:    1,
			Deployments: deps,
			Websites:    append([]inventoryBusinessWebsite(nil), in.Websites...),
		}
		f.writes++
		return map[string]any{"asset_id": in.AssetID, "revision": int64(1)}, nil
	case "update":
		if !exists {
			return nil, machineInventoryProblem{404, "system_not_found", "not found"}
		}
		if req.ExpectedRevision == nil || *req.ExpectedRevision != cur.Revision {
			return nil, machineInventoryProblem{409, "revision_conflict", "conflict"}
		}
		deps := cur.Deployments
		if in.Deployments != nil {
			deps = append([]inventoryBusinessDeployment(nil), in.Deployments...)
		}
		f.systems[in.AssetID] = inventoryBusinessSystem{
			AssetID:     in.AssetID,
			Name:        in.Name,
			Owner:       in.Owner,
			Active:      *in.Active,
			Revision:    cur.Revision + 1,
			Deployments: deps,
			Websites:    append([]inventoryBusinessWebsite(nil), in.Websites...),
		}
		f.writes++
		return map[string]any{"asset_id": in.AssetID, "revision": cur.Revision + 1}, nil
	default:
		return nil, machineBadRequest("invalid_action", "unsupported")
	}
}

func TestWebsiteCatalogSyncBehavior(t *testing.T) {
	ctx := context.Background()
	adminAuth := TokenAuth{UserID: "usr_admin"}
	userAuth := TokenAuth{UserID: "usr_member"}
	target := monitorTargetRef{Cluster: "prod-cluster", Instance: "admin"}
	otherTarget := monitorTargetRef{Cluster: "edge-cluster", Instance: "node-01"}

	fakeStore := newFakeBusinessInventoryStore(adminAuth.UserID)

	// Seed manually managed sys-secops (with deployment + otherTarget) and a multi-site system + stale site.
	_, err := fakeStore.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "sys-secops",
			Name:    "安全运营指挥看板",
			Owner:   "安全部",
			Active:  boolPtr(true),
			Deployments: []inventoryBusinessDeployment{{
				Cluster: otherTarget.Cluster, Instance: otherTarget.Instance,
				Namespace: "secops", Application: "secops",
			}},
			Websites: []inventoryBusinessWebsite{{
				Name: "安全运营指挥看板", Environment: "外网可见",
				Scheme: "https", Domain: "secops.example.org", Path: "/",
				Cluster: otherTarget.Cluster, Instance: otherTarget.Instance,
				Tags: []string{"核心业务"},
			}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed sys-secops: %v", err)
	}
	_, err = fakeStore.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "sys-portal-suite",
			Name:    "融合门户套件",
			Owner:   "平台中心",
			Active:  boolPtr(true),
			Websites: []inventoryBusinessWebsite{
				{Name: "门户主站", Scheme: "https", Domain: "portal.example.org", Path: "/", Cluster: target.Cluster, Instance: target.Instance, Tags: []string{"反代"}},
				{Name: "门户管理", Scheme: "https", Domain: "portal-admin.example.org", Path: "/", Cluster: target.Cluster, Instance: target.Instance, Tags: []string{"反代"}},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed sys-portal-suite: %v", err)
	}
	_, err = fakeStore.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "site-relay.example.org",
			Name:    "中转站",
			Owner:   "平台中心",
			Active:  boolPtr(true),
			Websites: []inventoryBusinessWebsite{{
				Name: "中转站", Environment: "仅内网访问",
				Scheme: "https", Domain: "relay.example.org", Path: "/",
				Cluster: target.Cluster, Instance: target.Instance,
				Tags: []string{"反代"},
			}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed site-relay: %v", err)
	}
	writesBefore := fakeStore.writes

	// 1. Dual sidecar decoding: repository + website payloads coexist without clobbering each other.
	repoSidecar := encodeCatalogSyncSidecar(t, RepositorySyncPayload{
		SourcePlugin: "cnb",
		Items:        []RepositorySyncItem{{Provider: "CNB", URL: "https://cnb.cool/example-org/secops/app"}},
	})
	webPayload := WebsiteSyncPayload{
		Kind:               "website",
		SourcePlugin:       "test-reverse-proxy",
		DefaultOwner:       "平台中心",
		AuthoritativeScope: true,
		ScopeTag:           "反代",
		Items: []WebsiteSyncItem{
			{Name: "安全数据看板", Owner: "运维组", URL: "https://secops.example.org/", Environment: "仅内网访问", Active: boolPtr(true), Tags: []string{"反代", "信息系统"}},
			{Name: "门户主站", Owner: "平台中心", URL: "https://portal.example.org/", Environment: "外网直接可见", Active: boolPtr(true), Tags: []string{"反代"}},
			{Name: "门户管理", Owner: "平台中心", URL: "https://portal-admin.example.org/", Environment: "已停用", Active: boolPtr(false), BindTarget: boolPtr(false), Tags: []string{"反代"}},
			{Name: "门户应用", Owner: "网站", URL: "https://app-web.example.org/", Environment: "外网直接可见", Active: boolPtr(true), Tags: []string{"反代", "网站"}},
			{Name: "app-admin", Owner: "平台中心", URL: "https://app-admin.example.org/", Environment: "仅内网访问-已关闭", Active: boolPtr(false), BindTarget: boolPtr(false), Tags: []string{"反代"}},
			{Name: "bad-secret-url", URL: "https://admin:SecretPass123@evil.example.org/"},
			{Name: "non-standard-port", URL: "https://bad.example.org:9443/"},
		},
	}
	webSidecar := encodeCatalogSyncSidecar(t, webPayload)
	cleaned, rawPayloads := cleanCatalogSyncSidecarsRaw("## Report\n" + repoSidecar + "\n" + webSidecar + "\n")
	if strings.Contains(cleaned, catalogSyncGZPrefix) || len(rawPayloads) != 2 {
		t.Fatalf("dual sidecar strip failed: cleaned=%q len=%d", cleaned, len(rawPayloads))
	}
	var decodedWeb *WebsiteSyncPayload
	var decodedRepo *RepositorySyncPayload
	for _, raw := range rawPayloads {
		if p := decodeWebsiteSyncPayload(raw); p != nil {
			decodedWeb = p
		}
		if p := decodeRepositorySyncPayload(raw); p != nil {
			decodedRepo = p
		}
	}
	if decodedWeb == nil || len(decodedWeb.Items) != 7 || decodedRepo == nil || len(decodedRepo.Items) != 1 {
		t.Fatalf("dual sidecar decode mismatch: web=%+v repo=%+v", decodedWeb, decodedRepo)
	}

	// 2. Dry-run executes zero writes and still calculates created/updated/stale preview.
	dryCopy := *decodedWeb
	dryCopy.DryRun = true
	dryStats, err := syncWebsiteCatalogItems(ctx, fakeStore, adminAuth, target, &dryCopy)
	if err != nil || fakeStore.writes != writesBefore || dryStats.Created != 2 || dryStats.Updated != 3 || dryStats.Failed != 2 {
		t.Fatalf("dry-run mismatch: stats=%+v err=%v writes=%d/%d", dryStats, err, fakeStore.writes, writesBefore)
	}
	if !slices.Equal(dryStats.StaleURLs, []string{"https://relay.example.org/"}) {
		t.Fatalf("dry-run stale mismatch: %+v", dryStats.StaleURLs)
	}

	// 3. Non-admin fails closed with 403 and zero writes.
	_, err = syncWebsiteCatalogItems(ctx, fakeStore, userAuth, target, decodedWeb)
	if err == nil || !strings.Contains(err.Error(), "platform administrator required") || fakeStore.writes != writesBefore {
		t.Fatalf("non-admin must fail closed: err=%v writes=%d/%d", err, fakeStore.writes, writesBefore)
	}

	// 4. Admin sync applies idempotently with all safety invariants.
	s1, err := syncWebsiteCatalogItems(ctx, fakeStore, adminAuth, target, decodedWeb)
	if err != nil || s1.Created != 2 || s1.Updated != 3 || s1.Failed != 2 || !slices.Equal(s1.StaleURLs, []string{"https://relay.example.org/"}) {
		t.Fatalf("admin sync unexpected: stats=%+v err=%v", s1, err)
	}
	// sys-secops preserved Owner, Deployments+VerifiedAt, otherTarget binding, and merged tags without creating duplicate site-secops.
	if _, dup := fakeStore.systems["site-secops.example.org"]; dup {
		t.Fatalf("must not create duplicate site-secops when sys-secops already owns https://secops.example.org/")
	}
	secops := fakeStore.systems["sys-secops"]
	if secops.Owner != "安全部" || len(secops.Deployments) != 1 || secops.Deployments[0].VerifiedAt == "" ||
		secops.Websites[0].Cluster != otherTarget.Cluster || secops.Websites[0].Environment != "仅内网访问" ||
		!slices.Contains(secops.Websites[0].Tags, "核心业务") || !slices.Contains(secops.Websites[0].Tags, "反代") {
		t.Fatalf("sys-secops invariants violated: %+v", secops)
	}
	// Multi-site sys-portal-suite stays Active=true even when one of its sites is disabled, while disabled site detaches target.
	portal := fakeStore.systems["sys-portal-suite"]
	if !portal.Active || portal.Websites[0].Cluster != target.Cluster || portal.Websites[1].Cluster != "" {
		t.Fatalf("multi-site system invariants violated: %+v", portal)
	}
	// Single-site disabled app-admin created Active=false and unbound.
	appAdmin := fakeStore.systems["site-app-admin.example.org"]
	if appAdmin.Active || appAdmin.Websites[0].Cluster != "" {
		t.Fatalf("disabled single-site system mismatch: %+v", appAdmin)
	}
	// Stale site-relay MUST NOT be deleted.
	if _, ok := fakeStore.systems["site-relay.example.org"]; !ok {
		t.Fatalf("stale site-relay was deleted; sync must be non-destructive")
	}

	// 5. Repeat sync is 100% idempotent (0 writes, 5 unchanged, 2 rejected invalid URLs).
	writesAfterFirst := fakeStore.writes
	s2, err := syncWebsiteCatalogItems(ctx, fakeStore, adminAuth, target, decodedWeb)
	if err != nil || s2.Created != 0 || s2.Updated != 0 || s2.Unchanged != 5 || s2.Failed != 2 || fakeStore.writes != writesAfterFirst {
		t.Fatalf("repeat sync not idempotent: stats=%+v err=%v writes=%d/%d", s2, err, fakeStore.writes, writesAfterFirst)
	}
}
