package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

const (
	platformModelPolicyRowID = "default"
	modelSourcePersonal      = "personal"
	modelSourceTarget        = "target_platform"
	modelSourcePlatform      = "platform_shared"
)

// PlatformModelPolicy describes the platform-wide shared modelProvider setting.
// Only non-secret metadata is exposed.
type PlatformModelPolicy struct {
	SharedCredentialID    string `json:"shared_credential_id"`
	SharedCredentialName  string `json:"shared_credential_name,omitempty"`
	SharedModelConfigured bool   `json:"shared_model_configured"`
	UpdatedBy             string `json:"updated_by,omitempty"`
	UpdatedAt             string `json:"updated_at,omitempty"`
}

// TargetModelPolicy describes whether one Agent target inherits the platform
// shared modelProvider when no dedicated target-bound platform model exists.
type TargetModelPolicy struct {
	Cluster          string `json:"cluster"`
	Instance         string `json:"instance"`
	UsePlatformModel bool   `json:"use_platform_model"`
	UpdatedBy        string `json:"updated_by,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

// ResolvedModelProvider is the single converged result of resolving which
// modelProvider applies to (userID, cluster, instance).
type ResolvedModelProvider struct {
	Resource CredentialResource
	Version  CredentialVersion
	Grant    CredentialGrant
	Source   string // personal | target_platform | platform_shared
	OwnerID  string // non-empty only when Source == personal
}

func sharedModelGrantID(cluster, instance string) string {
	return "shared:" + strings.TrimSpace(cluster) + "/" + strings.TrimSpace(instance)
}

func (s *GatewayStore) PlatformModelPolicy() (PlatformModelPolicy, error) {
	policy := PlatformModelPolicy{}
	var credID, updatedBy, updatedAt string
	err := s.readDB().QueryRow(
		`SELECT shared_credential_id, updated_by, updated_at FROM platform_model_policy WHERE id = ?`,
		platformModelPolicyRowID,
	).Scan(&credID, &updatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return policy, nil
	}
	if err != nil {
		return policy, err
	}
	policy.SharedCredentialID = strings.TrimSpace(credID)
	policy.UpdatedBy = strings.TrimSpace(updatedBy)
	policy.UpdatedAt = strings.TrimSpace(updatedAt)
	if policy.SharedCredentialID != "" {
		res, resErr := s.credentialByID(policy.SharedCredentialID)
		if resErr == nil && res.State == CredentialStateActive &&
			res.Scope == CredentialScopePlatform && res.Type == CredentialTypeModelProvider {
			if _, verErr := s.ActiveCredentialVersion(res.ID); verErr == nil {
				policy.SharedCredentialName = res.Name
				policy.SharedModelConfigured = true
				return policy, nil
			}
		}
		// Stale or revoked credential: do not report it as configured.
		policy.SharedCredentialID = ""
	}
	return policy, nil
}

func (s *GatewayStore) SetPlatformSharedModel(credentialID, actorID string) (PlatformModelPolicy, string, error) {
	credentialID = strings.TrimSpace(credentialID)
	actorID = strings.TrimSpace(actorID)

	prev, err := s.PlatformModelPolicy()
	if err != nil {
		return PlatformModelPolicy{}, "", err
	}
	if credentialID != "" {
		res, err := s.credentialByID(credentialID)
		if err != nil {
			return PlatformModelPolicy{}, "", err
		}
		if res.State != CredentialStateActive {
			return PlatformModelPolicy{}, "", ErrCredentialRevoked
		}
		if res.Scope != CredentialScopePlatform || res.Type != CredentialTypeModelProvider {
			return PlatformModelPolicy{}, "", errors.New("shared_model_requires_platform_model_provider")
		}
		if _, err := s.ActiveCredentialVersion(res.ID); err != nil {
			return PlatformModelPolicy{}, "", errors.New("shared_model_requires_active_version")
		}
	}
	now := formatTime(time.Now().UTC())
	upsert := gatewayUpsert{
		insert: `INSERT INTO platform_model_policy (id, shared_credential_id, updated_by, updated_at) VALUES (?, ?, ?, ?)`,
		target: []string{"id"},
		set:    []string{"shared_credential_id=excluded.shared_credential_id", "updated_by=excluded.updated_by", "updated_at=excluded.updated_at"},
	}
	if _, err := s.db.Exec(upsert.render(gatewayDialect()), platformModelPolicyRowID, credentialID, actorID, now); err != nil {
		return PlatformModelPolicy{}, "", err
	}
	next, err := s.PlatformModelPolicy()
	return next, prev.SharedCredentialID, err
}

func (s *GatewayStore) ClearPlatformSharedModelIfMatches(credentialID, actorID string) (bool, error) {
	credentialID = strings.TrimSpace(credentialID)
	if credentialID == "" {
		return false, nil
	}
	var current string
	err := s.readDB().QueryRow(
		`SELECT shared_credential_id FROM platform_model_policy WHERE id = ?`,
		platformModelPolicyRowID,
	).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(current) != credentialID {
		return false, nil
	}
	if _, err := s.db.Exec(
		`UPDATE platform_model_policy SET shared_credential_id = '', updated_by = ?, updated_at = ? WHERE id = ? AND shared_credential_id = ?`,
		strings.TrimSpace(actorID), formatTime(time.Now().UTC()), platformModelPolicyRowID, credentialID,
	); err != nil {
		return false, err
	}
	return true, nil
}

// TargetUsesPlatformModel reports whether (cluster, instance) inherits the
// platform shared modelProvider. Defaults to true when no explicit override exists.
func (s *GatewayStore) TargetUsesPlatformModel(cluster, instance string) (bool, error) {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return true, nil
	}
	var enabled int
	err := s.readDB().QueryRow(
		`SELECT use_platform_model FROM target_model_policies WHERE cluster = ? AND instance = ?`,
		cluster, instance,
	).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	return enabled != 0, nil
}

func (s *GatewayStore) ListTargetModelPolicies() (map[string]bool, error) {
	rows, err := s.readDB().Query(`SELECT cluster, instance, use_platform_model FROM target_model_policies`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var cluster, instance string
		var enabled int
		if err := rows.Scan(&cluster, &instance, &enabled); err != nil {
			return nil, err
		}
		out[tunnelKey(cluster, instance)] = enabled != 0
	}
	return out, rows.Err()
}

func (s *GatewayStore) SetTargetUsePlatformModel(cluster, instance string, usePlatformModel bool, actorID string) error {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return errors.New("cluster and instance are required")
	}
	val := 0
	if usePlatformModel {
		val = 1
	}
	now := formatTime(time.Now().UTC())
	upsert := gatewayUpsert{
		insert: `INSERT INTO target_model_policies (cluster, instance, use_platform_model, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)`,
		target: []string{"cluster", "instance"},
		set:    []string{"use_platform_model=excluded.use_platform_model", "updated_by=excluded.updated_by", "updated_at=excluded.updated_at"},
	}
	_, err := s.db.Exec(upsert.render(gatewayDialect()), cluster, instance, val, strings.TrimSpace(actorID), now)
	return err
}

// ResolveEffectiveModelProvider is the single converged resolver used by
// AI Assistant (doops_agent_prompt), Terminal AI, and model metadata probes.
//
// Precedence:
//  1. Caller's own active promoted personal modelProvider bound to (cluster, instance)
//  2. Target-dedicated active promoted platform modelProvider bound to (cluster, instance)
//  3. Platform shared modelProvider (only when TargetUsesPlatformModel(cluster, instance) == true)
func (s *GatewayStore) ResolveEffectiveModelProvider(userID, cluster, instance string) (*ResolvedModelProvider, error) {
	bindings, err := s.ActiveModelProviderBindings(cluster, instance)
	if err != nil {
		return nil, err
	}
	userID = strings.TrimSpace(userID)
	var targetPlatform *modelProviderBinding
	for i := range bindings {
		b := bindings[i]
		if b.Resource.Scope == CredentialScopePersonal {
			if userID != "" && b.Resource.OwnerID == userID {
				ver, verErr := s.ActiveCredentialVersion(b.Resource.ID)
				if verErr == nil {
					return &ResolvedModelProvider{
						Resource: b.Resource,
						Version:  ver,
						Grant:    b.Grant,
						Source:   modelSourcePersonal,
						OwnerID:  userID,
					}, nil
				}
			}
			continue
		}
		if b.Resource.Scope == CredentialScopePlatform && targetPlatform == nil {
			bCopy := b
			targetPlatform = &bCopy
		}
	}
	if targetPlatform != nil {
		ver, verErr := s.ActiveCredentialVersion(targetPlatform.Resource.ID)
		if verErr == nil {
			return &ResolvedModelProvider{
				Resource: targetPlatform.Resource,
				Version:  ver,
				Grant:    targetPlatform.Grant,
				Source:   modelSourceTarget,
			}, nil
		}
	}
	usePlatform, err := s.TargetUsesPlatformModel(cluster, instance)
	if err != nil {
		return nil, err
	}
	if !usePlatform {
		return nil, nil
	}
	policy, err := s.PlatformModelPolicy()
	if err != nil || !policy.SharedModelConfigured || policy.SharedCredentialID == "" {
		return nil, err
	}
	res, err := s.credentialByID(policy.SharedCredentialID)
	if err != nil {
		return nil, nil
	}
	ver, err := s.ActiveCredentialVersion(res.ID)
	if err != nil {
		return nil, nil
	}
	return &ResolvedModelProvider{
		Resource: res,
		Version:  ver,
		Grant: CredentialGrant{
			ID:           sharedModelGrantID(cluster, instance),
			CredentialID: res.ID,
			Scope: CredentialGrantScope{
				Cluster:   cluster,
				Instance:  instance,
				Namespace: "default",
				Use:       CredentialUseModelProvider,
			},
			State: CredentialStateActive,
		},
		Source: modelSourcePlatform,
	}, nil
}

// deliverSharedModelProviderToTarget delivers the platform shared modelProvider
// directly over the private control channel without creating per-target grant rows.
func (h *GatewayHub) deliverSharedModelProviderToTarget(
	ctx context.Context,
	cluster, instance string,
	resource CredentialResource,
	version CredentialVersion,
) error {
	if agent := h.getAgent(cluster, instance); agent != nil && agent.TokenID == "" && !h.opts.AllowUnenrolledCredentialDelivery {
		return ErrCredentialTargetUnenrolled
	}
	payload, err := h.skillsStore.ResolveCredentialPayload(resource.ID, version.ID)
	if err != nil {
		return err
	}
	defer clear(payload)
	scope := CredentialGrantScope{
		Cluster:   cluster,
		Instance:  instance,
		Namespace: "default",
		Use:       CredentialUseModelProvider,
	}
	grantID := sharedModelGrantID(cluster, instance)
	request := CredentialMaterializeRequest{
		SessionID:      "shared-model-" + randomHex(8),
		Cluster:        cluster,
		Instance:       instance,
		CredentialID:   resource.ID,
		GrantID:        grantID,
		VersionID:      version.ID,
		CredentialType: CredentialTypeModelProvider,
		Scope:          scope,
		Payload:        json.RawMessage(payload),
	}
	toolArgs, err := credentialToolArguments(request)
	if err != nil {
		return err
	}
	resultText, err := h.RunInternalToolCall(ctx, cluster, instance, "doops_credential_materialize", toolArgs)
	if err != nil {
		return err
	}
	var materialization CredentialMaterialization
	if err := json.Unmarshal([]byte(strings.TrimSpace(resultText)), &materialization); err != nil {
		return errors.New("credential_materialization_result_invalid")
	}
	if materialization.CredentialID != resource.ID || materialization.VersionID != version.ID || materialization.Status != "verified" {
		return ErrCredentialPayloadInvalid
	}
	if agent := h.registry.Get(cluster, instance); agent != nil {
		agent.setDeliveredModelSlot("target", resource.ID, grantID, version.ID, true)
	}
	return nil
}

func (h *GatewayHub) cleanupSharedModelProviderOnTarget(
	ctx context.Context,
	cluster, instance, credentialID string,
) error {
	grantID := sharedModelGrantID(cluster, instance)
	arguments := map[string]any{
		"session_id":      "shared-model-cleanup-" + randomHex(8),
		"credential_id":   credentialID,
		"grant_id":        grantID,
		"version_id":      "",
		"any_version":     true,
		"namespace":       "default",
		"credential_type": CredentialTypeModelProvider,
	}
	if _, err := h.RunInternalToolCall(withoutReconnectWait(ctx), cluster, instance, "doops_credential_cleanup", arguments); err != nil {
		return err
	}
	if agent := h.registry.Get(cluster, instance); agent != nil {
		agent.clearDeliveredModelSlot("target", credentialID, grantID)
	}
	return nil
}

// syncTargetModelDelivery reconciles a connected Agent's target model slot
// after a platform_model_policy or target_model_policies change.
func (h *GatewayHub) syncTargetModelDelivery(ctx context.Context, cluster, instance, previousSharedCredID string) string {
	agent := h.registry.Get(cluster, instance)
	if agent == nil {
		return ""
	}
	// If the target currently holds a shared model that is no longer active or
	// enabled, clean it up first.
	prevCredID, prevGrantID, prevShared := agent.deliveredTargetSlotMeta()
	if prevShared && prevCredID != "" {
		resolved, err := h.skillsStore.ResolveEffectiveModelProvider("", cluster, instance)
		if err == nil {
			needCleanup := resolved == nil || resolved.Source != modelSourcePlatform || resolved.Resource.ID != prevCredID
			if needCleanup {
				_ = h.cleanupSharedModelProviderOnTarget(ctx, cluster, instance, prevCredID)
			}
		}
	} else if previousSharedCredID != "" && prevGrantID == sharedModelGrantID(cluster, instance) {
		_ = h.cleanupSharedModelProviderOnTarget(ctx, cluster, instance, previousSharedCredID)
	}
	return h.deliverModelProvider(ctx, cluster, instance)
}

func (h *GatewayHub) syncAllConnectedSharedModels(previousSharedCredID string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeouts.CredentialDeliveryTimeout)
	defer cancel()
	for _, target := range h.ListTargets() {
		if category := h.syncTargetModelDelivery(ctx, target.Cluster, target.Instance, previousSharedCredID); category != "" {
			log.Printf("[gateway] shared model sync: %s/%s category=%s", target.Cluster, target.Instance, category)
		}
	}
}

// ensureEffectiveModelDelivered guarantees the caller's effective model
// (personal BYOK, target dedicated, or platform shared) is present on the
// connected Agent before metadata or prompt execution runs.
func (h *GatewayHub) ensureEffectiveModelDelivered(
	ctx context.Context,
	userID, cluster, instance string,
) (*ResolvedModelProvider, error) {
	resolved, err := h.skillsStore.ResolveEffectiveModelProvider(userID, cluster, instance)
	if err != nil || resolved == nil {
		return resolved, err
	}
	agent := h.registry.Get(cluster, instance)
	if agent == nil {
		return resolved, nil
	}
	slotKey := "target"
	if resolved.Source == modelSourcePersonal {
		slotKey = "user:" + resolved.OwnerID
	}
	if agent.deliveredModelSlotVersion(slotKey) == resolved.Version.ID {
		return resolved, nil
	}
	switch resolved.Source {
	case modelSourcePlatform:
		if err := h.deliverSharedModelProviderToTarget(ctx, cluster, instance, resolved.Resource, resolved.Version); err != nil {
			return resolved, err
		}
	case modelSourceTarget, modelSourcePersonal:
		scope := normalizeCredentialGrantScope(resolved.Grant.Scope)
		if scope.Use == "" {
			scope.Use = CredentialUseModelProvider
		}
		ref := CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
		sessionID := "model-delivery-" + randomHex(8)
		if _, _, err := h.materializeCredentialVersion(
			ctx, cluster, instance, sessionID, resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
		); err != nil {
			return resolved, err
		}
		agent.setDeliveredModelSlot(slotKey, resolved.Resource.ID, resolved.Grant.ID, resolved.Version.ID, false)
	}
	return resolved, nil
}

// HandleModelPolicy serves GET /v1/model-policy for any authenticated user.
// Admins receive the full shared credential ID; non-admins receive only whether
// a platform shared model is configured and its non-secret display name.
func (h *GatewayHub) HandleModelPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	policy, err := h.skillsStore.PlatformModelPolicy()
	if err != nil {
		http.Error(w, "model_policy_lookup_failed", http.StatusInternalServerError)
		return
	}
	if !h.skillsStore.UserIsPlatformAdmin(auth.UserID) {
		writeJSONHTTP(w, map[string]any{
			"shared_model_configured": policy.SharedModelConfigured,
		})
		return
	}
	targets, err := h.skillsStore.ListTargetModelPolicies()
	if err != nil {
		http.Error(w, "model_policy_lookup_failed", http.StatusInternalServerError)
		return
	}
	writeJSONHTTP(w, map[string]any{
		"shared_credential_id":    policy.SharedCredentialID,
		"shared_credential_name":  policy.SharedCredentialName,
		"shared_model_configured": policy.SharedModelConfigured,
		"updated_by":              policy.UpdatedBy,
		"updated_at":              policy.UpdatedAt,
		"target_overrides":        targets,
	})
}

// HandleAdminModelPolicy serves GET and PUT /v1/admin/model-policy.
func (h *GatewayHub) HandleAdminModelPolicy(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.requirePlatformAdmin(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.HandleModelPolicy(w, r)
	case http.MethodPut, http.MethodPost:
		var body struct {
			SharedCredentialID string `json:"shared_credential_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
			http.Error(w, "invalid model policy request", http.StatusBadRequest)
			return
		}
		summary := "admin set platform shared model: clear"
		if strings.TrimSpace(body.SharedCredentialID) != "" {
			summary = "admin set platform shared model: " + strings.TrimSpace(body.SharedCredentialID)
		}
		auditID, ok := h.requireCredentialAudit(w, auth, ActionCredentialRotate, strings.TrimSpace(body.SharedCredentialID), summary)
		if !ok {
			return
		}
		policy, prevCredID, err := h.skillsStore.SetPlatformSharedModel(body.SharedCredentialID, auth.UserID)
		if err != nil {
			_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		_ = h.finishCredentialAudit(auditID, "success", "")
		go h.syncAllConnectedSharedModels(prevCredID)
		writeJSONHTTP(w, policy)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// HandleAdminTargetModelPolicy serves PUT /v1/admin/targets/model-policy.
func (h *GatewayHub) HandleAdminTargetModelPolicy(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.requirePlatformAdmin(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Cluster          string `json:"cluster"`
		Instance         string `json:"instance"`
		UsePlatformModel bool   `json:"use_platform_model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
		http.Error(w, "invalid target model policy request", http.StatusBadRequest)
		return
	}
	body.Cluster = strings.TrimSpace(body.Cluster)
	body.Instance = strings.TrimSpace(body.Instance)
	if body.Cluster == "" || body.Instance == "" {
		http.Error(w, "cluster and instance are required", http.StatusBadRequest)
		return
	}
	mode := "disabled"
	if body.UsePlatformModel {
		mode = "enabled"
	}
	auditID, ok := h.requireCredentialAudit(
		w, auth, ActionCredentialRotate, body.Cluster+"/"+body.Instance,
		"admin target platform model "+mode+": "+body.Cluster+"/"+body.Instance,
	)
	if !ok {
		return
	}
	if err := h.skillsStore.SetTargetUsePlatformModel(body.Cluster, body.Instance, body.UsePlatformModel, auth.UserID); err != nil {
		_ = h.finishCredentialAudit(auditID, "error", "target_model_policy_update_failed")
		http.Error(w, "target_model_policy_update_failed", http.StatusInternalServerError)
		return
	}
	_ = h.finishCredentialAudit(auditID, "success", "")
	policy, _ := h.skillsStore.PlatformModelPolicy()
	syncCategory := h.syncTargetModelDelivery(r.Context(), body.Cluster, body.Instance, policy.SharedCredentialID)
	writeJSONHTTP(w, map[string]any{
		"cluster":            body.Cluster,
		"instance":           body.Instance,
		"use_platform_model": body.UsePlatformModel,
		"sync_error":         syncCategory,
	})
}

func (h *GatewayHub) requirePlatformAdmin(w http.ResponseWriter, r *http.Request) (TokenAuth, bool) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return TokenAuth{}, false
	}
	if !h.skillsStore.UserIsPlatformAdmin(auth.UserID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return TokenAuth{}, false
	}
	return auth, true
}

func setJSONArgumentString(raw json.RawMessage, key, value string) (json.RawMessage, error) {
	obj := map[string]any{}
	if len(bytesTrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
	}
	obj[key] = value
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
