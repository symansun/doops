package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"log"
	"strconv"
	"strings"
	"time"
)

func (h *ClientService) handleGatewayToolCall(ctx context.Context, auth TokenAuth, cluster, instance string, req api.JSONRPCRequest, writeRaw func([]byte) error, writeJSON func(interface{}) error) error {
	if h.isDraining() {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32010, "gateway_draining: the Gateway is restarting; retry in a moment"))
	}
	if err := h.store.validateUserTokenAuth(auth); err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return writeJSON(agentserver.BuildErrorResponse(req.ID, -32001, authFailureCode(err)))
		}
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "gateway_auth_unavailable"))
	}
	h.store.TouchTokenUsage(auth.TokenID, auth.ClientIP, time.Now().UTC())
	ctx = contextWithInternalAuditAuth(ctx, auth)
	var params api.ToolCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "invalid tools/call params"))
		return nil
	}
	if len(params.TargetManifest) != 0 {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "target_manifest_is_gateway_managed"))
		return nil
	}
	if strings.TrimSpace(params.SearchToken) != "" || strings.TrimSpace(params.AuditUserID) != "" {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "audit_context_is_gateway_managed"))
		return nil
	}
	// 断线续接: a client execution_id makes this call idempotent and lets it
	// outlive a dropped Agent tunnel. A finished execution is answered from the
	// stored terminal state before any audit, lease, or Agent work happens.
	executionID, executionErr := agentserver.ExecutionIDFromToolCall(req.Params)
	if executionErr != nil {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, executionErr.Error()))
		return nil
	}
	if executionID != "" {
		if record, ok := h.executions.get(executionID); ok {
			return h.replayExecutionRecord(ctx, req.ID, auth, record, writeRaw, writeJSON)
		}
		if _, created := h.executions.begin(executionID, params.Name, cluster, instance, auth.UserID); !created {
			if record, ok := h.executions.get(executionID); ok {
				return h.replayExecutionRecord(ctx, req.ID, auth, record, writeRaw, writeJSON)
			}
			return writeJSON(agentserver.BuildErrorResponse(req.ID, -32009, "execution_in_progress: the execution is still running; query GET /v1/executions/"+executionID))
		}
		// Every return path must leave a definite record, so a later query can
		// never observe "running" forever.
		defer h.executions.finishIfRunning(executionID, executionStatusFailed,
			"execution_result_unavailable: the Gateway did not reach a terminal state")
	}
	spec := gatewayToolIndex[params.Name]
	if spec.visibility == gatewayInternal && spec.publicDenial != "" {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, spec.publicDenial))
		return nil
	}
	if cosToolName(params.Name) {
		return h.handleCOSToolCall(ctx, auth, cluster, instance, req, params, writeJSON)
	}
	var promptArgs api.AgentPromptParams
	var applicationSummary string
	if params.Name == "doops_agent_prompt" {
		prepared, summary, err := prepareApplicationPlan(params.Arguments)
		if err != nil {
			return writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, err.Error()))
		}
		params.Arguments, applicationSummary = prepared, summary
		if err := json.Unmarshal(params.Arguments, &promptArgs); err != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "invalid agent prompt arguments"))
			return nil
		}
		operation := agentserver.ExtractStringArg(params.Arguments, "operation")
		if operation != "" && operation != "ask" && operation != "apply" {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "unsupported agent prompt operation: "+operation))
			return nil
		}
		if err := validateExplicitCredentialNames(promptArgs.CredentialRefs); err != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, err.Error()))
			return nil
		}
		if promptArgs.CredentialMode != "" {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "unsupported credential mode"))
			return nil
		}
		if err := agentserver.ValidatePromptCredentialAccess(operation, len(promptArgs.CredentialRefs) != 0); err != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, err.Error()))
			return nil
		}
		if promptArgs.Skill != "" {
			cleanSkill := strings.TrimSpace(promptArgs.Skill)
			if cleanSkill != promptArgs.Skill || !agentserver.SkillSlugPattern.MatchString(cleanSkill) {
				writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "invalid_skill_slug: skill must match ^[a-z0-9][a-z0-9-]{0,62}$"))
				return nil
			}
			if h.hub != nil && h.hub.skillsStore != nil {
				isAdmin := h.hub.skillsStore.UserIsPlatformAdmin(auth.UserID)
				if !isAdmin {
					if sk, skErr := h.hub.skillsStore.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, cleanSkill); skErr == nil {
						if !userCanAccessSkill(false, auth, sk) {
							writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, capabilityAdminRequiredCode))
							return nil
						}
					}
				}
			}
		}
		if len(promptArgs.CredentialBindings) != 0 {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "credential_bindings are gateway-managed"))
			return nil
		}
		if agentserver.IsPersonalModelRef(promptArgs.Model) {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, "personal model provider prefix is gateway-managed"))
			return nil
		}
	}
	var shellArgs api.ShellParams
	if params.Name == "doops_shell" {
		var shellParseErr error
		shellArgs, shellParseErr = parseShellParamsFromToolArgs(params.Arguments)
		if shellParseErr != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, shellParseErr.Error()))
			return nil
		}
	}
	var sshArgs api.SSHParams
	if params.Name == "doops_ssh" {
		var sshParseErr error
		sshArgs, sshParseErr = parseSSHParamsFromToolArgs(params.Arguments)
		if sshParseErr != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, sshParseErr.Error()))
			return nil
		}
	}
	var sftpArgs api.SSHSFTPParams
	if params.Name == "doops_ssh_sftp" {
		var sftpParseErr error
		sftpArgs, sftpParseErr = parseSSHSFTPParamsFromToolArgs(params.Arguments)
		if sftpParseErr != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, sftpParseErr.Error()))
			return nil
		}
	}
	var termSSHArgs agentserver.TerminalToolParams
	var terminalHasSSH bool
	if params.Name == "doops_terminal" {
		var termParseErr error
		termSSHArgs, terminalHasSSH, termParseErr = parseTerminalSSHRequest(params.Arguments)
		if termParseErr != nil {
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, termParseErr.Error()))
			return nil
		}
	}
	detached, strippedArgs, detachErr := detachedArg(params.Name, params.Arguments)
	if detachErr != nil {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, detachErr.Error()))
		return nil
	}
	params.Arguments = strippedArgs
	var action GatewayAction
	if spec.visibility == clientCallable && spec.action != nil {
		action = spec.action(params.Arguments)
	}
	if action == "" {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32601, "unknown doops action for tool: "+params.Name))
		return nil
	}
	if action == ActionAgentUpgrade {
		arguments, err := prepareUpgradeAuditArguments(params.Arguments, auth, 0)
		if err != nil {
			return writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, err.Error()))
		}
		params.Arguments = arguments
	}
	callSummary := func() string {
		if applicationSummary != "" {
			return applicationSummary
		}
		return summarizeToolCall(params.Name, params.Arguments)
	}
	startAudit := h.store.StartAudit
	if params.Name == "doops_file_write" || action == ActionAgentUpgrade {
		startAudit = h.store.startMutationAudit
	}
	correlationID, digest, initialModel := "", "", ""
	if action == ActionAgentUpgrade {
		correlationID = agentserver.ExtractStringArg(params.Arguments, "upgrade_operation_id")
		_, digest, _ = strings.Cut(agentserver.ExtractStringArg(params.Arguments, "image"), "@")
	}
	if params.Name == "doops_agent_prompt" && agentserver.ValidCredentialMetadataToken(strings.TrimSpace(promptArgs.Model), 128) {
		initialModel = strings.TrimSpace(promptArgs.Model)
	}
	var observedModel = initialModel
	var observedInputTokens, observedOutputTokens, observedTotalTokens int64
	auditID, auditErr := startAudit(AuditEvent{
		Cluster:        cluster,
		Instance:       instance,
		Action:         action,
		Session:        agentserver.ExtractSession(params.Arguments),
		CommandSummary: callSummary(),
		CorrelationID:  correlationID,
		Digest:         digest,
		Model:          initialModel,
		StartedAt:      time.Now().UTC(),
	}.withAuth(auth))
	if auditErr != nil {
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "audit_unavailable"))
		return nil
	}
	if action == ActionAgentUpgrade {
		params.Arguments, _ = prepareUpgradeAuditArguments(params.Arguments, auth, auditID)
	}
	activity := classifyToolExecutionActivity(params.Name, action, params.Arguments)
	clientChannel := inferWebhookClientChannel(auth.UserAgent, auth.TokenName)
	var opID string
	var pendingFinish *AuditFinish
	defer func() {
		if opID != "" || pendingFinish == nil {
			return
		}
		// Rejected admission has no execution lease, but still owns its audit.
		id := h.registerActiveOperation(GatewayActiveOperation{
			AuditID: auditID, UserID: auth.UserID, Username: auth.UserName, TokenID: auth.TokenID,
			Cluster: cluster, Instance: instance, Action: action,
			ToolName: params.Name, ClientChannel: clientChannel,
			ActivityScenario: activity.Scenario, ActivityOperation: activity.Operation,
			ActivityLabel: activity.OperationLabel, ActivityRiskLevel: activity.RiskLevel,
			ActivityTarget: activity.TargetResource, SuppressWebhook: activity.SuppressNotification,
			Session: agentserver.ExtractSession(params.Arguments), Kind: "rpc",
			CommandSummary: callSummary(),
		}, func() {})
		_ = h.finishExecutionAudit(auditID, *pendingFinish)
		h.finishActiveOperation(id)
	}()
	finishAudit := func(status, errMsg, tail string, bytesOut int64) error {
		// The Agent's tool error can quote the URL its tool tried to reach, so it
		// crosses the same boundary as the proxy, internal-call and git sites: the
		// scrubber drops URL userinfo and query, and it has to run before
		// sanitizeSecretText, whose userinfo redaction leaves
		// "<scheme>://...REDACTED<rest>" — a string the URL scrubber can no longer
		// read, so the backend host would be lost from the audit.
		if action != ActionAgentUpgrade {
			errMsg, tail = sanitizeAgentPromptAudit(params.Name, scrubAuditError(errMsg), tail)
		}
		errMsg = scrubAuditError(errMsg)
		if action != ActionAgentUpgrade {
			tail = agentserver.SanitizeSecretText(tail)
		}
		finish := AuditFinish{
			Status:       status,
			Error:        errMsg,
			Tail:         tail,
			BytesIn:      int64(len(params.Arguments)),
			BytesOut:     bytesOut,
			Model:        observedModel,
			InputTokens:  observedInputTokens,
			OutputTokens: observedOutputTokens,
			TotalTokens:  observedTotalTokens,
			EndedAt:      time.Now().UTC(),
		}
		if err := h.finishExecutionAudit(auditID, finish); err != nil {
			pendingFinish = &finish
			log.Printf("[gateway] audit_completion_failed: id=%d", auditID)
			return err
		}
		if action == ActionAgentUpgrade && status != "observing" {
			log.Printf("[gateway] agent upgrade audit=%d operation=%s phase=%s status=%s category=%q",
				auditID, correlationID, upgradeAuditPhase(params.Arguments), status, errMsg)
		}
		return nil
	}
	if !h.store.UserCanUseTarget(auth.UserID, cluster, instance) {
		errMsg := fmt.Sprintf("forbidden: %s on %s/%s", action, cluster, instance)
		finishAudit("forbidden", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	segments := sensitiveFilterSegmentsForTool(params.Name, params.Arguments)
	if len(segments) > 0 {
		for _, segment := range segments {
			// Structured doops_k8s evaluates Gateway guard toggles & MongoDB
			// sensitive rules here; Agent-local DOOPS_COMMAND_DENY_RULES stay
			// on the Agent side so doops_k8s preserves its terminal tool-result
			// contract for local deny rules.
			decision := evaluateGatewayPolicyWithOpts(h.hub, h.store, auth.UserID, cluster, instance, segment.text, segment.scope, params.Name == "doops_k8s")
			if !decision.Blocked {
				continue
			}
			if decision.RuleID != "" {
				// The rule text stays private; the caller only learns the category.
				log.Printf("[gateway] sensitive_filter_blocked: category=%s rule=%s user=%s target=%s/%s",
					decision.Category, decision.RuleID, auth.UserID, cluster, instance)
			} else {
				log.Printf("[gateway] guard_policy_blocked: user=%s target=%s/%s err=%s",
					auth.UserID, cluster, instance, decision.Message)
			}
			finishAudit("blocked", decision.Message, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, decision.Message))
			return nil
		}
	}
	agent := h.registry.Wait(ctx, cluster, instance, h.targetReconnectGrace(params.Name))
	if agent == nil || agent.Cluster != cluster || agent.Instance != instance {
		errMsg := fmt.Sprintf("target offline: %s/%s", cluster, instance)
		finishAudit("offline", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32004, errMsg))
		return nil
	}
	// INT-82b: the record now knows which Agent process owns it, so a
	// redelivery after that process restarted can be refused instead of re-run.
	if executionID != "" {
		h.executions.bindAgent(executionID, agent.BootID)
	}
	// A model that was missing or rotated after connect is fetched from the
	// Gateway before doagent runs. Deliver only the caller's effective model
	// slot so another user's broken personal BYOK cannot block this caller.
	// If the caller has an active personal modelProvider bound to this target,
	// route this prompt (and metadata probe) to the caller's isolated provider slot.
	if params.Name == "doops_agent_prompt" && h.hub != nil {
		resolved, mErr := h.hub.ensureEffectiveModelDelivered(ctx, auth.UserID, cluster, instance)
		if mErr != nil {
			category := credentialOperationErrorCategory(mErr)
			finishAudit("error", category, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, category))
			return nil
		}
		if resolved != nil && resolved.Source == modelSourcePersonal {
			rawPayload, decErr := h.store.ResolveCredentialPayload(resolved.Resource.ID, resolved.Version.ID)
			if decErr == nil {
				mp, parseErr := agentserver.DecodeModelProviderPayload(rawPayload)
				clear(rawPayload)
				if parseErr == nil {
					namespacedModel, _, nsErr := agentserver.NamespacePersonalModelPayload(auth.UserID, mp)
					if nsErr == nil && namespacedModel != "" {
						targetModel := namespacedModel
						// If caller explicitly selected another model under their own provider,
						// namespace it into their personal slot so it never crosses users.
						if reqModel := strings.TrimSpace(promptArgs.Model); reqModel != "" {
							prefix := agentserver.PersonalModelProviderPrefix(auth.UserID)
							if p, m, ok := strings.Cut(reqModel, "/"); ok && mp.Provider[strings.TrimSpace(p)] != nil {
								targetModel = prefix + strings.TrimSpace(p) + "/" + strings.TrimSpace(m)
							}
						}
						if updated, setErr := setJSONArgumentString(params.Arguments, "model", targetModel); setErr == nil {
							params.Arguments = updated
						}
					}
				}
			}
		}
	}
	if params.Name == "doops_agent_prompt" && action != ActionExec && requireReadOnlyAskGuard() && !probeAgentReadOnlyAskGuard(ctx, h.hub, agent) {
		errMsg := "readonly_ask_guard_required: target Agent does not advertise readonlyAskGuard; upgrade the Agent"
		finishAudit("blocked", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	if params.Name == "doops_ssh" && !agent.StructuredSSH {
		errMsg := fmt.Sprintf(
			"target Agent does not advertise protocol %q; upgrade the Agent before using structured doops ssh",
			structuredSSHProtocol,
		)
		finishAudit("blocked", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	needsNativeSSH := (params.Name == "doops_ssh" &&
		(strings.TrimSpace(sshArgs.CredentialRef) != "" || strings.TrimSpace(sshArgs.MachineID) != "" || sshJumpHopsNeedManagedAuth(sshArgs.SSHJumpHops))) ||
		(params.Name == "doops_ssh_sftp" &&
			(strings.TrimSpace(sftpArgs.CredentialRef) != "" || strings.TrimSpace(sftpArgs.MachineID) != "" || sshJumpHopsNeedManagedAuth(sftpArgs.JumpHops))) ||
		(params.Name == "doops_terminal" && terminalHasSSH)
	if (needsNativeSSH || params.Name == "doops_ssh_sftp") && !agent.NativeSSH {
		errMsg := fmt.Sprintf(
			"native_ssh_unsupported: target Agent does not advertise protocol %q; upgrade the Agent before using managed SSH auth, SFTP, or remote SSH terminal",
			agentserver.NativeSSHProtocol,
		)
		finishAudit("blocked", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	needsManagedSudo := (params.Name == "doops_ssh" && sshArgs.Sudo) || (params.Name == "doops_shell" && shellArgs.Sudo)
	if needsManagedSudo && !agent.ManagedSudo {
		errMsg := fmt.Sprintf(
			"managed_sudo_unsupported: target Agent does not advertise protocol %q; upgrade the Agent before using --sudo",
			agentserver.ManagedSudoProtocol,
		)
		finishAudit("blocked", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	if errMsg := checkToolPayloadProtocolSupport(agent, params.Name, sshArgs, shellArgs); errMsg != "" {
		finishAudit("blocked", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
		return nil
	}
	if err := agent.requireExecutionLifecycle(params.Name); err != nil {
		finishAudit("blocked", err.Error(), "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, err.Error()))
		return nil
	}
	if action == ActionAgentUpgrade {
		if !agent.UpgradeAudit {
			errMsg := "upgrade_audit_protocol_required: target Agent must advertise upgradeAudit v1 before an upgrade can be submitted"
			finishAudit("blocked", errMsg, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, errMsg))
			return nil
		}
		var args agentserver.AgentUpgradeParams
		if err := json.Unmarshal(params.Arguments, &args); err != nil {
			errMsg := fmt.Sprintf("invalid agent upgrade params: %v", err)
			finishAudit("error", errMsg, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, errMsg))
			return nil
		}
		if err := agentserver.ValidateAgentUpgradeDispatch(args); err != nil {
			finishAudit("error", err.Error(), "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, err.Error()))
			return nil
		}
	}
	var err error
	var authorizedCredentials []authorizedCredentialMaterialization
	if params.Name == "doops_agent_prompt" && (len(promptArgs.CredentialRefs) != 0 ||
		// A change task resolves the Helm credential already bound to the target
		// without naming it; resolution returns nothing when none is bound.
		automaticHelmCredentialEligible(action, promptArgs.Skill)) {
		authorizedCredentials, err = h.hub.resolveExplicitCredentials(
			auth, cluster, instance,
			promptArgs.Instruction, promptArgs.CredentialRefs, action, promptArgs.Skill,
		)
		if err != nil {
			category := credentialErrorCategory(err)
			finishAudit("blocked", category, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, category))
			return nil
		}
	}
	opCtx, cancelOp := context.WithCancel(ctx)
	defer cancelOp()
	resourceKey := resourceKeyForTool(action, params.Name, params.Arguments, cluster, instance)
	operation := GatewayActiveOperation{
		AuditID:           auditID,
		Resource:          resourceKey,
		UserID:            auth.UserID,
		Username:          auth.UserName,
		TokenID:           auth.TokenID,
		Cluster:           cluster,
		Instance:          instance,
		Action:            action,
		ToolName:          params.Name,
		ClientChannel:     clientChannel,
		ActivityScenario:  activity.Scenario,
		ActivityOperation: activity.Operation,
		ActivityLabel:     activity.OperationLabel,
		ActivityRiskLevel: activity.RiskLevel,
		ActivityTarget:    activity.TargetResource,
		SuppressWebhook:   activity.SuppressNotification,
		Session:           agentserver.ExtractSession(params.Arguments),
		CommandSummary:    callSummary(),
		Kind:              "rpc",
	}
	if h.hasCancellationBarrier(operation) {
		finishAudit("busy", "target has a cancellation pending; wait for terminal evidence", "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32005, "target busy: cancellation pending"))
		return nil
	}
	var holderID string
	opID, holderID = h.registerActiveOperationForAgent(operation, cancelOp, agent)
	if executionID != "" {
		// INT-82a: a cancel that arrives by execution ID has to be able to release
		// this relay, and this is the only place that owns its cancel func.
		h.executions.setLocalCancel(executionID, cancelOp)
	}
	operationFinished := false
	defer func() {
		if !operationFinished {
			h.finishActiveOperation(opID)
		}
	}()
	if holderID != "" {
		errMsg := "session has an active operation; wait for terminal evidence: " + holderID
		finishAudit("busy", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32005, errMsg))
		return nil
	}

	// Credential use does not take the credential mutation lock: the grant is
	// re-read right before materialization, so a concurrent promotion only
	// decides which version this operation materializes.
	lease, err := agent.acquireActionLeaseForSession(opCtx, action, resourceKey, agentserver.ExtractSession(params.Arguments), h.opts.MaxQueuedPerTarget, h.opts.TargetQueueTimeout)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			finishAudit("canceled", "operation_canceled", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32007, "operation canceled"))
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			finishAudit("timeout", "operation_timeout", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "operation_timeout"))
			return nil
		}
		errMsg := fmt.Sprintf("%v: %s/%s", err, cluster, instance)
		finishAudit("busy", errMsg, "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32005, errMsg))
		return nil
	}
	h.attachOperationLease(opID, lease)
	opCtx = withInternalCredentialLock(opCtx, agent, resourceKey)
	if err := opCtx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			finishAudit("timeout", "operation_timeout", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "operation_timeout"))
		} else {
			finishAudit("canceled", "operation_canceled", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32007, "operation canceled before dispatch"))
		}
		return nil
	}
	guarded := requiresExecutionOutcomeGuard(action, params.Name, params.Arguments, resourceKey)
	h.markOperationRunning(opID)
	if h.registry != nil {
		h.registry.recordLoadSampleMinInterval(15 * time.Second)
	}
	opCtx = h.withExecutionOwner(opCtx, agent, resourceKey, opID)
	if guarded {
		if err := h.beginExecution(agent, opID, auditID); err != nil {
			_ = finishAudit("blocked", err.Error(), "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32005, err.Error()))
			return nil
		}
	}
	var credentialPreparation credentialApplyPreparation
	if len(authorizedCredentials) != 0 {
		for index := range authorizedCredentials {
			item := &authorizedCredentials[index]
			resolved, refreshErr := h.hub.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
				ActorID: auth.UserID, CredentialID: item.Authorized.Resource.ID, Scope: item.Reference.Scope,
			})
			if refreshErr != nil || h.store.validateUserTokenAuth(auth) != nil ||
				!h.store.UserCanUseTarget(auth.UserID, cluster, instance) ||
				resolved.Grant.ID != item.Authorized.Grant.ID ||
				!agentserver.CredentialScopeEqual(resolved.Grant.Scope, item.Authorized.Grant.Scope) {
				finishAudit("blocked", "credential_authorization_changed", "", 0)
				writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, "credential_authorization_changed"))
				return nil
			}
			item.Authorized = resolved
		}
		credentialPreparation, err = h.hub.materializeExplicitCredentialApply(
			opCtx, auth, promptArgs.SessionID, authorizedCredentials,
		)
		if err != nil {
			category := credentialOperationErrorCategory(err)
			finishAudit("error", category, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, category))
			return nil
		}
		promptArgs.CredentialRefs = nil
		if h.store.validateUserTokenAuth(auth) != nil || !h.store.UserCanUseTarget(auth.UserID, cluster, instance) {
			if cleanupErr := h.hub.rollbackCredentialPrepare(opCtx, credentialPreparation.completed); cleanupErr != nil {
				category := credentialOperationErrorCategory(cleanupErr)
				finishAudit("error", category, "", 0)
				writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, category))
				return nil
			}
			finishAudit("blocked", "credential_authorization_changed", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, "credential_authorization_changed"))
			return nil
		}
		promptArgs.CredentialBindings = credentialPreparation.Bindings
		params.Arguments, err = json.Marshal(promptArgs)
		if err != nil {
			_ = h.hub.rollbackCredentialPrepare(opCtx, credentialPreparation.completed)
			finishAudit("error", "credential_binding_encode_failed", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "credential_binding_encode_failed"))
			return nil
		}
	}
	var authCleanups []func()
	authCleaned := false
	runAuthCleanups := func() {
		if authCleaned {
			return
		}
		authCleaned = true
		for i := len(authCleanups) - 1; i >= 0; i-- {
			if authCleanups[i] != nil {
				authCleanups[i]()
			}
		}
	}
	defer runAuthCleanups()
	if needsNativeSSH && h.hub != nil {
		sshSessionID := agentserver.ExtractSession(params.Arguments)
		var sshReq sshLoginResolveRequest
		var jumpHops []api.SSHJumpHop
		switch params.Name {
		case "doops_ssh":
			sshReq = sshLoginResolveRequest{
				Host:          sshArgs.Host,
				Port:          sshArgs.Port,
				Username:      sshArgs.Username,
				CredentialRef: sshArgs.CredentialRef,
				MachineID:     sshArgs.MachineID,
			}
			jumpHops = sshArgs.SSHJumpHops
		case "doops_ssh_sftp":
			sshReq = sshLoginResolveRequest{
				Host:          sftpArgs.Host,
				Port:          sftpArgs.Port,
				Username:      sftpArgs.Username,
				CredentialRef: sftpArgs.CredentialRef,
				MachineID:     sftpArgs.MachineID,
			}
			jumpHops = sftpArgs.JumpHops
		default:
			sshReq = sshLoginResolveRequest{
				Host:          termSSHArgs.SSHHost,
				Port:          termSSHArgs.SSHPort,
				Username:      termSSHArgs.SSHUsername,
				CredentialRef: termSSHArgs.CredentialRef,
				MachineID:     termSSHArgs.MachineID,
			}
			jumpHops = termSSHArgs.SSHJumpHops
		}
		preparedSSH, sshAuthErr := h.hub.prepareSSHRuntimeAuth(
			opCtx, auth, cluster, instance, sshSessionID, sshReq,
		)
		if sshAuthErr != nil {
			category := sshLoginErrorCategory(sshAuthErr)
			finishAudit("blocked", category, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, category))
			return nil
		}
		authCleanups = append(authCleanups, preparedSSH.Cleanup)
		preparedHops, cleanupHops, hopAuthErr := h.hub.prepareSSHJumpHopsAuth(
			opCtx, auth, cluster, instance, sshSessionID, jumpHops,
		)
		if hopAuthErr != nil {
			runAuthCleanups()
			category := sshLoginErrorCategory(hopAuthErr)
			finishAudit("blocked", category, "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, category))
			return nil
		}
		authCleanups = append(authCleanups, cleanupHops)
		switch params.Name {
		case "doops_ssh":
			sshArgs.Host = preparedSSH.Host
			sshArgs.Port = preparedSSH.Port
			sshArgs.Username = preparedSSH.Username
			sshArgs.SSHAuthHandle = preparedSSH.AuthHandle
			sshArgs.CredentialRef = ""
			sshArgs.MachineID = ""
			sshArgs.SSHJumpHops = preparedHops
			params.Arguments, err = json.Marshal(sshArgs)
		case "doops_ssh_sftp":
			sftpArgs.Host = preparedSSH.Host
			sftpArgs.Port = preparedSSH.Port
			sftpArgs.Username = preparedSSH.Username
			sftpArgs.SSHAuthHandle = preparedSSH.AuthHandle
			sftpArgs.CredentialRef = ""
			sftpArgs.MachineID = ""
			sftpArgs.JumpHops = preparedHops
			params.Arguments, err = json.Marshal(sftpArgs)
		default:
			termSSHArgs.SSHHost = preparedSSH.Host
			termSSHArgs.SSHPort = preparedSSH.Port
			termSSHArgs.SSHUsername = preparedSSH.Username
			termSSHArgs.SSHAuthHandle = preparedSSH.AuthHandle
			termSSHArgs.CredentialRef = ""
			termSSHArgs.MachineID = ""
			termSSHArgs.SSHJumpHops = preparedHops
			params.Arguments, err = json.Marshal(termSSHArgs)
		}
		if err != nil {
			runAuthCleanups()
			finishAudit("error", "ssh_auth_encode_failed", "", 0)
			writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "ssh_auth_encode_failed"))
			return nil
		}
	}
	if needsManagedSudo && h.hub != nil {
		sudoCredRef := ""
		switch params.Name {
		case "doops_ssh":
			sudoCredRef = strings.TrimSpace(sshArgs.SudoCredentialRef)
		case "doops_shell":
			sudoCredRef = strings.TrimSpace(shellArgs.SudoCredentialRef)
		}
		if sudoCredRef != "" {
			sudoSessionID := agentserver.ExtractSession(params.Arguments) + "-sudo"
			preparedSudo, sudoAuthErr := prepareManagedCredentialSudoAuth(
				h.hub, opCtx, auth, cluster, instance, sudoSessionID, sudoCredRef,
			)
			if sudoAuthErr != nil {
				runAuthCleanups()
				category := sshLoginErrorCategory(sudoAuthErr)
				finishAudit("blocked", category, "", 0)
				writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, category))
				return nil
			}
			authCleanups = append(authCleanups, preparedSudo.Cleanup)
			switch params.Name {
			case "doops_ssh":
				sshArgs.SudoAuthHandle = preparedSudo.AuthHandle
				sshArgs.SudoCredentialRef = ""
				params.Arguments, err = json.Marshal(sshArgs)
			case "doops_shell":
				shellArgs.SudoAuthHandle = preparedSudo.AuthHandle
				shellArgs.SudoCredentialRef = ""
				params.Arguments, err = json.Marshal(shellArgs)
			}
			if err != nil {
				runAuthCleanups()
				finishAudit("error", "sudo_auth_encode_failed", "", 0)
				writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "sudo_auth_encode_failed"))
				return nil
			}
		}
	}
	// Include the resolved bindings actually sent to the Agent in this execution's audit.
	manifestUse, err := h.hub.pinExecutionManifest(opCtx, agent, auditID, &params, "")
	if err != nil {
		runAuthCleanups()
		if cleanupErr := h.hub.rollbackCredentialPrepare(opCtx, credentialPreparation.completed); cleanupErr != nil {
			err = errors.Join(err, errors.New(credentialOperationErrorCategory(cleanupErr)))
		}
		finishAudit("blocked", err.Error(), "", 0)
		writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, err.Error()))
		return nil
	}
	tail := newAuditHeadTailBuffer(3072, 5120)
	var bytesOut int64
	finalStatus := "success"
	finalErr := ""
	knownApplyFailure := false
	var fileWriteResult []byte
	var finalResponse []byte
	var upgradeEvidence string

	relayTimeout := h.opts.OperationTimeout
	terminalDetermined := false
	detachedFinished := false
	finishDetached := func() {
		if detachedFinished {
			return
		}
		detachedFinished = true
		status := finalStatus
		if !terminalDetermined {
			status = "error"
		}
		taskID, startedAt, finishedAt, ok := h.detached.finish(auditID, status)
		if ok && h.hub != nil {
			durationMs := finishedAt.Sub(startedAt).Milliseconds()
			if durationMs < 0 {
				durationMs = 0
			}
			actorUsername := nonEmptyOr(auth.UserName, auth.UserID)
			data := map[string]any{
				"audit_id":        strconv.FormatInt(auditID, 10),
				"task_id":         taskID,
				"execution_id":    opID,
				"status":          status,
				"cluster":         cluster,
				"instance":        instance,
				"actor_user_id":   auth.UserID,
				"actor_username":  actorUsername,
				"actor_kind":      inferWebhookActorKind(auth.UserID, actorUsername),
				"client_channel":  clientChannel,
				"tool_name":       params.Name,
				"scenario":        nonEmptyOr(activity.Scenario, "host_shell"),
				"operation":       nonEmptyOr(activity.Operation, "background_task"),
				"operation_label": nonEmptyOr(activity.OperationLabel, "后台任务执行"),
				"risk_level":      nonEmptyOr(activity.RiskLevel, "mutate"),
				"duration_ms":     durationMs,
			}
			if activity.TargetResource != "" {
				data["target_resource"] = activity.TargetResource
			}
			if ev, err := newPlatformEvent("background_task.finished", finishedAt, auth.UserID, cluster, instance, opID, data, fmt.Sprintf("background_task:%d:finished", auditID)); err == nil {
				emitHubPlatformEventBestEffort(h.hub, ev)
			}
		}
	}
	if detached {
		relayTimeout = h.opts.DetachedTaskTimeout
		h.detached.register(&detachedTask{
			AuditID:        auditID,
			OperationID:    opID,
			UserID:         auth.UserID,
			Cluster:        cluster,
			Instance:       instance,
			Session:        agentserver.ExtractSession(params.Arguments),
			CommandSummary: callSummary(),
			Status:         "running",
			StartedAt:      time.Now().UTC(),
			cancel:         cancelOp,
		})
		defer finishDetached()
		// The background_task notification goes out once audit/lease are
		// established, before the Agent relay starts.
		writeJSON(map[string]interface{}{
			"jsonrpc": "2.0",
			"method":  "notifications/doops/background_task",
			"params": map[string]interface{}{
				"request_id":   req.ID,
				"audit_id":     auditID,
				"operation_id": opID,
			},
		})
	}

	forward := func(msg gatewayWSMessage) error {
		if method, _ := msg.Parsed["method"].(string); method == "notifications/message" {
			if p, ok := msg.Parsed["params"].(map[string]interface{}); ok {
				if chunk, ok := p["data"].(string); ok {
					bytesOut += int64(len(chunk))
					if action != ActionInfo {
						if kind, _ := p["kind"].(string); kind == "acp_update" {
							observePromptACPUpdateUsage(chunk, &observedModel, &observedInputTokens, &observedOutputTokens, &observedTotalTokens)
						}
					}
					if detached {
						h.detached.appendOutput(auditID, chunk)
					}
					if params.Name != "doops_file_write" {
						tail.WriteString(chunk)
					}
				}
			}
			forwarded := msg.Parsed
			if p, ok := forwarded["params"].(map[string]interface{}); ok {
				p["request_id"] = req.ID
			}
			raw, marshalErr := json.Marshal(forwarded)
			if marshalErr != nil {
				return marshalErr
			}
			return writeRaw(raw)
		}
		if id, ok := msg.Parsed["id"]; ok {
			msg.Parsed["id"] = req.ID
			if result, ok := msg.Parsed["result"].(map[string]interface{}); ok {
				if manifestUse.warning != "" {
					result["manifest_warning"] = manifestUse.warning
				}
				extractAndStripPromptUsage(result, &observedModel, &observedInputTokens, &observedOutputTokens, &observedTotalTokens)
				if action == ActionAgentUpgrade {
					finalStatus, finalErr, upgradeEvidence = upgradeAuditResult(result, params.Arguments)
					bytesOut += int64(len(resultContentText(result)))
					knownApplyFailure = finalStatus == "error" || finalStatus == "busy"
				}
				if isErr, ok := result["isError"]; ok && fmt.Sprintf("%v", isErr) == "true" {
					if action != ActionAgentUpgrade {
						finalStatus = "error"
						finalErr = resultContentText(result)
						if action == ActionAsk && params.Name == "doops_agent_prompt" {
							switch code := agentserver.StringField(result, "errorCode"); code {
							case agentserver.AskToolTimeout:
								finalStatus, finalErr = "timeout", code
							case agentserver.AskToolCancelled:
								finalStatus, finalErr = "canceled", code
							case agentserver.AskToolFailed:
								finalErr = code
							}
						}
					}
					knownApplyFailure = true
				}
			}
			if rpcErr, ok := msg.Parsed["error"]; ok && rpcErr != nil {
				finalStatus = "error"
				finalErr = relayErrorAuditText(params.Name, rpcErr)
				// Pre-admission replies are relayed verbatim for reconnect/replay.
				if detail, ok := rpcErr.(map[string]any); ok && manifestUse.warning != "" && agent.AgentResourceSync && !promptPreAdmissionReply(msg.Parsed) {
					switch data := detail["data"].(type) {
					case nil:
						detail["data"] = map[string]any{"manifest_warning": manifestUse.warning}
					case map[string]any:
						data["manifest_warning"] = manifestUse.warning
					}
				}
				if executionResponseCanceled(msg.Parsed) {
					finalStatus = "canceled"
					if finalErr == "operation canceled" {
						finalErr = "operation_canceled"
					}
				} else if agentToolTimeoutResponse(msg.Parsed) {
					// The Agent's own tool deadline fired and it replied with a
					// terminal -32603. The command was stopped, not canceled, and
					// its outcome is known.
					finalStatus, finalErr = "timeout", agentserver.AgentToolTimeoutCategory
				} else if params.Name == "doops_agent_prompt" {
					switch finalErr {
					case "operation_timeout", agentserver.DoagentPromptAdmissionTimeout, "doagent_prompt_queue_timeout":
						finalStatus = "timeout"
					}
				}
				knownApplyFailure = true
			}
			raw, _ := json.Marshal(msg.Parsed)
			if params.Name == "doops_file_write" {
				fileWriteResult = raw
				return nil
			}
			finalResponse = raw
			_ = id
		}
		return nil
	}
	if params.Name == "doops_agent_prompt" && h.hub != nil {
		searchToken := registerInventorySearchSessionWithAudit(
			auth, agent.Key, agentserver.ExtractSession(params.Arguments), auditID, "", "ai_turn", relayTimeout+5*time.Minute,
		)
		defer unregisterInventorySearchSession(searchToken)
		params.SearchToken = searchToken
		params.AuditUserID = auth.UserID
	} else if params.Name == "doops_terminal" && h.hub != nil {
		if strings.EqualFold(strings.TrimSpace(agentserver.ExtractStringArg(params.Arguments, "op")), "open") {
			termToken := registerInventorySearchSessionWithAudit(
				auth, agent.Key, agentserver.ExtractSession(params.Arguments), 0, "", "terminal", 24*time.Hour,
			)
			params.SearchToken = termToken
			params.AuditUserID = auth.UserID
		}
	}
	// 断线续接: with a client execution_id the relay survives a tunnel drop and
	// is re-sent to the reconnected Agent under the same execution ID, so the
	// command runs once and the terminal state comes back.
	if executionID != "" && h.hub != nil {
		err = h.hub.Resume(opCtx, ExecutionResumeCall{
			ExecutionID: executionID,
			Cluster:     cluster,
			Instance:    instance,
			Agent:       agent,
			Params:      params,
			Timeout:     relayTimeout,
			Forward:     forward,
		})
	} else {
		err = agent.relayToolCall(opCtx, params, relayTimeout, forward)
	}
	if knownApplyFailure && len(credentialPreparation.completed) != 0 {
		if rollbackErr := h.hub.rollbackCredentialPrepare(context.WithoutCancel(opCtx), credentialPreparation.completed); rollbackErr != nil {
			err = fmt.Errorf("%w: credential_apply_outcome_unknown", agentserver.ErrExecutionOutcomeUnknown)
		}
	}
	if err != nil {
		if action == ActionAgentUpgrade && upgradeAuditMutation(params.Arguments) && len(finalResponse) == 0 {
			finalStatus = "outcome_unknown"
			finalErr = "upgrade outcome unknown; the controller Job may have been created: " + agentserver.SanitizeSecretText(err.Error())
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32008, finalErr))
		} else if errors.Is(err, errExecutionAgentRestarted) {
			finalStatus = "failed"
			finalErr = agentserver.SanitizeSecretText(err.Error())
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, executionAgentRestartedCode, finalErr))
		} else if errors.Is(err, errExecutionResultUnavailable) {
			finalStatus = "failed"
			finalErr = agentserver.SanitizeSecretText(err.Error())
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32009, finalErr))
		} else if errors.Is(err, agentserver.ErrExecutionOutcomeUnknown) {
			finalStatus = "outcome_unknown"
			// Keep the reason: the code alone cannot say which check failed.
			finalErr = agentserver.SanitizeSecretText(err.Error())
			response := agentserver.BuildErrorResponse(req.ID, -32008, finalErr)
			details := map[string]any{}
			var receipt *unknownMutationReceipt
			if params.Name == "doops_agent_prompt" && errors.As(err, &receipt) {
				details["structuredContent"] = receipt.report
			}
			if agent.AgentResourceSync && manifestUse.warning != "" {
				details["manifest_warning"] = manifestUse.warning
			}
			if len(details) != 0 {
				response.Error.Data = details
			}
			finalResponse, _ = json.Marshal(response)

		} else if errors.Is(err, errGatewayClientDisconnected) {
			finalStatus = "canceled"
			finalErr = "gateway_client_disconnected"
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32603, errGatewayClientDisconnected.Error()))
		} else if errors.Is(err, context.Canceled) {
			finalStatus = "canceled"
			finalErr = "operation_canceled"
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32007, "operation canceled"))
		} else if errors.Is(err, errGatewayOperationTimeout) || errors.Is(err, context.DeadlineExceeded) {
			finalStatus, finalErr = "timeout", "operation_timeout"
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32603, err.Error()))
		} else {
			finalStatus = "error"
			finalErr = agentserver.SanitizeSecretText(err.Error())
			finalResponse, _ = json.Marshal(agentserver.BuildErrorResponse(req.ID, -32603, finalErr))
		}
	}
	if executionID != "" {
		h.executions.finish(executionID, executionStatusFor(finalStatus), finalErr, finalResponse)
	}
	auditTail := tail.String()
	if action == ActionAgentUpgrade {
		// Upgrade evidence is redacted field by field before JSON encoding.
		// Text redaction here can consume JSON quotes and corrupt the receipt.
		auditTail = upgradeEvidence
	}
	terminalDetermined = true
	// Publish the detached result after the terminal audit write has completed.
	// A failed audit must still leave the task in its true terminal state.
	auditErr = finishAudit(finalStatus, finalErr, auditTail, bytesOut)
	if detached {
		finishDetached()
	}
	if auditErr != nil {
		runAuthCleanups()
		h.finishActiveOperation(opID)
		operationFinished = true
		response := agentserver.BuildErrorResponse(req.ID, -32603, "audit_completion_failed; execution outcome requires verification")
		if action == ActionAgentUpgrade {
			response = upgradeAuditCompletionError(req.ID, auditID, params.Arguments, finalResponse)
			log.Printf("[gateway] upgrade audit completion pending: audit=%d operation=%s evidence=%s",
				auditID, correlationID, upgradeEvidence)
		}
		failure, _ := json.Marshal(response)
		return writeRaw(failure)
	}
	// Clean up ephemeral runtime-opaque SSH/sudo credentials and persist the
	// terminal audit state before releasing the resource lease. The client
	// response is sent last so a follow-up mutation (e.g. credential revoke)
	// cannot race cleanup.
	runAuthCleanups()
	h.finishActiveOperation(opID)
	operationFinished = true
	if len(fileWriteResult) != 0 {
		return writeRaw(fileWriteResult)
	}
	if len(finalResponse) != 0 {
		return writeRaw(finalResponse)
	}
	return nil
}

func validateExplicitCredentialNames(names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !agentserver.ValidCredentialMetadataToken(name, 128) {
			return errors.New("credential reference name is invalid")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("credential reference name is duplicated")
		}
		seen[name] = struct{}{}
	}
	return nil
}

func sanitizeAgentPromptAudit(toolName, errMsg, tail string) (string, string) {
	if toolName == "doops_file_write" {
		if errMsg != "" {
			errMsg = "file_write_failed"
		}
		return errMsg, ""
	}
	if toolName != "doops_agent_prompt" {
		return agentserver.SanitizeSecretText(errMsg), agentserver.SanitizeSecretText(tail)
	}
	if errMsg != "" {
		errMsg = agentPromptAuditCategory(errMsg)
	}
	return errMsg, ""
}

// relayErrorAuditText keeps the audit text stable. A prompt error message is
// already a stable category, so recording the formatted envelope would make
// every prompt failure sanitize to credential_operation_failed and lose the
// category the operator and the audit need.
func relayErrorAuditText(tool string, rpcErr interface{}) string {
	errorObject, _ := rpcErr.(map[string]interface{})
	if tool == "doops_agent_prompt" || isAgentToolTimeout(errorObject) {
		if message, _ := errorObject["message"].(string); strings.TrimSpace(message) != "" {
			return agentserver.SanitizeSecretText(strings.TrimSpace(message))
		}
	}
	return fmt.Sprintf("%v", rpcErr)
}

// agentPromptAuditCategory keeps only stable categories for prompt audits. An
// unknown outcome keeps its code, and its reason only when the reason is itself
// a stable category, so the audit still says the outcome must be verified.
func agentPromptAuditCategory(errMsg string) string {
	prefix := agentserver.ErrExecutionOutcomeUnknown.Error()
	message := strings.TrimSpace(errMsg)
	if message == prefix {
		return prefix
	}
	if strings.HasPrefix(message, prefix+":") {
		reason := strings.TrimSpace(strings.TrimPrefix(message, prefix+":"))
		if category := agentserver.SanitizeCredentialCategory(reason); category == reason {
			return prefix + ": " + category
		}
		return prefix
	}
	return agentserver.SanitizeCredentialCategory(message)
}

func internalCredentialTool(tool string) bool {
	return tool == "doops_credential_import" || tool == "doops_credential_materialize" ||
		tool == "doops_credential_cleanup"
}

func parsePositiveAuditTokenCount(raw interface{}) (int64, bool) {
	if raw == nil {
		return 0, false
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return 0, false
	}
	var count uint64
	if err := json.Unmarshal(encoded, &count); err != nil {
		return 0, false
	}
	const maxAuditInt = uint64(1<<63 - 1)
	if count > maxAuditInt {
		return int64(maxAuditInt), true
	}
	return int64(count), true
}

func observePromptACPUpdateUsage(raw string, model *string, inTok, outTok, totTok *int64) {
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return
	}
	if parsed["replay"] == true {
		return
	}
	if m, _ := parsed["model"].(string); strings.TrimSpace(m) != "" && agentserver.ValidCredentialMetadataToken(strings.TrimSpace(m), 128) {
		*model = strings.TrimSpace(m)
	}
	apply := func(src map[string]interface{}) {
		if n, ok := parsePositiveAuditTokenCount(src["inputTokens"]); ok && n > *inTok {
			*inTok = n
		}
		if n, ok := parsePositiveAuditTokenCount(src["outputTokens"]); ok && n > *outTok {
			*outTok = n
		}
		if n, ok := parsePositiveAuditTokenCount(src["totalTokens"]); ok && n > *totTok {
			*totTok = n
		}
	}
	if usage, ok := parsed["usage"].(map[string]interface{}); ok {
		apply(usage)
	}
	apply(parsed)
}

func extractAndStripPromptUsage(result map[string]interface{}, model *string, inTok, outTok, totTok *int64) {
	raw, exists := result["_doops_usage"]
	if !exists {
		return
	}
	delete(result, "_doops_usage")
	usage, ok := raw.(map[string]interface{})
	if !ok {
		return
	}
	if m, _ := usage["model"].(string); strings.TrimSpace(m) != "" && agentserver.ValidCredentialMetadataToken(strings.TrimSpace(m), 128) {
		*model = strings.TrimSpace(m)
	}
	if n, ok := parsePositiveAuditTokenCount(usage["input_tokens"]); ok && n > *inTok {
		*inTok = n
	}
	if n, ok := parsePositiveAuditTokenCount(usage["output_tokens"]); ok && n > *outTok {
		*outTok = n
	}
	if n, ok := parsePositiveAuditTokenCount(usage["total_tokens"]); ok && n > *totTok {
		*totTok = n
	}
}
