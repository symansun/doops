package server

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
)

// runtimePersistence is the domain boundary used by Gateway runtime,
// proxy-routing, sensitive-filter, detached-task, terminal-AI, upgrade-audit,
// and SSH/registry delivery handlers so they depend on contract operations
// rather than SQL handles or the concrete GatewayStore type.
type runtimePersistence interface {
	auditPersistence

	UserCanUseTarget(string, string, string) bool
	UserIsPlatformAdmin(string) bool
	validateUserTokenAuth(TokenAuth) error

	ListAuditFiltered(AuditFilter) ([]AuditEvent, error)
	AuthorizeCredentialUse(CredentialUseRequest) (AuthorizedCredentialUse, error)
	CredentialGrantUsable(string, string) error
	ActiveCredentialVersion(string) (CredentialVersion, error)
	ResolveCredentialPayload(string, string) (json.RawMessage, error)
	MarkCredentialMaterializationCleaned(agentserver.CredentialMaterializeRequest) error

	ResolveEffectiveModelProvider(string, string, string) (*ResolvedModelProvider, error)
	ActiveRegistryBindings(string, string) ([]registryAuthBinding, error)
	resolveMachineManagedSSHCredential(TokenAuth, string) (*resolvedManagedMachineSSH, error)

	ProxyRouteByHost(string) (agentserver.ProxyRoute, error)
	ListProxyRoutes() ([]agentserver.ProxyRoute, error)
	UpsertProxyRoute(agentserver.ProxyRouteInput) (agentserver.ProxyRoute, error)
	DeleteProxyRoute(string) error

	ListSensitiveFilter() (SensitiveFilterView, error)
	MatchSensitiveText(string, string, string, string, string) (string, bool)
	UpdateSensitiveFilter(*bool, map[string]bool) (map[string]bool, error)
	AddSensitiveRules([]SensitiveRuleInput) ([]SensitiveRule, []string, error)
	SetSensitiveRuleEnabled(string, bool) (SensitiveRule, error)
	DeleteSensitiveRule(string) error
	AddSensitiveWhitelist(SensitiveWhitelistInput) (SensitiveWhitelistEntry, error)
	DeleteSensitiveWhitelist(SensitiveWhitelistInput) error
}
