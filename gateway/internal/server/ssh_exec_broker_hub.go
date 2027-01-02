package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"strings"
	"time"
)

const (
	sshExecMaxOutputBytes = 256 * 1024
)

func resolveAuthorizedSSHMachine(machines []searchMachineRow, selector string) (searchMachineRow, *api.RPCError) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return searchMachineRow{}, &api.RPCError{Code: -32602, Message: "machine selector is required"}
	}
	var byID, byAddr, byName []searchMachineRow
	for _, m := range machines {
		if strings.EqualFold(strings.TrimSpace(m.AssetID), sel) {
			byID = append(byID, m)
		}
		if strings.TrimSpace(m.Address) != "" && strings.EqualFold(strings.TrimSpace(m.Address), sel) {
			byAddr = append(byAddr, m)
		}
		if strings.TrimSpace(m.Name) != "" && strings.EqualFold(strings.TrimSpace(m.Name), sel) {
			byName = append(byName, m)
		}
	}
	var hits []searchMachineRow
	switch {
	case len(byID) > 0:
		hits = byID
	case len(byAddr) > 0:
		hits = byAddr
	default:
		hits = byName
	}
	if len(hits) == 0 {
		return searchMachineRow{}, &api.RPCError{Code: -32004, Message: "machine_not_found: no authorized machine matched " + sel}
	}
	if len(hits) > 1 {
		ids := make([]string, 0, min(len(hits), 5))
		for i, h := range hits {
			if i >= 5 {
				break
			}
			ids = append(ids, h.AssetID)
		}
		return searchMachineRow{}, &api.RPCError{Code: -32602, Message: "machine_ambiguous: matched multiple machines (" + strings.Join(ids, ", ") + "); pass asset_id"}
	}
	return hits[0], nil
}

func handleGatewaySSHExecReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params agentserver.GatewayReverseSSHExecParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32602, Message: "invalid ssh_exec params"}})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32001, Message: "ssh_exec_unauthorized"}})
		return
	}
	norm, cmd, err := agentserver.NormalizeSSHExecRequest(params.SshExecRequest)
	if err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32602, Message: err.Error()}})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(norm.TimeoutSeconds+15)*time.Second)
	defer cancel()
	result, rpcErr := executeGatewaySSHExec(ctx, h, auth, norm, cmd)
	if rpcErr != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: rpcErr})
		return
	}
	_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func executeGatewaySSHExec(ctx context.Context, h *GatewayHub, auth TokenAuth, req agentserver.SshExecRequest, cmd []string) (agentserver.SshExecResponse, *api.RPCError) {
	machines, _, err := loadUserAuthorizedMachines(ctx, h, auth)
	if err != nil {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32002, Message: "machine_inventory_unavailable: " + agentserver.SanitizeSecretText(err.Error())}
	}
	m, rpcErr := resolveAuthorizedSSHMachine(machines, req.Machine)
	if rpcErr != nil {
		return agentserver.SshExecResponse{}, rpcErr
	}
	cluster := strings.TrimSpace(m.Cluster)
	instance := strings.TrimSpace(m.Instance)
	address := strings.TrimSpace(m.Address)
	if address == "" {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32002, Message: "machine_address_missing: machine has no registered address"}
	}
	if cluster == "" || instance == "" {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32002, Message: "target_not_bound: machine has no bound relay target"}
	}
	if h.monitorStore == nil || (!h.monitorStore.UserIsPlatformAdmin(auth.UserID) && !h.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance)) {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32003, Message: "ssh_target_forbidden"}
	}
	targetAgent := h.getAgent(cluster, instance)
	if targetAgent == nil {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32002, Message: "target_offline: " + tunnelKey(cluster, instance)}
	}
	if !targetAgent.StructuredSSH || !targetAgent.NativeSSH {
		return agentserver.SshExecResponse{}, &api.RPCError{Code: -32003, Message: "native_ssh_unsupported: relay target Agent does not support managed SSH"}
	}
	port := 22
	if m.SSHCredential != nil && m.SSHCredential.SSHPort > 0 {
		port = m.SSHCredential.SSHPort
	}

	started := time.Now()
	callCtx := contextWithInternalAuditAuth(ctx, auth)
	sessionID := "ssh-mcp-" + agentserver.RandomHex(8)
	prepared, err := h.prepareSSHRuntimeAuth(callCtx, auth, cluster, instance, sessionID, sshLoginResolveRequest{
		Host:      address,
		Port:      port,
		MachineID: m.AssetID,
	})
	if err != nil {
		cat := sshLoginErrorCategory(err)
		return agentserver.SshExecResponse{}, &api.RPCError{
			Code:    -32003,
			Message: fmt.Sprintf("%s: %s", cat, agentserver.TrimTail(agentserver.SanitizeSecretText(err.Error()), 240)),
		}
	}
	defer prepared.Cleanup()

	sshParams := api.SSHParams{
		SessionID:         sessionID,
		Host:              prepared.Host,
		Port:              prepared.Port,
		Username:          prepared.Username,
		Command:           cmd,
		Sudo:              req.Sudo,
		SudoUser:          req.SudoUser,
		ConnectTimeoutSec: 15,
		SSHAuthHandle:     prepared.AuthHandle,
	}
	rawArgs, _ := json.Marshal(sshParams)
	var argMap map[string]any
	_ = json.Unmarshal(rawArgs, &argMap)

	rawOut, callErr := h.RunInternalToolCall(callCtx, cluster, instance, "doops_ssh", argMap)
	cleaned := agentserver.RedactSecretText(stripShellCompletionSuffix(rawOut))
	truncated := false
	if len(cleaned) > sshExecMaxOutputBytes {
		cleaned = agentserver.TruncateUTF8Head(cleaned, sshExecMaxOutputBytes) + "\n...(truncated)"
		truncated = true
	}
	resp := agentserver.SshExecResponse{
		OK:         callErr == nil,
		Machine:    m.AssetID,
		Name:       m.Name,
		Address:    address,
		Cluster:    cluster,
		Instance:   instance,
		DurationMs: time.Since(started).Milliseconds(),
		Output:     cleaned,
		Truncated:  truncated,
	}
	if callErr != nil {
		resp.Error = agentserver.TrimTail(agentserver.RedactSecretText(callErr.Error()), 240)
	}
	return resp, nil
}
