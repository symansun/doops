package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/agent/api"
	"github.com/user/doops/agent/internal/dosql/datadiff"
	"github.com/user/doops/dosqlir"
	_ "modernc.org/sqlite"
)

type sqlCompareFakeAgent struct {
	cluster             string
	instance            string
	expectedCredID      string
	forbiddenCanary     string
	inspectPayload      interface{} // JSON-serializable inspect response
	legacyNoDataActions bool
	db                  *sql.DB

	mu              sync.Mutex
	calls           []string
	sawWrongPayload string
}

func startSQLCompareFakeAgent(t *testing.T, f *executionLifecycleFixture, cfg *sqlCompareFakeAgent) {
	t.Helper()
	conn := dialEnrolledTestAgent(t, f, cfg.cluster, cfg.instance)
	initialize := gatewayTestInitializeResult("kubernetes")
	initialize["capabilities"].(map[string]interface{})["protocols"].(map[string]interface{})[executionLifecycleProtocol] = executionLifecycleCapability()

	var writeMu sync.Mutex
	writeJSON := func(v interface{}) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteJSON(v)
	}

	done := make(chan struct{})
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("fake agent %s/%s did not stop", cfg.cluster, cfg.instance)
		}
	})

	go func() {
		defer close(done)
		for {
			var msg map[string]interface{}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			switch msg["method"] {
			case "initialize":
				_ = writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": msg["id"], "result": initialize})
			case "tools/call":
				params, _ := msg["params"].(map[string]interface{})
				toolName, _ := params["name"].(string)
				rawArgs, _ := json.Marshal(params["arguments"])
				cfg.mu.Lock()
				cfg.calls = append(cfg.calls, toolName)
				if cfg.forbiddenCanary != "" && strings.Contains(string(rawArgs), cfg.forbiddenCanary) {
					cfg.sawWrongPayload = "saw forbidden cross-target canary in " + toolName
				}
				cfg.mu.Unlock()

				reply := func(text string, isErr bool) {
					_ = writeJSON(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg["id"],
						"result": map[string]interface{}{
							"isError": isErr,
							"content": []map[string]interface{}{{"type": "text", "text": text}},
						},
					})
				}

				switch toolName {
				case "doops_credential_materialize":
					var matReq CredentialMaterializeRequest
					_ = json.Unmarshal(rawArgs, &matReq)
					if cfg.expectedCredID != "" && matReq.CredentialID != cfg.expectedCredID {
						cfg.mu.Lock()
						cfg.sawWrongPayload = fmt.Sprintf("received unexpected credential_id %s (want %s)", matReq.CredentialID, cfg.expectedCredID)
						cfg.mu.Unlock()
					}
					meta, _ := json.Marshal(CredentialMaterialization{
						CredentialID:    matReq.CredentialID,
						GrantID:         matReq.GrantID,
						VersionID:       matReq.VersionID,
						ResourceName:    credentialSecretName(matReq.CredentialID, matReq.GrantID),
						Namespace:       matReq.Scope.Namespace,
						SecretType:      "Opaque",
						Keys:            []string{"connection_uri"},
						ResourceVersion: "1",
						Status:          "verified",
					})
					reply(string(meta), false)

				case "doops_credential_cleanup":
					reply("cleaned", false)

				case "doops_agent_prompt":
					var pArgs api.AgentPromptParams
					_ = json.Unmarshal(rawArgs, &pArgs)
					for _, b := range pArgs.CredentialBindings {
						if cfg.expectedCredID != "" && b.CredentialID != cfg.expectedCredID {
							cfg.mu.Lock()
							cfg.sawWrongPayload = fmt.Sprintf("received unexpected binding credential_id %s", b.CredentialID)
							cfg.mu.Unlock()
						}
					}
					switch pArgs.SQLAction {
					case "inspect":
						b, _ := json.Marshal(cfg.inspectPayload)
						reply(string(b), false)
					case "data_probe", "data_chunk_checksums", "data_key_digests", "data_rows_by_keys":
						if cfg.legacyNoDataActions {
							reply(`dosql_action_unsupported: "`+pArgs.SQLAction+`" (use versions, history, inspect, diff, datadiff, status, migrate, backfill, or lint)`, true)
							continue
						}
						if cfg.db == nil {
							reply("dosql_connect_failed: test db not configured", true)
							continue
						}
						reader := &datadiff.SQLChunkReader{DB: cfg.db, Engine: "sqlite", Database: cfg.instance}
						switch pArgs.SQLAction {
						case "data_probe":
							var req dosqlir.DataProbeRequest
							_ = json.Unmarshal(pArgs.SQLDataDiffPayload, &req)
							res, err := reader.Probe(context.Background(), req)
							if err != nil {
								reply(err.Error(), true)
								continue
							}
							b, _ := json.Marshal(res)
							reply(string(b), false)
						case "data_chunk_checksums":
							var req dosqlir.DataChunkChecksumsRequest
							_ = json.Unmarshal(pArgs.SQLDataDiffPayload, &req)
							res, err := reader.ChunkChecksums(context.Background(), req)
							if err != nil {
								reply(err.Error(), true)
								continue
							}
							b, _ := json.Marshal(res)
							reply(string(b), false)
						case "data_key_digests":
							var req dosqlir.DataKeyDigestsRequest
							_ = json.Unmarshal(pArgs.SQLDataDiffPayload, &req)
							res, err := reader.KeyDigests(context.Background(), req)
							if err != nil {
								reply(err.Error(), true)
								continue
							}
							b, _ := json.Marshal(res)
							reply(string(b), false)
						case "data_rows_by_keys":
							var req dosqlir.DataFetchRowsRequest
							_ = json.Unmarshal(pArgs.SQLDataDiffPayload, &req)
							res, err := reader.FetchRowsByKeys(context.Background(), req)
							if err != nil {
								reply(err.Error(), true)
								continue
							}
							b, _ := json.Marshal(res)
							reply(string(b), false)
						}
					default:
						reply("unexpected sql_action: "+pArgs.SQLAction, true)
					}

				default:
					reply("ok", false)
				}
			}
		}
	}()
	waitForGatewayAgent(t, f.hub, cfg.cluster, cfg.instance)
}

func seedActiveDatabaseCredential(t *testing.T, f *executionLifecycleFixture, owner CreatedToken, name, cluster, instance, canaryURI string) CredentialResource {
	t.Helper()
	var resource CredentialResource
	body, _ := json.Marshal(map[string]interface{}{"name": name, "scope": "personal", "type": "opaque"})
	if err := json.Unmarshal(f.http(t, owner, http.MethodPost, "/v1/credentials", string(body), http.StatusOK), &resource); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: resource.ID,
		CreatedBy:    resource.OwnerID,
		Activate:     true,
		Payload:      json.RawMessage(fmt.Sprintf(`{"data":{"connection_uri":%q}}`, canaryURI)),
	}); err != nil {
		t.Fatal(err)
	}
	scope := CredentialGrantScope{Cluster: cluster, Instance: instance, Namespace: "apps", Use: CredentialUseDatabase}
	grantBody, _ := json.Marshal(map[string]interface{}{"scope": scope})
	f.http(t, owner, http.MethodPost, "/v1/credentials/"+resource.ID+"/grants", string(grantBody), http.StatusOK)
	return resource
}

func openCompareTestSQLite(t *testing.T, stmts ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("sqlite exec %q: %v", s, err)
		}
	}
	return db
}

func TestSQLCompareCrossTargetMigrationSchemaDataAuthAndRedaction(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("k", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{RequireAgentEnrollment: true, AgentLease: time.Hour})

	const (
		srcCanaryURI    = "mysql://root:CANARY_SRC_PW_111@10.0.1.10:3306/zhiyong_oilan"
		dstCanaryURI    = "mysql://root:CANARY_DST_PW_222@10.0.2.20:3306/zhiyong_zyj"
		rowSecretCanary = "CANARY_ROW_SECRET_999"
	)

	srcCred := seedActiveDatabaseCredential(t, f, f.admin, "oilan-db", "oilan", "oilan", srcCanaryURI)
	dstCred := seedActiveDatabaseCredential(t, f, f.admin, "zyj-db", "zyj", "zyj", dstCanaryURI)

	// Two completely independent SQLite DBs simulating network-isolated databases.
	ddl := `CREATE TABLE sys_menu (
		tenant_id TEXT NOT NULL,
		menu_code TEXT NOT NULL,
		title TEXT NOT NULL,
		api_secret TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (tenant_id, menu_code)
	)`
	srcDB := openCompareTestSQLite(t, ddl,
		`INSERT INTO sys_menu VALUES ('t1','home','Home','`+rowSecretCanary+`','2026-11-30')`,
		`INSERT INTO sys_menu VALUES ('t1','exam','Exam v2','`+rowSecretCanary+`','2026-11-30')`,
		`INSERT INTO sys_menu VALUES ('t1','ai_lab','AI Lab','`+rowSecretCanary+`','2026-11-30')`,
	)
	dstDB := openCompareTestSQLite(t, ddl,
		`INSERT INTO sys_menu VALUES ('t1','home','Home','`+rowSecretCanary+`','2026-10-01')`,
		`INSERT INTO sys_menu VALUES ('t1','exam','Exam v1','`+rowSecretCanary+`','2026-10-01')`,
	)

	srcInspect := map[string]interface{}{
		"mode":           "inspect",
		"bundle_version": dosqlir.BundleVersionV1,
		"credential":     "oilan-db",
		"server_version": "8.0.36",
		"capabilities":   dosqlir.BundleCapabilities{Tables: true, Views: true, Triggers: true, Migrations: true},
		"migrations": dosqlir.MigrationLedgerIR{
			LedgerKind: "flyway",
			Table:      "flyway_schema_history",
			Applied: []dosqlir.MigrationEntryIR{
				{Version: "1", Description: "init", Checksum: "111", Success: true},
				{Version: "2", Description: "add_score", Checksum: "222", Success: true},
				{Version: "3", Description: "add_ai_lab", Checksum: "333", Success: true},
			},
		},
		"schema": dosqlir.SchemaIR{
			Engine:        "mysql",
			Database:      "zhiyong_oilan",
			ServerVersion: "8.0.36",
			TableCount:    2,
			Tables: []dosqlir.TableIR{
				{
					Name: "users", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4",
					Columns: []dosqlir.ColumnIR{
						{Name: "id", Type: "bigint", Nullable: false},
						{Name: "score", Type: "int", Nullable: false, Default: "0"},
					},
					Indexes: []dosqlir.IndexIR{{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id"}}},
				},
				{
					Name: "ai_labs", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4",
					Columns: []dosqlir.ColumnIR{{Name: "id", Type: "bigint", Nullable: false}},
					Indexes: []dosqlir.IndexIR{{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id"}}},
				},
			},
		},
	}
	dstInspect := map[string]interface{}{
		"mode":           "inspect",
		"bundle_version": dosqlir.BundleVersionV1,
		"credential":     "zyj-db",
		"server_version": "5.7.44",
		"capabilities":   dosqlir.BundleCapabilities{Tables: true, Views: true, Triggers: true, Migrations: true},
		"migrations": dosqlir.MigrationLedgerIR{
			LedgerKind: "flyway",
			Table:      "flyway_schema_history",
			Applied: []dosqlir.MigrationEntryIR{
				{Version: "1", Description: "init", Checksum: "111", Success: true},
				{Version: "2", Description: "add_score", Checksum: "222", Success: true},
			},
		},
		"schema": dosqlir.SchemaIR{
			Engine:        "mysql",
			Database:      "zhiyong_zyj",
			ServerVersion: "5.7.44",
			TableCount:    1,
			Tables: []dosqlir.TableIR{
				{
					Name: "users", Kind: "TABLE", Engine: "InnoDB", Charset: "utf8mb4",
					Columns: []dosqlir.ColumnIR{
						{Name: "id", Type: "bigint(20)", Nullable: false}, // 5.7 display width should match 8.0 bigint!
					},
					Indexes: []dosqlir.IndexIR{{Name: "PRIMARY", Primary: true, Unique: true, Columns: []string{"id"}}},
				},
			},
		},
	}

	srcAgent := &sqlCompareFakeAgent{
		cluster: "oilan", instance: "oilan",
		expectedCredID:  srcCred.ID,
		forbiddenCanary: "CANARY_DST_PW_222",
		inspectPayload:  srcInspect,
		db:              srcDB,
	}
	dstAgent := &sqlCompareFakeAgent{
		cluster: "zyj", instance: "zyj",
		expectedCredID:  dstCred.ID,
		forbiddenCanary: "CANARY_SRC_PW_111",
		inspectPayload:  dstInspect,
		db:              dstDB,
	}
	startSQLCompareFakeAgent(t, f, srcAgent)
	startSQLCompareFakeAgent(t, f, dstAgent)

	// 1. Fail-closed authorization: user with grant on ONLY one target gets 403 and ZERO agent calls!
	onlySrcUser := f.user(t, "only-src", ScopeGrant{Cluster: "oilan", Instance: "oilan"})
	onlyDstUser := f.user(t, "only-dst", ScopeGrant{Cluster: "zyj", Instance: "zyj"})
	compareReqBody := `{
		"source": {"cluster":"oilan","instance":"oilan","database":"zhiyong_oilan"},
		"target": {"cluster":"zyj","instance":"zyj","database":"zhiyong_zyj"},
		"scopes": ["migrations","schema","data"],
		"options": {
			"data_tables": [{
				"table": "sys_menu",
				"key_columns": ["tenant_id","menu_code"],
				"ignore_columns": ["updated_at"]
			}]
		}
	}`
	f.http(t, onlySrcUser, http.MethodPost, "/v1/sql/compare", compareReqBody, http.StatusForbidden)
	f.http(t, onlyDstUser, http.MethodPost, "/v1/sql/compare", compareReqBody, http.StatusForbidden)
	if len(srcAgent.calls) != 0 || len(dstAgent.calls) != 0 {
		t.Fatalf("unauthorized request must not touch either agent: src=%v dst=%v", srcAgent.calls, dstAgent.calls)
	}

	// 2. Authorized user (platform admin OR dual-granted user) executes full 3-layer compare!
	dualUser := f.user(t, "dual-op", ScopeGrant{Cluster: "oilan", Instance: "oilan"})
	authDual, err := f.store.VerifyUserToken(dualUser.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(authDual.UserID, ScopeGrant{Cluster: "zyj", Instance: "zyj"}); err != nil {
		t.Fatal(err)
	}

	rawResp := f.http(t, dualUser, http.MethodPost, "/v1/sql/compare", compareReqBody, http.StatusOK)
	respStr := string(rawResp)

	// Secret canary isolation checks.
	for _, canary := range []string{"CANARY_SRC_PW_111", "CANARY_DST_PW_222", rowSecretCanary} {
		if strings.Contains(respStr, canary) {
			t.Fatalf("canary %q leaked into /v1/sql/compare response:\n%s", canary, respStr)
		}
	}
	if srcAgent.sawWrongPayload != "" || dstAgent.sawWrongPayload != "" {
		t.Fatalf("credential crossover detected: src=%q dst=%q", srcAgent.sawWrongPayload, dstAgent.sawWrongPayload)
	}

	var report dosqlir.CompareReport
	if err := json.Unmarshal(rawResp, &report); err != nil {
		t.Fatalf("decode CompareReport: %v\n%s", err, respStr)
	}
	if report.Verdict != "behind" {
		t.Fatalf("expected verdict=behind, got %q (summary=%q)", report.Verdict, report.Summary)
	}
	if report.CorrelationID == "" {
		t.Fatalf("expected non-empty correlation_id")
	}
	if report.MigrationDiff == nil || !report.MigrationDiff.Available || len(report.MigrationDiff.MissingInTarget) != 1 || report.MigrationDiff.MissingInTarget[0].Version != "3" {
		t.Fatalf("unexpected migration diff: %+v", report.MigrationDiff)
	}
	// MySQL 5.7 bigint(20) matched 8.0 bigint (no false modify on id!), only score column + ai_labs table added.
	if report.SchemaDiff == nil || len(report.SchemaDiff.Changes) != 2 {
		t.Fatalf("expected exactly 2 schema changes (add table ai_labs + add column score), got %+v", report.SchemaDiff)
	}
	if len(report.DataDiffs) != 1 || report.DataDiffs[0].MissingCount != 1 || report.DataDiffs[0].MismatchCount != 1 {
		t.Fatalf("unexpected data diff: %+v", report.DataDiffs)
	}
	if len(report.DataDiffs[0].RedactedColumns) != 1 || report.DataDiffs[0].RedactedColumns[0] != "api_secret" {
		t.Fatalf("expected api_secret redacted, got %+v", report.DataDiffs[0].RedactedColumns)
	}
	if !strings.Contains(report.SyncSQL, "ADD COLUMN") || !strings.Contains(report.SyncSQL, "CREATE TABLE") || !strings.Contains(report.SyncSQL, "INSERT INTO") {
		t.Fatalf("expected SyncSQL with DDL + UPSERT:\n%s", report.SyncSQL)
	}
	if strings.Contains(report.SyncSQL, "DELETE FROM") {
		t.Fatalf("SyncSQL must not emit DELETE by default:\n%s", report.SyncSQL)
	}

	// Verify audit trail recorded calls for both targets without leaking canaries.
	events, err := f.store.ListAuditFiltered(AuditFilter{UserID: authDual.UserID})
	if err != nil || len(events) < 2 {
		t.Fatalf("expected audit events for cross-target compare, got len=%d err=%v", len(events), err)
	}
	for _, ev := range events {
		joined := ev.CommandSummary + " " + ev.Error + " " + ev.Tail
		for _, canary := range []string{"CANARY_SRC_PW_111", "CANARY_DST_PW_222", rowSecretCanary} {
			if strings.Contains(joined, canary) {
				t.Fatalf("canary %q leaked into audit event: %+v", canary, ev)
			}
		}
	}

	// 3. Offline target returns 503 target_offline.
	f.http(t, f.admin, http.MethodPost, "/v1/sql/compare", `{
		"source": {"cluster":"oilan","instance":"oilan"},
		"target": {"cluster":"ghost","instance":"offline-1"}
	}`, http.StatusServiceUnavailable)
}

func TestSQLCompareOfflineBundlesAndLegacyAgentDegradation(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("q", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{RequireAgentEnrollment: true, AgentLease: time.Hour})

	legacyCred := seedActiveDatabaseCredential(t, f, f.admin, "legacy-db", "legacy", "node1", "mysql://u:p@127.0.0.1:3306/app")
	legacyAgent := &sqlCompareFakeAgent{
		cluster: "legacy", instance: "node1",
		expectedCredID:      legacyCred.ID,
		legacyNoDataActions: true,
		// Legacy Agent envelope: only {"mode":"inspect","schema":{...}} without bundle_version/capabilities/migrations
		inspectPayload: map[string]interface{}{
			"mode": "inspect",
			"schema": dosqlir.SchemaIR{
				Engine:   "mysql",
				Database: "app",
				Tables: []dosqlir.TableIR{{
					Name:    "orders",
					Kind:    "TABLE",
					Columns: []dosqlir.ColumnIR{{Name: "id", Type: "bigint", Nullable: false}},
				}},
			},
		},
	}
	startSQLCompareFakeAgent(t, f, legacyAgent)

	offlineSource := dosqlir.SchemaBundle{
		BundleVersion: dosqlir.BundleVersionV1,
		Source:        dosqlir.BundleSource{Engine: "mysql", Database: "app_ref"},
		Capabilities:  dosqlir.BundleCapabilities{Tables: true, Views: true, Triggers: true, Migrations: true},
		Schema: &dosqlir.SchemaIR{
			Engine:   "mysql",
			Database: "app_ref",
			Tables: []dosqlir.TableIR{{
				Name: "orders",
				Kind: "TABLE",
				Columns: []dosqlir.ColumnIR{
					{Name: "id", Type: "bigint", Nullable: false},
					{Name: "status", Type: "varchar(32)", Nullable: false, Default: "new"},
				},
			}},
		},
	}

	// 1. Offline bundle vs Legacy online Agent -> 200 OK with graceful degradation warnings!
	mixedReq, _ := json.Marshal(sqlCompareRequest{
		Source: sqlCompareEndpoint{Bundle: &offlineSource},
		Target: sqlCompareEndpoint{Cluster: "legacy", Instance: "node1", Database: "app"},
	})
	rawMixed := f.http(t, f.admin, http.MethodPost, "/v1/sql/compare", string(mixedReq), http.StatusOK)
	var mixedReport dosqlir.CompareReport
	if err := json.Unmarshal(rawMixed, &mixedReport); err != nil {
		t.Fatalf("decode mixed report: %v", err)
	}
	if mixedReport.Verdict != "behind" || len(mixedReport.Warnings) == 0 {
		t.Fatalf("expected verdict=behind with capability warnings, got verdict=%q warnings=%v", mixedReport.Verdict, mixedReport.Warnings)
	}
	if mixedReport.SchemaDiff == nil || len(mixedReport.SchemaDiff.Changes) != 1 || mixedReport.SchemaDiff.Changes[0].Object != "status" {
		t.Fatalf("expected 1 ADD COLUMN status change, got %+v", mixedReport.SchemaDiff)
	}

	// 2. Offline bundle vs Offline bundle (pure air-gapped) -> 200 OK!
	pureOffline, _ := json.Marshal(sqlCompareRequest{
		Source: sqlCompareEndpoint{Bundle: &offlineSource},
		Target: sqlCompareEndpoint{Bundle: &offlineSource},
	})
	rawSame := f.http(t, f.admin, http.MethodPost, "/v1/sql/compare", string(pureOffline), http.StatusOK)
	var sameReport dosqlir.CompareReport
	if err := json.Unmarshal(rawSame, &sameReport); err != nil {
		t.Fatal(err)
	}
	if sameReport.Verdict != "identical" {
		t.Fatalf("expected identical for same offline bundle, got %q", sameReport.Verdict)
	}

	// 3. Offline bundle + data scope -> 400 Bad Request!
	badOfflineData, _ := json.Marshal(sqlCompareRequest{
		Source:  sqlCompareEndpoint{Bundle: &offlineSource},
		Target:  sqlCompareEndpoint{Cluster: "legacy", Instance: "node1"},
		Scopes:  []string{"data"},
		Options: sqlCompareOptions{DataTables: []sqlCompareDataTable{{Table: "orders"}}},
	})
	f.http(t, f.admin, http.MethodPost, "/v1/sql/compare", string(badOfflineData), http.StatusBadRequest)

	// 4. Online data diff against legacy Agent -> 502 agent_datadiff_unsupported with upgrade hint!
	legacyDataReq := `{
		"source": {"cluster":"legacy","instance":"node1","database":"app"},
		"target": {"cluster":"legacy","instance":"node1","database":"app"},
		"scopes": ["data"],
		"options": {"data_tables":[{"table":"orders","key_column":"id"}]}
	}`
	rawLegacyErr := f.http(t, f.admin, http.MethodPost, "/v1/sql/compare", legacyDataReq, http.StatusBadGateway)
	if !strings.Contains(string(rawLegacyErr), "agent_datadiff_unsupported") || !strings.Contains(string(rawLegacyErr), "v0.3.85") {
		t.Fatalf("expected clear agent_datadiff_unsupported upgrade hint, got: %s", rawLegacyErr)
	}
}
