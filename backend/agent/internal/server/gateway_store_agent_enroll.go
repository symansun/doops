package server

import (
	"strings"
	"time"
)

// AgentEnrollment is the stored record for one agent registration credential.
// Plaintext is never stored.
type AgentEnrollment struct {
	ID        string    `json:"id"`
	Cluster   string    `json:"cluster"`
	Instance  string    `json:"instance"`
	Prefix    string    `json:"prefix"`
	Revoked   bool      `json:"revoked"`
	Enforced  bool      `json:"enforced"`
	CreatedAt time.Time `json:"created_at"`
}

// CreatedAgentEnrollment is returned once, when the credential is issued.
type CreatedAgentEnrollment struct {
	ID        string `json:"id"`
	Prefix    string `json:"prefix"`
	Plaintext string `json:"-"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
}

// TargetHasActiveAgentEnrollment reports whether this target already accepted
// a connection carrying one of its enrollment tokens. Until then the target
// stays open and an existing Agent keeps its current registration.

// ConfirmAgentEnrollment records that the Agent for this target connected with
// the issued token. Later connections to the same target must present one.

func agentEnrollmentIDFromPlaintext(token string) string {
	parts := strings.Split(strings.TrimSpace(token), "_")
	if len(parts) != 5 || parts[0] != "dga" || parts[1] != "aen" || parts[2] != "aen" || parts[3] == "" || parts[4] == "" {
		return ""
	}
	return "aen_" + parts[3]
}
