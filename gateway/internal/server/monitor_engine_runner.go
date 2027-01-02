package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

type monitorRunPlan struct {
	Accepted          func(monitorRunRecord)
	ScheduleID        string
	ScheduleName      string
	ScheduleCreatedBy string
	TriggerKind       string // scheduled | manual | retest
	TriggeredBy       string
	Auth              TokenAuth
	ScopeMode         string // all_online | targets | tags | ssh_machines
	Targets           []monitorTargetRef
	Tags              []string
	MachineIDs        []string
	Skills            []string
	Prompt            string
	Command           string
	Inputs            map[string]string
	RawInputs         map[string]any
	Thresholds        api.MonitorInspectThresholds
	RetestItems       map[string][]api.MonitorInspectAsset // keyed by cluster/instance
}

const monitorScheduleRunTimeout = 5 * time.Minute
const monitorRunPersistTimeout = 30 * time.Second

func persistMonitorRunResultsAfterExecution(
	ctx context.Context,
	store monitorPersistence,
	run monitorRunRecord,
	items []monitorRunItemRecord,
	snapshots []monitorResourceSnapshot,
	seriesPoints []monitorSeriesBridgeEntry,
) (int, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), monitorRunPersistTimeout)
	defer cancel()
	return store.PersistMonitorRunResults(persistCtx, run, items, snapshots, seriesPoints)
}

type hubHousekeepingTask struct {
	name     string
	interval time.Duration
	nextDue  time.Time
	running  atomic.Bool
	run      func()
}

func registerHubHousekeeping(h *GatewayHub, name string, interval time.Duration, fn func()) {
	if h == nil || interval <= 0 || fn == nil {
		return
	}
	h.housekeepingMu.Lock()
	h.housekeepingTasks = append(h.housekeepingTasks, &hubHousekeepingTask{
		name:     name,
		interval: interval,
		nextDue:  time.Now().UTC().Add(interval),
		run:      fn,
	})
	h.housekeepingMu.Unlock()
}

func runDueHubHousekeeping(h *GatewayHub, now time.Time) {
	if h == nil {
		return
	}
	h.housekeepingMu.Lock()
	var due []*hubHousekeepingTask
	for _, task := range h.housekeepingTasks {
		if !now.Before(task.nextDue) {
			task.nextDue = now.Add(task.interval)
			due = append(due, task)
		}
	}
	h.housekeepingMu.Unlock()
	for _, task := range due {
		if !task.running.CompareAndSwap(false, true) {
			continue
		}
		go func(t *hubHousekeepingTask) {
			defer t.running.Store(false)
			t.run()
		}(task)
	}
}

func (h *GatewayHub) StartMonitorRunner(tickInterval time.Duration) {
	if h == nil {
		return
	}
	loopTick := tickInterval
	h.housekeepingMu.Lock()
	hasHousekeeping := len(h.housekeepingTasks) > 0
	for _, task := range h.housekeepingTasks {
		if task.interval > 0 && (loopTick <= 0 || task.interval < loopTick) {
			loopTick = task.interval
		}
	}
	h.housekeepingMu.Unlock()
	if loopTick <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(loopTick)
		defer ticker.Stop()
		var nextMonitorDue time.Time
		if tickInterval > 0 && loopTick < tickInterval {
			nextMonitorDue = time.Now().UTC().Add(tickInterval)
		}
		var stopCh <-chan struct{}
		if h.bgCtx != nil {
			stopCh = h.bgCtx.Done()
		}
		for {
			select {
			case <-stopCh:
				return
			case tickAt := <-ticker.C:
				now := tickAt.UTC()
				if hasHousekeeping {
					runDueHubHousekeeping(h, now)
				}
				if tickInterval <= 0 {
					continue
				}
				if loopTick < tickInterval {
					if now.Before(nextMonitorDue) {
						continue
					}
					nextMonitorDue = now.Add(tickInterval)
				}
				if !h.monitorRunnerRunning.CompareAndSwap(false, true) {
					continue
				}
				go func() {
					defer h.monitorRunnerRunning.Store(false)
					h.RunDueMonitorSchedules(context.Background(), now)
				}()
			}
		}
	}()
	if tickInterval > 0 {
		log.Printf("[gateway] periodic monitor runner started (tick=%s)", tickInterval)
	}
}

// RunDueMonitorSchedules claims due enabled schedules and executes them.
// Safe to call directly from tests without background goroutines.
func (h *GatewayHub) RunDueMonitorSchedules(ctx context.Context, now time.Time) []monitorRunRecord {
	claimCtx, claimCancel := context.WithTimeout(ctx, 30*time.Second)
	due, err := h.monitorStore.ClaimDueMonitorSchedules(claimCtx, now, 4)
	claimCancel()
	if err != nil {
		log.Printf("[gateway] claim due monitor schedules failed: %v", err)
		return nil
	}
	runs := make([]monitorRunRecord, 0, len(due))
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for _, sched := range due {
		if _, busy := h.monitorRunning.LoadOrStore(sched.ID, true); busy {
			continue
		}
		wg.Add(1)
		go func(s monitorScheduleRecord) {
			defer wg.Done()
			defer h.monitorRunning.Delete(s.ID)
			runCtx, cancel := context.WithTimeout(ctx, monitorScheduleRunTimeout)
			defer cancel()
			run, _, err := h.ExecuteMonitorRun(runCtx, monitorRunPlan{
				ScheduleID:        s.ID,
				ScheduleName:      s.Name,
				ScheduleCreatedBy: s.CreatedBy,
				TriggerKind:       "scheduled",
				TriggeredBy:       "system",
				ScopeMode:         s.ScopeMode,
				Targets:           s.Targets,
				Tags:              s.Tags,
				MachineIDs:        s.MachineIDs,
				Skills:            s.Skills,
				Prompt:            s.Prompt,
				Command:           s.Command,
				RawInputs:         s.Inputs,
				Thresholds:        s.Thresholds,
			})
			if err != nil {
				log.Printf("[gateway] scheduled monitor run failed (schedule=%s): %v", s.ID, err)
				return
			}
			mu.Lock()
			runs = append(runs, run)
			mu.Unlock()
		}(sched)
	}
	wg.Wait()
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].ScheduleID < runs[j].ScheduleID
	})
	return runs
}

func (h *GatewayHub) resolveMonitorPlanTargets(ctx context.Context, plan monitorRunPlan) []monitorTargetRef {
	seen := map[string]bool{}
	out := []monitorTargetRef{}
	isAdmin := plan.TriggeredBy == "system" || (plan.Auth.UserID != "" && h.monitorStore.UserIsPlatformAdmin(plan.Auth.UserID))
	allowed := func(cluster, instance string) bool {
		if isAdmin {
			return true
		}
		return plan.Auth.UserID != "" && h.monitorStore.UserCanUseTarget(plan.Auth.UserID, cluster, instance)
	}
	add := func(cluster, instance string) {
		cluster = strings.TrimSpace(cluster)
		instance = strings.TrimSpace(instance)
		if cluster == "" || instance == "" || !allowed(cluster, instance) {
			return
		}
		k := tunnelKey(cluster, instance)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, monitorTargetRef{Cluster: cluster, Instance: instance})
	}

	if len(plan.RetestItems) > 0 {
		for k := range plan.RetestItems {
			c, i, ok := strings.Cut(k, "/")
			if ok {
				add(c, i)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			return tunnelKey(out[i].Cluster, out[i].Instance) < tunnelKey(out[j].Cluster, out[j].Instance)
		})
		return out
	}

	switch plan.ScopeMode {
	case "targets":
		for _, t := range plan.Targets {
			add(t.Cluster, t.Instance)
		}
	case "tags":
		if len(plan.Tags) > 0 {
			if taggedTargets, err := h.monitorStore.ListMonitorTargetsByTags(ctx, plan.Tags); err == nil {
				for _, target := range taggedTargets {
					add(target.Cluster, target.Instance)
				}
			}
		}
	default: // all_online
		for _, t := range h.ListTargets() {
			add(t.Cluster, t.Instance)
		}
		// Include non-archived registered targets that have bound machines so offline gaps are visible too.
		if statuses, err := h.monitorStore.ListAgentStatus(); err == nil {
			for _, st := range statuses {
				if meaningfulInstanceTime(st.ArchivedAt) {
					continue
				}
				if st.Status == "online" || agentInstanceActive(st.Status, st.LastSeen, time.Now().UTC()) {
					add(st.Cluster, st.Instance)
				}
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return tunnelKey(out[i].Cluster, out[i].Instance) < tunnelKey(out[j].Cluster, out[j].Instance)
	})
	return out
}

func (h *GatewayHub) ExecuteMonitorRun(ctx context.Context, plan monitorRunPlan) (monitorRunRecord, []monitorRunItemRecord, error) {
	started := time.Now().UTC()
	runID := "run_" + agentserver.RandomHex(8)
	plan.Skills = normalizeSkillSlugs(plan.Skills)
	plan.Prompt = strings.TrimSpace(plan.Prompt)
	plan.Command = strings.TrimSpace(plan.Command)
	plan.Thresholds = normalizeMonitorThresholds(plan.Thresholds)

	if plan.TriggerKind == "" {
		plan.TriggerKind = "manual"
	}
	if plan.TriggeredBy == "" {
		plan.TriggeredBy = plan.Auth.UserID
		if plan.TriggeredBy == "" {
			plan.TriggeredBy = "system"
		}
	}

	// Resolve the selected Skills. Every selected package is synchronized to the
	// target Agent and executed through doagent. Legacy execution metadata is
	// retained for evidence only.
	var (
		selectedSkills   []platformSkillRecord
		drivenSkillSlugs []string
	)
	if len(plan.Skills) > 0 && plan.RetestItems == nil {
		lookupAuth := plan.Auth
		if lookupAuth.UserID == "" {
			lookupAuth.UserID = "system"
		}
		for _, slug := range plan.Skills {
			sk, err := h.monitorStore.GetPlatformSkill(ctx, lookupAuth, slug)
			if err != nil || !h.skillAllowedForMonitorPlan(ctx, sk, plan) {
				continue
			}
			manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
			if manifest != nil && len(manifest.UI.Inputs) == 1 && manifest.UI.Inputs[0].Type == "repository_version" && plan.Accepted == nil {
				return monitorRunRecord{}, nil, fmt.Errorf("仓库版本任务必须选择目标、仓库和分支后发起")
			}
			drivenSkillSlugs = append(drivenSkillSlugs, sk.Slug)
			selectedSkills = append(selectedSkills, sk)
		}
	}

	if plan.ScopeMode == monitorScopeSSHMachines && plan.RetestItems == nil {
		return h.executeSSHMachineMonitorRun(ctx, plan, selectedSkills, drivenSkillSlugs, started)
	}

	targets := h.resolveMonitorPlanTargets(ctx, plan)
	run := monitorRunRecord{
		ID:           runID,
		ScheduleID:   plan.ScheduleID,
		ScheduleName: plan.ScheduleName,
		TriggerKind:  plan.TriggerKind,
		TriggeredBy:  plan.TriggeredBy,
		Status:       "running",
		Skills:       drivenSkillSlugs,
		Prompt:       plan.Prompt,
		Command:      plan.Command,
		TotalTargets: len(targets),
		StartedAtMs:  started.UnixMilli(),
	}
	if err := h.monitorStore.CreateMonitorRun(ctx, run); err != nil {
		return run, nil, err
	}

	auditID, auditStartErr := h.monitorStore.StartAudit(AuditEvent{
		UserID:         plan.TriggeredBy,
		Action:         GatewayAction("monitor:run"),
		Session:        "monitor-" + runID,
		CommandSummary: fmt.Sprintf("run=%s trigger=%s targets=%d skills=%s has_prompt=%t has_cmd=%t", runID, plan.TriggerKind, len(targets), strings.Join(drivenSkillSlugs, ","), plan.Prompt != "", plan.Command != ""),
	}.withAuth(plan.Auth))
	if auditStartErr != nil {
		log.Printf("[gateway] monitor run audit start failed: run=%s err=%v", runID, auditStartErr)
		if plan.Accepted != nil {
			run.Status, run.Summary, run.FinishedAtMs = "failed", "审计不可用，未执行任务", time.Now().UnixMilli()
			_, persistErr := persistMonitorRunResultsAfterExecution(ctx, h.monitorStore, run, nil, nil, nil)
			if persistErr != nil {
				return run, nil, persistErr
			}
			return run, nil, auditStartErr
		}
	}
	if plan.Accepted != nil {
		plan.Accepted(run)
	}

	var (
		mu               sync.Mutex
		allItems         []monitorRunItemRecord
		allSnapshots     []monitorResourceSnapshot
		allSeries        []monitorSeriesBridgeEntry
		offlineCount     int
		executionFailure bool

		retestSkillSlugs = map[string]bool{}
	)

	hasCommand := plan.Command != ""
	hasPromptOnly := !hasCommand && plan.Prompt != "" && len(selectedSkills) == 0

	skillHasAnyAllowedTarget := make(map[string]bool, len(selectedSkills))
	for _, sk := range selectedSkills {
		for _, tgt := range targets {
			if allowed, err := h.monitorStore.SkillAllowedOnTarget(ctx, sk, tgt.Cluster, tgt.Instance); err == nil && allowed {
				skillHasAnyAllowedTarget[sk.Slug] = true
				break
			}
		}
	}

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, tgt := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(t monitorTargetRef) {
			defer wg.Done()
			defer func() { <-sem }()

			tStart := time.Now()
			var retestAssets []api.MonitorInspectAsset
			if plan.RetestItems != nil {
				retestAssets = plan.RetestItems[tunnelKey(t.Cluster, t.Instance)]
			}
			// A retest carries the asset rows of an older run. Only an explicit
			// Skill reference can be replayed.
			var (
				retestSkills []platformSkillRecord
				retestSkips  []monitorRetestSkip
			)
			if len(retestAssets) > 0 {
				retestSkills, retestSkips = h.resolveRetestSkills(ctx, plan.Auth, retestAssets)
				if len(retestSkills) > 0 {
					mu.Lock()
					for _, sk := range retestSkills {
						retestSkillSlugs[sk.Slug] = true
					}
					mu.Unlock()
				}
			}

			// Enforce SkillAllowedOnTarget on every (skill, target) pair before
			// any offline reporting, sync, or execution.
			targetSkills := make([]platformSkillRecord, 0, len(selectedSkills))
			var bindingErrors []monitorRunItemRecord
			makeBindingError := func(sk platformSkillRecord) monitorRunItemRecord {
				nowMs := time.Now().UnixMilli()
				item := newSkillRunItem(runID, t, sk, skillCollectorMethod(), tStart)
				item.FinishedAtMs = nowMs
				item.DurationMs = nowMs - tStart.UnixMilli()
				item.Status = "error"
				item.Reason = "skill_target_not_bound"
				item.Checks = []api.MonitorInspectCheck{{
					ID: "skill.binding", Name: sk.Name + " · 挂载范围校验", Category: sk.Category,
					Status: "critical", Value: "skill_target_not_bound",
					Detail: fmt.Sprintf("Skill %q 未挂载到目标 %s/%s，已拒绝执行", sk.Slug, t.Cluster, t.Instance),
				}}
				return item
			}
			for _, sk := range selectedSkills {
				allowed, err := h.monitorStore.SkillAllowedOnTarget(ctx, sk, t.Cluster, t.Instance)
				if err == nil && allowed {
					targetSkills = append(targetSkills, sk)
					continue
				}
				if plan.ScopeMode == "targets" || !skillHasAnyAllowedTarget[sk.Slug] {
					bindingErrors = append(bindingErrors, makeBindingError(sk))
				}
			}
			allowedRetestSkills := make([]platformSkillRecord, 0, len(retestSkills))
			for _, sk := range retestSkills {
				allowed, err := h.monitorStore.SkillAllowedOnTarget(ctx, sk, t.Cluster, t.Instance)
				if err == nil && allowed {
					allowedRetestSkills = append(allowedRetestSkills, sk)
					continue
				}
				bindingErrors = append(bindingErrors, makeBindingError(sk))
			}
			if len(bindingErrors) > 0 {
				mu.Lock()
				allItems = append(allItems, bindingErrors...)
				mu.Unlock()
			}
			if hasCommand && len(selectedSkills) > 0 && len(targetSkills) == 0 && plan.ScopeMode == "targets" {
				return
			}
			if len(allowedRetestSkills) == 0 && len(retestSkips) == 0 && len(targetSkills) == 0 && !hasCommand && !hasPromptOnly {
				return
			}

			// Offline Agent check — never silently skipped!
			agent := h.getAgent(t.Cluster, t.Instance)
			if agent == nil {
				nowMs := time.Now().UnixMilli()
				mu.Lock()
				offlineCount++
				appendOffline := func(assetID, assetName, assetKind, strategy, collectorMethod string) {
					allItems = append(allItems, monitorRunItemRecord{
						RunID:           runID,
						Cluster:         t.Cluster,
						Instance:        t.Instance,
						AssetID:         assetID,
						AssetName:       assetName,
						AssetKind:       assetKind,
						Strategy:        strategy,
						CollectorMethod: collectorMethod,
						Status:          "offline",
						Reason:          "target_offline",
						StartedAtMs:     tStart.UnixMilli(),
						FinishedAtMs:    nowMs,
						DurationMs:      nowMs - tStart.UnixMilli(),
						Checks: []api.MonitorInspectCheck{{
							ID: "agent.online", Name: "Agent 隧道连通性", Category: "availability",
							Status: "critical", Value: "离线", Threshold: "Agent 在线",
							Detail: fmt.Sprintf("目标 %s/%s 当前离线，无法下发巡检任务", t.Cluster, t.Instance),
						}},
					})
					if assetKind != "skill" || isMonitorHostSkillSnapshot(monitorResourceSnapshot{AssetKind: assetKind, AssetID: assetID, Strategy: strategy}) {
						allSnapshots = append(allSnapshots, monitorResourceSnapshot{
							Cluster: t.Cluster, Instance: t.Instance,
							AssetID: assetID, AssetName: assetName, AssetKind: assetKind,
							Strategy: strategy, CollectorMethod: collectorMethod,
							CollectedAtMs: nowMs, RunID: runID, Status: "offline",
						})
					}
				}
				if hasCommand {
					appendOffline("shell-command", "自定义命令巡检", "command", "command", "shell_command")
				}
				for _, sk := range targetSkills {
					appendOffline(sk.Slug, sk.Name, "skill", "skill:"+sk.Slug, skillCollectorMethod())
				}
				if hasPromptOnly {
					appendOffline("custom-prompt", "提示词巡检", "prompt", "custom_prompt", "agent_prompt")
				}
				for _, sk := range allowedRetestSkills {
					appendOffline(sk.Slug, sk.Name, "skill", "skill:"+sk.Slug, skillCollectorMethod())
				}
				for _, skip := range retestSkips {
					allItems = append(allItems, monitorRetestSkipItem(runID, t, skip, tStart))
				}
				mu.Unlock()
				return
			}
			targetSnapshot := agent.snapshot()

			if hasCommand {
				item := h.runCommandInspection(ctx, plan.Auth, t, runID, plan.Command, plan.Prompt, targetSkills)
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
			} else {
				// Every Skill is executed by doagent after the package is synced to
				// the target Agent. Gateway only selects the package and supplies
				// validated inputs.
				execAuth := plan.Auth
				if strings.TrimSpace(execAuth.UserID) == "" && strings.TrimSpace(plan.ScheduleCreatedBy) != "" {
					execAuth.UserID = strings.TrimSpace(plan.ScheduleCreatedBy)
				}
				for _, sk := range targetSkills {
					var item monitorRunItemRecord
					if incompatible := skillTargetModeIncompatibility(sk, targetSnapshot); incompatible != "" {
						mu.Lock()
						allItems = append(allItems, newTargetModeMismatchItem(runID, t, sk, skillCollectorMethod(), targetSnapshot, tStart))
						mu.Unlock()
						continue
					}
					runInputs := plan.Inputs
					if len(runInputs) == 0 && len(plan.RawInputs) > 0 && len(selectedSkills) == 1 {
						validatedEnv, _, errCode, errMsg, status := validatePluginRunInputs(
							ctx, resolvePluginInputCredentialValidator(h), execAuth, sk, plan.RawInputs, []monitorTargetRef{t}, false,
						)
						if status != 0 {
							nowMs := time.Now().UnixMilli()
							item = newSkillRunItem(runID, t, sk, skillCollectorMethod(), tStart)
							item.FinishedAtMs = nowMs
							item.DurationMs = nowMs - tStart.UnixMilli()
							item.Status = "error"
							item.Reason = errCode
							item.Checks = []api.MonitorInspectCheck{{
								ID: "plugin.inputs", Name: sk.Name + " · 参数校验", Category: sk.Category,
								Status: "critical", Value: errCode, Detail: errMsg,
							}}
							mu.Lock()
							allItems = append(allItems, item)
							mu.Unlock()
							continue
						}
						runInputs = validatedEnv
					}
					item = h.runAgentDrivenSkillInspection(ctx, execAuth, t, runID, sk, plan.Prompt, runInputs)
					mu.Lock()
					allItems = append(allItems, item)
					mu.Unlock()
				}
				if hasPromptOnly {
					item := h.runCustomPromptInspection(ctx, plan.Auth, t, runID, plan.Prompt, drivenSkillSlugs)
					mu.Lock()
					allItems = append(allItems, item)
					mu.Unlock()
				}
			}
			// Retest replay only runs a Skill that is explicitly recorded on the
			// prior item and currently allowed on this target.
			for _, sk := range allowedRetestSkills {
				var item monitorRunItemRecord
				if incompatible := skillTargetModeIncompatibility(sk, targetSnapshot); incompatible != "" {
					mu.Lock()
					allItems = append(allItems, newTargetModeMismatchItem(runID, t, sk, skillCollectorMethod(), targetSnapshot, tStart))
					mu.Unlock()
					continue
				}
				item = h.runAgentDrivenSkillInspection(ctx, plan.Auth, t, runID, sk, plan.Prompt, nil)
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
			}
			for _, skip := range retestSkips {
				item := monitorRetestSkipItem(runID, t, skip, tStart)
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
			}
		}(tgt)
	}
	wg.Wait()
	recordedSkillSlugs := append([]string(nil), drivenSkillSlugs...)
	for slug := range retestSkillSlugs {
		recordedSkillSlugs = append(recordedSkillSlugs, slug)
	}
	if len(recordedSkillSlugs) > 0 {
		h.monitorStore.RecordPlatformSkillRun(ctx, recordedSkillSlugs, time.Now().UnixMilli())
	}

	sort.Slice(allItems, func(i, j int) bool {
		ki := allItems[i].Cluster + "/" + allItems[i].Instance + "/" + allItems[i].AssetKind + "/" + allItems[i].AssetID
		kj := allItems[j].Cluster + "/" + allItems[j].Instance + "/" + allItems[j].AssetKind + "/" + allItems[j].AssetID
		return ki < kj
	})

	// Aggregate run statistics & terminal status.
	hasCritical := false
	hasWarning := false
	hasError := false
	executedItems := 0
	modeMismatchItems := 0
	executedTargets := make(map[string]struct{}, len(targets))
	for _, item := range allItems {
		switch {
		case item.Status == "offline":
			// Offline gaps are counted through offlineCount, not item execution.
		case item.Status == "skipped":
			if item.Reason == "target_mode_mismatch" {
				modeMismatchItems++
			}
		default:
			executedItems++
			executedTargets[tunnelKey(item.Cluster, item.Instance)] = struct{}{}
		}
		if item.Status == "error" {
			hasError = true
		}
		if monitorItemExecutionFailed(item) {
			executionFailure = true
		}
		for _, c := range item.Checks {
			if monitorCheckIsNonAlert(c) {
				continue
			}
			switch c.Status {
			case "pass":
				run.PassedChecks++
			case "warning":
				run.WarningChecks++
				hasWarning = true
			case "critical":
				run.FailedChecks++
				hasCritical = true
			default:
				run.SkippedChecks++
			}
		}
	}
	run.TotalAssets = len(allItems)
	run.OfflineTargets = offlineCount
	finished := time.Now().UTC()
	run.FinishedAtMs = finished.UnixMilli()
	run.DurationMs = finished.Sub(started).Milliseconds()

	switch {
	case len(targets) == 0:
		run.Status = "success"
		run.Summary = "当前范围无可执行的在线或已登记目标"
	case executionFailure:
		run.Status = "failed"
		run.Summary = fmt.Sprintf("巡检执行失败：离线 %d，通过 %d，告警 %d，严重 %d", offlineCount, run.PassedChecks, run.WarningChecks, run.FailedChecks)
	case offlineCount == len(targets):
		run.Status = "failed"
		run.Summary = fmt.Sprintf("全部 %d 个目标均离线", offlineCount)
	case offlineCount == 0 && run.TotalAssets == 0:
		// Online targets but not one executable item: nothing was inspected, so this
		// can never be the vacuous pass the default branch would print. The reason is
		// decided from the plan, not guessed from the empty result.
		run.Status = "failed"
		run.Summary = fmt.Sprintf("未执行任何巡检项：%s（覆盖 %d 个在线目标）", monitorEmptyRunReason(plan, selectedSkills), run.TotalTargets)
	case executedItems == 0:
		// Every online item was refused before execution (target mode mismatch, or a
		// mix of offline gaps and refused pairs): nothing was inspected, so this is a
		// failed run with a decidable reason rather than a pass built on zero checks.
		run.Status = "failed"
		run.Summary = fmt.Sprintf("未执行任何巡检项：%s（覆盖 %d 个在线目标）", monitorUnexecutedRunReason(offlineCount, modeMismatchItems, len(allItems)), len(targets)-offlineCount)
	case offlineCount > 0 || hasError:
		run.Status = "partial"
		run.Summary = fmt.Sprintf("部分完成：离线 %d，通过 %d，告警 %d，严重 %d", offlineCount, run.PassedChecks, run.WarningChecks, run.FailedChecks)
	case hasCritical:
		run.Status = "critical"
		run.Summary = fmt.Sprintf("发现 %d 项严重异常、%d 项告警，通过 %d 项", run.FailedChecks, run.WarningChecks, run.PassedChecks)
	case hasWarning:
		run.Status = "warning"
		run.Summary = fmt.Sprintf("发现 %d 项告警，通过 %d 项", run.WarningChecks, run.PassedChecks)
	default:
		run.Status = "success"
		run.Summary = monitorRunSuccessSummary(run.PassedChecks, len(executedTargets), run.TotalTargets)
	}

	// Stage 2: run-level batch AI synthesis after Stage-1 deterministic collection.
	// Skips pure-prompt runs (already AI-driven) and retests; degrades honestly when unavailable.
	if executedItems > 0 && !hasPromptOnly && run.TriggerKind != "retest" {
		run.AIAnalysis = runBatchMonitorAIAnalysis(ctx, h, plan, run, allItems, executedTargets)
	}

	var prevScheduleStatus string
	if strings.TrimSpace(run.ScheduleID) != "" {
		if sched, err := h.monitorStore.GetMonitorSchedule(ctx, run.ScheduleID); err == nil {
			prevScheduleStatus = sched.LastStatus
		}
	}

	written, err := persistMonitorRunResultsAfterExecution(ctx, h.monitorStore, run, allItems, allSnapshots, allSeries)
	if err != nil {
		if auditID > 0 {
			_ = h.monitorStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "monitor_persist_failed"})
		}
		return run, allItems, err
	}
	run.MetricsWritten = written
	emitScheduleRecoveryIfNeeded(ctx, h, prevScheduleStatus, run)
	// Retention runs after the payload is durable: a scan never races the run it
	// just stored. It is throttled, so the common path costs one atomic read.
	h.maybePruneMonitorRetention()
	if auditID > 0 {
		_ = h.monitorStore.FinishAudit(auditID, monitorRunAuditFinish(run, fmt.Sprintf("run=%s status=%s assets=%d written=%d", run.ID, run.Status, run.TotalAssets, written)))
	}
	return run, allItems, nil
}

func monitorItemExecutionFailed(item monitorRunItemRecord) bool {
	if item.Status == "error" {
		return true
	}
	switch item.Reason {
	case "command_failed", "prompt_failed", "skill_execution_failed", "skill_sync_failed", "ssh_skill_script_failed":
		return true
	default:
		return false
	}
}

func monitorRunAuditFinish(run monitorRunRecord, summary string) AuditFinish {
	finish := AuditFinish{Status: "success", CommandSummary: summary}
	if run.Status == "failed" || run.Status == "partial" {
		finish.Status = "error"
		finish.Error = "monitor_run_failed"
	}
	return finish
}

func monitorRunSuccessSummary(passedChecks, coveredTargets, totalTargets int) string {
	if coveredTargets == 0 {
		coveredTargets = totalTargets
	}
	if coveredTargets < totalTargets {
		return fmt.Sprintf("全部 %d 项巡检通过，覆盖 %d/%d 个目标（其余目标受 Skill 适用范围或模式过滤）", passedChecks, coveredTargets, totalTargets)
	}
	return fmt.Sprintf("全部 %d 项巡检通过，覆盖 %d 个目标", passedChecks, totalTargets)
}

// monitorEmptyRunReason names why a run with online targets produced no item, so the
// failed summary carries a decidable cause instead of a generic apology.
func monitorEmptyRunReason(plan monitorRunPlan, selectedSkills []platformSkillRecord) string {
	if len(plan.Skills) > 0 && len(selectedSkills) == 0 {
		return fmt.Sprintf("请求的 Skill %s 未解析到可执行包", strings.Join(plan.Skills, "、"))
	}
	if len(plan.Skills) == 0 && plan.Prompt == "" && plan.Command == "" && plan.RetestItems == nil {
		return "请求未指定任何可执行的 Skill、提示词或命令"
	}
	return "目标无适用资产"
}

// monitorUnexecutedRunReason names why a run whose items were all refused or
// offline produced zero executed inspections, so the failed summary carries
// the composition of the gap instead of a generic apology.
func monitorUnexecutedRunReason(offlineCount, modeMismatchItems, totalItems int) string {
	var parts []string
	if offlineCount > 0 {
		parts = append(parts, fmt.Sprintf("目标离线 %d 个", offlineCount))
	}
	if modeMismatchItems > 0 {
		parts = append(parts, fmt.Sprintf("目标运行模式与 Skill 声明的 target_modes 不匹配跳过 %d 项", modeMismatchItems))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("全部 %d 项巡检均未执行", totalItems)
	}
	return strings.Join(parts, "，")
}

// Use the metadata selected under the execution lease. A later registry read
// could give a different revision from the one that produced this artifact.
func (h *GatewayHub) runMonitorTool(ctx context.Context, item *monitorRunItemRecord, tool string, args map[string]any, skillSource string) (string, error) {
	return h.client.runInternalToolCall(ctx, item.Cluster, item.Instance, tool, args, skillSource, func(use executionManifestAudit) {
		if use.warning != "" {
			item.Evidence["manifest_warning"] = use.warning
			return
		}
		item.Evidence["manifest_revision"] = use.revision
		item.Evidence["resource_refs"] = use.refs
	})
}

func monitorScriptSource(sk platformSkillRecord, path string) string {
	for _, file := range sk.Files {
		if file.Path == path {
			return file.Content
		}
	}
	return ""
}

func failedMonitorPrompt(item monitorRunItemRecord, err error) monitorRunItemRecord {
	item.Status, item.Reason = "critical", "prompt_failed"
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = item.FinishedAtMs - item.StartedAtMs
	item.Checks = []api.MonitorInspectCheck{{ID: "prompt.execute", Name: item.AssetName, Status: "critical", Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240)}}
	return item
}

// runCommandInspection executes an arbitrary shell command on the target Agent via
// the audited doops_shell tool and parses stdout into JSON / Markdown+JSON / text artifacts.
func (h *GatewayHub) runCommandInspection(
	ctx context.Context,
	auth TokenAuth,
	target monitorTargetRef,
	runID string,
	command string,
	prompt string,
	attachedSkills []platformSkillRecord,
) monitorRunItemRecord {
	started := time.Now()
	assetID := "shell-command"
	assetName := "命令巡检"
	assetKind := "command"
	strategy := "command"
	evidence := map[string]any{
		"command": agentserver.TrimTail(agentserver.SanitizeSecretText(command), 1024),
	}
	if prompt != "" {
		evidence["prompt"] = agentserver.TrimTail(agentserver.SanitizeSecretText(prompt), 1024)
		assetName = agentserver.TruncateUTF8Head(strings.Split(prompt, "\n")[0], 48)
	}
	if len(attachedSkills) > 0 {
		slugs := make([]string, 0, len(attachedSkills))
		for _, sk := range attachedSkills {
			if allowed, err := h.monitorStore.SkillAllowedOnTarget(ctx, sk, target.Cluster, target.Instance); err != nil || !allowed {
				continue
			}
			_ = h.syncOneSkillToAgent(ctx, auth, target, sk)
			slugs = append(slugs, sk.Slug)
		}
		evidence["skills"] = slugs
		evidence["skill_slug"] = attachedSkills[0].Slug
		assetID = attachedSkills[0].Slug
		if prompt == "" {
			assetName = attachedSkills[0].Name
		}
		assetKind = "skill"
		strategy = "skill:" + attachedSkills[0].Slug
	}

	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         target.Cluster,
		Instance:        target.Instance,
		AssetID:         assetID,
		AssetName:       assetName,
		AssetKind:       assetKind,
		Strategy:        strategy,
		CollectorMethod: "shell_command",
		StartedAtMs:     started.UnixMilli(),
		Evidence:        evidence,
	}

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 90*time.Second)
	defer cancel()
	rawOut, err := h.runMonitorTool(callCtx, &item, "doops_shell", map[string]any{
		"session_id": "inspect-cmd-" + runID,
		"command":    command,
	}, "")
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()

	cleaned := stripShellCompletionSuffix(rawOut)
	parsed := extractInspectionArtifact(cleaned, assetName, "command")
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status

	if err != nil {
		cleanErr := agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240)
		item.Status = "critical"
		item.Reason = "command_failed"
		if item.ArtifactMarkdown == "" {
			item.ArtifactFormat = "markdown"
			item.ArtifactMarkdown = fmt.Sprintf("### 命令执行失败\n\n- **错误**：`%s`\n\n```text\n%s\n```", cleanErr, parsed.Raw)
		}
		item.Checks = []api.MonitorInspectCheck{{
			ID:       "command.exec",
			Name:     assetName,
			Category: "command",
			Status:   "critical",
			Value:    "执行失败",
			Detail:   cleanErr,
		}}
	}
	return item
}

// runAgentDrivenSkillInspection syncs a Skill to the target Agent's /root/.agent/skills/<slug>/
// directory and drives it through doops_agent_prompt.
// newSkillRunItem seeds the shared fields of one Skill execution item.
func newSkillRunItem(runID string, target monitorTargetRef, sk platformSkillRecord, collectorMethod string, started time.Time) monitorRunItemRecord {
	return monitorRunItemRecord{
		RunID:           runID,
		Cluster:         target.Cluster,
		Instance:        target.Instance,
		AssetID:         sk.Slug,
		AssetName:       sk.Name,
		AssetKind:       "skill",
		Strategy:        "skill:" + sk.Slug,
		CollectorMethod: collectorMethod,
		StartedAtMs:     started.UnixMilli(),
		Evidence: map[string]any{
			"skill_slug":  sk.Slug,
			"skill_scope": sk.Scope,
			"skill_sha":   sk.SHA256,
		},
	}
}

// markSkillSyncFailure records a fatal Skill-to-Agent sync error on the item.
func markSkillSyncFailure(item monitorRunItemRecord, target monitorTargetRef, sk platformSkillRecord, started time.Time, err error) monitorRunItemRecord {
	item.Status = "error"
	item.Reason = "skill_sync_failed"
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	cleanErr := agentserver.SanitizeSecretText(err.Error())
	item.ArtifactFormat = "markdown"
	item.ArtifactMarkdown = fmt.Sprintf("### Skill 同步失败 (`%s`)\n\n无法将 Skill 同步至目标 `%s/%s`：%s", sk.Slug, target.Cluster, target.Instance, cleanErr)
	item.Checks = []api.MonitorInspectCheck{{
		ID: "skill.sync", Name: sk.Name + " · 同步下发", Category: sk.Category,
		Status: "critical", Value: "同步失败",
		Detail: "无法将 Skill 同步至目标 Agent：" + cleanErr,
	}}
	return item
}

func (h *GatewayHub) runAgentDrivenSkillInspection(
	ctx context.Context,
	auth TokenAuth,
	target monitorTargetRef,
	runID string,
	sk platformSkillRecord,
	userPrompt string,
	inputs map[string]string,
) monitorRunItemRecord {
	started := time.Now()
	item := newSkillRunItem(runID, target, sk, "agent_skill", started)
	item.DispatchMode = skillExecModeAgent
	item.Evidence["dispatch_mode"] = skillExecModeAgent
	item.Evidence["exec_mode"] = sk.ExecMode
	if sk.Entrypoint != "" {
		item.Evidence["entrypoint"] = sk.Entrypoint
	}
	if userPrompt != "" {
		item.Evidence["prompt"] = agentserver.TrimTail(agentserver.SanitizeSecretText(userPrompt), 1024)
	}
	if evInputs := sanitizePluginInputsForEvidence(inputs); len(evInputs) > 0 {
		item.Evidence["inputs"] = evInputs
	}

	if err := h.syncOneSkillToAgent(ctx, auth, target, sk); err != nil {
		return markSkillSyncFailure(item, target, sk, started, err)
	}
	item.Evidence["synced"] = true

	promptInputs := make(map[string]string)
	catalogInputs, catalogCounts := h.resolveSkillCatalogInputs(ctx, sk, target)
	for key, value := range catalogInputs {
		promptInputs[key] = value
	}
	for key, count := range catalogCounts {
		if count > 0 {
			item.Evidence[key] = count
		}
	}
	for key, value := range inputs {
		promptInputs[key] = value
	}

	var (
		rawOut string
		err    error
	)
	if strings.TrimSpace(userPrompt) == "" && strings.TrimSpace(sk.Entrypoint) != "" && sk.ExecMode != skillExecModeAgent {
		// Deterministic Skill entrypoints are the collection stage of a monitor
		// run. They execute through the audited Agent shell after synchronization,
		// so an unavailable or slow model cannot prevent the basic inspection
		// artifact from being produced. Agent-mode Skills remain AI-driven.
		entrypoint, entryErr := agentserver.ValidateSkillRelPath(sk.Entrypoint)
		if entryErr != nil {
			err = entryErr
		} else {
			item.DispatchMode = skillExecModeScript
			item.Evidence["dispatch_mode"] = skillExecModeScript
			sessionID := "skill-inspect-" + runID + "-" + sk.Slug
			callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 90*time.Second)
			defer cancel()
			credEnvFiles, cleanupCreds, credErr := h.prepareSkillRuntimeOpaqueCredentials(callCtx, auth, sk, target, sessionID, inputs)
			if credErr != nil {
				err = credErr
			} else {
				defer cleanupCreds()
				credFiles := make(map[string]string, len(credEnvFiles))
				for envName, filePath := range credEnvFiles {
					key := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(envName)), "DOOPS_CRED_FILE_")
					if key != "" {
						credFiles[key] = filePath
					}
				}
				sysEnv := buildMonitorSkillSystemEnv(target, runID, inputs, catalogInputs)
				execRaw, execErr := h.runMonitorTool(callCtx, &item, agentserver.SkillExecInternalTool, map[string]any{
					"session_id":      sessionID,
					"skill":           sk.Slug,
					"script":          entrypoint,
					"timeout_seconds": 85,
					"cred_files":      credFiles,
					"system_env":      sysEnv,
				}, monitorScriptSource(sk, entrypoint))
				if execErr != nil && strings.Contains(execErr.Error(), "Unknown tool over WS: "+agentserver.SkillExecInternalTool) {
					// Transitional fallback for pre-v0.3.247 Agents that do not yet expose doops_skill_exec.
					item.Evidence["legacy_shell_fallback"] = true
					command := buildSkillEntrypointCommand(sk, entrypoint, target, runID, inputs, catalogInputs, credEnvFiles)
					rawOut, err = h.runMonitorTool(callCtx, &item, "doops_shell", map[string]any{
						"session_id": sessionID,
						"command":    command,
					}, monitorScriptSource(sk, entrypoint))
				} else if execErr != nil {
					err = execErr
				} else {
					var execResp agentserver.SkillExecResponse
					if unmarshalErr := json.Unmarshal([]byte(execRaw), &execResp); unmarshalErr != nil {
						rawOut = execRaw
					} else {
						item.Evidence["executor"] = agentserver.SkillExecInternalTool
						if execResp.RedactedSecretHits > 0 {
							item.Evidence["redacted_secret_hits"] = execResp.RedactedSecretHits
						}
						rawOut = execResp.Stdout
						if execResp.Truncated {
							err = fmt.Errorf("inspection_skill_output_truncated")
						} else if !execResp.OK {
							detail := strings.TrimSpace(execResp.Stderr)
							if detail == "" {
								detail = strings.TrimSpace(execResp.Stdout)
							}
							err = fmt.Errorf("skill script exited with code %d: %s", execResp.ExitCode, agentserver.TrimTail(agentserver.SanitizeSecretText(detail), 240))
						}
					}
				}
			}
		}
	} else {
		instruction := buildSkillPromptInstruction(&sk, userPrompt, promptInputs)

		callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 90*time.Second)
		defer cancel()
		rawOut, err = h.runMonitorTool(callCtx, &item, "doops_agent_prompt", map[string]any{
			"session_id":  "skill-inspect-" + runID + "-" + sk.Slug,
			"instruction": instruction,
			"operation":   "ask",
			"skill":       sk.Slug,
		}, sk.SkillMD)
	}
	if err != nil {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "critical"
		item.Reason = "skill_execution_failed"
		item.ArtifactFormat = "markdown"
		item.ArtifactMarkdown = fmt.Sprintf(
			"### Skill 执行失败\n\n- **Skill**：`%s`\n- **目标**：`%s/%s`\n- **错误**：`%s`",
			sk.Slug, target.Cluster, target.Instance, agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240),
		)
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.execute", Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: "doagent 执行失败",
			Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240),
		}}
		return item
	}

	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	cleanedOut, sidecarPayload := cleanSkillArtifactSidecars(sk, rawOut)
	cleanedOut, catalogSyncRawPayloads := cleanCatalogSyncSidecarsRaw(cleanedOut)
	parsed := extractInspectionArtifact(cleanedOut, sk.Name, sk.Category)
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	if version := inputs[repositoryVersionKey]; version != "" {
		bindVersionArtifact(&item, version, inputs[repositoryBranchKey])
	}
	ingestSkillArtifactSidecars(ctx, h.monitorStore, sk, target, runID, sidecarPayload, &item)
	ingestSkillCatalogOutputsRaw(ctx, h, auth, sk, target, runID, catalogSyncRawPayloads, &item)
	return item
}

var reservedSkillSystemEnvKeys = map[string]bool{
	"DOOPS_SKILL_DIR":       true,
	"DOOPS_SKILL_SLUG":      true,
	"DOOPS_TARGET_CLUSTER":  true,
	"DOOPS_TARGET_INSTANCE": true,
	"DOOPS_RUN_ID":          true,
}

func buildMonitorSkillSystemEnv(
	target monitorTargetRef,
	runID string,
	inputs map[string]string,
	catalogEnv ...map[string]string,
) map[string]string {
	out := map[string]string{
		"DOOPS_TARGET_CLUSTER":  strings.TrimSpace(target.Cluster),
		"DOOPS_TARGET_INSTANCE": strings.TrimSpace(target.Instance),
		"DOOPS_RUN_ID":          strings.TrimSpace(runID),
	}
	for _, env := range catalogEnv {
		for rawKey, val := range env {
			key := strings.ToUpper(strings.TrimSpace(rawKey))
			if strings.HasPrefix(key, "DOOPS_") && isSafeShellEnvKey(key) && !reservedSkillSystemEnvKeys[key] && !strings.HasPrefix(key, "DOOPS_CRED_FILE_") {
				out[key] = agentserver.RedactSecretText(val)
			}
		}
	}
	for key, val := range inputs {
		if pluginInputKeyPattern.MatchString(key) {
			out["DOOPS_INPUT_"+key] = agentserver.RedactSecretText(val)
		}
	}
	return out
}

func buildSkillEntrypointCommand(
	sk platformSkillRecord,
	entrypoint string,
	target monitorTargetRef,
	runID string,
	inputs map[string]string,
	catalogEnv ...map[string]string,
) string {
	parts := []string{
		`root="${DOOPS_AGENT_SKILLS_ROOT:-/root/.agent/skills}"`,
		`dir="$root"/` + agentserver.ShellQuote(sk.Slug),
		`export DOOPS_SKILL_DIR="$dir"`,
		"export DOOPS_SKILL_SLUG=" + agentserver.ShellQuote(sk.Slug),
		"export DOOPS_TARGET_CLUSTER=" + agentserver.ShellQuote(strings.TrimSpace(target.Cluster)),
		"export DOOPS_TARGET_INSTANCE=" + agentserver.ShellQuote(strings.TrimSpace(target.Instance)),
		"export DOOPS_RUN_ID=" + agentserver.ShellQuote(runID),
	}
	mergedCatalog := map[string]string{}
	for _, env := range catalogEnv {
		for rawKey, val := range env {
			key := strings.ToUpper(strings.TrimSpace(rawKey))
			if strings.HasPrefix(key, "DOOPS_") && isSafeShellEnvKey(key) && !reservedSkillSystemEnvKeys[key] {
				mergedCatalog[key] = val
			}
		}
	}
	if len(mergedCatalog) > 0 {
		catKeys := make([]string, 0, len(mergedCatalog))
		for key := range mergedCatalog {
			catKeys = append(catKeys, key)
		}
		sort.Strings(catKeys)
		for _, key := range catKeys {
			parts = append(parts, "export "+key+"="+agentserver.ShellQuote(agentserver.RedactSecretText(mergedCatalog[key])))
		}
	}
	keys := make([]string, 0, len(inputs))
	for key := range inputs {
		if pluginInputKeyPattern.MatchString(key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		parts = append(parts, "export DOOPS_INPUT_"+key+"="+agentserver.ShellQuote(agentserver.RedactSecretText(inputs[key])))
	}
	parts = append(parts,
		`cd "$dir"`,
		`exec sh "$dir"/`+agentserver.ShellQuote(entrypoint),
	)
	return strings.Join(parts, " && ")
}

func isSafeShellEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			if i == 0 && c >= '0' && c <= '9' {
				return false
			}
			continue
		}
		return false
	}
	return true
}

// runCustomPromptInspection runs a free-form natural-language inspection prompt
// through doops_agent_prompt and persists the resulting Markdown/JSON artifact.
func (h *GatewayHub) runCustomPromptInspection(
	ctx context.Context,
	auth TokenAuth,
	target monitorTargetRef,
	runID string,
	userPrompt string,
	skillSlugs []string,
) monitorRunItemRecord {
	started := time.Now()
	title := agentserver.TruncateUTF8Head(strings.Split(strings.TrimSpace(userPrompt), "\n")[0], 48)
	if title == "" {
		title = "提示词巡检"
	}
	evidence := map[string]any{
		"prompt": agentserver.TrimTail(agentserver.SanitizeSecretText(userPrompt), 1024),
	}
	if len(skillSlugs) > 0 {
		evidence["skills"] = skillSlugs
	}
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         target.Cluster,
		Instance:        target.Instance,
		AssetID:         "custom-prompt",
		AssetName:       title,
		AssetKind:       "prompt",
		Strategy:        "custom_prompt",
		CollectorMethod: "agent_prompt",
		StartedAtMs:     started.UnixMilli(),
		Evidence:        evidence,
	}

	instruction := buildSkillPromptInstruction(nil, userPrompt, nil)
	args := map[string]any{
		"session_id":  "prompt-inspect-" + runID,
		"instruction": instruction,
		"operation":   "ask",
	}
	if len(skillSlugs) > 0 {
		args["skill"] = skillSlugs[0]
	}

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 90*time.Second)
	defer cancel()
	rawOut, err := h.runMonitorTool(callCtx, &item, "doops_agent_prompt", args, "")
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()

	if err != nil {
		if err.Error() != "doagent_unavailable" {
			return failedMonitorPrompt(item, err)
		}
		cleanErr := agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240)
		item.Status = "skipped"
		item.Reason = "ai_unavailable"
		item.ArtifactFormat = "markdown"
		item.ArtifactMarkdown = fmt.Sprintf(
			"### 提示词巡检暂未执行（待配置大模型凭据）\n\n- **目标**：`%s/%s`\n- **提示词**：%s\n- **原因**：`%s`\n\n> 为目标绑定 `modelProvider` 凭据即可自动让 Agent 按提示词执行命令并返回 Markdown+JSON 产物。",
			target.Cluster, target.Instance, agentserver.SanitizeSecretText(title), cleanErr,
		)
		item.Checks = []api.MonitorInspectCheck{{
			ID: "prompt.execute", Name: title, Category: "prompt",
			Status: "skipped", Value: "待配置大模型",
			Detail: "未能驱动提示词巡检：" + cleanErr,
		}}
		return item
	}

	parsed := extractInspectionArtifact(rawOut, title, "prompt")
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	return item
}

// skillSlugForRetest resolves the Skill package recorded on a prior run.
func skillSlugForRetest(strategy string) (string, bool) {
	s := strings.TrimSpace(strategy)
	if rest, ok := strings.CutPrefix(s, "skill:"); ok {
		return rest, rest != ""
	}
	return "", false
}

// skillCollectorMethod reports how a Skill item will be executed.
func skillCollectorMethod() string {
	return "agent_skill"
}

// skillTargetModes decodes the Skill package's declared target modes from its
// validated plugin.yaml projection. A missing or invalid manifest declares no
// restriction, matching the console resolver semantics.
func skillTargetModes(sk platformSkillRecord) []string {
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	if manifest == nil {
		return nil
	}
	return manifest.Capabilities.TargetModes
}

// skillTargetModeIncompatibility reports the certain dispatch-level mismatch
// between a Skill's declared target_modes and the target's reported runtime
// mode: an empty declaration is unrestricted, an unknown target mode cannot be
// proven incompatible (fail open), and only a reported mode outside the
// declared set is refused before execution. Deliberately this does not gate
// on kubernetes_available: the Kubernetes inspection contract treats an
// unreachable API as a check finding of the target, not as a missing runtime
// capability, unlike the model-facing mcp_doops_k8s_read tool surface.
func skillTargetModeIncompatibility(sk platformSkillRecord, target GatewayTarget) string {
	declared := skillTargetModes(sk)
	if len(declared) == 0 {
		return ""
	}
	mode := strings.ToLower(strings.TrimSpace(target.Mode))
	if mode == "" {
		return ""
	}
	for _, allowed := range declared {
		if allowed == mode {
			return ""
		}
	}
	return fmt.Sprintf("目标运行模式 %s 不在 Skill 声明的 target_modes（%s）内",
		mode, strings.Join(declared, "/"))
}

// newTargetModeMismatchItem records the refused dispatch as a skipped item
// with a decidable reason. Skipped items never count as inspection evidence,
// so a run whose items were all skipped still fails closed in aggregation.
func newTargetModeMismatchItem(runID string, target monitorTargetRef, sk platformSkillRecord, collectorMethod string, snapshot GatewayTarget, started time.Time) monitorRunItemRecord {
	nowMs := time.Now().UnixMilli()
	item := newSkillRunItem(runID, target, sk, collectorMethod, started)
	item.Status = "skipped"
	item.Reason = "target_mode_mismatch"
	item.FinishedAtMs = nowMs
	item.DurationMs = nowMs - started.UnixMilli()
	declared := skillTargetModes(sk)
	mode := strings.ToLower(strings.TrimSpace(snapshot.Mode))
	item.Evidence["target_mode"] = mode
	item.Evidence["skill_target_modes"] = declared
	item.Checks = []api.MonitorInspectCheck{{
		ID: "skill.target_mode", Name: sk.Name + " · 目标形态", Category: sk.Category,
		Status: "skipped", Value: mode,
		Detail: fmt.Sprintf("目标运行模式 %s 不在 Skill 声明的 target_modes（%s）内，未执行巡检",
			mode, strings.Join(declared, "/")),
	}}
	return item
}

// monitorRetestSkip records a retest asset that cannot be replayed through a
// Skill package, together with the reason reported to the operator.
type monitorRetestSkip struct {
	Asset  api.MonitorInspectAsset
	Reason string // skill_reference_invalid | skill_unavailable
}

// resolveRetestSkills maps the asset rows of a previous run onto their Skill
// packages. An item without an explicit Skill reference cannot be replayed.
func (h *GatewayHub) resolveRetestSkills(ctx context.Context, auth TokenAuth, assets []api.MonitorInspectAsset) ([]platformSkillRecord, []monitorRetestSkip) {
	if len(assets) == 0 {
		return nil, nil
	}
	lookupAuth := auth
	if lookupAuth.UserID == "" {
		lookupAuth.UserID = "system"
	}
	skills := make([]platformSkillRecord, 0, len(assets))
	skips := make([]monitorRetestSkip, 0)
	seen := map[string]bool{}
	for _, a := range assets {
		slug, ok := skillSlugForRetest(a.Strategy)
		if !ok {
			skips = append(skips, monitorRetestSkip{Asset: a, Reason: "skill_reference_invalid"})
			continue
		}
		if seen[slug] {
			continue
		}
		sk, err := h.monitorStore.GetPlatformSkill(ctx, lookupAuth, slug)
		if err != nil || !sk.Enabled {
			skips = append(skips, monitorRetestSkip{Asset: a, Reason: "skill_unavailable"})
			continue
		}
		seen[slug] = true
		skills = append(skills, sk)
	}
	return skills, skips
}

// monitorRetestSkipItem renders an explicit skipped item so a retest never
// silently drops an asset the platform can no longer inspect.
func monitorRetestSkipItem(runID string, t monitorTargetRef, skip monitorRetestSkip, started time.Time) monitorRunItemRecord {
	nowMs := time.Now().UnixMilli()
	detail := "该巡检项没有有效的 Skill 引用，无法重测；请通过 skills 参数指定巡检 Skill"
	if skip.Reason == "skill_unavailable" {
		detail = "该资产对应的 Skill 包不存在或已停用，无法按 Skill 包重测；请在技能库中启用后再重试"
	}
	return monitorRunItemRecord{
		RunID:           runID,
		Cluster:         t.Cluster,
		Instance:        t.Instance,
		AssetID:         skip.Asset.AssetID,
		AssetName:       skip.Asset.AssetName,
		AssetKind:       skip.Asset.AssetKind,
		Strategy:        skip.Asset.Strategy,
		CollectorMethod: "skill_retest",
		Status:          "skipped",
		Reason:          skip.Reason,
		StartedAtMs:     started.UnixMilli(),
		FinishedAtMs:    nowMs,
		DurationMs:      nowMs - started.UnixMilli(),
		Checks: []api.MonitorInspectCheck{{
			ID: "skill.dispatch", Name: "巡检能力来源", Category: "capability",
			Status: "warning", Detail: detail,
		}},
	}
}
