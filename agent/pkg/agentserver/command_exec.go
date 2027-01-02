package agentserver

import (
	"context"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
)

var agentSensitiveEnvKeys = map[string]struct{}{
	"DOOPS_AGENT_ENROLL_TOKEN":           {},
	"DOOPS_TUNNEL_AGENT_TOKEN":           {},
	"DO_AGENT_MUTATION_AUTHORITY_SECRET": {},
}

func filterAgentSensitiveEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if _, drop := agentSensitiveEnvKeys[k]; drop {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

func isLegacyNonUTF8Locale(val string) bool {
	trimmed := strings.TrimSpace(val)
	return trimmed == "" || strings.EqualFold(trimmed, "C") || strings.EqualFold(trimmed, "POSIX")
}

// ensureUTF8LocaleEnv 确保子进程默认具备 UTF-8 locale（避免容器缺 LANG 或继承 C/POSIX 时
// ls/shell/python 将中文转义为八进制或乱码），同时保留已配置的 zh_CN.UTF-8 / en_US.UTF-8 等有效值。
func EnsureUTF8LocaleEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	hasLang := false
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			out = append(out, kv)
			continue
		}
		switch k {
		case "LANG":
			hasLang = true
			if isLegacyNonUTF8Locale(v) {
				out = append(out, "LANG=C.UTF-8")
			} else {
				out = append(out, kv)
			}
		case "LC_ALL", "LC_CTYPE":
			// 若显式被设成 C/POSIX，丢弃覆盖项让有效 UTF-8 LANG 生效；
			// 空值或已有 UTF-8 值原样保留。
			trimmed := strings.TrimSpace(v)
			if strings.EqualFold(trimmed, "C") || strings.EqualFold(trimmed, "POSIX") {
				continue
			}
			out = append(out, kv)
		default:
			out = append(out, kv)
		}
	}
	if !hasLang {
		out = append(out, "LANG=C.UTF-8")
	}
	return out
}

// agentSanitizedChildEnv returns os.Environ() with Agent control-plane secrets
// stripped, UTF-8 locale defaults ensured, plus any explicit extra KEY=VALUE
// entries for the child process.
func agentSanitizedChildEnv(extra ...string) []string {
	return EnsureUTF8LocaleEnv(append(filterAgentSensitiveEnv(os.Environ()), extra...))
}

// -----------------------------------------------------------------------------
// 共享的底层基础设施流式处理器
// -----------------------------------------------------------------------------

// executeRawCommand 使用纯标准的 os/exec 启动进程（去 PTY 化），返回 cmd 对象、标准输出管、错误输出管
func ExecuteRawCommand(ctx context.Context, command string) (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	return ExecuteRawCommandWithStdin(ctx, command, "")
}

// executeRawCommandWithStdin starts a raw shell command and optionally feeds
// stdin directly into the child process standard input without encoding it
// into shell command-line arguments.
func ExecuteRawCommandWithStdin(ctx context.Context, command, stdin string) (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	if ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	cmd, script, err := bashCommand(command)
	if err != nil {
		return nil, nil, nil, err
	}
	if script != nil {
		// The child holds its own copy of the descriptor after Start.
		defer script.Close()
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return StartRawCommand(ctx, cmd)
}

func executeRawSudoCommand(ctx context.Context, command, sudoUser, sudoPassword string) (*exec.Cmd, io.ReadCloser, io.ReadCloser, func(), error) {
	if ctx.Err() != nil {
		return nil, nil, nil, func() {}, ctx.Err()
	}
	if len(command) > inlineCommandLimit {
		return nil, nil, nil, func() {}, errors.New("sudo command exceeds inline limit")
	}
	bashCmd, err := dispatcher.ShellCommand(command, false)
	if err != nil {
		return nil, nil, nil, func() {}, err
	}
	if err := dispatcher.Check("sudo " + command); err != nil {
		return nil, nil, nil, func() {}, err
	}
	hasPassword := sudoPassword != ""
	var promptMarker string
	if hasPassword {
		promptMarker, err = generateSudoPromptMarker()
		if err != nil {
			return nil, nil, nil, func() {}, err
		}
	}
	sudoArgs := BuildLocalSudoArgs(bashCmd.Args[0], bashCmd.Args[1:], sudoUser, promptMarker, hasPassword)
	cmd := exec.Command(LocalSudoBinary, sudoArgs...)
	var (
		stdinPipe io.WriteCloser
		sendOnce  sync.Once
	)
	if hasPassword {
		stdinPipe, err = cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, func() {}, err
		}
	}
	startedCmd, stdoutPipe, stderrPipe, startErr := StartRawCommand(ctx, cmd)
	if startErr != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		return nil, nil, nil, func() {}, startErr
	}
	cleanup := func() {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
	}
	if !hasPassword {
		return startedCmd, stdoutPipe, stderrPipe, cleanup, nil
	}
	secrets := []string{sudoPassword}
	wrappedStdout := newRedactingReadCloser(stdoutPipe, secrets)
	wrappedStderr := NewSudoPromptPipeReader(stderrPipe, promptMarker, secrets, func() {
		sendOnce.Do(func() {
			_, _ = io.WriteString(stdinPipe, sudoPassword+"\n")
			_ = stdinPipe.Close()
		})
	})
	return startedCmd, wrappedStdout, wrappedStderr, cleanup, nil
}

// inlineCommandLimit keeps `bash -c` for ordinary commands. Linux caps one
// argv entry at 128 KiB (MAX_ARG_STRLEN), so a longer command is written to an
// unlinked private file and run as `bash /dev/fd/3`; callers see no difference
// and nothing is left on disk.
const inlineCommandLimit = 64 << 10

func bashCommand(command string) (*exec.Cmd, *os.File, error) {
	cmd, err := dispatcher.ShellCommand(command, false)
	if err != nil {
		return nil, nil, err
	}
	if len(command) <= inlineCommandLimit {
		return cmd, nil, nil
	}
	file, err := os.CreateTemp("", "doops-cmd-*.sh")
	if err != nil {
		return nil, nil, fmt.Errorf("prepare long command: %w", err)
	}
	_ = os.Remove(file.Name())
	if _, err := file.WriteString(command); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("prepare long command: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("prepare long command: %w", err)
	}
	cmd.Args = []string{cmd.Args[0], "/dev/fd/3"}
	cmd.ExtraFiles = []*os.File{file}
	return cmd, file, nil
}

func StartRawCommand(ctx context.Context, cmd *exec.Cmd) (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	if ctx.Err() != nil {
		return nil, nil, nil, ctx.Err()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = CommandPipeGracePeriod
	if cmd.Env == nil {
		cmd.Env = agentSanitizedChildEnv()
	} else {
		cmd.Env = filterAgentSensitiveEnv(cmd.Env)
	}

	if cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, nil, nil, errors.New("command output already set")
	}
	stdoutPipe, stdoutWriter, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	defer stdoutWriter.Close()
	stderrPipe, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdoutPipe.Close()
		return nil, nil, nil, err
	}
	defer stderrWriter.Close()
	// Wait must not own the read ends; fast commands can exit before readers run.
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter

	if err := cmd.Start(); err != nil {
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		return nil, nil, nil, err
	}
	return cmd, stdoutPipe, stderrPipe, nil
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode()
	}
	return 1
}

func SshExitCode(err error) (int, bool) {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 0, false
	}
	code := exitErr.ExitCode()
	return code, code >= 0 && code <= 255
}
