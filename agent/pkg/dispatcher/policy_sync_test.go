package dispatcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/user/doops/protocol/protocol"
)

func TestApplySyncedPolicyOverridesEnvAndEnforcesSensitiveRules(t *testing.T) {
	t.Cleanup(ClearSyncedPolicy)
	t.Setenv(EnabledGuardsEnv, RuleDenyK8SSecretRead)

	// Before sync, env enables deny_k8s_secret_read.
	if !EffectiveGuardPolicy().Enabled(RuleDenyK8SSecretRead) {
		t.Fatal("expected env guard before sync")
	}

	// Gateway pushes snapshot disabling deny_k8s_secret_read and enabling a
	// sensitive rule + user whitelist.
	snap := protocol.GuardPolicySnapshot{
		Revision:         3,
		Digest:           "sha256-canary",
		SensitiveEnabled: true,
		GuardToggles: map[string]bool{
			RuleDenyRmRootFilesystem: false,
			RuleDenyK8SSecretRead:    false,
		},
		Rules: []protocol.GuardPolicyRuleDTO{
			{ID: "sw_1", Pattern: "CANARY_SECRET_PHRASE", Scope: "command", Enabled: true},
		},
		WhitelistedUserIDs: []string{"usr_exempt"},
	}
	if _, err := ApplySyncedPolicy(snap); err != nil {
		t.Fatalf("ApplySyncedPolicy: %v", err)
	}

	// Gateway snapshot overrides legacy env var.
	if EffectiveGuardPolicy().Enabled(RuleDenyK8SSecretRead) {
		t.Fatal("synced Gateway policy must override legacy DOOPS_ENABLED_GUARDS env var")
	}
	// Bug fix verification: disabling deny_rm_root_filesystem in synced policy
	// must also disable CheckArgvWithContext for rm -rf /.
	if err := CheckArgvWithContext("rm", []string{"-rf", "/"}, "", "", "", false); err != nil {
		t.Fatalf("expected disabled deny_rm_root_filesystem to allow argv check, got: %v", err)
	}

	// Sensitive rule blocks non-whitelisted user and NEVER echoes rule text.
	err := CheckCommandWithContext("echo CANARY_SECRET_PHRASE", "", "", "usr_other", false)
	if err == nil {
		t.Fatal("expected sensitive rule block for usr_other")
	}
	if !strings.Contains(err.Error(), SensitiveCommandBlockedCategory) {
		t.Fatalf("expected %s, got %v", SensitiveCommandBlockedCategory, err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "canary_secret_phrase") {
		t.Fatalf("blocked error must never echo rule pattern: %v", err)
	}

	// Whitelisted user bypasses sensitive rule.
	if err := CheckCommandWithContext("echo CANARY_SECRET_PHRASE", "", "", "usr_exempt", false); err != nil {
		t.Fatalf("whitelisted user should bypass sensitive rule, got: %v", err)
	}
}

func TestGuardSocketJSONProtocolAndCompiledDoopsShell(t *testing.T) {
	t.Cleanup(ClearSyncedPolicy)
	t.Cleanup(func() { SetGuardDenialReporter(nil) })

	tmpDir := t.TempDir()
	// Keep the Unix socket path well under macOS's 104-byte sockaddr_un limit.
	stateDir, err := os.MkdirTemp("/tmp", "doops-gs-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv(AgentSelfInstallStateDirEnv, stateDir)

	if err := StartGuardSocket(); err != nil {
		t.Fatalf("StartGuardSocket: %v", err)
	}

	if _, err := ApplySyncedPolicy(protocol.GuardPolicySnapshot{
		Revision:         5,
		SensitiveEnabled: true,
		GuardToggles: map[string]bool{
			RuleDenyRmRootFilesystem:    true,
			RuleAgentSelfInstallConfirm: true,
		},
		Rules: []protocol.GuardPolicyRuleDTO{
			{ID: "sw_sock_1", Pattern: "CANARY_SOCK_RULE", Scope: "command", Enabled: true},
		},
	}); err != nil {
		t.Fatalf("ApplySyncedPolicy: %v", err)
	}

	var mu sync.Mutex
	var denials []string
	SetGuardDenialReporter(func(sessionID, cwd, command, rule, errMsg string) {
		mu.Lock()
		denials = append(denials, sessionID+"|"+rule+"|"+command)
		mu.Unlock()
	})

	// Build real compiled doops-shell binary and verify end-to-end guard.sock IPC.
	binPath := filepath.Join(tmpDir, "doops-shell")
	build := exec.Command("go", "build", "-o", binPath, "../../cmd/doops-shell")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build doops-shell: %v\n%s", err, out)
	}

	// 1. Allowed command succeeds through guard.sock.
	runOK := exec.Command(binPath, "-c", "echo GUARD_SOCK_PASS")
	runOK.Env = append(os.Environ(), AgentSelfInstallStateDirEnv+"="+stateDir, GuardSocketRequiredEnv+"=1")
	outOK, err := runOK.CombinedOutput()
	if err != nil || !strings.Contains(string(outOK), "GUARD_SOCK_PASS") {
		t.Fatalf("allowed command failed: err=%v out=%s", err, outOK)
	}

	// 2. Sensitive rule blocks via guard.sock without echoing rule text and fires denial reporter.
	runBlock := exec.Command(binPath, "-c", "echo CANARY_SOCK_RULE")
	runBlock.Env = append(os.Environ(), AgentSelfInstallStateDirEnv+"="+stateDir, GuardSocketRequiredEnv+"=1")
	outBlock, err := runBlock.CombinedOutput()
	if err == nil {
		t.Fatalf("expected sensitive rule block, got success: %s", outBlock)
	}
	if !strings.Contains(string(outBlock), SensitiveCommandBlockedCategory) {
		t.Fatalf("expected %s in output, got: %s", SensitiveCommandBlockedCategory, outBlock)
	}
	if strings.Contains(string(outBlock), "CANARY_SOCK_RULE") {
		t.Fatalf("doops-shell echoed sensitive rule text: %s", outBlock)
	}

	mu.Lock()
	denialCount := len(denials)
	mu.Unlock()
	if denialCount == 0 {
		t.Fatal("expected guard.sock denial reporter to fire")
	}

	// 3. Fail-closed when DOOPS_GUARD_SOCKET_REQUIRED=1 and socket is missing.
	runMissing := exec.Command(binPath, "-c", "echo SHOULD_FAIL_CLOSED")
	runMissing.Env = append(os.Environ(),
		AgentSelfInstallStateDirEnv+"="+filepath.Join(tmpDir, "missing-state-dir"),
		GuardSocketRequiredEnv+"=1",
	)
	outMissing, err := runMissing.CombinedOutput()
	if err == nil {
		t.Fatalf("expected fail-closed when guard.sock is missing, got success: %s", outMissing)
	}
	if !strings.Contains(string(outMissing), "guard_policy_unavailable") {
		t.Fatalf("expected guard_policy_unavailable error, got: %s", outMissing)
	}
}
