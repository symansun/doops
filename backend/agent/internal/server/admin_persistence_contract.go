package server

import (
	"context"
	"time"
)

// adminPersistence is the persistence boundary used by admin, account,
// token, audit, webhook-management, and agent-orchestration handlers so HTTP
// handlers do not depend on SQL handles or the concrete GatewayStore type.
type adminPersistence interface {
	auditPersistence

	startMutationAudit(AuditEvent) (int64, error)
	ListAuditFiltered(AuditFilter) ([]AuditEvent, error)
	LoadManifestAudit(context.Context, []AuditEvent) error

	UserIsPlatformAdmin(string) bool
	SetUserAdmin(string, bool) error
	CreateUserWithPassword(CreateUserRequest) (GatewayUser, error)
	ListUsers() ([]UserSummary, error)
	FindUserByID(string) (GatewayUser, error)
	FindUserByName(string) (GatewayUser, error)
	FindUserByNameAny(string) (GatewayUser, error)
	SetUserDisabledByAdmin(string, string, bool) error
	DisableUserSelf(string) error
	DeleteUser(string) error
	DeleteUserByAdmin(string, string) error
	SetUserPassword(string, string) error
	ChangeUserPassword(string, string, string) error

	CreateToken(CreateTokenRequest) (CreatedToken, error)
	ListTokens(TokenKind) ([]TokenInfo, error)
	RevokeToken(string) error
	GrantUser(string, ScopeGrant) error
	ListGrants(string) ([]StoredGrant, error)
	DeleteGrant(int64) error

	ListAgentStatus() ([]AgentStatus, error)
	ArchiveAgentStatus(string, string, string, time.Time) (AgentStatus, error)
	UnarchiveAgentStatus(string, string) (AgentStatus, error)
	DeleteOfflineAgentStatus(string, string) (AgentDecommissionResult, error)

	CreateAgentInstance(context.Context, AgentInstanceCreateRequest) (AgentInstance, error)
	GetAgentInstance(context.Context, string) (AgentInstance, error)
	ListAgentInstances(context.Context) ([]AgentInstance, error)
	ListAgentAssignments(context.Context, string) ([]AgentInstanceAssignment, error)
	AssignAgentInstanceWithGrant(context.Context, string, string, string, string) (AgentInstanceAssignment, error)
	RevokeAgentInstanceAssignment(context.Context, string, string) error
	RequestDeleteAgentInstance(context.Context, string, string) (AgentInstance, error)

	CreateWebhookEndpoint(context.Context, WebhookCreateInput) (*WebhookEndpoint, string, error)
	GetWebhookEndpoint(context.Context, string) (*WebhookEndpoint, error)
	ListWebhookEndpoints(context.Context) ([]*WebhookEndpoint, error)
	UpdateWebhookEndpoint(context.Context, string, WebhookUpdateInput) (*WebhookEndpoint, error)
	DeleteWebhookEndpoint(context.Context, string) error
	RotateWebhookSecret(context.Context, string) (string, error)
	EnqueueWebhookTestEvent(context.Context, string, string) (string, error)
	ListWebhookDeliveries(context.Context, string, int) ([]WebhookDelivery, error)
}

func (s *GatewayStore) LoadManifestAudit(ctx context.Context, events []AuditEvent) error {
	if s == nil || s.db == nil {
		return nil
	}
	return loadManifestAudit(ctx, s.db, events)
}

var _ adminPersistence = (*GatewayStore)(nil)
