package server

import (
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/protocol"
	"sort"
	"strings"
)

// toolVisibility describes the RPC surface, not a user permission. Target grants
// are checked separately. The zero value never exposes a handler to clients.
type toolVisibility uint8

const (
	clientCallable toolVisibility = iota + 1
	gatewayInternal
)

// gatewayToolSpec describes a tool executed by the Agent. An action classifies
// calls for audit and admission; it is not evidence that a client may call it.
type gatewayToolSpec struct {
	name       string
	visibility toolVisibility
	// publicDenial preserves the wire error for internal tools that return
	// forbidden. An unadvertised internal tool otherwise looks unknown.
	publicDenial string
	action       func(json.RawMessage) GatewayAction
	summary      func(m map[string]interface{}, raw json.RawMessage) string
}

func constantAction(action GatewayAction) func(json.RawMessage) GatewayAction {
	return func(json.RawMessage) GatewayAction { return action }
}

func constantSummary(summary string) func(map[string]interface{}, json.RawMessage) string {
	return func(map[string]interface{}, json.RawMessage) string { return summary }
}

const credentialToolInternalMessage = "credential control-plane tools are internal only"

// gatewayToolSpecs is the single declaration point for Gateway-side tool metadata.
var gatewayToolSpecs = []gatewayToolSpec{
	{name: "doops_shell", visibility: clientCallable, action: constantAction(ActionExec), summary: shellCommandSummary},
	{name: "doops_bg", visibility: clientCallable, action: constantAction(ActionExec), summary: shellCommandSummary},
	{name: "doops_ssh", visibility: clientCallable, action: constantAction(ActionExec), summary: sshCommandSummary},
	{name: "doops_ssh_sftp", visibility: clientCallable, action: constantAction(ActionExec), summary: sshSFTPSummary},
	{name: "doops_ssh_pool_evict", visibility: gatewayInternal, publicDenial: "ssh_pool_evict_internal", action: constantAction(ActionInfo), summary: constantSummary("doops_ssh_pool_evict")},
	{name: "doops_task_status", visibility: clientCallable, action: constantAction(ActionExec)},
	{name: "doops_k8s", visibility: clientCallable, action: constantAction(ActionExec), summary: k8sCommandSummary},
	{name: "doops_terminal", visibility: clientCallable, action: terminalToolAction, summary: terminalToolSummary},
	{name: "doops_agent_prompt", visibility: clientCallable, action: agentPromptAction, summary: agentPromptSummary},
	{name: "doops_file_read", visibility: clientCallable, action: constantAction(ActionRead), summary: filePathSummary("doops_file_read")},
	{name: "doops_workspace_read", visibility: clientCallable, action: constantAction(ActionRead)},
	{name: "doops_file_write", visibility: clientCallable, action: constantAction(ActionWrite), summary: filePathSummary("doops_file_write")},
	{name: "doops_cos_sync", visibility: gatewayInternal, publicDenial: "cos_sync_internal", action: constantAction(ActionWrite)},
	{name: agentserver.FileLibraryPullTool, visibility: gatewayInternal, publicDenial: "file_library_pull_internal", action: constantAction(ActionPush)},
	{name: "doops_node_info", visibility: clientCallable, action: constantAction(ActionInfo)},
	{name: "doops_database_inventory", visibility: clientCallable, action: constantAction(ActionInfo), summary: constantSummary("doops_database_inventory")},
	{name: "doops_repository_branches", visibility: gatewayInternal, publicDenial: "repository_branches_internal", action: constantAction(ActionRead)},
	{name: "doops_check_deployment", visibility: clientCallable, action: constantAction(ActionCheck)},
	{name: "doops_clean_workspace", visibility: clientCallable, action: constantAction(ActionClean)},
	{name: "doops_agent_upgrade", visibility: clientCallable, action: constantAction(ActionAgentUpgrade), summary: upgradeCommandSummary},
	{name: agentserver.DelegateUpgradeTool, visibility: gatewayInternal, publicDenial: "delegate_upgrade_internal_only", action: constantAction(ActionAgentUpgrade), summary: constantSummary("doops_agent_delegate_upgrade")},
	{name: "doops_credential_materialize", visibility: gatewayInternal, publicDenial: credentialToolInternalMessage, action: constantAction(ActionCredentialUse)},
	{name: "doops_credential_import", visibility: gatewayInternal, publicDenial: credentialToolInternalMessage, action: constantAction(ActionCredentialRotate)},
	{name: "doops_credential_cleanup", visibility: gatewayInternal, publicDenial: credentialToolInternalMessage, action: constantAction(ActionCredentialRevoke)},
	{name: "doops_workspace_begin", visibility: clientCallable, action: constantAction(ActionPush)},
	{name: "doops_workspace_chunk", visibility: clientCallable, action: constantAction(ActionPush)},
	{name: "doops_workspace_commit", visibility: clientCallable, action: constantAction(ActionPush)},
	{name: "doops_workspace_pull_begin", visibility: clientCallable, action: constantAction(ActionPull), summary: pullBeginSummary},
	{name: "doops_workspace_pull_chunk", visibility: clientCallable, action: constantAction(ActionPull)},
	{name: agentserver.SkillSyncTool, visibility: gatewayInternal, publicDenial: "skill_sync_internal_only", action: constantAction(ActionWrite)},
	{name: agentserver.SkillsInspectTool, visibility: gatewayInternal, publicDenial: "skills_inspect_internal_only", action: constantAction(ActionInfo)},
	{name: agentserver.SkillExecInternalTool, visibility: gatewayInternal, publicDenial: "skill_exec_internal_only", action: constantAction(ActionExec)},
	{name: agentserver.McpSyncTool, visibility: gatewayInternal, publicDenial: "mcp_sync_internal_only", action: constantAction(ActionWrite)},
	{name: agentserver.McpInspectTool, visibility: gatewayInternal, publicDenial: "mcp_inspect_internal_only", action: constantAction(ActionInfo)},
}

var gatewayToolIndex = func() map[string]gatewayToolSpec {
	index := make(map[string]gatewayToolSpec, len(gatewayToolSpecs))
	for _, spec := range gatewayToolSpecs {
		index[spec.name] = spec
	}
	return index
}()

// gatewayToolNames lists every declared Gateway tool, sorted.
func gatewayToolNames() []string {
	names := make([]string, 0, len(gatewayToolSpecs))
	for _, spec := range gatewayToolSpecs {
		names = append(names, spec.name)
	}
	sort.Strings(names)
	return names
}

// actionForTool classifies an Agent tool for audit and admission on either path.
// Direct relays without an audited action return the empty action.
func actionForTool(tool string, args json.RawMessage) GatewayAction {
	if spec := gatewayToolIndex[tool]; spec.action != nil {
		return spec.action(args)
	}
	return ""
}

// summarizeToolCall builds the audit summary for one tool call. The tool name
// itself is the fallback when no per-tool summary applies.
func summarizeToolCall(tool string, args json.RawMessage) string {
	var m map[string]interface{}
	if json.Unmarshal(args, &m) != nil {
		return tool
	}
	if spec, ok := gatewayToolIndex[tool]; ok && spec.summary != nil {
		if summary := spec.summary(m, args); summary != "" {
			return summary
		}
	}
	return tool
}

func agentPromptAction(args json.RawMessage) GatewayAction {
	if agentserver.ExtractStringArg(args, "operation") == "apply" {
		return ActionExec
	}
	switch strings.ToLower(strings.TrimSpace(agentserver.ExtractStringArg(args, "mode"))) {
	case "history", "sessions", "status", "attach", "cancel":
		// Read-only Agent session queries, live-turn observers, and explicit
		// Agent-side turn cancel stay concurrent info calls so they never block
		// on active prompts or pollute ask audits.
		return ActionInfo
	}
	return ActionAsk
}

// terminalToolAction 把「读输出、改尺寸、关闭」当成只读类调用，只有 open/input
// 才算执行类：这样终端轮询不会被 Agent 的 exec 互斥队列拖住。
func terminalToolAction(args json.RawMessage) GatewayAction {
	switch strings.ToLower(strings.TrimSpace(agentserver.ExtractStringArg(args, "op"))) {
	case "read", "resize", "close":
		return ActionInfo
	default:
		return ActionExec
	}
}

func terminalToolSummary(m map[string]interface{}, _ json.RawMessage) string {
	op, _ := m["op"].(string)
	term, _ := m["term"].(string)
	summary := "doops_terminal op=" + strings.ToLower(strings.TrimSpace(op))
	if term != "" {
		summary += " term=" + term
	}
	if host, _ := m["ssh_host"].(string); strings.TrimSpace(host) != "" {
		summary += " ssh_host=" + strings.TrimSpace(host)
	}
	if machineID, _ := m["machine_id"].(string); strings.TrimSpace(machineID) != "" {
		summary += " machine_id=" + strings.TrimSpace(machineID)
	}
	if credRef, _ := m["credential_ref"].(string); strings.TrimSpace(credRef) != "" {
		summary += " credential_ref=" + strings.TrimSpace(credRef)
	}
	source, _ := m["source"].(string)
	if strings.ToLower(strings.TrimSpace(source)) == agentserver.TerminalInputSourceAISuggestion {
		summary += " source=" + agentserver.TerminalInputSourceAISuggestion
		if rawID, _ := m["suggestion_id"].(string); rawID != "" {
			if id := agentserver.SanitizeTerminalSuggestionID(rawID); id != "" {
				summary += " suggestion=" + id
			}
		}
	}
	return summary
}

const auditSummaryTruncSep = " ... [truncated] ... "

func shellCommandSummary(m map[string]interface{}, _ json.RawMessage) string {
	cmd, _ := m["command"].(string)
	if cmd == "" {
		return ""
	}
	redacted := agentserver.RedactSecretText(agentserver.RedactShellCommandSecrets(cmd))
	prefix := ""
	if ok, hostKind := protocol.ClassifyHostAccess(redacted); ok {
		prefix = "[host:" + hostKind + "] "
	}
	suffix := ""
	if sudoFlag, _ := m["sudo"].(bool); sudoFlag {
		var sp []string
		sp = append(sp, "sudo=true")
		if u, _ := m["sudo_user"].(string); strings.TrimSpace(u) != "" {
			sp = append(sp, "sudo_user="+strings.TrimSpace(u))
		}
		if ref, _ := m["sudo_credential_ref"].(string); strings.TrimSpace(ref) != "" {
			sp = append(sp, "sudo_credential_ref="+strings.TrimSpace(ref))
		}
		suffix = " " + strings.Join(sp, " ")
	}
	budget := 512 - len(prefix) - len(suffix)
	if budget < 64 {
		budget = 64
	}
	headBytes := (budget * 2) / 3
	tailBytes := budget - headBytes - len(auditSummaryTruncSep)
	if tailBytes < 16 {
		tailBytes = 16
	}
	return prefix + protocol.UTF8HeadTail(redacted, budget, headBytes, tailBytes, auditSummaryTruncSep) + suffix
}

func sshCommandSummary(m map[string]interface{}, _ json.RawMessage) string {
	host, _ := m["host"].(string)
	machineID, _ := m["machine_id"].(string)
	credRef, _ := m["credential_ref"].(string)
	command, _ := m["command"].([]interface{})
	var parts []string
	if strings.TrimSpace(host) != "" {
		parts = append(parts, "host="+strings.TrimSpace(host))
	}
	if strings.TrimSpace(machineID) != "" {
		parts = append(parts, "machine_id="+strings.TrimSpace(machineID))
	}
	if strings.TrimSpace(credRef) != "" {
		parts = append(parts, "credential_ref="+strings.TrimSpace(credRef))
	}
	parts = append(parts, fmt.Sprintf("remote_args=%d", len(command)))
	var cmdTokens []string
	for _, rawTok := range command {
		if tok, ok := rawTok.(string); ok {
			cmdTokens = append(cmdTokens, tok)
		}
	}
	var suffixParts []string
	if sudoFlag, _ := m["sudo"].(bool); sudoFlag {
		suffixParts = append(suffixParts, "sudo=true")
		if u, _ := m["sudo_user"].(string); strings.TrimSpace(u) != "" {
			suffixParts = append(suffixParts, "sudo_user="+strings.TrimSpace(u))
		}
		if ref, _ := m["sudo_credential_ref"].(string); strings.TrimSpace(ref) != "" {
			suffixParts = append(suffixParts, "sudo_credential_ref="+strings.TrimSpace(ref))
		}
	}
	header := "doops_ssh " + strings.Join(parts, " ")
	suffix := ""
	if len(suffixParts) > 0 {
		suffix = " " + strings.Join(suffixParts, " ")
	}
	if len(cmdTokens) == 0 {
		return header + suffix
	}
	redactedCmd := agentserver.RedactSecretText(agentserver.RedactShellCommandSecrets(strings.Join(cmdTokens, " ")))
	hostPrefix := ""
	if ok, hostKind := protocol.ClassifyHostAccess(redactedCmd); ok {
		hostPrefix = "[host:" + hostKind + "] "
	}
	cmdPrefix := " cmd="
	budget := 512 - len(header) - len(suffix) - len(hostPrefix) - len(cmdPrefix)
	if budget < 48 {
		budget = 48
	}
	headBytes := (budget * 2) / 3
	tailBytes := budget - headBytes - len(auditSummaryTruncSep)
	if tailBytes < 16 {
		tailBytes = 16
	}
	return hostPrefix + header + cmdPrefix + protocol.UTF8HeadTail(redactedCmd, budget, headBytes, tailBytes, auditSummaryTruncSep) + suffix
}

func sshSFTPSummary(m map[string]interface{}, _ json.RawMessage) string {
	op, _ := m["op"].(string)
	host, _ := m["host"].(string)
	machineID, _ := m["machine_id"].(string)
	credRef, _ := m["credential_ref"].(string)
	pathVal, _ := m["path"].(string)
	parts := []string{"op=" + strings.ToLower(strings.TrimSpace(op))}
	if strings.TrimSpace(host) != "" {
		parts = append(parts, "host="+strings.TrimSpace(host))
	}
	if strings.TrimSpace(machineID) != "" {
		parts = append(parts, "machine_id="+strings.TrimSpace(machineID))
	}
	if strings.TrimSpace(credRef) != "" {
		parts = append(parts, "credential_ref="+strings.TrimSpace(credRef))
	}
	if strings.TrimSpace(pathVal) != "" {
		parts = append(parts, "path="+agentserver.TrimTail(strings.TrimSpace(pathVal), 200))
	}
	return agentserver.TrimTail("doops_ssh_sftp "+strings.Join(parts, " "), 512)
}

func agentPromptSummary(m map[string]interface{}, _ json.RawMessage) string {
	operation, _ := m["operation"].(string)
	summary := "doops_agent_prompt operation=" + strings.ToLower(strings.TrimSpace(operation))
	if mode, _ := m["mode"].(string); strings.TrimSpace(mode) != "" {
		summary += " mode=" + strings.ToLower(strings.TrimSpace(mode))
	}
	if rawSkill, _ := m["skill"].(string); agentserver.SkillSlugPattern.MatchString(strings.TrimSpace(rawSkill)) {
		summary += " skill=" + strings.TrimSpace(rawSkill)
	}
	return summary
}

func filePathSummary(tool string) func(map[string]interface{}, json.RawMessage) string {
	return func(m map[string]interface{}, _ json.RawMessage) string {
		if path, _ := m["path"].(string); path != "" {
			return tool + " " + path
		}
		return ""
	}
}

func pullBeginSummary(m map[string]interface{}, _ json.RawMessage) string {
	if sessionID, _ := m["session_id"].(string); sessionID != "" {
		return "doops_workspace_pull_begin " + sessionID
	}
	return ""
}

func upgradeCommandSummary(_ map[string]interface{}, raw json.RawMessage) string {
	return summarizeUpgradeAudit(raw)
}

func k8sCommandSummary(m map[string]interface{}, _ json.RawMessage) string {
	operation, _ := m["operation"].(string)
	resource, _ := m["resource"].(string)
	if resource == "" {
		kind, _ := m["kind"].(string)
		name, _ := m["name"].(string)
		resource = strings.Trim(strings.TrimSpace(kind)+"/"+strings.TrimSpace(name), "/")
	}
	namespace, _ := m["namespace"].(string)
	summary := "doops_k8s " + strings.TrimSpace(operation) + " namespace=" + strings.TrimSpace(namespace) + " resource=" + resource
	if replicas, ok := m["replicas"]; ok {
		summary += " replicas=" + fmt.Sprint(replicas)
	}
	if container, _ := m["container"].(string); container != "" {
		summary += " container=" + container
	}
	if image, _ := m["image"].(string); image != "" {
		summary += " image=" + image
	}
	return protocol.UTF8HeadTail(summary, 512, 320, 160, auditSummaryTruncSep)
}
