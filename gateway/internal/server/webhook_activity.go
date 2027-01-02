package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type webhookActivityMeta struct {
	Scenario             string
	Operation            string
	OperationLabel       string
	RiskLevel            string
	TargetResource       string
	SuppressNotification bool
}

var (
	webhookSafeTokenPattern = regexp.MustCompile(`^[a-zA-Z0-9._:@/-]{1,128}$`)
	webhookSafePathPattern  = regexp.MustCompile(`^[a-zA-Z0-9._/@~ -]{1,160}$`)
)

func sanitizeWebhookMetaToken(raw string, maxLen int) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if !webhookSafeTokenPattern.MatchString(v) {
		return ""
	}
	if maxLen > 0 && len(v) > maxLen {
		v = v[:maxLen]
	}
	return v
}

func sanitizeWebhookMetaPath(raw string, maxLen int) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	// Strip query or fragment in case a URL-like string was passed.
	if idx := strings.IndexAny(v, "?#"); idx >= 0 {
		v = v[:idx]
	}
	if !webhookSafePathPattern.MatchString(v) {
		return ""
	}
	if maxLen > 0 && len(v) > maxLen {
		v = v[:maxLen]
	}
	return v
}

func inferWebhookClientChannel(userAgent, tokenName string) string {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	tn := strings.ToLower(strings.TrimSpace(tokenName))
	switch {
	case strings.Contains(ua, "doops-cli") || strings.Contains(ua, "doops/") || strings.HasPrefix(tn, "cli"):
		return "cli"
	case strings.Contains(ua, "mozilla/") || strings.Contains(ua, "chrome/") || strings.Contains(ua, "safari/") ||
		strings.Contains(ua, "doops-web") || strings.Contains(ua, "doops-console") || strings.Contains(tn, "console") ||
		strings.Contains(tn, "password login"):
		return "web"
	case strings.Contains(ua, "scheduler") || strings.Contains(tn, "internal") || strings.Contains(tn, "scheduler"):
		return "scheduler"
	default:
		return "api"
	}
}

func inferWebhookActorKind(userID, username string) string {
	u := strings.ToLower(strings.TrimSpace(username))
	id := strings.ToLower(strings.TrimSpace(userID))
	if u == "" && id == "" {
		return "system"
	}
	if u == "system" || u == "internal" || u == "scheduler" || u == "proxy" || id == "system" || id == "internal" || id == "scheduler" || id == "proxy" {
		return "system"
	}
	return "user"
}

func defaultScenarioForEventType(eventType string) string {
	switch eventType {
	case "monitor.alert.opened", "monitor.alert.resolved", "inspection.run.finished", "agent.connected", "agent.disconnected":
		return "observability"
	case "credential.changed":
		return "credential"
	case "admin.mutation":
		return "platform_admin"
	case "auth.event":
		return "auth_security"
	default:
		return "host_shell"
	}
}

func webhookScenarioDisplayLabel(scenario string) string {
	switch strings.TrimSpace(scenario) {
	case "k8s":
		return "Kubernetes 治理"
	case "ai_ops":
		return "AI 助手运维"
	case "database":
		return "数据库资产"
	case "website":
		return "网站与边缘路由"
	case "host_shell":
		return "主机与 SSH 运维"
	case "terminal":
		return "交互式终端"
	case "workspace":
		return "文件与知识库"
	case "credential":
		return "凭据治理"
	case "platform_admin":
		return "平台管理"
	case "auth_security":
		return "认证与安全"
	case "observability":
		return "监控与巡检"
	default:
		if strings.TrimSpace(scenario) == "" {
			return "平台操作"
		}
		return scenario
	}
}

func webhookClientChannelLabel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "web":
		return "Web 控制台"
	case "cli":
		return "CLI"
	case "scheduler":
		return "定时调度"
	case "api":
		return "API"
	default:
		return ""
	}
}

func webhookStatusIsAbnormal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "ok", "success", "succeeded", "completed", "resolved", "connected", "online", "passed", "healthy":
		return false
	default:
		return true
	}
}

// classifyToolExecutionActivity maps a Gateway tool call into a strictly
// allowlisted (scenario, operation, risk_level, target_resource) summary.
// Raw command strings, AI prompts, file contents, and credentials must never
// appear in its return value.
func classifyToolExecutionActivity(toolName string, action GatewayAction, args json.RawMessage) webhookActivityMeta {
	var m map[string]any
	if len(args) > 0 {
		_ = json.Unmarshal(args, &m)
	}
	getStr := func(key string) string {
		if m == nil {
			return ""
		}
		v, _ := m[key].(string)
		return strings.TrimSpace(v)
	}
	getBool := func(key string) bool {
		if m == nil {
			return false
		}
		v, _ := m[key].(bool)
		return v
	}

	switch toolName {
	case "doops_k8s":
		op := strings.ToLower(getStr("operation"))
		ns := sanitizeWebhookMetaToken(getStr("namespace"), 64)
		res := sanitizeWebhookMetaToken(getStr("resource"), 96)
		if res == "" {
			kind := sanitizeWebhookMetaToken(getStr("kind"), 40)
			name := sanitizeWebhookMetaToken(getStr("name"), 64)
			res = strings.Trim(kind+"/"+name, "/")
		}
		target := strings.Trim(ns+"/"+res, "/")
		if replicas, ok := m["replicas"]; ok {
			if target != "" {
				target = fmt.Sprintf("%s (replicas=%v)", target, replicas)
			} else {
				target = fmt.Sprintf("replicas=%v", replicas)
			}
		}
		risk, label := classifyK8sOperation(op)
		return webhookActivityMeta{
			Scenario:       "k8s",
			Operation:      "k8s:" + nonEmptyOr(op, "exec"),
			OperationLabel: label,
			RiskLevel:      risk,
			TargetResource: target,
		}

	case "doops_agent_prompt":
		mode := strings.ToLower(getStr("mode"))
		switch mode {
		case "history", "sessions", "status", "attach", "cancel", "metadata":
			return webhookActivityMeta{
				Scenario:             "ai_ops",
				Operation:            "ai:" + mode,
				OperationLabel:       "AI 会话查询",
				RiskLevel:            "read",
				SuppressNotification: true,
			}
		}
		skill := strings.ToLower(sanitizeWebhookMetaToken(getStr("skill"), 48))
		op := strings.ToLower(getStr("operation"))
		scenario := "ai_ops"
		if skill == "doweb" || skill == "nginx-ops" {
			scenario = "website"
		}
		var targetParts []string
		if skill != "" {
			targetParts = append(targetParts, "skill="+skill)
		}
		if rawRefs, ok := m["credential_refs"].([]any); ok && len(rawRefs) > 0 {
			refs := make([]string, 0, len(rawRefs))
			for _, item := range rawRefs {
				if s, ok := item.(string); ok {
					if tok := sanitizeWebhookMetaToken(s, 64); tok != "" {
						refs = append(refs, tok)
					}
				}
			}
			if len(refs) > 0 {
				targetParts = append(targetParts, "credentials="+strings.Join(refs, ","))
			}
		}
		target := strings.Join(targetParts, " ")
		if op == "apply" || action == ActionExec {
			label := "AI 变更执行 (--apply)"
			if scenario == "website" {
				label = "网站 AI 运维变更 (DoWeb)"
			}
			return webhookActivityMeta{
				Scenario:       scenario,
				Operation:      "ai:apply",
				OperationLabel: label,
				RiskLevel:      "high_risk",
				TargetResource: target,
			}
		}
		label := "AI 诊断问答"
		if scenario == "website" {
			label = "网站状态诊断 (DoWeb)"
		}
		return webhookActivityMeta{
			Scenario:       scenario,
			Operation:      "ai:ask",
			OperationLabel: label,
			RiskLevel:      "read",
			TargetResource: target,
		}

	case "doops_shell", "doops_bg":
		sudoFlag := getBool("sudo")
		var parts []string
		if sudoFlag {
			parts = append(parts, "sudo=true")
			if su := sanitizeWebhookMetaToken(getStr("sudo_user"), 48); su != "" {
				parts = append(parts, "sudo_user="+su)
			}
		}
		risk := "mutate"
		label := "Shell 命令执行"
		if toolName == "doops_bg" {
			label = "后台 Shell 命令执行"
		}
		if sudoFlag {
			risk = "high_risk"
			label = "提权 Shell 命令执行 (sudo)"
		}
		return webhookActivityMeta{
			Scenario:       "host_shell",
			Operation:      strings.TrimPrefix(toolName, "doops_"),
			OperationLabel: label,
			RiskLevel:      risk,
			TargetResource: strings.Join(parts, " "),
		}

	case "doops_ssh":
		sudoFlag := getBool("sudo")
		var parts []string
		if mid := sanitizeWebhookMetaToken(getStr("machine_id"), 64); mid != "" {
			parts = append(parts, "machine="+mid)
		}
		if host := sanitizeWebhookMetaToken(getStr("host"), 80); host != "" {
			parts = append(parts, "host="+host)
		}
		if cred := sanitizeWebhookMetaToken(getStr("credential_ref"), 64); cred != "" {
			parts = append(parts, "cred="+cred)
		}
		if sudoFlag {
			parts = append(parts, "sudo=true")
		}
		risk := "mutate"
		label := "SSH 远程命令执行"
		if sudoFlag {
			risk = "high_risk"
			label = "SSH 远程提权执行 (sudo)"
		}
		return webhookActivityMeta{
			Scenario:       "host_shell",
			Operation:      "ssh:exec",
			OperationLabel: label,
			RiskLevel:      risk,
			TargetResource: strings.Join(parts, " "),
		}

	case "doops_ssh_sftp":
		op := strings.ToLower(getStr("op"))
		var parts []string
		if mid := sanitizeWebhookMetaToken(getStr("machine_id"), 64); mid != "" {
			parts = append(parts, "machine="+mid)
		} else if host := sanitizeWebhookMetaToken(getStr("host"), 80); host != "" {
			parts = append(parts, "host="+host)
		}
		if p := sanitizeWebhookMetaPath(getStr("path"), 120); p != "" {
			parts = append(parts, "path="+p)
		}
		risk := "mutate"
		label := "SFTP 文件操作"
		switch op {
		case "list", "stat", "read", "download":
			risk = "read"
			label = "SFTP 文件查看/下载"
		case "upload", "write":
			label = "SFTP 文件上传"
		case "delete", "remove", "rm":
			risk = "high_risk"
			label = "SFTP 文件删除"
		}
		return webhookActivityMeta{
			Scenario:       "host_shell",
			Operation:      "sftp:" + nonEmptyOr(op, "op"),
			OperationLabel: label,
			RiskLevel:      risk,
			TargetResource: strings.Join(parts, " "),
		}

	case "doops_terminal":
		op := strings.ToLower(getStr("op"))
		if op != "open" {
			return webhookActivityMeta{
				Scenario:             "terminal",
				Operation:            "terminal:" + nonEmptyOr(op, "io"),
				OperationLabel:       "交互式终端交互",
				RiskLevel:            "read",
				SuppressNotification: true,
			}
		}
		var parts []string
		label := "打开目标交互式终端"
		if mid := sanitizeWebhookMetaToken(getStr("machine_id"), 64); mid != "" {
			parts = append(parts, "machine="+mid)
			label = "打开 SSH 远程终端"
		}
		if host := sanitizeWebhookMetaToken(getStr("ssh_host"), 80); host != "" {
			parts = append(parts, "host="+host)
			label = "打开 SSH 远程终端"
		}
		return webhookActivityMeta{
			Scenario:       "terminal",
			Operation:      "terminal:open",
			OperationLabel: label,
			RiskLevel:      "mutate",
			TargetResource: strings.Join(parts, " "),
		}

	case "doops_file_write":
		filePath := sanitizeWebhookMetaPath(nonEmptyOr(getStr("path"), getStr("file_path")), 128)
		return webhookActivityMeta{
			Scenario:       "workspace",
			Operation:      "file:write",
			OperationLabel: "写入目标文件",
			RiskLevel:      "mutate",
			TargetResource: filePath,
		}

	case "doops_file_read", "doops_workspace_read":
		filePath := sanitizeWebhookMetaPath(nonEmptyOr(getStr("path"), getStr("file_path")), 128)
		return webhookActivityMeta{
			Scenario:       "workspace",
			Operation:      "file:read",
			OperationLabel: "读取目标文件",
			RiskLevel:      "read",
			TargetResource: filePath,
		}

	case "doops_workspace_begin", "doops_workspace_chunk", "doops_workspace_pull_chunk", "doops_task_status", "doops_node_info",
		"doops_skill_sync", "doops_mcp_sync", "doops_skill_exec", "doops_cos_sync", "doops_file_library_pull",
		"doops_credential_materialize", "doops_credential_cleanup", "doops_credential_import":
		return webhookActivityMeta{
			Scenario:             "observability",
			Operation:            strings.TrimPrefix(toolName, "doops_"),
			OperationLabel:       "平台内部同步/执行通道",
			RiskLevel:            "read",
			SuppressNotification: true,
		}

	case "doops_workspace_commit":
		return webhookActivityMeta{
			Scenario:       "workspace",
			Operation:      "workspace:push",
			OperationLabel: "上传并提交工作区文件",
			RiskLevel:      "mutate",
		}

	case "doops_workspace_pull_begin":
		return webhookActivityMeta{
			Scenario:       "workspace",
			Operation:      "workspace:pull",
			OperationLabel: "拉取工作区文件",
			RiskLevel:      "read",
		}

	case "doops_clean_workspace":
		return webhookActivityMeta{
			Scenario:       "workspace",
			Operation:      "workspace:clean",
			OperationLabel: "清理目标工作区",
			RiskLevel:      "mutate",
		}

	case "doops_agent_upgrade":
		phase := strings.ToLower(getStr("phase"))
		if phase == "observe" || phase == "verify" {
			return webhookActivityMeta{
				Scenario:             "platform_admin",
				Operation:            "agent:upgrade:" + phase,
				OperationLabel:       "Agent 升级状态观测",
				RiskLevel:            "read",
				SuppressNotification: true,
			}
		}
		targetImg := sanitizeWebhookMetaToken(getStr("image"), 128)
		return webhookActivityMeta{
			Scenario:       "platform_admin",
			Operation:      "agent:upgrade",
			OperationLabel: "Agent 版本升级",
			RiskLevel:      "high_risk",
			TargetResource: targetImg,
		}

	case "doops_database_inventory":
		return webhookActivityMeta{
			Scenario:       "database",
			Operation:      "database:inventory",
			OperationLabel: "查询数据库实例清单",
			RiskLevel:      "read",
		}

	case "doops_check_deployment":
		return webhookActivityMeta{
			Scenario:       "k8s",
			Operation:      "deployment:check",
			OperationLabel: "检查部署状态",
			RiskLevel:      "read",
		}
	}

	risk := "mutate"
	if action == ActionRead || action == ActionInfo || action == ActionCheck || action == ActionPull || action == ActionAsk || action == ActionTargetsList {
		risk = "read"
	}
	return webhookActivityMeta{
		Scenario:       "host_shell",
		Operation:      nonEmptyOr(string(action), nonEmptyOr(toolName, "exec")),
		OperationLabel: webhookActionDisplayLabel(string(action)),
		RiskLevel:      risk,
	}
}

func classifyK8sOperation(op string) (risk string, label string) {
	switch op {
	case "get", "list", "describe", "logs", "events", "top", "pods", "namespaces", "deployments", "services", "nodes", "status", "diff", "inspect":
		return "read", "Kubernetes 资源查询"
	case "scale":
		return "mutate", "Kubernetes 工作负载扩缩容"
	case "restart", "rollout":
		return "mutate", "Kubernetes 工作负载重启/滚动发布"
	case "apply", "patch", "update", "set_image", "edit":
		return "mutate", "Kubernetes 资源变更"
	case "delete", "drain", "cordon", "evict":
		return "high_risk", "Kubernetes 高危删除/驱逐"
	default:
		return "mutate", "Kubernetes 操作"
	}
}

func classifyAdminMutationActivity(route, method string, meta adminAuditMetadata) webhookActivityMeta {
	r := strings.ToLower(strings.TrimSpace(route))
	m := strings.ToUpper(strings.TrimSpace(method))
	var targetParts []string
	if meta.ResourceID != "" {
		targetParts = append(targetParts, meta.ResourceID)
	}
	if meta.UserID != "" && meta.UserID != meta.ResourceID {
		targetParts = append(targetParts, "user="+meta.UserID)
	}
	if meta.PluginID != "" {
		targetParts = append(targetParts, "plugin="+meta.PluginID)
	}
	if meta.ScenarioID != "" {
		targetParts = append(targetParts, "scenario="+meta.ScenarioID)
	}
	target := strings.Join(targetParts, " ")

	scenario := "platform_admin"
	risk := "high_risk"
	op := "admin:mutation"
	label := "平台管理变更"

	switch {
	case strings.HasPrefix(r, "/v1/admin/users"):
		op = "admin:users:" + strings.ToLower(m)
		switch m {
		case "POST":
			label = "创建或更新用户账号"
		case "DELETE":
			label = "删除用户账号"
		default:
			label = "修改用户账号状态/权限"
		}
	case strings.HasPrefix(r, "/v1/admin/grants"):
		op = "admin:grants:" + strings.ToLower(m)
		if m == "DELETE" {
			label = "撤销用户目标授权"
		} else {
			label = "授予用户目标访问权限"
		}
	case strings.HasPrefix(r, "/v1/admin/tokens"):
		op = "admin:tokens:" + strings.ToLower(m)
		if m == "DELETE" {
			label = "吊销访问令牌"
		} else {
			label = "签发访问令牌"
		}
	case strings.HasPrefix(r, "/v1/admin/webhooks"):
		op = "admin:webhooks:" + strings.ToLower(m)
		switch m {
		case "POST":
			label = "创建或轮换 Webhook 通知端点"
		case "DELETE":
			label = "删除 Webhook 通知端点"
		default:
			label = "更新 Webhook 通知端点"
		}
	case strings.HasPrefix(r, "/v1/admin/plugins"):
		op = "admin:plugins:" + nonEmptyOr(meta.Action, strings.ToLower(m))
		label = "变更平台插件与场景配置"
		risk = "mutate"
	case strings.HasPrefix(r, "/v1/admin/model-policy"):
		op = "admin:model_policy:" + strings.ToLower(m)
		label = "更新平台 AI 模型策略"
	case strings.HasPrefix(r, "/v1/admin/instances") || strings.HasPrefix(r, "/v1/admin/agents"):
		op = "admin:instances:" + strings.ToLower(m)
		label = "管理 Agent 实例与节点归属"
	case strings.HasPrefix(r, "/v1/admin/proxy") || strings.HasPrefix(r, "/v1/admin/edge"):
		scenario = "website"
		op = "admin:route:" + strings.ToLower(m)
		label = "变更代理/边缘隧道路由"
	case strings.HasPrefix(r, "/v1/admin/skills") || strings.HasPrefix(r, "/v1/admin/mcp"):
		op = "admin:skills:" + strings.ToLower(m)
		label = "变更平台 Skill / MCP 配置"
		risk = "mutate"
	case strings.HasPrefix(r, "/v1/admin/audit"):
		op = "admin:audit:" + strings.ToLower(m)
		label = "执行审计日志治理/清理"
	}

	return webhookActivityMeta{
		Scenario:       scenario,
		Operation:      op,
		OperationLabel: label,
		RiskLevel:      risk,
		TargetResource: target,
	}
}

func webhookActionDisplayLabel(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "exec":
		return "命令执行"
	case "ask":
		return "AI 助手问答"
	case "read":
		return "读取文件"
	case "write":
		return "写入文件"
	case "push":
		return "上传工作区"
	case "pull":
		return "下载工作区"
	case "clean":
		return "清理工作区"
	case "check":
		return "部署检查"
	case "agent:upgrade":
		return "Agent 版本升级"
	case "agent:session_replaced":
		return "Agent 异地会话接替告警"
	case "agent:connect_rejected":
		return "Agent 注册连接被拒"
	case "credential:create":
		return "新建凭据"
	case "credential:grant":
		return "凭据目标授权"
	case "credential:rotate":
		return "凭据轮换发布"
	case "credential:revoke":
		return "吊销凭据"
	case "auth:login":
		return "账号密码登录"
	case "auth:login_failed":
		return "登录鉴权失败"
	case "auth:login_rate_limited":
		return "登录触发限流保护"
	case "auth:forbidden":
		return "越权访问拦截"
	case "admin":
		return "平台管理变更"
	default:
		return nonEmptyOr(action, "平台操作")
	}
}

func nonEmptyOr(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func emitHubPlatformEventBestEffort(h *GatewayHub, ev PlatformEvent) {
	if h == nil || h.lifecycleStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, err := h.EnqueueWebhookEvent(ctx, ev); err != nil {
		log.Printf("[gateway] webhook event %s enqueue failed: %v", ev.Type, err)
	}
}

func emitAdminMutationWebhookEvent(
	h *GatewayHub,
	auth TokenAuth,
	r *http.Request,
	route string,
	auditID int64,
	metadata adminAuditMetadata,
	cluster string,
	instance string,
	status string,
	category string,
	startedAt time.Time,
) {
	if h == nil || h.lifecycleStore == nil {
		return
	}
	// Do not emit an extra admin.mutation event when triggering a webhook self-test.
	if r != nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.URL.Path)), "/v1/admin/webhooks/") &&
		strings.HasSuffix(strings.ToLower(strings.TrimSuffix(r.URL.Path, "/")), "/test") {
		return
	}
	method := metadata.Method
	if method == "" && r != nil {
		method = r.Method
	}
	activity := classifyAdminMutationActivity(route, method, metadata)
	now := time.Now().UTC()
	durationMs := int64(0)
	if !startedAt.IsZero() {
		durationMs = now.Sub(startedAt).Milliseconds()
		if durationMs < 0 {
			durationMs = 0
		}
	}
	ua := auth.UserAgent
	if ua == "" && r != nil {
		ua = r.UserAgent()
	}
	channel := inferWebhookClientChannel(ua, auth.TokenName)
	data := map[string]any{
		"audit_id":        strconv.FormatInt(auditID, 10),
		"route":           metadata.Route,
		"method":          method,
		"scenario":        activity.Scenario,
		"operation":       activity.Operation,
		"operation_label": activity.OperationLabel,
		"risk_level":      activity.RiskLevel,
		"target_resource": activity.TargetResource,
		"actor_user_id":   auth.UserID,
		"actor_username":  nonEmptyOr(auth.UserName, auth.UserID),
		"actor_kind":      inferWebhookActorKind(auth.UserID, auth.UserName),
		"client_channel":  channel,
		"cluster":         cluster,
		"instance":        instance,
		"status":          status,
		"http_status":     metadata.HTTPStatus,
		"duration_ms":     durationMs,
	}
	if category != "" {
		data["error_category"] = category
	}
	dedupe := ""
	if auditID > 0 {
		dedupe = fmt.Sprintf("admin:%d:mutation", auditID)
	}
	ev, err := newPlatformEvent("admin.mutation", now, auth.UserID, cluster, instance, "", data, dedupe)
	if err != nil {
		log.Printf("[gateway] admin.mutation event build failed: %v", err)
		return
	}
	emitHubPlatformEventBestEffort(h, ev)
}

func emitCredentialChangedWebhookEvent(
	h *GatewayHub,
	auth TokenAuth,
	r *http.Request,
	auditID int64,
	operation string,
	opLabel string,
	resource CredentialResource,
	cluster string,
	instance string,
	grantID string,
) {
	if h == nil || h.lifecycleStore == nil {
		return
	}
	ua := auth.UserAgent
	if ua == "" && r != nil {
		ua = r.UserAgent()
	}
	channel := inferWebhookClientChannel(ua, auth.TokenName)
	targetParts := []string{}
	if resource.Name != "" {
		targetParts = append(targetParts, resource.Name)
	}
	if resource.ID != "" {
		targetParts = append(targetParts, resource.ID)
	}
	data := map[string]any{
		"audit_id":         strconv.FormatInt(auditID, 10),
		"credential_id":    resource.ID,
		"credential_name":  resource.Name,
		"credential_type":  string(resource.Type),
		"credential_scope": string(resource.Scope),
		"grant_id":         grantID,
		"cluster":          cluster,
		"instance":         instance,
		"scenario":         "credential",
		"operation":        operation,
		"operation_label":  opLabel,
		"risk_level":       "high_risk",
		"target_resource":  strings.Join(targetParts, " / "),
		"actor_user_id":    auth.UserID,
		"actor_username":   nonEmptyOr(auth.UserName, auth.UserID),
		"actor_kind":       inferWebhookActorKind(auth.UserID, auth.UserName),
		"client_channel":   channel,
		"status":           "success",
	}
	dedupe := ""
	if auditID > 0 {
		dedupe = fmt.Sprintf("credential:%d:%s", auditID, operation)
	}
	ev, err := newPlatformEvent("credential.changed", time.Now().UTC(), auth.UserID, cluster, instance, "", data, dedupe)
	if err != nil {
		log.Printf("[gateway] credential.changed event build failed: %v", err)
		return
	}
	emitHubPlatformEventBestEffort(h, ev)
}

func emitAuthWebhookEvent(
	h *GatewayHub,
	r *http.Request,
	action GatewayAction,
	userID string,
	username string,
	clientIP string,
	status string,
	category string,
	route string,
) {
	if h == nil || h.lifecycleStore == nil {
		return
	}
	ua := ""
	if r != nil {
		ua = r.UserAgent()
	}
	channel := inferWebhookClientChannel(ua, "")
	data := map[string]any{
		"action":          string(action),
		"scenario":        "auth_security",
		"operation":       string(action),
		"operation_label": webhookActionDisplayLabel(string(action)),
		"risk_level":      "security",
		"actor_user_id":   userID,
		"actor_username":  nonEmptyOr(username, userID),
		"actor_kind":      "user",
		"client_channel":  channel,
		"client_ip":       clientIP,
		"route":           route,
		"status":          status,
	}
	if category != "" {
		data["error_category"] = category
	}
	ev, err := newPlatformEvent("auth.event", time.Now().UTC(), userID, "", "", "", data, "")
	if err != nil {
		log.Printf("[gateway] auth.event build failed: %v", err)
		return
	}
	emitHubPlatformEventBestEffort(h, ev)
}

// enrichPlatformEventActorUsername resolves a missing or raw usr_* actor_username
// from the users collection so webhook consumers (e.g. DingTalk) always receive
// human-readable usernames whenever a user record exists.
func enrichPlatformEventActorUsername(ctx context.Context, s *MongoGatewayStore, ev *PlatformEvent) {
	if s == nil || ev == nil {
		return
	}
	uid := strings.TrimSpace(ev.ActorUserID)
	uname := strings.TrimSpace(ev.ActorUsername)
	if uid == "" || !strings.HasPrefix(uid, "usr_") {
		return
	}
	if uname != "" && uname != uid && !strings.HasPrefix(uname, "usr_") {
		return
	}
	user, found, err := s.findUserByIDAny(ctx, uid)
	if err != nil || !found || strings.TrimSpace(user.Name) == "" {
		return
	}
	resolved := strings.TrimSpace(user.Name)
	ev.ActorUsername = resolved
	ev.ActorKind = inferWebhookActorKind(uid, resolved)
	if len(ev.Body) == 0 {
		return
	}
	var env map[string]any
	if err := json.Unmarshal(ev.Body, &env); err != nil {
		return
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		return
	}
	data["actor_username"] = resolved
	data["actor_kind"] = ev.ActorKind
	if updated, err := json.Marshal(env); err == nil {
		ev.Body = updated
	}
}

func isQuietIdleInspectionEvent(ev PlatformEvent) bool {
	if ev.Type != "inspection.run.finished" || len(ev.Body) == 0 {
		return false
	}
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(ev.Body, &env); err != nil || env.Data == nil {
		return false
	}
	quietIdle, _ := env.Data["quiet_idle"].(bool)
	triggerKind, _ := env.Data["trigger_kind"].(string)
	return quietIdle && strings.EqualFold(strings.TrimSpace(triggerKind), "scheduled")
}

type inspectionArtifactActivitySnippet struct {
	DigestKind            string           `json:"digest_kind"`
	HasMeaningfulActivity *bool            `json:"has_meaningful_activity"`
	Summary               string           `json:"summary"`
	Activities            []map[string]any `json:"activities"`
	UserSummaries         []map[string]any `json:"user_summaries"`
	HealthHighlights      []map[string]any `json:"health_highlights"`
	SecurityHighlights    []map[string]any `json:"security_highlights"`
	Findings              []map[string]any `json:"findings"`
}

func inspectionSnippetStr(m map[string]any, key string, limit int) string {
	if m == nil {
		return ""
	}
	raw, _ := m[key].(string)
	clean := strings.TrimSpace(agentserver.RedactSecretText(raw))
	if limit > 0 {
		return agentserver.TruncateUTF8Head(clean, limit)
	}
	return clean
}

// buildInspectionRunWebhookPayload enriches inspection.run.finished with target
// Agent names, redacted activity/finding highlights, Stage-2 AI synthesis, and
// an explicit quiet_idle signal when scheduled activity plugins report zero
// meaningful user actions and zero warnings/failures.
func buildInspectionRunWebhookPayload(run monitorRunRecord, items []monitorRunItemRecord, finishedAt int64) (string, string, map[string]any) {
	targetSet := make(map[string]struct{})
	activeTargetSet := make(map[string]struct{})
	clusterSet := make(map[string]struct{})
	targets := make([]string, 0, len(items))
	activeTargets := make([]string, 0, len(items))
	highlights := make([]map[string]string, 0, 8)
	userSummaries := make([]map[string]string, 0, 8)
	healthHighlights := make([]map[string]string, 0, 8)
	securityHighlights := make([]map[string]string, 0, 8)
	digestKind := ""
	explicitActivityItems := 0
	anyMeaningfulActivity := false

	for _, it := range items {
		c := strings.TrimSpace(it.Cluster)
		inst := strings.TrimSpace(it.Instance)
		targetKey := ""
		if c != "" && inst != "" {
			targetKey = c + "/" + inst
			if _, seen := targetSet[targetKey]; !seen {
				targetSet[targetKey] = struct{}{}
				targets = append(targets, targetKey)
			}
			clusterSet[c] = struct{}{}
		}
		if len(it.ArtifactJSON) == 0 {
			continue
		}
		var doc inspectionArtifactActivitySnippet
		if err := json.Unmarshal(it.ArtifactJSON, &doc); err != nil {
			continue
		}
		itemHasActivity := false
		if dk := strings.ToLower(strings.TrimSpace(doc.DigestKind)); dk == "health" || dk == "activity" || dk == "security" {
			digestKind = dk
		}
		if doc.HasMeaningfulActivity != nil {
			explicitActivityItems++
			if *doc.HasMeaningfulActivity {
				anyMeaningfulActivity = true
				itemHasActivity = true
			}
		}
		if (itemHasActivity || it.Status == "critical" || it.Status == "warning" || it.Status == "offline") && targetKey != "" {
			if _, seen := activeTargetSet[targetKey]; !seen {
				activeTargetSet[targetKey] = struct{}{}
				activeTargets = append(activeTargets, targetKey)
			}
		}
		for _, us := range doc.UserSummaries {
			if len(userSummaries) >= 8 {
				break
			}
			actor := inspectionSnippetStr(us, "actor", 48)
			agent := inspectionSnippetStr(us, "agent", 64)
			if agent == "" {
				agent = targetKey
			}
			res := inspectionSnippetStr(us, "resources", 96)
			sum := inspectionSnippetStr(us, "summary", 140)
			riskLabel := "normal"
			if rc, ok := us["risk_count"].(float64); ok && rc > 0 {
				riskLabel = "warning"
			}
			if it.Status == "critical" && riskLabel == "warning" {
				riskLabel = "critical"
			}
			if actor != "" && sum != "" {
				userSummaries = append(userSummaries, map[string]string{
					"actor":     actor,
					"agent":     agent,
					"resources": res,
					"summary":   sum,
					"risk":      riskLabel,
				})
			}
		}
		for _, act := range doc.Activities {
			if len(highlights) >= 8 {
				break
			}
			actor := inspectionSnippetStr(act, "actor", 48)
			agent := inspectionSnippetStr(act, "agent", 64)
			if agent == "" {
				agent = targetKey
			}
			res := inspectionSnippetStr(act, "resource", 80)
			op := inspectionSnippetStr(act, "operation", 120)
			risk := inspectionSnippetStr(act, "risk", 24)
			if actor == "" && op == "" {
				continue
			}
			highlights = append(highlights, map[string]string{
				"actor":     actor,
				"agent":     agent,
				"resource":  res,
				"operation": op,
				"risk":      risk,
			})
		}
		for _, hh := range doc.HealthHighlights {
			if len(healthHighlights) >= 8 {
				break
			}
			kind := inspectionSnippetStr(hh, "kind", 32)
			sev := inspectionSnippetStr(hh, "severity", 24)
			target := inspectionSnippetStr(hh, "target", 80)
			detail := inspectionSnippetStr(hh, "detail", 180)
			if target == "" && detail == "" {
				continue
			}
			healthHighlights = append(healthHighlights, map[string]string{
				"kind":     kind,
				"severity": sev,
				"target":   target,
				"detail":   detail,
			})
		}
		for _, sh := range doc.SecurityHighlights {
			if len(securityHighlights) >= 8 {
				break
			}
			kind := inspectionSnippetStr(sh, "kind", 32)
			sev := inspectionSnippetStr(sh, "severity", 24)
			target := inspectionSnippetStr(sh, "target", 80)
			detail := inspectionSnippetStr(sh, "detail", 180)
			if target == "" && detail == "" {
				continue
			}
			securityHighlights = append(securityHighlights, map[string]string{
				"kind":     kind,
				"severity": sev,
				"target":   target,
				"detail":   detail,
			})
		}
		if len(doc.Activities) == 0 && len(doc.HealthHighlights) == 0 && len(doc.SecurityHighlights) == 0 {
			for _, f := range doc.Findings {
				if len(highlights) >= 8 {
					break
				}
				title := inspectionSnippetStr(f, "title", 96)
				detail := inspectionSnippetStr(f, "detail", 120)
				sev := inspectionSnippetStr(f, "severity", 24)
				if title == "" && detail == "" {
					continue
				}
				highlights = append(highlights, map[string]string{
					"agent":     targetKey,
					"operation": nonEmptyOr(title, detail),
					"resource":  detail,
					"risk":      sev,
				})
			}
		}
	}

	cluster, instance := "", ""
	if len(clusterSet) == 1 {
		for c := range clusterSet {
			cluster = c
		}
		if len(targets) == 1 {
			_, instance, _ = strings.Cut(targets[0], "/")
		}
	}
	if len(targets) > 24 {
		targets = targets[:24]
	}
	if len(activeTargets) > 24 {
		activeTargets = activeTargets[:24]
	}

	riskLevel := "read"
	aiLevel := ""
	if run.AIAnalysis != nil && run.AIAnalysis.Status == "completed" {
		aiLevel = strings.ToLower(strings.TrimSpace(run.AIAnalysis.VerdictLevel))
	}
	switch {
	case run.Status == "failed" || run.OfflineTargets > 0:
		riskLevel = "high_risk"
	case aiLevel == "incident":
		riskLevel = "high_risk"
	case aiLevel == "attention":
		riskLevel = "mutate"
	case aiLevel == "healthy":
		riskLevel = "read"
	case run.FailedChecks > 0 || run.Status == "critical":
		riskLevel = "high_risk"
	case run.WarningChecks > 0 || run.Status == "warning" || run.Status == "partial":
		riskLevel = "mutate"
	}

	quietIdle := false
	hasActivity := true
	if explicitActivityItems > 0 && !anyMeaningfulActivity &&
		run.Status == "success" && run.FailedChecks == 0 && run.WarningChecks == 0 && run.OfflineTargets == 0 {
		quietIdle = true
		hasActivity = false
	}

	scenario := "observability"
	if explicitActivityItems > 0 {
		scenario = "auth_security"
		if digestKind == "" {
			digestKind = "activity"
		}
	}

	actorName := strings.TrimSpace(run.TriggeredBy)
	if actorName == "" || strings.EqualFold(actorName, "system") {
		actorName = "system"
	}
	data := map[string]any{
		"run_id":                  run.ID,
		"schedule_id":             run.ScheduleID,
		"schedule_name":           agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(run.ScheduleName)), 120),
		"skills":                  run.Skills,
		"targets":                 targets,
		"active_targets":          activeTargets,
		"status":                  run.Status,
		"risk_level":              riskLevel,
		"scenario":                scenario,
		"trigger_kind":            run.TriggerKind,
		"actor_user_id":           actorName,
		"actor_username":          actorName,
		"actor_kind":              inferWebhookActorKind(actorName, actorName),
		"summary":                 agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(run.Summary)), 320),
		"has_meaningful_activity": hasActivity,
		"quiet_idle":              quietIdle,
		"counts": map[string]int{
			"targets": run.TotalTargets,
			"assets":  run.TotalAssets,
			"passed":  run.PassedChecks,
			"warning": run.WarningChecks,
			"failed":  run.FailedChecks,
			"skipped": run.SkippedChecks,
			"offline": run.OfflineTargets,
		},
		"started_at":  time.UnixMilli(run.StartedAtMs).UTC().Format(time.RFC3339Nano),
		"finished_at": time.UnixMilli(finishedAt).UTC().Format(time.RFC3339Nano),
		"duration_ms": run.DurationMs,
	}
	if digestKind != "" {
		data["digest_kind"] = digestKind
	}
	if len(userSummaries) > 0 {
		data["user_summaries"] = userSummaries
	}
	if len(healthHighlights) > 0 {
		data["health_highlights"] = healthHighlights
	}
	if len(securityHighlights) > 0 {
		data["security_highlights"] = securityHighlights
	}
	if len(highlights) > 0 {
		data["highlights"] = highlights
	}
	if run.AIAnalysis != nil && run.AIAnalysis.Status == "completed" {
		if lv := strings.ToLower(strings.TrimSpace(run.AIAnalysis.VerdictLevel)); lv != "" {
			data["ai_verdict_level"] = lv
		}
		if h := strings.TrimSpace(agentserver.RedactSecretText(run.AIAnalysis.Headline)); h != "" {
			data["ai_headline"] = agentserver.TruncateUTF8Head(h, 200)
		}
		if len(run.AIAnalysis.ActionableItems) > 0 {
			data["ai_actionable_count"] = len(run.AIAnalysis.ActionableItems)
		}
		if v := strings.TrimSpace(agentserver.RedactSecretText(run.AIAnalysis.Verdict)); v != "" {
			data["ai_verdict"] = agentserver.TruncateUTF8Head(v, 240)
		}
		if s := strings.TrimSpace(agentserver.RedactSecretText(run.AIAnalysis.Summary)); s != "" {
			data["ai_summary"] = agentserver.TruncateUTF8Head(s, 1400)
		}
	}
	return cluster, instance, data
}
