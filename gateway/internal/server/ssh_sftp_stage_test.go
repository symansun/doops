package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	posixpath "path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"golang.org/x/crypto/ssh"
)

// startTestSSHSFTPExecServer launches an in-process SSH server supporting both
// RFC SFTP v3 write/mkdir/setstat/remove/rmdir backed by a local root dir AND
// exec channel capture (optionally disabling the SFTP subsystem to test fallback).
func startTestSSHSFTPExecServer(
	t *testing.T,
	rootDir string,
	homeRel string,
	allowSFTP bool,
	execHandler func(cmd string, stdin []byte) (stdout string, exitCode uint32),
) (string, int, func() []string) {
	t.Helper()
	homeFS := filepath.Join(rootDir, filepath.FromSlash(strings.TrimPrefix(homeRel, "/")))
	if err := os.MkdirAll(homeFS, 0o755); err != nil {
		t.Fatal(err)
	}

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
			if c.User() == "ops" && string(pass) == "synthetic-sftp-pass" {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu       sync.Mutex
		execCmds []string
	)
	toHostPath := func(remote string) string {
		clean := posixpath.Clean(remote)
		if !strings.HasPrefix(clean, "/") {
			clean = posixpath.Join(homeRel, clean)
		}
		return filepath.Join(rootDir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	}

	writeSFTPPkt := func(w io.Writer, pktType byte, body []byte) error {
		hdr := make([]byte, 5)
		binary.BigEndian.PutUint32(hdr[:4], uint32(1+len(body)))
		hdr[4] = pktType
		if _, err := w.Write(hdr); err != nil {
			return err
		}
		_, err := w.Write(body)
		return err
	}
	writeStatus := func(w io.Writer, id, code uint32, msg string) {
		var b agentserver.SftpBuf
		b.Uint32(id)
		b.Uint32(code)
		b.String(msg)
		b.String("en")
		_ = writeSFTPPkt(w, agentserver.SshFXPStatus, b.Bytes())
	}

	serveSFTP := func(ch ssh.Channel) {
		defer ch.Close()
		handles := map[string]*os.File{}
		defer func() {
			for _, f := range handles {
				_ = f.Close()
			}
		}()
		nextH := 1
		for {
			var lenBuf [4]byte
			if _, err := io.ReadFull(ch, lenBuf[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(lenBuf[:])
			if n < 1 || n > 4<<20 {
				return
			}
			pkt := make([]byte, n)
			if _, err := io.ReadFull(ch, pkt); err != nil {
				return
			}
			pktType := pkt[0]
			rd := &agentserver.SftpReader{Buf: pkt[1:]}
			switch pktType {
			case agentserver.SshFXPInit:
				var b agentserver.SftpBuf
				b.Uint32(agentserver.SftpProtocolVersion)
				_ = writeSFTPPkt(ch, agentserver.SshFXPVersion, b.Bytes())
			case agentserver.SshFXPRealpath:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				resolved := homeRel
				if p != "." && p != "" {
					resolved = posixpath.Clean(p)
					if !strings.HasPrefix(resolved, "/") {
						resolved = posixpath.Join(homeRel, resolved)
					}
				}
				var b agentserver.SftpBuf
				b.Uint32(id)
				b.Uint32(1)
				b.String(resolved)
				b.String(resolved)
				b.Uint32(0)
				_ = writeSFTPPkt(ch, agentserver.SshFXPName, b.Bytes())
			case agentserver.SshFXPLstat, sshFXPStat:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				info, err := os.Lstat(toHostPath(p))
				if err != nil {
					writeStatus(ch, id, agentserver.SshFXNoSuchFile, err.Error())
					continue
				}
				mode := uint32(info.Mode().Perm())
				if info.IsDir() {
					mode |= agentserver.SftpModeDir
				} else {
					mode |= agentserver.SftpModeRegular
				}
				var b agentserver.SftpBuf
				b.Uint32(id)
				b.Uint32(agentserver.SshFileXferAttrSize | agentserver.SshFileXferAttrPermissions)
				b.Uint64(uint64(info.Size()))
				b.Uint32(mode)
				_ = writeSFTPPkt(ch, agentserver.SshFXPAttrs, b.Bytes())
			case agentserver.SshFXPMkdir:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				if err := os.Mkdir(toHostPath(p), 0o755); err != nil {
					writeStatus(ch, id, sshFXFailure, err.Error())
					continue
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			case agentserver.SshFXPOpen:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				pflags, _ := rd.Uint32()
				flags := os.O_RDONLY
				if pflags&agentserver.SshFXFWrite != 0 {
					flags = os.O_WRONLY
					if pflags&agentserver.SshFXFCreat != 0 {
						flags |= os.O_CREATE
					}
					if pflags&agentserver.SshFXFTrunc != 0 {
						flags |= os.O_TRUNC
					}
				}
				f, err := os.OpenFile(toHostPath(p), flags, 0o600)
				if err != nil {
					writeStatus(ch, id, agentserver.SshFXPermissionDenied, err.Error())
					continue
				}
				hKey := "h" + string(rune('0'+nextH))
				nextH++
				handles[hKey] = f
				var b agentserver.SftpBuf
				b.Uint32(id)
				b.String(hKey)
				_ = writeSFTPPkt(ch, agentserver.SshFXPHandle, b.Bytes())
			case agentserver.SshFXPWrite:
				id, _ := rd.Uint32()
				hBytes, _ := rd.Bytes()
				off, _ := rd.Uint64()
				data, _ := rd.Bytes()
				f := handles[string(hBytes)]
				if f == nil {
					writeStatus(ch, id, sshFXFailure, "bad handle")
					continue
				}
				if _, err := f.WriteAt(data, int64(off)); err != nil {
					writeStatus(ch, id, sshFXFailure, err.Error())
					continue
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			case agentserver.SshFXPClose:
				id, _ := rd.Uint32()
				hBytes, _ := rd.Bytes()
				if f := handles[string(hBytes)]; f != nil {
					_ = f.Close()
					delete(handles, string(hBytes))
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			case agentserver.SshFXPSetstat:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				attrs, _ := rd.Attrs()
				if attrs.Flags&agentserver.SshFileXferAttrPermissions != 0 {
					_ = os.Chmod(toHostPath(p), os.FileMode(attrs.Permissions&0o777))
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			case agentserver.SshFXPRemove:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				if err := os.Remove(toHostPath(p)); err != nil && !os.IsNotExist(err) {
					writeStatus(ch, id, sshFXFailure, err.Error())
					continue
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			case agentserver.SshFXPRmdir:
				id, _ := rd.Uint32()
				p, _ := rd.String()
				if err := os.Remove(toHostPath(p)); err != nil && !os.IsNotExist(err) {
					writeStatus(ch, id, sshFXFailure, err.Error())
					continue
				}
				writeStatus(ch, id, agentserver.SshFXOk, "ok")
			default:
				id, _ := rd.Uint32()
				writeStatus(ch, id, agentserver.SshFXOpUnsupported, "unsupported")
			}
		}
	}

	go func() {
		for {
			raw, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sconn, chans, reqs, hsErr := ssh.NewServerConn(c, cfg)
				if hsErr != nil {
					return
				}
				defer sconn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, creqs, chErr := newCh.Accept()
					if chErr != nil {
						continue
					}
					go func(channel ssh.Channel, in <-chan *ssh.Request) {
						for req := range in {
							switch req.Type {
							case "subsystem":
								var sub struct{ Name string }
								_ = ssh.Unmarshal(req.Payload, &sub)
								if sub.Name == "sftp" && allowSFTP {
									_ = req.Reply(true, nil)
									serveSFTP(channel)
									return
								}
								_ = req.Reply(false, nil)
							case "exec":
								var payload struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								_ = req.Reply(true, nil)
								stdinBytes, _ := io.ReadAll(channel)
								mu.Lock()
								execCmds = append(execCmds, payload.Command)
								mu.Unlock()
								stdout, code := execHandler(payload.Command, stdinBytes)
								_, _ = io.WriteString(channel, stdout)
								_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
								_ = channel.Close()
								return
							default:
								_ = req.Reply(false, nil)
							}
						}
					}(ch, creqs)
				}
			}(raw)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := agentserver.ParseSSHPort(portStr)
	getCmds := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), execCmds...)
	}
	return host, port, getCmds
}

func TestSSHSFTPStageValidationAndAudit(t *testing.T) {
	cases := []struct {
		name    string
		params  api.SSHParams
		wantErr string
	}{
		{
			name: "rejects traversal in rel_path",
			params: api.SSHParams{
				Host:            "10.0.0.1",
				Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
				StageFiles:      []api.SSHStagedFile{{RelPath: "../evil.sh", Content: "echo hi"}},
				StageEntrypoint: "../evil.sh",
			},
			wantErr: "invalid",
		},
		{
			name: "rejects absolute rel_path",
			params: api.SSHParams{
				Host:            "10.0.0.1",
				Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
				StageFiles:      []api.SSHStagedFile{{RelPath: "/etc/evil.sh", Content: "echo hi"}},
				StageEntrypoint: "/etc/evil.sh",
			},
			wantErr: "invalid",
		},
		{
			name: "rejects stage + stdin",
			params: api.SSHParams{
				Host:            "10.0.0.1",
				Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
				Stdin:           "echo conflict",
				StageFiles:      []api.SSHStagedFile{{RelPath: "inspect.sh", Content: "echo hi"}},
				StageEntrypoint: "inspect.sh",
			},
			wantErr: "ssh_stage_incompatible_with_stdin",
		},
		{
			name: "rejects missing entrypoint in files",
			params: api.SSHParams{
				Host:            "10.0.0.1",
				Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
				StageFiles:      []api.SSHStagedFile{{RelPath: "collect.py", Content: "print(1)"}},
				StageEntrypoint: "inspect.sh",
			},
			wantErr: "not present in stage_files",
		},
		{
			name: "rejects root stage_dir",
			params: api.SSHParams{
				Host:            "10.0.0.1",
				Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
				StageDir:        "/",
				StageFiles:      []api.SSHStagedFile{{RelPath: "inspect.sh", Content: "echo hi"}},
				StageEntrypoint: "inspect.sh",
			},
			wantErr: "must not be root",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := agentserver.BuildSSHDialSpec(tc.params); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err=%v want substring %q", err, tc.wantErr)
			}
		})
	}

	// Audit summary must never leak script content.
	summary := agentserver.SshAuditSummary(api.SSHParams{
		Host:            "10.0.0.5",
		Port:            22,
		Command:         []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
		StageFiles:      []api.SSHStagedFile{{RelPath: "scripts/inspect.sh", Content: "TOP_SECRET_STAGED_BODY=999"}},
		StageEntrypoint: "scripts/inspect.sh",
	})
	if strings.Contains(summary, "TOP_SECRET_STAGED_BODY") {
		t.Fatalf("sshAuditSummary leaked staged file body: %q", summary)
	}
	if !strings.Contains(summary, "stage_files=1") || !strings.Contains(summary, "stage_sha256=") {
		t.Fatalf("sshAuditSummary missing stage metadata: %q", summary)
	}
}

func TestSSHSFTPStagedExecutionCleanupAndFallback(t *testing.T) {
	t.Run("stages multi-file bundle over SFTP, executes named path, and cleans up", func(t *testing.T) {
		rootDir := t.TempDir()
		var verifiedDuringExec bool
		host, port, getCmds := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", true, func(cmd string, _ []byte) (string, uint32) {
			// Verify all staged files actually exist on disk with expected contents & modes while exec runs.
			stagedRoot := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "host-security", "run_sftp1")
			entryFile := filepath.Join(stagedRoot, "scripts", "inspect.sh")
			rulesFile := filepath.Join(stagedRoot, "scripts", "rules", "miner_patterns.txt")
			b1, err1 := os.ReadFile(entryFile)
			b2, err2 := os.ReadFile(rulesFile)
			info1, stErr := os.Stat(entryFile)
			if err1 == nil && err2 == nil && stErr == nil &&
				strings.Contains(string(b1), "collect.py") &&
				strings.Contains(string(b2), "xmrig") &&
				info1.Mode().Perm()&0o100 != 0 {
				verifiedDuringExec = true
			}
			return "SFTP_STAGE_EXEC_OK\n", 0
		})

		cleanupTrue := true
		params := api.SSHParams{
			SessionID: "sess-sftp-stage",
			Host:      host,
			Port:      port,
			Username:  "ops",
			Command:   []string{"sh", "-c", `export DOOPS_RUN_ID='run_sftp1'; exec sh "$1"`, "--", agentserver.SshStagedEntrypointPlaceholder},
			StageFiles: []api.SSHStagedFile{
				{RelPath: "scripts/inspect.sh", Content: "#!/bin/sh\nexec python3 collect.py\n", Mode: 0o700},
				{RelPath: "scripts/collect.py", Content: "print('ok')\n", Mode: 0o700},
				{RelPath: "scripts/rules/miner_patterns.txt", Content: "xmrig\n", Mode: 0o600},
			},
			StageSubdir:       "host-security/run_sftp1",
			StageEntrypoint:   "scripts/inspect.sh",
			StageCleanup:      &cleanupTrue,
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
		if err != nil {
			t.Fatalf("buildSSHDialSpec: %v", err)
		}
		spec.Password = "synthetic-sftp-pass"
		spec.Pool = agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(spec.Pool.Close)

		var outBuf strings.Builder
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		exitCode, preExec, runErr := agentserver.RunNativeSSHExec(ctx, spec, remoteCmd, func(ev agentserver.NotificationEvent) {
			outBuf.WriteString(ev.Data)
		}, nil)
		if runErr != nil || exitCode != 0 || preExec {
			t.Fatalf("runNativeSSHExec failed: exit=%d preExec=%v err=%v", exitCode, preExec, runErr)
		}
		if !verifiedDuringExec {
			t.Fatal("staged bundle files or executable permission were not present during remote exec")
		}
		if !strings.Contains(outBuf.String(), "SFTP_STAGE_EXEC_OK") {
			t.Fatalf("unexpected stdout: %q", outBuf.String())
		}

		cmds := getCmds()
		if len(cmds) != 1 {
			t.Fatalf("expected 1 remote exec, got %d", len(cmds))
		}
		if strings.Contains(cmds[0], "base64") || strings.Contains(cmds[0], "gzip") || strings.Contains(cmds[0], "sh -s") {
			t.Fatalf("SFTP staged command must not contain base64/gzip/sh -s: %q", cmds[0])
		}
		wantPath := "/home/ops/.doops/skills/host-security/run_sftp1/scripts/inspect.sh"
		if !strings.Contains(cmds[0], wantPath) {
			t.Fatalf("remote exec missing resolved staged entrypoint %q: %q", wantPath, cmds[0])
		}

		// Cleanup must have removed staged files and run dir, while leaving base dir intact.
		runDirFS := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "host-security", "run_sftp1")
		if _, err := os.Stat(runDirFS); !os.IsNotExist(err) {
			t.Fatalf("expected staged run dir %s to be cleaned up, stat err=%v", runDirFS, err)
		}
	})

	t.Run("StageCleanup=false preserves files in explicit StageDir for EDR path+hash allowlists", func(t *testing.T) {
		rootDir := t.TempDir()
		host, port, _ := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", true, func(cmd string, _ []byte) (string, uint32) {
			return "CACHED_OK\n", 0
		})
		cleanupFalse := false
		params := api.SSHParams{
			SessionID:         "sess-sftp-keep",
			Host:              host,
			Port:              port,
			Username:          "ops",
			Command:           []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
			StageDir:          "/var/lib/doops/skills",
			StageSubdir:       "inspect-host/abc123def456",
			StageFiles:        []api.SSHStagedFile{{RelPath: "scripts/inspect.sh", Content: "#!/bin/sh\necho ok\n"}},
			StageEntrypoint:   "scripts/inspect.sh",
			StageCleanup:      &cleanupFalse,
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
		if err != nil {
			t.Fatalf("buildSSHDialSpec: %v", err)
		}
		spec.Password = "synthetic-sftp-pass"
		spec.Pool = agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(spec.Pool.Close)

		exitCode, preExec, runErr := agentserver.RunNativeSSHExec(context.Background(), spec, remoteCmd, nil, nil)
		if runErr != nil || exitCode != 0 || preExec {
			t.Fatalf("runNativeSSHExec failed: exit=%d preExec=%v err=%v", exitCode, preExec, runErr)
		}
		cachedFile := filepath.Join(rootDir, "var", "lib", "doops", "skills", "inspect-host", "abc123def456", "scripts", "inspect.sh")
		if _, err := os.Stat(cachedFile); err != nil {
			t.Fatalf("expected cached staged file at %s when StageCleanup=false: %v", cachedFile, err)
		}
	})

	t.Run("disabled SFTP subsystem returns sftp_stage_unavailable and keeps pooled SSH usable for stdin fallback", func(t *testing.T) {
		rootDir := t.TempDir()
		host, port, _ := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", false, func(cmd string, stdin []byte) (string, uint32) {
			return "STDIN_FALLBACK_OK:" + strings.TrimSpace(string(stdin)) + "\n", 0
		})
		pool := agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(pool.Close)

		// 1. SFTP attempt fails cleanly with sftp_stage_unavailable (preExec=true).
		sftpParams := api.SSHParams{
			SessionID:         "sess-sftp-disabled",
			Host:              host,
			Port:              port,
			Username:          "ops",
			Command:           []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
			StageFiles:        []api.SSHStagedFile{{RelPath: "scripts/inspect.sh", Content: "echo hi"}},
			StageEntrypoint:   "scripts/inspect.sh",
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec1, cmd1, err := agentserver.BuildSSHDialSpec(sftpParams)
		if err != nil {
			t.Fatal(err)
		}
		spec1.Password = "synthetic-sftp-pass"
		spec1.Pool = pool

		_, preExec, sftpErr := agentserver.RunNativeSSHExec(context.Background(), spec1, cmd1, nil, nil)
		if sftpErr == nil || !preExec || !isSFTPStageUnavailableError("", sftpErr) {
			t.Fatalf("expected preExec sftp_stage_unavailable error, got preExec=%v err=%v", preExec, sftpErr)
		}

		// 2. Immediate ssh_stdin fallback succeeds seamlessly on the same pool.
		stdinParams := api.SSHParams{
			SessionID:         "sess-sftp-disabled",
			Host:              host,
			Port:              port,
			Username:          "ops",
			Command:           []string{"sh", "-c", "exec sh -s"},
			Stdin:             "echo hello-fallback",
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec2, cmd2, err := agentserver.BuildSSHDialSpec(stdinParams)
		if err != nil {
			t.Fatal(err)
		}
		spec2.Password = "synthetic-sftp-pass"
		spec2.Pool = pool

		var outBuf strings.Builder
		exitCode, preExec2, fallbackErr := agentserver.RunNativeSSHExec(context.Background(), spec2, cmd2, func(ev agentserver.NotificationEvent) {
			outBuf.WriteString(ev.Data)
		}, nil)
		if fallbackErr != nil || exitCode != 0 || preExec2 {
			t.Fatalf("stdin fallback failed: exit=%d preExec=%v err=%v", exitCode, preExec2, fallbackErr)
		}
		if !strings.Contains(outBuf.String(), "STDIN_FALLBACK_OK:echo hello-fallback") {
			t.Fatalf("unexpected fallback output: %q", outBuf.String())
		}
	})

	t.Run("multi-chunk (>32KiB) SFTP write preserves exact bytes and cleans up even on non-zero exit", func(t *testing.T) {
		rootDir := t.TempDir()
		largePayload := "#!/usr/bin/env python3\n" + strings.Repeat("data_line_0123456789abcdef\n", 2800) // ~75 KiB (3 SFTP chunks)
		var capturedPayload string
		host, port, _ := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", true, func(cmd string, _ []byte) (string, uint32) {
			p := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "big-skill", "run_big", "scripts", "collect.py")
			b, _ := os.ReadFile(p)
			capturedPayload = string(b)
			return "FAIL_EXIT_1\n", 1
		})
		cleanupTrue := true
		params := api.SSHParams{
			SessionID: "sess-sftp-large",
			Host:      host,
			Port:      port,
			Username:  "ops",
			Command:   []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
			StageFiles: []api.SSHStagedFile{
				{RelPath: "scripts/inspect.sh", Content: "#!/bin/sh\nexec python3 collect.py\n"},
				{RelPath: "scripts/collect.py", Content: largePayload},
			},
			StageSubdir:       "big-skill/run_big",
			StageEntrypoint:   "scripts/inspect.sh",
			StageCleanup:      &cleanupTrue,
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
		if err != nil {
			t.Fatalf("buildSSHDialSpec: %v", err)
		}
		spec.Password = "synthetic-sftp-pass"
		spec.Pool = agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(spec.Pool.Close)

		exitCode, preExec, runErr := agentserver.RunNativeSSHExec(context.Background(), spec, remoteCmd, nil, nil)
		if runErr == nil || exitCode != 1 || preExec {
			t.Fatalf("expected non-zero exec exit=1 preExec=false, got exit=%d preExec=%v err=%v", exitCode, preExec, runErr)
		}
		if capturedPayload != largePayload {
			t.Fatalf("multi-chunk SFTP payload mismatch: got %d bytes want %d bytes", len(capturedPayload), len(largePayload))
		}
		runDirFS := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "big-skill", "run_big")
		if _, err := os.Stat(runDirFS); !os.IsNotExist(err) {
			t.Fatalf("expected staged run dir cleaned up after non-zero exit, stat err=%v", err)
		}
	})

	t.Run("StageFiles works together with Sudo elevation and cleans up once", func(t *testing.T) {
		rootDir := t.TempDir()
		var sawSudoWrappedStagedPath bool
		host, port, _ := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", true, func(cmd string, _ []byte) (string, uint32) {
			if strings.Contains(cmd, "sudo") && strings.Contains(cmd, "/home/ops/.doops/skills/deploy/run_sudo/deploy.sh") {
				staged := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "deploy", "run_sudo", "deploy.sh")
				if _, err := os.Stat(staged); err == nil {
					sawSudoWrappedStagedPath = true
				}
			}
			return "SUDO_STAGED_OK\n", 0
		})
		cleanupTrue := true
		params := api.SSHParams{
			SessionID:         "sess-sftp-sudo",
			Host:              host,
			Port:              port,
			Username:          "ops",
			Sudo:              true,
			Command:           []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
			StageFiles:        []api.SSHStagedFile{{RelPath: "deploy.sh", Content: "#!/bin/sh\necho deploy\n"}},
			StageSubdir:       "deploy/run_sudo",
			StageEntrypoint:   "deploy.sh",
			StageCleanup:      &cleanupTrue,
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
		if err != nil {
			t.Fatalf("buildSSHDialSpec(StageFiles+Sudo): %v", err)
		}
		spec.Password = "synthetic-sftp-pass"
		spec.Pool = agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(spec.Pool.Close)

		var outBuf strings.Builder
		exitCode, preExec, runErr := agentserver.RunNativeSSHExec(context.Background(), spec, remoteCmd, func(ev agentserver.NotificationEvent) {
			outBuf.WriteString(ev.Data)
		}, nil)
		if runErr != nil || exitCode != 0 || preExec {
			t.Fatalf("StageFiles+Sudo failed: exit=%d preExec=%v err=%v", exitCode, preExec, runErr)
		}
		if !sawSudoWrappedStagedPath || !strings.Contains(outBuf.String(), "SUDO_STAGED_OK") {
			t.Fatalf("expected sudo-wrapped staged execution, saw=%v out=%q", sawSudoWrappedStagedPath, outBuf.String())
		}
		if _, err := os.Stat(filepath.Join(rootDir, "home", "ops", ".doops", "skills", "deploy", "run_sudo")); !os.IsNotExist(err) {
			t.Fatalf("expected sudo staged dir cleaned up, stat err=%v", err)
		}
	})

	t.Run("mid-staging write error rolls back already uploaded files", func(t *testing.T) {
		rootDir := t.TempDir()
		// Pre-create a read-only directory at target subdir/blocked so writing file #2 fails while file #1 succeeds.
		blockedDir := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "rollback", "run_rb", "blocked")
		if err := os.MkdirAll(blockedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(blockedDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(blockedDir, 0o700) })

		host, port, _ := startTestSSHSFTPExecServer(t, rootDir, "/home/ops", true, func(cmd string, _ []byte) (string, uint32) {
			t.Errorf("remote exec must not run when staging fails")
			return "", 1
		})
		params := api.SSHParams{
			SessionID: "sess-sftp-rb",
			Host:      host,
			Port:      port,
			Username:  "ops",
			Command:   []string{"sh", agentserver.SshStagedEntrypointPlaceholder},
			StageFiles: []api.SSHStagedFile{
				{RelPath: "a_first.sh", Content: "#!/bin/sh\necho first\n"},
				{RelPath: "blocked/b_second.sh", Content: "#!/bin/sh\necho second\n"},
			},
			StageSubdir:       "rollback/run_rb",
			StageEntrypoint:   "a_first.sh",
			ConnectTimeoutSec: 5,
			SSHStrictHostKey:  "no",
		}
		spec, remoteCmd, err := agentserver.BuildSSHDialSpec(params)
		if err != nil {
			t.Fatal(err)
		}
		spec.Password = "synthetic-sftp-pass"
		spec.Pool = agentserver.NewSSHConnPool(agentserver.SshPoolConfig{})
		t.Cleanup(spec.Pool.Close)

		_, preExec, runErr := agentserver.RunNativeSSHExec(context.Background(), spec, remoteCmd, nil, nil)
		if runErr == nil || !preExec || !isSFTPStageUnavailableError("", runErr) {
			t.Fatalf("expected preExec sftp_stage_unavailable on mid-stage write failure, got preExec=%v err=%v", preExec, runErr)
		}
		firstFile := filepath.Join(rootDir, "home", "ops", ".doops", "skills", "rollback", "run_rb", "a_first.sh")
		if _, err := os.Stat(firstFile); !os.IsNotExist(err) {
			t.Fatalf("expected first uploaded file %s rolled back on mid-stage failure, stat err=%v", firstFile, err)
		}
	})
}
