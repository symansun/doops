package server

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
)

func TestRedactSecretTextPEMLineCountAndTruncated(t *testing.T) {
	pem := "before\n-----BEGIN PRIVATE KEY-----\nheader\ncanary-pem\n-----END PRIVATE KEY-----\nafter\n"
	got := agentserver.RedactSecretText(pem)
	if strings.Count(got, "\n") != strings.Count(pem, "\n") {
		t.Fatalf("line count changed: got %d want %d", strings.Count(got, "\n"), strings.Count(pem, "\n"))
	}
	if strings.Contains(got, "canary-pem") || !strings.Contains(got, "[REDACTED PRIVATE KEY]") {
		t.Fatalf("PEM not redacted: %q", got)
	}
	cases := []string{
		"x\n-----BEGIN RSA PRIVATE KEY-----\ncanary-pem\n-----END RSA PRIVATE KEY-----\ny\n",
		"x\n-----BEGIN RSA PRIVATE KEY-----\ncanary-pem-truncated",
		"Bearer bearer-canary-123456 Basic basic-canary-123456",
		"https://user:password-canary@example.test/path",
		"https://example.test/?token=query-canary&ok=yes",
		"jwt eyJheader.canary.signature",
		"AWS AKIA1234567890ABCDEF",
		"ghp_123456789012345678901234567890",
		"glpat-123456789012345678",
		"cmd --password=canary --token canary-token-value",
	}
	for _, input := range cases {
		got := agentserver.RedactSecretText(input)
		for _, marker := range []string{"password-canary", "query-canary", "sig-canary", "AKIA1234567890ABCDEF", "ghp_123", "glpat-123", "canary-token-value", "eyJhbGci"} {
			if strings.Contains(got, marker) {
				t.Errorf("marker %q survived input %q as %q", marker, input, got)
			}
		}
	}
}

func TestRedactSecretTextCleanFastPath(t *testing.T) {
	input := "normal operational output with no credentials or special markers"
	if got := agentserver.RedactSecretText(input); got != input {
		t.Fatalf("clean text changed: %q", got)
	}
}

func TestPromptRedactionPolicyPrecedenceAndModes(t *testing.T) {
	const sample = "token prompt-redaction-canary-value secret prompt-redaction-second-value"

	// 1. Default (both unset) -> redact.
	t.Setenv(agentserver.EnvPromptRedaction, "")
	t.Setenv(agentserver.EnvTerminalAIRedaction, "")
	if got := agentserver.PromptRedactionMode(); got != "redact" {
		t.Fatalf("default mode = %q, want redact", got)
	}
	redacted, changed := agentserver.RedactPromptInput(sample)
	if !changed || strings.Contains(redacted, "prompt-redaction-canary-value") || strings.Contains(redacted, "prompt-redaction-second-value") {
		t.Fatalf("default mode did not redact secrets: changed=%t got=%q", changed, redacted)
	}

	// 2. Fallback to DOOPS_TERMINAL_AI_REDACTION when DOOPS_PROMPT_REDACTION is unset.
	t.Setenv(agentserver.EnvPromptRedaction, "")
	t.Setenv(agentserver.EnvTerminalAIRedaction, "off")
	if got := agentserver.PromptRedactionMode(); got != "off" {
		t.Fatalf("fallback off mode = %q, want off", got)
	}
	if out, ch := agentserver.RedactPromptInput(sample); ch || out != sample {
		t.Fatalf("fallback off mode must pass through unchanged: changed=%t out=%q", ch, out)
	}

	t.Setenv(agentserver.EnvTerminalAIRedaction, "audit")
	if got := agentserver.PromptRedactionMode(); got != "audit" {
		t.Fatalf("fallback audit mode = %q, want audit", got)
	}
	if out, ch := agentserver.RedactPromptInput(sample); ch || out != sample {
		t.Fatalf("fallback audit mode must pass through unchanged: changed=%t out=%q", ch, out)
	}

	// 3. DOOPS_PROMPT_REDACTION takes precedence over DOOPS_TERMINAL_AI_REDACTION.
	t.Setenv(agentserver.EnvPromptRedaction, "redact")
	t.Setenv(agentserver.EnvTerminalAIRedaction, "off")
	if got := agentserver.PromptRedactionMode(); got != "redact" {
		t.Fatalf("precedence redact mode = %q, want redact", got)
	}
	if out, ch := agentserver.RedactPromptInput(sample); !ch || strings.Contains(out, "prompt-redaction-canary-value") {
		t.Fatalf("DOOPS_PROMPT_REDACTION=redact must override terminal off: changed=%t out=%q", ch, out)
	}

	t.Setenv(agentserver.EnvPromptRedaction, "off")
	t.Setenv(agentserver.EnvTerminalAIRedaction, "redact")
	if got := agentserver.PromptRedactionMode(); got != "off" {
		t.Fatalf("precedence off mode = %q, want off", got)
	}
	if out, ch := agentserver.RedactPromptInput(sample); ch || out != sample {
		t.Fatalf("DOOPS_PROMPT_REDACTION=off must override terminal redact: changed=%t out=%q", ch, out)
	}

	// 4. Normal operational text (including long multi-kilobyte text) is untouched and never truncated.
	t.Setenv(agentserver.EnvPromptRedaction, "redact")
	t.Setenv(agentserver.EnvTerminalAIRedaction, "")
	normalOps := "检查命名空间 prod 的 Pod 状态：kubectl get pods -n prod -o wide && df -h\n" + strings.Repeat("status=Running pod=web-0\n", 120)
	if out, ch := agentserver.RedactPromptInput(normalOps); ch || out != normalOps {
		t.Fatalf("normal ops text was modified or truncated: changed=%t len=%d want=%d", ch, len(out), len(normalOps))
	}
}

func TestRedactSecretTextKeepsKubectlSecretResourceNames(t *testing.T) {
	kept := []string{
		"kubectl get secret registry-pull",
		"kubectl describe secret registry-pull",
		"oc get secret registry-pull -n prod",
		"kubectl -n prod get secret registry-pull",
		"please run kubectl get secret registry-pull now",
	}
	for _, input := range kept {
		got := agentserver.RedactSecretText(input)
		if got != input || strings.Contains(got, "REDACTED") {
			t.Fatalf("k8s resource phrase changed: in=%q out=%q", input, got)
		}
	}
	redacted := []string{
		"secret supersecretvalue",
		"token canary-token-value",
		"secret=supersecretvalue",
		"secret: supersecretvalue",
		"echo secret supersecretvalue",
		"kubectl get pods && secret supersecretvalue",
	}
	for _, input := range redacted {
		got := agentserver.RedactSecretText(input)
		if strings.Contains(got, "supersecretvalue") || strings.Contains(got, "canary-token-value") {
			t.Fatalf("credential survived: in=%q out=%q", input, got)
		}
	}
}

func TestRedactSecretTextJSONQuotedValuesAndPlatformTokens(t *testing.T) {
	jsonInput := `{"password": "RealJSONPassword99", "apiKey": "custom-model-key-998877", "access_secret": "access-secret-canary-4455", "ok": "visible", "empty": "", "masked": "...REDACTED", "broker_token": "[REDACTED_CREDENTIAL]"}`
	gotJSON := agentserver.RedactSecretText(jsonInput)
	for _, secret := range []string{"RealJSONPassword99", "custom-model-key-998877", "access-secret-canary-4455"} {
		if strings.Contains(gotJSON, secret) {
			t.Fatalf("JSON secret %q survived redaction: %s", secret, gotJSON)
		}
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(gotJSON), &parsed); err != nil {
		t.Fatalf("redacted JSON became invalid: %v (%s)", err, gotJSON)
	}
	if parsed["ok"] != "visible" || parsed["empty"] != "" || parsed["password"] != "...REDACTED" || parsed["apiKey"] != "...REDACTED" || parsed["broker_token"] != "[REDACTED_CREDENTIAL]" {
		t.Fatalf("unexpected redacted JSON map: %#v", parsed)
	}

	platformCases := []string{
		"dgw_user_" + "0123456789abcdef0123456789abcdef",
		"doops_" + "0123456789abcdef0123456789",
		"SEC" + "0123456789abcdef0123456789abcdef0123456789abcdef",
		"LTAI" + "5tSyntheticCanary1234",
		"AKID" + "SyntheticCanary1234567890",
		"cap_" + "SyntheticGatewayKey9876543210",
		"mysql -u root -pMySQLInlineSecret99 appdb",
		"redis-cli -h 127.0.0.1 -a RedisInlineSecret88 ping",
	}
	for _, tc := range platformCases {
		out := agentserver.RedactSecretText(tc)
		for _, leaked := range []string{
			"0123456789abcdef",
			"5tSyntheticCanary",
			"SyntheticCanary1234",
			"SyntheticGatewayKey",
			"MySQLInlineSecret99",
			"RedisInlineSecret88",
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("token/secret %q leaked in %q -> %q", leaked, tc, out)
			}
		}
	}
}

func TestActiveModelSecretScrubberBlocksRawBase64AndHexLeaks(t *testing.T) {
	t.Cleanup(func() { agentserver.SetActiveModelSecrets(nil) })

	const (
		platformCanary = "model-canary-platform-secret-2026"
		personalCanary = "model-canary-byok-user-secret-9988"
	)
	settings := map[string]any{
		"model": "gateway/qwen",
		"provider": map[string]any{
			"gateway": map[string]any{
				"options": map[string]any{"apiKey": platformCanary, "baseURL": "https://gateway.example.test/v1"},
			},
			"u_abcde12345_openai": map[string]any{
				"options": map[string]any{"apiKey": personalCanary, "baseURL": "https://api.example.test/v1"},
			},
		},
	}
	agentserver.SyncModelSecretScrubberFromSettings(settings)

	rawJSON, _ := json.Marshal(settings)
	rawOut := agentserver.ScrubActiveModelSecrets(string(rawJSON))
	if strings.Contains(rawOut, platformCanary) || strings.Contains(rawOut, personalCanary) {
		t.Fatalf("raw model key survived scrubber: %s", rawOut)
	}

	// Emulate `base64 /root/.agent/settings.json` with arbitrary leading bytes (offsets 0, 1, 2).
	for _, prefix := range []string{"", " ", "  "} {
		b64 := base64.StdEncoding.EncodeToString([]byte(prefix + string(rawJSON)))
		scrubbedB64 := agentserver.ScrubActiveModelSecrets(b64)
		if scrubbedB64 == b64 || !strings.Contains(scrubbedB64, agentserver.ModelSecretRedactionReplacement) {
			t.Fatalf("base64-encoded settings (prefix len=%d) was not scrubbed", len(prefix))
		}
	}

	// Emulate hex dump (`xxd -p /root/.agent/settings.json`).
	hexDump := hex.EncodeToString(rawJSON)
	scrubbedHex := string(agentserver.ScrubActiveModelSecretsBytes([]byte(hexDump)))
	if strings.Contains(scrubbedHex, hex.EncodeToString([]byte(platformCanary))) ||
		strings.Contains(scrubbedHex, hex.EncodeToString([]byte(personalCanary))) {
		t.Fatalf("hex-encoded model key survived scrubber")
	}

	// Clearing active secrets restores clean passthrough.
	agentserver.SetActiveModelSecrets(nil)
	if got := agentserver.ScrubActiveModelSecrets(platformCanary); got != platformCanary {
		t.Fatalf("expected passthrough after clearing secrets, got %q", got)
	}
}

func BenchmarkRedactSecretTextClean(b *testing.B) {
	input := "normal operational output with no credentials or special markers"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = agentserver.RedactSecretText(input)
	}
}

// TestDenialMatchIsRedactedByTheCommandSummaryHelper proves the bridge the
// package installs at startup: a denial excerpt in the server must be redacted
// exactly like an audit command summary, and must never show a payload.
func TestDenialMatchIsRedactedByTheCommandSummaryHelper(t *testing.T) {
	t.Setenv(dispatcher.RulesEnv, `[{"name":"marker","match":"DENIED_MARKER","hint":"stop"}]`)
	command := "curl -H 'Authorization: Bearer synthetic-canary' https://user:pw@example.test/x?token=synthetic DENIED_MARKER --retry 3"
	denied, ok := dispatcher.Check(command).(*dispatcher.BlockedError)
	if !ok {
		t.Fatal("command was not denied")
	}
	if denied.Matched != agentserver.RedactSecretText(denied.Matched) {
		t.Fatalf("matched excerpt was not redacted with the command-summary helper: %q", denied.Matched)
	}
	for _, secret := range []string{"synthetic-canary", "user:pw@"} {
		if strings.Contains(denied.Error(), secret) {
			t.Fatalf("denial leaked %q: %q", secret, denied.Error())
		}
	}
	if !strings.Contains(denied.Matched, "REDACTED") || !strings.Contains(denied.Matched, "DENIED_MARKER") {
		t.Fatalf("matched excerpt lost its redacted context: %q", denied.Matched)
	}
	if len(denied.Matched) > dispatcher.MatchedLimit+len("......") {
		t.Fatalf("matched excerpt was not capped: %d bytes", len(denied.Matched))
	}
	if matcher := dispatcher.ReportedDenial("noise\n" + denied.Error() + "\nmore"); matcher == nil || matcher.Rule != "marker" {
		t.Fatalf("ReportedDenial lost the current Agent message: %#v", matcher)
	}
}

// A byte cut must never split a multi-byte UTF-8 rune into U+FFFD.
func TestUTF8CutsKeepRuneBoundaries(t *testing.T) {
	zh := strings.Repeat("凭", 500) + "猜测补全。"
	for _, tt := range []struct {
		name string
		got  string
		max  int
		want string
	}{
		{"tail of short text is unchanged", agentserver.Utf8Tail("abc", 10), 10, "abc"},
		{"head of short text is unchanged", agentserver.Utf8Head("abc", 10), 10, "abc"},
		{"tail drops a split rune", agentserver.Utf8Tail("凭猜测", 7), 7, "猜测"},
		{"head drops a split rune", agentserver.Utf8Head("凭猜测", 4), 4, "凭"},
		{"zero tail is empty", agentserver.Utf8Tail("凭", 0), 0, ""},
		{"zero head is empty", agentserver.Utf8Head("凭", 0), 0, ""},
		{"sanitizeSecretText tail", agentserver.SanitizeSecretText(zh), 1200, ""},
		{"trimTail", agentserver.TrimTail(zh, 1001), 1001, ""},
		{"tailText", agentserver.TailText(zh, 1001), 1001, ""},
		{"capToolOutput", agentserver.CapToolOutput(strings.Repeat("测", agentserver.MaxToolOutputBytes)), len(strings.Repeat("测", agentserver.MaxToolOutputBytes)), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !utf8.ValidString(tt.got) || strings.ContainsRune(tt.got, utf8.RuneError) {
				t.Fatalf("cut split a rune: %q", tt.got[:min(len(tt.got), 12)])
			}
			if len(tt.got) > tt.max {
				t.Fatalf("cut kept %d bytes, max %d", len(tt.got), tt.max)
			}
			if tt.want != "" && tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestAuditTailBufferKeepsBoundedUTF8Suffix(t *testing.T) {
	buf := newAuditTailBuffer(16)
	buf.WriteString(strings.Repeat("a", 1024))
	if got := buf.Len(); got > 16 {
		t.Fatalf("tail buffer grew past bound: %d", got)
	}
	buf.WriteString("0123456789abcdef")
	buf.WriteString("XYZ")
	if got := buf.String(); got != "3456789abcdefXYZ" {
		t.Fatalf("unexpected tail suffix: %q", got)
	}

	zhBuf := newAuditTailBuffer(7)
	zhBuf.WriteString("凭猜测")
	if got := zhBuf.String(); got != "猜测" {
		t.Fatalf("tail = %q, want 猜测", got)
	}
}
