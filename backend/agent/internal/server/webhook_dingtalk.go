package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	dingtalkRateLimitPerMinute = 18
	dingtalkRateLimitCooldown  = 65 * time.Second
)

var dingtalkDisplayLocation = time.FixedZone("CST", 8*3600)

type dingtalkWebhookAdapter struct{}

type dingtalkMarkdownPayload struct {
	MsgType  string                  `json:"msgtype"`
	Markdown dingtalkMarkdownContent `json:"markdown"`
	At       *dingtalkAtConfig       `json:"at,omitempty"`
}

type dingtalkMarkdownContent struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

type dingtalkAtConfig struct {
	AtMobiles []string `json:"atMobiles,omitempty"`
	IsAtAll   bool     `json:"isAtAll,omitempty"`
}

type dingtalkAPIResponse struct {
	ErrCode int `json:"errcode"`
}

// dingtalkSign computes the base64 HMAC-SHA256 signature required by DingTalk
// custom robots: base64(HMAC_SHA256(secret, "<timestamp_ms>\n<secret>")).
func dingtalkSign(secret string, timestampMs int64) string {
	stringToSign := strconv.FormatInt(timestampMs, 10) + "\n" + secret
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// dingtalkSignedURL appends DingTalk's timestamp and URL-encoded sign query
// parameters when signSecret is configured, preserving existing query parameters
// such as access_token.
func dingtalkSignedURL(rawURL, signSecret string, now time.Time) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(signSecret)
	if secret == "" {
		return u.String(), nil
	}
	tsMs := now.UnixMilli()
	sig := dingtalkSign(secret, tsMs)
	q := u.Query()
	q.Set("timestamp", strconv.FormatInt(tsMs, 10))
	q.Set("sign", sig)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (dingtalkWebhookAdapter) BuildRequest(ctx context.Context, job *webhookDeliveryJob, now time.Time) (*http.Request, error) {
	targetURL, err := dingtalkSignedURL(job.URL, job.SignSecret, now)
	if err != nil {
		return nil, err
	}
	body, err := renderDingTalkMarkdownPayload(job)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "DoOps-Webhook/1")
	return req, nil
}

// ClassifyResponse parses DingTalk's JSON errcode on HTTP 2xx responses so
// signature/token/rate-limit rejections are never misclassified as delivered.
// The upstream errmsg text is intentionally ignored and never persisted.
func (dingtalkWebhookAdapter) ClassifyResponse(statusCode int, headers http.Header, body []byte) (string, bool, time.Duration) {
	if statusCode >= 200 && statusCode < 300 {
		var parsed dingtalkAPIResponse
		if len(bytes.TrimSpace(body)) == 0 {
			return "dingtalk_invalid_response", false, 0
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "dingtalk_invalid_response", false, 0
		}
		switch parsed.ErrCode {
		case 0:
			return "", false, 0
		case 130101, 410100:
			return "dingtalk_rate_limited", true, dingtalkRateLimitCooldown
		case 310000:
			return "dingtalk_security_rejected", false, 0
		case 300001, 300002, 400014:
			return "dingtalk_invalid_token", false, 0
		default:
			if parsed.ErrCode >= 500000 {
				return "dingtalk_server_error", true, 0
			}
			return "dingtalk_api_error", false, 0
		}
	}
	retryAfter := webhookRetryAfter(headers.Get("Retry-After"))
	if statusCode == http.StatusTooManyRequests {
		if retryAfter < dingtalkRateLimitCooldown {
			retryAfter = dingtalkRateLimitCooldown
		}
		return "dingtalk_rate_limited", true, retryAfter
	}
	if statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooEarly || statusCode >= 500 {
		return fmt.Sprintf("http_%d", statusCode), true, retryAfter
	}
	return fmt.Sprintf("http_%d", statusCode), false, 0
}

type dingtalkEventEnvelope struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	OccurredAt string         `json:"occurred_at"`
	Data       map[string]any `json:"data"`
}

func renderDingTalkMarkdownPayload(job *webhookDeliveryJob) ([]byte, error) {
	var env dingtalkEventEnvelope
	if len(job.Body) > 0 {
		_ = json.Unmarshal(job.Body, &env)
	}
	eventType := nonEmptyOr(env.Type, job.EventType)
	occurredAt := nonEmptyOr(env.OccurredAt, job.OccurredAt)
	data := env.Data
	if data == nil {
		data = map[string]any{}
	}

	strField := func(keys ...string) string {
		for _, k := range keys {
			if raw, ok := data[k]; ok && raw != nil {
				if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
				if f, ok := raw.(float64); ok && f != 0 {
					return strconv.FormatInt(int64(f), 10)
				}
			}
		}
		return ""
	}
	intField := func(keys ...string) int64 {
		for _, k := range keys {
			if raw, ok := data[k]; ok && raw != nil {
				switch v := raw.(type) {
				case float64:
					return int64(v)
				case int64:
					return v
				case int:
					return int64(v)
				}
			}
		}
		return 0
	}

	actorName := nonEmptyOr(strField("actor_username"), nonEmptyOr(job.ActorUsername, strField("actor_user_id", "requested_by")))
	if actorName == "" {
		actorName = nonEmptyOr(job.ActorUserID, "系统自动")
	}
	if strings.EqualFold(actorName, "internal") || strings.EqualFold(actorName, "system") {
		actorName = "系统自动"
	}
	channelLabel := webhookClientChannelLabel(strField("client_channel"))
	actorDisplay := fmt.Sprintf("`%s`", dingtalkEscapeInline(actorName))
	if channelLabel != "" {
		actorDisplay += "（" + channelLabel + "）"
	}

	cluster := nonEmptyOr(strField("cluster"), job.Cluster)
	instance := nonEmptyOr(strField("instance"), job.Instance)
	targetScope := formatDingTalkScope(cluster, instance)

	scenario := nonEmptyOr(strField("scenario"), defaultScenarioForEventType(eventType))
	scenarioLabel := webhookScenarioDisplayLabel(scenario)

	status := strField("status", "state")
	riskLevel := strField("risk_level")
	durationMs := intField("duration_ms")
	errorCategory := strField("error_category", "reason")
	auditID := strField("audit_id")
	executionID := strField("execution_id")
	targetResource := strField("target_resource")

	icon := "🟢"
	shouldMention := false
	isHighRisk := riskLevel == "high_risk" || riskLevel == "security" || riskLevel == "alert"
	isAbnormal := webhookStatusIsAbnormal(status)

	switch {
	case eventType == "webhook.test":
		icon = "🔔"
	case eventType == "monitor.alert.opened" || eventType == "agent.disconnected" || eventType == "execution.outcome_unknown":
		icon = "🔴"
		shouldMention = true
	case eventType == "monitor.alert.resolved" || eventType == "agent.connected":
		icon = "🟢"
	case isAbnormal:
		icon = "🔴"
		shouldMention = true
	case isHighRisk:
		icon = "⚠️"
		shouldMention = true
	}

	var heading, title, operationText, resultText string
	var extraLines []string

	switch eventType {
	case "webhook.test":
		heading = fmt.Sprintf("### %s DoOps 通知测试", icon)
		title = fmt.Sprintf("[DoOps] %s 通知渠道测试", icon)
		operationText = fmt.Sprintf("端点连通性自测（`%s`）", dingtalkEscapeInline(nonEmptyOr(job.EndpointName, job.EndpointID)))
		resultText = "✅ 钉钉 Webhook 配置与加签校验正常"

	case "execution.finished", "execution.outcome_unknown":
		opLabel := nonEmptyOr(strField("operation_label"), webhookActionDisplayLabel(strField("action")))
		heading = fmt.Sprintf("### %s DoOps 操作通知 · %s", icon, scenarioLabel)
		agentTitle := strings.Trim(cluster+"/"+instance, "/")
		title = fmt.Sprintf("[DoOps] %s %s · %s · %s", icon, actorName, nonEmptyOr(agentTitle, scenarioLabel), opLabel)
		operationText = opLabel
		resultText = formatDingTalkResult(status, durationMs, errorCategory)

	case "admin.mutation":
		opLabel := nonEmptyOr(strField("operation_label"), "平台管理变更")
		heading = fmt.Sprintf("### %s DoOps 管理变更 · %s", icon, scenarioLabel)
		title = fmt.Sprintf("[DoOps] %s %s · %s · %s", icon, actorName, scenarioLabel, opLabel)
		operationText = opLabel
		if route := strField("route"); route != "" {
			method := strField("method")
			operationText += fmt.Sprintf("（`%s %s`）", dingtalkEscapeInline(method), dingtalkEscapeInline(route))
		}
		if targetResource != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **变更对象**：`%s`", dingtalkEscapeInline(targetResource)))
		}
		resultText = formatDingTalkResult(status, durationMs, errorCategory)

	case "credential.changed":
		opLabel := nonEmptyOr(strField("operation_label"), webhookActionDisplayLabel(strField("operation")))
		heading = fmt.Sprintf("### %s DoOps 凭据安全通知 · %s", icon, scenarioLabel)
		title = fmt.Sprintf("[DoOps] %s %s · 凭据治理 · %s", icon, actorName, opLabel)
		operationText = opLabel
		credName := strField("credential_name")
		credType := strField("credential_type")
		credID := strField("credential_id")
		if credName != "" || credID != "" {
			desc := nonEmptyOr(credName, credID)
			if credType != "" {
				desc += " / " + credType
			}
			extraLines = append(extraLines, fmt.Sprintf("- **托管凭据**：`%s`", dingtalkEscapeInline(desc)))
		}
		resultText = formatDingTalkResult(nonEmptyOr(status, "success"), durationMs, errorCategory)

	case "auth.event":
		opLabel := nonEmptyOr(strField("operation_label"), webhookActionDisplayLabel(strField("action")))
		heading = fmt.Sprintf("### %s DoOps 认证与安全通知", icon)
		title = fmt.Sprintf("[DoOps] %s %s · %s", icon, actorName, opLabel)
		operationText = opLabel
		if clientIP := strField("client_ip"); clientIP != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **来源地址**：`%s`", dingtalkEscapeInline(clientIP)))
		}
		if route := strField("route"); route != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **访问路径**：`%s`", dingtalkEscapeInline(route)))
		}
		resultText = formatDingTalkResult(status, durationMs, errorCategory)

	case "background_task.finished":
		opLabel := nonEmptyOr(strField("operation_label"), "后台任务执行完成")
		heading = fmt.Sprintf("### %s DoOps 后台任务通知 · %s", icon, scenarioLabel)
		title = fmt.Sprintf("[DoOps] %s %s · %s", icon, actorName, opLabel)
		operationText = opLabel
		if taskID := strField("task_id"); taskID != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **任务编号**：`%s`", dingtalkEscapeInline(taskID)))
		}
		resultText = formatDingTalkResult(status, durationMs, errorCategory)

	case "monitor.alert.opened", "monitor.alert.resolved":
		stateLabel := "监控告警触发"
		if eventType == "monitor.alert.resolved" {
			stateLabel = "监控告警已恢复"
		}
		heading = fmt.Sprintf("### %s DoOps %s", icon, stateLabel)
		metric := strField("metric")
		assetID := strField("asset_id", "schedule_name")
		title = fmt.Sprintf("[DoOps] %s %s · %s", icon, stateLabel, nonEmptyOr(assetID, nonEmptyOr(targetScope, "监控对象")))
		operationText = stateLabel
		if metric != "" {
			operationText += fmt.Sprintf(" · 指标 `%s`", dingtalkEscapeInline(metric))
		}
		if assetID != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **监控对象**：`%s`", dingtalkEscapeInline(assetID)))
		}
		if thr, ok := data["threshold"]; ok && thr != nil {
			extraLines = append(extraLines, fmt.Sprintf("- **告警阈值**：`%v`", thr))
		}
		resultText = formatDingTalkResult(nonEmptyOr(status, stateLabel), durationMs, errorCategory)

	case "inspection.run.finished":
		schedName := strField("schedule_name")
		runID := strField("run_id")
		triggerKind := strField("trigger_kind")
		planLabel := nonEmptyOr(schedName, "平台自动化巡检")
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "critical", "failed":
			icon = "🚨"
			shouldMention = true
			heading = fmt.Sprintf("### %s DoOps 异常行为告警 · %s", icon, dingtalkEscapeInline(planLabel))
		case "warning", "partial":
			icon = "⚠️"
			shouldMention = true
			heading = fmt.Sprintf("### %s DoOps 行为监控提醒 · %s", icon, dingtalkEscapeInline(planLabel))
		default:
			icon = "📋"
			heading = fmt.Sprintf("### %s DoOps 行为监控简报 · %s", icon, dingtalkEscapeInline(planLabel))
		}
		title = fmt.Sprintf("[DoOps] %s %s · %s", icon, planLabel, formatDingTalkStatusLabel(status))
		triggerLabel := "手动触发"
		if strings.EqualFold(triggerKind, "scheduled") {
			triggerLabel = "定时自动触发"
		}
		operationText = fmt.Sprintf("%s（%s）", dingtalkEscapeInline(planLabel), triggerLabel)
		if rawTargets, ok := data["targets"].([]any); ok && len(rawTargets) > 0 {
			targetLabels := make([]string, 0, len(rawTargets))
			for _, t := range rawTargets {
				if s, ok := t.(string); ok && strings.TrimSpace(s) != "" {
					targetLabels = append(targetLabels, "`"+dingtalkEscapeInline(strings.TrimSpace(s))+"`")
				}
			}
			if len(targetLabels) > 0 {
				extraLines = append(extraLines, fmt.Sprintf("- **监控 Agent**：%s", strings.Join(targetLabels, "、")))
			}
		}
		if summaryText := strField("summary"); summaryText != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **执行结论**：%s", dingtalkTruncateRunes(summaryText, 240)))
		}
		if counts, ok := data["counts"].(map[string]any); ok {
			extraLines = append(extraLines, fmt.Sprintf("- **核查统计**：严重 %v / 告警 %v / 通过 %v / 离线 %v",
				counts["failed"], counts["warning"], counts["passed"], counts["offline"]))
		}
		if rawHighlights, ok := data["highlights"].([]any); ok && len(rawHighlights) > 0 {
			extraLines = append(extraLines, "- **操作行为明细**：")
			for i, item := range rawHighlights {
				if i >= 6 {
					break
				}
				hm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				hActor, _ := hm["actor"].(string)
				hAgent, _ := hm["agent"].(string)
				hRes, _ := hm["resource"].(string)
				hOp, _ := hm["operation"].(string)
				hRisk, _ := hm["risk"].(string)
				badge := "·"
				if hRisk == "critical" {
					badge = "🚨"
				} else if hRisk == "warning" {
					badge = "⚠️"
				}
				parts := make([]string, 0, 4)
				if hActor != "" {
					parts = append(parts, "**`"+dingtalkEscapeInline(hActor)+"`**")
				}
				if hAgent != "" {
					parts = append(parts, "Agent `"+dingtalkEscapeInline(hAgent)+"`")
				}
				if hRes != "" {
					parts = append(parts, "资源 `"+dingtalkEscapeInline(dingtalkTruncateRunes(hRes, 64))+"`")
				}
				if hOp != "" {
					parts = append(parts, dingtalkTruncateRunes(hOp, 90))
				}
				if len(parts) > 0 {
					extraLines = append(extraLines, fmt.Sprintf("  - %s %s", badge, strings.Join(parts, " · ")))
				}
			}
		}
		if aiSummary := strField("ai_summary"); aiSummary != "" {
			extraLines = append(extraLines, fmt.Sprintf("\n**AI 行为研判**：\n\n%s", dingtalkTruncateRunes(aiSummary, 900)))
		} else if aiVerdict := strField("ai_verdict"); aiVerdict != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **AI 研判结论**：%s", dingtalkTruncateRunes(aiVerdict, 240)))
		}
		if runID != "" {
			extraLines = append(extraLines, fmt.Sprintf("- **巡检批次**：`%s`", dingtalkEscapeInline(runID)))
		}
		resultText = formatDingTalkResult(status, durationMs, errorCategory)

	case "agent.connected", "agent.disconnected":
		opLabel := "Agent 节点上线"
		if eventType == "agent.disconnected" {
			opLabel = "Agent 节点离线"
		}
		heading = fmt.Sprintf("### %s DoOps %s", icon, opLabel)
		title = fmt.Sprintf("[DoOps] %s %s · %s", icon, opLabel, nonEmptyOr(targetScope, "目标节点"))
		operationText = opLabel
		if commit := strField("release_commit"); commit != "" {
			if len(commit) > 12 {
				commit = commit[:12]
			}
			extraLines = append(extraLines, fmt.Sprintf("- **节点版本**：`%s`", dingtalkEscapeInline(commit)))
		}
		resultText = opLabel

	default:
		heading = fmt.Sprintf("### %s DoOps 平台事件 · %s", icon, dingtalkEscapeInline(eventType))
		title = fmt.Sprintf("[DoOps] %s %s", icon, eventType)
		operationText = eventType
		resultText = formatDingTalkResult(status, durationMs, errorCategory)
	}

	opts := job.ProviderOptions
	if opts != nil && strings.TrimSpace(opts.Keyword) != "" {
		kw := strings.TrimSpace(opts.Keyword)
		if !strings.Contains(title, kw) {
			title = kw + " " + title
		}
		if !strings.Contains(heading, kw) {
			heading = heading + " [" + dingtalkEscapeInline(kw) + "]"
		}
	}

	lines := []string{heading}
	if eventType != "agent.connected" && eventType != "agent.disconnected" && eventType != "monitor.alert.opened" && eventType != "monitor.alert.resolved" && eventType != "inspection.run.finished" {
		lines = append(lines, fmt.Sprintf("- **操作用户**：%s", actorDisplay))
	}
	if targetScope != "" && eventType != "inspection.run.finished" {
		lines = append(lines, fmt.Sprintf("- **目标 Agent**：%s", targetScope))
	}
	if eventType != "inspection.run.finished" {
		lines = append(lines, fmt.Sprintf("- **操作场景**：%s", scenarioLabel))
	}
	if targetResource != "" && eventType != "admin.mutation" && eventType != "credential.changed" {
		lines = append(lines, fmt.Sprintf("- **操作资源**：`%s`", dingtalkEscapeInline(targetResource)))
	}
	lines = append(lines, fmt.Sprintf("- **执行操作**：%s", operationText))
	lines = append(lines, extraLines...)
	if resultText != "" {
		lines = append(lines, fmt.Sprintf("- **执行结果**：%s", resultText))
	}
	lines = append(lines, fmt.Sprintf("- **发生时间**：%s", formatDingTalkTime(occurredAt)))

	traceParts := make([]string, 0, 3)
	if auditID != "" {
		traceParts = append(traceParts, fmt.Sprintf("`audit-%s`", dingtalkEscapeInline(auditID)))
	}
	if executionID != "" {
		traceParts = append(traceParts, fmt.Sprintf("`%s`", dingtalkEscapeInline(executionID)))
	}
	if len(traceParts) == 0 && env.ID != "" {
		traceParts = append(traceParts, fmt.Sprintf("`%s`", dingtalkEscapeInline(env.ID)))
	}
	if opts != nil && strings.TrimSpace(opts.ConsoleURL) != "" {
		base := strings.TrimRight(strings.TrimSpace(opts.ConsoleURL), "/")
		if eventType == "inspection.run.finished" {
			link := base + "/console?view=console&tab=tasks&sub=runs"
			if runID := strField("run_id"); runID != "" {
				link += "&run=" + url.QueryEscape(runID)
			}
			traceParts = append(traceParts, fmt.Sprintf("[查看行为审计报告](%s)", link))
		} else {
			link := base + "/console?view=audit"
			if auditID != "" {
				link += "&audit_id=" + url.QueryEscape(auditID)
			}
			traceParts = append(traceParts, fmt.Sprintf("[查看控制台审计](%s)", link))
		}
	}
	if len(traceParts) > 0 {
		lines = append(lines, fmt.Sprintf("- **审计追踪**：%s", strings.Join(traceParts, " · ")))
	}

	var atCfg *dingtalkAtConfig
	if shouldMention && opts != nil {
		if opts.AtAllOnRisk {
			atCfg = &dingtalkAtConfig{IsAtAll: true}
		} else if len(opts.AtMobiles) > 0 {
			atCfg = &dingtalkAtConfig{AtMobiles: append([]string(nil), opts.AtMobiles...)}
			mentions := make([]string, 0, len(opts.AtMobiles))
			for _, mobile := range opts.AtMobiles {
				mentions = append(mentions, "@"+mobile)
			}
			lines = append(lines, "", strings.Join(mentions, " "))
		}
	}

	payload := dingtalkMarkdownPayload{
		MsgType: "markdown",
		Markdown: dingtalkMarkdownContent{
			Title: dingtalkTruncateRunes(title, 120),
			Text:  strings.Join(lines, "\n"),
		},
		At: atCfg,
	}
	return json.Marshal(payload)
}

func formatDingTalkScope(cluster, instance string) string {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	switch {
	case cluster != "" && instance != "":
		return fmt.Sprintf("`%s` / `%s`", dingtalkEscapeInline(cluster), dingtalkEscapeInline(instance))
	case cluster != "":
		return fmt.Sprintf("集群 `%s`", dingtalkEscapeInline(cluster))
	case instance != "":
		return fmt.Sprintf("实例 `%s`", dingtalkEscapeInline(instance))
	default:
		return ""
	}
}

func formatDingTalkStatusLabel(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "success", "succeeded", "completed":
		return "✅ 成功"
	case "resolved":
		return "✅ 已恢复"
	case "opened":
		return "🔴 告警触发"
	case "outcome_unknown":
		return "❓ 结果未知"
	case "blocked":
		return "⛔ 已拦截"
	case "forbidden":
		return "🚫 无权限"
	case "warning", "partial":
		return "⚠️ 存在告警"
	case "error", "failed", "critical":
		return "❌ 失败"
	case "canceled":
		return "⏹️ 已取消"
	default:
		return nonEmptyOr(status, "已完成")
	}
}

func formatDingTalkResult(status string, durationMs int64, errorCategory string) string {
	label := formatDingTalkStatusLabel(status)
	var extras []string
	if errorCategory != "" {
		extras = append(extras, "分类 `"+dingtalkEscapeInline(errorCategory)+"`")
	}
	if durationMs > 0 {
		if durationMs < 1000 {
			extras = append(extras, fmt.Sprintf("耗时 %dms", durationMs))
		} else {
			extras = append(extras, fmt.Sprintf("耗时 %.1fs", float64(durationMs)/1000.0))
		}
	}
	if len(extras) > 0 {
		return fmt.Sprintf("%s（%s）", label, strings.Join(extras, "，"))
	}
	return label
}

func formatDingTalkTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Now().In(dingtalkDisplayLocation).Format("2006-01-02 15:04:05 CST")
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.In(dingtalkDisplayLocation).Format("2006-01-02 15:04:05 CST")
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.In(dingtalkDisplayLocation).Format("2006-01-02 15:04:05 CST")
	}
	return raw
}

func dingtalkEscapeInline(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func dingtalkTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}
