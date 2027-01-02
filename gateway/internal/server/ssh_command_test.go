package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"golang.org/x/crypto/ssh"
)

func TestBuildSSHDialSpecPreservesNestedShellArguments(t *testing.T) {
	params := api.SSHParams{
		Options: []string{"-o", "ConnectTimeout=5", "-p", "2222"},
		Host:    "ops@example.com",
		Command: []string{
			"bash",
			"-lc",
			`printf '%s|%s|%s' "a b" "c'd" '$HOME'`,
		},
	}
	spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
	if err != nil {
		t.Fatalf("build SSH dial spec: %v", err)
	}
	if spec.Host != "example.com" || spec.Username != "ops" || spec.Port != 2222 || spec.ConnectTimeout != 5*time.Second {
		t.Fatalf("unexpected SSH spec: %+v", spec)
	}

	output, err := exec.Command("bash", "-c", remoteCmd).CombinedOutput()
	if err != nil {
		t.Fatalf("simulate remote shell: %v\n%s", err, output)
	}
	if got, want := string(output), "a b|c'd|$HOME"; got != want {
		t.Fatalf("nested shell argv was changed: got %q want %q", got, want)
	}
}

func TestBuildSSHDialSpecRejectsInvalidBoundaryValues(t *testing.T) {
	tests := []api.SSHParams{
		{Host: ""},
		{Host: "-oProxyCommand=bad"},
		{Host: "good host"},
		{Host: "host", Port: 70000},
		{Host: "host", Options: []string{""}},
		{Host: "host", Options: []string{"ops@evil"}},
		{Host: "host", Options: []string{"--"}},
		{Host: "host", Options: []string{"-"}},
		{Host: "host", Options: []string{"-p"}},
		{Host: "host", Options: []string{"-p", "70000"}},
		{Host: "host", Options: []string{"-o"}},
		{Host: "host", Options: []string{"-o", "NoEquals"}},
		{Host: "host", Options: []string{"-o", "ConnectTimeout=notanumber"}},
		{Host: "host", Options: []string{"-o", "Bad\nLine=yes"}},
		{Host: "host", Options: []string{"-z"}},
		{Host: "host", Command: []string{"bad\x00arg"}},
	}
	for _, params := range tests {
		if _, _, err := agentserver.BuildSSHDialSpec(params); err == nil {
			t.Fatalf("expected invalid SSH params to fail: %#v", params)
		}
	}
}

func TestBuildSSHDialSpecAcceptsStandardOpenSSHFlags(t *testing.T) {
	spec, remoteCmd, err := agentserver.BuildSSHDialSpec(api.SSHParams{
		Host: "ops@example.com",
		Options: []string{
			"-4",
			"-v",
			"-tt",
			"-p", "2222",
			"-J", "jump.example",
			"-F", "/tmp/ssh_config",
			"-oBatchMode=yes",
			"-o", "StrictHostKeyChecking=accept-new",
			"-o", "ConnectTimeout=5",
			"-o", "IdentitiesOnly=yes",
			"-o", "PreferredAuthentications=publickey,password",
			"-o", "UserKnownHostsFile=/dev/null",
			"-i", "/keys/id_ed25519",
		},
		Command: []string{"true"},
	})
	if err != nil {
		t.Fatalf("build SSH dial spec: %v", err)
	}
	if spec.Network != "tcp4" || spec.Port != 2222 || spec.ProxyJump != "jump.example" ||
		!spec.BatchMode || spec.StrictHostKey != "accept-new" || spec.ConnectTimeout != 5*time.Second ||
		spec.KnownHostsFile != "/dev/null" || len(spec.IdentityFiles) != 1 || spec.IdentityFiles[0] != "/keys/id_ed25519" {
		t.Fatalf("unexpected parsed spec: %+v", spec)
	}
	if remoteCmd != "'true'" {
		t.Fatalf("remoteCmd = %q want %q", remoteCmd, "'true'")
	}
}

func TestShellQuotePreservesSingleQuotes(t *testing.T) {
	value := `printf '%s' "a b"`
	got := agentserver.ShellQuote(value)
	want := `'printf '"'"'%s'"'"' "a b"'`
	if got != want {
		t.Fatalf("shell quote = %q want %q", got, want)
	}
}

func TestAgentWebSocketStructuredSSHPreservesRemoteCommandBoundary(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	received := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		sConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		defer sConn.Close()
		go ssh.DiscardRequests(reqs)
		for ch := range chans {
			channel, requests, err := ch.Accept()
			if err != nil {
				return
			}
			for req := range requests {
				if req.Type == "exec" {
					var p struct{ Command string }
					_ = ssh.Unmarshal(req.Payload, &p)
					received <- p.Command
					_ = req.Reply(true, nil)
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					_ = channel.Close()
					return
				}
				_ = req.Reply(false, nil)
			}
		}
	}()

	gw := agentserver.NewGateway()
	ts := newGatewayAuthorizedAgentServer(t, gw)
	defer ts.Close()
	conn := dialAgentTestWS(t, ts.URL)
	defer conn.Close()
	initializeAgentTestWS(t, conn)

	port := ln.Addr().(*net.TCPAddr).Port
	result := callToolResult(t, conn, "doops_ssh", map[string]interface{}{
		"session_id": "ssh-boundary",
		"host":       "ops@127.0.0.1",
		"port":       port,
		"command": []string{
			"bash",
			"-lc",
			`printf '%s|%s' "a b" "c'd"`,
		},
	})
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("expected SSH call to succeed: %#v", result)
	}
	gotCmd := <-received
	if !strings.Contains(gotCmd, `'bash' '-lc'`) {
		t.Fatalf("unexpected remote command boundary: %q", gotCmd)
	}
}
