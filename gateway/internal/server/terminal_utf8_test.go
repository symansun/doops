package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"testing"
)

func TestEnsureUTF8LocaleEnv(t *testing.T) {
	t.Run("injects LANG when absent", func(t *testing.T) {
		got := agentserver.EnsureUTF8LocaleEnv([]string{"PATH=/usr/bin"})
		if !containsEnv(got, "LANG=C.UTF-8") {
			t.Fatalf("expected LANG=C.UTF-8, got %v", got)
		}
	})

	t.Run("upgrades C and POSIX locales to C.UTF-8", func(t *testing.T) {
		got := agentserver.EnsureUTF8LocaleEnv([]string{"LANG=POSIX", "LC_ALL=C", "LC_CTYPE=POSIX"})
		if !containsEnv(got, "LANG=C.UTF-8") {
			t.Fatalf("expected LANG=C.UTF-8 in %v", got)
		}
		for _, forbidden := range []string{"LC_ALL=C", "LC_CTYPE=POSIX"} {
			if containsEnv(got, forbidden) {
				t.Fatalf("did not expect legacy override %s in %v", forbidden, got)
			}
		}
	})

	t.Run("preserves existing UTF-8 locales", func(t *testing.T) {
		got := agentserver.EnsureUTF8LocaleEnv([]string{"LANG=zh_CN.UTF-8", "LC_CTYPE=en_US.UTF-8"})
		if !containsEnv(got, "LANG=zh_CN.UTF-8") || !containsEnv(got, "LC_CTYPE=en_US.UTF-8") {
			t.Fatalf("expected existing UTF-8 locales preserved, got %v", got)
		}
	})
}

func TestTerminalSessionEnablesUTF8AndIUTF8(t *testing.T) {
	gw := agentserver.NewGateway()
	t.Cleanup(gw.Terminals.CloseAll)

	session, err := gw.Terminals.Open("session-utf8", 120, 32)
	if err != nil {
		t.Fatalf("open terminal: %v", err)
	}
	defer gw.Terminals.Close("session-utf8", session.Id)

	// 验证中文 UTF-8 往返、LANG 包含 UTF-8、以及 stty 开启 iutf8（非 -iutf8）。
	script := "printf 'ZH=中文输出正常 LANG=%s STTY=%s\\n' \"$LANG\" \"$(stty -a | tr ' ' '\\n' | grep -E '^-?iutf8$' | head -n1)\"; echo UTF8_PROBE_DONE" + testNL
	if err := gw.Terminals.Write("session-utf8", session.Id, []byte(script)); err != nil {
		t.Fatalf("write: %v", err)
	}

	var cursor int64
	out := terminalTestDrain(t, gw, "session-utf8", session.Id, &cursor, "UTF8_PROBE_DONE")
	if !strings.Contains(out, "ZH=中文输出正常") {
		t.Fatalf("expected Chinese output in PTY, got %q", out)
	}
	if strings.Contains(out, "STTY=-iutf8") {
		t.Fatalf("expected PTY termios iutf8 enabled, got %q", out)
	}
}

func containsEnv(env []string, target string) bool {
	for _, kv := range env {
		if kv == target {
			return true
		}
	}
	return false
}
