package server

import (
	"os"
	"regexp"
	"strings"
)

const (
	envPromptRedaction     = "DOOPS_PROMPT_REDACTION"
	envTerminalAIRedaction = "DOOPS_TERMINAL_AI_REDACTION"
)

// promptRedactionMode resolves the outbound prompt input redaction policy.
// DOOPS_PROMPT_REDACTION takes precedence; when unset, DOOPS_TERMINAL_AI_REDACTION
// is honored for backward compatibility. Default mode is "redact".
func promptRedactionMode() string {
	raw := strings.TrimSpace(os.Getenv(envPromptRedaction))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(envTerminalAIRedaction))
	}
	switch strings.ToLower(raw) {
	case "off", "audit":
		return strings.ToLower(raw)
	default:
		return "redact"
	}
}

func shouldRedactPromptInput() bool {
	return promptRedactionMode() == "redact"
}

// redactPromptInput applies redactSecretText to user-supplied prompt text when
// prompt input redaction is active. It never truncates text.
func redactPromptInput(text string) (string, bool) {
	if text == "" || !shouldRedactPromptInput() {
		return text, false
	}
	redacted := redactSecretText(text)
	return redacted, redacted != text
}

var (
	rePEMBegin       = regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	rePEMEnd         = regexp.MustCompile(`(?i)-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reInlinePEM      = regexp.MustCompile(`(?is)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reURLUserInfo    = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`)
	reQuerySecret    = regexp.MustCompile(`(?i)([?&](?:[A-Za-z0-9._-]*(?:token|password|secret|signature|credential|api[_-]?key)|sig|auth|authorization|cookie)=)[^&#\s]+`)
	reBearerAuth     = regexp.MustCompile(`(?i)(\bBearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reBasicAuth      = regexp.MustCompile(`(?i)(\bBasic\s+)[A-Za-z0-9+/=._-]{8,}`)
	reQuotedKVSecret = regexp.MustCompile(`(?i)(["']?(?:authorization|cookie|password|passwd|pwd|token|secret|api[_-]?key|access[_-]?secret|client[_-]?secret|private[_-]?key|sign[_-]?secret|secret[_-]?access[_-]?key)[A-Za-z0-9_.-]*["']?[ \t]*[:=][ \t]*["'])([^"'\r\n]+)(["'])`)
	reKVSecret       = regexp.MustCompile(`(?i)((?:authorization|cookie|password|passwd|pwd|token|secret|api[_-]?key|access[_-]?secret|client[_-]?secret|private[_-]?key|sign[_-]?secret)[A-Za-z0-9_.-]*)([=:])[ \t]*([^\s,;"'}\\\]]+)`)
	reSpaceSecret    = regexp.MustCompile(`(?i)((?:authorization|cookie|password|token|secret) )([\x21-\x7E]{8,})`)
	// k8sSecretResourcePrefix matches a kubectl/oc get|describe immediately
	// before the word "secret ", so a resource name is not treated as a value.
	k8sSecretResourcePrefix = regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:kubectl|oc)\b.*(?:get|describe)\s+$`)
	reCLIFlagSecret         = regexp.MustCompile(`(?i)(--(?:token|password|passwd|pass|secret|api-?key|auth-?token)(?:=|\s+))(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"';]+)`)
	reMySQLInlinePass       = regexp.MustCompile(`(?i)(\b(?:mysql|mariadb|mysqldump)\b[^\n;|&]*?\s-p)(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"'` + "`" + `;|&]+)`)
	reRedisInlinePass       = regexp.MustCompile(`(?i)(\bredis-cli\b[^\n;|&]*?\s-a\s+)(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"'` + "`" + `;|&]+)`)
	reKsqlInlinePass        = regexp.MustCompile(`(?i)(\b(?:ksql|psql)\b[^\n;|&]*?\s-W\s+)(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"'` + "`" + `;|&-][^\s"'` + "`" + `;|&]*)`)
	reSqlcmdInlinePass      = regexp.MustCompile(`(?i)(\bsqlcmd\b[^\n;|&]*?\s-P\s*)(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"'` + "`" + `;|&]+)`)
	reSshpassInlinePass     = regexp.MustCompile(`(?i)(\b(?:sshpass|mongosh|mongo|mongodump|mongorestore)\b[^\n;|&]*?\s-p\s*)(?:"[^"\r\n]+"|'[^'\r\n]+'|[^\s"'` + "`" + `;|&]+)`)
	reCurlUserPass          = regexp.MustCompile(`(?i)(\bcurl\b[^\n;|&]*?\s(?:-u|--user)\s+["']?[^\s"':;|&]+:)([^\s"';|&]+)`)
	rePgpassLine            = regexp.MustCompile(`(?m)^([ \t]*(?:\*|localhost|(?:[A-Za-z0-9-]+\.)+[A-Za-z0-9-]+):(?:\*|[0-9]{2,5}):[^:\s]+:[^:\s]+:)([^\s]+)`)
	reAWSAccessKey          = regexp.MustCompile(`\b(?:AKIA|ASIA|AIDA|AROA)[0-9A-Z]{16}\b`)
	reJWT                   = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	reVendorToken           = regexp.MustCompile(`\b(?:ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35}|sk-ant-[A-Za-z0-9_-]{20,}|sk-(?:live|test|proj)?-?[A-Za-z0-9_-]{20,}|pk_(?:live|test)_[A-Za-z0-9]{16,}|hf_[A-Za-z0-9]{20,}|nvapi-[A-Za-z0-9_-]{20,}|gsk_[A-Za-z0-9]{20,}|xai-[A-Za-z0-9]{20,}|dgw_(?:user|agent|pat)_[A-Za-z0-9._-]{16,}|doops_[A-Za-z0-9._-]{16,}|SEC[0-9a-fA-F]{40,}|LTAI[A-Za-z0-9]{12,}|AKID[A-Za-z0-9]{16,}|AKLT[A-Za-z0-9_-]{16,}|cap_[A-Za-z0-9_-]{16,})\b`)
)

func redactQuotedKVSecrets(s string) string {
	return reQuotedKVSecret.ReplaceAllStringFunc(s, func(match string) string {
		parts := reQuotedKVSecret.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		val := strings.TrimSpace(parts[2])
		if val == "" || val == "...REDACTED" || strings.HasPrefix(val, "[REDACTED") || strings.Trim(val, "*") == "" {
			return match
		}
		return parts[1] + "...REDACTED" + parts[3]
	})
}

func redactSpaceSecretValues(s string) string {
	locs := reSpaceSecret.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		if len(loc) < 4 {
			continue
		}
		if k8sSecretResourcePrefix.MatchString(s[:loc[0]]) {
			continue
		}
		b.WriteString(s[last:loc[3]])
		b.WriteString("...REDACTED")
		last = loc[1]
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func sanitizeSecretText(s string) string { return utf8Tail(redactSecretText(s), 1200) }

func redactSecretText(s string) string {
	if s == "" {
		return s
	}
	s = scrubActiveModelSecrets(s)
	if !redactionMayContainSecret(s) {
		return s
	}
	lines := strings.SplitAfter(s, "\n")
	var b strings.Builder
	changed := false
	inPEM := false
	for _, raw := range lines {
		line, ending := raw, ""
		if strings.HasSuffix(line, "\n") {
			line, ending = line[:len(line)-1], "\n"
		}
		if inPEM {
			changed = true
			b.WriteString("[REDACTED PRIVATE KEY]")
			b.WriteString(ending)
			if rePEMEnd.MatchString(line) {
				inPEM = false
			}
			continue
		}
		if rePEMBegin.MatchString(line) {
			changed = true
			if rePEMEnd.MatchString(line) {
				b.WriteString(reInlinePEM.ReplaceAllString(line, "[REDACTED PRIVATE KEY]"))
			} else {
				b.WriteString("[REDACTED PRIVATE KEY]")
				inPEM = true
			}
			b.WriteString(ending)
			continue
		}
		redacted := redactSecretLine(line)
		if redacted != line {
			changed = true
		}
		b.WriteString(redacted)
		b.WriteString(ending)
	}
	if !changed {
		return s
	}
	return b.String()
}

var redactionMarkersLower = []string{
	"private key", "://", "bearer", "basic", "?", "&", "=", "--",
	"eyj", "akia", "asia", "aida", "aroa", "ghp_", "github_pat_",
	"glpat-", "xox", "aiza", "sk-", "pk_", "hf_", "nvapi-", "gsk_", "xai-",
	"dgw_", "doops_", "ltai", "akid", "aklt", "cap_",
	"token", "secret", "cookie", "password", "passwd", "pwd",
	"api_key", "api-key", "apikey", "authorization",
	"private_key", "private-key", "mysql", "mariadb", "mysqldump", "redis-cli",
	"ksql", "psql", "sqlcmd", "sshpass", "mongosh", "mongo", "curl",
}

func redactionMayContainSecret(s string) bool {
	if strings.Contains(s, "SEC") {
		return true
	}
	for _, marker := range redactionMarkersLower {
		if containsFoldASCII(s, marker) {
			return true
		}
	}
	return strings.Count(s, ":") >= 4 && rePgpassLine.MatchString(s)
}

// containsFoldASCII performs a zero-allocation case-insensitive substring check
// where needle is already lowercase ASCII.
func containsFoldASCII(haystack, needleLower string) bool {
	n := len(needleLower)
	if n == 0 {
		return true
	}
	if len(haystack) < n {
		return false
	}
	first := needleLower[0]
	limit := len(haystack) - n
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			hc := haystack[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != needleLower[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func redactSecretLine(s string) string {
	s = reInlinePEM.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")
	s = reURLUserInfo.ReplaceAllString(s, "${1}...REDACTED@")
	s = reQuerySecret.ReplaceAllString(s, "${1}...REDACTED")
	s = reBearerAuth.ReplaceAllString(s, "${1}...REDACTED")
	s = reBasicAuth.ReplaceAllString(s, "${1}...REDACTED")
	s = redactQuotedKVSecrets(s)
	s = reKVSecret.ReplaceAllString(s, "${1}${2}...REDACTED")
	s = redactSpaceSecretValues(s)
	s = reCLIFlagSecret.ReplaceAllString(s, "${1}...REDACTED")
	s = reMySQLInlinePass.ReplaceAllString(s, "${1}...REDACTED")
	s = reRedisInlinePass.ReplaceAllString(s, "${1}...REDACTED")
	s = reKsqlInlinePass.ReplaceAllString(s, "${1}...REDACTED")
	s = reSqlcmdInlinePass.ReplaceAllString(s, "${1}...REDACTED")
	s = reSshpassInlinePass.ReplaceAllString(s, "${1}...REDACTED")
	s = reCurlUserPass.ReplaceAllString(s, "${1}...REDACTED")
	s = rePgpassLine.ReplaceAllString(s, "${1}...REDACTED")
	s = reAWSAccessKey.ReplaceAllString(s, "...REDACTED")
	s = reJWT.ReplaceAllString(s, "...REDACTED")
	s = reVendorToken.ReplaceAllString(s, "...REDACTED")
	for _, pattern := range credentialInlineMaterialPatterns {
		s = pattern.ReplaceAllString(s, "...REDACTED")
	}
	return s
}

func redactDoagentValue(value interface{}) interface{} {
	return mapDoagentValue(value, redactSecretText)
}

func mapDoagentValue(value interface{}, text func(string) string) interface{} {
	switch typed := value.(type) {
	case string:
		return text(typed)
	case []interface{}:
		sanitized := make([]interface{}, len(typed))
		for index, item := range typed {
			sanitized[index] = mapDoagentValue(item, text)
		}
		return sanitized
	case map[string]interface{}:
		sanitized := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			if credentialSecretLikeKey(key) || strings.EqualFold(strings.TrimSpace(key), "passwd") {
				sanitized[key] = "...REDACTED"
			} else {
				sanitized[key] = mapDoagentValue(item, text)
			}
		}
		return sanitized
	default:
		return value
	}
}
