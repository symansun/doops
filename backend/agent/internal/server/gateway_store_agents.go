package server

import (
	"database/sql"

	"errors"

	"time"
)

var (
	ErrAgentStatusNotFound = errors.New("instance_not_found")
	ErrAgentStatusOnline   = errors.New("instance_online")
)

type AgentStatus struct {
	Cluster             string
	Instance            string
	TokenID             string
	Remote              string
	ReleaseCommit       string
	Status              string
	Generation          uint64
	Mode                string
	KubernetesAvailable *bool
	resourceSync        bool // capability advertised on the connection being registered
	ConnectedAt         time.Time
	LastSeen            time.Time
	UpdatedAt           time.Time
	ArchivedAt          time.Time
	ArchivedBy          string
}

type AgentConnectionEvent struct {
	ID            int64
	Cluster       string
	Instance      string
	Generation    uint64
	Event         string
	ReleaseCommit string
	Remote        string
	Enrolled      bool
	OccurredAtMs  int64
	OccurredAt    time.Time
}

type PlatformLoadSample struct {
	AtMs           int64 `json:"at_ms"`
	OnlineAgents   int   `json:"online_agents"`
	BusyAgents     int   `json:"busy_agents"`
	ActiveOps      int   `json:"active_ops"`
	QueuedOps      int   `json:"queued_ops"`
	ActiveSessions int   `json:"active_sessions"`
	ResourceLocks  int   `json:"resource_locks"`
}

// A replacement connection has its own protocol support, freshness and
// acknowledgement. Keep the desired revision and observation history.

type AgentHeartbeatUpdate struct {
	Cluster    string
	Instance   string
	Generation uint64
	LastSeen   time.Time
}

// TouchAgentsContext persists heartbeats for all supplied live agent sessions.
// Updates are sorted deterministically by (cluster, instance) to prevent
// cross-transaction InnoDB row-lock deadlocks. On MySQL, updates are sent in
// single-statement batches (up to 100 agents per UPDATE) so N online agents
// consume 1 WAN round-trip instead of N+4.

const agentStatusColumns = `cluster, instance, token_id, remote, release_commit, status, generation, mode, kubernetes_available, connected_at, last_seen, updated_at,
	archived_at, archived_by`

func scanAgentStatus(row interface{ Scan(dest ...any) error }) (AgentStatus, error) {
	var agent AgentStatus
	var connected, lastSeen, updated, archived, mode string
	var kubernetesAvailable sql.NullBool
	if err := row.Scan(&agent.Cluster, &agent.Instance, &agent.TokenID, &agent.Remote, &agent.ReleaseCommit,
		&agent.Status, &agent.Generation, &mode, &kubernetesAvailable, &connected, &lastSeen, &updated, &archived, &agent.ArchivedBy); err != nil {
		return AgentStatus{}, err
	}
	agent.Mode = mode
	if kubernetesAvailable.Valid {
		value := kubernetesAvailable.Bool
		agent.KubernetesAvailable = &value
	}
	if connected != "" {
		agent.ConnectedAt, _ = parseTime(connected)
	}
	if lastSeen != "" {
		agent.LastSeen, _ = parseTime(lastSeen)
	}
	if updated != "" {
		agent.UpdatedAt, _ = parseTime(updated)
	}
	if archived != "" {
		agent.ArchivedAt, _ = parseTime(archived)
	}
	return agent, nil
}

// ListAgentStatus returns every instance record, archived ones included; the
// registry needs all generations and callers filter what they display.

// ArchiveAgentStatus hides an offline instance record from the default
// instance list. It only marks the record: grants, credential bindings,
// tokens and audit stay as they are, and MarkAgentOnline clears the mark.
// Archiving an archived record keeps its first archive time and actor.

// UnarchiveAgentStatus clears the archive mark; a record that is not archived
// is returned unchanged.
//
// MySQL counts changed rows, not matched rows, for UPDATE: repeating this call
// on a record whose archived_at is already empty matches the row but changes
// nothing, so affected == 0 alone cannot mean "absent" (INT-61). A zero count is
// re-checked with an existence SELECT in the same transaction; a record that is
// still there takes the normal success path, and only a missing one returns
// ErrAgentStatusNotFound.

type AgentRemainingReferences struct {
	ActiveCredentialGrants   int `json:"active_credential_grants"`
	RevokingCredentialGrants int `json:"revoking_credential_grants"`
	ProxyRoutes              int `json:"proxy_routes"`
	UserGrants               int `json:"user_grants"`
}

type AgentDecommissionResult struct {
	Cluster   string                   `json:"cluster"`
	Instance  string                   `json:"instance"`
	Deleted   bool                     `json:"deleted"`
	Remaining AgentRemainingReferences `json:"remaining"`
}

// DeleteOfflineAgentStatus explicitly deletes an offline instance record from
// agent_status without removing authority records (user grants, credential
// bindings, proxy routes, tokens, or audit history). It returns counts of
// remaining references pointing at the deleted target so operators can clean up
// orphaned bindings intentionally.

// enqueueAgentConnectionEvent publishes a metadata-only agent lifecycle event.
// The row transition is already committed; a webhook enqueue failure must not
// make the Agent connection itself fail, so this is best-effort and logged.
