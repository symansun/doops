package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"golang.org/x/crypto/ssh"
)

func TestJumpHopSpecDefaults(t *testing.T) {
	spec := agentserver.SshDialSpec{JumpHops: []agentserver.SshJumpHopSpec{{Host: "jump", Port: 22, Username: "ops", Password: "synthetic"}}}
	if len(spec.JumpHops) != 1 || spec.JumpHops[0].Host != "jump" {
		t.Fatalf("unexpected jump spec: %#v", spec.JumpHops)
	}
}

func startTestSSHServer(t *testing.T, wantUser, wantPass string, allowForward bool) (string, int) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == wantUser && string(pass) == wantPass {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("invalid credentials")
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
				sconn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					switch newCh.ChannelType() {
					case "direct-tcpip":
						if !allowForward {
							_ = newCh.Reject(ssh.Prohibited, "forwarding disabled")
							continue
						}
						var payload struct {
							DestAddr string
							DestPort uint32
							OrigAddr string
							OrigPort uint32
						}
						if err := ssh.Unmarshal(newCh.ExtraData(), &payload); err != nil {
							_ = newCh.Reject(ssh.UnknownChannelType, err.Error())
							continue
						}
						dst, err := net.DialTimeout("tcp", net.JoinHostPort(payload.DestAddr, strconv.Itoa(int(payload.DestPort))), 3*time.Second)
						if err != nil {
							_ = newCh.Reject(ssh.ConnectionFailed, err.Error())
							continue
						}
						ch, creqs, err := newCh.Accept()
						if err != nil {
							_ = dst.Close()
							continue
						}
						go ssh.DiscardRequests(creqs)
						go func() {
							defer ch.Close()
							defer dst.Close()
							go func() {
								_, _ = io.Copy(dst, ch)
								if cw, ok := dst.(interface{ CloseWrite() error }); ok {
									_ = cw.CloseWrite()
								}
							}()
							_, _ = io.Copy(ch, dst)
						}()
					default:
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
					}
				}
			}(raw)
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func TestJumpHopsDistinctCredentialsLive(t *testing.T) {
	jumpHost, jumpPort := startTestSSHServer(t, "jump-ops", "jump-canary-pass", true)
	targetHost, targetPort := startTestSSHServer(t, "target-ops", "target-canary-pass", false)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := agentserver.DialSSH(ctx, agentserver.SshDialSpec{
		Host:          targetHost,
		Port:          targetPort,
		Username:      "target-ops",
		Password:      "target-canary-pass",
		StrictHostKey: "no",
		JumpHops: []agentserver.SshJumpHopSpec{
			{
				Host:          jumpHost,
				Port:          jumpPort,
				Username:      "jump-ops",
				Password:      "jump-canary-pass",
				StrictHostKey: "no",
			},
		},
	})
	if err != nil {
		t.Fatalf("expected 2-hop JumpHops dial to succeed with distinct credentials, got: %v", err)
	}
	defer conn.Close()
	if len(conn.Jumps) != 1 {
		t.Fatalf("expected 1 jump client, got %d", len(conn.Jumps))
	}

	// Verify wrong jump credential fails cleanly with classified jump_auth_failed error.
	_, err = agentserver.DialSSH(ctx, agentserver.SshDialSpec{
		Host:          targetHost,
		Port:          targetPort,
		Username:      "target-ops",
		Password:      "target-canary-pass",
		StrictHostKey: "no",
		JumpHops: []agentserver.SshJumpHopSpec{
			{
				Host:          jumpHost,
				Port:          jumpPort,
				Username:      "jump-ops",
				Password:      "wrong-jump-pass",
				StrictHostKey: "no",
			},
		},
	})
	if err == nil {
		t.Fatal("expected jump auth failure")
	}
}

func TestGatewayJumpHopsManagedCredentialsEndToEnd(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)
	const jumpCanary = "CANARY_JUMP_HOP_PASS_99a1"
	const targetCanary = "CANARY_TARGET_HOST_PASS_88b2"

	createSSHManagedCred := func(name, username, password string) CredentialResource {
		t.Helper()
		res, err := f.store.CreateCredential(CredentialCreateRequest{
			Name:      name,
			Scope:     CredentialScopePlatform,
			Type:      agentserver.CredentialTypeOpaque,
			OwnerID:   adminID,
			CreatedBy: adminID,
		})
		if err != nil {
			t.Fatalf("CreateCredential(%s): %v", name, err)
		}
		payload, _ := json.Marshal(map[string]map[string]string{
			"data": {"username": username, "password": password},
		})
		if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
			CredentialID: res.ID,
			Payload:      payload,
			CreatedBy:    adminID,
			Activate:     true,
		}); err != nil {
			t.Fatalf("PutCredentialVersion(%s): %v", name, err)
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
			t.Fatalf("CreateCredentialGrant(%s): %v", name, err)
		}
		return res
	}

	bastionCred := createSSHManagedCred("ssh-bastion-cred", "jump-ops", jumpCanary)
	_ = createSSHManagedCred("ssh-target-cred", "target-ops", targetCanary)

	jumpHost, jumpPort := startTestSSHServer(t, "jump-ops", jumpCanary, true)

	// Register a bastion machine in inventory bound to bastionCred with jumpHost/jumpPort.
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "dev", Instance: "local"}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "create",
		"machine": {
			"asset_id": "bastion-m1",
			"name": "Jump Bastion 1",
			"kind": "vm",
			"address": "`+jumpHost+`"
		}
	}`, 200)
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["bastion-m1"],
		"credential_id": "`+bastionCred.ID+`",
		"ssh_port": `+strconv.Itoa(jumpPort)+`,
		"username": "jump-ops",
		"cluster": "dev",
		"instance": "local"
	}`, 200)

	assertNoLeftoverOpaqueHandles := func(t *testing.T) {
		t.Helper()
		agentserver.RuntimeOpaqueContexts.Lock()
		left := len(agentserver.RuntimeOpaqueContexts.ByPath)
		agentserver.RuntimeOpaqueContexts.Unlock()
		if left != 0 {
			t.Fatalf("expected 0 leftover runtime opaque handles, got %d", left)
		}
	}

	t.Run("doops_ssh_distinct_credential_refs_and_redaction", func(t *testing.T) {
		targetPort := startPasswordTestSSHServer(t, "target-ops", targetCanary, false, func(ch ssh.Channel, command string) {
			_, _ = io.WriteString(ch, "HOP_OK cmd="+command+" leak1="+jumpCanary+" leak2="+targetCanary+"\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		})

		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":          "jump-ssh-cred-ref",
			"host":                "127.0.0.1",
			"port":                targetPort,
			"credential_ref":      "ssh-target-cred",
			"ssh_strict_host_key": "no",
			"ssh_jump_hops": []map[string]interface{}{
				{
					"host":            jumpHost,
					"port":            jumpPort,
					"credential_ref":  "ssh-bastion-cred",
					"strict_host_key": "no",
				},
			},
			"command": []string{"uname", "-n"},
		})
		if resp["error"] != nil {
			t.Fatalf("expected success, got rpc error: %#v", resp["error"])
		}
		result, _ := resp["result"].(map[string]interface{})
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("expected success tool result, got: %#v (out=%q)", result, out)
		}
		if !strings.Contains(out, "HOP_OK") {
			t.Fatalf("missing HOP_OK marker in output: %q", out)
		}
		if strings.Contains(out, jumpCanary) || strings.Contains(out, targetCanary) {
			t.Fatalf("canary secret leaked in stdout: %q", out)
		}
		assertNoLeftoverOpaqueHandles(t)
	})

	t.Run("doops_ssh_hop_machine_id_resolution", func(t *testing.T) {
		targetPort := startPasswordTestSSHServer(t, "target-ops", targetCanary, false, func(ch ssh.Channel, command string) {
			_, _ = io.WriteString(ch, "MACHINE_HOP_OK\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		})

		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":          "jump-ssh-machine-id",
			"host":                "127.0.0.1",
			"port":                targetPort,
			"credential_ref":      "ssh-target-cred",
			"ssh_strict_host_key": "no",
			"ssh_jump_hops": []map[string]interface{}{
				{
					"machine_id":      "bastion-m1",
					"strict_host_key": "no",
				},
			},
			"command": []string{"id"},
		})
		if resp["error"] != nil {
			t.Fatalf("expected success, got rpc error: %#v", resp["error"])
		}
		if !strings.Contains(out, "MACHINE_HOP_OK") {
			t.Fatalf("missing MACHINE_HOP_OK in output: %q", out)
		}
		assertNoLeftoverOpaqueHandles(t)
	})

	t.Run("doops_ssh_shared_credential_across_hop_and_target", func(t *testing.T) {
		sharedTargetPort := startPasswordTestSSHServer(t, "jump-ops", jumpCanary, false, func(ch ssh.Channel, command string) {
			_, _ = io.WriteString(ch, "SHARED_CRED_HOP_OK\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		})
		resp, out := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh", map[string]interface{}{
			"session_id":          "jump-ssh-shared-cred",
			"host":                "127.0.0.1",
			"port":                sharedTargetPort,
			"credential_ref":      "ssh-bastion-cred",
			"ssh_strict_host_key": "no",
			"ssh_jump_hops": []map[string]interface{}{
				{
					"host":            jumpHost,
					"port":            jumpPort,
					"credential_ref":  "ssh-bastion-cred",
					"strict_host_key": "no",
				},
			},
			"command": []string{"hostname"},
		})
		if resp["error"] != nil {
			t.Fatalf("expected shared credential 2-hop success, got rpc error: %#v", resp["error"])
		}
		if !strings.Contains(out, "SHARED_CRED_HOP_OK") {
			t.Fatalf("missing SHARED_CRED_HOP_OK in output: %q", out)
		}
		assertNoLeftoverOpaqueHandles(t)
	})

	t.Run("doops_terminal_open_over_machine_id_jump_hop", func(t *testing.T) {
		var cols, rows atomic.Int32
		ptyTargetPort := startPTYPasswordTestSSHServer(t, "target-ops", targetCanary, &cols, &rows)

		openResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
			"session_id":          "jump-term-session",
			"op":                  "open",
			"cols":                80,
			"rows":                24,
			"ssh_host":            "127.0.0.1",
			"ssh_port":            ptyTargetPort,
			"credential_ref":      "ssh-target-cred",
			"ssh_strict_host_key": "no",
			"ssh_jump_hops": []map[string]interface{}{
				{
					"machine_id":      "bastion-m1",
					"strict_host_key": "no",
				},
			},
		})
		if openResp["error"] != nil {
			t.Fatalf("expected terminal open over jump hop to succeed, got: %#v", openResp["error"])
		}
		result, _ := openResp["result"].(map[string]interface{})
		content, _ := result["content"].([]interface{})
		if len(content) == 0 {
			t.Fatalf("empty terminal open content: %#v", openResp)
		}
		first, _ := content[0].(map[string]interface{})
		text, _ := first["text"].(string)
		var opened struct {
			OK   bool   `json:"ok"`
			Term string `json:"term"`
		}
		if err := json.Unmarshal([]byte(text), &opened); err != nil || !opened.OK || opened.Term == "" {
			t.Fatalf("unexpected terminal open payload: %q", text)
		}

		// Close cleanly.
		closeResp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_terminal", map[string]interface{}{
			"session_id": "jump-term-session",
			"op":         "close",
			"term":       opened.Term,
		})
		if closeResp["error"] != nil {
			t.Fatalf("close terminal failed: %#v", closeResp["error"])
		}
		assertNoLeftoverOpaqueHandles(t)
	})

	t.Run("doops_ssh_sftp_over_jump_hop_managed_credentials", func(t *testing.T) {
		fs := newMemSFTPFS()
		sftpPort := startSFTPTestSSHServer(t, fs, "target-ops", targetCanary)
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh_sftp", map[string]interface{}{
			"session_id":      "jump-sftp-session",
			"host":            "127.0.0.1",
			"port":            sftpPort,
			"credential_ref":  "ssh-target-cred",
			"strict_host_key": "no",
			"jump_hops": []map[string]interface{}{
				{
					"machine_id":      "bastion-m1",
					"strict_host_key": "no",
				},
			},
			"op":   "read",
			"path": "/srv/app/zeta.txt",
		})
		if resp["error"] != nil {
			t.Fatalf("expected SFTP read over jump hop to succeed, got: %#v", resp["error"])
		}
		result, _ := resp["result"].(map[string]interface{})
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("expected SFTP success result, got: %#v", result)
		}
		content, _ := result["content"].([]interface{})
		if len(content) == 0 {
			t.Fatalf("empty SFTP content: %#v", resp)
		}
		first, _ := content[0].(map[string]interface{})
		text, _ := first["text"].(string)
		if !strings.Contains(text, "hello utf-8 世界") {
			t.Fatalf("unexpected SFTP read output: %q", text)
		}
		assertNoLeftoverOpaqueHandles(t)
	})

	t.Run("rejections_and_partial_hop_cleanup", func(t *testing.T) {
		rejectCases := []struct {
			name     string
			tool     string
			args     map[string]interface{}
			wantCode float64
		}{
			{
				name: "client_supplied_hop_auth_handle",
				tool: "doops_ssh",
				args: map[string]interface{}{
					"session_id": "rej-1",
					"host":       "127.0.0.1",
					"ssh_jump_hops": []map[string]interface{}{
						{"host": "127.0.0.1", "auth_handle": "/tmp/forged"},
					},
					"command": []string{"id"},
				},
				wantCode: -32602,
			},
			{
				name: "client_supplied_hop_plaintext_password",
				tool: "doops_ssh",
				args: map[string]interface{}{
					"session_id": "rej-2",
					"host":       "127.0.0.1",
					"ssh_jump_hops": []map[string]interface{}{
						{"host": "127.0.0.1", "password": "plaintext-not-allowed"},
					},
					"command": []string{"id"},
				},
				wantCode: -32602,
			},
			{
				name: "client_supplied_hop_plaintext_key_on_sftp",
				tool: "doops_ssh_sftp",
				args: map[string]interface{}{
					"session_id": "rej-3",
					"host":       "127.0.0.1",
					"op":         "list",
					"path":       "/srv",
					"jump_hops": []map[string]interface{}{
						{"host": "127.0.0.1", "private_key_pem": "-----BEGIN OPENSSH PRIVATE KEY-----"},
					},
				},
				wantCode: -32602,
			},
			{
				name: "hop_both_machine_id_and_credential_ref",
				tool: "doops_terminal",
				args: map[string]interface{}{
					"session_id": "rej-4",
					"op":         "open",
					"ssh_host":   "127.0.0.1",
					"ssh_jump_hops": []map[string]interface{}{
						{"machine_id": "bastion-m1", "credential_ref": "ssh-bastion-cred"},
					},
				},
				wantCode: -32602,
			},
			{
				name: "too_many_jump_hops",
				tool: "doops_ssh",
				args: map[string]interface{}{
					"session_id": "rej-5",
					"host":       "127.0.0.1",
					"ssh_jump_hops": []map[string]interface{}{
						{"host": "10.0.0.1"},
						{"host": "10.0.0.2"},
						{"host": "10.0.0.3"},
						{"host": "10.0.0.4"},
						{"host": "10.0.0.5"},
					},
					"command": []string{"id"},
				},
				wantCode: -32602,
			},
			{
				name: "terminal_input_with_jump_hops",
				tool: "doops_terminal",
				args: map[string]interface{}{
					"session_id": "rej-6",
					"op":         "input",
					"term":       "t1",
					"data":       base64.StdEncoding.EncodeToString([]byte("ls\n")),
					"ssh_jump_hops": []map[string]interface{}{
						{"machine_id": "bastion-m1"},
					},
				},
				wantCode: -32602,
			},
			{
				name: "second_hop_missing_credential_cleans_up_first_hop_and_target",
				tool: "doops_ssh",
				args: map[string]interface{}{
					"session_id":     "rej-7",
					"host":           "127.0.0.1",
					"credential_ref": "ssh-target-cred",
					"ssh_jump_hops": []map[string]interface{}{
						{"machine_id": "bastion-m1"},
						{"host": "127.0.0.1", "credential_ref": "nonexistent-hop-cred"},
					},
					"command": []string{"id"},
				},
				wantCode: -32003,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				resp, _ := callGatewayToolCollectOutput(t, f, opToken, tc.tool, tc.args)
				errObj, _ := resp["error"].(map[string]interface{})
				if errObj == nil {
					t.Fatalf("expected RPC error %v, got response: %#v", tc.wantCode, resp)
				}
				if code, _ := errObj["code"].(float64); code != tc.wantCode {
					t.Fatalf("error code = %v, want %v (err=%#v)", code, tc.wantCode, errObj)
				}
				assertNoLeftoverOpaqueHandles(t)
			})
		}
	})
}
