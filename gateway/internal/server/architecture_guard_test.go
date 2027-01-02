package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Architecture convergence guardrails defined in
// backend/docs/design/ARCHITECTURE_CONVERGENCE_RFC.md §4.
// These tests fail closed on unplanned MongoDB collection sprawl, retired
// SQLite/GatewayStore reintroduction, new domain-specific extractors in the
// metric engine, orphaned builtin Skill dirs, or unbounded growth of the
// GatewayHub / MongoGatewayStore God Objects.

func TestArchitectureSchemaTableBudget(t *testing.T) {
	for _, retired := range []string{
		filepath.Join("testdata", "gateway-sqlite-schema.sql"),
		"gateway_sqlite_asset_schema.sql",
		"gateway_sqlite_asset_monitor_upgrade.sql",
		"gateway_store_schema.go",
		"audit_indexes.sql",
		"audit_indexes.go",
		"credential_store_scan.go",
		"monitor_snapshot_store.go",
		filepath.Join("..", "..", "..", "backend", "scripts", "gateway-sqlite-snapshot.py"),
	} {
		if _, err := os.Stat(retired); !os.IsNotExist(err) {
			t.Fatalf("retired SQLite artifact %s must not exist in MongoDB-only Gateway", retired)
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read server dir: %v", err)
	}
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if strings.HasSuffix(name, ".sql") || strings.Contains(name, "sqlite") {
			t.Fatalf("retired SQL/SQLite artifact %s must not exist in internal/server", entry.Name())
		}
		if strings.HasPrefix(name, "gateway_mongo_") || strings.HasPrefix(name, "gateway_store_") || name == "gateway.go" || name == "tunnel_hub.go" || name == "tunnel_hub_test.go" {
			t.Fatalf("legacy storage-prefixed or inverted filename %s must not reappear in internal/server", entry.Name())
		}
	}

	// Frozen 11-collection canonical MongoDB aggregate inventory per
	// backend/docs/design/ARCHITECTURE_CONVERGENCE_RFC.md. Adding a new
	// collection is rejected unless explicitly approved in the RFC.
	canonicalCollections := map[string]bool{
		"assets":       true,
		"audit_events": true,
		"credentials":  true,
		"executions":   true,
		"observations": true,
		"outbox":       true,
		"runs":         true,
		"skills":       true,
		"system_state": true,
		"targets":      true,
		"users":        true,
	}
	if len(gatewayMongoAggregateCollections) != len(canonicalCollections) {
		t.Fatalf("gatewayMongoAggregateCollections has %d entries, want frozen %d", len(gatewayMongoAggregateCollections), len(canonicalCollections))
	}
	for name := range gatewayMongoAggregateCollections {
		if !canonicalCollections[name] {
			t.Errorf("unapproved MongoDB aggregate collection %q in gatewayMongoAggregateCollections", name)
		}
	}
	for name := range canonicalCollections {
		if _, ok := gatewayMongoAggregateCollections[name]; !ok {
			t.Errorf("expected canonical MongoDB collection %q missing from gatewayMongoAggregateCollections", name)
		}
	}

	// Oversized (>16 MiB) monitor run artifacts shard into run_item_artifacts.
	allowedCollectionCalls := map[string]bool{"run_item_artifacts": true}
	for name := range canonicalCollections {
		allowedCollectionCalls[name] = true
	}

	files := parseProductionSources(t)
	usedCollections := map[string]bool{}
	for _, src := range files {
		ast.Inspect(src.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Collection" {
				return true
			}
			if name, ok := stringLiteralValue(call.Args[0]); ok {
				usedCollections[name] = true
				if !allowedCollectionCalls[name] {
					t.Errorf("%s references unapproved MongoDB collection %q; freeze collection sprawl per ARCHITECTURE_CONVERGENCE_RFC.md", src.name, name)
				}
			}
			return true
		})
	}
	if len(usedCollections) == 0 {
		t.Fatal("AST scan found zero .Collection(...) calls in server production files; check is vacuous")
	}
}

// TestArchitectureControlPlaneNoRawSQL guarantees that the MongoDB-only Gateway
// control plane does not retain or reintroduce hand-written SQL statements,
// SQL WHERE placeholder fragments, SQLite/MySQL clauses, or database/sql row
// scanners anywhere in production server code.
func TestArchitectureControlPlaneNoRawSQL(t *testing.T) {
	rawSQLPattern := regexp.MustCompile(`(?is)\b(?:SELECT\s+.+?\s+FROM|INSERT\s+INTO|UPDATE\s+[A-Za-z_][A-Za-z0-9_]*\s+SET|DELETE\s+FROM|CREATE\s+TABLE|INDEXED\s+BY)\b|\bjson_extract\s*\(|\b[a-z_][a-z0-9_]*\s*=\s*\?\s+AND\b`)
	files := parseProductionSources(t)
	scanned := 0
	for _, src := range files {
		scanned++
		ast.Inspect(src.file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				if val, ok := stringLiteralValue(node); ok && rawSQLPattern.MatchString(val) {
					pos := src.fset.Position(node.Pos())
					t.Errorf("%s:%d contains raw SQL literal in MongoDB-only control plane: %q", src.name, pos.Line, truncateForGuard(val, 96))
				}
			case *ast.ValueSpec:
				for i, ident := range node.Names {
					if ident.Name == "_" && i < len(node.Values) {
						if sel, ok := node.Values[i].(*ast.SelectorExpr); ok {
							if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "sql" {
								pos := src.fset.Position(node.Pos())
								t.Errorf("%s:%d keeps dummy database/sql anchor var _ = sql.%s", src.name, pos.Line, sel.Sel.Name)
							}
						}
					}
				}
			case *ast.SelectorExpr:
				if pkg, ok := node.X.(*ast.Ident); ok && pkg.Name == "sql" && node.Sel.Name != "ErrNoRows" {
					pos := src.fset.Position(node.Pos())
					t.Errorf("%s:%d uses database/sql symbol sql.%s (only sql.ErrNoRows sentinel is allowed in control plane)", src.name, pos.Line, node.Sel.Name)
				}
			case *ast.InterfaceType:
				if node.Methods == nil {
					return true
				}
				for _, field := range node.Methods.List {
					for _, name := range field.Names {
						if name.Name == "Scan" {
							pos := src.fset.Position(field.Pos())
							t.Errorf("%s:%d defines SQL row scanner interface method Scan(...)", src.name, pos.Line)
						}
					}
				}
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("AST scan found zero control-plane production files; check is vacuous")
	}
}

func truncateForGuard(s string, max int) string {
	compact := strings.Join(strings.Fields(s), " ")
	if len(compact) <= max {
		return compact
	}
	return compact[:max] + "..."
}

func TestArchitectureMetricEngineNoNewDomainExtractors(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "monitor_metric_store.go", nil, 0)
	if err != nil {
		t.Fatalf("parse monitor_metric_store.go: %v", err)
	}

	allowedFields := map[string]bool{
		"Series": true,
	}

	var fnDecl *ast.FuncDecl
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == "deriveArtifactSeriesPoints" {
			fnDecl = f
			break
		}
	}
	if fnDecl == nil || fnDecl.Body == nil {
		t.Fatal("deriveArtifactSeriesPoints function not found in monitor_metric_store.go")
	}

	var parsedStruct *ast.StructType
	ast.Inspect(fnDecl.Body, func(n ast.Node) bool {
		if parsedStruct != nil {
			return false
		}
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for _, name := range vs.Names {
			if name.Name == "parsed" {
				if st, ok := vs.Type.(*ast.StructType); ok {
					parsedStruct = st
					return false
				}
			}
		}
		return true
	})
	if parsedStruct == nil || parsedStruct.Fields == nil {
		t.Fatal("var parsed struct not found inside deriveArtifactSeriesPoints")
	}

	for _, field := range parsedStruct.Fields.List {
		for _, name := range field.Names {
			if !allowedFields[name.Name] {
				t.Errorf("deriveArtifactSeriesPoints added unapproved domain-specific field %q; new Skills must emit generic series[] instead per ARCHITECTURE_CONVERGENCE_RFC.md", name.Name)
			}
		}
	}
}

func TestArchitectureBuiltinSkillPackagesIntegrity(t *testing.T) {
	diskRoot := builtinSkillDiskPath()
	diskEntries, err := os.ReadDir(diskRoot)
	if err != nil {
		t.Fatalf("read disk %s: %v", diskRoot, err)
	}
	diskSlugs := map[string]bool{}
	for _, entry := range diskEntries {
		name := entry.Name()
		if strings.HasPrefix(name, "_") {
			continue
		}
		if !entry.IsDir() {
			t.Errorf("unexpected non-directory entry %q in %s", name, diskRoot)
			continue
		}
		diskSlugs[name] = true
		pkgDir := filepath.Join(diskRoot, name)
		hasFiles := false
		_ = filepath.WalkDir(pkgDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() {
				hasFiles = true
			}
			return nil
		})
		if !hasFiles {
			t.Errorf("empty orphan skill directory %s; remove it", pkgDir)
		}
		if _, err := os.Stat(filepath.Join(pkgDir, "SKILL.md")); err != nil {
			t.Errorf("builtin skill directory %s missing SKILL.md: %v", pkgDir, err)
		}
		if _, err := os.Stat(filepath.Join(pkgDir, "plugin.yaml")); err != nil {
			t.Errorf("builtin skill directory %s missing plugin.yaml: %v", pkgDir, err)
		}
	}

	discovered := make(map[string]bool, len(builtinSystemSkills))
	for _, spec := range builtinSystemSkills {
		discovered[spec.Slug] = true
		if !diskSlugs[spec.Slug] {
			t.Errorf("discovered builtin skill %q not present on disk", spec.Slug)
		}
		md, files, err := loadBuiltinSkillPackage(spec)
		if err != nil {
			t.Errorf("loadBuiltinSkillPackage(%s): %v", spec.Slug, err)
			continue
		}
		if _, err := parseBuiltinSkillPackageMetadata(spec.Slug, md, files); err != nil {
			t.Errorf("parseBuiltinSkillPackageMetadata(%s): %v", spec.Slug, err)
		}
	}
	for slug := range diskSlugs {
		if !discovered[slug] {
			t.Errorf("disk skill directory %q missing from builtinSystemSkills discovery list", slug)
		}
	}
}

func TestArchitectureGodObjectMethodCeiling(t *testing.T) {
	// Ceilings only shrink. Tightened in batch 2 after retiring native collectors
	// and Tier C runtime CSV login writers (-19 God Object methods total).
	const (
		maxGatewayHubMethods        = 235
		maxGatewayStoreMethods      = 0 // Retired SQLite GatewayStore must never return.
		maxMongoGatewayStoreMethods = 342
		maxGatewayMethods           = 55
	)

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read server dir: %v", err)
	}
	fset := token.NewFileSet()
	hubCount := 0
	storeCount := 0
	mongoStoreCount := 0
	gatewayCount := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			recvType := receiverBaseTypeName(fn.Recv.List[0].Type)
			switch recvType {
			case "GatewayHub":
				hubCount++
			case "GatewayStore":
				storeCount++
			case "MongoGatewayStore":
				mongoStoreCount++
			case "Gateway":
				gatewayCount++
			}
		}
	}

	if hubCount > maxGatewayHubMethods {
		t.Errorf("GatewayHub method count %d exceeds frozen ceiling %d; decompose new capabilities into dedicated modules per ARCHITECTURE_CONVERGENCE_RFC.md", hubCount, maxGatewayHubMethods)
	}
	if storeCount > maxGatewayStoreMethods {
		t.Errorf("GatewayStore method count %d exceeds frozen ceiling %d; decompose new persistence into dedicated modules per ARCHITECTURE_CONVERGENCE_RFC.md", storeCount, maxGatewayStoreMethods)
	}
	if mongoStoreCount > maxMongoGatewayStoreMethods {
		t.Errorf("MongoGatewayStore method count %d exceeds frozen ceiling %d; decompose new persistence into dedicated modules per ARCHITECTURE_CONVERGENCE_RFC.md", mongoStoreCount, maxMongoGatewayStoreMethods)
	}
	if gatewayCount > maxGatewayMethods {
		t.Errorf("Gateway (Agent runtime) method count %d exceeds frozen ceiling %d; put new tool handlers behind Skill/Plugin boundaries per ARCHITECTURE_CONVERGENCE_RFC.md", gatewayCount, maxGatewayMethods)
	}
}

func receiverBaseTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// TestArchitectureGatewayHubSQLStoreBoundary enforces single-engine MongoDB
// convergence across Gateway control-plane code: no production file in
// internal/server may reintroduce GatewayStore, import SQL drivers, or
// touch *sql.DB/*sql.Tx/*sql.Rows/*sql.Row.
func TestArchitectureGatewayHubSQLStoreBoundary(t *testing.T) {
	files := parseProductionSources(t)
	for _, src := range files {
		for _, imp := range src.file.Imports {
			pkgPath := strings.Trim(imp.Path.Value, `"`)
			for _, bannedPkg := range []string{"modernc.org/sqlite", "github.com/go-sql-driver/mysql", "github.com/jackc/pgx", "github.com/microsoft/go-mssqldb", "github.com/user/doops/dosqlir"} {
				if strings.HasPrefix(pkgPath, bannedPkg) {
					t.Errorf("%s imports retired SQL package %s in non-test server code", src.name, pkgPath)
				}
			}
		}
		ast.Inspect(src.file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.TypeSpec:
				if node.Name.Name == "GatewayStore" {
					t.Errorf("%s redeclares retired SQLite type GatewayStore", src.name)
				}
			case *ast.SelectorExpr:
				if id, ok := node.X.(*ast.Ident); ok && id.Name == "sql" {
					switch node.Sel.Name {
					case "DB", "Tx", "Rows", "Row", "Result":
						t.Errorf("%s uses sql.%s; DoOps server is MongoDB-only", src.name, node.Sel.Name)
					}
				}
			}
			return true
		})
	}
}

func TestGatewayHubNonSQLRuntimeStoreNoPanic(t *testing.T) {
	store := openTestGatewayStore(t)

	hub := NewGatewayHubRuntime(store, GatewayHubOptions{
		AuditRetention:   24 * time.Hour,
		WebhookRetention: 24 * time.Hour,
	})
	defer hub.CloseTunnels()

	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "nonsql-admin", Password: "AdminNonSQL!Pass99"})
	if err != nil {
		t.Fatalf("create admin user: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	if _, err := store.CreateUserWithPassword(CreateUserRequest{Name: "nonsql-user", Password: "UserNonSQL!Pass99"}); err != nil {
		t.Fatalf("create normal user: %v", err)
	}

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	login := func(username, password string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		resp, err := srv.Client().Post(srv.URL+"/v1/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("login %s: %v", username, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d body=%s", username, resp.StatusCode, raw)
		}
		var parsed struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Token == "" {
			t.Fatalf("decode login %s: %v body=%s", username, err, raw)
		}
		return parsed.Token
	}

	adminTok := login("nonsql-admin", "AdminNonSQL!Pass99")
	userTok := login("nonsql-user", "UserNonSQL!Pass99")

	// Background helpers and webhook outbox must not panic when hub.store == nil.
	if _, _, err := hub.EnqueueWebhookEvent(t.Context(), PlatformEvent{
		Type:     "system.test",
		Cluster:  "prod",
		Instance: "app",
	}); err != nil {
		t.Fatalf("EnqueueWebhookEvent on non-SQL hub failed: %v", err)
	}
	hub.StartOfflineInstanceReaper(time.Hour)
	closedCh := make(chan struct{})
	close(closedCh)
	hub.runAgentResourceSync(&GatewayAgent{Cluster: "prod", Instance: "app", AgentResourceSync: true, closed: closedCh})

	callHTTP := func(method, targetPath, token string) int {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+targetPath, nil)
		if err != nil {
			t.Fatalf("NewRequest %s %s: %v", method, targetPath, err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, targetPath, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		token  string
		want   []int
	}{
		{"monitor overview admin", http.MethodGet, "/v1/monitor/overview", adminTok, []int{http.StatusOK}},
		{"monitor schedules admin", http.MethodGet, "/v1/monitor/schedules", adminTok, []int{http.StatusOK}},
		{"monitor schedules user", http.MethodGet, "/v1/monitor/schedules", userTok, []int{http.StatusOK}},
		{"platform monitor admin", http.MethodGet, "/v1/platform-monitor", adminTok, []int{http.StatusOK}},
		{"git tunnel ungranted forbidden", http.MethodGet, "/v1/git/prod/app/sess-1.git/info/refs?service=git-upload-pack", userTok, []int{http.StatusForbidden}},
		{"catalog", http.MethodGet, "/v1/assets/catalog?kind=database", adminTok, []int{http.StatusOK}},
		{"workspace", http.MethodGet, "/v1/assets/workspace?cluster=prod&instance=app", adminTok, []int{http.StatusOK, http.StatusNotFound}},
		{"cluster profiles", http.MethodGet, "/v1/assets/cluster-profiles", adminTok, []int{http.StatusOK}},
		{"machines", http.MethodGet, "/v1/assets/machines", adminTok, []int{http.StatusOK}},
		{"clusters", http.MethodGet, "/v1/assets/clusters", adminTok, []int{http.StatusOK}},
		{"node links", http.MethodGet, "/v1/assets/node-links", adminTok, []int{http.StatusOK}},
		{"asset dashboard", http.MethodGet, "/v1/assets/dashboard", adminTok, []int{http.StatusOK}},
		{"business systems", http.MethodGet, "/v1/assets/systems", adminTok, []int{http.StatusOK}},
		{"asset topology", http.MethodGet, "/v1/assets/topology", adminTok, []int{http.StatusOK}},
		{"asset coverage", http.MethodGet, "/v1/assets/coverage", adminTok, []int{http.StatusOK}},
		{"asset monitor", http.MethodGet, "/v1/assets/monitor?view=summary", adminTok, []int{http.StatusOK, http.StatusBadRequest}},
		{"target manifest", http.MethodGet, "/v1/assets/target-manifest?cluster=prod&instance=app", adminTok, []int{http.StatusOK, http.StatusNotFound}},
	} {
		code := callHTTP(tc.method, tc.path, tc.token)
		matched := false
		for _, want := range tc.want {
			if code == want {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("%s (%s %s) = %d, want one of %v", tc.name, tc.method, tc.path, code, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Batch-1 guardrails (architecture deviation governance). Every baseline below
// is a shrink-only allowlist of violations that existed when the guard was
// added; they are 待第 2/3 批收敛. A new violation fails, and a baseline entry
// that no longer matches the code also fails so the list can only shrink.
// ---------------------------------------------------------------------------

type guardSourceFile struct {
	name string
	fset *token.FileSet
	file *ast.File
}

func parseProductionSourcesInDir(t *testing.T, dir string) []guardSourceFile {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var out []guardSourceFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		out = append(out, guardSourceFile{name: name, fset: fset, file: file})
	}
	return out
}

func parseProductionSources(t *testing.T) []guardSourceFile {
	t.Helper()
	out := parseProductionSourcesInDir(t, ".")
	if len(out) <= 100 {
		t.Fatalf("parsed only %d production files; the walk is broken and would pass vacuously", len(out))
	}
	return out
}

func parseAllRuntimeProductionSources(t *testing.T) []guardSourceFile {
	t.Helper()
	out := parseProductionSources(t)
	agentFiles := parseProductionSourcesInDir(t, filepath.Join("..", "..", "..", "agent", "pkg", "agentserver"))
	if len(agentFiles) <= 50 {
		t.Fatalf("parsed only %d agentserver production files; the walk is broken", len(agentFiles))
	}
	return append(out, agentFiles...)
}

// forEachFuncDecl visits every top-level function and method, passing a
// "Recv.Name" or "Name" label so baselines stay stable across line moves.
func forEachFuncDecl(files []guardSourceFile, visit func(src guardSourceFile, label string, fn *ast.FuncDecl)) {
	for _, src := range files {
		for _, decl := range src.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			label := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				label = receiverBaseTypeName(fn.Recv.List[0].Type) + "." + label
			}
			visit(src, label, fn)
		}
	}
}

func stringLiteralValue(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	if strings.HasPrefix(lit.Value, "`") {
		return strings.Trim(lit.Value, "`"), true
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return v, true
}

func checkShrinkOnlyBaseline(t *testing.T, guard string, actual map[string]bool, baseline map[string]bool) {
	t.Helper()
	var added, stale []string
	for k := range actual {
		if !baseline[k] {
			added = append(added, k)
		}
	}
	for k := range baseline {
		if !actual[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(added)
	sort.Strings(stale)
	if len(added) > 0 {
		t.Errorf("%s: new violation(s) %v; see ARCHITECTURE_CONVERGENCE_RFC.md (baselines only shrink)", guard, added)
	}
	if len(stale) > 0 {
		t.Errorf("%s: baseline entries %v no longer match the code; remove them from the baseline", guard, stale)
	}
}

// G1: every gatewayInternal tool must have a production invocation site:
// a call argument (RunInternalToolCall(..., "tool", ...)) or a Name: field in
// a composite literal (ToolCallParams{Name: tool}) outside the registry and
// dispatch tables. Unreachable internal tools are dead code.
var unreachableInternalToolBaseline = map[string]bool{
	// 待第 2/3 批收敛 — currently empty; doops_ssh_inspect was removed in batch 1.
}

func TestArchitectureGatewayInternalToolsReachable(t *testing.T) {
	files := parseAllRuntimeProductionSources(t)
	consts := map[string]string{}
	for _, src := range files {
		for _, decl := range src.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if v, ok := stringLiteralValue(vs.Values[i]); ok {
							consts[name.Name] = v
						}
					}
				}
			}
		}
	}
	resolve := func(expr ast.Expr) (string, bool) {
		if v, ok := stringLiteralValue(expr); ok {
			return v, true
		}
		if id, ok := expr.(*ast.Ident); ok {
			v, ok := consts[id.Name]
			return v, ok
		}
		if sel, ok := expr.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "agentserver" {
				v, ok := consts[sel.Sel.Name]
				return v, ok
			}
		}
		return "", false
	}
	invoked := map[string]bool{}
	for _, src := range files {
		if src.name == "tool_registry.go" || src.name == "tool_dispatch.go" {
			continue
		}
		ast.Inspect(src.file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				for _, arg := range node.Args {
					if v, ok := resolve(arg); ok {
						invoked[v] = true
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := node.Key.(*ast.Ident); ok && key.Name == "Name" {
					if v, ok := resolve(node.Value); ok {
						invoked[v] = true
					}
				}
			}
			return true
		})
	}
	unreachable := map[string]bool{}
	internal := 0
	for _, spec := range gatewayToolSpecs {
		if spec.visibility != gatewayInternal {
			continue
		}
		internal++
		if !invoked[spec.name] {
			unreachable[spec.name] = true
		}
	}
	if internal == 0 {
		t.Fatal("no gatewayInternal tools found; the registry walk is broken")
	}
	checkShrinkOnlyBaseline(t, "G1 unreachable gatewayInternal tools", unreachable, unreachableInternalToolBaseline)
}

// G2: AGENTS.md names the monitor engine as the sole sanctioned Gateway
// scheduler. Gateway and Agent share this package, so every time.NewTicker /
// time.Tick site is pinned to its enclosing function; a new periodic loop must
// be reviewed against the scheduler rule instead of arriving silently.
var tickerSiteBaseline = map[string]bool{
	// Sanctioned Gateway scheduler + unified retention housekeeping driver (StartMonitorRunner, -monitor-tick).
	"monitor_engine_runner.go:GatewayHub.StartMonitorRunner": true,
	// Agent-runtime local workspace/session/task reapers (confined to target Agent daemon).
	"cleanup.go:StartWorkspaceGC":                true,
	"agent_daemon.go:Gateway.startSessionReaper": true,
	"agent_daemon.go:Gateway.startTaskReaper":    true,
	// Connection keepalive, batched session heartbeat flush, bounded wait/poll and progress heartbeats; not job schedulers.
	"gateway_hub.go:GatewayHub.StartHeartbeatFlusher":       true,
	"agent_registration.go:waitForInitialAgentHeartbeat":    true,
	"command_process_group.go:waitProcessGroupWithHolder":   true,
	"doagent_sse.go:SubscribeDoagentSSEWithCollectorReady":  true,
	"edge_agent.go:EdgeAgentTunnel.expireOpening":           true,
	"edge_registry.go:edgeGatewaySession.expireOpening":     true,
	"edge_ws.go:EdgeWSSession.PingLoop":                     true,
	"agent_session.go:GatewayAgent.pingLoop":                true,
	"handler_ws.go:Gateway.ServeWebSocketConn":              true,
	"ssh_keepalive.go:startSSHKeepAlive":                    true,
	"ssh_pool.go:sshConnPool.ensureReaperLocked":            true,
	"terminal_session.go:terminalManager.startReaper":       true,
	"tool_handlers_command.go:Gateway.handleToolBackground": true,
	"tool_notifications.go:SlowProgressHeartbeat":           true,
}

func TestArchitectureTickerSchedulerAllowlist(t *testing.T) {
	files := parseAllRuntimeProductionSources(t)
	actual := map[string]bool{}
	forEachFuncDecl(files, func(src guardSourceFile, label string, fn *ast.FuncDecl) {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if ok && pkg.Name == "time" && (sel.Sel.Name == "NewTicker" || sel.Sel.Name == "Tick") {
				actual[src.name+":"+label] = true
			}
			return true
		})
	})
	checkShrinkOnlyBaseline(t, "G2 time.NewTicker sites", actual, tickerSiteBaseline)
}

// G3: the metric engine must not grow domain-specific extractors. New metrics
// emit generic EvidenceEnvelope.series[]; standardResourceSnapshotProjectors
// freezes the 14 canonical host/resource snapshot projection keys, and retired
// native collector files must never return.
var inspectionSnapshotMetricKeyBaseline = map[string]bool{
	"cpu_total_cores": true, "cpu_cores": true, "cpu_percent": true, "memory_percent": true,
	"disk_percent": true, "load_1m": true, "uptime_seconds": true, "memory_used_bytes": true,
	"memory_total_bytes": true, "disk_used_bytes": true, "disk_total_bytes": true,
	"net_bytes_per_sec": true, "disk_io_latency_ms": true, "gpu_percent": true,
}

func TestArchitectureMetricSnapshotNoNewDomainExtractors(t *testing.T) {
	for _, retired := range []string{"asset_monitor_bridge.go", "asset_monitor_collect.go"} {
		if _, err := os.Stat(retired); !os.IsNotExist(err) {
			t.Fatalf("retired native collector file %s must not exist", retired)
		}
	}
	files := parseProductionSources(t)
	keys := map[string]bool{}
	foundFn := false
	foundTable := false
	for _, src := range files {
		if src.name != "monitor_metric_store.go" {
			continue
		}
		for _, decl := range src.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.Name == "buildInspectionMetricSnapshot" && d.Body != nil {
					foundFn = true
					ast.Inspect(d.Body, func(n ast.Node) bool {
						if _, ok := n.(*ast.SwitchStmt); ok {
							t.Errorf("buildInspectionMetricSnapshot must use declarative standardResourceSnapshotProjectors instead of procedural switch branches")
						}
						return true
					})
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if name.Name != "standardResourceSnapshotProjectors" || i >= len(vs.Values) {
							continue
						}
						comp, ok := vs.Values[i].(*ast.CompositeLit)
						if !ok {
							continue
						}
						foundTable = true
						for _, elt := range comp.Elts {
							kv, ok := elt.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							if v, ok := stringLiteralValue(kv.Key); ok {
								keys[v] = true
							}
						}
					}
				}
			}
		}
	}
	if !foundFn {
		t.Fatal("buildInspectionMetricSnapshot not found in monitor_metric_store.go")
	}
	if !foundTable {
		t.Fatal("standardResourceSnapshotProjectors not found in monitor_metric_store.go")
	}
	checkShrinkOnlyBaseline(t, "G3 standardResourceSnapshotProjectors metric keys", keys, inspectionSnapshotMetricKeyBaseline)
}

// G4: Tier C legacy machine login vault and machine diagnostic Mongo kinds are
// completely retired from production Go code.
var retiredTierCKindPrefixes = []string{
	"inventory_machine_login_account",
	"inventory_machine_login_key",
	"machine_diagnostic_binding",
	"machine_diagnostic_sample",
}

func TestArchitectureTierCLoginAndDiagnosticsRetired(t *testing.T) {
	files := parseProductionSources(t)
	for _, src := range files {
		ast.Inspect(src.file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok {
				return true
			}
			v, ok := stringLiteralValue(lit)
			if !ok {
				return true
			}
			for _, banned := range retiredTierCKindPrefixes {
				if strings.Contains(v, banned) {
					t.Errorf("%s contains retired Tier-C / diagnostic kind literal %q", src.name, v)
				}
			}
			return true
		})
	}
}

// G6: monitor_engine_runner.go is the generic Skill-First execution kernel and
// must never branch on specific builtin Skill slug literals or per-skill slug
// constants (such as imageDiscoverySkillSlug).
func TestArchitectureMonitorRunnerNoHardcodedSkillSlugs(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "monitor_engine_runner.go", nil, 0)
	if err != nil {
		t.Fatalf("parse monitor_engine_runner.go: %v", err)
	}
	builtinSlugs := make(map[string]bool, len(builtinSystemSkills))
	for _, spec := range builtinSystemSkills {
		builtinSlugs[spec.Slug] = true
	}
	var violations []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BasicLit:
			if v, ok := stringLiteralValue(node); ok && builtinSlugs[v] {
				violations = append(violations, fmt.Sprintf("line %d: hardcoded skill slug literal %q", fset.Position(node.Pos()).Line, v))
			}
		case *ast.Ident:
			if node.Name == "imageDiscoverySkillSlug" {
				violations = append(violations, fmt.Sprintf("line %d: hardcoded slug constant %s", fset.Position(node.Pos()).Line, node.Name))
			}
		}
		return true
	})
	if len(violations) > 0 {
		t.Errorf("monitor_engine_runner.go must stay generic (zero per-skill slug branches):\n  %s", strings.Join(violations, "\n  "))
	}
}

// TestArchitectureProtocolPackageSingleDirectionDependency enforces RFC §3.1:
// pkg/protocol owns pure protocol schemas, JSON-RPC envelopes, and secret
// redaction primitives with zero reverse dependency on internal/server, HTTP
// handlers, or database drivers.
func TestArchitectureProtocolPackageSingleDirectionDependency(t *testing.T) {
	protoDir := filepath.Join("..", "..", "..", "client", "protocol", "protocol")
	entries, err := os.ReadDir(protoDir)
	if err != nil {
		t.Fatalf("read %s: %v", protoDir, err)
	}
	fset := token.NewFileSet()
	prodCount := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodCount++
		parsed, err := parser.ParseFile(fset, filepath.Join(protoDir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range parsed.Imports {
			pkg := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(pkg, "/internal/") ||
				strings.Contains(pkg, "mongo-driver") ||
				pkg == "database/sql" ||
				pkg == "net/http" {
				t.Errorf("pkg/protocol/%s imports forbidden control-plane/storage package %s", name, pkg)
			}
		}
	}
	if prodCount < 4 {
		t.Fatalf("expected >=4 production files in pkg/protocol, got %d", prodCount)
	}
}
