package server

import (
	"context"

	"encoding/json"

	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const (
	maxMachineCredentialBatch = 200
	maxMachineSSHVerifyBatch  = 50
	machineSSHVerifyWorkers   = 6
	machineSSHVerifyTimeout   = 10 * time.Second
)

type machineSSHCredentialBinding struct {
	CredentialID    string `json:"credential_id"`
	CredentialName  string `json:"credential_name"`
	CredentialState string `json:"credential_state"`
	SSHPort         int    `json:"ssh_port"`
	Username        string `json:"username,omitempty"`
	UpdatedBy       string `json:"updated_by,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type machineSSHVerifyResult struct {
	AssetID    string `json:"asset_id"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	Cluster    string `json:"cluster,omitempty"`
	Instance   string `json:"instance,omitempty"`
	SSHPort    int    `json:"ssh_port"`
	Status     string `json:"status"` // ok | error
	ErrorCode  string `json:"error_code,omitempty"`
	Message    string `json:"message,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	OS         string `json:"os,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

func normalizeMachineAssetIDs(raw []string, limit int) ([]string, error) {
	if len(raw) == 0 {
		return nil, machineBadRequest("asset_ids_required", "at least one asset_id is required")
	}
	if len(raw) > limit {
		return nil, machineBadRequest("too_many_asset_ids", fmt.Sprintf("at most %d machines are allowed per request", limit))
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if !agentserver.SafeMachineID(id) {
			return nil, machineBadRequest("invalid_asset_id", "asset_id must be a 1–128 character identifier using letters, digits, dots, underscores or hyphens")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// Ensure all requested machines exist before mutating any row.

type resolvedManagedMachineSSH struct {
	AssetID      string
	Address      string
	CredentialID string
	SSHPort      int
	Username     string
}

// resolveMachineManagedSSHCredential checks whether a visible inventory machine
// is bound to an active managed opaque credential in inventory_machine_credentials.
// Returns (nil, nil) when no managed binding exists so callers can fall back to
// single-machine credential bindings.

// Internal Gateway monitor schedules execute on behalf of their creator
// without an HTTP bearer token; still fail closed if the user is disabled/deleted.

func (h *GatewayHub) verifyMachineInventorySSH(ctx context.Context, auth TokenAuth, req machineInventoryRequest) (any, error) {
	store := resolveMachineInventoryStore(h)
	if store == nil || h.targetStore == nil {
		return nil, machineInventoryProblem{http.StatusNotImplemented, "machine_inventory_backend_unsupported", "machine inventory backend unsupported"}
	}
	if !h.targetStore.UserIsPlatformAdmin(auth.UserID) {
		return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
	}
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineSSHVerifyBatch)
	if err != nil {
		return nil, err
	}
	auditID, auditErr := h.targetStore.StartAudit(AuditEvent{
		Action:         "inventory:machine:verify_ssh",
		Session:        "machine-inventory",
		CommandSummary: fmt.Sprintf("count=%d", len(assetIDs)),
	}.withAuth(auth))
	if auditErr != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}

	// Snapshot machine metadata before issuing any network RPCs.
	type verifyTarget struct {
		machine inventoryMachine
		found   bool
	}
	targets := make([]verifyTarget, len(assetIDs))
	loaded, byID, err := store.LoadMachinesForSSHVerify(ctx, assetIDs)
	if err != nil {
		_ = h.targetStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "machine_inventory_unavailable"})
		return nil, err
	}
	for i, id := range assetIDs {
		if idx, ok := byID[id]; ok {
			targets[i] = verifyTarget{machine: loaded[idx], found: true}
		}
	}

	results := make([]machineSSHVerifyResult, len(assetIDs))
	sem := make(chan struct{}, machineSSHVerifyWorkers)
	var wg sync.WaitGroup
	for i, vt := range targets {
		wg.Add(1)
		go func(idx int, item verifyTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = h.verifyOneMachineSSH(ctx, auth, assetIDs[idx], item.found, item.machine)
		}(i, vt)
	}
	wg.Wait()

	okCount := 0
	for _, r := range results {
		if r.Status == "ok" {
			okCount++
		}
	}
	if finishErr := h.targetStore.FinishAudit(auditID, AuditFinish{
		Status:         "success",
		CommandSummary: fmt.Sprintf("total=%d ok=%d failed=%d", len(results), okCount, len(results)-okCount),
	}); finishErr != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}
	return map[string]any{
		"total":   len(results),
		"ok":      okCount,
		"failed":  len(results) - okCount,
		"results": results,
	}, nil
}

func (h *GatewayHub) verifyOneMachineSSH(ctx context.Context, auth TokenAuth, assetID string, found bool, m inventoryMachine) machineSSHVerifyResult {
	started := time.Now()
	port := 22
	if m.SSHCredential != nil && m.SSHCredential.SSHPort > 0 {
		port = m.SSHCredential.SSHPort
	}
	res := machineSSHVerifyResult{
		AssetID:  assetID,
		Name:     m.Name,
		Address:  strings.TrimSpace(m.Address),
		Cluster:  strings.TrimSpace(m.Cluster),
		Instance: strings.TrimSpace(m.Instance),
		SSHPort:  port,
		Status:   "error",
	}
	finish := func(code, msg string) machineSSHVerifyResult {
		res.ErrorCode = code
		res.Message = agentserver.TrimTail(agentserver.SanitizeSecretText(msg), 200)
		res.DurationMs = time.Since(started).Milliseconds()
		return res
	}
	if !found {
		return finish("machine_not_found", "机器不存在")
	}
	if res.Address == "" {
		return finish("machine_address_missing", "机器尚未登记管理地址")
	}
	if res.Cluster == "" || res.Instance == "" {
		return finish("target_not_bound", "机器尚未绑定执行/跳板 Agent 目标")
	}
	if h.getAgent(res.Cluster, res.Instance) == nil {
		return finish("target_offline", fmt.Sprintf("执行目标 %s/%s 当前离线", res.Cluster, res.Instance))
	}

	probeCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), machineSSHVerifyTimeout)
	defer cancel()

	sessionID := "ssh-verify-" + agentserver.RandomHex(6)
	prepared, err := h.prepareSSHRuntimeAuth(probeCtx, auth, res.Cluster, res.Instance, sessionID, sshLoginResolveRequest{
		Host:      res.Address,
		Port:      port,
		MachineID: assetID,
	})
	if err != nil {
		return finish(sshLoginErrorCategory(err), err.Error())
	}
	defer prepared.Cleanup()

	sshParams := api.SSHParams{
		SessionID:         sessionID,
		Host:              prepared.Host,
		Port:              prepared.Port,
		Username:          prepared.Username,
		Command:           []string{"sh", "-c", "hostname && uname -sr"},
		ConnectTimeoutSec: int(machineSSHVerifyTimeout.Seconds()),
		SSHAuthHandle:     prepared.AuthHandle,
	}
	rawArgs, err := json.Marshal(sshParams)
	if err != nil {
		return finish("ssh_request_encode_failed", "无法编码 SSH 验证请求")
	}
	var argMap map[string]any
	if err := json.Unmarshal(rawArgs, &argMap); err != nil {
		return finish("ssh_request_encode_failed", "无法编码 SSH 验证请求")
	}
	outText, callErr := h.RunInternalToolCall(probeCtx, res.Cluster, res.Instance, "doops_ssh", argMap)
	if callErr != nil {
		return finish("ssh_probe_failed", callErr.Error())
	}
	lines := []string{}
	for _, line := range strings.Split(agentserver.SanitizeSecretText(outText), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	res.Status = "ok"
	if len(lines) >= 1 {
		res.Hostname = agentserver.TrimTail(lines[0], 128)
	}
	if len(lines) >= 2 {
		res.OS = agentserver.TrimTail(lines[1], 128)
	}
	res.DurationMs = time.Since(started).Milliseconds()
	return res
}
