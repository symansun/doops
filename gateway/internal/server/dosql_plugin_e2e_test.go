package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func dosqlRepoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
}

// TestDoSqlFullStackMCPToGoBrokerToCompiledEngine exercises the real end-to-end
// stack without mocks on the execution path:
//
//	plugins/dosql/mcp/server.py (real Python stdio MCP child process)
//	  -> Agent local 0600 UDS /skill-exec (real handleLocalSkillExecBrokerHTTP)
//	  -> materializeRuntimeOpaqueCredential(Use: CredentialUseDatabase)
//	  -> scripts/dosql-read & scripts/dosql-apply (synced via handleToolSkillSync)
//	  -> compiled backend/dosql-engine Go binary
func TestDoSqlFullStackMCPToGoBrokerToCompiledEngine(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}

	repoRoot := dosqlRepoRoot(t)
	engineDir := filepath.Join(repoRoot, "agent", "dosql-engine")
	engineBin := filepath.Join(t.TempDir(), "dosql-engine")
	buildCmd := exec.Command("go", "build", "-o", engineBin, "./cmd/dosql-engine")
	buildCmd.Dir = engineDir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("compile standalone dosql-engine: %v\n%s", err, string(out))
	}

	// 1. Sync real plugins/dosql through handleToolSkillSync and verify
	//    .doops-exec-policy.json + executable 0755 bits.
	skillMD, files := loadExternalPluginFixtureFromRepo(t, "dosql")
	manifest, _, err := parseSkillUIManifestFromFiles("dosql", files)
	if err != nil || manifest == nil || manifest.MCPServer == nil {
		t.Fatalf("parse plugins/dosql manifest: err=%v manifest=%+v", err, manifest)
	}
	if !slices.Contains(manifest.Capabilities.ApplyScripts, "scripts/dosql-apply") {
		t.Fatalf("plugins/dosql/plugin.yaml must declare capabilities.apply_scripts=[scripts/dosql-apply], got %v", manifest.Capabilities.ApplyScripts)
	}

	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)
	t.Setenv("DOOPS_DOSQL_ENGINE", engineBin)

	syncPayload, err := json.Marshal(agentserver.SkillSyncParams{
		SessionID:    "skill-sync-test",
		Slug:         "dosql",
		SkillMD:      skillMD,
		Files:        filterAgentSyncSkillFiles(files),
		ApplyScripts: manifest.Capabilities.ApplyScripts,
	})
	if err != nil {
		t.Fatal(err)
	}
	var syncResp api.JSONRPCResponse
	gw := &agentserver.Gateway{SkillsRoot: skillsRoot}
	gw.HandleToolSkillSync(agentserver.ToolInvocation{
		Ctx:       context.Background(),
		ReqID:     1,
		Args:      syncPayload,
		WriteJSON: func(v interface{}) { syncResp = v.(api.JSONRPCResponse) },
	})
	if syncResp.Error != nil {
		t.Fatalf("handleToolSkillSync(dosql) failed: %+v", syncResp.Error)
	}
	for _, rel := range []string{"scripts/dosql-read", "scripts/dosql-apply", "scripts/dosql_exec.py", "scripts/inspect.sh", "mcp/server.py"} {
		info, statErr := os.Stat(filepath.Join(skillsRoot, "dosql", filepath.FromSlash(rel)))
		if statErr != nil || info.Mode()&0o111 == 0 {
			t.Fatalf("synced dosql file %s missing executable bit: err=%v mode=%v", rel, statErr, info)
		}
	}
	if _, err := os.Stat(filepath.Join(skillsRoot, "dosql", agentserver.SkillExecPolicyFileName)); err != nil {
		t.Fatalf("handleToolSkillSync did not write %s: %v", agentserver.SkillExecPolicyFileName, err)
	}

	// 2. Stand up real Go UDS /skill-exec broker with isolated temp workspace + closed TCP port.
	wsBase := t.TempDir()
	roSess := "ses-dosql-ro-e2e"
	applySess := "ses-dosql-apply-e2e"
	roDir := filepath.Join(wsBase, roSess)
	applyDir := filepath.Join(wsBase, applySess)
	if err := os.MkdirAll(filepath.Join(roDir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(applyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "migrations", "001_init.sql"), []byte("CREATE TABLE t_demo (id INT PRIMARY KEY);"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make sure workspaceRoot() matches wsBase so DOOPS_WORKSPACE_ROOT injected by broker aligns.
	t.Setenv("DOOPS_WORKSPACE_ROOT", wsBase)
	sockPath := filepath.Join("/tmp", "doops-e2e-"+agentserver.RandomHex(6)+".sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv(agentserver.EnvInventorySearchSock, sockPath)

	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	_ = closedLn.Close()

	canaryPass := "CanaryE2EDbPass#2027/XYZ"
	var acquireCalls, releaseCalls int
	var materializedFiles []string

	mockGateway := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		switch method {
		case agentserver.GatewayOpaqueAcquireMethod:
			acquireCalls++
			rawP, _ := json.Marshal(params)
			var acq agentserver.GatewayOpaqueAcquireParams
			_ = json.Unmarshal(rawP, &acq)
			payloadMap := map[string]string{
				"engine":   "mysql",
				"host":     "127.0.0.1",
				"port":     itoa(closedPort),
				"user":     "ops_ro",
				"password": canaryPass,
				"database": "campus_agent",
			}
			rawJSON, _ := json.Marshal(payloadMap)
			mat, matErr := agentserver.MaterializeRuntimeOpaqueCredential(ctx, agentserver.CredentialMaterializeRequest{
				SessionID:      acq.SessionID,
				CredentialID:   "cred_dosql_e2e",
				GrantID:        "grant_dosql_e2e",
				VersionID:      "ver_dosql_e2e",
				CredentialType: agentserver.CredentialTypeOpaque,
				RuntimeEnvOnly: true,
				Scope:          agentserver.CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "doops", Use: agentserver.CredentialUseDatabase},
			}, payloadMap, agentserver.RuntimeOpaquePayloadDigest(rawJSON))
			if matErr != nil {
				return nil, matErr
			}
			materializedFiles = append(materializedFiles, mat.ContextSocket)
			return json.Marshal(agentserver.GatewayOpaqueAcquireResult{
				Leases: []agentserver.GatewayOpaqueLeaseDescriptor{{
					LeaseID:        "lease_e2e_" + itoa(acquireCalls),
					EnvKey:         "DB",
					CredentialName: acq.Credentials["DB"],
					CredentialID:   mat.CredentialID,
					GrantID:        mat.GrantID,
					VersionID:      mat.VersionID,
					FilePath:       mat.ContextSocket,
				}},
			})
		case agentserver.GatewayOpaqueReleaseMethod:
			releaseCalls++
			return json.RawMessage(`{"released":1}`), nil
		default:
			return nil, errors.New("unexpected reverse RPC: " + method)
		}
	}

	unbindRO := agentserver.BindSessionInventorySearchWithOptions(roSess, "tok-ro-e2e", false, mockGateway)
	defer unbindRO()
	unbindApply := agentserver.BindSessionInventorySearchWithOptions(applySess, "tok-apply-e2e", true, mockGateway)
	defer unbindApply()

	mcpScript := filepath.Join(skillsRoot, "dosql", "mcp", "server.py")
	runMCPBatch := func(sessionDir string, reqs []map[string]any) []map[string]any {
		t.Helper()
		var stdinBuf bytes.Buffer
		for _, r := range reqs {
			b, _ := json.Marshal(r)
			stdinBuf.Write(b)
			stdinBuf.WriteByte('\n')
		}
		cmd := exec.Command("python3", mcpScript)
		cmd.Dir = sessionDir
		cmd.Stdin = &stdinBuf
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "DOOPS_CRED_FILE_") || strings.HasPrefix(kv, "DOOPS_SESSION_ID=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"DOOPS_BROKER_SOCKET="+sockPath,
			"DOOPS_WORKSPACE_ROOT_BASE="+wsBase,
			"DOOPS_DOSQL_ENGINE="+engineBin,
		)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("python3 mcp/server.py failed: %v\n%s", err, string(out))
		}
		var replies []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("invalid JSON-RPC line from mcp/server.py: %q (%v)", line, err)
			}
			replies = append(replies, m)
		}
		return replies
	}

	mcpText := func(reply map[string]any) (string, bool) {
		res, _ := reply["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		content, _ := res["content"].([]any)
		if len(content) == 0 {
			return "", isErr
		}
		item, _ := content[0].(map[string]any)
		txt, _ := item["text"].(string)
		return txt, isErr
	}

	// 3. Read-only session E2E checks through real python3 mcp/server.py -> real Go broker -> real dosql-engine.
	roReplies := runMCPBatch(roDir, []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{
			"name":      "execute",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "sql": "UPDATE t SET a=1 WHERE id=1"},
		}},
		{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{
			"name":      "migrate_apply",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "dir": "migrations"},
		}},
		{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": map[string]any{
			"name":      "query",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "password": "plain", "sql": "SELECT 1"},
		}},
		{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{
			"name":      "inspect_health",
			"arguments": map[string]any{},
		}},
		{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{
			"name":      "migrate_plan",
			"arguments": map[string]any{"dir": "migrations"},
		}},
		{"jsonrpc": "2.0", "id": 8, "method": "tools/call", "params": map[string]any{
			"name":      "migrate_plan",
			"arguments": map[string]any{"dir": "../outside"},
		}},
		{"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": map[string]any{
			"name":      "query",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "sql": "SELECT 1"},
		}},
	})
	if len(roReplies) != 9 {
		t.Fatalf("expected 9 MCP replies, got %d", len(roReplies))
	}

	// Verify tools/list matches plugin.yaml read_tools + apply_tools with zero drift.
	listRes := roReplies[1]["result"].(map[string]any)
	rawTools := listRes["tools"].([]any)
	var actualTools []string
	for _, item := range rawTools {
		actualTools = append(actualTools, item.(map[string]any)["name"].(string))
	}
	wantTools := append(append([]string(nil), manifest.MCPServer.ReadTools...), manifest.MCPServer.ApplyTools...)
	sort.Strings(actualTools)
	sort.Strings(wantTools)
	if !slices.Equal(actualTools, wantTools) {
		t.Fatalf("plugin.yaml MCP tools %v drifted from live mcp/server.py tools/list %v", wantTools, actualTools)
	}

	// id=3 & id=4: execute & migrate_apply blocked in read-only session BEFORE acquiring credentials.
	for _, idx := range []int{2, 3} {
		txt, isErr := mcpText(roReplies[idx])
		if !isErr || !strings.Contains(txt, "skill_exec_apply_required") {
			t.Fatalf("reply[%d]: expected skill_exec_apply_required, got isErr=%v txt=%q", idx, isErr, txt)
		}
	}
	// id=5: plaintext password arg rejected.
	if txt, isErr := mcpText(roReplies[4]); !isErr || !strings.Contains(txt, "plaintext_secret_forbidden") {
		t.Fatalf("reply[4]: expected plaintext_secret_forbidden, got isErr=%v txt=%q", isErr, txt)
	}
	// id=6: inspect_health without cred succeeds with series[].
	if txt, isErr := mcpText(roReplies[5]); isErr || !strings.Contains(txt, `"series"`) || !strings.Contains(txt, `"coverage_gaps"`) {
		t.Fatalf("reply[5]: expected inspect_health coverage_gaps+series, got isErr=%v txt=%q", isErr, txt)
	}
	// id=7: migrate_plan in session workspace succeeds.
	if txt, isErr := mcpText(roReplies[6]); isErr || !strings.Contains(txt, "001_init.sql") {
		t.Fatalf("reply[6]: expected migrate_plan to parse 001_init.sql, got isErr=%v txt=%q", isErr, txt)
	}
	// id=8: migrate_plan path traversal rejected.
	if txt, isErr := mcpText(roReplies[7]); !isErr || !strings.Contains(txt, "path_outside_workspace") {
		t.Fatalf("reply[7]: expected path_outside_workspace, got isErr=%v txt=%q", isErr, txt)
	}
	// id=9: query acquires 1 real use=database lease, redacts canary, shreds 0600 file, releases lease.
	if txt, isErr := mcpText(roReplies[8]); !isErr || !strings.Contains(txt, "connect_failed") || strings.Contains(txt, canaryPass) {
		t.Fatalf("reply[8]: expected redacted connect_failed, got isErr=%v txt=%q", isErr, txt)
	}
	if acquireCalls != 1 || releaseCalls != 1 {
		t.Fatalf("expected exactly 1 acquire & 1 release across read-only batch, got acquire=%d release=%d", acquireCalls, releaseCalls)
	}

	// Direct bypass attempts via mcp_doops_skill_exec in read-only session must ALL fail closed.
	bypassShimArgs, _ := json.Marshal(agentserver.SkillExecRequest{
		Skill:  "dosql",
		Script: "scripts/dosql_exec.py",
		Args:   []string{"--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"},
	})
	shimOut, err := agentserver.HandleSkillExecMCPCall(context.Background(), roSess, bypassShimArgs)
	if err != nil {
		t.Fatalf("handleSkillExecMCPCall(shim) unexpected transport error: %v", err)
	}
	if !strings.Contains(shimOut, "skill_exec_apply_required") {
		t.Fatalf("legacy shim bypass in read-only session was not blocked: %s", shimOut)
	}

	bypassReadArgs, _ := json.Marshal(agentserver.SkillExecRequest{
		Skill:  "dosql",
		Script: "scripts/dosql-read",
		Args:   []string{"--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"},
	})
	readOut, err := agentserver.HandleSkillExecMCPCall(context.Background(), roSess, bypassReadArgs)
	if err != nil {
		t.Fatalf("handleSkillExecMCPCall(dosql-read) unexpected transport error: %v", err)
	}
	if !strings.Contains(readOut, "readonly_entrypoint_violation") {
		t.Fatalf("dosql-read execute bypass was not blocked: %s", readOut)
	}

	// 4. Apply session E2E checks: dry-run unscoped UPDATE blocked by engine, scoped UPDATE succeeds.
	applyReplies := runMCPBatch(applyDir, []map[string]any{
		{"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": map[string]any{
			"name":      "execute",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "sql": "UPDATE t SET a=1", "dry_run": true},
		}},
		{"jsonrpc": "2.0", "id": 11, "method": "tools/call", "params": map[string]any{
			"name":      "execute",
			"arguments": map[string]any{"credential": "agentcloud-mysql-dosql", "sql": "UPDATE t SET a=1 WHERE id=1", "dry_run": true},
		}},
	})
	if txt, isErr := mcpText(applyReplies[0]); !isErr || !strings.Contains(txt, "policy_denied") {
		t.Fatalf("apply reply[0]: expected unscoped UPDATE policy_denied, got isErr=%v txt=%q", isErr, txt)
	}
	if txt, isErr := mcpText(applyReplies[1]); isErr {
		t.Fatalf("apply reply[1]: expected scoped dry_run execute ok=true, got isErr=%v txt=%q", isErr, txt)
	} else {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(txt), &parsed); err != nil || parsed["ok"] != true || parsed["dry_run"] != true || parsed["statements"] != float64(1) {
			t.Fatalf("apply reply[1]: unexpected structured payload: %q (err=%v)", txt, err)
		}
	}
	if acquireCalls != 3 || releaseCalls != 3 {
		t.Fatalf("expected 3 total acquires & 3 releases, got acquire=%d release=%d", acquireCalls, releaseCalls)
	}

	// Every materialized 0600 credential file must be shredded and gone on disk.
	for _, f := range materializedFiles {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("materialized credential file %s was not shredded after execution (err=%v)", f, err)
		}
	}
}

// TestDoSqlDockerfileBinaryPathsAndModuleIsolation guards against low-level
// build/packaging regressions (such as `go build -o /app/<existing-dir>`
// colliding with `COPY backend /app`, missing build-time self-checks, or DB
// drivers leaking back into DoOps Core).
func TestDoSqlDockerfileBinaryPathsAndModuleIsolation(t *testing.T) {
	repoRoot := dosqlRepoRoot(t)
	dockerfileBytes, err := os.ReadFile(filepath.Join(repoRoot, "backend", "Dockerfile"))
	if err != nil {
		t.Fatalf("read backend/Dockerfile: %v", err)
	}
	dockerfile := string(dockerfileBytes)

	// Collect top-level directories under backend/ that `COPY backend /app` creates under /app/.
	backendEntries, err := os.ReadDir(filepath.Join(repoRoot, "backend"))
	if err != nil {
		t.Fatalf("read backend/: %v", err)
	}
	appDirs := map[string]bool{}
	for _, e := range backendEntries {
		if e.IsDir() {
			appDirs["/app/"+e.Name()] = true
		}
	}

	// Every `go build ... -o /app/<target>` must NOT collide with an existing /app/<dir> directory!
	goBuildOutRe := regexp.MustCompile(`-o\s+(/app/[A-Za-z0-9._/-]+)`)
	builtTargets := map[string]bool{}
	for _, m := range goBuildOutRe.FindAllStringSubmatch(dockerfile, -1) {
		outPath := m[1]
		if appDirs[outPath] {
			t.Fatalf("backend/Dockerfile outputs binary to %q which collides with directory copied by `COPY backend /app`", outPath)
		}
		builtTargets[outPath] = true
	}
	if !builtTargets["/app/dosql-engine-bin"] {
		t.Fatalf("expected backend/Dockerfile to build /app/dosql-engine-bin, found %v", builtTargets)
	}

	// Every `COPY --from=builder /app/<bin> /usr/local/bin/<name>` for dosql-engine must match a built target.
	copyDosqlRe := regexp.MustCompile(`COPY\s+--from=builder\s+(/app/[A-Za-z0-9._/-]+)\s+/usr/local/bin/dosql-engine`)
	copyMatch := copyDosqlRe.FindStringSubmatch(dockerfile)
	if len(copyMatch) < 2 || !builtTargets[copyMatch[1]] {
		t.Fatalf("backend/Dockerfile COPY --from=builder for dosql-engine does not match any Stage 1 -o target (match=%v built=%v)", copyMatch, builtTargets)
	}
	for _, gate := range []string{
		"/usr/local/bin/dosql-engine --version",
		"/usr/local/bin/dosql-engine self-check",
		"test -x /app/skills/dosql/scripts/dosql-read",
		"test -x /app/skills/dosql/scripts/dosql-apply",
	} {
		if !strings.Contains(dockerfile, gate) {
			t.Errorf("backend/Dockerfile missing required build-time verification gate: %q", gate)
		}
	}

	// Enforce strict module isolation:
	// 1. backend/dosql-engine/go.mod must NEVER depend on DoOps Core.
	dosqlGoMod, err := os.ReadFile(filepath.Join(repoRoot, "backend", "dosql-engine", "go.mod"))
	if err != nil {
		t.Fatalf("read backend/dosql-engine/go.mod: %v", err)
	}
	if strings.Contains(string(dosqlGoMod), "github.com/user/doops/agent") || strings.Contains(string(dosqlGoMod), "github.com/user/doops/gateway") {
		t.Fatalf("backend/dosql-engine/go.mod must not import DoOps Core modules")
	}

	// 2. backend/agent/go.mod must NEVER reintroduce SQL DB drivers.
	agentGoMod, err := os.ReadFile(filepath.Join(repoRoot, "backend", "agent", "go.mod"))
	if err != nil {
		t.Fatalf("read backend/agent/go.mod: %v", err)
	}
	for _, banned := range []string{"go-sql-driver/mysql", "jackc/pgx", "lib/pq"} {
		if strings.Contains(string(agentGoMod), banned) {
			t.Fatalf("backend/agent/go.mod must not reintroduce SQL driver %q; DB drivers belong exclusively in backend/dosql-engine", banned)
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
