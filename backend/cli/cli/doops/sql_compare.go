package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/user/doops/dosqlir"
	"gopkg.in/yaml.v3"
)

type cliExitCodeError struct {
	code int
	err  error
}

func (e *cliExitCodeError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *cliExitCodeError) Unwrap() error {
	return e.err
}

func (e *cliExitCodeError) ExitCode() int {
	if e.code <= 0 {
		return 1
	}
	return e.code
}

type cliSQLCompareEndpoint struct {
	Cluster    string                `json:"cluster,omitempty"`
	Instance   string                `json:"instance,omitempty"`
	Database   string                `json:"database,omitempty"`
	Credential string                `json:"credential,omitempty"`
	Bundle     *dosqlir.SchemaBundle `json:"bundle,omitempty"`
}

type cliSQLCompareDataTable struct {
	Table         string   `json:"table"`
	KeyColumns    []string `json:"key_columns,omitempty"`
	Columns       []string `json:"columns,omitempty"`
	IgnoreColumns []string `json:"ignore_columns,omitempty"`
	Where         string   `json:"where,omitempty"`
	MaxDiffs      int      `json:"max_diffs,omitempty"`
}

type cliSQLCompareOptions struct {
	Tables             []string                 `json:"tables,omitempty"`
	ExcludeTables      []string                 `json:"exclude_tables,omitempty"`
	IgnoreComments     bool                     `json:"ignore_comments,omitempty"`
	IgnoreCollation    bool                     `json:"ignore_collation,omitempty"`
	CommentDestructive *bool                    `json:"comment_destructive,omitempty"`
	IncludeSyncSQL     *bool                    `json:"include_sync_sql,omitempty"`
	IncludeDeletes     bool                     `json:"include_deletes,omitempty"`
	DataTables         []cliSQLCompareDataTable `json:"data_tables,omitempty"`
}

type cliSQLCompareRequest struct {
	Source  cliSQLCompareEndpoint `json:"source"`
	Target  cliSQLCompareEndpoint `json:"target"`
	Scopes  []string              `json:"scopes,omitempty"`
	Options cliSQLCompareOptions  `json:"options,omitempty"`
}

type cliSQLCompareParams struct {
	Mode               sqlMode
	FromTarget         string
	FromDB             string
	FromCredential     string
	FromFile           string
	ToTarget           string
	ToDB               string
	ToCredential       string
	ToFile             string
	Tables             string
	ExcludeTables      string
	IgnoreComments     bool
	IgnoreCollation    bool
	CommentDestructive bool
	IncludeDeletes     bool
	GenerateFix        bool
	DataManifest       string
	SingleTable        string
	KeyColumn          string
	Columns            string
	IgnoreColumns      string
	Where              string
	OutSQL             string
	FailOnDrift        bool
}

func runSQLInspectExport(target, database, credential, tablesCSV, outPath, sessionName string, servers []Server, configErr error, ss *SessionStore, verbose bool) error {
	if configErr != nil {
		return configErr
	}
	srv := findServer(servers, target)
	if srv == nil {
		return errTargetNotFound(servers, target)
	}
	arguments := map[string]interface{}{"sql_action": "inspect"}
	if strings.TrimSpace(database) != "" {
		arguments["sql_database"] = strings.TrimSpace(database)
	}
	if strings.TrimSpace(credential) != "" {
		arguments["sql_credential"] = strings.TrimSpace(credential)
	}
	if tbls := splitCSVTrimmed(tablesCSV); len(tbls) > 0 {
		arguments["sql_tables"] = tbls
	}
	captured, err := runSkillPromptCapture("dosql", "ask", target, sessionName, "DoSql inspect export", "auto", arguments, servers, configErr, ss, verbose)
	if err != nil {
		return err
	}
	bundle, err := dosqlir.ParseSchemaBundle([]byte(captured))
	if err != nil {
		return fmt.Errorf("解析 inspect 输出失败: %w", err)
	}
	bundle.Source.Cluster = srv.Cluster
	bundle.Source.Instance = srv.Instance
	if bundle.Source.Database == "" {
		bundle.Source.Database = strings.TrimSpace(database)
	}
	if bundle.Source.Credential == "" {
		bundle.Source.Credential = strings.TrimSpace(credential)
	}
	encoded, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return fmt.Errorf("编码 SchemaBundle 失败: %w", err)
	}
	if err := writeCLIFileAtomic0600(outPath, append(encoded, '\n')); err != nil {
		return err
	}
	structHash := ""
	tableCount := 0
	if bundle.Schema != nil {
		structHash = bundle.Schema.StructuralHash
		if structHash == "" {
			structHash = bundle.Schema.SchemaHash
		}
		tableCount = bundle.Schema.TableCount
	}
	fmt.Printf("dosql_inspect_bundle=ok file=%s engine=%s database=%s tables=%d structural_hash=%s\n",
		outPath, bundle.Source.Engine, bundle.Source.Database, tableCount, structHash)
	return nil
}

func runSQLCrossCompare(p cliSQLCompareParams, servers []Server, configErr error) error {
	fromFile := strings.TrimSpace(p.FromFile)
	toFile := strings.TrimSpace(p.ToFile)
	fromTarget := strings.TrimSpace(p.FromTarget)
	toTarget := strings.TrimSpace(p.ToTarget)

	if fromFile == "" && fromTarget == "" {
		return fmt.Errorf("跨环境对比需要指定 --from-target <基准目标> 或 --from-file <基准快照文件>")
	}
	if toFile == "" && toTarget == "" {
		return fmt.Errorf("跨环境对比需要指定 --to-target <待核对目标>（或 --target）或 --to-file <待核对快照文件>")
	}
	if fromFile != "" && fromTarget != "" {
		return fmt.Errorf("--from-target 与 --from-file 不能同时指定")
	}
	if toFile != "" && toTarget != "" {
		return fmt.Errorf("--to-target 与 --to-file 不能同时指定")
	}

	dataTables, manifestMeta, err := resolveCompareDataTables(p)
	if err != nil {
		return err
	}
	if manifestMeta != nil {
		if len(manifestMeta.ExcludeTables) > 0 {
			existing := splitCSVTrimmed(p.ExcludeTables)
			existing = append(existing, manifestMeta.ExcludeTables...)
			p.ExcludeTables = strings.Join(existing, ",")
		}
		if manifestMeta.IgnoreComments {
			p.IgnoreComments = true
		}
		if manifestMeta.IgnoreCollation {
			p.IgnoreCollation = true
		}
	}
	if p.Mode == sqlModeDataDiff && len(dataTables) == 0 {
		return fmt.Errorf("跨目标 --mode datadiff 需要 --table <表名> 或 --data-manifest <sync-manifest.yaml>")
	}

	var report *dosqlir.CompareReport

	// Case 1: Pure offline file-to-file diff (zero Gateway / network dependency!).
	if fromFile != "" && toFile != "" {
		if p.Mode == sqlModeDataDiff || len(dataTables) > 0 {
			return fmt.Errorf("离线快照文件对比仅支持表结构与迁移版本，不支持行级数据对比（请移除 --data-manifest 或改用在线目标）")
		}
		srcBundle, err := readSchemaBundleFile(fromFile)
		if err != nil {
			return fmt.Errorf("读取基准快照 --from-file 失败: %w", err)
		}
		dstBundle, err := readSchemaBundleFile(toFile)
		if err != nil {
			return fmt.Errorf("读取待核对快照 --to-file 失败: %w", err)
		}
		report, err = dosqlir.CompareBundles(dstBundle, srcBundle, dosqlir.CompareOptions{
			DiffOptions: dosqlir.DiffOptions{
				Tables:             splitCSVTrimmed(p.Tables),
				ExcludeTables:      splitCSVTrimmed(p.ExcludeTables),
				IgnoreComments:     p.IgnoreComments,
				IgnoreCollation:    p.IgnoreCollation,
				CommentDestructive: p.CommentDestructive,
			},
			IncludeSyncSQL: true,
		})
		if err != nil {
			return err
		}
	} else {
		// Case 2: Online cross-target OR mixed (one offline bundle + one online target) via Gateway POST /v1/sql/compare.
		if configErr != nil {
			return configErr
		}
		var req cliSQLCompareRequest
		var gatewayURL string
		var authServer *Server

		if fromFile != "" {
			b, err := readSchemaBundleFile(fromFile)
			if err != nil {
				return fmt.Errorf("读取基准快照 --from-file 失败: %w", err)
			}
			req.Source = cliSQLCompareEndpoint{Bundle: b}
		} else {
			srv := findServer(servers, fromTarget)
			if srv == nil {
				return errTargetNotFound(servers, fromTarget)
			}
			req.Source = cliSQLCompareEndpoint{
				Cluster:    srv.Cluster,
				Instance:   srv.Instance,
				Database:   strings.TrimSpace(p.FromDB),
				Credential: strings.TrimSpace(p.FromCredential),
			}
			gatewayURL = srv.Gateway
			authServer = srv
		}

		if toFile != "" {
			b, err := readSchemaBundleFile(toFile)
			if err != nil {
				return fmt.Errorf("读取待核对快照 --to-file 失败: %w", err)
			}
			req.Target = cliSQLCompareEndpoint{Bundle: b}
		} else {
			srv := findServer(servers, toTarget)
			if srv == nil {
				return errTargetNotFound(servers, toTarget)
			}
			if gatewayURL != "" && gatewayAuthKey(gatewayURL) != gatewayAuthKey(srv.Gateway) {
				return fmt.Errorf("--from-target (%s) 与 --to-target (%s) 属于不同 Gateway；请先在一侧运行 doops sql --mode inspect --out snapshot.json 导出快照，再用 --from-file 进行跨 Gateway 对比", fromTarget, toTarget)
			}
			req.Target = cliSQLCompareEndpoint{
				Cluster:    srv.Cluster,
				Instance:   srv.Instance,
				Database:   strings.TrimSpace(p.ToDB),
				Credential: strings.TrimSpace(p.ToCredential),
			}
			if gatewayURL == "" {
				gatewayURL = srv.Gateway
				authServer = srv
			}
		}

		commentDestructive := p.CommentDestructive
		includeSyncSQL := true
		if p.Mode == sqlModeDataDiff {
			req.Scopes = []string{"data"}
			includeSyncSQL = p.GenerateFix || strings.TrimSpace(p.OutSQL) != ""
		} else {
			req.Scopes = []string{"migrations", "schema"}
			if len(dataTables) > 0 {
				req.Scopes = append(req.Scopes, "data")
			}
		}
		req.Options = cliSQLCompareOptions{
			Tables:             splitCSVTrimmed(p.Tables),
			ExcludeTables:      splitCSVTrimmed(p.ExcludeTables),
			IgnoreComments:     p.IgnoreComments,
			IgnoreCollation:    p.IgnoreCollation,
			CommentDestructive: &commentDestructive,
			IncludeSyncSQL:     &includeSyncSQL,
			IncludeDeletes:     p.IncludeDeletes,
			DataTables:         dataTables,
		}

		token, err := ResolveToken(*authServer)
		if err != nil {
			return err
		}
		body, err := json.Marshal(req)
		if err != nil {
			return fmt.Errorf("编码对比请求失败: %w", err)
		}
		raw, err := gatewayAdminRequest("POST", gatewayURL, token, "/v1/sql/compare", nil, body)
		if err != nil {
			return err
		}
		var decoded dosqlir.CompareReport
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return fmt.Errorf("解析 Gateway 对比报告失败: %w", err)
		}
		report = &decoded
	}

	if outSQL := strings.TrimSpace(p.OutSQL); outSQL != "" {
		content := report.SyncSQL
		if strings.TrimSpace(content) == "" {
			content = "-- No schema or data synchronization statements required.\n"
		}
		if err := writeCLIFileAtomic0600(outSQL, []byte(content)); err != nil {
			return fmt.Errorf("写入 --out-sql 失败: %w", err)
		}
	}

	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))

	if p.FailOnDrift && report.Verdict != "identical" {
		return &cliExitCodeError{
			code: 2,
			err:  fmt.Errorf("检测到数据库漂移（verdict=%s）：%s", report.Verdict, report.Summary),
		}
	}
	return nil
}

func resolveCompareDataTables(p cliSQLCompareParams) ([]cliSQLCompareDataTable, *dosqlir.SyncManifest, error) {
	var out []cliSQLCompareDataTable
	var parsedManifest *dosqlir.SyncManifest
	if manifestPath := strings.TrimSpace(p.DataManifest); manifestPath != "" {
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			return nil, nil, fmt.Errorf("读取 --data-manifest 失败: %w", err)
		}
		var manifest dosqlir.SyncManifest
		if err := yaml.Unmarshal(data, &manifest); err != nil {
			return nil, nil, fmt.Errorf("解析 --data-manifest YAML 失败: %w", err)
		}
		parsedManifest = &manifest
		for _, t := range manifest.DataTables {
			name := strings.TrimSpace(t.Table)
			if name == "" {
				continue
			}
			keys := t.KeyColumns
			if len(keys) == 0 {
				keys = []string{"id"}
			}
			out = append(out, cliSQLCompareDataTable{
				Table:         name,
				KeyColumns:    keys,
				Columns:       t.Columns,
				IgnoreColumns: t.IgnoreColumns,
				Where:         strings.TrimSpace(t.Where),
			})
		}
	}
	if tbl := strings.TrimSpace(p.SingleTable); tbl != "" && p.Mode == sqlModeDataDiff {
		keys := splitCSVTrimmed(p.KeyColumn)
		if len(keys) == 0 {
			keys = []string{"id"}
		}
		out = append(out, cliSQLCompareDataTable{
			Table:         tbl,
			KeyColumns:    keys,
			Columns:       splitCSVTrimmed(p.Columns),
			IgnoreColumns: splitCSVTrimmed(p.IgnoreColumns),
			Where:         strings.TrimSpace(p.Where),
		})
	}
	return out, parsedManifest, nil
}

func readSchemaBundleFile(path string) (*dosqlir.SchemaBundle, error) {
	data, err := os.ReadFile(strings.TrimSpace(path))
	if err != nil {
		return nil, err
	}
	return dosqlir.ParseSchemaBundle(data)
}

func splitCSVTrimmed(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func writeCLIFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".doops-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func firstNonEmptyCLI(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
