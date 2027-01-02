package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/dosql-engine/internal/cred"
	"github.com/user/doops/dosql-engine/internal/dialect"
	"github.com/user/doops/dosql-engine/internal/driver"
	"github.com/user/doops/dosql-engine/internal/policy"
)

// Exit codes with deterministic meaning across CLI, MCP, and Monitor Runner.
const (
	ExitOK           = 0
	ExitPolicyOrArg  = 2
	ExitCredError    = 3
	ExitConnectError = 4
	ExitExecError    = 5
)

// Request captures one invocation of dosql-engine.
type Request struct {
	Mode             string
	HardReadOnly     bool // Set by scripts/dosql-read (--readonly); cannot be overridden.
	EngineOverride   string
	DatabaseOverride string
	CredEnvKey       string
	SQL              string
	FilePath         string
	DirPath          string
	Keywords         []string
	DryRun           bool
	AllowDestructive bool
	AllowUnsafeDML   bool
	MaxRows          int
	WarnMs           int
	TimeoutSec       int
}

// Outcome pairs a JSON-serializable payload with a deterministic process exit code.
type Outcome struct {
	Payload  any
	ExitCode int
}

var createTableRe = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:[A-Za-z0-9_"` + "`" + `]+\.)?["` + "`" + `]?([A-Za-z0-9_]+)["` + "`" + `]?`)

// Run executes the requested DoSql operation with full policy, path, and secret guards.
func Run(ctx context.Context, req Request) Outcome {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "query"
	}
	if req.MaxRows <= 0 {
		req.MaxRows = 200
	}
	if req.MaxRows > 2000 {
		req.MaxRows = 2000
	}
	if req.WarnMs <= 0 {
		req.WarnMs = 500
	}
	if req.TimeoutSec <= 0 {
		req.TimeoutSec = 60
	}
	if req.TimeoutSec < 5 {
		req.TimeoutSec = 5
	}
	if req.TimeoutSec > 180 {
		req.TimeoutSec = 180
	}

	if mode == "self-check" {
		return Outcome{
			ExitCode: ExitOK,
			Payload: map[string]any{
				"ok":      true,
				"mode":    "self-check",
				"engines": []string{"mysql", "postgres", "mongodb"},
				"drivers": []string{"go-sql-driver/mysql", "jackc/pgx/v5", "mongo-driver/v2"},
			},
		}
	}

	// HardReadOnly physically blocks write modes even if arguments ask for them.
	if req.HardReadOnly {
		switch mode {
		case "execute":
			return fail(ExitPolicyOrArg, "readonly_entrypoint_violation: write mode 'execute' is forbidden via dosql-read")
		case "migrate":
			if !req.DryRun {
				return fail(ExitPolicyOrArg, "readonly_entrypoint_violation: write mode 'migrate' without --dry-run is forbidden via dosql-read")
			}
		case "migrate_apply":
			return fail(ExitPolicyOrArg, "readonly_entrypoint_violation: write mode 'migrate_apply' is forbidden via dosql-read")
		}
	}

	// Normalize aliases from MCP / CLI.
	switch mode {
	case "inspect_health":
		mode = "inspect"
	case "migrate_plan", "status":
		mode = "migrate"
		req.DryRun = true
	case "migrate_apply":
		mode = "migrate"
		req.DryRun = false
	}

	timeout := time.Duration(req.TimeoutSec) * time.Second
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch mode {
	case "inspect":
		return runInspect(opCtx, req, timeout)
	case "explore":
		return runExplore(opCtx, req, timeout)
	case "query":
		return runQuery(opCtx, req, timeout)
	case "execute":
		return runExecute(opCtx, req, timeout)
	case "schema_diff":
		return runSchemaDiff(opCtx, req, timeout)
	case "migrate":
		return runMigrate(opCtx, req, timeout)
	default:
		return fail(ExitPolicyOrArg, fmt.Sprintf("unsupported_mode: %s", mode))
	}
}

func fail(code int, msg string) Outcome {
	return Outcome{
		ExitCode: code,
		Payload: map[string]any{
			"ok":    false,
			"error": msg,
		},
	}
}

func loadAndOpen(ctx context.Context, req Request, readOnly bool, timeout time.Duration) (*cred.Target, string, driver.Engine, *Outcome) {
	target, err := cred.LoadFromEnv(req.CredEnvKey, req.EngineOverride)
	if err != nil {
		o := fail(ExitCredError, err.Error())
		return nil, "", nil, &o
	}
	effectiveDB, err := target.ResolveEffectiveDatabase(req.DatabaseOverride, readOnly)
	if err != nil {
		o := fail(ExitPolicyOrArg, err.Error())
		return target, "", nil, &o
	}
	eng, err := driver.Open(ctx, target, effectiveDB, timeout)
	if err != nil {
		secrets := target.SecretValues()
		o := fail(ExitConnectError, "connect_failed: "+cred.Redact(err.Error(), secrets))
		return target, effectiveDB, nil, &o
	}
	return target, effectiveDB, eng, nil
}

func runInspect(ctx context.Context, req Request, timeout time.Duration) Outcome {
	nowISO := time.Now().UTC().Format(time.RFC3339)
	targetID := map[string]any{
		"cluster":  nilIfEmpty(os.Getenv("DOOPS_TARGET_CLUSTER")),
		"instance": nilIfEmpty(os.Getenv("DOOPS_TARGET_INSTANCE")),
	}

	target, err := cred.LoadFromEnv(req.CredEnvKey, req.EngineOverride)
	if err != nil {
		if errors.Is(err, cred.ErrMissingCredential) {
			metrics, series := buildInspectMetricsAndSeries(0, 0, 0, 0, req.WarnMs)
			return Outcome{
				ExitCode: ExitOK,
				Payload: map[string]any{
					"ok":           true,
					"target":       targetID,
					"status":       "pass",
					"summary":      "DoSql 巡检未绑定 DB_CREDENTIAL（覆盖缺口）",
					"collected_at": nowISO,
					"metrics":      metrics,
					"series":       series,
					"checks": []map[string]any{{
						"id":           "dosql.credential_bound",
						"name":         "数据库凭据绑定",
						"category":     "config",
						"status":       "info",
						"signal_class": "coverage_gap",
						"value":        "未绑定",
						"detail":       "未传入 DOOPS_CRED_FILE_* 数据库凭据，跳过在线库探活；请在巡检参数中绑定 DB_CREDENTIAL。",
					}},
					"findings":  []any{},
					"resources": []any{},
					"coverage_gaps": []map[string]any{{
						"module": "dosql-connectivity",
						"reason": "未传入 DOOPS_CRED_FILE_* 数据库凭据",
						"impact": "未执行在线数据库连通性与延迟体检",
					}},
				},
			}
		}
		return fail(ExitCredError, err.Error())
	}

	effectiveDB, err := target.ResolveEffectiveDatabase(req.DatabaseOverride, true)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}
	secrets := target.SecretValues()
	start := time.Now()
	eng, err := driver.Open(ctx, target, effectiveDB, timeout)
	if err != nil {
		latencyMs := time.Since(start).Milliseconds()
		detail := truncateText(cred.Redact(err.Error(), secrets), 400)
		metrics, series := buildInspectMetricsAndSeries(1, 1, latencyMs, 1, req.WarnMs)
		return Outcome{
			ExitCode: ExitConnectError,
			Payload: map[string]any{
				"ok":           false,
				"target":       targetID,
				"status":       "critical",
				"summary":      fmt.Sprintf("%s (%s:%d) 连通失败", target.Engine, target.Host, target.Port),
				"collected_at": nowISO,
				"metrics":      metrics,
				"series":       series,
				"checks": []map[string]any{{
					"id":           "dosql.connectivity",
					"name":         "数据库连通性",
					"category":     "availability",
					"status":       "critical",
					"signal_class": "incident",
					"value":        "失败",
					"detail":       detail,
				}},
				"findings": []map[string]any{{
					"id":             "DOSQL-CONN-001",
					"severity":       "critical",
					"signal_class":   "incident",
					"root_cause":     "db-connect-failed",
					"title":          fmt.Sprintf("%s (%s:%d) 连通失败", target.Engine, target.Host, target.Port),
					"asset":          fmt.Sprintf("%s:%d/%s", target.Host, target.Port, firstNonEmpty(effectiveDB, "default")),
					"evidence":       detail,
					"recommendation": "核查目标数据库服务存活、网络策略、端口及受管凭据有效性。",
					"priority":       "P1",
				}},
				"resources": []map[string]any{{
					"name":       firstNonEmpty(effectiveDB, target.SourceEnv, "default"),
					"engine":     target.Engine,
					"host":       fmt.Sprintf("%s:%d", target.Host, target.Port),
					"version":    "-",
					"latency_ms": latencyMs,
					"status":     "critical",
				}},
				"coverage_gaps": []any{},
			},
		}
	}
	defer eng.Close()

	ping, err := eng.Ping(ctx)
	if err != nil {
		latencyMs := time.Since(start).Milliseconds()
		detail := truncateText(cred.Redact(err.Error(), secrets), 400)
		metrics, series := buildInspectMetricsAndSeries(1, 1, latencyMs, 1, req.WarnMs)
		return Outcome{
			ExitCode: ExitConnectError,
			Payload: map[string]any{
				"ok":           false,
				"target":       targetID,
				"status":       "critical",
				"summary":      fmt.Sprintf("%s (%s:%d) 探活失败", target.Engine, target.Host, target.Port),
				"collected_at": nowISO,
				"metrics":      metrics,
				"series":       series,
				"checks": []map[string]any{{
					"id":           "dosql.connectivity",
					"name":         "数据库连通性",
					"category":     "availability",
					"status":       "critical",
					"signal_class": "incident",
					"value":        "探活失败",
					"detail":       detail,
				}},
				"findings":      []any{},
				"resources":     []any{},
				"coverage_gaps": []any{},
			},
		}
	}

	latencyMs := ping.LatencyMs
	overall := "pass"
	riskTotal := 0
	findings := []map[string]any{}
	latStatus := "pass"
	if latencyMs >= 2000 {
		overall = "critical"
		latStatus = "critical"
		riskTotal = 1
	} else if latencyMs >= int64(req.WarnMs) {
		overall = "warning"
		latStatus = "warning"
		riskTotal = 1
	}
	if riskTotal > 0 {
		findings = append(findings, map[string]any{
			"id":             "DOSQL-LAT-001",
			"severity":       latStatus,
			"signal_class":   "incident",
			"root_cause":     "db-high-latency",
			"title":          fmt.Sprintf("%s 响应延迟偏高 (%dms)", target.Engine, latencyMs),
			"asset":          fmt.Sprintf("%s:%d/%s", target.Host, target.Port, firstNonEmpty(ping.CurrentDB, effectiveDB, "default")),
			"evidence":       fmt.Sprintf("probe_latency_ms=%d threshold_ms=%d", latencyMs, req.WarnMs),
			"recommendation": "排查慢查询、连接池水位、网络链路或实例负载。",
			"priority":       "P2",
		})
	}
	metrics, series := buildInspectMetricsAndSeries(1, 0, latencyMs, riskTotal, req.WarnMs)
	versionShort := truncateText(ping.Version, 120)
	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":           true,
			"target":       targetID,
			"status":       overall,
			"summary":      fmt.Sprintf("%s (%s:%d/%s) 健康检查%s，延迟 %dms", target.Engine, target.Host, target.Port, firstNonEmpty(ping.CurrentDB, effectiveDB, "default"), statusCN(overall), latencyMs),
			"collected_at": nowISO,
			"metrics":      metrics,
			"series":       series,
			"checks": []map[string]any{
				{
					"id":           "dosql.connectivity",
					"name":         "数据库连通性",
					"category":     "availability",
					"status":       "pass",
					"signal_class": "baseline",
					"value":        fmt.Sprintf("%s (%dms)", versionShort, latencyMs),
					"detail":       fmt.Sprintf("engine=%s host=%s:%d db=%s active_connections=%d", target.Engine, target.Host, target.Port, firstNonEmpty(ping.CurrentDB, effectiveDB, "default"), ping.ActiveConn),
				},
				{
					"id":           "dosql.latency",
					"name":         "查询响应延迟",
					"category":     "performance",
					"status":       latStatus,
					"signal_class": "baseline",
					"value":        fmt.Sprintf("%dms", latencyMs),
					"detail":       fmt.Sprintf("warn_threshold=%dms", req.WarnMs),
				},
			},
			"findings": findings,
			"resources": []map[string]any{{
				"name":       firstNonEmpty(ping.CurrentDB, effectiveDB, target.SourceEnv, "default"),
				"engine":     target.Engine,
				"host":       fmt.Sprintf("%s:%d", target.Host, target.Port),
				"version":    versionShort,
				"latency_ms": latencyMs,
				"status":     overall,
			}},
			"coverage_gaps": []any{},
		},
	}
}

func buildInspectMetricsAndSeries(checkedTotal, connectFailed int, latencyMs int64, riskTotal, warnMs int) ([]map[string]any, []map[string]any) {
	riskStatus := "pass"
	if riskTotal >= 3 {
		riskStatus = "critical"
	} else if riskTotal >= 1 {
		riskStatus = "warning"
	}
	latStatus := "pass"
	if latencyMs >= 2000 {
		latStatus = "critical"
	} else if latencyMs >= int64(warnMs) {
		latStatus = "warning"
	}
	connStatus := "pass"
	if connectFailed >= 1 {
		connStatus = "critical"
	}

	metrics := []map[string]any{
		{"key": "db_risk_total", "label": "风险项合计", "value": riskTotal, "unit": "项", "status": riskStatus},
		{"key": "db_checked_total", "label": "核验库实例", "value": checkedTotal, "unit": "个", "status": "pass"},
		{"key": "db_latency_max_ms", "label": "最高响应延迟", "value": latencyMs, "unit": "ms", "status": latStatus},
		{"key": "db_connect_failed", "label": "连通失败数", "value": connectFailed, "unit": "个", "status": connStatus},
	}
	series := []map[string]any{
		{"key": "db_risk_total", "value": float64(riskTotal), "unit": "项"},
		{"key": "db_checked_total", "value": float64(checkedTotal), "unit": "个"},
		{"key": "db_latency_max_ms", "value": float64(latencyMs), "unit": "ms"},
		{"key": "db_connect_failed", "value": float64(connectFailed), "unit": "个"},
	}
	return metrics, series
}

func runExplore(ctx context.Context, req Request, timeout time.Duration) Outcome {
	target, _, eng, failOut := loadAndOpen(ctx, req, true, timeout)
	if failOut != nil {
		return *failOut
	}
	defer eng.Close()

	res, err := eng.Explore(ctx, driver.ExploreOptions{
		Keywords: req.Keywords,
		MaxItems: req.MaxRows,
	})
	if err != nil {
		return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
	}
	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":                 true,
			"mode":               "explore",
			"engine":             res.Engine,
			"database":           res.Database,
			"read_only_enforced": res.ReadOnlyEnforced,
			"databases":          res.Databases,
			"tables":             res.Tables,
			"total_tables":       res.TotalTables,
			"truncated":          res.Truncated,
			"duration_ms":        res.DurationMs,
		},
	}
}

func runQuery(ctx context.Context, req Request, timeout time.Duration) Outcome {
	sqlText, err := resolveSQLInput(req.SQL, req.FilePath)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	target, effectiveDB, eng, failOut := loadAndOpen(ctx, req, true, timeout)
	if failOut != nil {
		return *failOut
	}
	defer eng.Close()

	if target.Engine == "mongodb" {
		cmd, err := policy.ParseAndValidateMongo(sqlText, policy.Options{Engine: "mongodb", ReadOnly: true})
		if err != nil {
			return fail(ExitPolicyOrArg, err.Error())
		}
		me, ok := eng.(driver.MongoExecutor)
		if !ok {
			return fail(ExitExecError, "mongodb_executor_unavailable")
		}
		start := time.Now()
		data, err := me.RunMongo(ctx, cmd, req.MaxRows)
		if err != nil {
			return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
		}
		return Outcome{
			ExitCode: ExitOK,
			Payload: map[string]any{
				"ok":                 true,
				"mode":               "query",
				"engine":             "mongodb",
				"database":           effectiveDB,
				"read_only_enforced": true,
				"duration_ms":        time.Since(start).Milliseconds(),
				"result":             data,
			},
		}
	}

	stmts, err := policy.ValidateSQL(sqlText, policy.Options{
		Engine:   target.Engine,
		ReadOnly: true,
	})
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	res, err := eng.Query(ctx, stmts[0].Raw, req.MaxRows)
	if err != nil {
		return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
	}
	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":                 true,
			"mode":               "query",
			"engine":             res.Engine,
			"database":           res.Database,
			"read_only_enforced": res.ReadOnlyEnforced,
			"duration_ms":        res.DurationMs,
			"columns":            res.Columns,
			"rows":               res.Rows,
			"row_count":          res.RowCount,
			"truncated":          res.Truncated,
		},
	}
}

func runExecute(ctx context.Context, req Request, timeout time.Duration) Outcome {
	sqlText, err := resolveSQLInput(req.SQL, req.FilePath)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	target, err := cred.LoadFromEnv(req.CredEnvKey, req.EngineOverride)
	if err != nil {
		return fail(ExitCredError, err.Error())
	}
	effectiveDB, err := target.ResolveEffectiveDatabase(req.DatabaseOverride, false)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	if target.Engine == "mongodb" {
		cmd, err := policy.ParseAndValidateMongo(sqlText, policy.Options{
			Engine:           "mongodb",
			ReadOnly:         false,
			AllowDestructive: req.AllowDestructive,
			AllowUnsafeDML:   req.AllowUnsafeDML,
		})
		if err != nil {
			return fail(ExitPolicyOrArg, err.Error())
		}
		if req.DryRun {
			return Outcome{
				ExitCode: ExitOK,
				Payload: map[string]any{
					"ok":       true,
					"mode":     "execute",
					"dry_run":  true,
					"engine":   "mongodb",
					"database": effectiveDB,
					"op":       cmd.Op,
				},
			}
		}
		eng, err := driver.Open(ctx, target, effectiveDB, timeout)
		if err != nil {
			return fail(ExitConnectError, "connect_failed: "+cred.Redact(err.Error(), target.SecretValues()))
		}
		defer eng.Close()
		start := time.Now()
		data, err := eng.(driver.MongoExecutor).RunMongo(ctx, cmd, req.MaxRows)
		if err != nil {
			return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
		}
		return Outcome{
			ExitCode: ExitOK,
			Payload: map[string]any{
				"ok":          true,
				"mode":        "execute",
				"dry_run":     false,
				"engine":      "mongodb",
				"database":    effectiveDB,
				"duration_ms": time.Since(start).Milliseconds(),
				"result":      data,
			},
		}
	}

	stmts, err := policy.ValidateSQL(sqlText, policy.Options{
		Engine:           target.Engine,
		ReadOnly:         false,
		AllowDestructive: req.AllowDestructive,
		AllowUnsafeDML:   req.AllowUnsafeDML,
	})
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}
	if req.DryRun {
		return Outcome{
			ExitCode: ExitOK,
			Payload: map[string]any{
				"ok":         true,
				"mode":       "execute",
				"dry_run":    true,
				"engine":     target.Engine,
				"database":   effectiveDB,
				"statements": len(stmts),
			},
		}
	}

	eng, err := driver.Open(ctx, target, effectiveDB, timeout)
	if err != nil {
		return fail(ExitConnectError, "connect_failed: "+cred.Redact(err.Error(), target.SecretValues()))
	}
	defer eng.Close()

	rawStmts := make([]string, len(stmts))
	for i, s := range stmts {
		rawStmts[i] = s.Raw
	}
	res, err := eng.Execute(ctx, rawStmts)
	if err != nil {
		return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
	}
	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":                  true,
			"mode":                "execute",
			"dry_run":             false,
			"engine":              res.Engine,
			"database":            res.Database,
			"statements":          res.StatementsCount,
			"total_rows_affected": res.TotalRowsAffected,
			"duration_ms":         res.DurationMs,
			"results":             res.Results,
		},
	}
}

func runSchemaDiff(ctx context.Context, req Request, timeout time.Duration) Outcome {
	filePath, err := ResolveConfinedPath(req.FilePath, false)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return fail(ExitPolicyOrArg, "read_schema_file_failed: "+err.Error())
	}
	declaredSet := map[string]bool{}
	for _, m := range createTableRe.FindAllStringSubmatch(string(raw), -1) {
		declaredSet[strings.ToLower(m[1])] = true
	}

	target, effectiveDB, eng, failOut := loadAndOpen(ctx, req, true, timeout)
	if failOut != nil {
		return *failOut
	}
	defer eng.Close()

	liveTables, err := eng.ListTables(ctx)
	if err != nil {
		return fail(ExitExecError, cred.Redact(err.Error(), target.SecretValues()))
	}
	liveSet := map[string]bool{}
	for _, t := range liveTables {
		liveSet[strings.ToLower(t)] = true
	}

	var missingInLive, extraInLive, matched []string
	for t := range declaredSet {
		if liveSet[t] {
			matched = append(matched, t)
		} else {
			missingInLive = append(missingInLive, t)
		}
	}
	for t := range liveSet {
		if !declaredSet[t] {
			extraInLive = append(extraInLive, t)
		}
	}
	sort.Strings(matched)
	sort.Strings(missingInLive)
	sort.Strings(extraInLive)

	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":              true,
			"mode":            "schema_diff",
			"engine":          target.Engine,
			"database":        effectiveDB,
			"matched":         matched,
			"missing_in_live": missingInLive,
			"extra_in_live":   extraInLive,
		},
	}
}

type migrationFile struct {
	Version    string
	Path       string
	SHA256     string
	Statements []dialect.Statement
}

func loadMigrationFiles(dirPath, engine string, allowDestructive, allowUnsafeDML bool) ([]migrationFile, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	out := make([]migrationFile, 0, len(names))
	for _, name := range names {
		full := filepath.Join(dirPath, name)
		data, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		stmts, err := policy.ValidateSQL(string(data), policy.Options{
			Engine:           engine,
			ReadOnly:         false,
			AllowDestructive: allowDestructive,
			AllowUnsafeDML:   allowUnsafeDML,
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, migrationFile{
			Version:    name,
			Path:       full,
			SHA256:     hex.EncodeToString(sum[:]),
			Statements: stmts,
		})
	}
	return out, nil
}

func runMigrate(ctx context.Context, req Request, timeout time.Duration) Outcome {
	dirPath, err := ResolveConfinedPath(req.DirPath, true)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	// For dry-run / plan, credential is optional: validate local files and, if
	// a credential IS present, inspect ledger strictly read-only (SQL-08 zero DDL).
	target, credErr := cred.LoadFromEnv(req.CredEnvKey, req.EngineOverride)
	engineName := cred.NormalizeEngine(req.EngineOverride)
	if target != nil {
		engineName = target.Engine
	}
	if engineName == "auto" || engineName == "" {
		engineName = "mysql"
	}

	files, err := loadMigrationFiles(dirPath, engineName, req.AllowDestructive, req.AllowUnsafeDML)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}

	plan := make([]map[string]any, 0, len(files))
	for _, f := range files {
		plan = append(plan, map[string]any{
			"version":    f.Version,
			"sha256":     f.SHA256,
			"statements": len(f.Statements),
		})
	}

	if req.DryRun {
		resp := map[string]any{
			"ok":            true,
			"mode":          "migrate",
			"dry_run":       true,
			"engine":        engineName,
			"ledger_exists": false,
			"plan":          plan,
		}
		if credErr == nil && target != nil {
			effectiveDB, dbErr := target.ResolveEffectiveDatabase(req.DatabaseOverride, true)
			if dbErr == nil {
				resp["database"] = effectiveDB
				if eng, openErr := driver.Open(ctx, target, effectiveDB, timeout); openErr == nil {
					defer eng.Close()
					exists, applied, lErr := eng.LedgerState(ctx)
					if lErr == nil {
						resp["ledger_exists"] = exists
						var pending, alreadyApplied []string
						for _, f := range files {
							if recorded, ok := applied[f.Version]; ok {
								if recorded != f.SHA256 {
									return fail(ExitPolicyOrArg, fmt.Sprintf("checksum_mismatch: %s recorded=%s local=%s", f.Version, recorded, f.SHA256))
								}
								alreadyApplied = append(alreadyApplied, f.Version)
							} else {
								pending = append(pending, f.Version)
							}
						}
						resp["applied"] = alreadyApplied
						resp["pending"] = pending
					}
				}
			}
		}
		return Outcome{ExitCode: ExitOK, Payload: resp}
	}

	// Write path: credential + explicit target database required.
	if credErr != nil {
		return fail(ExitCredError, credErr.Error())
	}
	effectiveDB, err := target.ResolveEffectiveDatabase(req.DatabaseOverride, false)
	if err != nil {
		return fail(ExitPolicyOrArg, err.Error())
	}
	eng, err := driver.Open(ctx, target, effectiveDB, timeout)
	if err != nil {
		return fail(ExitConnectError, "connect_failed: "+cred.Redact(err.Error(), target.SecretValues()))
	}
	defer eng.Close()

	_, appliedMap, err := eng.LedgerState(ctx)
	if err != nil {
		return fail(ExitExecError, "read_ledger_failed: "+cred.Redact(err.Error(), target.SecretValues()))
	}

	appliedNow := make([]map[string]any, 0)
	skipped := make([]string, 0)
	for _, f := range files {
		if recorded, ok := appliedMap[f.Version]; ok {
			if recorded != f.SHA256 {
				return Outcome{
					ExitCode: ExitPolicyOrArg,
					Payload: map[string]any{
						"ok":      false,
						"mode":    "migrate",
						"error":   fmt.Sprintf("checksum_mismatch: %s recorded=%s local=%s", f.Version, recorded, f.SHA256),
						"applied": appliedNow,
						"skipped": skipped,
					},
				}
			}
			skipped = append(skipped, f.Version)
			continue
		}
		rawStmts := make([]string, len(f.Statements))
		for i, s := range f.Statements {
			rawStmts[i] = s.Raw
		}
		durMs, err := eng.ApplyMigration(ctx, f.Version, f.SHA256, rawStmts)
		if err != nil {
			return Outcome{
				ExitCode: ExitExecError,
				Payload: map[string]any{
					"ok":      false,
					"mode":    "migrate",
					"error":   fmt.Sprintf("migration_failed at %s: %s", f.Version, cred.Redact(err.Error(), target.SecretValues())),
					"applied": appliedNow,
					"skipped": skipped,
				},
			}
		}
		appliedNow = append(appliedNow, map[string]any{
			"version":     f.Version,
			"sha256":      f.SHA256,
			"duration_ms": durMs,
		})
	}
	return Outcome{
		ExitCode: ExitOK,
		Payload: map[string]any{
			"ok":       true,
			"mode":     "migrate",
			"dry_run":  false,
			"engine":   target.Engine,
			"database": effectiveDB,
			"applied":  appliedNow,
			"skipped":  skipped,
		},
	}
}

func resolveSQLInput(inlineSQL, filePath string) (string, error) {
	if strings.TrimSpace(inlineSQL) != "" {
		return inlineSQL, nil
	}
	if strings.TrimSpace(filePath) != "" {
		confined, err := ResolveConfinedPath(filePath, false)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(confined)
		if err != nil {
			return "", fmt.Errorf("read_sql_file_failed: %w", err)
		}
		return string(data), nil
	}
	return "", errors.New("policy_denied: either --sql or --file is required")
}

// ResolveConfinedPath confines file/dir inputs to the allowed workspace root
// (DOSQL_WORKSPACE_ROOT / DOOPS_WORKSPACE_ROOT / cwd) and blocks symlink escapes.
func ResolveConfinedPath(raw string, expectDir bool) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" || strings.ContainsRune(val, 0) {
		return "", errors.New("invalid_path: path must be non-empty")
	}
	cleaned := filepath.Clean(val)
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if seg == ".." {
			return "", errors.New("path_outside_workspace: '..' segments are forbidden")
		}
	}
	rootRaw := firstNonEmpty(os.Getenv("DOSQL_WORKSPACE_ROOT"), os.Getenv("DOOPS_WORKSPACE_ROOT"))
	if rootRaw == "" {
		var err error
		rootRaw, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve_workspace_root: %w", err)
		}
	}
	root, err := filepath.EvalSymlinks(rootRaw)
	if err != nil {
		return "", fmt.Errorf("resolve_workspace_root: %w", err)
	}
	candidate := val
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("path_not_found: %s", val)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("path_outside_workspace: path escapes allowed workspace root")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if expectDir && !info.IsDir() {
		return "", fmt.Errorf("invalid_path: expected directory %s", val)
	}
	if !expectDir && !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid_path: expected regular file %s", val)
	}
	return resolved, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func nilIfEmpty(v string) any {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return nil
}

func truncateText(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func statusCN(s string) string {
	switch s {
	case "pass":
		return "通过"
	case "warning":
		return "告警"
	default:
		return "异常"
	}
}
