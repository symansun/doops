package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const (
	cpActionSystemRemoveWebsite = "business_system.remove_website"
	cpActionSystemAddWebsite    = "business_system.add_website"
	cpActionSystemDelete        = "business_system.delete"
	cpActionCatalogCreate       = "catalog.create"
	cpActionCatalogDelete       = "catalog.delete"
	cpActionMachineDelete       = "machine.delete"
	cpActionScheduleToggle      = "monitor_schedule.toggle"
	cpActionMonitorRuleDelete   = "monitor_rule.delete"
)

type controlPlaneAIFindingContext struct {
	Source        string   `json:"source,omitempty"`
	RunID         string   `json:"run_id,omitempty"`
	SkillSlug     string   `json:"skill_slug,omitempty"`
	Cluster       string   `json:"cluster,omitempty"`
	Instance      string   `json:"instance,omitempty"`
	CheckID       string   `json:"check_id,omitempty"`
	CheckName     string   `json:"check_name,omitempty"`
	Status        string   `json:"status,omitempty"`
	Detail        string   `json:"detail,omitempty"`
	ExtractedURLs []string `json:"extracted_urls,omitempty"`
}

type controlPlaneAIPlanRequest struct {
	Message string                        `json:"message"`
	Finding *controlPlaneAIFindingContext `json:"finding,omitempty"`
}

type controlPlaneRetestHint struct {
	Skill    string `json:"skill"`
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
	Label    string `json:"label"`
}

type controlPlaneAIPlan struct {
	Action           string                  `json:"action"`
	Title            string                  `json:"title"`
	Summary          string                  `json:"summary"`
	Risk             string                  `json:"risk"` // low | medium | high
	Permitted        bool                    `json:"permitted"`
	PermissionReason string                  `json:"permission_reason,omitempty"`
	ExpectedRevision *int64                  `json:"expected_revision,omitempty"`
	Params           map[string]any          `json:"params"`
	Diff             map[string]any          `json:"diff,omitempty"`
	Impact           []string                `json:"impact"`
	Warnings         []string                `json:"warnings,omitempty"`
	RetestHint       *controlPlaneRetestHint `json:"retest_hint,omitempty"`
}

type controlPlaneAIPlanResponse struct {
	OK          bool                 `json:"ok"`
	Planner     string               `json:"planner"` // llm | deterministic
	Model       string               `json:"model,omitempty"`
	Explanation string               `json:"explanation"`
	Plans       []controlPlaneAIPlan `json:"plans"`
	Usage       *terminalAIUsage     `json:"usage,omitempty"`
}

type controlPlaneAIExecuteRequest struct {
	Action           string         `json:"action"`
	ExpectedRevision *int64         `json:"expected_revision,omitempty"`
	Params           map[string]any `json:"params"`
}

type controlPlaneAIExecuteResponse struct {
	OK               bool                    `json:"ok"`
	Action           string                  `json:"action"`
	Summary          string                  `json:"summary"`
	PreviousRevision *int64                  `json:"previous_revision,omitempty"`
	Revision         *int64                  `json:"revision,omitempty"`
	Verified         bool                    `json:"verified"`
	Details          map[string]any          `json:"details,omitempty"`
	RetestHint       *controlPlaneRetestHint `json:"retest_hint,omitempty"`
}

type controlPlaneProposalDraft struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type controlPlaneInventorySnapshot struct {
	IsAdmin     bool
	Systems     []inventoryBusinessSystem
	Catalog     map[string][]catalogRow
	Machines    []controlPlaneMachineSummary
	Schedules   []monitorScheduleRecord
	Credentials []agentserver.InventorySearchItem
}

type controlPlaneMachineSummary struct {
	AssetID  string   `json:"asset_id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Address  string   `json:"address"`
	Cluster  string   `json:"cluster"`
	Instance string   `json:"instance"`
	Revision int64    `json:"revision"`
	Tags     []string `json:"tags"`
}

var cpURLRegexp = regexp.MustCompile(`https?://[^\s<>"'()（）\],;，。；]+`)

func extractHTTPURLsFromTexts(texts ...string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	for _, text := range texts {
		for _, raw := range cpURLRegexp.FindAllString(text, -1) {
			trimmed := strings.TrimRight(raw, ".,;:!?）)]。，；")
			norm, ok := normalizeControlPlaneWebsiteURL(trimmed)
			if !ok || seen[norm.Canonical] {
				continue
			}
			seen[norm.Canonical] = true
			out = append(out, norm.Canonical)
		}
	}
	return out
}

type cpNormalizedWebsite struct {
	Scheme    string
	Domain    string
	Path      string
	Canonical string
}

func normalizeControlPlaneWebsiteURL(raw string) (cpNormalizedWebsite, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return cpNormalizedWebsite{}, false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return cpNormalizedWebsite{}, false
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return cpNormalizedWebsite{}, false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if !agentserver.CatalogHost(host) || parsed.Port() != "" {
		return cpNormalizedWebsite{}, false
	}
	p := strings.TrimSpace(parsed.Path)
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, ", \t\r\n?#@\\%") {
		return cpNormalizedWebsite{}, false
	}
	return cpNormalizedWebsite{
		Scheme:    scheme,
		Domain:    host,
		Path:      p,
		Canonical: scheme + "://" + host + p,
	}, true
}

func loadControlPlaneInventorySnapshot(ctx context.Context, h *GatewayHub, auth TokenAuth) controlPlaneInventorySnapshot {
	snap := controlPlaneInventorySnapshot{
		Catalog: map[string][]catalogRow{},
	}
	if h == nil {
		return snap
	}
	if h.monitorStore != nil {
		snap.IsAdmin = h.monitorStore.UserIsPlatformAdmin(auth.UserID)
		if scheds, err := h.monitorStore.ListMonitorSchedules(ctx); err == nil {
			snap.Schedules = filterVisibleMonitorSchedulesWithTargetStore(h.targetStore, auth, snap.IsAdmin, scheds)
		}
	}
	if bizStore := resolveBusinessInventoryStore(h); bizStore != nil {
		if systems, err := bizStore.ListBusinessInventory(ctx, auth); err == nil {
			snap.Systems = systems
		}
	}
	if catStore := resolveResourceCatalogStore(h); catStore != nil {
		for _, kind := range []string{"database", "image", "repository"} {
			if rows, err := catStore.ListCatalogRows(ctx, auth, kind, nil); err == nil && len(rows) > 0 {
				snap.Catalog[kind] = rows
			}
		}
	}
	if machStore := resolveMachineInventoryStore(h); machStore != nil {
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/assets/machines", nil); err == nil {
			if raw, err := machStore.ReadMachineInventory(req, auth); err == nil {
				if encoded, err := json.Marshal(raw); err == nil {
					var decoded struct {
						Machines []controlPlaneMachineSummary `json:"machines"`
					}
					if json.Unmarshal(encoded, &decoded) == nil {
						snap.Machines = decoded.Machines
					}
				}
			}
		}
	}
	if credSearch, err := executeUserScopedInventorySearch(ctx, h, auth, agentserver.InventorySearchRequest{
		Kinds:             []string{"credential"},
		UnboundedInternal: true,
	}); err == nil {
		snap.Credentials = credSearch.Items
	}
	return snap
}

func cpParamString(params map[string]any, key string) string {
	if params == nil {
		return ""
	}
	v, _ := params[key].(string)
	return strings.TrimSpace(v)
}

func cpParamBool(params map[string]any, key string) (bool, bool) {
	if params == nil {
		return false, false
	}
	v, ok := params[key].(bool)
	return v, ok
}

func cpParamStringSlice(params map[string]any, key string) []string {
	if params == nil {
		return nil
	}
	raw, ok := params[key]
	if !ok || raw == nil {
		return nil
	}
	switch typed := raw.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		if strings.TrimSpace(typed) != "" {
			return []string{strings.TrimSpace(typed)}
		}
	}
	return nil
}

func verifyControlPlaneProposal(snap controlPlaneInventorySnapshot, draft controlPlaneProposalDraft) ([]controlPlaneAIPlan, string) {
	switch strings.TrimSpace(draft.Action) {
	case cpActionSystemRemoveWebsite:
		rawURL := cpParamString(draft.Params, "url")
		norm, ok := normalizeControlPlaneWebsiteURL(rawURL)
		if !ok {
			return nil, "未能识别有效的 HTTP/HTTPS 网站 URL"
		}
		wantID := cpParamString(draft.Params, "asset_id")
		wantCluster := cpParamString(draft.Params, "cluster")
		wantInstance := cpParamString(draft.Params, "instance")
		deleteEmpty, _ := cpParamBool(draft.Params, "delete_empty_system")

		var plans []controlPlaneAIPlan
		for _, sys := range snap.Systems {
			if wantID != "" && sys.AssetID != wantID {
				continue
			}
			for _, w := range sys.Websites {
				if websiteCanonicalIdentity(w) != norm.Canonical {
					continue
				}
				if wantCluster != "" && (w.Cluster != wantCluster || w.Instance != wantInstance) {
					continue
				}
				rev := sys.Revision
				remSites := len(sys.Websites) - 1
				becomesEmpty := remSites == 0 && len(sys.Deployments) == 0
				impact := []string{
					fmt.Sprintf("下次 inspect-app-web 巡检将不再探活 %s", norm.Canonical),
				}
				if w.Cluster != "" {
					impact = append(impact, fmt.Sprintf("目标 %s/%s 的 target.json 将自动移除该站点条目", w.Cluster, w.Instance))
				}
				if deleteEmpty && becomesEmpty {
					impact = append(impact, fmt.Sprintf("业务系统「%s」（%s）已无其他站点与部署，将一并删除整套系统", sys.Name, sys.AssetID))
				} else {
					impact = append(impact, fmt.Sprintf("业务系统「%s」（%s）内其余 %d 个网站与 %d 条部署不受影响，历史巡检报告保留", sys.Name, sys.AssetID, remSites, len(sys.Deployments)))
				}
				var warnings []string
				if becomesEmpty && !deleteEmpty {
					warnings = append(warnings, "移除该站点后，业务系统将剩余 0 个网站与 0 条部署；默认保留系统本身，如需一并删除可另行确认删除业务系统。")
				}
				plan := controlPlaneAIPlan{
					Action:           cpActionSystemRemoveWebsite,
					Title:            fmt.Sprintf("移除网站探活入口：%s", norm.Canonical),
					Summary:          fmt.Sprintf("从业务系统「%s」（%s）移除网站 %s", sys.Name, sys.AssetID, norm.Canonical),
					Risk:             "medium",
					Permitted:        snap.IsAdmin,
					ExpectedRevision: &rev,
					Params: map[string]any{
						"asset_id":            sys.AssetID,
						"url":                 norm.Canonical,
						"cluster":             w.Cluster,
						"instance":            w.Instance,
						"delete_empty_system": deleteEmpty && becomesEmpty,
					},
					Diff: map[string]any{
						"system_id":                sys.AssetID,
						"system_name":              sys.Name,
						"remove_website":           w,
						"remaining_websites_count": remSites,
						"deployments_count":        len(sys.Deployments),
					},
					Impact:   impact,
					Warnings: warnings,
				}
				if !snap.IsAdmin {
					plan.PermissionReason = "当前账号不是平台管理员，无权修改业务系统与网站台账；请联系平台管理员执行。"
				}
				if w.Cluster != "" && w.Instance != "" {
					plan.RetestHint = &controlPlaneRetestHint{
						Skill:    "inspect-app-web",
						Cluster:  w.Cluster,
						Instance: w.Instance,
						Label:    fmt.Sprintf("对 %s/%s 重跑 Web 探活巡检", w.Cluster, w.Instance),
					}
				}
				plans = append(plans, plan)
				if becomesEmpty && !deleteEmpty {
					delPlan := controlPlaneAIPlan{
						Action:           cpActionSystemDelete,
						Title:            fmt.Sprintf("连同业务系统一并删除：%s", sys.Name),
						Summary:          fmt.Sprintf("业务系统「%s」（%s）下仅剩该站点且无部署，可改为删除整套业务系统", sys.Name, sys.AssetID),
						Risk:             "high",
						Permitted:        snap.IsAdmin,
						ExpectedRevision: &rev,
						Params: map[string]any{
							"asset_id": sys.AssetID,
						},
						Diff: map[string]any{
							"delete_system_id":   sys.AssetID,
							"delete_system_name": sys.Name,
							"websites_count":     len(sys.Websites),
							"deployments_count":  len(sys.Deployments),
						},
						Impact: []string{
							fmt.Sprintf("永久删除业务系统「%s」（%s）及其名下网站入口 %s", sys.Name, sys.AssetID, norm.Canonical),
						},
					}
					if !snap.IsAdmin {
						delPlan.PermissionReason = plan.PermissionReason
					}
					delPlan.RetestHint = plan.RetestHint
					plans = append(plans, delPlan)
				}
			}
		}
		if len(plans) == 0 {
			return nil, fmt.Sprintf("在当前账号可见的业务系统台账中未找到网站 %s。", norm.Canonical)
		}
		return plans, ""

	case cpActionSystemDelete:
		assetID := cpParamString(draft.Params, "asset_id")
		for _, sys := range snap.Systems {
			if sys.AssetID != assetID {
				continue
			}
			rev := sys.Revision
			plan := controlPlaneAIPlan{
				Action:           cpActionSystemDelete,
				Title:            fmt.Sprintf("删除业务系统：%s", sys.Name),
				Summary:          fmt.Sprintf("删除业务系统「%s」（%s），含 %d 个网站入口与 %d 条部署", sys.Name, sys.AssetID, len(sys.Websites), len(sys.Deployments)),
				Risk:             "high",
				Permitted:        snap.IsAdmin,
				ExpectedRevision: &rev,
				Params:           map[string]any{"asset_id": sys.AssetID},
				Diff: map[string]any{
					"delete_system_id":   sys.AssetID,
					"delete_system_name": sys.Name,
					"websites_count":     len(sys.Websites),
					"deployments_count":  len(sys.Deployments),
				},
				Impact: []string{
					fmt.Sprintf("永久删除业务系统「%s」（%s）及其全部网站入口与部署关联", sys.Name, sys.AssetID),
				},
			}
			if !snap.IsAdmin {
				plan.PermissionReason = "当前账号不是平台管理员，无权删除业务系统。"
			}
			return []controlPlaneAIPlan{plan}, ""
		}
		return nil, fmt.Sprintf("未找到业务系统 %q。", assetID)

	case cpActionCatalogDelete:
		kind := cpParamString(draft.Params, "kind")
		id := cpParamString(draft.Params, "id")
		if kind == "website" {
			return nil, "网站资产已收敛到业务系统，请使用移除业务系统网站操作。"
		}
		for _, row := range snap.Catalog[kind] {
			if row.ID != id {
				continue
			}
			rev := row.Revision
			impact := []string{fmt.Sprintf("将删除 %s 目录资产「%s」（id=%s）", row.Kind, row.Name, row.ID)}
			if row.Cluster != "" {
				impact = append(impact, fmt.Sprintf("目标 %s/%s 的巡检输入与 target.json 将同步移除该资产", row.Cluster, row.Instance))
			}
			return []controlPlaneAIPlan{{
				Action:           cpActionCatalogDelete,
				Title:            fmt.Sprintf("删除目录资产：%s", row.Name),
				Summary:          fmt.Sprintf("删除 %s 资产「%s」（%s）", row.Kind, row.Name, row.ID),
				Risk:             "medium",
				Permitted:        true,
				ExpectedRevision: &rev,
				Params:           map[string]any{"kind": row.Kind, "id": row.ID},
				Diff:             map[string]any{"delete_record": row},
				Impact:           impact,
			}}, ""
		}
		return nil, fmt.Sprintf("未在 %q 目录中找到资产 %q。", kind, id)

	case cpActionMachineDelete:
		ids := cpParamStringSlice(draft.Params, "asset_ids")
		if single := cpParamString(draft.Params, "asset_id"); single != "" && len(ids) == 0 {
			ids = []string{single}
		}
		matched := make([]controlPlaneMachineSummary, 0, len(ids))
		matchedIDs := make([]string, 0, len(ids))
		for _, want := range ids {
			for _, m := range snap.Machines {
				if m.AssetID == want {
					matched = append(matched, m)
					matchedIDs = append(matchedIDs, m.AssetID)
					break
				}
			}
		}
		if len(matched) == 0 {
			return nil, "未在机器台账中找到匹配的机器资产。"
		}
		plan := controlPlaneAIPlan{
			Action:    cpActionMachineDelete,
			Title:     fmt.Sprintf("删除 %d 台机器资产", len(matched)),
			Summary:   fmt.Sprintf("从机器台账删除 %s", strings.Join(matchedIDs, "、")),
			Risk:      "high",
			Permitted: snap.IsAdmin,
			Params:    map[string]any{"asset_ids": matchedIDs},
			Diff:      map[string]any{"delete_machines": matched},
			Impact: []string{
				fmt.Sprintf("永久删除 %d 台机器资产并级联清理其标签、受管 SSH 凭据绑定与节点关联", len(matched)),
			},
		}
		if !snap.IsAdmin {
			plan.PermissionReason = "当前账号不是平台管理员，无权删除机器资产。"
		}
		return []controlPlaneAIPlan{plan}, ""

	case cpActionScheduleToggle:
		schedID := cpParamString(draft.Params, "id")
		enabled, hasEnabled := cpParamBool(draft.Params, "enabled")
		if !hasEnabled {
			return nil, "缺少定时巡检目标启用状态（enabled）。"
		}
		for _, sc := range snap.Schedules {
			if sc.ID != schedID {
				continue
			}
			verb := "启用"
			if !enabled {
				verb = "暂停"
			}
			plan := controlPlaneAIPlan{
				Action:    cpActionScheduleToggle,
				Title:     fmt.Sprintf("%s定时巡检：%s", verb, sc.Name),
				Summary:   fmt.Sprintf("将定时巡检「%s」（%s）切换为%s", sc.Name, sc.ID, verb),
				Risk:      "low",
				Permitted: snap.IsAdmin,
				Params:    map[string]any{"id": sc.ID, "enabled": enabled},
				Diff:      map[string]any{"schedule_id": sc.ID, "name": sc.Name, "before_enabled": sc.Enabled, "after_enabled": enabled},
				Impact:    []string{fmt.Sprintf("定时巡检「%s」将立即变为%s状态", sc.Name, verb)},
			}
			if !snap.IsAdmin {
				plan.PermissionReason = "当前账号不是平台管理员，无权启停定时巡检计划。"
			}
			return []controlPlaneAIPlan{plan}, ""
		}
		return nil, fmt.Sprintf("未找到定时巡检计划 %q。", schedID)

	case cpActionMonitorRuleDelete:
		cluster := cpParamString(draft.Params, "cluster")
		instance := cpParamString(draft.Params, "instance")
		assetType := cpParamString(draft.Params, "type")
		assetID := cpParamString(draft.Params, "asset_id")
		origin := cpParamString(draft.Params, "origin")
		metric := cpParamString(draft.Params, "metric")
		ns := cpParamString(draft.Params, "namespace")
		deviceID := cpParamString(draft.Params, "device_id")
		if cluster == "" || instance == "" || assetType == "" || assetID == "" || origin == "" || metric == "" {
			return nil, "删除告警规则需要完整的 target、type、asset_id、origin 与 metric。"
		}
		plan := controlPlaneAIPlan{
			Action:    cpActionMonitorRuleDelete,
			Title:     fmt.Sprintf("删除指标告警规则：%s (%s)", metric, assetID),
			Summary:   fmt.Sprintf("删除目标 %s/%s 上 %s/%s 的 %s 告警规则", cluster, instance, assetType, assetID, metric),
			Risk:      "medium",
			Permitted: snap.IsAdmin,
			Params: map[string]any{
				"cluster":   cluster,
				"instance":  instance,
				"type":      assetType,
				"asset_id":  assetID,
				"namespace": ns,
				"origin":    origin,
				"metric":    metric,
				"device_id": deviceID,
			},
			Diff:   map[string]any{"delete_rule": draft.Params},
			Impact: []string{"删除后不再针对该指标序列触发阈值告警"},
		}
		if !snap.IsAdmin {
			plan.PermissionReason = "当前账号不是平台管理员，无权删除指标告警规则。"
		}
		return []controlPlaneAIPlan{plan}, ""

	default:
		return nil, fmt.Sprintf("不支持的控制面动作 %q。", draft.Action)
	}
}

func isDeleteOrRemoveIntent(msg string) bool {
	lower := strings.ToLower(msg)
	for _, kw := range []string{"删除", "删掉", "不要了", "移除", "去掉", "清理", "下线", "别监控", "不再监控", "delete", "remove", "drop"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func deterministicControlPlanePlanFallback(req controlPlaneAIPlanRequest, snap controlPlaneInventorySnapshot) ([]controlPlaneAIPlan, string) {
	texts := []string{req.Message}
	var wantCluster, wantInstance string
	if req.Finding != nil {
		texts = append(texts, req.Finding.CheckName, req.Finding.Detail)
		texts = append(texts, req.Finding.ExtractedURLs...)
		wantCluster = strings.TrimSpace(req.Finding.Cluster)
		wantInstance = strings.TrimSpace(req.Finding.Instance)
	}
	urls := extractHTTPURLsFromTexts(texts...)
	if len(urls) > 0 && isDeleteOrRemoveIntent(req.Message) {
		var allPlans []controlPlaneAIPlan
		for _, u := range urls {
			plans, _ := verifyControlPlaneProposal(snap, controlPlaneProposalDraft{
				Action: cpActionSystemRemoveWebsite,
				Params: map[string]any{
					"url":      u,
					"cluster":  wantCluster,
					"instance": wantInstance,
				},
			})
			if len(plans) == 0 && wantCluster != "" {
				// Retry without cluster constraint if website is unbound or moved.
				plans, _ = verifyControlPlaneProposal(snap, controlPlaneProposalDraft{
					Action: cpActionSystemRemoveWebsite,
					Params: map[string]any{"url": u},
				})
			}
			allPlans = append(allPlans, plans...)
		}
		if len(allPlans) > 0 {
			return allPlans, fmt.Sprintf("已定位到对应网站探活资产，请核对影响面后点击「确认执行」。")
		}
		return nil, fmt.Sprintf("未在当前账号可见的业务系统台账中找到站点 %s（可能已移除或归属未授权目标）。", strings.Join(urls, "、"))
	}

	if isDeleteOrRemoveIntent(req.Message) {
		for _, m := range snap.Machines {
			if (m.AssetID != "" && strings.Contains(req.Message, m.AssetID)) || (m.Address != "" && strings.Contains(req.Message, m.Address)) {
				plans, _ := verifyControlPlaneProposal(snap, controlPlaneProposalDraft{
					Action: cpActionMachineDelete,
					Params: map[string]any{"asset_ids": []string{m.AssetID}},
				})
				if len(plans) > 0 {
					return plans, fmt.Sprintf("已定位到机器资产「%s」（%s），请核对后确认删除。", m.Name, m.AssetID)
				}
			}
		}
	}
	return nil, ""
}

func executeControlPlaneAction(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	req controlPlaneAIExecuteRequest,
) (controlPlaneAIExecuteResponse, int, string, string) {
	switch strings.TrimSpace(req.Action) {
	case cpActionSystemRemoveWebsite:
		bizStore := resolveBusinessInventoryStore(h)
		if bizStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "business_inventory_backend_unsupported", "业务系统存储后端不可用"
		}
		assetID := cpParamString(req.Params, "asset_id")
		rawURL := cpParamString(req.Params, "url")
		norm, ok := normalizeControlPlaneWebsiteURL(rawURL)
		if !agentserver.SafeMachineID(assetID) || !ok {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_control_plane_params", "缺少有效的 asset_id 或网站 url"
		}
		if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_revision", "执行业务系统变更必须提供 expected_revision"
		}
		systems, err := bizStore.ListBusinessInventory(ctx, auth)
		if err != nil {
			p := businessProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}
		var targetSys *inventoryBusinessSystem
		for i := range systems {
			if systems[i].AssetID == assetID {
				targetSys = &systems[i]
				break
			}
		}
		if targetSys == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotFound, "system_not_found", "业务系统不存在或当前账号无权查看"
		}
		var removed *inventoryBusinessWebsite
		remaining := make([]inventoryBusinessWebsite, 0, len(targetSys.Websites))
		for _, w := range targetSys.Websites {
			if removed == nil && websiteCanonicalIdentity(w) == norm.Canonical {
				wCopy := w
				removed = &wCopy
				continue
			}
			remaining = append(remaining, w)
		}
		if removed == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotFound, "website_not_found", fmt.Sprintf("业务系统 %s 中不存在网站 %s", assetID, norm.Canonical)
		}

		deleteEmpty, _ := cpParamBool(req.Params, "delete_empty_system")
		willDelete := deleteEmpty && len(remaining) == 0 && len(targetSys.Deployments) == 0
		prevRev := *req.ExpectedRevision
		var postReq businessInventoryRequest
		if willDelete {
			postReq = businessInventoryRequest{
				Action:           "delete",
				AssetID:          targetSys.AssetID,
				ExpectedRevision: &prevRev,
			}
		} else {
			active := targetSys.Active
			postReq = businessInventoryRequest{
				Action:           "update",
				ExpectedRevision: &prevRev,
				System: &businessSystemInput{
					AssetID:  targetSys.AssetID,
					Name:     targetSys.Name,
					Owner:    targetSys.Owner,
					Active:   &active,
					Websites: remaining,
					// Deployments omitted (nil) to preserve existing deployments & verified_at.
				},
			}
		}
		if _, err := bizStore.PostBusinessInventory(ctx, auth, postReq, nil); err != nil {
			p := businessProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}

		// Read-after-write verify.
		afterSystems, verifyErr := bizStore.ListBusinessInventory(ctx, auth)
		verified := false
		var newRev *int64
		if verifyErr == nil {
			var foundSys *inventoryBusinessSystem
			for i := range afterSystems {
				if afterSystems[i].AssetID == assetID {
					foundSys = &afterSystems[i]
					break
				}
			}
			if willDelete {
				verified = foundSys == nil
			} else if foundSys != nil {
				r := foundSys.Revision
				newRev = &r
				stillHasSite := false
				for _, w := range foundSys.Websites {
					if websiteCanonicalIdentity(w) == norm.Canonical {
						stillHasSite = true
						break
					}
				}
				verified = !stillHasSite
			}
		}
		var retest *controlPlaneRetestHint
		if removed.Cluster != "" && removed.Instance != "" {
			retest = &controlPlaneRetestHint{
				Skill:    "inspect-app-web",
				Cluster:  removed.Cluster,
				Instance: removed.Instance,
				Label:    fmt.Sprintf("对 %s/%s 重跑 Web 探活巡检", removed.Cluster, removed.Instance),
			}
		}
		return controlPlaneAIExecuteResponse{
			OK:               true,
			Action:           req.Action,
			Summary:          fmt.Sprintf("已从业务系统「%s」移除网站 %s", targetSys.Name, norm.Canonical),
			PreviousRevision: &prevRev,
			Revision:         newRev,
			Verified:         verified,
			Details: map[string]any{
				"asset_id":                 targetSys.AssetID,
				"removed_url":              norm.Canonical,
				"remaining_websites_count": len(remaining),
				"system_deleted":           willDelete,
			},
			RetestHint: retest,
		}, http.StatusOK, "", ""

	case cpActionSystemAddWebsite:
		bizStore := resolveBusinessInventoryStore(h)
		if bizStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "business_inventory_backend_unsupported", "业务系统存储后端不可用"
		}
		assetID := cpParamString(req.Params, "asset_id")
		siteName := cpParamString(req.Params, "name")
		norm, ok := normalizeControlPlaneWebsiteURL(cpParamString(req.Params, "url"))
		if !agentserver.SafeMachineID(assetID) || siteName == "" || !ok {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_control_plane_params", "缺少有效的 asset_id、name 或 url"
		}
		if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_revision", "执行业务系统变更必须提供 expected_revision"
		}
		systems, err := bizStore.ListBusinessInventory(ctx, auth)
		if err != nil {
			p := businessProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}
		var targetSys *inventoryBusinessSystem
		for i := range systems {
			if systems[i].AssetID == assetID {
				targetSys = &systems[i]
				break
			}
		}
		if targetSys == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotFound, "system_not_found", "业务系统不存在或无权查看"
		}
		newSite := inventoryBusinessWebsite{
			Name:        siteName,
			Environment: cpParamString(req.Params, "environment"),
			Scheme:      norm.Scheme,
			Domain:      norm.Domain,
			Path:        norm.Path,
			Cluster:     cpParamString(req.Params, "cluster"),
			Instance:    cpParamString(req.Params, "instance"),
		}
		nextSites := append(append([]inventoryBusinessWebsite(nil), targetSys.Websites...), newSite)
		prevRev := *req.ExpectedRevision
		active := targetSys.Active
		if _, err := bizStore.PostBusinessInventory(ctx, auth, businessInventoryRequest{
			Action:           "update",
			ExpectedRevision: &prevRev,
			System: &businessSystemInput{
				AssetID:  targetSys.AssetID,
				Name:     targetSys.Name,
				Owner:    targetSys.Owner,
				Active:   &active,
				Websites: nextSites,
			},
		}, nil); err != nil {
			p := businessProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}
		var newRev *int64
		verified := false
		if after, err := bizStore.ListBusinessInventory(ctx, auth); err == nil {
			for _, s := range after {
				if s.AssetID == assetID {
					r := s.Revision
					newRev = &r
					for _, w := range s.Websites {
						if websiteCanonicalIdentity(w) == norm.Canonical {
							verified = true
							break
						}
					}
					break
				}
			}
		}
		return controlPlaneAIExecuteResponse{
			OK:               true,
			Action:           req.Action,
			Summary:          fmt.Sprintf("已向业务系统「%s」添加网站 %s", targetSys.Name, norm.Canonical),
			PreviousRevision: &prevRev,
			Revision:         newRev,
			Verified:         verified,
			Details:          map[string]any{"asset_id": assetID, "added_url": norm.Canonical},
		}, http.StatusOK, "", ""

	case cpActionSystemDelete:
		bizStore := resolveBusinessInventoryStore(h)
		if bizStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "business_inventory_backend_unsupported", "业务系统存储后端不可用"
		}
		assetID := cpParamString(req.Params, "asset_id")
		if !agentserver.SafeMachineID(assetID) || req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_control_plane_params", "删除业务系统须提供有效的 asset_id 与 expected_revision"
		}
		prevRev := *req.ExpectedRevision
		if _, err := bizStore.PostBusinessInventory(ctx, auth, businessInventoryRequest{
			Action:           "delete",
			AssetID:          assetID,
			ExpectedRevision: &prevRev,
		}, nil); err != nil {
			p := businessProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}
		verified := false
		if after, err := bizStore.ListBusinessInventory(ctx, auth); err == nil {
			verified = true
			for _, s := range after {
				if s.AssetID == assetID {
					verified = false
					break
				}
			}
		}
		return controlPlaneAIExecuteResponse{
			OK:               true,
			Action:           req.Action,
			Summary:          fmt.Sprintf("已删除业务系统 %s", assetID),
			PreviousRevision: &prevRev,
			Verified:         verified,
			Details:          map[string]any{"asset_id": assetID, "deleted": true},
		}, http.StatusOK, "", ""

	case cpActionCatalogDelete:
		catStore := resolveResourceCatalogStore(h)
		if catStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "asset_catalog_backend_unsupported", "资源目录存储不可用"
		}
		kind := cpParamString(req.Params, "kind")
		id := cpParamString(req.Params, "id")
		if kind == "website" {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "catalog_website_retired", "网站资产已收敛至业务系统"
		}
		if kind == "" || !monitorID(id) || req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_control_plane_params", "删除目录资产须提供有效的 kind、id 与 expected_revision"
		}
		prevRev := *req.ExpectedRevision
		if err := catStore.MutateCatalogRow(ctx, auth, "delete", catalogRow{ID: id, Kind: kind, Revision: prevRev}, catalogStoredValues{}, ""); err != nil {
			var p machineInventoryProblem
			if errors.As(err, &p) {
				return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
			}
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "asset_catalog_unavailable", "删除目录资产失败"
		}
		verified := false
		if after, err := catStore.ListCatalogRows(ctx, auth, kind, nil); err == nil {
			verified = true
			for _, row := range after {
				if row.ID == id {
					verified = false
					break
				}
			}
		}
		return controlPlaneAIExecuteResponse{
			OK:               true,
			Action:           req.Action,
			Summary:          fmt.Sprintf("已删除 %s 目录资产 %s", kind, id),
			PreviousRevision: &prevRev,
			Verified:         verified,
			Details:          map[string]any{"kind": kind, "id": id, "deleted": true},
		}, http.StatusOK, "", ""

	case cpActionCatalogCreate:
		catStore := resolveResourceCatalogStore(h)
		if catStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "asset_catalog_backend_unsupported", "资源目录存储不可用"
		}
		kind := cpParamString(req.Params, "kind")
		name := cpParamString(req.Params, "name")
		if kind == "website" {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "catalog_website_retired", "网站资产已收敛至业务系统"
		}
		if len(catalogFields[kind]) == 0 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_kind", "不支持的目录资产类型"
		}
		rawDetails, _ := req.Params["details"].(map[string]any)
		details := make(map[string]string, len(rawDetails))
		for k, v := range rawDetails {
			if s, ok := v.(string); ok {
				details[k] = s
			}
		}
		row := catalogRow{
			ID:          agentserver.RandomHex(16),
			Kind:        kind,
			Name:        name,
			Environment: cpParamString(req.Params, "environment"),
			Cluster:     cpParamString(req.Params, "cluster"),
			Instance:    cpParamString(req.Params, "instance"),
			Details:     details,
		}
		stored, ok := catalogStoredValuesForWrite(row, nil)
		if !ok {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_asset_details", "目录资产明细字段无效"
		}
		identity, valid := catalogIdentity(catalogRow{Kind: kind, Details: catalogIdentityDetails(kind, catalogStoredValuesMap(stored), nil)})
		if !valid || !catalogText(row.Name, false) || !catalogText(row.Environment, true) {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_asset_details", "目录资产名称或字段校验未通过"
		}
		if err := catStore.MutateCatalogRow(ctx, auth, "create", row, stored, identity); err != nil {
			var p machineInventoryProblem
			if errors.As(err, &p) {
				return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
			}
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "asset_catalog_unavailable", "创建目录资产失败"
		}
		rev := int64(1)
		return controlPlaneAIExecuteResponse{
			OK:       true,
			Action:   req.Action,
			Summary:  fmt.Sprintf("已创建 %s 目录资产「%s」", kind, row.Name),
			Revision: &rev,
			Verified: true,
			Details:  map[string]any{"kind": kind, "id": row.ID},
		}, http.StatusOK, "", ""

	case cpActionMachineDelete:
		machStore := resolveMachineInventoryStore(h)
		if machStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "machine_inventory_backend_unsupported", "机器台账存储不可用"
		}
		ids := cpParamStringSlice(req.Params, "asset_ids")
		if len(ids) == 0 {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_control_plane_params", "删除机器资产须提供 asset_ids"
		}
		if _, err := machStore.PostMachineInventory(ctx, auth, machineInventoryRequest{
			Action:   "delete",
			AssetIDs: ids,
		}, nil); err != nil {
			p := publicInventoryProblem(err)
			return controlPlaneAIExecuteResponse{}, p.status, p.code, p.message
		}
		return controlPlaneAIExecuteResponse{
			OK:       true,
			Action:   req.Action,
			Summary:  fmt.Sprintf("已删除 %d 台机器资产", len(ids)),
			Verified: true,
			Details:  map[string]any{"asset_ids": ids, "deleted": len(ids)},
		}, http.StatusOK, "", ""

	case cpActionScheduleToggle:
		if h == nil || h.monitorStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "monitor_schedules_unavailable", "定时巡检存储不可用"
		}
		if !h.monitorStore.UserIsPlatformAdmin(auth.UserID) {
			return controlPlaneAIExecuteResponse{}, http.StatusForbidden, "monitor_schedule_forbidden", "仅平台管理员可维护定时巡检计划"
		}
		schedID := cpParamString(req.Params, "id")
		enabled, hasEnabled := cpParamBool(req.Params, "enabled")
		if schedID == "" || !hasEnabled {
			return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "invalid_schedule_toggle", "缺少计划 ID 或启用状态"
		}
		auditID, auditErr := h.monitorStore.StartAudit(AuditEvent{
			Action:         GatewayAction("monitor:schedule:toggle"),
			Session:        "control-plane-ai",
			CommandSummary: fmt.Sprintf("via=ai_plan id=%s enabled=%t", schedID, enabled),
		}.withAuth(auth))
		if auditErr != nil {
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "audit_unavailable", "审计服务不可用，已拒绝变更"
		}
		updated, err := h.monitorStore.ToggleMonitorSchedule(ctx, schedID, enabled)
		if err != nil {
			_ = h.monitorStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "schedule_toggle_failed"})
			if errors.Is(err, sql.ErrNoRows) {
				return controlPlaneAIExecuteResponse{}, http.StatusNotFound, "schedule_not_found", "定时计划不存在"
			}
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "schedule_toggle_failed", "切换计划状态失败"
		}
		_ = h.monitorStore.FinishAudit(auditID, AuditFinish{Status: "success"})
		verb := "启用"
		if !enabled {
			verb = "暂停"
		}
		return controlPlaneAIExecuteResponse{
			OK:       true,
			Action:   req.Action,
			Summary:  fmt.Sprintf("已%s定时巡检「%s」", verb, updated.Name),
			Verified: updated.Enabled == enabled,
			Details:  map[string]any{"id": updated.ID, "name": updated.Name, "enabled": updated.Enabled},
		}, http.StatusOK, "", ""

	case cpActionMonitorRuleDelete:
		monStore := resolveAssetMonitorStore(h)
		if monStore == nil {
			return controlPlaneAIExecuteResponse{}, http.StatusNotImplemented, "asset_monitor_backend_unsupported", "监控告警规则存储不可用"
		}
		monReq := monitorRequest{
			Action:   "delete_rule",
			Cluster:  cpParamString(req.Params, "cluster"),
			Instance: cpParamString(req.Params, "instance"),
			monitorAsset: monitorAsset{
				Type:      cpParamString(req.Params, "type"),
				AssetID:   cpParamString(req.Params, "asset_id"),
				Namespace: cpParamString(req.Params, "namespace"),
				Origin:    cpParamString(req.Params, "origin"),
			},
			Metric:   cpParamString(req.Params, "metric"),
			DeviceID: cpParamString(req.Params, "device_id"),
		}
		if _, err := h.changeAssetMonitor(ctx, monStore, auth, monReq); err != nil {
			var known inventoryFailure
			if errors.As(err, &known) {
				return controlPlaneAIExecuteResponse{}, known.status, known.code, known.code
			}
			return controlPlaneAIExecuteResponse{}, http.StatusServiceUnavailable, "asset_monitor_unavailable", "删除监控告警规则失败"
		}
		return controlPlaneAIExecuteResponse{
			OK:       true,
			Action:   req.Action,
			Summary:  fmt.Sprintf("已删除指标告警规则 %s (%s)", monReq.Metric, monReq.AssetID),
			Verified: true,
			Details:  map[string]any{"metric": monReq.Metric, "asset_id": monReq.AssetID, "deleted": true},
		}, http.StatusOK, "", ""

	default:
		return controlPlaneAIExecuteResponse{}, http.StatusBadRequest, "unsupported_control_plane_action", fmt.Sprintf("不支持或受限的控制面动作：%s", req.Action)
	}
}
