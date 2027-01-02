package server

import (
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
	"time"
)

func (h *GatewayHub) startCredentialAudit(auth TokenAuth, action GatewayAction, credentialID, summary string) (int64, error) {
	return h.credentialStore.StartAudit(AuditEvent{
		CredentialID:   credentialID,
		CorrelationID:  "credop_" + agentserver.RandomHex(12),
		Action:         action,
		Session:        credentialID,
		CommandSummary: summary,
		StartedAt:      time.Now().UTC(),
	}.withAuth(auth))
}

func (h *GatewayHub) finishCredentialAudit(id int64, status, category string) error {
	return h.credentialStore.FinishAudit(id, AuditFinish{
		Status:  status,
		Error:   category,
		EndedAt: time.Now().UTC(),
	})
}

// credentialTargetAudit is the target part of the audit of an operation that
// runs on one target: its cluster/instance and, once a grant is known, the
// grant and its stored scope. Only a pair of plain identifiers may reach the
// audit columns; anything else is request text, and the scope that holds it is
// left out too, so no audit column carries it.
func credentialTargetAudit(scope agentserver.CredentialGrantScope, grantID string) AuditFinish {
	scope = agentserver.NormalizeCredentialGrantScope(scope)
	var finish AuditFinish
	if grantID != "" {
		finish.GrantID = grantID
	}
	if !agentserver.ValidCredentialMetadataToken(scope.Cluster, 253) || !agentserver.ValidCredentialMetadataToken(scope.Instance, 253) {
		return finish
	}
	finish.Cluster, finish.Instance = scope.Cluster, scope.Instance
	if grantID != "" && agentserver.ValidateCredentialGrantScope(scope) == nil {
		finish.Scope = &scope
	}
	return finish
}

// finishCredentialTargetAudit finishes the audit of a single-target operation,
// keeping its target on failure as well as on success.
func (h *GatewayHub) finishCredentialTargetAudit(id int64, target AuditFinish, status, category string) error {
	target.Status = status
	target.Error = category
	target.EndedAt = time.Now().UTC()
	return h.credentialStore.FinishAudit(id, target)
}

func (h *GatewayHub) requireCredentialAudit(
	w http.ResponseWriter,
	auth TokenAuth,
	action GatewayAction,
	credentialID string,
	summary string,
) (int64, bool) {
	id, err := h.startCredentialAudit(auth, action, credentialID, summary)
	if err != nil {
		http.Error(w, "credential_audit_unavailable", http.StatusInternalServerError)
		return 0, false
	}
	return id, true
}

func (h *GatewayHub) completeCredentialAudit(
	w http.ResponseWriter,
	id int64,
	status string,
	category string,
) bool {
	if err := h.finishCredentialAudit(id, status, category); err != nil {
		http.Error(w, "credential_audit_unavailable", http.StatusInternalServerError)
		return false
	}
	return true
}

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
	CredentialGrantsForContext(string, agentserver.CredentialGrantScope) ([]CredentialGrant, error)

	RecordCredentialVerification(CredentialVerification) error
	RecordCredentialVerificationsAudited([]CredentialVerification, int64, AuditFinish) error
	CredentialVerifications(string, string) ([]CredentialVerification, error)

	AuthorizeCredentialUse(CredentialUseRequest) (AuthorizedCredentialUse, error)

	RecordCredentialMaterializationIntent(agentserver.CredentialMaterializeRequest) (CredentialMaterializationRecord, error)
	CompleteCredentialMaterialization(string, agentserver.CredentialMaterialization) error
	MarkCredentialMaterializationUnknown(string, string) error
	MarkCredentialMaterializationFailed(CredentialMaterializationRecord, string) error
	MarkCredentialMaterializationCleaned(agentserver.CredentialMaterializeRequest) error
	MarkCredentialMaterializationContextCleaned(agentserver.CredentialMaterializeRequest) error
	CredentialMaterializations(string, string, string) ([]CredentialMaterializationRecord, error)

	ResolveCredentialBundle(string, string) (CredentialBundle, error)
	CreateCredentialBundleAudited(CredentialBundleCreateRequest, int64) (CredentialBundle, error)
}

// Credential grant lifecycle: create, revoke, finalise and authorise grants.

func credentialGrantDenialCategory(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrCredentialBindingTargetMismatch):
		return "credential_binding_target_mismatch", true
	case errors.Is(err, ErrCredentialBindingScopeInvalid):
		return "credential_binding_scope_invalid", true
	case errors.Is(err, ErrCredentialGrantDenied):
		return "credential_grant_denied", true
	}
	return "", false
}

// Each target takes at most one platform modelProvider and at most one
// personal modelProvider per user, so platform and BYOK coexist cleanly.

// Legacy rows may contain several execution-metadata variants for one
// target/use authorization. Keep the stable first grant and refresh its
// metadata instead of turning equivalent grants into an authorization block.

// Clear evidence from grants revoked by older Gateway versions before
// their stable IDs are reused by the upsert below.

// credentialGrantSuccessAudit is the success audit of a created grant. It keeps
// only the identifiers credentialTargetAudit accepts, so a request scope whose
// cluster or instance is free text leaves the target columns and the stored
// scope JSON empty.
func credentialGrantSuccessAudit(existing CredentialGrant) AuditFinish {
	target := credentialTargetAudit(existing.Scope, existing.ID)
	target.Status = "success"
	target.EndedAt = time.Now().UTC()
	return target
}

// A use already under way when the revocation began can record or finish a
// materialization after the cleanup list was read. The grant reaches revoked
// only when none of its records may still own something on the target.

// ForceFinalizeOfflineCredentialGrantRevocation abandons uncleaned
// materializations for a revoking grant whose target is offline/decommissioned
// and advances the grant to revoked inside one audited transaction.

// Revoking a resource revokes all of its grants, so they follow it to
// revoking. This also moves grants that a revocation started before this
// rule left active, so no grant reads as active while it is being cleaned.

// The same check as for a grant, over every grant of the resource.

// ForceFinalizeOfflineCredentialRevocation abandons uncleaned materializations
// across all grants of a revoking credential whose targets are offline and
// advances the resource, versions, and grants to revoked in one audited
// transaction.

func forceOfflineRevocationAuditSummary(reason string, abandonedTargets []string) string {
	targetsText := "none"
	if len(abandonedTargets) > 0 {
		targetsText = strings.Join(abandonedTargets, ",")
	}
	return agentserver.SanitizeSecretText(fmt.Sprintf("force_offline=true abandoned_targets=%s reason=%s", targetsText, strings.TrimSpace(reason)))
}
