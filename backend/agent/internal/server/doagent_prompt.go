package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/api"
	"github.com/user/doops/agent/internal/dispatcher"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// promptOutcomeUnknown keeps the execution_outcome_unknown contract and names the
// check that could not be proven, so callers know what to verify on the target.
func promptOutcomeUnknown(reason string) string {
	return errExecutionOutcomeUnknown.Error() + ": " + reason
}

func credentialBindingContext(bindings []api.AgentCredentialBinding) (string, error) {
	for _, binding := range bindings {
		if !validCredentialMetadataToken(binding.Name, 128) ||
			!validCredentialUse(CredentialUse(binding.Use)) ||
			!validKubernetesCredentialName(binding.Namespace) ||
			!validKubernetesCredentialName(binding.ResourceName) ||
			!validCredentialMetadataToken(binding.ResourceVersion, 256) ||
			credentialScalarContainsInlineMaterial(binding.ResourceVersion) {
			return "", errors.New("credential_binding_metadata_invalid")
		}
		switch binding.SecretType {
		case "", "Opaque", "kubernetes.io/dockerconfigjson", "kubernetes.io/tls":
		default:
			return "", errors.New("credential_binding_metadata_invalid")
		}
		if binding.Digest != "" && !validCredentialSHA256Digest(binding.Digest) {
			return "", errors.New("credential_binding_metadata_invalid")
		}
		if binding.Use == string(CredentialUseDatabase) {
			if len(binding.Keys) == 0 {
				return "", errors.New("credential_binding_metadata_invalid")
			}
		}
		if binding.Use == string(CredentialUseHelmPull) {
			if binding.ContextKind != "helm-native" || !validNativeHelmSocketPath(binding.ContextSocket) || binding.SecretType != "" {
				return "", errors.New("credential_binding_metadata_invalid")
			}
		}
		for _, key := range binding.Keys {
			if !validCredentialMetadataToken(key, 253) || credentialScalarContainsInlineMaterial(key) {
				return "", errors.New("credential_binding_metadata_invalid")
			}
		}
	}
	encoded, err := json.Marshal(bindings)
	if err != nil {
		return "", errors.New("credential_binding_metadata_invalid")
	}
	return string(encoded), nil
}

func hasHelmCredentialBinding(bindings []api.AgentCredentialBinding) bool {
	for _, binding := range bindings {
		if binding.Use == string(CredentialUseHelmPull) || binding.ContextKind == "helm-native" {
			return true
		}
	}
	return false
}

func hasDatabaseCredentialBinding(bindings []api.AgentCredentialBinding) bool {
	for _, binding := range bindings {
		if binding.Use == string(CredentialUseDatabase) {
			return true
		}
	}
	return false
}

func doagentModeForPrompt(operation, executionMode string) (string, error) {
	operation = strings.ToLower(strings.TrimSpace(operation))
	executionMode = strings.ToLower(strings.TrimSpace(executionMode))
	if executionMode != "" {
		return "", fmt.Errorf("execution_mode is not supported for ordinary agent prompts")
	}
	switch operation {
	case "", "ask":
		return "auto", nil
	case "apply":
		return "build", nil
	default:
		return "", fmt.Errorf("unsupported agent prompt operation: %s", operation)
	}
}

type agentPromptExecutionContext struct {
	NativeMode          string
	RequireToolEvidence bool
	StructuredEvents    bool
	Skill               string
	DisplayInstruction  string
}

// handleAgentPromptWS 封装 doops_agent_prompt 处理逻辑，通过 ACP HTTP API 调用本地 doagent 服务。
// doagentPromptSessionSequence makes every machine-result doagent session id
// unique to one prompt so machine-result tool traces cannot include an old turn.
var doagentPromptSessionSequence atomic.Uint64

const doagentPromptExecutionTimeout = 60 * time.Minute

const doagentInteractiveOutputPolicy = `# 输出模式与表达边界
- 当前为面向信息中心管理员与运维人员的人工对话：请直接使用简洁清晰的中文 Markdown（结论、指标表格、可执行的运维建议）回答。
- 面向不确定性的分析纪律：严格区分「确定事实」「合理推测」与「证据不足/盲区」，禁止无证据定性；探测返回 HTTP 200 时先排查 SPA fallback/兜底页等假阳性；未完成检查、超时或权限不足一律写为盲区，不得当作安全或健康结论。
- 汇报长度与时区纪律：先给核心结论、主要问题与盲区，再按需展开关键证据，避免冗长铺陈导致单轮回复被输出上限截断；HTTP Date 响应头与容器日志默认可能是 GMT/UTC，面向用户汇报时间时换算为东八区（+08:00）并标注时区。
- 禁止未经确认在 DoOps Agent 自身容器/运行环境内直接安装软件或部署服务（即使携带 --apply 也不例外）：若用户要求直接在当前 DoOps Agent 自身环境装包（apt/apk/yum/pip/npm 等）或起业务服务，且用户尚未在本轮对话明确确认临时测试用途与清理风险，严禁直接安装；必须先停下来（1）向用户确认用途是否仅为临时测试（正式/长期服务拒绝装在 Agent 内），（2）明确告知 DoOps Agent 会定期升级、重建并清理容器内本地部署与临时数据，（3）给出最佳实践部署方案（K8s 目标用独立镜像 + Helm Chart 或 Deployment/StatefulSet + PVC 部署到独立业务命名空间；虚机/宿主目标部署到独立业务服务器并使用 Docker Compose 或 systemd + 持久化目录；长期运维工具应固化到自定义镜像构建）。仅在用户明确确认仅为临时测试并接受升级清理风险后才可执行临时测试安装。（注：部署到目标 K8s 集群独立工作负载或远端业务主机属于规范部署，不触发本拦截。）
- 严禁向用户暴露任何内部实现与技术细节：不要提及或输出 Skill、SKILL.md、target.json、DoAgent、ACP、MCP 工具名（如 mcp_doops_* / doops_ssh）、内部脚本路径（如 /app/skills/...）、凭据内部字段或用途名（如 gitCheckout / modelProvider / credential_ref）、模型路径或底层调用链；不要播报「发现某 Skill」「加载说明」「读取工作区文件」等内部动作，始终用业务与运维语言直接汇报现状、根因与建议。
- 除非用户在本轮明确要求 JSON 格式，否则禁止在回答末尾附加原始 ` + "```json" + ` 汇总块。`

func isAutomatedInspectSession(sessionID string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(sessionID)), "skill-inspect-")
}

const doagentSelfInstallTurnReminder = `[DoOps 运行时强制限制 — 未获临时测试确认禁止直接安装]
当前请求涉及直接在 DoOps Agent 自身容器内安装软件或部署服务，且用户尚未明确确认仅用于临时测试。严禁执行任何安装命令（即使携带 --apply）；请立即停步并直接用中文回复用户：（1）向用户确认用途是否仅为临时测试（正式/长期业务拒绝装在 Agent 内）；（2）明确告知 DoOps Agent 会定期升级重建并清理容器内本地部署与数据，无法持久化保留；（3）给出最佳实践部署方案（K8s 集群使用独立镜像 + Helm Chart 或 Deployment/StatefulSet + PVC 部署到独立业务命名空间；虚机/宿主使用独立业务服务器 + Docker Compose 或 systemd + 持久化目录；长期运维工具应固化进自定义镜像构建）。`

var (
	reSelfInstallConfirmReject  = regexp.MustCompile(`(?i)不是测试|非测试|不是临时|非临时|正式业务|正式环境|生产用|生产环境|长期运行|长期使用|线上使用|长期部署|not\s+for\s+test|for\s+production`)
	reSelfInstallConfirmIntent  = regexp.MustCompile(`(?i)确认|同意|知晓|知道|明白|了解|接受|继续|仍要|还是装|帮我装|请安装|可以装|proceed|confirm|yes`)
	reSelfInstallConfirmPurpose = regexp.MustCompile(`(?i)临时测试|仅作测试|仅用于测试|只用于测试|用于测试|只是测试|只做测试|测试用途|用来测试|就是测试|仅测试|测试用|temporary\s+test|temp\s+test|for\s+testing\s+only|only\s+for\s+test`)

	reSelfInstallReadOnly       = regexp.MustCompile(`(?i)只读|排查|检查|查看|是否安装|有没有装|版本查看|仅查询`)
	reSelfInstallExternalTarget = regexp.MustCompile(`(?i)\bhelm\b|\bdeployment\b|\bstatefulset\b|\bdaemonset\b|\bnamespace\b|命名空间|\bk8s\b|kubernetes|集群里部署|发到集群|\bchart\b|\bkubectl\b|\bssh\b|远端|远程主机|业务服务器|虚机|物理机|宿主机|目标机|\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	reSelfInstallAction         = regexp.MustCompile(`(?i)安装|装一个|装个|装一下|装上|部署|apt-get|apt\s+install|apk\s+add|yum\s+install|dnf\s+install|pip3?\s+install|npm\s+install|dpkg\s+-i`)
	reSelfInstallAgentTarget    = regexp.MustCompile(`(?i)doops[\s-]*agent|agent[\s]*(容器|里|内|自身|环境|中)|当前容器|这个容器|本容器|容器里|容器内|apt-get|apt\s+install|apk\s+add|yum\s+install|dnf\s+install|pip3?\s+install|npm\s+install|dpkg\s+-i`)
)

func hasAgentSelfInstallTestConfirmation(instr string) bool {
	text := strings.TrimSpace(instr)
	if text == "" || reSelfInstallConfirmReject.MatchString(text) {
		return false
	}
	return reSelfInstallConfirmIntent.MatchString(text) && reSelfInstallConfirmPurpose.MatchString(text)
}

func looksLikeAgentSelfInstallRequest(instr string) bool {
	text := strings.TrimSpace(instr)
	if text == "" {
		return false
	}
	if reSelfInstallReadOnly.MatchString(text) || reSelfInstallExternalTarget.MatchString(text) {
		return false
	}
	return reSelfInstallAction.MatchString(text) && reSelfInstallAgentTarget.MatchString(text)
}

const envSystemPromptPath = "DOOPS_SYSTEM_PROMPT_PATH"

func hashTargetFacts(facts string) string {
	trimmed := strings.TrimSpace(facts)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])
}

func loadDoagentSystemPrompt(skillsRoot string) (content string, loadedPath string, searched []string) {
	seen := make(map[string]struct{}, 4)
	addCandidate := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		cleaned := filepath.Clean(path)
		if _, dup := seen[cleaned]; dup {
			return
		}
		seen[cleaned] = struct{}{}
		searched = append(searched, cleaned)
	}
	if custom := strings.TrimSpace(os.Getenv(envSystemPromptPath)); custom != "" {
		addCandidate(custom)
	}
	addCandidate("/app/skills/system_prompt.md")
	if root := strings.TrimSpace(skillsRoot); root != "" {
		addCandidate(filepath.Join(root, "system_prompt.md"))
	}
	addCandidate("/app/self-docs/agent/skills/system_prompt.md")

	for _, sp := range searched {
		if data, err := os.ReadFile(sp); err == nil {
			return string(data), sp, searched
		}
	}
	return "", "", searched
}

func buildDoagentSystemPrompt(basePrompt, targetFacts, doopsSessionID, responseFormat string) string {
	var parts []string
	if base := strings.TrimSpace(basePrompt); base != "" {
		parts = append(parts, base)
	}
	if strings.TrimSpace(responseFormat) != "json" && !isAutomatedInspectSession(doopsSessionID) {
		parts = append(parts, doagentInteractiveOutputPolicy)
	}
	if facts := strings.TrimSpace(targetFacts); facts != "" {
		parts = append(parts, facts)
	}
	return strings.Join(parts, "\n\n")
}

func resolveDoagentTargetContext(ctx context.Context) (targetFacts string, kubernetes bool, targetMode string) {
	manifestExecution, managed := ctx.Value(executionTargetManifestKey{}).(executionTargetManifest)
	if managed {
		targetFacts = manifestExecution.promptFacts(time.Now())
		targetMode = manifestExecution.Manifest.Target.Mode
		if manifestExecution.Manifest.Revision > 0 {
			hasClusterResource := false
			for _, res := range manifestExecution.Manifest.Resources {
				if res.Kind == "cluster" {
					hasClusterResource = true
					break
				}
			}
			if hasClusterResource {
				kubernetes = manifestExecution.Manifest.hasUsableCluster()
			} else if k8s := manifestExecution.Manifest.Target.KubernetesAvailable; k8s != nil {
				kubernetes = *k8s
			} else {
				kubernetes = currentTargetRuntime(ctx).Kubernetes
			}
			return targetFacts, kubernetes, targetMode
		}
	}
	rt := currentTargetRuntime(ctx)
	targetFacts += rt.promptFacts()
	kubernetes = rt.Kubernetes
	targetMode = rt.mode()
	return targetFacts, kubernetes, targetMode
}

func (gw *Gateway) handleAgentPromptWS(ctx context.Context, reqID interface{}, doopsSessionID string, instr string, attachments []api.AgentPromptAttachment, model string, responseFormat string, execution agentPromptExecutionContext, pushProgress notificationSender, writeJSON func(v interface{})) {
	ctx, cancelExecution := context.WithTimeout(ctx, doagentPromptExecutionTimeout)
	defer cancelExecution()
	log.Printf("🤖 WS Running doagent via ACP HTTP: session=%s structured=%t model=%s",
		doopsSessionID, responseFormat == "json", model)

	if strings.TrimSpace(instr) == "" && len(attachments) == 0 {
		// doagent decides an empty prompt before its admission path and creates
		// no turn; reject it here so the Gateway never opens a session or sends
		// a cancel for input it can already classify.
		writeJSON(buildErrorResponse(reqID, -32602, doagentPromptNoPrompt))
		return
	}

	if redacted, changed := redactPromptInput(instr); changed {
		instr = redacted
		log.Printf("[doagent] prompt_input_redacted: session=%s mode=%s", doopsSessionID, promptRedactionMode())
	}

	if responseFormat != "json" {
		displayInstr := execution.DisplayInstruction
		if strings.TrimSpace(displayInstr) == "" {
			displayInstr = instr
		}
		if redacted, changed := redactPromptInput(displayInstr); changed {
			displayInstr = redacted
		}
		executionID := agentExecutionIDFromContext(ctx)
		turnID := executionID
		if turnID == "" {
			turnID = "turn-" + randomHex(8)
		}
		liveTurn := gw.promptTurnHub().begin(
			doopsSessionID,
			turnID,
			executionID,
			displayInstr,
			execution.RequireToolEvidence,
			cancelExecution,
		)
		origPush := pushProgress
		pushProgress = func(evt notificationEvent) {
			seq := liveTurn.publish(evt)
			if seq > 0 {
				evt.Seq = seq
			}
			origPush(evt)
		}
		origWrite := writeJSON
		writeJSON = func(v interface{}) {
			liveTurn.finish(v)
			origWrite(v)
		}
		defer liveTurn.finishIfMissing(buildErrorResponse(reqID, -32603, "agent_turn_terminal_missing"))
	}

	var mutationContext string
	if execution.RequireToolEvidence {
		var err error
		mutationContext, err = mutationContextDigest(doopsSessionID, instr)
		if err != nil {
			writeJSON(buildErrorResponse(reqID, -32602, "doagent_apply_mutation_context_invalid"))
			return
		}
	}

	doagentURL := configuredDoagentURL()
	if err := ensureDoagentAvailable(doagentURL); err != nil {
		writeJSON(buildErrorResponse(reqID, -32603, "doagent_unavailable"))
		return
	}
	if err := requireDoagentPromptAdmission(ctx, doagentURL); err != nil {
		writeJSON(buildErrorResponse(reqID, -32603, err.Error()))
		return
	}
	// Machine-result prompts use a fresh doagent session so their tool trace
	// catalog and turn_finished boundary cannot include a previous turn.
	var entry *sessionEntry
	if responseFormat != "json" {
		gw.sessionMapMu.RLock()
		entry = gw.sessionMap[doopsSessionID]
		gw.sessionMapMu.RUnlock()
	}

	var targetSessionID string
	var prevTargetFactsHash string
	if entry != nil {
		gw.sessionMapMu.Lock()
		targetSessionID = entry.doagentSessionID
		prevTargetFactsHash = entry.targetFactsHash
		entry.lastUsed = time.Now()
		gw.sessionMapMu.Unlock()
	}
	basePrompt, promptLoadedPath, sysPromptPaths := loadDoagentSystemPrompt(gw.skillsRootDir())
	if promptLoadedPath == "" {
		log.Printf("⚠️ [doagent] system prompt file not found in %v; continuing with runtime prompt policy only", sysPromptPaths)
	} else if targetSessionID == "" {
		log.Printf("📋 首次会话，已注入系统提示词: %s (%d bytes)", promptLoadedPath, len(basePrompt))
	}
	_, managed := ctx.Value(executionTargetManifestKey{}).(executionTargetManifest)
	targetFacts, kubernetes, targetMode := resolveDoagentTargetContext(ctx)
	targetFactsHash := hashTargetFacts(targetFacts)
	systemPrompt := buildDoagentSystemPrompt(basePrompt, targetFacts, doopsSessionID, responseFormat)

	// 首次会话：创建 doagent session 并注入系统提示词
	if targetSessionID == "" {
		// Direct ACP sessions use the DoAgent workspace mount. A
		// manifest-capable tunnel pins target.json in the configured workspace.
		cwd := "/root/ws/" + doopsSessionID
		if managed {
			var err error
			cwd, err = workspacePath(doopsSessionID)
			if err != nil {
				writeJSON(buildErrorResponse(reqID, -32602, err.Error()))
				return
			}
		}
		requestedSessionID := doopsSessionID
		if responseFormat == "json" {
			requestedSessionID = fmt.Sprintf("%s-json-%d-%d", doopsSessionID, time.Now().UnixNano(), doagentPromptSessionSequence.Add(1))
		}
		createResp, err := doagentRPCContext(ctx, doagentURL, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      "create-" + doopsSessionID,
			"method":  "session/new",
			"params": map[string]interface{}{
				"sessionId":      requestedSessionID,
				"systemPrompt":   systemPrompt,
				"cwd":            cwd,
				"permissionMode": "auto",
				"hidden":         responseFormat == "json",
			},
		})
		if err != nil {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_session_create_failed"))
			return
		}

		if result, ok := createResp["result"].(map[string]interface{}); ok {
			if sid, ok := result["sessionId"].(string); ok {
				targetSessionID = sid
			}
		}
		if targetSessionID == "" {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_session_create_invalid"))
			return
		}

		if responseFormat != "json" {
			gw.sessionMapMu.Lock()
			gw.sessionMap[doopsSessionID] = &sessionEntry{
				doagentSessionID: targetSessionID,
				lastUsed:         time.Now(),
				targetFactsHash:  targetFactsHash,
			}
			gw.sessionMapMu.Unlock()
		}
		log.Printf("🔗 Bound Doops Session %s -> doagent Session %s", doopsSessionID, targetSessionID)
	} else {
		// DoOps owns the per-prompt allowlist and never exposes an interactive
		// permission UI. Refresh reused sessions so older sessions created with
		// restricted mode cannot emit permission.updated for an allowed tool.
		if _, err := doagentRPCContext(ctx, doagentURL, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      "refresh-permission-" + doopsSessionID,
			"method":  "session/new",
			"params": map[string]interface{}{
				"sessionId":      targetSessionID,
				"systemPrompt":   systemPrompt,
				"permissionMode": "auto",
			},
		}); err != nil {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_permission_mode_configuration_failed"))
			return
		}
	}

	// 仅当调用方显式指定时覆盖模型，并在复用会话时同样生效。
	if model != "" {
		targetModel := model
		if !strings.Contains(targetModel, "/") {
			targetModel = "openai/" + targetModel
		}
		if _, err := doagentRPCContext(ctx, doagentURL, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      "setmodel-" + doopsSessionID,
			"method":  "session/setModel",
			"params": map[string]interface{}{
				"sessionId": targetSessionID,
				"model":     targetModel,
			},
		}); err != nil {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_model_configuration_failed"))
			return
		}
	}

	if _, err := doagentRPCContext(ctx, doagentURL, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "setmode-" + doopsSessionID,
		"method":  "session/setMode",
		"params": map[string]interface{}{
			"sessionId": targetSessionID,
			"modeId":    execution.NativeMode,
		},
	}); err != nil {
		writeJSON(buildErrorResponse(reqID, -32603, "doagent_mode_configuration_failed"))
		return
	}
	log.Printf("🧭 Session %s using native doagent mode %s", targetSessionID, execution.NativeMode)

	var promptAttachments []map[string]interface{}
	if len(attachments) > 0 {
		var uploadErr error
		promptAttachments, uploadErr = gw.uploadAgentPromptAttachments(ctx, doagentURL, doopsSessionID, attachments)
		if uploadErr != nil {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_attachment_upload_failed"))
			return
		}
	}

	// 启动 SSE 事件订阅（在 prompt 之前连接，防止丢失事件）
	// Caller cancellation must not close the terminal-evidence subscription.
	sseCtx, sseCancel := context.WithCancel(context.WithoutCancel(ctx))

	sseDone := make(chan struct{})
	var sseErr error
	var terminalSeen atomic.Bool
	sseReady := make(chan error, 1)
	turnIDReady := make(chan string, 1)
	toolTraces := newDoagentToolTraceCollector(false)
	toolTraces.ordinaryAsk = !execution.RequireToolEvidence
	toolTraces.allowBashApplyEvidence = execution.RequireToolEvidence && !skillRequiresStructuredMutationMCP(execution.Skill)
	toolTraces.bindSession(doopsSessionID)
	effectiveModel := strings.TrimSpace(model)
	if effectiveModel != "" && !strings.Contains(effectiveModel, "/") {
		effectiveModel = "openai/" + effectiveModel
	}
	if effectiveModel == "" {
		effectiveModel = strings.TrimSpace(inspectDoagentModelChannels().model)
	}
	if validCredentialMetadataToken(effectiveModel, 128) {
		toolTraces.setDefaultModel(effectiveModel)
	}
	origWriteJSON := writeJSON
	writeJSON = func(v interface{}) {
		origWriteJSON(toolTraces.attachUsageToResponse(v))
	}
	go func() {
		defer close(sseDone)
		sseErr = subscribeDoagentSSEWithCollectorReady(
			sseCtx,
			doagentURL,
			targetSessionID,
			pushProgress,
			func(update map[string]interface{}) error {
				if err := toolTraces.collect(update); err != nil {
					return err
				}
				if update["sessionUpdate"] == "turn_finished" {
					switch update["status"] {
					case "completed", "cancelled", "failed", "interrupted", "needs_input", "stale_prompt_recovered":
						terminalSeen.Store(true)
					}
				}
				return nil
			},
			turnIDReady,
			true,
			responseFormat != "json" && !execution.RequireToolEvidence,
			sseReady,
			execution.StructuredEvents,
		)
	}()
	defer func() {
		sseCancel()
		<-sseDone
	}()
	select {
	case err := <-sseReady:
		if err != nil {
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_sse_unavailable"))
			return
		}
	case <-ctx.Done():
		writeJSON(promptContextResponse(reqID, ctx.Err(), true))
		return
	}

	// session/prompt 只返回本轮 turnId；终态仍以同 turn 的 SSE turn_finished 为准。
	// A reused ACP session may retain its initial system prompt. Only prepend
	// targetFacts to the user turn when the facts actually changed since the
	// last delivered turn, avoiding unbounded repetition in long conversations.
	targetFactsInjectedOnReuse := false
	if managed && entry != nil && targetFactsHash != "" && targetFactsHash != prevTargetFactsHash {
		instr = targetFacts + "\n" + instr
		targetFactsInjectedOnReuse = true
	}
	if responseFormat != "json" && !isAutomatedInspectSession(doopsSessionID) {
		secret := processMutationAuthoritySecret
		if secret == "" {
			secret = strings.TrimSpace(os.Getenv("DO_AGENT_MUTATION_AUTHORITY_SECRET"))
		}
		if hasAgentSelfInstallTestConfirmation(instr) {
			if err := dispatcher.ConfirmAgentSelfInstallForSessionWithSecret(doopsSessionID, secret); err != nil {
				log.Printf("⚠️ [doagent] failed to persist self-install temp-test confirmation for session %s: %v", doopsSessionID, err)
			} else {
				log.Printf("✅ [doagent] session %s confirmed temporary-test self-install", doopsSessionID)
			}
			if targetSessionID != "" && targetSessionID != doopsSessionID {
				_ = dispatcher.ConfirmAgentSelfInstallForSessionWithSecret(targetSessionID, secret)
			}
		} else if !dispatcher.IsAgentSelfInstallConfirmedForSessionWithSecret(doopsSessionID, secret) && looksLikeAgentSelfInstallRequest(instr) {
			instr = doagentSelfInstallTurnReminder + "\n\n用户原始请求：\n" + instr
		}
	}
	promptValue := interface{}(instr)
	if len(promptAttachments) > 0 {
		content := make([]interface{}, 0, len(promptAttachments)+1)
		if instr != "" {
			content = append(content, map[string]interface{}{"type": "text", "text": instr})
		}
		for _, attachment := range promptAttachments {
			content = append(content, attachment)
		}
		promptValue = content
	}
	promptParams := map[string]interface{}{"sessionId": targetSessionID, "prompt": promptValue}
	promptParams["mode"] = "reject"
	if deadline, ok := ctx.Deadline(); ok {
		promptParams["wallClockTimeoutSecs"] = max(1, int64(time.Until(deadline)/time.Second))
	}
	allowedTools := doagentAllowedTools(execution.RequireToolEvidence, execution.Skill, kubernetes, targetMode)
	promptParams["allowedTools"] = allowedTools
	promptParams["mutationAuthorized"] = execution.RequireToolEvidence
	if execution.RequireToolEvidence {
		// doagent owns bounded continuation within the same authorized turn.
		promptParams["completionReview"] = true
		authorityID, issuedAt, authorityToken, authorityDigest, authorityErr :=
			newMutationAuthorization(targetSessionID, allowedTools, mutationContext, time.Now())
		if authorityErr != nil {
			sseCancel()
			<-sseDone
			writeJSON(buildErrorResponse(reqID, -32603, "doagent_mutation_authority_unavailable"))
			return
		}
		promptParams["mutationAuthorizationId"] = authorityID
		promptParams["mutationAuthorizationIssuedAt"] = issuedAt
		promptParams["mutationAuthorizationToken"] = authorityToken
		promptParams["mutationContextDigest"] = mutationContext
		toolTraces.bindMutationAuthority(authorityDigest)
	}
	if responseFormat == "json" {
		promptParams["response_format"] = "json"
	}
	promptParams["responseMode"] = "stream"
	if ctx.Err() != nil {
		writeJSON(promptContextResponse(reqID, ctx.Err(), true))
		return
	}
	promptResponse, promptErr := doagentRPCContext(ctx, doagentURL, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "prompt-" + doopsSessionID,
		"method":  "session/prompt",
		"params":  promptParams,
	})
	admission := classifyDoagentPromptAdmission(promptResponse)
	if promptErr != nil && admission.kind == promptAdmissionMalformed {
		// A transport failure can hide an accepted prompt; only the wire shape
		// without a result can be promoted to the transport category here.
		admission = promptAdmission{kind: promptAdmissionTransportFailed, detail: "rpc transport error"}
	}
	logDoagentPromptAdmission(doopsSessionID, targetSessionID, admission)

	switch admission.kind {
	case promptAdmissionAccepted:
		if targetFactsInjectedOnReuse && entry != nil {
			gw.sessionMapMu.Lock()
			entry.targetFactsHash = targetFactsHash
			gw.sessionMapMu.Unlock()
		}
		turnIDReady <- admission.turnID
		close(turnIDReady)
	case promptAdmissionNoPrompt:
		// No turn exists and doagent never touched the queue; a cancel would
		// disturb the session's real work.
		writeJSON(buildErrorResponse(reqID, -32602, doagentPromptNoPrompt))
		return
	case promptAdmissionQueuedNoTurn:
		settleQueuedPromptWS(ctx, reqID, doagentURL, targetSessionID, admission, writeJSON)
		return
	case promptAdmissionBusy:
		writeJSON(buildErrorResponse(reqID, -32603, doagentPromptBusy))
		return
	case promptAdmissionTimedOut:
		writeJSON(buildErrorResponse(reqID, -32603, doagentPromptAdmissionTimeout))
		return
	case promptAdmissionRejected:
		writeJSON(buildErrorResponse(reqID, -32003, "doagent_prompt_rejected"))
		return
	default:
		// A malformed or transport-failed answer can hide an accepted prompt.
		// Without its turn ID even a cancel ACK cannot prove which execution has
		// stopped, so keep the unknown-outcome protection.
		if responseFormat == "json" {
			// This session belongs exclusively to this prompt. Shared streaming
			// sessions may contain another turn whose cancellation we do not own.
			_ = cancelDoagentPrompt(ctx, doagentURL, targetSessionID, nil, &terminalSeen, doagentCancellationTimeout)
		}
		reason := "prompt_turn_id_missing"
		if admission.kind == promptAdmissionTransportFailed {
			reason = "prompt_transport_failed"
		}
		writeJSON(buildErrorResponse(reqID, -32603, promptOutcomeUnknown(reason)))
		return
	}

	// Wait for the turn's terminal state. Verified tool success remains a fact,
	// but a partially completed or interrupted request must not become success.
	select {
	case <-ctx.Done():
		if err := cancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout); err != nil {
			message := promptOutcomeUnknown("cancel_unconfirmed")
			if execution.RequireToolEvidence {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, message))
			} else {
				writeJSON(buildErrorResponse(reqID, -32603, message))
			}
			return
		}
		if !execution.RequireToolEvidence {
			writeJSON(promptContextResponse(reqID, ctx.Err(), false))
			return
		}
	case <-sseDone:
	}
	if !terminalSeen.Load() {
		_ = cancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout)
		reason := "turn_finished_missing"
		if sseErr != nil {
			reason += " (" + sanitizeSecretText(sseErr.Error()) + ")"
		}
		if execution.RequireToolEvidence {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, promptOutcomeUnknown(reason)))
		} else {
			writeJSON(buildErrorResponse(reqID, -32603, promptOutcomeUnknown(reason)))
		}
		return
	}
	if ctx.Err() != nil && !execution.RequireToolEvidence {
		_ = cancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout)
		writeJSON(promptContextResponse(reqID, ctx.Err(), false))
		return
	}
	if execution.RequireToolEvidence {
		if unresolved := toolTraces.unresolvedMutationSummary(); unresolved != "" {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, promptOutcomeUnknown("unverified_mutation "+unresolved)))
			return
		}
		if err := toolTraces.requireCompletedToolEvidence(); err != nil {
			if ctx.Err() != nil && strings.HasPrefix(err.Error(), "doagent_apply_tool_evidence_missing") {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32007, "operation canceled"))
			} else {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0, err.Error()))
			}
			return
		}
		if sseErr != nil {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0,
				"doagent_apply_incomplete: "+sanitizeSecretText(sseErr.Error())))
			return
		}
		writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0, ""))
		return
	}
	if failure := toolTraces.askFailureResponse(reqID); failure != nil {
		writeJSON(*failure)
		return
	}
	if sseErr != nil && !errors.Is(sseErr, context.Canceled) {
		log.Printf("doagent execution failed: session=%s category=doagent_execution_failed detail=%s",
			targetSessionID, sanitizeSecretText(sseErr.Error()))
		pushProgress(errorNotification("[error] " + sanitizeSecretText(sseErr.Error())))
		writeJSON(buildToolErrorResponse(reqID, "doagent_execution_failed"))
		return
	}
	if responseFormat == "json" {
		resultText, structuredContent, err := toolTraces.structuredResult(false)
		if err != nil {
			writeJSON(buildToolErrorResponse(reqID, fmt.Sprintf("read final machine result: %v", err)))
			return
		}
		writeJSON(buildStructuredSuccessResponse(reqID, resultText, structuredContent))
		return
	}

	answer, err := toolTraces.finalAnswer()
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
		return
	}
	writeJSON(buildSuccessResponse(reqID, answer))
}

// Apply facts come only from verified runtime receipts. Keep unknown outcomes
// as RPC errors for the Gateway's quarantine contract, with the history in data.
func buildDoagentApplyResponse(reqID interface{}, traces *doagentToolTraceCollector, code int, message string) api.JSONRPCResponse {
	text, report, err := traces.verifiedMutationResult()
	if err != nil {
		return buildErrorResponse(reqID, -32603, promptOutcomeUnknown("mutation_report_invalid"))
	}
	if code != 0 {
		report["outcome"] = "unknown"
		if code == -32007 {
			report["outcome"] = "cancelled"
		}
		response := buildErrorResponse(reqID, code, message)
		response.Error.Data = map[string]interface{}{"structuredContent": report}
		return response
	}
	if message != "" {
		return buildStructuredToolErrorResponse(reqID, message+"\n"+text, map[string]interface{}{
			"structuredContent": report,
		})
	}
	response := buildStructuredSuccessResponse(reqID, text, report)
	response.Result.(map[string]interface{})["isError"] = false
	return response
}
