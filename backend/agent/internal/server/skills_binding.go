package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	skillTargetModeAll     = "all"
	skillTargetModeTargets = "targets"
)

type skillTargetBindingRequest struct {
	TargetMode string             `json:"target_mode"`
	Targets    []monitorTargetRef `json:"targets"`
}

func defaultSkillTargetMode(scope string) string {
	if scope == "system" {
		return skillTargetModeAll
	}
	return skillTargetModeTargets
}

func normalizeSkillTargetMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case skillTargetModeAll:
		return skillTargetModeAll, true
	case skillTargetModeTargets:
		return skillTargetModeTargets, true
	default:
		return "", false
	}
}

func normalizeSkillTargetRefs(raw []monitorTargetRef) ([]monitorTargetRef, error) {
	seen := make(map[string]bool, len(raw))
	out := make([]monitorTargetRef, 0, len(raw))
	for _, t := range raw {
		cluster := strings.TrimSpace(t.Cluster)
		instance := strings.TrimSpace(t.Instance)
		if !monitorID(cluster) || !monitorID(instance) {
			return nil, fmt.Errorf("invalid_target")
		}
		key := tunnelKey(cluster, instance)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, monitorTargetRef{Cluster: cluster, Instance: instance})
	}
	sort.Slice(out, func(i, j int) bool {
		return tunnelKey(out[i].Cluster, out[i].Instance) < tunnelKey(out[j].Cluster, out[j].Instance)
	})
	return out, nil
}

// GetSkillTargetPolicy returns the persisted target_mode and bound target list
// for a Skill, falling back to defaultSkillTargetMode(scope) when no explicit
// policy row exists.
func (s *GatewayStore) GetSkillTargetPolicy(ctx context.Context, slug, scope string) (string, []monitorTargetRef, error) {
	mode := defaultSkillTargetMode(scope)
	var storedMode string
	err := s.readDB().QueryRowContext(ctx,
		`SELECT target_mode FROM platform_skill_policies WHERE skill_slug = ?`,
		slug,
	).Scan(&storedMode)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return mode, nil, err
	}
	if err == nil {
		if normalized, ok := normalizeSkillTargetMode(storedMode); ok {
			mode = normalized
		}
	}
	if mode == skillTargetModeAll {
		return skillTargetModeAll, []monitorTargetRef{}, nil
	}
	rows, err := s.readDB().QueryContext(ctx,
		`SELECT cluster, instance FROM platform_skill_target_bindings WHERE skill_slug = ? ORDER BY cluster, instance`,
		slug,
	)
	if err != nil {
		return mode, nil, err
	}
	defer rows.Close()
	targets := []monitorTargetRef{}
	for rows.Next() {
		var t monitorTargetRef
		if err := rows.Scan(&t.Cluster, &t.Instance); err != nil {
			return mode, nil, err
		}
		targets = append(targets, t)
	}
	return mode, targets, rows.Err()
}

// SkillAllowedOnTarget is the single converged authority for deciding whether
// a Skill is allowed to mount/sync/execute on (cluster, instance).
// Returns true when target_mode == "all" or (cluster, instance) is explicitly
// listed in platform_skill_target_bindings.
func (s *GatewayStore) SkillAllowedOnTarget(ctx context.Context, skill platformSkillRecord, cluster, instance string) (bool, error) {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return false, nil
	}
	mode := defaultSkillTargetMode(skill.Scope)
	var storedMode string
	err := s.readDB().QueryRowContext(ctx,
		`SELECT target_mode FROM platform_skill_policies WHERE skill_slug = ?`,
		skill.Slug,
	).Scan(&storedMode)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if normalized, ok := normalizeSkillTargetMode(storedMode); ok {
			mode = normalized
		}
	}
	if mode == skillTargetModeAll {
		return true, nil
	}
	var count int
	if err := s.readDB().QueryRowContext(ctx,
		`SELECT COUNT(1) FROM platform_skill_target_bindings WHERE skill_slug = ? AND cluster = ? AND instance = ?`,
		skill.Slug, cluster, instance,
	).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// SetSkillTargetPolicy atomically persists a Skill's target_mode and allowlist.
func (s *GatewayStore) SetSkillTargetPolicy(ctx context.Context, slug, targetMode string, targets []monitorTargetRef, actorID string) error {
	nowMs := time.Now().UnixMilli()
	actorID = strings.TrimSpace(actorID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()
	upsertSQL := gatewayUpsertSQL(gatewayUpsert{
		insert: `INSERT INTO platform_skill_policies (skill_slug, target_mode, updated_by, updated_at_ms) VALUES (?, ?, ?, ?)`,
		target: []string{"skill_slug"},
		set: []string{
			"target_mode=excluded.target_mode",
			"updated_by=excluded.updated_by",
			"updated_at_ms=excluded.updated_at_ms",
		},
	})
	if _, err := tx.ExecContext(ctx, upsertSQL, slug, targetMode, actorID, nowMs); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM platform_skill_target_bindings WHERE skill_slug = ?`, slug); err != nil {
		return err
	}
	if targetMode == skillTargetModeTargets {
		for _, t := range targets {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO platform_skill_target_bindings (skill_slug, cluster, instance, created_by, created_at_ms) VALUES (?, ?, ?, ?, ?)`,
				slug, t.Cluster, t.Instance, actorID, nowMs,
			); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// DeleteSkillTargetPolicy removes persisted policy and target bindings when a Skill is deleted.
func (s *GatewayStore) DeleteSkillTargetPolicy(ctx context.Context, slug string) {
	if s == nil || s.db == nil {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM platform_skill_target_bindings WHERE skill_slug = ?`, slug)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM platform_skill_policies WHERE skill_slug = ?`, slug)
}

func (s *GatewayStore) filterVisibleSkillTargets(auth TokenAuth, isAdmin bool, targets []monitorTargetRef) []monitorTargetRef {
	if len(targets) == 0 {
		return []monitorTargetRef{}
	}
	if isAdmin || auth.UserID == "system" {
		out := make([]monitorTargetRef, len(targets))
		copy(out, targets)
		return out
	}
	out := make([]monitorTargetRef, 0, len(targets))
	for _, t := range targets {
		if s.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
			out = append(out, t)
		}
	}
	return out
}

func (s *GatewayStore) hydrateSkillTargetPolicies(ctx context.Context, auth TokenAuth, isAdmin bool, records []platformSkillRecord) {
	if len(records) == 0 {
		return
	}
	modes := make(map[string]string)
	if rows, err := s.readDB().QueryContext(ctx, `SELECT skill_slug, target_mode FROM platform_skill_policies`); err == nil {
		for rows.Next() {
			var slug, mode string
			if rows.Scan(&slug, &mode) == nil {
				if norm, ok := normalizeSkillTargetMode(mode); ok {
					modes[slug] = norm
				}
			}
		}
		rows.Close()
	}
	bindings := make(map[string][]monitorTargetRef)
	if rows, err := s.readDB().QueryContext(ctx, `SELECT skill_slug, cluster, instance FROM platform_skill_target_bindings ORDER BY skill_slug, cluster, instance`); err == nil {
		for rows.Next() {
			var slug, cluster, instance string
			if rows.Scan(&slug, &cluster, &instance) == nil {
				bindings[slug] = append(bindings[slug], monitorTargetRef{Cluster: cluster, Instance: instance})
			}
		}
		rows.Close()
	}
	for i := range records {
		rec := &records[i]
		mode, ok := modes[rec.Slug]
		if !ok {
			mode = defaultSkillTargetMode(rec.Scope)
		}
		rec.TargetMode = mode
		if mode == skillTargetModeAll {
			rec.TargetBindings = []monitorTargetRef{}
		} else {
			rec.TargetBindings = s.filterVisibleSkillTargets(auth, isAdmin, bindings[rec.Slug])
		}
	}
}

// ListAgentReconcileSkills returns the enabled Skills that must be auto-mounted
// on (cluster, instance) when that Agent connects/reconnects, plus the set of
// restricted managed Skill slugs disallowed on this Agent (so any stale copy
// left from before an offline unbind can be removed).
func (s *GatewayStore) ListAgentReconcileSkills(ctx context.Context, cluster, instance string) ([]platformSkillRecord, map[string]bool, error) {
	modes := make(map[string]string)
	if rows, err := s.readDB().QueryContext(ctx, `SELECT skill_slug, target_mode FROM platform_skill_policies`); err == nil {
		for rows.Next() {
			var slug, mode string
			if rows.Scan(&slug, &mode) == nil {
				if norm, ok := normalizeSkillTargetMode(mode); ok {
					modes[slug] = norm
				}
			}
		}
		rows.Close()
	} else {
		return nil, nil, err
	}

	bound := make(map[string]bool)
	if rows, err := s.readDB().QueryContext(ctx,
		`SELECT skill_slug FROM platform_skill_target_bindings WHERE cluster = ? AND instance = ?`,
		cluster, instance,
	); err == nil {
		for rows.Next() {
			var slug string
			if rows.Scan(&slug) == nil {
				bound[slug] = true
			}
		}
		rows.Close()
	} else {
		return nil, nil, err
	}

	type lightSkill struct {
		slug    string
		scope   string
		enabled bool
	}
	var all []lightSkill
	rows, err := s.readDB().QueryContext(ctx, `SELECT slug, scope, enabled FROM platform_skills ORDER BY slug`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var item lightSkill
		var en int
		if err := rows.Scan(&item.slug, &item.scope, &en); err != nil {
			rows.Close()
			return nil, nil, err
		}
		item.enabled = en != 0
		all = append(all, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()

	var mountSlugs []string
	restricted := make(map[string]bool)
	for _, sk := range all {
		mode, ok := modes[sk.slug]
		if !ok {
			mode = defaultSkillTargetMode(sk.scope)
		}
		isBound := bound[sk.slug]
		if sk.enabled && (isBound || (sk.scope == "custom" && mode == skillTargetModeAll)) {
			mountSlugs = append(mountSlugs, sk.slug)
			continue
		}
		if mode == skillTargetModeTargets && !isBound {
			restricted[sk.slug] = true
		}
	}

	toMount := make([]platformSkillRecord, 0, len(mountSlugs))
	sysAuth := TokenAuth{UserID: "system"}
	for _, slug := range mountSlugs {
		rec, err := s.GetPlatformSkill(ctx, sysAuth, slug)
		if err != nil {
			continue
		}
		toMount = append(toMount, rec)
	}
	return toMount, restricted, nil
}

func (h *GatewayHub) removeSkillFromAgent(ctx context.Context, auth TokenAuth, target monitorTargetRef, slug string) error {
	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 15*time.Second)
	defer cancel()
	_, err := h.RunInternalToolCall(callCtx, target.Cluster, target.Instance, skillSyncTool, map[string]any{
		"session_id": "skill-unmount",
		"slug":       slug,
		"remove":     true,
	})
	return err
}

// reconcileAgentBoundSkills runs asynchronously whenever an Agent connects or
// reconnects so mounted custom/bound Skills survive Pod restarts and Skills
// unbound while offline are cleaned up.
func (h *GatewayHub) reconcileAgentBoundSkills(agent *GatewayAgent) {
	if agent == nil || h == nil || h.skillsStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(h.bgCtx, 45*time.Second)
	defer cancel()

	toMount, restricted, err := h.skillsStore.ListAgentReconcileSkills(ctx, agent.Cluster, agent.Instance)
	if err != nil {
		log.Printf("[gateway] agent skill reconcile lookup failed: %s err=%v", agent.Key, err)
		return
	}
	if len(toMount) == 0 && len(restricted) == 0 {
		return
	}
	sysAuth := TokenAuth{UserID: "system"}
	target := monitorTargetRef{Cluster: agent.Cluster, Instance: agent.Instance}
	for _, sk := range toMount {
		if current := h.getAgent(agent.Cluster, agent.Instance); current == nil || current != agent {
			return
		}
		if err := h.syncOneSkillToAgent(ctx, sysAuth, target, sk); err != nil {
			log.Printf("[gateway] agent skill auto-mount failed: %s slug=%s err=%v", agent.Key, sk.Slug, err)
		}
	}
	if len(restricted) == 0 {
		return
	}
	if current := h.getAgent(agent.Cluster, agent.Instance); current == nil || current != agent {
		return
	}
	inspectCtx, inspectCancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, sysAuth), 15*time.Second)
	rawOut, err := h.RunInternalToolCall(inspectCtx, agent.Cluster, agent.Instance, skillsInspectTool, map[string]any{
		"session_id": "skill-reconcile-inspect",
	})
	inspectCancel()
	if err != nil {
		return
	}
	var parsed struct {
		Skills []agentLoadedSkillInfo `json:"skills"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed) != nil {
		return
	}
	for _, loaded := range parsed.Skills {
		if !restricted[loaded.Slug] {
			continue
		}
		if current := h.getAgent(agent.Cluster, agent.Instance); current == nil || current != agent {
			return
		}
		if err := h.removeSkillFromAgent(ctx, sysAuth, target, loaded.Slug); err != nil {
			log.Printf("[gateway] agent skill auto-unmount failed: %s slug=%s err=%v", agent.Key, loaded.Slug, err)
		}
	}
}

func (h *GatewayHub) handleSkillTargetsGet(w http.ResponseWriter, r *http.Request, auth TokenAuth, slug string) {
	if !skillSlugPattern.MatchString(slug) {
		writeSkillHTTPError(w, 400, "invalid_skill_slug", "Skill 标识仅支持小写字母、数字和连字符")
		return
	}
	isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
	existing, err := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeSkillHTTPError(w, 404, "skill_not_found", "Skill 不存在")
			return
		}
		writeSkillHTTPError(w, 503, "skill_store_unavailable", "无法读取 Skill 信息")
		return
	}
	if existing.Scope == "custom" && !isAdmin && existing.OwnerID != auth.UserID {
		writeSkillHTTPError(w, 403, "skill_owner_required", "无权查看其他用户的自定义 Skill 挂载策略")
		return
	}
	mode, targets, err := h.skillsStore.GetSkillTargetPolicy(r.Context(), slug, existing.Scope)
	if err != nil {
		writeSkillHTTPError(w, 503, "skill_store_unavailable", "无法读取 Skill 挂载策略")
		return
	}
	visible := h.skillsStore.filterVisibleSkillTargets(auth, isAdmin, targets)
	writeJSONHTTP(w, map[string]any{
		"slug":        slug,
		"target_mode": mode,
		"targets":     visible,
	})
}

func (h *GatewayHub) handleSkillTargetsPut(w http.ResponseWriter, r *http.Request, auth TokenAuth, slug string) {
	var req skillTargetBindingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		writeSkillHTTPError(w, 400, "invalid_skill_targets_json", "Skill 挂载策略请求格式无效")
		return
	}
	h.executeSkillSetTargets(w, r, auth, slug, req.TargetMode, req.Targets)
}

func (h *GatewayHub) executeSkillSetTargets(
	w http.ResponseWriter,
	r *http.Request,
	auth TokenAuth,
	slug string,
	rawMode string,
	rawTargets []monitorTargetRef,
) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	auditID, startErr := h.skillsStore.StartAudit(AuditEvent{
		Action:         GatewayAction("skill:set_targets"),
		Session:        "skills-registry",
		CommandSummary: fmt.Sprintf("action=set_targets slug=%s mode=%s targets=%d", slug, strings.TrimSpace(rawMode), len(rawTargets)),
	}.withAuth(auth))
	if startErr != nil {
		writeSkillHTTPError(w, http.StatusServiceUnavailable, "audit_unavailable", "审计服务不可用，已拒绝 Skill 目标绑定变更")
		return
	}
	auditStatus := "success"
	auditErr := ""
	defer func() {
		if auditID <= 0 {
			return
		}
		if err := h.skillsStore.FinishAudit(auditID, AuditFinish{Status: auditStatus, Error: auditErr}); err != nil {
			log.Printf("[gateway] skill target binding audit finish failed: id=%d slug=%s err=%v", auditID, slug, err)
		}
	}()
	fail := func(status int, code, msg string) {
		auditStatus = "error"
		auditErr = code
		writeSkillHTTPError(w, status, code, msg)
	}

	if !skillSlugPattern.MatchString(slug) {
		fail(400, "invalid_skill_slug", "Skill 标识仅支持小写字母、数字和连字符")
		return
	}
	nextMode, ok := normalizeSkillTargetMode(rawMode)
	if !ok {
		fail(400, "invalid_target_mode", "挂载模式仅支持 all 或 targets")
		return
	}
	cleanTargets, err := normalizeSkillTargetRefs(rawTargets)
	if err != nil {
		fail(400, "invalid_target", "目标集群/实例格式无效")
		return
	}
	if nextMode == skillTargetModeAll {
		cleanTargets = []monitorTargetRef{}
	}

	isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
	existing, err := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(404, "skill_not_found", "Skill 不存在")
			return
		}
		fail(503, "skill_store_unavailable", "无法读取 Skill 信息")
		return
	}
	if existing.Scope == "system" && !isAdmin {
		fail(403, "system_skill_admin_required", "仅平台管理员可修改系统 Skill 的挂载范围")
		return
	}
	if existing.Scope == "custom" && !isAdmin && existing.OwnerID != auth.UserID {
		fail(403, "skill_owner_required", "无权修改其他用户的自定义 Skill 挂载策略")
		return
	}
	if nextMode == skillTargetModeAll && !isAdmin {
		fail(403, "skill_all_targets_admin_required", "仅平台管理员可将 Skill 挂载范围设为全部 Agent")
		return
	}
	if !isAdmin {
		for _, t := range cleanTargets {
			if !h.skillsStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
				fail(403, "skill_target_forbidden", fmt.Sprintf("当前账号无权向目标 %s/%s 挂载 Skill", t.Cluster, t.Instance))
				return
			}
		}
	}

	prevMode, prevTargets, err := h.skillsStore.GetSkillTargetPolicy(r.Context(), slug, existing.Scope)
	if err != nil {
		fail(503, "skill_policy_read_failed", "读取原挂载策略失败")
		return
	}

	if err := h.skillsStore.SetSkillTargetPolicy(r.Context(), slug, nextMode, cleanTargets, auth.UserID); err != nil {
		fail(503, "skill_policy_save_failed", "保存 Skill 挂载策略失败")
		return
	}

	prevSet := make(map[string]monitorTargetRef, len(prevTargets))
	for _, t := range prevTargets {
		prevSet[tunnelKey(t.Cluster, t.Instance)] = t
	}
	nextSet := make(map[string]monitorTargetRef, len(cleanTargets))
	for _, t := range cleanTargets {
		nextSet[tunnelKey(t.Cluster, t.Instance)] = t
	}

	candidates := make(map[string]monitorTargetRef)
	for _, t := range prevTargets {
		candidates[tunnelKey(t.Cluster, t.Instance)] = t
	}
	for _, t := range cleanTargets {
		candidates[tunnelKey(t.Cluster, t.Instance)] = t
	}
	for _, online := range h.ListTargets() {
		if !isAdmin && !h.skillsStore.UserCanUseTarget(auth.UserID, online.Cluster, online.Instance) {
			continue
		}
		candidates[tunnelKey(online.Cluster, online.Instance)] = monitorTargetRef{
			Cluster:  online.Cluster,
			Instance: online.Instance,
		}
	}

	keys := make([]string, 0, len(candidates))
	for k := range candidates {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	results := make([]skillSyncTargetResult, 0, len(keys))
	for _, k := range keys {
		t := candidates[k]
		_, inPrev := prevSet[k]
		_, inNext := nextSet[k]
		wasAllowed := prevMode == skillTargetModeAll || inPrev
		nowAllowed := nextMode == skillTargetModeAll || inNext
		online := h.getAgent(t.Cluster, t.Instance) != nil

		switch {
		case nowAllowed:
			// For mode=all, only reconcile online targets; for mode=targets, report every selected target.
			if nextMode == skillTargetModeAll && !online {
				continue
			}
			if !online {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "mount", Status: "offline",
					Detail: "目标 Agent 当前离线，上线重连后将自动挂载",
				})
				continue
			}
			if !existing.Enabled {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "mount", Status: "skipped",
					Detail: "Skill 当前已停用，启用后将同步",
				})
				continue
			}
			if err := h.syncOneSkillToAgent(r.Context(), auth, t, existing); err != nil {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "mount", Status: "error",
					Detail: trimTail(sanitizeSecretText(err.Error()), 200),
				})
			} else {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "mount", SyncedCount: 1, Status: "ok",
					Detail: fmt.Sprintf("已挂载至 /root/.agent/skills/%s", slug),
				})
			}

		case wasAllowed && !nowAllowed:
			if !online {
				if inPrev {
					results = append(results, skillSyncTargetResult{
						Cluster: t.Cluster, Instance: t.Instance, Action: "unmount", Status: "offline",
						Detail: "目标 Agent 当前离线，上线重连后将自动卸载",
					})
				}
				continue
			}
			if err := h.removeSkillFromAgent(r.Context(), auth, t, slug); err != nil {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "unmount", Status: "error",
					Detail: trimTail(sanitizeSecretText(err.Error()), 200),
				})
			} else {
				results = append(results, skillSyncTargetResult{
					Cluster: t.Cluster, Instance: t.Instance, Action: "unmount", SyncedCount: 0, Status: "ok",
					Detail: fmt.Sprintf("已从 Agent 卸载 /root/.agent/skills/%s", slug),
				})
			}
		}
	}

	updated, err := h.skillsStore.GetPlatformSkill(r.Context(), auth, slug)
	if err != nil {
		updated = existing
		updated.TargetMode = nextMode
		updated.TargetBindings = cleanTargets
	}
	writeJSONHTTP(w, map[string]any{
		"skill":       updated,
		"target_mode": nextMode,
		"targets":     cleanTargets,
		"results":     results,
	})
}

func (h *GatewayHub) handleSkillActionRun(
	w http.ResponseWriter,
	r *http.Request,
	auth TokenAuth,
	slug string,
	requestedTargets []monitorTargetRef,
	prompt string,
) (int, string, string) {
	if !skillSlugPattern.MatchString(slug) {
		return 400, "invalid_skill_slug", "Skill 标识仅支持小写字母、数字和连字符"
	}
	sk, err := h.skillsStore.GetPlatformSkill(r.Context(), auth, slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 404, "skill_not_found", "Skill 不存在或无权访问"
		}
		return 503, "skill_store_unavailable", "读取 Skill 失败"
	}
	if !sk.Enabled || !skillAllowedForMonitorRun(sk, auth, "manual", false) {
		return 400, "unknown_skill", unknownSkillMessage([]string{slug})
	}
	cleanPrompt, ok := validateInspectionFreeText(prompt, maxInspectionPromptBytes)
	if !ok {
		return 400, "invalid_prompt", "巡检提示词过长（上限 8 KiB）或包含非法字符"
	}
	plan := monitorRunPlan{
		TriggerKind: "manual",
		TriggeredBy: auth.UserID,
		Auth:        auth,
		ScopeMode:   "all_online",
		Skills:      []string{sk.Slug},
		Prompt:      cleanPrompt,
	}
	if len(requestedTargets) > 0 {
		cleanTargets, err := normalizeSkillTargetRefs(requestedTargets)
		if err != nil {
			return 400, "invalid_target", "目标集群/实例格式无效"
		}
		for _, t := range cleanTargets {
			if !h.skillsStore.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
				return 403, "monitor_target_forbidden", "当前账号无权巡检所选目标"
			}
			allowed, err := h.skillsStore.SkillAllowedOnTarget(r.Context(), sk, t.Cluster, t.Instance)
			if err != nil {
				return 503, "skill_policy_check_failed", "校验 Skill 挂载策略失败"
			}
			if !allowed {
				return 400, "skill_target_not_bound", fmt.Sprintf("Skill %q 未挂载到目标 %s/%s，请先将其挂载到该 Agent", sk.Slug, t.Cluster, t.Instance)
			}
		}
		plan.ScopeMode = "targets"
		plan.Targets = cleanTargets
	} else {
		resolved := h.resolveMonitorPlanTargets(r.Context(), plan)
		if len(resolved) > 0 {
			anyAllowed := false
			for _, t := range resolved {
				if allowed, err := h.skillsStore.SkillAllowedOnTarget(r.Context(), sk, t.Cluster, t.Instance); err == nil && allowed {
					anyAllowed = true
					break
				}
			}
			if !anyAllowed {
				return 400, "skill_target_not_bound", fmt.Sprintf("Skill %q 尚未挂载到任何当前在线的目标 Agent", sk.Slug)
			}
		}
	}
	run, items, err := h.ExecuteMonitorRun(r.Context(), plan)
	if err != nil {
		return 503, "monitor_run_failed", "Skill 执行任务下发或持久化失败"
	}
	writeJSONHTTP(w, map[string]any{"run": run, "items": items})
	return 200, "", ""
}

// validateSkillsAllowedOnMonitorTargets enforces SkillAllowedOnTarget for
// explicit target runs/schedules and rejects fleet-wide runs when a selected
// Skill is not mounted on any resolved target.
func (h *GatewayHub) validateSkillsAllowedOnMonitorTargets(
	ctx context.Context,
	auth TokenAuth,
	slugs []string,
	scopeMode string,
	targets []monitorTargetRef,
) (int, string, string) {
	if len(slugs) == 0 || len(targets) == 0 {
		return 0, "", ""
	}
	lookupAuth := auth
	if lookupAuth.UserID == "" {
		lookupAuth.UserID = "system"
	}
	for _, slug := range slugs {
		sk, err := h.skillsStore.GetPlatformSkill(ctx, lookupAuth, slug)
		if err != nil {
			continue
		}
		if scopeMode == "targets" {
			for _, t := range targets {
				allowed, err := h.skillsStore.SkillAllowedOnTarget(ctx, sk, t.Cluster, t.Instance)
				if err != nil {
					return 503, "skill_policy_check_failed", "校验 Skill 挂载策略失败"
				}
				if !allowed {
					return 400, "skill_target_not_bound", fmt.Sprintf("Skill %q 未挂载到目标 %s/%s，请先在插件中心将其挂载到该 Agent", sk.Slug, t.Cluster, t.Instance)
				}
			}
		} else {
			anyAllowed := false
			for _, t := range targets {
				allowed, err := h.skillsStore.SkillAllowedOnTarget(ctx, sk, t.Cluster, t.Instance)
				if err != nil {
					return 503, "skill_policy_check_failed", "校验 Skill 挂载策略失败"
				}
				if allowed {
					anyAllowed = true
					break
				}
			}
			if !anyAllowed {
				return 400, "skill_target_not_bound", fmt.Sprintf("Skill %q 尚未挂载到当前范围内的任何目标 Agent", sk.Slug)
			}
		}
	}
	return 0, "", ""
}
