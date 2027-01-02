package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	posixpath "path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const (
	monitorScopeSSHMachines  = "ssh_machines"
	maxMonitorSSHMachines    = 200
	monitorSSHMachineWorkers = 6
	maxSSHScriptEncodedBytes = 48 * 1024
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
		if !agentserver.SafeMachineID(id) {
			return nil, fmt.Errorf("invalid_machine_id")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

type resolvedMonitorSSHMachine struct {
	AssetID string
	Found   bool
	Machine inventoryMachine
}

func (h *GatewayHub) resolveMonitorSSHMachines(ctx context.Context, plan monitorRunPlan) ([]resolvedMonitorSSHMachine, TokenAuth) {
	store := resolveMachineInventoryStore(h)
	if store == nil || h.targetStore == nil {
		return nil, TokenAuth{}
	}
	execAuth := plan.Auth
	if strings.TrimSpace(execAuth.UserID) == "" && strings.TrimSpace(plan.ScheduleCreatedBy) != "" {
		execAuth.UserID = strings.TrimSpace(plan.ScheduleCreatedBy)
	}
	actorID := strings.TrimSpace(execAuth.UserID)
	isAdmin := actorID != "" && h.targetStore.UserIsPlatformAdmin(actorID)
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
		return h.targetStore.UserCanUseTarget(actorID, m.Cluster, m.Instance)
	}

	out, err := store.ResolveMonitorSSHMachines(ctx, plan, actorID, isAdmin, allowedMachine)
	if err != nil {
		return nil, execAuth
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

func buildSSHScriptEnvPrefix(m inventoryMachine, runID string, inputs map[string]string, catalogEnv ...map[string]string) string {
	envParts := []string{
		"export DOOPS_TARGET_CLUSTER=" + shellSingleQuote(strings.TrimSpace(m.Cluster)),
		"export DOOPS_TARGET_INSTANCE=" + shellSingleQuote(strings.TrimSpace(m.Instance)),
		"export DOOPS_RUN_ID=" + shellSingleQuote(runID),
		"export DOOPS_MACHINE_ID=" + shellSingleQuote(m.AssetID),
		"export DOOPS_MACHINE_NAME=" + shellSingleQuote(m.Name),
	}
	mergedCatalog := map[string]string{}
	for _, env := range catalogEnv {
		for rawKey, val := range env {
			key := strings.ToUpper(strings.TrimSpace(rawKey))
			if strings.HasPrefix(key, "DOOPS_") && isSafeShellEnvKey(key) && !reservedSkillSystemEnvKeys[key] && key != "DOOPS_MACHINE_ID" && key != "DOOPS_MACHINE_NAME" {
				mergedCatalog[key] = val
			}
		}
	}
	if len(mergedCatalog) > 0 {
		catKeys := make([]string, 0, len(mergedCatalog))
		for k := range mergedCatalog {
			catKeys = append(catKeys, k)
		}
		sort.Strings(catKeys)
		for _, k := range catKeys {
			envParts = append(envParts, "export "+k+"="+shellSingleQuote(agentserver.RedactSecretText(mergedCatalog[k])))
		}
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
			envParts = append(envParts, "export DOOPS_INPUT_"+k+"="+shellSingleQuote(agentserver.SanitizeSecretText(inputs[k])))
		}
	}
	return strings.Join(envParts, "; ")
}

func buildSSHStdinScriptCommand(interpreter string, m inventoryMachine, runID string, inputs map[string]string, catalogEnv ...map[string]string) string {
	return buildSSHScriptEnvPrefix(m, runID, inputs, catalogEnv...) + "; " + interpreter
}

func agentSupportsSSHStdin(h *GatewayHub, cluster, instance string) bool {
	if h == nil {
		return false
	}
	ag := h.getAgent(cluster, instance)
	return ag != nil && ag.SSHStdin
}

func agentSupportsSSHSFTPExec(h *GatewayHub, cluster, instance string) bool {
	if h == nil {
		return false
	}
	ag := h.getAgent(cluster, instance)
	return ag != nil && ag.SSHSFTPExec
}

func configuredSSHScriptTransport() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DOOPS_SSH_SCRIPT_TRANSPORT"))) {
	case "sftp":
		return "sftp"
	case "stdin":
		return "stdin"
	case "legacy":
		return "legacy"
	default:
		return "auto"
	}
}

func configuredSSHStageDir() string {
	return strings.TrimSpace(os.Getenv("DOOPS_SSH_STAGE_DIR"))
}

func configuredSSHStageCleanup() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("DOOPS_SSH_STAGE_CLEANUP")))
	return v != "false" && v != "0" && v != "no"
}

func buildSSHStagedSkillFiles(sk platformSkillRecord, cleanEntrypoint string) ([]api.SSHStagedFile, string, bool) {
	entryDir := posixpath.Dir(cleanEntrypoint)
	out := make([]api.SSHStagedFile, 0, len(sk.Files))
	totalBytes := 0
	hasEntry := false
	for _, f := range filterAgentSyncSkillFiles(sk.Files) {
		p := strings.TrimPrefix(strings.TrimSpace(f.Path), "./")
		if p == "" {
			continue
		}
		if p != cleanEntrypoint {
			if entryDir != "." && !strings.HasPrefix(p, entryDir+"/") {
				continue
			}
		}
		mode := uint32(0o600)
		if strings.HasSuffix(p, ".sh") || strings.HasSuffix(p, ".py") || p == cleanEntrypoint {
			mode = 0o700
		}
		totalBytes += len(f.Content)
		if len(out) >= agentserver.MaxSSHStagedFiles || totalBytes > agentserver.MaxToolStdinBytes {
			return nil, "", false
		}
		if p == cleanEntrypoint {
			hasEntry = true
		}
		out = append(out, api.SSHStagedFile{
			RelPath: p,
			Content: f.Content,
			Mode:    mode,
		})
	}
	if !hasEntry {
		return nil, "", false
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	h := sha256.New()
	for _, f := range out {
		_, _ = h.Write([]byte(f.RelPath))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(f.Content))
		_, _ = h.Write([]byte{0})
	}
	return out, hex.EncodeToString(h.Sum(nil)), true
}

func isSFTPStageUnavailableError(cleaned string, callErr error) bool {
	if callErr == nil {
		return false
	}
	combined := strings.ToLower(cleaned + "\n" + callErr.Error())
	return strings.Contains(combined, agentserver.SftpStageUnavailablePrefix)
}

type sshSkillTransportConfig struct {
	Mode            string
	CanSFTP         bool
	CanStdin        bool
	StageDir        string
	StageCleanup    bool
	Skill           platformSkillRecord
	CleanEntrypoint string
	ScriptContent   string
	Machine         inventoryMachine
	RunID           string
	Inputs          map[string]string
	CatalogInputs   map[string]string
}

type sshSkillTransportStep struct {
	Transport       string
	RuntimeFallback string
	SessSuffix      string
	Command         []string
	Stdin           string
	StageFiles      []api.SSHStagedFile
	StageDir        string
	StageSubdir     string
	StageEntry      string
	StageCleanup    *bool
	ScriptSHA256    string
	FallbackOn      func(cleaned string, err error) bool
}

type sshSkillTransportPlanError struct {
	Reason  string
	CheckID string
	Value   string
	Detail  string
}

func buildSSHSkillTransportPlan(cfg sshSkillTransportConfig) ([]sshSkillTransportStep, *sshSkillTransportPlanError) {
	mode := cfg.Mode
	if mode == "" {
		mode = "auto"
	}
	pyScript, fbScript, isSplit := resolveSplitSSHScripts(cfg.Skill, cfg.CleanEntrypoint, cfg.ScriptContent)
	stagedFiles, stagedSHA, canStage := buildSSHStagedSkillFiles(cfg.Skill, cfg.CleanEntrypoint)

	steps := make([]sshSkillTransportStep, 0, 3)

	// Tier 1: pure-Go SFTP named-file staging + direct script execution.
	if mode == "auto" || mode == "sftp" {
		if cfg.CanSFTP && canStage {
			cleanup := cfg.StageCleanup
			leaf := cfg.RunID
			if !cleanup && len(stagedSHA) >= 12 {
				leaf = stagedSHA[:12]
			}
			envPrefix := buildSSHScriptEnvPrefix(cfg.Machine, cfg.RunID, cfg.Inputs, cfg.CatalogInputs)
			var fbCheck func(string, error) bool
			if mode == "auto" && cfg.CanStdin {
				fbCheck = isSFTPStageUnavailableError
			}
			steps = append(steps, sshSkillTransportStep{
				Transport:    "ssh_sftp_staged",
				SessSuffix:   "sftp-",
				Command:      []string{"sh", "-c", envPrefix + `; exec sh "$1"`, "--", agentserver.SshStagedEntrypointPlaceholder},
				StageFiles:   stagedFiles,
				StageDir:     cfg.StageDir,
				StageSubdir:  cfg.Skill.Slug + "/" + leaf,
				StageEntry:   cfg.CleanEntrypoint,
				StageCleanup: &cleanup,
				ScriptSHA256: stagedSHA,
				FallbackOn:   fbCheck,
			})
			if mode == "sftp" {
				return steps, nil
			}
		} else if mode == "sftp" {
			detail := "目标中继 Agent 未声明 sshSftpExec 能力，无法执行 SFTP 落地模式"
			if cfg.CanSFTP && !canStage {
				detail = "Skill 脚本包超出 SFTP 落地限制（最多 16 文件 / 512 KiB）"
			}
			return nil, &sshSkillTransportPlanError{
				Reason:  agentserver.SftpStageUnavailablePrefix,
				CheckID: "skill.ssh_sftp",
				Value:   "SFTP 落地执行不可用",
				Detail:  detail,
			}
		}
	}

	// Tier 2: encrypted SSH channel stdin streaming (no base64/gzip pipe).
	if (mode == "auto" || mode == "stdin") && cfg.CanStdin {
		primaryInterp := "exec sh -s"
		primaryScript := cfg.ScriptContent
		if isSplit {
			primaryInterp = "exec python3 -"
			primaryScript = pyScript
		}
		if len(primaryScript) > agentserver.MaxToolStdinBytes {
			return nil, &sshSkillTransportPlanError{
				Reason:  "ssh_script_too_large",
				CheckID: "skill.script_size",
				Value:   "脚本超出受管 SSH 传输上限",
				Detail:  "Skill 脚本超出受管 SSH stdin 传输上限（512 KiB）",
			}
		}
		hasFallback := isSplit && strings.TrimSpace(fbScript) != ""
		var pyMissingCheck func(string, error) bool
		if hasFallback {
			pyMissingCheck = isPython3MissingSSHOutput
		}
		steps = append(steps, sshSkillTransportStep{
			Transport:    "ssh_stdin",
			Command:      []string{"sh", "-c", buildSSHStdinScriptCommand(primaryInterp, cfg.Machine, cfg.RunID, cfg.Inputs, cfg.CatalogInputs)},
			Stdin:        primaryScript,
			ScriptSHA256: scriptSHA256Hex(primaryScript),
			FallbackOn:   pyMissingCheck,
		})
		if hasFallback {
			steps = append(steps, sshSkillTransportStep{
				Transport:       "ssh_stdin",
				RuntimeFallback: "posix_sh",
				SessSuffix:      "fb-",
				Command:         []string{"sh", "-c", buildSSHStdinScriptCommand("exec sh -s", cfg.Machine, cfg.RunID, cfg.Inputs, cfg.CatalogInputs)},
				Stdin:           fbScript,
				ScriptSHA256:    scriptSHA256Hex(fbScript),
			})
		}
		return steps, nil
	}

	// Tier 3: legacy encoded single-stream command for pre-sshStdin Agents or explicit legacy mode.
	legacyScript := composeLegacySSHScript(cfg.Skill, cfg.CleanEntrypoint, cfg.ScriptContent)
	remoteCmd, encErr := encodeSSHScriptCommand(legacyScript, cfg.Machine, cfg.RunID, cfg.Inputs, cfg.CatalogInputs)
	if encErr != nil {
		return nil, &sshSkillTransportPlanError{
			Reason:  encErr.Error(),
			CheckID: "skill.script_size",
			Value:   "脚本超出受管 SSH 传输上限",
			Detail:  "压缩后的 Skill 脚本超出受管 SSH 单次传输上限（48 KiB）",
		}
	}
	steps = append(steps, sshSkillTransportStep{
		Transport:    "ssh_legacy_encoded",
		Command:      []string{"sh", "-c", remoteCmd},
		ScriptSHA256: scriptSHA256Hex(legacyScript),
	})
	return steps, nil
}

type sshSkillTransportResult struct {
	RawOut             string
	Cleaned            string
	Err                error
	PrepFailed         bool
	ExecutedStep       sshSkillTransportStep
	SFTPFallbackReason string
}

func executeSSHSkillTransportPlan(
	steps []sshSkillTransportStep,
	runStep func(step sshSkillTransportStep) (rawOut string, err error, prepFailed bool),
) sshSkillTransportResult {
	var res sshSkillTransportResult
	for i, step := range steps {
		rawOut, callErr, prepFailed := runStep(step)
		cleaned := stripShellCompletionSuffix(rawOut)
		res.RawOut = rawOut
		res.Cleaned = cleaned
		res.Err = callErr
		res.PrepFailed = prepFailed
		res.ExecutedStep = step
		if prepFailed || callErr == nil || step.FallbackOn == nil || i+1 >= len(steps) {
			return res
		}
		if !step.FallbackOn(cleaned, callErr) {
			return res
		}
		if step.Transport == "ssh_sftp_staged" {
			res.SFTPFallbackReason = agentserver.TrimTail(agentserver.SanitizeSecretText(strings.TrimSpace(cleaned+"\n"+callErr.Error())), 160)
		}
	}
	return res
}

func resolveSplitSSHScripts(sk platformSkillRecord, cleanEntrypoint, entrypointContent string) (pythonScript, fallbackScript string, split bool) {
	if cleanEntrypoint != "scripts/inspect.sh" || !strings.Contains(entrypointContent, "collect.py") {
		return "", "", false
	}
	py := monitorScriptSource(sk, "scripts/collect.py")
	if strings.TrimSpace(py) == "" {
		return "", "", false
	}
	fb := monitorScriptSource(sk, "scripts/fallback.sh")
	return py, fb, true
}

func composeLegacySSHScript(sk platformSkillRecord, cleanEntrypoint, entrypointContent string) string {
	py, fb, split := resolveSplitSSHScripts(sk, cleanEntrypoint, entrypointContent)
	if !split {
		return entrypointContent
	}
	var b strings.Builder
	b.WriteString("#!/usr/bin/env sh\nset -eu\n")
	if strings.TrimSpace(fb) != "" {
		b.WriteString("if ! command -v python3 >/dev/null 2>&1; then\n")
		b.WriteString(strings.TrimPrefix(fb, "#!/usr/bin/env sh\n"))
		b.WriteString("\nexit 0\nfi\n")
	}
	b.WriteString("python3 - <<'PY'\n")
	b.WriteString(strings.TrimPrefix(py, "#!/usr/bin/env python3\n"))
	if !strings.HasSuffix(py, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString("PY\n")
	return b.String()
}

func isPython3MissingSSHOutput(cleaned string, callErr error) bool {
	if callErr == nil {
		return false
	}
	combined := strings.ToLower(cleaned + "\n" + callErr.Error())
	if strings.Contains(combined, "exit status 127") {
		return true
	}
	if strings.Contains(combined, "python3") &&
		(strings.Contains(combined, "not found") ||
			strings.Contains(combined, "no such file") ||
			strings.Contains(combined, "can't execute")) {
		return true
	}
	return false
}

func scriptSHA256Hex(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

func encodeSSHScriptCommand(scriptContent string, m inventoryMachine, runID string, inputs map[string]string, catalogEnv ...map[string]string) (string, error) {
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
	return buildSSHScriptEnvPrefix(m, runID, inputs, catalogEnv...) + "; printf '%s' '" + encoded + "' | base64 -d | gzip -dc | sh", nil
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
	if h.monitorStore == nil || h.targetStore == nil || h.skillsStore == nil || resolveMachineInventoryStore(h) == nil {
		return monitorRunRecord{}, nil, errRuntimeStoreUnavailable
	}
	runID := "run_" + agentserver.RandomHex(8)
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
	if err := h.monitorStore.CreateMonitorRun(ctx, run); err != nil {
		return run, nil, err
	}

	auditID, auditStartErr := h.targetStore.StartAudit(AuditEvent{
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
				allowed, err := h.skillsStore.SkillAllowedOnTarget(ctx, sk, m.Cluster, m.Instance)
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
						ctx, resolvePluginInputCredentialValidator(h), execAuth, sk, plan.RawInputs,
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
		h.monitorStore.RecordPlatformSkillRun(ctx, drivenSkillSlugs, time.Now().UnixMilli())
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

	allSnapshots = buildRemoteMachineResourceSnapshots(run, allItems, selectedSkills)
	if executedTargets := monitorExecutedTargetsFromItems(allItems); len(executedTargets) > 0 && run.TriggerKind != "retest" {
		run.AIAnalysis = runBatchMonitorAIAnalysis(ctx, h, plan, run, allItems, executedTargets)
	}
	written, err := persistMonitorRunResultsAfterExecution(ctx, h.monitorStore, run, allItems, allSnapshots, allSeries)
	if err != nil {
		if auditID > 0 {
			_ = h.targetStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "monitor_persist_failed"})
		}
		return run, allItems, err
	}
	run.MetricsWritten = written
	if patches := extractMachineHardwareSpecPatches(run, allItems); len(patches) > 0 {
		bfCtx, bfCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if filled, bfErr := backfillMachineHardwareSpecs(bfCtx, resolveMachineInventoryStore(h), patches); bfErr != nil {
			log.Printf("[gateway] ssh machine hardware spec backfill failed: run=%s err=%v", run.ID, bfErr)
		} else if filled > 0 {
			log.Printf("[gateway] ssh machine hardware spec backfilled: run=%s machines=%d", run.ID, filled)
		}
		bfCancel()
	}
	h.maybePruneMonitorRetention()
	if auditID > 0 {
		_ = h.targetStore.FinishAudit(auditID, monitorRunAuditFinish(run, fmt.Sprintf("run=%s mode=ssh_machines status=%s assets=%d written=%d", run.ID, run.Status, run.TotalAssets, written)))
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

	if probeOS := nonSSHMachineProbeOS(m, sk.Slug); probeOS != "" {
		return runNonSSHMachineTCPProbe(ctx, auth, h, m, runID, sk, multi, started, item, probeOS)
	}

	entrypoint := sk.Entrypoint
	if entrypoint == "" {
		entrypoint = findSkillExecutableScript(sk)
	}
	cleanEntrypoint, epErr := agentserver.ValidateSkillRelPath(entrypoint)
	if !agentserver.SkillSlugPattern.MatchString(sk.Slug) || epErr != nil {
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

	catalogInputs, catalogCounts := h.resolveSkillCatalogInputs(ctx, sk, monitorTargetRef{
		Cluster:  strings.TrimSpace(m.Cluster),
		Instance: strings.TrimSpace(m.Instance),
	})
	for key, count := range catalogCounts {
		if count > 0 {
			item.Evidence[key] = count
		}
	}

	steps, planErr := buildSSHSkillTransportPlan(sshSkillTransportConfig{
		Mode:            configuredSSHScriptTransport(),
		CanSFTP:         agentSupportsSSHSFTPExec(h, item.Cluster, item.Instance),
		CanStdin:        agentSupportsSSHStdin(h, item.Cluster, item.Instance),
		StageDir:        configuredSSHStageDir(),
		StageCleanup:    configuredSSHStageCleanup(),
		Skill:           sk,
		CleanEntrypoint: cleanEntrypoint,
		ScriptContent:   scriptContent,
		Machine:         m,
		RunID:           runID,
		Inputs:          inputs,
		CatalogInputs:   catalogInputs,
	})
	if planErr != nil {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = planErr.Reason
		item.Checks = []api.MonitorInspectCheck{{
			ID: planErr.CheckID, Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: planErr.Value,
			Detail: planErr.Detail,
		}}
		return item
	}

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), monitorSSHInspectTimeout)
	defer cancel()

	execRes := executeSSHSkillTransportPlan(steps, func(step sshSkillTransportStep) (string, error, bool) {
		sessionID := "ssh-mon-" + runID + "-" + step.SessSuffix + agentserver.RandomHex(4)
		prepared, prepErr := h.prepareSSHRuntimeAuth(callCtx, auth, item.Cluster, item.Instance, sessionID, sshLoginResolveRequest{
			Host:      strings.TrimSpace(m.Address),
			Port:      port,
			MachineID: m.AssetID,
		})
		if prepErr != nil {
			return "", prepErr, true
		}
		defer prepared.Cleanup()

		sshParams := api.SSHParams{
			SessionID:         sessionID,
			Host:              prepared.Host,
			Port:              prepared.Port,
			Username:          prepared.Username,
			Command:           step.Command,
			Stdin:             step.Stdin,
			StageFiles:        step.StageFiles,
			StageDir:          step.StageDir,
			StageSubdir:       step.StageSubdir,
			StageEntrypoint:   step.StageEntry,
			StageCleanup:      step.StageCleanup,
			ConnectTimeoutSec: 15,
			SSHAuthHandle:     prepared.AuthHandle,
		}
		rawArgs, _ := json.Marshal(sshParams)
		var argMap map[string]any
		_ = json.Unmarshal(rawArgs, &argMap)
		out, err := h.RunInternalToolCall(callCtx, item.Cluster, item.Instance, "doops_ssh", argMap)
		return out, err, false
	})

	if execRes.PrepFailed {
		cat := sshLoginErrorCategory(execRes.Err)
		if cat == "machine_login_not_found" && strings.TrimSpace(sk.Slug) == "inspect-host" && isSafeProbeAddress(m.Address) {
			item.Evidence["ssh_credential_missing"] = true
			return runNonSSHMachineTCPProbe(ctx, auth, h, m, runID, sk, multi, started, item, "linux-no-cred")
		}
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = cat
		item.Checks = []api.MonitorInspectCheck{{
			ID: "ssh.auth", Name: sk.Name + " · 受管 SSH 鉴权", Category: sk.Category,
			Status: "critical", Value: cat,
			Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(execRes.Err.Error()), 240),
		}}
		return item
	}

	item.Evidence["transport"] = execRes.ExecutedStep.Transport
	item.Evidence["script_sha256"] = execRes.ExecutedStep.ScriptSHA256
	if execRes.ExecutedStep.StageSubdir != "" {
		item.Evidence["staged_subdir"] = execRes.ExecutedStep.StageSubdir
	}
	if execRes.ExecutedStep.RuntimeFallback != "" {
		item.Evidence["runtime_fallback"] = execRes.ExecutedStep.RuntimeFallback
	}
	if execRes.SFTPFallbackReason != "" {
		item.Evidence["sftp_fallback_reason"] = execRes.SFTPFallbackReason
	}

	cleaned := execRes.Cleaned
	callErr := execRes.Err

	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	parsed := extractInspectionArtifact(cleaned, item.AssetName, sk.Category)
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	if callErr != nil {
		item.Status = "critical"
		rawDetail := strings.TrimSpace(agentserver.SanitizeSecretText(cleaned))
		errText := strings.TrimSpace(agentserver.SanitizeSecretText(callErr.Error()))
		combined := errText
		if rawDetail != "" && !strings.Contains(strings.ToLower(errText), strings.ToLower(rawDetail)) {
			combined = rawDetail
			if errText != "" && errText != "tool returned an error" {
				combined = rawDetail + " (" + errText + ")"
			}
		}
		errDetail := agentserver.TrimTail(combined, 240)
		item.Reason = classifySSHInspectionErrorReason(combined)
		item.Checks = []api.MonitorInspectCheck{{
			ID: "skill.ssh_script", Name: sk.Name, Category: sk.Category,
			Status: "critical", Value: "受管 SSH 巡检失败",
			Detail: errDetail,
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
		label = agentserver.TruncateUTF8Head(strings.Split(prompt, "\n")[0], 40)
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
			"command":             agentserver.TrimTail(agentserver.SanitizeSecretText(command), 1024),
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

	sessionID := "ssh-cmd-" + runID + "-" + agentserver.RandomHex(4)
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
			Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240),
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
			Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(callErr.Error()), 240),
		}}
	}
	return item
}

const bytesPerGiB = 1024.0 * 1024.0 * 1024.0

// extractMachineHardwareSpecPatches derives missing machine hardware specs
// (cpu_count, memory_gib, disk_gib) from generic inspection metrics reported
// during a managed SSH machine run. Backfill only populates unset fields and
// never overwrites operator-maintained CMDB attributes.
func extractMachineHardwareSpecPatches(run monitorRunRecord, items []monitorRunItemRecord) []machineHardwareSpecPatch {
	byAsset := make(map[string]*machineHardwareSpecPatch)
	order := make([]string, 0, len(items))

	for _, item := range items {
		if item.Status == "error" || item.Status == "offline" || item.Status == "skipped" {
			continue
		}
		machineID, _ := item.Evidence["machine_asset_id"].(string)
		machineID = strings.TrimSpace(machineID)
		if machineID == "" {
			continue
		}
		extraction := extractInspectionMetricForItem(run, item)
		if len(extraction.Points) == 0 {
			continue
		}
		patch := byAsset[machineID]
		if patch == nil {
			patch = &machineHardwareSpecPatch{AssetID: machineID}
		}
		changed := false
		for _, pt := range extraction.Points {
			if math.IsNaN(pt.Value) || math.IsInf(pt.Value, 0) || pt.Value <= 0 {
				continue
			}
			switch pt.Key {
			case "cpu_total_cores":
				cores := int64(math.Round(pt.Value))
				if cores > 0 && patch.CPUCount == nil {
					patch.CPUCount = &cores
					changed = true
				}
			case "memory_total_bytes":
				gib := math.Round((pt.Value/bytesPerGiB)*10) / 10
				if gib > 0 && patch.MemoryGiB == nil {
					patch.MemoryGiB = &gib
					changed = true
				}
			case "disk_total_bytes":
				gib := math.Round((pt.Value/bytesPerGiB)*10) / 10
				if gib > 0 && patch.DiskGiB == nil {
					patch.DiskGiB = &gib
					changed = true
				}
			}
		}
		if changed && byAsset[machineID] == nil {
			byAsset[machineID] = patch
			order = append(order, machineID)
		}
	}

	out := make([]machineHardwareSpecPatch, 0, len(order))
	for _, id := range order {
		out = append(out, *byAsset[id])
	}
	return out
}

// nonSSHMachineProbeOS returns a non-empty OS profile when the machine should be
// inspected via zero-credential relay TCP/IP reachability probing instead of Linux SSH.
// Applies to inspect-host for Windows, network devices, Solaris, or unknown-OS machines
// without an SSH credential.
func nonSSHMachineProbeOS(m inventoryMachine, skillSlug string) string {
	if strings.TrimSpace(skillSlug) != "inspect-host" {
		return ""
	}
	hasLinuxTag := false
	for _, rawTag := range m.Tags {
		t := strings.ToLower(strings.TrimSpace(rawTag))
		switch t {
		case "os=windows", "windows":
			return "windows"
		case "os=network-device", "network-device":
			return "network-device"
		case "os=solaris", "solaris":
			return "solaris"
		case "os=linux", "linux":
			hasLinuxTag = true
		case "os=unknown":
			if m.SSHCredential == nil {
				return "unknown"
			}
		}
	}
	if !hasLinuxTag && m.SSHCredential == nil {
		return "unknown"
	}
	return ""
}

func probePortsForNonSSHOS(probeOS string) []int {
	switch probeOS {
	case "windows":
		return []int{3389, 445, 5985, 80, 443, 3306, 1433, 8080}
	case "network-device":
		return []int{443, 80, 22, 8443, 9443, 161}
	case "solaris":
		return []int{22, 1521, 80, 443}
	case "linux-no-cred":
		return []int{22, 80, 443, 8080, 3306, 6379}
	default:
		return []int{3389, 445, 22, 80, 443, 8080, 3306, 1521, 1433}
	}
}

func isSafeProbeAddress(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" || len(addr) > 253 {
		return false
	}
	if net.ParseIP(addr) != nil {
		return true
	}
	for _, r := range addr {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func buildTCPReachabilityProbeCommand(address, machineName, probeOS string, ports []int) string {
	portsJSON, _ := json.Marshal(ports)
	addrJSON, _ := json.Marshal(strings.TrimSpace(address))
	nameJSON, _ := json.Marshal(strings.TrimSpace(machineName))
	osJSON, _ := json.Marshal(strings.TrimSpace(probeOS))
	script := fmt.Sprintf(`python3 - << 'PYEOF'
import json, socket, time
addr = %s
name = %s
os_profile = %s
ports = %s
open_ports = []
latencies = []
for p in ports:
    t0 = time.time()
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.settimeout(1.5)
    try:
        if s.connect_ex((addr, p)) == 0:
            open_ports.append(p)
            latencies.append(round((time.time() - t0) * 1000.0, 2))
    except Exception:
        pass
    finally:
        s.close()
ok = len(open_ports) > 0
min_ms = min(latencies) if latencies else 0.0
ports_str = ",".join(str(p) for p in open_ports) if ok else "无开放端口响应"
status = "pass" if ok else "critical"
detail = f"经中转 Agent TCP 探测 {addr}（{os_profile}），开放端口：{ports_str}" + (f"，最低建连耗时 {min_ms}ms" if ok else f"（已探测端口 {','.join(str(p) for p in ports)} 均无响应）")
env = {
    "schema": "doops.inspect/v1",
    "skill": "inspect-host",
    "summary": f"{name} ({addr}) TCP 探活{'在线' if ok else '不可达'}：{ports_str}",
    "status": status,
    "os_info": os_profile,
    "checks": [{
        "id": "host.reachability",
        "name": f"IP/端口连通性探测 ({os_profile})",
        "category": "availability",
        "status": status,
        "value": ports_str if ok else "不可达",
        "detail": detail,
    }],
    "series": [
        {"metric": "response_time_ms", "value": min_ms, "unit": "ms"},
        {"metric": "error_rate", "value": 0.0 if ok else 100.0, "unit": "percent"},
    ],
    "open_ports": open_ports,
}
print("## IP/端口连通性探测（" + name + "）")
print("- 地址：" + addr + " · 类型：" + os_profile)
print("- 结果：" + ("在线（开放端口 " + ports_str + "）" if ok else "不可达（" + ports_str + "）"))
print("\n`+"```json"+`\n" + json.dumps(env, ensure_ascii=False) + "\n`+"```"+`")
PYEOF`, string(addrJSON), string(nameJSON), string(osJSON), string(portsJSON))
	return script
}

func runNonSSHMachineTCPProbe(
	ctx context.Context,
	auth TokenAuth,
	h *GatewayHub,
	m inventoryMachine,
	runID string,
	sk platformSkillRecord,
	multi bool,
	started time.Time,
	item monitorRunItemRecord,
	probeOS string,
) monitorRunItemRecord {
	item.CollectorMethod = "tcp_reachability_probe"
	item.Evidence["probe_mode"] = "tcp_reachability"
	item.Evidence["probe_os"] = probeOS
	addr := strings.TrimSpace(m.Address)
	if !isSafeProbeAddress(addr) {
		item.FinishedAtMs = time.Now().UnixMilli()
		item.DurationMs = time.Since(started).Milliseconds()
		item.Status = "error"
		item.Reason = "invalid_machine_address"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "host.reachability", Name: "IP/端口连通性探测", Category: "availability",
			Status: "critical", Value: "地址无效",
			Detail: fmt.Sprintf("机器 %s 的管理地址 %q 非合法 IP/主机名，已拒绝执行探测", m.Name, addr),
		}}
		return item
	}
	ports := probePortsForNonSSHOS(probeOS)
	cmd := buildTCPReachabilityProbeCommand(addr, m.Name, probeOS, ports)

	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 30*time.Second)
	defer cancel()
	rawOut, callErr := h.runMonitorTool(callCtx, &item, "doops_shell", map[string]any{
		"session_id": "tcp-mon-" + runID + "-" + agentserver.RandomHex(4),
		"command":    cmd,
	}, "")
	item.FinishedAtMs = time.Now().UnixMilli()
	item.DurationMs = time.Since(started).Milliseconds()
	cleaned := stripShellCompletionSuffix(rawOut)
	parsed := extractInspectionArtifact(cleaned, item.AssetName, "availability")
	item.ArtifactFormat = parsed.Format
	item.ArtifactMarkdown = parsed.Markdown
	item.ArtifactJSON = parsed.JSON
	item.RawOutput = parsed.Raw
	item.Checks = parsed.Checks
	item.Status = parsed.Status
	if callErr != nil {
		item.Status = "critical"
		item.Reason = "tcp_reachability_probe_failed"
		item.Checks = []api.MonitorInspectCheck{{
			ID: "host.reachability", Name: "IP/端口连通性探测", Category: "availability",
			Status: "critical", Value: "探测执行失败",
			Detail: agentserver.TrimTail(agentserver.SanitizeSecretText(callErr.Error()), 240),
		}}
	}
	return item
}

func classifySSHInspectionErrorReason(errText string) string {
	lower := strings.ToLower(strings.TrimSpace(errText))
	switch {
	case strings.Contains(lower, "unable to authenticate"),
		strings.Contains(lower, "auth_failed"),
		strings.Contains(lower, "ssh_auth_failed"),
		strings.Contains(lower, "permission denied"):
		return "auth_failed"
	case strings.Contains(lower, "i/o timeout"),
		strings.Contains(lower, "timed out"),
		strings.Contains(lower, "context deadline exceeded"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "no route to host"),
		strings.Contains(lower, "network is unreachable"),
		strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "dial tcp"),
		strings.Contains(lower, "ssh_unreachable"),
		strings.Contains(lower, "ssh_connection_refused"),
		strings.Contains(lower, "ssh_connect_timeout"),
		strings.Contains(lower, "ssh_no_route"),
		strings.Contains(lower, "ssh_connection_reset"),
		strings.Contains(lower, "ssh_connect_failed"):
		return "ssh_unreachable"
	default:
		return "ssh_skill_script_failed"
	}
}

func extractArtifactTopProcesses(rawJSON []byte) []any {
	if len(rawJSON) == 0 || !json.Valid(rawJSON) {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(rawJSON, &doc); err != nil {
		return nil
	}
	for _, key := range []string{"top_processes", "top_cpu_processes", "top_mem_processes"} {
		if list, ok := doc[key].([]any); ok && len(list) > 0 {
			if len(list) > 5 {
				return list[:5]
			}
			return list
		}
	}
	return nil
}

func firstMonitorCheckDetail(item monitorRunItemRecord) string {
	for _, c := range item.Checks {
		if d := strings.TrimSpace(c.Detail); d != "" {
			return agentserver.TrimTail(d, 240)
		}
	}
	return agentserver.TrimTail(strings.TrimSpace(item.Reason), 240)
}

func buildTCPProbeResourceSnapshot(run monitorRunRecord, item monitorRunItemRecord) monitorResourceSnapshot {
	collectedMs := item.FinishedAtMs
	if collectedMs <= 0 {
		collectedMs = run.FinishedAtMs
	}
	if collectedMs <= 0 {
		collectedMs = time.Now().UnixMilli()
	}
	var parsed struct {
		OSInfo    string `json:"os_info"`
		Summary   string `json:"summary"`
		OpenPorts []int  `json:"open_ports"`
		Series    []struct {
			Metric string  `json:"metric"`
			Value  float64 `json:"value"`
		} `json:"series"`
	}
	if len(item.ArtifactJSON) > 0 && json.Valid(item.ArtifactJSON) {
		_ = json.Unmarshal(item.ArtifactJSON, &parsed)
	}
	var respMs *float64
	var errRate *float64
	for _, s := range parsed.Series {
		v := s.Value
		switch strings.ToLower(strings.TrimSpace(s.Metric)) {
		case "response_time_ms":
			respMs = &v
		case "error_rate":
			errRate = &v
		}
	}
	reachable := len(parsed.OpenPorts) > 0 && item.Status != "critical" && item.Status != "error" && item.Status != "offline"
	if errRate == nil {
		v := 100.0
		if reachable {
			v = 0.0
		}
		errRate = &v
	}
	osInfo := strings.TrimSpace(parsed.OSInfo)
	if osInfo == "" && item.Evidence != nil {
		osInfo, _ = item.Evidence["probe_os"].(string)
	}
	reachStr := "unreachable"
	if reachable {
		reachStr = "reachable"
	}
	details := map[string]any{
		"source":       "tcp_probe",
		"probe_mode":   "tcp_reachability",
		"reachability": reachStr,
		"open_ports":   parsed.OpenPorts,
		"reason":       item.Reason,
		"detail":       firstMonitorCheckDetail(item),
	}
	if item.Evidence != nil {
		if missing, ok := item.Evidence["ssh_credential_missing"].(bool); ok && missing {
			details["ssh_credential_missing"] = true
		}
		if addr, ok := item.Evidence["machine_address"].(string); ok && strings.TrimSpace(addr) != "" {
			details["machine_address"] = strings.TrimSpace(addr)
		}
	}
	return monitorResourceSnapshot{
		Cluster:         item.Cluster,
		Instance:        item.Instance,
		AssetID:         item.AssetID,
		AssetName:       item.AssetName,
		AssetKind:       item.AssetKind,
		Strategy:        item.Strategy,
		CollectorMethod: item.CollectorMethod,
		CollectedAtMs:   collectedMs,
		RunID:           run.ID,
		Status:          item.Status,
		ResponseTimeMs:  respMs,
		ErrorRate:       errRate,
		OSInfo:          monitorMetricClampText(osInfo, 128),
		Details:         details,
	}
}

func buildRemoteMachineResourceSnapshots(
	run monitorRunRecord,
	items []monitorRunItemRecord,
	selectedSkills []platformSkillRecord,
) []monitorResourceSnapshot {
	if len(items) == 0 {
		return nil
	}
	skillCategoryByStrategy := make(map[string]string, len(selectedSkills))
	hasResourceSkill := false
	for _, sk := range selectedSkills {
		cat := strings.ToLower(strings.TrimSpace(sk.Category))
		skillCategoryByStrategy["skill:"+sk.Slug] = cat
		if cat == "resource" {
			hasResourceSkill = true
		}
	}
	snaps := make([]monitorResourceSnapshot, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Cluster) == "" || strings.TrimSpace(item.Instance) == "" || strings.TrimSpace(item.AssetID) == "" {
			continue
		}
		if item.CollectorMethod == "tcp_reachability_probe" {
			snaps = append(snaps, buildTCPProbeResourceSnapshot(run, item))
			continue
		}
		if !isRemoteMachineCollector(item.CollectorMethod) {
			continue
		}
		ext := extractInspectionMetricForItem(run, item)
		if snap, ok := buildInspectionMetricSnapshot(run, item, ext); ok {
			if snap.Details == nil {
				snap.Details = map[string]any{}
			}
			snap.Details["probe_mode"] = "ssh"
			snap.Details["reachability"] = "reachable"
			if procs := extractArtifactTopProcesses(item.ArtifactJSON); len(procs) > 0 {
				snap.Details["top_processes"] = procs
			}
			if item.Evidence != nil {
				if addr, ok := item.Evidence["machine_address"].(string); ok && strings.TrimSpace(addr) != "" {
					snap.Details["machine_address"] = strings.TrimSpace(addr)
				}
			}
			snaps = append(snaps, snap)
			continue
		}
		isHostResourceItem := item.Strategy == "skill:inspect-host" ||
			skillCategoryByStrategy[item.Strategy] == "resource" ||
			(item.Strategy == "ssh_machine" && hasResourceSkill)
		if !isHostResourceItem {
			continue
		}
		collectedMs := item.FinishedAtMs
		if collectedMs <= 0 {
			collectedMs = run.FinishedAtMs
		}
		if collectedMs <= 0 {
			collectedMs = time.Now().UnixMilli()
		}
		st := strings.ToLower(strings.TrimSpace(item.Status))
		if st == "pass" || st == "warning" {
			errRate := 0.0
			details := map[string]any{
				"source":       "ssh_probe",
				"probe_mode":   "ssh",
				"reachability": "reachable",
				"reason":       item.Reason,
				"detail":       firstMonitorCheckDetail(item),
			}
			if item.Evidence != nil {
				if addr, ok := item.Evidence["machine_address"].(string); ok && strings.TrimSpace(addr) != "" {
					details["machine_address"] = strings.TrimSpace(addr)
				}
			}
			snaps = append(snaps, monitorResourceSnapshot{
				Cluster:         item.Cluster,
				Instance:        item.Instance,
				AssetID:         item.AssetID,
				AssetName:       item.AssetName,
				AssetKind:       item.AssetKind,
				Strategy:        item.Strategy,
				CollectorMethod: item.CollectorMethod,
				CollectedAtMs:   collectedMs,
				RunID:           run.ID,
				Status:          item.Status,
				ErrorRate:       &errRate,
				Details:         details,
			})
			continue
		}
		if st != "critical" && st != "error" && st != "offline" {
			continue
		}
		errRate := 100.0
		reach := "unreachable"
		if item.Reason == "auth_failed" {
			reach = "auth_failed"
		}
		details := map[string]any{
			"source":       "ssh_probe",
			"probe_mode":   "ssh",
			"reachability": reach,
			"reason":       item.Reason,
			"detail":       firstMonitorCheckDetail(item),
		}
		if item.Evidence != nil {
			if addr, ok := item.Evidence["machine_address"].(string); ok && strings.TrimSpace(addr) != "" {
				details["machine_address"] = strings.TrimSpace(addr)
			}
		}
		snaps = append(snaps, monitorResourceSnapshot{
			Cluster:         item.Cluster,
			Instance:        item.Instance,
			AssetID:         item.AssetID,
			AssetName:       item.AssetName,
			AssetKind:       item.AssetKind,
			Strategy:        item.Strategy,
			CollectorMethod: item.CollectorMethod,
			CollectedAtMs:   collectedMs,
			RunID:           run.ID,
			Status:          item.Status,
			ErrorRate:       &errRate,
			Details:         details,
		})
	}
	return snaps
}
