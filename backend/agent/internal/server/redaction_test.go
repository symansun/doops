package server

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactSecretTextPEMLineCountAndTruncated(t *testing.T) {
	pem := "before\n-----BEGIN PRIVATE KEY-----\nheader\ncanary-pem\n-----END PRIVATE KEY-----\nafter\n"
	got := redactSecretText(pem)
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
		got := redactSecretText(input)
		for _, marker := range []string{"password-canary", "query-canary", "sig-canary", "AKIA1234567890ABCDEF", "ghp_123", "glpat-123", "canary-token-value", "eyJhbGci"} {
			if strings.Contains(got, marker) {
				t.Errorf("marker %q survived input %q as %q", marker, input, got)
			}
		}
	}
}

func TestRedactSecretTextCleanFastPath(t *testing.T) {
	input := "normal operational output with no credentials or special markers"
	if got := redactSecretText(input); got != input {
		t.Fatalf("clean text changed: %q", got)
	}
}

func TestPromptRedactionPolicyPrecedenceAndModes(t *testing.T) {
	const sample = "token prompt-redaction-canary-value secret prompt-redaction-second-value"

	// 1. Default (both unset) -> redact.
	t.Setenv(envPromptRedaction, "")
	t.Setenv(envTerminalAIRedaction, "")
	if got := promptRedactionMode(); got != "redact" {
		t.Fatalf("default mode = %q, want redact", got)
	}
	redacted, changed := redactPromptInput(sample)
	if !changed || strings.Contains(redacted, "prompt-redaction-canary-value") || strings.Contains(redacted, "prompt-redaction-second-value") {
		t.Fatalf("default mode did not redact secrets: changed=%t got=%q", changed, redacted)
	}

	// 2. Fallback to DOOPS_TERMINAL_AI_REDACTION when DOOPS_PROMPT_REDACTION is unset.
	t.Setenv(envPromptRedaction, "")
	t.Setenv(envTerminalAIRedaction, "off")
	if got := promptRedactionMode(); got != "off" {
		t.Fatalf("fallback off mode = %q, want off", got)
	}
	if out, ch := redactPromptInput(sample); ch || out != sample {
		t.Fatalf("fallback off mode must pass through unchanged: changed=%t out=%q", ch, out)
	}

	t.Setenv(envTerminalAIRedaction, "audit")
	if got := promptRedactionMode(); got != "audit" {
		t.Fatalf("fallback audit mode = %q, want audit", got)
	}
	if out, ch := redactPromptInput(sample); ch || out != sample {
		t.Fatalf("fallback audit mode must pass through unchanged: changed=%t out=%q", ch, out)
	}

	// 3. DOOPS_PROMPT_REDACTION takes precedence over DOOPS_TERMINAL_AI_REDACTION.
	t.Setenv(envPromptRedaction, "redact")
	t.Setenv(envTerminalAIRedaction, "off")
	if got := promptRedactionMode(); got != "redact" {
		t.Fatalf("precedence redact mode = %q, want redact", got)
	}
	if out, ch := redactPromptInput(sample); !ch || strings.Contains(out, "prompt-redaction-canary-value") {
		t.Fatalf("DOOPS_PROMPT_REDACTION=redact must override terminal off: changed=%t out=%q", ch, out)
	}

	t.Setenv(envPromptRedaction, "off")
	t.Setenv(envTerminalAIRedaction, "redact")
	if got := promptRedactionMode(); got != "off" {
		t.Fatalf("precedence off mode = %q, want off", got)
	}
	if out, ch := redactPromptInput(sample); ch || out != sample {
		t.Fatalf("DOOPS_PROMPT_REDACTION=off must override terminal redact: changed=%t out=%q", ch, out)
	}

	// 4. Normal operational text (including long multi-kilobyte text) is untouched and never truncated.
	t.Setenv(envPromptRedaction, "redact")
	t.Setenv(envTerminalAIRedaction, "")
	normalOps := "检查命名空间 prod 的 Pod 状态：kubectl get pods -n prod -o wide && df -h\n" + strings.Repeat("status=Running pod=web-0\n", 120)
	if out, ch := redactPromptInput(normalOps); ch || out != normalOps {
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
		got := redactSecretText(input)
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
		got := redactSecretText(input)
		if strings.Contains(got, "supersecretvalue") || strings.Contains(got, "canary-token-value") {
			t.Fatalf("credential survived: in=%q out=%q", input, got)
		}
	}
}

func TestRedactSecretTextJSONQuotedValuesAndPlatformTokens(t *testing.T) {
	jsonInput := `{"password": "RealJSONPassword99", "apiKey": "custom-model-key-998877", "access_secret": "access-secret-canary-4455", "ok": "visible", "empty": "", "masked": "...REDACTED", "broker_token": "[REDACTED_CREDENTIAL]"}`
	gotJSON := redactSecretText(jsonInput)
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
		out := redactSecretText(tc)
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
	t.Cleanup(func() { setActiveModelSecrets(nil) })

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
	syncModelSecretScrubberFromSettings(settings)

	rawJSON, _ := json.Marshal(settings)
	rawOut := scrubActiveModelSecrets(string(rawJSON))
	if strings.Contains(rawOut, platformCanary) || strings.Contains(rawOut, personalCanary) {
		t.Fatalf("raw model key survived scrubber: %s", rawOut)
	}

	// Emulate `base64 /root/.agent/settings.json` with arbitrary leading bytes (offsets 0, 1, 2).
	for _, prefix := range []string{"", " ", "  "} {
		b64 := base64.StdEncoding.EncodeToString([]byte(prefix + string(rawJSON)))
		scrubbedB64 := scrubActiveModelSecrets(b64)
		if scrubbedB64 == b64 || !strings.Contains(scrubbedB64, modelSecretRedactionReplacement) {
			t.Fatalf("base64-encoded settings (prefix len=%d) was not scrubbed", len(prefix))
		}
	}

	// Emulate hex dump (`xxd -p /root/.agent/settings.json`).
	hexDump := hex.EncodeToString(rawJSON)
	scrubbedHex := string(scrubActiveModelSecretsBytes([]byte(hexDump)))
	if strings.Contains(scrubbedHex, hex.EncodeToString([]byte(platformCanary))) ||
		strings.Contains(scrubbedHex, hex.EncodeToString([]byte(personalCanary))) {
		t.Fatalf("hex-encoded model key survived scrubber")
	}

	// Clearing active secrets restores clean passthrough.
	setActiveModelSecrets(nil)
	if got := scrubActiveModelSecrets(platformCanary); got != platformCanary {
		t.Fatalf("expected passthrough after clearing secrets, got %q", got)
	}
}

func BenchmarkRedactSecretTextClean(b *testing.B) {
	input := "normal operational output with no credentials or special markers"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = redactSecretText(input)
	}
}
