package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const inventoryJSONBytes = 2 << 20

type machineInventoryRequest struct {
	Action           string                 `json:"action"`
	Scope            *string                `json:"scope"`
	Machine          *machineInventoryInput `json:"machine"`
	ExpectedRevision *int64                 `json:"expected_revision"`
	PreviewToken     *string                `json:"preview_token"`
	CSV              *string                `json:"csv"`
	AssetIDs         []string               `json:"asset_ids,omitempty"`
	CredentialID     string                 `json:"credential_id,omitempty"`
	SSHPort          *int                   `json:"ssh_port,omitempty"`
	Username         *string                `json:"username,omitempty"`
	Cluster          *string                `json:"cluster,omitempty"`
	Instance         *string                `json:"instance,omitempty"`
}

type machineInventoryProblem struct {
	status  int
	code    string
	message string
}

func (e machineInventoryProblem) Error() string { return e.message }
func machineBadRequest(code, msg string) machineInventoryProblem {
	return machineInventoryProblem{http.StatusBadRequest, code, msg}
}
func publicInventoryProblem(err error) machineInventoryProblem {
	var problem machineInventoryProblem
	if errors.As(err, &problem) {
		return problem
	}
	return machineInventoryProblem{http.StatusServiceUnavailable, "machine_inventory_unavailable", "machine inventory unavailable"}
}

func readInventoryRequest(w http.ResponseWriter, r *http.Request) (machineInventoryRequest, error) {
	var req machineInventoryRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inventoryJSONBytes))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return req, machineInventoryProblem{http.StatusRequestEntityTooLarge, "request_too_large", "request exceeds 2 MiB"}
		}
		return req, machineBadRequest("invalid_inventory_request", "invalid request body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !utf8.Valid(body) || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		return machineInventoryRequest{}, machineBadRequest("invalid_inventory_request", "invalid JSON or unsupported inventory field")
	}
	switch req.Action {
	case "create", "update":
		if req.Machine == nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil {
			return req, machineBadRequest("invalid_inventory_request", "expected a machine record")
		}
		if req.Action == "update" && (req.ExpectedRevision == nil || *req.ExpectedRevision < 1) {
			return req, machineBadRequest("invalid_revision", "update requires a positive expected_revision")
		}
		if req.Action == "create" && req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_revision", "expected_revision is only valid for update")
		}
	case "preview", "import":
		if req.Scope != nil && *req.Scope == machineLoginScope {
			return req, machineBadRequest("machine_login_import_retired", "machine_and_credentials import is retired; create a managed opaque credential and bind it via action=bind_credential")
		}
		if req.Scope != nil && *req.Scope != machineMetadataScope {
			return req, machineBadRequest("invalid_inventory_request", "unknown machine import scope")
		}
		if req.CSV == nil || req.Machine != nil || req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_inventory_request", "expected a csv string")
		}
	case "bind_credential":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for bind_credential")
		}
	case "unbind_credential", "verify_ssh", "delete":
		if req.Machine != nil || req.CSV != nil || req.PreviewToken != nil || req.Scope != nil || req.ExpectedRevision != nil || req.CredentialID != "" || req.SSHPort != nil || req.Username != nil || req.Cluster != nil || req.Instance != nil {
			return req, machineBadRequest("invalid_inventory_request", "unexpected field for "+req.Action)
		}
		if req.Action == "delete" && len(req.AssetIDs) == 0 {
			return req, machineBadRequest("invalid_inventory_request", "delete requires asset_ids")
		}
	default:
		return machineInventoryRequest{}, machineBadRequest("invalid_inventory_request", "unsupported inventory action")
	}
	return req, nil
}

type machineHardwareSpecPatch struct {
	AssetID   string
	CPUCount  *int64
	MemoryGiB *float64
	DiskGiB   *float64
}

func backfillMachineHardwareSpecs(ctx context.Context, store machineInventoryStore, patches []machineHardwareSpecPatch) (int, error) {
	if store == nil || len(patches) == 0 {
		return 0, nil
	}
	switch typed := store.(type) {
	case sqlMachineInventoryStore:
		return typed.BackfillMachineHardwareSpecs(ctx, patches)
	case *MongoGatewayStore:
		return backfillMongoMachineHardwareSpecs(ctx, typed, patches)
	default:
		return 0, nil
	}
}

type machineInventoryStore interface {
	ReadMachineInventory(r *http.Request, auth TokenAuth) (any, error)
	PostMachineInventory(ctx context.Context, auth TokenAuth, req machineInventoryRequest, parseErr error) (any, error)
	LoadMachinesForSSHVerify(ctx context.Context, assetIDs []string) ([]inventoryMachine, map[string]int, error)
	ResolveMonitorSSHMachines(ctx context.Context, plan monitorRunPlan, actorID string, isAdmin bool, allowed func(inventoryMachine) bool) ([]resolvedMonitorSSHMachine, error)
}

type sqlMachineInventoryStore struct {
	s *GatewayStore
}

func resolveMachineInventoryStore(h *GatewayHub) machineInventoryStore {
	rt := hubRuntimeStore(h)
	if ms, ok := rt.(machineInventoryStore); ok {
		return ms
	}
	if h != nil && h.store != nil {
		return sqlMachineInventoryStore{s: h.store}
	}
	if sqlStore, ok := rt.(*GatewayStore); ok && sqlStore != nil {
		return sqlMachineInventoryStore{s: sqlStore}
	}
	return nil
}

func (r sqlMachineInventoryStore) ReadMachineInventory(req *http.Request, auth TokenAuth) (any, error) {
	return r.s.readMachineInventory(req, auth)
}

func (r sqlMachineInventoryStore) PostMachineInventory(ctx context.Context, auth TokenAuth, req machineInventoryRequest, parseErr error) (any, error) {
	return r.s.postMachineInventory(ctx, auth, req, parseErr)
}

func (r sqlMachineInventoryStore) BackfillMachineHardwareSpecs(ctx context.Context, patches []machineHardwareSpecPatch) (int, error) {
	if r.s == nil || r.s.db == nil || len(patches) == 0 {
		return 0, nil
	}
	tx, err := r.s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	updated := 0
	for _, p := range patches {
		id := strings.TrimSpace(p.AssetID)
		if id == "" || (p.CPUCount == nil && p.MemoryGiB == nil && p.DiskGiB == nil) {
			continue
		}
		res, execErr := tx.ExecContext(ctx, `UPDATE inventory_machines
			SET cpu_count = COALESCE(cpu_count, ?),
				memory_gib = COALESCE(memory_gib, ?),
				disk_gib = COALESCE(disk_gib, ?)
			WHERE asset_id = ? AND active = 1
			  AND ((cpu_count IS NULL AND ? IS NOT NULL)
				OR (memory_gib IS NULL AND ? IS NOT NULL)
				OR (disk_gib IS NULL AND ? IS NOT NULL))`,
			p.CPUCount, p.MemoryGiB, p.DiskGiB, id,
			p.CPUCount, p.MemoryGiB, p.DiskGiB,
		)
		if execErr != nil {
			return updated, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			updated++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

func (r sqlMachineInventoryStore) LoadMachinesForSSHVerify(ctx context.Context, assetIDs []string) ([]inventoryMachine, map[string]int, error) {
	tx, err := r.s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	loaded := make([]inventoryMachine, 0, len(assetIDs))
	byID := make(map[string]int, len(assetIDs))
	for _, id := range assetIDs {
		m, mErr := getInventoryMachine(tx, id)
		if mErr == nil {
			byID[id] = len(loaded)
			loaded = append(loaded, m)
		}
	}
	populateMachineSSHCredentials(tx, loaded)
	_ = tx.Rollback()
	return loaded, byID, nil
}

func (r sqlMachineInventoryStore) ResolveMonitorSSHMachines(ctx context.Context, plan monitorRunPlan, actorID string, isAdmin bool, allowed func(inventoryMachine) bool) ([]resolvedMonitorSSHMachine, error) {
	if r.s == nil || !r.s.tableExists(ctx, "inventory_machines") {
		return nil, nil
	}
	hasManagedTable := r.s.tableExists(ctx, "inventory_machine_credentials")
	hasLegacyTable := r.s.tableExists(ctx, "inventory_machine_login_accounts")
	hasTagsTable := len(plan.Tags) > 0 && r.s.tableExists(ctx, "inventory_machine_tags")

	tx, err := r.s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if len(plan.MachineIDs) > 0 {
		loaded := make([]inventoryMachine, 0, len(plan.MachineIDs))
		idxByID := make(map[string]int, len(plan.MachineIDs))
		for _, id := range plan.MachineIDs {
			m, mErr := getInventoryMachine(tx, id)
			if mErr == nil {
				idxByID[id] = len(loaded)
				loaded = append(loaded, m)
			}
		}
		populateMachineSSHCredentials(tx, loaded)
		out := make([]resolvedMonitorSSHMachine, 0, len(plan.MachineIDs))
		for _, id := range plan.MachineIDs {
			idx, ok := idxByID[id]
			if !ok {
				if isAdmin {
					out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: false})
				}
				continue
			}
			m := loaded[idx]
			if !allowed(m) {
				continue
			}
			out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: true, Machine: m})
		}
		return out, nil
	}

	if !hasManagedTable && !hasLegacyTable {
		return nil, nil
	}
	conds := []string{}
	args := []any{}
	if hasManagedTable && hasLegacyTable {
		conds = append(conds, `(EXISTS (SELECT 1 FROM inventory_machine_credentials mc JOIN credentials c ON c.id=mc.credential_id WHERE mc.asset_id=m.asset_id AND c.state='active' AND c.scope<>?) OR EXISTS (SELECT 1 FROM inventory_machine_login_accounts la WHERE la.asset_id=m.asset_id))`)
		args = append(args, machineVaultScope)
	} else if hasManagedTable {
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_credentials mc JOIN credentials c ON c.id=mc.credential_id WHERE mc.asset_id=m.asset_id AND c.state='active' AND c.scope<>?)`)
		args = append(args, machineVaultScope)
	} else {
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_login_accounts la WHERE la.asset_id=m.asset_id)`)
	}
	if hasTagsTable {
		tagPlaceholders := make([]string, 0, len(plan.Tags))
		for _, tag := range plan.Tags {
			tagPlaceholders = append(tagPlaceholders, "?")
			args = append(args, strings.ToLower(strings.TrimSpace(tag)))
		}
		conds = append(conds, `EXISTS (SELECT 1 FROM inventory_machine_tags mt WHERE mt.asset_id=m.asset_id AND mt.tag IN (`+strings.Join(tagPlaceholders, ",")+`))`)
	}
	query := `SELECT m.asset_id FROM inventory_machines m WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY m.asset_id ASC LIMIT ?`
	args = append(args, maxMonitorSSHMachines)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	loaded := make([]inventoryMachine, 0, len(ids))
	for _, id := range ids {
		if m, mErr := getInventoryMachine(tx, id); mErr == nil {
			loaded = append(loaded, m)
		}
	}
	populateMachineSSHCredentials(tx, loaded)
	out := make([]resolvedMonitorSSHMachine, 0, len(loaded))
	for _, m := range loaded {
		if !allowed(m) {
			continue
		}
		out = append(out, resolvedMonitorSSHMachine{AssetID: m.AssetID, Found: true, Machine: m})
	}
	return out, nil
}

// HandleMachineInventory serves /v1/assets/machines. Gateway startup ensures
// the inventory schema exists; a missing or corrupt table still fails closed
// as a 503 service error.
func (h *GatewayHub) HandleMachineInventory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveMachineInventoryStore(h)
	if store == nil {
		p := machineInventoryProblem{http.StatusNotImplemented, "machine_inventory_backend_unsupported", "machine inventory backend unsupported"}
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	var result any
	switch r.Method {
	case http.MethodGet:
		result, err = store.ReadMachineInventory(r, auth)
	case http.MethodPost:
		req, parseErr := readInventoryRequest(w, r)
		if parseErr == nil && req.Action == "verify_ssh" {
			result, err = h.verifyMachineInventorySSH(r.Context(), auth, req)
		} else {
			result, err = store.PostMachineInventory(r.Context(), auth, req, parseErr)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		err = machineInventoryProblem{http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"}
	}
	if err != nil {
		p := publicInventoryProblem(err)
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.message})
		return
	}
	writeJSONHTTP(w, result)
}

func requireInventoryAdmin(tx *sql.Tx, auth TokenAuth) error {
	actor, err := resolveInventoryActor(context.Background(), tx, auth)
	if err != nil {
		return err
	}
	if !actor.active || !actor.isAdmin {
		return machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
	}
	return nil
}

func (s *GatewayStore) readMachineInventory(r *http.Request, auth TokenAuth) (any, error) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	query := r.URL.Query()
	if query.Has("batch_id") {
		if err := requireInventoryAdmin(tx, auth); err != nil {
			return nil, err
		}
		// A preview gives the caller the batch id before any write, allowing an
		// interrupted confirmation to be looked up after reconnect or restart.
		var receipt string
		var attemptID int64
		batchID := query.Get("batch_id")
		err := tx.QueryRow(`SELECT receipt, attempt_id FROM inventory_import_attempts WHERE batch_id=? AND (?='' OR attempt_id=?) ORDER BY attempt_id DESC LIMIT 1`, batchID, query.Get("attempt_id"), query.Get("attempt_id")).Scan(&receipt, &attemptID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, machineInventoryProblem{http.StatusNotFound, "batch_not_found", "batch attempt not found"}
		}
		if err != nil {
			return nil, err
		}
		return decodeInventoryReceipt(receipt, batchID, attemptID)
	}
	tags, err := normalizeMachineTags(query["tag"])
	if err != nil {
		return nil, err
	}
	machines, err := listInventoryMachines(tx, auth, tags...)
	if err != nil {
		return nil, err
	}
	populateMachineSampleTimestamps(tx, machines)
	populateMachineSSHCredentials(tx, machines)
	if credFilter := strings.TrimSpace(query.Get("credential_id")); credFilter != "" {
		filtered := make([]inventoryMachine, 0, len(machines))
		for _, m := range machines {
			if m.SSHCredential != nil && (m.SSHCredential.CredentialID == credFilter || m.SSHCredential.CredentialName == credFilter) {
				filtered = append(filtered, m)
			}
		}
		machines = filtered
	}
	return map[string]any{"machines": machines}, nil
}

func populateMachineSampleTimestamps(tx *sql.Tx, machines []inventoryMachine) {
	if len(machines) == 0 {
		return
	}
	var hasMonitor, hasSnapshots bool
	_ = tx.QueryRow(gatewayTableExistsSQL(gatewayDialect()), "asset_monitor_samples").Scan(&hasMonitor)
	_ = tx.QueryRow(gatewayTableExistsSQL(gatewayDialect()), "monitor_resource_snapshots").Scan(&hasSnapshots)
	if !hasMonitor && !hasSnapshots {
		return
	}
	for i := range machines {
		m := &machines[i]
		if m.Cluster == "" || m.Instance == "" {
			continue
		}
		var best int64
		if hasMonitor {
			var latest sql.NullInt64
			if tx.QueryRow(`SELECT MAX(p.at_ms) FROM asset_monitor_series s
				JOIN asset_monitor_samples p ON p.series_id = s.id
				WHERE s.cluster = ? AND s.instance = ? AND s.type IN ('machine', 'os', 'kernel')
					AND s.asset_id IN (?, ?) AND p.status = 'ok'`,
				m.Cluster, m.Instance, m.AssetID, m.Instance).Scan(&latest) == nil && latest.Valid && latest.Int64 > best {
				best = latest.Int64
			}
		}
		if hasSnapshots {
			var latestSnap sql.NullInt64
			if tx.QueryRow(`SELECT MAX(collected_at_ms) FROM monitor_resource_snapshots
				WHERE cluster = ? AND instance = ? AND asset_kind IN ('vm', 'physical')
					AND asset_id IN (?, ?) AND status IN ('ok', 'warning', 'critical')`,
				m.Cluster, m.Instance, m.AssetID, m.Instance).Scan(&latestSnap) == nil && latestSnap.Valid && latestSnap.Int64 > best {
				best = latestSnap.Int64
			}
		}
		if best > 0 {
			v := best
			m.LastSampleMs = &v
		}
	}
}

func (s *GatewayStore) postMachineInventory(ctx context.Context, auth TokenAuth, req machineInventoryRequest, parseErr error) (any, error) {
	// Action is from the decoder's allowlist. Invalid payloads get a fixed label.
	action := "request"
	switch req.Action {
	case "create", "update", "delete", "preview", "import", "bind_credential", "unbind_credential":
		action = req.Action
	}
	event := AuditEvent{Action: GatewayAction("inventory:machine:" + action), Session: "machine-inventory"}.withAuth(auth)
	if req.Machine != nil && safeMachineID(req.Machine.AssetID) {
		event.CommandSummary = "asset_id=" + req.Machine.AssetID
	} else if req.Action == "delete" && len(req.AssetIDs) > 0 && safeMachineID(req.AssetIDs[0]) {
		event.CommandSummary = fmt.Sprintf("delete_count=%d first=%s", len(req.AssetIDs), req.AssetIDs[0])
	}
	auditID, err := s.StartAudit(event)
	if err != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}
	result, err := s.applyMachineInventory(ctx, auth, auditID, req, parseErr)
	if err != nil {
		p := publicInventoryProblem(err)
		status := "error"
		if p.status == http.StatusForbidden {
			status = "forbidden"
		}
		if finishErr := s.FinishAudit(auditID, AuditFinish{Status: status, Error: p.code}); finishErr != nil {
			return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
		}
	}
	return result, err
}

func (s *GatewayStore) applyMachineInventory(ctx context.Context, auth TokenAuth, auditID int64, req machineInventoryRequest, parseErr error) (any, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Acquire SQLite's writer reservation before reading permissions and asset
	// state. This also serializes independent Gateway connections using this DB.
	if _, err = tx.Exec(`UPDATE audit_events SET status='executing' WHERE id=? AND status='running'`, auditID); err != nil {
		return nil, err
	}
	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return nil, err
	}
	if !actor.active {
		return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "active account required"}
	}
	if parseErr != nil {
		if !actor.isAdmin {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		return nil, parseErr
	}
	if !actor.isAdmin {
		if req.Action != "update" || req.Machine == nil {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		existing, getErr := getInventoryMachine(tx, strings.TrimSpace(req.Machine.AssetID))
		if getErr != nil {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "target grant required to edit machine"}
		}
		if !hasSQLTargetGrant(tx, actor.userID, existing.Cluster, existing.Instance) {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "target grant required to edit machine"}
		}
		nextCluster := strings.TrimSpace(req.Machine.Cluster)
		nextInstance := strings.TrimSpace(req.Machine.Instance)
		if !hasSQLTargetGrant(tx, actor.userID, nextCluster, nextInstance) {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "cannot reassign machine outside granted targets"}
		}
	}
	var result any
	finish := AuditFinish{Status: "success"}
	if req.Action == "delete" {
		res, fin, err := applySQLMachineDelete(tx, req.AssetIDs)
		if err != nil {
			return nil, err
		}
		result, finish = res, fin
	} else if req.Action == "bind_credential" {
		res, fin, err := s.applyMachineBindCredential(tx, auth, req)
		if err != nil {
			return nil, err
		}
		result, finish = res, fin
	} else if req.Action == "unbind_credential" {
		res, fin, err := s.applyMachineUnbindCredential(tx, req)
		if err != nil {
			return nil, err
		}
		result, finish = res, fin
	} else if req.Machine != nil {
		m, err := saveInventoryMachine(tx, *req.Machine, req.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		finish.Cluster, finish.Instance = m.Cluster, m.Instance
		finish.CommandSummary = "asset_id=" + m.AssetID
		result = map[string]any{"machine": m}
	} else {
		batch, err := s.runInventoryBatch(tx, req, auditID)
		if err != nil {
			return nil, err
		}
		// Only a validated scope and CSV can supply the audit correlation ID.
		if _, err := tx.Exec(`UPDATE audit_events SET correlation_id=? WHERE id=?`, batch.BatchID, auditID); err != nil {
			return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
		}
		counts := map[string]int{}
		for _, row := range batch.Rows {
			counts[row.Status]++
		}
		finish.CommandSummary = fmt.Sprintf("batch_id=%s new=%d imported=%d duplicate=%d error=%d", batch.BatchID, counts["new"], counts["imported"], counts["duplicate"], counts["error"])
		result = batch
	}
	if err := finishAuditWith(tx, auditID, finish); err != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func hasSQLTargetGrant(tx *sql.Tx, userID, cluster, instance string) bool {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(cluster) == "" || strings.TrimSpace(instance) == "" {
		return false
	}
	var hit int
	err := tx.QueryRow(
		`SELECT 1 FROM grants WHERE user_id=? AND cluster IN ('*',?) AND instance IN ('*',?) LIMIT 1`,
		userID, cluster, instance,
	).Scan(&hit)
	return err == nil && hit == 1
}

func normalizeDeleteMachineIDs(raw []string) ([]string, error) {
	if len(raw) == 0 || len(raw) > 100 {
		return nil, machineBadRequest("invalid_asset_ids", "delete requires between 1 and 100 asset_ids")
	}
	seen := make(map[string]struct{}, len(raw))
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(item)
		if !safeMachineID(id) {
			return nil, machineBadRequest("invalid_asset_id", "invalid machine asset_id")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}

func applySQLMachineDelete(tx *sql.Tx, rawIDs []string) (any, AuditFinish, error) {
	ids, err := normalizeDeleteMachineIDs(rawIDs)
	if err != nil {
		return nil, AuditFinish{}, err
	}
	deleted := make([]string, 0, len(ids))
	for _, id := range ids {
		for _, table := range []string{
			"inventory_machine_tags",
			"inventory_machine_credentials",
			"inventory_machine_login_accounts",
			"inventory_node_links",
		} {
			var exists bool
			if tx.QueryRow(gatewayTableExistsSQL(gatewayDialect()), table).Scan(&exists) == nil && exists {
				col := "asset_id"
				if table == "inventory_node_links" {
					col = "machine_id"
				}
				if _, execErr := tx.Exec("DELETE FROM "+table+" WHERE "+col+"=?", id); execErr != nil {
					return nil, AuditFinish{}, execErr
				}
			}
		}
		res, execErr := tx.Exec(`DELETE FROM inventory_machines WHERE asset_id=?`, id)
		if execErr != nil {
			return nil, AuditFinish{}, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted = append(deleted, id)
		}
	}
	finish := AuditFinish{
		Status:         "success",
		CommandSummary: fmt.Sprintf("deleted=%d asset_ids=%s", len(deleted), strings.Join(deleted, ",")),
	}
	return map[string]any{"deleted": len(deleted), "asset_ids": deleted}, finish, nil
}
