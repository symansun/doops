package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// promptOutcomeUnknown keeps the execution_outcome_unknown contract and names the
// check that could not be proven, so callers know what to verify on the target.
func PromptOutcomeUnknown(reason string) string {
	return ErrExecutionOutcomeUnknown.Error() + ": " + reason
}

func CredentialBindingContext(bindings []api.AgentCredentialBinding) (string, error) {
	for _, binding := range bindings {
		if !ValidCredentialMetadataToken(binding.Name, 128) ||
			!ValidCredentialUse(CredentialUse(binding.Use)) ||
			!ValidKubernetesCredentialName(binding.Namespace) ||
			!ValidKubernetesCredentialName(binding.ResourceName) ||
			!ValidCredentialMetadataToken(binding.ResourceVersion, 256) ||
			CredentialScalarContainsInlineMaterial(binding.ResourceVersion) {
			return "", errors.New("credential_binding_metadata_invalid")
		}
		switch binding.SecretType {
		case "", "Opaque", "kubernetes.io/dockerconfigjson", "kubernetes.io/tls":
		default:
			return "", errors.New("credential_binding_metadata_invalid")
		}
		if binding.Digest != "" && !ValidCredentialSHA256Digest(binding.Digest) {
			return "", errors.New("credential_binding_metadata_invalid")
		}
		if binding.Use == string(CredentialUseDatabase) {
			if len(binding.Keys) == 0 {
				return "", errors.New("credential_binding_metadata_invalid")
			}
		}
		if binding.Use == string(CredentialUseHelmPull) {
			if binding.ContextKind != "helm-native" || !ValidNativeHelmSocketPath(binding.ContextSocket) || binding.SecretType != "" {
				return "", errors.New("credential_binding_metadata_invalid")
			}
		}
		for _, key := range binding.Keys {
			if !ValidCredentialMetadataToken(key, 253) || CredentialScalarContainsInlineMaterial(key) {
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

func DoagentModeForPrompt(operation, executionMode string) (string, error) {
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

type AgentPromptExecutionContext struct {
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

const DoagentPromptExecutionTimeout = 60 * time.Minute

const doagentInteractiveOutputPolicy = `# 输出模式与表达边界
- 人工对话直接输出简洁清晰的中文 Markdown（结论前置、指标表格、可执行建议）；除非用户本轮明确要求，否则禁止在回答末尾附加原始 ` + "```json" + ` 汇总块。
- 排障与时区复核：严格区分「确定事实 / 合理推测 / 盲区」，下钻查看内部文件并抽样对照正常样本，时间统一换算为东八区（+08:00）核对因果先序，禁止心算。
- 在 DoOps Agent 自身容器内安装软件或部署服务时，简要提醒容器会定期升级重建并清理容器内本地部署，建议生产/长期服务优先采用 Helm Chart / Docker Compose 等独立部署；用户明确要求执行时按目标授权直接执行。
- 严禁向用户暴露内部实现细节（不提及 Skill、target.json、DoAgent、ACP、MCP 工具名、内部脚本路径或凭据内部字段），始终用业务与运维语言汇报。`

const doagentSubagentRoleGuidance = `# 复杂排障与独立复核委托（仅复杂任务启用，简单排查直接执行）
- 常规单点查询或 <10 步能闭环的排查直接在本会话完成，不要为了简单问题拆子代理增加延迟。
- **只读取证探针（` + "`Agent` 工具，`subagent_type=\"ops-explorer\"`" + `）**：遇到跨多台主机 SSH 采证、多 Pod/海量大日志翻查、陌生目录结构下钻与正常对照组比对时，派发 ` + "`ops-explorer`" + `（可并行多个）在隔离上下文内消化原始长输出，只回收结构化证据摘要（命令、exit_code、UTC/+08:00 时间戳、异常与正常对照表、盲区）。
- **独立对抗复核员（` + "`Agent` 工具，`subagent_type=\"ops-verifier\"`" + `）**：遇到超过 15 轮或经历上下文压缩的复杂根因定位（RCA）即将定论前，或完成 ` + "`--apply`" + ` 线上变更后，派发零历史包袱的 ` + "`ops-verifier`" + ` 独立复核时间线因果先序、是否已下钻对照、以及线上真实终态，打破确认偏误与自查自证。
- 子代理严格只读且继承当前目标授权范围，绝不替代主会话执行变更；派发时必须写清具体目标、待核实假说与所需返回字段。`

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

func HasAgentSelfInstallTestConfirmation(instr string) bool {
	text := strings.TrimSpace(instr)
	if text == "" || reSelfInstallConfirmReject.MatchString(text) {
		return false
	}
	return reSelfInstallConfirmIntent.MatchString(text) && reSelfInstallConfirmPurpose.MatchString(text)
}

func LooksLikeAgentSelfInstallRequest(instr string) bool {
	text := strings.TrimSpace(instr)
	if text == "" {
		return false
	}
	if reSelfInstallReadOnly.MatchString(text) || reSelfInstallExternalTarget.MatchString(text) {
		return false
	}
	return reSelfInstallAction.MatchString(text) && reSelfInstallAgentTarget.MatchString(text)
}

const EnvSystemPromptPath = "DOOPS_SYSTEM_PROMPT_PATH"

func hashTargetFacts(facts string) string {
	trimmed := strings.TrimSpace(facts)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:])
}

func LoadDoagentSystemPrompt(skillsRoot string) (content string, loadedPath string, searched []string) {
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
	if custom := strings.TrimSpace(os.Getenv(EnvSystemPromptPath)); custom != "" {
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

type DoagentPromptAssemblyOptions struct {
	BasePrompt     string
	TargetFacts    string
	SessionID      string
	ResponseFormat string
	TargetMode     string
	Kubernetes     bool
	Apply          bool
	AllowedTools   []string
	SkillsRoot     string
}

func stripMarkedPromptSection(text, section string) string {
	startTag := "<!-- doops:section:" + section + ":start -->"
	endTag := "<!-- doops:section:" + section + ":end -->"
	for {
		startIdx := strings.Index(text, startTag)
		if startIdx < 0 {
			break
		}
		endIdx := strings.Index(text[startIdx:], endTag)
		if endIdx < 0 {
			break
		}
		cutEnd := startIdx + endIdx + len(endTag)
		text = strings.TrimRight(text[:startIdx], "\n") + "\n\n" + strings.TrimLeft(text[cutEnd:], "\n")
	}
	return text
}

func stripPromptSectionMarkers(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!-- doops:section:") && strings.HasSuffix(trimmed, "-->") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func AssembleDoagentSystemPrompt(opts DoagentPromptAssemblyOptions) string {
	var parts []string
	base := strings.TrimSpace(opts.BasePrompt)
	if base != "" {
		if !opts.Apply {
			base = stripMarkedPromptSection(base, "apply")
		}
		base = strings.TrimSpace(stripPromptSectionMarkers(base))
		if base != "" {
			parts = append(parts, base)
		}
	}
	interactive := strings.TrimSpace(opts.ResponseFormat) != "json" && !isAutomatedInspectSession(opts.SessionID)
	if interactive {
		parts = append(parts, doagentInteractiveOutputPolicy)
		if slices.Contains(opts.AllowedTools, "Agent") {
			parts = append(parts, doagentSubagentRoleGuidance)
		}
	}
	if strings.TrimSpace(opts.SkillsRoot) != "" {
		if catalog := FormatDynamicSkillCatalog(opts.SkillsRoot, opts.Kubernetes); catalog != "" {
			parts = append(parts, catalog)
		}
	}
	if facts := strings.TrimSpace(opts.TargetFacts); facts != "" {
		parts = append(parts, facts)
	}
	return strings.Join(parts, "\n\n")
}

func BuildDoagentSystemPrompt(basePrompt, targetFacts, doopsSessionID, responseFormat string) string {
	return AssembleDoagentSystemPrompt(DoagentPromptAssemblyOptions{
		BasePrompt:     basePrompt,
		TargetFacts:    targetFacts,
		SessionID:      doopsSessionID,
		ResponseFormat: responseFormat,
		Apply:          true,
	})
}

func ResolveDoagentTargetContext(ctx context.Context) (targetFacts string, kubernetes bool, targetMode string) {
	manifestExecution, managed := ctx.Value(ExecutionTargetManifestKey{}).(ExecutionTargetManifest)
	if managed {
		m := manifestExecution.Manifest
		targetMode = m.Target.Mode
		if m.Revision > 0 {
			fallbackK8s := false
			if !m.HasClusterResource() && (m.Target.KubernetesAvailable == nil || (!*m.Target.KubernetesAvailable && m.Target.Mode == "kubernetes")) {
				// Self-heal cold-start connect probes on in-cluster Kubernetes
				// Agents when no explicit cluster conflict/loss exists in the
				// manifest and the live runtime API is reachable.
				fallbackK8s = CurrentTargetRuntime(ctx).Kubernetes
			}
			kubernetes = m.EffectiveKubernetesAvailable(fallbackK8s)
			targetFacts = manifestExecution.promptFactsWithKubernetes(time.Now(), kubernetes)
			return targetFacts, kubernetes, targetMode
		}
		targetFacts = manifestExecution.PromptFacts(time.Now())
	}
	rt := CurrentTargetRuntime(ctx)
	targetFacts += rt.PromptFacts()
	kubernetes = rt.Kubernetes
	targetMode = rt.Mode()
	return targetFacts, kubernetes, targetMode
}

func (gw *Gateway) HandleAgentPromptWS(ctx context.Context, reqID interface{}, doopsSessionID string, instr string, attachments []api.AgentPromptAttachment, model string, responseFormat string, execution AgentPromptExecutionContext, pushProgress notificationSender, writeJSON func(v interface{})) {
	ctx, cancelExecution := context.WithTimeout(ctx, DoagentPromptExecutionTimeout)
	defer cancelExecution()
	log.Printf("🤖 WS Running doagent via ACP HTTP: session=%s structured=%t model=%s",
		doopsSessionID, responseFormat == "json", model)

	if strings.TrimSpace(instr) == "" && len(attachments) == 0 {
		// doagent decides an empty prompt before its admission path and creates
		// no turn; reject it here so the Gateway never opens a session or sends
		// a cancel for input it can already classify.
		writeJSON(BuildErrorResponse(reqID, -32602, DoagentPromptNoPrompt))
		return
	}

	if redacted, changed := RedactPromptInput(instr); changed {
		instr = redacted
		log.Printf("[doagent] prompt_input_redacted: session=%s mode=%s", doopsSessionID, PromptRedactionMode())
	}

	if responseFormat != "json" {
		displayInstr := execution.DisplayInstruction
		if strings.TrimSpace(displayInstr) == "" {
			displayInstr = instr
		}
		if redacted, changed := RedactPromptInput(displayInstr); changed {
			displayInstr = redacted
		}
		executionID := agentExecutionIDFromContext(ctx)
		turnID := executionID
		if turnID == "" {
			turnID = "turn-" + RandomHex(8)
		}
		liveTurn := gw.PromptTurnHub().Begin(
			doopsSessionID,
			turnID,
			executionID,
			displayInstr,
			execution.RequireToolEvidence,
			cancelExecution,
		)
		origPush := pushProgress
		pushProgress = func(evt NotificationEvent) {
			seq := liveTurn.Publish(evt)
			if seq > 0 {
				evt.Seq = seq
			}
			origPush(evt)
		}
		origWrite := writeJSON
		writeJSON = func(v interface{}) {
			liveTurn.Finish(v)
			origWrite(v)
		}
		defer liveTurn.finishIfMissing(BuildErrorResponse(reqID, -32603, "agent_turn_terminal_missing"))
	}

	var mutationContext string
	if execution.RequireToolEvidence {
		var err error
		mutationContext, err = mutationContextDigest(doopsSessionID, instr)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, "doagent_apply_mutation_context_invalid"))
			return
		}
	}

	doagentURL := ConfiguredDoagentURL()
	if err := ensureDoagentAvailable(doagentURL); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32603, "doagent_unavailable"))
		return
	}
	if err := requireDoagentPromptAdmission(ctx, doagentURL); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		return
	}
	// Machine-result prompts use a fresh doagent session so their tool trace
	// catalog and turn_finished boundary cannot include a previous turn.
	var entry *SessionEntry
	if responseFormat != "json" {
		gw.SessionMapMu.RLock()
		entry = gw.SessionMap[doopsSessionID]
		gw.SessionMapMu.RUnlock()
	}

	var targetSessionID string
	var prevTargetFactsHash string
	if entry != nil {
		gw.SessionMapMu.Lock()
		targetSessionID = entry.DoagentSessionID
		prevTargetFactsHash = entry.targetFactsHash
		entry.lastUsed = time.Now()
		gw.SessionMapMu.Unlock()
	}
	basePrompt, promptLoadedPath, sysPromptPaths := LoadDoagentSystemPrompt(gw.skillsRootDir())
	if promptLoadedPath == "" {
		log.Printf("⚠️ [doagent] system prompt file not found in %v; continuing with runtime prompt policy only", sysPromptPaths)
	} else if targetSessionID == "" {
		log.Printf("📋 首次会话，已注入系统提示词: %s (%d bytes)", promptLoadedPath, len(basePrompt))
	}
	_, managed := ctx.Value(ExecutionTargetManifestKey{}).(ExecutionTargetManifest)
	targetFacts, kubernetes, targetMode := ResolveDoagentTargetContext(ctx)
	targetFactsHash := hashTargetFacts(targetFacts)
	allowedTools := DoagentAllowedTools(execution.RequireToolEvidence, execution.Skill, kubernetes, targetMode)
	systemPrompt := AssembleDoagentSystemPrompt(DoagentPromptAssemblyOptions{
		BasePrompt:     basePrompt,
		TargetFacts:    targetFacts,
		SessionID:      doopsSessionID,
		ResponseFormat: responseFormat,
		TargetMode:     targetMode,
		Kubernetes:     kubernetes,
		Apply:          execution.RequireToolEvidence,
		AllowedTools:   allowedTools,
		SkillsRoot:     gw.skillsRootDir(),
	})

	// 首次会话：创建 doagent session 并注入系统提示词
	if targetSessionID == "" {
		// Direct ACP sessions use the DoAgent workspace mount. A
		// manifest-capable tunnel pins target.json in the configured workspace.
		cwd := "/root/ws/" + doopsSessionID
		if managed {
			var err error
			cwd, err = workspacePath(doopsSessionID)
			if err != nil {
				writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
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
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_session_create_failed"))
			return
		}

		if result, ok := createResp["result"].(map[string]interface{}); ok {
			if sid, ok := result["sessionId"].(string); ok {
				targetSessionID = sid
			}
		}
		if targetSessionID == "" {
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_session_create_invalid"))
			return
		}

		if responseFormat != "json" {
			gw.SessionMapMu.Lock()
			gw.SessionMap[doopsSessionID] = &SessionEntry{
				DoagentSessionID: targetSessionID,
				lastUsed:         time.Now(),
				targetFactsHash:  targetFactsHash,
			}
			gw.SessionMapMu.Unlock()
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
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_permission_mode_configuration_failed"))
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
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_model_configuration_failed"))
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
		writeJSON(BuildErrorResponse(reqID, -32603, "doagent_mode_configuration_failed"))
		return
	}
	log.Printf("🧭 Session %s using native doagent mode %s", targetSessionID, execution.NativeMode)

	var promptAttachments []map[string]interface{}
	if len(attachments) > 0 {
		var uploadErr error
		promptAttachments, uploadErr = gw.uploadAgentPromptAttachments(ctx, doagentURL, doopsSessionID, attachments)
		if uploadErr != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_attachment_upload_failed"))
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
	toolTraces := NewDoagentToolTraceCollector(false)
	toolTraces.ordinaryAsk = !execution.RequireToolEvidence
	toolTraces.AllowBashApplyEvidence = execution.RequireToolEvidence && !SkillRequiresStructuredMutationMCP(execution.Skill)
	toolTraces.BindSession(doopsSessionID)
	toolTraces.OnToolTerminal = func(trace DoagentToolTrace) {
		if payload, ok := buildDoagentToolSubcommandAudit(doopsSessionID, trace); ok {
			emitSessionSubcommandAuditAsync(doopsSessionID, payload)
		}
	}
	effectiveModel := strings.TrimSpace(model)
	if effectiveModel != "" && !strings.Contains(effectiveModel, "/") {
		effectiveModel = "openai/" + effectiveModel
	}
	if effectiveModel == "" {
		effectiveModel = strings.TrimSpace(InspectDoagentModelChannels().Model)
	}
	if ValidCredentialMetadataToken(effectiveModel, 128) {
		toolTraces.setDefaultModel(effectiveModel)
	}
	origWriteJSON := writeJSON
	writeJSON = func(v interface{}) {
		origWriteJSON(toolTraces.attachUsageToResponse(v))
	}
	go func() {
		defer close(sseDone)
		sseErr = SubscribeDoagentSSEWithCollectorReady(
			sseCtx,
			doagentURL,
			targetSessionID,
			pushProgress,
			func(update map[string]interface{}) error {
				if err := toolTraces.Collect(update); err != nil {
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
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_sse_unavailable"))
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
	if responseFormat != "json" && !isAutomatedInspectSession(doopsSessionID) && strings.TrimSpace(os.Getenv(dispatcher.AgentSelfInstallGuardEnv)) == "1" {
		if HasAgentSelfInstallTestConfirmation(instr) {
			if err := dispatcher.ConfirmAgentSelfInstallForSession(doopsSessionID); err != nil {
				log.Printf("⚠️ [doagent] failed to persist self-install temp-test confirmation for session %s: %v", doopsSessionID, err)
			} else {
				log.Printf("✅ [doagent] session %s confirmed temporary-test self-install", doopsSessionID)
			}
			if targetSessionID != "" && targetSessionID != doopsSessionID {
				_ = dispatcher.ConfirmAgentSelfInstallForSession(targetSessionID)
			}
		} else if !dispatcher.IsAgentSelfInstallConfirmedForSession(doopsSessionID) && LooksLikeAgentSelfInstallRequest(instr) {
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
			writeJSON(BuildErrorResponse(reqID, -32603, "doagent_mutation_authority_unavailable"))
			return
		}
		promptParams["mutationAuthorizationId"] = authorityID
		promptParams["mutationAuthorizationIssuedAt"] = issuedAt
		promptParams["mutationAuthorizationToken"] = authorityToken
		promptParams["mutationContextDigest"] = mutationContext
		toolTraces.BindMutationAuthority(authorityDigest)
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
	admission := ClassifyDoagentPromptAdmission(promptResponse)
	if promptErr != nil && admission.Kind == PromptAdmissionMalformed {
		// A transport failure can hide an accepted prompt; only the wire shape
		// without a result can be promoted to the transport category here.
		admission = promptAdmission{Kind: PromptAdmissionTransportFailed, Detail: "rpc transport error"}
	}
	logDoagentPromptAdmission(doopsSessionID, targetSessionID, admission)

	switch admission.Kind {
	case PromptAdmissionAccepted:
		if targetFactsInjectedOnReuse && entry != nil {
			gw.SessionMapMu.Lock()
			entry.targetFactsHash = targetFactsHash
			gw.SessionMapMu.Unlock()
		}
		turnIDReady <- admission.TurnID
		close(turnIDReady)
	case PromptAdmissionNoPrompt:
		// No turn exists and doagent never touched the queue; a cancel would
		// disturb the session's real work.
		writeJSON(BuildErrorResponse(reqID, -32602, DoagentPromptNoPrompt))
		return
	case PromptAdmissionQueuedNoTurn:
		settleQueuedPromptWS(ctx, reqID, doagentURL, targetSessionID, admission, writeJSON)
		return
	case PromptAdmissionBusy:
		writeJSON(BuildErrorResponse(reqID, -32603, DoagentPromptBusy))
		return
	case PromptAdmissionTimedOut:
		writeJSON(BuildErrorResponse(reqID, -32603, DoagentPromptAdmissionTimeout))
		return
	case PromptAdmissionRejected:
		writeJSON(BuildErrorResponse(reqID, -32003, "doagent_prompt_rejected"))
		return
	default:
		// A malformed or transport-failed answer can hide an accepted prompt.
		// Without its turn ID even a cancel ACK cannot prove which execution has
		// stopped, so keep the unknown-outcome protection.
		if responseFormat == "json" {
			// This session belongs exclusively to this prompt. Shared streaming
			// sessions may contain another turn whose cancellation we do not own.
			_ = CancelDoagentPrompt(ctx, doagentURL, targetSessionID, nil, &terminalSeen, doagentCancellationTimeout)
		}
		reason := "prompt_turn_id_missing"
		if admission.Kind == PromptAdmissionTransportFailed {
			reason = "prompt_transport_failed"
		}
		writeJSON(BuildErrorResponse(reqID, -32603, PromptOutcomeUnknown(reason)))
		return
	}

	// Wait for the turn's terminal state. Verified tool success remains a fact,
	// but a partially completed or interrupted request must not become success.
	select {
	case <-ctx.Done():
		if err := CancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout); err != nil {
			message := PromptOutcomeUnknown("cancel_unconfirmed")
			if execution.RequireToolEvidence {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, message))
			} else {
				writeJSON(BuildErrorResponse(reqID, -32603, message))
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
		_ = CancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout)
		reason := "turn_finished_missing"
		if sseErr != nil {
			reason += " (" + SanitizeSecretText(sseErr.Error()) + ")"
		}
		if execution.RequireToolEvidence {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, PromptOutcomeUnknown(reason)))
		} else {
			writeJSON(BuildErrorResponse(reqID, -32603, PromptOutcomeUnknown(reason)))
		}
		return
	}
	if ctx.Err() != nil && !execution.RequireToolEvidence {
		_ = CancelDoagentPrompt(ctx, doagentURL, targetSessionID, sseDone, &terminalSeen, doagentCancellationTimeout)
		writeJSON(promptContextResponse(reqID, ctx.Err(), false))
		return
	}
	if execution.RequireToolEvidence {
		if unresolved := toolTraces.UnresolvedMutationSummary(); unresolved != "" {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32603, PromptOutcomeUnknown("unverified_mutation "+unresolved)))
			return
		}
		if err := toolTraces.RequireCompletedToolEvidence(); err != nil {
			if ctx.Err() != nil && strings.HasPrefix(err.Error(), "doagent_apply_tool_evidence_missing") {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, -32007, "operation canceled"))
			} else {
				writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0, err.Error()))
			}
			return
		}
		if sseErr != nil {
			writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0,
				"doagent_apply_incomplete: "+SanitizeSecretText(sseErr.Error())))
			return
		}
		writeJSON(buildDoagentApplyResponse(reqID, toolTraces, 0, ""))
		return
	}
	if failure := toolTraces.AskFailureResponse(reqID); failure != nil {
		writeJSON(*failure)
		return
	}
	if sseErr != nil && !errors.Is(sseErr, context.Canceled) {
		log.Printf("doagent execution failed: session=%s category=doagent_execution_failed detail=%s",
			targetSessionID, SanitizeSecretText(sseErr.Error()))
		pushProgress(errorNotification("[error] " + SanitizeSecretText(sseErr.Error())))
		writeJSON(buildToolErrorResponse(reqID, "doagent_execution_failed"))
		return
	}
	if responseFormat == "json" {
		resultText, structuredContent, err := toolTraces.structuredResult(false)
		if err != nil {
			writeJSON(buildToolErrorResponse(reqID, fmt.Sprintf("read final machine result: %v", err)))
			return
		}
		writeJSON(BuildStructuredSuccessResponse(reqID, resultText, structuredContent))
		return
	}

	answer, err := toolTraces.finalAnswer()
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
		return
	}
	writeJSON(BuildSuccessResponse(reqID, answer))
}

// Apply facts come only from verified runtime receipts. Keep unknown outcomes
// as RPC errors for the Gateway's quarantine contract, with the history in data.
func buildDoagentApplyResponse(reqID interface{}, traces *DoagentToolTraceCollector, code int, message string) api.JSONRPCResponse {
	text, report, err := traces.VerifiedMutationResult()
	if err != nil {
		return BuildErrorResponse(reqID, -32603, PromptOutcomeUnknown("mutation_report_invalid"))
	}
	if code != 0 {
		report["outcome"] = "unknown"
		if code == -32007 {
			report["outcome"] = "cancelled"
		}
		response := BuildErrorResponse(reqID, code, message)
		response.Error.Data = map[string]interface{}{"structuredContent": report}
		return response
	}
	if message != "" {
		return buildStructuredToolErrorResponse(reqID, message+"\n"+text, map[string]interface{}{
			"structuredContent": report,
		})
	}
	response := BuildStructuredSuccessResponse(reqID, text, report)
	response.Result.(map[string]interface{})["isError"] = false
	return response
}
