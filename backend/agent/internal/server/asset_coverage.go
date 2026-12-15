package server

import (
	"bytes"

	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type coverageVersion struct {
	ID       string `json:"id"`
	FrozenAt string `json:"frozen_at"`
}
type coverageMetric struct {
	Total     int      `json:"total"`
	Covered   int      `json:"covered"`
	Shortfall int      `json:"shortfall"`
	Percent   *float64 `json:"percent"`
	Passed    *bool    `json:"passed"`
}
type coverageLine struct {
	coverageAsset
	Covered bool `json:"covered"`
}
type coverageSummary struct {
	ClusterID string                     `json:"cluster_id,omitempty"`
	Scope     string                     `json:"scope"`
	State     string                     `json:"state"`
	Baseline  *coverageVersion           `json:"baseline"`
	Metrics   map[string]*coverageMetric `json:"metrics"`
	Accepted  *bool                      `json:"accepted"`
}

// assetCoveragePlatformBaselinesSQL lists the platform baseline catalogue with
// the newest freeze first. asset_coverage_baselines carries only id, frozen_at,
// frozen_by and snapshot (gateway_mysql_schema.sql:549-554), so it has no
// insertion-order column: SQLite's implicit rowid stood in for "newest first"
// until INT-35, and MySQL rejected that statement with Error 1054. Dropping the
// ORDER BY instead would let either engine return rows arbitrarily and drift the
// default selection, so the order is frozen_at with the primary key as the
// tie-break, exactly like the cluster-scoped branch below. formatTime writes
// frozen_at as RFC3339Nano, so freezes in the same second still compare by their
// fractional part, and equal timestamps order deterministically by id; with
// SQLite BINARY and MySQL utf8mb4_0900_bin the two engines agree on that total
// order -- TestAssetCoverageBaselineOrderAcrossEngines runs this exact statement
// on both.
const assetCoveragePlatformBaselinesSQL = `SELECT id,frozen_at FROM asset_coverage_baselines ORDER BY frozen_at DESC, id DESC`

type coverageMachineState struct {
	AssetID  string `json:"asset_id"`
	Name     string `json:"name"`
	Active   bool   `json:"active"`
	Revision int64  `json:"revision"`
}
type coverageReport struct {
	coverageSummary
	Register         *coverageRegister      `json:"register,omitempty"`
	RegisterRevision int64                  `json:"register_revision,omitempty"`
	Document         string                 `json:"document_ref,omitempty"`
	Lifecycle        []coverageMachineState `json:"machine_lifecycle,omitempty"`
	Baselines        []coverageVersion      `json:"baselines"`
	Rows             []coverageLine         `json:"rows"`
}
type coverageRequest struct {
	ClusterID        *string           `json:"cluster_id,omitempty"`
	Register         *coverageRegister `json:"register,omitempty"`
	MachineID        string            `json:"machine_id"`
	Active           *bool             `json:"active"`
	ExpectedRevision *int64            `json:"expected_revision"`
	Action           string            `json:"action"`
	BaselineID       string            `json:"baseline_id"`
	VerifiedHosts    []coverageHost    `json:"verified_hosts"`
}

func coverageQuery(r *http.Request) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	bad := machineBadRequest("invalid_coverage_query", "不支持的对账参数、取值或重复参数")
	if err != nil || r.Method == http.MethodPost && len(q) > 0 {
		return nil, bad
	}
	for k, values := range q {
		if len(values) != 1 {
			return nil, bad
		}
		v := values[0]
		switch k {
		case "summary":
			if len(q) > 1 && !(len(q) == 2 && q.Has("cluster_id")) || v != "1" {
				return nil, bad
			}
		case "cluster_id":
			if !inventoryKeyPattern.MatchString(v) || !inventoryMetadata(v) {
				return nil, bad
			}
		case "baseline_id":
			if !safeMachineID(v) {
				return nil, bad
			}
		case "kind":
			if !slices.Contains([]string{"all", "machines", "systems"}, v) {
				return nil, bad
			}
		case "status":
			if !slices.Contains([]string{"all", "gap", "covered"}, v) {
				return nil, bad
			}
		case "format":
			if v != "csv" && v != "json" {
				return nil, bad
			}
		default:
			return nil, bad
		}
	}
	return q, nil
}

type assetCoverageStore interface {
	RunCoverageTransaction(r *http.Request, auth TokenAuth, q url.Values, req coverageRequest, audit int64, parseErr error) (coverageReport, error)
}

func resolveAssetCoverageStore(h *GatewayHub) assetCoverageStore {
	rt := hubRuntimeStore(h)
	if cs, ok := rt.(assetCoverageStore); ok {
		return cs
	}

	return nil
}

func (h *GatewayHub) HandleAssetCoverage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeDoopsError(w, 405, "", doopsErrorResponse{Code: "method_not_allowed", Error: "method_not_allowed", Message: "仅支持 GET 和 POST"})
		return
	}
	q, parseErr := coverageQuery(r)
	var req coverageRequest
	if r.Method == http.MethodPost && parseErr == nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, inventoryJSONBytes))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			parseErr = machineBadRequest("invalid_coverage_request", "盘点请求格式无效")
		} else {
			switch req.Action {
			case "freeze":
				if req.Register != nil || !safeMachineID(req.BaselineID) || req.BaselineID == "live" || req.MachineID != "" || req.Active != nil || req.ClusterID == nil && req.ExpectedRevision != nil {
					parseErr = machineBadRequest("invalid_coverage_freeze", "冻结请求需要唯一基线编号")
				}
			case "save_register":
				if req.Register == nil || req.MachineID != "" || req.BaselineID != "" || req.Active != nil || req.ExpectedRevision != nil || req.VerifiedHosts != nil {
					parseErr = machineBadRequest("invalid_register", "底册请求不完整")
				}
			case "set_machine_active":
				if req.ClusterID != nil || req.Register != nil || !safeMachineID(req.MachineID) || req.Active == nil || req.ExpectedRevision == nil || *req.ExpectedRevision < 1 || req.BaselineID != "" || req.VerifiedHosts != nil {
					parseErr = machineBadRequest("invalid_machine_lifecycle", "请提供机器编号、在役状态和当前版本")
				}
			default:
				parseErr = machineBadRequest("invalid_coverage_request", "未知盘点动作")
			}
		}
	}
	if req.ClusterID != nil && (!inventoryKeyPattern.MatchString(*req.ClusterID) || !inventoryMetadata(*req.ClusterID)) {
		parseErr = machineBadRequest("invalid_cluster_id", "集群编号无效")
	}
	store := resolveAssetCoverageStore(h)
	if store == nil {
		writeStoreUnsupported(w, "asset_coverage_backend_unsupported")
		return
	}
	var audit int64
	if r.Method == http.MethodPost || q.Get("format") == "csv" {
		if h.targetStore == nil {
			writeStoreUnsupported(w, "asset_coverage_backend_unsupported")
			return
		}
		action := "export"
		if r.Method == http.MethodPost {
			action = "request"
			if req.Action == "freeze" || req.Action == "set_machine_active" || req.Action == "save_register" {
				action = req.Action
			}
		}
		audit, err = h.targetStore.StartAudit(AuditEvent{Session: "asset-coverage", Action: GatewayAction("inventory:coverage:" + action)}.withAuth(auth))
	}
	writeCoverageErr := func(txErr error) {
		problem := machineInventoryProblem{503, "coverage_unavailable", "覆盖率服务不可用，请检查数据库迁移和审计"}
		var known machineInventoryProblem
		if errors.As(txErr, &known) {
			problem = known
		}
		if audit != 0 && h.targetStore != nil {
			status := "error"
			if problem.status == 403 {
				status = "forbidden"
			}
			if h.targetStore.FinishAudit(audit, AuditFinish{Status: status, Error: problem.code}) != nil {
				problem = machineInventoryProblem{503, "audit_unavailable", "审计不可用"}
			}
		}
		writeDoopsError(w, problem.status, "", doopsErrorResponse{Code: problem.code, Error: problem.code, Message: problem.message})
	}
	if err != nil {
		writeCoverageErr(err)
		return
	}
	if r.Method == http.MethodPost {
		postReport, txErr := store.RunCoverageTransaction(r, auth, nil, req, audit, parseErr)
		if txErr != nil {
			writeCoverageErr(txErr)
			return
		}
		writeJSONHTTP(w, postReport)
		return
	}
	getReport, txErr := store.RunCoverageTransaction(r, auth, q, coverageRequest{}, audit, parseErr)
	if txErr != nil {
		writeCoverageErr(txErr)
		return
	}
	if q.Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", `attachment; filename="asset-coverage.csv"`)
		_, _ = w.Write(coverageCSV(getReport))
		return
	}
	if q.Has("summary") {
		writeJSONHTTP(w, getReport.coverageSummary)
		return
	}
	writeJSONHTTP(w, getReport)
}

// Newest freeze first; assetCoveragePlatformBaselinesSQL documents why the
// order is the freeze time plus the primary key instead of insertion order.

func (report *coverageReport) calculate(assets []coverageAsset, access coverageAccess, q url.Values) {
	kind, status := q.Get("kind"), q.Get("status")
	for _, asset := range assets {
		row, visible := access.visible(asset)
		if !visible || report.ClusterID != "" && len(row.Memberships) == 0 {
			continue
		}
		m := report.Metrics[row.Kind]
		m.Total++
		covered := slices.ContainsFunc(row.Evidence, func(e coverageEvidence) bool { return e.Verified })
		if covered {
			m.Covered++
		}
		if !q.Has("summary") && (kind == "" || kind == "all" || kind == row.Kind) && !(status == "gap" && covered || status == "covered" && !covered) {
			report.Rows = append(report.Rows, coverageLine{row, covered})
		}
	}
	passed := true
	for _, m := range report.Metrics {
		if m.Total == 0 {
			continue
		}
		m.Shortfall = max(0, (4*m.Total+4)/5-m.Covered)
		percent := math.Round(1000*float64(m.Covered)/float64(m.Total)) / 10
		ok := m.Shortfall == 0
		m.Percent = &percent
		m.Passed = &ok
		passed = passed && ok
	}
	if access.admin && report.State == "frozen" && report.Metrics["machines"].Total > 0 && report.Metrics["systems"].Total > 0 {
		report.Accepted = &passed
	}
}
func coverageCSV(report coverageReport) []byte {
	var buf bytes.Buffer
	buf.WriteString("\uFEFF")
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	header := []string{"scope", "baseline_id", "frozen_at", "kind", "asset_id", "name", "covered", "evidence"}
	if report.ClusterID != "" {
		header = append(header, "cluster_id", "document_ref", "register_revision")
	}
	header = append(header, "memberships")
	_ = w.Write(header)
	id, at := "live", ""
	if report.Baseline != nil {
		id, at = report.Baseline.ID, report.Baseline.FrozenAt
	}
	for _, row := range report.Rows {
		e, _ := json.Marshal(row.Evidence)
		fields := []string{report.Scope, id, at, row.Kind, row.AssetID, row.Name, fmt.Sprint(row.Covered), string(e)}
		if report.ClusterID != "" {
			doc := report.Document
			if len(row.Memberships) > 0 {
				doc = row.Memberships[0].Document
			}
			fields = append(fields, report.ClusterID, doc, fmt.Sprint(report.RegisterRevision))
		}
		memberships := row.Memberships
		if memberships == nil {
			memberships = []coverageMembership{}
		}
		data, _ := json.Marshal(memberships)
		fields = append(fields, string(data))
		for i, v := range fields {
			if strings.ContainsAny(firstCoverageRune(v), "=+@-") || strings.HasPrefix(v, "\t") || strings.HasPrefix(v, "\r") {
				fields[i] = "'" + v
			}
		}
		_ = w.Write(fields)
	}
	w.Flush()
	return buf.Bytes()
}
func firstCoverageRune(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return s[:1]
}
