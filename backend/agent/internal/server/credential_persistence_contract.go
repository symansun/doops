package server

import (
	"crypto/cipher"
	"encoding/json"
)

// credentialPersistence is the domain boundary used by Gateway credential
// handlers and materialization flows. It keeps the credential lifecycle
// independent of the SQL-backed GatewayStore representation.
type credentialPersistence interface {
	auditPersistence

	UserCanUseTarget(string, string, string) bool
	UserIsPlatformAdmin(string) bool
	validateUserTokenAuth(TokenAuth) error
	secretGCM() (cipher.AEAD, error)

	CreateCredentialAudited(CredentialCreateRequest, int64) (CredentialResource, error)
	CredentialByID(string) (CredentialResource, error)
	ListCredentials(CredentialListFilter) ([]CredentialResource, error)
	ListCredentialAccess(string, string, string) ([]CredentialListEntry, error)
	BeginCredentialRevocation(string, string) (CredentialResource, error)
	FinalizeCredentialRevocationAudited(string, int64) error
	ForceFinalizeOfflineCredentialRevocation(string, string, int64) ([]string, error)
	ClearPlatformSharedModelIfMatches(string, string) (bool, error)
	PlatformModelPolicy() (PlatformModelPolicy, error)

	PutCredentialVersionAudited(CredentialVersionPutRequest, int64) (CredentialVersion, error)
	CredentialVersionByID(string, string) (CredentialVersion, error)
	CredentialVersionByState(string, CredentialVersionState) (CredentialVersion, error)
	CredentialVersions(string) ([]CredentialVersion, error)
	ActiveCredentialVersion(string) (CredentialVersion, error)
	ResolveCredentialPayload(string, string) (json.RawMessage, error)
	PromoteCredentialVersionAudited(string, string, string, int64) error

	CreateCredentialGrantAudited(CredentialGrantCreateRequest, int64) (CredentialGrant, error)
	BeginCredentialGrantRevocation(string, string, string) (CredentialGrant, error)
	FinalizeCredentialGrantRevocation(string, string, int64) (CredentialGrant, error)
	ForceFinalizeOfflineCredentialGrantRevocation(string, string, string, int64) (CredentialGrant, []string, error)
	ActiveCredentialGrants(string) ([]CredentialGrant, error)
	CredentialGrants(string) ([]CredentialGrant, error)
	CredentialGrantsForContext(string, CredentialGrantScope) ([]CredentialGrant, error)

	RecordCredentialVerification(CredentialVerification) error
	RecordCredentialVerificationsAudited([]CredentialVerification, int64, AuditFinish) error
	CredentialVerifications(string, string) ([]CredentialVerification, error)

	AuthorizeCredentialUse(CredentialUseRequest) (AuthorizedCredentialUse, error)
	HasUnpromotedDatabaseBinding(string, string) (bool, error)

	RecordCredentialMaterializationIntent(CredentialMaterializeRequest) (CredentialMaterializationRecord, error)
	CompleteCredentialMaterialization(string, CredentialMaterialization) error
	MarkCredentialMaterializationUnknown(string, string) error
	MarkCredentialMaterializationFailed(CredentialMaterializationRecord, string) error
	MarkCredentialMaterializationCleaned(CredentialMaterializeRequest) error
	MarkCredentialMaterializationContextCleaned(CredentialMaterializeRequest) error
	CredentialMaterializations(string, string, string) ([]CredentialMaterializationRecord, error)

	ResolveCredentialBundle(string, string) (CredentialBundle, error)
	CreateCredentialBundleAudited(CredentialBundleCreateRequest, int64) (CredentialBundle, error)
}

var _ credentialPersistence = (*GatewayStore)(nil)
