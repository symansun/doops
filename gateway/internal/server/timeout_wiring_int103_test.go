package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"testing"
	"time"
)

// INT-103 moved the credential/execution resume windows, the Agent-side
// execution TTL, and the HTTP shutdown budget off their literals (and off the
// silent env readers). These cases pin the table as the only source.

// TestResumeWindowsComeFromTheTable covers the three values that used to be read
// from the environment by executionResumeGraceFromEnv / executionResumeTTLFromEnv
// / durationFromEnv, and the HTTP shutdown budget.
func TestResumeWindowsComeFromTheTable(t *testing.T) {
	withTimeoutField(t, func(d *agentserver.TimeoutDefaults) {
		d.ExecutionResumeGrace = 7 * time.Second
		d.ExecutionResumeTTL = 11 * time.Minute
		d.AgentExecutionTTL = 13 * time.Minute
		d.HTTPShutdownTimeout = 3 * time.Second
	})
	if got := agentserver.ExecutionResumeGrace(); got != 7*time.Second {
		t.Fatalf("execution resume grace = %s, want the 7s table value", got)
	}
	if got := agentserver.ExecutionResumeTTL(); got != 11*time.Minute {
		t.Fatalf("execution resume ttl = %s, want the 11m table value", got)
	}
	if got := agentserver.AgentExecutionTTL(); got != 13*time.Minute {
		t.Fatalf("agent execution ttl = %s, want the 13m table value", got)
	}
	if got := agentserver.HTTPShutdownTimeout(); got != 3*time.Second {
		t.Fatalf("HTTP shutdown budget = %s, want the 3s table value", got)
	}
	if got := newExecutionRegistry(0).ttl; got != 11*time.Minute {
		t.Fatalf("newExecutionRegistry(0) ttl = %s, want the 11m table value", got)
	}
	if got := agentserver.NewAgentExecutionRegistry(0).Ttl; got != 13*time.Minute {
		t.Fatalf("newAgentExecutionRegistry(0) ttl = %s, want the 13m table value", got)
	}
	store := openTestGatewayStore(t)
	t.Cleanup(func() { store.Close() })
	hub := NewGatewayHub(store, GatewayHubOptions{})
	if got := hub.opts.ExecutionResumeGrace; got != 7*time.Second {
		t.Fatalf("hub resume grace = %s, want the 7s table value", got)
	}
	if got := hub.opts.ExecutionResumeTTL; got != 11*time.Minute {
		t.Fatalf("hub resume ttl = %s, want the 11m table value", got)
	}
}

// TestResumeAndShutdownBudgetsFallBackWhenTheTableIsZero keeps a zeroed table
// from becoming a zero-deadline context.
func TestResumeAndShutdownBudgetsFallBackWhenTheTableIsZero(t *testing.T) {
	withTimeoutField(t, func(d *agentserver.TimeoutDefaults) {
		d.ExecutionResumeGrace = 0
		d.ExecutionResumeTTL = 0
		d.AgentExecutionTTL = 0
		d.HTTPShutdownTimeout = 0
	})
	defaults := agentserver.DefaultTimeouts()
	if got := agentserver.ExecutionResumeGrace(); got != defaults.ExecutionResumeGrace {
		t.Fatalf("zeroed resume grace fell back to %s, want %s", got, defaults.ExecutionResumeGrace)
	}
	if got := agentserver.ExecutionResumeTTL(); got != defaults.ExecutionResumeTTL {
		t.Fatalf("zeroed resume ttl fell back to %s, want %s", got, defaults.ExecutionResumeTTL)
	}
	if got := agentserver.AgentExecutionTTL(); got != defaults.AgentExecutionTTL {
		t.Fatalf("zeroed agent ttl fell back to %s, want %s", got, defaults.AgentExecutionTTL)
	}
	if got := agentserver.HTTPShutdownTimeout(); got != defaults.HTTPShutdownTimeout {
		t.Fatalf("zeroed shutdown budget fell back to %s, want %s", got, defaults.HTTPShutdownTimeout)
	}
}

// TestResumeBudgetsRejectInvalidEnvValues is the startup contract: a typo must
// stop the process with the shared prefix instead of silently pinning a default.
func TestResumeBudgetsRejectInvalidEnvValues(t *testing.T) {
	cases := []struct {
		name string
		env  string
		raw  string
	}{
		{"resume grace is not a duration", "DOOPS_EXECUTION_RESUME_GRACE", "soon"},
		{"resume ttl is negative", "DOOPS_EXECUTION_RESUME_TTL", "-5s"},
		{"agent execution ttl has a unit typo", "DOOPS_AGENT_EXECUTION_TTL", "60x"},
		{"http shutdown budget is zero", "DOOPS_HTTP_SHUTDOWN_TIMEOUT", "0s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := agentserver.LoadTimeouts(func(name string) string {
				if name == c.env {
					return c.raw
				}
				return ""
			})
			if err == nil {
				t.Fatalf("%s=%q was accepted; an invalid timeout must stop the process", c.env, c.raw)
			}
			if !strings.Contains(err.Error(), "gateway_timeout_config_invalid: ") {
				t.Fatalf("error %q lacks the shared prefix", err.Error())
			}
			if !strings.Contains(err.Error(), c.env) {
				t.Fatalf("error %q does not name %s", err.Error(), c.env)
			}
		})
	}
}

// TestResumeGraceLongerThanItsTTLIsRejected is I9: waiting past the expiry of
// the record being waited on is a configuration error, not a tuning choice.
func TestResumeGraceLongerThanItsTTLIsRejected(t *testing.T) {
	_, err := agentserver.LoadTimeouts(func(name string) string {
		switch name {
		case "DOOPS_EXECUTION_RESUME_GRACE":
			return "8m"
		case "DOOPS_EXECUTION_RESUME_TTL":
			return "5m"
		}
		return ""
	})
	if err == nil {
		t.Fatal("an 8m resume grace above a 5m TTL was accepted")
	}
	for _, want := range []string{"gateway_timeout_config_invalid: ", "executionResumeGrace", "must not exceed executionResumeTTL"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err.Error(), want)
		}
	}
}
