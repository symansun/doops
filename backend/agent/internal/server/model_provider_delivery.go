package server

import (
	"context"
	"encoding/json"
	"log"
	"strings"
)

// modelProviderBinding is one active modelProvider grant on a target.
type modelProviderBinding struct {
	Resource CredentialResource
	Grant    CredentialGrant
}

// ActiveModelProviderBindings lists the active modelProvider credentials that
// have an active grant on cluster/instance.
func (s *GatewayStore) ActiveModelProviderBindings(cluster, instance string) ([]modelProviderBinding, error) {
	rows, err := s.db.Query(`SELECT g.id, g.credential_id, g.grantee_id, g.scope_json, g.state, g.created_by, g.created_at, g.revoked_at
		FROM credentials c JOIN credential_grants g ON g.credential_id = c.id
		WHERE c.state = ? AND c.type = ? AND g.state = ? ORDER BY c.id, g.id`,
		CredentialStateActive, CredentialTypeModelProvider, CredentialStateActive)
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
	bindings := make([]modelProviderBinding, 0, len(grants))
	for _, grant := range grants {
		resource, err := s.credentialByID(grant.CredentialID)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, modelProviderBinding{Resource: resource, Grant: grant})
	}
	return bindings, nil
}

// deliverModelProviders materializes the target's active modelProvider
// credential when its Agent connects, so a new or restarted Agent gets its
// model from the Gateway without a mounted settings file.
func (h *GatewayHub) deliverModelProviders(agent *GatewayAgent) {
	if agent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeouts.CredentialDeliveryTimeout)
	defer cancel()
	category := h.deliverModelProvider(ctx, agent.Cluster, agent.Instance)
	if category != "" {
		h.recordCredentialRedeliveryFailure(agent.Cluster, agent.Instance, "model provider", category)
		log.Printf("[gateway] model provider delivery: %s category=%s", agent.Key, category)
	}
}

// deliverModelProvider returns "" on success or when the target has no model
// provider, and a stable error category otherwise. It delivers:
//  1. The target default model slot (target-dedicated platform modelProvider, or
//     the platform shared modelProvider if the target has use_platform_model=true).
//  2. Every active promoted personal modelProvider bound to (cluster, instance),
//     each into its own isolated user slot.
func (h *GatewayHub) deliverModelProvider(ctx context.Context, cluster, instance string) string {
	bindings, err := h.skillsStore.ActiveModelProviderBindings(cluster, instance)
	if err != nil {
		return "model_provider_lookup_failed"
	}
	var platformBindings []modelProviderBinding
	var personalBindings []modelProviderBinding
	for _, b := range bindings {
		if b.Resource.Scope == CredentialScopePersonal {
			personalBindings = append(personalBindings, b)
		} else {
			platformBindings = append(platformBindings, b)
		}
	}
	if len(platformBindings) > 1 {
		// One target default slot holds one platform model provider; refuse to pick one.
		return "model_provider_ambiguous"
	}

	// 1. Target default slot: dedicated platform binding > platform shared model.
	if len(platformBindings) == 1 {
		if cat := h.deliverSingleModelBinding(ctx, cluster, instance, platformBindings[0], "target"); cat != "" {
			return cat
		}
	} else {
		usePlatform, err := h.skillsStore.TargetUsesPlatformModel(cluster, instance)
		if err != nil {
			return "model_provider_lookup_failed"
		}
		if usePlatform {
			policy, err := h.skillsStore.PlatformModelPolicy()
			if err != nil {
				return "model_provider_lookup_failed"
			}
			if policy.SharedModelConfigured && policy.SharedCredentialID != "" {
				res, resErr := h.skillsStore.credentialByID(policy.SharedCredentialID)
				if resErr == nil {
					if ver, verErr := h.skillsStore.ActiveCredentialVersion(res.ID); verErr == nil {
						agent := h.registry.Get(cluster, instance)
						if agent == nil || agent.deliveredModelSlotVersion("target") != ver.ID {
							if err := h.deliverSharedModelProviderToTarget(ctx, cluster, instance, res, ver); err != nil {
								return credentialOperationErrorCategory(err)
							}
						}
					}
				}
			}
		}
	}

	// 2. Personal BYOK slots bound to this target (best-effort pre-warm).
	// A single user's broken personal BYOK must never block the platform slot
	// or other users' personal slots during Agent connect / policy sync.
	for _, b := range personalBindings {
		ownerID := strings.TrimSpace(b.Resource.OwnerID)
		if ownerID == "" {
			continue
		}
		if cat := h.deliverSingleModelBinding(ctx, cluster, instance, b, "user:"+ownerID); cat != "" {
			h.recordCredentialRedeliveryFailure(cluster, instance, "personal model provider ("+ownerID+")", cat)
			log.Printf("[gateway] personal model provider pre-warm failed: target=%s/%s user=%s credential=%s category=%s",
				cluster, instance, ownerID, b.Resource.ID, cat)
		}
	}
	return ""
}

func (h *GatewayHub) deliverSingleModelBinding(
	ctx context.Context,
	cluster, instance string,
	binding modelProviderBinding,
	slotKey string,
) string {
	unlock, err := h.acquireCredentialMutationLocks(ctx, []string{binding.Resource.ID})
	if err != nil {
		return "operation_canceled"
	}
	defer unlock()
	// The binding was read before the credential lock. A grant revoked while
	// this delivery waited for the lock has nothing to deliver any more.
	if err := h.skillsStore.CredentialGrantUsable(binding.Resource.ID, binding.Grant.ID); err != nil {
		return ""
	}
	version, err := h.skillsStore.ActiveCredentialVersion(binding.Resource.ID)
	if err != nil {
		// A credential that was never promoted has nothing to deliver.
		return ""
	}
	agent := h.registry.Get(cluster, instance)
	if agent != nil && agent.deliveredModelSlotVersion(slotKey) == version.ID {
		return ""
	}
	scope := normalizeCredentialGrantScope(binding.Grant.Scope)
	if scope.Use == "" {
		scope.Use = CredentialUseModelProvider
	}
	ref := CredentialPlanReference{Name: binding.Resource.Name, Scope: scope}
	sessionID := "model-delivery-" + randomHex(8)
	if _, _, err := h.materializeCredentialVersion(
		ctx, cluster, instance, sessionID, binding.Resource, version, "", binding.Grant.ID, ref,
	); err != nil {
		return credentialOperationErrorCategory(err)
	}
	if agent = h.registry.Get(cluster, instance); agent != nil {
		agent.setDeliveredModelSlot(slotKey, binding.Resource.ID, binding.Grant.ID, version.ID, false)
	}
	return ""
}

func (a *GatewayAgent) deliveredModelVersion() string {
	return a.deliveredModelSlotVersion("target")
}

func (a *GatewayAgent) setDeliveredModelVersion(versionID string) {
	a.setDeliveredModelSlot("target", "", "", versionID, false)
}

func (a *GatewayAgent) deliveredModelSlotVersion(slotKey string) string {
	if a == nil {
		return ""
	}
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	if slotKey == "target" && a.deliveredModels == nil {
		return a.modelVersionID
	}
	return a.deliveredModels[slotKey].versionID
}

func (a *GatewayAgent) deliveredTargetSlotMeta() (credID, grantID string, shared bool) {
	if a == nil {
		return "", "", false
	}
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	if a.deliveredModels == nil {
		return "", "", false
	}
	m := a.deliveredModels["target"]
	return m.credentialID, m.grantID, m.shared
}

func (a *GatewayAgent) setDeliveredModelSlot(slotKey, credID, grantID, versionID string, shared bool) {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.deliveredModels == nil {
		a.deliveredModels = make(map[string]deliveredModelSlot)
	}
	a.deliveredModels[slotKey] = deliveredModelSlot{
		credentialID: credID,
		grantID:      grantID,
		versionID:    versionID,
		shared:       shared,
	}
	if slotKey == "target" {
		a.modelVersionID = versionID
	}
}

func (a *GatewayAgent) clearDeliveredModelSlot(slotKey, credID, grantID string) {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.deliveredModels == nil {
		return
	}
	cur, ok := a.deliveredModels[slotKey]
	if !ok {
		return
	}
	if (credID != "" && cur.credentialID != credID) || (grantID != "" && cur.grantID != grantID) {
		return
	}
	delete(a.deliveredModels, slotKey)
	if slotKey == "target" {
		a.modelVersionID = ""
	}
}

// modelProviderGrantConflicts reports whether another active modelProvider
// credential of the same isolation slot (platform target slot, or personal
// owner slot) is already bound to the target of scope.
func (s *GatewayStore) modelProviderGrantConflicts(resource CredentialResource, scope CredentialGrantScope) (bool, error) {
	scope = normalizeCredentialGrantScope(scope)
	bindings, err := s.ActiveModelProviderBindings(scope.Cluster, scope.Instance)
	if err != nil {
		return false, err
	}
	credID := strings.TrimSpace(resource.ID)
	for _, binding := range bindings {
		if binding.Resource.ID == credID {
			continue
		}
		if resource.Scope == CredentialScopePersonal {
			if binding.Resource.Scope == CredentialScopePersonal && binding.Resource.OwnerID == resource.OwnerID {
				return true, nil
			}
			continue
		}
		if binding.Resource.Scope == CredentialScopePlatform {
			return true, nil
		}
	}
	return false, nil
}

// marshalModelProviderStatus is kept small so Agent metadata never carries keys.
func marshalModelProviderStatus(record modelProviderRecord, delivered bool) json.RawMessage {
	data, _ := json.Marshal(map[string]any{
		"delivered": delivered, "credential_id": record.CredentialID, "version_id": record.VersionID,
	})
	return data
}
