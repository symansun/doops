package protocol

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
)

const (
	ModelSecretRedactionReplacement = "...REDACTED"
	MinScrubbedModelSecretLen       = 8
)

var activeModelSecretReplacer atomic.Pointer[strings.Replacer]

var InlineCredentialMaterialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bgh[pousr]_[A-Za-z0-9]{20,255}\b`),
	regexp.MustCompile(`(?i)\bgithub_pat_[A-Za-z0-9_]{20,255}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,255}\b`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,255}\b`),
	regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{16,255}\b`),
	regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36,255}\b`),
	regexp.MustCompile(`\bdga_(?:aen|eag|tun)_[A-Za-z0-9._-]{16,255}\b`),
	regexp.MustCompile(`(?i)\bauthorization\s*:\s*(?:bearer|basic)\s+\S+`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9+/=_-]{8,}\b`),
}

const (
	EnvPromptRedaction     = "DOOPS_PROMPT_REDACTION"
	EnvTerminalAIRedaction = "DOOPS_TERMINAL_AI_REDACTION"
)

// promptRedactionMode resolves the outbound prompt input redaction policy.
// DOOPS_PROMPT_REDACTION takes precedence; when unset, DOOPS_TERMINAL_AI_REDACTION
// is honored for backward compatibility. Default mode is "redact".
func PromptRedactionMode() string {
	raw := strings.TrimSpace(os.Getenv(EnvPromptRedaction))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(EnvTerminalAIRedaction))
	}
	switch strings.ToLower(raw) {
	case "off", "audit":
		return strings.ToLower(raw)
	default:
		return "redact"
	}
}

func ShouldRedactPromptInput() bool {
	return PromptRedactionMode() == "redact"
}

// redactPromptInput applies redactSecretText to user-supplied prompt text when
// prompt input redaction is active. It never truncates text.
func RedactPromptInput(text string) (string, bool) {
	if text == "" || !ShouldRedactPromptInput() {
		return text, false
	}
	redacted := RedactSecretText(text)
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
	reVendorToken           = regexp.MustCompile(`\b(?:ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35}|sk-ant-[A-Za-z0-9_-]{20,}|sk-(?:live|test|proj)?-?[A-Za-z0-9_-]{20,}|pk_(?:live|test)_[A-Za-z0-9]{16,}|hf_[A-Za-z0-9]{20,}|nvapi-[A-Za-z0-9_-]{20,}|gsk_[A-Za-z0-9]{20,}|xai-[A-Za-z0-9]{20,}|dgw_(?:user|agent|pat)_[A-Za-z0-9._-]{16,}|dga_(?:aen|eag|tun)_[A-Za-z0-9._-]{16,}|doops_[A-Za-z0-9._-]{16,}|SEC[0-9a-fA-F]{40,}|LTAI[A-Za-z0-9]{12,}|AKID[A-Za-z0-9]{16,}|AKLT[A-Za-z0-9_-]{16,}|cap_[A-Za-z0-9_-]{16,})\b`)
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

func SanitizeSecretText(s string) string { return UTF8Tail(RedactSecretText(s), 1200) }

func RedactSecretText(s string) string {
	if s == "" {
		return s
	}
	s = ScrubActiveModelSecrets(s)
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
	"dgw_", "dga_", "doops_", "ltai", "akid", "aklt", "cap_",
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
	for _, pattern := range InlineCredentialMaterialPatterns {
		s = pattern.ReplaceAllString(s, "...REDACTED")
	}
	return s
}

func RedactDoagentValue(value interface{}) interface{} {
	return MapDoagentValue(value, RedactSecretText)
}

func MapDoagentValue(value interface{}, text func(string) string) interface{} {
	switch typed := value.(type) {
	case string:
		return text(typed)
	case []interface{}:
		sanitized := make([]interface{}, len(typed))
		for index, item := range typed {
			sanitized[index] = MapDoagentValue(item, text)
		}
		return sanitized
	case map[string]interface{}:
		sanitized := make(map[string]interface{}, len(typed))
		for key, item := range typed {
			if CredentialSecretLikeKey(key) || strings.EqualFold(strings.TrimSpace(key), "passwd") {
				sanitized[key] = "...REDACTED"
			} else {
				sanitized[key] = MapDoagentValue(item, text)
			}
		}
		return sanitized
	default:
		return value
	}
}

func CredentialScalarContainsInlineMaterial(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "-----begin ") && strings.Contains(lower, "private key-----") {
		return true
	}
	for _, pattern := range InlineCredentialMaterialPatterns {
		if pattern.MatchString(value) {
			return true
		}
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	if parsed.User != nil {
		return true
	}
	for key := range parsed.Query() {
		if CredentialSecretLikeKey(key) {
			return true
		}
	}
	return false
}

var credentialSecretLikeKeys = map[string]bool{
	"token": true, "password": true, "auth": true, "authorization": true,
	"cookie": true, "data": true, "stringdata": true, "secret": true,
	"sig": true, "clientsecret": true, "apikey": true, "privatekey": true,
	"registrypassword": true,
}

var credentialPATKeyPattern = regexp.MustCompile(`(?i:(^|[^a-z0-9])pat$)|[a-z0-9](?:Pat|PAT)$`)

func NormalizeCredentialKey(key string) string {
	return strings.Map(func(char rune) rune {
		switch char {
		case '_', '-', '.', ' ':
			return -1
		default:
			return char
		}
	}, strings.ToLower(strings.TrimSpace(key)))
}

func CredentialSecretLikeKey(key string) bool {
	normalized := NormalizeCredentialKey(key)
	if credentialSecretLikeKeys[normalized] || credentialPATKeyPattern.MatchString(strings.TrimSpace(key)) {
		return true
	}
	for _, suffix := range []string{
		"token", "password", "privatekey", "clientsecret", "apikey", "accesskey", "secretkey",
		"credential", "githubpat", "gitlabpat", "passphrase", "dockerconfigjson", "sshidentity", "signature",
	} {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	return false
}

func ExtractModelSettingsAPIKeys(settings map[string]any) []string {
	if len(settings) == 0 {
		return nil
	}
	rawProviders, ok := settings["provider"]
	if !ok || rawProviders == nil {
		return nil
	}
	var providers map[string]json.RawMessage
	switch typed := rawProviders.(type) {
	case map[string]json.RawMessage:
		providers = typed
	default:
		encoded, err := json.Marshal(rawProviders)
		if err != nil {
			return nil
		}
		defer clear(encoded)
		if json.Unmarshal(encoded, &providers) != nil {
			return nil
		}
	}
	seen := make(map[string]struct{}, len(providers))
	keys := make([]string, 0, len(providers))
	for _, raw := range providers {
		var entry struct {
			APIKey  string `json:"apiKey"`
			Options struct {
				APIKey string `json:"apiKey"`
			} `json:"options"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		for _, candidate := range []string{strings.TrimSpace(entry.Options.APIKey), strings.TrimSpace(entry.APIKey)} {
			if len(candidate) < MinScrubbedModelSecretLen || strings.HasPrefix(candidate, "{") {
				continue
			}
			if _, exists := seen[candidate]; exists {
				continue
			}
			seen[candidate] = struct{}{}
			keys = append(keys, candidate)
		}
	}
	return keys
}

func SetActiveModelSecrets(keys []string) {
	if len(keys) == 0 {
		activeModelSecretReplacer.Store(nil)
		return
	}
	variants := make(map[string]struct{}, len(keys)*5)
	addVariant := func(v string) {
		if len(v) >= MinScrubbedModelSecretLen {
			variants[v] = struct{}{}
		}
	}
	for _, k := range keys {
		raw := []byte(k)
		addVariant(k)
		// Register hex encoding (both lower and upper) to block xxd/hexdump leaks.
		hexLower := hex.EncodeToString(raw)
		addVariant(hexLower)
		addVariant(strings.ToUpper(hexLower))
		// Register standard base64 and all 3 alignment slices so base64-encoding
		// the enclosing settings.json file still matches at least one full quantum.
		addVariant(base64.StdEncoding.EncodeToString(raw))
		for offset := 0; offset < 3; offset++ {
			if len(raw) <= offset {
				continue
			}
			tail := raw[offset:]
			aligned := len(tail) - (len(tail) % 3)
			if aligned >= 9 {
				addVariant(base64.RawStdEncoding.EncodeToString(tail[:aligned]))
			}
		}
	}
	if len(variants) == 0 {
		activeModelSecretReplacer.Store(nil)
		return
	}
	ordered := make([]string, 0, len(variants))
	for v := range variants {
		ordered = append(ordered, v)
	}
	// Replace longest matches first to avoid partial substring remnants.
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	pairs := make([]string, 0, len(ordered)*2)
	for _, v := range ordered {
		pairs = append(pairs, v, ModelSecretRedactionReplacement)
	}
	activeModelSecretReplacer.Store(strings.NewReplacer(pairs...))
}

func ScrubActiveModelSecrets(s string) string {
	if s == "" {
		return s
	}
	replacer := activeModelSecretReplacer.Load()
	if replacer == nil {
		return s
	}
	return replacer.Replace(s)
}

func ScrubActiveModelSecretsBytes(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	replacer := activeModelSecretReplacer.Load()
	if replacer == nil {
		return b
	}
	orig := string(b)
	scrubbed := replacer.Replace(orig)
	if scrubbed == orig {
		return b
	}
	return []byte(scrubbed)
}

// RedactHighConfidenceSecrets scrubs active model keys, PEM private keys,
// URL userinfo, Bearer/Basic authorization headers, and known high-confidence
// vendor/Gateway token prefixes without applying broad key=value regexes that
// could corrupt structured JSON/YAML outputs in --raw mode.
func RedactHighConfidenceSecrets(s string) string {
	if s == "" {
		return s
	}
	s = ScrubActiveModelSecrets(s)
	if !highConfidenceRedactionMayMatch(s) {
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
		redacted := redactHighConfidenceLine(line)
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

var highConfidenceMarkersLower = []string{
	"private key", "://", "bearer", "basic",
	"akia", "asia", "aida", "aroa", "ghp_", "github_pat_",
	"glpat-", "xox", "aiza", "sk-", "pk_", "hf_", "nvapi-", "gsk_", "xai-",
	"dgw_", "dga_", "doops_", "ltai", "akid", "aklt", "cap_", "npm_",
}

func highConfidenceRedactionMayMatch(s string) bool {
	if strings.Contains(s, "SEC") {
		return true
	}
	for _, marker := range highConfidenceMarkersLower {
		if containsFoldASCII(s, marker) {
			return true
		}
	}
	return false
}

func redactHighConfidenceLine(s string) string {
	s = reInlinePEM.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")
	s = reURLUserInfo.ReplaceAllString(s, "${1}...REDACTED@")
	s = reBearerAuth.ReplaceAllString(s, "${1}...REDACTED")
	s = reBasicAuth.ReplaceAllString(s, "${1}...REDACTED")
	s = reAWSAccessKey.ReplaceAllString(s, "...REDACTED")
	s = reVendorToken.ReplaceAllString(s, "...REDACTED")
	for _, pattern := range InlineCredentialMaterialPatterns {
		s = pattern.ReplaceAllString(s, "...REDACTED")
	}
	return s
}

// StreamRedactionMode controls whether StreamSecretRedactor applies full
// RedactSecretText or high-confidence-only redaction (for --raw streams).
type StreamRedactionMode int

const (
	StreamRedactionFull StreamRedactionMode = iota
	StreamRedactionHighConfidence
)

const (
	streamRedactorMaxLineHold  = 32 << 10
	streamRedactorMaxEmitBytes = 64 << 10
	streamRedactorMinOverlap   = 256
)

// StreamSecretRedactor scrubs literal secret values (including cross-chunk
// splits) and pattern-matched secrets (including multi-line PEM blocks) from
// streaming command/SSH output. Complete lines ending in '\n' emit immediately;
// an incomplete trailing line is held until '\n' or Flush() (or flushed with a
// sliding overlap window once it exceeds 64 KiB) so secrets split across TCP
// or pipe chunks cannot escape redaction.
type StreamSecretRedactor struct {
	mode     StreamRedactionMode
	replacer *strings.Replacer
	overlap  int
	inPEM    bool
	buf      []byte
	emit     func(string)
}

func NewStreamSecretRedactor(mode StreamRedactionMode, literals []string, emit func(string)) *StreamSecretRedactor {
	seen := make(map[string]struct{}, len(literals))
	ordered := make([]string, 0, len(literals))
	maxSecretLen := 0
	for _, raw := range literals {
		if len(raw) == 0 {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		ordered = append(ordered, raw)
		if len(raw) > maxSecretLen {
			maxSecretLen = len(raw)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	var replacer *strings.Replacer
	if len(ordered) > 0 {
		pairs := make([]string, 0, len(ordered)*2)
		for _, v := range ordered {
			pairs = append(pairs, v, ModelSecretRedactionReplacement)
		}
		replacer = strings.NewReplacer(pairs...)
	}
	overlap := streamRedactorMinOverlap
	if maxSecretLen > overlap {
		overlap = maxSecretLen
	}
	return &StreamSecretRedactor{
		mode:     mode,
		replacer: replacer,
		overlap:  overlap,
		emit:     emit,
	}
}

func (r *StreamSecretRedactor) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.buf = append(r.buf, p...)
	if idx := lastByteIndex(r.buf, '\n'); idx >= 0 {
		ready := string(r.buf[:idx+1])
		r.buf = append(r.buf[:0], r.buf[idx+1:]...)
		r.emitLines(ready)
	}
	for len(r.buf) > streamRedactorMaxLineHold+r.overlap {
		cut := len(r.buf) - r.overlap
		if cut > streamRedactorMaxEmitBytes {
			cut = streamRedactorMaxEmitBytes
		}
		cut = utf8Boundary(r.buf, cut)
		if cut <= 0 {
			break
		}
		chunk := string(r.buf[:cut])
		r.buf = append(r.buf[:0], r.buf[cut:]...)
		r.emitSingleSegment(chunk, "")
	}
	return len(p), nil
}

func (r *StreamSecretRedactor) Flush() error {
	if len(r.buf) == 0 {
		return nil
	}
	rem := string(r.buf)
	r.buf = r.buf[:0]
	r.emitLines(rem)
	return nil
}

func (r *StreamSecretRedactor) emitLines(text string) {
	if text == "" || r.emit == nil {
		return
	}
	var out strings.Builder
	for _, raw := range strings.SplitAfter(text, "\n") {
		if raw == "" {
			continue
		}
		line, ending := raw, ""
		if strings.HasSuffix(line, "\n") {
			line, ending = line[:len(line)-1], "\n"
		}
		out.WriteString(r.redactSegment(line))
		out.WriteString(ending)
	}
	if out.Len() > 0 {
		r.emit(out.String())
	}
}

func (r *StreamSecretRedactor) emitSingleSegment(seg, ending string) {
	if seg == "" || r.emit == nil {
		return
	}
	r.emit(r.redactSegment(seg) + ending)
}

func (r *StreamSecretRedactor) redactSegment(line string) string {
	if r.inPEM {
		if rePEMEnd.MatchString(line) {
			r.inPEM = false
		}
		return "[REDACTED PRIVATE KEY]"
	}
	if rePEMBegin.MatchString(line) {
		if rePEMEnd.MatchString(line) {
			line = reInlinePEM.ReplaceAllString(line, "[REDACTED PRIVATE KEY]")
		} else {
			r.inPEM = true
			return "[REDACTED PRIVATE KEY]"
		}
	}
	if r.replacer != nil {
		line = r.replacer.Replace(line)
	}
	line = ScrubActiveModelSecrets(line)
	if r.mode == StreamRedactionHighConfidence {
		if highConfidenceRedactionMayMatch(line) {
			line = redactHighConfidenceLine(line)
		}
		return line
	}
	if redactionMayContainSecret(line) {
		line = redactSecretLine(line)
	}
	return line
}

func lastByteIndex(b []byte, target byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == target {
			return i
		}
	}
	return -1
}

func utf8Boundary(b []byte, limit int) int {
	if limit >= len(b) {
		return len(b)
	}
	if limit <= 0 {
		return 0
	}
	for i := 0; i < 4 && limit > 0; i++ {
		if (b[limit] & 0xC0) != 0x80 {
			return limit
		}
		limit--
	}
	return limit
}
