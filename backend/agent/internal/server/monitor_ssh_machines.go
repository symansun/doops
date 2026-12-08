package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/api"
)

const (
	monitorScopeSSHMachines  = "ssh_machines"
	maxMonitorSSHMachines    = 200
	monitorSSHMachineWorkers = 6
	maxSSHScriptEncodedBytes = 28 * 1024
	monitorSSHInspectTimeout = 90 * time.Second
)

func normalizeMonitorMachineIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxMonitorSSHMachines {
		return nil, fmt.Errorf("too_many_machine_ids")
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !safeMachineID(id) {
			return nil, fmt.Errorf("invalid_machine_id")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *GatewayStore) loadMonitorScheduleMachines(ctx context.Context, schedules []monitorScheduleRecord) {
	if len(schedules) == 0 || !s.tableExists(ctx, "monitor_schedule_machines") {
		return
	}
	idxByID := make(map[string]int, len(schedules))
	placeholders := make([]string, 0, len(schedules))
	args := make([]any, 0, len(schedules))
	for i := range schedules {
		idxByID[schedules[i].ID] = i
		placeholders = append(placeholders, "?")
		args = append(args, schedules[i].ID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT schedule_id, asset_id FROM monitor_schedule_machines WHERE schedule_id IN (`+strings.Join(placeholders, ",")+`) ORDER BY asset_id ASC`,
		args...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var schedID, assetID string
		if rows.Scan(&schedID, &assetID) == nil {
			if idx, ok := idxByID[schedID]; ok {
				schedules[idx].MachineIDs = append(schedules[idx].MachineIDs, assetID)
			}
		}
	}
}

func (s *GatewayStore) saveMonitorScheduleMachines(ctx context.Context, scheduleID string, machineIDs []string) error {
	if !s.tableExists(ctx, "monitor_schedule_machines") {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_schedule_machines WHERE schedule_id=?`, scheduleID); err != nil {
		return err
	}
	for _, id := range machineIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_schedule_machines(schedule_id, asset_id) VALUES(?, ?)`, scheduleID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type resolvedMonitorSSHMachine struct {
	AssetID string
	Found   bool
	Machine inventoryMachine
}

func (h *GatewayHub) resolveMonitorSSHMachines(ctx context.Context, plan monitorRunPlan) ([]resolvedMonitorSSHMachine, TokenAuth) {
	if h.store == nil {
		return nil, TokenAuth{}
	}
	execAuth := plan.Auth
	if strings.TrimSpace(execAuth.UserID) == "" && strings.TrimSpace(plan.ScheduleCreatedBy) != "" {
		execAuth.UserID = strings.TrimSpace(plan.ScheduleCreatedBy)
	}
	actorID := strings.TrimSpace(execAuth.UserID)
	isAdmin := actorID != "" && h.store.UserIsPlatformAdmin(actorID)
	if actorID == "" && plan.TriggeredBy == "system" {
		isAdmin = true
	}

	targetFilter := map[string]bool{}
	for _, t := range plan.Targets {
		if strings.TrimSpace(t.Cluster) != "" && strings.TrimSpace(t.Instance) != "" {
			targetFilter[tunnelKey(t.Cluster, t.Instance)] = true
		}
	}
	allowedMachine := func(m inventoryMachine) bool {
		if len(targetFilter) > 0 && !targetFilter[tunnelKey(m.Cluster, m.Instance)] {
			return false
		}
		if isAdmin {
			return true
		}
		if actorID == "" || strings.TrimSpace(m.Cluster) == "" || strings.TrimSpace(m.Instance) == "" {
			return false
		}
		return h.store.UserCanUseTarget(actorID, m.Cluster, m.Instance)
	}

	if !h.store.tableExists(ctx, "inventory_machines") {
		return nil, execAuth
	}
	hasManagedTable := h.store.tableExists(ctx, "inventory_machine_credentials")
	hasLegacyTable := h.store.tableExists(ctx, "inventory_machine_login_accounts")
	hasTagsTable := len(plan.Tags) > 0 && h.store.tableExists(ctx, "inventory_machine_tags")

	tx, err := h.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, execAuth
	}
	defer tx.Rollback()

	// Explicit machine IDs mode: preserve exact requested set (subject to tenant visibility).
	if len(plan.MachineIDs) > 0 {
		loaded := make([]inventoryMachine, 0, len(plan.MachineIDs))
		idxByID := make(map[string]int, len(plan.MachineIDs))
		for _, id := range plan.MachineIDs {
			m, mErr := getInventoryMachine(tx, id)
			if mErr == nil {
				idxByID[id] = len(loaded)
				loaded = append(loaded, m)
			}
		}
		populateMachineSSHCredentials(tx, loaded)
		out := make([]resolvedMonitorSSHMachine, 0, len(plan.MachineIDs))
		for _, id := range plan.MachineIDs {
			idx, ok := idxByID[id]
			if !ok {
				if isAdmin {
					out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: false})
				}
				continue
			}
			m := loaded[idx]
			if !allowedMachine(m) {
				continue
			}
			out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: true, Machine: m})
		}
		return out, execAuth
	}

	// Dynamic discovery mode: all machines with active managed SSH credential (or legacy login),
	// optionally narrowed by plan.Tags and/or plan.Targets.
	if !hasManagedTable && !hasLegacyTable {
		return nil, execAuth
	}

	conds := []string{}
	args := []any{}
	if hasManagedTable && hasLegacyTable {
		conds = append(conds, `(EXISTS (SELECT 1 FROM inventory_machine_credentials mc JOIN credentials c ON c.id=mc.credential_id WHERE mc.asset_id=m.asset_id AND c.state='active' AND c.scope<>?) OR EXISTS (SELECT 1 FROM inventory_machine_login_accounts la WHERE la.asset_id=m.asset_id))`)
		args = append(args, machineVaultScope)
	} else if hasManagedTable {
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_credentials mc JOIN credentials c ON c.id=mc.credential_id WHERE mc.asset_id=m.asset_id AND c.state='active' AND c.scope<>?)`)
		args = append(args, machineVaultScope)
	} else {
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_login_accounts la WHERE la.asset_id=m.asset_id)`)
	}

	if hasTagsTable {
		tagPlaceholders := make([]string, 0, len(plan.Tags))
		for _, tag := range plan.Tags {
			tagPlaceholders = append(tagPlaceholders, "?")
			args = append(args, strings.ToLower(strings.TrimSpace(tag)))
		}
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_tags mt WHERE mt.asset_id=m.asset_id AND mt.tag IN (`+strings.Join(tagPlaceholders, ",")+`))`)
	}

	query := `SELECT m.asset_id FROM inventory_machines m WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY m.asset_id ASC LIMIT ?`
	args = append(args, maxMonitorSSHMachines)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, execAuth
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, execAuth
	}
	loaded := make([]inventoryMachine, 0, len(ids))
	for _, id := range ids {
		if m, mErr := getInventoryMachine(tx, id); mErr == nil {
			loaded = append(loaded, m)
		}
	}
	populateMachineSSHCredentials(tx, loaded)
	out := make([]resolvedMonitorSSHMachine, 0, len(loaded))
	for _, m := range loaded {
		if !allowedMachine(m) {
			continue
		}
		out = append(out, resolvedMonitorSSHMachine{AssetID: m.AssetID, Found: true, Machine: m})
	}
	return out, execAuth
}

func (h *GatewayHub) resolveSSHMachineRelayTargets(ctx context.Context, plan monitorRunPlan) []monitorTargetRef {
	machines, _ := h.resolveMonitorSSHMachines(ctx, plan)
	seen := map[string]bool{}
	out := make([]monitorTargetRef, 0)
	for _, item := range machines {
		if !item.Found {
			continue
		}
		c := strings.TrimSpace(item.Machine.Cluster)
		inst := strings.TrimSpace(item.Machine.Instance)
		if c == "" || inst == "" {
			continue
		}
		k := tunnelKey(c, inst)
		if !seen[k] {
			seen[k] = true
			out = append(out, monitorTargetRef{Cluster: c, Instance: inst})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return tunnelKey(out[i].Cluster, out[i].Instance) < tunnelKey(out[j].Cluster, out[j].Instance)
	})
	return out
}

func encodeSSHScriptCommand(scriptContent string, m inventoryMachine, runID string, inputs map[string]string) (string, error) {
	var gzBuf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := gz.Write([]byte(scriptContent)); err != nil {
		_ = gz.Close()
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	encoded := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	if len(encoded) > maxSSHScriptEncodedBytes {
		return "", fmt.Errorf("ssh_script_too_large")
	}

	envParts := []string{
		"export DOOPS_TARGET_CLUSTER=" + shellSingleQuote(strings.TrimSpace(m.Cluster)),
		"export DOOPS_TARGET_INSTANCE=" + shellSingleQuote(strings.TrimSpace(m.Instance)),
		"export DOOPS_RUN_ID=" + shellSingleQuote(runID),
		"export DOOPS_MACHINE_ID=" + shellSingleQuote(m.AssetID),
		"export DOOPS_MACHINE_NAME=" + shellSingleQuote(m.Name),
	}
	if len(inputs) > 0 {
		keys := make([]string, 0, len(inputs))
		for k := range inputs {
			if pluginInputKeyPattern.MatchString(k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			envParts = append(envParts, "export DOOPS_INPUT_"+k+"="+shellSingleQuote(sanitizeSecretText(inputs[k])))
		}
	}
	return strings.Join(envParts, "; ") + "; printf '%s' '" + encoded + "' | base64 -d | gzip -dc | sh", nil
}

func sshMachineAssetID(machineID, suffix string, multi bool) string {
	if !multi || suffix == "" {
		return machineID
	}
	combined := machineID + ":" + suffix
	if len(combined) > 128 {
		return combined[:128]
	}
	return combined
}

func sshMachineAssetKind(kind string) string {
	switch strings.TrimSpace(kind) {
	case "physical":
		return "physical"
	default:
		return "vm"
	}
}

func sshMachineDisplayName(m inventoryMachine, label string) string {
	base := strings.TrimSpace(m.Name)
	if base == "" {
		base = m.AssetID
	}
	if addr := strings.TrimSpace(m.Address); addr != "" && !strings.Contains(base, addr) {
		base = fmt.Sprintf("%s (%s)", base, addr)
	}
	if label != "" {
		return base + " · " + label
	}
	return base
}

func (h *GatewayHub) executeSSHMachineMonitorRun(
	ctx context.Context,
	plan monitorRunPlan,
	selectedSkills []platformSkillRecord,
	drivenSkillSlugs []string,
	started time.Time,
) (monitorRunRecord, []monitorRunItemRecord, error) {
	if h.store == nil {
		return monitorRunRecord{}, nil, errSQLStoreRequired
	}
	runID := "run_" + randomHex(8)
	machines, execAuth := h.resolveMonitorSSHMachines(ctx, plan)
	hasCommand := plan.Command != ""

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
		TotalTargets: len(machines),
		StartedAtMs:  started.UnixMilli(),
	}
	if err := h.store.CreateMonitorRun(ctx, run); err != nil {
		return run, nil, err
	}

	auditID, auditStartErr := h.store.StartAudit(AuditEvent{
		UserID:         plan.TriggeredBy,
		Action:         GatewayAction("monitor:run"),
		Session:        "monitor-" + runID,
		CommandSummary: fmt.Sprintf("run=%s trigger=%s mode=ssh_machines machines=%d skills=%s has_cmd=%t", runID, plan.TriggerKind, len(machines), strings.Join(drivenSkillSlugs, ","), hasCommand),
	}.withAuth(plan.Auth))
	if auditStartErr != nil {
		log.Printf("[gateway] ssh monitor run audit start failed: run=%s err=%v", runID, auditStartErr)
	}

	var (
		mu           sync.Mutex
		allItems     []monitorRunItemRecord
		allSnapshots []monitorResourceSnapshot
		allSeries    []monitorSeriesBridgeEntry
		offlineCount int
	)

	multiItemPerHost := !hasCommand && len(selectedSkills) > 1
	sem := make(chan struct{}, monitorSSHMachineWorkers)
	var wg sync.WaitGroup

	for _, rm := range machines {
		wg.Add(1)
		sem <- struct{}{}
		go func(entry resolvedMonitorSSHMachine) {
			defer wg.Done()
			defer func() { <-sem }()

			mStart := time.Now()
			m := entry.Machine
			assetKind := sshMachineAssetKind(m.Kind)

			appendErrorItem := func(assetID, assetName, strategy, collector, status, reason, checkID, checkName, checkCat, detail string) {
				nowMs := time.Now().UnixMilli()
				item := monitorRunItemRecord{
					RunID:           runID,
					Cluster:         strings.TrimSpace(m.Cluster),
					Instance:        strings.TrimSpace(m.Instance),
					AssetID:         assetID,
					AssetName:       assetName,
					AssetKind:       assetKind,
					Strategy:        strategy,
					CollectorMethod: collector,
					Status:          status,
					Reason:          reason,
					StartedAtMs:     mStart.UnixMilli(),
					FinishedAtMs:    nowMs,
					DurationMs:      nowMs - mStart.UnixMilli(),
					Evidence: map[string]any{
						"machine_asset_id": entry.AssetID,
						"machine_name":     m.Name,
						"machine_address":  strings.TrimSpace(m.Address),
					},
					Checks: []api.MonitorInspectCheck{{
						ID: checkID, Name: checkName, Category: checkCat,
						Status: "critical", Value: reason, Detail: detail,
					}},
				}
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
			}

			if !entry.Found {
				appendErrorItem(entry.AssetID, entry.AssetID, "ssh_machine", "ssh_skill_script",
					"error", "machine_not_found", "machine.exists", "机器台账核对", "availability",
					fmt.Sprintf("台账中未找到机器 %s", entry.AssetID))
				return
			}
			if strings.TrimSpace(m.Address) == "" {
				appendErrorItem(m.AssetID, sshMachineDisplayName(m, ""), "ssh_machine", "ssh_skill_script",
					"error", "machine_address_missing", "machine.address", "管理地址核对", "availability",
					fmt.Sprintf("机器 %s 尚未登记管理地址，无法发起受管 SSH 巡检", m.Name))
				return
			}
			if strings.TrimSpace(m.Cluster) == "" || strings.TrimSpace(m.Instance) == "" {
				appendErrorItem(m.AssetID, sshMachineDisplayName(m, ""), "ssh_machine", "ssh_skill_script",
					"error", "target_not_bound", "machine.relay", "中转 Agent 绑定核对", "availability",
					fmt.Sprintf("机器 %s 尚未绑定中转 Agent 目标，请先在机器台账绑定执行目标与受管 SSH 凭据", m.Name))
				return
			}
			if h.getAgent(m.Cluster, m.Instance) == nil {
				mu.Lock()
				offlineCount++
				mu.Unlock()
				appendErrorItem(m.AssetID, sshMachineDisplayName(m, ""), "ssh_machine", "ssh_skill_script",
					"offline", "target_offline", "agent.online", "中转 Agent 隧道连通性", "availability",
					fmt.Sprintf("中转目标 %s/%s 当前离线，无法经受管 SSH 巡检主机 %s", m.Cluster, m.Instance, m.Name))
				return
			}

			if hasCommand {
				item := h.runSSHMachineCommandInspection(ctx, execAuth, m, runID, plan.Command, plan.Prompt)
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
				return
			}

			for _, sk := range selectedSkills {
				allowed, err := h.store.SkillAllowedOnTarget(ctx, sk, m.Cluster, m.Instance)
				if err != nil || !allowed {
					appendErrorItem(
						sshMachineAssetID(m.AssetID, sk.Slug, multiItemPerHost),
						sshMachineDisplayName(m, sk.Name),
						"skill:"+sk.Slug, "ssh_skill_script",
						"error", "skill_target_not_bound", "skill.binding", sk.Name+" · 挂载范围校验", sk.Category,
						fmt.Sprintf("Skill %q 未挂载到中转目标 %s/%s，已拒绝执行", sk.Slug, m.Cluster, m.Instance),
					)
					continue
				}
				runInputs := plan.Inputs
				if len(runInputs) == 0 && len(plan.RawInputs) > 0 && len(selectedSkills) == 1 {
					validatedEnv, _, errCode, errMsg, status := validatePluginRunInputs(
						ctx, h.store, execAuth, sk, plan.RawInputs,
						[]monitorTargetRef{{Cluster: m.Cluster, Instance: m.Instance}}, false,
					)
					if status != 0 {
						appendErrorItem(
							sshMachineAssetID(m.AssetID, sk.Slug, multiItemPerHost),
							sshMachineDisplayName(m, sk.Name),
							"skill:"+sk.Slug, "ssh_skill_script",
							"error", errCode, "plugin.inputs", sk.Name+" · 参数校验", sk.Category, errMsg,
						)
						continue
					}
					runInputs = validatedEnv
				}
				item := h.runSSHMachineSkillInspection(ctx, execAuth, m, runID, sk, multiItemPerHost, runInputs)
				mu.Lock()
				allItems = append(allItems, item)
				mu.Unlock()
			}
		}(rm)
	}
	wg.Wait()

	if len(drivenSkillSlugs) > 0 {
		h.store.RecordPlatformSkillRun(ctx, drivenSkillSlugs, time.Now().UnixMilli())
	}

	sort.Slice(allItems, func(i, j int) bool {
		ki := allItems[i].Cluster + "/" + allItems[i].Instance + "/" + allItems[i].AssetKind + "/" + allItems[i].AssetID
		kj := allItems[j].Cluster + "/" + allItems[j].Instance + "/" + allItems[j].AssetKind + "/" + allItems[j].AssetID
		return ki < kj
	})

	hasCritical, hasWarning, hasError, executionFailure := false, false, false, false
	for _, item := range allItems {
		if item.Status == "error" {
			hasError = true
		}
		if monitorItemExecutionFailed(item) {
			executionFailure = true
		}
		for _, c := range item.Checks {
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
	case len(machines) == 0:
		run.Status = "success"
		run.Summary = "当前范围无可执行的受管 SSH 托管主机"
	case executionFailure:
		run.Status = "failed"
		run.Summary = fmt.Sprintf("巡检执行失败：中转离线 %d，通过 %d，告警 %d，严重 %d（覆盖 %d 台主机）", offlineCount, run.PassedChecks, run.WarningChecks, run.FailedChecks, run.TotalTargets)
	case offlineCount == len(machines):
		run.Status = "failed"
		run.Summary = fmt.Sprintf("全部 %d 台主机的中转 Agent 均离线", offlineCount)
	case offlineCount == 0 && run.TotalAssets == 0:
		run.Status = "failed"
		run.Summary = fmt.Sprintf("未执行任何 SSH 主机巡检项：%s（覆盖 %d 台主机）", monitorEmptyRunReason(plan, selectedSkills), run.TotalTargets)
	case offlineCount > 0 || hasError:
		run.Status = "partial"
		run.Summary = fmt.Sprintf("部分完成：中转离线 %d，通过 %d，告警 %d，严重 %d（覆盖 %d 台主机）", offlineCount, run.PassedChecks, run.WarningChecks, run.FailedChecks, run.TotalTargets)
	case hasCritical:
		run.Status = "critical"
		run.Summary = fmt.Sprintf("发现 %d 项严重异常、%d 项告警，通过 %d 项（覆盖 %d 台主机）", run.FailedChecks, run.WarningChecks, run.PassedChecks, run.TotalTargets)
	case hasWarning:
		run.Status = "warning"
		run.Summary = fmt.Sprintf("发现 %d 项告警，通过 %d 项（覆盖 %d 台主机）", run.WarningChecks, run.PassedChecks, run.TotalTargets)
	default:
		run.Status = "success"
		run.Summary = fmt.Sprintf("全部 %d 项巡检通过，覆盖 %d 台 SSH 托管主机", run.PassedChecks, run.TotalTargets)
	}

	written, err := persistMonitorRunResultsAfterExecution(ctx, h.store, run, allItems, allSnapshots, allSeries)
	if err != nil {
		if auditID > 0 {
			_ = h.store.FinishAudit(auditID, AuditFinish{Status: "error", Error: "monitor_persist_failed"})
		}
		return run, allItems, err
	}
	run.MetricsWritten = written
	h.maybePruneMonitorRetention()
	if auditID > 0 {
		_ = h.store.FinishAudit(auditID, monitorRunAuditFinish(run, fmt.Sprintf("run=%s mode=ssh_machines status=%s assets=%d written=%d", run.ID, run.Status, run.TotalAssets, written)))
	}
	return run, allItems, nil
}

func (h *GatewayHub) runSSHMachineSkillInspection(
	ctx context.Context,
	auth TokenAuth,
	m inventoryMachine,
	runID string,
	sk platformSkillRecord,
	multi bool,
	inputs map[string]string,
) monitorRunItemRecord {
	started := time.Now()
	port := 22
	credName := ""
	if m.SSHCredential != nil {
		if m.SSHCredential.SSHPort > 0 {
			port = m.SSHCredential.SSHPort
		}
		credName = m.SSHCredential.CredentialName
	}
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         strings.TrimSpace(m.Cluster),
		Instance:        strings.TrimSpace(m.Instance),
		AssetID:         sshMachineAssetID(m.AssetID, sk.Slug, multi),
		AssetName:       sshMachineDisplayName(m, sk.Name),
		AssetKind:       sshMachineAssetKind(m.Kind),
		Strategy:        "skill:" + sk.Slug,
		CollectorMethod: "ssh_skill_script",
		DispatchMode:    skillExecModeScript,
		StartedAtMs:     started.UnixMilli(),
		Evidence: map[string]any{
			"skill_slug":          sk.Slug,
			"skill_scope":         sk.Scope,
			"skill_sha":           sk.SHA256,
			"machine_asset_id":    m.AssetID,
			"machine_name":        m.Name,
			"machine_address":     strings.TrimSpace(m.Address),
			"ssh_port":            port,
			"ssh_credential_name": credName,
			"relay_target":        tunnelKey(m.Cluster, m.Instance),
			"dispatch_mode":       skillExecModeScript,
		},
	}

	entrypoint := sk.Entrypoint
	if entrypoint == "" {
		entrypoint = findSkillExecutableScript(sk)
	}
	cleanEntrypoint, epErr := validateSkillRelPath(entrypoint)
	if !skillSlugPattern.MatchString(sk.Slug) || epErr != nil {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "skipped"
		item.Reason = "ssh_machine_requires_script_skill"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.ssh_entrypoint", Name: sk.Name, Category: sk.Category,
			Status: "skipped", Value: "需要脚本型 Skill",
			Detail: "无 Agent 受管 SSH 巡检仅支持带可执行脚本（如 inspect-host / host-security / machine-workload-discovery）的 Skill",
		}}
		return item
	}
	scriptContent := monitorScriptSource(sk, cleanEntrypoint)
	if strings.TrimSpace(scriptContent) == "" {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = "skill_script_empty"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.script", Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: "脚本为空",
			Detail: fmt.Sprintf("Skill %q 入口脚本 %q 内容为空", sk.Slug, cleanEntrypoint),
		}}
		return item
	}
	item.Evidence["entrypoint"] = cleanEntrypoint
	item.Evidence["exec_mode"] = resolveSkillExecMode(sk.SkillMD, cleanEntrypoint)
	if evInputs := sanitizePluginInputsForEvidence(inputs); len(evInputs) > 0 {
		item.Evidence["inputs"] = evInputs
	}

	remoteCmd, encErr := encodeSSHScriptCommand(scriptContent, m, runID, inputs)
	if encErr != nil {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = encErr.Error()
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.script_size", Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: "脚本超出受管 SSH 传输上限",
			Detail: "压缩后的 Skill 脚本超出受管 SSH 单次传输上限（28 KiB）",
		}}
		return item
	}

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), monitorSSHInspectTimeout)
	defer cancel()

	sessionID := "ssh-mon-" + runID + "-" + randomHex(4)
	prepared, err := h.prepareSSHRuntimeAuth(callCtx, auth, item.Cluster, item.Instance, sessionID, sshLoginResolveRequest{
		Host:      strings.TrimSpace(m.Address),
		Port:      port,
		MachineID: m.AssetID,
	})
	if err != nil {
		cat := sshLoginErrorCategory(err)
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = cat
		item.Checks = []api.MonitorInspectCheck{{
			ID: "ssh.auth", Name: sk.Name + " · 受管 SSH 鉴权", Category: sk.Category,
			Status: "critical", Value: cat,
			Detail: trimTail(sanitizeSecretText(err.Error()), 240),
		}}
		return item
	}
	defer prepared.Cleanup()

	sshParams := api.SSHParams{
		SessionID:         sessionID,
		Host:              prepared.Host,
		Port:              prepared.Port,
		Username:          prepared.Username,
		Command:           []string{"sh", "-c", remoteCmd},
		ConnectTimeoutSec: 15,
		SSHAuthHandle:     prepared.AuthHandle,
	}
	rawArgs, _ := json.Marshal(sshParams)
	var argMap map[string]any
	_ = json.Unmarshal(rawArgs, &argMap)

	rawOut, callErr := h.RunInternalToolCall(callCtx, item.Cluster, item.Instance, "doops_ssh", argMap)
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	cleaned := stripShellCompletionSuffix(rawOut)
	parsed := extractInspectionArtifact(cleaned, item.AssetName, sk.Category)
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	if callErr != nil {
		item.Status = "critical"
		item.Reason = "ssh_skill_script_failed"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.ssh_script", Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: "受管 SSH 巡检失败",
			Detail: trimTail(sanitizeSecretText(callErr.Error()), 240),
		}}
	}
	return item
}

func (h *GatewayHub) runSSHMachineCommandInspection(
	ctx context.Context,
	auth TokenAuth,
	m inventoryMachine,
	runID string,
	command string,
	prompt string,
) monitorRunItemRecord {
	started := time.Now()
	port := 22
	credName := ""
	if m.SSHCredential != nil {
		if m.SSHCredential.SSHPort > 0 {
			port = m.SSHCredential.SSHPort
		}
		credName = m.SSHCredential.CredentialName
	}
	label := "SSH 命令巡检"
	if prompt != "" {
		label = truncateUTF8Head(strings.Split(prompt, "\n")[0], 40)
	}
	item := monitorRunItemRecord{
		RunID:           runID,
		Cluster:         strings.TrimSpace(m.Cluster),
		Instance:        strings.TrimSpace(m.Instance),
		AssetID:         m.AssetID,
		AssetName:       sshMachineDisplayName(m, label),
		AssetKind:       sshMachineAssetKind(m.Kind),
		Strategy:        "command",
		CollectorMethod: "ssh_command",
		StartedAtMs:     started.UnixMilli(),
		Evidence: map[string]any{
			"command":             trimTail(sanitizeSecretText(command), 1024),
			"machine_asset_id":    m.AssetID,
			"machine_name":        m.Name,
			"machine_address":     strings.TrimSpace(m.Address),
			"ssh_port":            port,
			"ssh_credential_name": credName,
			"relay_target":        tunnelKey(m.Cluster, m.Instance),
		},
	}

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), monitorSSHInspectTimeout)
	defer cancel()

	sessionID := "ssh-cmd-" + runID + "-" + randomHex(4)
	prepared, err := h.prepareSSHRuntimeAuth(callCtx, auth, item.Cluster, item.Instance, sessionID, sshLoginResolveRequest{
		Host:      strings.TrimSpace(m.Address),
		Port:      port,
		MachineID: m.AssetID,
	})
	if err != nil {
		cat := sshLoginErrorCategory(err)
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = cat
		item.Checks = []api.MonitorInspectCheck{{
			ID: "ssh.auth", Name: "受管 SSH 鉴权", Category: "command",
			Status: "critical", Value: cat,
			Detail: trimTail(sanitizeSecretText(err.Error()), 240),
		}}
		return item
	}
	defer prepared.Cleanup()

	sshParams := api.SSHParams{
		SessionID:         sessionID,
		Host:              prepared.Host,
		Port:              prepared.Port,
		Username:          prepared.Username,
		Command:           []string{"sh", "-c", command},
		ConnectTimeoutSec: 15,
		SSHAuthHandle:     prepared.AuthHandle,
	}
	rawArgs, _ := json.Marshal(sshParams)
	var argMap map[string]any
	_ = json.Unmarshal(rawArgs, &argMap)

	rawOut, callErr := h.RunInternalToolCall(callCtx, item.Cluster, item.Instance, "doops_ssh", argMap)
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	cleaned := stripShellCompletionSuffix(rawOut)
	parsed := extractInspectionArtifact(cleaned, item.AssetName, "command")
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	if callErr != nil {
		item.Status = "critical"
		item.Reason = "ssh_command_failed"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "command.ssh_execute", Name: item.AssetName, Category: "command",
			Status: "critical", Value: "SSH 命令执行失败",
			Detail: trimTail(sanitizeSecretText(callErr.Error()), 240),
		}}
	}
	return item
}
