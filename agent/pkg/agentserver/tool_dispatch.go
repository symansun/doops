package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
)

// toolInvocation carries the per-request state shared by every tool handler.
type ToolInvocation struct {
	Ctx               context.Context `json:"-" yaml:"-"`
	ReqID             interface{}     `json:"-" yaml:"-"`
	gatewayTimeoutMS  int64
	Args              json.RawMessage             `json:"-" yaml:"-"`
	WriteJSON         func(v interface{})         `json:"-" yaml:"-"`
	SessionID         string                      `json:"-" yaml:"-"`
	PushProgress      func(evt NotificationEvent) `json:"-" yaml:"-"`
	WritePolicyDenial func(err error) bool        `json:"-" yaml:"-"`
}

// agentToolHandlers maps every executable Agent tool, including private relays.
// Only the Gateway catalogue decides which names are reachable from client RPC.
var AgentToolHandlers = map[string]func(*Gateway, ToolInvocation){
	"doops_shell":                  (*Gateway).HandleToolShell,
	"doops_ssh":                    (*Gateway).HandleToolSSH,
	"doops_ssh_sftp":               (*Gateway).handleToolSSHSFTP,
	"doops_ssh_pool_evict":         (*Gateway).handleToolSSHPoolEvict,
	"doops_database_inventory":     (*Gateway).handleToolDatabaseInventory,
	"doops_repository_branches":    handleRepositoryBranches,
	"doops_node_info":              (*Gateway).HandleToolNodeInfo,
	"doops_k8s":                    (*Gateway).handleToolK8s,
	"doops_terminal":               (*Gateway).HandleToolTerminal,
	"doops_check_deployment":       (*Gateway).handleToolCheckDeployment,
	"doops_clean_workspace":        (*Gateway).handleToolCleanWorkspace,
	"doops_agent_upgrade":          (*Gateway).handleToolAgentUpgrade,
	DelegateUpgradeTool:            handleToolDelegateUpgrade,
	"doops_bg":                     (*Gateway).handleToolBackground,
	"doops_task_status":            (*Gateway).handleToolTaskStatus,
	"doops_agent_prompt":           (*Gateway).HandleToolAgentPrompt,
	"doops_credential_import":      (*Gateway).handleToolCredentialImport,
	"doops_credential_materialize": (*Gateway).handleToolCredentialMaterialize,
	"doops_credential_cleanup":     (*Gateway).handleToolCredentialCleanup,
	"doops_cos_sync":               (*Gateway).handleToolCosSync,
	FileLibraryPullTool:            handleToolFileLibraryPull,
	"doops_file_write":             (*Gateway).handleToolFileWrite,
	"doops_file_read":              (*Gateway).handleToolFileRead,
	"doops_workspace_read":         (*Gateway).handleToolWorkspaceRead,
	"doops_workspace_begin":        (*Gateway).handleToolWorkspaceBegin,
	"doops_workspace_chunk":        (*Gateway).handleToolWorkspaceChunk,
	"doops_workspace_commit":       (*Gateway).handleToolWorkspaceCommit,
	"doops_workspace_pull_begin":   (*Gateway).handleToolWorkspacePullBegin,
	"doops_workspace_pull_chunk":   (*Gateway).handleToolWorkspacePullChunk,
	SkillSyncTool:                  (*Gateway).HandleToolSkillSync,
	SkillsInspectTool:              (*Gateway).HandleToolSkillsInspect,
	SkillExecInternalTool:          HandleToolSkillExec,
	McpSyncTool:                    (*Gateway).handleToolMCPSync,
	McpInspectTool:                 (*Gateway).handleToolMCPInspect,
}

// handleToolCallOverWS 处理具体的 MCP tool 调用（复用原有的处理逻辑，但直接向 WS 写入结果）。
// 校验会话后按 agentToolHandlers 分发给各工具的处理函数（tool_handlers_*.go）。
func (gw *Gateway) HandleToolCallOverWS(ctx context.Context, reqID interface{}, toolName string, argBytes json.RawMessage, gatewayTimeoutMS int64, writeJSON func(v interface{})) {
	var sessionID string
	var argsMap map[string]interface{}
	json.Unmarshal(argBytes, &argsMap)
	if sid, ok := argsMap["session_id"].(string); ok {
		sessionID = sid
	} else {
		sessionID = "default" // fallback
	}
	if err := ValidateSession(sessionID); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
		return
	}

	// 统一流式推送方法
	pushProgress := func(evt NotificationEvent) {
		if evt.Kind == "" {
			evt.Kind = "raw"
		}
		params := map[string]interface{}{
			"request_id": reqID,
			"sessionID":  sessionID,
			"data":       evt.Data,
			"kind":       evt.Kind,
		}
		if evt.Tool != "" {
			params["tool"] = evt.Tool
		}
		if evt.Status != "" {
			params["status"] = evt.Status
		}
		if evt.Path != "" {
			params["path"] = evt.Path
		}
		if evt.Seq > 0 {
			params["seq"] = evt.Seq
		}
		writeJSON(map[string]interface{}{
			"jsonrpc": "2.0",
			"method":  "notifications/message",
			"params":  params,
		})
	}
	writePolicyDenial := func(err error) bool {
		var denied *dispatcher.BlockedError
		if !errors.As(err, &denied) {
			return false
		}
		log.Printf("command denied: tool=%s session=%s rule=%s", toolName, sessionID, denied.Rule)
		writeJSON(BuildErrorResponse(reqID, -32602, denied.Error()))
		return true
	}

	// 工具分发
	if handler, ok := AgentToolHandlers[toolName]; ok {
		handler(gw, ToolInvocation{
			Ctx:               ctx,
			ReqID:             reqID,
			gatewayTimeoutMS:  gatewayTimeoutMS,
			Args:              argBytes,
			WriteJSON:         writeJSON,
			SessionID:         sessionID,
			PushProgress:      pushProgress,
			WritePolicyDenial: writePolicyDenial,
		})
		return
	}
	writeJSON(BuildErrorResponse(reqID, -32601, "Unknown tool over WS: "+toolName))
}

const CommandResultStructuredKind = protocol.CommandResultStructuredKind

func BuildSuccessResponse(reqID interface{}, text string) api.JSONRPCResponse {
	return protocol.BuildSuccessResponse(reqID, text)
}

func BuildStructuredSuccessResponse(reqID interface{}, text string, structuredContent map[string]interface{}) api.JSONRPCResponse {
	return protocol.BuildStructuredSuccessResponse(reqID, text, structuredContent)
}

func BuildStreamedCommandSuccessResponse(reqID interface{}) api.JSONRPCResponse {
	return protocol.BuildStreamedCommandSuccessResponse(reqID)
}

func ResultHasStreamedCommandContent(result map[string]interface{}) bool {
	return protocol.ResultHasStreamedCommandContent(result)
}

func BuildErrorResponse(reqID interface{}, code int, message string) api.JSONRPCResponse {
	return protocol.BuildErrorResponse(reqID, code, message)
}

func buildToolErrorResponse(reqID interface{}, text string) api.JSONRPCResponse {
	return protocol.BuildToolErrorResponse(reqID, text)
}

func buildStructuredToolErrorResponse(reqID interface{}, text string, fields map[string]interface{}) api.JSONRPCResponse {
	return protocol.BuildStructuredToolErrorResponse(reqID, text, fields)
}

// Tool handler for in-cluster Agent upgrades.

func (gw *Gateway) handleToolAgentUpgrade(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	writeJSON(buildAgentUpgradeResponse(reqID, argBytes))
}
