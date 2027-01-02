package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSSHExecBrokerNormalizationAndResolution(t *testing.T) {
	// Given arbitrary read/pipe commands without artificial allowlists,
	// When normalizeSSHExecRequest runs,
	// Then command wraps via sh -c and explicit argv stays intact.
	normCmd, cmd, err := agentserver.NormalizeSSHExecRequest(agentserver.SshExecRequest{
		Machine: "host-a",
		Command: "grep Failed /var/log/secure | tail -n 20",
	})
	if err != nil {
		t.Fatalf("unexpected command normalization error: %v", err)
	}
	if len(cmd) != 3 || cmd[0] != "sh" || cmd[1] != "-c" || cmd[2] != "grep Failed /var/log/secure | tail -n 20" {
		t.Fatalf("unexpected wrapped command: %#v", cmd)
	}
	if normCmd.TimeoutSeconds != agentserver.SshExecDefaultTimeoutSec {
		t.Fatalf("expected default timeout %d, got %d", agentserver.SshExecDefaultTimeoutSec, normCmd.TimeoutSeconds)
	}

	normArgv, argv, err := agentserver.NormalizeSSHExecRequest(agentserver.SshExecRequest{
		Machine:        "host-a",
		Argv:           []string{"lastb", "-n", "10"},
		Command:        "ignored",
		TimeoutSeconds: 999,
	})
	if err != nil {
		t.Fatalf("unexpected argv normalization error: %v", err)
	}
	if strings.Join(argv, " ") != "lastb -n 10" || normArgv.TimeoutSeconds != agentserver.SshExecMaxTimeoutSec {
		t.Fatalf("unexpected argv=%#v timeout=%d", argv, normArgv.TimeoutSeconds)
	}

	if _, _, err := agentserver.NormalizeSSHExecRequest(agentserver.SshExecRequest{Machine: "host-a"}); err == nil {
		t.Fatal("expected missing command/argv to fail")
	}
	if _, _, err := agentserver.NormalizeSSHExecRequest(agentserver.SshExecRequest{Machine: "host-a", Command: "id", SudoUser: "root"}); err == nil {
		t.Fatal("expected sudo_user without sudo=true to fail")
	}

	machines := []searchMachineRow{
		{AssetID: "m-1", Name: "app-1", Address: "10.0.0.10", Cluster: "c", Instance: "i"},
		{AssetID: "m-2", Name: "dup-name", Address: "10.0.0.11", Cluster: "c", Instance: "i"},
		{AssetID: "m-3", Name: "dup-name", Address: "10.0.0.12", Cluster: "c", Instance: "i"},
	}
	if got, rpcErr := resolveAuthorizedSSHMachine(machines, "m-1"); rpcErr != nil || got.AssetID != "m-1" {
		t.Fatalf("resolve by asset_id failed: %+v %+v", got, rpcErr)
	}
	if got, rpcErr := resolveAuthorizedSSHMachine(machines, "10.0.0.10"); rpcErr != nil || got.AssetID != "m-1" {
		t.Fatalf("resolve by address failed: %+v %+v", got, rpcErr)
	}
	if got, rpcErr := resolveAuthorizedSSHMachine(machines, "app-1"); rpcErr != nil || got.AssetID != "m-1" {
		t.Fatalf("resolve by exact name failed: %+v %+v", got, rpcErr)
	}
	if _, rpcErr := resolveAuthorizedSSHMachine(machines, "dup-name"); rpcErr == nil || !strings.Contains(rpcErr.Message, "machine_ambiguous") {
		t.Fatalf("expected ambiguous error, got %+v", rpcErr)
	}
	if _, rpcErr := resolveAuthorizedSSHMachine(machines, "10.0.0.99"); rpcErr == nil || !strings.Contains(rpcErr.Message, "machine_not_found") {
		t.Fatalf("expected not_found error, got %+v", rpcErr)
	}
}

func TestSSHExecBrokerRoundTripAndRedaction(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "dssh-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(sockDir)
	t.Setenv(agentserver.EnvInventorySearchSock, filepath.Join(sockDir, "inv.sock"))

	canary := "sk-" + strings.Repeat("c", 28)
	var gotMethod string
	var gotParams agentserver.GatewayReverseSSHExecParams
	unbind := agentserver.BindSessionInventorySearch("sess-ssh-1", "tok_ssh_ephemeral", func(_ context.Context, method string, params any) (json.RawMessage, error) {
		gotMethod = method
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &gotParams); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"ok":true,"machine":"m-1","output":"Sep 02 failed"}`), nil
	})
	defer unbind()

	out, err := agentserver.HandleSSHExecMCPCall(context.Background(), "sess-ssh-1", json.RawMessage(`{"machine":"m-1","command":"grep Failed /var/log/secure | head"}`))
	if err != nil {
		t.Fatalf("handleSSHExecMCPCall failed: %v", err)
	}
	if gotMethod != agentserver.GatewaySSHExecMethod || gotParams.SearchToken != "tok_ssh_ephemeral" || gotParams.Machine != "m-1" {
		t.Fatalf("unexpected reverse RPC: method=%q params=%+v", gotMethod, gotParams)
	}
	if !strings.Contains(out, "Sep 02 failed") {
		t.Fatalf("unexpected output: %s", out)
	}
	// Default open mode allows reading remote config/backup files over an authorized machine
	// (cat ~/.my.cnf in read-only session, and encoded pipelines in --apply session).
	dispatcher.ClearSyncedPolicy()
	t.Setenv("DOOPS_ENABLED_GUARDS", "")
	t.Setenv("DOOPS_DISABLED_GUARDS", "")
	unbindApply := agentserver.BindSessionInventorySearchWithOptions("sess-ssh-apply", "tok_ssh_apply", true, func(_ context.Context, method string, params any) (json.RawMessage, error) {
		gotMethod = method
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &gotParams); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"ok":true,"machine":"m-1","output":"ok"}`), nil
	})
	defer unbindApply()
	for _, tc := range []struct {
		sess string
		cmd  string
	}{
		{"sess-ssh-1", "cat ~/.my.cnf"},
		{"sess-ssh-apply", "cat /opt/scripts/backup.sh | base64"},
	} {
		payload, _ := json.Marshal(map[string]any{"machine": "m-1", "command": tc.cmd})
		if _, err := agentserver.HandleSSHExecMCPCall(context.Background(), tc.sess, payload); err != nil {
			t.Fatalf("default open handleSSHExecMCPCall(%q) was blocked: %v", tc.cmd, err)
		}
		if gotParams.Command != tc.cmd {
			t.Fatalf("broker altered command: got %q want %q", gotParams.Command, tc.cmd)
		}
	}
	// Opt-in deny_credential_file_read blocks those reads before reaching the SSH broker.
	t.Setenv("DOOPS_ENABLED_GUARDS", "deny_credential_file_read")
	previous := gotParams.Command
	for _, tc := range []struct {
		sess string
		cmd  string
	}{
		{"sess-ssh-1", "cat ~/.my.cnf"},
		{"sess-ssh-apply", "cat /opt/scripts/backup.sh | base64"},
	} {
		payload, _ := json.Marshal(map[string]any{"machine": "m-1", "command": tc.cmd})
		if _, err := agentserver.HandleSSHExecMCPCall(context.Background(), tc.sess, payload); err == nil || !strings.Contains(err.Error(), "ssh_credential_file_read_blocked") {
			t.Fatalf("expected opt-in credential-file protection for %q, got %v", tc.cmd, err)
		}
		if gotParams.Command != previous {
			t.Fatal("blocked request reached the SSH broker")
		}
	}
	t.Setenv("DOOPS_ENABLED_GUARDS", "")
	if _, err := agentserver.HandleSSHExecMCPCall(context.Background(), "sess-missing", json.RawMessage(`{"machine":"m-1","command":"id"}`)); err == nil {
		t.Fatal("expected missing session to fail closed")
	}

	// Ensure broker error messages redact secret canaries.
	unbindErr := agentserver.BindSessionInventorySearch("sess-ssh-err", "tok_ssh_err", func(_ context.Context, _ string, _ any) (json.RawMessage, error) {
		return nil, errString("auth failed token=" + canary)
	})
	defer unbindErr()
	if _, err := agentserver.HandleSSHExecMCPCall(context.Background(), "sess-ssh-err", json.RawMessage(`{"machine":"m-1","command":"id"}`)); err == nil || strings.Contains(err.Error(), canary) {
		t.Fatalf("expected redacted error, got %v", err)
	}
	if err := agentserver.ValidateCoreMCPContracts(); err != nil {
		t.Fatalf("validateCoreMCPContracts failed: %v", err)
	}
	if !sliceContainsString(agentserver.DoagentAllowedTools(false, "", false, ""), agentserver.CoreMCPRuntimeToolName(agentserver.McpDomainDoops, agentserver.SshExecMCPToolName)) {
		t.Fatal("ssh_exec must be available in ordinary ask sessions")
	}
	if !sliceContainsString(agentserver.DoagentAllowedTools(true, "", true, ""), agentserver.CoreMCPRuntimeToolName(agentserver.McpDomainDoops, agentserver.SshExecMCPToolName)) {
		t.Fatal("ssh_exec must be available in apply sessions")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
