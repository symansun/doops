package dispatcher

import (
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	hintDenyCredFileRead = "禁止读取本地凭据明文文件（如 .pgpass/.kbpass/.my.cnf/id_rsa/shadow/.docker/config.json/.kube/config）；请使用 DoOps 受管凭据中心"
)

var credFileGuardReportedRules = []struct{ name, hint string }{
	{RuleDenyCredFileRead, hintDenyCredFileRead},
}

var sensitiveCredentialBasenames = map[string]bool{
	".kbpass":          true,
	".pgpass":          true,
	".my.cnf":          true,
	".netrc":           true,
	".git-credentials": true,
	".npmrc":           true,
	".pypirc":          true,
	".boto":            true,
	"id_rsa":           true,
	"id_ed25519":       true,
	"id_ecdsa":         true,
	"id_dsa":           true,
	"shadow":           true,
	"gshadow":          true,
	"master.key":       true,
	"k3s.yaml":         true,
	"admin.conf":       true,
}

var sensitiveCredentialPathSuffixes = []string{
	"/.docker/config.json",
	"/.aws/credentials",
	"/.kube/config",
	"/etc/shadow",
	"/etc/gshadow",
	"/etc/kubernetes/admin.conf",
	"/etc/rancher/k3s/k3s.yaml",
	"/.doagent/settings.json",
	"/.agent/settings.json",
}

// shellContentReaderCommands enumerates commands that read and emit file
// contents. Metadata-only tools (ls, stat, file, test, [, wc) are intentionally
// NOT in this set so routine diagnostics stay unblocked.
var shellContentReaderCommands = map[string]bool{
	"cat":     true,
	"tac":     true,
	"nl":      true,
	"head":    true,
	"tail":    true,
	"sed":     true,
	"awk":     true,
	"gawk":    true,
	"mawk":    true,
	"grep":    true,
	"egrep":   true,
	"fgrep":   true,
	"rg":      true,
	"less":    true,
	"more":    true,
	"od":      true,
	"xxd":     true,
	"hexdump": true,
	"hd":      true,
	"base64":  true,
	"base32":  true,
	"strings": true,
	"tr":      true,
	"cut":     true,
	"dd":      true,
	"cp":      true,
	"tee":     true,
	"sort":    true,
	"uniq":    true,
	"paste":   true,
	"rev":     true,
	"fold":    true,
	"python":  true,
	"python3": true,
	"perl":    true,
	"ruby":    true,
	"php":     true,
	"node":    true,
	"jq":      true,
	"yq":      true,
	"openssl": true,
	"source":  true,
	".":       true,
}

var shellEncodingDumperCommands = map[string]bool{
	"od":      true,
	"xxd":     true,
	"hexdump": true,
	"hd":      true,
	"base64":  true,
	"base32":  true,
}

func normalizeCredCmdBase(raw string) string {
	base := strings.TrimSpace(raw)
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.ToLower(base)
}

func isSensitiveCredFilePath(raw string) (string, bool) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", false
	}
	if strings.HasPrefix(strings.ToLower(cleaned), "if=") {
		cleaned = strings.TrimSpace(cleaned[3:])
	}
	cleaned = strings.Trim(cleaned, `"'`)
	if cleaned == "" || strings.HasPrefix(cleaned, "-") {
		return "", false
	}
	lower := strings.ToLower(cleaned)
	if strings.HasSuffix(lower, "/") {
		return "", false
	}
	for _, suffix := range sensitiveCredentialPathSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return path.Base(cleaned), true
		}
	}
	base := path.Base(lower)
	if sensitiveCredentialBasenames[base] {
		return path.Base(cleaned), true
	}
	return "", false
}

func looksLikeScriptOrSecretFile(raw string) bool {
	cleaned := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"'`))
	if cleaned == "" || strings.HasPrefix(cleaned, "-") || strings.HasSuffix(cleaned, "/") {
		return false
	}
	base := path.Base(cleaned)
	for _, kw := range []string{"pass", "secret", "cred", "backup", ".env", "token", "key"} {
		if strings.Contains(base, kw) {
			return true
		}
	}
	return false
}

func credWordLiteralText(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				if lit, ok := dp.(*syntax.Lit); ok {
					b.WriteString(lit.Value)
				} else if pe, ok := dp.(*syntax.ParamExp); ok && pe.Param != nil {
					b.WriteString("$" + pe.Param.Value)
				}
			}
		case *syntax.ParamExp:
			if p.Param != nil {
				b.WriteString("$" + p.Param.Value)
			}
		}
	}
	return b.String()
}

// InspectShellCredentialFileRead inspects a shell command string or explicit
// argv via mvdan.cc/sh/v3 AST parsing to block reading well-known plaintext
// credential files (.kbpass, .pgpass, .my.cnf, id_rsa, /etc/shadow,
// /.docker/config.json, /.kube/config, etc.).
func InspectShellCredentialFileRead(command string, argv []string) (string, bool) {
	if len(argv) > 0 {
		if blocked, ok := inspectCredArgv(argv, 0); ok {
			return blocked, true
		}
	}
	if strings.TrimSpace(command) != "" {
		if blocked, ok := inspectCredShellString(command, 0); ok {
			return blocked, true
		}
	}
	return "", false
}

func checkCredentialFileReadGuard(command string) *BlockedError {
	blockedFile, blocked := InspectShellCredentialFileRead(command, nil)
	if !blocked {
		return nil
	}
	matched := blockedFile
	if idx := strings.Index(strings.ToLower(command), strings.ToLower(blockedFile)); idx >= 0 {
		matched = matchedExcerpt(command, [2]int{idx, idx + len(blockedFile)})
	}
	return &BlockedError{
		Rule:    RuleDenyCredFileRead,
		Hint:    hintDenyCredFileRead,
		Matched: matched,
	}
}

func inspectCredArgv(argv []string, depth int) (string, bool) {
	if len(argv) == 0 || depth > 4 {
		return "", false
	}
	idx := 0
	for idx < len(argv) {
		base := normalizeCredCmdBase(argv[idx])
		switch base {
		case "sudo":
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				flag := argv[idx]
				idx++
				if (flag == "-u" || flag == "-g" || flag == "-h" || flag == "-p" || flag == "-C") && idx < len(argv) {
					idx++
				}
			}
			continue
		case "env":
			idx++
			for idx < len(argv) && (strings.HasPrefix(argv[idx], "-") || strings.Contains(argv[idx], "=")) {
				idx++
			}
			continue
		case "timeout":
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				idx++
			}
			if idx < len(argv) {
				idx++
			}
			continue
		case "command", "exec", "nice", "nohup":
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				idx++
			}
			continue
		}
		break
	}
	if idx >= len(argv) {
		return "", false
	}
	cmdBase := normalizeCredCmdBase(argv[idx])
	rest := argv[idx+1:]

	if cmdBase == "sh" || cmdBase == "bash" || cmdBase == "dash" || cmdBase == "ash" || cmdBase == "zsh" || cmdBase == "su" {
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if (arg == "-c" || arg == "-lc" || arg == "-ec") && i+1 < len(rest) {
				if blocked, ok := inspectCredShellString(rest[i+1], depth+1); ok {
					return blocked, true
				}
			}
		}
	}

	if shellContentReaderCommands[cmdBase] {
		for _, arg := range rest {
			if blocked, ok := isSensitiveCredFilePath(arg); ok {
				return blocked, true
			}
			if cmdBase == "python" || cmdBase == "python3" || cmdBase == "perl" || cmdBase == "ruby" || cmdBase == "node" || cmdBase == "php" {
				if blocked, ok := scanInlineSensitiveCredPath(arg); ok {
					return blocked, true
				}
			}
		}
	}
	return "", false
}

func scanInlineSensitiveCredPath(text string) (string, bool) {
	lower := strings.ToLower(text)
	for _, suffix := range sensitiveCredentialPathSuffixes {
		if strings.Contains(lower, suffix) {
			return path.Base(suffix), true
		}
	}
	for base := range sensitiveCredentialBasenames {
		if strings.Contains(lower, "/"+base) || strings.Contains(lower, `"`+base+`"`) || strings.Contains(lower, `'`+base+`'`) {
			return base, true
		}
	}
	return "", false
}

func inspectCredShellString(command string, depth int) (string, bool) {
	if strings.TrimSpace(command) == "" || depth > 4 {
		return "", false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	prog, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		fields := strings.Fields(command)
		if len(fields) > 0 && shellContentReaderCommands[normalizeCredCmdBase(fields[0])] {
			for _, f := range fields[1:] {
				if blocked, ok := isSensitiveCredFilePath(f); ok {
					return blocked, true
				}
			}
		}
		return "", false
	}

	var blocked string
	syntax.Walk(prog, func(node syntax.Node) bool {
		if blocked != "" {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				if credPipelineUsesEncodingDumper(n.Y) {
					if target := credPipelineSensitiveTarget(n.X); target != "" {
						blocked = target
						return false
					}
				}
			}
		case *syntax.Redirect:
			if n.Op == syntax.RdrIn || n.Op == syntax.RdrInOut {
				if target, ok := isSensitiveCredFilePath(credWordLiteralText(n.Word)); ok {
					blocked = target
					return false
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			args := make([]string, 0, len(n.Args))
			for _, w := range n.Args {
				args = append(args, credWordLiteralText(w))
			}
			if b, ok := inspectCredArgv(args, depth); ok {
				blocked = b
				return false
			}
		}
		return true
	})
	return blocked, blocked != ""
}

func credPipelineUsesEncodingDumper(stmt *syntax.Stmt) bool {
	if stmt == nil {
		return false
	}
	found := false
	syntax.Walk(stmt, func(node syntax.Node) bool {
		if found {
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			if shellEncodingDumperCommands[normalizeCredCmdBase(credWordLiteralText(call.Args[0]))] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func credPipelineSensitiveTarget(stmt *syntax.Stmt) string {
	if stmt == nil {
		return ""
	}
	var hit string
	syntax.Walk(stmt, func(node syntax.Node) bool {
		if hit != "" {
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			base := normalizeCredCmdBase(credWordLiteralText(call.Args[0]))
			if !shellContentReaderCommands[base] {
				return true
			}
			for _, w := range call.Args[1:] {
				lit := credWordLiteralText(w)
				if b, ok := isSensitiveCredFilePath(lit); ok {
					hit = b
					return false
				}
				if looksLikeScriptOrSecretFile(lit) {
					hit = path.Base(strings.Trim(lit, `"'`))
					return false
				}
			}
		}
		return true
	})
	return hit
}
