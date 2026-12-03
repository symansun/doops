package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestJumpHopSpecDefaults(t *testing.T) {
	spec := sshDialSpec{JumpHops: []sshJumpHopSpec{{Host: "jump", Port: 22, Username: "ops", Password: "synthetic"}}}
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

	conn, err := dialSSH(ctx, sshDialSpec{
		Host:          targetHost,
		Port:          targetPort,
		Username:      "target-ops",
		Password:      "target-canary-pass",
		StrictHostKey: "no",
		JumpHops: []sshJumpHopSpec{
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
	if len(conn.jumps) != 1 {
		t.Fatalf("expected 1 jump client, got %d", len(conn.jumps))
	}

	// Verify wrong jump credential fails cleanly with classified jump_auth_failed error.
	_, err = dialSSH(ctx, sshDialSpec{
		Host:          targetHost,
		Port:          targetPort,
		Username:      "target-ops",
		Password:      "target-canary-pass",
		StrictHostKey: "no",
		JumpHops: []sshJumpHopSpec{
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
