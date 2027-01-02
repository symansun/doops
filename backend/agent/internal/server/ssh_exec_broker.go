package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/internal/dispatcher"
	"github.com/user/doops/protocol/api"
)

const (
	sshExecMCPToolName       = "ssh_exec"
	gatewaySSHExecMethod     = "gateway/ssh/exec"
	sshExecDefaultTimeoutSec = 60
	sshExecMaxTimeoutSec     = 300
	sshExecMaxOutputBytes    = 256 * 1024
)

type sshExecRequest struct {
	Machine        string   `json:"machine"`
	Command        string   `json:"command,omitempty"`
	Argv           []string `json:"argv,omitempty"`
	Sudo           bool     `json:"sudo,omitempty"`
	SudoUser       string   `json:"sudo_user,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	ForceRetry     bool     `json:"force_retry,omitempty"`
}

type sshExecFailureEntry struct {
	Machine   string
	Name      string
	Address   string
	Error     string
	ExpiresAt time.Time
}

const sshExecFailureCacheTTL = 15 * time.Minute

var sshExecSessionFailures = struct {
	sync.Mutex
	byKey map[string]sshExecFailureEntry
}{byKey: make(map[string]sshExecFailureEntry)}

func sshExecFailureCacheKey(sessionID, machine string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.ToLower(strings.TrimSpace(machine))
}

func isSSHExecCacheableFailure(errMsg string) bool {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	for _, code := range []string{
		"ssh_connection_reset",
		"ssh_connection_refused",
		"ssh_no_route",
		"ssh_timeout",
		"ssh_auth_failed",
		"machine_login_not_found",
		"machine_not_found",
		"target_offline",
		"machine_address_missing",
	} {
		if strings.Contains(lower, code) {
			return true
		}
	}
	return false
}

func lookupSSHExecSessionFailure(sessionID, machine string) (sshExecFailureEntry, bool) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(machine) == "" {
		return sshExecFailureEntry{}, false
	}
	key := sshExecFailureCacheKey(sessionID, machine)
	now := time.Now().UTC()
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	entry, ok := sshExecSessionFailures.byKey[key]
	if !ok {
		return sshExecFailureEntry{}, false
	}
	if now.After(entry.ExpiresAt) {
		delete(sshExecSessionFailures.byKey, key)
		return sshExecFailureEntry{}, false
	}
	return entry, true
}

func recordSSHExecSessionFailure(sessionID string, selectors []string, entry sshExecFailureEntry) {
	if strings.TrimSpace(sessionID) == "" || !isSSHExecCacheableFailure(entry.Error) {
		return
	}
	now := time.Now().UTC()
	entry.ExpiresAt = now.Add(sshExecFailureCacheTTL)
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	if len(sshExecSessionFailures.byKey) > 256 {
		for k, v := range sshExecSessionFailures.byKey {
			if now.After(v.ExpiresAt) {
				delete(sshExecSessionFailures.byKey, k)
			}
		}
	}
	for _, sel := range selectors {
		if strings.TrimSpace(sel) != "" {
			sshExecSessionFailures.byKey[sshExecFailureCacheKey(sessionID, sel)] = entry
		}
	}
}

func clearSSHExecSessionFailures(sessionID string) {
	prefix := strings.TrimSpace(sessionID) + "\x00"
	if prefix == "\x00" {
		return
	}
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	for k := range sshExecSessionFailures.byKey {
		if strings.HasPrefix(k, prefix) {
			delete(sshExecSessionFailures.byKey, k)
		}
	}
}

type localSSHExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	sshExecRequest
}

type gatewayReverseSSHExecParams struct {
	SearchToken string `json:"search_token"`
	sshExecRequest
}

type sshExecResponse struct {
	OK            bool   `json:"ok"`
	Machine       string `json:"machine"`
	Name          string `json:"name,omitempty"`
	Address       string `json:"address"`
	Cluster       string `json:"cluster"`
	Instance      string `json:"instance"`
	DurationMs    int64  `json:"duration_ms"`
	Output        string `json:"output"`
	Truncated     bool   `json:"truncated,omitempty"`
	CachedFailure bool   `json:"cached_failure,omitempty"`
	Error         string `json:"error,omitempty"`
}

func sshExecMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        sshExecMCPToolName,
		"description": "Execute a Gateway-authorized, audited command on a managed remote machine over SSH using its bound inventory credential. Resolves the machine by asset_id, IP address, or exact name within the logged-in user's authorized scope. Never returns passwords, private keys, or secret payloads. Combine multiple read-only probes into ONE shell script per host instead of sending many sequential commands. Never retry a host that already failed with ssh_connection_reset/refused/no_route/machine_login_not_found (repeated calls short-circuit immediately). Reading local password files (.kbpass, .pgpass, .my.cnf, id_rsa, /etc/shadow) is blocked; use managed DoOps credentials instead.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"machine": map[string]interface{}{
					"type":        "string",
					"description": "Target machine asset_id, IP/address, or exact registered machine name.",
				},
				"command": map[string]interface{}{
					"type":        "string",
					"description": "Remote shell command string (executed via sh -c). Batch related read-only checks into one script. Provide either command or argv.",
				},
				"argv": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "Optional explicit argv array executed directly without shell re-parsing. Takes precedence over command.",
				},
				"sudo": map[string]interface{}{
					"type":        "boolean",
					"description": "Whether to run the command with managed sudo when supported by the target.",
				},
				"sudo_user": map[string]interface{}{
					"type":        "string",
					"description": "Optional target user for sudo (requires sudo=true).",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"description": "Optional command timeout in seconds (default 60, max 300).",
				},
				"force_retry": map[string]interface{}{
					"type":        "boolean",
					"description": "Optional override to bypass the per-session unreachable-host short-circuit cache.",
				},
			},
			"required": []string{"machine"},
		},
	}
}

func normalizeSSHExecRequest(req sshExecRequest) (sshExecRequest, []string, error) {
	req.Machine = strings.TrimSpace(req.Machine)
	if req.Machine == "" {
		return req, nil, errors.New("ssh_exec requires machine (asset_id, address, or exact name)")
	}
	var cmd []string
	if len(req.Argv) > 0 {
		cmd = make([]string, len(req.Argv))
		copy(cmd, req.Argv)
		if strings.TrimSpace(cmd[0]) == "" {
			return req, nil, errors.New("ssh_exec argv[0] must not be empty")
		}
	} else if strings.TrimSpace(req.Command) != "" {
		cmd = []string{"sh", "-c", req.Command}
	} else {
		return req, nil, errors.New("ssh_exec requires either command or argv")
	}
	req.SudoUser = strings.TrimSpace(req.SudoUser)
	if req.SudoUser != "" {
		if !req.Sudo {
			return req, nil, errors.New("ssh_exec sudo_user requires sudo=true")
		}
		if !validSudoUsername(req.SudoUser) {
			return req, nil, errors.New("ssh_exec invalid sudo_user")
		}
	}
	if req.TimeoutSeconds <= 0 {
		req.TimeoutSeconds = sshExecDefaultTimeoutSec
	}
	if req.TimeoutSeconds > sshExecMaxTimeoutSec {
		req.TimeoutSeconds = sshExecMaxTimeoutSec
	}
	if blockedFile, blocked := inspectShellCredentialFileRead(req.Command, req.Argv); blocked {
		return req, nil, fmt.Errorf("ssh_credential_file_read_blocked: reading local credential file %q via ssh_exec is prohibited; use managed DoOps credentials instead", blockedFile)
	}
	return req, cmd, nil
}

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

func handleLocalSSHExecBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localSSHExecBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid ssh_exec broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		http.Error(w, "ssh_exec_unauthorized: no active authorized session", http.StatusUnauthorized)
		return
	}
	norm, _, err := normalizeSSHExecRequest(req.sshExecRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !binding.ApplyMode {
		if norm.Sudo {
			http.Error(w, "ssh_exec_apply_required: sudo requires an --apply session", http.StatusForbidden)
			return
		}
		var roErr error
		if len(norm.Argv) > 0 {
			roErr = dispatcher.CheckReadOnlyArgv(norm.Argv)
		} else {
			roErr = dispatcher.CheckReadOnlyShell(norm.Command)
		}
		if roErr != nil {
			http.Error(w, roErr.Error(), http.StatusForbidden)
			return
		}
	}
	if !norm.ForceRetry {
		if cached, hit := lookupSSHExecSessionFailure(sessionID, norm.Machine); hit {
			resp := sshExecResponse{
				OK:            false,
				Machine:       cached.Machine,
				Name:          cached.Name,
				Address:       cached.Address,
				CachedFailure: true,
				Error:         cached.Error + " (cached_in_session: host already unreachable in this session; do not retry — pick an active machine with ssh_status=ok via inventory_search)",
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(norm.TimeoutSeconds+20)*time.Second)
	defer cancel()
	raw, err := binding.callGateway(ctx, gatewaySSHExecMethod, gatewayReverseSSHExecParams{
		SearchToken:    binding.searchToken,
		sshExecRequest: norm,
	})
	if err != nil {
		errText := sanitizeSecretText(err.Error())
		if isSSHExecCacheableFailure(errText) {
			recordSSHExecSessionFailure(sessionID, []string{norm.Machine}, sshExecFailureEntry{
				Machine: norm.Machine,
				Error:   errText,
			})
		}
		http.Error(w, errText, http.StatusBadGateway)
		return
	}
	var parsed sshExecResponse
	if json.Unmarshal(raw, &parsed) == nil && !parsed.OK && isSSHExecCacheableFailure(parsed.Error) {
		recordSSHExecSessionFailure(sessionID, []string{norm.Machine, parsed.Machine, parsed.Address}, sshExecFailureEntry{
			Machine: parsed.Machine,
			Name:    parsed.Name,
			Address: parsed.Address,
			Error:   parsed.Error,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalSSHExecBroker(ctx context.Context, boundSessionID string, req sshExecRequest) (json.RawMessage, error) {
	sockPath := inventorySearchSocketPath()
	client := &http.Client{
		Timeout: time.Duration(req.TimeoutSeconds+25) * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localSSHExecBrokerRequest{
		SessionID:      boundSessionID,
		sshExecRequest: req,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ssh-exec.local/ssh-exec", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("ssh_exec_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("ssh_exec_failed (HTTP %d)", resp.StatusCode)
		}
		return nil, errors.New(sanitizeSecretText(msg))
	}
	return json.RawMessage(body), nil
}

func handleSSHExecMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req sshExecRequest
	if err := json.Unmarshal(rawArgs, &req); err != nil {
		return "", fmt.Errorf("invalid ssh_exec params: %w", err)
	}
	norm, _, err := normalizeSSHExecRequest(req)
	if err != nil {
		return "", err
	}
	raw, err := callLocalSSHExecBroker(ctx, boundSessionID, norm)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func handleGatewaySSHExecReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayReverseSSHExecParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32602, Message: "invalid ssh_exec params"}})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32001, Message: "ssh_exec_unauthorized"}})
		return
	}
	norm, cmd, err := normalizeSSHExecRequest(params.sshExecRequest)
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

func executeGatewaySSHExec(ctx context.Context, h *GatewayHub, auth TokenAuth, req sshExecRequest, cmd []string) (sshExecResponse, *api.RPCError) {
	machines, _, err := loadUserAuthorizedMachines(ctx, h, auth)
	if err != nil {
		return sshExecResponse{}, &api.RPCError{Code: -32002, Message: "machine_inventory_unavailable: " + sanitizeSecretText(err.Error())}
	}
	m, rpcErr := resolveAuthorizedSSHMachine(machines, req.Machine)
	if rpcErr != nil {
		return sshExecResponse{}, rpcErr
	}
	cluster := strings.TrimSpace(m.Cluster)
	instance := strings.TrimSpace(m.Instance)
	address := strings.TrimSpace(m.Address)
	if address == "" {
		return sshExecResponse{}, &api.RPCError{Code: -32002, Message: "machine_address_missing: machine has no registered address"}
	}
	if cluster == "" || instance == "" {
		return sshExecResponse{}, &api.RPCError{Code: -32002, Message: "target_not_bound: machine has no bound relay target"}
	}
	if h.monitorStore == nil || (!h.monitorStore.UserIsPlatformAdmin(auth.UserID) && !h.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance)) {
		return sshExecResponse{}, &api.RPCError{Code: -32003, Message: "ssh_target_forbidden"}
	}
	targetAgent := h.getAgent(cluster, instance)
	if targetAgent == nil {
		return sshExecResponse{}, &api.RPCError{Code: -32002, Message: "target_offline: " + tunnelKey(cluster, instance)}
	}
	if !targetAgent.StructuredSSH || !targetAgent.NativeSSH {
		return sshExecResponse{}, &api.RPCError{Code: -32003, Message: "native_ssh_unsupported: relay target Agent does not support managed SSH"}
	}
	port := 22
	if m.SSHCredential != nil && m.SSHCredential.SSHPort > 0 {
		port = m.SSHCredential.SSHPort
	}

	started := time.Now()
	callCtx := contextWithInternalAuditAuth(ctx, auth)
	sessionID := "ssh-mcp-" + randomHex(8)
	prepared, err := h.prepareSSHRuntimeAuth(callCtx, auth, cluster, instance, sessionID, sshLoginResolveRequest{
		Host:      address,
		Port:      port,
		MachineID: m.AssetID,
	})
	if err != nil {
		cat := sshLoginErrorCategory(err)
		return sshExecResponse{}, &api.RPCError{
			Code:    -32003,
			Message: fmt.Sprintf("%s: %s", cat, trimTail(sanitizeSecretText(err.Error()), 240)),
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
	cleaned := redactSecretText(stripShellCompletionSuffix(rawOut))
	truncated := false
	if len(cleaned) > sshExecMaxOutputBytes {
		cleaned = truncateUTF8Head(cleaned, sshExecMaxOutputBytes) + "\n...(truncated)"
		truncated = true
	}
	resp := sshExecResponse{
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
		resp.Error = trimTail(redactSecretText(callErr.Error()), 240)
	}
	return resp, nil
}
