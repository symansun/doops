package server

import (
	"fmt"

	"strings"
)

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
	return sanitizeSecretText(fmt.Sprintf("force_offline=true abandoned_targets=%s reason=%s", targetsText, strings.TrimSpace(reason)))
}
