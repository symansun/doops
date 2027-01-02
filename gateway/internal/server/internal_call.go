package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
)

type internalCredentialLockKey struct{}

type internalCredentialLock struct {
	agent       *GatewayAgent
	resourceKey string
}

func withInternalCredentialLock(ctx context.Context, agent *GatewayAgent, resourceKey string) context.Context {
	return context.WithValue(ctx, internalCredentialLockKey{}, internalCredentialLock{agent: agent, resourceKey: resourceKey})
}

type internalAuditAuthKey struct{}

func contextWithInternalAuditAuth(ctx context.Context, auth TokenAuth) context.Context {
	if strings.TrimSpace(auth.UserID) == "" {
		return ctx
	}
	return context.WithValue(ctx, internalAuditAuthKey{}, auth)
}

func internalAuditAuthFromContext(ctx context.Context) TokenAuth {
	auth, _ := ctx.Value(internalAuditAuthKey{}).(TokenAuth)
	return auth
}

// RunInternalToolCall 让 gateway 内部组件（如调度器）在服务端直接对某个在线 agent
// 发起一次 tool call，并把流式输出 + 最终结果文本聚合返回。它复用了与客户端 RPC
// 相同的目标串行/资源锁语义（acquireForAction），因此不会和用户操作互相踩踏。
//
// 注意：这是受信任的内部路径，不做 user RBAC 校验；调用方需自行保证来源可信。
func (h *GatewayHub) RunInternalToolCall(ctx context.Context, cluster, instance, tool string, args map[string]interface{}) (string, error) {
	return h.client.RunInternalToolCall(ctx, cluster, instance, tool, args)
}

// internalNoReconnectWait marks best-effort cleanup calls that must not hold a
// request (or a revocation) for the full reconnect grace. Delivery paths keep
// the grace; cleanup fails fast and leaves the record for a later retry.
type internalNoReconnectWait struct{}

func withoutReconnectWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, internalNoReconnectWait{}, true)
}

func (h *ClientService) RunInternalToolCall(ctx context.Context, cluster, instance, tool string, args map[string]interface{}) (output string, finalErr error) {
	return h.runInternalToolCall(ctx, cluster, instance, tool, args, "", nil)
}

func (h *ClientService) runInternalToolCall(ctx context.Context, cluster, instance, tool string, args map[string]interface{}, skillSource string, recordManifest func(executionManifestAudit)) (output string, finalErr error) {
	if h.isDraining() {
		return "", fmt.Errorf("gateway_draining: the Gateway is restarting")
	}
	// Internal calls follow the same reconnect grace as client RPCs, bounded by
	// the caller's context: a canceled caller never waits for a reconnecting Agent.
	grace := h.targetReconnectGrace(tool)
	if ctx.Value(internalNoReconnectWait{}) != nil {
		grace = 0
	}
	agent := h.registry.Wait(ctx, cluster, instance, grace)
	if agent == nil || agent.Cluster != cluster || agent.Instance != instance {
		return "", fmt.Errorf("target offline: %s/%s", cluster, instance)
	}

	rawArgs, err := json.Marshal(args)
	if err != nil {
		return "", fmt.Errorf("invalid tool args: %w", err)
	}
	action := actionForTool(tool, rawArgs)
	if action == "" {
		return "", fmt.Errorf("unknown doops action for tool: %s", tool)
	}
	if action == ActionAgentUpgrade && tool == "doops_agent_upgrade" {
		var upgrade agentserver.AgentUpgradeParams
		if err := json.Unmarshal(rawArgs, &upgrade); err != nil {
			return "", fmt.Errorf("invalid agent upgrade arguments: %w", err)
		}
		if err := agentserver.ValidateAgentUpgradeDispatch(upgrade); err != nil {
			return "", err
		}
	}
	resourceKey := resourceKeyForTool(action, tool, rawArgs, cluster, instance)
	inherited := h.inheritsExecutionOwner(ctx, agent, resourceKey)
	held, ownsLock := ctx.Value(internalCredentialLockKey{}).(internalCredentialLock)
	auth := internalAuditAuthFromContext(ctx)
	operationUserID := strings.TrimSpace(auth.UserID)
	if operationUserID == "" {
		operationUserID = "internal"
	}
	commandSummary := internalCallCommandSummary(tool, rawArgs, args)
	auditID, err := h.store.StartAudit(AuditEvent{
		UserID:  operationUserID,
		Cluster: cluster, Instance: instance, Action: action, Session: agentserver.ExtractSession(rawArgs),
		CommandSummary: commandSummary,
	}.withAuth(auth))
	if err != nil {
		return "", fmt.Errorf("execution_audit_unavailable")
	}
	if tool == "doops_agent_upgrade" {
		prepared, prepErr := prepareUpgradeAuditArguments(rawArgs, auth, auditID)
		if prepErr != nil {
			_ = h.finishExecutionAudit(auditID, AuditFinish{
				Status: "failed", Error: prepErr.Error(), EndedAt: time.Now().UTC(),
			})
			return "", fmt.Errorf("upgrade_audit_prepare_failed: %w", prepErr)
		}
		rawArgs = prepared
	}
	opCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	activity := classifyToolExecutionActivity(tool, action, rawArgs)
	suppressWebhook := activity.SuppressNotification || operationUserID == "internal"
	opID, holderID := h.registerActiveOperationForAgent(GatewayActiveOperation{
		AuditID:           auditID,
		UserID:            operationUserID,
		Username:          auth.UserName,
		TokenID:           auth.TokenID,
		Cluster:           cluster,
		Instance:          instance,
		Action:            action,
		ToolName:          tool,
		ClientChannel:     inferWebhookClientChannel(auth.UserAgent, auth.TokenName),
		ActivityScenario:  activity.Scenario,
		ActivityOperation: activity.Operation,
		ActivityLabel:     activity.OperationLabel,
		ActivityRiskLevel: activity.RiskLevel,
		ActivityTarget:    activity.TargetResource,
		SuppressWebhook:   suppressWebhook,
		Session:           agentserver.ExtractSession(rawArgs),
		Resource:          resourceKey,
		Kind:              "internal",
		CommandSummary:    commandSummary,
	}, cancel, agent)
	defer h.finishActiveOperation(opID)
	// Check the exact selected Agent that will receive this call. A registry
	// lookup in the COS service could otherwise validate a replaced connection.
	if tool == "doops_cos_sync" && !agent.COSSnapshotExecutable {
		err := agentserver.CosFail(cosErrAgentSnapshotUnsupported)
		if auditErr := h.finishExecutionAudit(auditID, AuditFinish{
			Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
		}); auditErr != nil {
			return "", fmt.Errorf("execution_audit_completion_failed: %w", auditErr)
		}
		return "", err
	}
	if err := agent.requireExecutionLifecycle(tool); err != nil {
		if auditErr := h.finishExecutionAudit(auditID, AuditFinish{
			Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
		}); auditErr != nil {
			return "", fmt.Errorf("execution_audit_completion_failed: %w", auditErr)
		}
		return "", err
	}
	// Last gate before a credential payload crosses the Gateway/Agent boundary
	// (either materialized to the target or imported from a target Secret): the
	// target lookup in the entry point may have seen an earlier session.
	if (tool == "doops_credential_materialize" || tool == "doops_credential_import") &&
		agent.TokenID == "" && !h.opts.AllowUnenrolledCredentialDelivery {
		err := fmt.Errorf("%w: target %s", ErrCredentialTargetUnenrolled, tunnelKey(cluster, instance))
		if auditErr := h.finishExecutionAudit(auditID, AuditFinish{
			Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
		}); auditErr != nil {
			return "", fmt.Errorf("execution_audit_completion_failed: %w", auditErr)
		}
		return "", err
	}
	if holderID != "" {
		err := fmt.Errorf("target busy: active operation %s", holderID)
		if auditErr := h.finishExecutionAudit(auditID, AuditFinish{
			Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
		}); auditErr != nil {
			return "", fmt.Errorf("execution_audit_completion_failed: %w", auditErr)
		}
		return "", err
	}
	if ownsLock && internalCredentialTool(tool) {
		if held.agent != agent || (held.resourceKey != resourceKey && !strings.HasPrefix(resourceKey, "query:runtime-opaque:")) {
			return "", fmt.Errorf("credential_target_lock_changed")
		}
	} else if !inherited {
		lease, err := agent.acquireActionLeaseForSession(opCtx, action, resourceKey, agentserver.ExtractSession(rawArgs), h.opts.MaxQueuedPerTarget, h.opts.TargetQueueTimeout)
		if err != nil {
			if auditErr := h.finishExecutionAudit(auditID, AuditFinish{Status: "blocked", Error: err.Error()}); auditErr != nil {
				return "", fmt.Errorf("execution_audit_completion_failed: %w", auditErr)
			}
			return "", err
		}
		h.attachOperationLease(opID, lease)
	}
	dispatched := false
	defer func() {
		status, errMsg := "success", ""
		if finalErr != nil {
			// The Agent's error envelope is free text and can quote the URL a tool
			// tried to reach, so it crosses the audit scrub boundary before it is
			// persisted. Gateway-owned cancellation and timeout categories remain
			// stable across internal and client execution paths.
			switch {
			case errors.Is(finalErr, context.Canceled):
				status, errMsg = "canceled", "operation_canceled"
			case errors.Is(finalErr, errGatewayOperationTimeout), errors.Is(finalErr, context.DeadlineExceeded):
				status, errMsg = "timeout", "operation_timeout"
			case errors.Is(finalErr, agentserver.ErrExecutionOutcomeUnknown):
				status, errMsg = "error", scrubAuditError(finalErr.Error())
			default:
				status, errMsg = "error", scrubAuditError(finalErr.Error())
			}
			if errors.Is(finalErr, agentserver.ErrExecutionOutcomeUnknown) {
				status = "blocked"
				if dispatched {
					status = "outcome_unknown"
				}
			}
		}
		if err := h.finishExecutionAudit(auditID, AuditFinish{
			Status: status, Error: errMsg,
			BytesIn: int64(len(rawArgs)), BytesOut: int64(len(output)),
			EndedAt: time.Now().UTC(),
		}); err != nil {
			finalErr = fmt.Errorf("execution_audit_completion_failed: %w", err)
			if dispatched && requiresExecutionOutcomeGuard(action, tool, rawArgs, resourceKey) {
				finalErr = fmt.Errorf("%w: %v", agentserver.ErrExecutionOutcomeUnknown, finalErr)
			}
		}
	}()
	if err := opCtx.Err(); err != nil {
		return "", err
	}
	params := api.ToolCallParams{Name: tool, Arguments: rawArgs}
	use, err := h.hub.pinExecutionManifest(opCtx, agent, auditID, &params, skillSource)
	if err != nil {
		return "", err
	}
	if recordManifest != nil {
		recordManifest(use)
	}
	if tool == "doops_agent_prompt" && h.hub != nil && strings.TrimSpace(auth.UserID) != "" {
		searchTTL := h.opts.OperationTimeout + 5*time.Minute
		if deadline, ok := opCtx.Deadline(); ok {
			if rem := time.Until(deadline) + 5*time.Minute; rem > searchTTL {
				searchTTL = rem
			}
		}
		searchToken := registerInventorySearchSessionWithAudit(
			auth, agent.Key, agentserver.ExtractSession(rawArgs), auditID, "", "ai_turn", searchTTL,
		)
		defer unregisterInventorySearchSession(searchToken)
		params.SearchToken = searchToken
		params.AuditUserID = auth.UserID
	}
	guarded := requiresExecutionOutcomeGuard(action, tool, rawArgs, resourceKey)
	h.markOperationRunning(opID)
	opCtx = h.withExecutionOwner(opCtx, agent, resourceKey, opID)
	if guarded {
		if err := h.beginExecution(agent, opID, auditID); err != nil {
			return "", err
		}
	}
	dispatched = true

	var (
		out               strings.Builder
		hasAssistantDelta bool
	)
	relayErr := agent.relayToolCall(opCtx, params, h.opts.OperationTimeout, func(msg gatewayWSMessage) error {
		if method, _ := msg.Parsed["method"].(string); method == "notifications/message" {
			if tool == "doops_credential_import" {
				return nil
			}
			if p, ok := msg.Parsed["params"].(map[string]interface{}); ok {
				kind, _ := p["kind"].(string)
				if kind == "progress" || kind == "tool" {
					return nil
				}
				if chunk, ok := p["data"].(string); ok {
					if kind == "assistant_delta" && strings.TrimSpace(chunk) != "" {
						hasAssistantDelta = true
					}
					out.WriteString(chunk)
				}
			}
			return nil
		}
		if _, ok := msg.Parsed["id"]; ok {
			if result, ok := msg.Parsed["result"].(map[string]interface{}); ok {
				text := resultContentText(result)
				isErr := false
				if rawErr, ok := result["isError"]; ok && fmt.Sprintf("%v", rawErr) == "true" {
					isErr = true
				}
				skipDuplicateStreamed := tool == "doops_agent_prompt" && !isErr && hasAssistantDelta
				if text != "" && !skipDuplicateStreamed && shouldAppendInternalResultText(result, isErr) {
					if out.Len() > 0 {
						out.WriteString("\n")
					}
					out.WriteString(text)
				}
				if isErr {
					if internalCredentialTool(tool) {
						return fmt.Errorf("%s", credentialToolErrorCategory(text))
					}
					if (tool == "doops_agent_prompt" || tool == "doops_agent_delegate_upgrade" || tool == "doops_agent_upgrade") && text != "" {
						return errors.New(agentserver.SanitizeSecretText(text))
					}
					if tool == "doops_ssh" {
						return fmt.Errorf("%s", classifyInternalSSHError(text, out.String(), result))
					}
					return fmt.Errorf("tool returned an error")
				}
			} else if rpcErr, ok := msg.Parsed["error"]; ok && rpcErr != nil {
				if tool == "doops_credential_import" {
					// An Agent without the tool answers -32601; say so instead of a generic failure.
					if detail, ok := rpcErr.(map[string]interface{}); ok && fmt.Sprint(detail["code"]) == "-32601" {
						return errors.New("credential_import_agent_unsupported")
					}
					return errors.New("credential_import_failed")
				}
				if detail, ok := rpcErr.(map[string]interface{}); ok && tool == "doops_agent_prompt" {
					if msg := agentserver.StringField(detail, "message"); msg != "" {
						return errors.New(agentserver.SanitizeSecretText(msg))
					}
				}
				return fmt.Errorf("%v", rpcErr)
			}
		}
		return nil
	})
	return out.String(), relayErr
}

func internalCallCommandSummary(tool string, rawArgs json.RawMessage, args map[string]interface{}) string {
	summary := "internal " + tool
	if tool == "doops_terminal" {
		if detailed := terminalToolSummary(args, rawArgs); detailed != "" {
			return detailed
		}
	}
	if tool == agentserver.SkillExecInternalTool {
		skill := strings.TrimSpace(agentserver.ExtractStringArg(rawArgs, "skill"))
		script := strings.TrimSpace(agentserver.ExtractStringArg(rawArgs, "script"))
		applyFlag := agentserver.ExtractBoolArg(rawArgs, "apply")
		argCount := 0
		if rawList, ok := args["args"].([]string); ok {
			argCount = len(rawList)
		} else if rawAny, ok := args["args"].([]interface{}); ok {
			argCount = len(rawAny)
		}
		if skill != "" || script != "" {
			return protocol.UTF8HeadTail(fmt.Sprintf("internal doops_skill_exec skill=%s script=%s apply=%t args=%d", skill, script, applyFlag, argCount), 512, 320, 160, auditSummaryTruncSep)
		}
	}
	if tool == "doops_ssh" {
		host := strings.TrimSpace(scrubAuditError(agentserver.ExtractStringArg(rawArgs, "host")))
		if host != "" {
			if len(host) > 128 {
				host = host[:128]
			}
			base := "internal doops_ssh host=" + host
			if port, ok := agentserver.NumericID(args["port"]); ok && port > 0 && port <= 65535 {
				base = fmt.Sprintf("internal doops_ssh host=%s:%d", host, port)
			}
			var cmdTokens []string
			if rawList, ok := args["command"].([]string); ok {
				cmdTokens = rawList
			} else if rawAny, ok := args["command"].([]interface{}); ok {
				for _, item := range rawAny {
					if s, ok := item.(string); ok {
						cmdTokens = append(cmdTokens, s)
					}
				}
			}
			if len(cmdTokens) > 0 {
				redacted := agentserver.RedactSecretText(agentserver.RedactShellCommandSecrets(strings.Join(cmdTokens, " ")))
				return protocol.UTF8HeadTail(base+" cmd="+redacted, 512, 320, 160, auditSummaryTruncSep)
			}
			return base
		}
	}
	return summary
}

func classifyInternalSSHError(text, streamed string, result map[string]interface{}) string {
	lower := strings.ToLower(strings.TrimSpace(text + "\n" + streamed))
	switch {
	case strings.Contains(lower, "host key"),
		strings.Contains(lower, "known_hosts"),
		strings.Contains(lower, "ssh_host_key"):
		return "ssh_host_key_mismatch"
	case strings.Contains(lower, "unable to authenticate"),
		strings.Contains(lower, "auth_failed"),
		strings.Contains(lower, "permission denied"),
		strings.Contains(lower, "no supported methods remain"),
		strings.Contains(lower, "publickey"):
		return "ssh_auth_failed"
	case strings.Contains(lower, "no route to host"),
		strings.Contains(lower, "network is unreachable"):
		return "ssh_no_route"
	case strings.Contains(lower, "connection refused"):
		return "ssh_connection_refused"
	case strings.Contains(lower, "i/o timeout"),
		strings.Contains(lower, "timed out"),
		strings.Contains(lower, "context deadline exceeded"):
		return "ssh_connect_timeout"
	case strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "broken pipe"),
		strings.Contains(lower, "handshake failed"):
		return "ssh_connection_reset"
	case strings.Contains(lower, "dial tcp"):
		return "ssh_unreachable"
	}
	if exitCode, ok := agentserver.NumericID(result["sshExitCode"]); ok && exitCode != 0 {
		if preExec, _ := result["sshPreExecFailure"].(bool); preExec {
			return fmt.Sprintf("ssh_connect_failed (exit=%d)", exitCode)
		}
		return fmt.Sprintf("ssh_command_failed (exit=%d)", exitCode)
	}
	if preExec, _ := result["sshPreExecFailure"].(bool); preExec {
		return "ssh_connect_failed"
	}
	return "ssh_tool_error"
}

func credentialToolErrorCategory(text string) string {
	normalized := strings.ToLower(strings.TrimSpace(text))
	switch {
	case strings.Contains(normalized, "inline credential material is forbidden"):
		return "inline_credential_material_forbidden"
	case strings.Contains(normalized, "credential declaration is invalid"):
		return "credential_declaration_invalid"
	case strings.Contains(normalized, "workspace commit mismatch"):
		return "credential_workspace_commit_mismatch"
	case strings.Contains(normalized, "workspace is not ready"):
		return "credential_workspace_not_ready"
	case strings.Contains(normalized, "source revision") ||
		strings.Contains(normalized, "immutable source revision"):
		return "credential_source_revision_mismatch"
	}
	category := agentserver.SanitizeCredentialCategory(strings.TrimSpace(text))
	if category == "credential_operation_failed" {
		return "credential_tool_failed"
	}
	return category
}

func resultContentText(result map[string]interface{}) string {
	content, _ := result["content"].([]interface{})
	var sb strings.Builder
	for _, item := range content {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if m["type"] == "text" {
			if text, ok := m["text"].(string); ok && text != "" {
				if sb.Len() > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString(text)
			}
		}
	}
	return sb.String()
}
