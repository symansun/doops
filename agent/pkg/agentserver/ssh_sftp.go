package agentserver

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/protocol/api"
	"golang.org/x/crypto/ssh"
	"io"
	posixpath "path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	SftpProtocolVersion = 3
	SshFXPInit          = 1
	SshFXPVersion       = 2
	SshFXPOpen          = 3
	SshFXPClose         = 4
	SshFXPRead          = 5
	SshFXPLstat         = 7
	SshFXPOpendir       = 11
	SshFXPReaddir       = 12
	SshFXPRealpath      = 16
	SshFXPStatus        = 101
	SshFXPHandle        = 102
	SshFXPData          = 103
	SshFXPName          = 104
	SshFXPAttrs         = 105
	// Read-only open flag (no write/create/truncate flags are ever sent).
	SshFXFRead                 = 0x00000001
	SshFileXferAttrSize        = 0x00000001
	SshFileXferAttrUIDGID      = 0x00000002
	SshFileXferAttrPermissions = 0x00000004
	SshFileXferAttrACModTime   = 0x00000008
	sshFileXferAttrExtended    = 0x80000000
	SshFXOk                    = 0
	SshFXEOF                   = 1
	SshFXNoSuchFile            = 2
	SshFXPermissionDenied      = 3
	sshFXNoConnection          = 6
	sshFXConnectionLost        = 7
	SshFXOpUnsupported         = 8
	SftpModeTypeMask           = 0o170000
	SftpModeDir                = 0o040000
	SftpModeRegular            = 0o100000
	SftpModeSymlink            = 0o120000
	SftpMaxPacketSize          = 8 << 20
	sftpReadChunkSize          = 32 << 10
	SftpMaxListEntries         = 500
	sftpMaxScanEntries         = 5000
	sftpDefaultReadBytes       = 256 << 10
	sftpMaxReadBytes           = 4 << 20
	sftpMaxTextBytes           = 512 << 10
	sftpDefaultTimeout         = 15 * time.Second
	sftpMaxTimeout             = 60 * time.Second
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
	if a.Flags&SshFileXferAttrPermissions == 0 {
		return 0
	}
	return a.Permissions & SftpModeTypeMask
}

func (a sftpAttrs) isDir() bool { return a.fileType() == SftpModeDir }

func (a sftpAttrs) isSymlink() bool { return a.fileType() == SftpModeSymlink }

func (a sftpAttrs) isRegular() bool { return a.fileType() == SftpModeRegular }

func (a sftpAttrs) modeString() string {
	if a.Flags&SshFileXferAttrPermissions == 0 {
		return ""
	}
	var buf [10]byte
	switch a.fileType() {
	case SftpModeDir:
		buf[0] = 'd'
	case SftpModeSymlink:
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
	if a.Flags&SshFileXferAttrPermissions == 0 {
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
	if a.Flags&SshFileXferAttrUIDGID != 0 {
		entry.UID = a.UID
		entry.GID = a.GID
	}
	if a.Flags&SshFileXferAttrACModTime != 0 && a.Mtime > 0 {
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
	case SshFXNoSuchFile:
		if e.Message != "" {
			return "sftp_no_such_file: " + e.Message
		}
		return "sftp_no_such_file"
	case SshFXPermissionDenied:
		if e.Message != "" {
			return "sftp_permission_denied: " + e.Message
		}
		return "sftp_permission_denied"
	case SshFXOpUnsupported:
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

func ValidateSSHSFTPRequest(p api.SSHSFTPParams) (sftpRequest, error) {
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

func buildSSHSFTPDialSpec(params api.SSHSFTPParams) (SshDialSpec, error) {
	spec, _, err := BuildSSHDialSpec(api.SSHParams{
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
	if pktLen < 1 || pktLen > SftpMaxPacketSize {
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
	binary.BigEndian.PutUint32(body[:], SftpProtocolVersion)
	if err := c.writePacket(SshFXPInit, body[:]); err != nil {
		return fmt.Errorf("sftp_init_write: %w", err)
	}
	pktType, payload, err := c.readPacket()
	if err != nil {
		return err
	}
	if pktType != SshFXPVersion || len(payload) < 4 {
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
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	if err := c.writePacket(SshFXPRealpath, b.Bytes()); err != nil {
		return "", fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return "", err
	}
	if pktType == SshFXPStatus {
		return "", decodeSFTPStatus(body)
	}
	if pktType != SshFXPName {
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
	return c.statOp(SshFXPLstat, p)
}

func (c *sftpClient) statOp(pkt byte, p string) (sftpAttrs, error) {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	if err := c.writePacket(pkt, b.Bytes()); err != nil {
		return sftpAttrs{}, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return sftpAttrs{}, err
	}
	if pktType == SshFXPStatus {
		return sftpAttrs{}, decodeSFTPStatus(body)
	}
	if pktType != SshFXPAttrs {
		return sftpAttrs{}, fmt.Errorf("sftp_protocol_error: stat unexpected packet type=%d", pktType)
	}
	rd := &SftpReader{Buf: body}
	attrs, err := rd.Attrs()
	if err != nil {
		return sftpAttrs{}, err
	}
	return attrs, nil
}

func (c *sftpClient) openDir(p string) ([]byte, error) {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	if err := c.writePacket(SshFXPOpendir, b.Bytes()); err != nil {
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
		return nil, fmt.Errorf("sftp_protocol_error: opendir unexpected packet type=%d", pktType)
	}
	rd := &SftpReader{Buf: body}
	return rd.Bytes()
}

func (c *sftpClient) readDir(handle []byte) ([]sftpRawNameEntry, bool, error) {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.RawBytes(handle)
	if err := c.writePacket(SshFXPReaddir, b.Bytes()); err != nil {
		return nil, false, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, false, err
	}
	if pktType == SshFXPStatus {
		stErr := decodeSFTPStatus(body)
		if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXEOF {
			return nil, true, nil
		}
		return nil, false, stErr
	}
	if pktType != SshFXPName {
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
	var b SftpBuf
	b.Uint32(id)
	b.String(p)
	b.Uint32(SshFXFRead) // Strictly read-only pflags
	b.Uint32(0)          // Empty ATTRS (flags=0)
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
		return nil, fmt.Errorf("sftp_protocol_error: open unexpected packet type=%d", pktType)
	}
	rd := &SftpReader{Buf: body}
	return rd.Bytes()
}

func (c *sftpClient) readAt(handle []byte, offset uint64, length uint32) ([]byte, bool, error) {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.RawBytes(handle)
	b.Uint64(offset)
	b.Uint32(length)
	if err := c.writePacket(SshFXPRead, b.Bytes()); err != nil {
		return nil, false, fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return nil, false, err
	}
	if pktType == SshFXPStatus {
		stErr := decodeSFTPStatus(body)
		if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXEOF {
			return nil, true, nil
		}
		return nil, false, stErr
	}
	if pktType != SshFXPData {
		return nil, false, fmt.Errorf("sftp_protocol_error: read unexpected packet type=%d", pktType)
	}
	rd := &SftpReader{Buf: body}
	data, err := rd.Bytes()
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}

func (c *sftpClient) closeHandle(handle []byte) error {
	id := c.allocID()
	var b SftpBuf
	b.Uint32(id)
	b.RawBytes(handle)
	if err := c.writePacket(SshFXPClose, b.Bytes()); err != nil {
		return fmt.Errorf("sftp_transport_write: %w", err)
	}
	pktType, body, err := c.expectResponse(id)
	if err != nil {
		return err
	}
	if pktType != SshFXPStatus {
		return fmt.Errorf("sftp_protocol_error: close unexpected packet type=%d", pktType)
	}
	stErr := decodeSFTPStatus(body)
	if se, ok := stErr.(*sftpStatusError); ok && se.Code == SshFXOk {
		return nil
	}
	return stErr
}

type SftpBuf struct {
	data []byte
}

func (b *SftpBuf) Uint32(v uint32) {
	b.data = binary.BigEndian.AppendUint32(b.data, v)
}

func (b *SftpBuf) Uint64(v uint64) {
	b.data = binary.BigEndian.AppendUint64(b.data, v)
}

func (b *SftpBuf) RawBytes(p []byte) {
	b.Uint32(uint32(len(p)))
	b.data = append(b.data, p...)
}

func (b *SftpBuf) String(s string) {
	b.Uint32(uint32(len(s)))
	b.data = append(b.data, s...)
}

func (b *SftpBuf) Bytes() []byte {
	return b.data
}

type SftpReader struct {
	Buf []byte `json:"-" yaml:"-"`
}

func (r *SftpReader) Uint32() (uint32, error) {
	if len(r.Buf) < 4 {
		return 0, errors.New("sftp_protocol_error: unexpected EOF reading uint32")
	}
	v := binary.BigEndian.Uint32(r.Buf[:4])
	r.Buf = r.Buf[4:]
	return v, nil
}

func (r *SftpReader) Uint64() (uint64, error) {
	if len(r.Buf) < 8 {
		return 0, errors.New("sftp_protocol_error: unexpected EOF reading uint64")
	}
	v := binary.BigEndian.Uint64(r.Buf[:8])
	r.Buf = r.Buf[8:]
	return v, nil
}

func (r *SftpReader) Bytes() ([]byte, error) {
	n, err := r.Uint32()
	if err != nil {
		return nil, err
	}
	if uint64(n) > uint64(len(r.Buf)) {
		return nil, errors.New("sftp_protocol_error: length exceeds packet payload")
	}
	out := append([]byte(nil), r.Buf[:n]...)
	r.Buf = r.Buf[n:]
	return out, nil
}

func (r *SftpReader) String() (string, error) {
	b, err := r.Bytes()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *SftpReader) Attrs() (sftpAttrs, error) {
	flags, err := r.Uint32()
	if err != nil {
		return sftpAttrs{}, err
	}
	a := sftpAttrs{Flags: flags}
	if flags&SshFileXferAttrSize != 0 {
		if a.Size, err = r.Uint64(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&SshFileXferAttrUIDGID != 0 {
		if a.UID, err = r.Uint32(); err != nil {
			return sftpAttrs{}, err
		}
		if a.GID, err = r.Uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&SshFileXferAttrPermissions != 0 {
		if a.Permissions, err = r.Uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&SshFileXferAttrACModTime != 0 {
		if a.Atime, err = r.Uint32(); err != nil {
			return sftpAttrs{}, err
		}
		if a.Mtime, err = r.Uint32(); err != nil {
			return sftpAttrs{}, err
		}
	}
	if flags&sshFileXferAttrExtended != 0 {
		extCount, err := r.Uint32()
		if err != nil {
			return sftpAttrs{}, err
		}
		if extCount > 1024 {
			return sftpAttrs{}, errors.New("sftp_protocol_error: excessive extended attributes")
		}
		for i := uint32(0); i < extCount; i++ {
			if _, err = r.Bytes(); err != nil {
				return sftpAttrs{}, err
			}
			if _, err = r.Bytes(); err != nil {
				return sftpAttrs{}, err
			}
		}
	}
	return a, nil
}

func decodeSFTPStatus(body []byte) error {
	rd := &SftpReader{Buf: body}
	code, err := rd.Uint32()
	if err != nil {
		return err
	}
	var msg string
	if len(rd.Buf) >= 4 {
		msg, _ = rd.String()
	}
	return &sftpStatusError{Code: code, Message: strings.TrimSpace(msg)}
}

func decodeSFTPNames(body []byte) ([]sftpRawNameEntry, error) {
	rd := &SftpReader{Buf: body}
	count, err := rd.Uint32()
	if err != nil {
		return nil, err
	}
	if count > 100000 {
		return nil, errors.New("sftp_protocol_error: excessive name entry count")
	}
	entries := make([]sftpRawNameEntry, 0, min(count, 512))
	for i := uint32(0); i < count; i++ {
		filename, err := rd.String()
		if err != nil {
			return nil, err
		}
		longname, err := rd.String()
		if err != nil {
			return nil, err
		}
		attrs, err := rd.Attrs()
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

func RunSSHSFTP(ctx context.Context, spec SshDialSpec, params api.SSHSFTPParams) (*SSHSFTPResult, error) {
	req, err := ValidateSSHSFTPRequest(params)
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
		if attrs.Flags&SshFileXferAttrPermissions != 0 && !attrs.isDir() {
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
	if len(entries) > SftpMaxListEntries {
		entries = entries[:SftpMaxListEntries]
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
