package agentserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/user/doops/protocol/protocol"
)

type terminalAuditContextKey struct{}

type terminalAuditBinding struct {
	AuditToken  string
	CallGateway GatewayReverseRPCCaller
}

func withTerminalAuditBinding(ctx context.Context, auditToken string, caller GatewayReverseRPCCaller) context.Context {
	auditToken = strings.TrimSpace(auditToken)
	if auditToken == "" || caller == nil {
		return ctx
	}
	return context.WithValue(ctx, terminalAuditContextKey{}, terminalAuditBinding{
		AuditToken:  auditToken,
		CallGateway: caller,
	})
}

func terminalAuditBindingFromContext(ctx context.Context) (terminalAuditBinding, bool) {
	if ctx == nil {
		return terminalAuditBinding{}, false
	}
	b, ok := ctx.Value(terminalAuditContextKey{}).(terminalAuditBinding)
	if !ok || b.AuditToken == "" || b.CallGateway == nil {
		return terminalAuditBinding{}, false
	}
	return b, true
}

const (
	ptyOSC633Prefix       = "\x1b]633;E;"
	ptyOSC133DPrefix      = "\x1b]133;D"
	ptyOSCCarryMaxBytes   = 16 * 1024
	ptyRecentOutMaxBytes  = 512
	ptyEchoWindowMaxBytes = 2048
	ptyInputLineMaxBytes  = 4096
)

var (
	ptyPasswordPromptPattern = regexp.MustCompile(`(?i)(?:password|passphrase|pin|verification\s*code|otp|passcode|secret|enter\s+[^\r\n:]{0,24}(?:key|pass))[^\r\n:]{0,32}:\s*$`)
	ptyAuditCmdSeq           atomic.Uint64
)

// ptyCommandAuditor extracts safe, redacted semantic commands from interactive
// local and SSH PTY sessions while suppressing no-echo secrets (sudo, passwd,
// mysql -p, ssh, stty -echo) and full-screen TUI input (vim/top/less).
//
// For local Bash >= 4.4 with OSC 133 shell integration, commands arrive via
// private OSC 633;E;<histnum>;<b64>\a (stripped before reaching xterm.js) and
// complete with exit code on OSC 133;D;<exit>\a.
//
// For remote SSH PTYs, non-Bash shells, and inner host shells (e.g. interactive
// `nsenter -t 1 ... bash`), commands are reconstructed only when:
//   - alt-screen mode is inactive;
//   - no password prompt is active;
//   - kernel PTY ECHO is enabled (for local PTYs); and
//   - typed bytes were echoed back in PTY stdout (for remote SSH PTYs).
type pendingEchoCommand struct {
	cmd    string
	hostNS bool
	at     time.Time
}

type ptyCommandAuditor struct {
	mu sync.Mutex

	termID     string
	sessionID  string
	targetHost string
	isSSH      bool
	hasOSC133  bool
	ptmx       *os.File

	auditToken  string
	callGateway GatewayReverseRPCCaller
	// testHook allows unit tests to inspect emitted commands without a real WS.
	emitHook func(protocol.AuditSubcommandParams)

	oscCarry       []byte
	lastHistSeq    string
	pendingOSC     string
	pendingStart   time.Time
	pendingHostNS  bool
	inChildCommand bool

	lastEmittedCmd string
	lastEmittedAt  time.Time

	altScreen         bool
	passwordPrompt    bool
	recentOut         []byte
	echoWindow        []byte
	pendingUnverified *pendingEchoCommand
	inputBuf          []byte
	inputEscState     int // 0=normal, 1=after ESC, 2=in CSI
	inputSuppressed   bool
}

func newPTYCommandAuditor(termID, sessionID, targetHost string, isSSH, hasOSC133 bool, ptmx *os.File) *ptyCommandAuditor {
	return &ptyCommandAuditor{
		termID:     termID,
		sessionID:  sessionID,
		targetHost: strings.TrimSpace(targetHost),
		isSSH:      isSSH,
		hasOSC133:  hasOSC133,
		ptmx:       ptmx,
	}
}

func (a *ptyCommandAuditor) BindAudit(token string, caller GatewayReverseRPCCaller) {
	if a == nil || strings.TrimSpace(token) == "" || caller == nil {
		return
	}
	a.mu.Lock()
	a.auditToken = strings.TrimSpace(token)
	a.callGateway = caller
	a.mu.Unlock()
}

// ProcessOutput strips private OSC 633;E markers before bytes enter the client
// buffer, observes OSC 133;D exit markers, tracks alt-screen and password
// prompts, and feeds the echo-verification window.
func (a *ptyCommandAuditor) ProcessOutput(chunk []byte) []byte {
	if a == nil || len(chunk) == 0 {
		return chunk
	}
	a.mu.Lock()
	var toEmit []protocol.AuditSubcommandParams

	data := chunk
	if len(a.oscCarry) > 0 {
		data = append(append([]byte(nil), a.oscCarry...), chunk...)
		a.oscCarry = nil
	}

	cleaned := make([]byte, 0, len(data))
	prefix := []byte(ptyOSC633Prefix)
	i := 0
	for i < len(data) {
		idx := bytes.Index(data[i:], prefix)
		if idx < 0 {
			// Check if tail of data is a partial prefix of "\x1b]633;E;"
			keep := len(data)
			maxTail := len(prefix) - 1
			if len(data)-i < maxTail {
				maxTail = len(data) - i
			}
			for tailLen := maxTail; tailLen > 0; tailLen-- {
				if bytes.Equal(data[len(data)-tailLen:], prefix[:tailLen]) {
					keep = len(data) - tailLen
					a.oscCarry = append([]byte(nil), data[keep:]...)
					break
				}
			}
			cleaned = append(cleaned, data[i:keep]...)
			break
		}
		absIdx := i + idx
		cleaned = append(cleaned, data[i:absIdx]...)

		payloadStart := absIdx + len(prefix)
		endIdx, termLen := findOSCTerminator(data[payloadStart:])
		if endIdx < 0 {
			// Incomplete OSC 633;E sequence spanning chunk boundary.
			if len(data)-absIdx <= ptyOSCCarryMaxBytes {
				a.oscCarry = append([]byte(nil), data[absIdx:]...)
			} else {
				// Overlong malformed sequence: drop carry so memory stays bounded.
				cleaned = append(cleaned, data[absIdx:]...)
			}
			break
		}
		payload := string(data[payloadStart : payloadStart+endIdx])
		if ev, ok := a.handleOSC633ELocked(payload); ok {
			toEmit = append(toEmit, ev)
		}
		i = payloadStart + endIdx + termLen
	}

	// Observe OSC 133;D;<exit> without stripping it from xterm.js output.
	if evs := a.observeOSC133DLocked(cleaned); len(evs) > 0 {
		toEmit = append(toEmit, evs...)
	}

	// Track alt-screen enter/exit.
	a.observeAltScreenLocked(cleaned)

	// Strip ANSI for password prompt & echo-verification windows.
	plain := StripTerminalANSI(string(cleaned))
	if plain != "" {
		a.recentOut = appendBoundedTail(a.recentOut, []byte(plain), ptyRecentOutMaxBytes)
		a.echoWindow = appendBoundedTail(a.echoWindow, []byte(plain), ptyEchoWindowMaxBytes)
		a.updatePasswordPromptLocked()
		// Confirm any single-write/pasted command once its echo arrives on stdout.
		if a.pendingUnverified != nil {
			if time.Since(a.pendingUnverified.at) > 5*time.Second {
				a.pendingUnverified = nil
			} else if a.echoVerifiedLocked(a.pendingUnverified.cmd) {
				cmd := a.pendingUnverified.cmd
				hostNS := a.pendingUnverified.hostNS
				a.pendingUnverified = nil
				if !a.isRecentDuplicateLocked(cmd) {
					toEmit = append(toEmit, a.buildSubcommandLocked(cmd, nil, 0, hostNS))
					a.lastEmittedCmd = cmd
					a.lastEmittedAt = time.Now()
				}
				a.echoWindow = a.echoWindow[:0]
			}
		}
	}

	a.mu.Unlock()
	for _, ev := range toEmit {
		a.dispatchAudit(ev)
	}
	return cleaned
}

// ObserveInput processes keystrokes/paste written into the PTY.
func (a *ptyCommandAuditor) ObserveInput(data []byte) {
	if a == nil || len(data) == 0 {
		return
	}
	canonicalNoEcho := ptyKernelCanonicalNoEcho(a.ptmx)
	hostNS := ptyForegroundInHostNamespace(a.ptmx)

	a.mu.Lock()
	var toEmit []protocol.AuditSubcommandParams

	// Strip bracketed paste wrappers while preserving pasted command bytes.
	cleaned := bytes.ReplaceAll(data, []byte("\x1b[200~"), nil)
	cleaned = bytes.ReplaceAll(cleaned, []byte("\x1b[201~"), nil)

	// When top-level local OSC 133 bash is active and we're NOT inside a child
	// command (like `nsenter ... bash` or `ssh`), OSC 633;E is authoritative.
	// We still clear inputBuf so stale keystrokes don't leak into child commands.
	if a.hasOSC133 && !a.isSSH && !a.inChildCommand {
		a.inputBuf = a.inputBuf[:0]
		a.inputSuppressed = false
		a.pendingUnverified = nil
		a.mu.Unlock()
		return
	}

	if a.altScreen || a.passwordPrompt || canonicalNoEcho {
		a.inputBuf = a.inputBuf[:0]
		a.inputSuppressed = true
		a.pendingUnverified = nil
	}

	for _, b := range cleaned {
		// Handle ANSI escape sequences (arrows, home/end, function keys).
		if a.inputEscState == 1 {
			if b == '[' || b == 'O' {
				a.inputEscState = 2
			} else {
				a.inputEscState = 0
			}
			continue
		}
		if a.inputEscState == 2 {
			if b >= 0x40 && b <= 0x7e {
				a.inputEscState = 0
			}
			continue
		}
		switch b {
		case 0x1b:
			a.inputEscState = 1
		case 0x03, 0x15, 0x04: // Ctrl-C, Ctrl-U, Ctrl-D
			a.inputBuf = a.inputBuf[:0]
			a.inputSuppressed = false
			a.pendingUnverified = nil
		case 0x7f, 0x08: // Backspace / DEL
			if len(a.inputBuf) > 0 {
				_, size := utf8.DecodeLastRune(a.inputBuf)
				if size > 0 && size <= len(a.inputBuf) {
					a.inputBuf = a.inputBuf[:len(a.inputBuf)-size]
				} else {
					a.inputBuf = a.inputBuf[:len(a.inputBuf)-1]
				}
			}
		case '\r', '\n':
			if !a.inputSuppressed && !a.altScreen && !a.passwordPrompt && !canonicalNoEcho {
				line := strings.TrimSpace(string(a.inputBuf))
				if line != "" {
					if a.echoVerifiedLocked(line) {
						if !a.isRecentDuplicateLocked(line) {
							toEmit = append(toEmit, a.buildSubcommandLocked(line, nil, 0, hostNS))
							a.lastEmittedCmd = line
							a.lastEmittedAt = time.Now()
						}
						a.pendingUnverified = nil
						a.echoWindow = a.echoWindow[:0]
					} else {
						// Single-write/pasted command: hold until ProcessOutput sees
						// the PTY actually echo it (un-echoed passwords never match
						// and are dropped on the next line or Flush).
						a.echoWindow = a.echoWindow[:0]
						a.pendingUnverified = &pendingEchoCommand{
							cmd:    line,
							hostNS: hostNS,
							at:     time.Now(),
						}
					}
				}
			} else {
				a.pendingUnverified = nil
				a.echoWindow = a.echoWindow[:0]
			}
			a.inputBuf = a.inputBuf[:0]
			a.inputSuppressed = false
			a.passwordPrompt = false
		case '\t':
			if !a.inputSuppressed && len(a.inputBuf) < ptyInputLineMaxBytes {
				a.inputBuf = append(a.inputBuf, ' ')
			}
		default:
			if b < 0x20 {
				continue
			}
			if !a.inputSuppressed && len(a.inputBuf) < ptyInputLineMaxBytes {
				a.inputBuf = append(a.inputBuf, b)
			}
		}
	}

	a.mu.Unlock()
	for _, ev := range toEmit {
		a.dispatchAudit(ev)
	}
}

// Flush emits any in-flight OSC 633;E command when the PTY exits or shuts down.
func (a *ptyCommandAuditor) Flush(exitCode *int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	var ev *protocol.AuditSubcommandParams
	if a.pendingOSC != "" {
		dur := time.Since(a.pendingStart).Milliseconds()
		if dur < 0 {
			dur = 0
		}
		built := a.buildSubcommandLocked(a.pendingOSC, exitCode, dur, a.pendingHostNS)
		ev = &built
		a.pendingOSC = ""
		a.inChildCommand = false
	}
	a.mu.Unlock()
	if ev != nil {
		a.dispatchAudit(*ev)
	}
}

func (a *ptyCommandAuditor) handleOSC633ELocked(payload string) (protocol.AuditSubcommandParams, bool) {
	seq, encoded, ok := strings.Cut(payload, ";")
	if !ok {
		return protocol.AuditSubcommandParams{}, false
	}
	seq = strings.TrimSpace(seq)
	encoded = strings.TrimSpace(encoded)
	if seq == "" || encoded == "" || seq == a.lastHistSeq {
		return protocol.AuditSubcommandParams{}, false
	}
	var cmd string
	if strings.HasPrefix(encoded, "raw:") {
		cmd = strings.TrimSpace(strings.TrimPrefix(encoded, "raw:"))
	} else {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return protocol.AuditSubcommandParams{}, false
		}
		cmd = strings.TrimSpace(string(decoded))
	}
	if cmd == "" {
		return protocol.AuditSubcommandParams{}, false
	}
	a.lastHistSeq = seq

	var prevEv protocol.AuditSubcommandParams
	hasPrev := false
	if a.pendingOSC != "" {
		dur := time.Since(a.pendingStart).Milliseconds()
		if dur < 0 {
			dur = 0
		}
		prevEv = a.buildSubcommandLocked(a.pendingOSC, nil, dur, a.pendingHostNS)
		hasPrev = true
	}
	a.pendingOSC = cmd
	a.pendingStart = time.Now()
	a.pendingHostNS = ptyForegroundInHostNamespace(a.ptmx)
	a.inChildCommand = true
	a.echoWindow = a.echoWindow[:0]
	a.inputBuf = a.inputBuf[:0]
	a.inputSuppressed = false
	a.lastEmittedCmd = cmd
	a.lastEmittedAt = time.Now()
	return prevEv, hasPrev
}

func (a *ptyCommandAuditor) observeOSC133DLocked(cleaned []byte) []protocol.AuditSubcommandParams {
	prefix := []byte(ptyOSC133DPrefix)
	var out []protocol.AuditSubcommandParams
	search := cleaned
	for {
		idx := bytes.Index(search, prefix)
		if idx < 0 {
			break
		}
		rest := search[idx+len(prefix):]
		endIdx, termLen := findOSCTerminator(rest)
		if endIdx < 0 {
			break
		}
		var codePtr *int
		arg := strings.TrimPrefix(string(rest[:endIdx]), ";")
		if arg != "" {
			if semi := strings.IndexByte(arg, ';'); semi >= 0 {
				arg = arg[:semi]
			}
			if parsed, err := strconv.Atoi(strings.TrimSpace(arg)); err == nil {
				code := parsed
				codePtr = &code
			}
		}
		if a.pendingOSC != "" {
			dur := time.Since(a.pendingStart).Milliseconds()
			if dur < 0 {
				dur = 0
			}
			out = append(out, a.buildSubcommandLocked(a.pendingOSC, codePtr, dur, a.pendingHostNS))
			a.pendingOSC = ""
		}
		a.inChildCommand = false
		search = rest[endIdx+termLen:]
	}
	return out
}

func (a *ptyCommandAuditor) observeAltScreenLocked(cleaned []byte) {
	// Scan in order so enter+exit in the same chunk leaves the final state.
	enterSeqs := [][]byte{[]byte("\x1b[?1049h"), []byte("\x1b[?47h"), []byte("\x1b[?1047h")}
	exitSeqs := [][]byte{[]byte("\x1b[?1049l"), []byte("\x1b[?47l"), []byte("\x1b[?1047l")}
	lastEnter := -1
	for _, s := range enterSeqs {
		if idx := bytes.LastIndex(cleaned, s); idx > lastEnter {
			lastEnter = idx
		}
	}
	lastExit := -1
	for _, s := range exitSeqs {
		if idx := bytes.LastIndex(cleaned, s); idx > lastExit {
			lastExit = idx
		}
	}
	if lastEnter >= 0 && lastEnter > lastExit {
		a.altScreen = true
		a.inputBuf = a.inputBuf[:0]
		a.inputSuppressed = true
	} else if lastExit >= 0 && lastExit > lastEnter {
		a.altScreen = false
		a.inputSuppressed = false
	}
}

func (a *ptyCommandAuditor) updatePasswordPromptLocked() {
	raw := string(a.recentOut)
	// Inspect the last non-empty trailing line (prompt sits on the current line without newline).
	lastLine := raw
	if idx := strings.LastIndexAny(raw, "\r\n"); idx >= 0 {
		lastLine = raw[idx+1:]
	}
	if ptyPasswordPromptPattern.MatchString(lastLine) {
		a.passwordPrompt = true
		a.inputBuf = a.inputBuf[:0]
		a.inputSuppressed = true
	}
}

func (a *ptyCommandAuditor) echoVerifiedLocked(line string) bool {
	// Confirm the PTY actually echoed printable characters from the typed line
	// (when ECHO is disabled for sudo/mysql -p/passwd/ssh/read -s/stty -echo,
	// stdout contains none of the typed characters).
	echoText := string(a.echoWindow)
	if strings.TrimSpace(echoText) == "" {
		return false
	}
	var visible []rune
	for _, r := range line {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) {
			visible = append(visible, r)
		}
	}
	if len(visible) == 0 {
		return false
	}
	// Match runes in order (subsequence) to allow terminal line-wrap/color codes.
	pos := 0
	matched := 0
	for _, r := range echoText {
		if pos < len(visible) && r == visible[pos] {
			matched++
			pos++
		}
	}
	return matched*100 >= len(visible)*60
}

func (a *ptyCommandAuditor) isRecentDuplicateLocked(cmd string) bool {
	return a.lastEmittedCmd != "" && a.lastEmittedCmd == cmd && time.Since(a.lastEmittedAt) < 2*time.Second
}

func (a *ptyCommandAuditor) buildSubcommandLocked(cmd string, exitCode *int, durationMs int64, hostNS bool) protocol.AuditSubcommandParams {
	redacted := RedactSecretText(RedactShellCommandSecrets(cmd))
	status := "success"
	ec := 0
	hasEC := false
	if exitCode != nil {
		ec = *exitCode
		hasEC = true
		if ec != 0 {
			status = "error"
		}
	}
	execDomain := "container"
	if a.isSSH {
		execDomain = "ssh"
	}
	if hostNS {
		execDomain = "host"
	} else if ok, _ := protocol.ClassifyHostAccess(redacted); ok {
		execDomain = "host"
	}
	source := "echo_verified"
	if a.hasOSC133 && !a.isSSH {
		source = "shell_hook"
	}
	seq := ptyAuditCmdSeq.Add(1)
	return protocol.AuditSubcommandParams{
		Token:       a.auditToken,
		Surface:     "pty",
		Action:      "terminal:exec",
		ExecDomain:  execDomain,
		TargetHost:  a.targetHost,
		Command:     redacted,
		Status:      status,
		ExitCode:    ec,
		HasExitCode: hasEC,
		DurationMs:  durationMs,
		ToolCallID:  fmt.Sprintf("pty-%s-%d", a.termID, seq),
		SessionID:   a.sessionID,
		TermID:      a.termID,
		Source:      source,
	}
}

func (a *ptyCommandAuditor) dispatchAudit(ev protocol.AuditSubcommandParams) {
	a.mu.Lock()
	hook := a.emitHook
	token := a.auditToken
	caller := a.callGateway
	a.mu.Unlock()
	if ev.Token == "" {
		ev.Token = token
	}
	if hook != nil {
		hook(ev)
		return
	}
	if ev.Token == "" || caller == nil {
		return
	}
	go func(payload protocol.AuditSubcommandParams) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = caller(ctx, protocol.GatewayAuditSubcommandMethod, payload)
	}(ev)
}

func findOSCTerminator(b []byte) (endIdx int, termLen int) {
	for i := 0; i < len(b); i++ {
		if b[i] == 0x07 {
			return i, 1
		}
		if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
			return i, 2
		}
	}
	return -1, 0
}

func appendBoundedTail(dst, src []byte, maxBytes int) []byte {
	if maxBytes <= 0 || len(src) == 0 {
		return dst
	}
	if len(src) >= maxBytes {
		return append(dst[:0], src[len(src)-maxBytes:]...)
	}
	dst = append(dst, src...)
	if overflow := len(dst) - maxBytes; overflow > 0 {
		copy(dst, dst[overflow:])
		dst = dst[:maxBytes]
	}
	return dst
}

// emitSessionSubcommandAuditAsync looks up the active Gateway reverse-RPC
// binding for sessionID and fires a non-blocking gateway/audit/subcommand call.
func emitSessionSubcommandAuditAsync(sessionID string, params protocol.AuditSubcommandParams) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	InventorySearchBroker.Lock()
	binding, ok := InventorySearchBroker.BySession[sessionID]
	InventorySearchBroker.Unlock()
	if !ok || binding.SearchToken == "" || binding.CallGateway == nil {
		return
	}
	params.Token = binding.SearchToken
	if params.SessionID == "" {
		params.SessionID = sessionID
	}
	go func(caller GatewayReverseRPCCaller, payload protocol.AuditSubcommandParams) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = caller(ctx, protocol.GatewayAuditSubcommandMethod, payload)
	}(binding.CallGateway, params)
}

// buildDoagentToolSubcommandAudit builds a redacted Gateway sub-command audit
// payload for an AI turn tool call (covering both Web ACP and CLI ask/apply).
// Returns ok=false for pure read-only helpers or tools that emit their own
// authoritative Gateway audit row (mcp_doops_ssh_exec, mcp_doops_skill_exec).
func buildDoagentToolSubcommandAudit(sessionID string, trace DoagentToolTrace) (protocol.AuditSubcommandParams, bool) {
	tool := strings.TrimSpace(trace.ToolName)
	if tool == "" {
		return protocol.AuditSubcommandParams{}, false
	}
	lowerTool := strings.ToLower(tool)
	// Skip read-only discovery tools and tools that already write their own
	// dedicated Gateway audit event (preventing duplicate rows).
	switch lowerTool {
	case "read", "glob", "grep", "ls", "todoread", "todowrite",
		"inventory_search", "mcp_doops_inventory_search",
		"monitor_read", "mcp_doops_monitor_read",
		"mcp_doops_ssh_exec", "ssh_exec",
		"mcp_doops_skill_exec", "skill_exec":
		return protocol.AuditSubcommandParams{}, false
	}

	var inputMap map[string]any
	if len(trace.InputJSON) > 0 {
		_ = json.Unmarshal(trace.InputJSON, &inputMap)
	}

	channel := "ai_tool"
	cmd := ""
	switch {
	case strings.EqualFold(tool, "Bash"):
		channel = "ai_bash"
		if raw, ok := inputMap["command"].(string); ok {
			cmd = strings.TrimSpace(raw)
		}
		if cmd == "" {
			if raw, ok := inputMap["cmd"].(string); ok {
				cmd = strings.TrimSpace(raw)
			}
		}
	case strings.EqualFold(tool, "Write") || strings.EqualFold(tool, "Edit") || strings.EqualFold(tool, "MultiEdit"):
		path := ""
		for _, k := range []string{"file_path", "path", "target"} {
			if v, ok := inputMap[k].(string); ok && strings.TrimSpace(v) != "" {
				path = strings.TrimSpace(v)
				break
			}
		}
		if path != "" {
			cmd = tool + " " + path
		} else {
			cmd = tool
		}
	default:
		// Structured MCP tools (e.g. mcp_doops_helm, k8s, etc.)
		parts := []string{tool}
		for _, k := range []string{"operation", "op", "action", "release", "namespace", "resource", "name", "host", "path"} {
			if v, ok := inputMap[k].(string); ok && strings.TrimSpace(v) != "" {
				parts = append(parts, k+"="+strings.TrimSpace(v))
			}
		}
		cmd = strings.Join(parts, " ")
	}
	if strings.TrimSpace(cmd) == "" {
		return protocol.AuditSubcommandParams{}, false
	}

	status := "success"
	errMsg := ""
	ec := 0
	hasEC := false
	if trace.ExitCode != nil {
		ec = int(*trace.ExitCode)
		hasEC = true
	}
	if trace.policyDenial != "" {
		status = "blocked"
		errMsg = trace.policyDenial
	} else if trace.Status == "failed" {
		status = "error"
		errMsg = strings.TrimSpace(trace.ErrorCode)
		if errMsg == "" && hasEC {
			errMsg = fmt.Sprintf("exit=%d", ec)
		}
	} else if hasEC && ec != 0 {
		status = "error"
	}

	redactedCmd := RedactSecretText(RedactShellCommandSecrets(cmd))
	execDomain := "container"
	if hostAccess, _ := protocol.ClassifyHostAccess(redactedCmd); hostAccess {
		execDomain = "host"
	}
	return protocol.AuditSubcommandParams{
		Surface:     channel,
		Action:      "ai:exec",
		ToolName:    tool,
		ExecDomain:  execDomain,
		Command:     redactedCmd,
		Status:      status,
		ExitCode:    ec,
		HasExitCode: hasEC,
		Error:       errMsg,
		ToolCallID:  strings.TrimSpace(trace.ToolCallID),
		SessionID:   sessionID,
	}, true
}
