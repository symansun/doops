package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type agentResourceSyncStore interface {
	AgentResourceSyncReady(ctx context.Context) bool
	ReconcileAgentResources(ctx context.Context, agent *GatewayAgent, snapshot *agentserver.AgentResourceSnapshot, digest string) (targetManifestStatus, error)
	SaveAgentResourceApplied(ctx context.Context, agent *GatewayAgent, revision uint64) error
	RegisterObservedResource(ctx context.Context, auth TokenAuth, cluster, instance, ref string) error
	ReadTargetManifest(ctx context.Context, cluster, instance string) (targetManifestStatus, error)
}

func resolveAgentResourceSyncStore(h *GatewayHub) agentResourceSyncStore {
	rt := hubRuntimeStore(h)
	if rs, ok := rt.(agentResourceSyncStore); ok {
		return rs
	}

	return nil
}

type gatewayAgentResourceSync struct {
	mu             sync.Mutex
	observed       *agentserver.AgentResourceSnapshot
	digest         string
	lastObservedAt string // protected by GatewayAgent.stateMu
	changed        chan struct{}
	manifest       agentserver.TargetManifest // protected by GatewayAgent.stateMu
}

func (a *GatewayAgent) resourceRPC(ctx context.Context, method string, params any, limit int, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := atomic.AddInt64(&a.reqID, 1)
	queue := a.registerPending(id, "")
	defer a.unregisterPending(id)
	if err := a.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return errResourceSyncDisconnected
	}
	for {
		if message, ok, err := queue.dequeue(); err != nil {
			return err
		} else if ok {
			var response struct {
				Result json.RawMessage `json:"result"`
			}
			if len(message.Raw) > limit+1024 || json.Unmarshal(message.Raw, &response) != nil ||
				agentserver.DecodeResourceSync(response.Result, limit, result) != nil {
				return agentserver.ErrTargetManifestUnavailable
			}
			return nil
		}
		select {
		case <-queue.notify:
		case <-ctx.Done():
			return ctx.Err()
		case <-a.closed:
			return errResourceSyncDisconnected
		}
	}
}

var agentResourceConnectRetryDelays = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
}

func agentNeedsColdStartReobserve(agent *GatewayAgent) bool {
	agent.stateMu.RLock()
	defer agent.stateMu.RUnlock()
	if agent.Mode != "kubernetes" {
		return false
	}
	if agent.KubernetesAvailable == nil || !*agent.KubernetesAvailable {
		return true
	}
	if agent.resourceSync.manifest.Revision > 0 && agent.resourceSync.manifest.HasClusterResource() && !agent.resourceSync.manifest.HasUsableCluster() {
		return true
	}
	return false
}

func (h *GatewayHub) runAgentResourceSync(agent *GatewayAgent) {
	if !agent.AgentResourceSync {
		return
	}
	store := resolveAgentResourceSyncStore(h)
	if store == nil || !store.AgentResourceSyncReady(context.Background()) {
		log.Printf("[gateway] target resource sync disabled: apply agent_resource_sync migration and inventory prerequisites")
		return
	}
	sync := func(observe bool) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentserver.AgentResourceProbeTimeout+8*time.Second)
		defer cancel()
		err := h.syncAgentResources(ctx, agent, observe)
		if err != nil && !errors.Is(err, errResourceSyncDisconnected) {
			log.Printf("[gateway] target resource sync failed: %s: %v", agent.Key, err)
		}
		return err
	}
	initialErr := sync(true)
	retryIndex := 0
	var retryTimer *time.Timer
	var retryCh <-chan time.Time
	scheduleRetryIfNeeded := func(err error) {
		if retryTimer != nil {
			retryTimer.Stop()
			retryTimer = nil
			retryCh = nil
		}
		if errors.Is(err, errResourceSyncDisconnected) || retryIndex >= len(agentResourceConnectRetryDelays) {
			return
		}
		if err != nil || agentNeedsColdStartReobserve(agent) {
			delay := agentResourceConnectRetryDelays[retryIndex]
			retryIndex++
			retryTimer = time.NewTimer(delay)
			retryCh = retryTimer.C
		}
	}
	scheduleRetryIfNeeded(initialErr)
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	for {
		select {
		case <-agent.closed:
			return
		case <-retryCh:
			retryTimer = nil
			retryCh = nil
			scheduleRetryIfNeeded(sync(true))
		case <-agent.resourceSync.changed:
			_ = sync(false)
		}
	}
}

func (h *GatewayHub) syncAgentResources(ctx context.Context, agent *GatewayAgent, observe bool) error {
	sync := &agent.resourceSync
	sync.mu.Lock()
	defer sync.mu.Unlock()
	if h.registry.Get(agent.Cluster, agent.Instance) != agent {
		return errResourceSyncDisconnected
	}
	if !agent.AgentResourceSync {
		return errResourceSyncUnsupported
	}
	store := resolveAgentResourceSyncStore(h)
	if store == nil {
		return errResourceSyncMigration
	}
	var heartbeat agentserver.ResourceHeartbeat
	var observation *agentserver.AgentResourceSnapshot
	if observe || sync.observed == nil {
		if err := agent.resourceRPC(ctx, agentserver.AgentResourceObserveMethod, agentserver.ResourceHeartbeatRequest{KnownDigest: sync.digest}, agentserver.AgentObservationMaxBytes+512, &heartbeat); err != nil {
			return err
		}
		if heartbeat.Snapshot == nil {
			if sync.observed == nil || heartbeat.Digest != sync.digest {
				return agentserver.ErrTargetManifestUnavailable
			}
		} else {
			heartbeat.Snapshot.Canonicalize()
			if !heartbeat.Snapshot.Valid() || heartbeat.Digest != agentserver.AgentResourceDigest(*heartbeat.Snapshot) {
				return agentserver.ErrTargetManifestUnavailable
			}
			sync.observed, sync.digest = heartbeat.Snapshot, heartbeat.Digest
		}
		observation = sync.observed
	}
	status, err := store.ReconcileAgentResources(ctx, agent, observation, sync.digest)
	if err != nil {
		return err
	}
	manifest := status.Manifest
	if observation != nil {
		agent.stateMu.Lock()
		agent.Mode = observation.Mode
		agent.KubernetesAvailable = &observation.KubernetesAvailable
		agent.stateMu.Unlock()
	}
	// Only a revision confirmed on this connection and recorded by the
	// Gateway can be pinned to an execution. sync.mu serializes writers.
	if observation == nil && sync.manifest.Digest == manifest.Digest && sync.manifest.Revision == manifest.Revision {
		return nil
	}
	if heartbeat.AppliedRevision != manifest.Revision || heartbeat.AppliedDigest != manifest.Digest {
		var ack struct {
			Revision uint64 `json:"applied_revision"`
		}
		if err := agent.resourceRPC(ctx, agentserver.AgentResourceApplyMethod, manifest, 512, &ack); err != nil {
			return err
		}
		if ack.Revision != manifest.Revision {
			return agentserver.ErrTargetManifestUnavailable
		}
	}
	if err := store.SaveAgentResourceApplied(ctx, agent, manifest.Revision); err != nil {
		return err
	}
	agent.stateMu.Lock()
	sync.manifest = manifest
	sync.lastObservedAt = status.LastObservedAt
	agent.stateMu.Unlock()
	return nil
}

func (h *GatewayHub) notifyResourceCatalogChange() {
	for _, agent := range h.registry.resourceSyncAgents() {
		select {
		case agent.resourceSync.changed <- struct{}{}:
		default:
		}
	}
}

// The catalogue and grant handlers commit their writes before returning. A
// single coalesced signal lets each online target recompute its own projection.
func (h *GatewayHub) resourceCatalogHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			h.notifyResourceCatalogChange()
		}
	}
}

func manifestHTTPProblem(err error) machineInventoryProblem {
	var problem machineInventoryProblem
	switch {
	case errors.As(err, &problem):
		return problem
	case errors.Is(err, ErrAgentStatusNotFound):
		return machineInventoryProblem{404, "target_not_registered", "目标未登记或已归档。"}
	case errors.Is(err, errResourceSyncDisconnected), errors.Is(err, errResourceSyncUnsupported):
		return machineInventoryProblem{409, err.Error(), "当前 Agent 无法同步资源。"}
	case errors.Is(err, errResourceSyncMigration):
		return machineInventoryProblem{503, err.Error(), "目标清单迁移未完成。"}
	default:
		return machineInventoryProblem{503, agentserver.ErrTargetManifestUnavailable.Error(), "目标清单暂时不可用。"}
	}
}

func (h *GatewayHub) HandleTargetManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	status, err := h.targetManifestRequest(w, r, auth)
	if err != nil {
		problem := manifestHTTPProblem(err)
		agentserver.WriteDoopsError(w, problem.status, "", agentserver.DoopsErrorResponse{Error: problem.code, Code: problem.code, Message: problem.message})
		return
	}
	agentserver.WriteJSONHTTP(w, status)
}

func (h *GatewayHub) targetManifestRequest(w http.ResponseWriter, r *http.Request, auth TokenAuth) (targetManifestStatus, error) {
	var req struct {
		workspaceTarget
		Action string `json:"action"`
		Ref    string `json:"ref"`
	}
	switch r.Method {
	case http.MethodGet:
		req.Cluster, req.Instance = r.URL.Query().Get("cluster"), r.URL.Query().Get("instance")
	case http.MethodPost:
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil || agentserver.DecodeResourceSync(data, 4096, &req) != nil || (req.Action != "refresh" && req.Action != "register") ||
			(req.Action == "refresh" && req.Ref != "") || (req.Action == "register" && !validManifestRef(req.Ref)) {
			return targetManifestStatus{}, machineBadRequest("invalid_target_manifest_request", "请提供目标和有效的清单操作。")
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		return targetManifestStatus{}, machineInventoryProblem{405, "method_not_allowed", "method not allowed"}
	}
	if !monitorID(req.Cluster) || !monitorID(req.Instance) {
		return targetManifestStatus{}, machineBadRequest("invalid_target", "请选择具体的 Agent。")
	}
	if !h.targetStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		return targetManifestStatus{}, machineInventoryProblem{403, "inventory_forbidden", "当前账号无权使用该目标。"}
	}
	store := resolveAgentResourceSyncStore(h)
	if store == nil {
		return targetManifestStatus{}, machineInventoryProblem{http.StatusNotImplemented, "target_manifest_backend_unsupported", "target manifest backend unsupported"}
	}
	ctx := r.Context()
	if req.Action == "refresh" {
		agent := h.registry.Get(req.Cluster, req.Instance)
		if agent == nil {
			return targetManifestStatus{}, errResourceSyncDisconnected
		}
		syncCtx, cancel := context.WithTimeout(ctx, agentserver.AgentResourceProbeTimeout+8*time.Second)
		defer cancel()
		auditID, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance, Action: GatewayAction("target_manifest:refresh")}.withAuth(auth))
		if err != nil {
			return targetManifestStatus{}, err
		}
		err = h.syncAgentResources(syncCtx, agent, true)
		finish := AuditFinish{Status: "success"}
		if err != nil {
			finish = AuditFinish{Status: "error", Error: manifestHTTPProblem(err).code}
		}
		if auditErr := h.targetStore.FinishAudit(auditID, finish); auditErr != nil {
			return targetManifestStatus{}, auditErr
		}
		if err != nil {
			return targetManifestStatus{}, err
		}
	}
	if req.Action == "register" {
		if err := store.RegisterObservedResource(ctx, auth, req.Cluster, req.Instance, req.Ref); err != nil {
			return targetManifestStatus{}, err
		}
		h.notifyResourceCatalogChange()
	}
	return store.ReadTargetManifest(ctx, req.Cluster, req.Instance)
}

func validManifestRef(ref string) bool {
	parts := strings.Split(ref, "/")
	_, _, isPluginKind := parsePluginCatalogKind(parts[0])
	if len(parts) < 2 || len(parts) > 3 || (!agentserver.ValidObservationKind(parts[0]) && parts[0] != "system" && parts[0] != "credential" && parts[0] != "image" && parts[0] != "repository" && !isPluginKind) {
		return false
	}
	for _, part := range parts[1:] {
		if !validResourceMetadataToken(part) {
			return false
		}
	}
	return true
}
