package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"time"
)

type CredentialMaterializationRecord struct {
	ID            string
	CredentialID  string
	VersionID     string
	GrantID       string
	Use           agentserver.CredentialUse
	ContextKey    string
	Request       agentserver.CredentialMaterializeRequest
	Evidence      agentserver.CredentialMaterialization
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
