package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func runCompiledDoops(t *testing.T, binary string, env []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), env...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode = 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("exec doops %v failed: %v", args, err)
		}
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func TestWave1StateYAMLRegistryRoundTripAndDockerRegistryDeprecation(t *testing.T) {
	var createdType string
	creds := []credentialResource{
		{ID: "cred_reg_1", Name: "harbor-pull", Scope: "platform", Type: "registry", State: "active"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/credentials" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"view": "managed", "credentials": creds})
		case r.URL.Path == "/v1/credentials" && r.Method == http.MethodPost:
			var req struct {
				Name  string `json:"name"`
				Scope string `json:"scope"`
				Type  string `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			createdType = req.Type
			_ = json.NewEncoder(w).Encode(credentialResource{ID: "cred_reg_new", Name: req.Name, Scope: req.Scope, Type: req.Type, State: "active"})
		case strings.HasSuffix(r.URL.Path, "/grants"):
			_ = json.NewEncoder(w).Encode(map[string]any{"grants": []credentialGrant{}})
		case strings.HasSuffix(r.URL.Path, "/versions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"versions": []credentialVersion{{ID: "v1", State: "active"}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	auth := &AuthStore{}
	auth.SetGateway(srv.URL, "dgw_test_token_registry_01")
	if err := auth.Save(); err != nil {
		t.Fatal(err)
	}
	servers := []Server{{Name: "gw", Gateway: srv.URL, Cluster: "c1", Instance: "i1"}}

	// 1. Export registry credential and replay into diff without error.
	exportFile := filepath.Join(t.TempDir(), "exported.yaml")
	var out bytes.Buffer
	if err := runStateExportCommand([]string{"--target", "gw", "--kind", "credential", "--out", exportFile}, servers, nil, &out); err != nil {
		t.Fatalf("export registry failed: %v", err)
	}
	rawExport, err := os.ReadFile(exportFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawExport), "type: registry") {
		t.Fatalf("exported YAML missing canonical type: registry:\n%s", rawExport)
	}
	out.Reset()
	if err := runStateApplyCommand([]string{"--target", "gw", "-f", exportFile}, servers, nil, &out, true); err != nil {
		t.Fatalf("diff of exported registry YAML failed: %v", err)
	}

	// 2. Legacy dockerRegistry manifest normalizes to registry and creates with "registry".
	legacyFile := filepath.Join(t.TempDir(), "legacy.yaml")
	legacyYAML := `apiVersion: doops.sh/v1alpha1
kind: Credential
metadata:
  name: legacy-harbor
spec:
  scope: platform
  type: dockerRegistry
`
	if err := os.WriteFile(legacyFile, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runStateApplyCommand([]string{"--target", "gw", "-f", legacyFile}, servers, nil, &out, false); err != nil {
		t.Fatalf("apply legacy dockerRegistry failed: %v", err)
	}
	if createdType != "registry" {
		t.Fatalf("expected Gateway POST type=registry, got %q", createdType)
	}
}

func TestWave1StreamsJSONSingleObjectAndHelpExitZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"skill":"dosql","script":"scripts/dosql-read","exit_code":2,"duration_ms":12,"stdout":"","stderr":"syntax error"}`))
	}))
	defer srv.Close()

	binary, config := buildCredentialPreflightCLI(t, srv.URL)
	env := []string{"DOOPS_CONFIG=" + config}

	// 1. skill run --json & sql --json on failing script must emit single valid JSON on stdout with exit 1.
	for _, args := range [][]string{
		{"-session", "s1", "skill", "run", "--target", "gw-dev", "--skill", "dosql", "--script", "scripts/dosql-read", "--json"},
		{"-session", "s1", "sql", "--target", "gw-dev", "--credential", "db-ro", "--mode", "query", "--sql", "SELECT 1", "--json"},
	} {
		stdout, stderr, code := runCompiledDoops(t, binary, env, args...)
		if code != 1 {
			t.Fatalf("%v: exit=%d want 1 (stdout=%q stderr=%q)", args, code, stdout, stderr)
		}
		if !json.Valid([]byte(stdout)) {
			t.Fatalf("%v: stdout is not valid single JSON: %q", args, stdout)
		}
		if strings.Contains(stdout, "Error:") {
			t.Fatalf("%v: stdout polluted with Error text: %q", args, stdout)
		}
	}

	// 2. Errors across CLI commands must go to stderr, never stdout.
	for _, args := range [][]string{
		{"exec"},
		{"ask"},
		{"k8s"},
		{"sql"},
		{"skill", "run"},
		{"search", "--limit", "999"},
		{"monitor", "overview", "--bogus"},
		{"asset", "system", "list", "--bogus"},
		{"credential", "list"},
		{"task", "list"},
	} {
		stdout, stderr, code := runCompiledDoops(t, binary, env, args...)
		if code == 0 {
			t.Fatalf("%v unexpectedly exited 0", args)
		}
		if stdout != "" {
			t.Fatalf("%v polluted stdout on error: %q (stderr=%q)", args, stdout, stderr)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Fatalf("%v wrote empty stderr on error", args)
		}
	}

	// 3. Missing --target on exec must NOT pre-generate a session ID on stderr.
	_, execErr, _ := runCompiledDoops(t, binary, env, "exec")
	if strings.Contains(execErr, "[session]") {
		t.Fatalf("exec missing --target should not auto-generate session before validation: %q", execErr)
	}

	// 4. Every command and subcommand --help must exit 0 and print to stdout.
	helpCases := [][]string{
		{"--help"},
		{"guide", "--help"},
		{"admin", "--help"},
		{"admin", "user", "--help"},
		{"admin", "grant", "--help"},
		{"admin", "token", "--help"},
		{"admin", "instance", "--help"},
		{"admin", "proxy", "--help"},
		{"admin", "webhook", "--help"},
		{"upgrade", "--help"},
		{"upgrade", "status", "--help"},
		{"upgrade", "release", "--help"},
		{"upgrade", "policy", "--help"},
		{"upgrade", "rollout", "--help"},
		{"upgrade", "discover", "--help"},
		{"version", "--help"},
		{"session", "--help"},
		{"history", "--help"},
		{"web", "--help"},
		{"k8s", "--help"},
	}
	for _, args := range helpCases {
		stdout, stderr, code := runCompiledDoops(t, binary, env, args...)
		if code != 0 {
			t.Fatalf("%v exit=%d want 0 (stdout=%q stderr=%q)", args, code, stdout, stderr)
		}
		if strings.TrimSpace(stdout) == "" {
			t.Fatalf("%v wrote empty stdout", args)
		}
		if stderr != "" {
			t.Fatalf("%v polluted stderr: %q", args, stderr)
		}
	}

	// 5. upgrade --help advertises all 5 fleet subcommands; web --help clarifies cloud AI Skill session.
	upgHelp, _, _ := runCompiledDoops(t, binary, env, "upgrade", "--help")
	for _, sub := range []string{"status", "release", "policy", "rollout", "discover"} {
		if !strings.Contains(upgHelp, sub) {
			t.Fatalf("upgrade --help missing fleet subcommand %q:\n%s", sub, upgHelp)
		}
	}
	webHelp, _, _ := runCompiledDoops(t, binary, env, "web", "--help")
	if !strings.Contains(webHelp, "nginx-ops") {
		t.Fatalf("web --help should clarify cloud AI Skill (nginx-ops):\n%s", webHelp)
	}
}

func TestWave1TrailingFlagsFailClosedAndDoubleDashPassthrough(t *testing.T) {
	binary := buildDoopsCLIBinary(t)
	env := []string{"DOOPS_CONFIG=" + filepath.Join(t.TempDir(), "config.json")}

	failCases := [][]string{
		{"ask", "--target", "t", "deploy app", "--apply"},
		{"exec", "--target", "t", "echo", "hi", "--raw"},
		{"search", "--target", "t", "foo", "--kinds", "machine"},
		{"web", "--target", "t", "check site", "--mode", "apply"},
	}
	for _, args := range failCases {
		stdout, stderr, code := runCompiledDoops(t, binary, env, args...)
		if code != 2 {
			t.Fatalf("%v: exit=%d want 2 (stdout=%q stderr=%q)", args, code, stdout, stderr)
		}
		if stdout != "" {
			t.Fatalf("%v polluted stdout: %q", args, stdout)
		}
		if !strings.Contains(stderr, "after positional arguments") {
			t.Fatalf("%v unexpected stderr: %q", args, stderr)
		}
	}

	// With explicit "--", remote --raw flag must NOT be rejected by flag-order guard.
	_, stderr, code := runCompiledDoops(t, binary, env, "exec", "--target", "t", "--raw", "--", "echo", "--raw")
	if code == 2 && strings.Contains(stderr, "after positional arguments") {
		t.Fatalf("exec with explicit -- must allow remote flags: stderr=%q", stderr)
	}
}

func TestWave1HistoryFlagsAndBoundedOutput(t *testing.T) {
	dir := t.TempDir()
	histPath := filepath.Join(dir, "history-v2.jsonl")
	var b strings.Builder
	for i := 1; i <= 120; i++ {
		target := "alpha"
		if i%2 == 0 {
			target = "beta"
		}
		fmt.Fprintf(&b, `{"timestamp":"2027-01-01T00:00:%02dZ","target":%q,"session":"s-%d","command":"exec","source":"cli"}`+"\n", i%60, target, i)
	}
	if err := os.WriteFile(histPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default returns last 50 entries.
	var out bytes.Buffer
	if err := runHistoryCommandFromPath(nil, histPath, &out); err != nil {
		t.Fatalf("history default failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 50 {
		t.Fatalf("default history lines = %d, want 50", len(lines))
	}
	if !strings.Contains(lines[len(lines)-1], "s-120") {
		t.Fatalf("last entry should be s-120, got %q", lines[len(lines)-1])
	}

	// Filtered JSON with --limit 5.
	out.Reset()
	if err := runHistoryCommandFromPath([]string{"--target", "beta", "--limit", "5", "--json"}, histPath, &out); err != nil {
		t.Fatalf("history --json failed: %v", err)
	}
	var parsed struct {
		Entries       []HistoryEntry `json:"entries"`
		TotalReturned int            `json:"total_returned"`
		Truncated     bool           `json:"truncated"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid history JSON: %v (%s)", err, out.String())
	}
	if parsed.TotalReturned != 5 || len(parsed.Entries) != 5 || !parsed.Truncated {
		t.Fatalf("unexpected history JSON envelope: %+v", parsed)
	}
	for _, e := range parsed.Entries {
		if e.Target != "beta" {
			t.Fatalf("expected target=beta, got %q", e.Target)
		}
	}
}

func TestWave1K8SEqualsFlagsAndSessionAndRawOutput(t *testing.T) {
	req, err := buildK8SRequest([]string{"--target=prod", "-n=apps", "-session=k8s-s1", "--raw", "get", "pods"})
	if err != nil {
		t.Fatalf("buildK8SRequest failed: %v", err)
	}
	if req.Target != "prod" || req.Session != "k8s-s1" || !req.RawOutput {
		t.Fatalf("unexpected k8s request: %+v", req)
	}
	if req.Payload["namespace"] != "apps" || req.Payload["raw_output"] != true {
		t.Fatalf("unexpected k8s payload: %+v", req.Payload)
	}
}

func TestWave1CredentialPreflightRequiresSessionAndChecksGrantUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"credentials":[
			{"id":"cred_opaque","name":"app-secret","scope":"personal","type":"opaque","state":"active",
			 "grants":[{"id":"grant_1","state":"active","scope":{"use":"opaqueSecret"}}]}
		]}`))
	}))
	defer srv.Close()

	binary, config := buildCredentialPreflightCLI(t, srv.URL)
	env := []string{"DOOPS_CONFIG=" + config}
	manifest := writeCredentialPreflightManifest(t, `
apiVersion: doops.sh/v1
kind: DevelopmentCredentialRequirements
target: gw-dev
credentials:
  - credentialRef: app-secret
    use: database
`)

	// 1. Missing session must fail closed with exit 2 (no auto-generation).
	stdout, stderr, code := runCompiledDoops(t, binary, env, "credential", "preflight", "--manifest", manifest)
	if code != 2 {
		t.Fatalf("missing session exit=%d want 2 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if strings.Contains(stderr, "[session]") {
		t.Fatalf("preflight must not auto-generate session: %q", stderr)
	}

	// 2. Subcommand --session works, and mismatched grant.Scope.Use reports wrong_use_binding.
	stdout, stderr, code = runCompiledDoops(t, binary, env, "credential", "preflight", "--session", "pf-1", "--manifest", manifest)
	if code == 0 {
		t.Fatalf("mismatched grant use must fail: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, "status=wrong_use_binding") {
		t.Fatalf("expected status=wrong_use_binding, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestWave1AdminSecretOutFileAtomic0600AndRefusesSymlink(t *testing.T) {
	const tokenCanary = "dgw_user_secret_canary_99887766"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"` + tokenCanary + `","token_id":"tok_1","token_type":"user","username":"alice","issued_at":"2027-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	binary, config := buildCredentialPreflightCLI(t, srv.URL)
	env := []string{"DOOPS_CONFIG=" + config}

	outFile := filepath.Join(t.TempDir(), "alice.token")
	stdout, stderr, code := runCompiledDoops(t, binary, env, "admin", "token", "create", "--target", "gw-dev", "--user", "alice", "--out-file", outFile)
	if code != 0 {
		t.Fatalf("admin token create --out-file failed: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout, tokenCanary) || strings.Contains(stderr, tokenCanary) {
		t.Fatalf("secret leaked to stdout/stderr when --out-file used: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, "secret_file="+outFile) {
		t.Fatalf("expected secret_file= in stdout: %q", stdout)
	}
	info, err := os.Stat(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file perm = %o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(outFile)
	if err != nil || !strings.Contains(string(data), "token="+tokenCanary) {
		t.Fatalf("secret file missing token: %q, err=%v", data, err)
	}

	// Symlink target must be rejected.
	realTarget := filepath.Join(t.TempDir(), "real.txt")
	_ = os.WriteFile(realTarget, []byte("keep"), 0o600)
	symPath := filepath.Join(t.TempDir(), "link.token")
	if err := os.Symlink(realTarget, symPath); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretOutFile(symPath, []string{"token=abc"}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink refusal, got %v", err)
	}
}

func TestWave1PullGuardsExistingDirAndCOSSymlinkEscape(t *testing.T) {
	// 1. Existing .git directory refused unless force=true.
	existingGit := t.TempDir()
	if err := os.Mkdir(filepath.Join(existingGit, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkPullDestinationSafe(existingGit, false); err == nil {
		t.Fatal("checkPullDestinationSafe must refuse existing .git without --force")
	}
	if err := checkPullDestinationSafe(existingGit, true); err != nil {
		t.Fatalf("checkPullDestinationSafe with force=true should allow existing .git: %v", err)
	}

	// 2. COS download into os.Root refuses pre-existing symlink escape.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dest, "evil.txt")); err != nil {
		t.Fatal(err)
	}
	fileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pwned"))
	}))
	defer fileSrv.Close()
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := downloadPresignedIntoRoot(root, fileSrv.URL, "evil.txt", 5, false); err == nil {
		t.Fatal("downloadPresignedIntoRoot must refuse writing through symlink")
	}
	got, _ := os.ReadFile(outside)
	if string(got) != "untouched" {
		t.Fatalf("symlink target was modified: %q", got)
	}

	// 3. cosError attaches --storage gateway hint on cos_not_configured.
	if err := cosError(errors.New("cos_not_configured")); err == nil || !strings.Contains(err.Error(), "--storage gateway") {
		t.Fatalf("cosError missing --storage gateway hint: %v", err)
	}
}

func TestWave1ConfigHardeningAndWave2ApplyAndRawDetached(t *testing.T) {
	// 1. saveServers strips LLM.APIKey and sets 0700 state dir + 0600 file.
	dir := filepath.Join(t.TempDir(), "state")
	cfgPath := filepath.Join(dir, "config.json")
	t.Setenv("DOOPS_CONFIG", cfgPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"servers":[{"name":"n1","gateway":"https://gw.example","cluster":"c","instance":"i"}],"llm":{"api_key":"sk-legacy-leak","model":"m"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveServers([]Server{{Name: "n1", Gateway: "https://gw.example", Cluster: "c", Instance: "i"}}); err != nil {
		t.Fatalf("saveServers failed: %v", err)
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), "sk-legacy-leak") {
		t.Fatalf("saveServers persisted legacy LLM.APIKey: %s", rawCfg)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("state dir perm = %o, want 0700 (err=%v)", dirInfo.Mode().Perm(), err)
	}

	// 2. sql execute sends apply:true; query omits apply.
	var lastPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPayload = nil
		_ = json.NewDecoder(r.Body).Decode(&lastPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"skill":"dosql","script":"scripts/dosql-apply","exit_code":0,"stdout":"ok"}`))
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	auth := &AuthStore{}
	auth.SetGateway(srv.URL, "dgw_wave2_test_token_12345")
	_ = auth.Save()
	servers := []Server{{Name: "gw", Gateway: srv.URL, Cluster: "c", Instance: "i"}}
	var out bytes.Buffer
	if err := runSQLCommand([]string{"--target", "gw", "--credential", "db-rw", "--mode", "execute", "--sql", "UPDATE t SET x=1 WHERE id=1"}, "s1", servers, nil, &out); err != nil {
		t.Fatalf("sql execute failed: %v", err)
	}
	if lastPayload["apply"] != true {
		t.Fatalf("sql execute must send apply=true, got %+v", lastPayload)
	}
	if err := runSQLCommand([]string{"--target", "gw", "--credential", "db-ro", "--mode", "query", "--sql", "SELECT 1"}, "s1", servers, nil, &out); err != nil {
		t.Fatalf("sql query failed: %v", err)
	}
	if _, hasApply := lastPayload["apply"]; hasApply {
		t.Fatalf("sql query must not send apply=true, got %+v", lastPayload)
	}

	// 3. exec --bg --raw sends raw_output:true, suppresses wrapper text, and scrubs local token.
	const tokCanary = "dgw_detached_secret_token_xyz"
	var gotBgArgs map[string]any
	upgrader := websocket.Upgrader{}
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var req map[string]any
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			if req["method"] == "initialize" {
				res := agentInitializeResult()
				caps := res["capabilities"].(map[string]any)
				caps["gatewayProtocols"] = map[string]any{
					"detachedBackground": map[string]any{"schemaVersion": "doops.sh/detached-background/v1"},
				}
				_ = conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": res})
				continue
			}
			params := req["params"].(map[string]any)
			gotBgArgs = params["arguments"].(map[string]any)
			_ = conn.WriteJSON(map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/message",
				"params":  map[string]any{"request_id": req["id"], "kind": "raw", "data": "line1 " + tokCanary + "\n"},
			})
			_ = conn.WriteJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "WRAPPER_MUST_BE_SUPPRESSED"}},
				},
			})
		}
	}))
	defer wsSrv.Close()

	client := newGatewayTestClient(t, wsSrv.URL, "bg-raw")
	client.Token = tokCanary
	client.RawOutput = true
	defer client.Close()

	origStdout := os.Stdout
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wPipe
	bgErr := client.ExecBg("echo hi", "gw")
	_ = wPipe.Close()
	os.Stdout = origStdout
	var bgBuf bytes.Buffer
	_, _ = bgBuf.ReadFrom(rPipe)
	_ = rPipe.Close()

	if bgErr != nil {
		t.Fatalf("ExecBg --raw failed: %v", bgErr)
	}
	if gotBgArgs["raw_output"] != true {
		t.Fatalf("ExecBg --raw must pass raw_output=true, got %+v", gotBgArgs)
	}
	if strings.Contains(bgBuf.String(), "WRAPPER_MUST_BE_SUPPRESSED") {
		t.Fatalf("ExecBg --raw leaked wrapper text to stdout: %q", bgBuf.String())
	}
	if strings.Contains(bgBuf.String(), tokCanary) {
		t.Fatalf("ExecBg --raw leaked local token canary: %q", bgBuf.String())
	}
	if bgBuf.String() != "line1 [REDACTED]\n" {
		t.Fatalf("unexpected ExecBg --raw stdout: %q", bgBuf.String())
	}
}
