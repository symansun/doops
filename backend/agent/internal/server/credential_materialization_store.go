package server

import (
	"strings"
	"time"
)

type CredentialMaterializationRecord struct {
	ID            string
	CredentialID  string
	VersionID     string
	GrantID       string
	Use           CredentialUse
	ContextKey    string
	Request       CredentialMaterializeRequest
	Evidence      CredentialMaterialization
	Status        string
	ErrorCategory string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// prior is this row as it was before the current attempt replaced it. The
	// attempt overwrites the only record of what an earlier attempt left on the
	// target, so a failure that left the target unchanged puts it back.
	prior *credentialMaterializationPrior
}

type credentialMaterializationPrior struct {
	status        string
	errorCategory string
	requestJSON   string
	evidenceJSON  string
}

// A revocation moves the resource and grant to revoking before it reads the
// records it must clean. Refusing an intent once either one has left active
// keeps every record a revocation has to clean visible to it, so a use that
// races a revocation cannot add a Secret after the cleanup list was read.

// credentialMaterializationNotApplied is the terminal status of a failed
// materialization that provably left the target as it was, so revocation has
// nothing to clean on the target.
const credentialMaterializationNotApplied = "not_applied"

// credentialMaterializationAbandonedOffline is the terminal status recorded
// when a platform administrator explicitly force-finalizes revocation for an
// offline/decommissioned target whose Secret cannot be cleaned remotely.
const (
	credentialMaterializationAbandonedOffline         = "abandoned_offline"
	credentialMaterializationAbandonedOfflineCategory = "target_decommissioned_force_offline"
)

// credentialMaterializationUnchangedCategories lists the failures that prove
// the target was not changed. Each one is returned either before anything is
// dispatched or written, or only after the Agent restored the target from its
// snapshot and re-read it to confirm (restoreCredentialTarget). Categories are
// those of the Agent at 3cba4ac. Anything else, including a category this list
// does not name, may have left a change and still needs a cleanup.
var credentialMaterializationUnchangedCategories = map[string]bool{
	// Gateway, before the materialize call reaches the Agent.
	"target_offline":                   true,
	"credential_request_encode_failed": true,
	"execution_audit_unavailable":      true,
	"credential_target_lock_changed":   true,
	// Agent, request and payload checks before any probe or write.
	"credential_request_invalid":  true,
	"credential_use_mismatch":     true,
	"credential_key_mismatch":     true,
	"credential_type_unsupported": true,
	"tls_key_pair_invalid":        true,
	// Agent, read-only registry, Git and model probes before the target is touched.
	"registry_verification_context_invalid": true,
	"registry_request_invalid":              true,
	"registry_manifest_unavailable":         true,
	"registry_manifest_invalid":             true,
	"registry_digest_missing":               true,
	"registry_digest_invalid":               true,
	"registry_digest_mismatch":              true,
	"registry_reference_digest_mismatch":    true,
	"registry_auth_challenge_invalid":       true,
	"registry_auth_failed":                  true,
	"registry_auth_response_invalid":        true,
	"git_remote_invalid":                    true,
	"git_remote_unavailable":                true,
	"git_verification_setup_failed":         true,
	"model_probe_unavailable":               true,
	"model_probe_result_invalid":            true,
	"model_probe_failed":                    true,
	// Agent, a settings file replaced atomically or not at all.
	"model_settings_write_failed": true,
	// Agent, a native Helm broker that removes its own files when it fails.
	"helm_native_context_invalid":     true,
	"helm_native_context_unavailable": true,
	// Agent, the snapshot read before apply, or a failed apply, patch or
	// verification after the snapshot was restored and confirmed.
	"credential_secret_get_failed":            true,
	"credential_secret_verification_failed":   true,
	"credential_secret_ownership_conflict":    true,
	"credential_workload_invalid":             true,
	"credential_workload_get_failed":          true,
	"credential_manifest_invalid":             true,
	"credential_target_mutation_failed":       true,
	"credential_workload_verification_failed": true,
}

// MarkCredentialMaterializationFailed records a materialization attempt that
// failed before the Agent reported success. A failure outside the unchanged
// list becomes outcome_unknown. A failure on the list proves only that this
// attempt left the target as it was, so the row goes back to what it said
// before the attempt, or to not_applied when there was no earlier attempt.

// CredentialMaterializations lists the records that may still own something on
// the target. cleaned, not_applied, and abandoned_offline rows own nothing
// pending revocation. An outcome_unknown row is listed whatever its category: a
// row written before not_applied existed may have replaced an earlier
// successful attempt of the same row, so its category does not prove the target
// holds nothing.

func sanitizeCredentialCategory(category string) string {
	category = strings.TrimSpace(category)
	if category == "" {
		return "credential_operation_failed"
	}
	for _, char := range category {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' {
			return "credential_operation_failed"
		}
	}
	return category
}
