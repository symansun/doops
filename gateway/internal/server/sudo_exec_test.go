package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
)

func TestSudoHelpersAndUsernameValidation(t *testing.T) {
	for _, valid := range []string{"root", "ops", "postgres_1", "svc-app.user", "_nobody"} {
		if !agentserver.ValidSudoUsername(valid) {
			t.Fatalf("expected %q to be valid sudo username", valid)
		}
	}
	for _, invalid := range []string{"", "-root", "ops user", "ops;id", "ops\nroot", strings.Repeat("a", 65)} {
		if agentserver.ValidSudoUsername(invalid) {
			t.Fatalf("expected %q to be rejected as sudo username", invalid)
		}
	}

	gotPW := agentserver.BuildSSHSudoCommand("'systemctl' 'status' 'nginx'", "postgres", "__M__", true)
	wantPW := "sudo -S -p '__M__' -u 'postgres' -- 'systemctl' 'status' 'nginx'"
	if gotPW != wantPW {
		t.Fatalf("buildSSHSudoCommand(pw) = %q, want %q", gotPW, wantPW)
	}
	gotNoPW := agentserver.BuildSSHSudoCommand("'id'", "", "", false)
	if gotNoPW != "sudo -n -- 'id'" {
		t.Fatalf("buildSSHSudoCommand(nopw) = %q, want %q", gotNoPW, "sudo -n -- 'id'")
	}

	args := agentserver.BuildLocalSudoArgs("bash", []string{"-c", "id"}, "root", "__M__", true)
	wantArgs := []string{"-S", "-p", "__M__", "-u", "root", "--", "bash", "-c", "id"}
	if strings.Join(args, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("buildLocalSudoArgs = %#v, want %#v", args, wantArgs)
	}

	if !agentserver.SudoRequiresTTY("sudo: sorry, you must have a tty to run sudo\n") {
		t.Fatal("expected requiretty phrase to match")
	}
	if !agentserver.SudoRequiresTTY("sudo: a terminal is required to read the password") {
		t.Fatal("expected terminal required phrase to match")
	}
	if agentserver.SudoRequiresTTY("Sorry, try again.") {
		t.Fatal("unexpected requiretty match on wrong password stderr")
	}
}

func TestSudoPromptInterceptorChunkSplitsAndNoPrompt(t *testing.T) {
	marker := "__DOOPS_SUDO_PROMPT_abc123__"

	t.Run("split across tiny chunks", func(t *testing.T) {
		var out bytes.Buffer
		var count atomic.Int32
		interceptor := agentserver.NewSudoPromptInterceptor(marker, &out, func() {
			count.Add(1)
		})
		payload := "pre-warn\n" + marker + "post-err\n"
		for i := 0; i < len(payload); i += 2 {
			end := i + 2
			if end > len(payload) {
				end = len(payload)
			}
			if _, err := interceptor.Write([]byte(payload[i:end])); err != nil {
				t.Fatalf("Write failed: %v", err)
			}
		}
		if err := interceptor.Flush(); err != nil {
			t.Fatalf("Flush failed: %v", err)
		}
		if count.Load() != 1 || !interceptor.PromptSeen() {
			t.Fatalf("expected 1 prompt trigger and PromptSeen=true, got count=%d seen=%v", count.Load(), interceptor.PromptSeen())
		}
		if out.String() != "pre-warn\npost-err\n" {
			t.Fatalf("filtered stderr = %q, want %q", out.String(), "pre-warn\npost-err\n")
		}
	})

	t.Run("no prompt on NOPASSWD emits immediately without triggering callback", func(t *testing.T) {
		var out bytes.Buffer
		var count atomic.Int32
		interceptor := agentserver.NewSudoPromptInterceptor(marker, &out, func() {
			count.Add(1)
		})
		if _, err := interceptor.Write([]byte("immediate stderr line\n")); err != nil {
			t.Fatal(err)
		}
		if out.String() != "immediate stderr line\n" {
			t.Fatalf("expected unbuffered normal stderr, got %q", out.String())
		}
		if err := interceptor.Flush(); err != nil {
			t.Fatal(err)
		}
		if count.Load() != 0 || interceptor.PromptSeen() {
			t.Fatalf("NOPASSWD must not trigger prompt callback, count=%d seen=%v", count.Load(), interceptor.PromptSeen())
		}
	})
}

func TestSudoPromptPipeReaderNoNewlineDeadlockAndRedaction(t *testing.T) {
	rSide, wSide, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rSide.Close()

	secret := "SudoPipeCanary!99"
	marker := "__DOOPS_SUDO_PROMPT_pipe01__"
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()

	pipeReader := agentserver.NewSudoPromptPipeReader(rSide, marker, []string{secret}, func() {
		_, _ = io.WriteString(inW, secret+"\n")
		_ = inW.Close()
	})

	go func() {
		defer wSide.Close()
		// Emit newline-free prompt marker; parent must feed stdin and close inW.
		_, _ = io.WriteString(wSide, marker)
		gotPW, _ := io.ReadAll(inR)
		_, _ = io.WriteString(wSide, "READ_OK="+strings.TrimSpace(string(gotPW))+"\n")
	}()

	got, err := io.ReadAll(pipeReader)
	if err != nil {
		t.Fatalf("ReadAll(pipeReader): %v", err)
	}
	out := string(got)
	if strings.Contains(out, marker) || strings.Contains(out, secret) {
		t.Fatalf("output leaked marker or secret: %q", out)
	}
	if !strings.Contains(out, "READ_OK=[REDACTED]") {
		t.Fatalf("expected redacted confirmation in output, got %q", out)
	}
}

func installFakeSudoScript(t *testing.T, expectedPass string, nopasswd bool) string {
	t.Helper()
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "fake-sudo")
	script := `#!/bin/sh
set -eu
EXPECT_PASS='` + strings.ReplaceAll(expectedPass, "'", "'\"'\"'") + `'
ALLOW_NOPASSWD='` + func() string {
		if nopasswd {
			return "1"
		}
		return "0"
	}() + `'
MODE=""
PROMPT=""
TARGET_USER="root"
while [ "$#" -gt 0 ]; do
  case "$1" in
    -S) MODE="stdin"; shift ;;
    -n) MODE="nonint"; shift ;;
    -p) PROMPT="${2-}"; shift 2 ;;
    -u) TARGET_USER="${2-}"; shift 2 ;;
    --) shift; break ;;
    *) shift ;;
  esac
done
if [ "$ALLOW_NOPASSWD" != "1" ]; then
  if [ "$MODE" = "nonint" ]; then
    echo "sudo: a password is required" >&2
    exit 1
  fi
  if [ "$MODE" = "stdin" ]; then
    printf "%s" "$PROMPT" >&2
    if ! IFS= read -r GOT_PW; then
      echo "sudo: 1 incorrect password attempt" >&2
      exit 1
    fi
    if [ "$GOT_PW" != "$EXPECT_PASS" ]; then
      printf "%s" "$PROMPT" >&2
      echo "sudo: no password was provided" >&2
      exit 1
    fi
  fi
fi
export FAKE_SUDO_USER="$TARGET_USER"
export FAKE_SUDO_LEAK="$EXPECT_PASS"
exec "$@"
`
	if err := os.WriteFile(scriptPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	prev := agentserver.LocalSudoBinary
	agentserver.LocalSudoBinary = scriptPath
	t.Cleanup(func() { agentserver.LocalSudoBinary = prev })
	return scriptPath
}

func TestManagedShellSudoEndToEndAndSecurityMatrix(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	canaryPass := `ShellSudoCanary!@#001`
	installFakeSudoScript(t, canaryPass, false)

	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "local-sudo-pass",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{"data": {"SUDO_PASS": canaryPass}})
	ver, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: res.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "local",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatal(err)
	}

	// Wrong-password credential for single-attempt fail-fast test.
	badRes, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "local-sudo-bad",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	badPayload, _ := json.Marshal(map[string]map[string]string{"data": {"SUDO_PASS": "WrongSudoPass!99"}})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: badRes.ID,
		Payload:      badPayload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: badRes.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "local",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatal(err)
	}

	// Credential granted only on a different target (other/node) for authority isolation.
	otherRes, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "other-target-sudo",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: otherRes.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: otherRes.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "other",
			Instance:  "node",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatal(err)
	}

	t.Run("success with sudo_credential_ref and output redaction", func(t *testing.T) {
		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":          "shell-sudo-ok",
			"sudo":                true,
			"sudo_user":           "postgres",
			"sudo_credential_ref": "local-sudo-pass",
			"command":             `printf "SUDO_USER=%s LEAK=%s\n" "$FAKE_SUDO_USER" "$FAKE_SUDO_LEAK"`,
		})
		if resp["error"] != nil {
			t.Fatalf("expected success, got rpc error: %#v", resp["error"])
		}
		if resMap, _ := resp["result"].(map[string]interface{}); resMap["isError"] == true {
			t.Fatalf("expected non-error tool result, got: %#v (out=%q)", resMap, out)
		}
		if !strings.Contains(out, "SUDO_USER=postgres LEAK=[REDACTED]") {
			t.Fatalf("expected sudo user and redacted leak in output, got %q", out)
		}
		if strings.Contains(out, canaryPass) || strings.Contains(out, "__DOOPS_SUDO_PROMPT_") {
			t.Fatalf("secret or prompt marker leaked to output: %q", out)
		}
		agentserver.RuntimeOpaqueContexts.Lock()
		left := len(agentserver.RuntimeOpaqueContexts.ByPath)
		agentserver.RuntimeOpaqueContexts.Unlock()
		if left != 0 {
			t.Fatalf("expected runtime opaque map empty, got %d", left)
		}
		events, err := f.store.ListAudit(20)
		if err != nil || len(events) == 0 {
			t.Fatalf("list audit failed: err=%v len=%d", err, len(events))
		}
		foundSummary := false
		for _, ev := range events {
			if strings.Contains(ev.CommandSummary, canaryPass) {
				t.Fatalf("audit leaked password: %+v", ev)
			}
			if strings.Contains(ev.CommandSummary, "sudo=true") && strings.Contains(ev.CommandSummary, "sudo_user=postgres") && strings.Contains(ev.CommandSummary, "sudo_credential_ref=local-sudo-pass") {
				foundSummary = true
			}
		}
		if !foundSummary {
			t.Fatalf("expected sudo metadata in audit summary, got %+v", events)
		}
	})

	t.Run("wrong password fails fast after one attempt without hanging", func(t *testing.T) {
		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":          "shell-sudo-bad",
			"sudo":                true,
			"sudo_credential_ref": "local-sudo-bad",
			"command":             "id",
		})
		resMap, _ := resp["result"].(map[string]interface{})
		if resp["error"] == nil && (resMap == nil || resMap["isError"] != true) {
			t.Fatalf("expected wrong sudo password to fail, got resp=%#v out=%q", resp, out)
		}
		if strings.Contains(out, "WrongSudoPass!99") || strings.Contains(out, "__DOOPS_SUDO_PROMPT_") {
			t.Fatalf("wrong password or prompt marker leaked: %q", out)
		}
	})

	t.Run("command filter still blocks dangerous commands under sudo", func(t *testing.T) {
		t.Setenv(dispatcher.EnabledGuardsEnv, dispatcher.RuleDenyRmRootFilesystem)
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":          "shell-sudo-blocked",
			"sudo":                true,
			"sudo_credential_ref": "local-sudo-pass",
			"command":             "rm -rf /",
		})
		resMap, _ := resp["result"].(map[string]interface{})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil && (resMap == nil || resMap["isError"] != true) {
			t.Fatalf("expected command policy to block rm -rf / under sudo: %#v", resp)
		}
	})

	t.Run("client-supplied sudo_auth_handle rejected", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":       "shell-sudo-forged",
			"sudo":             true,
			"sudo_auth_handle": "/tmp/fake/env.json",
			"command":          "id",
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(errObj["message"].(string), "sudo_auth_handle is gateway-managed") {
			t.Fatalf("expected client sudo_auth_handle rejection, got %#v", resp)
		}
	})

	t.Run("target mismatch and denied user authority fail closed", func(t *testing.T) {
		respWrongTarget, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":          "shell-sudo-wrong-target",
			"sudo":                true,
			"sudo_credential_ref": "other-target-sudo",
			"command":             "id",
		})
		if respWrongTarget["error"] == nil {
			t.Fatalf("expected cross-target sudo credential denial, got %#v", respWrongTarget)
		}
		deniedToken := f.user(t, "other-op", ScopeGrant{Cluster: "other", Instance: "node"})
		wsURL := strings.Replace(f.server.URL, "http://", "ws://", 1) + "/v1/rpc?cluster=dev&instance=local"
		hdr := http.Header{"Authorization": {"Bearer " + deniedToken.Plaintext}}
		conn, httpResp, wsErr := websocket.DefaultDialer.Dial(wsURL, hdr)
		if conn != nil {
			_ = conn.Close()
		}
		if wsErr == nil || httpResp == nil || httpResp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for ungranted user, err=%v resp=%v", wsErr, httpResp)
		}
	})

	t.Run("legacy agent without managedSudo rejects sudo but allows plain shell", func(t *testing.T) {
		ag := f.hub.getAgent("dev", "local")
		ag.ManagedSudo = false
		defer func() { ag.ManagedSudo = true }()

		respSudo, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id": "shell-sudo-legacy-agent",
			"sudo":       true,
			"command":    "id",
		})
		errObj, _ := respSudo["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(errObj["message"].(string), "managed_sudo_unsupported") {
			t.Fatalf("expected managed_sudo_unsupported, got %#v", respSudo)
		}

		respPlain, outPlain := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id": "shell-plain-legacy-agent",
			"command":    "echo PLAIN_OK",
		})
		if respPlain["error"] != nil || !strings.Contains(outPlain, "PLAIN_OK") {
			t.Fatalf("plain doops_shell must stay backward-compatible, got resp=%#v out=%q", respPlain, outPlain)
		}
	})

	t.Run("sudo without credential runs sudo -n for NOPASSWD", func(t *testing.T) {
		installFakeSudoScript(t, canaryPass, true)
		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id": "shell-sudo-nopasswd",
			"sudo":       true,
			"command":    "echo NOPASSWD_OK",
		})
		if resp["error"] != nil || !strings.Contains(out, "NOPASSWD_OK") {
			t.Fatalf("expected sudo -n NOPASSWD success, got resp=%#v out=%q", resp, out)
		}
	})

	t.Run("revoked credential fails closed", func(t *testing.T) {
		installFakeSudoScript(t, canaryPass, false)
		if err := f.store.RevokeCredential(res.ID, adminID); err != nil {
			t.Fatalf("revoke credential: %v", err)
		}
		_ = ver
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_shell", map[string]interface{}{
			"session_id":          "shell-sudo-revoked",
			"sudo":                true,
			"sudo_credential_ref": "local-sudo-pass",
			"command":             "id",
		})
		if resp["error"] == nil {
			t.Fatalf("expected revoked sudo credential to fail closed, got %#v", resp)
		}
	})
}
