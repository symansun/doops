package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// controlPlaneAIHandler serves POST /v1/control-plane/ai/plan and
// POST /v1/control-plane/ai/execute as a standalone controller so it never
// grows the *GatewayHub God Object and always operates through interface stores.
type controlPlaneAIHandler struct {
	hub *GatewayHub
}

func newControlPlaneAIHandler(h *GatewayHub) *controlPlaneAIHandler {
	return &controlPlaneAIHandler{hub: h}
}

func (c *controlPlaneAIHandler) HandlePlan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := c.hub.authenticateUser(r)
	if err != nil {
		c.hub.writeUserAuthError(w, r, err)
		return
	}

	var req controlPlaneAIPlanRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, terminalAIMaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请求体格式无效",
		})
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if req.Message == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请输入需要处理的运维诉求",
		})
		return
	}
	if len([]rune(req.Message)) > terminalAIMaxQuestionRunes {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请求内容过长",
		})
		return
	}
	if retryAfter, limited := terminalAIBurstLimited(auth.UserID, time.Now()); limited {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		agentserver.WriteDoopsError(w, http.StatusTooManyRequests, "", agentserver.DoopsErrorResponse{
			Error:   "control_plane_ai_rate_limited",
			Code:    "control_plane_ai_rate_limited",
			Message: "请求过于频繁，请稍后重试",
		})
		return
	}

	cluster, instance := "", ""
	if req.Finding != nil {
		cluster = strings.TrimSpace(req.Finding.Cluster)
		instance = strings.TrimSpace(req.Finding.Instance)
	}
	if c.hub.runtimeStore != nil {
		decision := evaluateGatewayPolicy(c.hub, c.hub.runtimeStore, auth.UserID, cluster, instance, req.Message, sensitiveScopePrompt)
		if decision.Blocked {
			now := time.Now().UTC()
			if blockedAuditID, auditErr := c.hub.runtimeStore.StartAudit(AuditEvent{
				Cluster:        cluster,
				Instance:       instance,
				Action:         ActionAsk,
				Session:        "control-plane-ai",
				CommandSummary: "control_plane_ai: sensitive_prompt_blocked",
				StartedAt:      now,
			}.withAuth(auth)); auditErr == nil {
				_ = c.hub.runtimeStore.FinishAudit(blockedAuditID, AuditFinish{
					Status:  "blocked",
					Error:   decision.Category,
					EndedAt: now,
				})
			}
			agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
				Error:   "sensitive_prompt_blocked",
				Code:    "sensitive_prompt_blocked",
				Message: "请求内容命中敏感词策略，已拦截",
			})
			return
		}
	}

	ctx := r.Context()
	snap := loadControlPlaneInventorySnapshot(ctx, c.hub, auth)

	// Try resolving a configured modelProvider (target-scoped if finding provides an authorized target,
	// falling back to platform default policy when cluster/instance are empty).
	var resolved *ResolvedModelProvider
	if c.hub.runtimeStore != nil {
		if cluster != "" && instance != "" && c.hub.runtimeStore.UserCanUseTarget(auth.UserID, cluster, instance) {
			resolved, _ = c.hub.runtimeStore.ResolveEffectiveModelProvider(auth.UserID, cluster, instance)
		}
		if resolved == nil {
			resolved, _ = c.hub.runtimeStore.ResolveEffectiveModelProvider(auth.UserID, "", "")
		}
	}

	if resolved != nil {
		resp, status, code, msg := c.planWithModel(ctx, auth, req, snap, resolved, cluster, instance)
		if status == http.StatusOK {
			agentserver.WriteJSONHTTP(w, resp)
			return
		}
		// If upstream model fails but we have an unambiguous finding-anchored deterministic plan, fall back gracefully.
		if plans, explanation := deterministicControlPlanePlanFallback(req, snap); len(plans) > 0 {
			agentserver.WriteJSONHTTP(w, controlPlaneAIPlanResponse{
				OK:          true,
				Planner:     "deterministic",
				Explanation: explanation,
				Plans:       plans,
			})
			return
		}
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{Error: code, Code: code, Message: msg})
		return
	}

	// Deterministic planner when no modelProvider is configured (or offline/demo control-plane operations).
	plans, explanation := deterministicControlPlanePlanFallback(req, snap)
	if len(plans) > 0 || explanation != "" {
		if plans == nil {
			plans = []controlPlaneAIPlan{}
		}
		agentserver.WriteJSONHTTP(w, controlPlaneAIPlanResponse{
			OK:          true,
			Planner:     "deterministic",
			Explanation: explanation,
			Plans:       plans,
		})
		return
	}
	agentserver.WriteDoopsError(w, http.StatusPreconditionFailed, "", agentserver.DoopsErrorResponse{
		Error:      "model_provider_not_configured",
		Code:       "model_provider_not_configured",
		Message:    "当前未配置可用的平台模型服务凭据，且无法仅凭上下文确定唯一控制面资产操作",
		NextAction: "请配置平台模型服务（modelProvider），或在指令中提供完整网站 URL / 机器编号",
	})
}

func (c *controlPlaneAIHandler) planWithModel(
	ctx context.Context,
	auth TokenAuth,
	req controlPlaneAIPlanRequest,
	snap controlPlaneInventorySnapshot,
	resolved *ResolvedModelProvider,
	cluster, instance string,
) (controlPlaneAIPlanResponse, int, string, string) {
	auditID, err := c.hub.runtimeStore.StartAudit(AuditEvent{
		Cluster:        cluster,
		Instance:       instance,
		CredentialID:   resolved.Resource.ID,
		VersionID:      resolved.Version.ID,
		GrantID:        resolved.Grant.ID,
		Action:         GatewayAction("controlplane:ai:plan"),
		Session:        "control-plane-ai",
		CommandSummary: summarizeTerminalAIQuestion("plan", req.Message),
	}.withAuth(auth))
	if err != nil {
		return controlPlaneAIPlanResponse{}, http.StatusInternalServerError, "credential_audit_unavailable", "审计记录不可用，已拒绝调用模型凭据"
	}

	rawPayload, err := c.hub.runtimeStore.ResolveCredentialPayload(resolved.Resource.ID, resolved.Version.ID)
	if err != nil {
		_ = c.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "credential_decrypt_failed"})
		return controlPlaneAIPlanResponse{}, http.StatusInternalServerError, "credential_decrypt_failed", "模型凭据解密失败"
	}
	defer clear(rawPayload)

	endpoint, err := resolveTerminalAIProviderEndpoint(rawPayload)
	if err != nil {
		_ = c.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "model_provider_invalid"})
		return controlPlaneAIPlanResponse{}, http.StatusInternalServerError, "model_provider_invalid", "模型服务凭据配置无效"
	}
	defer func() { endpoint.APIKey = "" }()

	systemPrompt, userPrompt := buildControlPlanePlannerPrompts(req, snap)
	callCtx, cancel := context.WithTimeout(ctx, terminalAIRequestTimeout)
	defer cancel()

	rawText, usage, statusCode, errCode, errMsg := invokeGatewayModelPrompt(callCtx, endpoint, systemPrompt, userPrompt)
	if errCode != "" {
		_ = c.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Model: endpoint.FullModel, Error: errCode})
		return controlPlaneAIPlanResponse{}, statusCode, errCode, errMsg
	}

	explanation, drafts := parseControlPlanePlannerOutput(rawText)
	verifiedPlans := make([]controlPlaneAIPlan, 0, len(drafts))
	var rejectNotes []string
	for _, draft := range drafts {
		plans, reason := verifyControlPlaneProposal(snap, draft)
		if len(plans) > 0 {
			verifiedPlans = append(verifiedPlans, plans...)
		} else if reason != "" {
			rejectNotes = append(rejectNotes, reason)
		}
	}
	if len(verifiedPlans) == 0 {
		if fallbackPlans, fallbackNote := deterministicControlPlanePlanFallback(req, snap); len(fallbackPlans) > 0 {
			verifiedPlans = fallbackPlans
			if explanation == "" {
				explanation = fallbackNote
			}
		} else if explanation == "" && len(rejectNotes) > 0 {
			explanation = strings.Join(rejectNotes, "；")
		}
	}
	if explanation == "" {
		if len(verifiedPlans) > 0 {
			explanation = "已根据当前控制面台账生成变更计划，请核对影响面后点击确认执行。"
		} else {
			explanation = "未匹配到可执行的控制面资产变更动作，请补充准确的资产名称、编号或网站 URL。"
		}
	}

	_ = c.hub.runtimeStore.FinishAudit(auditID, AuditFinish{
		Status:       "success",
		Model:        endpoint.FullModel,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		TotalTokens:  usage.TotalTokens,
		Tail:         fmt.Sprintf("plans=%d", len(verifiedPlans)),
	})

	resp := controlPlaneAIPlanResponse{
		OK:          true,
		Planner:     "llm",
		Model:       endpoint.FullModel,
		Explanation: explanation,
		Plans:       verifiedPlans,
	}
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.TotalTokens > 0 {
		u := usage
		resp.Usage = &u
	}
	return resp, http.StatusOK, "", ""
}

func buildControlPlanePlannerPrompts(req controlPlaneAIPlanRequest, snap controlPlaneInventorySnapshot) (string, string) {
	systemPrompt := strings.Join([]string{
		"你是 DoOps 控制面资产与监控维护规划助手（仅规划，不直接写库）。",
		"根据用户诉求、告警上下文与当前账号可见的非秘密资产摘要，输出一个严格合法的 JSON 对象（禁止输出 Markdown 包裹或额外文本）：",
		`{"explanation":"1-2句简洁中文说明","proposals":[{"action":"<允许动作名>","params":{...}}]}`,
		"允许的 action 白名单及 params：",
		"1. business_system.remove_website: {\"asset_id\":\"<系统ID，可选>\",\"url\":\"https://host/path\",\"cluster\":\"<可选>\",\"instance\":\"<可选>\"}（网站探活站点归属业务系统；若系统还有其他网站或部署，只移除单条网站）",
		"2. business_system.delete: {\"asset_id\":\"<系统ID>\"}（仅当用户明确要求删除整套业务系统时使用）",
		"3. catalog.delete: {\"kind\":\"database|image|repository\",\"id\":\"<记录ID>\"}",
		"4. machine.delete: {\"asset_ids\":[\"<机器asset_id>\"]}",
		"5. monitor_schedule.toggle: {\"id\":\"<计划ID>\",\"enabled\":false}",
		"6. monitor_rule.delete: {\"cluster\":\"...\",\"instance\":\"...\",\"type\":\"...\",\"asset_id\":\"...\",\"origin\":\"...\",\"metric\":\"...\"}",
		"红线：严禁编造不存在的 ID/URL；严禁提案修改凭据明文、用户权限或注册密钥；若无法定位或不需要修改，proposals 返回空数组 [] 并在 explanation 说明原因。",
	}, "\n")

	type siteSummary struct {
		AssetID     string   `json:"asset_id"`
		Name        string   `json:"name"`
		Revision    int64    `json:"revision"`
		DeployCount int      `json:"deployments_count"`
		Websites    []string `json:"websites"`
	}
	// Prioritize systems, machines, and credentials matching the user's message/finding
	// so large inventories (hundreds of machines/websites/credentials) are never hidden
	// behind arbitrary head truncation.
	hintTokens := extractControlPlaneHintTokens(req)
	rankedSystems := rankControlPlaneSystems(snap.Systems, hintTokens, 60)
	sysSummaries := make([]siteSummary, 0, len(rankedSystems))
	for _, s := range rankedSystems {
		urls := make([]string, 0, len(s.Websites))
		for _, w := range s.Websites {
			u := websiteCanonicalIdentity(w)
			if w.Cluster != "" {
				u += fmt.Sprintf(" [%s/%s]", w.Cluster, w.Instance)
			}
			urls = append(urls, u)
		}
		sysSummaries = append(sysSummaries, siteSummary{
			AssetID:     s.AssetID,
			Name:        s.Name,
			Revision:    s.Revision,
			DeployCount: len(s.Deployments),
			Websites:    urls,
		})
	}
	machSummaries := rankControlPlaneMachines(snap.Machines, hintTokens, 60)
	credSummaries := rankControlPlaneCredentials(snap.Credentials, hintTokens, 30)
	schedSummaries := make([]map[string]any, 0, min(len(snap.Schedules), 30))
	for i, sc := range snap.Schedules {
		if i >= 30 {
			break
		}
		schedSummaries = append(schedSummaries, map[string]any{
			"id": sc.ID, "name": sc.Name, "enabled": sc.Enabled, "skills": sc.Skills,
		})
	}

	invJSON, _ := json.Marshal(map[string]any{
		"is_admin":          snap.IsAdmin,
		"total_systems":     len(snap.Systems),
		"total_machines":    len(snap.Machines),
		"total_credentials": len(snap.Credentials),
		"systems":           sysSummaries,
		"machines":          machSummaries,
		"credentials":       credSummaries,
		"catalog":           snap.Catalog,
		"schedules":         schedSummaries,
	})

	redactedMsg, msgRedacted := agentserver.RedactPromptInput(req.Message)
	if msgRedacted {
		log.Printf("[gateway] controlplane_ai prompt_input_redacted mode=%s", agentserver.PromptRedactionMode())
	}
	var parts []string
	if req.Finding != nil {
		findingJSON, _ := json.Marshal(req.Finding)
		redactedFinding, _ := agentserver.RedactPromptInput(string(findingJSON))
		parts = append(parts, "告警上下文：\n"+redactedFinding)
	}
	parts = append(parts, "当前可见控制面资产摘要（只读）：\n"+string(invJSON))
	parts = append(parts, "用户指令：\n"+redactedMsg)
	return systemPrompt, strings.Join(parts, "\n\n")
}

func parseControlPlanePlannerOutput(raw string) (string, []controlPlaneProposalDraft) {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.Index(cleaned, "\n"); idx >= 0 {
			cleaned = cleaned[idx+1:]
		}
		if end := strings.LastIndex(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
		cleaned = strings.TrimSpace(cleaned)
	}
	start := strings.Index(cleaned, "{")
	end := strings.LastIndex(cleaned, "}")
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}
	var parsed struct {
		Explanation string                      `json:"explanation"`
		Proposals   []controlPlaneProposalDraft `json:"proposals"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return strings.TrimSpace(raw), nil
	}
	return strings.TrimSpace(parsed.Explanation), parsed.Proposals
}

func (c *controlPlaneAIHandler) HandleExecute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := c.hub.authenticateUser(r)
	if err != nil {
		c.hub.writeUserAuthError(w, r, err)
		return
	}

	var req controlPlaneAIExecuteRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 64*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "执行请求格式无效",
		})
		return
	}
	resp, status, code, msg := executeControlPlaneAction(r.Context(), c.hub, auth, req)
	if status != http.StatusOK {
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:   code,
			Code:    code,
			Message: msg,
		})
		return
	}
	agentserver.WriteJSONHTTP(w, resp)
}

func extractControlPlaneHintTokens(req controlPlaneAIPlanRequest) []string {
	var parts []string
	parts = append(parts, req.Message)
	if req.Finding != nil {
		parts = append(parts, req.Finding.CheckName, req.Finding.Detail, req.Finding.Cluster, req.Finding.Instance)
		parts = append(parts, req.Finding.ExtractedURLs...)
	}
	raw := strings.ToLower(strings.Join(parts, " "))
	seen := map[string]bool{}
	var out []string
	for _, tok := range strings.FieldsFunc(raw, func(r rune) bool {
		return r <= 0x20 || strings.ContainsRune(",;，。；()（）[]【】\"'<>", r)
	}) {
		tok = strings.TrimSpace(tok)
		if len(tok) < 2 || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
		if len(out) >= 24 {
			break
		}
	}
	return out
}

func controlPlaneTokenHits(haystack string, tokens []string) int {
	if len(tokens) == 0 {
		return 0
	}
	low := strings.ToLower(haystack)
	hits := 0
	for _, tok := range tokens {
		if strings.Contains(low, tok) {
			hits++
		}
	}
	return hits
}

func rankControlPlaneSystems(systems []inventoryBusinessSystem, tokens []string, limit int) []inventoryBusinessSystem {
	if len(systems) <= limit {
		return systems
	}
	type scored struct {
		item  inventoryBusinessSystem
		hits  int
		index int
	}
	list := make([]scored, len(systems))
	for i, s := range systems {
		var sb strings.Builder
		sb.WriteString(s.AssetID)
		sb.WriteByte(' ')
		sb.WriteString(s.Name)
		sb.WriteByte(' ')
		sb.WriteString(s.Owner)
		for _, w := range s.Websites {
			sb.WriteByte(' ')
			sb.WriteString(w.Name)
			sb.WriteByte(' ')
			sb.WriteString(w.Domain)
			sb.WriteByte(' ')
			sb.WriteString(websiteCanonicalIdentity(w))
		}
		list[i] = scored{item: s, hits: controlPlaneTokenHits(sb.String(), tokens), index: i}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].hits != list[j].hits {
			return list[i].hits > list[j].hits
		}
		return list[i].index < list[j].index
	})
	out := make([]inventoryBusinessSystem, 0, limit)
	for i := 0; i < limit && i < len(list); i++ {
		out = append(out, list[i].item)
	}
	return out
}

func rankControlPlaneMachines(machines []controlPlaneMachineSummary, tokens []string, limit int) []controlPlaneMachineSummary {
	if len(machines) <= limit {
		return machines
	}
	type scored struct {
		item  controlPlaneMachineSummary
		hits  int
		index int
	}
	list := make([]scored, len(machines))
	for i, m := range machines {
		hay := strings.Join([]string{m.AssetID, m.Name, m.Address, m.Cluster, m.Instance, strings.Join(m.Tags, " ")}, " ")
		list[i] = scored{item: m, hits: controlPlaneTokenHits(hay, tokens), index: i}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].hits != list[j].hits {
			return list[i].hits > list[j].hits
		}
		return list[i].index < list[j].index
	})
	out := make([]controlPlaneMachineSummary, 0, limit)
	for i := 0; i < limit && i < len(list); i++ {
		out = append(out, list[i].item)
	}
	return out
}

func rankControlPlaneCredentials(creds []agentserver.InventorySearchItem, tokens []string, limit int) []agentserver.InventorySearchItem {
	if len(creds) <= limit {
		return creds
	}
	type scored struct {
		item  agentserver.InventorySearchItem
		hits  int
		index int
	}
	list := make([]scored, len(creds))
	for i, c := range creds {
		rawAttrs, _ := json.Marshal(c.Attributes)
		hay := strings.Join([]string{c.ID, c.Name, c.Description, c.Target, string(rawAttrs)}, " ")
		list[i] = scored{item: c, hits: controlPlaneTokenHits(hay, tokens), index: i}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].hits != list[j].hits {
			return list[i].hits > list[j].hits
		}
		return list[i].index < list[j].index
	})
	out := make([]agentserver.InventorySearchItem, 0, limit)
	for i := 0; i < limit && i < len(list); i++ {
		out = append(out, list[i].item)
	}
	return out
}
