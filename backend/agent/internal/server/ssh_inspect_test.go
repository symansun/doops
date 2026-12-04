package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSSHInspectOutputSchema(t *testing.T) {
	r := &SSHInspectReport{Status: "pass", Metrics: []map[string]interface{}{}, Checks: []map[string]interface{}{}, Charts: []map[string]interface{}{}}
	parseSSHInspectOutput("memory", []byte("MemTotal: 1024 kB\nSwapFree: 5 kB"), r)
	if len(r.Metrics) != 2 {
		t.Fatalf("metrics=%d", len(r.Metrics))
	}
	parseSSHInspectOutput("ports", []byte("LISTEN 0 128 0.0.0.0:22"), r)
	parseSSHInspectOutput("who", []byte("alice pts/0 2026-01-01"), r)
	parseSSHInspectOutput("process", []byte("123 sshd 1.0 20 S"), r)
	if len(r.Checks) < 3 {
		t.Fatalf("checks=%d", len(r.Checks))
	}
}
func TestSSHInspectSecurityFingerprints(t *testing.T) {
	r := &SSHInspectReport{Checks: []map[string]interface{}{}}
	hash := strings.Repeat("a", 64)
	parseSSHInspectOutput("security", []byte("kptr_restrict=2\n"+hash+"  /etc/passwd\nabc /etc/invalid"), r)
	if len(r.Checks) != 2 || r.Checks[0]["name"] != "kptr_restrict" || r.Checks[1]["name"] != "/etc/passwd_fingerprint" || r.Checks[1]["value"] != hash {
		t.Fatalf("checks=%v", r.Checks)
	}
}
func TestSSHInspectErrorClassification(t *testing.T) {
	for _, tc := range []struct{ in, want string }{{"authentication failed", "auth_failed"}, {"connection refused", "unreachable"}, {"context deadline exceeded", "timeout"}, {"known_hosts blocked", "host_key_blocked"}} {
		e := classifySSHInspectError(errors.New(tc.in))
		if !strings.Contains(e.Error(), tc.want) {
			t.Fatalf("%q => %v", tc.in, e)
		}
	}
}
func TestSSHInspectCommandTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, e := runSSHInspectCommand(ctx, nil, "true", sshInspectOptions{CommandTimeout: time.Millisecond}); e == nil {
		t.Fatal("expected connection error")
	}
}
