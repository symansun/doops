package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/dosqlir"
)

func TestCLISQLOfflineFileToFileDiffOutSQLAndFailOnDrift(t *testing.T) {
	dir := t.TempDir()
	srcBundle := dosqlir.SchemaBundle{
		BundleVersion: dosqlir.BundleVersionV1,
		Source:        dosqlir.BundleSource{Cluster: "oilan", Instance: "oilan", Engine: "mysql", Database: "app_a"},
		Capabilities:  dosqlir.BundleCapabilities{Tables: true, Views: true, Triggers: true, Migrations: true},
		Schema: &dosqlir.SchemaIR{
			Engine:   "mysql",
			Database: "app_a",
			Tables: []dosqlir.TableIR{{
				Name: "users",
				Kind: "TABLE",
				Columns: []dosqlir.ColumnIR{
					{Name: "id", Type: "bigint", Nullable: false},
					{Name: "nickname", Type: "varchar(64)", Nullable: true},
				},
			}},
		},
	}
	dstBundle := dosqlir.SchemaBundle{
		BundleVersion: dosqlir.BundleVersionV1,
		Source:        dosqlir.BundleSource{Cluster: "zyj", Instance: "zyj", Engine: "mysql", Database: "app_b"},
		Capabilities:  dosqlir.BundleCapabilities{Tables: true, Views: true, Triggers: true, Migrations: true},
		Schema: &dosqlir.SchemaIR{
			Engine:   "mysql",
			Database: "app_b",
			Tables: []dosqlir.TableIR{{
				Name: "users",
				Kind: "TABLE",
				Columns: []dosqlir.ColumnIR{
					{Name: "id", Type: "bigint(20)", Nullable: false},
				},
			}},
		},
	}
	srcPath := filepath.Join(dir, "oilan.bundle.json")
	dstPath := filepath.Join(dir, "zyj.bundle.json")
	outSQL := filepath.Join(dir, "sync.sql")
	b1, _ := json.Marshal(srcBundle)
	b2, _ := json.Marshal(dstBundle)
	if err := os.WriteFile(srcPath, b1, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstPath, b2, 0600); err != nil {
		t.Fatal(err)
	}

	// Drift detected -> --fail-on-drift returns exit code 2 and writes sync.sql with 0600 perms.
	err := runSQLCommand([]string{
		"--mode", "diff",
		"--from-file", srcPath,
		"--to-file", dstPath,
		"--out-sql", outSQL,
		"--fail-on-drift",
	}, "", nil, nil, nil, false)
	if err == nil {
		t.Fatal("expected exit code 2 drift error")
	}
	ec, ok := err.(interface{ ExitCode() int })
	if !ok || ec.ExitCode() != 2 {
		t.Fatalf("expected ExitCode() == 2, got %T %v", err, err)
	}
	info, statErr := os.Stat(outSQL)
	if statErr != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("out-sql stat=%v err=%v", info, statErr)
	}
	sqlBytes, _ := os.ReadFile(outSQL)
	if !strings.Contains(string(sqlBytes), "ADD COLUMN `nickname`") {
		t.Fatalf("expected ADD COLUMN nickname in sync.sql:\n%s", sqlBytes)
	}

	// Identical files -> --fail-on-drift succeeds (exit 0).
	if err := runSQLCommand([]string{
		"--mode", "diff",
		"--from-file", srcPath,
		"--to-file", srcPath,
		"--fail-on-drift",
	}, "", nil, nil, nil, false); err != nil {
		t.Fatalf("expected identical offline diff to pass, got %v", err)
	}
}

func TestCLISQLCrossTargetDiffAndDataDiffCallsGatewayCompare(t *testing.T) {
	var lastReq cliSQLCompareRequest
	var lastAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sql/compare" || r.Method != http.MethodPost {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		lastAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&lastReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dosqlir.CompareReport{
			Verdict:       "behind",
			Summary:       "目标库存在 1 项待补齐变更",
			CorrelationID: "cmp_test123",
			SyncSQL:       "ALTER TABLE `users` ADD COLUMN `role` varchar(32);\n",
		})
	}))
	defer srv.Close()

	// Seed auth store in temp HOME so ResolveToken finds the Gateway token.
	home := t.TempDir()
	t.Setenv("HOME", home)
	authStore := &AuthStore{}
	authStore.SetGateway(srv.URL, "test-gateway-token")
	if err := authStore.Save(); err != nil {
		t.Fatal(err)
	}

	servers := []Server{
		{Name: "oilan", Gateway: srv.URL, Cluster: "oilan", Instance: "oilan"},
		{Name: "zyj", Gateway: srv.URL, Cluster: "zyj", Instance: "zyj"},
	}

	// 1. Cross-target diff with --data-manifest YAML.
	manifestPath := filepath.Join(home, "sync-manifest.yaml")
	manifestYAML := `version: 1
data_tables:
  - table: sys_menu
    key_columns: [tenant_id, menu_code]
    ignore_columns: [updated_at]
`
	if err := os.WriteFile(manifestPath, []byte(manifestYAML), 0600); err != nil {
		t.Fatal(err)
	}
	err := runSQLCommand([]string{
		"--mode", "diff",
		"--from-target", "oilan", "--from-db", "zhiyong_oilan",
		"--to-target", "zyj", "--to-db", "zhiyong_zyj",
		"--ignore-comments", "--exclude-tables", "flyway_schema_history",
		"--data-manifest", manifestPath,
	}, "", servers, nil, nil, false)
	if err != nil {
		t.Fatalf("cross-target diff failed: %v", err)
	}
	if lastAuth != "Bearer test-gateway-token" {
		t.Fatalf("unexpected auth header: %q", lastAuth)
	}
	if lastReq.Source.Cluster != "oilan" || lastReq.Target.Cluster != "zyj" || lastReq.Source.Database != "zhiyong_oilan" || lastReq.Target.Database != "zhiyong_zyj" {
		t.Fatalf("unexpected endpoints: %+v -> %+v", lastReq.Source, lastReq.Target)
	}
	if len(lastReq.Options.DataTables) != 1 || lastReq.Options.DataTables[0].Table != "sys_menu" || len(lastReq.Options.DataTables[0].KeyColumns) != 2 {
		t.Fatalf("manifest data tables not forwarded: %+v", lastReq.Options.DataTables)
	}

	// 2. Cross-target datadiff with composite key + ignore-columns + generate-fix.
	err = runSQLCommand([]string{
		"--mode", "datadiff",
		"--from-target", "oilan", "--source", "zhiyong_oilan",
		"--target", "zyj", "--database", "zhiyong_zyj",
		"--table", "sys_dict",
		"--key-column", "dict_type,dict_code",
		"--ignore-columns", "updated_at,created_at",
		"--generate-fix",
	}, "", servers, nil, nil, false)
	if err != nil {
		t.Fatalf("cross-target datadiff failed: %v", err)
	}
	if len(lastReq.Scopes) != 1 || lastReq.Scopes[0] != "data" {
		t.Fatalf("expected data-only scope, got %v", lastReq.Scopes)
	}
	if len(lastReq.Options.DataTables) != 1 || lastReq.Options.DataTables[0].Table != "sys_dict" ||
		len(lastReq.Options.DataTables[0].KeyColumns) != 2 || len(lastReq.Options.DataTables[0].IgnoreColumns) != 2 {
		t.Fatalf("unexpected datadiff table request: %+v", lastReq.Options.DataTables)
	}
}

func TestCLISQLCrossCompareValidationRejectsBadFlags(t *testing.T) {
	for name, args := range map[string][]string{
		"missing to-target":     {"--mode", "diff", "--from-target", "oilan"},
		"both from flags":       {"--mode", "diff", "--from-target", "oilan", "--from-file", "a.json", "--to-file", "b.json"},
		"offline with manifest": {"--mode", "diff", "--from-file", "a.json", "--to-file", "b.json", "--data-manifest", "m.yaml"},
		"datadiff no table":     {"--mode", "datadiff", "--from-target", "oilan", "--target", "zyj"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := runSQLCommand(args, "", nil, nil, nil, false); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}
