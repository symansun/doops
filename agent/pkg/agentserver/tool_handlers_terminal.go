package agentserver

// doops_terminal 的 Agent 端实现：把 PTY 会话的生命周期暴露成普通工具调用。
//
// 语义约定：
//   - op=open  启动 shell，返回 term 与初始 cursor；
//   - op=input 把 base64 字节原样写进 PTY（键盘输入、粘贴、Ctrl-C 都是字节流）；
//   - op=read  从 cursor 起取新输出，返回新的 cursor；输出已 base64 编码，
//     避免多字节字符被 JSON 字符串编码破坏；
//   - op=resize 更新 PTY 尺寸；op=close 结束会话。

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
)

const TerminalInputSourceAISuggestion = "ai_suggestion"

// terminalToolParams 扩展 api.TerminalParams，支持长轮询 wait_ms 与输入来源标记。
type TerminalToolParams struct {
	api.TerminalParams
	WaitMS       int    `json:"wait_ms,omitempty"`
	Source       string `json:"source,omitempty"`
	SuggestionID string `json:"suggestion_id,omitempty"`
}

// normalizeTerminalSuggestionCommand 从 AI 建议插入的 PTY 字节流中剥离
// bracketed paste 包装与控制前缀，还原待校验的命令文本。
func NormalizeTerminalSuggestionCommand(payload []byte) string {
	text := string(payload)
	text = strings.ReplaceAll(text, "\x1b[200~", "")
	text = strings.ReplaceAll(text, "\x1b[201~", "")
	text = strings.TrimLeft(text, "\x15") // Ctrl-U 清行前缀
	return strings.TrimSpace(strings.TrimRight(text, "\r\n"))
}

func SanitizeTerminalSuggestionID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			if b.Len() >= 64 {
				break
			}
		}
	}
	return b.String()
}

func (gw *Gateway) HandleToolTerminal(call ToolInvocation) {
	reqID, writeJSON := call.ReqID, call.WriteJSON
	var args TerminalToolParams
	if err := json.Unmarshal(call.Args, &args); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		return
	}

	sessionID := strings.TrimSpace(args.SessionID)
	if sessionID == "" {
		sessionID = call.SessionID
	}
	if sessionID == "" {
		writeJSON(BuildErrorResponse(reqID, -32602, "session_id is required for terminal calls"))
		return
	}

	if gw.Terminals == nil {
		writeJSON(BuildErrorResponse(reqID, -32603, "terminal support is not initialized"))
		return
	}

	switch strings.ToLower(strings.TrimSpace(args.Op)) {
	case "open":
		var (
			session *TerminalSession
			err     error
		)
		if strings.TrimSpace(args.SSHHost) != "" {
			spec, _, specErr := BuildSSHDialSpec(api.SSHParams{
				Host:     args.SSHHost,
				Port:     args.SSHPort,
				Username: args.SSHUsername,
			})
			if specErr != nil {
				writeJSON(BuildErrorResponse(reqID, -32602, specErr.Error()))
				return
			}
			spec.StrictHostKey = strings.ToLower(strings.TrimSpace(args.SSHStrictHostKey))
			spec.KnownHostsFile = args.SSHKnownHostsFile
			spec.ProxyJump = args.SSHProxyJump
			spec.HostKeyMode = args.SSHHostKeyMode
			for _, hop := range args.SSHJumpHops {
				h := SshJumpHopSpec{Host: strings.TrimSpace(hop.Host), Port: hop.Port, Username: strings.TrimSpace(hop.Username), AuthHandle: strings.TrimSpace(hop.AuthHandle), StrictHostKey: hop.StrictHostKey, KnownHostsFile: hop.KnownHostsFile, HostKeyMode: hop.HostKeyMode}
				h.Password = hop.Password
				if hop.PrivateKeyPEM != "" {
					h.PrivateKeyPEM = []byte(hop.PrivateKeyPEM)
				}
				if hop.Passphrase != "" {
					h.Passphrase = []byte(hop.Passphrase)
				}
				if hop.ConnectTimeoutSec > 0 {
					h.ConnectTimeout = time.Duration(hop.ConnectTimeoutSec) * time.Second
				}
				spec.JumpHops = append(spec.JumpHops, h)
			}
			if strings.TrimSpace(args.SSHAuthHandle) != "" {
				consumed, authErr := consumeSSHAuthHandle(args.SSHAuthHandle)
				if authErr != nil {
					writeJSON(BuildErrorResponse(reqID, -32603, authErr.Error()))
					return
				}
				defer consumed.Wipe()
				if spec.Username == "" && consumed.Username != "" {
					spec.Username = consumed.Username
				}
				spec.Password = consumed.Password
				spec.PrivateKeyPEM = consumed.PrivateKey
				spec.Passphrase = consumed.Passphrase
			}
			wipeJumpHops, jumpAuthErr := consumeSSHJumpHopHandles(&spec)
			if jumpAuthErr != nil {
				writeJSON(BuildErrorResponse(reqID, -32603, jumpAuthErr.Error()))
				return
			}
			defer wipeJumpHops()
			session, err = gw.Terminals.openSSH(call.Ctx, sessionID, spec, args.Cols, args.Rows)
		} else {
			session, err = gw.Terminals.Open(sessionID, args.Cols, args.Rows)
		}
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
			return
		}
		if binding, ok := terminalAuditBindingFromContext(call.Ctx); ok && session.auditor != nil {
			session.auditor.BindAudit(binding.AuditToken, binding.CallGateway)
		}
		writeJSON(BuildSuccessResponse(reqID, terminalJSON(map[string]interface{}{
			"ok":       true,
			"term":     session.Id,
			"cursor":   session.Base,
			"cols":     session.cols,
			"rows":     session.rows,
			"alive":    true,
			"cwd":      session.InitialCwd,
			"features": terminalFeatures(session.ShellIntegration),
		})))

	case "input":
		payload, err := base64.StdEncoding.DecodeString(args.Data)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, "data must be base64 encoded"))
			return
		}
		source := strings.ToLower(strings.TrimSpace(args.Source))
		suggestionID := SanitizeTerminalSuggestionID(args.SuggestionID)
		if source == TerminalInputSourceAISuggestion {
			cmdText := NormalizeTerminalSuggestionCommand(payload)
			if cmdText != "" {
				if err := dispatcher.Check(cmdText); err != nil {
					if call.WritePolicyDenial != nil && call.WritePolicyDenial(err) {
						return
					}
					writeJSON(BuildErrorResponse(reqID, -32003, err.Error()))
					return
				}
			}
		}
		if err := gw.Terminals.Write(sessionID, args.Term, payload); err != nil {
			if errors.Is(err, ErrTerminalInputTooLarge) {
				writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
			} else {
				writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
			}
			return
		}
		// Never write raw keystrokes (which may include sudo/ssh passwords) to
		// local disk; semantic PTY commands are audited safely by ptyCommandAuditor.
		if source == TerminalInputSourceAISuggestion {
			if summary := RedactSecretText(RedactShellCommandSecrets(terminalAuditSummary(payload))); summary != "" {
				prefix := "terminal input[ai_suggestion]: "
				if suggestionID != "" {
					prefix = "terminal input[ai_suggestion:" + suggestionID + "]: "
				}
				writeSessionCommandAudit(sessionID, prefix+summary, nil)
			}
		}
		writeJSON(BuildSuccessResponse(reqID, terminalJSON(map[string]interface{}{
			"ok":   true,
			"term": args.Term,
		})))

	case "read":
		cursor := args.Cursor
		if cursor < 0 {
			cursor = 0
		}
		session, lookupErr := gw.Terminals.lookup(sessionID, args.Term)
		if lookupErr != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, lookupErr.Error()))
			return
		}
		if binding, ok := terminalAuditBindingFromContext(call.Ctx); ok && session.auditor != nil {
			session.auditor.BindAudit(binding.AuditToken, binding.CallGateway)
		}
		wait := ClampTerminalReadWait(args.WaitMS)
		var (
			data      []byte
			next      int64
			truncated bool
			alive     bool
			code      int
		)
		if wait > 0 {
			data, next, truncated, alive, code = session.ReadWait(call.Ctx, cursor, wait)
		} else {
			data, next, truncated, alive, code = session.ReadFrom(cursor)
		}
		writeJSON(BuildSuccessResponse(reqID, terminalJSON(map[string]interface{}{
			"ok":        true,
			"term":      args.Term,
			"cursor":    next,
			"data":      base64.StdEncoding.EncodeToString(data),
			"alive":     alive,
			"exit":      code,
			"truncated": truncated,
			"features":  terminalFeatures(session.ShellIntegration),
		})))

	case "resize":
		if err := gw.Terminals.Resize(sessionID, args.Term, args.Cols, args.Rows); err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
			return
		}
		writeJSON(BuildSuccessResponse(reqID, terminalJSON(map[string]interface{}{
			"ok":   true,
			"term": args.Term,
		})))

	case "close":
		if err := gw.Terminals.Close(sessionID, args.Term); err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
			return
		}
		writeJSON(BuildSuccessResponse(reqID, terminalJSON(map[string]interface{}{
			"ok":   true,
			"term": args.Term,
		})))

	default:
		writeJSON(BuildErrorResponse(reqID, -32602, "unsupported terminal op: use open|input|read|resize|close"))
	}
}

func terminalJSON(payload map[string]interface{}) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "{\"ok\":false,\"error\":\"encode failed\"}"
	}
	return string(encoded)
}

// terminalAuditSummary 只把可见字符写进审计，避免控制序列污染审计日志。
func terminalAuditSummary(payload []byte) string {
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == 10 || r == 9 { // \n 与 \t 保留为空格分隔
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, trimmed)
	if runes := []rune(cleaned); len(runes) > 200 {
		cleaned = string(runes[:200])
	}
	return strings.TrimSpace(cleaned)
}
