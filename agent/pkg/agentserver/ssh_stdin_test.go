package agentserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func startStdinTestSSHServer(t *testing.T, wantUser, wantPass string, handler func(ch ssh.Channel, command string)) int {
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
								handler(channel, payload.Command)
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

// TestSSHStdinEarlyExitPreservesExitStatus verifies that piping a large stdin
// payload to a remote command that exits immediately without draining stdin
// (e.g. missing python3 returning exit 127 or a command that ignores stdin)
// preserves the true remote exit status instead of surfacing io.EOF as
// ErrExecutionOutcomeUnknown.
func TestSSHStdinEarlyExitPreservesExitStatus(t *testing.T) {
	const (
		user = "root"
		pass = "synth-stdin-test-pass"
	)
	largeStdin := strings.Repeat("# payload line for stdin streaming test\n", 4096) // ~160 KiB

	port := startStdinTestSSHServer(t, user, pass, func(ch ssh.Channel, command string) {
		switch command {
		case "early-zero":
			_, _ = io.WriteString(ch, "done-without-reading-stdin\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		case "missing-python":
			_, _ = io.WriteString(ch.Stderr(), "sh: python3: not found\n")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{127}))
		case "consume-all":
			n, _ := io.Copy(io.Discard, ch)
			_, _ = fmt.Fprintf(ch, "read=%d\n", n)
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
		}
	})

	baseSpec := SshDialSpec{
		Host:            "127.0.0.1",
		Port:            port,
		Username:        user,
		Password:        pass,
		StrictHostKey:   "no",
		ConnectTimeout:  5 * time.Second,
		Stdin:           largeStdin,
		RedactionValues: []string{pass},
	}

	t.Run("early_exit_zero_not_masked_by_eof", func(t *testing.T) {
		for i := 0; i < 10; i++ {
			var out strings.Builder
			code, _, err := RunNativeSSHExec(context.Background(), baseSpec, "early-zero", func(ev NotificationEvent) {
				out.WriteString(ev.Data)
			}, nil)
			if err != nil || code != 0 {
				t.Fatalf("iter %d: expected exit 0 / nil err, got code=%d err=%v", i, code, err)
			}
			if !strings.Contains(out.String(), "done-without-reading-stdin") {
				t.Fatalf("iter %d: missing stdout: %q", i, out.String())
			}
		}
	})

	t.Run("early_exit_127_preserves_exit_code", func(t *testing.T) {
		for i := 0; i < 5; i++ {
			code, _, err := RunNativeSSHExec(context.Background(), baseSpec, "missing-python", nil, nil)
			if errors.Is(err, ErrExecutionOutcomeUnknown) {
				t.Fatalf("iter %d: exit 127 masked as outcome_unknown: %v", i, err)
			}
			if code != 127 {
				t.Fatalf("iter %d: expected exit 127, got %d (err=%v)", i, code, err)
			}
		}
	})

	t.Run("full_stdin_delivered_with_eof", func(t *testing.T) {
		var out strings.Builder
		code, _, err := RunNativeSSHExec(context.Background(), baseSpec, "consume-all", func(ev NotificationEvent) {
			out.WriteString(ev.Data)
		}, nil)
		if err != nil || code != 0 {
			t.Fatalf("expected exit 0 / nil err, got code=%d err=%v", code, err)
		}
		want := fmt.Sprintf("read=%d", len(largeStdin))
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in stdout, got %q", want, out.String())
		}
	})
}
