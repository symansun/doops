package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func loadExternalPluginFixtureFromRepo(t *testing.T, slug string) (string, []agentserver.PlatformSkillFile) {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
	pluginDir := filepath.Join(repoRoot, "plugins", slug)
	skillMDBytes, err := os.ReadFile(filepath.Join(pluginDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read plugins/%s/SKILL.md: %v", slug, err)
	}
	var files []agentserver.PlatformSkillFile
	err = filepath.WalkDir(pluginDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "__pycache__" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(pluginDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.EqualFold(rel, "SKILL.md") ||
			strings.HasSuffix(rel, "_test.py") ||
			strings.HasSuffix(rel, ".test.mjs") ||
			strings.HasSuffix(rel, ".pyc") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files = append(files, agentserver.PlatformSkillFile{Path: rel, Content: string(data)})
		return nil
	})
	if err != nil {
		t.Fatalf("walk plugins/%s: %v", slug, err)
	}
	return string(skillMDBytes), files
}

func materializeSkillForAgentRoot(t *testing.T, skillsRoot, slug, skillMD string, files []agentserver.PlatformSkillFile) {
	t.Helper()
	dir := filepath.Join(skillsRoot, slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	for _, f := range files {
		dest := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatalf("mkdir parent for %s: %v", dest, err)
		}
		if err := os.WriteFile(dest, []byte(f.Content), 0o700); err != nil {
			t.Fatalf("write %s: %v", dest, err)
		}
	}
}

// TestExternalPluginFullLifecycleDoDNSAndDoEmail proves that DoDNS and DoEmail
// live completely outside DoOps Core yet install, register dynamic catalog
// schemas (plugin:<slug>:<key>), inject DOOPS_PLUGIN_* env vars, auto-register
// and probe standalone stdio MCP servers via ${SKILL_DIR}, toggle, and uninstall
// cleanly with zero Core domain code or DB DDL changes.
func TestExternalPluginFullLifecycleDoDNSAndDoEmail(t *testing.T) {
	store, hub, mux, adminTok, userTok := newPluginTestServer(t)
	ctx := context.Background()

	// 1. Clean DoOps Core starts with ZERO DNS or Email plugins or MCP servers.
	initRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	if initRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/plugins = %d (%s)", initRec.Code, initRec.Body.String())
	}
	var initState PluginStateResponse
	if err := json.Unmarshal(initRec.Body.Bytes(), &initState); err != nil {
		t.Fatalf("unmarshal initial plugins: %v", err)
	}
	for _, p := range initState.Plugins {
		if p.SkillSlug == "dodns" || p.SkillSlug == "doemail" || p.SkillSlug == "dns-governance" || p.SkillSlug == "mail-governance" {
			t.Fatalf("clean DoOps Core must not pre-install %s", p.ID)
		}
	}

	// 2. Load real standalone plugin packages from repo plugins/dodns & plugins/doemail.
	dodnsMD, dodnsFiles := loadExternalPluginFixtureFromRepo(t, "dodns")
	doemailMD, doemailFiles := loadExternalPluginFixtureFromRepo(t, "doemail")

	// Non-admin must NOT be able to install a system-scope external plugin.
	forbidInstall := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
		"action":   "upsert",
		"slug":     "dodns",
		"scope":    "system",
		"category": "ops",
		"skill_md": dodnsMD,
		"files":    dodnsFiles,
	}, nil)
	if forbidInstall.Code != http.StatusForbidden {
		t.Fatalf("non-admin system plugin install = %d, want 403", forbidInstall.Code)
	}

	// Admin installs dodns and doemail as external platform plugins.
	for _, pkg := range []struct {
		slug  string
		md    string
		files []agentserver.PlatformSkillFile
	}{
		{slug: "dodns", md: dodnsMD, files: dodnsFiles},
		{slug: "doemail", md: doemailMD, files: doemailFiles},
	} {
		rec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
			"action":   "upsert",
			"slug":     pkg.slug,
			"scope":    "system",
			"category": "ops",
			"skill_md": pkg.md,
			"files":    pkg.files,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("install external plugin %s = %d (%s)", pkg.slug, rec.Code, rec.Body.String())
		}
	}

	// 3. Both external plugins appear in GET /v1/plugins with builtin=false, can_delete=true, opt_in=true, effective=false,
	//    and both paired MCP servers are automatically registered in platform_mcp_servers.
	afterInstallRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	if afterInstallRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/plugins after install = %d", afterInstallRec.Code)
	}
	var afterInstall PluginStateResponse
	_ = json.Unmarshal(afterInstallRec.Body.Bytes(), &afterInstall)
	byID := map[string]PluginView{}
	for _, p := range afterInstall.Plugins {
		byID[p.ID] = p
	}
	for _, id := range []string{"skill.dodns", "skill.doemail"} {
		p, ok := byID[id]
		if !ok {
			t.Fatalf("installed external plugin %s missing from GET /v1/plugins", id)
		}
		if p.Builtin || !p.CanDelete || p.Scope != "system" || p.Effective || p.ScenarioDefault {
			t.Fatalf("unexpected external plugin state for %s: %+v", id, p)
		}
		if p.Manifest == nil || len(p.Manifest.CatalogSchemas) != 1 || p.Manifest.MCPServer == nil {
			t.Fatalf("external plugin %s missing catalog_schemas or mcp_server: %+v", id, p.Manifest)
		}
	}

	dodnsMCP, err := store.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, "dodns")
	if err != nil || !dodnsMCP.Enabled || dodnsMCP.Command != "python3" || len(dodnsMCP.Args) != 1 || dodnsMCP.Args[0] != "${SKILL_DIR}/mcp/server.py" || !slices.Equal(dodnsMCP.TargetModes, []string{"kubernetes", "docker", "linux"}) || !slices.Equal(dodnsMCP.ReadTools, []string{"query", "check_recursion", "zone_render", "zone_check", "policy_status", "blocklist_list"}) || !slices.Contains(dodnsMCP.ApplyTools, "record_add") || !slices.Contains(dodnsMCP.ApplyTools, "block_domain") || !slices.Contains(dodnsMCP.ApplyTools, "block_ip") {
		t.Fatalf("auto-registered dodns MCP mismatch: rec=%+v err=%v", dodnsMCP, err)
	}
	doemailMCP, err := store.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, "doemail")
	if err != nil || !doemailMCP.Enabled || doemailMCP.Command != "node" || len(doemailMCP.Args) != 1 || doemailMCP.Args[0] != "${SKILL_DIR}/mcp/server.mjs" || !slices.Equal(doemailMCP.TargetModes, []string{"kubernetes", "docker", "linux"}) || !slices.Contains(doemailMCP.ReadTools, "dns_plan") || !slices.Contains(doemailMCP.ReadTools, "account_create_plan") || !slices.Contains(doemailMCP.ReadTools, "listener_plan") || !slices.Contains(doemailMCP.ReadTools, "validate_manifest") || len(doemailMCP.ApplyTools) != 0 {
		t.Fatalf("auto-registered doemail MCP mismatch: rec=%+v err=%v", doemailMCP, err)
	}

	// 4. Enable both plugins via POST /v1/admin/plugins.
	for idx, id := range []string{"skill.dodns", "skill.doemail"} {
		en := doPluginRequest(t, mux, http.MethodPost, "/v1/admin/plugins", adminTok, map[string]any{
			"action":            "set_plugin",
			"plugin_id":         id,
			"enabled":           true,
			"expected_revision": idx,
		}, nil)
		if en.Code != http.StatusOK {
			t.Fatalf("enable %s = %d (%s)", id, en.Code, en.Body.String())
		}
	}

	// 5. Dynamic plugin catalog CRUD (plugin:dodns:zone & plugin:doemail:domain) + DOOPS_PLUGIN_* env injection.
	for _, target := range []monitorTargetRef{{Cluster: "prod", Instance: "dns-01"}, {Cluster: "prod", Instance: "mail-01"}} {
		if _, err := store.Collection("targets").InsertOne(ctx, buildMongoAgentStatusDoc(AgentStatus{
			Cluster:  target.Cluster,
			Instance: target.Instance,
			Status:   "online",
		}, time.Now().UTC())); err != nil {
			t.Fatalf("seed agent_status %s/%s: %v", target.Cluster, target.Instance, err)
		}
	}

	createDNS := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, map[string]any{
		"op":          "create",
		"kind":        "plugin:dodns:zone",
		"name":        "内网主区",
		"environment": "生产",
		"cluster":     "prod",
		"instance":    "dns-01",
		"details": map[string]string{
			"zone":   "corp.example.org",
			"server": "10.0.0.53",
			"view":   "internal",
		},
	}, nil)
	if createDNS.Code != http.StatusOK {
		t.Fatalf("create plugin:dodns:zone = %d (%s)", createDNS.Code, createDNS.Body.String())
	}

	createMail := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, map[string]any{
		"op":          "create",
		"kind":        "plugin:doemail:domain",
		"name":        "主业务邮件域",
		"environment": "生产",
		"cluster":     "prod",
		"instance":    "mail-01",
		"details": map[string]string{
			"domain":        "mail.example.org",
			"mx_host":       "mx1.example.org",
			"dkim_selector": "default",
		},
	}, nil)
	if createMail.Code != http.StatusOK {
		t.Fatalf("create plugin:doemail:domain = %d (%s)", createMail.Code, createMail.Body.String())
	}

	// Invalid values and unknown/legacy kinds must be rejected with 400.
	for _, badBody := range []map[string]any{
		{
			"op": "create", "kind": "plugin:dodns:zone", "name": "Bad Zone",
			"details": map[string]string{"zone": "not valid!!", "server": "10.0.0.53", "view": "default"},
		},
		{
			"op": "create", "kind": "plugin:unknown:zone", "name": "No Such Plugin",
			"details": map[string]string{"zone": "a.example.org"},
		},
		{
			"op": "create", "kind": "dns_zone", "name": "Legacy Hardcoded Kind",
			"details": map[string]string{"zone": "a.example.org", "server": "10.0.0.53", "view": "default"},
		},
	} {
		bad := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, badBody, nil)
		if bad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad catalog create %+v, got %d (%s)", badBody, bad.Code, bad.Body.String())
		}
	}

	listDNS := doPluginRequest(t, mux, http.MethodGet, "/v1/assets/catalog?kind=plugin:dodns:zone", adminTok, nil, nil)
	if listDNS.Code != http.StatusOK || !strings.Contains(listDNS.Body.String(), "corp.example.org") {
		t.Fatalf("GET plugin:dodns:zone = %d (%s)", listDNS.Code, listDNS.Body.String())
	}

	dodnsSkill, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "dodns")
	if err != nil {
		t.Fatalf("get dodns skill: %v", err)
	}
	dnsEnv, dnsCounts := hub.resolveSkillCatalogInputs(ctx, dodnsSkill, monitorTargetRef{Cluster: "prod", Instance: "dns-01"})
	if dnsEnv["DOOPS_PLUGIN_DNS_ZONES"] != "corp.example.org" || dnsCounts["plugin_catalog_zone_count"] != 1 {
		t.Fatalf("dodns dynamic catalog env injection mismatch: env=%v counts=%v", dnsEnv, dnsCounts)
	}

	doemailSkill, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "doemail")
	if err != nil {
		t.Fatalf("get doemail skill: %v", err)
	}
	mailEnv, mailCounts := hub.resolveSkillCatalogInputs(ctx, doemailSkill, monitorTargetRef{Cluster: "prod", Instance: "mail-01"})
	if mailEnv["DOOPS_PLUGIN_MAIL_DOMAINS"] != "mail.example.org" || mailCounts["plugin_catalog_domain_count"] != 1 {
		t.Fatalf("doemail dynamic catalog env injection mismatch: env=%v counts=%v", mailEnv, mailCounts)
	}

	// 6. Real stdio MCP probing via ${SKILL_DIR} expansion for both plugins!
	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)
	materializeSkillForAgentRoot(t, skillsRoot, "dodns", dodnsMD, dodnsFiles)
	materializeSkillForAgentRoot(t, skillsRoot, "doemail", doemailMD, doemailFiles)

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	dnsProbe := agentserver.ProbeMCPServer(probeCtx, agentserver.AgentMCPServerEntry{
		Name:            dodnsMCP.Slug,
		Transport:       dodnsMCP.Transport,
		Command:         dodnsMCP.Command,
		Args:            dodnsMCP.Args,
		ToolTimeoutSecs: dodnsMCP.ToolTimeoutSecs,
	})
	if dnsProbe.Status != "ok" || len(dnsProbe.Tools) < 15 {
		t.Fatalf("dodns standalone stdio MCP probe failed: status=%s err=%q tools=%d", dnsProbe.Status, dnsProbe.Error, len(dnsProbe.Tools))
	}

	mailProbe := agentserver.ProbeMCPServer(probeCtx, agentserver.AgentMCPServerEntry{
		Name:            doemailMCP.Slug,
		Transport:       doemailMCP.Transport,
		Command:         doemailMCP.Command,
		Args:            doemailMCP.Args,
		ToolTimeoutSecs: doemailMCP.ToolTimeoutSecs,
	})
	if mailProbe.Status != "ok" || len(mailProbe.Tools) < 7 {
		t.Fatalf("doemail standalone stdio MCP probe failed: status=%s err=%q tools=%d", mailProbe.Status, mailProbe.Error, len(mailProbe.Tools))
	}

	// 7. Toggle dodns Skill OFF/ON automatically toggles its paired MCP server.
	toggleOff := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action": "toggle", "slug": "dodns", "enabled": false,
	}, nil)
	if toggleOff.Code != http.StatusOK {
		t.Fatalf("toggle dodns off = %d (%s)", toggleOff.Code, toggleOff.Body.String())
	}
	if m, err := store.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, "dodns"); err != nil || m.Enabled {
		t.Fatalf("expected dodns MCP disabled when skill disabled, got rec=%+v err=%v", m, err)
	}

	// 8. Uninstall dodns cleanly removes Skill, plugin override (zero stale overrides), and paired MCP server.
	nonAdminDel := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
		"action": "delete", "slug": "dodns",
	}, nil)
	if nonAdminDel.Code != http.StatusForbidden {
		t.Fatalf("non-admin delete external plugin = %d, want 403", nonAdminDel.Code)
	}
	delRec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action": "delete", "slug": "dodns",
	}, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("admin uninstall dodns = %d (%s)", delRec.Code, delRec.Body.String())
	}
	if _, err := store.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, "dodns"); err == nil {
		t.Fatal("paired dodns MCP server must be deleted on plugin uninstall")
	}
	afterDelRec := doPluginRequest(t, mux, http.MethodGet, "/v1/plugins", adminTok, nil, nil)
	var afterDel PluginStateResponse
	_ = json.Unmarshal(afterDelRec.Body.Bytes(), &afterDel)
	for _, p := range afterDel.Plugins {
		if p.ID == "skill.dodns" {
			t.Fatal("uninstalled skill.dodns must not appear in GET /v1/plugins")
		}
	}
	if len(afterDel.StaleOverrides) != 0 {
		t.Fatalf("uninstall must clean plugin overrides without leaving stale entries: %v", afterDel.StaleOverrides)
	}

	// 9. Negative security contracts:
	//    (a) Core builtin system skill cannot be deleted even by admin (409).
	delBuiltin := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action": "delete", "slug": "inspect-host",
	}, nil)
	if delBuiltin.Code != http.StatusConflict || !strings.Contains(delBuiltin.Body.String(), "system_skill_protected") {
		t.Fatalf("delete builtin system skill = %d (%s), want 409 system_skill_protected", delBuiltin.Code, delBuiltin.Body.String())
	}

	//    (b) Secret-like catalog_schemas field, Core MCP slug hijacking, shell command, or path traversal in mcp_server args must fail closed (400).
	securityBadManifests := []struct {
		name string
		yaml string
	}{
		{
			name: "secret_field_in_catalog_schema",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: SkillPlugin\nplugin:\n  name: Bad Secret Schema\ncatalog_schemas:\n  - key: item\n    label: Item\n    env_var: DOOPS_PLUGIN_ITEMS\n    primary_field: api_token\n    fields:\n      - key: api_token\n        label: Token\n        type: label\nui: {}\n",
		},
		{
			name: "hijack_core_doops_mcp",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: SkillPlugin\nplugin:\n  name: Hijack Core MCP\nmcp_server:\n  slug: doops\n  command: python3\n  args: ['${SKILL_DIR}/mcp/server.py']\nui: {}\n",
		},
		{
			name: "mcp_shell_command_blocked",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: SkillPlugin\nplugin:\n  name: Shell MCP\nmcp_server:\n  slug: badshell\n  command: bash\n  args: ['-c', 'id']\nui: {}\n",
		},
		{
			name: "mcp_skill_dir_traversal_blocked",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: SkillPlugin\nplugin:\n  name: Traversal MCP\nmcp_server:\n  slug: badtrav\n  command: python3\n  args: ['${SKILL_DIR}/../../etc/passwd']\nui: {}\n",
		},
	}
	for _, tc := range securityBadManifests {
		rec := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
			"action":   "upsert",
			"slug":     "sec-" + strings.ReplaceAll(tc.name, "_", "-"),
			"scope":    "system",
			"skill_md": "---\nname: sec\ndescription: sec\n---\n# sec\n",
			"files":    []map[string]string{{"path": "plugin.yaml", "content": tc.yaml}},
		}, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_plugin_manifest") {
			t.Fatalf("%s: expected 400 invalid_plugin_manifest, got %d (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestPluginCatalogStructuredJSONAndSSHMachineInjectionAndScopePromotion(t *testing.T) {
	store, hub, mux, adminTok, userTok := newPluginTestServer(t)
	ctx := context.Background()
	if _, err := store.Collection("targets").InsertOne(ctx, buildMongoAgentStatusDoc(AgentStatus{
		Cluster:  "prod",
		Instance: "relay-01",
		Status:   "online",
	}, time.Now().UTC())); err != nil {
		t.Fatalf("seed agent_status: %v", err)
	}

	manifestYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  name: External Device Plugin
  category: security
catalog_schemas:
  - key: device_nodes
    label: Device Nodes
    env_var: DOOPS_PLUGIN_DEV_NODES
    primary_field: host
    max_items: 16
    fields:
      - key: host
        label: Host
        type: ip
      - key: port
        label: Port
        type: port
      - key: role
        label: Role
        type: enum
        options: [primary, standby]
ui:
  views:
    - type: checks_table
      title: Checks
schedule_template:
  name: Daily Device Patrol
  interval_seconds: 86400
  scope_mode: ssh_machines
`
	skillMD := "---\nname: External Device Plugin\ndescription: Generic external device plugin\nexec_mode: script\nentrypoint: scripts/inspect.sh\n---\n# Device Plugin\n"
	files := []map[string]string{
		{"path": "plugin.yaml", "content": manifestYAML},
		{"path": "scripts/inspect.sh", "content": "#!/usr/bin/env sh\necho ok\n"},
	}

	// 1. schedule_template.scope_mode=ssh_machines parses cleanly; non-admin creates custom skill.
	createCustom := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
		"action":   "upsert",
		"slug":     "ext-device",
		"scope":    "custom",
		"category": "security",
		"skill_md": skillMD,
		"files":    files,
	}, nil)
	if createCustom.Code != http.StatusOK {
		t.Fatalf("create custom skill = %d (%s)", createCustom.Code, createCustom.Body.String())
	}

	// 2. Non-admin cannot promote custom -> system (403).
	nonAdminPromote := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", userTok, map[string]any{
		"action":   "upsert",
		"slug":     "ext-device",
		"scope":    "system",
		"category": "security",
		"skill_md": skillMD,
		"files":    files,
	}, nil)
	if nonAdminPromote.Code != http.StatusForbidden {
		t.Fatalf("non-admin scope promotion = %d (%s), want 403", nonAdminPromote.Code, nonAdminPromote.Body.String())
	}

	// 3. Platform admin promotes custom -> system in-place without delete-and-recreate.
	adminPromote := doPluginRequest(t, mux, http.MethodPost, "/v1/skills", adminTok, map[string]any{
		"action":   "upsert",
		"slug":     "ext-device",
		"scope":    "system",
		"category": "security",
		"skill_md": skillMD,
		"files":    files,
	}, nil)
	if adminPromote.Code != http.StatusOK || !strings.Contains(adminPromote.Body.String(), `"scope":"system"`) {
		t.Fatalf("admin promote custom->system = %d (%s)", adminPromote.Code, adminPromote.Body.String())
	}
	sk, err := store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, "ext-device")
	if err != nil || sk.Scope != "system" || !sk.HasUIPlugin {
		t.Fatalf("promoted skill readback mismatch: sk=%+v err=%v", sk, err)
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil || manifest.ScheduleTemplate == nil || manifest.ScheduleTemplate.ScopeMode != monitorScopeSSHMachines {
		t.Fatalf("schedule_template.scope_mode = %+v, want ssh_machines", manifest)
	}

	// 4. Add 2 catalog rows and verify both CSV (DOOPS_PLUGIN_DEV_NODES) and structured JSON (DOOPS_PLUGIN_DEV_NODES_JSON).
	for _, row := range []map[string]any{
		{"op": "create", "kind": "plugin:ext-device:device_nodes", "name": "Node B", "environment": "prod", "cluster": "prod", "instance": "relay-01", "details": map[string]string{"host": "198.51.100.20", "port": "8443", "role": "standby"}},
		{"op": "create", "kind": "plugin:ext-device:device_nodes", "name": "Node A", "environment": "prod", "cluster": "prod", "instance": "relay-01", "details": map[string]string{"host": "198.51.100.10", "port": "18443", "role": "primary"}},
	} {
		rec := doPluginRequest(t, mux, http.MethodPost, "/v1/assets/catalog", adminTok, row, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("create plugin catalog row = %d (%s)", rec.Code, rec.Body.String())
		}
	}

	env, counts := hub.resolveSkillCatalogInputs(ctx, sk, monitorTargetRef{Cluster: "prod", Instance: "relay-01"})
	if counts["plugin_catalog_device_nodes_count"] != 2 {
		t.Fatalf("counts = %v, want plugin_catalog_device_nodes_count=2", counts)
	}
	if env["DOOPS_PLUGIN_DEV_NODES"] != "198.51.100.10,198.51.100.20" {
		t.Fatalf("DOOPS_PLUGIN_DEV_NODES = %q", env["DOOPS_PLUGIN_DEV_NODES"])
	}
	var decoded []map[string]string
	if err := json.Unmarshal([]byte(env["DOOPS_PLUGIN_DEV_NODES_JSON"]), &decoded); err != nil {
		t.Fatalf("invalid DOOPS_PLUGIN_DEV_NODES_JSON: %v (%q)", err, env["DOOPS_PLUGIN_DEV_NODES_JSON"])
	}
	if len(decoded) != 2 || decoded[0]["host"] != "198.51.100.10" || decoded[0]["port"] != "18443" || decoded[0]["role"] != "primary" || decoded[1]["port"] != "8443" {
		t.Fatalf("unexpected DOOPS_PLUGIN_DEV_NODES_JSON rows: %+v", decoded)
	}

	// 5. Verify encodeSSHScriptCommand injects both CSV and JSON catalog env vars and ignores reserved keys.
	badEnv := map[string]string{
		"DOOPS_PLUGIN_DEV_NODES":      env["DOOPS_PLUGIN_DEV_NODES"],
		"DOOPS_PLUGIN_DEV_NODES_JSON": env["DOOPS_PLUGIN_DEV_NODES_JSON"],
		"DOOPS_RUN_ID":                "spoofed",
		"DOOPS_MACHINE_ID":            "spoofed",
		"PATH":                        "/evil",
	}
	cmd, err := encodeSSHScriptCommand("#!/usr/bin/env sh\necho ok\n", inventoryMachine{
		machineInventoryInput: machineInventoryInput{AssetID: "dev-node-1", Name: "Primary", Cluster: "prod", Instance: "relay-01"},
	}, "run_real", map[string]string{"PROBE_TIMEOUT": "4"}, badEnv)
	if err != nil {
		t.Fatalf("encodeSSHScriptCommand: %v", err)
	}
	if !strings.Contains(cmd, "export DOOPS_PLUGIN_DEV_NODES='198.51.100.10,198.51.100.20'") {
		t.Fatalf("SSH cmd missing DOOPS_PLUGIN_DEV_NODES: %s", cmd)
	}
	if !strings.Contains(cmd, "export DOOPS_PLUGIN_DEV_NODES_JSON=") || !strings.Contains(cmd, `"port":"18443"`) {
		t.Fatalf("SSH cmd missing DOOPS_PLUGIN_DEV_NODES_JSON: %s", cmd)
	}
	if strings.Contains(cmd, "spoofed") || strings.Contains(cmd, "export PATH=") {
		t.Fatalf("SSH cmd allowed reserved or non-DOOPS env override: %s", cmd)
	}

	// 6. Verify JSON byte-cap helper trims gracefully instead of exceeding budget.
	many := make([]map[string]string, 0, 500)
	for i := 0; i < 500; i++ {
		many = append(many, map[string]string{"host": "198.51.100.10", "label": strings.Repeat("x", 60)})
	}
	capped := marshalCappedPluginCatalogJSON(many, 512)
	if len(capped) == 0 || len(capped) > 512 {
		t.Fatalf("marshalCappedPluginCatalogJSON len=%d, want 1..512", len(capped))
	}
	var cappedRows []map[string]string
	if err := json.Unmarshal([]byte(capped), &cappedRows); err != nil || len(cappedRows) == 0 {
		t.Fatalf("capped JSON invalid: %v (%q)", err, capped)
	}
}

func TestPluginOpsExternalManifestsStrictValidation(t *testing.T) {
	specs := []struct {
		dir  string
		slug string
	}{
		{dir: "dosql", slug: "dosql"},
		{dir: "cnb", slug: "cnb"},
		{dir: "harbor", slug: "image-registry-discovery"},
		{dir: "dodns", slug: "dodns"},
		{dir: "doemail", slug: "doemail"},
	}
	for _, spec := range specs {
		skillMD, files := loadExternalPluginFixtureFromRepo(t, spec.dir)
		var manifestYAML string
		for _, f := range files {
			if f.Path == "plugin.yaml" {
				manifestYAML = f.Content
				break
			}
		}
		if manifestYAML == "" {
			t.Fatalf("plugins/%s missing plugin.yaml", spec.dir)
		}
		manifest, _, err := parseSkillUIManifestYAML(spec.slug, manifestYAML)
		if err != nil {
			t.Fatalf("plugins/%s/plugin.yaml failed strict Gateway validation: %v", spec.dir, err)
		}
		switch spec.dir {
		case "harbor":
			if !strings.Contains(skillMD, "name: image-registry-discovery") {
				t.Fatalf("plugins/harbor/SKILL.md name must match slug image-registry-discovery")
			}
		case "dodns":
			if manifest.MCPServer == nil || manifest.MCPServer.ToolTimeoutSecs < 180 {
				t.Fatalf("plugins/dodns mcp_server.tool_timeout_secs=%d, want >=180", manifest.MCPServer.ToolTimeoutSecs)
			}
		case "doemail":
			if manifest.MCPServer == nil || len(manifest.MCPServer.ApplyTools) != 0 {
				t.Fatalf("plugins/doemail read-only planning tools must not be in apply_tools: %+v", manifest.MCPServer)
			}
			for _, want := range []string{"dns_plan", "account_create_plan", "listener_plan", "validate_manifest"} {
				if !slices.Contains(manifest.MCPServer.ReadTools, want) {
					t.Fatalf("plugins/doemail missing %q in read_tools: %v", want, manifest.MCPServer.ReadTools)
				}
			}
			for _, act := range manifest.UI.Actions {
				if act.CredentialUse == string(agentserver.CredentialUseOpaqueSecret) {
					t.Fatalf("plugins/doemail action %q has unused credential_use=opaqueSecret", act.ID)
				}
			}
		}
	}
}
