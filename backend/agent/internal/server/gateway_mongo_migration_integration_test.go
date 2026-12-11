package server

import (
	"context"
	"database/sql"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func gatewayMongoMigrationTestSource(t *testing.T) *sql.DB {
	t.Helper()
	port := strings.TrimSpace(os.Getenv("DOOPS_TEST_GATEWAY_MONGO_MIGRATION_MYSQL_PORT"))
	if port == "" {
		t.Skip("DOOPS_TEST_GATEWAY_MONGO_MIGRATION_MYSQL_PORT is not set")
	}
	if parsed, err := strconv.ParseUint(port, 10, 16); err != nil || parsed == 0 {
		t.Fatal("invalid MySQL test port")
	}
	cfg := mysql.NewConfig()
	cfg.User = "root"
	cfg.Passwd = os.Getenv("DOOPS_TEST_GATEWAY_MONGO_MIGRATION_MYSQL_PASSWORD")
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort("127.0.0.1", port)
	cfg.Collation = "utf8mb4_0900_ai_ci"
	cfg.Timeout = 5 * time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("MySQL connector: %v", err)
	}
	admin := sql.OpenDB(connector)
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec("DROP DATABASE IF EXISTS doops_gateway_mongo_migration_test"); err != nil {
		t.Fatalf("drop migration database: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE doops_gateway_mongo_migration_test CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci"); err != nil {
		t.Fatalf("create migration database: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS doops_gateway_mongo_migration_test") })
	cfg.DBName = "doops_gateway_mongo_migration_test"
	connector, err = mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("MySQL database connector: %v", err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { db.Close() })
	if _, err := installGatewayMySQLSchema(context.Background(), db); err != nil {
		t.Fatalf("install Gateway MySQL schema: %v", err)
	}
	seedGatewayMongoMigrationSource(t, db)
	return db
}

func seedGatewayMongoMigrationSource(t *testing.T, db *sql.DB) {
	t.Helper()
	statements := []string{
		`INSERT INTO users (id,name,disabled,created_at,password_hash,account_type,is_admin) VALUES ('user-1','migration-user',0,'2026-12-07T00:00:00Z','hash','person',1)`,
		`INSERT INTO agent_instances (id,request_id,name,tenant_id,cluster,instance,namespace,gateway_url,image_repository,image_digest,skill_profile,skill_slugs_json,host_access,kubeconfig_source,status,failure_reason,created_by,created_at,updated_at) VALUES ('agent-1','request-1','agent','tenant-1','zheyin','admin','default','https://gateway.invalid','registry.invalid/doops/agent','sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','','[]',1,'serviceAccount','ready','','user-1','2026-12-07T00:00:00Z','2026-12-07T00:01:00Z')`,
		`INSERT INTO grants (id,user_id,cluster,instance,created_at) VALUES (1,'user-1','zheyin','admin','2026-12-07T00:00:00Z')`,
		`INSERT INTO credentials (id,name,scope,owner_id,type,state,created_by,created_at,updated_at,revoked_at) VALUES ('credential-1','database','target','user-1','database','active','user-1','2026-12-07T00:00:00Z','2026-12-07T00:00:00Z','')`,
		`INSERT INTO credential_versions (id,credential_id,payload_ciphertext,payload_digest,state,created_by,created_at,promoted_at,revoked_at) VALUES ('version-1','credential-1','ciphertext','digest','active','user-1','2026-12-07T00:00:00Z','2026-12-07T00:00:00Z','')`,
		`INSERT INTO monitor_schedules (id,name,description,enabled,scope_mode,targets_json,tags_json,strategies_json,thresholds_json,interval_seconds,next_run_at_ms,last_run_at_ms,last_run_id,last_status,created_by,created_at,updated_at,skills_json,prompt,command,inputs_json) VALUES ('schedule-1','daily','daily inspection',1,'targets','[]','[]','[]','{}',300,1000,900,'run-1','success','user-1','2026-12-07T00:00:00Z','2026-12-07T00:00:00Z','[]','','','{}')`,
		`INSERT INTO monitor_runs (id,schedule_id,schedule_name,trigger_kind,triggered_by,status,total_targets,total_assets,passed_checks,warning_checks,failed_checks,skipped_checks,offline_targets,metrics_written,started_at_ms,finished_at_ms,duration_ms,summary,prompt,command,skills_json) VALUES ('run-1','schedule-1','daily','scheduled','user-1','success',1,1,1,0,0,0,0,1,900,1000,100,'ok','','','[]')`,
		`INSERT INTO inspection_metric_points (id,collected_at_ms,run_id,schedule_id,cluster,instance,skill_slug,metric_key,metric_label,value,unit,status) VALUES (1,950,'run-1','schedule-1','zheyin','admin','host-health','cpu','CPU',42.5,'percent','ok')`,
		`INSERT INTO audit_events (id,user_id,cluster,instance,action,command_summary,status,error,tail,started_at,ended_at,scope_json) VALUES (1,'user-1','zheyin','admin','monitor.run','run-1','success','','','2026-12-07T00:00:00Z','2026-12-07T00:00:01Z','{}')`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed migration source: %v\n%s", err, statement)
		}
	}
}

func TestGatewayMongoMigrationAndVerification(t *testing.T) {
	source := gatewayMongoMigrationTestSource(t)
	target := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	report, err := MigrateGatewayMySQLToMongoDB(ctx, source, target)
	if err != nil {
		t.Fatalf("migrate Gateway MySQL to MongoDB: %v", err)
	}
	if got := report.TableRows["users"]; got != 1 {
		t.Fatalf("users migrated = %d, want 1", got)
	}
	if got := report.TableRows["credentials"]; got != 1 {
		t.Fatalf("credentials migrated = %d, want 1", got)
	}
	if got := report.CollectionRows["runs"]; got != 2 {
		t.Fatalf("runs collection rows = %d, want 2 schedule and run rows", got)
	}
	if report.SourceSnapshotSHA == "" || len(report.TableDigests) != len(gatewayMongoSourceMapping) {
		t.Fatalf("migration report is incomplete: %+v", report)
	}
	if err := VerifyGatewayMongoMigration(ctx, report, target); err != nil {
		t.Fatalf("verify Gateway Mongo migration: %v", err)
	}
	if err := VerifyGatewayMongoRuntimeParity(ctx, report, target); err != nil {
		t.Fatalf("verify Gateway Mongo runtime parity: %v", err)
	}
	users, err := target.ListUsers()
	if err != nil || len(users) != 1 || users[0].Name != "migration-user" {
		t.Fatalf("migrated ListUsers = (%+v, %v)", users, err)
	}
	schedules, err := target.ListMonitorSchedules(ctx)
	if err != nil || len(schedules) != 1 || schedules[0].ID != "schedule-1" {
		t.Fatalf("migrated ListMonitorSchedules = (%+v, %v)", schedules, err)
	}
	audits, err := target.ListAuditFiltered(AuditFilter{Limit: 10})
	if err != nil || len(audits) != 1 || audits[0].ID != 1 {
		t.Fatalf("migrated ListAuditFiltered = (%+v, %v)", audits, err)
	}

	if _, err := MigrateGatewayMySQLToMongoDB(ctx, source, target); err == nil {
		t.Fatal("second migration into a populated destination was accepted")
	}
	var document bson.D
	filter := bson.D{{Key: "kind", Value: "source_row"}, {Key: "source.table", Value: "credential_versions"}}
	if err := target.Collection("credentials").FindOne(ctx, filter).Decode(&document); err != nil {
		t.Fatalf("read migrated credential version: %v", err)
	}
	sourceMetadata, ok := gatewayMongoDocumentValue(document, "source").(bson.D)
	if !ok || gatewayMongoDocumentValue(sourceMetadata, "table") != "credential_versions" {
		t.Fatalf("migrated credential version source = %#v", gatewayMongoDocumentValue(document, "source"))
	}
}

func TestGatewayMongoMigrationCommandRunsAndRejectsOccupiedDestination(t *testing.T) {
	mongoURI := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	if mongoURI == "" {
		t.Skip("DOOPS_GATEWAY_MONGODB_TEST_URI is not set")
	}
	source := gatewayMongoMigrationTestSource(t)
	_ = source

	mysqlPort := strings.TrimSpace(os.Getenv("DOOPS_TEST_GATEWAY_MONGO_MIGRATION_MYSQL_PORT"))
	mysqlCfg := mysql.NewConfig()
	mysqlCfg.User = "root"
	mysqlCfg.Passwd = os.Getenv("DOOPS_TEST_GATEWAY_MONGO_MIGRATION_MYSQL_PASSWORD")
	mysqlCfg.Net = "tcp"
	mysqlCfg.Addr = net.JoinHostPort("127.0.0.1", mysqlPort)
	mysqlCfg.DBName = "doops_gateway_mongo_migration_test"
	mysqlCfg.Collation = "utf8mb4_0900_ai_ci"
	mysqlCfg.ParseTime = true

	t.Setenv(gatewayMySQLCopyDSNEnv, mysqlCfg.FormatDSN())
	t.Setenv(GatewayMongoURIEnv, mongoURI)
	destinationDatabase := "doops_gateway_mongo_command_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Setenv(GatewayMongoDatabaseEnv, destinationDatabase)
	t.Cleanup(func() {
		client, err := mongo.Connect(options.Client().ApplyURI(mongoURI))
		if err != nil {
			return
		}
		defer func() { _ = client.Disconnect(context.Background()) }()
		_ = client.Database(destinationDatabase).Drop(context.Background())
	})
	var output strings.Builder
	code, err := RunGatewayMongoMigration(context.Background(), GatewayMongoMigrationOptions{
		ConfirmSourceDatabase:      "doops_gateway_mongo_migration_test",
		ConfirmDestinationDatabase: destinationDatabase,
	}, &output)
	if code != GatewayMongoMigrationExitOK || err != nil {
		t.Fatalf("migration command code=%d err=%v output=%s", code, err, output.String())
	}
	if !strings.Contains(output.String(), `"source_snapshot_sha256"`) {
		t.Fatalf("migration report is missing snapshot digest: %s", output.String())
	}
	code, err = RunGatewayMongoMigration(context.Background(), GatewayMongoMigrationOptions{
		ConfirmSourceDatabase:      "doops_gateway_mongo_migration_test",
		ConfirmDestinationDatabase: destinationDatabase,
	}, &output)
	if code == GatewayMongoMigrationExitOK || err == nil || !strings.Contains(err.Error(), "destination_not_empty") {
		t.Fatalf("occupied destination code=%d err=%v", code, err)
	}
}

func gatewayMongoDocumentValue(document bson.D, key string) any {
	for _, element := range document {
		if element.Key == key {
			return element.Value
		}
	}
	return nil
}

func TestGatewayMongoMigrationRejectsMissingPrimaryKey(t *testing.T) {
	source := gatewayMongoMigrationTestSource(t)
	target := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	if _, err := source.Exec("DROP TABLE credential_bundle_items"); err != nil {
		t.Fatalf("remove one source table: %v", err)
	}
	_, err := MigrateGatewayMySQLToMongoDB(ctx, source, target)
	if err == nil || !strings.Contains(err.Error(), "source_table_count_mismatch") {
		t.Fatalf("incomplete source error = %v, want source_table_count_mismatch", err)
	}
}

func TestGatewayMongoMigrationAllowsEmptyRetiredTableAndRejectsNonEmpty(t *testing.T) {
	source := gatewayMongoMigrationTestSource(t)
	target := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	if _, err := source.Exec("CREATE TABLE personal_asset_records (id VARCHAR(64) PRIMARY KEY)"); err != nil {
		t.Fatalf("create empty retired table: %v", err)
	}
	report, err := MigrateGatewayMySQLToMongoDB(ctx, source, target)
	if err != nil {
		t.Fatalf("migration with empty retired table failed: %v", err)
	}
	if report.TableRows["users"] != 1 {
		t.Fatalf("unexpected users count: %+v", report.TableRows)
	}

	_ = target.database.Drop(ctx)
	target2 := openGatewayMongoIntegrationStore(t)
	if _, err := source.Exec("INSERT INTO personal_asset_records (id) VALUES ('par-1')"); err != nil {
		t.Fatalf("seed retired table: %v", err)
	}
	_, err = MigrateGatewayMySQLToMongoDB(ctx, source, target2)
	if err == nil || !strings.Contains(err.Error(), "retired_table_non_empty") {
		t.Fatalf("non-empty retired table error = %v, want retired_table_non_empty", err)
	}
}

func TestGatewayMongoMigrationUpgradedMySQLRetiredAndArchivedTables(t *testing.T) {
	source := gatewayMongoMigrationTestSource(t)
	target := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	legacyDDLs := []string{
		"CREATE TABLE git_repos (id VARCHAR(64) PRIMARY KEY)",
		"CREATE TABLE inspection_plans (id BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE inspection_runs (id BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE inspection_items (id BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE inspection_receipts (item_id BIGINT NOT NULL, generation BIGINT NOT NULL, PRIMARY KEY (item_id, generation))",
		"CREATE TABLE inspection_scope (plan_id BIGINT NOT NULL, asset_id VARCHAR(128) NOT NULL, PRIMARY KEY (plan_id, asset_id))",
		"CREATE TABLE personal_asset_records (id VARCHAR(64) PRIMARY KEY)",
		"CREATE TABLE release_tickets (number BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE release_events (id BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE scheduler_jobs (id VARCHAR(64) PRIMARY KEY)",
		"CREATE TABLE scheduler_job_leases (job_id VARCHAR(64) PRIMARY KEY)",
		"CREATE TABLE scheduler_issues (id BIGINT PRIMARY KEY AUTO_INCREMENT)",
		"CREATE TABLE upgrade_operations (id VARCHAR(64) PRIMARY KEY, cluster VARCHAR(64) NOT NULL, instance VARCHAR(64) NOT NULL, status VARCHAR(32) NOT NULL)",
		"INSERT INTO upgrade_operations (id, cluster, instance, status) VALUES ('upg-1', 'zheyin', 'admin', 'succeeded'), ('upg-2', 'zheyin', 'admin', 'failed')",
	}
	for _, ddl := range legacyDDLs {
		if _, err := source.Exec(ddl); err != nil {
			t.Fatalf("prepare upgraded legacy schema (%s): %v", ddl, err)
		}
	}

	report, err := MigrateGatewayMySQLToMongoDB(ctx, source, target)
	if err != nil {
		t.Fatalf("migration with upgraded retired/archived tables failed: %v", err)
	}
	if got := report.TableRows["upgrade_operations"]; got != 2 {
		t.Fatalf("upgrade_operations migrated = %d, want 2", got)
	}
	if len(report.RetiredEmptyTables) != len(gatewayMongoRetiredEmptyTables) {
		t.Fatalf("retired empty tables = %v, want %d entries", report.RetiredEmptyTables, len(gatewayMongoRetiredEmptyTables))
	}
	if err := VerifyGatewayMongoMigration(ctx, report, target); err != nil {
		t.Fatalf("verify migrated upgraded database: %v", err)
	}
	if err := VerifyGatewayMongoRuntimeParity(ctx, report, target); err != nil {
		t.Fatalf("verify runtime parity on upgraded database: %v", err)
	}
	count, err := target.Collection("audit_events").CountDocuments(ctx, bson.D{{Key: "kind", Value: "source_row"}, {Key: "source.table", Value: "upgrade_operations"}})
	if err != nil || count != 2 {
		t.Fatalf("archived upgrade_operations source_row count = (%d, %v), want 2", count, err)
	}

	_ = target.database.Drop(ctx)
	target2 := openGatewayMongoIntegrationStore(t)
	if _, err := source.Exec("INSERT INTO inspection_items (id) VALUES (1)"); err != nil {
		t.Fatalf("seed inspection_items: %v", err)
	}
	if _, err := MigrateGatewayMySQLToMongoDB(ctx, source, target2); err == nil || !strings.Contains(err.Error(), "retired_table_non_empty: inspection_items") {
		t.Fatalf("non-empty inspection_items error = %v, want retired_table_non_empty: inspection_items", err)
	}
}

func TestGatewayMongoDataDirsCopyAndCleanup(t *testing.T) {
	source := t.TempDir()
	target := t.TempDir()
	if err := os.Remove(target); err != nil {
		t.Fatalf("prepare target: %v", err)
	}
	content := []byte("artifact-content")
	if err := os.MkdirAll(filepath.Join(source, "artifacts", "2026-12-07"), 0700); err != nil {
		t.Fatalf("create artifact dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "artifacts", "2026-12-07", "artifact.md"), content, 0600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	report, err := migrateGatewayMongoDataDirs(&GatewayMongoDataDirs{Source: source, Target: target})
	if err != nil {
		t.Fatalf("copy data dirs: %v", err)
	}
	if report.Files != 1 || report.Bytes != int64(len(content)) || report.SHA256 == "" {
		t.Fatalf("file report = %+v", report)
	}
	got, err := os.ReadFile(filepath.Join(target, "artifacts", "2026-12-07", "artifact.md"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("copied artifact = %q err=%v", got, err)
	}
}

func TestGatewayMongoDataDirsRequireSeparateNonNestedPaths(t *testing.T) {
	source := t.TempDir()
	for name, testCase := range map[string]struct {
		dirs *GatewayMongoDataDirs
		want string
	}{
		"source only": {
			dirs: &GatewayMongoDataDirs{Source: source},
			want: "data_dirs_pair_required",
		},
		"target only": {
			dirs: &GatewayMongoDataDirs{Target: filepath.Join(t.TempDir(), "target")},
			want: "data_dirs_pair_required",
		},
		"nested target": {
			dirs: &GatewayMongoDataDirs{Source: source, Target: filepath.Join(source, "target")},
			want: "target_data_dir_nested",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := migrateGatewayMongoDataDirs(testCase.dirs)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want %q", err, testCase.want)
			}
		})
	}
}
