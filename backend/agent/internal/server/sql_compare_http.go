package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/user/doops/agent/api"
	"github.com/user/doops/dosqlir"
)

const (
	sqlCompareMaxRequestBytes = 16 << 20 // 16 MiB (supports large offline SchemaBundle files)
	sqlCompareMaxDataTables   = 50
)

type sqlCompareEndpoint struct {
	Cluster    string                `json:"cluster,omitempty"`
	Instance   string                `json:"instance,omitempty"`
	Database   string                `json:"database,omitempty"`
	Credential string                `json:"credential,omitempty"`
	Bundle     *dosqlir.SchemaBundle `json:"bundle,omitempty"`
}

func (e sqlCompareEndpoint) isOffline() bool {
	return e.Bundle != nil
}

func (e sqlCompareEndpoint) label() string {
	if e.isOffline() {
		db := ""
		if e.Bundle != nil {
			db = firstNonEmptyCompare(e.Bundle.Source.Database, func() string {
				if e.Bundle.Schema != nil {
					return e.Bundle.Schema.Database
				}
				return ""
			}())
		}
		if db != "" {
			return "离线快照(" + db + ")"
		}
		return "离线快照"
	}
	base := fmt.Sprintf("%s/%s", strings.TrimSpace(e.Cluster), strings.TrimSpace(e.Instance))
	if db := strings.TrimSpace(e.Database); db != "" {
		return base + "/" + db
	}
	return base
}

type sqlCompareDataTable struct {
	Table         string   `json:"table"`
	KeyColumns    []string `json:"key_columns,omitempty"`
	KeyColumn     string   `json:"key_column,omitempty"`
	Columns       []string `json:"columns,omitempty"`
	IgnoreColumns []string `json:"ignore_columns,omitempty"`
	Where         string   `json:"where,omitempty"`
	MaxDiffs      int      `json:"max_diffs,omitempty"`
}

type sqlCompareOptions struct {
	Tables             []string              `json:"tables,omitempty"`
	ExcludeTables      []string              `json:"exclude_tables,omitempty"`
	IgnoreComments     bool                  `json:"ignore_comments,omitempty"`
	IgnoreCollation    bool                  `json:"ignore_collation,omitempty"`
	IgnoreViews        bool                  `json:"ignore_views,omitempty"`
	IgnoreTriggers     bool                  `json:"ignore_triggers,omitempty"`
	CommentDestructive *bool                 `json:"comment_destructive,omitempty"`
	IncludeSyncSQL     *bool                 `json:"include_sync_sql,omitempty"`
	IncludeDeletes     bool                  `json:"include_deletes,omitempty"`
	DataTables         []sqlCompareDataTable `json:"data_tables,omitempty"`
}

type sqlCompareRequest struct {
	Source  sqlCompareEndpoint `json:"source"`
	Target  sqlCompareEndpoint `json:"target"`
	Scopes  []string           `json:"scopes,omitempty"`
	Options sqlCompareOptions  `json:"options,omitempty"`
}

type sqlCompareHTTPError struct {
	status     int
	code       string
	message    string
	nextAction string
}

func (e *sqlCompareHTTPError) Error() string {
	return e.code + ": " + e.message
}

// HandleSQLCompare orchestrates cross-target (and offline/air-gapped) database
// comparison across migration history, canonical schema, and distributed row diffs.
//
// Security contract:
//   - Caller must hold target authorization (UserCanUseTarget) on EVERY online target.
//   - Database credentials are resolved and materialized strictly per target; no
//     credential metadata or payload ever crosses between source and target Agents.
//   - Every Agent call runs through RunInternalToolCall under the caller's audit
//     identity with read-only DoSql actions.
func (h *GatewayHub) HandleSQLCompare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeDoopsError(w, http.StatusMethodNotAllowed, "", doopsErrorResponse{
			Error:   "method_not_allowed",
			Code:    "method_not_allowed",
			Message: "仅支持 POST 请求执行数据库对比",
		})
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	if h.client != nil && h.client.isDraining() {
		writeDoopsError(w, http.StatusServiceUnavailable, "", doopsErrorResponse{
			Error:   "gateway_draining",
			Code:    "gateway_draining",
			Message: "Gateway 正在重启中，请稍后重试数据库对比",
		})
		return
	}

	var req sqlCompareRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, sqlCompareMaxRequestBytes))
	if err := dec.Decode(&req); err != nil {
		writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "请求体不是合法的 JSON 格式，请检查参数后重试",
		})
		return
	}

	if httpErr := validateSQLCompareEndpoint("基准环境（source）", &req.Source); httpErr != nil {
		writeSQLCompareError(w, httpErr)
		return
	}
	if httpErr := validateSQLCompareEndpoint("待核对环境（target）", &req.Target); httpErr != nil {
		writeSQLCompareError(w, httpErr)
		return
	}

	wantMigrations, wantSchema, wantData, httpErr := parseSQLCompareScopes(req.Scopes, req.Options.DataTables)
	if httpErr != nil {
		writeSQLCompareError(w, httpErr)
		return
	}
	if wantData && (req.Source.isOffline() || req.Target.isOffline()) {
		writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
			Error:      "data_diff_requires_online_targets",
			Code:       "data_diff_requires_online_targets",
			Message:    "数据行级对比需要两端目标均在线，离线快照文件仅支持表结构与迁移版本对比",
			NextAction: "请移除数据对比表配置，或改为选择两个在线目标节点后再试",
		})
		return
	}

	// Fail closed: authorize BOTH online targets BEFORE touching any Agent or credential.
	for _, ep := range []struct {
		side string
		cfg  sqlCompareEndpoint
	}{
		{"基准环境", req.Source},
		{"待核对环境", req.Target},
	} {
		if ep.cfg.isOffline() {
			continue
		}
		if !h.runtimeStore.UserCanUseTarget(auth.UserID, ep.cfg.Cluster, ep.cfg.Instance) {
			writeDoopsError(w, http.StatusForbidden, "", doopsErrorResponse{
				Error:      "target_forbidden",
				Code:       "target_forbidden",
				Message:    fmt.Sprintf("当前账号无权访问%s节点 %s/%s，无法执行跨环境对比", ep.side, ep.cfg.Cluster, ep.cfg.Instance),
				NextAction: "请联系平台管理员为当前账号开通对应目标节点的访问授权",
			})
			return
		}
	}

	correlationID := "cmp_" + randomHex(8)
	baseSession := "sql-compare-" + correlationID
	ctx := r.Context()

	// Prepare isolated per-target DoSql invokers (credentials never cross targets).
	// When both sides point to the same (cluster, instance) (e.g. comparing two DBs on one node),
	// prepare sequentially so credential materialization state on that node never races.
	var srcInvoker, dstInvoker *targetDoSQLInvoker
	var srcPrepErr, dstPrepErr *sqlCompareHTTPError
	sameTarget := !req.Source.isOffline() && !req.Target.isOffline() &&
		req.Source.Cluster == req.Target.Cluster && req.Source.Instance == req.Target.Instance
	if sameTarget {
		srcInvoker, srcPrepErr = h.prepareTargetDoSQLInvoker(ctx, auth, baseSession+"-src", "基准环境", req.Source)
		if srcPrepErr == nil {
			dstInvoker, dstPrepErr = h.prepareTargetDoSQLInvoker(ctx, auth, baseSession+"-dst", "待核对环境", req.Target)
		}
	} else {
		var prepWG sync.WaitGroup
		if !req.Source.isOffline() {
			prepWG.Add(1)
			go func() {
				defer prepWG.Done()
				srcInvoker, srcPrepErr = h.prepareTargetDoSQLInvoker(ctx, auth, baseSession+"-src", "基准环境", req.Source)
			}()
		}
		if !req.Target.isOffline() {
			prepWG.Add(1)
			go func() {
				defer prepWG.Done()
				dstInvoker, dstPrepErr = h.prepareTargetDoSQLInvoker(ctx, auth, baseSession+"-dst", "待核对环境", req.Target)
			}()
		}
		prepWG.Wait()
	}
	if srcPrepErr != nil {
		writeSQLCompareError(w, srcPrepErr)
		return
	}
	if dstPrepErr != nil {
		writeSQLCompareError(w, dstPrepErr)
		return
	}

	commentDestructive := true
	if req.Options.CommentDestructive != nil {
		commentDestructive = *req.Options.CommentDestructive
	}
	includeSyncSQL := true
	if req.Options.IncludeSyncSQL != nil {
		includeSyncSQL = *req.Options.IncludeSyncSQL
	}

	var report *dosqlir.CompareReport

	if wantMigrations || wantSchema {
		var srcBundle, dstBundle *dosqlir.SchemaBundle
		var srcFetchErr, dstFetchErr *sqlCompareHTTPError
		var wg sync.WaitGroup

		wg.Add(2)
		go func() {
			defer wg.Done()
			if req.Source.isOffline() {
				srcBundle = normalizeOfflineBundle(req.Source.Bundle)
				return
			}
			srcBundle, srcFetchErr = srcInvoker.fetchSchemaBundle(ctx, req.Options.Tables)
		}()
		go func() {
			defer wg.Done()
			if req.Target.isOffline() {
				dstBundle = normalizeOfflineBundle(req.Target.Bundle)
				return
			}
			dstBundle, dstFetchErr = dstInvoker.fetchSchemaBundle(ctx, req.Options.Tables)
		}()
		wg.Wait()

		if srcFetchErr != nil {
			writeSQLCompareError(w, srcFetchErr)
			return
		}
		if dstFetchErr != nil {
			writeSQLCompareError(w, dstFetchErr)
			return
		}

		cmpOpts := dosqlir.CompareOptions{
			DiffOptions: dosqlir.DiffOptions{
				Tables:             req.Options.Tables,
				ExcludeTables:      req.Options.ExcludeTables,
				IgnoreComments:     req.Options.IgnoreComments,
				IgnoreCollation:    req.Options.IgnoreCollation,
				IgnoreViews:        req.Options.IgnoreViews,
				IgnoreTriggers:     req.Options.IgnoreTriggers,
				CommentDestructive: commentDestructive,
			},
			IncludeSyncSQL: includeSyncSQL,
		}
		compared, cmpErr := dosqlir.CompareBundles(dstBundle, srcBundle, cmpOpts)
		if cmpErr != nil {
			writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
				Error:   "sql_compare_incompatible",
				Code:    "sql_compare_incompatible",
				Message: translateSQLCompareError(cmpErr),
			})
			return
		}
		if !wantMigrations {
			compared.MigrationDiff = nil
		}
		if !wantSchema {
			compared.SchemaDiff = nil
		}
		report = compared
	} else {
		// Data-only comparison (no full catalog inspect required).
		report = &dosqlir.CompareReport{
			Source: dosqlir.BundleSource{
				Cluster:    req.Source.Cluster,
				Instance:   req.Source.Instance,
				Database:   req.Source.Database,
				Credential: req.Source.Credential,
			},
			Target: dosqlir.BundleSource{
				Cluster:    req.Target.Cluster,
				Instance:   req.Target.Instance,
				Database:   req.Target.Database,
				Credential: req.Target.Credential,
			},
		}
	}

	report.CorrelationID = correlationID

	if wantData && len(req.Options.DataTables) > 0 {
		srcReader := &remoteAgentChunkReader{invoker: srcInvoker}
		dstReader := &remoteAgentChunkReader{invoker: dstInvoker}
		for _, dt := range req.Options.DataTables {
			keys := normalizeDataTableKeys(dt)
			if strings.TrimSpace(dt.Table) == "" {
				writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
					Error:   "invalid_data_table",
					Code:    "invalid_data_table",
					Message: "数据对比配置中存在未填写表名的条目，请补充表名后重试",
				})
				return
			}
			dd, ddErr := dosqlir.CompareTableData(ctx, srcReader, dstReader, dosqlir.DataDiffOptions{
				Engine:         report.Target.Engine,
				Table:          strings.TrimSpace(dt.Table),
				KeyColumns:     keys,
				Columns:        dt.Columns,
				IgnoreColumns:  dt.IgnoreColumns,
				Where:          strings.TrimSpace(dt.Where),
				MaxDiffs:       dt.MaxDiffs,
				GenerateFix:    includeSyncSQL,
				IncludeDeletes: req.Options.IncludeDeletes,
			})
			if ddErr != nil {
				var httpErr *sqlCompareHTTPError
				if errors.As(ddErr, &httpErr) {
					writeSQLCompareError(w, httpErr)
					return
				}
				writeDoopsError(w, http.StatusBadGateway, "", doopsErrorResponse{
					Error:   "sql_datadiff_failed",
					Code:    "sql_datadiff_failed",
					Message: fmt.Sprintf("表 %s 数据对比失败：%s", strings.TrimSpace(dt.Table), translateSQLCompareError(ddErr)),
				})
				return
			}
			if report.Source.Engine == "" && dd.Engine != "" {
				report.Source.Engine = dd.Engine
			}
			if report.Target.Engine == "" && dd.Engine != "" {
				report.Target.Engine = dd.Engine
			}
			report.DataDiffs = append(report.DataDiffs, *dd)
		}
	}

	dosqlir.FinalizeCompareReport(report, includeSyncSQL, commentDestructive)
	writeJSONHTTP(w, report)
}

func validateSQLCompareEndpoint(side string, ep *sqlCompareEndpoint) *sqlCompareHTTPError {
	ep.Cluster = strings.TrimSpace(ep.Cluster)
	ep.Instance = strings.TrimSpace(ep.Instance)
	ep.Database = strings.TrimSpace(ep.Database)
	ep.Credential = strings.TrimSpace(ep.Credential)
	if ep.Bundle != nil {
		if ep.Bundle.Schema == nil {
			return &sqlCompareHTTPError{
				status:     http.StatusBadRequest,
				code:       "invalid_bundle",
				message:    fmt.Sprintf("%s上传的离线快照缺少 schema 字段，请确认文件由 doops sql --mode inspect --out 导出", side),
				nextAction: "请重新导出合法的 SchemaBundle JSON 文件后再上传",
			}
		}
		return nil
	}
	if ep.Cluster == "" || ep.Instance == "" {
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       "endpoint_required",
			message:    fmt.Sprintf("请为%s选择一个在线目标节点（cluster 与 instance），或上传一份离线快照文件", side),
			nextAction: "请在界面或参数中指定目标集群与实例，或改用 --from-file / --to-file",
		}
	}
	return nil
}

func parseSQLCompareScopes(scopes []string, dataTables []sqlCompareDataTable) (wantMig, wantSchema, wantData bool, err *sqlCompareHTTPError) {
	if len(dataTables) > sqlCompareMaxDataTables {
		return false, false, false, &sqlCompareHTTPError{
			status:  http.StatusBadRequest,
			code:    "too_many_data_tables",
			message: fmt.Sprintf("单次请求最多同时对比 %d 张配置表，当前传入 %d 张", sqlCompareMaxDataTables, len(dataTables)),
		}
	}
	if len(scopes) == 0 {
		return true, true, len(dataTables) > 0, nil
	}
	for _, raw := range scopes {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "":
		case "migrations", "migration":
			wantMig = true
		case "schema":
			wantSchema = true
		case "data":
			wantData = true
		default:
			return false, false, false, &sqlCompareHTTPError{
				status:  http.StatusBadRequest,
				code:    "invalid_scope",
				message: fmt.Sprintf("不支持的对比范围 %q（可选：migrations、schema、data）", raw),
			}
		}
	}
	if !wantMig && !wantSchema && !wantData {
		return false, false, false, &sqlCompareHTTPError{
			status:  http.StatusBadRequest,
			code:    "empty_scopes",
			message: "请至少选择一项对比范围（migrations、schema 或 data）",
		}
	}
	if wantData && len(dataTables) == 0 {
		return false, false, false, &sqlCompareHTTPError{
			status:  http.StatusBadRequest,
			code:    "data_tables_required",
			message: "已勾选数据对比（data），但尚未指定需要比对的数据表清单（options.data_tables）",
		}
	}
	return wantMig, wantSchema, wantData, nil
}

func normalizeDataTableKeys(dt sqlCompareDataTable) []string {
	var out []string
	for _, k := range dt.KeyColumns {
		for _, part := range strings.Split(k, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 && strings.TrimSpace(dt.KeyColumn) != "" {
		for _, part := range strings.Split(dt.KeyColumn, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 {
		out = []string{"id"}
	}
	return out
}

func normalizeOfflineBundle(b *dosqlir.SchemaBundle) *dosqlir.SchemaBundle {
	cp := *b
	if cp.BundleVersion == "" {
		cp.BundleVersion = dosqlir.BundleVersionV1
	}
	if cp.Schema != nil {
		if cp.Source.Engine == "" {
			cp.Source.Engine = cp.Schema.Engine
		}
		if cp.Source.Database == "" {
			cp.Source.Database = cp.Schema.Database
		}
		if cp.Source.ServerVersion == "" {
			cp.Source.ServerVersion = cp.Schema.ServerVersion
		}
	}
	if !cp.Capabilities.Tables {
		cp.Capabilities.Tables = true
	}
	return &cp
}

type targetDoSQLInvoker struct {
	hub        *GatewayHub
	auth       TokenAuth
	sessionID  string
	side       string
	endpoint   sqlCompareEndpoint
	bindings   []api.AgentCredentialBinding
	credential string
}

func (h *GatewayHub) prepareTargetDoSQLInvoker(
	ctx context.Context,
	auth TokenAuth,
	sessionID string,
	side string,
	ep sqlCompareEndpoint,
) (*targetDoSQLInvoker, *sqlCompareHTTPError) {
	if h.getAgent(ep.Cluster, ep.Instance) == nil {
		return nil, &sqlCompareHTTPError{
			status:     http.StatusServiceUnavailable,
			code:       "target_offline",
			message:    fmt.Sprintf("%s节点 %s/%s 当前不在线，无法拉取数据库元数据", side, ep.Cluster, ep.Instance),
			nextAction: "请检查该节点 Agent 连接状态，或使用 doops sql --mode inspect --out 导出离线快照后进行离线对比",
		}
	}
	authorized, err := h.resolveExplicitCredentials(
		auth, ep.Cluster, ep.Instance, "sql compare", nil, ActionAsk, "dosql", "auto", ep.Credential,
	)
	if err != nil {
		return nil, classifySQLCompareCredentialError(side, ep, err)
	}
	// Re-verify authorization immediately before materialization.
	for i := range authorized {
		item := &authorized[i]
		resolved, reErr := h.runtimeStore.AuthorizeCredentialUse(CredentialUseRequest{
			ActorID:      auth.UserID,
			CredentialID: item.Authorized.Resource.ID,
			Scope:        item.Reference.Scope,
		})
		if reErr != nil {
			return nil, classifySQLCompareCredentialError(side, ep, reErr)
		}
		item.Authorized = resolved
	}
	prep, err := h.materializeExplicitCredentialApply(ctx, auth, sessionID, authorized)
	if err != nil {
		return nil, classifySQLCompareCredentialError(side, ep, err)
	}
	if h.runtimeStore.validateUserTokenAuth(auth) != nil || !h.runtimeStore.UserCanUseTarget(auth.UserID, ep.Cluster, ep.Instance) {
		_ = h.rollbackCredentialPrepare(context.WithoutCancel(ctx), prep.completed)
		return nil, &sqlCompareHTTPError{
			status:  http.StatusForbidden,
			code:    "credential_authorization_changed",
			message: fmt.Sprintf("%s节点 %s/%s 的凭据授权状态已变更，对比已中止", side, ep.Cluster, ep.Instance),
		}
	}
	credName := ep.Credential
	if credName == "" && len(prep.Bindings) == 1 {
		credName = prep.Bindings[0].Name
	}
	return &targetDoSQLInvoker{
		hub:        h,
		auth:       auth,
		sessionID:  sessionID,
		side:       side,
		endpoint:   ep,
		bindings:   prep.Bindings,
		credential: credName,
	}, nil
}

func (inv *targetDoSQLInvoker) callDoSQL(ctx context.Context, sqlAction string, tables []string, payload json.RawMessage) (string, *sqlCompareHTTPError) {
	args := map[string]interface{}{
		"session_id":          inv.sessionID,
		"operation":           "ask",
		"skill":               "dosql",
		"credential_mode":     "auto",
		"sql_action":          sqlAction,
		"credential_bindings": inv.bindings,
	}
	if inv.endpoint.Database != "" {
		args["sql_database"] = inv.endpoint.Database
	}
	if inv.endpoint.Credential != "" {
		args["sql_credential"] = inv.endpoint.Credential
	}
	if len(tables) > 0 {
		args["sql_tables"] = tables
	}
	if len(payload) > 0 {
		args["sql_datadiff_payload"] = payload
	}
	auditCtx := contextWithInternalAuditAuth(ctx, inv.auth)
	out, err := inv.hub.RunInternalToolCall(auditCtx, inv.endpoint.Cluster, inv.endpoint.Instance, "doops_agent_prompt", args)
	if err != nil {
		return "", classifySQLCompareAgentError(inv.side, inv.endpoint, sqlAction, err)
	}
	return out, nil
}

func (inv *targetDoSQLInvoker) fetchSchemaBundle(ctx context.Context, tables []string) (*dosqlir.SchemaBundle, *sqlCompareHTTPError) {
	raw, httpErr := inv.callDoSQL(ctx, "inspect", tables, nil)
	if httpErr != nil {
		return nil, httpErr
	}
	bundle, err := dosqlir.ParseSchemaBundle([]byte(raw))
	if err != nil {
		return nil, &sqlCompareHTTPError{
			status:  http.StatusBadGateway,
			code:    "sql_inspect_parse_failed",
			message: fmt.Sprintf("%s节点 %s 返回的数据库结构数据无法解析：%s", inv.side, inv.endpoint.label(), sanitizeSecretText(err.Error())),
		}
	}
	bundle.Source.Cluster = inv.endpoint.Cluster
	bundle.Source.Instance = inv.endpoint.Instance
	if bundle.Source.Database == "" {
		bundle.Source.Database = inv.endpoint.Database
	}
	if bundle.Source.Credential == "" {
		bundle.Source.Credential = inv.credential
	}
	return bundle, nil
}

type remoteAgentChunkReader struct {
	invoker *targetDoSQLInvoker
}

func (r *remoteAgentChunkReader) Probe(ctx context.Context, req dosqlir.DataProbeRequest) (*dosqlir.DataProbeResult, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, httpErr := r.invoker.callDoSQL(ctx, "data_probe", nil, payload)
	if httpErr != nil {
		return nil, httpErr
	}
	var res dosqlir.DataProbeResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, fmt.Errorf("解析 %s 数据探测结果失败: %w", r.invoker.endpoint.label(), err)
	}
	return &res, nil
}

func (r *remoteAgentChunkReader) ChunkChecksums(ctx context.Context, req dosqlir.DataChunkChecksumsRequest) ([]dosqlir.ChunkChecksum, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, httpErr := r.invoker.callDoSQL(ctx, "data_chunk_checksums", nil, payload)
	if httpErr != nil {
		return nil, httpErr
	}
	var res []dosqlir.ChunkChecksum
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, fmt.Errorf("解析 %s 分片校验和失败: %w", r.invoker.endpoint.label(), err)
	}
	return res, nil
}

func (r *remoteAgentChunkReader) KeyDigests(ctx context.Context, req dosqlir.DataKeyDigestsRequest) ([]dosqlir.KeyDigest, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, httpErr := r.invoker.callDoSQL(ctx, "data_key_digests", nil, payload)
	if httpErr != nil {
		return nil, httpErr
	}
	var res []dosqlir.KeyDigest
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, fmt.Errorf("解析 %s 主键摘要失败: %w", r.invoker.endpoint.label(), err)
	}
	return res, nil
}

func (r *remoteAgentChunkReader) FetchRowsByKeys(ctx context.Context, req dosqlir.DataFetchRowsRequest) ([]dosqlir.KeyedRow, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, httpErr := r.invoker.callDoSQL(ctx, "data_rows_by_keys", nil, payload)
	if httpErr != nil {
		return nil, httpErr
	}
	var res []dosqlir.KeyedRow
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, fmt.Errorf("解析 %s 差异行明细失败: %w", r.invoker.endpoint.label(), err)
	}
	return res, nil
}

func classifySQLCompareCredentialError(side string, ep sqlCompareEndpoint, err error) *sqlCompareHTTPError {
	cat := credentialErrorCategory(err)
	switch {
	case errors.Is(err, ErrCredentialForbidden):
		return &sqlCompareHTTPError{
			status:  http.StatusForbidden,
			code:    cat,
			message: fmt.Sprintf("无权使用%s节点 %s 的数据库凭据", side, ep.label()),
		}
	case errors.Is(err, ErrDoSQLDatabaseBindingMissing):
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       cat,
			message:    fmt.Sprintf("%s节点 %s 尚未绑定已发布的数据库凭据", side, ep.label()),
			nextAction: "请先在凭据管理中为该节点绑定并发布（promote）数据库凭据后再试",
		}
	case errors.Is(err, ErrDoSQLCredentialNotBound):
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       cat,
			message:    fmt.Sprintf("%s节点 %s 未找到名为 %q 的数据库凭据绑定", side, ep.label(), ep.Credential),
			nextAction: "请检查凭据名称是否正确，或留空自动使用该节点已绑定的数据库凭据",
		}
	case errors.Is(err, ErrCredentialVersionNotFound):
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       cat,
			message:    fmt.Sprintf("%s节点 %s 的数据库凭据尚未完成验证和发布（promote）", side, ep.label()),
			nextAction: "请先完成该数据库凭据的校验与发布后再执行对比",
		}
	case errors.Is(err, ErrCredentialAmbiguous):
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       cat,
			message:    fmt.Sprintf("%s节点 %s 存在多个同名数据库凭据，无法自动区分", side, ep.label()),
			nextAction: "请明确指定要使用的凭据 ID 或数据库名",
		}
	default:
		return &sqlCompareHTTPError{
			status:  http.StatusBadGateway,
			code:    cat,
			message: fmt.Sprintf("%s节点 %s 准备数据库凭据失败（%s）", side, ep.label(), cat),
		}
	}
}

func classifySQLCompareAgentError(side string, ep sqlCompareEndpoint, sqlAction string, err error) *sqlCompareHTTPError {
	raw := sanitizeSecretText(err.Error())
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "target offline"):
		return &sqlCompareHTTPError{
			status:     http.StatusServiceUnavailable,
			code:       "target_offline",
			message:    fmt.Sprintf("%s节点 %s 在对比过程中断开连接", side, ep.label()),
			nextAction: "请等待节点重新上线后重试，或导出离线快照进行对比",
		}
	case strings.Contains(lower, "dosql_action_unsupported") && strings.HasPrefix(sqlAction, "data_"):
		return &sqlCompareHTTPError{
			status:     http.StatusBadGateway,
			code:       "agent_datadiff_unsupported",
			message:    fmt.Sprintf("%s节点 %s 的 Agent 版本较旧，暂不支持跨环境行级数据对比", side, ep.label()),
			nextAction: "请将该节点 Agent 升级至 v0.3.85 或更高版本（表结构与迁移版本对比仍可正常使用）",
		}
	case strings.Contains(lower, "dosql_database_ambiguous") || strings.Contains(lower, "specify --database"):
		return &sqlCompareHTTPError{
			status:     http.StatusBadRequest,
			code:       "database_ambiguous",
			message:    fmt.Sprintf("%s节点 %s 绑定了多个数据库，请明确指定要对比的数据库名", side, ep.label()),
			nextAction: "请在对比参数中填写该节点的数据库名（database）或凭据名（credential）",
		}
	case strings.Contains(lower, "dosql_connect_failed"):
		return &sqlCompareHTTPError{
			status:     http.StatusBadGateway,
			code:       "dosql_connect_failed",
			message:    fmt.Sprintf("%s节点 %s 连接数据库失败：%s", side, ep.label(), raw),
			nextAction: "请检查目标数据库的连通性、库名和凭据配置",
		}
	default:
		return &sqlCompareHTTPError{
			status:  http.StatusBadGateway,
			code:    "sql_compare_agent_error",
			message: fmt.Sprintf("%s节点 %s 执行数据库检查失败：%s", side, ep.label(), raw),
		}
	}
}

func translateSQLCompareError(err error) string {
	raw := sanitizeSecretText(err.Error())
	if strings.Contains(raw, "dosql_compare_engine_mismatch") {
		return "两个环境的数据库引擎类型不同，无法直接对比（" + raw + "）"
	}
	return raw
}

func writeSQLCompareError(w http.ResponseWriter, e *sqlCompareHTTPError) {
	writeDoopsError(w, e.status, "", doopsErrorResponse{
		Error:      e.code,
		Code:       e.code,
		Message:    e.message,
		NextAction: e.nextAction,
	})
}

func firstNonEmptyCompare(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
