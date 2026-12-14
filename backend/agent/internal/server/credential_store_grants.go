package server

// Credential grant lifecycle: create, revoke, finalise and authorise grants.

import (
	"errors"

	"time"
)

func credentialGrantDenialCategory(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrCredentialBindingTargetMismatch):
		return "credential_binding_target_mismatch", true
	case errors.Is(err, ErrCredentialBindingScopeInvalid):
		return "credential_binding_scope_invalid", true
	case errors.Is(err, ErrDoSQLDatabaseBindingMissing):
		return "dosql_database_binding_missing", true
	case errors.Is(err, ErrDoSQLCredentialNotBound):
		return "dosql_credential_not_bound", true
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
