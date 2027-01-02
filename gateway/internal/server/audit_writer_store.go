package server

import (
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"time"
)

type AuditEvent struct {
	ID               int64
	ManifestRevision uint64
	ResourceRefs     []string
	UserID           string
	Username         string
	TokenID          string
	TokenName        string
	ClientIP         string
	UserAgent        string
	Cluster          string
	Instance         string
	CredentialID     string
	VersionID        string
	GrantID          string
	Scope            *agentserver.CredentialGrantScope
	ResourceVersion  string
	Digest           string
	CorrelationID    string
	Action           GatewayAction
	Session          string
	CommandSummary   string
	Status           string
	Error            string
	Tail             string
	BytesIn          int64
	BytesOut         int64
	Model            string
	InputTokens      int64
	OutputTokens     int64
	TotalTokens      int64
	StartedAt        time.Time
	EndedAt          time.Time
}

type AuditFinish struct {
	Status          string
	Error           string
	Tail            string
	CommandSummary  string
	BytesIn         int64
	BytesOut        int64
	Model           string
	InputTokens     int64
	OutputTokens    int64
	TotalTokens     int64
	Cluster         string
	Instance        string
	VersionID       string
	GrantID         string
	Scope           *agentserver.CredentialGrantScope
	ResourceVersion string
	Digest          string
	EndedAt         time.Time
}

func (e AuditEvent) withAuth(auth TokenAuth) AuditEvent {
	if e.UserID == "" {
		e.UserID = auth.UserID
	}
	if e.Username == "" {
		e.Username = auth.UserName
	}
	if e.TokenID == "" {
		e.TokenID = auth.TokenID
	}
	if e.TokenName == "" {
		e.TokenName = auth.TokenName
	}
	if e.ClientIP == "" {
		e.ClientIP = auth.ClientIP
	}
	if e.UserAgent == "" {
		e.UserAgent = auth.UserAgent
	}
	return e
}

type AuditFilter struct {
	UserID             string
	Username           string
	TokenID            string
	ClientIP           string
	Cluster            string
	Instance           string
	Session            string
	Action             GatewayAction
	Status             string
	Query              string
	Limit              int
	BeforeID           int64
	CorrelationID      string
	Since              time.Time
	Until              time.Time
	HideUpgradeObserve bool
	// VisibleToUser restricts a non-admin query to that user's own events and
	// events that reference a credential they own. Empty means no extra scope.
	VisibleToUser string
}

var errAuditTerminalConflict = errors.New("audit terminal state conflict")

func normalizeAuditFinishDefaults(finish AuditFinish) AuditFinish {
	if finish.EndedAt.IsZero() {
		finish.EndedAt = time.Now().UTC()
	}
	if finish.Status == "" {
		if finish.Error != "" {
			finish.Status = "error"
		} else {
			finish.Status = "success"
		}
	}
	return finish
}

// Terminal audit state is immutable. A late completion may race with
// recovery or an uncertainty transition, but must not overwrite it.

func credentialAuditScopeJSON(scope *agentserver.CredentialGrantScope) (string, error) {
	if scope == nil {
		return "", nil
	}
	normalized := agentserver.NormalizeCredentialGrantScope(*scope)
	if err := agentserver.ValidateCredentialGrantScope(normalized); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(normalized)
	return string(encoded), err
}
