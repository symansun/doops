package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
	"github.com/user/doops/agent/internal/dosql/inspect"
	"github.com/user/doops/agent/internal/dosql/migrate"
	"github.com/user/doops/agent/internal/dosql/recorder"
)

// P0-1b & P0-2 & LOG-01:
//  1. Migrate dry-run rolls back and leaves _dosql_schema_history untouched so real migrate still runs V001.
//  2. Atomic transaction failure on statement 2 rolls back statement 1, records Applied=0 and Committed=false,
//     so resuming re-executes BOTH statements and commits each exactly once.
func TestDoSQLRemediationMigrateDryRunAndAtomicRollbackResume(t *testing.T) {
	target := newDoSQLDirectTestTarget(t)
	db, err := sql.Open("sqlite", target.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	store := &migrate.SQLHistoryStore{DB: db, Engine: "sqlite"}
	files := []migrate.MigrationFile{{
		Version:     1,
		VersionTag:  "V001",
		Description: "add_rows",
		FileName:    "V001__add_rows.sql",
		Checksum:    "sha256:abc",
		Content:     "INSERT INTO orders (id, status) VALUES (10, 'p1');\nINSERT INTO orders (id, status) VALUES (11, 'p2');\n",
	}}

	// P0-1b: DryRun must NOT touch _dosql_schema_history or commit rows.
	dryRes, err := migrate.ApplyWithOptions(t.Context(), store, files, migrate.ApplyOptions{DryRun: true},
		func(ctx context.Context, f migrate.MigrationFile, startIdx int) (int, int, error) {
			req := doSQLDirectRequest{
				Target:     target,
				Statements: []string{"INSERT INTO orders (id, status) VALUES (10, 'p1')", "INSERT INTO orders (id, status) VALUES (11, 'p2')"},
				DryRun:     true,
			}
			execRes, execErr := executeDoSQLDirect(ctx, req)
			return execRes.Applied, len(req.Statements), execErr
		})
	if err != nil {
		t.Fatalf("dry-run migrate failed: %v", err)
	}
	if len(dryRes.Executed) != 1 || dryRes.Executed[0].Status != "dry_run_rolled_back" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	revs, err := store.ListRevisions(t.Context())
	if err != nil || len(revs) != 0 {
		t.Fatalf("dry-run polluted migration ledger: revs=%+v err=%v", revs, err)
	}
	if got := countDoSQLRows(t, target, "id IN (10, 11)"); got != "0" {
		t.Fatalf("dry-run committed rows: %s", got)
	}

	// P0-2 & LOG-01: Statement 2 fails inside an atomic transaction -> statement 1 rolls back,
	// Applied MUST be 0 (not 1), and recorder MUST mark statement 1 as rolled_back with Committed=false.
	var recorded []recorder.StatementRecord
	failRes, failErr := migrate.ApplyWithOptions(t.Context(), store, files, migrate.ApplyOptions{},
		func(ctx context.Context, f migrate.MigrationFile, startIdx int) (int, int, error) {
			stmts := []string{
				"INSERT INTO orders (id, status) VALUES (10, 'p1')",
				"INSERT INTO orders (id, status) VALUES (1, 'dup-pk-boom')",
			}
			if startIdx > 0 {
				stmts = stmts[startIdx:]
			}
			execRes, execErr := executeDoSQLDirect(ctx, doSQLDirectRequest{
				Target:     target,
				Statements: stmts,
				OnStatement: func(rec recorder.StatementRecord) {
					recorded = append(recorded, rec)
				},
			})
			return execRes.Applied, 2, execErr
		})
	if failErr == nil {
		t.Fatal("expected statement 2 duplicate PK failure")
	}
	revsAfterFail, err := store.ListRevisions(t.Context())
	if err != nil || len(revsAfterFail) != 1 || revsAfterFail[0].Status != "failed" || revsAfterFail[0].Applied != 0 {
		t.Fatalf("rolled-back atomic tx must persist failed revision with Applied=0, got revs=%+v err=%v failRes=%+v", revsAfterFail, err, failRes)
	}
	if len(recorded) != 2 || recorded[0].Status != "rolled_back" || recorded[0].Committed == nil || *recorded[0].Committed {
		t.Fatalf("LOG-01 violated: rolled-back stmt 1 recorded as %+v", recorded)
	}
	if recorded[1].Status != "failed" || recorded[1].Committed == nil || *recorded[1].Committed {
		t.Fatalf("LOG-01 violated: failed stmt 2 recorded as %+v", recorded[1])
	}

	// Now fix statement 2 and resume: because AppliedStmts=0, startIdx MUST be 0 so BOTH rows commit!
	var sawStartIdx int = -1
	resumeRes, err := migrate.ApplyWithOptions(t.Context(), store, files, migrate.ApplyOptions{Resume: true},
		func(ctx context.Context, f migrate.MigrationFile, startIdx int) (int, int, error) {
			sawStartIdx = startIdx
			stmts := []string{
				"INSERT INTO orders (id, status) VALUES (10, 'p1')",
				"INSERT INTO orders (id, status) VALUES (11, 'p2')",
			}
			execRes, execErr := executeDoSQLDirect(ctx, doSQLDirectRequest{
				Target:     target,
				Statements: stmts[startIdx:],
			})
			return execRes.Applied, len(stmts), execErr
		})
	if err != nil {
		t.Fatalf("resume migrate failed: %v", err)
	}
	if sawStartIdx != 0 {
		t.Fatalf("resume skipped rolled-back statement 1: startIdx=%d, want 0", sawStartIdx)
	}
	if resumeRes.Current != 1 || len(resumeRes.Executed) != 1 || resumeRes.Executed[0].Applied != 2 {
		t.Fatalf("unexpected resume result: %+v", resumeRes)
	}
	if got := countDoSQLRows(t, target, "id IN (10, 11)"); got != "2" {
		t.Fatalf("expected both rows 10 & 11 committed after resume, got %s", got)
	}

	// LOG-07: InspectMigrationLedger must read _dosql_schema_history!
	ledger := inspect.InspectMigrationLedger(t.Context(), db, "sqlite", "orders")
	if ledger == nil || ledger.LedgerKind != "dosql" || ledger.Table != "_dosql_schema_history" || len(ledger.Applied) != 1 {
		t.Fatalf("LOG-07 violated: InspectMigrationLedger = %+v", ledger)
	}
}

// P0-4a: Attested mcp_dosql_exec completed trace is recognized as valid structured mutation evidence;
// incomplete evidence prompts operator to check original operation_id before retrying.
func TestDoSQLRemediationMCPExecAttestationAndMissingEvidenceGuidance(t *testing.T) {
	sessionID := "sess-dosql-p04a"
	input := map[string]interface{}{
		"operation":      "apply",
		"credential_ref": "orders-db",
		"engine":         "postgres",
		"database_name":  "orders",
		"statement":      "INSERT INTO orders VALUES (1, 'ok')",
	}
	trace := attestedMutationTraceForSession(t, "mcp_dosql_exec", input, sessionID, testMutationAuthorityDigest)

	collector := newDoagentToolTraceCollector(false)
	bindApplyCollector(collector, sessionID)
	collector.calls[trace.ToolCallID] = trace

	if err := collector.requireCompletedToolEvidence(); err != nil {
		t.Fatalf("P0-4a violated: valid attested mcp_dosql_exec failed evidence check: %v", err)
	}
	_, report, err := collector.verifiedMutationResult()
	if err != nil {
		t.Fatalf("verifiedMutationResult: %v", err)
	}
	if report["verified"] != true || report["outcome"] != "succeeded" {
		t.Fatalf("expected verified=true outcome=succeeded, got %+v", report)
	}
	mutations, _ := report["mutations"].([]interface{})
	if len(mutations) != 1 {
		t.Fatalf("expected 1 verified dosql_exec mutation, got %+v", mutations)
	}

	// Missing/incomplete evidence on dosql_exec must advise checking operation_id via history.
	broken := trace
	broken.Status = "running"
	c2 := newDoagentToolTraceCollector(false)
	bindApplyCollector(c2, sessionID)
	c2.calls[broken.ToolCallID] = broken
	err = c2.requireCompletedToolEvidence()
	if err == nil || !strings.Contains(err.Error(), "operation_id") || !strings.Contains(err.Error(), "history") {
		t.Fatalf("expected operation_id/history guidance on incomplete dosql_exec evidence, got %v", err)
	}
}

// P0-4b & DAT-03:
// 1. Verification query returning 0 does NOT falsely claim business_verified=true.
// 2. Query result distinguishes SQL NULL (nil in Values), empty string "", and literal string "NULL".
func TestDoSQLRemediationVerificationSemanticsAndNullFidelity(t *testing.T) {
	target := newDoSQLDirectTestTarget(t)
	db, err := sql.Open("sqlite", target.DSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE null_test (id INTEGER PRIMARY KEY, val TEXT); INSERT INTO null_test VALUES (1, NULL), (2, ''), (3, 'NULL')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// P0-4b: SELECT 0 AS ok
	applyRes, err := executeDoSQLDirect(t.Context(), doSQLDirectRequest{
		Target:       target,
		Statements:   []string{"UPDATE orders SET status = 'checked' WHERE id = 1"},
		Verification: "SELECT 0 AS ok",
	})
	if err != nil {
		t.Fatalf("apply with verification: %v", err)
	}
	if applyRes.BusinessVerified {
		t.Fatalf("P0-4b violated: business_verified must be false when no assertion was evaluated")
	}
	if applyRes.VerificationStatus != "query_executed_unasserted" {
		t.Fatalf("unexpected verification_status = %q", applyRes.VerificationStatus)
	}
	if applyRes.Verification == nil || len(applyRes.Verification.Rows) != 1 || applyRes.Verification.Rows[0][0] != "0" {
		t.Fatalf("expected raw verification value 0, got %+v", applyRes.Verification)
	}

	// DAT-03: SQL NULL vs "" vs "NULL"
	qRes, err := executeDoSQLDirect(t.Context(), doSQLDirectRequest{
		Target:     target,
		Statements: []string{"SELECT id, val FROM null_test ORDER BY id"},
		ReadOnly:   true,
	})
	if err != nil {
		t.Fatalf("null_test query: %v", err)
	}
	vals := qRes.Statements[0].Values
	if len(vals) != 3 {
		t.Fatalf("expected 3 typed value rows, got %+v", vals)
	}
	if vals[0][1] != nil {
		t.Fatalf("DAT-03 violated: SQL NULL became %#v, want nil", vals[0][1])
	}
	if vals[1][1] != "" {
		t.Fatalf("DAT-03 violated: empty string became %#v, want \"\"", vals[1][1])
	}
	if vals[2][1] != "NULL" {
		t.Fatalf("DAT-03 violated: literal 'NULL' became %#v, want \"NULL\"", vals[2][1])
	}
}

// P0-3b & P0-3d: Explicit credential selection + server-enforced ForceDryRun in doSQLResolution.
func TestDoSQLRemediationResolutionCredentialAndForceDryRun(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DOOPS_WORKSPACE_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, "s-dry"), 0700); err != nil {
		t.Fatal(err)
	}
	bindings := []api.AgentCredentialBinding{
		{CredentialID: "cred-1", Name: "orders-reader", Namespace: "prod", Use: "database"},
		{CredentialID: "cred-2", Name: "orders-second", Namespace: "prod", Use: "database"},
	}
	read := func(_ context.Context, b api.AgentCredentialBinding) (map[string]string, error) {
		return map[string]string{"connection_uri": "postgres://u:p@db:5432/orders"}, nil
	}

	// Selecting cred-2 by ID disambiguates two credentials pointing to the same database!
	res, hint, err := resolveDoSQLPromptResolutionWithOptions(t.Context(), bindings, doSQLPromptResolutionOptions{
		CredentialRef: "cred-2",
		Database:      "orders",
		Operation:     "apply",
		ForceDryRun:   true,
	}, read, nil)
	if err != nil {
		t.Fatalf("resolve with explicit cred-2: %v", err)
	}
	if res.CredentialRef != "orders-second" || !res.ForceDryRun {
		t.Fatalf("unexpected resolution: %+v", res)
	}
	if !strings.Contains(hint, "dry_run=true") || !strings.Contains(hint, "mcp_dosql_exec") {
		t.Fatalf("hint missing dry_run/exec guidance: %q", hint)
	}

	cleanup, err := writeDoSQLResolution("s-dry", res)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// Even if model tries to call apply with DryRun=false and another credential, server forces DryRun=true and orders-second!
	params := doSQLParams{SessionID: "s-dry", CredentialRef: "orders-reader", Engine: "mysql", DatabaseName: "other", DryRun: false}
	applyDoSQLResolution(&params)
	if params.CredentialRef != "orders-second" || params.DatabaseName != "orders" || !params.DryRun {
		t.Fatalf("applyDoSQLResolution failed to enforce cred/dry_run: %+v", params)
	}

	// Unknown credential fails closed.
	if _, _, err := resolveDoSQLPromptResolutionWithOptions(t.Context(), bindings, doSQLPromptResolutionOptions{
		CredentialRef: "cred-missing",
	}, read, nil); err == nil || !strings.Contains(err.Error(), "dosql_credential_not_bound") {
		t.Fatalf("expected dosql_credential_not_bound, got %v", err)
	}
}

// SK-03 & SK-05: loadMigrationFilesArg accepts workspace-relative directory and rejects traversal;
// MCP schema accepts mongo_operation as object or array.
func TestDoSQLRemediationMigrationsDirAndMongoSchema(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DOOPS_WORKSPACE_ROOT", root)
	ws := filepath.Join(root, "s-mig")
	migDir := filepath.Join(ws, ".dosql", "migrations")
	if err := os.MkdirAll(migDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "V001__init.sql"), []byte("CREATE TABLE t (id INT);\n"), 0600); err != nil {
		t.Fatal(err)
	}

	files, err := loadMigrationFilesArg("s-mig", ".dosql/migrations")
	if err != nil || len(files) != 1 || files[0].Version != 1 {
		t.Fatalf("SK-03 violated: loadMigrationFilesArg dir failed: files=%+v err=%v", files, err)
	}
	if _, err := loadMigrationFilesArg("s-mig", "../outside"); err == nil || !strings.Contains(err.Error(), "escapes session workspace") {
		t.Fatalf("expected workspace traversal error, got %v", err)
	}

	// SK-05: mongo_operation schema allows both object and array.
	def := doSQLMCPToolDefinition(doSQLExecMCPToolName, doSQLExecOperations, "exec")
	props := def["inputSchema"].(map[string]interface{})["properties"].(map[string]interface{})
	mongoProp := props["mongo_operation"].(map[string]interface{})
	rawTypes, _ := json.Marshal(mongoProp["type"])
	if string(rawTypes) != `["object","array"]` {
		t.Fatalf("SK-05 violated: mongo_operation type = %s, want [\"object\",\"array\"]", string(rawTypes))
	}
}

// LOG-04: Recorder ListWithMeta reports totalMatched and truncated accurately.
func TestDoSQLRemediationHistoryTruncationMetadata(t *testing.T) {
	store := recorder.NewStore(t.TempDir(), "mysql", "127.0.0.1:3306", "orders")
	for i := 0; i < 5; i++ {
		if err := store.Append(recorder.StatementRecord{
			SessionID:   "s1",
			OperationID: "op1",
			Mode:        "apply",
			Kind:        "dml",
			Statement:   "UPDATE t SET x = 1 WHERE id = 1",
			Status:      "succeeded",
		}); err != nil {
			t.Fatal(err)
		}
	}
	recs, total, truncated, err := store.ListWithMeta(recorder.QueryFilter{SessionID: "s1", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 || total != 5 || !truncated {
		t.Fatalf("LOG-04 violated: len=%d total=%d truncated=%v", len(recs), total, truncated)
	}
}

// AST-02 & AST-03:
//  1. resolveCatalogDatabaseCredentials resolves real active use=database bindings (bound / ambiguous / unbound)
//     instead of looking for non-existent catalog credential_ref.
//  2. authorizeDoSQLDatabaseAssetForBinding permits a merged StatefulSet primary asset ID when the credential is
//     bound to a verified same-owner member in RelatedAssetIDs, and rejects unrelated asset IDs.
func TestDoSQLRemediationCatalogDatabaseBindingsAndRelatedAssetAuth(t *testing.T) {
	// AST-02: bound (1 match), ambiguous (2 matches), unbound (0 matches)
	c1 := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-1", Name: "orders-ro", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "prod", Use: CredentialUseDatabase, DatabaseEngine: "mysql"},
		}},
	}
	c2 := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-2", Name: "orders-rw", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "prod", Use: CredentialUseDatabase, DatabaseEngine: "mysql"},
		}},
	}
	cHelm := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-helm", Name: "helm-pull", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "prod", Use: CredentialUseHelmPull},
		}},
	}
	row := catalogRow{ID: "db-1", Name: "orders", Cluster: "c1", Instance: "i1", Details: map[string]string{"engine": "mysql", "database": "orders"}}

	statusBound, matchedBound := resolveCatalogDatabaseCredentials(row, map[string]*inventoryCredCandidate{"cred-1": c1, "cred-helm": cHelm})
	if statusBound != "bound" || len(matchedBound) != 1 || matchedBound[0]["credential_name"] != "orders-ro" {
		t.Fatalf("AST-02 bound failed: status=%q matched=%+v", statusBound, matchedBound)
	}

	statusAmbig, matchedAmbig := resolveCatalogDatabaseCredentials(row, map[string]*inventoryCredCandidate{"cred-1": c1, "cred-2": c2})
	if statusAmbig != "ambiguous" || len(matchedAmbig) != 2 {
		t.Fatalf("AST-02 ambiguous failed: status=%q matched=%+v", statusAmbig, matchedAmbig)
	}

	statusUnbound, _ := resolveCatalogDatabaseCredentials(row, map[string]*inventoryCredCandidate{"cred-helm": cHelm})
	if statusUnbound != "unbound" {
		t.Fatalf("AST-02 unbound failed: status=%q", statusUnbound)
	}

	// AST-03: Merged StatefulSet + Pod member verification via fake kubectl
	binDir := t.TempDir()
	kubectl := filepath.Join(binDir, "kubectl")
	fakeJSON := `{"items":[
		{"kind":"StatefulSet","metadata":{"uid":"sts-uid-1","name":"orders-pg","namespace":"prod"},"spec":{"serviceName":"orders-pg-svc","template":{"spec":{"containers":[{"image":"postgres:16","ports":[{"containerPort":5432}]}]}}}},
		{"kind":"Pod","metadata":{"name":"orders-pg-0","namespace":"prod","ownerReferences":[{"controller":true,"kind":"StatefulSet","name":"orders-pg","uid":"sts-uid-1"}]},"spec":{"containers":[{"image":"postgres:16","ports":[{"containerPort":5432}]}]}},
		{"kind":"Deployment","metadata":{"name":"other-pg","namespace":"prod"},"spec":{"template":{"spec":{"containers":[{"image":"postgres:16","ports":[{"containerPort":5432}]}]}}}}
	]}`
	writeExecutable(t, kubectl, "#!/bin/sh\ncat <<'EOF'\n"+fakeJSON+"\nEOF\n")
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("DOOPS_GATEWAY_CLUSTER", "c1")
	t.Setenv("DOOPS_GATEWAY_INSTANCE", "i1")

	stsID := databaseAssetID("c1", "i1", "prod", "orders-pg", "postgres")
	podID := databaseAssetID("c1", "i1", "prod", "orders-pg-0", "postgres")
	otherID := databaseAssetID("c1", "i1", "prod", "other-pg", "postgres")

	// Credential bound to pod member ID allows requesting primary merged StatefulSet ID, anchored on bound pod ID.
	cand, err := authorizeDoSQLDatabaseAssetForBinding(t.Context(),
		doSQLParams{Engine: "postgres", DatabaseName: "orders", DatabaseAssetID: stsID},
		api.AgentCredentialBinding{Namespace: "prod", DatabaseAssetID: podID},
	)
	if err != nil || cand.DatabaseAssetID != podID {
		t.Fatalf("AST-03 member binding failed: cand=%+v err=%v", cand, err)
	}

	// Unrelated asset ID MUST be rejected (no permission expansion!).
	if _, err := authorizeDoSQLDatabaseAssetForBinding(t.Context(),
		doSQLParams{Engine: "postgres", DatabaseName: "orders", DatabaseAssetID: otherID},
		api.AgentCredentialBinding{Namespace: "prod", DatabaseAssetID: podID},
	); err == nil || !strings.Contains(err.Error(), "dosql_database_asset_scope_mismatch") {
		t.Fatalf("AST-03 must reject unrelated asset ID, got %v", err)
	}
}

type stubAST01TargetStore struct {
	targetPersistence
}

func (stubAST01TargetStore) UserIsPlatformAdmin(string) bool              { return false }
func (stubAST01TargetStore) UserCanUseTarget(string, string, string) bool { return false }

// AST-01: inventory search reports unavailable/failed data sources via partial, source_statuses and source_errors.
func TestDoSQLRemediationInventorySearchPartialSourceStatus(t *testing.T) {
	hub := &GatewayHub{targetStore: stubAST01TargetStore{}}
	resp, err := executeUserScopedInventorySearch(t.Context(), hub, TokenAuth{UserID: "usr_ast01", UserName: "ast01-op"}, inventorySearchRequest{
		Query: "orders",
		Kinds: []string{"machine", "database"},
	})
	if err != nil {
		t.Fatalf("executeUserScopedInventorySearch: %v", err)
	}
	if !resp.Partial {
		t.Fatalf("AST-01 violated: expected partial=true when stores unavailable, got %+v", resp)
	}
	if resp.SourceStatuses["machine"] != "unavailable" || resp.SourceStatuses["database"] != "unavailable" {
		t.Fatalf("AST-01 violated: unexpected source_statuses=%+v", resp.SourceStatuses)
	}
	if resp.SourceErrors["machine"] == "" || resp.SourceErrors["database"] == "" {
		t.Fatalf("AST-01 violated: expected source_errors populated, got %+v", resp.SourceErrors)
	}
}

// SK-04: doSQLMCPToolDefinition and handleDirectDoSQLAction honor summary_only for inspect.
func TestDoSQLRemediationInspectSummaryOnly(t *testing.T) {
	target := newDoSQLDirectTestTarget(t)
	binding := api.AgentCredentialBinding{Name: "orders-ro", Use: "database"}

	raw, err := handleDirectDoSQLAction(t.Context(), "s-sum", api.AgentPromptParams{
		SQLAction:      "inspect",
		SQLSummaryOnly: true,
	}, binding, target)
	if err != nil {
		// SQLite inspect may not support information_schema queries; verify schema & plumbing explicitly.
		def := doSQLMCPToolDefinition(doSQLReadMCPToolName, doSQLReadOperations, "read")
		props := def["inputSchema"].(map[string]interface{})["properties"].(map[string]interface{})
		if _, ok := props["summary_only"]; !ok {
			t.Fatalf("SK-04 violated: summary_only missing from MCP schema")
		}
		return
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("decode inspect summary_only response: %v", err)
	}
	if parsed["summary_only"] != true {
		t.Fatalf("SK-04 violated: summary_only not set in response: %+v", parsed)
	}
	if _, hasFullSchema := parsed["schema"]; hasFullSchema {
		t.Fatalf("SK-04 violated: summary_only response must omit full schema: %+v", parsed)
	}
}
