package server

import (
	"path"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// secret_redaction_shell.go provides Layer-0 (credential-file exfiltration guard)
// and Layer-1 (POSIX/Bash AST-aware CLI & env-assignment scrubbing) built on the
// repository's existing mvdan.cc/sh/v3 parser (zero new third-party dependencies).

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

func normalizeShellCommandBase(raw string) string {
	base := strings.TrimSpace(raw)
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.ToLower(base)
}

func isSensitiveCredentialFilePath(raw string) (string, bool) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", false
	}
	// Strip dd-style prefix such as if=/home/kingbase/.kbpass
	if strings.HasPrefix(strings.ToLower(cleaned), "if=") {
		cleaned = strings.TrimSpace(cleaned[3:])
	}
	cleaned = strings.Trim(cleaned, `"'`)
	if cleaned == "" || strings.HasPrefix(cleaned, "-") {
		return "", false
	}
	lower := strings.ToLower(cleaned)
	// Never treat a directory listing path ending in "/" as reading a file.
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

func wordLiteralText(w *syntax.Word) string {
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

// inspectShellCredentialFileRead inspects a remote SSH command (shell string or
// explicit argv) using mvdan.cc/sh/v3 AST parsing to block reading well-known
// local plaintext credential files (.kbpass, .pgpass, .my.cnf, id_rsa, etc.)
// including nested sh -c / su -c invocations and input redirections.
func inspectShellCredentialFileRead(command string, argv []string) (string, bool) {
	if len(argv) > 0 {
		if blocked, ok := inspectArgvCredentialFileRead(argv, 0); ok {
			return blocked, true
		}
	}
	if strings.TrimSpace(command) != "" {
		if blocked, ok := inspectShellStringCredentialFileRead(command, 0); ok {
			return blocked, true
		}
	}
	return "", false
}

func inspectArgvCredentialFileRead(argv []string, depth int) (string, bool) {
	if len(argv) == 0 || depth > 4 {
		return "", false
	}
	// Strip leading env/sudo/nice wrappers.
	idx := 0
	for idx < len(argv) {
		base := normalizeShellCommandBase(argv[idx])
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
				idx++ // duration
			}
			continue
		}
		break
	}
	if idx >= len(argv) {
		return "", false
	}
	cmdBase := normalizeShellCommandBase(argv[idx])
	rest := argv[idx+1:]

	// Unwrap nested shell / su -c invocations.
	if cmdBase == "sh" || cmdBase == "bash" || cmdBase == "dash" || cmdBase == "ash" || cmdBase == "zsh" || cmdBase == "su" {
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if (arg == "-c" || arg == "-lc" || arg == "-ec") && i+1 < len(rest) {
				if blocked, ok := inspectShellStringCredentialFileRead(rest[i+1], depth+1); ok {
					return blocked, true
				}
			}
		}
	}

	if shellContentReaderCommands[cmdBase] {
		for _, arg := range rest {
			if blocked, ok := isSensitiveCredentialFilePath(arg); ok {
				return blocked, true
			}
			// Check inline scripts passed to python/perl/ruby/node/awk/sed for sensitive file paths.
			if cmdBase == "python" || cmdBase == "python3" || cmdBase == "perl" || cmdBase == "ruby" || cmdBase == "node" || cmdBase == "php" {
				if blocked, ok := scanInlineTextForSensitiveCredPath(arg); ok {
					return blocked, true
				}
			}
		}
	}
	return "", false
}

func scanInlineTextForSensitiveCredPath(text string) (string, bool) {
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

func inspectShellStringCredentialFileRead(command string, depth int) (string, bool) {
	if strings.TrimSpace(command) == "" || depth > 4 {
		return "", false
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	prog, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		// Fall back to lightweight token scan if shell syntax is malformed.
		fields := strings.Fields(command)
		if len(fields) > 0 && shellContentReaderCommands[normalizeShellCommandBase(fields[0])] {
			for _, f := range fields[1:] {
				if blocked, ok := isSensitiveCredentialFilePath(f); ok {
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
			// Catch encoding-bypass pipeline like `cat /path/backup.sh | od -c` or `sed ... | base64`.
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				if pipelineUsesEncodingDumper(n.Y) {
					if target := pipelineSensitiveTarget(n.X); target != "" {
						blocked = target
						return false
					}
				}
			}
		case *syntax.Redirect:
			if n.Op == syntax.RdrIn || n.Op == syntax.RdrInOut {
				if target, ok := isSensitiveCredentialFilePath(wordLiteralText(n.Word)); ok {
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
				args = append(args, wordLiteralText(w))
			}
			if b, ok := inspectArgvCredentialFileRead(args, depth); ok {
				blocked = b
				return false
			}
		}
		return true
	})
	return blocked, blocked != ""
}

func pipelineUsesEncodingDumper(stmt *syntax.Stmt) bool {
	if stmt == nil {
		return false
	}
	found := false
	syntax.Walk(stmt, func(node syntax.Node) bool {
		if found {
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			if shellEncodingDumperCommands[normalizeShellCommandBase(wordLiteralText(call.Args[0]))] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func pipelineSensitiveTarget(stmt *syntax.Stmt) string {
	if stmt == nil {
		return ""
	}
	var hit string
	syntax.Walk(stmt, func(node syntax.Node) bool {
		if hit != "" {
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			base := normalizeShellCommandBase(wordLiteralText(call.Args[0]))
			if !shellContentReaderCommands[base] {
				return true
			}
			for _, w := range call.Args[1:] {
				lit := wordLiteralText(w)
				if b, ok := isSensitiveCredentialFilePath(lit); ok {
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

// ── Layer-1: AST-Aware Shell Command Secret Scrubber ─────────────────────────

type byteSpanReplacement struct {
	start uint
	end   uint
	text  string
}

func isSecretShellEnvName(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return false
	}
	switch upper {
	case "PGPASSWORD", "KSQL_PASSWORD", "KES_PASSWORD", "MYSQL_PWD", "MSSQL_SA_PASSWORD",
		"REDISCLI_AUTH", "ORACLE_PWD", "DB_PWD", "PGPASS", "KBPASS", "SSHPASS":
		return true
	}
	for _, needle := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "API_KEY", "APIKEY", "ACCESS_KEY", "PRIVATE_KEY"} {
		if strings.Contains(upper, needle) {
			return true
		}
	}
	return strings.HasSuffix(upper, "_PWD")
}

func isAlreadyRedactedShellValue(val string) bool {
	v := strings.TrimSpace(strings.Trim(val, `"'`))
	if v == "" || v == "...REDACTED" || strings.HasPrefix(v, "[REDACTED") || strings.Trim(v, "*") == "" {
		return true
	}
	// Preserve shell variable references like $KSQL_PASSWORD or ${PGPASSWORD}.
	if strings.HasPrefix(v, "$") && !strings.ContainsAny(v, " \t") {
		return true
	}
	return false
}

// redactShellCommandSecrets parses a POSIX/Bash command via mvdan.cc/sh/v3 and
// redacts secret environment assignments and CLI password/token flags (including
// ksql -W, mysql -p, sqlcmd -P, redis-cli -a, sshpass -p, curl -u, docker login -p,
// and nested sh -c / su -c subcommands). Falls back gracefully on parse failure.
func redactShellCommandSecrets(command string) string {
	return redactShellCommandSecretsDepth(command, 0)
}

func redactShellCommandSecretsDepth(command string, depth int) string {
	if strings.TrimSpace(command) == "" || depth > 4 {
		return command
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	prog, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return command
	}
	var reps []byteSpanReplacement
	srcLen := uint(len(command))

	addReplacement := func(start, end uint, text string) {
		if start < end && end <= srcLen {
			reps = append(reps, byteSpanReplacement{start: start, end: end, text: text})
		}
	}

	syntax.Walk(prog, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil && n.Value != nil && isSecretShellEnvName(n.Name.Value) {
				if !isAlreadyRedactedShellValue(wordLiteralText(n.Value)) {
					addReplacement(n.Value.Pos().Offset(), n.Value.End().Offset(), "'...REDACTED'")
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			cmdBase := normalizeShellCommandBase(wordLiteralText(n.Args[0]))
			// Handle `export VAR=secret` / `declare` / `local` where syntax.Parser
			// parses `export` as a CallExpr or DeclClause.
			if cmdBase == "export" || cmdBase == "env" {
				for _, argWord := range n.Args[1:] {
					rawArg := command[argWord.Pos().Offset():argWord.End().Offset()]
					if eq := strings.IndexByte(rawArg, '='); eq > 0 {
						k := rawArg[:eq]
						v := rawArg[eq+1:]
						if isSecretShellEnvName(k) && !isAlreadyRedactedShellValue(v) {
							addReplacement(argWord.Pos().Offset()+uint(eq)+1, argWord.End().Offset(), "'...REDACTED'")
						}
					}
				}
			}

			// Recursively scrub nested sh/bash/su -c "..." arguments.
			if cmdBase == "sh" || cmdBase == "bash" || cmdBase == "dash" || cmdBase == "ash" || cmdBase == "zsh" || cmdBase == "su" {
				for i := 1; i+1 < len(n.Args); i++ {
					flag := wordLiteralText(n.Args[i])
					if flag == "-c" || flag == "-lc" || flag == "-ec" {
						innerWord := n.Args[i+1]
						innerLit := wordLiteralText(innerWord)
						scrubbedInner := redactShellCommandSecretsDepth(innerLit, depth+1)
						if scrubbedInner != innerLit {
							// Re-quote safely inside single quotes or preserve double quotes.
							rawSlice := command[innerWord.Pos().Offset():innerWord.End().Offset()]
							if strings.HasPrefix(rawSlice, `"`) && strings.HasSuffix(rawSlice, `"`) {
								escaped := strings.ReplaceAll(scrubbedInner, `\`, `\\`)
								escaped = strings.ReplaceAll(escaped, `"`, `\"`)
								addReplacement(innerWord.Pos().Offset(), innerWord.End().Offset(), `"`+escaped+`"`)
							} else {
								escaped := strings.ReplaceAll(scrubbedInner, `'`, `'\''`)
								addReplacement(innerWord.Pos().Offset(), innerWord.End().Offset(), `'`+escaped+`'`)
							}
						}
					}
				}
			}

			// Scrub CLI password / token flags on this command.
			subcmd := ""
			if len(n.Args) > 1 {
				subcmd = strings.ToLower(wordLiteralText(n.Args[1]))
			}
			for i := 1; i < len(n.Args); i++ {
				w := n.Args[i]
				lit := wordLiteralText(w)
				low := strings.ToLower(lit)

				// 1. Long flags with =value: --password=..., --token=..., --secret=..., --user=user:pass
				if strings.HasPrefix(low, "--") {
					if eq := strings.IndexByte(lit, '='); eq > 2 {
						flagName := strings.ToLower(lit[:eq])
						val := lit[eq+1:]
						if isSecretLongFlag(flagName) && !isAlreadyRedactedShellValue(val) {
							addReplacement(w.Pos().Offset(), w.End().Offset(), lit[:eq+1]+"...REDACTED")
							continue
						}
						if flagName == "--user" && cmdBase == "curl" {
							if colon := strings.IndexByte(val, ':'); colon >= 0 && !isAlreadyRedactedShellValue(val[colon+1:]) {
								addReplacement(w.Pos().Offset(), w.End().Offset(), lit[:eq+1]+val[:colon+1]+"...REDACTED")
								continue
							}
						}
					}
					if isSecretLongFlag(low) && i+1 < len(n.Args) {
						next := n.Args[i+1]
						if !isAlreadyRedactedShellValue(wordLiteralText(next)) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
						}
						i++
						continue
					}
					if low == "--user" && cmdBase == "curl" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						nv := wordLiteralText(next)
						if colon := strings.IndexByte(nv, ':'); colon >= 0 && !isAlreadyRedactedShellValue(nv[colon+1:]) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), nv[:colon+1]+"...REDACTED")
						}
						i++
						continue
					}
				}

				// 2. Short CLI flags per DB/ops tool.
				switch cmdBase {
				case "ksql", "psql":
					if lit == "-W" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						nv := wordLiteralText(next)
						if !strings.HasPrefix(nv, "-") && !isAlreadyRedactedShellValue(nv) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
							i++
						}
					} else if strings.HasPrefix(lit, "-W") && len(lit) > 2 && !isAlreadyRedactedShellValue(lit[2:]) {
						addReplacement(w.Pos().Offset(), w.End().Offset(), "-W'...REDACTED'")
					}
				case "mysql", "mariadb", "mysqldump", "mysqladmin":
					if strings.HasPrefix(lit, "-p") && len(lit) > 2 && !isAlreadyRedactedShellValue(lit[2:]) {
						addReplacement(w.Pos().Offset(), w.End().Offset(), "-p...REDACTED")
					}
				case "sqlcmd":
					if lit == "-P" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						if !isAlreadyRedactedShellValue(wordLiteralText(next)) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
						}
						i++
					} else if strings.HasPrefix(lit, "-P") && len(lit) > 2 && !isAlreadyRedactedShellValue(lit[2:]) {
						addReplacement(w.Pos().Offset(), w.End().Offset(), "-P...REDACTED")
					}
				case "redis-cli":
					if lit == "-a" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						if !isAlreadyRedactedShellValue(wordLiteralText(next)) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
						}
						i++
					} else if strings.HasPrefix(lit, "-a") && len(lit) > 2 && !isAlreadyRedactedShellValue(lit[2:]) {
						addReplacement(w.Pos().Offset(), w.End().Offset(), "-a...REDACTED")
					}
				case "sshpass", "mongo", "mongosh", "mongodump", "mongorestore":
					if lit == "-p" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						if !isAlreadyRedactedShellValue(wordLiteralText(next)) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
						}
						i++
					} else if strings.HasPrefix(lit, "-p") && len(lit) > 2 && !isAlreadyRedactedShellValue(lit[2:]) {
						addReplacement(w.Pos().Offset(), w.End().Offset(), "-p...REDACTED")
					}
				case "docker", "podman", "helm", "crane", "skopeo":
					if subcmd == "login" || (cmdBase == "helm" && subcmd == "registry") {
						if lit == "-p" && i+1 < len(n.Args) {
							next := n.Args[i+1]
							if !isAlreadyRedactedShellValue(wordLiteralText(next)) {
								addReplacement(next.Pos().Offset(), next.End().Offset(), "'...REDACTED'")
							}
							i++
						}
					}
				case "curl":
					if lit == "-u" && i+1 < len(n.Args) {
						next := n.Args[i+1]
						nv := wordLiteralText(next)
						if colon := strings.IndexByte(nv, ':'); colon >= 0 && !isAlreadyRedactedShellValue(nv[colon+1:]) {
							addReplacement(next.Pos().Offset(), next.End().Offset(), nv[:colon+1]+"...REDACTED")
						}
						i++
					}
				}
			}
		}
		return true
	})

	if len(reps) == 0 {
		return command
	}
	// Sort by start offset descending and skip overlapping nested spans (outer wins).
	sort.Slice(reps, func(i, j int) bool {
		if reps[i].start != reps[j].start {
			return reps[i].start < reps[j].start
		}
		return reps[i].end > reps[j].end
	})
	nonOverlapping := make([]byteSpanReplacement, 0, len(reps))
	var maxEnd uint
	for _, r := range reps {
		if r.start < maxEnd {
			continue
		}
		nonOverlapping = append(nonOverlapping, r)
		maxEnd = r.end
	}
	var out strings.Builder
	var cursor uint
	for _, r := range nonOverlapping {
		out.WriteString(command[cursor:r.start])
		out.WriteString(r.text)
		cursor = r.end
	}
	out.WriteString(command[cursor:])
	return out.String()
}

func isSecretLongFlag(flag string) bool {
	switch flag {
	case "--password", "--passwd", "--pass", "--token", "--secret",
		"--api-key", "--apikey", "--auth-token", "--access-key", "--secret-key", "--client-secret":
		return true
	default:
		return false
	}
}
