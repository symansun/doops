package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
)

func TestSkillExecValidationBoundaries(t *testing.T) {
	// Given invalid skill slugs, script traversal, and forbidden env vars,
	// When normalizeSkillExecRequest validates them,
	// Then every dangerous input is rejected fail-closed.
	cases := []struct {
		name string
		req  agentserver.SkillExecRequest
		want string
	}{
		{
			name: "invalid skill slug",
			req:  agentserver.SkillExecRequest{Skill: "../escape", Script: "scripts/run.sh"},
			want: "invalid_skill_slug",
		},
		{
			name: "script outside scripts dir",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "SKILL.md"},
			want: "invalid_skill_script",
		},
		{
			name: "script path traversal",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/../../etc/passwd"},
			want: "invalid_skill_script",
		},
		{
			name: "absolute script path",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "/etc/passwd"},
			want: "invalid_skill_script",
		},
		{
			name: "forbidden env NODE_OPTIONS",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/run.mjs", Env: map[string]string{"NODE_OPTIONS": "--require=/tmp/evil.js"}},
			want: "forbidden_skill_env",
		},
		{
			name: "forbidden env DOOPS_CRED_FILE override",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/run.sh", Env: map[string]string{"DOOPS_CRED_FILE_X": "/etc/shadow"}},
			want: "forbidden_skill_env",
		},
		{
			name: "forbidden env PATH",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/run.sh", Env: map[string]string{"PATH": "/tmp"}},
			want: "forbidden_skill_env",
		},
		{
			name: "invalid credential env key",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/run.sh", Credentials: map[string]string{"bad-key": "my-cred"}},
			want: "invalid_credential_env_key",
		},
		{
			name: "invalid credential resource name",
			req:  agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/run.sh", Credentials: map[string]string{"WRD_CRED": "https://evil.example/token"}},
			want: "invalid_credential_name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := agentserver.NormalizeSkillExecRequest(tc.req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestSkillExecSymlinkEscapeRejected(t *testing.T) {
	// Given a symlink inside scripts/ pointing outside the skill directory,
	// When resolveSkillExecCommand resolves it,
	// Then it rejects the escape.
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.sh")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\necho pwned\n"), 0700); err != nil {
		t.Fatal(err)
	}
	scriptsDir := filepath.Join(root, "demo", "scripts")
	if err := os.MkdirAll(scriptsDir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(scriptsDir, "escape.sh")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := agentserver.ResolveSkillExecCommand(root, "demo", "scripts/escape.sh", nil); err == nil || !strings.Contains(err.Error(), "escapes scripts/ boundary") {
		t.Fatalf("expected symlink escape rejection, got err=%v", err)
	}
}

func TestSkillExecOpaqueInjectionDoubleRedactionAndTimeoutShred(t *testing.T) {
	// Given a synced skill script and a runtime opaque 0600 credential file with synthetic canaries,
	// When executed via executeSkillScriptWithOpaqueFiles,
	// Then the script can consume DOOPS_CRED_FILE_WRD_CREDENTIAL, any leaked raw/URL/base64 canary
	// values in stdout/stderr are redacted, and timeout kills the process group cleanly.
	root := t.TempDir()
	scriptsDir := filepath.Join(root, "reverse-proxy-ops", "scripts")
	if err := os.MkdirAll(scriptsDir, 0700); err != nil {
		t.Fatal(err)
	}

	canaryPass := "synth-proxy-" + agentserver.RandomHex(8) + "+/="
	canaryURL := url.QueryEscape(canaryPass)
	canaryB64 := base64.StdEncoding.EncodeToString([]byte(canaryPass))

	scriptPath := filepath.Join(scriptsDir, "echo-check.sh")
	scriptBody := `#!/bin/sh
set -eu
test -n "${DOOPS_CRED_FILE_PROXY_CREDENTIAL:-}"
cat "$DOOPS_CRED_FILE_PROXY_CREDENTIAL"
echo "arg1=$1"
echo "raw=` + canaryPass + `"
echo "url=` + canaryURL + `" >&2
echo "b64=` + canaryB64 + `" >&2
`
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0700); err != nil {
		t.Fatal(err)
	}

	mat, err := agentserver.MaterializeRuntimeOpaqueCredential(context.Background(), agentserver.CredentialMaterializeRequest{
		SessionID:      "sess-skill-exec-test",
		CredentialID:   "cred_test",
		GrantID:        "grant_test",
		VersionID:      "ver_test",
		CredentialType: agentserver.CredentialTypeOpaque,
		RuntimeEnvOnly: true,
		Scope:          agentserver.CredentialGrantScope{Cluster: "cluster-a", Instance: "node-a", Namespace: "doops", Use: agentserver.CredentialUseOpaqueSecret},
	}, map[string]string{
		"base_url": "https://203.0.113.10:9443",
		"username": "skill-robot",
		"password": canaryPass,
	}, agentserver.RuntimeOpaquePayloadDigest([]byte(canaryPass)))
	if err != nil {
		t.Fatalf("materializeRuntimeOpaqueCredential: %v", err)
	}
	defer func() {
		_, _ = agentserver.CleanupRuntimeOpaqueCredential(agentserver.CredentialCleanupRequest{
			SessionID:      "sess-skill-exec-test",
			CredentialID:   "cred_test",
			GrantID:        "grant_test",
			VersionID:      "ver_test",
			RuntimeEnvOnly: true,
		})
	}()

	resp, err := executeSkillScriptWithOpaqueFiles(
		context.Background(),
		root,
		agentserver.SkillExecRequest{
			Skill:          "reverse-proxy-ops",
			Script:         "scripts/echo-check.sh",
			Args:           []string{"app.example.com"},
			TimeoutSeconds: 15,
		},
		map[string]string{"PROXY_CREDENTIAL": mat.ContextSocket},
		[]agentserver.SkillExecCredentialRefUsed{{EnvKey: "PROXY_CREDENTIAL", Credential: "ops-reverse-proxy"}},
	)
	if err != nil {
		t.Fatalf("executeSkillScriptWithOpaqueFiles: %v", err)
	}
	if !resp.OK || resp.ExitCode != 0 {
		t.Fatalf("expected exit 0, got ok=%v code=%d stderr=%q", resp.OK, resp.ExitCode, resp.Stderr)
	}
	if !strings.Contains(resp.Stdout, "arg1=app.example.com") {
		t.Fatalf("expected arg1 in stdout, got %q", resp.Stdout)
	}
	for _, forbidden := range []string{canaryPass, canaryURL, canaryB64} {
		if strings.Contains(resp.Stdout, forbidden) || strings.Contains(resp.Stderr, forbidden) {
			t.Fatalf("canary %q leaked into output: stdout=%q stderr=%q", forbidden, resp.Stdout, resp.Stderr)
		}
	}
	if resp.RedactedSecretHits < 3 {
		t.Fatalf("expected >= 3 redacted secret hits, got %d", resp.RedactedSecretHits)
	}

	// Verify timeout terminates subprocess group promptly.
	sleepScript := filepath.Join(scriptsDir, "slow.sh")
	if err := os.WriteFile(sleepScript, []byte("#!/bin/sh\nsleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	timeoutResp, err := executeSkillScriptWithOpaqueFiles(
		ctx,
		root,
		agentserver.SkillExecRequest{Skill: "reverse-proxy-ops", Script: "scripts/slow.sh", TimeoutSeconds: 5},
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("timeout run returned unexpected error: %v", err)
	}
	if timeoutResp.OK {
		t.Fatalf("expected timeout response OK=false, got %+v", timeoutResp)
	}
}

func TestLocalSkillExecBrokerEndToEndAcquireExecuteShredRelease(t *testing.T) {
	// Given an active session bound to the 0600 UDS broker with mocked Gateway reverse RPCs,
	// When handleSkillExecMCPCall invokes a synced Skill script with a managed credential,
	// Then acquire -> exec -> local shred -> release all execute in order with zero residual files or secret leaks.
	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)
	sockPath := filepath.Join("/tmp", "doops-skillexec-"+agentserver.RandomHex(6)+".sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv(agentserver.EnvInventorySearchSock, sockPath)

	scriptsDir := filepath.Join(skillsRoot, "reverse-proxy-ops", "scripts")
	if err := os.MkdirAll(scriptsDir, 0700); err != nil {
		t.Fatal(err)
	}
	canaryVal := "broker-canary-" + agentserver.RandomHex(8)
	scriptPath := filepath.Join(scriptsDir, "proxy-test.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nset -eu\ntest -f \"$DOOPS_CRED_FILE_PROXY_CREDENTIAL\"\necho \"domain=$1\"\ncat \"$DOOPS_CRED_FILE_PROXY_CREDENTIAL\"\n"), 0700); err != nil {
		t.Fatal(err)
	}

	var acquiredFile string
	var acquiredCalled, releasedCalled bool
	var releasedStatus string

	unbind := agentserver.BindSessionInventorySearch("sess-broker-1", "srch_test_token", func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		switch method {
		case agentserver.GatewayOpaqueAcquireMethod:
			acquiredCalled = true
			mat, err := agentserver.MaterializeRuntimeOpaqueCredential(ctx, agentserver.CredentialMaterializeRequest{
				SessionID:      "sess-broker-1",
				CredentialID:   "cred_proxy",
				GrantID:        "grant_proxy",
				VersionID:      "ver_proxy",
				CredentialType: agentserver.CredentialTypeOpaque,
				RuntimeEnvOnly: true,
				Scope:          agentserver.CredentialGrantScope{Cluster: "cluster-a", Instance: "node-a", Namespace: "doops", Use: agentserver.CredentialUseOpaqueSecret},
			}, map[string]string{"password": canaryVal}, agentserver.RuntimeOpaquePayloadDigest([]byte(canaryVal)))
			if err != nil {
				return nil, err
			}
			acquiredFile = mat.ContextSocket
			return json.Marshal(agentserver.GatewayOpaqueAcquireResult{
				Leases: []agentserver.GatewayOpaqueLeaseDescriptor{{
					LeaseID:        "oplease_1",
					EnvKey:         "PROXY_CREDENTIAL",
					CredentialName: "ops-reverse-proxy",
					CredentialID:   "cred_proxy",
					GrantID:        "grant_proxy",
					VersionID:      "ver_proxy",
					Namespace:      "doops",
					FilePath:       mat.ContextSocket,
				}},
			})
		case agentserver.GatewayOpaqueReleaseMethod:
			releasedCalled = true
			raw, _ := json.Marshal(params)
			var rel agentserver.GatewayOpaqueReleaseParams
			_ = json.Unmarshal(raw, &rel)
			releasedStatus = rel.Status
			return json.RawMessage(`{"released":1}`), nil
		case protocol.GatewayAuditSubcommandMethod:
			raw, _ := json.Marshal(params)
			if strings.Contains(string(raw), canaryVal) {
				t.Errorf("canary secret leaked into skill_exec subcommand audit: %s", string(raw))
			}
			var sub protocol.AuditSubcommandParams
			if err := json.Unmarshal(raw, &sub); err != nil {
				t.Errorf("unmarshal skill_exec audit params: %v", err)
			}
			if sub.Action != "ai:skill" || sub.Status != "success" {
				t.Errorf("unexpected skill_exec audit payload: %+v", sub)
			}
			return json.RawMessage(`{"ok":true}`), nil
		default:
			t.Fatalf("unexpected reverse RPC method: %s", method)
			return nil, nil
		}
	})
	defer unbind()

	rawArgs, _ := json.Marshal(agentserver.SkillExecRequest{
		Skill:       "reverse-proxy-ops",
		Script:      "scripts/proxy-test.sh",
		Args:        []string{"app.example.com"},
		Credentials: map[string]string{"PROXY_CREDENTIAL": "ops-reverse-proxy"},
	})
	out, err := agentserver.HandleSkillExecMCPCall(context.Background(), "sess-broker-1", rawArgs)
	if err != nil {
		t.Fatalf("handleSkillExecMCPCall: %v", err)
	}
	if !acquiredCalled || !releasedCalled || releasedStatus != "success" {
		t.Fatalf("expected acquire+release(success), got acquire=%v release=%v status=%q", acquiredCalled, releasedCalled, releasedStatus)
	}
	if strings.Contains(out, canaryVal) {
		t.Fatalf("canary secret leaked into MCP response: %s", out)
	}
	if !strings.Contains(out, "domain=app.example.com") || !strings.Contains(out, "[REDACTED_CREDENTIAL]") {
		t.Fatalf("expected domain output and redaction marker, got: %s", out)
	}
	if _, statErr := os.Stat(acquiredFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected opaque credential file %s to be shredded after exit, statErr=%v", acquiredFile, statErr)
	}
}

func TestParseTargetSkillRunPath(t *testing.T) {
	c, i, s, ok := parseTargetSkillRunPath("/v1/targets/cluster-a/node-a/skills/reverse-proxy-ops/run")
	if !ok || c != "cluster-a" || i != "node-a" || s != "reverse-proxy-ops" {
		t.Fatalf("unexpected parse result: c=%q i=%q s=%q ok=%v", c, i, s, ok)
	}
	for _, bad := range []string{
		"/v1/targets/cluster-a/node-a/skills/../run",
		"/v1/targets/cluster-a/node-a/other/foo/run",
		"/v1/targets/cluster-a/node-a/skills/BAD_SLUG/run",
		"/v1/targets",
	} {
		if _, _, _, ok := parseTargetSkillRunPath(bad); ok {
			t.Fatalf("expected path %q to be rejected", bad)
		}
	}
}

func TestRuntimeOpaqueMaterializationAvoidsSessionSelfDeadlock(t *testing.T) {
	// Given a runtime_env_only=true credential materialization/cleanup called while
	// doops_agent_prompt already holds the session lease on the target Agent,
	// When resourceKeyForTool resolves its lock key,
	// Then it uses a concurrent query:runtime-opaque key instead of target-mutation
	// so interactive AI chat mcp_doops_skill_exec never deadlocks against itself.
	runtimeArgs := json.RawMessage(`{"session_id":"sess-1","runtime_env_only":true}`)
	gotMat := resourceKeyForTool(ActionCredentialUse, "doops_credential_materialize", runtimeArgs, "cluster-a", "node-a")
	if !strings.HasPrefix(gotMat, "query:runtime-opaque:") || !isConcurrentQuery(ActionCredentialUse, gotMat) {
		t.Fatalf("expected concurrent runtime-opaque key, got %q", gotMat)
	}
	gotClean := resourceKeyForTool(ActionCredentialRevoke, "doops_credential_cleanup", runtimeArgs, "cluster-a", "node-a")
	if !strings.HasPrefix(gotClean, "query:runtime-opaque:") || !isConcurrentQuery(ActionCredentialRevoke, gotClean) {
		t.Fatalf("expected concurrent runtime-opaque cleanup key, got %q", gotClean)
	}
	// Non-runtime-env-only (K8s Secret) materialization keeps target-mutation exclusive lock.
	secretArgs := json.RawMessage(`{"session_id":"sess-1"}`)
	gotSecret := resourceKeyForTool(ActionCredentialUse, "doops_credential_materialize", secretArgs, "cluster-a", "node-a")
	if gotSecret != "target-mutation:cluster-a/node-a" {
		t.Fatalf("expected target-mutation for K8s Secret materialization, got %q", gotSecret)
	}
}

func TestSkillExecInternalSystemEnvAllowlist(t *testing.T) {
	// Given internal monitor system_env keys,
	// When validated by isAllowedInternalSkillSystemEnvKey and buildMonitorSkillSystemEnv,
	// Then DOOPS_TARGET_*/DOOPS_RUN_ID/DOOPS_INPUT_*/catalog DOOPS_* are allowed while
	// DOOPS_CRED_FILE_*/DOOPS_TOKEN*/DOOPS_AGENT_*/PATH/NODE_OPTIONS are rejected.
	for _, allowed := range []string{"DOOPS_TARGET_CLUSTER", "DOOPS_TARGET_INSTANCE", "DOOPS_RUN_ID", "DOOPS_INPUT_DOMAIN", "DOOPS_CATALOG_SITES"} {
		if !agentserver.IsAllowedInternalSkillSystemEnvKey(allowed) {
			t.Fatalf("expected %q to be allowed in internal system_env", allowed)
		}
	}
	for _, blocked := range []string{"DOOPS_CRED_FILE_WRD", "DOOPS_TOKEN", "DOOPS_AGENT_SECRET", "DOOPS_SKILL_DIR", "PATH", "NODE_OPTIONS", "LD_PRELOAD"} {
		if agentserver.IsAllowedInternalSkillSystemEnvKey(blocked) {
			t.Fatalf("expected %q to be blocked in internal system_env", blocked)
		}
	}

	env := buildMonitorSkillSystemEnv(
		monitorTargetRef{Cluster: "cluster-a", Instance: "node-a"},
		"run_123",
		map[string]string{"DOMAIN": "app.example.com"},
		map[string]string{"DOOPS_CATALOG_SITES": "5", "DOOPS_CRED_FILE_X": "/tmp/evil"},
	)
	if env["DOOPS_TARGET_CLUSTER"] != "cluster-a" || env["DOOPS_RUN_ID"] != "run_123" || env["DOOPS_INPUT_DOMAIN"] != "app.example.com" || env["DOOPS_CATALOG_SITES"] != "5" {
		t.Fatalf("unexpected monitor system env: %+v", env)
	}
	if _, leaked := env["DOOPS_CRED_FILE_X"]; leaked {
		t.Fatalf("DOOPS_CRED_FILE_* must never pass through buildMonitorSkillSystemEnv: %+v", env)
	}
}

func TestSkillExecInspectionQueueBudget(t *testing.T) {
	t.Setenv("DOOPS_MAX_WS_MESSAGE_BYTES", "")
	limit := agentserver.MonitorSkillOutputLimit()
	queue := newGatewayMessageQueue(newGatewayMessageBudget(gatewayMessageBudgetMaxBytes), agentserver.GatewayMessageQueueMaxBytes, 1, "")
	payload := make([]byte, limit+1)
	if err := queue.enqueue(gatewayWSMessage{Raw: payload[:limit]}); err != nil {
		t.Fatalf("inspection response at the limit must fit the queue: %v", err)
	}
	if _, ok, err := queue.dequeue(); !ok || err != nil {
		t.Fatalf("dequeue inspection response: ok=%v err=%v", ok, err)
	}
	if err := queue.enqueue(gatewayWSMessage{Raw: payload}); !errors.Is(err, errGatewayMessageQueueFull) {
		t.Fatalf("one byte beyond the inspection limit must exceed the queue budget: %v", err)
	}
}

func TestSkillExecInspectionOutputLimits(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	req := agentserver.SkillExecRequest{Skill: "demo", Script: "scripts/inspect.sh"}
	if err := os.WriteFile(filepath.Join(dir, req.Script), []byte("cat sample.json\n"), 0700); err != nil {
		t.Fatal(err)
	}
	sample := `{"sample":"` + strings.Repeat("x", agentserver.SkillExecMaxOutputBytes+1024) + `"}`
	if err := os.WriteFile(filepath.Join(dir, "sample.json"), []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOOPS_MAX_WS_MESSAGE_BYTES", "1048576")
	ordinary, err := executeSkillScriptWithOpaqueFiles(context.Background(), root, req, nil, nil)
	if err != nil || !ordinary.OK || !ordinary.Truncated || ordinary.Stdout != sample[:agentserver.SkillExecMaxOutputBytes] {
		t.Fatalf("ordinary output: err=%v truncated=%v bytes=%d", err, ordinary.Truncated, len(ordinary.Stdout))
	}
	env := map[string]string{"DOOPS_RUN_ID": "run_fixture"}
	inspection, err := agentserver.ExecuteSkillScriptWithOpaqueFilesAndSystemEnv(context.Background(), root, req, nil, nil, env)
	if err != nil || !inspection.OK || inspection.Truncated || inspection.Stdout != sample {
		t.Fatalf("inspection output: err=%v truncated=%v bytes=%d", err, inspection.Truncated, len(inspection.Stdout))
	}

	args, err := json.Marshal(agentserver.InternalSkillExecToolParams{SkillExecRequest: req, SystemEnv: env})
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{len(sample) - 1, len(sample) + 1} { // raw output or only the encoded reply exceeds the limit
		t.Setenv("DOOPS_MAX_WS_MESSAGE_BYTES", strconv.Itoa(limit))
		var reply api.JSONRPCResponse
		agentserver.HandleToolSkillExec(&agentserver.Gateway{SkillsRoot: root}, agentserver.ToolInvocation{
			Ctx: context.Background(), ReqID: 1, Args: args,
			WriteJSON: func(v any) { reply = v.(api.JSONRPCResponse) },
		})
		if reply.Result != nil || reply.Error == nil || reply.Error.Message != "inspection_skill_output_too_large" {
			t.Fatalf("inspection exceeding %d bytes should return only an explicit error, got %v", limit, reply.Error)
		}
	}
}

func TestSkillExecRedactionPreservesLargeOutputAndMetadataKeys(t *testing.T) {
	canaryHost := "198.51.100.42"
	canaryPass := "CanarySecretPass#998877"
	mat, err := agentserver.MaterializeRuntimeOpaqueCredential(context.Background(), agentserver.CredentialMaterializeRequest{
		SessionID:      "sess-redact-meta-test",
		CredentialID:   "cred_test_redact_meta",
		GrantID:        "grant_test_redact_meta",
		VersionID:      "ver_test_redact_meta",
		CredentialType: agentserver.CredentialTypeOpaque,
		RuntimeEnvOnly: true,
		Scope:          agentserver.CredentialGrantScope{Cluster: "cluster-a", Instance: "node-a", Namespace: "doops", Use: agentserver.CredentialUseOpaqueSecret},
	}, map[string]string{
		"host":     canaryHost,
		"username": "skill-robot",
		"password": canaryPass,
	}, agentserver.RuntimeOpaquePayloadDigest([]byte(canaryPass)))
	if err != nil {
		t.Fatalf("materializeRuntimeOpaqueCredential: %v", err)
	}
	defer func() {
		_, _ = agentserver.CleanupRuntimeOpaqueCredential(agentserver.CredentialCleanupRequest{
			SessionID:      "sess-redact-meta-test",
			CredentialID:   "cred_test_redact_meta",
			GrantID:        "grant_test_redact_meta",
			VersionID:      "ver_test_redact_meta",
			RuntimeEnvOnly: true,
		})
	}()

	secrets := agentserver.CollectOpaqueSecretValues(map[string]string{"DEVICE_CRED": mat.ContextSocket})
	prefix := strings.Repeat("A", 1600)
	sample := prefix + "\nhost=" + canaryHost + " secret=" + canaryPass + "\n{\"status\":\"pass\"}"
	out, hits := agentserver.RedactSkillExecOutput(sample, secrets)
	if hits == 0 {
		t.Fatalf("expected at least 1 secret redaction hit")
	}
	if strings.Contains(out, canaryPass) {
		t.Fatalf("canary password leaked in output")
	}
	if !strings.Contains(out, canaryHost) {
		t.Fatalf("expected non-secret host metadata %q to be preserved, got %q", canaryHost, out)
	}
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("expected >1200-byte output not to be truncated (len=%d)", len(out))
	}
}

func TestSkillExecBrokerEnforcesApplyModeAndInjectsMCPBrokerEnv(t *testing.T) {
	skillsRoot := t.TempDir()
	wsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)
	t.Setenv("WORKSPACE", wsRoot)
	sockPath := filepath.Join("/tmp", "doops-dosql-"+agentserver.RandomHex(6)+".sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	t.Setenv(agentserver.EnvInventorySearchSock, sockPath)

	skillDir := filepath.Join(skillsRoot, "dosql", "scripts")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	readScript := filepath.Join(skillDir, "dosql-read")
	applyScript := filepath.Join(skillDir, "dosql-apply")
	customApplyScript := filepath.Join(skillDir, "custom-mutate.sh")
	for _, s := range []string{readScript, applyScript, customApplyScript} {
		body := "#!/bin/sh\nset -eu\nprintf 'apply=%s ws=%s cred=%s\\n' \"${DOOPS_SESSION_APPLY:-}\" \"${DOOPS_WORKSPACE_ROOT:-}\" \"${DOOPS_CRED_FILE_DB:-}\"\n"
		if err := os.WriteFile(s, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	policyBytes := []byte(`{"apply_scripts":["scripts/dosql-apply","scripts/custom-mutate.sh"]}`)
	if err := os.WriteFile(filepath.Join(skillsRoot, "dosql", agentserver.SkillExecPolicyFileName), policyBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var acquireCalls int
	canarySecret := "CanaryDbApplyGate#2027"
	mockGateway := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		switch method {
		case agentserver.GatewayOpaqueAcquireMethod:
			acquireCalls++
			mat, err := agentserver.MaterializeRuntimeOpaqueCredential(ctx, agentserver.CredentialMaterializeRequest{
				SessionID:      "sess-apply-gate",
				CredentialID:   "cred_db_gate",
				GrantID:        "grant_db_gate",
				VersionID:      "ver_db_gate",
				CredentialType: agentserver.CredentialTypeOpaque,
				RuntimeEnvOnly: true,
				Scope:          agentserver.CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "doops", Use: agentserver.CredentialUseDatabase},
			}, map[string]string{"password": canarySecret}, agentserver.RuntimeOpaquePayloadDigest([]byte(canarySecret)))
			if err != nil {
				return nil, err
			}
			return json.Marshal(agentserver.GatewayOpaqueAcquireResult{
				Leases: []agentserver.GatewayOpaqueLeaseDescriptor{{
					LeaseID:        "lease_db_gate",
					EnvKey:         "DB",
					CredentialName: "agentcloud-mysql-dosql",
					CredentialID:   mat.CredentialID,
					GrantID:        mat.GrantID,
					VersionID:      mat.VersionID,
					FilePath:       mat.ContextSocket,
				}},
			})
		case agentserver.GatewayOpaqueReleaseMethod:
			return json.RawMessage(`{"released":1}`), nil
		default:
			return nil, errors.New("unexpected method: " + method)
		}
	}

	// 1. Read-only session (ApplyMode=false) must block both dosql-apply and
	// manifest-declared custom-mutate.sh BEFORE calling Gateway opaque_acquire.
	unbindRO := agentserver.BindSessionInventorySearchWithOptions("sess-ro-1", "tok-ro", false, mockGateway)
	defer unbindRO()

	for _, blockedScript := range []string{"scripts/dosql-apply", "scripts/custom-mutate.sh"} {
		_, err := agentserver.CallLocalSkillExecBroker(context.Background(), "sess-ro-1", agentserver.SkillExecRequest{
			Skill:       "dosql",
			Script:      blockedScript,
			Credentials: map[string]string{"DB": "agentcloud-mysql-dosql"},
		})
		if err == nil || !strings.Contains(err.Error(), "skill_exec_apply_required") {
			t.Fatalf("expected 403 skill_exec_apply_required for %s in read-only session, got %v", blockedScript, err)
		}
	}
	if acquireCalls != 0 {
		t.Fatalf("read-only session must fail closed before requesting Gateway credential lease (acquireCalls=%d)", acquireCalls)
	}

	// Read-only script in read-only session succeeds with use=database credential and DOOPS_SESSION_APPLY=0.
	roResp, err := agentserver.CallLocalSkillExecBroker(context.Background(), "sess-ro-1", agentserver.SkillExecRequest{
		Skill:       "dosql",
		Script:      "scripts/dosql-read",
		Credentials: map[string]string{"DB": "agentcloud-mysql-dosql"},
	})
	if err != nil || !roResp.OK {
		t.Fatalf("dosql-read failed in read-only session: err=%v resp=%+v", err, roResp)
	}
	if !strings.Contains(roResp.Stdout, "apply=0") || !strings.Contains(roResp.Stdout, filepath.Join(agentserver.WorkspaceRoot(), "sess-ro-1")) {
		t.Fatalf("unexpected dosql-read env output: %q", roResp.Stdout)
	}
	if acquireCalls != 1 {
		t.Fatalf("expected 1 acquire call for dosql-read, got %d", acquireCalls)
	}

	// 2. Apply session (ApplyMode=true) permits scripts/dosql-apply and sets DOOPS_SESSION_APPLY=1.
	unbindApply := agentserver.BindSessionInventorySearchWithOptions("sess-apply-1", "tok-apply", true, mockGateway)
	defer unbindApply()

	applyResp, err := agentserver.CallLocalSkillExecBroker(context.Background(), "sess-apply-1", agentserver.SkillExecRequest{
		Skill:       "dosql",
		Script:      "scripts/dosql-apply",
		Credentials: map[string]string{"DB": "agentcloud-mysql-dosql"},
	})
	if err != nil || !applyResp.OK {
		t.Fatalf("dosql-apply failed in apply session: err=%v resp=%+v", err, applyResp)
	}
	if !strings.Contains(applyResp.Stdout, "apply=1") {
		t.Fatalf("expected DOOPS_SESSION_APPLY=1 in apply session, got %q", applyResp.Stdout)
	}

	// 3. Stdio plugin MCP settings receive non-secret DOOPS_BROKER_SOCKET and DOOPS_WORKSPACE_ROOT_BASE.
	setting := agentserver.McpEntryToDoagentSetting(agentserver.AgentMCPServerEntry{
		Name:      "dosql",
		Transport: "stdio",
		Command:   "python3",
		Args:      []string{"${SKILL_DIR}/mcp/server.py"},
	})
	envMap, ok := setting["env"].(map[string]string)
	if !ok {
		t.Fatalf("expected env map on stdio MCP setting, got %#v", setting["env"])
	}
	if envMap["DOOPS_BROKER_SOCKET"] != agentserver.InventorySearchSocketPath() {
		t.Fatalf("DOOPS_BROKER_SOCKET = %q, want %q", envMap["DOOPS_BROKER_SOCKET"], agentserver.InventorySearchSocketPath())
	}
	if envMap["DOOPS_WORKSPACE_ROOT_BASE"] != agentserver.WorkspaceRoot() {
		t.Fatalf("DOOPS_WORKSPACE_ROOT_BASE = %q, want %q", envMap["DOOPS_WORKSPACE_ROOT_BASE"], agentserver.WorkspaceRoot())
	}
}
