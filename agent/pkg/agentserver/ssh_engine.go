package agentserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/protocol/protocol"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const defaultSSHConnectTimeout = 15 * time.Second

type SshDialSpec struct {
	Host            string
	Port            int
	Username        string
	Password        string
	PrivateKeyPEM   []byte
	Passphrase      []byte
	IdentityFiles   []string
	IdentityNone    bool
	ProxyJump       string
	Network         string // "tcp", "tcp4", "tcp6"
	BatchMode       bool
	ConnectTimeout  time.Duration
	StrictHostKey   string // "", "no", "accept-new", "yes"
	KnownHostsFile  string
	HostKeyMode     string
	JumpHops        []SshJumpHopSpec
	RedactionValues []string
	SessionID       string
	Cluster         string
	Instance        string
	CredentialID    string
	VersionID       string
	Sudo            bool
	SudoUser        string
	SudoPassword    string
	RawOutput       bool
	Stdin           string
	StageFiles      []sshStagedFileSpec
	StageDir        string
	StageSubdir     string
	StageEntrypoint string
	StageCleanup    bool
	Pool            *sshConnPool
}

type SshJumpHopSpec struct {
	Host, Username, Password                   string
	Port                                       int
	PrivateKeyPEM, Passphrase                  []byte
	AuthHandle                                 string
	CredentialID, VersionID                    string
	StrictHostKey, KnownHostsFile, HostKeyMode string
	ConnectTimeout                             time.Duration
}

type sshConnection struct {
	client     *ssh.Client
	Jumps      []*ssh.Client `json:"-" yaml:"-"`
	keepAlives []*sshKeepAliveHandle
}

func (c *sshConnection) Close() error {
	if c == nil {
		return nil
	}
	for _, ka := range c.keepAlives {
		ka.Stop()
	}
	var firstErr error
	if c.client != nil {
		if err := c.client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for i := len(c.Jumps) - 1; i >= 0; i-- {
		if c.Jumps[i] != nil {
			if err := c.Jumps[i].Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type consumedSSHAuth struct {
	Username     string
	Password     string
	SudoPassword string
	PrivateKey   []byte
	Passphrase   []byte
	CredentialID string
	VersionID    string
}

func (a *consumedSSHAuth) Wipe() {
	if a == nil {
		return
	}
	clear(a.PrivateKey)
	clear(a.Passphrase)
	a.Password = ""
	a.SudoPassword = ""
	a.PrivateKey = nil
	a.Passphrase = nil
}

// consumeSSHAuthHandle reads the Gateway-materialized runtime-opaque credential
// file once and immediately shreds and removes it from disk before dialing.
func consumeSSHAuthHandle(handle string) (*consumedSSHAuth, error) {
	kv, credID, versionID, err := readRuntimeOpaqueKV(handle)
	if err != nil {
		return nil, err
	}
	out := &consumedSSHAuth{
		Username:     strings.TrimSpace(lookupOpaqueKV(kv, "username", "SSH_USER", "USER")),
		Password:     lookupOpaqueKV(kv, "password", "SSH_PASS", "PASS"),
		SudoPassword: lookupOpaqueKV(kv, "sudo_password", "SUDO_PASS", "SUDO_PASSWORD"),
		CredentialID: credID,
		VersionID:    versionID,
	}
	if pk := lookupOpaqueKV(kv, "private_key", "SSH_PRIVATE_KEY", "PRIVATE_KEY"); pk != "" {
		out.PrivateKey = []byte(pk)
	}
	if pp := lookupOpaqueKV(kv, "passphrase", "SSH_PASSPHRASE"); pp != "" {
		out.Passphrase = []byte(pp)
	}
	if out.Password == "" && len(out.PrivateKey) == 0 {
		out.Wipe()
		return nil, errors.New("ssh_auth_material_missing: credential must contain password/SSH_PASS or private_key")
	}
	return out, nil
}

// consumeSSHJumpHopHandles eagerly consumes and shreds every Gateway-injected
// AuthHandle on spec.JumpHops before connection pooling or dialing so hop
// credential/version IDs enter sshJumpChainDigest, hop secrets are added to
// output redaction, and pool hits never leave unshredded handle files behind.
func consumeSSHJumpHopHandles(spec *SshDialSpec) (func(), error) {
	if spec == nil || len(spec.JumpHops) == 0 {
		return func() {}, nil
	}
	consumed := make([]*consumedSSHAuth, 0, len(spec.JumpHops))
	wipeAll := func() {
		for _, item := range consumed {
			item.Wipe()
		}
		for i := range spec.JumpHops {
			clear(spec.JumpHops[i].PrivateKeyPEM)
			clear(spec.JumpHops[i].Passphrase)
			spec.JumpHops[i].Password = ""
			spec.JumpHops[i].PrivateKeyPEM = nil
			spec.JumpHops[i].Passphrase = nil
		}
	}
	for i := range spec.JumpHops {
		handle := strings.TrimSpace(spec.JumpHops[i].AuthHandle)
		if handle == "" {
			continue
		}
		item, err := consumeSSHAuthHandle(handle)
		if err != nil {
			wipeAll()
			return func() {}, fmt.Errorf("jump_auth_failed hop=%d: %w", i+1, err)
		}
		consumed = append(consumed, item)
		if strings.TrimSpace(spec.JumpHops[i].Username) == "" && item.Username != "" {
			spec.JumpHops[i].Username = item.Username
		}
		spec.JumpHops[i].Password = item.Password
		spec.JumpHops[i].PrivateKeyPEM = item.PrivateKey
		spec.JumpHops[i].Passphrase = item.Passphrase
		spec.JumpHops[i].CredentialID = item.CredentialID
		spec.JumpHops[i].VersionID = item.VersionID
		spec.JumpHops[i].AuthHandle = ""
		if item.Password != "" {
			spec.RedactionValues = append(spec.RedactionValues, item.Password)
		}
	}
	return wipeAll, nil
}

func DialSSH(ctx context.Context, spec SshDialSpec) (*sshConnection, error) {
	host := strings.TrimSpace(spec.Host)
	if host == "" {
		return nil, errors.New("SSH host must not be empty")
	}
	port := spec.Port
	if port <= 0 {
		port = 22
	}
	username := strings.TrimSpace(spec.Username)
	if username == "" {
		if cur, err := user.Current(); err == nil && cur.Username != "" {
			username = cur.Username
		} else {
			username = "root"
		}
	}
	timeout := spec.ConnectTimeout
	if timeout <= 0 {
		timeout = defaultSSHConnectTimeout
	}
	network := spec.Network
	if network == "" {
		network = "tcp"
	}

	if spec.BatchMode && spec.Password != "" {
		return nil, errors.New("BatchMode=yes disables password authentication; remove BatchMode=yes when using --credential or --machine")
	}

	authMethods, agentCloser, err := buildSSHAuthMethods(spec)
	if err != nil {
		return nil, err
	}
	if agentCloser != nil {
		defer agentCloser.Close()
	}

	hostKeyCB, err := buildSSHHostKeyCallback(spec)
	if err != nil {
		return nil, err
	}

	clientCfg := &ssh.ClientConfig{
		User:            username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         timeout,
	}

	keepAliveMode := resolveSSHKeepAliveMode(os.Getenv)

	var jumps []*ssh.Client
	var keepAlives []*sshKeepAliveHandle
	closeJumps := func() {
		for _, ka := range keepAlives {
			ka.Stop()
		}
		for i := len(jumps) - 1; i >= 0; i-- {
			_ = jumps[i].Close()
		}
	}

	dialNet := func(dctx context.Context, addr string) (net.Conn, error) {
		if len(jumps) > 0 {
			return dialViaJumpClient(dctx, jumps[len(jumps)-1], network, addr, timeout)
		}
		d := newSSHNetDialer(timeout, keepAliveMode)
		rawConn, dialErr := d.DialContext(dctx, network, addr)
		if dialErr != nil {
			return nil, dialErr
		}
		_ = applySSHTCPKeepAlive(rawConn, keepAliveMode)
		return rawConn, nil
	}

	if len(spec.JumpHops) > 0 {
		for index := range spec.JumpHops {
			h := spec.JumpHops[index]
			if strings.TrimSpace(h.AuthHandle) != "" {
				consumed, authErr := consumeSSHAuthHandle(h.AuthHandle)
				if authErr != nil {
					closeJumps()
					return nil, fmt.Errorf("jump_auth_failed hop=%d: %w", index+1, authErr)
				}
				if strings.TrimSpace(h.Username) == "" && consumed.Username != "" {
					h.Username = consumed.Username
				}
				h.Password, h.PrivateKeyPEM, h.Passphrase = consumed.Password, consumed.PrivateKey, consumed.Passphrase
				defer consumed.Wipe()
			}
			host := strings.TrimSpace(h.Host)
			if host == "" {
				closeJumps()
				return nil, fmt.Errorf("jump_unreachable hop=%d: host is empty", index+1)
			}
			port := h.Port
			if port <= 0 {
				port = 22
			}
			userName := strings.TrimSpace(h.Username)
			if userName == "" {
				userName = username
			}
			hopTimeout := h.ConnectTimeout
			if hopTimeout <= 0 {
				hopTimeout = timeout
			}
			hopAuth, closer, authErr := buildSSHAuthMethods(SshDialSpec{Password: h.Password, PrivateKeyPEM: h.PrivateKeyPEM, Passphrase: h.Passphrase})
			if authErr != nil {
				closeJumps()
				return nil, fmt.Errorf("jump_auth_failed hop=%d: %w", index+1, authErr)
			}
			if closer != nil {
				defer closer.Close()
			}
			hopCB, cbErr := buildSSHHostKeyCallback(SshDialSpec{StrictHostKey: h.StrictHostKey, KnownHostsFile: h.KnownHostsFile, HostKeyMode: h.HostKeyMode})
			if cbErr != nil {
				closeJumps()
				return nil, fmt.Errorf("jump_auth_failed hop=%d: %w", index+1, cbErr)
			}
			hopAddr := net.JoinHostPort(host, strconv.Itoa(port))
			rawConn, dialErr := dialNet(ctx, hopAddr)
			if dialErr != nil {
				closeJumps()
				return nil, fmt.Errorf("jump_unreachable hop=%d: %w", index+1, dialErr)
			}
			jumpClient, handshakeErr := handshakeSSHClient(ctx, rawConn, hopAddr, &ssh.ClientConfig{User: userName, Auth: hopAuth, HostKeyCallback: hopCB, Timeout: hopTimeout}, hopTimeout)
			if handshakeErr != nil {
				closeJumps()
				return nil, fmt.Errorf("jump_auth_failed hop=%d: %w", index+1, handshakeErr)
			}
			jumps = append(jumps, jumpClient)
			if keepAliveMode == sshKeepAliveSSH {
				keepAlives = append(keepAlives, startSSHKeepAlive(jumpClient, sshKeepAliveOptions{}))
			}
		}
	} else if strings.TrimSpace(spec.ProxyJump) != "" {
		for _, hop := range strings.Split(spec.ProxyJump, ",") {
			hop = strings.TrimSpace(hop)
			if hop == "" {
				continue
			}
			hopUser, hopHost, hopPort := splitSSHTarget(hop, username, 22)
			hopAddr := net.JoinHostPort(hopHost, strconv.Itoa(hopPort))
			rawConn, err := dialNet(ctx, hopAddr)
			if err != nil {
				closeJumps()
				return nil, fmt.Errorf("ssh jump %s: %w", hopAddr, err)
			}
			hopCfg := &ssh.ClientConfig{
				User:            hopUser,
				Auth:            authMethods,
				HostKeyCallback: hostKeyCB,
				Timeout:         timeout,
			}
			jumpClient, err := handshakeSSHClient(ctx, rawConn, hopAddr, hopCfg, timeout)
			if err != nil {
				closeJumps()
				return nil, fmt.Errorf("ssh jump %s: %w", hopAddr, err)
			}
			jumps = append(jumps, jumpClient)
			if keepAliveMode == sshKeepAliveSSH {
				keepAlives = append(keepAlives, startSSHKeepAlive(jumpClient, sshKeepAliveOptions{}))
			}
		}
	}

	targetAddr := net.JoinHostPort(host, strconv.Itoa(port))
	rawConn, err := dialNet(ctx, targetAddr)
	if err != nil {
		closeJumps()
		return nil, fmt.Errorf("ssh connect %s: %w", targetAddr, err)
	}
	client, err := handshakeSSHClient(ctx, rawConn, targetAddr, clientCfg, timeout)
	if err != nil {
		closeJumps()
		return nil, fmt.Errorf("ssh handshake %s: %w", targetAddr, err)
	}
	if keepAliveMode == sshKeepAliveSSH {
		keepAlives = append(keepAlives, startSSHKeepAlive(client, sshKeepAliveOptions{}))
	}
	return &sshConnection{client: client, Jumps: jumps, keepAlives: keepAlives}, nil
}

func dialViaJumpClient(ctx context.Context, jump *ssh.Client, network, addr string, timeout time.Duration) (net.Conn, error) {
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := jump.Dial(network, addr)
		ch <- res{c: c, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("dial %s timed out after %s", addr, timeout)
	}
}

func handshakeSSHClient(ctx context.Context, rawConn net.Conn, addr string, cfg *ssh.ClientConfig, timeout time.Duration) (*ssh.Client, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(timeout))
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = rawConn.Close()
		case <-done:
		}
	}()
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	close(done)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

func buildSSHAuthMethods(spec SshDialSpec) ([]ssh.AuthMethod, io.Closer, error) {
	var methods []ssh.AuthMethod
	var signers []ssh.Signer

	if len(spec.PrivateKeyPEM) > 0 {
		var (
			signer ssh.Signer
			err    error
		)
		if len(spec.Passphrase) > 0 {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(spec.PrivateKeyPEM, spec.Passphrase)
		} else {
			signer, err = ssh.ParsePrivateKey(spec.PrivateKeyPEM)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("parse ssh private key: %w", err)
		}
		signers = append(signers, signer)
	}

	for _, keyPath := range spec.IdentityFiles {
		expanded := expandHomePath(keyPath)
		pemBytes, err := os.ReadFile(expanded)
		if err != nil {
			return nil, nil, fmt.Errorf("read identity file %s: %w", keyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(pemBytes)
		clear(pemBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("parse identity file %s: %w", keyPath, err)
		}
		signers = append(signers, signer)
	}

	if len(signers) > 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}

	if spec.Password != "" {
		pw := spec.Password
		methods = append(methods, ssh.Password(pw))
		methods = append(methods, ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = pw
			}
			return answers, nil
		}))
		// When password auth was explicitly requested (via managed credential or
		// machine vault), do not attempt unrelated local host keys that could
		// trigger TooManyAuthenticationFailures on the remote sshd.
		return methods, nil, nil
	}

	if len(signers) > 0 || spec.IdentityNone {
		return methods, nil, nil
	}

	// Free/unmanaged mode: opportunistically load ssh-agent and default user
	// keys if present, but never require them.
	var agentConn io.Closer
	if sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			agentConn = conn
			methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		var defaultSigners []ssh.Signer
		for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			pemBytes, err := os.ReadFile(filepath.Join(home, ".ssh", name))
			if err != nil {
				continue
			}
			signer, parseErr := ssh.ParsePrivateKey(pemBytes)
			clear(pemBytes)
			if parseErr == nil {
				defaultSigners = append(defaultSigners, signer)
			}
		}
		if len(defaultSigners) > 0 {
			methods = append(methods, ssh.PublicKeys(defaultSigners...))
		}
	}
	return methods, agentConn, nil
}

func buildSSHHostKeyCallback(spec SshDialSpec) (ssh.HostKeyCallback, error) {
	return NewSSHHostKeyCallback(spec)
}

func splitSSHTarget(raw, defaultUser string, defaultPort int) (username, host string, port int) {
	username = defaultUser
	port = defaultPort
	target := strings.TrimSpace(raw)
	if at := strings.LastIndex(target, "@"); at >= 0 {
		if u := strings.TrimSpace(target[:at]); u != "" {
			username = u
		}
		target = strings.TrimSpace(target[at+1:])
	}
	if strings.HasPrefix(target, "[") {
		if h, p, err := net.SplitHostPort(target); err == nil {
			if pv, convErr := strconv.Atoi(p); convErr == nil && pv >= 1 && pv <= 65535 {
				return username, h, pv
			}
		}
		return username, strings.Trim(target, "[]"), port
	}
	if strings.Count(target, ":") == 1 {
		if h, p, err := net.SplitHostPort(target); err == nil {
			if pv, convErr := strconv.Atoi(p); convErr == nil && pv >= 1 && pv <= 65535 {
				return username, h, pv
			}
		}
	}
	return username, target, port
}

func expandHomePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// sshRedactingWriter scrubs active password literals (including across chunk
// boundaries) plus active model keys and secret patterns before forwarding
// streamed SSH output to the Gateway/client.
type sshRedactingWriter struct {
	mu       sync.Mutex
	redactor *protocol.StreamSecretRedactor
}

func newSSHRedactingWriter(secrets []string, emit func(string)) *sshRedactingWriter {
	return NewSSHRedactingWriterWithMode(secrets, false, emit)
}

func NewSSHRedactingWriterWithMode(secrets []string, rawOutput bool, emit func(string)) *sshRedactingWriter {
	mode := protocol.StreamRedactionFull
	if rawOutput {
		mode = protocol.StreamRedactionHighConfidence
	}
	return &sshRedactingWriter{
		redactor: protocol.NewStreamSecretRedactor(mode, secrets, emit),
	}
}

func (w *sshRedactingWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.redactor.Write(p)
}

func (w *sshRedactingWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.redactor.Flush()
}

// runNativeSSHExec runs a single remote command through the converged pure-Go
// SSH engine, optionally wrapping it in managed sudo elevation with prompt-driven
// stdin injection and one automatic PTY fallback for legacy Defaults requiretty.
func RunNativeSSHExec(
	ctx context.Context,
	spec SshDialSpec,
	remoteCmd string,
	onStdout func(NotificationEvent),
	onStderr func(NotificationEvent),
) (int, bool, error) {
	if len(spec.StageFiles) > 0 {
		bundle, cleanup, stageErr := stageSSHBundleForExec(ctx, spec)
		if stageErr != nil {
			if ctx.Err() != nil {
				return 255, true, ctx.Err()
			}
			if onStderr != nil {
				onStderr(NotificationEvent{Kind: "raw", Data: stageErr.Error() + "\n"})
			}
			return 255, true, stageErr
		}
		defer cleanup()
		remoteCmd = resolveStagedRemoteCommand(remoteCmd, bundle.Entrypoint)
	}
	if !spec.Sudo {
		exitCode, preExec, _, _, err := runNativeSSHExecAttempt(ctx, spec, remoteCmd, "", false, false, onStdout, onStderr)
		return exitCode, preExec, err
	}
	if strings.TrimSpace(remoteCmd) == "" {
		err := errors.New("SSH sudo requires a remote command")
		if onStderr != nil {
			onStderr(NotificationEvent{Kind: "raw", Data: err.Error() + "\n"})
		}
		return 255, true, err
	}
	hasPassword := spec.SudoPassword != ""
	var promptMarker string
	if hasPassword {
		var markerErr error
		promptMarker, markerErr = generateSudoPromptMarker()
		if markerErr != nil {
			if onStderr != nil {
				onStderr(NotificationEvent{Kind: "raw", Data: markerErr.Error() + "\n"})
			}
			return 255, true, markerErr
		}
	}
	effectiveCmd := BuildSSHSudoCommand(remoteCmd, spec.SudoUser, promptMarker, hasPassword)
	exitCode, preExec, promptSeen, stderrTail, err := runNativeSSHExecAttempt(
		ctx, spec, effectiveCmd, promptMarker, hasPassword, false, onStdout, onStderr,
	)
	if hasPassword && !preExec && exitCode != 0 && !promptSeen && ctx.Err() == nil && SudoRequiresTTY(stderrTail) {
		retryCode, retryPre, _, _, retryErr := runNativeSSHExecAttempt(
			ctx, spec, effectiveCmd, promptMarker, hasPassword, true, onStdout, onStderr,
		)
		return retryCode, retryPre, retryErr
	}
	return exitCode, preExec, err
}

func runNativeSSHExecAttempt(
	ctx context.Context,
	spec SshDialSpec,
	remoteCmd string,
	promptMarker string,
	hasPassword bool,
	usePTY bool,
	onStdout func(NotificationEvent),
	onStderr func(NotificationEvent),
) (int, bool, bool, string, error) {
	pool := resolveSSHPool(spec)
	_, session, _, release, err := pool.OpenSession(ctx, spec)
	if err != nil {
		if ctx.Err() != nil {
			return 255, true, false, "", ctx.Err()
		}
		if onStderr != nil {
			onStderr(NotificationEvent{Kind: "raw", Data: err.Error() + "\n"})
		}
		return 255, true, false, "", err
	}
	healthy := false
	defer func() {
		_ = session.Close()
		release(healthy)
	}()

	if usePTY {
		modes := ssh.TerminalModes{
			ssh.ECHO:  0,
			ssh.OPOST: 0,
		}
		if ptyErr := session.RequestPty("dumb", 24, 200, modes); ptyErr != nil {
			if onStderr != nil {
				onStderr(NotificationEvent{Kind: "raw", Data: ptyErr.Error() + "\n"})
			}
			return 255, true, false, "", ptyErr
		}
	}

	var (
		stdinPipe   io.WriteCloser
		sendOnce    sync.Once
		interceptor *sudoPromptInterceptor
		stderrTail  bytes.Buffer
	)
	if hasPassword {
		var pipeErr error
		stdinPipe, pipeErr = session.StdinPipe()
		if pipeErr != nil {
			if onStderr != nil {
				onStderr(NotificationEvent{Kind: "raw", Data: pipeErr.Error() + "\n"})
			}
			return 255, true, false, "", pipeErr
		}
		defer stdinPipe.Close()
	} else if spec.Stdin != "" {
		var pipeErr error
		stdinPipe, pipeErr = session.StdinPipe()
		if pipeErr != nil {
			if onStderr != nil {
				onStderr(NotificationEvent{Kind: "raw", Data: pipeErr.Error() + "\n"})
			}
			return 255, true, false, "", pipeErr
		}
	}

	stdoutWriter := NewSSHRedactingWriterWithMode(spec.RedactionValues, spec.RawOutput, func(chunk string) {
		if onStdout != nil {
			onStdout(NotificationEvent{Kind: "raw", Data: chunk})
		}
	})
	stderrWriter := NewSSHRedactingWriterWithMode(spec.RedactionValues, spec.RawOutput, func(chunk string) {
		if stderrTail.Len() < 2048 {
			remain := 2048 - stderrTail.Len()
			if len(chunk) > remain {
				stderrTail.WriteString(chunk[:remain])
			} else {
				stderrTail.WriteString(chunk)
			}
		}
		if onStderr != nil {
			onStderr(NotificationEvent{Kind: "raw", Data: chunk})
		}
	})

	if hasPassword {
		onPrompt := func() {
			sendOnce.Do(func() {
				_, _ = io.WriteString(stdinPipe, spec.SudoPassword+"\n")
				_ = stdinPipe.Close()
			})
		}
		if usePTY {
			interceptor = NewSudoPromptInterceptor(promptMarker, stdoutWriter, onPrompt)
			session.Stdout = interceptor
			session.Stderr = stderrWriter
		} else {
			interceptor = NewSudoPromptInterceptor(promptMarker, stderrWriter, onPrompt)
			session.Stdout = stdoutWriter
			session.Stderr = interceptor
		}
	} else {
		session.Stdout = stdoutWriter
		session.Stderr = stderrWriter
	}

	runDone := make(chan error, 1)
	go func() {
		if !hasPassword && spec.Stdin != "" && stdinPipe != nil {
			if startErr := session.Start(remoteCmd); startErr != nil {
				_ = stdinPipe.Close()
				runDone <- startErr
				return
			}
			// Stream stdin asynchronously via StdinPipe rather than assigning
			// session.Stdin: if the remote process exits before consuming all
			// bytes (e.g. missing python3 returning exit 127 or a command that
			// ignores stdin), golang.org/x/crypto/ssh's session.Stdin copy
			// goroutine returns io.EOF and masks the true exit status.
			go func(w io.WriteCloser, payload string) {
				_, _ = io.WriteString(w, payload)
				_ = w.Close()
			}(stdinPipe, spec.Stdin)
			runDone <- session.Wait()
			return
		}
		runDone <- session.Run(remoteCmd)
	}()

	var runErr error
	select {
	case runErr = <-runDone:
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGTERM)
		_ = session.Close()
		release(false)
		select {
		case <-runDone:
		case <-time.After(2 * time.Second):
		}
		if interceptor != nil {
			_ = interceptor.Flush()
		}
		_ = stdoutWriter.Flush()
		_ = stderrWriter.Flush()
		return 255, false, interceptor != nil && interceptor.PromptSeen(), stderrTail.String(), ctx.Err()
	}

	if interceptor != nil {
		_ = interceptor.Flush()
	}
	_ = stdoutWriter.Flush()
	_ = stderrWriter.Flush()
	promptSeen := interceptor != nil && interceptor.PromptSeen()

	if runErr == nil {
		healthy = true
		return 0, false, promptSeen, stderrTail.String(), nil
	}
	var exitErr *ssh.ExitError
	if errors.As(runErr, &exitErr) {
		healthy = true
		return exitErr.ExitStatus(), false, promptSeen, stderrTail.String(), exitErr
	}
	var missingErr *ssh.ExitMissingError
	if errors.As(runErr, &missingErr) {
		return 255, false, promptSeen, stderrTail.String(), fmt.Errorf("%w: %v", ErrExecutionOutcomeUnknown, missingErr)
	}
	if ctx.Err() != nil {
		return 255, false, promptSeen, stderrTail.String(), ctx.Err()
	}
	return 255, false, promptSeen, stderrTail.String(), fmt.Errorf("%w: %v", ErrExecutionOutcomeUnknown, runErr)
}
