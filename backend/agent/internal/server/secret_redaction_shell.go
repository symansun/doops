package server

import (
	"sort"
	"strings"

	"github.com/user/doops/agent/internal/dispatcher"
	"mvdan.cc/sh/v3/syntax"
)

// secret_redaction_shell.go provides Layer-0 (credential-file exfiltration guard)
// and Layer-1 (POSIX/Bash AST-aware CLI & env-assignment scrubbing) built on the
// repository's existing mvdan.cc/sh/v3 parser (zero new third-party dependencies).

// inspectShellCredentialFileRead delegates to dispatcher.InspectShellCredentialFileRead
// so shell/SSH/MCP entrypoints share a single AST-based credential file guard.
func inspectShellCredentialFileRead(command string, argv []string) (string, bool) {
	return dispatcher.InspectShellCredentialFileRead(command, argv)
}

func normalizeShellCommandBase(raw string) string {
	base := strings.TrimSpace(raw)
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.ToLower(base)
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
