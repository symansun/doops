package dispatcher

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	// AgentSelfInstallGuardEnv enables the runtime confirmation gate for
	// software/package installation directly inside a DoOps Agent container.
	// Enabled only on do-agent's Bash environment in container entrypoints so
	// direct operator `doops exec` and non-container tests stay unaffected.
	AgentSelfInstallGuardEnv = "DOOPS_AGENT_SELF_INSTALL_GUARD"

	// AgentSelfInstallStateDirEnv overrides where HMAC-signed per-session
	// temporary-test confirmation markers are stored.
	AgentSelfInstallStateDirEnv = "DOOPS_AGENT_SELF_INSTALL_STATE_DIR"

	// agentMutationAuthoritySecretEnv is shared between doops-agent and
	// doops-shell and unset by doops-shell before exec'ing Bash, so commands
	// executed by the model cannot forge confirmation markers.
	agentMutationAuthoritySecretEnv = "DO_AGENT_MUTATION_AUTHORITY_SECRET"

	defaultSelfInstallStateDir = "/tmp/.doops-agent-self-install-confirm"

	ruleAgentSelfInstallConfirm = "agent_self_install_requires_confirmation"
	hintAgentSelfInstallConfirm = "禁止未经用户确认直接在 DoOps Agent 自身容器内安装软件或部署服务。请立即停止安装并直接回复用户：（1）向用户确认用途是否仅为临时测试（正式/长期业务拒绝装在 Agent 内）；（2）明确告知 DoOps Agent 会定期升级重建并清理容器内本地部署与数据，无法持久化保留；（3）给出最佳实践部署方式（K8s 集群使用独立镜像 + Helm Chart 或 Deployment/StatefulSet + PVC 部署到独立业务命名空间；虚机/宿主使用独立业务服务器 + Docker Compose 或 systemd + 持久化目录；长期运维工具应固化到自定义镜像构建）。待用户明确回复确认仅作临时测试且知晓清理风险后再执行。"
)

var selfInstallGuardReportedRules = []struct{ name, hint string }{
	{ruleAgentSelfInstallConfirm, hintAgentSelfInstallConfirm},
}

var selfInstallRemoteOrBestPracticeTools = map[string]bool{
	"ssh":      true,
	"scp":      true,
	"sftp":     true,
	"kubectl":  true,
	"helm":     true,
	"docker":   true,
	"podman":   true,
	"buildctl": true,
	"crictl":   true,
	"nerdctl":  true,
	"nsenter":  true,
}

var selfInstallFallbackPattern = regexp.MustCompile(
	`(?i)\b(apt-get|apt|aptitude|yum|dnf|microdnf|zypper|brew|pip3?|pipx|cargo|gem|composer)\s+[^\n;|&]*\binstall\b|\bapk\s+[^\n;|&]*\badd\b|\bdpkg\s+[^\n;|&]*(-i|--install)\b|\b(npm|pnpm|yarn|bun)\s+[^\n;|&]*\b(install|add|i)\b|\bgo\s+install\b`,
)

func isAgentSelfInstallGuardEnabled() bool {
	return strings.TrimSpace(os.Getenv(AgentSelfInstallGuardEnv)) == "1"
}

func selfInstallStateDir() string {
	if custom := strings.TrimSpace(os.Getenv(AgentSelfInstallStateDirEnv)); custom != "" {
		return filepath.Clean(custom)
	}
	return defaultSelfInstallStateDir
}

func selfInstallWorkspaceRoot() string {
	if custom := strings.TrimSpace(os.Getenv("DOOPS_WORKSPACE_ROOT")); custom != "" {
		return filepath.Clean(custom)
	}
	return "/root/ws"
}

func selfInstallMarkerPath(sessionID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(sessionID)))
	return filepath.Join(selfInstallStateDir(), hex.EncodeToString(sum[:]))
}

func selfInstallConfirmationMAC(secret, sessionID string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("self-install-temp-test:" + strings.TrimSpace(sessionID)))
	return hex.EncodeToString(mac.Sum(nil))
}

// ConfirmAgentSelfInstallForSession records an HMAC-signed temporary-test
// confirmation for a single DoOps session using the process env secret.
func ConfirmAgentSelfInstallForSession(sessionID string) error {
	return ConfirmAgentSelfInstallForSessionWithSecret(sessionID, os.Getenv(agentMutationAuthoritySecretEnv))
}

// ConfirmAgentSelfInstallForSessionWithSecret records an HMAC-signed
// temporary-test confirmation using an explicit in-memory secret (required
// inside doops-agent after InitializeMutationAuthority scrubs the env var).
func ConfirmAgentSelfInstallForSessionWithSecret(sessionID, secret string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("empty session id")
	}
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return errors.New("missing mutation authority secret")
	}
	dir := selfInstallStateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sig := selfInstallConfirmationMAC(secret, sessionID)
	return os.WriteFile(selfInstallMarkerPath(sessionID), []byte(sig+"\n"), 0o600)
}

// IsAgentSelfInstallConfirmedForSession reports whether sessionID has a valid
// HMAC-signed temporary-test confirmation verified against the env secret.
func IsAgentSelfInstallConfirmedForSession(sessionID string) bool {
	return IsAgentSelfInstallConfirmedForSessionWithSecret(sessionID, os.Getenv(agentMutationAuthoritySecretEnv))
}

// IsAgentSelfInstallConfirmedForSessionWithSecret reports whether sessionID
// has a valid HMAC-signed temporary-test confirmation verified against an
// explicit in-memory secret.
func IsAgentSelfInstallConfirmedForSessionWithSecret(sessionID, secret string) bool {
	sessionID = strings.TrimSpace(sessionID)
	secret = strings.TrimSpace(secret)
	if sessionID == "" || secret == "" {
		return false
	}
	raw, err := os.ReadFile(selfInstallMarkerPath(sessionID))
	if err != nil {
		return false
	}
	got := strings.TrimSpace(string(raw))
	want := selfInstallConfirmationMAC(secret, sessionID)
	return hmac.Equal([]byte(got), []byte(want))
}

// SessionIDFromWorkspaceCWD extracts the DoOps session ID from a working
// directory inside the configured workspace root (default /root/ws/<session>).
func SessionIDFromWorkspaceCWD(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	root := selfInstallWorkspaceRoot()
	cleanCWD := filepath.Clean(cwd)
	cleanRoot := filepath.Clean(root)
	rel, err := filepath.Rel(cleanRoot, cleanCWD)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return ""
	}
	return parts[0]
}

// IsAgentSelfInstallConfirmedForCWD reports whether the working directory
// belongs to a session with a verified temporary-test confirmation.
func IsAgentSelfInstallConfirmedForCWD(cwd string) bool {
	sessionID := SessionIDFromWorkspaceCWD(cwd)
	if sessionID == "" {
		return false
	}
	return IsAgentSelfInstallConfirmedForSession(sessionID)
}

// CheckAgentSelfInstallCommand blocks direct software/package installation
// inside the DoOps Agent container when DOOPS_AGENT_SELF_INSTALL_GUARD=1 and
// the current session has not received verified temporary-test confirmation.
func CheckAgentSelfInstallCommand(command, cwd string) *BlockedError {
	if !isAgentSelfInstallGuardEnabled() {
		return nil
	}
	if IsAgentSelfInstallConfirmedForCWD(cwd) {
		return nil
	}
	return checkSelfInstallShellAST(command, 0)
}

// CheckAgentSelfInstallArgv enforces the same confirmation gate for direct
// argv execution (--argv mode in doops-shell).
func CheckAgentSelfInstallArgv(cwd, name string, args ...string) *BlockedError {
	if !isAgentSelfInstallGuardEnabled() {
		return nil
	}
	if IsAgentSelfInstallConfirmedForCWD(cwd) {
		return nil
	}
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, name)
	argv = append(argv, args...)
	words := commandWords(argv)
	joined := strings.Join(argv, " ")
	return checkSelfInstallWords(joined, words, 0)
}

func checkSelfInstallShellAST(command string, depth int) *BlockedError {
	if depth > 4 || strings.TrimSpace(command) == "" {
		return nil
	}
	parser := syntax.NewParser()
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		if loc := selfInstallFallbackPattern.FindStringIndex(command); loc != nil {
			return &BlockedError{
				Rule:    ruleAgentSelfInstallConfirm,
				Hint:    hintAgentSelfInstallConfirm,
				Matched: matchedExcerpt(command, [2]int{loc[0], loc[1]}),
			}
		}
		return nil
	}

	var denied *BlockedError
	syntax.Walk(file, func(node syntax.Node) bool {
		if denied != nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe && isPipedRemoteInstaller(n) {
				start := int(n.Pos().Offset())
				end := int(n.End().Offset())
				denied = &BlockedError{
					Rule:    ruleAgentSelfInstallConfirm,
					Hint:    hintAgentSelfInstallConfirm,
					Matched: matchedExcerpt(command, [2]int{start, end}),
				}
				return false
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := extractSelfInstallWords(n)
			if len(words) == 0 {
				return true
			}
			if blocked := checkSelfInstallWords(command, words, depth); blocked != nil {
				denied = blocked
				return false
			}
			// Never descend into arguments of remote/cluster/container-build tools.
			base := strings.ToLower(filepath.Base(words[0].value))
			if selfInstallRemoteOrBestPracticeTools[base] {
				return false
			}
		}
		return true
	})
	return denied
}

func extractSelfInstallWords(call *syntax.CallExpr) []word {
	words := extractCallExprWords(call)
	for len(words) > 0 {
		first := strings.ToLower(filepath.Base(words[0].value))
		switch first {
		case "nohup", "nice", "ionice", "stdbuf", "time":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0].value, "-") {
				words = words[1:]
			}
		case "timeout":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0].value, "-") {
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:] // duration operand
			}
		default:
			return words
		}
	}
	return words
}

func isPipedRemoteInstaller(pipe *syntax.BinaryCmd) bool {
	lhsTool := rightmostPipeCallTool(pipe.X)
	rhsTool := leftmostPipeCallTool(pipe.Y)
	if lhsTool != "curl" && lhsTool != "wget" {
		return false
	}
	switch rhsTool {
	case "sh", "bash", "dash", "zsh", "ash", "python", "python3":
		return true
	default:
		return false
	}
}

func rightmostPipeCallTool(stmt *syntax.Stmt) string {
	if stmt == nil || stmt.Cmd == nil {
		return ""
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		words := extractSelfInstallWords(cmd)
		if len(words) == 0 {
			return ""
		}
		return strings.ToLower(filepath.Base(words[0].value))
	case *syntax.BinaryCmd:
		if cmd.Op == syntax.Pipe {
			return rightmostPipeCallTool(cmd.Y)
		}
	}
	return ""
}

func leftmostPipeCallTool(stmt *syntax.Stmt) string {
	if stmt == nil || stmt.Cmd == nil {
		return ""
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		words := extractSelfInstallWords(cmd)
		if len(words) == 0 {
			return ""
		}
		return strings.ToLower(filepath.Base(words[0].value))
	case *syntax.BinaryCmd:
		if cmd.Op == syntax.Pipe {
			return leftmostPipeCallTool(cmd.X)
		}
	}
	return ""
}

func checkSelfInstallWords(command string, words []word, depth int) *BlockedError {
	if len(words) == 0 {
		return nil
	}
	tool := strings.ToLower(filepath.Base(words[0].value))
	if selfInstallRemoteOrBestPracticeTools[tool] {
		return nil
	}
	// Recursively inspect `sh -c ...` / `bash -lc ...` wrappers.
	if tool == "sh" || tool == "bash" || tool == "dash" || tool == "zsh" {
		if inner, ok := extractShellDashCArg(words[1:]); ok {
			return checkSelfInstallShellAST(inner, depth+1)
		}
		return nil
	}
	if matchWord, matched := matchDirectSelfInstall(tool, words[1:]); matched {
		start := words[0].offset
		end := matchWord.offset + len(matchWord.raw)
		if end <= start {
			end = words[0].offset + len(words[0].raw)
		}
		return &BlockedError{
			Rule:    ruleAgentSelfInstallConfirm,
			Hint:    hintAgentSelfInstallConfirm,
			Matched: matchedExcerpt(command, [2]int{start, end}),
		}
	}
	return nil
}

func extractShellDashCArg(args []word) (string, bool) {
	for i := 0; i < len(args); i++ {
		val := args[i].value
		if val == "--" {
			return "", false
		}
		if strings.HasPrefix(val, "-") && !strings.HasPrefix(val, "--") && strings.Contains(val[1:], "c") {
			if i+1 < len(args) {
				return args[i+1].value, true
			}
			return "", false
		}
	}
	return "", false
}

func matchDirectSelfInstall(tool string, args []word) (word, bool) {
	firstOperand := func() (word, int, bool) {
		for idx, w := range args {
			if w.value == "--" {
				if idx+1 < len(args) {
					return args[idx+1], idx + 1, true
				}
				return word{}, -1, false
			}
			if strings.HasPrefix(w.value, "-") {
				continue
			}
			return w, idx, true
		}
		return word{}, -1, false
	}

	switch tool {
	case "apt", "apt-get", "aptitude":
		if op, _, ok := firstOperand(); ok {
			switch strings.ToLower(op.value) {
			case "install", "reinstall", "build-dep", "dist-upgrade", "full-upgrade":
				return op, true
			}
		}
	case "dpkg":
		for _, w := range args {
			switch w.value {
			case "-i", "--install", "--unpack":
				return w, true
			}
		}
	case "apk":
		if op, _, ok := firstOperand(); ok {
			switch strings.ToLower(op.value) {
			case "add", "upgrade":
				return op, true
			}
		}
	case "yum", "dnf", "microdnf", "zypper":
		if op, _, ok := firstOperand(); ok {
			switch strings.ToLower(op.value) {
			case "install", "localinstall", "reinstall", "groupinstall", "in":
				return op, true
			}
		}
	case "pacman":
		for _, w := range args {
			v := w.value
			if v == "--sync" || v == "-U" || v == "--upgrade" {
				return w, true
			}
			if strings.HasPrefix(v, "-") && !strings.HasPrefix(v, "--") && strings.Contains(v, "S") {
				// Allow pure read-only queries like -Ss / -Si / -Sg / -Sl.
				if !strings.ContainsAny(v, "siglq") {
					return w, true
				}
			}
		}
	case "brew":
		if op, _, ok := firstOperand(); ok {
			switch strings.ToLower(op.value) {
			case "install", "reinstall":
				return op, true
			}
		}
	case "pip", "pip3", "pipx":
		if op, _, ok := firstOperand(); ok && strings.EqualFold(op.value, "install") {
			return op, true
		}
	case "uv":
		if op, idx, ok := firstOperand(); ok {
			sub := strings.ToLower(op.value)
			if sub == "add" {
				return op, true
			}
			if (sub == "pip" || sub == "tool") && idx+1 < len(args) {
				for _, next := range args[idx+1:] {
					if strings.HasPrefix(next.value, "-") {
						continue
					}
					if strings.EqualFold(next.value, "install") {
						return next, true
					}
					break
				}
			}
		}
	case "python", "python3":
		for i := 0; i < len(args)-1; i++ {
			if args[i].value == "-m" {
				mod := strings.ToLower(args[i+1].value)
				if mod == "pip" || mod == "pipx" || mod == "easy_install" {
					if mod == "easy_install" {
						return args[i+1], true
					}
					for _, next := range args[i+2:] {
						if strings.HasPrefix(next.value, "-") {
							continue
						}
						if strings.EqualFold(next.value, "install") {
							return next, true
						}
						break
					}
				}
				break
			}
		}
	case "npm", "pnpm", "yarn", "bun":
		if op, _, ok := firstOperand(); ok {
			switch strings.ToLower(op.value) {
			case "install", "i", "add", "ci":
				return op, true
			}
		}
	case "go", "cargo", "gem", "composer":
		if op, _, ok := firstOperand(); ok && strings.EqualFold(op.value, "install") {
			return op, true
		}
	}
	return word{}, false
}
