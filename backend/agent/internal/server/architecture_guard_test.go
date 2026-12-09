package server

import (
	"bytes"
	"encoding/json"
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
// These tests fail closed on unplanned schema sprawl, new domain-specific
// extractors in the metric engine, orphaned builtin Skill dirs, or unbounded
// growth of the GatewayHub / GatewayStore God Objects.

func TestArchitectureSchemaTableBudget(t *testing.T) {
	raw, err := os.ReadFile("gateway_mysql_schema.sql")
	if err != nil {
		t.Fatalf("read gateway_mysql_schema.sql: %v", err)
	}
	re := regexp.MustCompile("(?m)^CREATE TABLE(?: IF NOT EXISTS)?\\s+`?([a-zA-Z0-9_]+)`?")
	matches := re.FindAllStringSubmatch(string(raw), -1)
	if len(matches) == 0 {
		t.Fatal("parsed 0 CREATE TABLE statements from gateway_mysql_schema.sql")
	}

	// Frozen 74-table inventory classified per ARCHITECTURE_CONVERGENCE_RFC.md §3.1
	// after removing the 7 zero-reference dead tables (git_repos, release_events,
	// release_tickets, scheduler_issues, scheduler_job_leases, scheduler_jobs,
	// upgrade_operations). Adding a new table is rejected unless explicitly
	// approved in the RFC; retiring a Tier B/C table shrinks this budget.
	tierA := []string{
		"users", "tokens", "grants",
		"agent_enrollments", "agent_instances", "agent_instance_assignments",
		"credentials", "credential_versions", "credential_grants", "credential_bundles",
		"credential_bundle_items", "credential_materializations", "credential_verifications",
		"gateway_secret_key_check",
		"proxy_routes", "edge_routes", "edge_route_revision", "edge_enrollments",
		"audit_events", "execution_records", "detached_tasks",
		"platform_skills", "platform_skill_policies", "platform_skill_target_bindings",
		"platform_mcp_servers", "platform_model_policy", "target_model_policies",
		"platform_plugin_config", "platform_plugin_overrides",
		"webhook_endpoints", "webhook_subscriptions", "webhook_deliveries",
		"gateway_schema_migrations",
	}
	tierB := []string{
		"monitor_runs", "monitor_schedules", "monitor_schedule_machines", "monitor_run_items",
		"monitor_resource_snapshots", "platform_load_samples",
		"agent_status", "edge_agent_status", "agent_connection_events", "platform_events",
		"inspection_metric_points",
		"machine_diagnostic_bindings", "machine_diagnostic_samples",
		"asset_monitor_series", "asset_monitor_rules", "asset_monitor_samples", "asset_monitor_alerts",
		"asset_coverage_registers", "asset_coverage_baselines", "asset_coverage_cluster_versions",
		"asset_runtime_snapshots", "asset_runtime_bindings",
		"cluster_inventory_sources", "cluster_inventory_namespaces",
		"inventory_business_systems", "inventory_business_deployments",
		"inventory_machines", "inventory_node_links", "inventory_import_attempts",
		"inventory_image_registries", "inventory_image_repositories",
		"inventory_cluster_profiles", "inventory_resource_catalog",
		"inventory_agent_assets", "inventory_machine_tags",
		"agent_resource_state", "agent_observations", "agent_resource_audit",
	}
	tierC := []string{
		"inventory_machine_login_accounts", "inventory_machine_credentials", "inventory_machine_login_key",
	}

	budget := make(map[string]string, len(tierA)+len(tierB)+len(tierC))
	for _, tbl := range tierA {
		budget[tbl] = "TierA"
	}
	for _, tbl := range tierB {
		budget[tbl] = "TierB"
	}
	for _, tbl := range tierC {
		budget[tbl] = "TierC"
	}

	actual := make(map[string]bool, len(matches))
	for _, m := range matches {
		tbl := m[1]
		actual[tbl] = true
		if _, ok := budget[tbl]; !ok {
			t.Errorf("unapproved new table %q in gateway_mysql_schema.sql: freeze schema growth and move observations to ObservationStore per backend/docs/design/ARCHITECTURE_CONVERGENCE_RFC.md", tbl)
		}
	}
	var retiredStillListed []string
	for tbl := range budget {
		if !actual[tbl] {
			retiredStillListed = append(retiredStillListed, tbl)
		}
	}
	if len(retiredStillListed) > 0 {
		sort.Strings(retiredStillListed)
		t.Errorf("retired table(s) %v removed from gateway_mysql_schema.sql; remove them from the budget list in architecture_guard_test.go", retiredStillListed)
	}
}

func TestArchitectureMetricEngineNoNewDomainExtractors(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "monitor_metric_store.go", nil, 0)
	if err != nil {
		t.Fatalf("parse monitor_metric_store.go: %v", err)
	}

	allowedFields := map[string]bool{
		"Metrics":           true,
		"Series":            true,
		"Mounts":            true,
		"NetworkInterfaces": true,
		"GPUs":              true,
		"Containers":        true,
		"NodeUsage":         true,
		"PodUsage":          true,
		"NamespaceUsage":    true,
		"Endpoints":         true,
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
	diskEntries, err := os.ReadDir(builtinSkillPackagesRoot)
	if err != nil {
		t.Fatalf("read disk %s: %v", builtinSkillPackagesRoot, err)
	}
	diskSlugs := map[string]bool{}
	for _, entry := range diskEntries {
		name := entry.Name()
		if strings.HasPrefix(name, "_") {
			continue
		}
		if !entry.IsDir() {
			t.Errorf("unexpected non-directory entry %q in %s", name, builtinSkillPackagesRoot)
			continue
		}
		diskSlugs[name] = true
		pkgDir := filepath.Join(builtinSkillPackagesRoot, name)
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
	// Ceilings only shrink. *MongoGatewayStore and *Gateway (the Agent runtime)
	// were frozen at their batch-1 counts; decomposition is batch 2/3 work.
	const (
		maxGatewayHubMethods        = 245
		maxGatewayStoreMethods      = 393
		maxMongoGatewayStoreMethods = 362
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

// TestArchitectureGatewayHubSQLStoreBoundary locks down which files may touch
// h.store (*GatewayStore) inside *GatewayHub methods. Newly migrated paths
// (webhook_dispatcher.go, ssh_pool.go) are excluded and must never regress to
// h.store; retiring SQL usage from a listed file shrinks this allowlist.
func TestArchitectureGatewayHubSQLStoreBoundary(t *testing.T) {
	allowed := map[string]bool{}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read server dir: %v", err)
	}
	fset := token.NewFileSet()
	actual := map[string]bool{}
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
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || fn.Body == nil {
				continue
			}
			if receiverBaseTypeName(fn.Recv.List[0].Type) != "GatewayHub" {
				continue
			}
			recvNames := make([]string, 0, len(fn.Recv.List[0].Names))
			for _, id := range fn.Recv.List[0].Names {
				recvNames = append(recvNames, id.Name)
			}
			if len(recvNames) == 0 {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "store" {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok {
					for _, rn := range recvNames {
						if id.Name == rn {
							actual[name] = true
							return false
						}
					}
				}
				return true
			})
		}
	}

	for name := range actual {
		if !allowed[name] {
			t.Errorf("%s touches h.store inside a *GatewayHub method; use GatewayHub interface stores (lifecycleStore/targetStore/credentialStore/monitorStore/skillsStore) so non-SQL backends never panic", name)
		}
	}
	var migrated []string
	for name := range allowed {
		if !actual[name] {
			migrated = append(migrated, name)
		}
	}
	if len(migrated) > 0 {
		sort.Strings(migrated)
		t.Errorf("file(s) %v no longer reference h.store in *GatewayHub methods; remove them from TestArchitectureGatewayHubSQLStoreBoundary allowlist", migrated)
	}
}

type nonSQLRuntimeStore struct {
	GatewayRuntimeStore
}

func TestGatewayHubNonSQLRuntimeStoreNoPanic(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_STORE", "sqlite")
	sqlStore, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer sqlStore.Close()

	// Wrapping *GatewayStore reproduces hub.store == nil identically to DOOPS_GATEWAY_STORE=mongodb.
	hub := NewGatewayHubRuntime(nonSQLRuntimeStore{GatewayRuntimeStore: sqlStore}, GatewayHubOptions{
		AuditRetention:   24 * time.Hour,
		WebhookRetention: 24 * time.Hour,
	})
	defer hub.CloseTunnels()
	if hub.store != nil {
		t.Fatal("expected wrapped nonSQLRuntimeStore to leave hub.store == nil")
	}

	adminUser, err := sqlStore.CreateUserWithPassword(CreateUserRequest{Name: "nonsql-admin", Password: "AdminNonSQL!Pass99"})
	if err != nil {
		t.Fatalf("create admin user: %v", err)
	}
	if err := sqlStore.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	if _, err := sqlStore.CreateUserWithPassword(CreateUserRequest{Name: "nonsql-user", Password: "UserNonSQL!Pass99"}); err != nil {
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
	hub.runAgentResourceSync(&GatewayAgent{Cluster: "prod", Instance: "app", AgentResourceSync: true})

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
		{"legacy catalog", http.MethodGet, "/v1/assets/catalog?kind=website", adminTok, []int{http.StatusNotImplemented}},
		{"legacy workspace", http.MethodGet, "/v1/assets/workspace", adminTok, []int{http.StatusNotImplemented}},
		{"legacy cluster profiles", http.MethodGet, "/v1/assets/cluster-profiles", adminTok, []int{http.StatusNotImplemented}},
		{"legacy machines", http.MethodGet, "/v1/assets/machines", adminTok, []int{http.StatusNotImplemented}},
		{"legacy clusters", http.MethodGet, "/v1/assets/clusters", adminTok, []int{http.StatusNotImplemented}},
		{"legacy node links", http.MethodGet, "/v1/assets/node-links", adminTok, []int{http.StatusNotImplemented}},
		{"legacy asset dashboard", http.MethodGet, "/v1/assets/dashboard", adminTok, []int{http.StatusNotImplemented}},
		{"legacy machine diagnostics", http.MethodGet, "/v1/assets/machine-diagnostics", adminTok, []int{http.StatusNotImplemented}},
		{"legacy business systems", http.MethodGet, "/v1/assets/systems", adminTok, []int{http.StatusNotImplemented}},
		{"legacy asset topology", http.MethodGet, "/v1/assets/topology", adminTok, []int{http.StatusNotImplemented}},
		{"legacy asset coverage", http.MethodGet, "/v1/assets/coverage", adminTok, []int{http.StatusNotImplemented}},
		{"legacy asset monitor", http.MethodGet, "/v1/assets/monitor", adminTok, []int{http.StatusNotImplemented}},
		{"legacy target manifest", http.MethodGet, "/v1/assets/target-manifest?cluster=prod&instance=app", adminTok, []int{http.StatusNotImplemented}},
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

func parseProductionSources(t *testing.T) []guardSourceFile {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read server dir: %v", err)
	}
	var out []guardSourceFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		out = append(out, guardSourceFile{name: name, fset: fset, file: file})
	}
	if len(out) <= 100 {
		t.Fatalf("parsed only %d production files; the walk is broken and would pass vacuously", len(out))
	}
	return out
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
	files := parseProductionSources(t)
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
	// Sanctioned scheduler (StartMonitorRunner, -monitor-tick).
	"monitor_engine_runner.go:GatewayHub.StartMonitorRunner": true,
	// 待第 2/3 批收敛: Gateway-side periodic loops outside the monitor engine.
	"agent_resource_sync.go:GatewayHub.runAgentResourceSync":      true,
	"audit_purge.go:GatewayHub.StartAuditRetention":               true,
	"audit_purge.go:GatewayHub.StartExpiredTokenCleanup":          true,
	"instance_retention.go:GatewayHub.StartOfflineInstanceReaper": true,
	"tunnel_hub.go:GatewayHub.StartHeartbeatFlusher":              true,
	// Agent-runtime housekeeping reapers (待第 2/3 批收敛 review).
	"cleanup.go:StartWorkspaceGC":           true,
	"gateway.go:Gateway.startSessionReaper": true,
	"gateway.go:Gateway.startTaskReaper":    true,
	// Connection keepalive, bounded wait/poll and progress heartbeats; not job schedulers.
	"agent_registration.go:waitForInitialAgentHeartbeat":    true,
	"command_process_group.go:waitProcessGroupWithHolder":   true,
	"doagent_sse.go:subscribeDoagentSSEWithCollectorReady":  true,
	"dosql_runner.go:waitDoSQLJob":                          true,
	"edge_agent.go:edgeAgentTunnel.expireOpening":           true,
	"edge_registry.go:edgeGatewaySession.expireOpening":     true,
	"edge_ws.go:edgeWSSession.pingLoop":                     true,
	"agent_session.go:GatewayAgent.pingLoop":                true,
	"handler_ws.go:Gateway.serveWebSocketConn":              true,
	"ssh_keepalive.go:startSSHKeepAlive":                    true,
	"ssh_pool.go:sshConnPool.ensureReaperLocked":            true,
	"terminal_session.go:terminalManager.startReaper":       true,
	"tool_handlers_command.go:Gateway.handleToolBackground": true,
	"tool_notifications.go:slowProgressHeartbeat":           true,
}

func TestArchitectureTickerSchedulerAllowlist(t *testing.T) {
	files := parseProductionSources(t)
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
// emit generic EvidenceEnvelope.series[]; these baselines freeze the existing
// domain mapping in buildInspectionMetricSnapshot and the native collect bridge.
var inspectionSnapshotMetricKeyBaseline = map[string]bool{
	// 待第 2/3 批收敛: fixed snapshot columns fed from Skill metric keys.
	"cpu_total_cores": true, "cpu_cores": true, "cpu_percent": true, "memory_percent": true,
	"disk_percent": true, "load_1m": true, "uptime_seconds": true, "memory_used_bytes": true,
	"memory_total_bytes": true, "disk_used_bytes": true, "disk_total_bytes": true,
	"net_bytes_per_sec": true, "disk_io_latency_ms": true, "disk_latency_ms": true, "gpu_percent": true,
}

var nativeMonitorExtractorFuncBaseline = map[string]bool{
	// 待第 2/3 批收敛: Go-native collect path (action=collect) and its bridge.
	"asset_monitor_bridge.go:bridgeNativeMonitorCollectToSnapshots": true,
	"asset_monitor_bridge.go:bridgeNativeHostSnapshot":              true,
	"asset_monitor_bridge.go:nativeHostSnapshotStatus":              true,
	"asset_monitor_bridge.go:bridgeNativeAppSnapshots":              true,
	"asset_monitor_bridge.go:bridgeNativeContainerSnapshot":         true,
	"asset_monitor_bridge.go:bridgeNativeK8sPodsSnapshot":           true,
	"asset_monitor_collect.go:GatewayHub.collectMonitorPods":        true,
	"asset_monitor_collect.go:parseMonitorTop":                      true,
	"asset_monitor_collect.go:GatewayHub.resolveHostAssetID":        true,
	"asset_monitor_collect.go:GatewayHub.collectMonitorHost":        true,
	"asset_monitor_collect.go:GatewayHub.collectMonitorContainers":  true,
	"asset_monitor_collect.go:readLinuxCPUTicks":                    true,
	"asset_monitor_collect.go:readLinuxMeminfo":                     true,
	"asset_monitor_collect.go:isIgnoredNIC":                         true,
	"asset_monitor_collect.go:readLinuxNetBytes":                    true,
	"asset_monitor_collect.go:isWholePhysicalDisk":                  true,
	"asset_monitor_collect.go:readLinuxDiskCounters":                true,
	"asset_monitor_collect.go:readHostMounts":                       true,
	"asset_monitor_collect.go:collectAgentVMMetricsJSON":            true,
	"asset_monitor_collect.go:parseContainerByteQuantity":           true,
	"asset_monitor_collect.go:parseContainerStatsOutput":            true,
	"asset_monitor_collect.go:firstMapString":                       true,
	"asset_monitor_collect.go:collectAgentContainerMetricsJSON":     true,
	"asset_monitor_collect.go:GatewayHub.collectMonitorApps":        true,
	"asset_monitor_collect.go:isDisallowedProbeIP":                  true,
	"asset_monitor_collect.go:readLocalNginxStubStatus":             true,
	"asset_monitor_collect.go:collectAgentAppMetricsJSON":           true,
}

func TestArchitectureMetricSnapshotNoNewDomainExtractors(t *testing.T) {
	files := parseProductionSources(t)
	keys := map[string]bool{}
	found := false
	funcs := map[string]bool{}
	forEachFuncDecl(files, func(src guardSourceFile, label string, fn *ast.FuncDecl) {
		if src.name == "asset_monitor_bridge.go" || src.name == "asset_monitor_collect.go" {
			funcs[src.name+":"+label] = true
		}
		if src.name != "monitor_metric_store.go" || label != "buildInspectionMetricSnapshot" {
			return
		}
		found = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expr := range cc.List {
				if v, ok := stringLiteralValue(expr); ok {
					keys[v] = true
				}
			}
			return true
		})
	})
	if !found {
		t.Fatal("buildInspectionMetricSnapshot not found in monitor_metric_store.go")
	}
	checkShrinkOnlyBaseline(t, "G3 buildInspectionMetricSnapshot metric keys", keys, inspectionSnapshotMetricKeyBaseline)
	checkShrinkOnlyBaseline(t, "G3 native monitor collect/bridge functions", funcs, nativeMonitorExtractorFuncBaseline)
}

// G4: Tier C tables inventory_machine_login_accounts / inventory_machine_login_key
// are frozen. Write entry points (SQL INSERT/UPDATE/DELETE/REPLACE, or Mongo
// write calls in a function naming a Tier C kind) are pinned; new writers fail.
var tierCWriteEntryBaseline = map[string]bool{
	// 待第 2/3 批收敛: Tier C write path retirement.
	"machine_login_vault.go:GatewayStore.checkMachineLoginKey":                             true,
	"machine_login_vault.go:GatewayStore.storeMachineLogin":                                true,
	"secret_rotation.go:GatewayStore.commitSecretKeyMarker":                                true,
	"gateway_mongo_machine_inventory_store.go:MongoGatewayStore.checkMongoMachineLoginKey": true,
	"gateway_mongo_machine_inventory_store.go:MongoGatewayStore.storeMongoMachineLogin":    true,
	"gateway_mongo_migration_runtime.go:hydrateMongoCredentialsCollection":                 true,
}

var (
	tierCSQLWriteRe = regexp.MustCompile(`(?is)\b(insert(\s+or\s+\w+)?\s+into|replace\s+into|update|delete\s+from)\s+inventory_machine_login_(accounts|key)\b`)
	tierCMongoKinds = map[string]bool{"inventory_machine_login_account": true, "inventory_machine_login_key": true}
	mongoWriteCalls = map[string]bool{
		"InsertOne": true, "InsertMany": true, "UpdateOne": true, "UpdateMany": true, "ReplaceOne": true,
		"DeleteOne": true, "DeleteMany": true, "FindOneAndUpdate": true, "FindOneAndReplace": true,
		"FindOneAndDelete": true, "BulkWrite": true, "insertDocs": true,
	}
)

func TestArchitectureTierCLoginTablesWriteFrozen(t *testing.T) {
	files := parseProductionSources(t)
	actual := map[string]bool{}
	forEachFuncDecl(files, func(src guardSourceFile, label string, fn *ast.FuncDecl) {
		namesKind, writesMongo := false, false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				if v, ok := stringLiteralValue(node); ok {
					if tierCSQLWriteRe.MatchString(v) {
						actual[src.name+":"+label] = true
					}
					if tierCMongoKinds[v] || strings.HasPrefix(v, "inventory_machine_login_account:") || strings.HasPrefix(v, "inventory_machine_login_key:") {
						namesKind = true
					}
				}
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok && mongoWriteCalls[sel.Sel.Name] {
					writesMongo = true
				}
			}
			return true
		})
		if namesKind && writesMongo {
			actual[src.name+":"+label] = true
		}
	})
	checkShrinkOnlyBaseline(t, "G4 Tier C login table write entries", actual, tierCWriteEntryBaseline)
}
