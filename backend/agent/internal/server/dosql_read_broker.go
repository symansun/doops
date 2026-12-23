package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
)

const gatewayDoSQLReadAcquireMethod = "gateway/credential/dosql_read_acquire"

type gatewayDoSQLReadAcquireParams struct {
	SearchToken   string `json:"search_token"`
	SessionID     string `json:"session_id"`
	Operation     string `json:"operation,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
	DiscoverOnly  bool   `json:"discover_only,omitempty"`
}

type doSQLBoundCredentialMeta struct {
	CredentialID    string `json:"credential_id"`
	CredentialName  string `json:"credential_name"`
	Namespace       string `json:"namespace,omitempty"`
	DatabaseAssetID string `json:"database_asset_id,omitempty"`
	DatabaseEngine  string `json:"database_engine,omitempty"`
}

type gatewayDoSQLReadAcquireResult struct {
	LeaseID     string                     `json:"lease_id,omitempty"`
	Binding     api.AgentCredentialBinding `json:"binding,omitempty"`
	Credentials []doSQLBoundCredentialMeta `json:"credentials,omitempty"`
}

type localDoSQLReadAcquireBrokerRequest struct {
	SessionID     string `json:"session_id"`
	Operation     string `json:"operation,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
	DiscoverOnly  bool   `json:"discover_only,omitempty"`
}

type localDoSQLReadReleaseBrokerRequest struct {
	SessionID string `json:"session_id"`
	LeaseID   string `json:"lease_id"`
	Status    string `json:"status,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ── Agent-Side Local Broker HTTP Handlers ────────────────────────────────────

func handleLocalDoSQLReadAcquireBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localDoSQLReadAcquireBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid dosql_read_acquire broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		http.Error(w, "dosql_read_unauthorized: no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.callGateway(ctx, gatewayDoSQLReadAcquireMethod, gatewayDoSQLReadAcquireParams{
		SearchToken:   binding.searchToken,
		SessionID:     sessionID,
		Operation:     strings.TrimSpace(req.Operation),
		CredentialRef: strings.TrimSpace(req.CredentialRef),
		DiscoverOnly:  req.DiscoverOnly,
	})
	if err != nil {
		http.Error(w, sanitizeSecretText(err.Error()), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func handleLocalDoSQLReadReleaseBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localDoSQLReadReleaseBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid dosql_read_release broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	leaseID := strings.TrimSpace(req.LeaseID)
	if leaseID == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	_, _ = binding.callGateway(ctx, gatewayOpaqueReleaseMethod, gatewayOpaqueReleaseParams{
		LeaseIDs: []string{leaseID},
		Status:   strings.TrimSpace(req.Status),
		Error:    sanitizeSecretText(req.Error),
	})
	w.WriteHeader(http.StatusOK)
}

// ── MCP-Stdio Side Local Broker Clients ──────────────────────────────────────

func callLocalDoSQLReadAcquire(ctx context.Context, sessionID, operation, credRef string, discoverOnly bool) (gatewayDoSQLReadAcquireResult, error) {
	sockPath := inventorySearchSocketPath()
	client := &http.Client{
		Timeout: 22 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localDoSQLReadAcquireBrokerRequest{
		SessionID:     strings.TrimSpace(sessionID),
		Operation:     strings.TrimSpace(operation),
		CredentialRef: strings.TrimSpace(credRef),
		DiscoverOnly:  discoverOnly,
	})
	if err != nil {
		return gatewayDoSQLReadAcquireResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dosql-read.local/dosql-read-acquire", bytes.NewReader(payload))
	if err != nil {
		return gatewayDoSQLReadAcquireResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return gatewayDoSQLReadAcquireResult{}, fmt.Errorf("dosql_read_broker_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return gatewayDoSQLReadAcquireResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("dosql_read_acquire_failed (HTTP %d)", resp.StatusCode)
		}
		return gatewayDoSQLReadAcquireResult{}, errors.New(sanitizeSecretText(msg))
	}
	var out gatewayDoSQLReadAcquireResult
	if err := json.Unmarshal(body, &out); err != nil {
		return gatewayDoSQLReadAcquireResult{}, fmt.Errorf("dosql_read_acquire_invalid_response: %v", err)
	}
	return out, nil
}

func callLocalDoSQLReadRelease(sessionID, leaseID, status, errText string) {
	if strings.TrimSpace(leaseID) == "" {
		return
	}
	sockPath := inventorySearchSocketPath()
	client := &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localDoSQLReadReleaseBrokerRequest{
		SessionID: strings.TrimSpace(sessionID),
		LeaseID:   strings.TrimSpace(leaseID),
		Status:    strings.TrimSpace(status),
		Error:     sanitizeSecretText(errText),
	})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dosql-read.local/dosql-read-release", bytes.NewReader(payload))
	if err != nil {
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

// ── Gateway-Side Reverse-RPC Handler ─────────────────────────────────────────

func handleGatewayDoSQLReadAcquireReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayDoSQLReadAcquireParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32602, Message: "invalid dosql_read_acquire params"},
		})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32001, Message: "dosql_read_unauthorized"},
		})
		return
	}
	cluster, instance, hasSep := strings.Cut(agent.Key, "/")
	if !hasSep || cluster == "" || instance == "" {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32603, Message: "invalid_agent_identity"},
		})
		return
	}
	if !h.credentialStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32003, Message: "dosql_target_forbidden"},
		})
		return
	}

	if params.DiscoverOnly {
		entries, err := h.credentialStore.ListCredentialAccess(auth.UserID, cluster, instance)
		if err != nil {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0", ID: id,
				Error: &api.RPCError{Code: -32003, Message: credentialOperationErrorCategory(err)},
			})
			return
		}
		dbEntries := databaseCredentialEntries(entries)
		metas := make([]doSQLBoundCredentialMeta, 0, len(dbEntries))
		for _, entry := range dbEntries {
			meta := doSQLBoundCredentialMeta{
				CredentialID:   entry.ID,
				CredentialName: entry.Name,
			}
			for _, g := range entry.Grants {
				if g.State == CredentialStateActive && g.Scope.Use == CredentialUseDatabase &&
					g.Scope.Cluster == cluster && g.Scope.Instance == instance {
					meta.Namespace = g.Scope.Namespace
					meta.DatabaseAssetID = g.Scope.DatabaseAssetID
					meta.DatabaseEngine = g.Scope.DatabaseEngine
					break
				}
			}
			metas = append(metas, meta)
		}
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Result: gatewayDoSQLReadAcquireResult{Credentials: metas},
		})
		return
	}

	op := strings.ToLower(strings.TrimSpace(params.Operation))
	if !containsDoSQLString(doSQLReadOperations, op) || op == "discover" {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32602, Message: "dosql_read_operation_not_allowed"},
		})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, entry, err := acquireDoSQLReadLease(ctx, h, auth, cluster, instance, strings.TrimSpace(params.SessionID), op, strings.TrimSpace(params.CredentialRef))
	if err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0", ID: id,
			Error: &api.RPCError{Code: -32003, Message: sanitizeSecretText(err.Error())},
		})
		return
	}
	activeOpaqueLeases.Lock()
	cutoff := time.Now().UTC().Add(-30 * time.Minute)
	for k, v := range activeOpaqueLeases.byID {
		if v.CreatedAt.Before(cutoff) {
			delete(activeOpaqueLeases.byID, k)
		}
	}
	activeOpaqueLeases.byID[entry.LeaseID] = entry
	activeOpaqueLeases.Unlock()

	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0", ID: id,
		Result: res,
	})
}

func acquireDoSQLReadLease(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	cluster, instance, sessionID, operation, credRef string,
) (gatewayDoSQLReadAcquireResult, activeOpaqueLeaseEntry, error) {
	if h == nil || h.credentialStore == nil {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, errors.New("credential_store_unavailable")
	}
	actorID := strings.TrimSpace(auth.UserID)
	if actorID == "" {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, ErrCredentialForbidden
	}
	credRef = strings.TrimSpace(credRef)
	if credRef == "" {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, errors.New("dosql_credential_ref_required")
	}
	useReq := CredentialUseRequest{
		ActorID: actorID,
		Scope: CredentialGrantScope{
			Cluster:  cluster,
			Instance: instance,
			Use:      CredentialUseDatabase,
		},
	}
	if isCredentialResourceIDReference(credRef) {
		useReq.CredentialID = credRef
	} else {
		useReq.Credential = credRef
	}
	resolved, err := h.credentialStore.AuthorizeCredentialUse(useReq)
	if err != nil {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, err
	}
	if resolved.Resource.Type != CredentialTypeOpaque {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, errors.New("credential_type_unsupported: dosql_read requires an opaque database credential")
	}
	if resolved.Grant.Scope.Use != CredentialUseDatabase {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, ErrCredentialGrantDenied
	}

	scope := normalizeCredentialGrantScope(resolved.Grant.Scope)
	scope.Use = CredentialUseDatabase
	targetAudit := credentialTargetAudit(scope, resolved.Grant.ID)
	auditID, auditErr := h.credentialStore.StartAudit(AuditEvent{
		Cluster:        targetAudit.Cluster,
		Instance:       targetAudit.Instance,
		CredentialID:   resolved.Resource.ID,
		VersionID:      resolved.Version.ID,
		GrantID:        resolved.Grant.ID,
		Scope:          targetAudit.Scope,
		CorrelationID:  "dosqlread_" + randomHex(12),
		Action:         ActionCredentialUse,
		Session:        sessionID,
		CommandSummary: "dosql_read " + operation,
		StartedAt:      time.Now().UTC(),
	}.withAuth(auth))
	if auditErr != nil {
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, ErrCredentialAuditUnavailable
	}

	// Reuse the runtime-only opaque materializer contract (same pattern as
	// ssh_login_resolve.go) after strictly verifying CredentialUseDatabase grant
	// authorization above, so zero K8s Secrets are created on read-only asks.
	matScope := scope
	matScope.Use = CredentialUseOpaqueSecret
	ref := CredentialPlanReference{Name: resolved.Resource.Name, Scope: matScope}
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
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, matErr
	}
	if mat.ContextKind != runtimeOpaqueContextKind || !validRuntimeOpaqueEnvPath(mat.ContextSocket) {
		_ = h.cleanupRuntimeOpaqueVersion(context.Background(), req)
		_ = h.credentialStore.FinishAudit(auditID, AuditFinish{
			Status:  "error",
			Scope:   targetAudit.Scope,
			Error:   "runtime_opaque_materialization_invalid",
			EndedAt: time.Now().UTC(),
		})
		return gatewayDoSQLReadAcquireResult{}, activeOpaqueLeaseEntry{}, errors.New("runtime_opaque_materialization_invalid")
	}

	leaseID := "dblease_" + randomHex(12)
	entry := activeOpaqueLeaseEntry{
		LeaseID:         leaseID,
		AgentKey:        strings.TrimSpace(cluster) + "/" + strings.TrimSpace(instance),
		AuditID:         auditID,
		Request:         req,
		ResourceVersion: mat.ResourceVersion,
		Digest:          mat.Digest,
		CreatedAt:       time.Now().UTC(),
	}
	binding := api.AgentCredentialBinding{
		Name:            resolved.Resource.Name,
		CredentialID:    resolved.Resource.ID,
		GrantID:         resolved.Grant.ID,
		VersionID:       resolved.Version.ID,
		Use:             string(CredentialUseDatabase),
		Namespace:       scope.Namespace,
		DatabaseAssetID: scope.DatabaseAssetID,
		DatabaseEngine:  scope.DatabaseEngine,
		ResourceName:    mat.ResourceName,
		SecretType:      "Opaque",
		Keys:            mat.Keys,
		ResourceVersion: mat.ResourceVersion,
		Digest:          mat.Digest,
		ContextKind:     mat.ContextKind,
		ContextSocket:   mat.ContextSocket,
	}
	return gatewayDoSQLReadAcquireResult{
		LeaseID: leaseID,
		Binding: binding,
	}, entry, nil
}
