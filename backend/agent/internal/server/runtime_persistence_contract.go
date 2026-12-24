package server

import "encoding/json"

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
	MarkCredentialMaterializationCleaned(CredentialMaterializeRequest) error

	ResolveEffectiveModelProvider(string, string, string) (*ResolvedModelProvider, error)
	ActiveRegistryBindings(string, string) ([]registryAuthBinding, error)
	resolveMachineLogin(TokenAuth, string, string) (*resolvedMachineLogin, error)
	resolveMachineManagedSSHCredential(TokenAuth, string) (*resolvedManagedMachineSSH, error)

	ProxyRouteByHost(string) (ProxyRoute, error)
	ListProxyRoutes() ([]ProxyRoute, error)
	UpsertProxyRoute(ProxyRouteInput) (ProxyRoute, error)
	DeleteProxyRoute(string) error

	ListSensitiveFilter() (SensitiveFilterView, error)
	MatchSensitiveText(string, string, string, string, string) (string, bool)
	SetSensitiveFilterEnabled(bool) error
	SetGuardToggles(map[string]bool) (map[string]bool, error)
	AddSensitiveRules([]SensitiveRuleInput) ([]SensitiveRule, []string, error)
	SetSensitiveRuleEnabled(string, bool) (SensitiveRule, error)
	DeleteSensitiveRule(string) error
	AddSensitiveWhitelist(SensitiveWhitelistInput) (SensitiveWhitelistEntry, error)
	DeleteSensitiveWhitelist(SensitiveWhitelistInput) error
}
