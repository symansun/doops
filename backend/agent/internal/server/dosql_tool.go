package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
)

const (
	doSQLReadMCPToolName = "read"
	doSQLExecMCPToolName = "exec"
)

// Unified DoSql MCP operations backed directly by the Go internal/dosql engine.
var (
	doSQLReadOperations         = []string{"query", "discover", "explore", "inspect", "diff", "datadiff", "status", "versions", "history", "lint"}
	doSQLExecOperations         = []string{"apply", "migrate", "backfill", "lint"}
	doSQLExecMutationOperations = []string{"apply", "migrate", "backfill"}
)

type doSQLStringList []string

// UnmarshalJSON accepts either a JSON string array (["a","b"]) or a
// comma/whitespace-separated string ("a,b") so LLM tool calls do not fail on
// minor type drift.
func (s *doSQLStringList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	if trimmed[0] == '"' {
		var single string
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return err
		}
		parts := strings.FieldsFunc(single, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == ' ' || r == '\t' || r == '\n'
		})
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		*s = out
		return nil
	}
	var arr []string
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return err
	}
	*s = arr
	return nil
}

type doSQLParams struct {
	SessionID        string          `json:"session_id"`
	Operation        string          `json:"operation"`
	CredentialRef    string          `json:"credential_ref"`
	DatabaseAssetID  string          `json:"database_asset_id"`
	EnvironmentID    string          `json:"environment_id"`
	ProjectID        string          `json:"project_id"`
	Engine           string          `json:"engine"`
	DatabaseName     string          `json:"database_name"`
	Statement        string          `json:"statement,omitempty"`
	Limit            int             `json:"limit,omitempty"`
	Verification     string          `json:"verification,omitempty"`
	DryRun           bool            `json:"dry_run,omitempty"`
	LockTimeout      string          `json:"lock_timeout,omitempty"`
	StatementTimeout string          `json:"statement_timeout,omitempty"`
	ReleaseTag       string          `json:"release_tag,omitempty"`
	Policy           string          `json:"policy,omitempty"`
	OverrideRules    []string        `json:"override_rules,omitempty"`
	OverrideReason   string          `json:"override_reason,omitempty"`
	Tables           []string        `json:"tables,omitempty"`
	SummaryOnly      bool            `json:"summary_only,omitempty"`
	DiffFrom         string          `json:"diff_from,omitempty"`
	DiffTo           string          `json:"diff_to,omitempty"`
	Migrations       string          `json:"migrations,omitempty"`
	Baseline         int64           `json:"baseline,omitempty"`
	Resume           bool            `json:"resume,omitempty"`
	Table            string          `json:"table,omitempty"`
	KeyColumn        string          `json:"key_column,omitempty"`
	SetClause        string          `json:"set,omitempty"`
	WhereClause      string          `json:"where,omitempty"`
	BatchSize        int64           `json:"batch_size,omitempty"`
	Throttle         string          `json:"throttle,omitempty"`
	StartAfter       int64           `json:"start_after,omitempty"`
	SourceDatabase   string          `json:"source_database,omitempty"`
	Columns          []string        `json:"columns,omitempty"`
	ChunkSize        int64           `json:"chunk_size,omitempty"`
	GenerateFix      bool            `json:"generate_fix,omitempty"`
	IncludeDeletes   bool            `json:"include_deletes,omitempty"`
	AllSessions      bool            `json:"all_sessions,omitempty"`
	Keywords         doSQLStringList `json:"keywords,omitempty"`
	MaxTables        int             `json:"max_tables,omitempty"`
	SampleRows       int             `json:"sample_rows,omitempty"`
	MongoOperation   json.RawMessage `json:"mongo_operation,omitempty"`
}

type doSQLSecret struct {
	Metadata struct {
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

func doSQLMCPToolDefinition(name string, operations []string, description string) map[string]interface{} {
	queryRequired := []string{"operation", "credential_ref", "engine", "database_name"}
	required := queryRequired
	if name == doSQLReadMCPToolName && containsDoSQLString(operations, "discover") {
		required = []string{"operation"}
	}
	properties := map[string]interface{}{
		"operation": map[string]interface{}{
			"type": "string", "enum": operations,
			"description": "DoSql operation to run. Use discover first to list database candidates and bound credentials, then explore (with keywords) to locate tables/columns/sample rows in ONE call, then query.",
		},
		"credential_ref": map[string]interface{}{
			"type": "string", "description": "Use the bound credential resource name or credential_id. grant_id and version_id are audit metadata and must not be used here.",
		},
		"database_asset_id": map[string]interface{}{"type": "string", "description": "Optional discovered database asset ID when disambiguating multiple targets."},
		"environment_id":    map[string]interface{}{"type": "string"},
		"project_id":        map[string]interface{}{"type": "string"},
		"engine": map[string]interface{}{
			"type": "string", "enum": []string{"mysql", "postgres", "kingbase", "opengauss", "mongodb", "oracle", "mssql"},
			"description": "Database engine type (kingbase/opengauss use the PostgreSQL wire driver).",
		},
		"database_name": map[string]interface{}{"type": "string", "description": "Target database/schema name."},
		"statement":     map[string]interface{}{"type": "string", "description": "SQL text for query, apply, or lint operations (use 'statement', not 'sql')."},
		"limit":         map[string]interface{}{"type": "integer", "description": "Optional row limit hint (server still caps read queries at 200 rows)."},
		"verification":  map[string]interface{}{"type": "string", "description": "Optional read-only SQL query run after apply to verify the change."},
		"dry_run":       map[string]interface{}{"type": "boolean", "description": "Preview apply/backfill without committing changes."},
		"lock_timeout":  map[string]interface{}{"type": "string", "description": "Per-request lock wait timeout (e.g. '5s')."},
		"statement_timeout": map[string]interface{}{
			"type": "string", "description": "Per-request statement execution timeout (e.g. '60s').",
		},
		"release_tag":     map[string]interface{}{"type": "string", "description": "Optional release label recorded in migrate/apply history."},
		"policy":          map[string]interface{}{"type": "string", "description": "Optional inline .dosql/policy.yaml override for lint/apply/migrate."},
		"override_rules":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Policy rule names explicitly overridden with override_reason."},
		"override_reason": map[string]interface{}{"type": "string", "description": "Audit reason required when override_rules is set."},
		"tables":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional table allowlist to narrow inspect/diff output on large databases."},
		"summary_only":    map[string]interface{}{"type": "boolean", "description": "Return compact summary without full column/index details."},
		"diff_from":       map[string]interface{}{"type": "string", "description": "Baseline schema ref for diff: 'latest', 'live', or 'v<N>'."},
		"diff_to":         map[string]interface{}{"type": "string", "description": "Target schema ref for diff: 'live', 'latest', or 'v<N>'."},
		"migrations":      map[string]interface{}{"type": "string", "description": "Workspace-relative migrations directory (e.g. '.dosql/migrations') or JSON MigrationFile array for migrate/status."},
		"baseline":        map[string]interface{}{"type": "integer", "description": "Baseline migration version for legacy databases."},
		"resume":          map[string]interface{}{"type": "boolean", "description": "Resume migrate after a partial failure."},
		"table":           map[string]interface{}{"type": "string", "description": "Single target table name for backfill or datadiff."},
		"key_column":      map[string]interface{}{"type": "string", "description": "Integer primary-key cursor column for backfill or datadiff."},
		"set":             map[string]interface{}{"type": "string", "description": "SET expression for backfill (e.g. 'status = 1')."},
		"where":           map[string]interface{}{"type": "string", "description": "Optional WHERE filter for backfill."},
		"batch_size":      map[string]interface{}{"type": "integer", "description": "Rows per batch transaction for backfill."},
		"throttle":        map[string]interface{}{"type": "string", "description": "Sleep duration between backfill batches (e.g. '100ms')."},
		"start_after":     map[string]interface{}{"type": "integer", "description": "Resume backfill after this key_column value."},
		"source_database": map[string]interface{}{"type": "string", "description": "Source bound database name for datadiff comparison."},
		"columns":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional column list for datadiff."},
		"chunk_size":      map[string]interface{}{"type": "integer", "description": "Rows per hash chunk for datadiff."},
		"generate_fix":    map[string]interface{}{"type": "boolean", "description": "Generate reconciling SQL statements in datadiff output."},
		"include_deletes": map[string]interface{}{"type": "boolean", "description": "Explicitly include DELETE statements for extra target rows when generate_fix is true (default false)."},
		"all_sessions":    map[string]interface{}{"type": "boolean", "description": "Include all sessions when querying history/versions."},
		"keywords":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Optional keywords for operation=explore to rank matching tables, comments, and columns in ONE call."},
		"max_tables":      map[string]interface{}{"type": "integer", "description": "Optional maximum matched tables returned by operation=explore (default 5, max 10)."},
		"sample_rows":     map[string]interface{}{"type": "integer", "description": "Optional redacted sample rows per matched table for operation=explore (default 1, max 3)."},
		"mongo_operation": map[string]interface{}{"type": []string{"object", "array"}, "description": "Structured MongoDB operation document or array of documents when engine='mongodb'."},
	}
	schema := map[string]interface{}{
		"type": "object", "additionalProperties": false, "required": required, "properties": properties,
	}
	if name == doSQLReadMCPToolName && containsDoSQLString(operations, "discover") {
		schema["oneOf"] = []interface{}{
			map[string]interface{}{
				"properties": map[string]interface{}{"operation": map[string]interface{}{"const": "discover"}},
				"required":   []string{"operation"},
			},
			map[string]interface{}{
				"properties": map[string]interface{}{"operation": map[string]interface{}{"const": "explore"}},
				"required":   []string{"operation", "credential_ref"},
			},
			map[string]interface{}{
				"properties": map[string]interface{}{"operation": map[string]interface{}{"enum": []string{"query", "inspect", "diff", "datadiff", "status", "versions", "history", "lint"}}},
				"required":   queryRequired,
			},
		}
	}
	return map[string]interface{}{
		"name": name, "description": description,
		"inputSchema": schema,
	}
}

func callDoSQLTool(ctx context.Context, request k8sMCPRequest, boundSessionID string) api.JSONRPCResponse {
	var call k8sMCPToolCall
	if err := json.Unmarshal(request.Params, &call); err != nil {
		return mcpErrorResponse(request.ID, -32602, "invalid tools/call params")
	}
	allowedOps := doSQLReadOperations
	if call.Name == doSQLExecMCPToolName {
		allowedOps = doSQLExecOperations
	}
	if !k8sMCPOperationAllowed(call.Arguments, allowedOps) {
		return doSQLMCPErrorResponse(request.ID, -32602, "unsupported SQL operation"+mcpAllowedOperationsSuffix(allowedOps))
	}
	bound, err := bindK8SMCPSession(call.Arguments, boundSessionID)
	if err != nil {
		return doSQLMCPErrorResponse(request.ID, -32602, err.Error())
	}
	result, err := handleDoSQLTool(ctx, bound)
	if err != nil {
		if errors.Is(err, errExecutionOutcomeUnknown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return mcpErrorResponse(request.ID, -32008, errExecutionOutcomeUnknown.Error())
		}
		return buildToolErrorResponse(request.ID, "dosql: "+sanitizeSecretText(err.Error()))
	}
	resObj := map[string]interface{}{
		"content": []interface{}{map[string]interface{}{"type": "text", "text": result}},
		"isError": false,
	}
	if call.Name == doSQLExecMCPToolName {
		facts := map[string]interface{}{
			"executionStarted": true,
			"phase":            "execution",
		}
		var parsed map[string]interface{}
		if json.Unmarshal([]byte(result), &parsed) == nil {
			if opID, ok := parsed["operation_id"].(string); ok && strings.TrimSpace(opID) != "" {
				facts["operationId"] = opID
			}
			if mode, ok := parsed["mode"].(string); ok && strings.TrimSpace(mode) != "" {
				facts["mode"] = mode
			}
			if engine, ok := parsed["engine"].(string); ok && strings.TrimSpace(engine) != "" {
				facts["engine"] = engine
			}
			if dbName, ok := parsed["database"].(string); ok && strings.TrimSpace(dbName) != "" {
				facts["database"] = dbName
			}
			if inner, ok := parsed["result"].(map[string]interface{}); ok {
				if committed, ok := inner["committed"].(bool); ok {
					facts["committed"] = committed
				}
				if dryRun, ok := inner["dry_run"].(bool); ok {
					facts["dryRun"] = dryRun
				}
				if verStatus, ok := inner["verification_status"].(string); ok && verStatus != "" {
					facts["verificationStatus"] = verStatus
				}
				if bizVerified, ok := inner["business_verified"].(bool); ok {
					facts["businessVerified"] = bizVerified
				}
			}
		}
		resObj["structuredContent"] = facts
	}
	return api.JSONRPCResponse{JSONRPC: "2.0", ID: request.ID, Result: resObj}
}

// The executor's own reason is the only actionable signal for the caller; a bare
// category hides approval, credential and syntax failures behind one code.
func doSQLFailure(category, reason string) error {
	reason = strings.Join(strings.Fields(sanitizeSecretText(reason)), " ")
	if reason == "" {
		return errors.New(category)
	}
	if len(reason) > 400 {
		reason = truncateUTF8Bytes(reason, 400)
	}
	return fmt.Errorf("%s: %s", category, reason)
}

func doSQLMCPErrorResponse(id interface{}, code int, message string) api.JSONRPCResponse {
	return api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: code, Message: "dosql: " + message}}
}

// executeDoSQLMCPDirect runs MCP read/exec operations directly through the
// unified Go internal/dosql engine, eliminating the 4-hop Node+K8s Job path.
func executeDoSQLMCPDirect(ctx context.Context, params doSQLParams, binding api.AgentCredentialBinding) (string, error) {
	sqlText := strings.TrimSpace(params.Statement)
	if sqlText == "" && len(params.MongoOperation) > 0 {
		sqlText = strings.TrimSpace(string(params.MongoOperation))
	}
	promptArgs := api.AgentPromptParams{
		SessionID:                 params.SessionID,
		Skill:                     "dosql",
		CredentialBindings:        []api.AgentCredentialBinding{binding},
		SQLDatabase:               params.DatabaseName,
		SQL:                       sqlText,
		SQLVerification:           params.Verification,
		SQLDryRun:                 params.DryRun,
		SQLLockTimeout:            params.LockTimeout,
		SQLStatementTimeout:       params.StatementTimeout,
		SQLReleaseTag:             params.ReleaseTag,
		SQLPolicy:                 params.Policy,
		SQLOverrideRules:          params.OverrideRules,
		SQLOverrideReason:         params.OverrideReason,
		SQLTables:                 params.Tables,
		SQLSummaryOnly:            params.SummaryOnly,
		SQLDatabaseAssetID:        params.DatabaseAssetID,
		SQLDiffFrom:               params.DiffFrom,
		SQLDiffTo:                 params.DiffTo,
		SQLMigrations:             params.Migrations,
		SQLBaseline:               params.Baseline,
		SQLResume:                 params.Resume,
		SQLBackfillTable:          params.Table,
		SQLBackfillKey:            params.KeyColumn,
		SQLBackfillSet:            params.SetClause,
		SQLBackfillWhere:          params.WhereClause,
		SQLBackfillBatch:          params.BatchSize,
		SQLBackfillThrottle:       params.Throttle,
		SQLBackfillStartID:        params.StartAfter,
		SQLDataDiffSource:         params.SourceDatabase,
		SQLDataDiffTable:          params.Table,
		SQLDataDiffKey:            params.KeyColumn,
		SQLDataDiffColumns:        params.Columns,
		SQLDataDiffChunk:          params.ChunkSize,
		SQLDataDiffFix:            params.GenerateFix,
		SQLDataDiffIncludeDeletes: params.IncludeDeletes,
		SQLAllSessions:            params.AllSessions,
		SQLExploreKeywords:        []string(params.Keywords),
		SQLExploreMaxTables:       params.MaxTables,
		SQLExploreSampleRows:      params.SampleRows,
	}
	if params.Operation == "datadiff" {
		// Datadiff compares two bound databases on the same target; attach all
		// session bindings so the source database can be resolved too.
		if all, leaseErr := loadDoSQLCredentialBindings(params.SessionID); leaseErr == nil && len(all) > 0 {
			promptArgs.CredentialBindings = all
		}
	}
	switch params.Operation {
	case "query":
		promptArgs.Operation = "ask"
	case "apply":
		promptArgs.Operation = "apply"
	case "explore", "inspect", "diff", "datadiff", "status", "versions", "history", "lint":
		promptArgs.Operation = "ask"
		promptArgs.SQLAction = params.Operation
	case "migrate", "backfill":
		promptArgs.Operation = "apply"
		promptArgs.SQLAction = params.Operation
	default:
		return "", errors.New("dosql_operation_invalid")
	}
	return handleDirectDoSQLPrompt(ctx, params.SessionID, promptArgs)
}

func handleDoSQLTool(ctx context.Context, raw json.RawMessage) (string, error) {
	var params doSQLParams
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&params); err != nil {
		msg := sanitizeSecretText(err.Error())
		if strings.Contains(msg, `unknown field "sql"`) {
			msg += `; use field "statement" for SQL text`
		}
		return "", fmt.Errorf("invalid SQL request: %s", msg)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return "", fmt.Errorf("invalid SQL request: trailing data after JSON object")
	}
	if params.SessionID == "" || params.Operation == "" {
		return "", errors.New("dosql_request_invalid: session_id and operation are required")
	}
	if params.Operation == "discover" {
		return discoverDatabaseCandidatesForSession(ctx, params.SessionID)
	}
	if params.Operation != "" {
		applyDoSQLResolution(&params)
	}
	if params.CredentialRef == "" {
		return "", errors.New("dosql_request_invalid: credential_ref is required (pass bound credential resource name or call operation=discover first)")
	}
	params.Engine = strings.ToLower(strings.TrimSpace(params.Engine))
	if normalized, ok := doSQLSchemeEngine[params.Engine]; ok {
		params.Engine = normalized
	}
	if params.Operation == "explore" {
		// Explore can infer engine & bound database directly from the credential URI;
		// treat placeholder catalog names like information_schema/* as omitted so
		// explore inspects the credential's bound database and lists sibling DBs.
		switch strings.ToLower(strings.TrimSpace(params.DatabaseName)) {
		case "", "*", "information_schema", "pg_catalog":
			params.DatabaseName = ""
		default:
			if !validDatabaseName(params.DatabaseName) {
				return "", fmt.Errorf("dosql_request_invalid: database_name %q is invalid", params.DatabaseName)
			}
		}
		if params.Engine != "" && params.Engine != "mysql" && params.Engine != "postgres" && params.Engine != "mongodb" && params.Engine != "oracle" && params.Engine != "mssql" {
			return "", fmt.Errorf("dosql_engine_invalid: %q (supported: mysql, postgres, kingbase, opengauss, mongodb, oracle, mssql)", params.Engine)
		}
	} else {
		if params.DatabaseName == "" || !validDatabaseName(params.DatabaseName) {
			return "", fmt.Errorf("dosql_request_invalid: database_name %q is missing or invalid", params.DatabaseName)
		}
		if params.Engine == "" && (params.Operation == "query" || params.Operation == "inspect") {
			// Read-only query/inspect can infer engine directly from the credential URI.
		} else if params.Engine != "mysql" && params.Engine != "postgres" && params.Engine != "mongodb" && params.Engine != "oracle" && params.Engine != "mssql" {
			return "", fmt.Errorf("dosql_engine_invalid: %q (supported: mysql, postgres, kingbase, opengauss, mongodb, oracle, mssql)", params.Engine)
		}
	}
	switch params.Operation {
	case "query", "explore", "inspect", "diff", "datadiff", "status", "versions", "history", "lint", "apply", "migrate", "backfill":
	default:
		return "", errors.New("dosql_operation_invalid")
	}
	var ephemeralLeaseID string
	binding, err := authorizedDoSQLCredential(params.SessionID, params.CredentialRef)
	if err != nil {
		// In ordinary ask sessions without pre-materialized .doops-dosql-bindings,
		// strictly read-only operations may acquire an ephemeral Gateway-audited
		// runtime-only lease (0600 temp file, zero K8s Secrets touched) and release
		// it immediately when this call finishes.
		if containsDoSQLString(doSQLReadOperations, params.Operation) && params.Operation != "discover" {
			acquired, acqErr := callLocalDoSQLReadAcquire(ctx, params.SessionID, params.Operation, params.CredentialRef, false)
			if acqErr == nil && acquired.LeaseID != "" && acquired.Binding.CredentialID != "" {
				binding = acquired.Binding
				ephemeralLeaseID = acquired.LeaseID
				err = nil
			}
		}
		if err != nil {
			return "", err
		}
	}
	if params.Engine == "" && strings.TrimSpace(binding.DatabaseEngine) != "" {
		eng := strings.ToLower(strings.TrimSpace(binding.DatabaseEngine))
		if normalized, ok := doSQLSchemeEngine[eng]; ok {
			eng = normalized
		}
		params.Engine = eng
	}
	if ephemeralLeaseID != "" {
		var opErr error
		defer func() {
			status := "success"
			errText := ""
			if opErr != nil {
				status = "error"
				errText = opErr.Error()
			}
			callLocalDoSQLReadRelease(params.SessionID, ephemeralLeaseID, status, errText)
		}()
		if !validDatabaseCredentialKeys(params.Engine, binding.Keys) {
			opErr = fmt.Errorf("dosql_credential_keys_invalid: engine=%q requires connection_uri (or SPRING_DATASOURCE_* for mysql), credential has keys=%v", params.Engine, binding.Keys)
			return "", opErr
		}
		if params.DatabaseAssetID != "" || binding.DatabaseAssetID != "" {
			candidate, aErr := authorizeDoSQLDatabaseAssetForBinding(ctx, params, binding)
			if aErr != nil {
				opErr = aErr
				return "", opErr
			}
			params.DatabaseAssetID = candidate.DatabaseAssetID
		}
		out, execErr := executeDoSQLMCPDirect(ctx, params, binding)
		opErr = execErr
		return out, execErr
	}
	if !validDatabaseCredentialKeys(params.Engine, binding.Keys) {
		return "", fmt.Errorf("dosql_credential_keys_invalid: engine=%q requires connection_uri (or SPRING_DATASOURCE_* for mysql), credential has keys=%v", params.Engine, binding.Keys)
	}
	if params.DatabaseAssetID != "" || binding.DatabaseAssetID != "" {
		candidate, err := authorizeDoSQLDatabaseAssetForBinding(ctx, params, binding)
		if err != nil {
			return "", err
		}
		params.DatabaseAssetID = candidate.DatabaseAssetID
	}
	// Route directly through the unified Go internal/dosql engine unless an
	// explicit legacy DOSQL_NODE override is set for query compatibility tests.
	if params.Operation != "query" || strings.TrimSpace(os.Getenv("DOSQL_NODE")) == "" {
		return executeDoSQLMCPDirect(ctx, params, binding)
	}
	if params.DatabaseAssetID == "" {
		candidate, err := authorizeDoSQLDatabaseAsset(ctx, params, binding.Namespace)
		if err != nil {
			return "", err
		}
		params.DatabaseAssetID = candidate.DatabaseAssetID
	}
	if strings.TrimSpace(params.EnvironmentID) == "" {
		params.EnvironmentID = strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_CLUSTER"))
	}
	if strings.TrimSpace(params.ProjectID) == "" {
		params.ProjectID = strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_INSTANCE"))
	}
	if err := validateDoSQLSecretBinding(ctx, binding); err != nil {
		return "", err
	}
	workspace, err := resolveSessionWorkspaceDir(params.SessionID)
	if err != nil {
		return "", err
	}
	operationID := "dbop_" + randomDoSQLID()
	artifactRoot := filepath.Join(workspace, ".dosql")
	operationDir := filepath.Join(artifactRoot, "operations")
	if err := os.MkdirAll(operationDir, 0700); err != nil {
		return "", errors.New("dosql_artifact_root_unavailable")
	}
	journalPath := filepath.Join(operationDir, operationID+".journal.jsonl")
	evidencePath := filepath.Join(operationDir, operationID+".evidence.json")
	tmpDir, err := os.MkdirTemp(filepath.Join(workspace, ".dosql"), "request-")
	if err != nil {
		return "", errors.New("dosql_request_workspace_unavailable")
	}
	defer os.RemoveAll(tmpDir)
	inputPath := filepath.Join(tmpDir, "request.json")
	outputPath := filepath.Join(tmpDir, "response.json")
	request, env, err := buildDoSQLExecutionRequest(params, binding, operationID, journalPath, evidencePath)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return "", errors.New("dosql_request_encode_failed")
	}
	if err := os.WriteFile(inputPath, encoded, 0600); err != nil {
		return "", errors.New("dosql_request_write_failed")
	}
	node := os.Getenv("DOSQL_NODE")
	if node == "" {
		node = "node"
	}
	script := os.Getenv("DOSQL_SCRIPT")
	if script == "" {
		script = "/app/skills/dosql/scripts/dosql-agent.mjs"
	}
	command := exec.CommandContext(ctx, node, script, params.Operation, "--input", inputPath, "--output", outputPath)
	command.Dir = workspace
	command.Env = append(os.Environ(), env...)
	output, runErr := command.CombinedOutput()
	if runErr != nil && ctx.Err() != nil {
		return "", errExecutionOutcomeUnknown
	}
	responseBytes, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		if runErr != nil {
			return "", doSQLFailure("dosql_execution_failed", string(output))
		}
		return "", errors.New("dosql_response_missing")
	}
	var response struct {
		Status string                 `json:"status"`
		Result map[string]interface{} `json:"result"`
		Error  map[string]interface{} `json:"error"`
	}
	if err := json.Unmarshal(responseBytes, &response); err != nil {
		return "", errors.New("dosql_response_invalid")
	}
	if runErr != nil || response.Status != "succeeded" {
		message, _ := response.Error["message"].(string)
		if strings.TrimSpace(message) == "" {
			message = string(output)
		}
		return "", doSQLFailure("dosql_execution_failed", message)
	}
	if status, _ := response.Result["status"].(string); status != "verified" {
		return "", errors.New("dosql_verification_failed")
	}
	return doSQLResultSummary(response.Result, operationID, journalPath, evidencePath), nil
}

type doSQLDatabaseCandidate struct {
	DatabaseAssetID string   `json:"database_asset_id"`
	RelatedAssetIDs []string `json:"related_asset_ids,omitempty"`
	Cluster         string   `json:"cluster,omitempty"`
	Instance        string   `json:"instance,omitempty"`
	Namespace       string   `json:"namespace"`
	Service         string   `json:"service"`
	Engine          string   `json:"engine"`
	Host            string   `json:"host"`
	Port            int      `json:"port,omitempty"`
	DatabaseName    string   `json:"database_name,omitempty"`
	Status          string   `json:"status"`
	Source          string   `json:"source"`
}

// discoverDatabaseCandidateList inspects only non-secret Kubernetes metadata.
// It never reads Secret values; credentials are required for an actual
// database connection after the user selects a candidate.
func discoverDatabaseCandidateList(ctx context.Context) (string, string, []doSQLDatabaseCandidate, error) {
	objects, err := databaseDiscoveryObjects(ctx)
	if err != nil {
		return "", "", nil, err
	}
	cluster := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_CLUSTER"))
	instance := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_INSTANCE"))
	seen := map[string]doSQLDatabaseCandidate{}
	for _, item := range objects {
		candidate, ok := databaseDiscoveryCandidate(item, cluster, instance)
		if ok {
			seen[strings.Join([]string{candidate.Namespace, candidate.Service, candidate.Engine}, "/")] = candidate
		}
	}
	items := make([]doSQLDatabaseCandidate, 0, len(seen))
	for _, value := range seen {
		items = append(items, value)
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.Join([]string{items[i].Namespace, items[i].Service, items[i].Engine}, "/") < strings.Join([]string{items[j].Namespace, items[j].Service, items[j].Engine}, "/")
	})
	return cluster, instance, items, nil
}

func databaseDiscoveryObjects(ctx context.Context) ([]map[string]interface{}, error) {
	command := exec.CommandContext(ctx, "kubectl", "get", "pods,services,deployments,statefulsets", "--all-namespaces", "--output", "json")
	output, err := command.Output()
	if err != nil {
		return nil, errors.New("dosql_discovery_unavailable")
	}
	var list struct {
		Items []map[string]interface{} `json:"items"`
	}
	if err := json.Unmarshal(output, &list); err != nil {
		return nil, errors.New("dosql_discovery_invalid")
	}
	return list.Items, nil
}

func databaseDiscoveryCandidate(item map[string]interface{}, cluster, instance string) (doSQLDatabaseCandidate, bool) {
	metadata, _ := item["metadata"].(map[string]interface{})
	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	if namespace == "" || name == "" {
		return doSQLDatabaseCandidate{}, false
	}
	engine := detectDatabaseEngine(item)
	if engine == "" {
		return doSQLDatabaseCandidate{}, false
	}
	databaseName := detectDatabaseName(item, engine)
	port := detectDatabasePort(item, engine)
	status := "candidate"
	if databaseName == "" {
		status = "needs_database_name_or_credential"
	}
	return doSQLDatabaseCandidate{
		DatabaseAssetID: databaseAssetID(cluster, instance, namespace, name, engine),
		Cluster:         cluster, Instance: instance, Namespace: namespace, Service: name,
		Engine: engine, Port: port,
		DatabaseName: databaseName, Status: status, Source: stringValue(item["kind"]),
	}, true
}

func discoverDatabaseCandidates(ctx context.Context) (string, error) {
	return discoverDatabaseCandidatesForSession(ctx, "")
}

func discoverDatabaseCandidatesForSession(ctx context.Context, sessionID string) (string, error) {
	cluster := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_CLUSTER"))
	instance := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_INSTANCE"))
	var boundCreds []doSQLBoundCredentialMeta
	if strings.TrimSpace(sessionID) != "" {
		if res, bErr := callLocalDoSQLReadAcquire(ctx, sessionID, "discover", "", true); bErr == nil {
			boundCreds = res.Credentials
		}
	}
	objects, err := databaseDiscoveryObjects(ctx)
	if err != nil {
		if len(boundCreds) == 0 {
			return "", err
		}
		// Non-K8s target or kubectl unavailable: still return Gateway-bound database credentials.
		result := map[string]interface{}{
			"status":            "discovered",
			"cluster":           cluster,
			"instance":          instance,
			"candidates":        []doSQLDatabaseCandidate{},
			"bound_credentials": boundCreds,
			"next_step":         "直接使用 bound_credentials 中的 credential_name/credential_id 调用 explore（附带 keywords）或 query。",
		}
		encoded, _ := json.Marshal(result)
		return string(encoded), nil
	}
	items := databaseInventoryRows(objects, cluster, instance)
	totalCandidates := len(items)
	truncatedCandidates := false
	isMCPDiscover := strings.TrimSpace(sessionID) != ""
	maxDiscoverCandidates := 20
	if isMCPDiscover {
		maxDiscoverCandidates = 12
	}
	if len(items) > maxDiscoverCandidates {
		// Prioritize Deployment/StatefulSet over Service/Pod entries so discover
		// responses stay compact and never truncate bound_credentials into snapshots.
		prioritized := make([]doSQLDatabaseCandidate, 0, len(items))
		secondary := make([]doSQLDatabaseCandidate, 0, len(items))
		for _, item := range items {
			if item.Source == "StatefulSet" || item.Source == "Deployment" || item.DatabaseName != "" {
				prioritized = append(prioritized, item)
			} else {
				secondary = append(secondary, item)
			}
		}
		prioritized = append(prioritized, secondary...)
		items = prioritized[:maxDiscoverCandidates]
		truncatedCandidates = true
	}
	if isMCPDiscover {
		type compactDoSQLCandidate struct {
			DatabaseAssetID string `json:"database_asset_id"`
			Namespace       string `json:"namespace"`
			Service         string `json:"service"`
			Engine          string `json:"engine"`
			Host            string `json:"host,omitempty"`
			Port            int    `json:"port,omitempty"`
			DatabaseName    string `json:"database_name,omitempty"`
			Status          string `json:"status"`
			Source          string `json:"source"`
			RelatedCount    int    `json:"related_count,omitempty"`
		}
		compact := make([]compactDoSQLCandidate, 0, len(items))
		for _, it := range items {
			compact = append(compact, compactDoSQLCandidate{
				DatabaseAssetID: it.DatabaseAssetID,
				Namespace:       it.Namespace,
				Service:         it.Service,
				Engine:          it.Engine,
				Host:            it.Host,
				Port:            it.Port,
				DatabaseName:    it.DatabaseName,
				Status:          it.Status,
				Source:          it.Source,
				RelatedCount:    len(it.RelatedAssetIDs),
			})
		}
		resp := struct {
			Status              string                     `json:"status"`
			Cluster             string                     `json:"cluster"`
			Instance            string                     `json:"instance"`
			BoundCredentials    []doSQLBoundCredentialMeta `json:"bound_credentials,omitempty"`
			CandidatesTotal     int                        `json:"candidates_total,omitempty"`
			CandidatesTruncated bool                       `json:"candidates_truncated,omitempty"`
			Candidates          []compactDoSQLCandidate    `json:"candidates"`
			NextStep            string                     `json:"next_step"`
		}{
			Status:              "discovered",
			Cluster:             cluster,
			Instance:            instance,
			BoundCredentials:    boundCreds,
			CandidatesTruncated: truncatedCandidates,
			Candidates:          compact,
			NextStep:            "若 bound_credentials 非空，直接传 credential_name 调用 operation=explore（可省去 engine/database_name）一键探索库表与样例行，再执行 query。",
		}
		if truncatedCandidates {
			resp.CandidatesTotal = totalCandidates
		}
		encoded, _ := json.Marshal(resp)
		return string(encoded), nil
	}
	result := map[string]interface{}{
		"status": "discovered", "cluster": cluster, "instance": instance,
		"candidates": items,
		"next_step":  "若 bound_credentials 非空，直接传 credential_name 调用 operation=explore（可省去 engine/database_name）一键探索库表与样例行，再执行 query。",
	}
	if truncatedCandidates {
		result["candidates_total"] = totalCandidates
		result["candidates_truncated"] = true
	}
	if len(boundCreds) > 0 {
		result["bound_credentials"] = boundCreds
	}
	encoded, _ := json.Marshal(result)
	return string(encoded), nil
}

// authorizeDoSQLDatabaseAssetForBinding verifies that any requested
// database_asset_id matches the credential's bound database_asset_id directly
// or via verified same-owner membership in databaseInventoryRows (e.g. a
// StatefulSet owner merged with its Pod/Service members), without ever
// expanding authorization to unrelated assets.
func authorizeDoSQLDatabaseAssetForBinding(ctx context.Context, params doSQLParams, binding api.AgentCredentialBinding) (doSQLDatabaseCandidate, error) {
	boundID := strings.TrimSpace(binding.DatabaseAssetID)
	reqID := strings.TrimSpace(params.DatabaseAssetID)
	if boundID != "" && reqID != "" && boundID != reqID {
		objects, err := databaseDiscoveryObjects(ctx)
		if err != nil {
			return doSQLDatabaseCandidate{}, err
		}
		cluster := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_CLUSTER"))
		instance := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_INSTANCE"))
		rows := databaseInventoryRows(objects, cluster, instance)
		memberVerified := false
		for _, row := range rows {
			if row.Engine != params.Engine || (row.Namespace != "" && row.Namespace != binding.Namespace) {
				continue
			}
			if (row.DatabaseAssetID == reqID && containsDoSQLString(row.RelatedAssetIDs, boundID)) ||
				(row.DatabaseAssetID == boundID && containsDoSQLString(row.RelatedAssetIDs, reqID)) {
				memberVerified = true
				break
			}
		}
		if !memberVerified {
			return doSQLDatabaseCandidate{}, fmt.Errorf("dosql_database_asset_scope_mismatch: requested asset %q is outside credential bound asset %q", reqID, boundID)
		}
		// Keep authorization anchored on the credential's exact bound asset ID.
		params.DatabaseAssetID = boundID
	} else if reqID == "" && boundID != "" {
		params.DatabaseAssetID = boundID
	}
	return authorizeDoSQLDatabaseAsset(ctx, params, binding.Namespace)
}

func authorizeDoSQLDatabaseAsset(ctx context.Context, params doSQLParams, namespace string) (doSQLDatabaseCandidate, error) {
	cluster, instance, candidates, err := discoverDatabaseCandidateList(ctx)
	if err != nil {
		return doSQLDatabaseCandidate{}, err
	}
	var matches []doSQLDatabaseCandidate
	for _, candidate := range candidates {
		if candidate.Cluster != cluster || candidate.Instance != instance || candidate.Engine != params.Engine ||
			(candidate.Namespace != "" && candidate.Namespace != namespace) {
			continue
		}
		if params.DatabaseAssetID != "" {
			if candidate.DatabaseAssetID != params.DatabaseAssetID {
				continue
			}
			if candidate.DatabaseName != "" && candidate.DatabaseName != params.DatabaseName {
				return doSQLDatabaseCandidate{}, errors.New("dosql_database_name_mismatch")
			}
			return candidate, nil
		}
		if candidate.DatabaseName == params.DatabaseName &&
			(candidate.Source == "Deployment" || candidate.Source == "StatefulSet") {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return doSQLDatabaseCandidate{}, fmt.Errorf("dosql_database_asset_ambiguous: requested engine=%s database=%q namespace=%s; matching candidates: %s",
			params.Engine, params.DatabaseName, namespace, summarizeDatabaseCandidates(matches))
	}
	return doSQLDatabaseCandidate{}, fmt.Errorf("dosql_database_asset_not_found: requested engine=%s database=%q namespace=%s; available candidates: %s",
		params.Engine, params.DatabaseName, namespace, summarizeDatabaseCandidates(candidates))
}

// summarizeDatabaseCandidates gives the model the identifiers it may choose
// from without exposing Secret data. The caller can then stop guessing asset
// IDs from a different cluster or namespace.
func summarizeDatabaseCandidates(candidates []doSQLDatabaseCandidate) string {
	const limit = 8
	parts := make([]string, 0, limit)
	for _, candidate := range candidates {
		if len(parts) >= limit {
			break
		}
		parts = append(parts, fmt.Sprintf("%s(engine=%s,db=%q,ns=%s,source=%s,status=%s)",
			candidate.DatabaseAssetID, candidate.Engine, candidate.DatabaseName,
			candidate.Namespace, candidate.Source, candidate.Status))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func databaseAssetID(cluster, instance, namespace, name, engine string) string {
	value := strings.ToLower(strings.Join([]string{cluster, instance, namespace, name, engine}, "_"))
	var builder strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteByte('_')
		}
	}
	return "dbscan_" + strings.Trim(builder.String(), "_")
}

func detectDatabaseEngine(item map[string]interface{}) string {
	parts := []string{stringValue(item["kind"])}
	metadata, _ := item["metadata"].(map[string]interface{})
	parts = append(parts, stringValue(metadata["name"]))
	if labels, ok := metadata["labels"].(map[string]interface{}); ok {
		for key, value := range labels {
			parts = append(parts, key, stringValue(value))
		}
	}
	for _, image := range containerImages(item) {
		parts = append(parts, image)
	}
	value := strings.ToLower(strings.Join(parts, " "))
	switch {
	case strings.Contains(value, "mongodb") || strings.Contains(value, "mongo"):
		return "mongodb"
	case strings.Contains(value, "postgres"):
		return "postgres"
	case strings.Contains(value, "mysql") || strings.Contains(value, "mariadb") || strings.Contains(value, "tidb"):
		return "mysql"
	case strings.Contains(value, "oracle/database"), strings.Contains(value, "container-registry.oracle.com/database/"),
		strings.Contains(value, "oracle-xe"), strings.Contains(value, "oracle-free"):
		return "oracle"
	case strings.Contains(value, "mssql") || strings.Contains(value, "sqlserver") || strings.Contains(value, "sql-server") || strings.Contains(value, "azure-sql"):
		return "mssql"
	default:
		return ""
	}
}

func detectDatabaseName(item map[string]interface{}, engine string) string {
	for _, env := range containerEnv(item) {
		name := strings.ToUpper(stringValue(env["name"]))
		value, _ := env["value"].(string)
		if value == "" || env["valueFrom"] != nil {
			continue
		}
		if name == "POSTGRES_DB" || name == "MYSQL_DATABASE" || name == "MONGO_INITDB_DATABASE" || name == "DB_NAME" || name == "DATABASE_NAME" {
			return value
		}
		if (engine == "postgres" || engine == "mysql") && strings.Contains(name, "DATASOURCE_URL") {
			if parsed, err := url.Parse(strings.TrimPrefix(value, "jdbc:")); err == nil && parsed.Hostname() != "" && doSQLSchemeEngine[strings.ToLower(parsed.Scheme)] == engine && strings.Trim(parsed.Path, "/") != "" {
				return strings.Trim(parsed.Path, "/")
			}
		}
	}
	return ""
}

func detectDatabasePort(item map[string]interface{}, engine string) int {
	defaults := map[string]int{"mysql": 3306, "postgres": 5432, "mongodb": 27017, "mssql": 1433, "oracle": 1521}
	spec, _ := item["spec"].(map[string]interface{})
	ports, _ := spec["ports"].([]interface{})
	for _, raw := range ports {
		port, _ := raw.(map[string]interface{})
		if number, ok := port["port"].(float64); ok && number > 0 {
			return int(number)
		}
	}
	return defaults[engine]
}

func containerImages(item map[string]interface{}) []string {
	var result []string
	appendContainers := func(value interface{}) {
		containers, _ := value.([]interface{})
		for _, raw := range containers {
			container, _ := raw.(map[string]interface{})
			if image := stringValue(container["image"]); image != "" {
				result = append(result, image)
			}
			if name := stringValue(container["name"]); name != "" {
				result = append(result, name)
			}
		}
	}
	spec, _ := item["spec"].(map[string]interface{})
	appendContainers(spec["containers"])
	template, _ := spec["template"].(map[string]interface{})
	templateSpec, _ := template["spec"].(map[string]interface{})
	appendContainers(templateSpec["containers"])
	return result
}

func containerEnv(item map[string]interface{}) []map[string]interface{} {
	var result []map[string]interface{}
	spec, _ := item["spec"].(map[string]interface{})
	collect := func(value interface{}) {
		containers, _ := value.([]interface{})
		for _, raw := range containers {
			container, _ := raw.(map[string]interface{})
			env, _ := container["env"].([]interface{})
			for _, envRaw := range env {
				if entry, ok := envRaw.(map[string]interface{}); ok {
					result = append(result, entry)
				}
			}
		}
	}
	collect(spec["containers"])
	template, _ := spec["template"].(map[string]interface{})
	templateSpec, _ := template["spec"].(map[string]interface{})
	collect(templateSpec["containers"])
	return result
}

func stringValue(value interface{}) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func containsDoSQLString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func validateDoSQLSecretBinding(ctx context.Context, binding api.AgentCredentialBinding) error {
	command := exec.CommandContext(ctx, "kubectl", "get", "secret", binding.ResourceName,
		"-n", binding.Namespace, "-o", "json")
	output, err := command.Output()
	if err != nil {
		return errors.New("dosql_credential_secret_unavailable")
	}
	var secret doSQLSecret
	if err := json.Unmarshal(output, &secret); err != nil {
		return errors.New("dosql_credential_secret_invalid")
	}
	if secret.Metadata.Labels["doops.sh/credential-id"] != binding.CredentialID ||
		secret.Metadata.Labels["doops.sh/credential-grant-id"] != binding.GrantID ||
		secret.Metadata.Annotations["doops.sh/credential-version"] != binding.VersionID ||
		(secret.Metadata.ResourceVersion != "" && binding.ResourceVersion != "" && secret.Metadata.ResourceVersion != binding.ResourceVersion) {
		return errors.New("dosql_credential_secret_scope_mismatch")
	}
	for _, key := range binding.Keys {
		if _, ok := secret.Data[key]; !ok {
			return errors.New("dosql_credential_secret_key_missing")
		}
	}
	return nil
}

func buildDoSQLExecutionRequest(params doSQLParams, binding api.AgentCredentialBinding, operationID, journalPath, evidencePath string) (map[string]interface{}, []string, error) {
	request := map[string]interface{}{
		"operationId": operationID, "projectId": params.ProjectID, "databaseAssetId": params.DatabaseAssetID,
		"environmentId": params.EnvironmentID, "engine": params.Engine, "databaseName": params.DatabaseName,
		"actor": map[string]string{"type": "doops-agent", "id": "dosql"}, "journalPath": journalPath, "evidencePath": evidencePath,
	}
	if params.Engine == "mongodb" {
		if len(params.MongoOperation) == 0 {
			return nil, nil, errors.New("mongo_operation_required")
		}
		var operation interface{}
		if err := json.Unmarshal(params.MongoOperation, &operation); err != nil {
			return nil, nil, errors.New("mongo_operation_invalid")
		}
		request["mongoOperation"] = operation
	} else {
		request["statement"] = params.Statement
		if strings.TrimSpace(params.Statement) == "" {
			return nil, nil, errors.New("statement_required")
		}
	}
	runnerPath, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("resolve DoSql runner executable: %w", err)
	}
	env := []string{}
	if params.Engine == "mysql" {
		request["adapter"] = map[string]interface{}{
			"type": "doops-go", "engine": params.Engine, "runnerPath": runnerPath,
			"namespace": binding.Namespace, "database": params.DatabaseName, "secretName": binding.ResourceName,
			"clientImage": doSQLClientImage(params.Engine), "urlKey": "SPRING_DATASOURCE_URL",
			"userKey": "SPRING_DATASOURCE_USERNAME", "passwordKey": "SPRING_DATASOURCE_PASSWORD",
		}
	} else if params.Engine == "postgres" {
		request["adapter"] = map[string]interface{}{
			"type": "doops-go", "engine": params.Engine, "runnerPath": runnerPath,
			"namespace": binding.Namespace, "database": params.DatabaseName, "secretName": binding.ResourceName,
			"clientImage": doSQLClientImage(params.Engine), "uriKey": "connection_uri",
		}
	} else {
		request["adapter"] = map[string]interface{}{
			"type": "doops-go", "engine": params.Engine, "runnerPath": runnerPath,
			"namespace": binding.Namespace, "database": params.DatabaseName, "secretName": binding.ResourceName,
			"clientImage": doSQLClientImage(params.Engine), "uriKey": "connection_uri",
		}
	}
	return request, env, nil
}

func doSQLClientImage(engine string) string {
	switch engine {
	case "postgres":
		return "postgres:16"
	case "mongodb":
		return "mongo:7"
	default:
		return "mysql:8.4"
	}
}

func doSQLResultSummary(result map[string]interface{}, operationID, journalPath, evidencePath string) string {
	summary := map[string]interface{}{"status": "verified", "operation_id": operationID, "journal_path": journalPath, "evidence_path": evidencePath}
	if execution, ok := result["executionResult"].(map[string]interface{}); ok {
		for _, key := range []string{"affectedRows", "transactionId"} {
			if value, exists := execution[key]; exists {
				summary[key] = value
			}
		}
		if stdout, ok := execution["stdout"].(string); ok {
			const limit = 32 << 10
			summary["output_truncated"] = len(stdout) > limit
			stdout = utf8Head(stdout, limit)
			summary["output"] = sanitizeSecretText(stdout)
		}
	}
	encoded, _ := json.Marshal(summary)
	return string(encoded)
}

func randomDoSQLID() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return fmt.Sprintf("%d-000000", time.Now().UnixNano())
	}
	return fmt.Sprintf("%d-%06d", time.Now().UnixNano(), n.Int64())
}
