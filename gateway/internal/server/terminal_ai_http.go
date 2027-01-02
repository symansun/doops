package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
)

const (
	terminalAIRequestTimeout      = 30 * time.Second
	terminalAIMaxRequestBytes     = 128 * 1024
	terminalAIMaxResponseBytes    = 256 * 1024
	terminalAIMaxQuestionRunes    = 4000
	terminalAIMaxContextRunes     = 32000
	terminalAIMaxCommands         = 4
	terminalAIMaxExplanationLen   = 1200
	terminalAISessionOwnershipTTL = 30 * time.Minute
	terminalAISessionOwnershipCap = 4096
	// terminalAIAuditPageSize is the store's own per-call ceiling. Ownership
	// walks every older page for the same session, so other events cannot
	// push the establishing audit out of a short window.
	terminalAIAuditPageSize        = 500
	terminalAIDefaultMaxTokens     = 2048
	terminalAIReasoningMaxTokens   = 4096
	terminalAIDefaultRatePerMinute = 30
	terminalAIRateWindow           = time.Minute
	terminalAIRateLimiterMaxKeys   = 8192
)

var terminalAIReasoningModelRe = regexp.MustCompile(`(?i)(?:^|/)(?:o[134](?:$|[.-])|gpt-5(?:$|[.-])|[^/\s]*(?:-thinking|-reasoner)(?:$|[.-]))`)

var (
	errTerminalAISessionOwnedByOther  = errors.New("terminal session owned by another user")
	errTerminalAIOwnershipUnavailable = errors.New("terminal session ownership store unavailable")
)

type terminalAISessionOwnerKey struct {
	hub      *GatewayHub
	cluster  string
	instance string
	session  string
}

type terminalAISessionOwnerEntry struct {
	userID    string
	updatedAt time.Time
}

var terminalAISessionOwners = struct {
	mu      sync.Mutex
	entries map[terminalAISessionOwnerKey]terminalAISessionOwnerEntry
}{
	entries: make(map[terminalAISessionOwnerKey]terminalAISessionOwnerEntry),
}

// terminalAIAllowLoopbackForTest lets unit tests point modelProvider baseURL at
// httptest.NewServer without relaxing production HTTPS enforcement.
var terminalAIAllowLoopbackForTest = false

// terminalAIHTTPTransport can be overridden in unit tests if needed.
var terminalAIHTTPTransport http.RoundTripper

type terminalAIRequest struct {
	Cluster       string `json:"cluster"`
	Instance      string `json:"instance"`
	SessionID     string `json:"session_id"`
	Question      string `json:"question"`
	Action        string `json:"action,omitempty"`
	Cwd           string `json:"cwd,omitempty"`
	ContextPrompt string `json:"context_prompt,omitempty"`
}

type terminalAICommand struct {
	Command     string                     `json:"command"`
	Description string                     `json:"description,omitempty"`
	Risk        *dispatcher.RiskAssessment `json:"risk,omitempty"`
}

// UnmarshalJSON accepts both {"command":"...","description":"..."} objects and
// plain command strings (some lightweight models emit commands as string arrays).
func (c *terminalAICommand) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '"' {
		var plain string
		if err := json.Unmarshal(trimmed, &plain); err != nil {
			return err
		}
		c.Command = plain
		c.Description = ""
		return nil
	}
	type alias terminalAICommand
	var obj alias
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*c = terminalAICommand(obj)
	return nil
}

type terminalAIUsage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	TotalTokens  int64 `json:"total_tokens,omitempty"`
}

type terminalAIResponse struct {
	OK          bool                `json:"ok"`
	Model       string              `json:"model"`
	Provider    string              `json:"provider"`
	Explanation string              `json:"explanation"`
	Commands    []terminalAICommand `json:"commands"`
	Usage       *terminalAIUsage    `json:"usage,omitempty"`
}

type terminalAIProviderEndpoint struct {
	ProviderID string
	ModelID    string
	FullModel  string
	Kind       string // "openai" | "anthropic"
	URL        string
	APIKey     string
}

// HandleTerminalAI serves single-shot terminal AI command generation / explanation
// directly from the Gateway using the target's active modelProvider credential,
// without creating or polluting a multi-turn doagent assistant session.
func (h *GatewayHub) HandleTerminalAI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}

	var req terminalAIRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, terminalAIMaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请求体格式无效",
		})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请求体包含多余内容",
		})
		return
	}
	if errCode, err := validateTerminalAIRequest(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   errCode,
			Code:    errCode,
			Message: err.Error(),
		})
		return
	}

	if !h.runtimeStore.UserCanUseTarget(auth.UserID, req.Cluster, req.Instance) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:   "forbidden",
			Code:    "forbidden",
			Message: "当前账号无权访问该目标",
		})
		return
	}

	if retryAfter, limited := terminalAIBurstLimited(auth.UserID, time.Now()); limited {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		agentserver.WriteDoopsError(w, http.StatusTooManyRequests, "", agentserver.DoopsErrorResponse{
			Error:   "terminal_ai_rate_limited",
			Code:    "terminal_ai_rate_limited",
			Message: "终端 AI 请求过于频繁，请稍后重试",
		})
		return
	}

	if err := h.checkTerminalAISessionOwner(auth, req.Cluster, req.Instance, req.SessionID); err != nil {
		status := http.StatusForbidden
		code := "session_forbidden"
		msg := "该终端会话归属其他用户，当前账号无权复用"
		if errors.Is(err, errTerminalAIOwnershipUnavailable) {
			status = http.StatusInternalServerError
			code = "credential_audit_unavailable"
			msg = "审计记录不可用，已拒绝调用模型凭据"
		}
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:   code,
			Code:    code,
			Message: msg,
		})
		return
	}

	for _, text := range []string{req.Question, req.ContextPrompt} {
		if strings.TrimSpace(text) == "" {
			continue
		}
		decision := evaluateGatewayPolicy(h, h.runtimeStore, auth.UserID, req.Cluster, req.Instance, text, sensitiveScopePrompt)
		if !decision.Blocked {
			continue
		}
		// Keep rule text and matched sensitive phrase private; never write them to logs or audit.
		log.Printf("[gateway] sensitive_filter_blocked: category=sensitive_prompt_blocked rule=%s user=%s target=%s/%s",
			decision.RuleID, auth.UserID, req.Cluster, req.Instance)
		if blockedAuditID, auditErr := h.runtimeStore.StartAudit(AuditEvent{
			Cluster:        req.Cluster,
			Instance:       req.Instance,
			Action:         GatewayAction("terminal:ai"),
			Session:        req.SessionID,
			CommandSummary: fmt.Sprintf("terminal_ai[%s]: sensitive_prompt_blocked", req.Action),
		}.withAuth(auth)); auditErr == nil {
			_ = h.runtimeStore.FinishAudit(blockedAuditID, AuditFinish{
				Status: "blocked",
				Error:  "sensitive_prompt_blocked",
			})
		}
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:   "sensitive_prompt_blocked",
			Code:    "sensitive_prompt_blocked",
			Message: "请求内容命中敏感词策略，已拦截",
		})
		return
	}

	resolved, err := h.runtimeStore.ResolveEffectiveModelProvider(auth.UserID, req.Cluster, req.Instance)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusInternalServerError, "", agentserver.DoopsErrorResponse{
			Error:   "model_provider_lookup_failed",
			Code:    "model_provider_lookup_failed",
			Message: "查询目标模型凭据失败",
		})
		return
	}
	if resolved == nil {
		agentserver.WriteDoopsError(w, http.StatusPreconditionFailed, "", agentserver.DoopsErrorResponse{
			Error:      "model_provider_not_configured",
			Code:       "model_provider_not_configured",
			Message:    "当前目标未绑定可用的模型服务凭据",
			NextAction: "请在「凭据」中配置个人模型凭据（modelProvider），或由管理员为该目标启用平台公共模型",
		})
		return
	}

	binding := modelProviderBinding{Resource: resolved.Resource, Grant: resolved.Grant}
	version := resolved.Version

	// Fail closed if audit persistence is unavailable before decrypting any credential.
	summary := summarizeTerminalAIQuestion(req.Action, req.Question)
	if req.Action == applicationPlanAction {
		summary = "app-deploy: 生成应用部署草稿"
	}
	auditID, err := h.runtimeStore.StartAudit(AuditEvent{
		Cluster:        req.Cluster,
		Instance:       req.Instance,
		CredentialID:   binding.Resource.ID,
		VersionID:      version.ID,
		GrantID:        binding.Grant.ID,
		Action:         GatewayAction("terminal:ai"),
		Session:        req.SessionID,
		CommandSummary: summary,
	}.withAuth(auth))
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusInternalServerError, "", agentserver.DoopsErrorResponse{
			Error:   "credential_audit_unavailable",
			Code:    "credential_audit_unavailable",
			Message: "审计记录不可用，已拒绝调用模型凭据",
		})
		return
	}
	h.bindTerminalAISessionOwner(auth.UserID, req.Cluster, req.Instance, req.SessionID)

	finishErr := func(status int, code, msg string) {
		_ = h.runtimeStore.FinishAudit(auditID, AuditFinish{
			Status: "error",
			Error:  code,
		})
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:   code,
			Code:    code,
			Message: msg,
		})
	}

	rawPayload, err := h.runtimeStore.ResolveCredentialPayload(binding.Resource.ID, version.ID)
	if err != nil {
		finishErr(http.StatusInternalServerError, "credential_decrypt_failed", "模型凭据解密失败")
		return
	}
	defer clear(rawPayload)

	endpoint, err := resolveTerminalAIProviderEndpoint(rawPayload)
	if err != nil {
		finishErr(http.StatusInternalServerError, "model_provider_invalid", "模型服务凭据配置无效")
		return
	}
	defer func() { endpoint.APIKey = "" }()

	ctx, cancel := context.WithTimeout(r.Context(), terminalAIRequestTimeout)
	defer cancel()

	rawText, usage, statusCode, errCode, errMsg := invokeTerminalAIUpstream(ctx, endpoint, req)
	if errCode != "" {
		_ = h.runtimeStore.FinishAudit(auditID, AuditFinish{
			Status: "error",
			Model:  endpoint.FullModel,
			Error:  errCode,
		})
		agentserver.WriteDoopsError(w, statusCode, "", agentserver.DoopsErrorResponse{
			Error:   errCode,
			Code:    errCode,
			Message: errMsg,
		})
		return
	}

	if req.Action == applicationPlanAction {
		plan, ok := parseApplicationPlan(req.Question, rawText)
		if !ok {
			finishErr(http.StatusBadGateway, "invalid_application_plan", "模型未返回与原文一致的部署字段，请补充具体的变更信息。")
			return
		}
		if err := h.runtimeStore.FinishAudit(auditID, AuditFinish{
			Status: "success", Model: endpoint.FullModel, InputTokens: usage.InputTokens,
			OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
		}); err != nil {
			agentserver.WriteDoopsError(w, http.StatusInternalServerError, "", agentserver.DoopsErrorResponse{
				Error: "credential_audit_unavailable", Code: "credential_audit_unavailable", Message: "无法保存部署计划审计记录",
			})
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"ok": true, "plan": plan})
		return
	}

	explanation, commands := parseTerminalAIOutput(rawText)
	if explanation == "" && len(commands) == 0 {
		_ = h.runtimeStore.FinishAudit(auditID, AuditFinish{
			Status: "error",
			Model:  endpoint.FullModel,
			Error:  "terminal_ai_empty_response",
		})
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
			Error:   "terminal_ai_empty_response",
			Code:    "terminal_ai_empty_response",
			Message: "模型未返回有效回答，请重试",
		})
		return
	}
	commands = attachTerminalAICommandRisk(commands)

	_ = h.runtimeStore.FinishAudit(auditID, AuditFinish{
		Status:       "success",
		Model:        endpoint.FullModel,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		TotalTokens:  usage.TotalTokens,
		Tail:         fmt.Sprintf("commands=%d", len(commands)),
	})

	resp := terminalAIResponse{
		OK:          true,
		Model:       endpoint.FullModel,
		Provider:    endpoint.ProviderID,
		Explanation: explanation,
		Commands:    commands,
	}
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.TotalTokens > 0 {
		u := usage
		resp.Usage = &u
	}
	agentserver.WriteJSONHTTP(w, resp)
}

func validateTerminalAIRequest(req *terminalAIRequest) (string, error) {
	if hasTerminalAIControlChars(req.SessionID) || len(req.SessionID) > 128 {
		return "invalid_session_id", errors.New("无效的 session_id")
	}

	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.Question = strings.TrimSpace(req.Question)
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	req.Cwd = strings.TrimSpace(req.Cwd)
	req.ContextPrompt = strings.TrimSpace(req.ContextPrompt)

	if !validTerminalAIToken(req.Cluster) || !validTerminalAIToken(req.Instance) {
		return "invalid_request", errors.New("缺少或无效的 cluster / instance")
	}
	if !validTerminalAIToken(req.SessionID) {
		return "invalid_session_id", errors.New("需要有效的 session_id")
	}
	if req.Question == "" {
		return "invalid_request", errors.New("提问内容不能为空")
	}
	if len([]rune(req.Question)) > terminalAIMaxQuestionRunes {
		return "invalid_request", errors.New("提问内容过长")
	}
	if req.Action == "" {
		req.Action = "ask"
	}
	switch req.Action {
	case applicationPlanAction:
		if req.Cwd != "" || req.ContextPrompt != "" {
			return "invalid_request", errors.New("部署草稿只接收明确填写的部署需求")
		}
		if sensitiveApplicationPlan(req.Question) {
			return "sensitive_prompt_blocked", errors.New("请移除敏感内容，只填写已登记的凭据资源名")
		}
	case "ask", "explain", "fix", "followup":
	default:
		return "invalid_request", errors.New("不支持的操作类型")
	}
	if len(req.Cwd) > 512 {
		req.Cwd = truncateUTF8Bytes(req.Cwd, 512)
	}
	if runes := []rune(req.ContextPrompt); len(runes) > terminalAIMaxContextRunes {
		req.ContextPrompt = string(runes[:terminalAIMaxContextRunes])
	}
	return "", nil
}

func hasTerminalAIControlChars(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func (h *GatewayHub) checkTerminalAISessionOwner(auth TokenAuth, cluster, instance, sessionID string) error {
	if sessionID == "" || auth.UserID == "" {
		return nil
	}
	now := time.Now()
	key := terminalAISessionOwnerKey{
		hub:      h,
		cluster:  cluster,
		instance: instance,
		session:  sessionID,
	}

	// The audit store is authoritative across replicas and process restarts.
	// The in-memory map only covers the gap before the first audit row is
	// written, and never overrides a persisted owner.
	var cachedUser string
	terminalAISessionOwners.mu.Lock()
	if entry, ok := terminalAISessionOwners.entries[key]; ok {
		if now.Sub(entry.updatedAt) > terminalAISessionOwnershipTTL {
			delete(terminalAISessionOwners.entries, key)
		} else {
			cachedUser = entry.userID
		}
	}
	terminalAISessionOwners.mu.Unlock()

	if h.runtimeStore == nil {
		if cachedUser != "" && cachedUser != auth.UserID {
			return errTerminalAISessionOwnedByOther
		}
		return errTerminalAIOwnershipUnavailable
	}
	owner, found, err := terminalAISessionOwnerFromStore(h.runtimeStore, cluster, instance, sessionID, now)
	if err != nil {
		return errTerminalAIOwnershipUnavailable
	}
	if found {
		if owner != auth.UserID {
			return errTerminalAISessionOwnedByOther
		}
		return nil
	}
	if cachedUser != "" && cachedUser != auth.UserID {
		return errTerminalAISessionOwnedByOther
	}
	return nil
}

// terminalAISessionOwnerFromStore returns the earliest still-active user on
// this session. Pages walk newest-to-oldest until the session is exhausted.
func terminalAISessionOwnerFromStore(store runtimePersistence, cluster, instance, sessionID string, now time.Time) (string, bool, error) {
	if store == nil {
		return "", false, errTerminalAIOwnershipUnavailable
	}
	var beforeID int64
	var owner string
	var ownerAuditID int64
	found := false
	for {
		events, err := store.ListAuditFiltered(AuditFilter{
			Cluster:  cluster,
			Instance: instance,
			Session:  sessionID,
			Limit:    terminalAIAuditPageSize,
			BeforeID: beforeID,
		})
		if err != nil {
			return "", false, err
		}
		if len(events) == 0 {
			break
		}
		for _, ev := range events {
			if !terminalAIAuditEstablishesOwner(ev, now) {
				continue
			}
			if !found || ev.ID < ownerAuditID {
				owner = ev.UserID
				ownerAuditID = ev.ID
				found = true
			}
		}
		nextBefore := events[len(events)-1].ID
		if len(events) < terminalAIAuditPageSize || nextBefore <= 0 || nextBefore == beforeID {
			break
		}
		beforeID = nextBefore
	}
	return owner, found, nil
}

func terminalAIAuditEstablishesOwner(ev AuditEvent, now time.Time) bool {
	if ev.UserID == "" {
		return false
	}
	if ev.Status != "running" && ev.Status != "success" {
		return false
	}
	if ev.Status == "running" || ev.EndedAt.IsZero() {
		return true
	}
	return now.Sub(ev.StartedAt) <= terminalAISessionOwnershipTTL
}

func (h *GatewayHub) bindTerminalAISessionOwner(userID, cluster, instance, sessionID string) {
	if userID == "" || sessionID == "" {
		return
	}
	now := time.Now()
	key := terminalAISessionOwnerKey{
		hub:      h,
		cluster:  cluster,
		instance: instance,
		session:  sessionID,
	}
	terminalAISessionOwners.mu.Lock()
	defer terminalAISessionOwners.mu.Unlock()
	if len(terminalAISessionOwners.entries) >= terminalAISessionOwnershipCap {
		var oldestKey terminalAISessionOwnerKey
		var oldestTime time.Time
		for k, v := range terminalAISessionOwners.entries {
			if now.Sub(v.updatedAt) > terminalAISessionOwnershipTTL {
				delete(terminalAISessionOwners.entries, k)
				continue
			}
			if oldestTime.IsZero() || v.updatedAt.Before(oldestTime) {
				oldestTime = v.updatedAt
				oldestKey = k
			}
		}
		if len(terminalAISessionOwners.entries) >= terminalAISessionOwnershipCap && !oldestTime.IsZero() {
			delete(terminalAISessionOwners.entries, oldestKey)
		}
	}
	terminalAISessionOwners.entries[key] = terminalAISessionOwnerEntry{
		userID:    userID,
		updatedAt: now,
	}
}

func attachTerminalAICommandRisk(commands []terminalAICommand) []terminalAICommand {
	if len(commands) == 0 {
		return commands
	}
	out := make([]terminalAICommand, len(commands))
	for i, item := range commands {
		assessed := dispatcher.Assess(item.Command)
		item.Risk = &assessed
		out[i] = item
	}
	return out
}

func validTerminalAIToken(value string) bool {
	if value == "" || len(value) > 128 || strings.Contains(value, "..") {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' || c == ':') {
			return false
		}
	}
	return true
}

func summarizeTerminalAIQuestion(action, question string) string {
	clean := strings.Join(strings.Fields(agentserver.RedactSecretText(question)), " ")
	if runes := []rune(clean); len(runes) > 120 {
		clean = string(runes[:120]) + "…"
	}
	return fmt.Sprintf("terminal_ai[%s]: %s", action, clean)
}

func resolveTerminalAIProviderEndpoint(rawPayload json.RawMessage) (terminalAIProviderEndpoint, error) {
	mp, err := agentserver.DecodeModelProviderPayload(rawPayload)
	if err != nil {
		return terminalAIProviderEndpoint{}, err
	}
	providerID, modelID, ok := strings.Cut(mp.Model, "/")
	if !ok {
		return terminalAIProviderEndpoint{}, agentserver.ErrCredentialPayloadInvalid
	}
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	rawProvider, exists := mp.Provider[providerID]
	if !exists {
		return terminalAIProviderEndpoint{}, agentserver.ErrCredentialPayloadInvalid
	}
	var entry struct {
		NPM     string `json:"npm"`
		API     string `json:"api"`
		Options struct {
			APIKey  string `json:"apiKey"`
			BaseURL string `json:"baseURL"`
			Kind    string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rawProvider, &entry); err != nil {
		return terminalAIProviderEndpoint{}, agentserver.ErrCredentialPayloadInvalid
	}
	apiKey := strings.TrimSpace(entry.Options.APIKey)
	if apiKey == "" {
		return terminalAIProviderEndpoint{}, agentserver.ErrCredentialPayloadInvalid
	}

	kindHint := strings.ToLower(strings.TrimSpace(entry.Options.Kind))
	npmHint := strings.ToLower(strings.TrimSpace(entry.NPM))
	apiHint := strings.ToLower(strings.TrimSpace(entry.API))
	providerLower := strings.ToLower(providerID)

	kind := "openai"
	if kindHint == "anthropic" ||
		strings.Contains(npmHint, "anthropic") ||
		strings.Contains(apiHint, "anthropic") ||
		(kindHint == "" && providerLower == "anthropic") {
		kind = "anthropic"
	}

	endpointURL, err := buildTerminalAIUpstreamURL(kind, providerLower, strings.TrimSpace(entry.Options.BaseURL))
	if err != nil {
		return terminalAIProviderEndpoint{}, err
	}

	return terminalAIProviderEndpoint{
		ProviderID: providerID,
		ModelID:    modelID,
		FullModel:  providerID + "/" + modelID,
		Kind:       kind,
		URL:        endpointURL,
		APIKey:     apiKey,
	}, nil
}

var versionedPathSuffixRe = regexp.MustCompile(`/v\d+(?:alpha|beta)?$`)

func buildTerminalAIUpstreamURL(kind, providerLower, baseURL string) (string, error) {
	if baseURL == "" {
		if kind == "anthropic" {
			return "https://api.anthropic.com/v1/messages", nil
		}
		switch providerLower {
		case "deepseek":
			return "https://api.deepseek.com/v1/chat/completions", nil
		case "openai":
			return "https://api.openai.com/v1/chat/completions", nil
		default:
			return "", agentserver.ErrCredentialPayloadInvalid
		}
	}

	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		return "", agentserver.ErrCredentialPayloadInvalid
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" {
		if !(terminalAIAllowLoopbackForTest && scheme == "http" && isLoopbackHost(parsed.Hostname())) {
			return "", agentserver.ErrCredentialPayloadInvalid
		}
	}

	trimmed := strings.TrimRight(baseURL, "/")
	pathTrimmed := strings.TrimRight(parsed.Path, "/")
	if kind == "anthropic" {
		if strings.HasSuffix(pathTrimmed, "/messages") {
			return trimmed, nil
		}
		if versionedPathSuffixRe.MatchString(pathTrimmed) {
			return trimmed + "/messages", nil
		}
		return trimmed + "/v1/messages", nil
	}

	if strings.HasSuffix(pathTrimmed, "/chat/completions") {
		return trimmed, nil
	}
	if versionedPathSuffixRe.MatchString(pathTrimmed) {
		return trimmed + "/chat/completions", nil
	}
	return trimmed + "/v1/chat/completions", nil
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func buildTerminalAIPrompts(req terminalAIRequest) (string, string) {
	systemPrompt := strings.Join([]string{
		"你是嵌入在 Linux/Kubernetes 运维交互终端中的单次 AI 命令助手。",
		"你没有工具调用权限，必须根据已知终端上下文直接给出准确、简洁的中文回答与可执行命令。",
		"必须只输出一个合法 JSON 对象，禁止输出任何 Markdown 外层解释或额外文字，格式严格为：",
		`{"explanation":"1到2句简洁中文说明","commands":[{"command":"可直接执行的单条shell命令","description":"简短中文用途说明"}]}`,
		"规则：",
		"1. commands 返回 0 到 3 条最直接、非全屏阻塞的命令（例如用 `top -bn1 | head -n 15` 代替交互式 `top`）。",
		"2. 每条 command 必须干净可执行，不要带 `$ ` 提示符前缀，不要臆造主机上不存在的路径。",
		"3. 若问题是解释命令或分析输出且不需要额外执行命令，commands 可为空数组 []。",
		"4. 涉及破坏性修改（如 rm/kill/重启/修改生产配置）时，在 description 中明确标注风险。",
	}, "\n")

	var userParts []string
	userParts = append(userParts, fmt.Sprintf("目标：%s/%s", req.Cluster, req.Instance))
	if req.Cwd != "" {
		userParts = append(userParts, "当前目录："+req.Cwd)
	}
	if req.Action != "" && req.Action != "ask" {
		userParts = append(userParts, "操作类型："+req.Action)
	}
	contextPrompt, ctxRedacted := agentserver.RedactPromptInput(req.ContextPrompt)
	question, qRedacted := agentserver.RedactPromptInput(req.Question)
	if ctxRedacted || qRedacted {
		log.Printf("[gateway] terminal_ai prompt_input_redacted: target=%s/%s session=%s mode=%s",
			req.Cluster, req.Instance, req.SessionID, agentserver.PromptRedactionMode())
	}
	if contextPrompt != "" {
		userParts = append(userParts, "终端上下文：\n"+contextPrompt)
	}
	userParts = append(userParts, "用户请求：\n"+question)
	return systemPrompt, strings.Join(userParts, "\n\n")
}

func terminalAIIsReasoningModel(model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	return terminalAIReasoningModelRe.MatchString(model)
}

func terminalAIOutputTokenBudget(model string) int {
	if raw := strings.TrimSpace(os.Getenv("DOOPS_TERMINAL_AI_MAX_TOKENS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	if terminalAIIsReasoningModel(model) {
		return terminalAIReasoningMaxTokens
	}
	return terminalAIDefaultMaxTokens
}

func buildTerminalAIUpstreamPayload(kind, model, systemPrompt, userPrompt string) ([]byte, error) {
	budget := terminalAIOutputTokenBudget(model)
	reasoning := terminalAIIsReasoningModel(model)
	messages := []map[string]string{{"role": "user", "content": userPrompt}}
	if kind == "anthropic" {
		body := map[string]any{
			"model":      model,
			"max_tokens": budget,
			"system":     systemPrompt,
			"messages":   messages,
		}
		if !reasoning {
			body["temperature"] = 0.1
		}
		return json.Marshal(body)
	}
	body := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
	}
	if reasoning {
		body["max_completion_tokens"] = budget
	} else {
		body["max_tokens"] = budget
		body["temperature"] = 0.1
	}
	return json.Marshal(body)
}

type terminalAIRateLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

var terminalAIBurstLimiter = &terminalAIRateLimiter{hits: map[string][]time.Time{}}

func terminalAIRatePerMinute() int {
	raw := strings.TrimSpace(os.Getenv("DOOPS_TERMINAL_AI_RATE_PER_MINUTE"))
	if raw == "" {
		return terminalAIDefaultRatePerMinute
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return terminalAIDefaultRatePerMinute
	}
	return n
}

func terminalAIBurstLimited(userID string, now time.Time) (int, bool) {
	return terminalAIBurstLimiter.limited(userID, now)
}

func (l *terminalAIRateLimiter) limited(userID string, now time.Time) (int, bool) {
	limit := terminalAIRatePerMinute()
	if l == nil || limit <= 0 || strings.TrimSpace(userID) == "" {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-terminalAIRateWindow)
	prev := l.hits[userID]
	kept := make([]time.Time, 0, len(prev)+1)
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		l.hits[userID] = kept
		retry := 1
		if len(kept) > 0 {
			wait := kept[0].Add(terminalAIRateWindow).Sub(now)
			if wait > 0 {
				retry = int(wait.Seconds()) + 1
			}
		}
		return retry, true
	}
	l.hits[userID] = append(kept, now)
	if len(l.hits) > terminalAIRateLimiterMaxKeys {
		for key, stamps := range l.hits {
			if len(l.hits) <= terminalAIRateLimiterMaxKeys {
				break
			}
			fresh := stamps[:0]
			for _, ts := range stamps {
				if ts.After(cutoff) {
					fresh = append(fresh, ts)
				}
			}
			if len(fresh) == 0 {
				delete(l.hits, key)
			} else {
				l.hits[key] = fresh
			}
		}
	}
	return 0, false
}

func invokeTerminalAIUpstream(
	ctx context.Context,
	ep terminalAIProviderEndpoint,
	req terminalAIRequest,
) (content string, usage terminalAIUsage, httpStatus int, errCode string, errMsg string) {
	if req.Action == applicationPlanAction {
		system, ok := applicationPlanPrompt()
		if !ok {
			return "", terminalAIUsage{}, http.StatusServiceUnavailable, "application_plan_skill_unavailable", "网关未安装可用的应用部署 Skill，请联系管理员"
		}
		return invokeGatewayModelPrompt(ctx, ep, system, req.Question)
	}
	systemPrompt, userPrompt := buildTerminalAIPrompts(req)
	return invokeGatewayModelPrompt(ctx, ep, systemPrompt, userPrompt)
}

func invokeGatewayModelPrompt(
	ctx context.Context,
	ep terminalAIProviderEndpoint,
	systemPrompt, userPrompt string,
) (content string, usage terminalAIUsage, httpStatus int, errCode string, errMsg string) {
	bodyBytes, err := buildTerminalAIUpstreamPayload(ep.Kind, ep.ModelID, systemPrompt, userPrompt)
	if err != nil {
		return "", terminalAIUsage{}, http.StatusInternalServerError, "terminal_ai_encode_failed", "构造模型请求失败"
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", terminalAIUsage{}, http.StatusInternalServerError, "terminal_ai_request_invalid", "模型请求地址无效"
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if ep.Kind == "anthropic" {
		httpReq.Header.Set("x-api-key", ep.APIKey)
		httpReq.Header.Set("anthropic-version", "2023-06-01")
	} else {
		httpReq.Header.Set("Authorization", "Bearer "+ep.APIKey)
	}

	client := &http.Client{
		Transport: terminalAITransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(err, errTerminalAIBlockedDestination) {
			epHost := ""
			if parsedURL, parseErr := url.Parse(ep.URL); parseErr == nil {
				epHost = parsedURL.Host
			}
			log.Printf("[gateway] terminal_ai blocked outbound destination (host=%s)", epHost)
			return "", terminalAIUsage{}, http.StatusForbidden, "terminal_ai_blocked_destination", "模型服务目标地址不在允许访问范围内"
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", terminalAIUsage{}, http.StatusGatewayTimeout, "terminal_ai_timeout", "单次模型调用超时，请重试"
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", terminalAIUsage{}, 499, "terminal_ai_canceled", "已取消模型调用"
		}
		epHost := ""
		if parsedURL, parseErr := url.Parse(ep.URL); parseErr == nil {
			epHost = parsedURL.Host
		}
		log.Printf("[gateway] terminal_ai upstream transport error (host=%s): %s", epHost, agentserver.SanitizeSecretText(err.Error()))
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_upstream_failed", "连接模型服务失败，请稍后重试"
	}
	defer resp.Body.Close()

	// Drain up to cap and never echo raw upstream body to clients (prevents secret/internal leakage).
	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, terminalAIMaxResponseBytes+1))
	if readErr != nil {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_upstream_failed", "读取模型响应失败"
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_redirect_blocked", "模型服务返回了不允许的重定向"
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_upstream_auth_failed", "模型服务鉴权失败，请检查该目标绑定的 modelProvider 凭据"
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", terminalAIUsage{}, http.StatusTooManyRequests, "terminal_ai_rate_limited", "模型服务触发限流，请稍后重试"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_upstream_failed", fmt.Sprintf("模型服务返回异常状态（HTTP %d）", resp.StatusCode)
	}
	if len(respBytes) > terminalAIMaxResponseBytes {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_response_too_large", "模型响应超出大小限制"
	}

	if ep.Kind == "anthropic" {
		var parsed struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			StopReason string `json:"stop_reason"`
			Usage      struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(respBytes, &parsed); err != nil {
			return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_invalid_response", "模型返回格式无法解析"
		}
		var parts []string
		for _, block := range parsed.Content {
			if (block.Type == "" || block.Type == "text") && strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
			}
		}
		u := terminalAIUsage{
			InputTokens:  parsed.Usage.InputTokens,
			OutputTokens: parsed.Usage.OutputTokens,
			TotalTokens:  parsed.Usage.InputTokens + parsed.Usage.OutputTokens,
		}
		text := strings.TrimSpace(strings.Join(parts, "\n"))
		if parsed.StopReason == "max_tokens" {
			return "", u, http.StatusBadGateway, "terminal_ai_output_truncated", "模型输出因 token 上限被截断，思考链可能耗尽了输出预算"
		}
		return text, u, http.StatusOK, "", ""
	}

	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", terminalAIUsage{}, http.StatusBadGateway, "terminal_ai_invalid_response", "模型返回格式无法解析"
	}
	text := extractOpenAIMessageText(parsed.Choices[0].Message.Content)
	u := terminalAIUsage{
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
		TotalTokens:  parsed.Usage.TotalTokens,
	}
	if u.TotalTokens == 0 && (u.InputTokens > 0 || u.OutputTokens > 0) {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if parsed.Choices[0].FinishReason == "length" {
		return "", u, http.StatusBadGateway, "terminal_ai_output_truncated", "模型输出因 token 上限被截断，思考链可能耗尽了输出预算"
	}
	return text, u, http.StatusOK, "", ""
}

func extractOpenAIMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		return strings.TrimSpace(asString)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		var out []string
		for _, p := range parts {
			if strings.TrimSpace(p.Text) != "" {
				out = append(out, p.Text)
			}
		}
		return strings.TrimSpace(strings.Join(out, "\n"))
	}
	return ""
}

var (
	terminalAIJSONFenceRe  = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
	terminalAIShellFenceRe = regexp.MustCompile("(?s)```(?:bash|sh|shell|zsh)?\\s*\n(.*?)```")
)

func parseTerminalAIOutput(raw string) (string, []terminalAICommand) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}

	// 1. Try direct JSON or fenced JSON object.
	candidates := []string{trimmed}
	if m := terminalAIJSONFenceRe.FindStringSubmatch(trimmed); len(m) == 2 {
		candidates = append([]string{strings.TrimSpace(m[1])}, candidates...)
	}
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		if end := strings.LastIndexByte(trimmed, '}'); end > start {
			candidates = append(candidates, trimmed[start:end+1])
		}
	}

	for _, candidate := range candidates {
		var obj struct {
			Explanation string              `json:"explanation"`
			Summary     string              `json:"summary"`
			Commands    []terminalAICommand `json:"commands"`
		}
		if err := json.Unmarshal([]byte(candidate), &obj); err == nil {
			exp := strings.TrimSpace(obj.Explanation)
			if exp == "" {
				exp = strings.TrimSpace(obj.Summary)
			}
			cmds := normalizeTerminalAICommands(obj.Commands)
			if exp != "" || len(cmds) > 0 {
				return clipTerminalAIExplanation(exp), cmds
			}
		}
	}

	// 2. Fallback: extract fenced shell blocks + surrounding prose.
	matches := terminalAIShellFenceRe.FindAllStringSubmatch(trimmed, -1)
	var cmds []terminalAICommand
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		block := strings.TrimSpace(m[1])
		if block == "" {
			continue
		}
		cmds = append(cmds, terminalAICommand{Command: block})
	}
	prose := strings.TrimSpace(terminalAIShellFenceRe.ReplaceAllString(trimmed, ""))
	return clipTerminalAIExplanation(prose), normalizeTerminalAICommands(cmds)
}

func normalizeTerminalAICommands(raw []terminalAICommand) []terminalAICommand {
	out := make([]terminalAICommand, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		cmd := strings.TrimSpace(item.Command)
		cmd = strings.TrimPrefix(cmd, "$ ")
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			continue
		}
		if _, dup := seen[cmd]; dup {
			continue
		}
		seen[cmd] = struct{}{}
		desc := strings.TrimSpace(item.Description)
		if runes := []rune(desc); len(runes) > 160 {
			desc = string(runes[:160]) + "…"
		}
		out = append(out, terminalAICommand{
			Command:     cmd,
			Description: desc,
		})
		if len(out) >= terminalAIMaxCommands {
			break
		}
	}
	return out
}

func clipTerminalAIExplanation(text string) string {
	text = strings.TrimSpace(text)
	if runes := []rune(text); len(runes) > terminalAIMaxExplanationLen {
		return string(runes[:terminalAIMaxExplanationLen]) + "…"
	}
	return text
}
