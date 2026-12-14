package server

import (
	"encoding/json"
	"errors"

	"strings"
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
	Scope            *CredentialGrantScope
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
	Scope           *CredentialGrantScope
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

// auditFilterQuery builds the ListAuditFiltered statement. audit_indexes.sql
// keeps an index for each filter combination the console sends.
func auditFilterQuery(filter AuditFilter) (string, []any) {
	if filter.Limit <= 0 || filter.Limit > 500 {
		filter.Limit = 100
	}
	conditions := make([]string, 0, 6)
	args := make([]any, 0, 7)
	if filter.BeforeID > 0 {
		conditions = append(conditions, "id < ?")
		args = append(args, filter.BeforeID)
	}
	if v := strings.TrimSpace(filter.CorrelationID); v != "" {
		conditions = append(conditions, "correlation_id = ?")
		args = append(args, v)
	}
	if !filter.Since.IsZero() {
		conditions = append(conditions, "started_at_ms >= ?")
		args = append(args, filter.Since.UTC().UnixMilli())
	}
	if !filter.Until.IsZero() {
		conditions = append(conditions, "started_at_ms < ?")
		args = append(args, filter.Until.UTC().UnixMilli())
	}
	if filter.HideUpgradeObserve {
		conditions = append(conditions, "NOT (action = 'agent:upgrade' AND status = 'observing')")
	}
	if v := strings.TrimSpace(filter.UserID); v != "" {
		conditions = append(conditions, "user_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Username); v != "" {
		conditions = append(conditions, "username = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.TokenID); v != "" {
		conditions = append(conditions, "token_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.ClientIP); v != "" {
		conditions = append(conditions, "client_ip = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Cluster); v != "" {
		conditions = append(conditions, "cluster = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Instance); v != "" {
		conditions = append(conditions, "instance = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Session); v != "" {
		conditions = append(conditions, "session = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(string(filter.Action)); v != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Status); v != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.VisibleToUser); v != "" {
		conditions = append(conditions, `(user_id = ? OR credential_id IN (SELECT id FROM credentials WHERE owner_id = ?))`)
		args = append(args, v, v)
	}
	query := `SELECT id, user_id, username, token_id, token_name, client_ip, user_agent,
			cluster, instance, credential_id,
			credential_version_id, credential_grant_id, scope_json,
			resource_version, digest, correlation_id, action, session,
			command_summary, status, error, tail, bytes_in, bytes_out,
			model, input_tokens, output_tokens, total_tokens, started_at, ended_at
		FROM audit_events`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, filter.Limit)
	return query, args
}

func credentialAuditScopeJSON(scope *CredentialGrantScope) (string, error) {
	if scope == nil {
		return "", nil
	}
	normalized := normalizeCredentialGrantScope(*scope)
	if err := validateCredentialGrantScope(normalized); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(normalized)
	return string(encoded), err
}

// DeleteAuditBefore removes completed audit rows older than before. It is the
// store-level entry point the maintenance paths and tests use; the HTTP route
// (/v1/audit, DELETE) goes through PurgeAuditBefore, which shares the same
// dialect rendering. The statement has SQLite-only clauses (AS MATERIALIZED,
// INDEXED BY), so the dialect decides which text runs; MySQL gets the
// multi-table DELETE over a materialized derived table. Keeping this on
// deleteCompletedAuditSQLFor instead of a second selector is what stops this
// path from drifting back to the SQLite text.
