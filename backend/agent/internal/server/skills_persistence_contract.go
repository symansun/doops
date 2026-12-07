package server

import (
	"context"
	"encoding/json"
	"strings"
)

// skillsPersistence is the domain boundary used by Skills, MCP servers,
// plugins, model policies, and target bindings so handlers and delivery paths
// do not depend on SQL handles or the concrete GatewayStore type.
type skillsPersistence interface {
	auditPersistence

	UserCanUseTarget(string, string, string) bool
	UserIsPlatformAdmin(string) bool
	LookupUserNameByID(context.Context, string) (string, bool)

	ListPlatformMCPServers(context.Context, TokenAuth) ([]platformMCPServerRecord, error)
	GetPlatformMCPServer(context.Context, TokenAuth, string) (platformMCPServerRecord, error)
	UpsertPlatformMCPServer(context.Context, platformMCPServerRecord) (platformMCPServerRecord, error)
	TogglePlatformMCPServer(context.Context, string, bool) error
	DeletePlatformMCPServer(context.Context, string) error
	SavePlatformMCPProbeResult(context.Context, mcpInspectServerResult)
	reconcilePluginDeclaredMCPServer(context.Context, *SkillPluginManifest, *SkillPluginManifest, bool, string, string)

	ListPlatformSkills(context.Context, TokenAuth, string, string, bool) ([]platformSkillRecord, error)
	GetPlatformSkill(context.Context, TokenAuth, string) (platformSkillRecord, error)
	UpsertPlatformSkill(context.Context, platformSkillRecord) (platformSkillRecord, error)
	TogglePlatformSkill(context.Context, string, bool) error
	DeletePlatformSkill(context.Context, string) error
	GetSkillTargetPolicy(context.Context, string, string) (string, []monitorTargetRef, error)
	SkillAllowedOnTarget(context.Context, platformSkillRecord, string, string) (bool, error)
	SetSkillTargetPolicy(context.Context, string, string, []monitorTargetRef, string) error
	filterVisibleSkillTargets(TokenAuth, bool, []monitorTargetRef) []monitorTargetRef
	ListAgentReconcileSkills(context.Context, string, string) ([]platformSkillRecord, map[string]bool, error)

	GetPluginConfig(context.Context) (pluginConfigRecord, map[string]bool, error)
	MutatePluginConfig(context.Context, pluginMutationParams) (PluginMutationResponse, error)

	PlatformModelPolicy() (PlatformModelPolicy, error)
	SetPlatformSharedModel(string, string) (PlatformModelPolicy, string, error)
	TargetUsesPlatformModel(string, string) (bool, error)
	ListTargetModelPolicies() (map[string]bool, error)
	SetTargetUsePlatformModel(string, string, bool, string) error
	ResolveEffectiveModelProvider(string, string, string) (*ResolvedModelProvider, error)
	ActiveModelProviderBindings(string, string) ([]modelProviderBinding, error)

	credentialByID(string) (CredentialResource, error)
	ActiveCredentialVersion(string) (CredentialVersion, error)
	CredentialGrantUsable(string, string) error
	ResolveCredentialPayload(string, string) (json.RawMessage, error)
}

func (s *GatewayStore) LookupUserNameByID(ctx context.Context, userID string) (string, bool) {
	if s == nil || s.readDB() == nil || strings.TrimSpace(userID) == "" {
		return "", false
	}
	var dbUserName string
	if s.readDB().QueryRowContext(ctx, `SELECT name FROM users WHERE id=?`, userID).Scan(&dbUserName) != nil {
		return "", false
	}
	trimmed := strings.TrimSpace(dbUserName)
	return trimmed, trimmed != ""
}

var _ skillsPersistence = (*GatewayStore)(nil)
