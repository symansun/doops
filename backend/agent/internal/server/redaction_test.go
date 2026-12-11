package server

import (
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
	const sample = "curl -H 'Authorization: Bearer synth-bearer-canary-998877' https://api.example.test && sk-live-synthcanary123456789012"

	// 1. Default (both unset) -> redact.
	t.Setenv(envPromptRedaction, "")
	t.Setenv(envTerminalAIRedaction, "")
	if got := promptRedactionMode(); got != "redact" {
		t.Fatalf("default mode = %q, want redact", got)
	}
	redacted, changed := redactPromptInput(sample)
	if !changed || strings.Contains(redacted, "synth-bearer-canary-998877") || strings.Contains(redacted, "sk-live-synthcanary123456789012") {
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
	if out, ch := redactPromptInput(sample); !ch || strings.Contains(out, "synth-bearer-canary-998877") {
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

func BenchmarkRedactSecretTextClean(b *testing.B) {
	input := "normal operational output with no credentials or special markers"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = redactSecretText(input)
	}
}
