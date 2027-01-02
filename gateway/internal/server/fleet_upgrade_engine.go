package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/release"
)

type fleetRolloutRequest struct {
	ReleaseID                    string               `json:"release_id,omitempty"`
	TargetVersion                string               `json:"target_version,omitempty"`
	TargetCommit                 string               `json:"target_commit,omitempty"`
	Image                        string               `json:"image,omitempty"`
	CIURL                        string               `json:"ci_url,omitempty"`
	Targets                      []fleetTargetRefSpec `json:"targets"`
	Mode                         string               `json:"mode,omitempty"`     // preflight | apply | rollback
	Strategy                     string               `json:"strategy,omitempty"` // auto | self | delegate
	CanaryFirst                  *bool                `json:"canary_first,omitempty"`
	BatchSize                    int                  `json:"batch_size,omitempty"`
	PauseOnFailure               *bool                `json:"pause_on_failure,omitempty"`
	WaitForDrain                 *bool                `json:"wait_for_drain,omitempty"`
	DrainTimeoutSec              int                  `json:"drain_timeout_sec,omitempty"`
	AllowMissingRollbackBaseline bool                 `json:"allow_missing_rollback_baseline,omitempty"`
}

type fleetTargetRefSpec struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}

type fleetUpgradeToolInvoker func(ctx context.Context, cluster, instance, tool string, args map[string]interface{}) (string, error)

// fleetUpgradeService is a standalone control-plane module mounted on
// GatewayHub (zero extra methods on GatewayHub / MongoGatewayStore and zero
// background tickers; reconnect wakeups are event-driven via onRegistered).
type fleetUpgradeService struct {
	hub   *GatewayHub
	store *fleetUpgradeStore

	invoker          fleetUpgradeToolInvoker
	pollInterval     time.Duration
	reconnectTimeout time.Duration
	jobTimeout       time.Duration

	activeMu   sync.Mutex
	activeRuns map[string]context.CancelFunc

	waitMu           sync.Mutex
	reconnectWaiters map[string][]chan struct{}
}

func newFleetUpgradeService(hub *GatewayHub) *fleetUpgradeService {
	svc := &fleetUpgradeService{
		hub:              hub,
		store:            newFleetUpgradeStore(hub),
		pollInterval:     4 * time.Second,
		reconnectTimeout: 90 * time.Second,
		jobTimeout:       12 * time.Minute,
		activeRuns:       make(map[string]context.CancelFunc),
		reconnectWaiters: make(map[string][]chan struct{}),
	}
	svc.invoker = func(ctx context.Context, cluster, instance, tool string, args map[string]interface{}) (string, error) {
		return hub.RunInternalToolCall(ctx, cluster, instance, tool, args)
	}
	return svc
}

// NotifyAgentRegistered wakes any active rollout goroutine waiting for target
// reconnection verification (OpAMP / Rancher style event-driven check).
func (s *fleetUpgradeService) NotifyAgentRegistered(agent *GatewayAgent) {
	if s == nil || agent == nil {
		return
	}
	key := tunnelKey(agent.Cluster, agent.Instance)
	s.waitMu.Lock()
	waiters := s.reconnectWaiters[key]
	s.waitMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *fleetUpgradeService) registerReconnectWaiter(key string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.waitMu.Lock()
	s.reconnectWaiters[key] = append(s.reconnectWaiters[key], ch)
	s.waitMu.Unlock()
	return ch, func() {
		s.waitMu.Lock()
		list := s.reconnectWaiters[key]
		filtered := list[:0]
		for _, item := range list {
			if item != ch {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			delete(s.reconnectWaiters, key)
		} else {
			s.reconnectWaiters[key] = filtered
		}
		s.waitMu.Unlock()
	}
}

func (s *fleetUpgradeService) BuildOverview() (FleetUpgradeOverviewResponse, error) {
	releases := s.store.ListReleases()
	policies := s.store.ListPolicies()
	rollouts := s.store.ListRollouts(20)
	policyByCluster := make(map[string]FleetClusterPolicy, len(policies))
	for _, p := range policies {
		policyByCluster[p.Cluster] = p
	}

	var latest *FleetReleaseRecord
	for i := range releases {
		if releases[i].Channel == "stable" {
			cp := releases[i]
			latest = &cp
			break
		}
	}
	if latest == nil && len(releases) > 0 {
		cp := releases[0]
		latest = &cp
	}

	expectedCommit := ""
	if release.ValidCommit(release.Commit) {
		expectedCommit = release.Commit
	} else if latest != nil && release.ValidCommit(latest.Commit) {
		expectedCommit = latest.Commit
	}

	statuses, err := s.hub.adminStore.ListAgentStatus()
	if err != nil {
		return FleetUpgradeOverviewResponse{}, err
	}
	liveByKey := make(map[string]GatewayTarget)
	for _, t := range s.hub.ListTargets() {
		liveByKey[tunnelKey(t.Cluster, t.Instance)] = t
	}

	now := time.Now().UTC()
	agents := make([]FleetVersionMatrixItem, 0, len(statuses))
	var summary FleetVersionSummary
	for _, st := range statuses {
		if !st.ArchivedAt.IsZero() {
			continue
		}
		key := tunnelKey(st.Cluster, st.Instance)
		live, isOnline := liveByKey[key]
		if !isOnline && !agentInstanceActive("offline", st.LastSeen, now) {
			continue
		}
		item := FleetVersionMatrixItem{
			Cluster:        st.Cluster,
			Instance:       st.Instance,
			Key:            key,
			Status:         "offline",
			Mode:           st.Mode,
			PodNamespace:   st.PodNamespace,
			ReleaseVersion: st.ReleaseVersion,
			ReleaseCommit:  st.ReleaseCommit,
			LastSeen:       formatOptionalTime(st.LastSeen),
		}
		if isOnline {
			item.Status = "online"
			item.Busy = live.Busy
			item.ActiveOps = live.ActiveOps
			item.QueuedOps = live.QueuedOps
			if live.Mode != "" {
				item.Mode = live.Mode
			}
			if live.ReleaseVersion != "" {
				item.ReleaseVersion = live.ReleaseVersion
			}
			if live.ReleaseCommit != "" {
				item.ReleaseCommit = live.ReleaseCommit
			}
			if live.PodNamespace != "" {
				item.PodNamespace = live.PodNamespace
			}
			if liveAgent := s.hub.registry.Get(st.Cluster, st.Instance); liveAgent != nil {
				item.UpgradeAudit = liveAgent.UpgradeAudit
				item.DelegateUpgrade = liveAgent.DelegateUpgrade
			}
			item.LastSeen = formatOptionalTime(live.LastSeen)
		}

		// Compute effective upgrade strategy and mirror repository from cluster policy.
		plan := s.resolveTargetPolicy(st.Cluster, st.Instance, "auto", policyByCluster)
		item.EffectiveStrategy = plan.strategy
		item.DelegateInstance = plan.delegateInstance
		item.EffectiveMirrorRepo = plan.mirrorRepo
		item.SyncMirror = plan.syncMirror
		if item.PodNamespace == "" && plan.overrideNamespace != "" {
			item.PodNamespace = plan.overrideNamespace
		}

		summary.Total++
		if isOnline {
			summary.Online++
			switch {
			case item.ReleaseCommit == "":
				item.VersionState = "unknown"
				summary.Unknown++
			case expectedCommit != "" && item.ReleaseCommit == expectedCommit:
				item.VersionState = "aligned"
				summary.Aligned++
			case expectedCommit != "":
				item.VersionState = "drifted"
				summary.Drifted++
			default:
				item.VersionState = "aligned"
				summary.Aligned++
			}
		} else {
			item.VersionState = "offline"
			summary.Offline++
		}
		agents = append(agents, item)
	}
	sort.Slice(agents, func(i, j int) bool {
		if (agents[i].Status == "online") != (agents[j].Status == "online") {
			return agents[i].Status == "online"
		}
		return agents[i].Key < agents[j].Key
	})

	for _, r := range rollouts {
		if r.Status == "running" || r.Status == "paused" {
			summary.ActiveBuilds++
		}
	}

	gwVer := sanitizeReportedReleaseVersion(release.Version)
	gwCommit := ""
	if release.ValidCommit(release.Commit) {
		gwCommit = release.Commit
	}
	return FleetUpgradeOverviewResponse{
		GatewayVersion: gwVer,
		GatewayCommit:  gwCommit,
		LatestRelease:  latest,
		Releases:       releases,
		Policies:       policies,
		Agents:         agents,
		Rollouts:       rollouts,
		Summary:        summary,
	}, nil
}

type resolvedTargetUpgradePolicy struct {
	strategy          string // self | delegate
	delegateInstance  string
	mirrorRepo        string
	syncMirror        bool
	overrideNamespace string
	overrideWorkload  string
}

func (s *fleetUpgradeService) resolveTargetPolicy(cluster, instance, requestedStrategy string, policies map[string]FleetClusterPolicy) resolvedTargetUpgradePolicy {
	pol := policies[cluster]
	ov := pol.TargetOverrides[instance]

	mirrorRepo := strings.TrimSpace(pol.ImageMirrorRepository)
	if strings.TrimSpace(ov.ImageMirrorRepository) != "" {
		mirrorRepo = strings.TrimSpace(ov.ImageMirrorRepository)
	}
	syncMirror := pol.SyncMirror
	if ov.SyncMirror != nil {
		syncMirror = *ov.SyncMirror
	}
	delegate := strings.TrimSpace(pol.DelegateInstance)
	if delegate == instance {
		// An agent never delegates to itself; it uses direct self-upgrade.
		delegate = ""
	}

	strategy := strings.TrimSpace(strings.ToLower(requestedStrategy))
	if strategy == "" || strategy == "auto" {
		if ov.Strategy != "" && ov.Strategy != "auto" {
			strategy = ov.Strategy
		} else if delegate != "" {
			strategy = "delegate"
		} else {
			strategy = "self"
		}
	}
	if strategy == "delegate" && delegate == "" {
		strategy = "self"
	}

	return resolvedTargetUpgradePolicy{
		strategy:          strategy,
		delegateInstance:  delegate,
		mirrorRepo:        mirrorRepo,
		syncMirror:        syncMirror,
		overrideNamespace: strings.TrimSpace(ov.Namespace),
		overrideWorkload:  strings.TrimSpace(ov.Workload),
	}
}

func (s *fleetUpgradeService) StartRollout(ctx context.Context, auth TokenAuth, req fleetRolloutRequest) (FleetRollout, error) {
	mode := strings.TrimSpace(strings.ToLower(req.Mode))
	if mode == "" {
		mode = "apply"
	}
	if mode != "preflight" && mode != "apply" && mode != "rollback" {
		return FleetRollout{}, fmt.Errorf("mode must be preflight, apply, or rollback")
	}
	strategyReq := strings.TrimSpace(strings.ToLower(req.Strategy))
	if strategyReq == "" {
		strategyReq = "auto"
	}
	if strategyReq != "auto" && strategyReq != "self" && strategyReq != "delegate" {
		return FleetRollout{}, fmt.Errorf("strategy must be auto, self, or delegate")
	}
	if len(req.Targets) == 0 {
		return FleetRollout{}, fmt.Errorf("at least one target is required")
	}
	if len(req.Targets) > 100 {
		return FleetRollout{}, fmt.Errorf("at most 100 targets per rollout")
	}

	var rel FleetReleaseRecord
	if mode != "rollback" {
		if strings.TrimSpace(req.ReleaseID) != "" {
			found, ok := s.store.GetRelease(req.ReleaseID)
			if !ok {
				return FleetRollout{}, fmt.Errorf("release %q not found in catalog", req.ReleaseID)
			}
			rel = found
		} else {
			rel = FleetReleaseRecord{
				Version:    strings.TrimSpace(req.TargetVersion),
				Commit:     strings.TrimSpace(strings.ToLower(req.TargetCommit)),
				AgentImage: strings.TrimSpace(req.Image),
				CIURL:      strings.TrimSpace(req.CIURL),
				Channel:    "stable",
			}
			if rel.Version == "" {
				rel.Version = "custom"
			}
			if err := validateFleetReleaseRecord(&rel); err != nil {
				return FleetRollout{}, err
			}
		}
	}

	batchSize := req.BatchSize
	if batchSize <= 0 {
		batchSize = 2
	}
	if batchSize > 10 {
		batchSize = 10
	}
	canaryFirst := true
	if req.CanaryFirst != nil {
		canaryFirst = *req.CanaryFirst
	}
	pauseOnFailure := true
	if req.PauseOnFailure != nil {
		pauseOnFailure = *req.PauseOnFailure
	}
	waitForDrain := true
	if req.WaitForDrain != nil {
		waitForDrain = *req.WaitForDrain
	}
	drainTimeout := req.DrainTimeoutSec
	if drainTimeout <= 0 {
		drainTimeout = 120
	}
	if drainTimeout > 600 {
		drainTimeout = 600
	}

	policiesList := s.store.ListPolicies()
	policies := make(map[string]FleetClusterPolicy, len(policiesList))
	for _, p := range policiesList {
		policies[p.Cluster] = p
	}

	seen := make(map[string]bool, len(req.Targets))
	deduped := make([]fleetTargetRefSpec, 0, len(req.Targets))
	for _, t := range req.Targets {
		c := strings.TrimSpace(t.Cluster)
		i := strings.TrimSpace(t.Instance)
		if c == "" || i == "" {
			return FleetRollout{}, fmt.Errorf("target cluster and instance are required")
		}
		key := tunnelKey(c, i)
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, fleetTargetRefSpec{Cluster: c, Instance: i})
	}

	rolloutID := "ro_" + agentserver.RandomHex(8)
	nowText := formatTime(time.Now().UTC())
	targets := make([]FleetRolloutTargetState, 0, len(deduped))
	for idx, ref := range deduped {
		plan := s.resolveTargetPolicy(ref.Cluster, ref.Instance, strategyReq, policies)
		effectiveImage := rel.AgentImage
		if mode != "rollback" && plan.mirrorRepo != "" {
			rewritten, err := rewriteImageWithMirrorRepository(rel.AgentImage, plan.mirrorRepo)
			if err != nil {
				return FleetRollout{}, fmt.Errorf("target %s/%s mirror rewrite: %w", ref.Cluster, ref.Instance, err)
			}
			effectiveImage = rewritten
		}
		wave := assignRolloutWave(idx, len(deduped), canaryFirst, batchSize)
		state := FleetRolloutTargetState{
			Cluster:          ref.Cluster,
			Instance:         ref.Instance,
			Key:              tunnelKey(ref.Cluster, ref.Instance),
			Wave:             wave,
			Strategy:         plan.strategy,
			DelegateInstance: plan.delegateInstance,
			SourceImage:      rel.AgentImage,
			EffectiveImage:   effectiveImage,
			SyncMirror:       plan.syncMirror && effectiveImage != rel.AgentImage,
			OperationID:      fmt.Sprintf("%s_%d", rolloutID, idx+1),
			Phase:            "pending",
			TargetNamespace:  plan.overrideNamespace,
			TargetWorkload:   plan.overrideWorkload,
		}
		if live := s.hub.registry.Get(ref.Cluster, ref.Instance); live != nil {
			state.PreviousVersion = live.ReleaseVersion
			state.PreviousCommit = live.ReleaseCommit
			state.PreviousBootID = live.BootID
			if state.TargetNamespace == "" && live.PodNamespace != "" {
				state.TargetNamespace = live.PodNamespace
			}
		}
		targets = append(targets, state)
	}
	totalWaves := 1
	for _, t := range targets {
		if t.Wave > totalWaves {
			totalWaves = t.Wave
		}
	}

	rollout := FleetRollout{
		ID:                           rolloutID,
		ReleaseID:                    rel.ID,
		TargetVersion:                rel.Version,
		TargetCommit:                 rel.Commit,
		SourceImage:                  rel.AgentImage,
		CIURL:                        rel.CIURL,
		Mode:                         mode,
		Strategy:                     strategyReq,
		CanaryFirst:                  canaryFirst,
		BatchSize:                    batchSize,
		PauseOnFailure:               pauseOnFailure,
		WaitForDrain:                 waitForDrain,
		DrainTimeoutSec:              drainTimeout,
		AllowMissingRollbackBaseline: req.AllowMissingRollbackBaseline,
		Status:                       "running",
		CurrentWave:                  1,
		TotalWaves:                   totalWaves,
		CreatedBy:                    auth.UserID,
		CreatedByName:                auth.UserName,
		CreatedAt:                    nowText,
		UpdatedAt:                    nowText,
		Targets:                      targets,
		Summary:                      summarizeFleetRollout(targets),
	}
	if err := s.store.SaveRollout(ctx, rollout); err != nil {
		return FleetRollout{}, err
	}

	s.launchRolloutRunner(rollout.ID, auth)
	return rollout, nil
}

func assignRolloutWave(index, total int, canaryFirst bool, batchSize int) int {
	if batchSize <= 0 {
		batchSize = 1
	}
	if canaryFirst && total > 1 {
		if index == 0 {
			return 1
		}
		return 2 + (index-1)/batchSize
	}
	return 1 + index/batchSize
}

func (s *fleetUpgradeService) launchRolloutRunner(rolloutID string, auth TokenAuth) {
	baseCtx := context.Background()
	if s.hub != nil && s.hub.bgCtx != nil {
		baseCtx = s.hub.bgCtx
	}
	runCtx, cancel := context.WithCancel(contextWithInternalAuditAuth(baseCtx, auth))
	s.activeMu.Lock()
	if prev, ok := s.activeRuns[rolloutID]; ok {
		prev()
	}
	s.activeRuns[rolloutID] = cancel
	s.activeMu.Unlock()

	go func() {
		defer func() {
			cancel()
			s.activeMu.Lock()
			delete(s.activeRuns, rolloutID)
			s.activeMu.Unlock()
		}()
		s.runRolloutLoop(runCtx, rolloutID)
	}()
}

func (s *fleetUpgradeService) CancelRollout(ctx context.Context, rolloutID string) (FleetRollout, error) {
	r, ok := s.store.GetRollout(rolloutID)
	if !ok {
		return FleetRollout{}, fmt.Errorf("rollout %q not found", rolloutID)
	}
	s.activeMu.Lock()
	cancel := s.activeRuns[rolloutID]
	s.activeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	nowText := formatTime(time.Now().UTC())
	if r.Status == "running" || r.Status == "paused" || r.Status == "pending" {
		r.Status = "cancelled"
		r.FinishedAt = nowText
		for i := range r.Targets {
			if r.Targets[i].Phase == "pending" {
				r.Targets[i].Phase = "cancelled"
				r.Targets[i].FinishedAt = nowText
			}
		}
		if err := s.store.SaveRollout(ctx, r); err != nil {
			return FleetRollout{}, err
		}
	}
	return r, nil
}

func (s *fleetUpgradeService) ResumeRollout(ctx context.Context, auth TokenAuth, rolloutID string) (FleetRollout, error) {
	r, ok := s.store.GetRollout(rolloutID)
	if !ok {
		return FleetRollout{}, fmt.Errorf("rollout %q not found", rolloutID)
	}
	if r.Status != "paused" {
		return FleetRollout{}, fmt.Errorf("rollout %q is %s, only paused rollouts can be resumed", rolloutID, r.Status)
	}
	r.Status = "running"
	r.PauseReason = ""
	if err := s.store.SaveRollout(ctx, r); err != nil {
		return FleetRollout{}, err
	}
	s.launchRolloutRunner(rolloutID, auth)
	return r, nil
}

func (s *fleetUpgradeService) RollbackRollout(ctx context.Context, auth TokenAuth, rolloutID string, selectedTargets []fleetTargetRefSpec) (FleetRollout, error) {
	orig, ok := s.store.GetRollout(rolloutID)
	if !ok {
		return FleetRollout{}, fmt.Errorf("rollout %q not found", rolloutID)
	}
	targets := selectedTargets
	if len(targets) == 0 {
		for _, t := range orig.Targets {
			if t.Phase == "succeeded" || t.Phase == "failed" {
				targets = append(targets, fleetTargetRefSpec{Cluster: t.Cluster, Instance: t.Instance})
			}
		}
	}
	if len(targets) == 0 {
		return FleetRollout{}, fmt.Errorf("rollout %q has no targets eligible for rollback", rolloutID)
	}
	canaryFalse := false
	pauseTrue := true
	waitDrain := false
	return s.StartRollout(ctx, auth, fleetRolloutRequest{
		Mode:           "rollback",
		Strategy:       orig.Strategy,
		Targets:        targets,
		CanaryFirst:    &canaryFalse,
		BatchSize:      orig.BatchSize,
		PauseOnFailure: &pauseTrue,
		WaitForDrain:   &waitDrain,
	})
}

func (s *fleetUpgradeService) runRolloutLoop(ctx context.Context, rolloutID string) {
	for {
		r, ok := s.store.GetRollout(rolloutID)
		if !ok || r.Status != "running" {
			return
		}
		if ctx.Err() != nil {
			return
		}

		// Find lowest wave with pending targets.
		nextWave := 0
		var waveIndices []int
		for idx, t := range r.Targets {
			if t.Phase != "pending" {
				continue
			}
			if nextWave == 0 || t.Wave < nextWave {
				nextWave = t.Wave
				waveIndices = []int{idx}
			} else if t.Wave == nextWave {
				waveIndices = append(waveIndices, idx)
			}
		}

		if len(waveIndices) == 0 {
			r.FinishedAt = formatTime(time.Now().UTC())
			r.Summary = summarizeFleetRollout(r.Targets)
			if r.Summary.Failed > 0 || r.Summary.RolledBack > 0 {
				r.Status = "failed"
			} else {
				r.Status = "succeeded"
			}
			_ = s.store.SaveRollout(context.Background(), r)
			return
		}

		r.CurrentWave = nextWave
		_ = s.store.SaveRollout(ctx, r)

		var wg sync.WaitGroup
		var waveMu sync.Mutex
		waveFailed := false
		for _, targetIdx := range waveIndices {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				okTarget := s.executeRolloutTarget(ctx, rolloutID, idx)
				if !okTarget {
					waveMu.Lock()
					waveFailed = true
					waveMu.Unlock()
				}
			}(targetIdx)
		}
		wg.Wait()

		if ctx.Err() != nil {
			return
		}

		// Re-read rollout to check if more waves remain and apply circuit breaker.
		latest, ok := s.store.GetRollout(rolloutID)
		if !ok || latest.Status != "running" {
			return
		}
		hasMorePending := false
		for _, t := range latest.Targets {
			if t.Phase == "pending" {
				hasMorePending = true
				break
			}
		}
		if waveFailed && latest.PauseOnFailure && hasMorePending {
			latest.Status = "paused"
			latest.PauseReason = fmt.Sprintf("第 %d 批存在失败/回滚节点，已自动暂停后续批次", nextWave)
			_ = s.store.SaveRollout(context.Background(), latest)
			return
		}
	}
}

func (s *fleetUpgradeService) updateTarget(rolloutID string, idx int, mutate func(t *FleetRolloutTargetState, r *FleetRollout)) (FleetRollout, FleetRolloutTargetState) {
	// Serialize state mutations through the store's mutex via get+save;
	// targets inside a wave are independent indices, and we protect updates with
	// a dedicated mutex on activeMu.
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	r, ok := s.store.GetRollout(rolloutID)
	if !ok || idx < 0 || idx >= len(r.Targets) {
		return r, FleetRolloutTargetState{}
	}
	mutate(&r.Targets[idx], &r)
	_ = s.store.SaveRollout(context.Background(), r)
	return r, r.Targets[idx]
}

func appendTargetEvent(t *FleetRolloutTargetState, phase, message, category string) {
	t.Phase = phase
	t.Events = append(t.Events, FleetRolloutEvent{
		Time:     formatTime(time.Now().UTC()),
		Phase:    phase,
		Message:  agentserver.RedactSecretText(message),
		Category: category,
	})
	if len(t.Events) > 30 {
		t.Events = append([]FleetRolloutEvent(nil), t.Events[len(t.Events)-30:]...)
	}
}

func (s *fleetUpgradeService) executeRolloutTarget(ctx context.Context, rolloutID string, idx int) bool {
	r, t := s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, cur *FleetRollout) {
		t.StartedAt = formatTime(time.Now().UTC())
		appendTargetEvent(t, "preflight", fmt.Sprintf("开始 %s（策略：%s）", rModeLabel(cur.Mode), t.Strategy), "")
	})
	if r.ID == "" {
		return false
	}

	failTarget := func(category, errMsg, rollbackOutcome string) bool {
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			t.Category = category
			t.Error = agentserver.RedactSecretText(errMsg)
			if rollbackOutcome != "" {
				t.RollbackOutcome = rollbackOutcome
			}
			finalPhase := "failed"
			if rollbackOutcome == "succeeded" {
				finalPhase = "rolled_back"
			}
			t.FinishedAt = formatTime(time.Now().UTC())
			appendTargetEvent(t, finalPhase, errMsg, category)
		})
		return false
	}

	// Step 1: KubeEdge-style Drain wait when applying mutation and target has active ops.
	if r.Mode != "preflight" && r.WaitForDrain {
		if err := s.waitForTargetDrain(ctx, rolloutID, idx, t.Cluster, t.Instance, time.Duration(r.DrainTimeoutSec)*time.Second); err != nil {
			return failTarget("target_drain_timeout", err.Error(), "")
		}
	}

	// Step 2: Optional Harbor/Registry mirror pre-sync.
	if r.Mode != "rollback" && t.SyncMirror && t.EffectiveImage != "" && t.EffectiveImage != t.SourceImage {
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			appendTargetEvent(t, "mirror_sync", fmt.Sprintf("同步镜像到内网仓库 %s", t.EffectiveImage), "")
		})
		syncRunner := t.DelegateInstance
		if syncRunner == "" {
			syncRunner = t.Instance
		}
		out, err := s.invoker(ctx, t.Cluster, syncRunner, agentserver.DelegateUpgradeTool, map[string]interface{}{
			"action":           "mirror_sync",
			"target_cluster":   t.Cluster,
			"target_instance":  t.Instance,
			"target_namespace": t.TargetNamespace,
			"target_workload":  t.TargetWorkload,
			"target_version":   r.TargetVersion,
			"source_image":     t.SourceImage,
			"dest_image":       t.EffectiveImage,
		})
		if err != nil {
			return failTarget("mirror_sync_failed", fmt.Sprintf("镜像预同步失败: %v", err), "")
		}
		var syncRes agentserver.DelegateUpgradeResult
		_ = json.Unmarshal([]byte(out), &syncRes)
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			appendTargetEvent(t, "mirror_sync", agentserver.FirstNonEmptyString(syncRes.Message, "镜像预同步完成"), "")
		})
	}

	// Step 3: Dispatch via chosen strategy (delegate vs self).
	if t.Strategy == "delegate" {
		return s.executeDelegateTarget(ctx, rolloutID, idx, r, t, failTarget)
	}
	return s.executeSelfUpgradeTarget(ctx, rolloutID, idx, r, t, failTarget)
}

func (s *fleetUpgradeService) waitForTargetDrain(ctx context.Context, rolloutID string, idx int, cluster, instance string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	agent := s.hub.registry.Get(cluster, instance)
	if agent == nil {
		return nil
	}
	state := agent.runtimeState()
	if state.activeOps == 0 && !state.busy {
		return nil
	}
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		appendTargetEvent(t, "draining", fmt.Sprintf("等待目标 %d 个活跃任务排空（超时 %ds）", state.activeOps, int(timeout.Seconds())), "")
	})
	deadline := time.Now().Add(timeout)
	for {
		agent = s.hub.registry.Get(cluster, instance)
		if agent == nil {
			return nil
		}
		state = agent.runtimeState()
		if state.activeOps == 0 && !state.busy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("target %s/%s still has %d active operation(s) after %ds drain timeout", cluster, instance, state.activeOps, int(timeout.Seconds()))
		}
		if err := fleetSleep(ctx, s.effectivePollInterval()); err != nil {
			return err
		}
	}
}

func (s *fleetUpgradeService) executeDelegateTarget(
	ctx context.Context,
	rolloutID string,
	idx int,
	r FleetRollout,
	t FleetRolloutTargetState,
	failTarget func(category, errMsg, rollbackOutcome string) bool,
) bool {
	delegate := t.DelegateInstance
	if delegate == "" {
		return failTarget("delegate_unavailable", "未配置同集群代理升级节点", "")
	}
	delegateAgent := s.hub.registry.Get(t.Cluster, delegate)
	if delegateAgent == nil {
		return failTarget("delegate_offline", fmt.Sprintf("同集群代理节点 %s/%s 当前离线", t.Cluster, delegate), "")
	}
	if !delegateAgent.DelegateUpgrade {
		return failTarget("delegate_upgrade_unsupported", fmt.Sprintf("同集群代理节点 %s/%s 版本过旧，请先升级该代理节点", t.Cluster, delegate), "")
	}

	phase := r.Mode // preflight | apply | rollback
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		appendTargetEvent(t, phaseToTargetPhase(phase), fmt.Sprintf("通过代理 %s/%s 启动新镜像控制器 Job (%s)", t.Cluster, delegate, phase), "")
	})

	startArgs := map[string]interface{}{
		"action":           "start",
		"phase":            phase,
		"target_cluster":   t.Cluster,
		"target_instance":  t.Instance,
		"target_namespace": t.TargetNamespace,
		"target_workload":  t.TargetWorkload,
		"target_version":   r.TargetVersion,
		"image":            t.EffectiveImage,
		"source_image":     t.SourceImage,
		"expected_commit":  r.TargetCommit,
		"operation_id":     t.OperationID,
	}
	out, err := s.invoker(ctx, t.Cluster, delegate, agentserver.DelegateUpgradeTool, startArgs)
	if err != nil {
		return failTarget(agentserver.FirstNonEmptyString(agentserver.SelfUpgradeFailureCategory(err.Error()), "delegate_start_failed"), err.Error(), "")
	}
	var startRes agentserver.DelegateUpgradeResult
	if json.Unmarshal([]byte(out), &startRes) != nil || startRes.Job == "" {
		return failTarget("delegate_start_invalid", "代理节点返回了无效的 Job 响应: "+agentserver.TailText(out, 240), "")
	}
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		t.JobName = startRes.Job
		t.JobNamespace = startRes.JobNamespace
		t.TargetNamespace = agentserver.FirstNonEmptyString(startRes.Namespace, t.TargetNamespace)
		t.TargetWorkload = agentserver.FirstNonEmptyString(startRes.Workload, t.TargetWorkload)
		appendTargetEvent(t, phaseToTargetPhase(phase), fmt.Sprintf("控制器 Job %s 已在 %s 启动（目标 %s/%s）", startRes.Job, startRes.JobNamespace, t.TargetNamespace, t.TargetWorkload), "")
	})

	obsRes, obsErr := s.observeDelegateJob(ctx, t.Cluster, delegate, t.Cluster, t.Instance, phase, t.OperationID, startRes.Job, startRes.JobNamespace)
	if obsErr != nil {
		rbOut := ""
		if obsRes.Receipt != nil {
			rbOut = obsRes.Receipt.RollbackOutcome
		}
		cat := "delegate_job_failed"
		if obsRes.Receipt != nil && obsRes.Receipt.Category != "" {
			cat = obsRes.Receipt.Category
		} else if parsed := agentserver.SelfUpgradeFailureCategory(obsErr.Error()); parsed != "" {
			cat = parsed
		}
		return failTarget(cat, obsErr.Error(), rbOut)
	}

	if phase == "preflight" {
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			t.FinishedAt = formatTime(time.Now().UTC())
			appendTargetEvent(t, "succeeded", agentserver.FirstNonEmptyString(obsRes.Message, "预检通过，未发生变更"), "")
		})
		return true
	}

	// Gateway-side reconnect verification for apply/rollback!
	expectedCommit := r.TargetCommit
	if phase == "rollback" {
		expectedCommit = ""
	}
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		appendTargetEvent(t, "waiting_reconnect", "控制器已确认 Pod 就绪，等待目标 Agent 向 Gateway 建立新连接并核验版本", "")
	})
	verifiedAgent, recErr := s.waitForTargetReconnect(ctx, t.Cluster, t.Instance, t.PreviousBootID, expectedCommit)
	if recErr != nil {
		if phase == "apply" {
			// Auto-rollback via delegate because target failed Gateway reconnect verification!
			s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
				appendTargetEvent(t, "applying", "Gateway 重连验收失败，自动触发代理回滚恢复上一版本", "reconnect_verify_failed")
			})
			rbOut := s.triggerDelegateAutoRollback(ctx, t.Cluster, delegate, t)
			return failTarget("reconnect_verification_failed", recErr.Error(), rbOut)
		}
		return failTarget("reconnect_verification_failed", recErr.Error(), "")
	}

	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		t.VerifiedVersion = verifiedAgent.ReleaseVersion
		t.VerifiedCommit = verifiedAgent.ReleaseCommit
		t.VerifiedBootID = verifiedAgent.BootID
		t.FinishedAt = formatTime(time.Now().UTC())
		appendTargetEvent(t, "succeeded", fmt.Sprintf("升级并重连验收通过（版本 %s / %s）", agentserver.FirstNonEmptyString(verifiedAgent.ReleaseVersion, "unknown"), shortCommit(verifiedAgent.ReleaseCommit)), "")
	})
	return true
}

func (s *fleetUpgradeService) observeDelegateJob(ctx context.Context, delegateCluster, delegateInstance, targetCluster, targetInstance, phase, opID, jobName, jobNS string) (agentserver.DelegateUpgradeResult, error) {
	deadline := time.Now().Add(s.effectiveJobTimeout())
	for {
		out, err := s.invoker(ctx, delegateCluster, delegateInstance, agentserver.DelegateUpgradeTool, map[string]interface{}{
			"action":          "observe",
			"phase":           phase,
			"target_cluster":  targetCluster,
			"target_instance": targetInstance,
			"operation_id":    opID,
			"job":             jobName,
			"job_namespace":   jobNS,
		})
		if err == nil {
			var obs agentserver.DelegateUpgradeResult
			if json.Unmarshal([]byte(out), &obs) == nil {
				switch obs.Outcome {
				case "succeeded":
					return obs, nil
				case "failed":
					msg := agentserver.FirstNonEmptyString(obs.Message, "delegate upgrade job failed")
					if obs.Receipt != nil && obs.Receipt.Message != "" {
						msg = obs.Receipt.Message
					}
					return obs, fmt.Errorf("%s", msg)
				}
			}
		} else if time.Now().After(deadline) {
			return agentserver.DelegateUpgradeResult{}, err
		}
		if time.Now().After(deadline) {
			return agentserver.DelegateUpgradeResult{}, fmt.Errorf("category=upgrade_job_deadline_exceeded delegate job %s timed out", jobName)
		}
		if err := fleetSleep(ctx, s.effectivePollInterval()); err != nil {
			return agentserver.DelegateUpgradeResult{}, err
		}
	}
}

func (s *fleetUpgradeService) triggerDelegateAutoRollback(ctx context.Context, cluster, delegate string, t FleetRolloutTargetState) string {
	rbOpID := t.OperationID + "_rb"
	out, err := s.invoker(ctx, cluster, delegate, agentserver.DelegateUpgradeTool, map[string]interface{}{
		"action":           "start",
		"phase":            "rollback",
		"target_cluster":   t.Cluster,
		"target_instance":  t.Instance,
		"target_namespace": t.TargetNamespace,
		"target_workload":  t.TargetWorkload,
		"operation_id":     rbOpID,
	})
	if err != nil {
		return "failed"
	}
	var startRes agentserver.DelegateUpgradeResult
	if json.Unmarshal([]byte(out), &startRes) != nil || startRes.Job == "" {
		return "failed"
	}
	if _, err := s.observeDelegateJob(ctx, cluster, delegate, t.Cluster, t.Instance, "rollback", rbOpID, startRes.Job, startRes.JobNamespace); err != nil {
		return "failed"
	}
	return "succeeded"
}

func (s *fleetUpgradeService) executeSelfUpgradeTarget(
	ctx context.Context,
	rolloutID string,
	idx int,
	r FleetRollout,
	t FleetRolloutTargetState,
	failTarget func(category, errMsg, rollbackOutcome string) bool,
) bool {
	if s.hub.registry.Get(t.Cluster, t.Instance) == nil {
		return failTarget("target_offline", fmt.Sprintf("目标 Agent %s/%s 当前离线", t.Cluster, t.Instance), "")
	}

	sessionID := "fleet-" + rolloutID
	baseArgs := map[string]interface{}{
		"upgrade_operation_id":            t.OperationID,
		"session_id":                      sessionID,
		"namespace":                       t.TargetNamespace,
		"workload":                        t.TargetWorkload,
		"allow_missing_rollback_baseline": r.AllowMissingRollbackBaseline,
	}
	if r.Mode == "rollback" {
		baseArgs["rollback"] = true
	} else {
		baseArgs["image"] = t.EffectiveImage
		baseArgs["expected_release_commit"] = r.TargetCommit
		baseArgs["source_commit"] = r.TargetCommit
		if r.CIURL != "" {
			baseArgs["ci_url"] = r.CIURL
		}
	}

	// Step A: Preflight before apply (or standalone preflight mode).
	if r.Mode != "rollback" {
		preArgs := copyStringAnyMap(baseArgs)
		preArgs["preflight"] = true
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			appendTargetEvent(t, "preflight", fmt.Sprintf("在目标节点启动自升级预检（%s）", t.EffectiveImage), "")
		})
		jobName, jobNS, err := s.startAndObserveSelfUpgrade(ctx, t.Cluster, t.Instance, preArgs, r.TargetCommit)
		if err != nil {
			return failTarget(agentserver.FirstNonEmptyString(agentserver.SelfUpgradeFailureCategory(err.Error()), "upgrade_preflight_failed"), err.Error(), "")
		}
		s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
			t.JobName = jobName
			t.JobNamespace = jobNS
			appendTargetEvent(t, "preflight", fmt.Sprintf("预检通过（Job %s）", jobName), "")
		})
		if r.Mode == "preflight" {
			s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
				t.FinishedAt = formatTime(time.Now().UTC())
				appendTargetEvent(t, "succeeded", "预检通过，未提交升级变更", "")
			})
			return true
		}
	}

	// Step B: Apply or Rollback.
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		appendTargetEvent(t, "applying", fmt.Sprintf("提交自升级控制 Job (%s)", r.Mode), "")
	})
	jobName, jobNS, err := s.startAndObserveSelfUpgrade(ctx, t.Cluster, t.Instance, baseArgs, r.TargetCommit)
	if err != nil {
		rbOut := ""
		if strings.Contains(err.Error(), "rollback_outcome=succeeded") || strings.Contains(err.Error(), `"rollback_outcome":"succeeded"`) {
			rbOut = "succeeded"
		}
		return failTarget(agentserver.FirstNonEmptyString(agentserver.SelfUpgradeFailureCategory(err.Error()), "upgrade_apply_failed"), err.Error(), rbOut)
	}
	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		t.JobName = jobName
		t.JobNamespace = jobNS
		appendTargetEvent(t, "waiting_reconnect", fmt.Sprintf("控制器 Job %s 完成，等待目标重连并核验版本", jobName), "")
	})

	expectedCommit := r.TargetCommit
	if r.Mode == "rollback" {
		expectedCommit = ""
	}
	verifiedAgent, recErr := s.waitForTargetReconnect(ctx, t.Cluster, t.Instance, t.PreviousBootID, expectedCommit)
	if recErr != nil {
		if r.Mode == "apply" {
			rbArgs := map[string]interface{}{
				"upgrade_operation_id": t.OperationID + "_rb",
				"session_id":           sessionID,
				"rollback":             true,
				"namespace":            t.TargetNamespace,
				"workload":             t.TargetWorkload,
			}
			_, _, rbErr := s.startAndObserveSelfUpgrade(ctx, t.Cluster, t.Instance, rbArgs, "")
			rbOut := "succeeded"
			if rbErr != nil {
				rbOut = "failed"
			}
			return failTarget("reconnect_verification_failed", recErr.Error(), rbOut)
		}
		return failTarget("reconnect_verification_failed", recErr.Error(), "")
	}

	s.updateTarget(rolloutID, idx, func(t *FleetRolloutTargetState, _ *FleetRollout) {
		t.VerifiedVersion = verifiedAgent.ReleaseVersion
		t.VerifiedCommit = verifiedAgent.ReleaseCommit
		t.VerifiedBootID = verifiedAgent.BootID
		t.FinishedAt = formatTime(time.Now().UTC())
		appendTargetEvent(t, "succeeded", fmt.Sprintf("自升级并重连验收通过（版本 %s / %s）", agentserver.FirstNonEmptyString(verifiedAgent.ReleaseVersion, "unknown"), shortCommit(verifiedAgent.ReleaseCommit)), "")
	})
	return true
}

func (s *fleetUpgradeService) startAndObserveSelfUpgrade(ctx context.Context, cluster, instance string, args map[string]interface{}, expectedCommit string) (string, string, error) {
	out, err := s.invoker(ctx, cluster, instance, "doops_agent_upgrade", args)
	if err != nil {
		return "", "", err
	}
	jobName, jobNS := parseSelfUpgradeAcceptedFields(out)
	if jobName == "" {
		return "", "", fmt.Errorf("unexpected self-upgrade acceptance response: %s", agentserver.TailText(out, 240))
	}

	deadline := time.Now().Add(s.effectiveJobTimeout())
	opID, _ := args["upgrade_operation_id"].(string)
	sessionID, _ := args["session_id"].(string)
	for {
		obsArgs := map[string]interface{}{
			"observe_job":          jobName,
			"namespace":            jobNS,
			"upgrade_operation_id": opID,
			"session_id":           sessionID,
		}
		if expectedCommit != "" {
			obsArgs["expected_release_commit"] = expectedCommit
		}
		obsOut, obsErr := s.invoker(ctx, cluster, instance, "doops_agent_upgrade", obsArgs)
		if obsErr == nil {
			trimmed := strings.TrimSpace(obsOut)
			switch {
			case strings.HasPrefix(trimmed, "self-upgrade-succeeded "):
				return jobName, jobNS, nil
			case strings.HasPrefix(trimmed, "self-upgrade-failed "):
				return jobName, jobNS, fmt.Errorf("%s", agentserver.TailText(trimmed, 500))
			}
		} else {
			trimmed := strings.TrimSpace(obsErr.Error())
			if strings.HasPrefix(trimmed, "self-upgrade-failed ") {
				return jobName, jobNS, obsErr
			}
			// Transient disconnect while Agent Pod restarts is expected; keep observing until deadline.
		}
		if time.Now().After(deadline) {
			return jobName, jobNS, fmt.Errorf("category=upgrade_job_deadline_exceeded self-upgrade job %s timed out", jobName)
		}
		if err := fleetSleep(ctx, s.effectivePollInterval()); err != nil {
			return jobName, jobNS, err
		}
	}
}

func parseSelfUpgradeAcceptedFields(text string) (jobName, namespace string) {
	header, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	for _, token := range strings.Fields(header) {
		k, v, ok := strings.Cut(token, "=")
		if !ok {
			continue
		}
		switch k {
		case "job":
			jobName = v
		case "namespace":
			namespace = v
		}
	}
	return jobName, namespace
}

func (s *fleetUpgradeService) waitForTargetReconnect(ctx context.Context, cluster, instance, previousBootID, expectedCommit string) (*GatewayAgent, error) {
	key := tunnelKey(cluster, instance)
	ch, unregister := s.registerReconnectWaiter(key)
	defer unregister()

	matches := func(a *GatewayAgent) bool {
		if a == nil {
			return false
		}
		if expectedCommit != "" {
			if a.ReleaseCommit != expectedCommit {
				return false
			}
			if previousBootID != "" && a.BootID == previousBootID && a.ReleaseCommit != expectedCommit {
				return false
			}
			return true
		}
		if previousBootID != "" && a.BootID != "" {
			return a.BootID != previousBootID
		}
		return true
	}

	if current := s.hub.registry.Get(cluster, instance); matches(current) {
		return current, nil
	}

	timeout := s.reconnectTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			current := s.hub.registry.Get(cluster, instance)
			if matches(current) {
				return current, nil
			}
			if current == nil {
				return nil, fmt.Errorf("target %s did not reconnect within %ds", key, int(timeout.Seconds()))
			}
			return nil, fmt.Errorf("target %s reconnected with commit %q, want %q", key, current.ReleaseCommit, expectedCommit)
		case <-ch:
			if current := s.hub.registry.Get(cluster, instance); matches(current) {
				return current, nil
			}
		}
	}
}

func (s *fleetUpgradeService) DiscoverTarget(ctx context.Context, auth TokenAuth, cluster, instance, delegateOverride, namespace, workload string) (agentserver.DelegateUpgradeResult, error) {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return agentserver.DelegateUpgradeResult{}, fmt.Errorf("cluster and instance are required")
	}
	delegate := strings.TrimSpace(delegateOverride)
	if delegate == "" {
		if pol, ok := s.store.GetPolicy(cluster); ok && pol.DelegateInstance != "" {
			delegate = pol.DelegateInstance
		} else {
			delegate = instance
		}
	}
	out, err := s.invoker(contextWithInternalAuditAuth(ctx, auth), cluster, delegate, agentserver.DelegateUpgradeTool, map[string]interface{}{
		"action":           "discover",
		"target_cluster":   cluster,
		"target_instance":  instance,
		"target_namespace": strings.TrimSpace(namespace),
		"target_workload":  strings.TrimSpace(workload),
	})
	if err != nil {
		return agentserver.DelegateUpgradeResult{}, err
	}
	var res agentserver.DelegateUpgradeResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return agentserver.DelegateUpgradeResult{}, fmt.Errorf("parse discover response: %w", err)
	}
	return res, nil
}

func (s *fleetUpgradeService) effectivePollInterval() time.Duration {
	if s.pollInterval > 0 {
		return s.pollInterval
	}
	return 4 * time.Second
}

func (s *fleetUpgradeService) effectiveJobTimeout() time.Duration {
	if s.jobTimeout > 0 {
		return s.jobTimeout
	}
	return 12 * time.Minute
}

func fleetSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func copyStringAnyMap(src map[string]interface{}) map[string]interface{} {
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func rModeLabel(mode string) string {
	switch mode {
	case "preflight":
		return "自动化预检"
	case "rollback":
		return "自动化回滚"
	default:
		return "自动化升级"
	}
}

func phaseToTargetPhase(phase string) string {
	switch phase {
	case "preflight":
		return "preflight"
	default:
		return "applying"
	}
}

func shortCommit(commit string) string {
	if len(commit) > 8 {
		return commit[:8]
	}
	if commit == "" {
		return "unknown"
	}
	return commit
}
