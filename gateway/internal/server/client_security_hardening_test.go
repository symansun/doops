package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/protocol"
)

func TestNginxOpsAllowlistAndWebhookWebsiteScenario(t *testing.T) {
	cases := map[string]bool{
		"":              true,
		"k8s":           true,
		"image-build":   true,
		"nginx-ops":     false,
		"doweb":         false,
		"dosql":         false,
		"custom-plugin": false,
	}
	for skill, want := range cases {
		if got := automaticHelmCredentialEligible(ActionExec, skill); got != want {
			t.Errorf("automaticHelmCredentialEligible(ActionExec, %q) = %v, want %v", skill, got, want)
		}
		if got := automaticHelmCredentialEligible(ActionAsk, skill); got {
			t.Errorf("automaticHelmCredentialEligible(ActionAsk, %q) = true, want false", skill)
		}
	}

	for _, skill := range []string{"nginx-ops", "doweb"} {
		args, _ := json.Marshal(map[string]any{"skill": skill, "operation": "apply"})
		meta := classifyToolExecutionActivity("doops_agent_prompt", ActionExec, args)
		if meta.Scenario != "website" {
			t.Errorf("classifyToolExecutionActivity(skill=%q) scenario = %q, want website", skill, meta.Scenario)
		}
	}
}

func TestNonApplyCredentialMaterializationHardBlocked(t *testing.T) {
	for _, op := range []string{"", "ask", "status"} {
		if err := agentserver.ValidatePromptCredentialAccess(op, true); err == nil {
			t.Fatalf("expected validatePromptCredentialAccess(%q, true) to fail", op)
		}
	}
	if err := agentserver.ValidatePromptCredentialAccess("apply", true); err != nil {
		t.Fatalf("expected validatePromptCredentialAccess(apply, true) to succeed, got %v", err)
	}
	if err := agentserver.ValidatePromptCredentialAccess("ask", false); err != nil {
		t.Fatalf("expected validatePromptCredentialAccess(ask, false) to succeed, got %v", err)
	}

	h := &GatewayHub{}
	_, err := h.resolveExplicitCredentials(TokenAuth{UserID: "u1"}, "c1", "i1", "inspect", []string{"db-cred"}, ActionAsk, "")
	if err == nil || err != ErrCredentialForbidden {
		t.Fatalf("expected resolveExplicitCredentials on ActionAsk to reject with ErrCredentialForbidden, got %v", err)
	}
}

func TestStreamRedactorCrossChunkAndRawOutputBoundary(t *testing.T) {
	// Cross-chunk password and multi-line PEM redaction via StreamSecretRedactor.
	var fullOut strings.Builder
	fullRedactor := protocol.NewStreamSecretRedactor(protocol.StreamRedactionFull, nil, func(s string) {
		fullOut.WriteString(s)
	})
	chunks := []string{
		"{\"ok\":true,\"status\":\"healthy\"}\npassw",
		"ord=CrossChunkSecretValue123\n-----BEGIN RSA ",
		"PRIVATE KEY-----\nMIIEowIBAAKCAQEAtestbodyline\n-----END RSA PRIVATE KEY-----\ntail_token=FinalTailSecret999",
	}
	for _, c := range chunks {
		if _, err := fullRedactor.Write([]byte(c)); err != nil {
			t.Fatalf("fullRedactor.Write: %v", err)
		}
	}
	if err := fullRedactor.Flush(); err != nil {
		t.Fatalf("fullRedactor.Flush: %v", err)
	}
	gotFull := fullOut.String()
	for _, canary := range []string{"CrossChunkSecretValue123", "MIIEowIBAAKCAQEAtestbodyline", "FinalTailSecret999"} {
		if strings.Contains(gotFull, canary) {
			t.Fatalf("full stream redactor leaked canary %q in %q", canary, gotFull)
		}
	}
	if !strings.Contains(gotFull, "[REDACTED PRIVATE KEY]") {
		t.Fatalf("expected PEM replacement marker in %q", gotFull)
	}

	// Raw output mode preserves benign JSON KV while still redacting high-confidence tokens and PEMs.
	syntheticSKToken := strings.Join([]string{"sk", "1234567890abcdefghijklmnop"}, "-")
	rawPayload := "{\"password\":\"benign-json-field\",\"api_key\":\"" + syntheticSKToken + "\"}\n"
	var rawOut strings.Builder
	if err := agentserver.StreamCommandOutputWithMode(strings.NewReader(rawPayload), func(ev agentserver.NotificationEvent) {
		rawOut.WriteString(ev.Data)
	}, true); err != nil {
		t.Fatalf("streamCommandOutputWithMode(raw): %v", err)
	}
	if !strings.Contains(rawOut.String(), `"password":"benign-json-field"`) {
		t.Fatalf("raw mode unexpectedly altered generic JSON field: %q", rawOut.String())
	}
	if strings.Contains(rawOut.String(), syntheticSKToken) {
		t.Fatalf("raw mode leaked high-confidence sk- token: %q", rawOut.String())
	}

	// sshRedactingWriter flushes tail and scrubs cross-chunk password.
	var sshOut strings.Builder
	w := agentserver.NewSSHRedactingWriterWithMode([]string{"ssh-secret-canary-42"}, false, func(s string) { sshOut.WriteString(s) })
	_, _ = w.Write([]byte("line1 ssh-sec"))
	_, _ = w.Write([]byte("ret-canary-42\npassword=SSHCrossChunk999"))
	w.Flush()
	if strings.Contains(sshOut.String(), "ssh-secret-canary-42") || strings.Contains(sshOut.String(), "SSHCrossChunk999") {
		t.Fatalf("sshRedactingWriter leaked secret: %q", sshOut.String())
	}

	// handleFileRead redacts secret patterns from file content.
	wsRoot := t.TempDir()
	t.Setenv("DOOPS_WORKSPACE_ROOT", wsRoot)
	sessDir := filepath.Join(wsRoot, "s-file-read")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatalf("mkdir session dir: %v", err)
	}
	secretFile := filepath.Join(sessDir, "app.env")
	secretFileBody := "APP_ENV=prod\nDB_PASSWORD=FileReadSecretCanary88\nAPI_KEY=" + syntheticSKToken + "\n"
	if err := os.WriteFile(secretFile, []byte(secretFileBody), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	args, _ := json.Marshal(map[string]any{"session_id": "s-file-read", "path": "app.env"})
	fileOut, err := agentserver.HandleFileRead(args)
	if err != nil {
		t.Fatalf("handleFileRead failed: %v", err)
	}
	if strings.Contains(fileOut, "FileReadSecretCanary88") || strings.Contains(fileOut, syntheticSKToken) {
		t.Fatalf("handleFileRead leaked secret into response: %s", fileOut)
	}
	if !strings.Contains(fileOut, "APP_ENV=prod") {
		t.Fatalf("handleFileRead dropped benign line: %s", fileOut)
	}
}

func TestHandleToolSSHEnforcesDefaultAndOptInGuards(t *testing.T) {
	dispatcher.ClearSyncedPolicy()
	t.Setenv(dispatcher.EnabledGuardsEnv, "")
	t.Setenv(dispatcher.DisabledGuardsEnv, "")
	gw := agentserver.NewGateway()
	invoke := func(cmd string) string {
		args, _ := json.Marshal(map[string]any{
			"session_id": "s-ssh-guard",
			"host":       "127.0.0.1",
			"port":       1,
			"user":       "ops",
			"command":    []string{cmd},
		})
		var got map[string]any
		gw.HandleToolSSH(agentserver.ToolInvocation{
			Ctx:   context.Background(),
			ReqID: 7,
			Args:  args,
			WriteJSON: func(v interface{}) {
				b, _ := json.Marshal(v)
				_ = json.Unmarshal(b, &got)
			},
		})
		b, _ := json.Marshal(got)
		return string(b)
	}

	// Default open mode blocks rm -rf / and lets optional guards pass through to SSH.
	if out := invoke("rm -rf /"); !strings.Contains(out, "blocked_command") {
		t.Fatalf("expected default open handleToolSSH(rm -rf /) to fail with blocked_command, got %s", out)
	}
	for _, cmd := range []string{"cat /etc/shadow", "kubectl get secret db -o custom-columns=D:.data"} {
		if out := invoke(cmd); strings.Contains(out, "blocked_command") {
			t.Fatalf("expected default open handleToolSSH(%q) not to trigger blocked_command, got %s", cmd, out)
		}
	}

	// Opt-in guards block before reaching SSH.
	t.Setenv(dispatcher.EnabledGuardsEnv, dispatcher.RuleDenyCredFileRead+","+dispatcher.RuleDenyK8SSecretRead)
	for _, cmd := range []string{"cat /etc/shadow", "rm -rf /", "kubectl get secret db -o custom-columns=D:.data"} {
		if out := invoke(cmd); !strings.Contains(out, "blocked_command") {
			t.Fatalf("expected opt-in handleToolSSH(%q) to fail with blocked_command, got %s", cmd, out)
		}
	}
}

func TestSSHHostKeyDefaultEnvModes(t *testing.T) {
	genKey := func(t *testing.T) ssh.PublicKey {
		t.Helper()
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate ed25519 key: %v", err)
		}
		sshPub, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatalf("ssh.NewPublicKey: %v", err)
		}
		return sshPub
	}
	key1 := genKey(t)
	key2 := genKey(t)
	addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 22}

	// accept-new: records on first connect, rejects mismatch on second connect.
	khStrict := filepath.Join(t.TempDir(), "known_hosts_strict")
	t.Setenv("DOOPS_SSH_HOSTKEY_DEFAULT", "accept-new")
	cbStrict, err := agentserver.NewSSHHostKeyCallback(agentserver.SshDialSpec{KnownHostsFile: khStrict})
	if err != nil {
		t.Fatalf("newSSHHostKeyCallback(accept-new): %v", err)
	}
	if err := cbStrict("192.0.2.10:22", addr, key1); err != nil {
		t.Fatalf("first connect under accept-new must succeed, got %v", err)
	}
	cbStrict2, err := agentserver.NewSSHHostKeyCallback(agentserver.SshDialSpec{KnownHostsFile: khStrict})
	if err != nil {
		t.Fatalf("reload accept-new callback: %v", err)
	}
	if err := cbStrict2("192.0.2.10:22", addr, key2); err == nil {
		t.Fatalf("mismatched key under accept-new must fail")
	}

	// tofu-warn: records on first connect, warns (non-blocking) on mismatch.
	khWarn := filepath.Join(t.TempDir(), "known_hosts_warn")
	t.Setenv("DOOPS_SSH_HOSTKEY_DEFAULT", "tofu-warn")
	cbWarn, err := agentserver.NewSSHHostKeyCallback(agentserver.SshDialSpec{KnownHostsFile: khWarn})
	if err != nil {
		t.Fatalf("newSSHHostKeyCallback(tofu-warn): %v", err)
	}
	if err := cbWarn("192.0.2.10:22", addr, key1); err != nil {
		t.Fatalf("first connect under tofu-warn must succeed, got %v", err)
	}
	cbWarn2, err := agentserver.NewSSHHostKeyCallback(agentserver.SshDialSpec{KnownHostsFile: khWarn})
	if err != nil {
		t.Fatalf("reload tofu-warn callback: %v", err)
	}
	if err := cbWarn2("192.0.2.10:22", addr, key2); err != nil {
		t.Fatalf("mismatched key under tofu-warn must warn without failing, got %v", err)
	}
}

func TestSkillExecApplyFlagAndAuditSummary(t *testing.T) {
	skillsRoot := t.TempDir()
	skillDir := filepath.Join(skillsRoot, "ops-demo")
	scriptsDir := filepath.Join(skillDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ops-demo\n---\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, agentserver.SkillExecPolicyFileName), []byte(`{"apply_scripts":["scripts/mutate.sh"]}`), 0o644)
	_ = os.WriteFile(filepath.Join(scriptsDir, "mutate.sh"), []byte("#!/bin/sh\necho MUTATED_OK\n"), 0o755)
	_ = os.WriteFile(filepath.Join(scriptsDir, "check.sh"), []byte("#!/bin/sh\necho CHECK_OK\n"), 0o755)

	gw := agentserver.NewGateway()
	gw.SkillsRoot = skillsRoot

	invoke := func(payload map[string]any) map[string]any {
		raw, _ := json.Marshal(payload)
		var out map[string]any
		agentserver.HandleToolSkillExec(gw, agentserver.ToolInvocation{
			Ctx:   context.Background(),
			ReqID: 1,
			Args:  raw,
			WriteJSON: func(v interface{}) {
				b, _ := json.Marshal(v)
				_ = json.Unmarshal(b, &out)
			},
		})
		return out
	}

	// Explicit apply:false on apply-only script must be rejected with -32003 skill_exec_apply_required.
	resDenied := invoke(map[string]any{
		"session_id": "s-skill-apply",
		"skill":      "ops-demo",
		"script":     "scripts/mutate.sh",
		"apply":      false,
	})
	errObj, _ := resDenied["error"].(map[string]any)
	if errObj == nil || int(errObj["code"].(float64)) != -32003 || !strings.Contains(errObj["message"].(string), "skill_exec_apply_required") {
		t.Fatalf("expected -32003 skill_exec_apply_required for apply=false, got %#v", resDenied)
	}

	// Omitted apply with DOOPS_REQUIRE_SKILL_APPLY_FLAG=1 must also be rejected.
	t.Setenv(agentserver.EnvRequireSkillApplyFlag, "1")
	resDeniedStrict := invoke(map[string]any{
		"session_id": "s-skill-apply-strict",
		"skill":      "ops-demo",
		"script":     "scripts/mutate.sh",
	})
	errObjStrict, _ := resDeniedStrict["error"].(map[string]any)
	if errObjStrict == nil || int(errObjStrict["code"].(float64)) != -32003 || !strings.Contains(errObjStrict["message"].(string), "skill_exec_apply_required") {
		t.Fatalf("expected -32003 skill_exec_apply_required under strict env, got %#v", resDeniedStrict)
	}

	// Explicit apply:true succeeds.
	resAllowed := invoke(map[string]any{
		"session_id": "s-skill-apply-ok",
		"skill":      "ops-demo",
		"script":     "scripts/mutate.sh",
		"apply":      true,
	})
	bAllowed, _ := json.Marshal(resAllowed)
	if !strings.Contains(string(bAllowed), "MUTATED_OK") {
		t.Fatalf("expected MUTATED_OK with apply=true, got %s", string(bAllowed))
	}

	// Read-only script with apply:false succeeds even under strict mode.
	resCheck := invoke(map[string]any{
		"session_id": "s-skill-check-ok",
		"skill":      "ops-demo",
		"script":     "scripts/check.sh",
		"apply":      false,
	})
	bCheck, _ := json.Marshal(resCheck)
	if !strings.Contains(string(bCheck), "CHECK_OK") {
		t.Fatalf("expected CHECK_OK for read-only script, got %s", string(bCheck))
	}

	// Audit summary preserves skill, script, apply, and arg count without leaking arg values.
	summaryArgs := map[string]any{
		"skill":  "ops-demo",
		"script": "scripts/mutate.sh",
		"apply":  true,
		"args":   []any{"--secret", "never-leak-canary"},
	}
	rawSummaryArgs, _ := json.Marshal(summaryArgs)
	summary := internalCallCommandSummary(agentserver.SkillExecInternalTool, rawSummaryArgs, summaryArgs)
	if summary != "internal doops_skill_exec skill=ops-demo script=scripts/mutate.sh apply=true args=2" {
		t.Fatalf("unexpected internalCallCommandSummary: %q", summary)
	}
}

func TestReadOnlyExecBrokerAndNonApplySSHExecGate(t *testing.T) {
	// 1. Direct readonly_exec broker allows read-only command and redacts secrets.
	resp, err := agentserver.ExecuteReadOnlyShellCommand(context.Background(), agentserver.ReadonlyExecRequest{
		Command: "printf 'status=ok\\npassword=ReadOnlyLeakCanary77\\n'",
	})
	if err != nil {
		t.Fatalf("executeReadOnlyShellCommand read-only failed: %v", err)
	}
	if !resp.OK || !strings.Contains(resp.Stdout, "status=ok") {
		t.Fatalf("unexpected readonly_exec response: %#v", resp)
	}
	if strings.Contains(resp.Stdout, "ReadOnlyLeakCanary77") {
		t.Fatalf("readonly_exec leaked secret in stdout: %q", resp.Stdout)
	}

	// 2. HTTP UDS broker returns 403 on mutations and 200 on read-only probes.
	for _, mutCmd := range []string{"echo pwn > /tmp/doops_ro_test", "sudo id", "kubectl delete pod web", "python3 -c 'print(1)'"} {
		body, _ := json.Marshal(agentserver.LocalReadOnlyExecBrokerRequest{
			SessionID:           "s-ro",
			ReadonlyExecRequest: agentserver.ReadonlyExecRequest{Command: mutCmd},
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/readonly-exec", bytes.NewReader(body))
		agentserver.HandleLocalReadOnlyExecBrokerHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 from /readonly-exec for %q, got %d (%s)", mutCmd, rec.Code, rec.Body.String())
		}
	}
	okBody, _ := json.Marshal(agentserver.LocalReadOnlyExecBrokerRequest{
		SessionID:           "s-ro",
		ReadonlyExecRequest: agentserver.ReadonlyExecRequest{Command: "uname -s"},
	})
	okRec := httptest.NewRecorder()
	agentserver.HandleLocalReadOnlyExecBrokerHTTP(okRec, httptest.NewRequest(http.MethodPost, "/readonly-exec", bytes.NewReader(okBody)))
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /readonly-exec for uname -s, got %d (%s)", okRec.Code, okRec.Body.String())
	}

	// 3. Non-apply ssh_exec broker rejects sudo=true and mutating commands before hitting Gateway.
	sessID := "s-ssh-ro-gate"
	agentserver.InventorySearchBroker.Lock()
	agentserver.InventorySearchBroker.BySession[sessID] = agentserver.ActiveInventorySearchBinding{
		BindID:      "test-ro-gate",
		SearchToken: "tok-ro-gate",
		ApplyMode:   false,
		CallGateway: func(_ context.Context, _ string, _ any) (json.RawMessage, error) {
			t.Fatalf("non-apply mutating ssh_exec must be rejected before calling Gateway")
			return nil, nil
		},
	}
	agentserver.InventorySearchBroker.Unlock()
	t.Cleanup(func() {
		agentserver.InventorySearchBroker.Lock()
		delete(agentserver.InventorySearchBroker.BySession, sessID)
		agentserver.InventorySearchBroker.Unlock()
	})

	for _, tc := range []struct {
		name string
		req  agentserver.SshExecRequest
	}{
		{"sudo-in-readonly-ask", agentserver.SshExecRequest{Machine: "web-01", Command: "id", Sudo: true}},
		{"mutation-in-readonly-ask", agentserver.SshExecRequest{Machine: "web-01", Command: "rm -rf /tmp/x"}},
		{"redirect-in-readonly-ask", agentserver.SshExecRequest{Machine: "web-01", Command: "echo hi > /etc/motd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(agentserver.LocalSSHExecBrokerRequest{SessionID: sessID, SshExecRequest: tc.req})
			rec := httptest.NewRecorder()
			agentserver.HandleLocalSSHExecBrokerHTTP(rec, httptest.NewRequest(http.MethodPost, "/ssh-exec", bytes.NewReader(raw)))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for %s, got %d (%s)", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// 4. readonlyAskGuard capability advertisement & env switch.
	agent := &GatewayAgent{Key: "c1/i1", BootID: "boot-ro-1", Generation: 1}
	capsBefore := enrichClientCapabilitiesWithReadOnlyAskGuard(agent, map[string]any{"protocols": map[string]any{}})
	if _, ok := capsBefore["protocols"].(map[string]any)[readonlyAskGuardProtocol]; ok {
		t.Fatalf("unexpected readonlyAskGuard capability before registration")
	}
	setAgentReadOnlyAskGuard(agent, true)
	capsAfter := enrichClientCapabilitiesWithReadOnlyAskGuard(agent, map[string]any{"protocols": map[string]any{}})
	if !readonlyAskGuardCapabilityCompatible(capsAfter["protocols"].(map[string]any)[readonlyAskGuardProtocol]) {
		t.Fatalf("expected readonlyAskGuard capability after registration, got %#v", capsAfter)
	}
	t.Setenv(envRequireReadOnlyAskGuard, "1")
	if !requireReadOnlyAskGuard() {
		t.Fatalf("expected requireReadOnlyAskGuard() == true when env=1")
	}
}
