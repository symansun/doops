package agentserver

// 交互式终端（PTY）：为控制台「终端」页提供真实 shell。
//
// 为什么不是 doops_shell：doops_shell 每条命令起一个新进程，没有 TTY、没有
// stdin、cwd/env 不保持，top/vim 这类全屏程序无法运行。这里用 creack/pty 起一个
// 长驻 shell，把 PTY 输出写进环形缓冲，客户端按绝对字节游标增量读取。
//
// 传输方式刻意不用长连接 RPC：read/input 都是普通的工具调用，因此刷新页面、
// 网络抖动不会杀掉 shell；停止一次轮询也不影响远端进程。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/ssh"
)

const (
	// terminalBufferLimit 是单个终端的输出回卷上限；超出后丢弃最旧的字节，
	// 并把丢弃量记进 base，使游标语义保持绝对位置。
	TerminalBufferLimit = 512 << 10
	// terminalReadChunk 限制单次 read 返回的字节数，避免一次轮询拖垮响应。
	terminalReadChunk  = 128 << 10
	TerminalInputLimit = 64 << 10
	// terminalReadWaitMax 限制单次长轮询 read 的最大阻塞时长，远低于 Gateway
	// operation-timeout，避免被 toolDeadline 误判超时。
	TerminalReadWaitMax = 10 * time.Second
	TerminalIdleLimit   = 30 * time.Minute
	TerminalMaxPerSess  = 4
	TerminalMaxTotal    = 32
	terminalMinCols     = 20
	terminalMaxCols     = 400
	terminalMinRows     = 5
	terminalMaxRows     = 200
	terminalCloseGrace  = 2 * time.Second
)

var (
	ErrTerminalNotFound      = errors.New("terminal not found or already closed")
	ErrTerminalForbidden     = errors.New("terminal does not belong to this session")
	ErrTerminalLimit         = errors.New("this session already has the maximum number of terminals")
	errTerminalCapacity      = errors.New("gateway terminal capacity reached")
	errTerminalClosed        = errors.New("terminal is closed")
	ErrTerminalInputTooLarge = errors.New("terminal input too large")
)

func terminalInputTooLargeError(size int) error {
	return fmt.Errorf("%w: %d bytes (maximum %d)", ErrTerminalInputTooLarge, size, TerminalInputLimit)
}

type terminalBackend interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(cols, rows int) error
	Wait() int
	Shutdown(exited func() bool)
}

type LocalPTYBackend struct {
	Cmd    *exec.Cmd `json:"-" yaml:"-"`
	ptmx   *os.File
	RcFile string `json:"-" yaml:"-"`
}

func (b *LocalPTYBackend) Read(p []byte) (int, error)  { return b.ptmx.Read(p) }
func (b *LocalPTYBackend) Write(p []byte) (int, error) { return b.ptmx.Write(p) }
func (b *LocalPTYBackend) Resize(cols, rows int) error {
	return pty.Setsize(b.ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}
func (b *LocalPTYBackend) Wait() int {
	err := b.Cmd.Wait()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
func (b *LocalPTYBackend) Shutdown(exited func() bool) {
	if b.RcFile != "" {
		_ = os.Remove(b.RcFile)
	}
	proc := b.Cmd.Process
	if proc == nil {
		_ = b.ptmx.Close()
		return
	}
	_ = syscall.Kill(-proc.Pid, syscall.SIGHUP)
	_ = b.ptmx.Close()

	deadline := time.Now().Add(terminalCloseGrace)
	for time.Now().Before(deadline) {
		if exited() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
}

type sshPTYBackend struct {
	conn    *sshConnection
	session *ssh.Session
	stdin   io.WriteCloser
	outRead *io.PipeReader
	outWrt  *io.PipeWriter
	once    sync.Once
}

func startSSHPTYBackend(ctx context.Context, spec SshDialSpec, cols, rows int) (*sshPTYBackend, error) {
	conn, err := DialSSH(ctx, spec)
	if err != nil {
		return nil, err
	}
	sess, err := conn.client.NewSession()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh new session: %w", err)
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = sess.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("ssh request pty: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("ssh stdin pipe: %w", err)
	}
	outRead, outWrt := io.Pipe()
	sess.Stdout = outWrt
	sess.Stderr = outWrt
	if err := sess.Shell(); err != nil {
		_ = outWrt.Close()
		_ = outRead.Close()
		_ = sess.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("ssh start shell: %w", err)
	}
	return &sshPTYBackend{
		conn:    conn,
		session: sess,
		stdin:   stdin,
		outRead: outRead,
		outWrt:  outWrt,
	}, nil
}

func (b *sshPTYBackend) Read(p []byte) (int, error)  { return b.outRead.Read(p) }
func (b *sshPTYBackend) Write(p []byte) (int, error) { return b.stdin.Write(p) }
func (b *sshPTYBackend) Resize(cols, rows int) error { return b.session.WindowChange(rows, cols) }
func (b *sshPTYBackend) Wait() int {
	err := b.session.Wait()
	_ = b.outWrt.Close()
	_ = b.conn.Close()
	if err == nil {
		return 0
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitStatus()
	}
	return -1
}
func (b *sshPTYBackend) Shutdown(_ func() bool) {
	b.once.Do(func() {
		_ = b.stdin.Close()
		_ = b.session.Signal(ssh.SIGHUP)
		_ = b.session.Close()
		_ = b.outWrt.Close()
		_ = b.outRead.Close()
		_ = b.conn.Close()
	})
}

type TerminalSession struct {
	Id               string `json:"-" yaml:"-"`
	SessionID        string `json:"-" yaml:"-"`
	RcFile           string `json:"-" yaml:"-"`
	ShellIntegration string `json:"-" yaml:"-"`
	InitialCwd       string `json:"-" yaml:"-"`

	Backend terminalBackend `json:"-" yaml:"-"`

	// notify 在有新输出、进程退出或会话关闭时非阻塞唤醒正在等待的长轮询 read。
	Notify chan struct{} `json:"-" yaml:"-"`

	Mu       sync.Mutex `json:"-" yaml:"-"`
	buf      []byte
	Base     int64     `json:"-" yaml:"-"`
	Closed   bool      `json:"-" yaml:"-"`
	Exited   bool      `json:"-" yaml:"-"`
	ExitCode int       `json:"-" yaml:"-"`
	LastUsed time.Time `json:"-" yaml:"-"`
	cols     int
	rows     int
	auditor  *ptyCommandAuditor
}

func ClampTerminalReadWait(waitMS int) time.Duration {
	if waitMS <= 0 {
		return 0
	}
	wait := time.Duration(waitMS) * time.Millisecond
	if wait > TerminalReadWaitMax {
		return TerminalReadWaitMax
	}
	return wait
}

func terminalFeatures(shellIntegration string) map[string]interface{} {
	features := map[string]interface{}{
		"long_poll":    true,
		"input_source": true,
	}
	if shellIntegration != "" {
		features["shell_integration"] = shellIntegration
	}
	return features
}

const terminalShellIntegrationRC = `# Managed by doops-agent for interactive terminal OSC 133/7 integration.
[ -r /etc/profile ] && . /etc/profile
if   [ -r ~/.bash_profile ]; then . ~/.bash_profile
elif [ -r ~/.bash_login ];   then . ~/.bash_login
elif [ -r ~/.profile ];      then . ~/.profile
fi
# 仅当 profile 尚未加载 ~/.bashrc（且 _doops_audit 未定义）时兜底加载一次，避免重复 source。
if [ -z "$__DOOPS_BASHRC_DONE" ] && ! declare -F _doops_audit >/dev/null 2>&1 && [ -r ~/.bashrc ]; then
  __DOOPS_BASHRC_DONE=1
  . ~/.bashrc
fi

# 兜底 UTF-8 locale 与 PTY IUTF8，避免 /etc/profile 重置为 C/POSIX 导致中文转义或退格乱码。
case "${LANG:-}" in ""|C|POSIX) export LANG=C.UTF-8 ;; esac
case "${LC_CTYPE:-}" in C|POSIX) unset LC_CTYPE ;; esac
case "${LC_ALL:-}" in C|POSIX) unset LC_ALL ;; esac
stty iutf8 2>/dev/null || true

if [ -z "$__DOOPS_SI" ]; then
  __DOOPS_SI=1
  __doops_si_urlencode() {
    local s="$1"
    s="${s//%/%25}"
    s="${s// /%20}"
    s="${s//#/%23}"
    s="${s//\?/%3F}"
    printf '%s' "$s"
  }
  __doops_si_wrap_ps1() {
    case "$PS1" in
      *$'\033]133;A'*$'\033]133;B'*) ;;
      *) PS1='\[\033]133;A\007\]'"${PS1}"'\[\033]133;B\007\]' ;;
    esac
  }
  __doops_si_prompt() {
    local ec=$?
    [ -n "$__doops_si_started" ] && printf '\033]133;D;%s\007' "$ec"
    __doops_si_started=1
    printf '\033]7;file://%s%s\007' "${HOSTNAME:-localhost}" "$(__doops_si_urlencode "$PWD")"
    __doops_si_wrap_ps1
    return $ec
  }
  __doops_si_emit_cmd() {
    local line num cmd b64
    line="$(HISTTIMEFORMAT= builtin history 1 2>/dev/null)"
    [ -z "$line" ] && return
    line="${line#"${line%%[![:space:]]*}"}"
    num="${line%%[[:space:]]*}"
    cmd="${line#"$num"}"
    cmd="${cmd#"${cmd%%[![:space:]]*}"}"
    [ -z "$cmd" ] && return
    if command -v base64 >/dev/null 2>&1; then
      b64="$(printf '%s' "$cmd" | base64 2>/dev/null | tr -d '\r\n')"
      [ -n "$b64" ] && printf '\033]633;E;%s;%s\007' "$num" "$b64"
    else
      printf '\033]633;E;%s;raw:%s\007' "$num" "${cmd//[$'\000'-$'\037']/ }"
    fi
  }
  HISTCONTROL=
  unset HISTIGNORE
  PROMPT_COMMAND="__doops_si_prompt${PROMPT_COMMAND:+;$PROMPT_COMMAND}"
  __doops_si_wrap_ps1
  PS0=$'\033]133;C\007''$(__doops_si_emit_cmd)'"${PS0}"
fi
`

var (
	bashVersionCacheMu sync.Mutex
	bashVersionCache   = map[string]bool{}
)

// newBashVersionProbeCmd 构造用于探测 bash 版本的受控子进程，统一剥离 Agent 控制面令牌。
func NewBashVersionProbeCmd(ctx context.Context, shell string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, shell, "-c", `printf '%s.%s' "${BASH_VERSINFO[0]}" "${BASH_VERSINFO[1]}"`)
	cmd.Env = agentSanitizedChildEnv()
	return cmd
}

// bashSupportsShellIntegration 检查 shell 是否为支持 PS0（OSC 133;C）的 bash >= 4.4。
func BashSupportsShellIntegration(shell string) bool {
	if filepath.Base(shell) != "bash" {
		return false
	}
	bashVersionCacheMu.Lock()
	if cached, ok := bashVersionCache[shell]; ok {
		bashVersionCacheMu.Unlock()
		return cached
	}
	bashVersionCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := NewBashVersionProbeCmd(ctx, shell).Output()
	supported := false
	if err == nil {
		parts := strings.Split(strings.TrimSpace(string(out)), ".")
		if len(parts) >= 2 {
			major, err1 := strconv.Atoi(parts[0])
			minor, err2 := strconv.Atoi(parts[1])
			if err1 == nil && err2 == nil && (major > 4 || (major == 4 && minor >= 4)) {
				supported = true
			}
		}
	}

	bashVersionCacheMu.Lock()
	bashVersionCache[shell] = supported
	bashVersionCacheMu.Unlock()
	return supported
}

func terminalRCBaseDir() string {
	const preferred = "/root/.doops/term"
	if err := os.MkdirAll(preferred, 0o700); err == nil {
		return preferred
	}
	fallback := filepath.Join(os.TempDir(), "doops-term")
	_ = os.MkdirAll(fallback, 0o700)
	return fallback
}

func WriteTerminalRCFile(termID string) (string, error) {
	dir := terminalRCBaseDir()
	path := filepath.Join(dir, termID+".rc")
	if err := os.WriteFile(path, []byte(terminalShellIntegrationRC), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// cleanupStaleTerminalRCFiles 删除超出 maxAge 的历史残留 term_*.rc 文件。
func cleanupStaleTerminalRCFiles(maxAge time.Duration) int {
	return CleanupStaleTerminalRCFilesInDir(terminalRCBaseDir(), maxAge, time.Now())
}

func CleanupStaleTerminalRCFilesInDir(dir string, maxAge time.Duration, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "term_") || !strings.HasSuffix(name, ".rc") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) >= maxAge {
			if os.Remove(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
	}
	return removed
}

type terminalManager struct {
	mu       sync.Mutex
	Sessions map[string]*TerminalSession `json:"-" yaml:"-"`
	Pending  map[string]string           `json:"-" yaml:"-"`
}

func NewTerminalManager() *terminalManager {
	// 启动时惰性清理超过 24 小时的孤儿 rcfile（Agent 崩溃残留），不触碰活跃会话文件。
	go cleanupStaleTerminalRCFiles(24 * time.Hour)
	return &terminalManager{Sessions: make(map[string]*TerminalSession), Pending: make(map[string]string)}
}

// reserve atomically claims capacity before starting a local PTY or SSH dial.
func (m *terminalManager) Reserve(sessionID string) (string, func(*TerminalSession), func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Sessions == nil {
		m.Sessions = make(map[string]*TerminalSession)
	}
	if m.Pending == nil {
		m.Pending = make(map[string]string)
	}
	if len(m.Sessions)+len(m.Pending) >= TerminalMaxTotal {
		return "", nil, nil, errTerminalCapacity
	}
	inSession := 0
	for _, existing := range m.Sessions {
		if existing.SessionID == sessionID {
			inSession++
		}
	}
	for _, existingSessionID := range m.Pending {
		if existingSessionID == sessionID {
			inSession++
		}
	}
	if inSession >= TerminalMaxPerSess {
		return "", nil, nil, ErrTerminalLimit
	}
	termID := newTerminalID()
	m.Pending[termID] = sessionID
	var once sync.Once
	commit := func(session *TerminalSession) {
		once.Do(func() {
			m.mu.Lock()
			delete(m.Pending, termID)
			m.Sessions[termID] = session
			m.mu.Unlock()
		})
	}
	release := func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.Pending, termID)
			m.mu.Unlock()
		})
	}
	return termID, commit, release, nil
}

// terminalShell 选一个能提供 login shell 语义的解释器。
func TerminalShell() string {
	for _, candidate := range []string{"/bin/bash", "/usr/bin/bash", "/bin/sh"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "/bin/sh"
}

// terminalSignalGuardOnce 保证子 shell 拿到默认的 SIGINT 处置。
//
// Agent 可能被 systemd、Kubernetes 或包装脚本以"忽略 SIGINT"的方式拉起，
// fork/exec 出来的 shell 会继承 SIG_IGN。交互式 bash 不会自己恢复被忽略的信号，
// 于是 Ctrl-C 只剩一个 ^C 回显：sleep 之类的前台作业不中断，提示符也回不来。
// Go 的 exec 不重置信号处置，但被 Go 接管的信号在 exec 时会恢复默认，所以这里
// 用一个只进不读的通道把 SIGINT 从"忽略"改成"已接管"，让子 shell 看到默认行为。
var (
	terminalSignalSink    = make(chan os.Signal, 1)
	terminalSignalLogOnce sync.Once
)

func ensureInterruptibleShell() {
	if !signal.Ignored(os.Interrupt) {
		return
	}
	// 每次 open 都检查：进程可能在启动后被重新置为忽略（包装脚本、测试、重启路径）。
	signal.Notify(terminalSignalSink, os.Interrupt)
	terminalSignalLogOnce.Do(func() {
		log.Printf("🖥️ SIGINT 此前被忽略（继承自启动环境），已改由 Agent 接管，交互式终端恢复 Ctrl-C 中断")
	})
}

// terminalWorkdir 让终端默认落在 Agent 的工作目录（通常是 /workspace）。
func TerminalWorkdir() string {
	if info, err := os.Stat("/workspace"); err == nil && info.IsDir() {
		return "/workspace"
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "/"
}

// terminalWorkdirForSession 优先落在当前会话已创建的 AI 工作区目录（如 /root/ws/<session>），
// 让人工接管交互终端时与 AI 会话处于同一目录；若该目录不存在或会话 ID 非法则回退默认目录。
func TerminalWorkdirForSession(sessionID string) string {
	if dir, err := workspacePath(sessionID); err == nil {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return dir
		}
	}
	return TerminalWorkdir()
}

func terminalClampInt(value, min, max, fallback int) int {
	if value <= 0 {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func newTerminalID() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("term_%d", time.Now().UnixNano())
	}
	return "term_" + hex.EncodeToString(raw)
}

// open 启动一个挂在 PTY 上的 login shell。
func (m *terminalManager) Open(sessionID string, cols, rows int) (*TerminalSession, error) {
	cols = terminalClampInt(cols, terminalMinCols, terminalMaxCols, 120)
	rows = terminalClampInt(rows, terminalMinRows, terminalMaxRows, 32)

	termID, commit, release, err := m.Reserve(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()

	ensureInterruptibleShell()

	shell := TerminalShell()
	args := []string{"-l"}
	rcFile := ""
	shellIntegration := ""
	if filepath.Base(shell) == "sh" {
		args = nil
	} else if BashSupportsShellIntegration(shell) {
		if path, err := WriteTerminalRCFile(termID); err == nil {
			rcFile = path
			shellIntegration = "osc133/v1"
			args = []string{"--rcfile", rcFile, "-i"}
		}
	}
	initialCwd := TerminalWorkdirForSession(sessionID)
	cmd := exec.Command(shell, args...)
	cmd.Dir = initialCwd
	cmd.Env = agentSanitizedChildEnv("TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=doops-console")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		if rcFile != "" {
			_ = os.Remove(rcFile)
		}
		return nil, fmt.Errorf("start pty: %w", err)
	}
	enablePTYUTF8(ptmx)

	session := &TerminalSession{
		Id:               termID,
		SessionID:        sessionID,
		RcFile:           rcFile,
		ShellIntegration: shellIntegration,
		InitialCwd:       initialCwd,
		Backend:          &LocalPTYBackend{Cmd: cmd, ptmx: ptmx, RcFile: rcFile},
		Notify:           make(chan struct{}, 1),
		LastUsed:         time.Now(),
		cols:             cols,
		rows:             rows,
		auditor:          newPTYCommandAuditor(termID, sessionID, sanitizedAgentHostname(), false, shellIntegration != "", ptmx),
	}

	go session.readLoop()
	go session.waitLoop()

	commit(session)

	log.Printf("🖥️ terminal %s opened for session %q (%dx%d, pid %d)", session.Id, sessionID, cols, rows, cmd.Process.Pid)
	return session, nil
}

// openSSH 启动一个复用纯 Go crypto/ssh 内核的交互式远端 SSH 终端会话。
func (m *terminalManager) openSSH(ctx context.Context, sessionID string, spec SshDialSpec, cols, rows int) (*TerminalSession, error) {
	cols = terminalClampInt(cols, terminalMinCols, terminalMaxCols, 120)
	rows = terminalClampInt(rows, terminalMinRows, terminalMaxRows, 32)

	termID, commit, release, err := m.Reserve(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()

	backend, err := startSSHPTYBackend(ctx, spec, cols, rows)
	if err != nil {
		return nil, err
	}

	session := &TerminalSession{
		Id:        termID,
		SessionID: sessionID,
		Backend:   backend,
		Notify:    make(chan struct{}, 1),
		LastUsed:  time.Now(),
		cols:      cols,
		rows:      rows,
		auditor:   newPTYCommandAuditor(termID, sessionID, spec.Host, true, false, nil),
	}

	go session.readLoop()
	go session.waitLoop()

	commit(session)

	log.Printf("🖥️ ssh terminal %s opened for session %q (%dx%d, host=%s port=%d)", session.Id, sessionID, cols, rows, spec.Host, spec.Port)
	return session, nil
}

func (s *TerminalSession) readLoop() {
	chunk := make([]byte, 32*1024)
	for {
		n, err := s.Backend.Read(chunk)
		if n > 0 {
			s.Mu.Lock()
			if !s.Closed {
				s.AppendLocked(chunk[:n])
			}
			s.Mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (s *TerminalSession) SignalLocked() {
	if s.Notify == nil {
		return
	}
	select {
	case s.Notify <- struct{}{}:
	default:
	}
}

func (s *TerminalSession) waitLoop() {
	code := s.Backend.Wait()
	if s.auditor != nil {
		ec := code
		s.auditor.Flush(&ec)
	}
	s.Mu.Lock()
	s.Exited = true
	s.ExitCode = code
	s.SignalLocked()
	s.Mu.Unlock()
}

// appendLocked 追加输出并在超限时丢弃最旧的字节，同时前移 base。
func (s *TerminalSession) AppendLocked(chunk []byte) {
	if s.auditor != nil {
		chunk = s.auditor.ProcessOutput(chunk)
	}
	chunk = ScrubActiveModelSecretsBytes(chunk)
	s.buf = append(s.buf, chunk...)
	if len(s.buf) > TerminalBufferLimit {
		over := len(s.buf) - TerminalBufferLimit
		s.buf = append(s.buf[:0], s.buf[over:]...)
		s.Base += int64(over)
	}
	s.SignalLocked()
}

// readFrom 返回游标之后的新输出；游标早于缓冲起点时标记 truncated。
func (s *TerminalSession) ReadFrom(cursor int64) (data []byte, next int64, truncated bool, alive bool, code int) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.LastUsed = time.Now()

	if cursor < s.Base {
		cursor = s.Base
		truncated = true
	}
	end := s.Base + int64(len(s.buf))
	if cursor > end {
		cursor = end
	}
	offset := int(cursor - s.Base)
	data = append([]byte(nil), s.buf[offset:]...)
	if len(data) > terminalReadChunk {
		data = data[:terminalReadChunk]
	}
	return data, cursor + int64(len(data)), truncated, !s.Exited, s.ExitCode
}

// readWait 在游标后暂无新数据时最多阻塞 wait；一旦有输出、截断、进程退出、
// 会话关闭或上下文取消即刻返回。
func (s *TerminalSession) ReadWait(ctx context.Context, cursor int64, wait time.Duration) (data []byte, next int64, truncated bool, alive bool, code int) {
	data, next, truncated, alive, code = s.ReadFrom(cursor)
	if len(data) > 0 || truncated || !alive || wait <= 0 || s.Notify == nil {
		return data, next, truncated, alive, code
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		s.Mu.Lock()
		closed := s.Closed
		s.Mu.Unlock()
		if closed {
			return s.ReadFrom(cursor)
		}
		select {
		case <-s.Notify:
			data, next, truncated, alive, code = s.ReadFrom(cursor)
			if len(data) > 0 || truncated || !alive {
				return data, next, truncated, alive, code
			}
		case <-timer.C:
			return s.ReadFrom(cursor)
		case <-ctx.Done():
			return s.ReadFrom(cursor)
		}
	}
}

func (s *TerminalSession) Write(data []byte) error {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.Closed {
		return errTerminalClosed
	}
	if s.Exited {
		return fmt.Errorf("terminal process has exited with code %d", s.ExitCode)
	}
	if len(data) > TerminalInputLimit {
		return terminalInputTooLargeError(len(data))
	}
	s.LastUsed = time.Now()
	if s.auditor != nil {
		s.auditor.ObserveInput(data)
	}
	_, err := s.Backend.Write(data)
	return err
}

func (s *TerminalSession) resize(cols, rows int) {
	cols = terminalClampInt(cols, terminalMinCols, terminalMaxCols, s.cols)
	rows = terminalClampInt(rows, terminalMinRows, terminalMaxRows, s.rows)
	s.Mu.Lock()
	s.cols, s.rows = cols, rows
	s.LastUsed = time.Now()
	s.Mu.Unlock()
	_ = s.Backend.Resize(cols, rows)
}

// shutdown 先挂断远端/本地进程，确保 shell 子进程或 SSH 连接一并退出。
func (s *TerminalSession) Shutdown() {
	s.Mu.Lock()
	if s.Closed {
		s.Mu.Unlock()
		return
	}
	s.Closed = true
	s.SignalLocked()
	s.Mu.Unlock()
	if s.auditor != nil {
		s.auditor.Flush(nil)
	}

	if s.Backend != nil {
		s.Backend.Shutdown(func() bool {
			s.Mu.Lock()
			exited := s.Exited
			s.Mu.Unlock()
			return exited
		})
	} else if s.RcFile != "" {
		_ = os.Remove(s.RcFile)
	}
}

func (m *terminalManager) lookup(sessionID, termID string) (*TerminalSession, error) {
	m.mu.Lock()
	session, ok := m.Sessions[termID]
	m.mu.Unlock()
	if !ok {
		return nil, ErrTerminalNotFound
	}
	if session.SessionID != sessionID {
		return nil, ErrTerminalForbidden
	}
	return session, nil
}

func (m *terminalManager) Read(sessionID, termID string, cursor int64) ([]byte, int64, bool, bool, int, error) {
	session, err := m.lookup(sessionID, termID)
	if err != nil {
		return nil, 0, false, false, 0, err
	}
	data, next, truncated, alive, code := session.ReadFrom(cursor)
	return data, next, truncated, alive, code, nil
}

func (m *terminalManager) Write(sessionID, termID string, data []byte) error {
	session, err := m.lookup(sessionID, termID)
	if err != nil {
		return err
	}
	return session.Write(data)
}

func (m *terminalManager) Resize(sessionID, termID string, cols, rows int) error {
	session, err := m.lookup(sessionID, termID)
	if err != nil {
		return err
	}
	session.resize(cols, rows)
	return nil
}

func (m *terminalManager) Close(sessionID, termID string) error {
	session, err := m.lookup(sessionID, termID)
	if err != nil {
		return err
	}
	session.Shutdown()
	m.mu.Lock()
	delete(m.Sessions, termID)
	m.mu.Unlock()
	return nil
}

// reap 回收空闲终端和已经退出的终端，避免 Agent 里堆着没人用的 shell。
func (m *terminalManager) Reap(now time.Time) int {
	m.mu.Lock()
	expired := make([]*TerminalSession, 0, 4)
	for id, session := range m.Sessions {
		session.Mu.Lock()
		idle := now.Sub(session.LastUsed) > TerminalIdleLimit
		gone := session.Exited || session.Closed
		session.Mu.Unlock()
		if idle || gone {
			expired = append(expired, session)
			delete(m.Sessions, id)
		}
	}
	remaining := len(m.Sessions)
	m.mu.Unlock()
	for _, session := range expired {
		session.Shutdown()
	}
	if len(expired) > 0 {
		log.Printf("🧹 terminal reaper closed %d session(s), %d remaining", len(expired), remaining)
	}
	return len(expired)
}

func (m *terminalManager) startReaper() {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for now := range ticker.C {
			m.Reap(now)
		}
	}()
}

// closeAll 在 Agent 退出时清掉所有终端，避免留下孤儿 shell。
func (m *terminalManager) CloseAll() {
	m.mu.Lock()
	all := make([]*TerminalSession, 0, len(m.Sessions))
	for id, session := range m.Sessions {
		all = append(all, session)
		delete(m.Sessions, id)
	}
	m.mu.Unlock()
	for _, session := range all {
		session.Shutdown()
	}
}

// terminalPTYDeviceLine 匹配 `tty` 打印的设备名。只接受两种真实形态：
// /dev/pts/<n> 与 /dev/tty*（/dev/tty、/dev/tty0…）。路径里的其它设备、
// 或者被当作普通文本回显的 "/dev/pts/9" 都不算，因为整行必须就是设备名。
var TerminalPTYDeviceLine = regexp.MustCompile(`^/dev/(?:pts/[0-9]+|tty[A-Za-z0-9]*)$`)

// stripTerminalANSI 去掉 CSI（ESC [ … final）与 OSC（ESC ] … BEL|ESC \）序列。
//
// GitHub runner 的 bash 打开了 shell integration：提示符前后会插入
// OSC 3008（\x1b]3008;start=…;type=shell;…\x1b\）以及 \x1b[?2004h 之类的
// 私有模式序列，这些字节会和命令输出落在同一行上，逐行比较前必须先剥掉。
func StripTerminalANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != 0x1b {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(s) {
			return b.String()
		}
		switch s[i+1] {
		case '[': // CSI：参数字节 0x20-0x3f，最终字节 0x40-0x7e
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j >= len(s) {
				return b.String()
			}
			i = j
		case ']': // OSC：BEL 或 ST(ESC \) 结束，内容可任意长
			j := i + 2
			for j < len(s) {
				if s[j] == 0x07 {
					i = j
					break
				}
				if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
					i = j + 1
					break
				}
				j++
			}
			if j >= len(s) {
				return b.String()
			}
		default: // 两字节转义序列
			i++
		}
	}
	return b.String()
}

// terminalPTYDeviceProbe 是测试探针命令用的前缀：测试让 shell 执行
// `printf 'PTY=%s\n' "$(tty)"`，只有真正跑过 tty 才会产生 "PTY=/dev/…"。
// 被 PTY 回显的命令行里只有字面量 "PTY=%s"，所以回显不可能满足这条断言。
const TerminalPTYDeviceProbe = "PTY"

// 标签从 terminalPTYDeviceProbe 生成：改名时解析器与探针脚本不会各走一边。
var terminalPTYDeviceProbeLine = regexp.MustCompile(regexp.QuoteMeta(TerminalPTYDeviceProbe) + `=(/dev/(?:pts/[0-9]+|tty[A-Za-z0-9]*))`)

// terminalPTYDevice 从终端回卷里取出探针打印的设备名，找不到返回 ""。
//
// 为什么按探针前缀找，而不是只认"整行就是设备名"（INT-99 的做法）：GitHub runner
// 上 `tty` 自己的输出后面不一定跟着换行——run 45416198758 的回卷是
// "/dev/pts/0TTY_READY_42\r\n"，设备名和紧随其后的 echo 粘在同一行，整行匹配
// 必然判空，于是同一个用例在 CI 上继续红。探针自己带前缀，断言就不再依赖邻居字节。
//
// 回卷里还有被 PTY 回显的命令本身、提示符和 runner 注入的 OSC/CSI 噪声，所以这里
// 不能退化成 strings.Contains(output, "/dev/")——回显的命令行里只要写了一个 /dev/
// 路径就会误判成 pty。作为兜底，整行恰好是设备名（反馈里没有探针时）也接受。
func TerminalPTYDevice(output string) string {
	clean := StripTerminalANSI(output)
	if m := terminalPTYDeviceProbeLine.FindAllStringSubmatch(clean, -1); len(m) > 0 {
		return m[len(m)-1][1]
	}
	for _, line := range strings.Split(clean, "\n") {
		line = strings.TrimRight(strings.TrimSpace(line), "\r")
		if TerminalPTYDeviceLine.MatchString(line) {
			return line
		}
	}
	return ""
}
