package server

import (
	"context"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type GatewayHubOptions struct {
	AgentLease            time.Duration
	OperationTimeout      time.Duration
	TargetQueueTimeout    time.Duration
	TargetReconnectGrace  time.Duration
	LoginTokenTTL         time.Duration
	LoginTokenMaxLifetime time.Duration
	LoginFailureLimit     int
	LoginFailureWindow    time.Duration
	MaxQueuedPerTarget    int
	DetachedTaskTimeout   time.Duration
	// ExecutionResumeGrace bounds how long a tools/call that carries a client
	// execution_id waits for the Agent tunnel to come back. Expiry fails the
	// call with execution_result_unavailable rather than hanging it.
	ExecutionResumeGrace time.Duration
	// ExecutionResumeTTL bounds how long a terminal execution stays addressable
	// by GET /v1/executions/<id>.
	ExecutionResumeTTL time.Duration
	// AllowOpenAgentRegistration admits an Agent without an enrollment token
	// to a target with no confirmed enrollment. This is enabled by default in
	// doops-gateway unless RequireAgentEnrollment is set.
	AllowOpenAgentRegistration bool
	// RequireAgentEnrollment closes open registration so every Agent must
	// present its target enrollment token. Opt-in via -require-agent-enrollment
	// or DOOPS_REQUIRE_AGENT_ENROLLMENT=1.
	RequireAgentEnrollment bool
	// ConsoleForwardSecret is the HMAC key that lets the Web console sign the
	// browser address of a login. It is loaded from DOOPS_CONSOLE_FORWARD_SECRET
	// only, so it never appears in a process listing. Empty disables it.
	ConsoleForwardSecret []byte
	// AllowUnenrolledCredentialDelivery permits delivering and using managed
	// credentials on unenrolled Agents while open registration is active.
	// Enabled by default in doops-gateway open mode; disabled whenever
	// RequireAgentEnrollment or -require-enrolled-credential-delivery is set.
	AllowUnenrolledCredentialDelivery bool
	// AuditRetention deletes completed audit rows older than this. Zero, the
	// library default, keeps every row; the Gateway command sets it from
	// -audit-retention.
	AuditRetention time.Duration
	// WebhookRetention deletes terminal webhook deliveries and their events
	// after this window. Zero keeps them forever; the Gateway command sets it
	// from -webhook-retention (default 720h).
	WebhookRetention time.Duration
}

type GatewayHub struct {
	lifecycleStore   GatewayRuntimeStore
	credentialStore  credentialPersistence
	targetStore      targetPersistence
	monitorStore     monitorPersistence
	skillsStore      skillsPersistence
	adminStore       adminPersistence
	imageLedgerStore imageLedgerPersistence
	runtimeStore     runtimePersistence
	opts             GatewayHubOptions
	registry         *AgentRegistry
	registration     *AgentRegistrationHandler
	client           *ClientService
	edge             *EdgeRegistry

	bgCtx    context.Context
	bgCancel context.CancelFunc

	credentialMutationLocks sync.Map
	monitorRunning          sync.Map
	monitorRunnerRunning    atomic.Bool
	housekeepingMu          sync.Mutex
	housekeepingTasks       []*hubHousekeepingTask
	loginFailures           *loginFailureLimiter
	securityAudit           *securityAuditLimiter
	webhook                 *webhookDispatcher
	fleetUpgrade            *fleetUpgradeService
	ampAuth                 *ampAuthPlugin
	policySync              *gatewayGuardPolicySync
}

type targetResponse struct {
	Targets []GatewayTarget `json:"targets"`
}

type publicGatewayTarget struct {
	Cluster                  string    `json:"cluster"`
	Instance                 string    `json:"instance"`
	Key                      string    `json:"key"`
	ConnectedAt              time.Time `json:"connected_at"`
	LastSeen                 time.Time `json:"last_seen"`
	Busy                     bool      `json:"busy"`
	Status                   string    `json:"status"`
	Enrolled                 bool      `json:"enrolled"`
	Mode                     string    `json:"mode,omitempty"`
	KubernetesAvailable      *bool     `json:"kubernetes_available,omitempty"`
	ManifestRevision         uint64    `json:"manifest_revision,omitempty"`
	ManifestClusterAvailable *bool     `json:"manifest_cluster_available,omitempty"`
	UsePlatformModel         *bool     `json:"use_platform_model,omitempty"`
}

type publicTargetResponse struct {
	Targets []publicGatewayTarget `json:"targets"`
}

func publicGatewayTargetFrom(target GatewayTarget) publicGatewayTarget {
	return publicGatewayTarget{
		Cluster:                  target.Cluster,
		Instance:                 target.Instance,
		Key:                      target.Key,
		ConnectedAt:              target.ConnectedAt,
		LastSeen:                 target.LastSeen,
		Busy:                     target.Busy,
		Status:                   target.Status,
		Enrolled:                 target.Enrolled,
		Mode:                     target.Mode,
		KubernetesAvailable:      target.KubernetesAvailable,
		ManifestRevision:         target.ManifestRevision,
		ManifestClusterAvailable: target.ManifestClusterAvailable,
		UsePlatformModel:         target.UsePlatformModel,
	}
}

type mongoStoreUnwrapper interface {
	unwrapMongoGatewayStore() *MongoGatewayStore
}

func asMongoGatewayStore(store any) (*MongoGatewayStore, bool) {
	if u, ok := store.(mongoStoreUnwrapper); ok {
		ms := u.unwrapMongoGatewayStore()
		return ms, ms != nil
	}
	ms, ok := store.(*MongoGatewayStore)
	return ms, ok && ms != nil
}

func NewGatewayHub(store GatewayRuntimeStore, opts GatewayHubOptions) *GatewayHub {
	return NewGatewayHubRuntime(store, opts)
}

func NewGatewayHubRuntime(store GatewayRuntimeStore, opts GatewayHubOptions) *GatewayHub {
	if store == nil {
		panic("gateway store is required")
	}
	if u, ok := store.(mongoStoreUnwrapper); ok {
		store = u.unwrapMongoGatewayStore()
	}
	registry, err := NewAgentRegistry(store)
	if err != nil {
		panic(err)
	}
	allowOpenRegistration := opts.AllowOpenAgentRegistration || !opts.RequireAgentEnrollment
	registry.allowOpenRegistration = allowOpenRegistration
	if opts.AgentLease <= 0 {
		opts.AgentLease = agentserver.Timeouts.AgentLease
	}
	if opts.OperationTimeout <= 0 {
		opts.OperationTimeout = agentserver.Timeouts.OperationTimeout
	}
	if opts.TargetQueueTimeout <= 0 {
		opts.TargetQueueTimeout = agentserver.Timeouts.TargetQueueTimeout
	}
	// Zero means "unset" and keeps the 10s reconnect grace. The
	// explicitNoReconnectGrace sentinel means "fail immediately"; any other
	// negative value restores the default.
	if opts.TargetReconnectGrace == explicitNoReconnectGrace {
		opts.TargetReconnectGrace = 0
	} else if opts.TargetReconnectGrace <= 0 {
		opts.TargetReconnectGrace = agentserver.Timeouts.TargetReconnectGrace
	}
	opts.LoginTokenTTL, opts.LoginTokenMaxLifetime = normalizeLoginTokenLifetimes(opts.LoginTokenTTL, opts.LoginTokenMaxLifetime)
	if opts.LoginFailureLimit <= 0 {
		opts.LoginFailureLimit = 5
	}
	if opts.LoginFailureWindow <= 0 {
		opts.LoginFailureWindow = 5 * time.Minute
	}
	if opts.MaxQueuedPerTarget <= 0 {
		opts.MaxQueuedPerTarget = 0
	}
	if opts.DetachedTaskTimeout <= 0 {
		opts.DetachedTaskTimeout = agentserver.Timeouts.DetachedTaskTimeout
	}
	if opts.ExecutionResumeGrace <= 0 {
		opts.ExecutionResumeGrace = agentserver.ExecutionResumeGrace()
	}
	if opts.ExecutionResumeTTL <= 0 {
		opts.ExecutionResumeTTL = agentserver.ExecutionResumeTTL()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	hub := &GatewayHub{
		lifecycleStore:   store,
		credentialStore:  store,
		targetStore:      store,
		monitorStore:     store,
		skillsStore:      store,
		adminStore:       store,
		imageLedgerStore: store,
		runtimeStore:     store,
		opts:             opts,
		registry:         registry,
		bgCtx:            bgCtx,
		bgCancel:         bgCancel,
		loginFailures:    newLoginFailureLimiter(),
		securityAudit:    newSecurityAuditLimiter(securityAuditWindow, securityAuditBurst, securityAuditMaxKeys),
	}
	hub.registration = NewAgentRegistrationHandler(
		registry,
		opts.AgentLease,
		newGatewayMessageBudget(gatewayMessageBudgetMaxBytes),
		allowOpenRegistration,
	)
	hub.registration.consoleForwardSecret = opts.ConsoleForwardSecret
	hub.registration.securityAudit = hub.securityAudit
	registry.onSessionReplaced = func(cluster, instance, oldRemote, newRemote string) {
		emitAuthWebhookEvent(hub, nil, GatewayAction("agent:session_replaced"), "", cluster+"/"+instance, newRemote, "warning", "agent_session_replaced", "/v1/agent/connect")
	}
	hub.client = NewClientService(store, registry, opts)
	hub.client.hub = hub
	hub.client.securityAudit = hub.securityAudit
	hub.webhook = newWebhookDispatcher(store, opts.WebhookRetention)
	hub.webhook.shouldSuppress = makeAlertSilenceSuppressor(resolveOpsAlertGovernanceStore(hub))
	store.setWebhookWake(hub.webhook.Wake)
	hub.fleetUpgrade = newFleetUpgradeService(hub)
	hub.ampAuth = newAMPAuthPlugin(hub)
	hub.policySync = newGatewayGuardPolicySync(hub, store)
	hub.registration.beforeRegister = func(agent *GatewayAgent) error {
		if !agent.GuardPolicySync {
			return nil
		}
		syncCtx, cancel := context.WithTimeout(hub.bgCtx, guardPolicyPushTimeout)
		defer cancel()
		return hub.policySync.PushToAgent(syncCtx, agent)
	}
	hub.registration.onRegistered = func(agent *GatewayAgent) {
		hub.fleetUpgrade.NotifyAgentRegistered(agent)
		go hub.deliverAgentCredentials(agent)
		go hub.runAgentResourceSync(agent)
		go hub.reconcileAgentBoundSkills(agent)
	}
	hub.registration.onReverseRPC = makeGatewayReverseRPCHandler(hub)
	edge, err := NewEdgeRegistry(store)
	if err != nil {
		panic(err)
	}
	hub.edge = edge
	if err := store.RecoverInterruptedExecutions(); err != nil {
		panic(fmt.Errorf("recover interrupted executions: %w", err))
	}
	// INT-82a: reload addressable executions so GET /v1/executions/<id> keeps
	// answering across a Gateway restart. A record that was running when the
	// previous process died is restored as a definite failure (see
	// executionRegistry.restore); "Agent crashed or just away" is INT-82b.
	if err := hub.client.executions.restore(store, time.Now()); err != nil {
		log.Printf("[gateway] could not restore execution records: %v", err)
	}
	return hub
}

func (h *GatewayHub) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/v1/auth/login", h.HandleAuthLogin)
	if h.ampAuth == nil {
		h.ampAuth = newAMPAuthPlugin(h)
	}
	mux.HandleFunc("/v1/auth/amp/config", h.ampAuth.handleConfig)
	mux.HandleFunc("/v1/auth/amp/login", h.ampAuth.handleLogin)
	mux.HandleFunc("/v1/auth/amp/upstream/", h.ampAuth.handleUpstreamProxy)
	mux.HandleFunc("/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		handleGatewayAuthLogout(h, w, r)
	})
	mux.HandleFunc("/v1/auth/me", h.HandleAuthMe)
	mux.HandleFunc("/v1/account/password", h.HandleAccountPassword)
	mux.HandleFunc("/v1/account/disable", h.HandleAccountDisable)
	mux.HandleFunc("/v1/account", h.HandleAccountDelete)
	mux.HandleFunc("/v1/agent/connect", h.HandleAgentConnect)
	mux.HandleFunc("/v1/edge/connect", h.HandleEdgeConnect)
	mux.HandleFunc("/v1/rpc", h.HandleClientRPC)
	mux.HandleFunc("/v1/git/", h.HandleGitHTTP)
	mux.HandleFunc("/", h.HandlePublicProxy)
	mux.HandleFunc("/v1/targets", h.HandleTargets)
	mux.HandleFunc("/v1/targets/", newSkillExecHTTPHandler(h).Handle)
	mux.HandleFunc("/v1/model-policy", h.HandleModelPolicy)
	mux.HandleFunc("/v1/platform-monitor", h.HandlePlatformMonitor)
	mux.HandleFunc("/v1/monitor/overview", h.HandleMonitorOverview)
	mux.HandleFunc("/v1/monitor/resources/history", h.HandleMonitorResourceHistory)
	mux.HandleFunc("/v1/monitor/schedules", h.HandleMonitorSchedules)
	mux.HandleFunc("/v1/monitor/runs", h.HandleMonitorRuns)
	mux.HandleFunc("/v1/monitor/runs/", h.HandleMonitorRuns)
	mux.HandleFunc("/v1/monitor/metrics", h.HandleMonitorMetrics)
	mux.HandleFunc("/v1/monitor/metrics/latest", h.HandleMonitorMetricsLatest)
	alertGov := newOpsAlertGovernanceHandler(h)
	mux.HandleFunc("/v1/monitor/alert-governance", alertGov.Handle)
	mux.HandleFunc("/v1/skills", h.HandlePlatformSkills)
	mux.HandleFunc("/v1/skills/", h.HandlePlatformSkills)
	mux.HandleFunc("/v1/mcp-servers", h.HandlePlatformMCPServers)
	mux.HandleFunc("/v1/mcp-servers/", h.HandlePlatformMCPServers)
	mux.HandleFunc("/v1/plugins", h.HandlePlugins)
	mux.HandleFunc("/v1/plugins/doapp", newDoAppPlugin(h).serveHTTP)
	mux.HandleFunc("/v1/assets/catalog", h.resourceCatalogHandler(h.HandleResourceCatalog))
	mux.HandleFunc("/v1/assets/images", h.HandleImageLedger)
	mux.HandleFunc("/v1/assets/cluster-profiles", h.HandleClusterProfiles)
	mux.HandleFunc("/v1/assets/workspace", h.resourceCatalogHandler(h.HandleAgentAssetScope))
	mux.HandleFunc("/v1/assets/machines", h.resourceCatalogHandler(h.HandleMachineInventory))
	mux.HandleFunc("/v1/assets/clusters", h.resourceCatalogHandler(h.HandleClusterInventory))
	mux.HandleFunc("/v1/assets/node-links", h.HandleAssetNodeLinks)
	mux.HandleFunc("/v1/assets/dashboard", h.HandleAssetDashboard)
	mux.HandleFunc("/v1/assets/systems", h.resourceCatalogHandler(h.HandleBusinessInventory))
	mux.HandleFunc("/v1/assets/topology", h.HandleAssetTopology)
	mux.HandleFunc("/v1/assets/coverage", h.HandleAssetCoverage)
	mux.HandleFunc("/v1/assets/monitor", h.HandleAssetMonitor)
	mux.HandleFunc("/v1/assets/target-manifest", h.HandleTargetManifest)
	mux.HandleFunc("/v1/search", newInventorySearchHandler(h).Handle)
	flHandler := newFileLibraryHTTPHandler(h)
	mux.HandleFunc("/v1/file-library/", flHandler.Handle)
	cosRelayHandler := newCOSRelayHTTPHandler()
	mux.HandleFunc(cosRelayObjectPath, cosRelayHandler.Handle)
	mux.HandleFunc("/v1/audit", h.HandleAudit)
	mux.HandleFunc("/v1/background-tasks", h.HandleBackgroundTasks)
	mux.HandleFunc("/v1/background-tasks/", h.HandleBackgroundTask)
	mux.HandleFunc("/v1/terminal/ai", h.HandleTerminalAI)
	termWS := newTerminalWSHandler(h)
	mux.HandleFunc("/v1/terminal/ws-ticket", termWS.HandleTicket)
	mux.HandleFunc("/v1/terminal/ws", termWS.HandleWS)
	cpAI := newControlPlaneAIHandler(h)
	mux.HandleFunc("/v1/control-plane/ai/plan", cpAI.HandlePlan)
	mux.HandleFunc("/v1/control-plane/ai/execute", cpAI.HandleExecute)
	tunnelBridge := newTunnelGatewayBridge(h)
	mux.HandleFunc("/v1/tunnels/", tunnelBridge.Handle)
	mux.HandleFunc("/v1/executions/", h.HandleExecution)
	mux.HandleFunc("/v1/credential-bundles", h.resourceCatalogHandler(h.HandleCredentialBundles))
	mux.HandleFunc("/v1/credentials", h.resourceCatalogHandler(h.HandleCredentials))
	mux.HandleFunc("/v1/credentials/", h.resourceCatalogHandler(h.HandleCredential))
	admin := func(path string, handler http.HandlerFunc) {
		mux.HandleFunc(path, h.auditAdminMutation(path, handler))
	}
	mux.HandleFunc("/v1/admin/tokens", h.HandleAdminTokens)
	admin("/v1/admin/users", h.HandleAdminUsers)
	admin("/v1/admin/users/password", h.HandleAdminUserPassword)
	admin("/v1/admin/users/disable", h.HandleAdminUserDisable)
	admin("/v1/admin/users/delete", h.HandleAdminUserDelete)
	admin("/v1/admin/grants", h.HandleAdminGrants)
	admin("/v1/admin/instances", h.HandleAdminInstances)
	admin("/v1/admin/instances/archive", h.HandleAdminInstanceArchive)
	admin("/v1/admin/instances/unarchive", h.HandleAdminInstanceUnarchive)
	admin("/v1/admin/instances/delete", h.HandleAdminInstanceDelete)
	admin("/v1/admin/agent-instances", h.HandleAdminAgentInstances)
	admin("/v1/admin/agent-instances/", h.HandleAdminAgentInstance)
	admin("/v1/admin/agent-skill-catalog", h.HandleAdminAgentSkillCatalog)
	admin("/v1/admin/webhooks", h.HandleAdminWebhooks)
	admin("/v1/admin/webhooks/", h.HandleAdminWebhooks)
	admin("/v1/admin/proxy-routes", h.HandleAdminProxyRoutes)
	admin("/v1/admin/sensitive-filter", h.HandleAdminSensitiveFilter)
	admin("/v1/admin/sensitive-filter/", h.HandleAdminSensitiveFilter)
	admin("/v1/admin/plugins", h.HandleAdminPlugins)
	admin("/v1/admin/model-policy", h.HandleAdminModelPolicy)
	admin("/v1/admin/targets/model-policy", h.HandleAdminTargetModelPolicy)
	fleetUpgradeHandler := newFleetUpgradeHTTPHandler(h, h.fleetUpgrade)
	admin("/v1/admin/upgrades", fleetUpgradeHandler.Handle)
	admin("/v1/admin/upgrades/", fleetUpgradeHandler.Handle)
	k8sRBACHandler := newK8sRBACHandler(h)
	admin("/v1/admin/k8s-rbac/", k8sRBACHandler.Handle)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if h.IsDraining() {
			http.Error(w, "draining", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

// StartHeartbeatFlusher periodically persists all live Agents' in-memory
// LastSeen timestamps in one batched MongoDB bulk write.
func (h *GatewayHub) StartHeartbeatFlusher(interval time.Duration) {
	if h == nil || h.registry == nil {
		return
	}
	if interval <= 0 {
		interval = h.opts.AgentLease / 3
		if interval <= 0 {
			interval = agentserver.Timeouts.AgentHeartbeatFlush
		}
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-h.bgCtx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(h.bgCtx, gatewayAgentTouchTimeout)
				err := h.registry.FlushHeartbeatsContext(ctx)
				cancel()
				if err != nil && h.bgCtx.Err() == nil {
					log.Printf("[gateway] batched agent heartbeat flush failed: %v", err)
				}
			}
		}
	}()
}

// BeginDrain marks the Gateway as draining: /health returns 503 and new
// operations (RPC, Git, Proxy, internal calls, Agent registrations) are rejected.
func (h *GatewayHub) BeginDrain() {
	if h == nil {
		return
	}
	if h.client != nil {
		h.client.beginDrain()
	}
	if h.registration != nil {
		h.registration.draining.Store(true)
	}
}

func (h *GatewayHub) IsDraining() bool {
	return h != nil && h.client != nil && h.client.isDraining()
}

func (h *GatewayHub) ActiveOperationCount() int {
	if h == nil || h.client == nil {
		return 0
	}
	return h.client.activeOperationCount()
}

// WaitIdle waits until all in-flight operations complete or ctx expires.
// Returns the number of operations still active (0 when cleanly drained).
func (h *GatewayHub) WaitIdle(ctx context.Context) int {
	if h == nil || h.client == nil {
		return 0
	}
	return h.client.waitIdle(ctx)
}

// CloseTunnels stops background workers and closes live Agent and Client
// WebSocket connections during graceful shutdown.
func (h *GatewayHub) CloseTunnels() {
	if h == nil {
		return
	}
	if h.bgCancel != nil {
		h.bgCancel()
	}
	if h.client != nil {
		h.client.closeClientConns()
	}
	if h.registry != nil {
		h.registry.CloseAll()
	}
}

func (h *GatewayHub) listActiveOperations() []GatewayActiveOperation {
	return h.client.listActiveOperations()
}

func (h *GatewayHub) cancelActiveOperation(id string) bool {
	return h.client.cancelActiveOperation(id)
}

func (h *GatewayHub) HandleAgentConnect(w http.ResponseWriter, r *http.Request) {
	h.registration.ServeHTTP(w, r)
}

func (h *GatewayHub) HandleTargets(w http.ResponseWriter, r *http.Request) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	targets := h.ListTargets()
	modelPolicies, _ := h.skillsStore.ListTargetModelPolicies()
	filtered := targets[:0]
	for _, target := range targets {
		if h.targetStore.UserCanUseTarget(auth.UserID, target.Cluster, target.Instance) {
			usePlatform := true
			if v, ok := modelPolicies[tunnelKey(target.Cluster, target.Instance)]; ok {
				usePlatform = v
			}
			target.UsePlatformModel = &usePlatform
			filtered = append(filtered, target)
		}
	}
	if h.targetStore.UserIsPlatformAdmin(auth.UserID) {
		agentserver.WriteJSONHTTP(w, targetResponse{Targets: filtered})
		return
	}
	public := make([]publicGatewayTarget, 0, len(filtered))
	for _, target := range filtered {
		public = append(public, publicGatewayTargetFrom(target))
	}
	agentserver.WriteJSONHTTP(w, publicTargetResponse{Targets: public})
}

func (h *GatewayHub) HandleClientRPC(w http.ResponseWriter, r *http.Request) {
	h.client.HandleClientRPC(w, r)
}

func (h *GatewayHub) registerAgent(agent *GatewayAgent) error {
	return h.registry.Register(agent)
}

func (h *GatewayHub) unregisterAgent(agent *GatewayAgent) error {
	return h.registry.Unregister(agent)
}

func (h *GatewayHub) getAgent(cluster, instance string) *GatewayAgent {
	return h.registry.Get(cluster, instance)
}

func (h *GatewayHub) ListTargets() []GatewayTarget {
	return h.registry.List()
}

func tunnelKey(cluster, instance string) string {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	return cluster + "/" + instance
}
