package server

import (
	"context"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestWaitProcessGroupBoundsDetachedDescendants(t *testing.T) {
	withShortProcessGracePeriods(t)
	cmd := exec.Command("bash", "-c", "sleep 60 & exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	commandDone := make(chan error, 1)
	go func() { commandDone <- cmd.Wait() }()

	started := time.Now()
	err := agentserver.WaitProcessGroup(context.Background(), cmd.Process.Pid, commandDone)
	if !isResidualProcessesTerminated(err) || errors.Is(err, agentserver.ErrExecutionOutcomeUnknown) {
		t.Fatalf("same-group descendants were not reported as a known residual termination: %v", err)
	}
	if elapsed := time.Since(started); elapsed < agentserver.PostLeaderDescendantGracePeriod || elapsed > agentserver.PostLeaderDescendantGracePeriod+3*time.Second {
		t.Fatalf("detached descendant wait was not bounded: %s", elapsed)
	}
	if groupHasLiveMember(t, cmd.Process.Pid) {
		t.Fatalf("detached process group survived cleanup")
	}
}

func TestWaitCommandStreamsPreservesExitCode(t *testing.T) {
	cmd, stdout, stderr, err := agentserver.ExecuteRawCommand(context.Background(), "exit 42")
	if err != nil {
		t.Fatal(err)
	}
	err = agentserver.WaitCommandStreams(context.Background(), cmd, stdout, stderr, func(agentserver.NotificationEvent) {}, false)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("waitCommandStreams error = %v, want exit 42", err)
	}
}

func TestWaitCommandStreamsBoundsDescendantHoldingOutputPipe(t *testing.T) {
	withShortProcessGracePeriods(t)
	// The background child belongs to the same group: it is cleaned up after
	// the grace period, but a grandchild that left the group keeps the pipe
	// open, so a reader is still pending when the drain grace period ends.
	cmd, stdout, stderr, err := agentserver.ExecuteRawCommand(context.Background(), "sleep 60 & sh -c '(sleep 60 >&1 &) ; exit 0'")
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	var notices []string
	started := time.Now()
	// waitCommandStreams uses this sender for both streams, and the drain notice
	// is delivered through it too.
	var noticesMu sync.Mutex
	err = agentserver.WaitCommandStreams(context.Background(), cmd, stdout, stderr, func(event agentserver.NotificationEvent) {
		noticesMu.Lock()
		defer noticesMu.Unlock()
		if event.Data == agentserver.CommandOutputDrainNotice {
			notices = append(notices, event.Data)
		}
	}, false)
	if !isResidualProcessesTerminated(err) || errors.Is(err, agentserver.ErrExecutionOutcomeUnknown) {
		t.Fatalf("descendant holding output pipe was not reported as a known residual termination: %v", err)
	}
	if len(notices) != 1 || notices[0] != agentserver.CommandOutputDrainNotice {
		t.Fatalf("drain notice = %q, want exactly %q", notices, agentserver.CommandOutputDrainNotice)
	}
	// The group is cleaned up after the post-leader grace; the escaped holder
	// is announced at once, so the RPC never waits for the drain grace period.
	grace := agentserver.PostLeaderDescendantGracePeriod
	if elapsed := time.Since(started); elapsed < grace || elapsed > grace+3*time.Second {
		t.Fatalf("descendant output pipe wait was not bounded: %s", elapsed)
	}
}

func TestExecuteRawCommandStreamsSecretDataAndScrubsOnlyActiveModelSecret(t *testing.T) {
	dispatcher.ClearSyncedPolicy()
	t.Setenv("DOOPS_K8S_READONLY", "")
	modelKeyCanary := "sk-synthetic-model-key-canary-9876543210"
	agentserver.SetActiveModelSecrets([]string{modelKeyCanary})
	t.Cleanup(func() { agentserver.SetActiveModelSecrets(nil) })

	binDir := t.TempDir()
	fakeKubectl := filepath.Join(binDir, "kubectl")
	script := "#!/bin/sh\nprintf 'kind: Secret\\ndata:\\n  db_password: c3ludGhldGljLXNlY3JldA==\\n  leaked_model_key: %s\\n' '" + modelKeyCanary + "'\n"
	if err := os.WriteFile(fakeKubectl, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake kubectl: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Default open baseline allows `kubectl get secret -o yaml`; default stream redacts KV passwords and active model secrets.
	t.Setenv("DOOPS_ENABLED_GUARDS", "")
	t.Setenv("DOOPS_DISABLED_GUARDS", "")
	cmd, stdout, stderr, err := agentserver.ExecuteRawCommand(context.Background(), "kubectl get secret db-pass -o yaml")
	if err != nil {
		t.Fatalf("executeRawCommand in default open mode must succeed, got %v", err)
	}
	var defaultOut strings.Builder
	if err := agentserver.WaitCommandStreams(context.Background(), cmd, stdout, stderr, func(ev agentserver.NotificationEvent) {
		defaultOut.WriteString(ev.Data)
	}, false); err != nil {
		t.Fatalf("waitCommandStreams failed: %v", err)
	}
	if strings.Contains(defaultOut.String(), "c3ludGhldGljLXNlY3JldA==") || strings.Contains(defaultOut.String(), modelKeyCanary) {
		t.Fatalf("default stream leaked secret material: %q", defaultOut.String())
	}

	// Raw output mode preserves generic KV payload while still scrubbing high-confidence & active model secrets.
	cmdRaw, stdoutRaw, stderrRaw, err := agentserver.ExecuteRawCommand(context.Background(), "kubectl get secret db-pass -o yaml")
	if err != nil {
		t.Fatalf("executeRawCommand (raw) in default open mode must succeed, got %v", err)
	}
	var rawOut strings.Builder
	if err := agentserver.WaitCommandStreamsWithMode(context.Background(), cmdRaw, stdoutRaw, stderrRaw, func(ev agentserver.NotificationEvent) {
		rawOut.WriteString(ev.Data)
	}, false, true); err != nil {
		t.Fatalf("waitCommandStreamsWithMode failed: %v", err)
	}
	got := rawOut.String()
	if !strings.Contains(got, "db_password: c3ludGhldGljLXNlY3JldA==") {
		t.Fatalf("raw stream altered business Secret YAML payload: %q", got)
	}
	if strings.Contains(got, modelKeyCanary) {
		t.Fatalf("active model key canary leaked into raw exec stream: %q", got)
	}

	// Opt-in guard blocks `kubectl get secret -o yaml` when enabled at deploy time.
	t.Setenv("DOOPS_ENABLED_GUARDS", "deny_k8s_secret_read")
	if _, _, _, err := agentserver.ExecuteRawCommand(context.Background(), "kubectl get secret db-pass -o yaml"); err == nil || !strings.Contains(err.Error(), "deny_k8s_secret_read") {
		t.Fatalf("expected opt-in deny_k8s_secret_read to block kubectl get secret -o yaml, got %v", err)
	}
}

// isResidualProcessesTerminated is the assertion form of the classification
// agent_daemon.go:257 performs on the same helper.
func isResidualProcessesTerminated(err error) bool {
	return agentserver.ResidualProcessesTerminatedFrom(err) != nil
}
