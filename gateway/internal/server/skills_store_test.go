package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoSkillsStoreFailClosedWhenUninitialized(t *testing.T) {
	var nilStore *MongoGatewayStore
	ctx := context.Background()
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}

	if _, ok := nilStore.LookupUserNameByID(ctx, "usr_admin"); ok {
		t.Fatal("nil MongoGatewayStore LookupUserNameByID must return false")
	}
	if _, err := nilStore.ListMonitorSchedules(ctx); err == nil {
		t.Fatal("nil MongoGatewayStore ListMonitorSchedules must fail closed")
	}
	if _, err := nilStore.ListPlatformMCPServers(ctx, auth); err == nil {
		t.Fatal("nil MongoGatewayStore ListPlatformMCPServers must fail closed")
	}
	if _, err := nilStore.GetPlatformMCPServer(ctx, auth, "mcp-1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetPlatformMCPServer must fail closed")
	}
	if _, err := nilStore.UpsertPlatformMCPServer(ctx, platformMCPServerRecord{Slug: "mcp-1"}); err == nil {
		t.Fatal("nil MongoGatewayStore UpsertPlatformMCPServer must fail closed")
	}
	if err := nilStore.TogglePlatformMCPServer(ctx, "mcp-1", true); err == nil {
		t.Fatal("nil MongoGatewayStore TogglePlatformMCPServer must fail closed")
	}
	if err := nilStore.DeletePlatformMCPServer(ctx, "mcp-1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeletePlatformMCPServer must fail closed")
	}
	if _, err := nilStore.ListPlatformSkills(ctx, auth, "", "", false); err == nil {
		t.Fatal("nil MongoGatewayStore ListPlatformSkills must fail closed")
	}
	if _, err := nilStore.GetPlatformSkill(ctx, auth, "sk-1"); err == nil {
		t.Fatal("nil MongoGatewayStore GetPlatformSkill must fail closed")
	}
	if _, err := nilStore.UpsertPlatformSkill(ctx, platformSkillRecord{Slug: "sk-1"}); err == nil {
		t.Fatal("nil MongoGatewayStore UpsertPlatformSkill must fail closed")
	}
	if err := nilStore.TogglePlatformSkill(ctx, "sk-1", true); err == nil {
		t.Fatal("nil MongoGatewayStore TogglePlatformSkill must fail closed")
	}
	if err := nilStore.DeletePlatformSkill(ctx, "sk-1"); err == nil {
		t.Fatal("nil MongoGatewayStore DeletePlatformSkill must fail closed")
	}
	if _, _, err := nilStore.GetSkillTargetPolicy(ctx, "sk-1", "custom"); err == nil {
		t.Fatal("nil MongoGatewayStore GetSkillTargetPolicy must fail closed")
	}
	if _, err := nilStore.SkillAllowedOnTarget(ctx, platformSkillRecord{Slug: "sk-1", Scope: "custom"}, "prod-east", "edge-a"); err == nil {
		t.Fatal("nil MongoGatewayStore SkillAllowedOnTarget must fail closed")
	}
	if err := nilStore.SetSkillTargetPolicy(ctx, "sk-1", skillTargetModeAll, nil, "usr_admin"); err == nil {
		t.Fatal("nil MongoGatewayStore SetSkillTargetPolicy must fail closed")
	}
	if _, _, err := nilStore.ListAgentReconcileSkills(ctx, "prod-east", "edge-a"); err == nil {
		t.Fatal("nil MongoGatewayStore ListAgentReconcileSkills must fail closed")
	}
	if _, _, err := nilStore.GetPluginConfig(ctx); err == nil {
		t.Fatal("nil MongoGatewayStore GetPluginConfig must fail closed")
	}
	if _, err := nilStore.MutatePluginConfig(ctx, pluginMutationParams{Action: "reset"}); err == nil {
		t.Fatal("nil MongoGatewayStore MutatePluginConfig must fail closed")
	}
	if _, _, err := nilStore.SetPlatformSharedModel("cred_1", "usr_admin"); err == nil {
		t.Fatal("nil MongoGatewayStore SetPlatformSharedModel must fail closed")
	}
	if _, err := nilStore.TargetUsesPlatformModel("prod-east", "edge-a"); err == nil {
		t.Fatal("nil MongoGatewayStore TargetUsesPlatformModel must fail closed")
	}
	if _, err := nilStore.ListTargetModelPolicies(); err == nil {
		t.Fatal("nil MongoGatewayStore ListTargetModelPolicies must fail closed")
	}
	if err := nilStore.SetTargetUsePlatformModel("prod-east", "edge-a", false, "usr_admin"); err == nil {
		t.Fatal("nil MongoGatewayStore SetTargetUsePlatformModel must fail closed")
	}
	if _, err := nilStore.ResolveEffectiveModelProvider("usr_admin", "prod-east", "edge-a"); err == nil {
		t.Fatal("nil MongoGatewayStore ResolveEffectiveModelProvider must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.ListPlatformSkills(ctx, auth, "", "", false); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ListPlatformSkills must fail closed")
	}
	if _, err := emptyStore.ResolveEffectiveModelProvider("usr_admin", "prod-east", "edge-a"); err == nil {
		t.Fatal("uninitialized MongoGatewayStore ResolveEffectiveModelProvider must fail closed")
	}
}

func TestGatewayMongoSkillsDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	canarySecret := "SYNTHETIC_MCP_CANARY_VALUE"

	mcpDoc := buildMongoMCPServerDoc(platformMCPServerRecord{
		Slug:        "custom-mcp",
		Name:        "Custom MCP",
		Scope:       "custom",
		Transport:   "http",
		URL:         "https://mcp.example.invalid/sse",
		Enabled:     true,
		OwnerID:     "usr_admin",
		CreatedAtMs: now.UnixMilli(),
		UpdatedAtMs: now.UnixMilli(),
	}, "v2:opaque-env-cipher", "v2:opaque-header-cipher", now)
	rawMCP, err := bson.MarshalExtJSON(mcpDoc, false, false)
	if err != nil {
		t.Fatalf("marshal mcp doc: %v", err)
	}
	for _, want := range []string{`"kind":"platform_mcp_server"`, `"slug":"custom-mcp"`, `"env_stored":"v2:opaque-env-cipher"`} {
		if !strings.Contains(string(rawMCP), want) {
			t.Fatalf("mcp doc missing %s: %s", want, rawMCP)
		}
	}
	if strings.Contains(string(rawMCP), canarySecret) {
		t.Fatal("mcp doc must never carry plaintext secrets")
	}

	skillDoc := buildMongoPlatformSkillDoc(platformSkillRecord{
		Slug:        "custom-check",
		Name:        "Custom Check",
		Description: "Checks target",
		Scope:       "custom",
		Category:    "ops",
		Enabled:     true,
		SkillMD:     "# Custom",
		FileCount:   1,
		SHA256:      "abc",
		OwnerID:     "usr_admin",
		CreatedAtMs: now.UnixMilli(),
		UpdatedAtMs: now.UnixMilli(),
	}, now)
	rawSkill, err := bson.MarshalExtJSON(skillDoc, false, false)
	if err != nil {
		t.Fatalf("marshal skill doc: %v", err)
	}
	for _, want := range []string{`"kind":"platform_skill"`, `"slug":"custom-check"`, `"category":"ops"`} {
		if !strings.Contains(string(rawSkill), want) {
			t.Fatalf("skill doc missing %s: %s", want, rawSkill)
		}
	}

	policyDoc := buildMongoSkillPolicyDoc("custom-check", skillTargetModeTargets, "usr_admin", now.UnixMilli(), now)
	bindingDoc := buildMongoSkillTargetBindingDoc("custom-check", monitorTargetRef{Cluster: "prod-east", Instance: "edge-a"}, "usr_admin", now.UnixMilli(), now)
	cfgDoc := buildMongoPluginConfigDoc(defaultPluginScenarioID, 1, "usr_admin", now.UnixMilli(), now)
	ovrDoc := buildMongoPluginOverrideDoc("builtin.plugin", true, "usr_admin", now.UnixMilli(), now)
	platModelDoc := buildMongoPlatformModelPolicyDoc("cred_model_1", "usr_admin", now)
	targetModelDoc := buildMongoTargetModelPolicyDoc("prod-east", "edge-a", false, "usr_admin", now)

	checks := []struct {
		name string
		doc  bson.D
		want string
	}{
		{"policy", policyDoc, `"kind":"platform_skill_policy"`},
		{"binding", bindingDoc, `"kind":"platform_skill_target_binding"`},
		{"cfg", cfgDoc, `"kind":"platform_plugin_config"`},
		{"ovr", ovrDoc, `"kind":"platform_plugin_override"`},
		{"platModel", platModelDoc, `"kind":"platform_model_policy"`},
		{"targetModel", targetModelDoc, `"kind":"target_model_policy"`},
	}
	for _, c := range checks {
		raw, err := bson.MarshalExtJSON(c.doc, false, false)
		if err != nil {
			t.Fatalf("marshal %s doc: %v", c.name, err)
		}
		if !strings.Contains(string(raw), c.want) {
			t.Fatalf("%s doc missing %s: %s", c.name, c.want, raw)
		}
	}
}

func TestGatewayMongoSkillsStoreLifecycleIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	testKey := make([]byte, 32)
	for i := range testKey {
		testKey[i] = byte(i + 33)
	}
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", base64.StdEncoding.EncodeToString(testKey))

	if _, err := store.Collection("users").InsertOne(ctx, buildMongoUserDoc(GatewayUser{
		ID:           "usr_admin",
		Name:         "skills-admin",
		PasswordHash: "h",
		CreatedAt:    now,
	}, false, true)); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}

	if name, ok := store.LookupUserNameByID(ctx, "usr_admin"); !ok || name != "skills-admin" {
		t.Fatalf("LookupUserNameByID = (%q, %v), want (skills-admin, true)", name, ok)
	}

	// MCP lifecycle with encrypted env and headers.
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: "usr_admin"}
	mcpRec, err := store.UpsertPlatformMCPServer(ctx, platformMCPServerRecord{
		Slug:            "prod-east-mcp",
		Name:            "ProdEast MCP",
		Description:     "Test MCP",
		Transport:       "http",
		URL:             "https://mcp.prod-east.invalid/mcp",
		Env:             map[string]string{"API_TOKEN": "SYNTHETIC_MCP_ENV_CANARY"},
		Headers:         map[string]string{"Authorization": "Bearer SYNTHETIC_MCP_HEADER"},
		Enabled:         true,
		AutoStart:       true,
		ToolTimeoutSecs: 30,
		OwnerID:         "usr_admin",
		OwnerName:       "skills-admin",
	})
	if err != nil || len(mcpRec.EnvKeys) != 1 || mcpRec.EnvKeys[0] != "API_TOKEN" {
		t.Fatalf("UpsertPlatformMCPServer = (%+v, %v)", mcpRec, err)
	}
	loadedMCP, err := store.GetPlatformMCPServer(ctx, adminAuth, "prod-east-mcp")
	if err != nil || loadedMCP.Env["API_TOKEN"] != "SYNTHETIC_MCP_ENV_CANARY" {
		t.Fatalf("GetPlatformMCPServer = (%+v, %v)", loadedMCP, err)
	}
	store.SavePlatformMCPProbeResult(ctx, agentserver.McpInspectServerResult{
		Name:      "prod-east-mcp",
		Status:    "ok",
		LatencyMs: 12,
		Tools:     []agentserver.McpToolMeta{{Name: "ping"}},
	})
	if err := store.TogglePlatformMCPServer(ctx, "prod-east-mcp", false); err != nil {
		t.Fatalf("TogglePlatformMCPServer: %v", err)
	}

	// Skill lifecycle + target policy + agent reconcile.
	skillRec, err := store.UpsertPlatformSkill(ctx, platformSkillRecord{
		Slug:        "edge-a-ops-check",
		Name:        "ACME Ops Check",
		Description: "Inspect edge-a health",
		Scope:       "custom",
		Category:    "ops",
		Enabled:     true,
		SkillMD:     "---\nname: ACME Ops Check\ndescription: Inspect edge-a health\n---\n# Body\n",
		Files:       []agentserver.PlatformSkillFile{{Path: "scripts/inspect.sh", Content: "#!/bin/sh\necho ok\n"}},
		OwnerID:     "usr_admin",
		OwnerName:   "skills-admin",
	})
	if err != nil || skillRec.Slug != "edge-a-ops-check" {
		t.Fatalf("UpsertPlatformSkill = (%+v, %v)", skillRec, err)
	}
	if err := store.SetSkillTargetPolicy(ctx, "edge-a-ops-check", skillTargetModeTargets, []monitorTargetRef{{Cluster: "prod-east", Instance: "edge-a"}}, "usr_admin"); err != nil {
		t.Fatalf("SetSkillTargetPolicy: %v", err)
	}
	allowed, err := store.SkillAllowedOnTarget(ctx, skillRec, "prod-east", "edge-a")
	if err != nil || !allowed {
		t.Fatalf("SkillAllowedOnTarget prod-east/edge-a = (%v, %v), want true", allowed, err)
	}
	denied, err := store.SkillAllowedOnTarget(ctx, skillRec, "other", "inst")
	if err != nil || denied {
		t.Fatalf("SkillAllowedOnTarget other/inst = (%v, %v), want false", denied, err)
	}
	toMount, restricted, err := store.ListAgentReconcileSkills(ctx, "prod-east", "edge-a")
	if err != nil || len(toMount) != 1 || toMount[0].Slug != "edge-a-ops-check" || restricted["edge-a-ops-check"] {
		t.Fatalf("ListAgentReconcileSkills = (%+v, %+v, %v)", toMount, restricted, err)
	}

	// Plugin config OCC check.
	mutResp, err := store.MutatePluginConfig(ctx, pluginMutationParams{
		Action:           "apply_scenario",
		ScenarioID:       defaultPluginScenarioID,
		ExpectedRevision: 0,
		Actor:            "usr_admin",
	})
	if err != nil || mutResp.Revision != 1 {
		t.Fatalf("MutatePluginConfig = (%+v, %v)", mutResp, err)
	}
	var conflictErr *pluginRevisionConflictError
	if _, err := store.MutatePluginConfig(ctx, pluginMutationParams{
		Action:           "reset",
		ExpectedRevision: 0,
		Actor:            "usr_admin",
	}); !errors.As(err, &conflictErr) || conflictErr.CurrentRevision != 1 {
		t.Fatalf("expected pluginRevisionConflictError rev=1, got %v", err)
	}

	// Model policy 3-tier resolution.
	modelCred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "shared-llm-canary",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeModelProvider,
		CreatedBy: "usr_admin",
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited modelProvider: %v", err)
	}
	modelPayload := json.RawMessage(`{"model":"openai/gpt-5","provider":{"openai":{"options":{"apiKey":"SYNTHETIC_LLM_KEY","baseURL":"https://llm.example.invalid/v1"}}}}`)
	if _, err := store.PutCredentialVersionAudited(CredentialVersionPutRequest{
		CredentialID: modelCred.ID,
		Payload:      modelPayload,
		CreatedBy:    "usr_admin",
		Activate:     true,
	}, 0); err != nil {
		t.Fatalf("PutCredentialVersionAudited modelProvider: %v", err)
	}
	policy, _, err := store.SetPlatformSharedModel(modelCred.ID, "usr_admin")
	if err != nil || !policy.SharedModelConfigured {
		t.Fatalf("SetPlatformSharedModel = (%+v, %v)", policy, err)
	}
	resolved, err := store.ResolveEffectiveModelProvider("usr_admin", "prod-east", "edge-a")
	if err != nil || resolved == nil || resolved.Source != modelSourcePlatform || resolved.Resource.ID != modelCred.ID {
		t.Fatalf("ResolveEffectiveModelProvider = (%+v, %v)", resolved, err)
	}
	if err := store.SetTargetUsePlatformModel("prod-east", "edge-a", false, "usr_admin"); err != nil {
		t.Fatalf("SetTargetUsePlatformModel: %v", err)
	}
	resolvedDisabled, err := store.ResolveEffectiveModelProvider("usr_admin", "prod-east", "edge-a")
	if err != nil || resolvedDisabled != nil {
		t.Fatalf("expected nil model provider when target disables platform model, got (%+v, %v)", resolvedDisabled, err)
	}

	// Clean up skill & MCP.
	if err := store.DeletePlatformSkill(ctx, "edge-a-ops-check"); err != nil {
		t.Fatalf("DeletePlatformSkill: %v", err)
	}
	if err := store.DeletePlatformMCPServer(ctx, "prod-east-mcp"); err != nil {
		t.Fatalf("DeletePlatformMCPServer: %v", err)
	}
}

func TestGatewayMongoDiskBackedSkillHydration(t *testing.T) {
	dataDir := t.TempDir()
	skillRoot := mongoSkillStorageRoot(dataDir)
	if skillRoot != filepath.Join(dataDir, "skills") {
		t.Fatalf("mongoSkillStorageRoot = %q", skillRoot)
	}
	skillMD := "---\nname: 测试磁盘技能\ndescription: Disk-backed skill package\n---\n\n# Inspect\n"
	files := []agentserver.PlatformSkillFile{
		{Path: "scripts/inspect.sh", Content: "#!/bin/sh\necho ok\n"},
		{Path: "references/checklist.md", Content: "# Checklist\n"},
	}
	if _, err := writeSkillFilesToRoot(skillRoot, "disk-test", skillMD, files); err != nil {
		t.Fatalf("writeSkillFilesToRoot: %v", err)
	}
	info, err := os.Stat(filepath.Join(skillRoot, "disk-test", "scripts", "inspect.sh"))
	if err != nil {
		t.Fatalf("stat script: %v", err)
	}
	if info.Mode().Perm()&0100 == 0 {
		t.Fatalf("expected executable bit on inspect.sh, got %v", info.Mode())
	}

	rec := platformSkillFromMongo(mongoPlatformSkillRecord{
		Slug:     "disk-test",
		Name:     "Old Name",
		Scope:    "system",
		Category: "runtime",
		Enabled:  true,
	}, "usr_admin", true, true)
	if rec.SkillMD != "" || len(rec.Files) != 0 {
		t.Fatalf("expected empty SkillMD/Files before disk hydration, got len=%d files=%d", len(rec.SkillMD), len(rec.Files))
	}
	if err := applySkillDiskState(skillRoot, &rec, true); err != nil {
		t.Fatalf("applySkillDiskState: %v", err)
	}
	if rec.SkillMD != skillMD {
		t.Fatalf("SkillMD = %q, want %q", rec.SkillMD, skillMD)
	}
	if rec.FileCount != 2 || len(rec.Files) != 2 {
		t.Fatalf("FileCount=%d len(Files)=%d, want 2", rec.FileCount, len(rec.Files))
	}
	if rec.Entrypoint != "scripts/inspect.sh" || rec.ExecMode == "" || rec.SHA256 == "" {
		t.Fatalf("Entrypoint=%q ExecMode=%q SHA256=%q, want populated values", rec.Entrypoint, rec.ExecMode, rec.SHA256)
	}

	summaryRec := platformSkillFromMongo(mongoPlatformSkillRecord{
		Slug:    "disk-test",
		Scope:   "system",
		Enabled: true,
	}, "usr_admin", true, false)
	if err := applySkillDiskState(skillRoot, &summaryRec, false); err != nil {
		t.Fatalf("applySkillDiskState(includeBody=false): %v", err)
	}
	if summaryRec.SkillMD != "" || len(summaryRec.Files) != 0 || summaryRec.FileCount != 2 {
		t.Fatalf("expected metadata-only summary with FileCount=2, got md=%d files=%d count=%d", len(summaryRec.SkillMD), len(summaryRec.Files), summaryRec.FileCount)
	}
}

// TestMaterializedBuiltinScriptsAreExecutable pins the mode of a materialized
// entry script: shipped inspect.sh is 0755 and SKILL.md is 0600.
func TestMaterializedBuiltinScriptsAreExecutable(t *testing.T) {
	store := openTestGatewayStore(t)
	defer store.Close()
	for _, slug := range []string{"inspect-host", "host-security"} {
		script := filepath.Join(store.skillStorageRoot(), slug, "scripts", "inspect.sh")
		info, err := os.Stat(script)
		if err != nil {
			t.Fatalf("%s was not materialized: %v", script, err)
		}
		if info.Mode().Perm()&0111 == 0 {
			t.Errorf("%s mode = %v, want an executable bit", script, info.Mode().Perm())
		}
		skillMD := filepath.Join(store.skillStorageRoot(), slug, "SKILL.md")
		if info, err := os.Stat(skillMD); err != nil {
			t.Fatalf("%s was not materialized: %v", skillMD, err)
		} else if info.Mode().Perm() != 0600 {
			t.Errorf("%s mode = %v, want 0600", skillMD, info.Mode().Perm())
		}
	}
}

func TestBuiltinSkillRegistrationReachesOrchestrationAllowlist(t *testing.T) {
	if len(builtinSystemSkills) == 0 {
		t.Fatal("builtin skills not registered")
	}
	for _, spec := range builtinSystemSkills {
		if _, ok := agentOrchestrationKnownSkills[spec.Slug]; !ok {
			t.Errorf("builtin skill %q missing from agentOrchestrationKnownSkills", spec.Slug)
		}
		if _, ok := agentOrchestrationProfileSkills["system-admin"][spec.Slug]; !ok {
			t.Errorf("builtin skill %q missing from system-admin profile", spec.Slug)
		}
	}

	savedFS, savedSkills := builtinSkillPackagesFS, builtinSystemSkills
	t.Cleanup(func() { builtinSkillPackagesFS, builtinSystemSkills = savedFS, savedSkills })
	builtinSkillPackagesFS, builtinSystemSkills = nil, nil
	if err := requireBuiltinSkillPackages(); err == nil {
		t.Fatal("requireBuiltinSkillPackages must fail closed when nothing is registered")
	}
}
