package protocol

import (
	"regexp"
	"strings"
)

var (
	hostAccessNsenterRe    = regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:/usr/bin/|/bin/)?nsenter(?:\s|$)`)
	hostAccessChrootHostRe = regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:/usr/sbin/|/sbin/)?chroot\s+/host(?:/|\s|$)`)
	hostAccessMountPathRe  = regexp.MustCompile(`(?:^|[\s;|&(=:'"])/host/(?:etc|var|root|proc|sys|usr|opt|home|data|run|lib|sbin|bin)(?:/|[\s;|&)'"]|$)`)
)

// ClassifyHostAccess inspects a shell command and reports whether it explicitly
// targets the underlying host OS (via nsenter, chroot /host, or /host/* mount).
// This is observational audit tagging, not a security boundary.
func ClassifyHostAccess(command string) (bool, string) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false, ""
	}
	if hostAccessNsenterRe.MatchString(trimmed) {
		return true, "nsenter"
	}
	if hostAccessChrootHostRe.MatchString(trimmed) {
		return true, "chroot_host"
	}
	if hostAccessMountPathRe.MatchString(trimmed) {
		return true, "host_mount"
	}
	return false, ""
}

// GuardPolicySyncMethod is the Gateway -> Agent direct tunnel JSON-RPC method
// that delivers the unified, versioned interception policy snapshot.
const GuardPolicySyncMethod = "agent/guard_policy/apply"

// GatewayAuditSubcommandMethod is the Agent -> Gateway reverse JSON-RPC method
// used to persist correlated PTY and AI sub-command audit events. Gateway
// always stamps authoritative user identity and client IP from the session
// token; Agent payloads cannot assert user_id or client_ip.
const GatewayAuditSubcommandMethod = "gateway/audit/subcommand"

// GuardPolicyRuleDTO is one admin-configured interception rule projected for
// Agent-side evaluation.
type GuardPolicyRuleDTO struct {
	ID      string `json:"id"`
	Pattern string `json:"pattern"`
	Scope   string `json:"scope"` // all | prompt | command
	Enabled bool   `json:"enabled"`
}

// GuardPolicySnapshot is the single authoritative interception policy pushed
// from Gateway MongoDB to Agents.
type GuardPolicySnapshot struct {
	SchemaVersion      string               `json:"schemaVersion"`
	Revision           uint64               `json:"revision"`
	Digest             string               `json:"digest"`
	SensitiveEnabled   bool                 `json:"sensitive_enabled"`
	TargetWhitelisted  bool                 `json:"target_whitelisted"`
	WhitelistedUserIDs []string             `json:"whitelisted_user_ids,omitempty"`
	Rules              []GuardPolicyRuleDTO `json:"rules,omitempty"`
	GuardToggles       map[string]bool      `json:"guard_toggles,omitempty"`
}

// GuardPolicyApplyResult acknowledges the revision compiled by the Agent.
type GuardPolicyApplyResult struct {
	Applied  bool   `json:"applied"`
	Revision uint64 `json:"revision"`
	Digest   string `json:"digest"`
}

// AuditSubcommandParams carries one redacted sub-command execution or policy
// denial from Agent to Gateway. Actor identity and client IP are bound on the
// Gateway side via Token (never supplied by Agent).
type AuditSubcommandParams struct {
	Token       string `json:"token"`
	Surface     string `json:"surface"`                // pty | ai_bash | ai_skill | ai_k8s | ai_write
	Action      string `json:"action,omitempty"`       // terminal:exec | ai:exec | ai:skill | ai:k8s
	ToolName    string `json:"tool_name,omitempty"`    // Bash | doops-shell | mcp_doops_helm | ...
	ExecDomain  string `json:"exec_domain,omitempty"`  // host | container | k8s | ssh
	TargetHost  string `json:"target_host,omitempty"`  // node hostname or ssh host
	Command     string `json:"command"`                // already redacted command summary
	Status      string `json:"status"`                 // success | error | blocked
	ExitCode    int    `json:"exit_code,omitempty"`    // process exit code when known
	HasExitCode bool   `json:"has_exit_code,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	Error       string `json:"error,omitempty"`        // redacted error or block category
	BlockedRule string `json:"blocked_rule,omitempty"` // guard rule name when blocked
	Output      string `json:"output,omitempty"`       // redacted head+tail excerpt
	ToolCallID  string `json:"tool_call_id,omitempty"` // idempotency key within parent turn
	SessionID   string `json:"session_id,omitempty"`
	TermID      string `json:"term_id,omitempty"`
	Source      string `json:"source,omitempty"` // ai_suggestion | shell_hook | echo_verified
}
