package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type imageLedgerMutationRequest struct {
	Action string `json:"action"`

	// Registry source fields (upsert_registry / delete_registry)
	ID                 string `json:"id,omitempty"`
	Cluster            string `json:"cluster,omitempty"`
	Instance           string `json:"instance,omitempty"`
	Registry           string `json:"registry,omitempty"`
	Name               string `json:"name,omitempty"`
	EndpointURL        string `json:"endpoint_url,omitempty"`
	Provider           string `json:"provider,omitempty"`
	CredentialName     string `json:"credential_name,omitempty"`
	TLSInsecure        *bool  `json:"tls_insecure,omitempty"`
	Enabled            *bool  `json:"enabled,omitempty"`
	ExpectedRevision   int64  `json:"expected_revision,omitempty"`
	DeleteRepositories bool   `json:"delete_repositories,omitempty"`

	// Repository deletion
	RepoID string `json:"repo_id,omitempty"`

	// Scan fields (action="scan")
	ScanHarbor       *bool  `json:"scan_harbor,omitempty"`
	ScanRuntime      *bool  `json:"scan_runtime,omitempty"`
	MaxTagsPerRepo   int    `json:"max_tags_per_repo,omitempty"`
	HarborCredential string `json:"harbor_credential,omitempty"`

	// Auto-scan schedule fields (upsert_schedule / delete_schedule)
	ScheduleID      string             `json:"schedule_id,omitempty"`
	ScheduleName    string             `json:"schedule_name,omitempty"`
	ScopeMode       string             `json:"scope_mode,omitempty"`
	Targets         []monitorTargetRef `json:"targets,omitempty"`
	IntervalSeconds int                `json:"interval_seconds,omitempty"`
}

func (h *GatewayHub) HandleImageLedger(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	ctx := r.Context()

	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		if repoID := strings.TrimSpace(q.Get("repo_id")); repoID != "" {
			if !monitorID(repoID) {
				catalogHTTP(w, nil, assetIssue(400, "invalid_repo_id"))
				return
			}
			repo, err := h.store.GetImageRepositoryDetail(ctx, auth, repoID)
			if err != nil {
				catalogHTTP(w, nil, err)
				return
			}
			writeJSONHTTP(w, map[string]any{"repository": repo})
			return
		}

		filter := imageLedgerFilter{
			Cluster:        strings.TrimSpace(q.Get("cluster")),
			Instance:       strings.TrimSpace(q.Get("instance")),
			Registry:       strings.TrimSpace(q.Get("registry")),
			Project:        strings.TrimSpace(q.Get("project")),
			Query:          strings.TrimSpace(q.Get("q")),
			SourceKind:     strings.TrimSpace(q.Get("source_kind")),
			OnlyRunning:    q.Get("only_running") == "1" || strings.EqualFold(q.Get("only_running"), "true"),
			OnlyVulnerable: q.Get("only_vulnerable") == "1" || strings.EqualFold(q.Get("only_vulnerable"), "true"),
			IncludeStale:   q.Get("include_stale") == "1" || strings.EqualFold(q.Get("include_stale"), "true"),
			IncludeTags:    q.Get("include_tags") == "1" || strings.EqualFold(q.Get("include_tags"), "true"),
		}
		resp, err := h.store.QueryImageLedger(ctx, auth, filter)
		if err != nil {
			catalogHTTP(w, nil, err)
			return
		}
		resp.Schedules = h.listImageDiscoverySchedules(ctx, auth)
		writeJSONHTTP(w, resp)

	case http.MethodPost:
		var req imageLedgerMutationRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			catalogHTTP(w, nil, assetIssue(400, "invalid_image_ledger_request"))
			return
		}
		req.Action = strings.TrimSpace(req.Action)
		switch req.Action {
		case "upsert_registry":
			res, err := h.handleUpsertImageRegistry(ctx, auth, req)
			catalogHTTP(w, res, err)
		case "delete_registry":
			res, err := h.handleDeleteImageRegistry(ctx, auth, req)
			catalogHTTP(w, res, err)
		case "delete_repository":
			res, err := h.handleDeleteImageRepository(ctx, auth, req)
			catalogHTTP(w, res, err)
		case "scan":
			res, err := h.handleScanImageLedger(ctx, auth, req)
			catalogHTTP(w, res, err)
		case "upsert_schedule":
			res, err := h.handleUpsertImageScanSchedule(r, auth, req)
			catalogHTTP(w, res, err)
		case "delete_schedule":
			res, err := h.handleDeleteImageScanSchedule(r, auth, req)
			catalogHTTP(w, res, err)
		default:
			catalogHTTP(w, nil, assetIssue(400, "invalid_image_ledger_action"))
		}

	default:
		w.Header().Set("Allow", "GET, POST")
		catalogHTTP(w, nil, assetIssue(405, "method_not_allowed"))
	}
}

func (h *GatewayHub) listImageDiscoverySchedules(ctx context.Context, auth TokenAuth) []monitorScheduleRecord {
	all, err := h.store.ListMonitorSchedules(ctx)
	if err != nil {
		return []monitorScheduleRecord{}
	}
	isAdmin := h.store.UserIsPlatformAdmin(auth.UserID)
	out := make([]monitorScheduleRecord, 0)
	for _, s := range all {
		if !slices.Contains(s.Skills, imageDiscoverySkillSlug) {
			continue
		}
		if !isAdmin && s.ScopeMode == "targets" {
			matched := false
			for _, t := range s.Targets {
				if h.store.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

func (h *GatewayHub) verifyImageTargetAuth(ctx context.Context, tx *sql.Tx, auth TokenAuth, cluster, instance string) error {
	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return err
	}
	if !actor.active {
		return assetIssue(403, "inventory_forbidden")
	}
	if actor.isAdmin {
		return nil
	}
	ok, err := actor.canUseTarget(ctx, tx, cluster, instance)
	if err != nil {
		return err
	}
	if !ok {
		return assetIssue(403, "inventory_forbidden")
	}
	return nil
}

func (h *GatewayHub) verifyBoundImageCredential(ctx context.Context, actorID, cluster, instance, credName string) error {
	if credName == "" {
		return nil
	}
	// Accept either a bound active registry credential (use=imagePull) or opaqueSecret credential on the target.
	for _, use := range []CredentialUse{CredentialUseImagePull, CredentialUseOpaqueSecret} {
		_, err := h.store.AuthorizeCredentialUse(CredentialUseRequest{
			ActorID:    actorID,
			Credential: credName,
			Scope: CredentialGrantScope{
				Cluster:  cluster,
				Instance: instance,
				Use:      use,
			},
		})
		if err == nil {
			return nil
		}
	}
	return machineInventoryProblem{
		status:  400,
		code:    "image_credential_not_bound",
		message: "所选 DoOps 托管凭据不存在、未激活或未授权给当前目标（支持 imagePull / opaqueSecret 用途）",
	}
}

func (h *GatewayHub) handleUpsertImageRegistry(ctx context.Context, auth TokenAuth, req imageLedgerMutationRequest) (map[string]any, error) {
	if !h.store.imageLedgerTablesReady(ctx) {
		return nil, assetIssue(503, "image_ledger_unavailable")
	}
	cluster := strings.TrimSpace(req.Cluster)
	instance := strings.TrimSpace(req.Instance)
	if !monitorID(cluster) || !monitorID(instance) {
		return nil, machineBadRequest("invalid_target", "请选择有效的归属 Agent 目标")
	}
	regHost, ok := normalizeImageRegistryHost(req.Registry)
	if !ok {
		return nil, machineBadRequest("invalid_registry", "镜像仓库地址无效或包含不支持的内容（禁止填写凭据）")
	}
	epURL, ok := normalizeImageEndpointURL(req.EndpointURL)
	if !ok {
		return nil, machineBadRequest("invalid_endpoint_url", "Harbor/Registry 访问地址无效（仅允许 http/https 且禁止内联凭据）")
	}
	if epURL == "" {
		epURL = "https://" + regHost
	}
	credName, ok := sanitizeImageCredentialName(req.CredentialName)
	if !ok {
		return nil, machineBadRequest("invalid_credential_name", "凭据引用只能填写 DoOps 托管凭据名称，禁止直接填写密码或 Token")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = regHost
	}
	if len(name) > 128 || !inventoryMetadata(name) || credentialScalarContainsInlineMaterial(name) {
		return nil, machineBadRequest("invalid_registry_name", "显示名称无效")
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" {
		provider = "harbor"
	}
	if provider != "harbor" && provider != "oci" {
		return nil, machineBadRequest("invalid_provider", "仓库类型仅支持 harbor 或 oci")
	}
	tlsInsecure := true
	if req.TLSInsecure != nil {
		tlsInsecure = *req.TLSInsecure
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	if credName != "" {
		if err := h.verifyBoundImageCredential(ctx, auth.UserID, cluster, instance, credName); err != nil {
			return nil, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	identKey := imageRegistryIdentityKey(cluster, instance, regHost)
	var savedID string

	err := h.store.catalogChange(ctx, auth, "asset:images:upsert_registry", func(tx *sql.Tx) error {
		if err := h.verifyImageTargetAuth(ctx, tx, auth, cluster, instance); err != nil {
			return err
		}
		if req.ID != "" {
			if !monitorID(req.ID) {
				return assetIssue(400, "invalid_registry_id")
			}
			var oldCluster, oldInstance string
			var oldRev int64
			err := tx.QueryRowContext(ctx, `SELECT cluster, instance, revision FROM inventory_image_registries WHERE id = ?`, req.ID).Scan(&oldCluster, &oldInstance, &oldRev)
			if errors.Is(err, sql.ErrNoRows) {
				return assetIssue(404, "image_registry_not_found")
			}
			if err != nil {
				return err
			}
			if err := h.verifyImageTargetAuth(ctx, tx, auth, oldCluster, oldInstance); err != nil {
				return err
			}
			if req.ExpectedRevision > 0 && oldRev != req.ExpectedRevision {
				return assetIssue(409, "record_conflict")
			}
			res, err := tx.ExecContext(ctx, gatewayUpdateIgnoreSQL(gatewayDialect(),
				`inventory_image_registries SET identity_key=?, cluster=?, instance=?, registry=?, name=?, endpoint_url=?, provider=?, credential_name=?, tls_insecure=?, enabled=?, updated_at=?, revision=revision+1 WHERE id=?`),
				identKey, cluster, instance, regHost, name, epURL, provider, credName, boolToInt(tlsInsecure), boolToInt(enabled), now, req.ID,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return assetIssue(409, "image_registry_exists")
			}
			savedID = req.ID
			return nil
		}

		// Create new registry source
		savedID = "imgr_" + randomHex(8)
		res, err := tx.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
			insert: `INSERT INTO inventory_image_registries (
				id, identity_key, cluster, instance, registry, name, endpoint_url, provider,
				harbor_version, credential_name, tls_insecure, auto_discovered, enabled,
				scan_status, last_scanned_at, last_scan_run_id, last_scan_error,
				project_count, repository_count, tag_count, created_by, created_at, updated_at, revision
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, 0, ?, 'pending', '', '', '', 0, 0, 0, ?, ?, ?, 1)`,
			doNothing: true,
		}), savedID, identKey, cluster, instance, regHost, name, epURL, provider, credName, boolToInt(tlsInsecure), boolToInt(enabled), auth.UserID, now, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return assetIssue(409, "image_registry_exists")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": savedID}, nil
}

func (h *GatewayHub) handleDeleteImageRegistry(ctx context.Context, auth TokenAuth, req imageLedgerMutationRequest) (map[string]any, error) {
	if !monitorID(req.ID) {
		return nil, assetIssue(400, "invalid_registry_id")
	}
	err := h.store.catalogChange(ctx, auth, "asset:images:delete_registry", func(tx *sql.Tx) error {
		var cluster, instance, regHost string
		err := tx.QueryRowContext(ctx, `SELECT cluster, instance, registry FROM inventory_image_registries WHERE id = ?`, req.ID).Scan(&cluster, &instance, &regHost)
		if errors.Is(err, sql.ErrNoRows) {
			return assetIssue(404, "image_registry_not_found")
		}
		if err != nil {
			return err
		}
		if err := h.verifyImageTargetAuth(ctx, tx, auth, cluster, instance); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_image_registries WHERE id = ?`, req.ID); err != nil {
			return err
		}
		if req.DeleteRepositories {
			if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_image_repositories WHERE cluster = ? AND instance = ? AND (registry_id = ? OR LOWER(registry) = ?)`, cluster, instance, req.ID, strings.ToLower(regHost)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true, "id": req.ID}, nil
}

func (h *GatewayHub) handleDeleteImageRepository(ctx context.Context, auth TokenAuth, req imageLedgerMutationRequest) (map[string]any, error) {
	id := strings.TrimSpace(req.RepoID)
	if id == "" {
		id = strings.TrimSpace(req.ID)
	}
	if !monitorID(id) {
		return nil, assetIssue(400, "invalid_repo_id")
	}
	err := h.store.catalogChange(ctx, auth, "asset:images:delete_repository", func(tx *sql.Tx) error {
		var cluster, instance string
		err := tx.QueryRowContext(ctx, `SELECT cluster, instance FROM inventory_image_repositories WHERE id = ?`, id).Scan(&cluster, &instance)
		if errors.Is(err, sql.ErrNoRows) {
			return assetIssue(404, "image_repository_not_found")
		}
		if err != nil {
			return err
		}
		if err := h.verifyImageTargetAuth(ctx, tx, auth, cluster, instance); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM inventory_image_repositories WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true, "id": id}, nil
}

func (h *GatewayHub) handleScanImageLedger(ctx context.Context, auth TokenAuth, req imageLedgerMutationRequest) (map[string]any, error) {
	cluster := strings.TrimSpace(req.Cluster)
	instance := strings.TrimSpace(req.Instance)
	scopeMode := "all_online"
	var targets []monitorTargetRef

	if cluster != "" || instance != "" {
		if !monitorID(cluster) || !monitorID(instance) {
			return nil, machineBadRequest("invalid_target", "请选择有效的扫描目标 Agent")
		}
		isAdmin := h.store.UserIsPlatformAdmin(auth.UserID)
		if !isAdmin && !h.store.UserCanUseTarget(auth.UserID, cluster, instance) {
			return nil, assetIssue(403, "inventory_forbidden")
		}
		scopeMode = "targets"
		targets = []monitorTargetRef{{Cluster: cluster, Instance: instance}}
	}

	inputs := map[string]string{}
	if req.ScanHarbor != nil {
		inputs["SCAN_HARBOR"] = strconv.FormatBool(*req.ScanHarbor)
	}
	if req.ScanRuntime != nil {
		inputs["SCAN_RUNTIME"] = strconv.FormatBool(*req.ScanRuntime)
	}
	if req.MaxTagsPerRepo > 0 {
		v := req.MaxTagsPerRepo
		if v > 50 {
			v = 50
		}
		inputs["MAX_TAGS_PER_REPO"] = strconv.Itoa(v)
	}
	if reg := strings.TrimSpace(req.Registry); reg != "" {
		norm, ok := normalizeImageRegistryHost(reg)
		if !ok {
			return nil, machineBadRequest("invalid_registry", "仓库地址格式无效")
		}
		inputs["ONLY_REGISTRY"] = norm
	}
	if cred := strings.TrimSpace(req.HarborCredential); cred != "" {
		cleanCred, ok := sanitizeImageCredentialName(cred)
		if !ok {
			return nil, machineBadRequest("invalid_credential_name", "凭据引用无效")
		}
		inputs["HARBOR_CREDENTIAL"] = cleanCred
	}

	// Detach from HTTP client cancellation with a bounded timeout so an Ingress
	// or browser timeout never aborts an in-flight scan mid-ingestion or leaves
	// an orphaned "running" monitor_runs row.
	scanCtx, cancelScan := context.WithTimeout(context.WithoutCancel(ctx), 95*time.Second)
	defer cancelScan()
	run, items, err := h.ExecuteMonitorRun(scanCtx, monitorRunPlan{
		ScheduleName: "镜像与 Harbor 台账扫描",
		TriggerKind:  "manual",
		TriggeredBy:  auth.UserID,
		Auth:         auth,
		ScopeMode:    scopeMode,
		Targets:      targets,
		Skills:       []string{imageDiscoverySkillSlug},
		Inputs:       inputs,
	})
	if err != nil {
		return nil, machineInventoryProblem{status: 500, code: "image_scan_failed", message: sanitizeSecretText(err.Error())}
	}
	syncedRegs := 0
	syncedRepos := 0
	for _, it := range items {
		if v, ok := it.Evidence["image_ledger_registries_synced"].(int); ok {
			syncedRegs += v
		}
		if v, ok := it.Evidence["image_ledger_repositories_synced"].(int); ok {
			syncedRepos += v
		}
	}
	return map[string]any{
		"run":                 run,
		"items":               items,
		"synced_registries":   syncedRegs,
		"synced_repositories": syncedRepos,
	}, nil
}

func (h *GatewayHub) handleUpsertImageScanSchedule(r *http.Request, auth TokenAuth, req imageLedgerMutationRequest) (any, error) {
	if !h.store.UserIsPlatformAdmin(auth.UserID) {
		recordAuthForbidden(h.store, h.securityAudit, r, auth, "", "", "monitor_schedule_forbidden")
		return nil, machineInventoryProblem{status: 403, code: "monitor_schedule_forbidden", message: "仅平台管理员可维护定时扫描计划"}
	}
	interval := req.IntervalSeconds
	if interval <= 0 {
		interval = 6 * 3600 // default every 6 hours
	}
	scopeMode := strings.TrimSpace(req.ScopeMode)
	targets := req.Targets
	if scopeMode == "" {
		if len(targets) > 0 {
			scopeMode = "targets"
		} else if req.Cluster != "" && req.Instance != "" {
			scopeMode = "targets"
			targets = []monitorTargetRef{{Cluster: req.Cluster, Instance: req.Instance}}
		} else {
			scopeMode = "all_online"
		}
	}
	name := strings.TrimSpace(req.ScheduleName)
	if name == "" {
		name = "Harbor 镜像台账自动扫描"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	action := "create"
	if strings.TrimSpace(req.ScheduleID) != "" {
		action = "update"
	}
	mut := monitorScheduleMutationRequest{
		Action:          action,
		ID:              strings.TrimSpace(req.ScheduleID),
		Name:            name,
		Enabled:         &enabled,
		ScopeMode:       scopeMode,
		Targets:         targets,
		Skills:          []string{imageDiscoverySkillSlug},
		IntervalSeconds: interval,
	}
	auditID, err := h.store.StartAudit(AuditEvent{
		Action:         GatewayAction("monitor:schedule:" + action),
		Session:        "image-ledger-schedule",
		CommandSummary: name + " " + mut.ID,
	}.withAuth(auth))
	if err != nil {
		return nil, assetIssue(503, "audit_unavailable")
	}
	res, code, msg, status := h.applyMonitorScheduleMutation(r, auth, mut)
	if status != http.StatusOK {
		_ = h.store.FinishAudit(auditID, AuditFinish{Status: "error", Error: code})
		return nil, machineInventoryProblem{status: status, code: code, message: msg}
	}
	if err := h.store.FinishAudit(auditID, AuditFinish{Status: "success"}); err != nil {
		return nil, assetIssue(503, "audit_unavailable")
	}
	return res, nil
}

func (h *GatewayHub) handleDeleteImageScanSchedule(r *http.Request, auth TokenAuth, req imageLedgerMutationRequest) (any, error) {
	if !h.store.UserIsPlatformAdmin(auth.UserID) {
		recordAuthForbidden(h.store, h.securityAudit, r, auth, "", "", "monitor_schedule_forbidden")
		return nil, machineInventoryProblem{status: 403, code: "monitor_schedule_forbidden", message: "仅平台管理员可删除定时扫描计划"}
	}
	schedID := strings.TrimSpace(req.ScheduleID)
	if schedID == "" {
		schedID = strings.TrimSpace(req.ID)
	}
	if !monitorID(schedID) {
		return nil, assetIssue(400, "invalid_schedule_id")
	}
	auditID, err := h.store.StartAudit(AuditEvent{
		Action:         GatewayAction("monitor:schedule:delete"),
		Session:        "image-ledger-schedule",
		CommandSummary: schedID,
	}.withAuth(auth))
	if err != nil {
		return nil, assetIssue(503, "audit_unavailable")
	}
	res, code, msg, status := h.applyMonitorScheduleMutation(r, auth, monitorScheduleMutationRequest{
		Action: "delete",
		ID:     schedID,
	})
	if status != http.StatusOK {
		_ = h.store.FinishAudit(auditID, AuditFinish{Status: "error", Error: code})
		return nil, machineInventoryProblem{status: status, code: code, message: msg}
	}
	if err := h.store.FinishAudit(auditID, AuditFinish{Status: "success"}); err != nil {
		return nil, assetIssue(503, "audit_unavailable")
	}
	return res, nil
}
