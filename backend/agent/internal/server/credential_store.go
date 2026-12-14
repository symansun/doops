package server

import (
	"errors"
	"fmt"
)

var (
	ErrSecretKeyUnavailable         = errors.New("DOOPS_GATEWAY_SECRET_KEY is required")
	ErrCredentialNotFound           = errors.New("credential not found")
	ErrCredentialVersionNotFound    = errors.New("credential version not found")
	ErrCredentialRevoked            = errors.New("credential is revoked")
	ErrCredentialGrantDenied        = errors.New("credential grant denied")
	ErrCredentialForbidden          = errors.New("credential operation forbidden")
	ErrCredentialPayloadInvalid     = errors.New("credential payload is invalid")
	ErrCredentialDescriptionInvalid = errors.New("credential description is invalid")
	ErrCredentialBundleNotFound     = errors.New("credential bundle not found")
	ErrCredentialAmbiguous          = errors.New("credential reference is ambiguous")
	ErrCredentialAuditUnavailable   = errors.New("credential audit unavailable")
	// ErrCredentialCleanupPending refuses a revocation's terminal state while a
	// materialization record may still own something on a target.
	ErrCredentialCleanupPending = errors.New("credential cleanup pending")

	// Specific grant denials keep errors.Is(err, ErrCredentialGrantDenied) and its
	// 403 status, but report which binding precondition failed.
	ErrCredentialBindingTargetMismatch = fmt.Errorf("%w: credential is bound to another target", ErrCredentialGrantDenied)
	ErrCredentialBindingScopeInvalid   = fmt.Errorf("%w: target binding scope is invalid", ErrCredentialGrantDenied)
	ErrDoSQLDatabaseBindingMissing     = fmt.Errorf("%w: target has no database binding", ErrCredentialGrantDenied)
	ErrDoSQLCredentialNotBound         = fmt.Errorf("%w: named credential has no active database binding on this target", ErrCredentialGrantDenied)
)

// credentialGrantDenialCategory must run before the generic grant-denied case.

// The ID is only known now. Every other resource-level credential audit
// carries it as credential and session, so the create is found the same way.

// Credential visibility follows the selected target permission. There is
// no second per-user credential grant.
