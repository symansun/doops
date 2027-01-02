package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	posixpath "path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"golang.org/x/crypto/ssh"
)

type memSFTPNode struct {
	mode      uint32
	size      uint64
	uid       uint32
	gid       uint32
	mtime     uint32
	data      []byte
	symlinkTo string
}

func (n *memSFTPNode) isDir() bool {
	return n.mode&agentserver.SftpModeTypeMask == agentserver.SftpModeDir
}
func (n *memSFTPNode) isSymlink() bool {
	return n.mode&agentserver.SftpModeTypeMask == agentserver.SftpModeSymlink
}

func (n *memSFTPNode) encodeAttrs(b *agentserver.SftpBuf) {
	b.Uint32(agentserver.SshFileXferAttrSize | agentserver.SshFileXferAttrUIDGID | agentserver.SshFileXferAttrPermissions | agentserver.SshFileXferAttrACModTime)
	sz := n.size
	if sz == 0 && len(n.data) > 0 {
		sz = uint64(len(n.data))
	}
	b.Uint64(sz)
	b.Uint32(n.uid)
	b.Uint32(n.gid)
	b.Uint32(n.mode)
	b.Uint32(n.mtime)
	b.Uint32(n.mtime)
}

type memSFTPFS struct {
	cwd   string
	nodes map[string]*memSFTPNode
}

func newMemSFTPFS() *memSFTPFS {
	now := uint32(1764892800)
	return &memSFTPFS{
		cwd: "/srv/app",
		nodes: map[string]*memSFTPNode{
			"/":                    {mode: agentserver.SftpModeDir | 0o755, mtime: now},
			"/etc":                 {mode: agentserver.SftpModeDir | 0o755, mtime: now},
			"/etc/secret.txt":      {mode: agentserver.SftpModeRegular | 0o600, data: []byte("outside-root-secret"), mtime: now},
			"/srv":                 {mode: agentserver.SftpModeDir | 0o755, mtime: now},
			"/srv/app":             {mode: agentserver.SftpModeDir | 0o755, uid: 1000, gid: 1000, mtime: now},
			"/srv/app/zeta.txt":    {mode: agentserver.SftpModeRegular | 0o644, uid: 1000, gid: 1000, data: []byte("hello utf-8 世界\n"), mtime: now},
			"/srv/app/bin.dat":     {mode: agentserver.SftpModeRegular | 0o644, data: []byte{0xff, 0xfe, 0x00, 0x01, 0x80, 0x99}, mtime: now},
			"/srv/app/alpha":       {mode: agentserver.SftpModeDir | 0o755, mtime: now},
			"/srv/app/alpha/a.txt": {mode: agentserver.SftpModeRegular | 0o644, data: []byte("nested-ok"), mtime: now},
			"/srv/app/link-secret": {mode: agentserver.SftpModeSymlink | 0o777, symlinkTo: "/etc/secret.txt", mtime: now},
			"/srv/app/link-dir":    {mode: agentserver.SftpModeSymlink | 0o777, symlinkTo: "/etc", mtime: now},
			"/srv/app/big.txt":     {mode: agentserver.SftpModeRegular | 0o644, data: []byte(strings.Repeat("A", 1024)), mtime: now},
		},
	}
}

func (fs *memSFTPFS) resolvePath(raw string) string {
	if raw == "" || raw == "." {
		return fs.cwd
	}
	if !strings.HasPrefix(raw, "/") {
		return posixpath.Clean(posixpath.Join(fs.cwd, raw))
	}
	return posixpath.Clean(raw)
}

func (fs *memSFTPFS) realpath(raw string) (string, bool) {
	p := fs.resolvePath(raw)
	// Walk path components expanding symlinks (up to 8 hops).
	for hops := 0; hops < 8; hops++ {
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		cur := "/"
		expanded := false
		for i, seg := range parts {
			if seg == "" {
				continue
			}
			next := posixpath.Join(cur, seg)
			node, ok := fs.nodes[next]
			if !ok {
				return "", false
			}
			if node.isSymlink() {
				rest := strings.Join(parts[i+1:], "/")
				target := node.symlinkTo
				if !strings.HasPrefix(target, "/") {
					target = posixpath.Join(cur, target)
				}
				p = posixpath.Clean(posixpath.Join(target, rest))
				expanded = true
				break
			}
			cur = next
		}
		if !expanded {
			if _, ok := fs.nodes[p]; !ok {
				return "", false
			}
			return p, true
		}
	}
	return "", false
}

func (fs *memSFTPFS) lstat(raw string) (*memSFTPNode, bool) {
	p := fs.resolvePath(raw)
	node, ok := fs.nodes[p]
	return node, ok
}

func (fs *memSFTPFS) children(dir string) []string {
	dir = posixpath.Clean(dir)
	var names []string
	for p := range fs.nodes {
		if p == dir || p == "/" {
			continue
		}
		if posixpath.Dir(p) == dir {
			names = append(names, posixpath.Base(p))
		}
	}
	sort.Strings(names)
	return names
}

func serveMemSFTPChannel(ch ssh.Channel, fs *memSFTPFS, sawNonReadOpen func(uint32)) {
	defer ch.Close()

	writePkt := func(pktType byte, payload []byte) error {
		frame := make([]byte, 5+len(payload))
		binary.BigEndian.PutUint32(frame[0:4], uint32(1+len(payload)))
		frame[4] = pktType
		copy(frame[5:], payload)
		_, err := ch.Write(frame)
		return err
	}
	writeStatus := func(id, code uint32, msg string) error {
		var b agentserver.SftpBuf
		b.Uint32(id)
		b.Uint32(code)
		b.String(msg)
		b.String("en")
		return writePkt(agentserver.SshFXPStatus, b.Bytes())
	}

	type dirState struct {
		dir  string
		done bool
	}
	type fileState struct {
		data []byte
	}
	dirs := map[string]*dirState{}
	files := map[string]*fileState{}
	nextHandle := 0

	for {
		var hdr [4]byte
		if _, err := io.ReadFull(ch, hdr[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(hdr[:])
		if n < 1 || n > agentserver.SftpMaxPacketSize {
			return
		}
		raw := make([]byte, n)
		if _, err := io.ReadFull(ch, raw); err != nil {
			return
		}
		pktType := raw[0]
		rd := &agentserver.SftpReader{Buf: raw[1:]}

		if pktType == agentserver.SshFXPInit {
			_, _ = rd.Uint32()
			var b agentserver.SftpBuf
			b.Uint32(agentserver.SftpProtocolVersion)
			if writePkt(agentserver.SshFXPVersion, b.Bytes()) != nil {
				return
			}
			continue
		}

		id, err := rd.Uint32()
		if err != nil {
			return
		}

		switch pktType {
		case agentserver.SshFXPRealpath:
			p, err := rd.String()
			if err != nil {
				return
			}
			resolved, ok := fs.realpath(p)
			if !ok {
				_ = writeStatus(id, agentserver.SshFXNoSuchFile, "no such file")
				continue
			}
			node := fs.nodes[resolved]
			var b agentserver.SftpBuf
			b.Uint32(id)
			b.Uint32(1)
			b.String(resolved)
			b.String(resolved)
			node.encodeAttrs(&b)
			_ = writePkt(agentserver.SshFXPName, b.Bytes())

		case agentserver.SshFXPLstat:
			p, err := rd.String()
			if err != nil {
				return
			}
			node, ok := fs.lstat(p)
			if !ok {
				_ = writeStatus(id, agentserver.SshFXNoSuchFile, "no such file")
				continue
			}
			var b agentserver.SftpBuf
			b.Uint32(id)
			node.encodeAttrs(&b)
			_ = writePkt(agentserver.SshFXPAttrs, b.Bytes())

		case sshFXPStat:
			p, err := rd.String()
			if err != nil {
				return
			}
			resolved, ok := fs.realpath(p)
			if !ok {
				_ = writeStatus(id, agentserver.SshFXNoSuchFile, "no such file")
				continue
			}
			node := fs.nodes[resolved]
			var b agentserver.SftpBuf
			b.Uint32(id)
			node.encodeAttrs(&b)
			_ = writePkt(agentserver.SshFXPAttrs, b.Bytes())

		case agentserver.SshFXPOpendir:
			p, err := rd.String()
			if err != nil {
				return
			}
			resolved, ok := fs.realpath(p)
			if !ok {
				_ = writeStatus(id, agentserver.SshFXNoSuchFile, "no such dir")
				continue
			}
			node := fs.nodes[resolved]
			if !node.isDir() {
				_ = writeStatus(id, sshFXFailure, "not a directory")
				continue
			}
			nextHandle++
			h := fmt.Sprintf("d%d", nextHandle)
			dirs[h] = &dirState{dir: resolved}
			var b agentserver.SftpBuf
			b.Uint32(id)
			b.String(h)
			_ = writePkt(agentserver.SshFXPHandle, b.Bytes())

		case agentserver.SshFXPReaddir:
			h, err := rd.String()
			if err != nil {
				return
			}
			ds, ok := dirs[h]
			if !ok {
				_ = writeStatus(id, sshFXFailure, "bad handle")
				continue
			}
			if ds.done {
				_ = writeStatus(id, agentserver.SshFXEOF, "EOF")
				continue
			}
			ds.done = true
			names := fs.children(ds.dir)
			var b agentserver.SftpBuf
			b.Uint32(id)
			b.Uint32(uint32(len(names) + 2))
			// Include "." and ".." to verify client filters them out.
			for _, special := range []string{".", ".."} {
				b.String(special)
				b.String(special)
				fs.nodes[ds.dir].encodeAttrs(&b)
			}
			for _, name := range names {
				child := fs.nodes[posixpath.Join(ds.dir, name)]
				b.String(name)
				b.String(name)
				child.encodeAttrs(&b)
			}
			_ = writePkt(agentserver.SshFXPName, b.Bytes())

		case agentserver.SshFXPOpen:
			p, err := rd.String()
			if err != nil {
				return
			}
			pflags, err := rd.Uint32()
			if err != nil {
				return
			}
			if pflags != agentserver.SshFXFRead && sawNonReadOpen != nil {
				sawNonReadOpen(pflags)
			}
			resolved, ok := fs.realpath(p)
			if !ok {
				_ = writeStatus(id, agentserver.SshFXNoSuchFile, "no such file")
				continue
			}
			node := fs.nodes[resolved]
			if node.isDir() {
				_ = writeStatus(id, sshFXFailure, "is a directory")
				continue
			}
			nextHandle++
			h := fmt.Sprintf("f%d", nextHandle)
			files[h] = &fileState{data: node.data}
			var b agentserver.SftpBuf
			b.Uint32(id)
			b.String(h)
			_ = writePkt(agentserver.SshFXPHandle, b.Bytes())

		case agentserver.SshFXPRead:
			h, err := rd.String()
			if err != nil {
				return
			}
			off, err := rd.Uint64()
			if err != nil {
				return
			}
			length, err := rd.Uint32()
			if err != nil {
				return
			}
			fst, ok := files[h]
			if !ok {
				_ = writeStatus(id, sshFXFailure, "bad handle")
				continue
			}
			if off >= uint64(len(fst.data)) {
				_ = writeStatus(id, agentserver.SshFXEOF, "EOF")
				continue
			}
			end := off + uint64(length)
			if end > uint64(len(fst.data)) {
				end = uint64(len(fst.data))
			}
			var b agentserver.SftpBuf
			b.Uint32(id)
			b.RawBytes(fst.data[off:end])
			_ = writePkt(agentserver.SshFXPData, b.Bytes())

		case agentserver.SshFXPClose:
			h, err := rd.String()
			if err != nil {
				return
			}
			delete(dirs, h)
			delete(files, h)
			_ = writeStatus(id, agentserver.SshFXOk, "ok")

		default:
			_ = writeStatus(id, agentserver.SshFXOpUnsupported, "unsupported")
		}
	}
}

func startSFTPTestSSHServer(t *testing.T, fs *memSFTPFS, wantUser, wantPass string) int {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{}
	if wantPass == "" {
		cfg.NoClientAuth = true
	} else {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == wantUser && string(pass) == wantPass {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("invalid password")
		}
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var sawMu sync.Mutex
	var badFlags []uint32
	t.Cleanup(func() {
		sawMu.Lock()
		defer sawMu.Unlock()
		if len(badFlags) > 0 {
			t.Errorf("SFTP client sent non-read-only open flags: %v", badFlags)
		}
	})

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
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, creqs, err := newCh.Accept()
					if err != nil {
						return
					}
					go func(ch ssh.Channel, creqs <-chan *ssh.Request) {
						for r := range creqs {
							if r.Type == "subsystem" {
								var payload struct{ Name string }
								if ssh.Unmarshal(r.Payload, &payload) == nil && payload.Name == "sftp" {
									_ = r.Reply(true, nil)
									serveMemSFTPChannel(ch, fs, func(flags uint32) {
										sawMu.Lock()
										badFlags = append(badFlags, flags)
										sawMu.Unlock()
									})
									return
								}
							}
							if r.WantReply {
								_ = r.Reply(false, nil)
							}
						}
						_ = ch.Close()
					}(ch, creqs)
				}
			}(raw)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestSSHSFTPListStatReadAndSecurityBoundaries(t *testing.T) {
	fs := newMemSFTPFS()
	port := startSFTPTestSSHServer(t, fs, "", "")
	spec := agentserver.SshDialSpec{
		Host:          "127.0.0.1",
		Port:          port,
		Username:      "ops",
		StrictHostKey: "no",
		SessionID:     "sftp-unit",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("list_default_dot_sorted_dirs_first_with_symlinks_marked", func(t *testing.T) {
		res, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "list"})
		if err != nil {
			t.Fatalf("list failed: %v", err)
		}
		if res.Path != "/srv/app" {
			t.Fatalf("expected resolved cwd /srv/app, got %q", res.Path)
		}
		if res.Truncated {
			t.Fatal("expected truncated=false")
		}
		if len(res.Entries) < 5 {
			t.Fatalf("expected at least 5 entries, got %d: %+v", len(res.Entries), res.Entries)
		}
		// Directories must come first.
		if !res.Entries[0].IsDir || res.Entries[0].Name != "alpha" {
			t.Fatalf("expected directory 'alpha' first, got %+v", res.Entries[0])
		}
		foundSymlink := false
		for _, e := range res.Entries {
			if e.Name == "." || e.Name == ".." {
				t.Fatalf("dot entries must be filtered out: %+v", e)
			}
			if e.Name == "link-secret" {
				if !e.IsSymlink {
					t.Fatalf("expected link-secret to have is_symlink=true: %+v", e)
				}
				foundSymlink = true
			}
		}
		if !foundSymlink {
			t.Fatal("expected symlink entry link-secret to be listed with is_symlink=true")
		}
	})

	t.Run("stat_regular_and_symlink_no_follow", func(t *testing.T) {
		res, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "stat", Path: "/srv/app/zeta.txt"})
		if err != nil {
			t.Fatalf("stat file failed: %v", err)
		}
		if res.Entry == nil || !res.Entry.IsRegular || res.Entry.IsSymlink || res.Entry.Permissions != "0644" {
			t.Fatalf("unexpected stat entry: %+v", res.Entry)
		}

		symRes, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "stat", Path: "/srv/app/link-secret"})
		if err != nil {
			t.Fatalf("stat symlink failed: %v", err)
		}
		if symRes.Entry == nil || !symRes.Entry.IsSymlink {
			t.Fatalf("expected LSTAT to report is_symlink=true without following: %+v", symRes.Entry)
		}
	})

	t.Run("read_utf8_text_and_binary_base64", func(t *testing.T) {
		res, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "read", Path: "/srv/app/zeta.txt", Root: "/srv/app"})
		if err != nil {
			t.Fatalf("read utf8 failed: %v", err)
		}
		if !res.IsUTF8 || res.Text != "hello utf-8 世界\n" || res.Truncated {
			t.Fatalf("unexpected utf8 read result: %+v", res)
		}
		decoded, err := base64.StdEncoding.DecodeString(res.ContentBase64)
		if err != nil || string(decoded) != "hello utf-8 世界\n" {
			t.Fatalf("unexpected base64 payload: %q err=%v", string(decoded), err)
		}

		binRes, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "read", Path: "/srv/app/bin.dat", Root: "/srv/app"})
		if err != nil {
			t.Fatalf("read binary failed: %v", err)
		}
		if binRes.IsUTF8 || binRes.Text != "" {
			t.Fatalf("binary file must not populate text/is_utf8: %+v", binRes)
		}
		rawBin, err := base64.StdEncoding.DecodeString(binRes.ContentBase64)
		if err != nil || len(rawBin) != 6 || rawBin[0] != 0xff {
			t.Fatalf("unexpected binary base64 bytes: %x err=%v", rawBin, err)
		}
	})

	t.Run("symlink_blocked_on_read_and_list", func(t *testing.T) {
		_, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "read", Path: "/srv/app/link-secret"})
		if err == nil || !strings.Contains(err.Error(), "sftp_symlink_blocked") {
			t.Fatalf("expected sftp_symlink_blocked on symlink read, got: %v", err)
		}

		_, err = agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: "list", Path: "/srv/app/link-dir"})
		if err == nil || !strings.Contains(err.Error(), "sftp_symlink_blocked") {
			t.Fatalf("expected sftp_symlink_blocked on symlink list, got: %v", err)
		}
	})

	t.Run("path_traversal_and_root_escape_blocked", func(t *testing.T) {
		cases := []api.SSHSFTPParams{
			{Op: "read", Path: "../etc/secret.txt", Root: "/srv/app"},
			{Op: "read", Path: "/srv/app/../../etc/secret.txt", Root: "/srv/app"},
			{Op: "read", Path: "/etc/secret.txt", Root: "/srv/app"},
			{Op: "list", Path: "/etc", Root: "/srv/app"},
			{Op: "read", Path: "/srv/app/link-dir/secret.txt", Root: "/srv/app"},
			{Op: "read", Path: "bad\x00path", Root: "/srv/app"},
		}
		for _, tc := range cases {
			_, err := agentserver.RunSSHSFTP(ctx, spec, tc)
			if err == nil {
				t.Fatalf("expected path safety rejection for %+v", tc)
			}
			if !strings.Contains(err.Error(), "sftp_path_traversal_blocked") &&
				!strings.Contains(err.Error(), "sftp_invalid_path") &&
				!strings.Contains(err.Error(), "sftp_no_such_file") {
				t.Fatalf("unexpected error category for %+v: %v", tc, err)
			}
		}
	})

	t.Run("max_bytes_truncation_and_4mib_cap", func(t *testing.T) {
		res, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{
			Op:       "read",
			Path:     "/srv/app/big.txt",
			MaxBytes: 128,
		})
		if err != nil {
			t.Fatalf("read with max_bytes=128 failed: %v", err)
		}
		if !res.Truncated || res.BytesRead != 128 || len(res.Text) != 128 {
			t.Fatalf("expected truncated=true bytes_read=128, got %+v", res)
		}

		_, err = agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{
			Op:       "read",
			Path:     "/srv/app/big.txt",
			MaxBytes: (4 << 20) + 1,
		})
		if err == nil || !strings.Contains(err.Error(), "sftp_max_bytes_exceeded") {
			t.Fatalf("expected sftp_max_bytes_exceeded for >4 MiB request, got: %v", err)
		}
	})

	t.Run("unsupported_write_ops_rejected", func(t *testing.T) {
		for _, op := range []string{"write", "put", "upload", "delete", "remove", "rm", "rename", "chmod", "mkdir", ""} {
			_, err := agentserver.RunSSHSFTP(ctx, spec, api.SSHSFTPParams{Op: op, Path: "/srv/app/zeta.txt"})
			if err == nil || !strings.Contains(err.Error(), "sftp_unsupported_op") {
				t.Fatalf("expected sftp_unsupported_op for op=%q, got: %v", op, err)
			}
		}
	})

	t.Run("list_500_entry_cap_and_truncated_flag", func(t *testing.T) {
		manyFS := newMemSFTPFS()
		manyFS.nodes["/srv/many"] = &memSFTPNode{mode: agentserver.SftpModeDir | 0o755}
		for i := 0; i < 520; i++ {
			name := fmt.Sprintf("/srv/many/file-%04d.txt", i)
			manyFS.nodes[name] = &memSFTPNode{mode: agentserver.SftpModeRegular | 0o644, data: []byte("x")}
		}
		manyPort := startSFTPTestSSHServer(t, manyFS, "", "")
		manySpec := spec
		manySpec.Port = manyPort
		res, err := agentserver.RunSSHSFTP(ctx, manySpec, api.SSHSFTPParams{Op: "list", Path: "/srv/many"})
		if err != nil {
			t.Fatalf("list many failed: %v", err)
		}
		if !res.Truncated || len(res.Entries) != agentserver.SftpMaxListEntries {
			t.Fatalf("expected truncated=true with %d entries, got truncated=%v len=%d", agentserver.SftpMaxListEntries, res.Truncated, len(res.Entries))
		}
	})
}

func TestSSHSFTPGatewayClientToolCallAuthAndValidation(t *testing.T) {
	f, adminID, opToken := setupSSHConvergedFixture(t)

	canaryPass := `SFTPCanary!@#$"'\ 999`
	res, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "sftp-demo-cred",
		Scope:     CredentialScopePersonal,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{"data": {"SSH_PASS": canaryPass, "SSH_USER": "sftpuser"}})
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

	fs := newMemSFTPFS()
	port := startSFTPTestSSHServer(t, fs, "sftpuser", canaryPass)

	t.Run("managed_credential_ref_read_succeeds_and_shreds_handle", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh_sftp", map[string]interface{}{
			"session_id":     "sftp-gw-read",
			"host":           "127.0.0.1",
			"port":           port,
			"credential_ref": "sftp-demo-cred",
			"op":             "read",
			"path":           "/srv/app/zeta.txt",
			"root":           "/srv/app",
		})
		if resp["error"] != nil {
			t.Fatalf("expected SFTP read to succeed, got rpc error: %#v", resp["error"])
		}
		result, _ := resp["result"].(map[string]interface{})
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("expected non-error tool result, got: %#v", result)
		}
		text := resultContentText(result)
		var sftpOut agentserver.SSHSFTPResult
		if err := json.Unmarshal([]byte(text), &sftpOut); err != nil {
			t.Fatalf("unmarshal sftp result %q: %v", text, err)
		}
		if sftpOut.Text != "hello utf-8 世界\n" || !sftpOut.IsUTF8 {
			t.Fatalf("unexpected SFTP read output: %+v", sftpOut)
		}

		// Verify zero leftover runtime opaque files in Agent memory map.
		agentserver.RuntimeOpaqueContexts.Lock()
		left := len(agentserver.RuntimeOpaqueContexts.ByPath)
		agentserver.RuntimeOpaqueContexts.Unlock()
		if left != 0 {
			t.Fatalf("expected 0 leftover runtime opaque handles, got %d", left)
		}
	})

	t.Run("spoofed_auth_handle_rejected", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh_sftp", map[string]interface{}{
			"session_id":      "sftp-spoof",
			"host":            "127.0.0.1",
			"port":            port,
			"ssh_auth_handle": "/tmp/doops-runtime-opaque-fake/env.json",
			"op":              "list",
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "ssh_auth_handle is gateway-managed") {
			t.Fatalf("expected spoofed ssh_auth_handle to be rejected, got %#v", resp)
		}
	})

	t.Run("write_op_rejected_at_gateway_admission", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh_sftp", map[string]interface{}{
			"session_id":     "sftp-write-deny",
			"host":           "127.0.0.1",
			"port":           port,
			"credential_ref": "sftp-demo-cred",
			"op":             "delete",
			"path":           "/srv/app/zeta.txt",
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "sftp_unsupported_op") {
			t.Fatalf("expected write/delete op to be rejected at Gateway, got %#v", resp)
		}
	})

	t.Run("pool_evict_tool_is_internal_only_from_client_rpc", func(t *testing.T) {
		resp, _ := callGatewayToolCollectOutput(t, f, opToken, "doops_ssh_pool_evict", map[string]interface{}{
			"all": true,
		})
		errObj, _ := resp["error"].(map[string]interface{})
		if errObj == nil || !strings.Contains(fmt.Sprint(errObj["message"]), "ssh_pool_evict_internal") {
			t.Fatalf("expected doops_ssh_pool_evict to deny public client RPC, got %#v", resp)
		}

		// Internal call succeeds on online Agent.
		out, err := f.hub.RunInternalToolCall(context.Background(), "dev", "local", "doops_ssh_pool_evict", map[string]interface{}{
			"credential_id": res.ID,
		})
		if err != nil {
			t.Fatalf("internal doops_ssh_pool_evict failed: %v", err)
		}
		if !strings.Contains(out, `"ok":true`) {
			t.Fatalf("unexpected internal pool evict output: %q", out)
		}
	})

	// Verify canary password never leaked into Gateway audit records.
	audits, err := f.store.ListAudit(50)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audits {
		if strings.Contains(a.CommandSummary, canaryPass) || strings.Contains(a.Error, canaryPass) || strings.Contains(a.Tail, canaryPass) {
			t.Fatalf("canary password leaked into audit record: %+v", a)
		}
	}
}
