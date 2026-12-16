package server

import (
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
	ReleaseVersion      string
	ReleaseCommit       string
	PodNamespace        string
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

// ListAgentStatus returns every instance record, archived ones included; the
// registry needs all generations and callers filter what they display.

// ArchiveAgentStatus hides an offline instance record from the default
// instance list. It only marks the record: grants, credential bindings,
// tokens and audit stay as they are, and MarkAgentOnline clears the mark.
// Archiving an archived record keeps its first archive time and actor.

// UnarchiveAgentStatus clears the archive mark; a record that is not archived
// is returned unchanged.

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
