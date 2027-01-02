package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	posixpath "path"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/protocol/api"
	"golang.org/x/crypto/ssh"
)

// RFC draft-ietf-secsh-filexfer-02 (SFTP v3) write/directory packet types used
// exclusively by doops_ssh staged script execution (doops_ssh_sftp stays read-only).
const (
	SshFXPWrite   = 6
	SshFXPSetstat = 9
	SshFXPRemove  = 13
	SshFXPMkdir   = 14
	SshFXPRmdir   = 15

	SshFXFWrite = 0x00000002
	SshFXFCreat = 0x00000008
	SshFXFTrunc = 0x00000010

	sftpWriteChunkSize = 32 << 10

	MaxSSHStagedFiles              = 16
	SshStagedEntrypointPlaceholder = "__DOOPS_STAGED_ENTRYPOINT__"
	SftpStageUnavailablePrefix     = "sftp_stage_unavailable"
	sftpStageCleanupTimeout        = 5 * time.Second
)

type sshStagedFileSpec struct {
	RelPath string
	Content string
	Mode    uint32
}

type stagedRemoteBundle struct {
	BaseDir     string
	RunDir      string
	Entrypoint  string
	CreatedDirs []string
	StagedFiles []string
}

func validateAndNormalizeSSHStage(params api.SSHParams) (files []sshStagedFileSpec, stageDir, stageSubdir, entrypoint string, cleanup bool, err error) {
	if len(params.StageFiles) == 0 {
		if strings.TrimSpace(params.StageDir) != "" || strings.TrimSpace(params.StageSubdir) != "" || strings.TrimSpace(params.StageEntrypoint) != "" {
			return nil, "", "", "", true, fmt.Errorf("SSH stage_dir/stage_subdir/stage_entrypoint require stage_files")
		}
		return nil, "", "", "", true, nil
	}
	if params.Stdin != "" {
		return nil, "", "", "", true, fmt.Errorf("ssh_stage_incompatible_with_stdin: SSH stage_files cannot be combined with stdin")
	}
	if len(params.Command) == 0 {
		return nil, "", "", "", true, fmt.Errorf("SSH stage_files requires a remote command")
	}
	if len(params.StageFiles) > MaxSSHStagedFiles {
		return nil, "", "", "", true, fmt.Errorf("SSH stage_files exceeds %d files limit", MaxSSHStagedFiles)
	}

	stageDir = strings.TrimSpace(params.StageDir)
	if stageDir != "" {
		if !strings.HasPrefix(stageDir, "/") || hasDotDotSegment(stageDir) || strings.ContainsRune(stageDir, 0) || strings.ContainsFunc(stageDir, isSSHLineBreak) {
			return nil, "", "", "", true, fmt.Errorf("SSH stage_dir must be a clean absolute path")
		}
		stageDir = posixpath.Clean(stageDir)
		if stageDir == "/" {
			return nil, "", "", "", true, fmt.Errorf("SSH stage_dir must not be root /")
		}
	}

	stageSubdir = strings.Trim(strings.TrimSpace(params.StageSubdir), "/")
	if stageSubdir != "" {
		if strings.HasPrefix(stageSubdir, "/") || hasDotDotSegment(stageSubdir) || strings.ContainsRune(stageSubdir, 0) || !isSafeStagePath(stageSubdir) {
			return nil, "", "", "", true, fmt.Errorf("SSH stage_subdir is invalid")
		}
		stageSubdir = posixpath.Clean(stageSubdir)
	}

	entrypoint = strings.TrimPrefix(strings.TrimSpace(params.StageEntrypoint), "./")
	if entrypoint == "" {
		return nil, "", "", "", true, fmt.Errorf("SSH stage_entrypoint is required when stage_files is set")
	}
	if strings.HasPrefix(entrypoint, "/") || hasDotDotSegment(entrypoint) || strings.ContainsRune(entrypoint, 0) || !isSafeStagePath(entrypoint) {
		return nil, "", "", "", true, fmt.Errorf("SSH stage_entrypoint is invalid")
	}
	entrypoint = posixpath.Clean(entrypoint)

	totalBytes := 0
	seen := make(map[string]bool, len(params.StageFiles))
	hasEntrypoint := false
	files = make([]sshStagedFileSpec, 0, len(params.StageFiles))
	for _, f := range params.StageFiles {
		rel := strings.TrimPrefix(strings.TrimSpace(f.RelPath), "./")
		if rel == "" || strings.HasPrefix(rel, "/") || hasDotDotSegment(rel) || strings.ContainsRune(rel, 0) || !isSafeStagePath(rel) {
			return nil, "", "", "", true, fmt.Errorf("SSH stage file path %q is invalid", f.RelPath)
		}
		rel = posixpath.Clean(rel)
		if rel == "." || strings.HasPrefix(rel, "..") {
			return nil, "", "", "", true, fmt.Errorf("SSH stage file path %q is invalid", f.RelPath)
		}
		if seen[rel] {
			return nil, "", "", "", true, fmt.Errorf("duplicate SSH stage file path %q", rel)
		}
		seen[rel] = true
		totalBytes += len(f.Content)
		if totalBytes > MaxToolStdinBytes {
			return nil, "", "", "", true, fmt.Errorf("SSH stage_files exceeds %d bytes limit", MaxToolStdinBytes)
		}
		mode := f.Mode & 0o777
		if mode == 0 {
			if strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, ".py") || rel == entrypoint {
				mode = 0o700
			} else {
				mode = 0o600
			}
		}
		if rel == entrypoint {
			hasEntrypoint = true
		}
		files = append(files, sshStagedFileSpec{
			RelPath: rel,
			Content: f.Content,
			Mode:    mode,
		})
	}
	if !hasEntrypoint {
		return nil, "", "", "", true, fmt.Errorf("SSH stage_entrypoint %q not present in stage_files", entrypoint)
	}
	cleanup = true
	if params.StageCleanup != nil {
		cleanup = *params.StageCleanup
	}
	return files, stageDir, stageSubdir, entrypoint, cleanup, nil
}

func isSafeStagePath(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func (c *sftpClient) mkdir(p string, mode uint32) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	b.Uint32(SshFileXferAttrPermissions)
	b.Uint32(mode & 0o777)
	if err := c.writePacket(SshFXPMkdir, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: mkdir unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXOk {
		return nil
	}
	return stErr
}

func (c *sftpClient) ensureDir(p string, mode uint32) (created bool, err error) {
	if attrs, lerr := c.lstat(p); lerr == nil {
		if !attrs.isDir() {
			return false, fmt.Errorf("remote path %q exists and is not a directory", p)
		}
		return false, nil
	}
	if err := c.mkdir(p, mode); err != nil {
		// Race or server-specific already-exists status: re-check via lstat.
		if attrs, lerr := c.lstat(p); lerr == nil && attrs.isDir() {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (c *sftpClient) mkdirAll(dir string, mode uint32) ([]string, error) {
	clean := posixpath.Clean(dir)
	if clean == "/" || clean == "." {
		return nil, nil
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	cur := ""
	if strings.HasPrefix(clean, "/") {
		cur = "/"
	}
	var created []string
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if cur == "/" || cur == "" {
			cur = cur + seg
		} else {
			cur = cur + "/" + seg
		}
		made, err := c.ensureDir(cur, mode)
		if err != nil {
			return created, fmt.Errorf("mkdir %s: %w", cur, err)
		}
		if made {
			created = append(created, cur)
		}
	}
	return created, nil
}

func (c *sftpClient) openWriteTruncate(p string, mode uint32) ([]byte, error) {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	b.Uint32(SshFXFWrite | SshFXFCreat | SshFXFTrunc)
	b.Uint32(SshFileXferAttrPermissions)
	b.Uint32(mode & 0o777)
	if err := c.writePacket(SshFXPOpen, b.Bytes()); err != nil {
		return nil, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, err
	}
	if pktType == SshFXPStatus {
		return nil, decodeSFTPStatus(body)
	}
	if pktType != SshFXPHandle {
		return nil, fmt.Errorf("sftp_protocol_error: open-write unexpected packet type=%d", pktType)
	}
	rd := &SftpReader{Buf: body}
	return rd.Bytes()
}

func (c *sftpClient) writeAt(handle []byte, offset uint64, data []byte) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.RawBytes(handle)
	b.Uint64(offset)
	b.RawBytes(data)
	if err := c.writePacket(SshFXPWrite, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: write unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXOk {
		return nil
	}
	return stErr
}

func (c *sftpClient) setMode(p string, mode uint32) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	b.Uint32(SshFileXferAttrPermissions)
	b.Uint32(mode & 0o777)
	if err := c.writePacket(SshFXPSetstat, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: setstat unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXOk {
		return nil
	}
	return stErr
}

func (c *sftpClient) removeFile(p string) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	if err := c.writePacket(SshFXPRemove, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: remove unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && (se.Code == SshFXOk || se.Code == SshFXNoSuchFile) {
		return nil
	}
	return stErr
}

func (c *sftpClient) removeDir(p string) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	if err := c.writePacket(SshFXPRmdir, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: rmdir unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && (se.Code == SshFXOk || se.Code == SshFXNoSuchFile) {
		return nil
	}
	return stErr
}

func (c *sftpClient) writeFileAll(p string, data []byte, mode uint32) error {
	handle, err := c.openWriteTruncate(p, mode)
	if err != nil {
		return err
	}
	var offset uint64
	for offset < uint64(len(data)) {
		end := offset + sftpWriteChunkSize
		if end > uint64(len(data)) {
			end = uint64(len(data))
		}
		if werr := c.writeAt(handle, offset, data[offset:end]); werr != nil {
			_ = c.closeHandle(handle)
			return werr
		}
		offset = end
	}
	if cerr := c.closeHandle(handle); cerr != nil {
		return cerr
	}
	_ = c.setMode(p, mode)
	return nil
}

// stageSSHFilesOverSFTP uploads spec.StageFiles to the remote host over the
// already-established SSH client using pure-Go SFTP v3 and returns the staged
// remote paths plus a best-effort cleanup callback. Any SFTP subsystem or
// write error is returned with sftpStageUnavailablePrefix so callers in auto
// mode can transparently fall back to ssh_stdin.
func stageSSHFilesOverSFTP(client *ssh.Client, spec SshDialSpec) (*stagedRemoteBundle, error) {
	if client == nil {
		return nil, fmt.Errorf("%s: nil ssh client", SftpStageUnavailablePrefix)
	}
	sftpSess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("%s: open sftp session: %w", SftpStageUnavailablePrefix, err)
	}
	defer sftpSess.Close()

	sc, err := newSFTPClient(sftpSess)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SftpStageUnavailablePrefix, err)
	}
	defer sc.Close()

	baseDir := strings.TrimSpace(spec.StageDir)
	if baseDir == "" {
		home, rerr := sc.realpath(".")
		if rerr != nil {
			return nil, fmt.Errorf("%s: resolve remote home: %w", SftpStageUnavailablePrefix, rerr)
		}
		baseDir = posixpath.Join(home, ".doops", "skills")
	}

	subdir := strings.Trim(strings.TrimSpace(spec.StageSubdir), "/")
	if subdir == "" {
		subdir = "run-" + RandomHex(6)
	}
	runDir := posixpath.Join(baseDir, subdir)
	if !sftpPathWithinRoot(baseDir, runDir) {
		return nil, fmt.Errorf("%s: staged path escapes base dir", SftpStageUnavailablePrefix)
	}

	bundle := &stagedRemoteBundle{
		BaseDir: baseDir,
		RunDir:  runDir,
	}
	createdRunDirs, err := sc.mkdirAll(runDir, 0o700)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SftpStageUnavailablePrefix, err)
	}
	for _, d := range createdRunDirs {
		if d == runDir || strings.HasPrefix(d, runDir+"/") {
			bundle.CreatedDirs = append(bundle.CreatedDirs, d)
		}
	}

	sortedFiles := append([]sshStagedFileSpec(nil), spec.StageFiles...)
	sort.Slice(sortedFiles, func(i, j int) bool { return sortedFiles[i].RelPath < sortedFiles[j].RelPath })

	for _, f := range sortedFiles {
		absPath := posixpath.Join(runDir, f.RelPath)
		if !sftpPathWithinRoot(runDir, absPath) {
			cleanupStagedBundleWithClient(sc, bundle)
			return nil, fmt.Errorf("%s: file %q escapes staged run dir", SftpStageUnavailablePrefix, f.RelPath)
		}
		parent := posixpath.Dir(absPath)
		if parent != runDir {
			subCreated, mkErr := sc.mkdirAll(parent, 0o700)
			if mkErr != nil {
				cleanupStagedBundleWithClient(sc, bundle)
				return nil, fmt.Errorf("%s: %w", SftpStageUnavailablePrefix, mkErr)
			}
			for _, d := range subCreated {
				if strings.HasPrefix(d, runDir+"/") {
					bundle.CreatedDirs = append(bundle.CreatedDirs, d)
				}
			}
		}
		if werr := sc.writeFileAll(absPath, []byte(f.Content), f.Mode); werr != nil {
			cleanupStagedBundleWithClient(sc, bundle)
			return nil, fmt.Errorf("%s: write %s: %w", SftpStageUnavailablePrefix, f.RelPath, werr)
		}
		bundle.StagedFiles = append(bundle.StagedFiles, absPath)
		if f.RelPath == spec.StageEntrypoint {
			bundle.Entrypoint = absPath
		}
	}
	if bundle.Entrypoint == "" {
		cleanupStagedBundleWithClient(sc, bundle)
		return nil, fmt.Errorf("%s: staged entrypoint %q missing", SftpStageUnavailablePrefix, spec.StageEntrypoint)
	}
	return bundle, nil
}

func cleanupStagedBundleWithClient(sc *sftpClient, bundle *stagedRemoteBundle) {
	if sc == nil || bundle == nil {
		return
	}
	for i := len(bundle.StagedFiles) - 1; i >= 0; i-- {
		_ = sc.removeFile(bundle.StagedFiles[i])
	}
	// Remove deepest directories first; never remove BaseDir itself.
	dirs := append([]string(nil), bundle.CreatedDirs...)
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		if seen[d] || d == bundle.BaseDir || !sftpPathWithinRoot(bundle.BaseDir, d) {
			continue
		}
		seen[d] = true
		_ = sc.removeDir(d)
	}
}

func cleanupStagedSSHFiles(client *ssh.Client, bundle *stagedRemoteBundle) {
	if client == nil || bundle == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sess, err := client.NewSession()
		if err != nil {
			return
		}
		defer sess.Close()
		sc, err := newSFTPClient(sess)
		if err != nil {
			return
		}
		defer sc.Close()
		cleanupStagedBundleWithClient(sc, bundle)
	}()
	select {
	case <-done:
	case <-time.After(sftpStageCleanupTimeout):
	}
}

// stageSSHBundleForExec acquires a pooled SSH connection once, uploads
// spec.StageFiles via pure-Go SFTP, and returns the staged bundle plus a
// single-shot cleanup callback (no-op when StageCleanup=false). Leaving the
// pooled connection healthy ensures the immediately following exec (and any
// sudo requiretty retry) reuses the same SSH connection without re-uploading.
func stageSSHBundleForExec(ctx context.Context, spec SshDialSpec) (*stagedRemoteBundle, func(), error) {
	pool := resolveSSHPool(spec)
	conn, probeSess, _, release, err := pool.OpenSession(ctx, spec)
	if err != nil {
		return nil, func() {}, err
	}
	_ = probeSess.Close()

	bundle, stageErr := stageSSHFilesOverSFTP(conn.client, spec)
	// Logical SFTP failures (subsystem disabled / permission denied) leave the
	// underlying SSH transport healthy for immediate ssh_stdin fallback.
	release(true)
	if stageErr != nil {
		return nil, func() {}, stageErr
	}
	cleanup := func() {
		if !spec.StageCleanup {
			return
		}
		cleanCtx, cancel := context.WithTimeout(context.Background(), sftpStageCleanupTimeout)
		defer cancel()
		cConn, cSess, _, cRelease, cErr := pool.OpenSession(cleanCtx, spec)
		if cErr != nil {
			return
		}
		_ = cSess.Close()
		cleanupStagedSSHFiles(cConn.client, bundle)
		cRelease(true)
	}
	return bundle, cleanup, nil
}

func resolveStagedRemoteCommand(remoteCmd, absEntrypoint string) string {
	quotedPlaceholder := ShellQuote(SshStagedEntrypointPlaceholder)
	if strings.Contains(remoteCmd, quotedPlaceholder) {
		return strings.ReplaceAll(remoteCmd, quotedPlaceholder, ShellQuote(absEntrypoint))
	}
	if strings.Contains(remoteCmd, SshStagedEntrypointPlaceholder) {
		return strings.ReplaceAll(remoteCmd, SshStagedEntrypointPlaceholder, ShellQuote(absEntrypoint))
	}
	return remoteCmd
}

func sshStagedFilesAuditDigest(files []sshStagedFileSpec) (int, string) {
	h := sha256.New()
	total := 0
	for _, f := range files {
		total += len(f.Content)
		_, _ = h.Write([]byte(f.RelPath))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(f.Content))
		_, _ = h.Write([]byte{0})
	}
	return total, hex.EncodeToString(h.Sum(nil)[:8])
}
