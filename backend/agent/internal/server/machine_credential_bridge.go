package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/api"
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

func deleteMachineCredentialBindingsTx(tx *sql.Tx, credentialID string) error {
	var hasTable bool
	if err := tx.QueryRow(gatewayTableExistsSQL(gatewayDialect()), "inventory_machine_credentials").Scan(&hasTable); err != nil || !hasTable {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM inventory_machine_credentials WHERE credential_id = ?`, strings.TrimSpace(credentialID))
	return err
}

func populateMachineSSHCredentials(tx *sql.Tx, machines []inventoryMachine) {
	if len(machines) == 0 {
		return
	}
	var hasTable bool
	if err := tx.QueryRow(gatewayTableExistsSQL(gatewayDialect()), "inventory_machine_credentials").Scan(&hasTable); err != nil || !hasTable {
		return
	}
	indexByAsset := make(map[string]int, len(machines))
	placeholders := make([]string, len(machines))
	args := make([]any, len(machines))
	for i, m := range machines {
		indexByAsset[m.AssetID] = i
		placeholders[i] = "?"
		args[i] = m.AssetID
	}
	rows, err := tx.Query(`SELECT b.asset_id, b.credential_id, COALESCE(c.name, ''), COALESCE(c.state, 'revoked'),
		b.ssh_port, b.username, b.updated_by, b.updated_at
		FROM inventory_machine_credentials b
		LEFT JOIN credentials c ON c.id = b.credential_id AND c.scope <> ?
		WHERE b.asset_id IN (`+strings.Join(placeholders, ",")+`)`, append([]any{machineVaultScope}, args...)...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var assetID string
		var b machineSSHCredentialBinding
		if err := rows.Scan(&assetID, &b.CredentialID, &b.CredentialName, &b.CredentialState, &b.SSHPort, &b.Username, &b.UpdatedBy, &b.UpdatedAt); err != nil {
			continue
		}
		if b.SSHPort <= 0 {
			b.SSHPort = 22
		}
		if idx, ok := indexByAsset[assetID]; ok {
			copyBinding := b
			machines[idx].SSHCredential = &copyBinding
		}
	}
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
		if !safeMachineID(id) {
			return nil, machineBadRequest("invalid_asset_id", "asset_id must be a 1–128 character identifier using letters, digits, dots, underscores or hyphens")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func lookupManagedSSHCredentialTx(tx *sql.Tx, ref string) (CredentialResource, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || !validCredentialMetadataToken(ref, 128) {
		return CredentialResource{}, machineBadRequest("invalid_credential_id", "credential_id must be a valid credential identifier or name")
	}
	rows, err := tx.Query(`SELECT id, name, scope, owner_id, type, state, created_by, created_at, updated_at, revoked_at
		FROM credentials
		WHERE scope <> ? AND (id = ? OR name = ?)`, machineVaultScope, ref, ref)
	if err != nil {
		return CredentialResource{}, err
	}
	defer rows.Close()
	var matches []CredentialResource
	for rows.Next() {
		res, err := scanCredentialResource(rows)
		if err != nil {
			return CredentialResource{}, err
		}
		matches = append(matches, res)
	}
	if err := rows.Err(); err != nil {
		return CredentialResource{}, err
	}
	if len(matches) == 0 {
		return CredentialResource{}, machineInventoryProblem{http.StatusNotFound, "credential_not_found", "managed credential not found"}
	}
	if len(matches) > 1 {
		return CredentialResource{}, machineInventoryProblem{http.StatusConflict, "credential_ambiguous", "multiple credentials match this name; specify credential id"}
	}
	res := matches[0]
	if res.State != CredentialStateActive {
		return CredentialResource{}, machineInventoryProblem{http.StatusConflict, "credential_revoked", "credential is not active"}
	}
	if res.Type != CredentialTypeOpaque {
		return CredentialResource{}, machineBadRequest("credential_type_unsupported", "machine SSH binding requires an opaque managed credential")
	}
	return res, nil
}

func (s *GatewayStore) applyMachineBindCredential(tx *sql.Tx, auth TokenAuth, req machineInventoryRequest) (map[string]any, AuditFinish, error) {
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineCredentialBatch)
	if err != nil {
		return nil, AuditFinish{}, err
	}
	port := 22
	if req.SSHPort != nil {
		if *req.SSHPort < 1 || *req.SSHPort > 65535 {
			return nil, AuditFinish{}, machineBadRequest("invalid_ssh_port", "ssh_port must be between 1 and 65535")
		}
		port = *req.SSHPort
	}
	username := ""
	if req.Username != nil {
		username = strings.TrimSpace(*req.Username)
		if len(username) > 128 || !inventoryMetadata(username) {
			return nil, AuditFinish{}, machineBadRequest("invalid_username", "username must be a short identifier without credential material")
		}
	}
	cluster := ""
	instance := ""
	if req.Cluster != nil {
		cluster = strings.TrimSpace(*req.Cluster)
	}
	if req.Instance != nil {
		instance = strings.TrimSpace(*req.Instance)
	}
	if (cluster == "") != (instance == "") {
		return nil, AuditFinish{}, machineBadRequest("invalid_target", "cluster and instance must be provided together")
	}
	if cluster != "" {
		if cluster == "*" || instance == "*" || !inventoryMetadata(cluster) || !inventoryMetadata(instance) {
			return nil, AuditFinish{}, machineBadRequest("invalid_target", "cluster and instance must identify a registered target")
		}
		var targetExists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_status WHERE cluster=? AND instance=? AND archived_at='')`, cluster, instance).Scan(&targetExists); err != nil {
			return nil, AuditFinish{}, err
		}
		if !targetExists {
			return nil, AuditFinish{}, machineBadRequest("target_not_registered", "cluster and instance must match a registered, unarchived target")
		}
	}

	cred, err := lookupManagedSSHCredentialTx(tx, req.CredentialID)
	if err != nil {
		return nil, AuditFinish{}, err
	}

	// Ensure all requested machines exist before mutating any row.
	for _, id := range assetIDs {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inventory_machines WHERE asset_id=?)`, id).Scan(&exists); err != nil {
			return nil, AuditFinish{}, err
		}
		if !exists {
			return nil, AuditFinish{}, machineInventoryProblem{http.StatusNotFound, "machine_not_found", fmt.Sprintf("machine %s not found", id)}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	upsertSQL := gatewayUpsertSQL(gatewayUpsert{
		insert: `INSERT INTO inventory_machine_credentials(asset_id, credential_id, ssh_port, username, updated_by, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		target: []string{"asset_id"},
		set: []string{
			"credential_id=excluded.credential_id",
			"ssh_port=excluded.ssh_port",
			"username=excluded.username",
			"updated_by=excluded.updated_by",
			"updated_at=excluded.updated_at",
		},
	})
	for _, id := range assetIDs {
		if _, err := tx.Exec(upsertSQL, id, cred.ID, port, username, auth.UserID, now); err != nil {
			return nil, AuditFinish{}, err
		}
		if cluster != "" {
			if _, err := tx.Exec(`UPDATE inventory_machines SET cluster=?, instance=?, revision=revision+1 WHERE asset_id=?`, cluster, instance, id); err != nil {
				return nil, AuditFinish{}, err
			}
		}
	}

	var activeVersionCount int
	_ = tx.QueryRow(`SELECT COUNT(1) FROM credential_versions WHERE credential_id=? AND state=?`, cred.ID, CredentialVersionActive).Scan(&activeVersionCount)
	grantReady := false
	if cluster != "" && activeVersionCount > 0 {
		rows, gErr := tx.Query(`SELECT scope_json FROM credential_grants WHERE credential_id=? AND state=?`, cred.ID, CredentialStateActive)
		if gErr == nil {
			for rows.Next() {
				var rawScope string
				if rows.Scan(&rawScope) == nil {
					var sc CredentialGrantScope
					if json.Unmarshal([]byte(rawScope), &sc) == nil {
						sc = normalizeCredentialGrantScope(sc)
						if sc.Cluster == cluster && sc.Instance == instance && sc.Use == CredentialUseOpaqueSecret {
							grantReady = true
							break
						}
					}
				}
			}
			_ = rows.Close()
		}
	}

	finish := AuditFinish{
		Status:         "success",
		Cluster:        cluster,
		Instance:       instance,
		CommandSummary: fmt.Sprintf("credential_id=%s count=%d port=%d", cred.ID, len(assetIDs), port),
	}
	res := map[string]any{
		"bound":          len(assetIDs),
		"asset_ids":      assetIDs,
		"credential_id":  cred.ID,
		"credential":     cred.Name,
		"ssh_port":       port,
		"username":       username,
		"active_version": activeVersionCount > 0,
		"grant_ready":    grantReady,
	}
	if cluster != "" {
		res["cluster"] = cluster
		res["instance"] = instance
	}
	return res, finish, nil
}

func (s *GatewayStore) applyMachineUnbindCredential(tx *sql.Tx, req machineInventoryRequest) (map[string]any, AuditFinish, error) {
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineCredentialBatch)
	if err != nil {
		return nil, AuditFinish{}, err
	}
	for _, id := range assetIDs {
		if _, err := tx.Exec(`DELETE FROM inventory_machine_credentials WHERE asset_id=?`, id); err != nil {
			return nil, AuditFinish{}, err
		}
	}
	finish := AuditFinish{
		Status:         "success",
		CommandSummary: fmt.Sprintf("unbound_count=%d", len(assetIDs)),
	}
	return map[string]any{
		"unbound":   len(assetIDs),
		"asset_ids": assetIDs,
	}, finish, nil
}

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
// legacy inventory_machine_login_accounts.
func (s *GatewayStore) resolveMachineManagedSSHCredential(auth TokenAuth, assetID string) (*resolvedManagedMachineSSH, error) {
	assetID = strings.TrimSpace(assetID)
	if !safeMachineID(assetID) {
		return nil, errMachineLoginTargetUnavailable
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var actor inventoryActor
	if strings.TrimSpace(auth.TokenID) != "" {
		actor, err = resolveInventoryActor(context.Background(), tx, auth)
		if err != nil {
			return nil, err
		}
	} else if uid := strings.TrimSpace(auth.UserID); uid != "" {
		// Internal Gateway monitor schedules execute on behalf of their creator
		// without an HTTP bearer token; still fail closed if the user is disabled/deleted.
		var isAdmin bool
		if uErr := tx.QueryRow(`SELECT is_admin FROM users WHERE id=? AND disabled=0`, uid).Scan(&isAdmin); uErr == nil {
			actor = inventoryActor{active: true, isAdmin: isAdmin, userID: uid}
		} else if !errors.Is(uErr, sql.ErrNoRows) {
			return nil, uErr
		}
	}
	if !actor.active {
		return nil, errMachineLoginTargetUnavailable
	}
	var address string
	if actor.isAdmin {
		err = tx.QueryRow(`SELECT address FROM inventory_machines WHERE asset_id=?`, assetID).Scan(&address)
	} else {
		err = tx.QueryRow(`SELECT m.address FROM inventory_machines m
 WHERE m.asset_id=? AND m.cluster<>'' AND m.instance<>''
   AND EXISTS (SELECT 1 FROM grants g WHERE g.user_id=? AND `+targetGrantPredicate(s.dialect, "g", "m.cluster", "m.instance")+`)`,
			assetID, actor.userID).Scan(&address)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errMachineLoginTargetUnavailable
	}
	if err != nil {
		return nil, err
	}

	var hasTable bool
	if err := tx.QueryRow(gatewayTableExistsSQL(s.dialect), "inventory_machine_credentials").Scan(&hasTable); err != nil || !hasTable {
		return nil, nil
	}
	var out resolvedManagedMachineSSH
	var credState string
	err = tx.QueryRow(`SELECT b.credential_id, b.ssh_port, b.username, COALESCE(c.state, '')
		FROM inventory_machine_credentials b
		LEFT JOIN credentials c ON c.id = b.credential_id AND c.scope <> ?
		WHERE b.asset_id = ?`, machineVaultScope, assetID).Scan(&out.CredentialID, &out.SSHPort, &out.Username, &credState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if credState != string(CredentialStateActive) {
		return nil, ErrCredentialRevoked
	}
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, errMachineTargetAddressMissing
	}
	if out.SSHPort <= 0 {
		out.SSHPort = 22
	}
	out.AssetID = assetID
	out.Address = address
	return &out, nil
}

func (h *GatewayHub) verifyMachineInventorySSH(ctx context.Context, auth TokenAuth, req machineInventoryRequest) (any, error) {
	if !h.store.UserIsPlatformAdmin(auth.UserID) {
		return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
	}
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineSSHVerifyBatch)
	if err != nil {
		return nil, err
	}
	auditID, auditErr := h.store.StartAudit(AuditEvent{
		Action:         "inventory:machine:verify_ssh",
		Session:        "machine-inventory",
		CommandSummary: fmt.Sprintf("count=%d", len(assetIDs)),
	}.withAuth(auth))
	if auditErr != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}

	// Snapshot machine metadata in a short read-only transaction before issuing any network RPCs.
	type verifyTarget struct {
		machine inventoryMachine
		found   bool
	}
	targets := make([]verifyTarget, len(assetIDs))
	tx, err := h.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		_ = h.store.FinishAudit(auditID, AuditFinish{Status: "error", Error: "machine_inventory_unavailable"})
		return nil, err
	}
	loaded := make([]inventoryMachine, 0, len(assetIDs))
	byID := make(map[string]int, len(assetIDs))
	for i, id := range assetIDs {
		m, mErr := getInventoryMachine(tx, id)
		if mErr == nil {
			byID[id] = len(loaded)
			loaded = append(loaded, m)
			targets[i] = verifyTarget{machine: m, found: true}
		}
	}
	populateMachineSSHCredentials(tx, loaded)
	for i, id := range assetIDs {
		if idx, ok := byID[id]; ok {
			targets[i].machine = loaded[idx]
		}
	}
	_ = tx.Rollback()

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
	if finishErr := h.store.FinishAudit(auditID, AuditFinish{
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
		res.Message = trimTail(sanitizeSecretText(msg), 200)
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

	sessionID := "ssh-verify-" + randomHex(6)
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
	for _, line := range strings.Split(sanitizeSecretText(outText), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	res.Status = "ok"
	if len(lines) >= 1 {
		res.Hostname = trimTail(lines[0], 128)
	}
	if len(lines) >= 2 {
		res.OS = trimTail(lines[1], 128)
	}
	res.DurationMs = time.Since(started).Milliseconds()
	return res
}
