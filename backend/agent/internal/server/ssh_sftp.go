package server

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	posixpath "path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
	"golang.org/x/crypto/ssh"
)

// RFC draft-ietf-secsh-filexfer-02 (SFTP v3) packet types and constants.
const (
	sftpProtocolVersion = 3

	sshFXPInit     = 1
	sshFXPVersion  = 2
	sshFXPOpen     = 3
	sshFXPClose    = 4
	sshFXPRead     = 5
	sshFXPLstat    = 7
	sshFXPOpendir  = 11
	sshFXPReaddir  = 12
	sshFXPRealpath = 16
	sshFXPStat     = 17

	sshFXPStatus = 101
	sshFXPHandle = 102
	sshFXPData   = 103
	sshFXPName   = 104
	sshFXPAttrs  = 105

	// Read-only open flag (no write/create/truncate flags are ever sent).
	sshFXFRead = 0x00000001

	sshFileXferAttrSize        = 0x00000001
	sshFileXferAttrUIDGID      = 0x00000002
	sshFileXferAttrPermissions = 0x00000004
	sshFileXferAttrACModTime   = 0x00000008
	sshFileXferAttrExtended    = 0x80000000

	sshFXOk               = 0
	sshFXEOF              = 1
	sshFXNoSuchFile       = 2
	sshFXPermissionDenied = 3
	sshFXFailure          = 4
	sshFXBadMessage       = 5
	sshFXNoConnection     = 6
	sshFXConnectionLost   = 7
	sshFXOpUnsupported    = 8

	sftpModeTypeMask = 0o170000
	sftpModeDir      = 0o040000
	sftpModeRegular  = 0o100000
	sftpModeSymlink  = 0o120000

	sftpMaxPacketSize    = 8 << 20
	sftpReadChunkSize    = 32 << 10
	sftpMaxListEntries   = 500
	sftpMaxScanEntries   = 5000
	sftpDefaultReadBytes = 256 << 10
	sftpMaxReadBytes     = 4 << 20
	sftpMaxTextBytes     = 512 << 10
	sftpDefaultTimeout   = 15 * time.Second
	sftpMaxTimeout       = 60 * time.Second
)

type sftpAttrs struct {
	Flags       uint32
	Size        uint64
	UID         uint32
	GID         uint32
	Permissions uint32
	Atime       uint32
	Mtime       uint32
}

func (a sftpAttrs) fileType() uint32 {
	if a.Flags&sshFileXferAttrPermissions == 0 {
		return 0
	}
	return a.Permissions & sftpModeTypeMask
}

func (a sftpAttrs) isDir() bool     { return a.fileType() == sftpModeDir }
func (a sftpAttrs) isSymlink() bool { return a.fileType() == sftpModeSymlink }
func (a sftpAttrs) isRegular() bool { return a.fileType() == sftpModeRegular }

func (a sftpAttrs) modeString() string {
	if a.Flags&sshFileXferAttrPermissions == 0 {
		return ""
	}
	var buf [10]byte
	switch a.fileType() {
	case sftpModeDir:
		buf[0] = 'd'
	case sftpModeSymlink:
		buf[0] = 'l'
	default:
		buf[0] = '-'
	}
	const rwx = "rwxrwxrwx"
	for i := 0; i < 9; i++ {
		if a.Permissions&(1<<uint(8-i)) != 0 {
			buf[1+i] = rwx[i]
		} else {
			buf[1+i] = '-'
		}
	}
	return string(buf[:])
}

func (a sftpAttrs) permissionsOctal() string {
	if a.Flags&sshFileXferAttrPermissions == 0 {
		return ""
	}
	return fmt.Sprintf("%04o", a.Permissions&0o7777)
}

func (a sftpAttrs) toEntry(name, fullPath string) SSHSFTPEntry {
	entry := SSHSFTPEntry{
		Name:        name,
		Path:        fullPath,
		Size:        a.Size,
		Mode:        a.modeString(),
		Permissions: a.permissionsOctal(),
		IsDir:       a.isDir(),
		IsSymlink:   a.isSymlink(),
		IsRegular:   a.isRegular(),
	}
	if a.Flags&sshFileXferAttrUIDGID != 0 {
		entry.UID = a.UID
		entry.GID = a.GID
	}
	if a.Flags&sshFileXferAttrACModTime != 0 && a.Mtime > 0 {
		entry.MtimeUnix = int64(a.Mtime)
		entry.ModTime = time.Unix(int64(a.Mtime), 0).UTC().Format(time.RFC3339)
	}
	return entry
}

type SSHSFTPEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	Size        uint64 `json:"size"`
	Mode        string `json:"mode,omitempty"`
	Permissions string `json:"permissions,omitempty"`
	UID         uint32 `json:"uid,omitempty"`
	GID         uint32 `json:"gid,omitempty"`
	ModTime     string `json:"mod_time,omitempty"`
	MtimeUnix   int64  `json:"mtime_unix,omitempty"`
	IsDir       bool   `json:"is_dir"`
	IsSymlink   bool   `json:"is_symlink"`
	IsRegular   bool   `json:"is_regular"`
}

type SSHSFTPResult struct {
	Op            string         `json:"op"`
	Path          string         `json:"path"`
	Root          string         `json:"root,omitempty"`
	Entries       []SSHSFTPEntry `json:"entries,omitempty"`
	Entry         *SSHSFTPEntry  `json:"entry,omitempty"`
	ContentBase64 string         `json:"content_base64,omitempty"`
	Text          string         `json:"text,omitempty"`
	IsUTF8        bool           `json:"is_utf8,omitempty"`
	BytesRead     int            `json:"bytes_read,omitempty"`
	Size          uint64         `json:"size,omitempty"`
	Truncated     bool           `json:"truncated"`
}

func (r SSHSFTPResult) MarshalJSON() ([]byte, error) {
	type alias SSHSFTPResult
	if r.Op == "list" {
		entries := r.Entries
		if entries == nil {
			entries = []SSHSFTPEntry{}
		}
		return json.Marshal(struct {
			alias
			Entries []SSHSFTPEntry `json:"entries"`
		}{
			alias:   alias(r),
			Entries: entries,
		})
	}
	return json.Marshal(alias(r))
}

type sftpRequest struct {
	Op       string
	Path     string
	Root     string
	MaxBytes int
	Timeout  time.Duration
}

type sftpStatusError struct {
	Code    uint32
	Message string
}

func (e *sftpStatusError) Error() string {
	switch e.Code {
	case sshFXNoSuchFile:
		if e.Message != "" {
			return "sftp_no_such_file: " + e.Message
		}
		return "sftp_no_such_file"
	case sshFXPermissionDenied:
		if e.Message != "" {
			return "sftp_permission_denied: " + e.Message
		}
		return "sftp_permission_denied"
	case sshFXOpUnsupported:
		if e.Message != "" {
			return "sftp_op_unsupported: " + e.Message
		}
		return "sftp_op_unsupported"
	default:
		if e.Message != "" {
			return fmt.Sprintf("sftp_status_error(code=%d): %s", e.Code, e.Message)
		}
		return fmt.Sprintf("sftp_status_error(code=%d)", e.Code)
	}
}

func hasDotDotSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func sftpPathWithinRoot(root, candidate string) bool {
	root = posixpath.Clean(root)
	candidate = posixpath.Clean(candidate)
	if root == "/" {
		return strings.HasPrefix(candidate, "/")
	}
	return candidate == root || strings.HasPrefix(candidate, root+"/")
}

func validateSSHSFTPRequest(p api.SSHSFTPParams) (sftpRequest, error) {
	op := strings.ToLower(strings.TrimSpace(p.Op))
	switch op {
	case "list", "stat", "read":
	default:
		return sftpRequest{}, fmt.Errorf("sftp_unsupported_op: %q is not permitted (only read-only list, stat, read are supported)", p.Op)
	}
	if strings.IndexByte(p.Path, 0) >= 0 || strings.IndexByte(p.Root, 0) >= 0 {
		return sftpRequest{}, errors.New("sftp_invalid_path: path and root must not contain NUL bytes")
	}
	targetPath := strings.TrimSpace(p.Path)
	root := strings.TrimSpace(p.Root)
	if (op == "stat" || op == "read") && targetPath == "" {
		return sftpRequest{}, fmt.Errorf("sftp_path_required: path is required for op=%s", op)
	}
	if root != "" {
		if hasDotDotSegment(root) {
			return sftpRequest{}, errors.New("sftp_path_traversal_blocked: root must not contain '..' segments")
		}
		if hasDotDotSegment(targetPath) {
			return sftpRequest{}, errors.New("sftp_path_traversal_blocked: path must not contain '..' segments when root is set")
		}
	}
	if p.MaxBytes < 0 {
		return sftpRequest{}, errors.New("sftp_max_bytes_invalid: max_bytes must not be negative")
	}
	if p.MaxBytes > sftpMaxReadBytes {
		return sftpRequest{}, fmt.Errorf("sftp_max_bytes_exceeded: max_bytes %d exceeds maximum %d bytes", p.MaxBytes, sftpMaxReadBytes)
	}
	maxBytes := p.MaxBytes
	if maxBytes == 0 {
		maxBytes = sftpDefaultReadBytes
	}
	if p.TimeoutSeconds < 0 {
		return sftpRequest{}, errors.New("sftp_invalid_timeout: timeout_seconds must not be negative")
	}
	timeout := sftpDefaultTimeout
	if p.TimeoutSeconds > 0 {
		timeout = time.Duration(p.TimeoutSeconds) * time.Second
		if timeout > sftpMaxTimeout {
			timeout = sftpMaxTimeout
		}
	}
	return sftpRequest{
		Op:       op,
		Path:     targetPath,
		Root:     root,
		MaxBytes: maxBytes,
		Timeout:  timeout,
	}, nil
}

// parseSSHSFTPParamsFromToolArgs validates client-submitted doops_ssh_sftp
// arguments at Gateway admission before credential materialization or relay.
func parseSSHSFTPParamsFromToolArgs(raw json.RawMessage) (api.SSHSFTPParams, error) {
	var p api.SSHSFTPParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return api.SSHSFTPParams{}, errors.New("invalid SSH SFTP arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return api.SSHSFTPParams{}, errors.New("ssh_auth_handle is gateway-managed")
	}
	if strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return api.SSHSFTPParams{}, errors.New("choose either machine_id or credential_ref, not both")
	}
	if err := validateClientSSHJumpHops(p.JumpHops); err != nil {
		return api.SSHSFTPParams{}, err
	}
	if _, err := validateSSHSFTPRequest(p); err != nil {
		return api.SSHSFTPParams{}, err
	}
	return p, nil
}

func buildSSHSFTPDialSpec(params api.SSHSFTPParams) (sshDialSpec, error) {
	spec, _, err := buildSSHDialSpec(api.SSHParams{
		SessionID:         params.SessionID,
		Options:           params.Options,
		Host:              params.Host,
		Port:              params.Port,
		Username:          params.Username,
		ConnectTimeoutSec: params.ConnectTimeoutSec,
		SSHStrictHostKey:  params.StrictHostKey,
		SSHKnownHostsFile: params.KnownHostsFile,
		SSHProxyJump:      params.ProxyJump,
		SSHHostKeyMode:    params.HostKeyMode,
		SSHJumpHops:       params.JumpHops,
	})
	return spec, err
}

// --- Pure-Go RFC draft-02 SFTP v3 Wire Client ---

type sftpClient struct {
	w      io.WriteCloser
	r      io.Reader
	nextID uint32
}

type sftpRawNameEntry struct {
	Filename string
	Longname string
	Attrs    sftpAttrs
}

func newSFTPClient(sess *ssh.Session) (*sftpClient, error) {
	stdin, err := sess.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("sftp_stdin_pipe: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("sftp_stdout_pipe: %w", err)
	}
	if err := sess.RequestSubsystem("sftp"); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("sftp_subsystem_failed: %w", err)
	}
	c := &sftpClient{w: stdin, r: stdout}
	if err := c.handshake(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	return c, nil
}

func (c *sftpClient) Close() error {
	if c == nil || c.w == nil {
		return nil
	}
	return c.w.Close()
}

func (c *sftpClient) allocID() uint32 {
	c.nextID++
	return c.nextID
}

func (c *sftpClient) writePacket(pktType byte, payload []byte) error {
	pktLen := uint32(1 + len(payload))
	frame := make([]byte, 4+1+len(payload))
	binary.BigEndian.PutUint32(frame[0:4], pktLen)
	frame[4] = pktType
	copy(frame[5:], payload)
	_, err := c.w.Write(frame)
	return err
}

func (c *sftpClient) readPacket() (byte, []byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return 0, nil, fmt.Errorf("sftp_transport_read: %w", err)
	}
	pktLen := binary.BigEndian.Uint32(hdr[:])
	if pktLen < 1 || pktLen > sftpMaxPacketSize {
		return 0, nil, fmt.Errorf("sftp_protocol_error: invalid packet length %d", pktLen)
	}
	buf := make([]byte, pktLen)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		return 0, nil, fmt.Errorf("sftp_transport_read: %w", err)
	}
	return buf[0], buf[1:], nil
}

func (c *sftpClient) handshake() error {
	var body [4]byte
	binary.BigEndian.PutUint32(body[:], sftpProtocolVersion)
	if err := c.writePacket(sshFXPInit, body[:]); err != nil {
		return fmt.Errorf("sftp_init_write: %w", err)
	}
	pktType, payload, err := c.readPacket()
	if err != nil {
		return err
	}
	if pktType != sshFXPVersion || len(payload) < 4 {
		return fmt.Errorf("sftp_protocol_error: expected SSH_FXP_VERSION, got type=%d", pktType)
	}
	ver := binary.BigEndian.Uint32(payload[0:4])
	if ver < 1 {
		return fmt.Errorf("sftp_protocol_error: invalid SFTP server version %d", ver)
	}
	return nil
}

func (c *sftpClient) expectResponse(wantID uint32) (byte, []byte, error) {
	pktType, payload, err := c.readPacket()
	if err != nil {
		return 0, nil, err
	}
	if len(payload) < 4 {
		return 0, nil, fmt.Errorf("sftp_protocol_error: packet type=%d too short", pktType)
	}
	gotID := binary.BigEndian.Uint32(payload[0:4])
	if gotID != wantID {
		return 0, nil, fmt.Errorf("sftp_protocol_error: mismatched request id want=%d got=%d", wantID, gotID)
	}
	return pktType, payload[4:], nil
}

func (c *sftpClient) realpath(p string) (string, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.string(p)
	if err := c.writePacket(sshFXPRealpath, b.bytes()); err != nil {
		return "", fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return "", err
	}
	if pktType == sshFXPStatus {
		return "", decodeSFTPStatus(body)
	}
	if pktType != sshFXPName {
		return "", fmt.Errorf("sftp_protocol_error: realpath unexpected packet type=%d", pktType)
	}
	entries, err := decodeSFTPNames(body)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 || entries[0].Filename == "" {
		return "", errors.New("sftp_protocol_error: empty realpath response")
	}
	return entries[0].Filename, nil
}

func (c *sftpClient) lstat(p string) (sftpAttrs, error) {
	return c.statOp(sshFXPLstat, p)
}

func (c *sftpClient) stat(p string) (sftpAttrs, error) {
	return c.statOp(sshFXPStat, p)
}

func (c *sftpClient) statOp(pkt byte, p string) (sftpAttrs, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.string(p)
	if err := c.writePacket(pkt, b.bytes()); err != nil {
		return sftpAttrs{}, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return sftpAttrs{}, err
	}
	if pktType == sshFXPStatus {
		return sftpAttrs{}, decodeSFTPStatus(body)
	}
	if pktType != sshFXPAttrs {
		return sftpAttrs{}, fmt.Errorf("sftp_protocol_error: stat unexpected packet type=%d", pktType)
	}
	rd := &sftpReader{buf: body}
	attrs, err := rd.attrs()
	if err != nil {
		return sftpAttrs{}, err
	}
	return attrs, nil
}

func (c *sftpClient) openDir(p string) ([]byte, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.string(p)
	if err := c.writePacket(sshFXPOpendir, b.bytes()); err != nil {
		return nil, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, err
	}
	if pktType == sshFXPStatus {
		return nil, decodeSFTPStatus(body)
	}
	if pktType != sshFXPHandle {
		return nil, fmt.Errorf("sftp_protocol_error: opendir unexpected packet type=%d", pktType)
	}
	rd := &sftpReader{buf: body}
	return rd.bytes()
}

func (c *sftpClient) readDir(handle []byte) ([]sftpRawNameEntry, bool, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.rawBytes(handle)
	if err := c.writePacket(sshFXPReaddir, b.bytes()); err != nil {
		return nil, false, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, false, err
	}
	if pktType == sshFXPStatus {
		stErr := decodeSFTPStatus(body)
		if se, ok := stErr.(*sftpStatusError); ok && se.Code == sshFXEOF {
			return nil, true, nil
		}
		return nil, false, stErr
	}
	if pktType != sshFXPName {
		return nil, false, fmt.Errorf("sftp_protocol_error: readdir unexpected packet type=%d", pktType)
	}
	entries, err := decodeSFTPNames(body)
	if err != nil {
		return nil, false, err
	}
	return entries, false, nil
}

func (c *sftpClient) openReadOnly(p string) ([]byte, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.string(p)
	b.uint32(sshFXFRead) // Strictly read-only pflags
	b.uint32(0)          // Empty ATTRS (flags=0)
	if err := c.writePacket(sshFXPOpen, b.bytes()); err != nil {
		return nil, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, err
	}
	if pktType == sshFXPStatus {
		return nil, decodeSFTPStatus(body)
	}
	if pktType != sshFXPHandle {
		return nil, fmt.Errorf("sftp_protocol_error: open unexpected packet type=%d", pktType)
	}
	rd := &sftpReader{buf: body}
	return rd.bytes()
}

func (c *sftpClient) readAt(handle []byte, offset uint64, length uint32) ([]byte, bool, error) {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.rawBytes(handle)
	b.uint64(offset)
	b.uint32(length)
	if err := c.writePacket(sshFXPRead, b.bytes()); err != nil {
		return nil, false, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, false, err
	}
	if pktType == sshFXPStatus {
		stErr := decodeSFTPStatus(body)
		if se, ok := stErr.(*sftpStatusError); ok && se.Code == sshFXEOF {
			return nil, true, nil
		}
		return nil, false, stErr
	}
	if pktType != sshFXPData {
		return nil, false, fmt.Errorf("sftp_protocol_error: read unexpected packet type=%d", pktType)
	}
	rd := &sftpReader{buf: body}
	data, err := rd.bytes()
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}

func (c *sftpClient) closeHandle(handle []byte) error {
	id := c.allocID()
	var b sftpBuf
	b.uint32(id)
	b.rawBytes(handle)
	if err := c.writePacket(sshFXPClose, b.bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != sshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: close unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && se.Code == sshFXOk {
		return nil
	}
	return stErr
}

// --- Binary Encoding / Decoding Helpers ---

type sftpBuf struct {
	data []byte
}

func (b *sftpBuf) uint32(v uint32) {
	b.data = binary.BigEndian.AppendUint32(b.data, v)
}

func (b *sftpBuf) uint64(v uint64) {
	b.data = binary.BigEndian.AppendUint64(b.data, v)
}

func (b *sftpBuf) rawBytes(p []byte) {
	b.uint32(uint32(len(p)))
	b.data = append(b.data, p...)
}

func (b *sftpBuf) string(s string) {
	b.uint32(uint32(len(s)))
	b.data = append(b.data, s...)
}

func (b *sftpBuf) bytes() []byte {
	return b.data
}

type sftpReader struct {
	buf []byte
}

func (r *sftpReader) uint32() (uint32, error) {
	if len(r.buf) < 4 {
		return 0, errors.New("sftp_protocol_error: unexpected EOF reading uint32")
	}
	v := binary.BigEndian.Uint32(r.buf[:4])
	r.buf = r.buf[4:]
	return v, nil
}

func (r *sftpReader) uint64() (uint64, error) {
	if len(r.buf) < 8 {
		return 0, errors.New("sftp_protocol_error: unexpected EOF reading uint64")
	}
	v := binary.BigEndian.Uint64(r.buf[:8])
	r.buf = r.buf[8:]
	return v, nil
}

func (r *sftpReader) bytes() ([]byte, error) {
	n, err := r.uint32()
	if err != nil {
		return nil, err
	}
	if uint64(n) > uint64(len(r.buf)) {
		return nil, errors.New("sftp_protocol_error: length exceeds packet payload")
	}
	out := append([]byte(nil), r.buf[:n]...)
	r.buf = r.buf[n:]
	return out, nil
}

func (r *sftpReader) string() (string, error) {
	b, err := r.bytes()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *sftpReader) attrs() (sftpAttrs, error) {
	flags, err := r.uint32()
	if err != nil {
		return sftpAttrs{}, err
	}
	a := sftpAttrs{Flags: flags}
	if flags&sshFileXferAttrSize != 0 {
		if a.Size, err = r.uint64(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&sshFileXferAttrUIDGID != 0 {
		if a.UID, err = r.uint32(); err != nil {
			return sftpAttrs{}, err
		}
		if a.GID, err = r.uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&sshFileXferAttrPermissions != 0 {
		if a.Permissions, err = r.uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&sshFileXferAttrACModTime != 0 {
		if a.Atime, err = r.uint32(); err != nil {
			return sftpAttrs{}, err
		}
		if a.Mtime, err = r.uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&sshFileXferAttrExtended != 0 {
		extCount, err := r.uint32()
		if err != nil {
			return sftpAttrs{}, err
		}
		if extCount > 1024 {
			return sftpAttrs{}, errors.New("sftp_protocol_error: excessive extended attributes")
		}
		for i := uint32(0); i < extCount; i++ {
			if _, err = r.bytes(); err != nil {
				return sftpAttrs{}, err
			}
			if _, err = r.bytes(); err != nil {
				return sftpAttrs{}, err
			}
		}
	}
	return a, nil
}

func decodeSFTPStatus(body []byte) error {
	rd := &sftpReader{buf: body}
	code, err := rd.uint32()
	if err != nil {
		return err
	}
	var msg string
	if len(rd.buf) >= 4 {
		msg, _ = rd.string()
	}
	return &sftpStatusError{Code: code, Message: strings.TrimSpace(msg)}
}

func decodeSFTPNames(body []byte) ([]sftpRawNameEntry, error) {
	rd := &sftpReader{buf: body}
	count, err := rd.uint32()
	if err != nil {
		return nil, err
	}
	if count > 100000 {
		return nil, errors.New("sftp_protocol_error: excessive name entry count")
	}
	entries := make([]sftpRawNameEntry, 0, min(count, 512))
	for i := uint32(0); i < count; i++ {
		filename, err := rd.string()
		if err != nil {
			return nil, err
		}
		longname, err := rd.string()
		if err != nil {
			return nil, err
		}
		attrs, err := rd.attrs()
		if err != nil {
			return nil, err
		}
		entries = append(entries, sftpRawNameEntry{
			Filename: filename,
			Longname: longname,
			Attrs:    attrs,
		})
	}
	return entries, nil
}

// --- High-Level Read-Only SFTP Execution ---

func runSSHSFTP(ctx context.Context, spec sshDialSpec, params api.SSHSFTPParams) (*SSHSFTPResult, error) {
	req, err := validateSSHSFTPRequest(params)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	pool := resolveSSHPool(spec)
	_, sess, _, release, err := pool.OpenSession(opCtx, spec)
	if err != nil {
		return nil, err
	}
	transportHealthy := false
	defer func() {
		_ = sess.Close()
		release(transportHealthy)
	}()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-opCtx.Done():
			_ = sess.Close()
		case <-done:
		}
	}()

	client, err := newSFTPClient(sess)
	if err != nil {
		if opCtx.Err() != nil {
			return nil, opCtx.Err()
		}
		return nil, err
	}
	defer client.Close()

	var res *SSHSFTPResult
	switch req.Op {
	case "list":
		res, err = executeSFTPList(client, req)
	case "stat":
		res, err = executeSFTPStat(client, req)
	case "read":
		res, err = executeSFTPRead(client, req)
	default:
		return nil, fmt.Errorf("sftp_unsupported_op: %s", req.Op)
	}
	if opCtx.Err() != nil {
		return nil, opCtx.Err()
	}
	if err != nil {
		// Application/status/policy errors leave the SSH transport healthy.
		if isSFTPLogicalError(err) {
			transportHealthy = true
		}
		return nil, err
	}
	transportHealthy = true
	return res, nil
}

func isSFTPLogicalError(err error) bool {
	if err == nil {
		return true
	}
	var statusErr *sftpStatusError
	if errors.As(err, &statusErr) {
		return statusErr.Code != sshFXNoConnection && statusErr.Code != sshFXConnectionLost
	}
	msg := err.Error()
	return strings.HasPrefix(msg, "sftp_symlink_blocked") ||
		strings.HasPrefix(msg, "sftp_path_traversal_blocked") ||
		strings.HasPrefix(msg, "sftp_is_directory") ||
		strings.HasPrefix(msg, "sftp_not_directory") ||
		strings.HasPrefix(msg, "sftp_unsupported_op")
}

func resolveSFTPTarget(client *sftpClient, req sftpRequest) (targetPath string, resolvedRoot string, err error) {
	if req.Root != "" {
		resolvedRoot, err = client.realpath(req.Root)
		if err != nil {
			return "", "", err
		}
		resolvedRoot = posixpath.Clean(resolvedRoot)
		var candidate string
		if req.Path == "" {
			candidate = resolvedRoot
		} else if strings.HasPrefix(req.Path, "/") {
			candidate = posixpath.Clean(req.Path)
		} else {
			candidate = posixpath.Clean(posixpath.Join(resolvedRoot, req.Path))
		}
		if !sftpPathWithinRoot(resolvedRoot, candidate) {
			return "", resolvedRoot, fmt.Errorf("sftp_path_traversal_blocked: path %q escapes root %q", req.Path, resolvedRoot)
		}
		return candidate, resolvedRoot, nil
	}
	if req.Path == "" {
		resolved, err := client.realpath(".")
		if err != nil {
			return "", "", err
		}
		return posixpath.Clean(resolved), "", nil
	}
	return req.Path, "", nil
}

func executeSFTPList(client *sftpClient, req sftpRequest) (*SSHSFTPResult, error) {
	target, resolvedRoot, err := resolveSFTPTarget(client, req)
	if err != nil {
		return nil, err
	}
	if target != "." {
		attrs, err := client.lstat(target)
		if err != nil {
			return nil, err
		}
		if attrs.isSymlink() {
			return nil, fmt.Errorf("sftp_symlink_blocked: refusing to traverse symlink directory %q", target)
		}
		if attrs.Flags&sshFileXferAttrPermissions != 0 && !attrs.isDir() {
			return nil, fmt.Errorf("sftp_not_directory: %q is not a directory", target)
		}
	}
	realTarget, err := client.realpath(target)
	if err != nil {
		return nil, err
	}
	realTarget = posixpath.Clean(realTarget)
	if resolvedRoot != "" && !sftpPathWithinRoot(resolvedRoot, realTarget) {
		return nil, fmt.Errorf("sftp_path_traversal_blocked: resolved path %q escapes root %q", realTarget, resolvedRoot)
	}

	handle, err := client.openDir(realTarget)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.closeHandle(handle) }()

	entries := make([]SSHSFTPEntry, 0, 64)
	truncated := false
	for {
		batch, eof, err := client.readDir(handle)
		if err != nil {
			return nil, err
		}
		if eof || len(batch) == 0 {
			break
		}
		for _, item := range batch {
			if item.Filename == "." || item.Filename == ".." || item.Filename == "" {
				continue
			}
			fullPath := posixpath.Join(realTarget, item.Filename)
			entries = append(entries, item.Attrs.toEntry(item.Filename, fullPath))
			if len(entries) >= sftpMaxScanEntries {
				truncated = true
				break
			}
		}
		if truncated {
			break
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	if len(entries) > sftpMaxListEntries {
		entries = entries[:sftpMaxListEntries]
		truncated = true
	}

	return &SSHSFTPResult{
		Op:        "list",
		Path:      realTarget,
		Root:      resolvedRoot,
		Entries:   entries,
		Truncated: truncated,
	}, nil
}

func executeSFTPStat(client *sftpClient, req sftpRequest) (*SSHSFTPResult, error) {
	target, resolvedRoot, err := resolveSFTPTarget(client, req)
	if err != nil {
		return nil, err
	}
	if resolvedRoot != "" {
		parent := posixpath.Dir(target)
		if parent != "." && parent != "" {
			realParent, pErr := client.realpath(parent)
			if pErr != nil {
				return nil, pErr
			}
			if !sftpPathWithinRoot(resolvedRoot, posixpath.Clean(realParent)) {
				return nil, fmt.Errorf("sftp_path_traversal_blocked: parent %q escapes root %q", realParent, resolvedRoot)
			}
		}
	}
	attrs, err := client.lstat(target)
	if err != nil {
		return nil, err
	}
	entry := attrs.toEntry(posixpath.Base(target), target)
	return &SSHSFTPResult{
		Op:    "stat",
		Path:  target,
		Root:  resolvedRoot,
		Entry: &entry,
		Size:  entry.Size,
	}, nil
}

func executeSFTPRead(client *sftpClient, req sftpRequest) (*SSHSFTPResult, error) {
	target, resolvedRoot, err := resolveSFTPTarget(client, req)
	if err != nil {
		return nil, err
	}

	// Never follow symlinks when reading files: LSTAT strictly before OPEN.
	attrs, err := client.lstat(target)
	if err != nil {
		return nil, err
	}
	if attrs.isSymlink() {
		return nil, fmt.Errorf("sftp_symlink_blocked: refusing to follow symlink %q", target)
	}
	if attrs.isDir() {
		return nil, fmt.Errorf("sftp_is_directory: cannot read directory %q", target)
	}

	// Canonicalize non-symlink target to block symlinked ancestor directory escapes.
	realTarget, err := client.realpath(target)
	if err != nil {
		return nil, err
	}
	realTarget = posixpath.Clean(realTarget)
	if resolvedRoot != "" && !sftpPathWithinRoot(resolvedRoot, realTarget) {
		return nil, fmt.Errorf("sftp_path_traversal_blocked: resolved path %q escapes root %q", realTarget, resolvedRoot)
	}

	handle, err := client.openReadOnly(realTarget)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.closeHandle(handle) }()

	limit := req.MaxBytes
	buf := make([]byte, 0, min(limit, int(attrs.Size)+1))
	var offset uint64
	truncated := false

	// Read up to limit+1 bytes so truncation is detected accurately even when
	// LSTAT size is stale or unavailable.
	for len(buf) <= limit {
		remain := (limit + 1) - len(buf)
		chunkLen := uint32(min(remain, sftpReadChunkSize))
		chunk, eof, err := client.readAt(handle, offset, chunkLen)
		if err != nil {
			return nil, err
		}
		if eof || len(chunk) == 0 {
			break
		}
		buf = append(buf, chunk...)
		offset += uint64(len(chunk))
		if len(buf) > limit {
			buf = buf[:limit]
			truncated = true
			break
		}
	}

	res := &SSHSFTPResult{
		Op:            "read",
		Path:          realTarget,
		Root:          resolvedRoot,
		ContentBase64: base64.StdEncoding.EncodeToString(buf),
		BytesRead:     len(buf),
		Size:          attrs.Size,
		Truncated:     truncated,
	}
	if len(buf) <= sftpMaxTextBytes && utf8.Valid(buf) {
		res.Text = string(buf)
		res.IsUTF8 = true
	}
	return res, nil
}
