package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"sort"
	"strings"
	"sync"
	"time"
)

type activeOpaqueLeaseEntry struct {
	LeaseID         string
	AgentKey        string
	AuditID         int64
	Request         agentserver.CredentialMaterializeRequest
	ResourceVersion string
	Digest          string
	CreatedAt       time.Time
}

var activeOpaqueLeases = struct {
	sync.Mutex
	byID map[string]activeOpaqueLeaseEntry
}{byID: make(map[string]activeOpaqueLeaseEntry)}

func executeSkillScriptWithOpaqueFiles(
	ctx context.Context,
	skillsRoot string,
	req agentserver.SkillExecRequest,
	credFiles map[string]string,
	usedCreds []agentserver.SkillExecCredentialRefUsed,
) (agentserver.SkillExecResponse, error) {
	return agentserver.ExecuteSkillScriptWithOpaqueFilesAndSystemEnv(ctx, skillsRoot, req, credFiles, usedCreds, nil)
}

func acquireOpaqueCredentialLeases(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	cluster, instance, sessionID, summary string,
	credentials map[string]string,
) ([]agentserver.GatewayOpaqueLeaseDescriptor, []activeOpaqueLeaseEntry, error) {
	if len(credentials) == 0 {
		return nil, nil, nil
	}
	if h == nil || h.credentialStore == nil {
		return nil, nil, ErrCredentialGrantDenied
	}
	actorID := strings.TrimSpace(auth.UserID)
	if actorID == "" || actorID == "system" {
		return nil, nil, ErrCredentialGrantDenied
	}

	keys := make([]string, 0, len(credentials))
	for k := range credentials {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	descriptors := make([]agentserver.GatewayOpaqueLeaseDescriptor, 0, len(keys))
	entries := make([]activeOpaqueLeaseEntry, 0, len(keys))
	agentKey := strings.TrimSpace(cluster) + "/" + strings.TrimSpace(instance)

	rollback := func(errCategory string) {
		releaseOpaqueCredentialEntries(h, entries, "error", errCategory)
	}

	for _, envKey := range keys {
		credName := strings.TrimSpace(credentials[envKey])
		if !agentserver.SkillExecCredKeyPattern.MatchString(envKey) {
			rollback("invalid_credential_env_key")
			return nil, nil, fmt.Errorf("invalid_credential_env_key: %q", envKey)
		}
		if credName == "" || !agentserver.SkillExecCredNamePattern.MatchString(credName) {
			rollback("invalid_credential_name")
			return nil, nil, fmt.Errorf("invalid_credential_name: %q", credName)
		}

		resolved, err := h.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
			ActorID:    actorID,
			Credential: credName,
			Scope: agentserver.CredentialGrantScope{
				Cluster:  cluster,
				Instance: instance,
				Use:      agentserver.CredentialUseOpaqueSecret,
			},
		})
		if err != nil {
			// Also allow opaque credentials granted with use=database so plugins
			// such as dosql can consume managed database credentials via 0600
			// DOOPS_CRED_FILE_<KEY> files without exposing plaintext payloads.
			if dbResolved, dbErr := h.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
				ActorID:    actorID,
				Credential: credName,
				Scope: agentserver.CredentialGrantScope{
					Cluster:  cluster,
					Instance: instance,
					Use:      agentserver.CredentialUseDatabase,
				},
			}); dbErr == nil {
				resolved, err = dbResolved, nil
			}
		}
		if err != nil {
			rollback(credentialOperationErrorCategory(err))
			return nil, nil, err
		}
		if resolved.Resource.Type != agentserver.CredentialTypeOpaque {
			rollback("credential_type_unsupported")
			return nil, nil, errors.New("credential_type_unsupported: skill_exec only accepts opaque credentials (opaqueSecret or database)")
		}
		if resolved.Grant.Scope.Use != agentserver.CredentialUseOpaqueSecret && resolved.Grant.Scope.Use != agentserver.CredentialUseDatabase {
			rollback("credential_grant_denied")
			return nil, nil, ErrCredentialGrantDenied
		}

		scope := agentserver.NormalizeCredentialGrantScope(resolved.Grant.Scope)
		scope.Use = resolved.Grant.Scope.Use
		targetAudit := credentialTargetAudit(scope, resolved.Grant.ID)
		auditID, auditErr := h.credentialStore.StartAudit(AuditEvent{
			Cluster:        targetAudit.Cluster,
			Instance:       targetAudit.Instance,
			CredentialID:   resolved.Resource.ID,
			VersionID:      resolved.Version.ID,
			GrantID:        resolved.Grant.ID,
			Scope:          targetAudit.Scope,
			CorrelationID:  "skillexec_" + agentserver.RandomHex(12),
			Action:         ActionCredentialUse,
			Session:        sessionID,
			CommandSummary: summary,
			StartedAt:      time.Now().UTC(),
		}.withAuth(auth))
		if auditErr != nil {
			rollback("credential_audit_unavailable")
			return nil, nil, ErrCredentialAuditUnavailable
		}

		ref := agentserver.CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
		mat, req, matErr := h.materializeCredentialVersion(
			ctx, cluster, instance, sessionID,
			resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
			materializeRuntimeEnvOnly,
		)
		if matErr != nil {
			_ = h.credentialStore.FinishAudit(auditID, AuditFinish{
				Status:  "error",
				Scope:   targetAudit.Scope,
				Error:   credentialOperationErrorCategory(matErr),
				EndedAt: time.Now().UTC(),
			})
			rollback(credentialOperationErrorCategory(matErr))
			if scope.Use == agentserver.CredentialUseDatabase && strings.Contains(matErr.Error(), "runtime_opaque_context_invalid") {
				return nil, nil, fmt.Errorf("%w: target Agent does not yet accept use=database runtime opaque credentials; upgrade target Agent to >= v0.3.318", matErr)
			}
			return nil, nil, matErr
		}
		if mat.ContextKind != agentserver.RuntimeOpaqueContextKind || !agentserver.ValidRuntimeOpaqueEnvPath(mat.ContextSocket) {
			_ = h.cleanupRuntimeOpaqueVersion(context.Background(), req)
			_ = h.credentialStore.FinishAudit(auditID, AuditFinish{
				Status:  "error",
				Scope:   targetAudit.Scope,
				Error:   "runtime_opaque_materialization_invalid",
				EndedAt: time.Now().UTC(),
			})
			rollback("runtime_opaque_materialization_invalid")
			return nil, nil, errors.New("runtime_opaque_materialization_invalid")
		}

		leaseID := "oplease_" + agentserver.RandomHex(12)
		entries = append(entries, activeOpaqueLeaseEntry{
			LeaseID:         leaseID,
			AgentKey:        agentKey,
			AuditID:         auditID,
			Request:         req,
			ResourceVersion: mat.ResourceVersion,
			Digest:          mat.Digest,
			CreatedAt:       time.Now().UTC(),
		})
		descriptors = append(descriptors, agentserver.GatewayOpaqueLeaseDescriptor{
			LeaseID:         leaseID,
			EnvKey:          envKey,
			CredentialName:  resolved.Resource.Name,
			CredentialID:    resolved.Resource.ID,
			GrantID:         resolved.Grant.ID,
			VersionID:       resolved.Version.ID,
			Namespace:       scope.Namespace,
			FilePath:        mat.ContextSocket,
			Digest:          mat.Digest,
			ResourceVersion: mat.ResourceVersion,
		})
	}
	return descriptors, entries, nil
}

func releaseOpaqueCredentialEntries(h *GatewayHub, entries []activeOpaqueLeaseEntry, status, errText string) {
	if h == nil {
		return
	}
	if status == "" {
		status = "success"
	}
	for _, entry := range entries {
		cleanCtx, cancel := context.WithTimeout(withoutReconnectWait(context.Background()), 10*time.Second)
		if h.cleanupRuntimeOpaqueVersion(cleanCtx, entry.Request) == nil && h.credentialStore != nil {
			_ = h.credentialStore.MarkCredentialMaterializationCleaned(entry.Request)
		}
		cancel()
		if h.credentialStore != nil && entry.AuditID > 0 {
			_ = h.credentialStore.FinishAudit(entry.AuditID, AuditFinish{
				Status:          status,
				Scope:           credentialTargetAudit(entry.Request.Scope, entry.Request.GrantID).Scope,
				ResourceVersion: entry.ResourceVersion,
				Digest:          entry.Digest,
				Error:           agentserver.SanitizeSecretText(errText),
				EndedAt:         time.Now().UTC(),
			})
		}
	}
}

func handleGatewayOpaqueAcquireReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params agentserver.GatewayOpaqueAcquireParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32602, Message: "invalid opaque_acquire params"},
		})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32001, Message: "skill_exec_unauthorized"},
		})
		return
	}
	cluster, instance, hasSep := strings.Cut(agent.Key, "/")
	if !hasSep || cluster == "" || instance == "" {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32603, Message: "invalid_agent_identity"},
		})
		return
	}
	summary := fmt.Sprintf("skill_exec %s/%s", strings.TrimSpace(params.Skill), strings.TrimSpace(params.Script))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	descriptors, entries, err := acquireOpaqueCredentialLeases(
		ctx, h, auth, cluster, instance, strings.TrimSpace(params.SessionID), summary, params.Credentials,
	)
	if err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32003, Message: err.Error()},
		})
		return
	}
	activeOpaqueLeases.Lock()
	// Sweep stale leases older than 30 minutes to prevent unbounded growth.
	cutoff := time.Now().UTC().Add(-30 * time.Minute)
	for k, v := range activeOpaqueLeases.byID {
		if v.CreatedAt.Before(cutoff) {
			delete(activeOpaqueLeases.byID, k)
		}
	}
	for _, entry := range entries {
		activeOpaqueLeases.byID[entry.LeaseID] = entry
	}
	activeOpaqueLeases.Unlock()

	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  agentserver.GatewayOpaqueAcquireResult{Leases: descriptors},
	})
}

func handleGatewayOpaqueReleaseReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params agentserver.GatewayOpaqueReleaseParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32602, Message: "invalid opaque_release params"},
		})
		return
	}
	var matched []activeOpaqueLeaseEntry
	activeOpaqueLeases.Lock()
	for _, lid := range params.LeaseIDs {
		if entry, ok := activeOpaqueLeases.byID[lid]; ok && entry.AgentKey == agent.Key {
			matched = append(matched, entry)
			delete(activeOpaqueLeases.byID, lid)
		}
	}
	activeOpaqueLeases.Unlock()

	releaseOpaqueCredentialEntries(h, matched, params.Status, params.Error)
	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"released": len(matched)},
	})
}
