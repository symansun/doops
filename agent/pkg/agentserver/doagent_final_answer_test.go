package agentserver

import (
	"strings"
	"testing"
)

func textUpdate(kind, text string) map[string]interface{} {
	return map[string]interface{}{
		"sessionUpdate": kind,
		"content":       map[string]interface{}{"type": "text", "text": text},
	}
}

func TestFinalAnswerReturnsModelReply(t *testing.T) {
	c := NewDoagentToolTraceCollector(false)
	if err := c.Collect(textUpdate("agent_message", "zyj pods are on release-20261015")); err != nil {
		t.Fatal(err)
	}
	answer, err := c.finalAnswer()
	if err != nil || answer != "zyj pods are on release-20261015" {
		t.Fatalf("answer = %q, err = %v", answer, err)
	}
}

func TestFinalAnswerUsesStreamedReplyWhenNoFinalMessage(t *testing.T) {
	c := NewDoagentToolTraceCollector(false)
	if err := c.Collect(textUpdate(doagentStreamedReplyUpdate, "streamed only")); err != nil {
		t.Fatal(err)
	}
	if answer, err := c.finalAnswer(); err != nil || answer != "streamed only" {
		t.Fatalf("answer = %q, err = %v", answer, err)
	}
}

func TestStreamedReplyNeverOverridesFinalMessage(t *testing.T) {
	c := NewDoagentToolTraceCollector(false)
	if err := c.Collect(textUpdate("agent_message", "final")); err != nil {
		t.Fatal(err)
	}
	if err := c.Collect(textUpdate(doagentStreamedReplyUpdate, "chunks")); err != nil {
		t.Fatalf("streamed reply after final message must not fail: %v", err)
	}
	if answer, _ := c.finalAnswer(); answer != "final" {
		t.Fatalf("answer = %q, want final", answer)
	}
}

func TestFinalAnswerReportsSilentTurnInsteadOfOperationComplete(t *testing.T) {
	c := NewDoagentToolTraceCollector(false)
	_, err := c.finalAnswer()
	if err == nil || !strings.HasPrefix(err.Error(), "doagent_no_final_answer") {
		t.Fatalf("silent turn must be an explicit error, got %v", err)
	}
}

func TestFinalAnswerRedactsSecrets(t *testing.T) {
	c := NewDoagentToolTraceCollector(false)
	if err := c.Collect(textUpdate("agent_message", "uri postgres://app:s3cret@db/app")); err != nil {
		t.Fatal(err)
	}
	answer, _ := c.finalAnswer()
	if strings.Contains(answer, "s3cret") {
		t.Fatalf("secret leaked: %q", answer)
	}
}

// A long ask answer used to come back as its last 1200 characters, so tables
// and conclusions lost their beginning. Answers are redacted, never truncated.
func TestDoagentAnswersAreRedactedNotTruncated(t *testing.T) {
	const head = "HEAD-MARKER: revision 249 table follows"
	const canary = "synthetic-answer-canary"
	long := head + "\n" + strings.Repeat("| row | value |\n", 400) +
		"connection https://user:" + canary + "@db.example.test/app\nTAIL-MARKER"

	for _, tt := range []struct {
		name string
		got  func(t *testing.T) string
	}{
		{"final answer", func(t *testing.T) string {
			collector := NewDoagentToolTraceCollector(false)
			if err := collector.Collect(textUpdate("agent_message", long)); err != nil {
				t.Fatal(err)
			}
			answer, err := collector.finalAnswer()
			if err != nil {
				t.Fatal(err)
			}
			return answer
		}},
		{"session update message", func(t *testing.T) string {
			update := sanitizeDoagentSessionUpdate(textUpdate("agent_message", long))
			text, err := doagentAgentMessageText(update["content"])
			if err != nil {
				t.Fatal(err)
			}
			return text
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.got(t)
			if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, "TAIL-MARKER") {
				t.Fatalf("answer was truncated: %d bytes, starts %q", len(got), got[:min(len(got), 40)])
			}
			if strings.Contains(got, canary) {
				t.Fatal("answer kept credential material")
			}
		})
	}

	// Error text keeps its cap: it is not a result.
	if got := SanitizeSecretText(long); len(got) > 1200 {
		t.Fatalf("error text cap removed: %d bytes", len(got))
	}
}
