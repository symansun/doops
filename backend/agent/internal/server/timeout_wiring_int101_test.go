package server

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The hub zero-value fallback block and the audit purge backoff used to spell
// their budget as a literal. These tests pin the table as the only source: a
// non-default table value must change what the process does, and the literals
// must not come back.

func TestHubZeroOptionsTakeBudgetsFromTheTable(t *testing.T) {
	// The environment is the path an operator actually uses; loadTimeouts is the
	// same parser the process start-up uses.
	t.Setenv("DOOPS_OPERATION_TIMEOUT", "7m")
	t.Setenv("DOOPS_DETACHED_TASK_TIMEOUT", "3h")
	t.Setenv("DOOPS_TARGET_RECONNECT_GRACE", "17s")
	loaded, err := loadTimeouts(os.Getenv)
	if err != nil {
		t.Fatalf("load timeouts: %v", err)
	}
	withTimeoutField(t, func(d *timeoutDefaults) { *d = loaded })
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	hub := NewGatewayHub(store, GatewayHubOptions{})
	if got := hub.opts.OperationTimeout; got != 7*time.Minute {
		t.Fatalf("hub operation timeout = %s, want the 7m table value", got)
	}
	if got := hub.opts.DetachedTaskTimeout; got != 3*time.Hour {
		t.Fatalf("hub detached task timeout = %s, want the 3h table value", got)
	}
	if got := hub.opts.TargetReconnectGrace; got != 17*time.Second {
		t.Fatalf("hub reconnect grace = %s, want the 17s table value", got)
	}
}

// TestWiredTimeoutSitesKeepNoHandWrittenLiteral is the structural half: even a
// passing behaviour test only covers the site it drives, so every site that was
// moved onto the table is scanned for the literal it used to carry.
func TestWiredTimeoutSitesKeepNoHandWrittenLiteral(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source")
	}
	dir := filepath.Dir(file)
	// Needles are whitespace-free: gofmt writes "10 * time.Second" but hand
	// edits write "10*time.Second", and only the expression matters.
	forbidden := map[string][]string{
		"tunnel_hub.go":  {"10*time.Second", "60*time.Minute", "24*time.Hour"},
		"audit_purge.go": {"50*time.Millisecond"},
	}
	if len(forbidden) != 2 {
		t.Fatalf("scan set shrank to %d files; it must cover all wired sites", len(forbidden))
	}
	for name, needles := range forbidden {
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		lines := strings.Split(string(src), string(rune(10)))
		for i, line := range lines {
			compact := strings.NewReplacer(" ", "", string(rune(9)), "").Replace(line)
			for _, needle := range needles {
				if strings.Contains(compact, needle) {
					t.Errorf("%s:%d still spells the budget as %q; it must read the timeouts table", name, i+1, needle)
				}
			}
		}
	}
}
