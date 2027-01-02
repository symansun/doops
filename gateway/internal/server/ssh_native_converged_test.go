package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"golang.org/x/crypto/ssh"
)

func startPasswordTestSSHServer(
	t *testing.T,
	wantUser, wantPass string,
	keyboardInteractiveOnly bool,
	execHandler func(channel ssh.Channel, command string),
) int {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{}
	if keyboardInteractiveOnly {
		cfg.KeyboardInteractiveCallback = func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			if conn.User() != wantUser {
				return nil, fmt.Errorf("wrong user")
			}
			answers, err := client(conn.User(), "", []string{"Password: "}, []bool{false})
			if err != nil || len(answers) != 1 || answers[0] != wantPass {
				return nil, fmt.Errorf("bad keyboard-interactive password")
			}
			return &ssh.Permissions{}, nil
		}
	} else {
		cfg.PasswordCallback = func(conn ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if conn.User() == wantUser && string(pass) == wantPass {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("bad password")
		}
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(15 * time.Second))
				sConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)
				for incoming := range chans {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func(channel ssh.Channel, reqCh <-chan *ssh.Request) {
						defer channel.Close()
						for req := range reqCh {
							if req.Type == "exec" {
								var payload struct{ Command string }
								if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
									_ = req.Reply(false, nil)
									return
								}
								_ = req.Reply(true, nil)
								execHandler(channel, payload.Command)
								return
							}
							_ = req.Reply(false, nil)
						}
					}(ch, requests)
				}
			}(raw)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func startPTYPasswordTestSSHServer(
	t *testing.T,
	wantUser, wantPass string,
	resizedCols, resizedRows *atomic.Int32,
) int {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if conn.User() == wantUser && string(pass) == wantPass {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("bad password")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)
				for incoming := range chans {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func(channel ssh.Channel, reqCh <-chan *ssh.Request) {
						defer channel.Close()
						for req := range reqCh {
							switch req.Type {
							case "pty-req":
								_ = req.Reply(true, nil)
							case "window-change":
								var win struct {
									Cols     uint32
									Rows     uint32
									WidthPx  uint32
									HeightPx uint32
								}
								if ssh.Unmarshal(req.Payload, &win) == nil {
									resizedCols.Store(int32(win.Cols))
									resizedRows.Store(int32(win.Rows))
								}
								_ = req.Reply(true, nil)
							case "shell":
								_ = req.Reply(true, nil)
								_, _ = io.WriteString(channel, "SSH_PTY_READY\r\n")
								go func() {
									buf := make([]byte, 1024)
									for {
										n, rerr := channel.Read(buf)
										if n > 0 {
											line := string(buf[:n])
											_, _ = io.WriteString(channel, "ECHO:"+line)
											if strings.Contains(line, "exit") {
												_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
												_ = channel.Close()
												return
											}
										}
										if rerr != nil {
											return
										}
									}
								}()
							default:
								_ = req.Reply(false, nil)
							}
						}
					}(ch, requests)
				}
			}(raw)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func setupSSHConvergedFixture(t *testing.T) (*executionLifecycleFixture, string, CreatedToken) {
	t.Helper()
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "unit-test-secret-key-for-native-ssh-converged-32bytes!!")
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{AllowUnenrolledCredentialDelivery: true})
	agent := agentserver.NewGateway()
	t.Cleanup(agent.Terminals.CloseAll)
	conn := dialFakeGatewayAgent(t, f.server.URL, "dev", "local")
	done := make(chan struct{})
	go func() {
		defer close(done)
		agent.ServeGatewayWebSocketConnWithReady(conn, "native-ssh-agent", nil)
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("agent did not stop")
		}
	})
	waitForGatewayAgent(t, f.hub, "dev", "local")

	adminAuth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	opToken := f.user(t, "ssh-op", ScopeGrant{Cluster: "dev", Instance: "local"})
	return f, adminAuth.UserID, opToken
}

func callGatewayToolCollectOutput(t *testing.T, f *executionLifecycleFixture, token CreatedToken, tool string, args map[string]interface{}) (map[string]interface{}, string) {
	t.Helper()
	client := f.client(t, token)
	if err := client.WriteJSON(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name":      tool,
			"arguments": args,
		},
	}); err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	for {
		var msg map[string]interface{}
		if err := client.ReadJSON(&msg); err != nil {
			t.Fatalf("read ws: %v", err)
		}
		if method, _ := msg["method"].(string); method == "notifications/message" {
			if p, ok := msg["params"].(map[string]interface{}); ok {
				if data, ok := p["data"].(string); ok {
					streamed.WriteString(data)
				}
			}
			continue
		}
		if msg["id"] != nil {
			return msg, streamed.String()
		}
	}
}

func TestNativeSSHManagedCredentialPasswordAndKeyboardInteractive(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	canaryPass := `Canary!@#$"'\ 001`

	// Create, put active version, and grant a managed opaqueSecret credential bound to dev/local.
	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "ssh-demo-pass",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{"data": {"SSH_PASS": canaryPass, "SSH_USER": "root"}})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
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

	for _, kbOnly := range []bool{false, true} {
		modeName := "password"
		if kbOnly {
			modeName = "keyboard_interactive"
		}
		t.Run(modeName, func(t *testing.T) {
			port := startPasswordTestSSHServer(t, "root", canaryPass, kbOnly, func(ch ssh.Channel, command string) {
				// Intentionally echo both normal output and the canary secret to verify output redaction.
				_, _ = io.WriteString(ch, "HOST=node-demo CMD="+command+" LEAK="+canaryPass+"\n")
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			})

			resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
				"session_id":     "ssh-cred-" + modeName,
				"host":           "127.0.0.1",
				"port":           port,
				"credential_ref": "ssh-demo-pass",
				"command":        []string{"hostname"},
			})
			if resp["error"] != nil {
				t.Fatalf("expected success, got rpc error: %#v", resp["error"])
			}
			result, _ := resp["result"].(map[string]interface{})
			if isErr, _ := result["isError"].(bool); isErr {
				t.Fatalf("expected success tool result, got: %#v (out=%q)", result, out)
			}
			if !strings.Contains(out, "HOST=node-demo") {
				t.Fatalf("missing expected remote stdout: %q", out)
			}
			if strings.Contains(out, canaryPass) {
				t.Fatalf("canary password leaked into stdout: %q", out)
			}
			if !strings.Contains(out, "LEAK=[REDACTED]") {
				t.Fatalf("expected canary redaction marker in output: %q", out)
			}

			// Verify zero leftover runtime opaque files in Agent memory map.
			agentserver.RuntimeOpaqueContexts.Lock()
			left := len(agentserver.RuntimeOpaqueContexts.ByPath)
			agentserver.RuntimeOpaqueContexts.Unlock()
			if left != 0 {
				t.Fatalf("expected 0 leftover runtime opaque handles, got %d", left)
			}
		})
	}

	t.Run("wrong_password_deterministic_pre_exec_255", func(t *testing.T) {
		port := startPasswordTestSSHServer(t, "root", "different-password-xyz", false, func(ch ssh.Channel, command string) {
			t.Error("exec handler must not run on auth failure")
		})
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":     "ssh-bad-pass",
			"host":           "127.0.0.1",
			"port":           port,
			"credential_ref": "ssh-demo-pass",
			"command":        []string{"hostname"},
		})
		if resp["error"] != nil {
			t.Fatalf("expected deterministic tool error (not execution_outcome_unknown RPC error): %#v", resp["error"])
		}
		result, _ := resp["result"].(map[string]interface{})
		if isErr, _ := result["isError"].(bool); !isErr {
			t.Fatalf("expected tool error on bad password: %#v", result)
		}
		if code, _ := result["sshExitCode"].(float64); int(code) != 255 {
			t.Fatalf("expected sshExitCode=255, got %#v", result)
		}
		if preExec, _ := result["sshPreExecFailure"].(bool); !preExec {
			t.Fatalf("expected sshPreExecFailure=true, got %#v", result)
		}
	})

	t.Run("batchmode_conflict_rejected", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":     "ssh-batch-conflict",
			"host":           "127.0.0.1",
			"port":           22,
			"credential_ref": "ssh-demo-pass",
			"options":        []string{"-oBatchMode=yes"},
			"command":        []string{"hostname"},
		})
		result, _ := resp["result"].(map[string]interface{})
		if isErr, _ := result["isError"].(bool); !isErr {
			t.Fatalf("expected BatchMode=yes with password credential to fail, got %#v", resp)
		}
	})

	t.Run("spoofed_auth_handle_rejected", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":      "ssh-spoof",
			"host":            "127.0.0.1",
			"ssh_auth_handle": "/tmp/doops-runtime-opaque-fake/env.json",
			"command":         []string{"hostname"},
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "ssh_auth_handle is gateway-managed") {
			t.Fatalf("expected spoofed ssh_auth_handle to be rejected, got %#v", resp)
		}
	})

	// Verify canary password never appears in Gateway audit records.
	audits, err := f.store.ListAudit(50)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audits {
		if strings.Contains(a.CommandSummary, canaryPass) || strings.Contains(a.Error, canaryPass) || strings.Contains(a.Tail, canaryPass) {
			t.Fatalf("canary password leaked into audit record: %+v", a)
		}
	}

	t.Run("revoked_credential_fails_closed", func(t *testing.T) {
		if err := f.store.RevokeCredential(res.ID, adminID); err != nil {
			t.Fatal(err)
		}
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":     "ssh-revoked-cred",
			"host":           "127.0.0.1",
			"port":           22,
			"credential_ref": "ssh-demo-pass",
			"command":        []string{"hostname"},
		})
		if resp["error"] == nil {
			t.Fatalf("expected revoked credential to fail closed, got %#v", resp)
		}
	})

	t.Run("legacy_agent_without_nativeSSH_fails_closed", func(t *testing.T) {
		ag := f.hub.getAgent("dev", "local")
		if ag == nil {
			t.Fatal("agent missing")
		}
		ag.NativeSSH = false
		defer func() { ag.NativeSSH = true }()
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":     "ssh-legacy-agent",
			"host":           "127.0.0.1",
			"port":           22,
			"credential_ref": "ssh-demo-pass",
			"command":        []string{"hostname"},
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "native_ssh_unsupported") {
			t.Fatalf("expected native_ssh_unsupported for legacy agent, got %#v", resp)
		}
	})
}

func seedMongoManagedMachineSSHForTest(t *testing.T, store *testMongoStore, assetID, cluster, instance, username, password, actorID string) {
	t.Helper()
	payload, err := json.Marshal(map[string]map[string]string{
		"data": {"username": username, "password": password},
	})
	if err != nil {
		t.Fatalf("marshal managed machine ssh payload: %v", err)
	}
	res, err := store.CreateCredential(CredentialCreateRequest{
		Name:      "managed-ssh-" + assetID + "-" + username,
		Scope:     CredentialScopePlatform,
		OwnerID:   actorID,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: actorID,
	})
	if err != nil {
		t.Fatalf("create managed machine ssh credential: %v", err)
	}
	ver, err := store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      json.RawMessage(payload),
		CreatedBy:    actorID,
	})
	if err != nil {
		t.Fatalf("put managed machine ssh version: %v", err)
	}
	if err := store.PromoteCredentialVersion(res.ID, ver.ID, actorID); err != nil {
		t.Fatalf("promote managed machine ssh version: %v", err)
	}
	if _, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: res.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   cluster,
			Instance:  instance,
			Namespace: "default",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: actorID,
	}); err != nil {
		t.Fatalf("grant managed machine ssh credential: %v", err)
	}
	nowText := formatTime(time.Now().UTC())
	if _, err := store.Collection("credentials").InsertOne(context.Background(), mongoMachineCredentialDoc{
		ID:        "inventory_machine_credential:" + assetID,
		Kind:      "inventory_machine_credential",
		UpdatedAt: nowText,
		Binding: mongoMachineCredentialRecord{
			AssetID:      assetID,
			CredentialID: res.ID,
			SSHPort:      22,
			Username:     username,
			UpdatedBy:    actorID,
			UpdatedAt:    nowText,
		},
	}); err != nil {
		t.Fatalf("bind managed machine ssh credential: %v", err)
	}
}

func TestNativeSSHMachineVaultLoginEndToEndAndIsolation(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	canaryPass := `VaultSecret!@#2026`

	nowText := formatTime(time.Now().UTC())
	if _, err := f.store.Collection("assets").InsertMany(context.Background(), []any{
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:asset-ssh-01",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: "dev", Instance: "local"},
			Machine: mongoMachineAssetRecord{
				AssetID:   "asset-ssh-01",
				Name:      "test-node-01",
				Kind:      "physical",
				Address:   "127.0.0.1",
				Cluster:   "dev",
				Instance:  "local",
				CreatedAt: nowText,
				Active:    true,
				Tags:      []string{},
			},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:asset-other",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: "other", Instance: "isolated"},
			Machine: mongoMachineAssetRecord{
				AssetID:   "asset-other",
				Name:      "other-tenant-node",
				Kind:      "physical",
				Address:   "127.0.0.1",
				Cluster:   "other",
				Instance:  "isolated",
				CreatedAt: nowText,
				Active:    true,
				Tags:      []string{},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	seedMongoManagedMachineSSHForTest(t, f.store, "asset-ssh-01", "dev", "local", "root", canaryPass, adminID)
	seedMongoManagedMachineSSHForTest(t, f.store, "asset-other", "other", "isolated", "root", "OtherSecret!@#", adminID)

	port := startPasswordTestSSHServer(t, "root", canaryPass, false, func(ch ssh.Channel, command string) {
		_, _ = io.WriteString(ch, "VAULT_OK "+command+"\n")
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	})

	// 1. Authorized non-admin user connects to visible machine asset-ssh-01 without passing host or password.
	resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
		"session_id": "ssh-vault-ok",
		"machine_id": "asset-ssh-01",
		"port":       port,
		"command":    []string{"uname", "-n"},
	})
	if resp["error"] != nil {
		t.Fatalf("expected machine vault SSH to succeed, got rpc error: %#v", resp["error"])
	}
	if !strings.Contains(out, "VAULT_OK") || strings.Contains(out, canaryPass) {
		t.Fatalf("unexpected output: %q", out)
	}

	// 2. Non-admin user cannot borrow another tenant's machine password (asset-other bound to other/isolated).
	respDeny, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
		"session_id": "ssh-vault-cross-tenant",
		"machine_id": "asset-other",
		"port":       port,
		"command":    []string{"id"},
	})
	errObj, _ := respDeny["error"].(map[string]interface{})
	if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "machine_not_found") {
		t.Fatalf("expected cross-tenant machine vault access to fail closed with machine_not_found, got %#v", respDeny)
	}

	// 3. Interactive terminal (doops_terminal op=open) reuses the exact same machine vault + pure-Go SSH engine.
	var gotCols, gotRows atomic.Int32
	ptyPort := startPTYPasswordTestSSHServer(t, "root", canaryPass, &gotCols, &gotRows)
	openResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
		"session_id": "term-ssh-01",
		"op":         "open",
		"machine_id": "asset-ssh-01",
		"ssh_port":   ptyPort,
		"cols":       100,
		"rows":       30,
	})
	if openResp["error"] != nil {
		t.Fatalf("terminal SSH open failed: %#v", openResp["error"])
	}
	// Verify runtime opaque handle was ALREADY shredded before terminal even closes.
	agentserver.RuntimeOpaqueContexts.Lock()
	leftAfterOpen := len(agentserver.RuntimeOpaqueContexts.ByPath)
	agentserver.RuntimeOpaqueContexts.Unlock()
	if leftAfterOpen != 0 {
		t.Fatalf("expected 0 runtime opaque handles after terminal SSH handshake, got %d", leftAfterOpen)
	}

	openResult := decodeTerminalToolResult(t, openResp)
	termID, _ := openResult["term"].(string)
	if termID == "" {
		t.Fatalf("expected non-empty term id, got %#v", openResult)
	}

	// Resize propagates window-change to remote SSH PTY.
	resizeResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
		"session_id": "term-ssh-01",
		"op":         "resize",
		"term":       termID,
		"cols":       132,
		"rows":       42,
	})
	if resizeResp["error"] != nil {
		t.Fatalf("terminal SSH resize failed: %#v", resizeResp["error"])
	}

	// Send input and read echoed output.
	inputResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
		"session_id": "term-ssh-01",
		"op":         "input",
		"term":       termID,
		"data":       base64.StdEncoding.EncodeToString([]byte("hello-ssh\n")),
	})
	if inputResp["error"] != nil {
		t.Fatalf("terminal SSH input failed: %#v", inputResp["error"])
	}

	var combined strings.Builder
	var cursor int64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		readResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
			"session_id": "term-ssh-01",
			"op":         "read",
			"term":       termID,
			"cursor":     cursor,
			"wait_ms":    500,
		})
		readData := decodeTerminalToolResult(t, readResp)
		if b64, _ := readData["data"].(string); b64 != "" {
			raw, _ := base64.StdEncoding.DecodeString(b64)
			combined.Write(raw)
		}
		if next, ok := readData["cursor"].(float64); ok {
			cursor = int64(next)
		}
		if strings.Contains(combined.String(), "SSH_PTY_READY") && strings.Contains(combined.String(), "ECHO:hello-ssh") {
			break
		}
	}
	if !strings.Contains(combined.String(), "ECHO:hello-ssh") {
		t.Fatalf("expected SSH PTY output to contain ECHO:hello-ssh, got %q", combined.String())
	}
	requireEventually(t, 2*time.Second, func() bool {
		return gotCols.Load() == 132 && gotRows.Load() == 42
	})

	closeResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
		"session_id": "term-ssh-01",
		"op":         "close",
		"term":       termID,
	})
	if closeResp["error"] != nil {
		t.Fatalf("terminal SSH close failed: %#v", closeResp["error"])
	}

	// Ensure no canary password exists in temp dir or audit logs.
	if matches, _ := os.ReadDir(os.TempDir()); len(matches) > 0 {
		for _, entry := range matches {
			if strings.HasPrefix(entry.Name(), "doops-runtime-opaque-") {
				if raw, err := os.ReadFile(os.TempDir() + "/" + entry.Name() + "/env.json"); err == nil && strings.Contains(string(raw), canaryPass) {
					t.Fatalf("leftover runtime opaque file still contains canary: %s", entry.Name())
				}
			}
		}
	}
}

func decodeTerminalToolResult(t *testing.T, rpcResp map[string]interface{}) map[string]interface{} {
	t.Helper()
	res, _ := rpcResp["result"].(map[string]interface{})
	content, _ := res["content"].([]interface{})
	if len(content) == 0 {
		t.Fatalf("empty terminal tool content: %#v", rpcResp)
	}
	first, _ := content[0].(map[string]interface{})
	text, _ := first["text"].(string)
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode terminal json %q: %v", text, err)
	}
	return out
}

func startKeyOnlyTestSSHServer(
	t *testing.T,
	wantUser string,
	execHandler func(channel ssh.Channel, command string, hasPTY bool),
) (int, string) {
	t.Helper()
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	allowedPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() == wantUser && string(key.Marshal()) == string(allowedPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
		// PasswordCallback is intentionally omitted: SSH login MUST use public key only.
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(15 * time.Second))
				sConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)
				for incoming := range chans {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func(channel ssh.Channel, reqCh <-chan *ssh.Request) {
						defer channel.Close()
						hasPTY := false
						for req := range reqCh {
							switch req.Type {
							case "pty-req":
								hasPTY = true
								_ = req.Reply(true, nil)
							case "exec":
								var payload struct{ Command string }
								if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
									_ = req.Reply(false, nil)
									return
								}
								_ = req.Reply(true, nil)
								execHandler(channel, payload.Command, hasPTY)
								return
							default:
								_ = req.Reply(false, nil)
							}
						}
					}(ch, requests)
				}
			}(raw)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, keyPath
}

func extractSudoPromptMarkerFromCmd(command string) string {
	idx := strings.Index(command, "__DOOPS_SUDO_PROMPT_")
	if idx < 0 {
		return ""
	}
	end := strings.Index(command[idx+len("__DOOPS_SUDO_PROMPT_"):], "__")
	if end < 0 {
		return ""
	}
	return command[idx : idx+len("__DOOPS_SUDO_PROMPT_")+end+2]
}

func TestNativeSSHSudoKeyAuthWithSeparateSudoCredential(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	sudoSecret := `CanarySUDO!@#$"'\ 22`

	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "canary-sudo-pass",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{"data": {"SUDO_PASS": sudoSecret}})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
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

	port, keyPath := startKeyOnlyTestSSHServer(t, "ops", func(ch ssh.Channel, command string, _ bool) {
		marker := extractSudoPromptMarkerFromCmd(command)
		if marker == "" || !strings.HasPrefix(command, "sudo -S -p ") {
			_, _ = io.WriteString(ch.Stderr(), "expected sudo -S -p wrapper, got: "+command+"\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{2}))
			return
		}
		// Write marker split across two stderr chunks with NO trailing newline.
		mid := len(marker) / 2
		_, _ = io.WriteString(ch.Stderr(), marker[:mid])
		time.Sleep(15 * time.Millisecond)
		_, _ = io.WriteString(ch.Stderr(), marker[mid:])

		buf, readErr := io.ReadAll(ch)
		if readErr != nil || strings.TrimSpace(string(buf)) != sudoSecret {
			_, _ = io.WriteString(ch.Stderr(), "Sorry, try again.\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
			return
		}
		_, _ = io.WriteString(ch, "SUDO_OK=1 LEAK="+sudoSecret+"\n")
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	})

	resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
		"session_id":          "ssh-key-plus-sudo-cred",
		"host":                "ops@127.0.0.1",
		"port":                port,
		"options":             []string{"-i", keyPath, "-oStrictHostKeyChecking=no", "-oUserKnownHostsFile=/dev/null"},
		"sudo":                true,
		"sudo_user":           "root",
		"sudo_credential_ref": "canary-sudo-pass",
		"command":             []string{"systemctl", "status", "nginx"},
	})
	if resp["error"] != nil {
		t.Fatalf("expected key-auth SSH + managed sudo to succeed, got rpc error: %#v", resp["error"])
	}
	if resMap, _ := resp["result"].(map[string]interface{}); resMap["isError"] == true {
		t.Fatalf("expected non-error tool result, got %#v (out=%q)", resMap, out)
	}
	if !strings.Contains(out, "SUDO_OK=1 LEAK=[REDACTED]") {
		t.Fatalf("expected SUDO_OK=1 and redacted leak, got %q", out)
	}
	if strings.Contains(out, sudoSecret) || strings.Contains(out, "__DOOPS_SUDO_PROMPT_") {
		t.Fatalf("secret or prompt marker leaked to output: %q", out)
	}
	agentserver.RuntimeOpaqueContexts.Lock()
	left := len(agentserver.RuntimeOpaqueContexts.ByPath)
	agentserver.RuntimeOpaqueContexts.Unlock()
	if left != 0 {
		t.Fatalf("expected runtime opaque handle shredded, got %d left", left)
	}

	events, err := f.store.ListAudit(20)
	if err != nil || len(events) == 0 {
		t.Fatalf("list audit events failed: %v", err)
	}
	foundSummary := false
	for _, ev := range events {
		if strings.Contains(ev.CommandSummary, sudoSecret) || strings.Contains(ev.Tail, sudoSecret) {
			t.Fatalf("audit leaked sudo secret: %+v", ev)
		}
		if strings.Contains(ev.CommandSummary, "sudo=true") && strings.Contains(ev.CommandSummary, "sudo_credential_ref=canary-sudo-pass") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("expected sudo metadata in audit summary, got %+v", events)
	}
}

func TestNativeSSHSudoReuseRequireTTYNoPasswdAndLegacyGate(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	sshAndSudoPass := "CombinedPass!001"

	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "combined-ssh-sudo",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{"data": {"username": "ops", "password": sshAndSudoPass}})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: res.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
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

	t.Run("reuse credential password with requiretty PTY retry", func(t *testing.T) {
		var attempts atomic.Int32
		_, hostKey, _ := ed25519.GenerateKey(rand.Reader)
		hostSigner, _ := ssh.NewSignerFromKey(hostKey)
		cfg := &ssh.ServerConfig{
			PasswordCallback: func(conn ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
				if conn.User() == "ops" && string(pass) == sshAndSudoPass {
					return &ssh.Permissions{}, nil
				}
				return nil, fmt.Errorf("bad password")
			},
		}
		cfg.AddHostKey(hostSigner)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				raw, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					sConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
					if err != nil {
						return
					}
					defer sConn.Close()
					go ssh.DiscardRequests(reqs)
					for incoming := range chans {
						ch, reqCh, err := incoming.Accept()
						if err != nil {
							return
						}
						go func(channel ssh.Channel, requests <-chan *ssh.Request) {
							defer channel.Close()
							hasPTY := false
							for req := range requests {
								switch req.Type {
								case "pty-req":
									hasPTY = true
									_ = req.Reply(true, nil)
								case "exec":
									var p struct{ Command string }
									_ = ssh.Unmarshal(req.Payload, &p)
									_ = req.Reply(true, nil)
									n := attempts.Add(1)
									if !hasPTY {
										_, _ = io.WriteString(channel.Stderr(), "sudo: sorry, you must have a tty to run sudo\n")
										_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
										return
									}
									marker := extractSudoPromptMarkerFromCmd(p.Command)
									// In PTY mode prompt arrives on stdout; verify stdin receives password once and closes.
									_, _ = io.WriteString(channel, marker)
									got, _ := io.ReadAll(channel)
									if strings.TrimSpace(string(got)) != sshAndSudoPass {
										_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
										return
									}
									_, _ = io.WriteString(channel, fmt.Sprintf("PTY_RETRY_OK attempt=%d\n", n))
									_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
									return
								default:
									_ = req.Reply(false, nil)
								}
							}
						}(ch, reqCh)
					}
				}(raw)
			}
		}()

		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":     "ssh-sudo-requiretty",
			"host":           "127.0.0.1",
			"port":           ln.Addr().(*net.TCPAddr).Port,
			"credential_ref": "combined-ssh-sudo",
			"sudo":           true,
			"command":        []string{"whoami"},
		})
		if resp["error"] != nil {
			t.Fatalf("expected PTY retry to succeed, got rpc error: %#v", resp["error"])
		}
		if !strings.Contains(out, "PTY_RETRY_OK attempt=2") || strings.Contains(out, "__DOOPS_SUDO_PROMPT_") {
			t.Fatalf("expected attempt=2 PTY success without marker leak, got %q", out)
		}
	})

	t.Run("NOPASSWD never receives password on stdin", func(t *testing.T) {
		var stdinLen atomic.Int32
		port, keyPath := startKeyOnlyTestSSHServer(t, "ops", func(ch ssh.Channel, command string, _ bool) {
			// Command reads stdin and exits; password MUST NOT be sent because marker was never emitted.
			go func() {
				b, _ := io.ReadAll(ch)
				stdinLen.Store(int32(len(b)))
			}()
			time.Sleep(30 * time.Millisecond)
			_, _ = io.WriteString(ch, "NOPASSWD_RAN="+command+"\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		})
		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":          "ssh-sudo-nopasswd-no-leak",
			"host":                "ops@127.0.0.1",
			"port":                port,
			"options":             []string{"-i", keyPath, "-oStrictHostKeyChecking=no", "-oUserKnownHostsFile=/dev/null"},
			"sudo":                true,
			"sudo_credential_ref": "combined-ssh-sudo",
			"command":             []string{"hostname"},
		})
		if resp["error"] != nil || !strings.Contains(out, "NOPASSWD_RAN=") {
			t.Fatalf("expected NOPASSWD command to succeed, got resp=%#v out=%q", resp, out)
		}
		if stdinLen.Load() != 0 {
			t.Fatalf("password must NOT be written to stdin when sudo does not emit prompt, wrote %d bytes", stdinLen.Load())
		}
	})

	t.Run("legacy agent without managedSudo rejects sudo", func(t *testing.T) {
		ag := f.hub.getAgent("dev", "local")
		ag.ManagedSudo = false
		defer func() { ag.ManagedSudo = true }()

		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id": "ssh-sudo-legacy-agent",
			"host":       "ops@127.0.0.1",
			"port":       22,
			"sudo":       true,
			"command":    []string{"id"},
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(errObj["message"].(string), "managed_sudo_unsupported") {
			t.Fatalf("expected managed_sudo_unsupported, got %#v", resp)
		}
	})
}
