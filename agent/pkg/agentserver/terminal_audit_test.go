package agentserver

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/protocol/protocol"
)

func TestPTYCommandAuditorOSC633StripAndDedup(t *testing.T) {
	a := newPTYCommandAuditor("term_abc12345", "sess-pty", "node-01", false, true, nil)
	var mu sync.Mutex
	var events []protocol.AuditSubcommandParams
	a.emitHook = func(ev protocol.AuditSubcommandParams) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	cmd := "nsenter -t 1 -m -u -i -n -p -- id"
	b64 := base64.StdEncoding.EncodeToString([]byte(cmd))
	marker := "\x1b]633;E;42;" + b64 + "\x07"
	// Split the marker across two chunks to test carry buffer boundary handling.
	part1 := "prompt$ " + marker[:12]
	part2 := marker[12:] + "uid=0(root)\r\n\x1b]133;D;0\x07"
	// Duplicate histnum=42 must be ignored.
	dupChunk := "\x1b]633;E;42;" + b64 + "\x07\x1b]133;D;0\x07"

	out1 := string(a.ProcessOutput([]byte(part1)))
	out2 := string(a.ProcessOutput([]byte(part2)))
	out3 := string(a.ProcessOutput([]byte(dupChunk)))
	combined := out1 + out2 + out3

	if strings.Contains(combined, "633;E;") {
		t.Fatalf("private OSC 633;E leaked to client buffer: %q", combined)
	}
	if !strings.Contains(combined, "\x1b]133;D;0\x07") {
		t.Fatalf("OSC 133;D must stay intact for xterm.js: %q", combined)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 {
		t.Fatalf("got %d emitted events, want 1: %+v", len(events), events)
	}
	ev := events[0]
	if ev.Command != cmd || ev.ExecDomain != "host" || !ev.HasExitCode || ev.ExitCode != 0 || ev.TargetHost != "node-01" {
		t.Fatalf("unexpected audited event: %+v", ev)
	}
}

func TestPTYCommandAuditorRealPTYAndNoEchoPasswordSuppression(t *testing.T) {
	tm := NewTerminalManager()
	defer tm.CloseAll()

	session, err := tm.Open("sess-real-pty", 120, 32)
	if err != nil {
		t.Fatalf("open PTY: %v", err)
	}
	defer tm.Close("sess-real-pty", session.Id)

	var mu sync.Mutex
	var events []protocol.AuditSubcommandParams
	session.auditor.emitHook = func(ev protocol.AuditSubcommandParams) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	// Give the shell a moment to initialize its prompt.
	time.Sleep(250 * time.Millisecond)

	// 1. Run a normal command -> must be audited.
	if err := session.Write([]byte("echo AUDIT_VISIBLE_OK\n")); err != nil {
		t.Fatalf("write visible cmd: %v", err)
	}
	time.Sleep(250 * time.Millisecond)

	// 2. Disable kernel PTY ECHO (exact mechanism used by sudo/passwd/mysql -p/ssh)
	// and type a synthetic secret -> MUST NOT be captured!
	if err := session.Write([]byte("stty -echo; read -r canary_pw; stty echo; echo DONE_PW\n")); err != nil {
		t.Fatalf("write stty -echo: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := session.Write([]byte("CANARY_NOECHO_SECRET_999\n")); err != nil {
		t.Fatalf("write secret under no-echo: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	session.auditor.Flush(nil)

	mu.Lock()
	defer mu.Unlock()
	sawVisible := false
	for _, ev := range events {
		if strings.Contains(ev.Command, "CANARY_NOECHO_SECRET_999") {
			t.Fatalf("no-echo password leaked into PTY audit: %+v", ev)
		}
		if strings.Contains(ev.Command, "AUDIT_VISIBLE_OK") {
			sawVisible = true
		}
	}
	if !sawVisible {
		t.Fatalf("expected visible command AUDIT_VISIBLE_OK to be captured, got events=%+v", events)
	}
}

func TestPTYCommandAuditorSSHEchoVerificationAndAltScreen(t *testing.T) {
	a := newPTYCommandAuditor("term_ssh1234", "sess-ssh", "10.20.30.40", true, false, nil)
	var events []protocol.AuditSubcommandParams
	a.emitHook = func(ev protocol.AuditSubcommandParams) {
		events = append(events, ev)
	}

	// 1. Normal SSH command echoed back by remote TTY -> captured.
	a.ProcessOutput([]byte("root@10.20.30.40:~# "))
	a.ObserveInput([]byte("uptime"))
	a.ProcessOutput([]byte("uptime"))
	a.ObserveInput([]byte("\r"))

	// 2. Remote sudo password prompt (no echo) -> MUST NOT be captured.
	a.ProcessOutput([]byte("\r\n[sudo] password for root: "))
	a.ObserveInput([]byte("CANARY_SSH_SUDO_PW\r"))

	// 3. Even without a recognized prompt string, un-echoed input -> MUST NOT be captured.
	a.ProcessOutput([]byte("\r\nEnter custom auth: "))
	a.ObserveInput([]byte("CANARY_UNECHOED_TOKEN\r"))

	// 4. Alt-screen TUI (vim/top) -> MUST NOT capture keystrokes as commands.
	a.ProcessOutput([]byte("\x1b[?1049h"))
	a.ObserveInput([]byte(":wq!\r"))
	a.ProcessOutput([]byte("\x1b[?1049l"))

	if len(events) != 1 {
		t.Fatalf("got %d SSH events, want 1: %+v", len(events), events)
	}
	if events[0].Command != "uptime" || events[0].TargetHost != "10.20.30.40" || events[0].ExecDomain != "ssh" {
		t.Fatalf("unexpected SSH event: %+v", events[0])
	}
}

func TestBuildDoagentToolSubcommandAuditRedactsAndSkipsDuplicates(t *testing.T) {
	ec := int32(0)
	canaryTok := "CANARY_TOK_777"
	headerFlag := "-H"
	authVal := "Authorization: " + "Bearer " + canaryTok
	bashInput, _ := json.Marshal(map[string]any{"command": "nsenter -t 1 -- curl " + headerFlag + " '" + authVal + "' https://example.com"})
	ev, ok := buildDoagentToolSubcommandAudit("sess-ai", DoagentToolTrace{
		ToolCallID: "call_1",
		ToolName:   "Bash",
		Status:     "completed",
		ExitCode:   &ec,
		InputJSON:  bashInput,
	})
	if !ok {
		t.Fatal("expected Bash trace to produce subcommand audit")
	}
	if ev.ExecDomain != "host" || ev.Surface != "ai_bash" || ev.ToolCallID != "call_1" {
		t.Fatalf("unexpected Bash audit: %+v", ev)
	}
	if strings.Contains(ev.Command, "CANARY_TOK_777") {
		t.Fatalf("token leaked into AI subcommand audit: %s", ev.Command)
	}

	// Tools with dedicated authoritative audit rows or read-only helpers must be skipped.
	for _, skipTool := range []string{"Read", "Glob", "Grep", "mcp_doops_ssh_exec", "mcp_doops_skill_exec"} {
		if _, ok := buildDoagentToolSubcommandAudit("sess-ai", DoagentToolTrace{
			ToolCallID: "call_skip",
			ToolName:   skipTool,
			Status:     "completed",
			InputJSON:  bashInput,
		}); ok {
			t.Errorf("expected tool %q to be skipped", skipTool)
		}
	}
}
