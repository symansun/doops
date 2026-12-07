package server

import (
	"context"
	"log"
)

// registryAuthBinding is one active registry grant on a target.
type registryAuthBinding struct {
	Resource CredentialResource
	Grant    CredentialGrant
}

// ActiveRegistryBindings lists the active registry credentials that have an
// active grant on cluster/instance. Unlike the model provider, a target may
// hold several registry credentials: each one authenticates a different
// registry, and the Agent's authfile holds all of them at once.
func (s *GatewayStore) ActiveRegistryBindings(cluster, instance string) ([]registryAuthBinding, error) {
	rows, err := s.db.Query(`SELECT g.id, g.credential_id, g.grantee_id, g.scope_json, g.state, g.created_by, g.created_at, g.revoked_at
		FROM credentials c JOIN credential_grants g ON g.credential_id = c.id
		WHERE c.state = ? AND c.type = ? AND g.state = ? ORDER BY c.id, g.id`,
		CredentialStateActive, CredentialTypeRegistry, CredentialStateActive)
	if err != nil {
		return nil, err
	}
	var grants []CredentialGrant
	for rows.Next() {
		grant, scanErr := scanCredentialGrant(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		scope := normalizeCredentialGrantScope(grant.Scope)
		if scope.Cluster == cluster && scope.Instance == instance {
			grants = append(grants, grant)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	bindings := make([]registryAuthBinding, 0, len(grants))
	for _, grant := range grants {
		resource, err := s.credentialByID(grant.CredentialID)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, registryAuthBinding{Resource: resource, Grant: grant})
	}
	return bindings, nil
}

// ActionCredentialRedeliver is the audit action for a credential that a
// connected Agent could not take again. It lives here because this file owns
// the reconnect path that writes it.
const ActionCredentialRedeliver GatewayAction = "credential:redeliver"

// recordCredentialRedeliveryFailure leaves one audit row for a redelivery the
// Agent could not complete. The row carries the target, the kind of credential
// and the stable category only: never a credential payload, digest or id, and
// never a value read out of the Agent's files.
func (h *GatewayHub) recordCredentialRedeliveryFailure(cluster, instance, kind, category string) {
	if category == "" {
		return
	}
	summary := kind + " redelivery failed for " + cluster + "/" + instance + " category=" + category
	id, err := h.runtimeStore.StartAudit(AuditEvent{
		UserID:         "system",
		Username:       "system",
		Cluster:        cluster,
		Instance:       instance,
		Action:         ActionCredentialRedeliver,
		Session:        "credential-redelivery",
		CommandSummary: summary,
	})
	if err != nil {
		log.Printf("[gateway] credential redelivery audit failed: %s category=%s", cluster+"/"+instance, category)
		return
	}
	if err := h.runtimeStore.FinishAudit(id, AuditFinish{
		Status:         "error",
		Error:          category,
		CommandSummary: summary,
		Cluster:        cluster,
		Instance:       instance,
	}); err != nil {
		log.Printf("[gateway] credential redelivery audit finish failed: %s category=%s", cluster+"/"+instance, category)
	}
}

// deliverAgentCredentials materializes the credentials a target needs to work
// on its own once it connects. A model provider and a registry credential both
// live in files the Agent reads rather than in cluster objects, so a new or
// restarted Agent has to be given them again; the Gateway holds the only copy
// that survives the Pod.
func (h *GatewayHub) deliverAgentCredentials(agent *GatewayAgent) {
	if agent == nil {
		return
	}
	if agent.TokenID == "" && !h.opts.AllowUnenrolledCredentialDelivery {
		// A session that did not authenticate with a target enrollment token is
		// not this target: it never receives model or registry credentials.
		log.Printf("[gateway] credential delivery skipped for %s: target is not enrolled; connect this Agent with its enrollment token", agent.Key)
		return
	}
	if agent.TokenID == "" {
		log.Printf("[gateway] delivering credentials to unenrolled target %s (open registration mode; set -require-agent-enrollment or -require-enrolled-credential-delivery to restrict)", agent.Key)
	}
	h.deliverModelProviders(agent)
	h.deliverRegistryAuthFiles(agent)
}

// deliverRegistryAuthFiles materializes the target's active registry
// credentials when its Agent connects, so a new or restarted Agent gets its
// registries back from the Gateway. Without this, the authfile an OCI tool
// reads disappears with the Pod and the operator has to write it again.
//
// Only the authfile is delivered here. The Kubernetes Secret is the kubelet's
// pull credential and stays tied to the workload it was granted for, so this
// path neither creates a Secret nor patches a workload's imagePullSecrets.
func (h *GatewayHub) deliverRegistryAuthFiles(agent *GatewayAgent) {
	if agent == nil {
		return
	}
	if !agent.RegistryAuthfile {
		// An Agent from before this protocol decodes the materialization
		// request strictly and rejects the authfile-only field, so sending it
		// would only record a failure on every reconnect. Its authfile stays
		// whatever an operator put there until the Agent is upgraded.
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeouts.CredentialDeliveryTimeout)
	defer cancel()
	category := h.deliverRegistryAuthFilesTo(ctx, agent.Cluster, agent.Instance)
	if category != "" {
		h.recordCredentialRedeliveryFailure(agent.Cluster, agent.Instance, "registry auth", category)
		log.Printf("[gateway] registry auth delivery: %s category=%s", agent.Key, category)
	}
}

// deliverRegistryAuthFilesTo returns "" on success or when the target has no
// registry credential, and a stable error category otherwise.
func (h *GatewayHub) deliverRegistryAuthFilesTo(ctx context.Context, cluster, instance string) string {
	bindings, err := h.runtimeStore.ActiveRegistryBindings(cluster, instance)
	if err != nil {
		return "registry_auth_lookup_failed"
	}
	if len(bindings) == 0 {
		return ""
	}
	for _, binding := range bindings {
		unlock, err := h.acquireCredentialMutationLocks(ctx, []string{binding.Resource.ID})
		if err != nil {
			return "operation_canceled"
		}
		category := h.deliverRegistryAuthFileTo(ctx, cluster, instance, binding)
		unlock()
		if category != "" {
			return category
		}
	}
	return ""
}

func (h *GatewayHub) deliverRegistryAuthFileTo(
	ctx context.Context, cluster, instance string, binding registryAuthBinding,
) string {
	// The binding was read before the credential lock. A grant revoked while
	// this delivery waited for the lock has nothing to deliver any more.
	if err := h.runtimeStore.CredentialGrantUsable(binding.Resource.ID, binding.Grant.ID); err != nil {
		return ""
	}
	version, err := h.runtimeStore.ActiveCredentialVersion(binding.Resource.ID)
	if err != nil {
		// A credential that was never promoted has nothing to deliver.
		return ""
	}
	scope := normalizeCredentialGrantScope(binding.Grant.Scope)
	if scope.Use == "" {
		scope.Use = CredentialUseImagePull
	}
	ref := CredentialPlanReference{Name: binding.Resource.Name, Scope: scope}
	sessionID := "registry-auth-delivery-" + randomHex(8)
	if _, _, err := h.materializeCredentialVersion(
		ctx, cluster, instance, sessionID, binding.Resource, version, "", binding.Grant.ID, ref,
		materializeAuthfileOnly,
	); err != nil {
		return credentialOperationErrorCategory(err)
	}
	return ""
}
