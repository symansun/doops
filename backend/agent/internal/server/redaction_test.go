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

func BenchmarkRedactSecretTextClean(b *testing.B) {
	input := "normal operational output with no credentials or special markers"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = redactSecretText(input)
	}
}
