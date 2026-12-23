package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/user/doops/agent/api"
)

func TestInspectShellCredentialFileRead(t *testing.T) {
	blockedCases := []struct {
		name    string
		command string
		argv    []string
	}{
		{"cat kbpass", "cat /home/kingbase/.kbpass", nil},
		{"cat kbpass piped to od", "cat /home/kingbase/.kbpass | od -c | head -5", nil},
		{"sed pgpass", "sed -n '1,10p' /root/.pgpass", nil},
		{"grep my.cnf", "grep password /etc/my.cnf || grep pass ~/.my.cnf", nil},
		{"nested su -c cat kbpass", `su - kingbase -c "cat /home/kingbase/.kbpass"`, nil},
		{"input redirect netrc", "head -n 5 < /root/.netrc", nil},
		{"backup script piped to base64", "cat /home/kingbase/backup/kingbase_backup.sh | base64", nil},
		{"argv cat id_rsa", "", []string{"cat", "/root/.ssh/id_rsa"}},
		{"argv sh -c etc shadow", "", []string{"sh", "-c", "head -n 1 /etc/shadow"}},
		{"python reading kbpass", `python3 -c 'print(open("/home/kingbase/.kbpass").read())'`, nil},
		{"doagent settings json", "cat /root/.doagent/settings.json", nil},
	}
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			if file, blocked := inspectShellCredentialFileRead(tc.command, tc.argv); !blocked || file == "" {
				t.Fatalf("expected credential file read to be blocked for cmd=%q argv=%v", tc.command, tc.argv)
			}
		})
	}

	allowedCases := []struct {
		name    string
		command string
		argv    []string
	}{
		{"ls kingbase dir", "ls -la /home/kingbase/", nil},
		{"stat kbpass metadata only", "stat /home/kingbase/.kbpass", nil},
		{"hostname and ss", "hostname && ip -4 addr && ss -ltnp | head -30", nil},
		{"nginx config read", "nginx -T 2>/dev/null | grep -E 'server_name|proxy_pass' | head -50", nil},
		{"read non-secret service log", "tail -n 50 /var/log/nginx/access.log", nil},
		{"argv ls", "", []string{"ls", "-la", "/home/kingbase"}},
	}
	for _, tc := range allowedCases {
		t.Run(tc.name, func(t *testing.T) {
			if file, blocked := inspectShellCredentialFileRead(tc.command, tc.argv); blocked {
				t.Fatalf("expected benign command %q argv=%v to be allowed, got blocked file %q", tc.command, tc.argv, file)
			}
		})
	}
}

func TestRedactShellCommandAndTextSecrets(t *testing.T) {
	canary := "CanaryDb" + "9x7Z!2026"
	nestedKsql := `su - kingbase -c "export KSQL_PASSWORD='` + canary + `'; /opt/Kingbase/ES/V8/Server/bin/ksql -h 198.51.100.23 -p 54321 -U system -W '` + canary + `' -d formflow -t -c 'SELECT 1'"`

	scrubbedAST := redactShellCommandSecrets(nestedKsql)
	if strings.Contains(scrubbedAST, canary) {
		t.Fatalf("AST shell scrubber leaked canary: %s", scrubbedAST)
	}
	if !strings.Contains(scrubbedAST, "...REDACTED") {
		t.Fatalf("AST shell scrubber missing redaction marker: %s", scrubbedAST)
	}

	scrubbedText := redactSecretText(nestedKsql)
	if strings.Contains(scrubbedText, canary) {
		t.Fatalf("redactSecretText leaked canary from ksql -W / KSQL_PASSWORD: %s", scrubbedText)
	}

	// Verify .pgpass / .kbpass 5-colon line redaction.
	pgpassLine := "198.51.100.23:54321:*:system:" + canary
	scrubbedPgpass := redactSecretText(pgpassLine)
	if strings.Contains(scrubbedPgpass, canary) {
		t.Fatalf("pgpass line leaked canary: %s", scrubbedPgpass)
	}
	if scrubbedPgpass != "198.51.100.23:54321:*:system:...REDACTED" {
		t.Fatalf("unexpected pgpass redaction output: %q", scrubbedPgpass)
	}

	// Verify curl userinfo, sqlcmd -P, sshpass -p, and quoted --password.
	for _, sample := range []string{
		strings.Join([]string{"curl", "-s", "-u", "admin" + ":" + canary, "https://api.example.com/health"}, " "),
		strings.Join([]string{"sqlcmd", "-S", "10.0.0.5", "-U", "sa", "-P", "'" + canary + "'", "-Q", "'SELECT 1'"}, " "),
		strings.Join([]string{"sshpass", "-p", "'" + canary + "'", "ssh", "root@10.0.0.5", "hostname"}, " "),
		strings.Join([]string{"doops-tool", "--password", "'" + canary + "'", "--host", "10.0.0.5"}, " "),
	} {
		outAST := redactShellCommandSecrets(sample)
		if strings.Contains(outAST, canary) {
			t.Fatalf("AST scrubber leaked canary in %q -> %q", sample, outAST)
		}
		outText := redactSecretText(sample)
		if strings.Contains(outText, canary) {
			t.Fatalf("redactSecretText leaked canary in %q -> %q", sample, outText)
		}
	}

	// Verify normal timestamps with colons are untouched.
	tsLine := "2026-12-23T14:22:20Z INFO request completed in 12ms"
	if got := redactSecretText(tsLine); got != tsLine {
		t.Fatalf("benign timestamp line was altered: %q -> %q", tsLine, got)
	}
}

func TestSSHExecSessionFailureShortCircuit(t *testing.T) {
	sess := "sess-ssh-cache-test"
	defer clearSSHExecSessionFailures(sess)

	if _, hit := lookupSSHExecSessionFailure(sess, "203.0.113.65"); hit {
		t.Fatal("expected empty cache initially")
	}
	recordSSHExecSessionFailure(sess, []string{"203.0.113.65", "srv-203-0-113-65"}, sshExecFailureEntry{
		Machine: "srv-203-0-113-65",
		Name:    "后勤报修",
		Address: "203.0.113.65",
		Error:   "ssh_connection_reset",
	})
	got, hit := lookupSSHExecSessionFailure(sess, "203.0.113.65")
	if !hit || got.Error != "ssh_connection_reset" {
		t.Fatalf("expected cached ssh_connection_reset by IP, got hit=%v entry=%+v", hit, got)
	}
	gotByID, hitID := lookupSSHExecSessionFailure(sess, "srv-203-0-113-65")
	if !hitID || gotByID.Address != "203.0.113.65" {
		t.Fatalf("expected cached failure by asset_id, got hit=%v entry=%+v", hitID, gotByID)
	}
	clearSSHExecSessionFailures(sess)
	if _, stillHit := lookupSSHExecSessionFailure(sess, "203.0.113.65"); stillHit {
		t.Fatal("expected session failure cache to be cleared")
	}
}

func TestInventorySearchScoringAndMachineSSHStatus(t *testing.T) {
	terms := []string{"visit", "车辆", "预约", "数据库"}
	if _, ok := scoreInventoryMatchWithMode(terms, "and", "车辆访问预约", "visit.example.edu", "车辆访问预约 visit.example.edu"); ok {
		t.Fatal("strict AND must reject document missing '数据库'")
	}
	score, ok := scoreInventoryMatchWithMode(terms, "or", "车辆访问预约", "visit.example.edu", "车辆访问预约 visit.example.edu")
	if !ok || score <= 300 {
		t.Fatalf("OR mode should match 3/4 terms with high overlap score, got score=%d ok=%v", score, ok)
	}

	activeTrue := true
	activeFalse := false
	sampleMs := int64(1798000000000)

	snaps := map[string]monitorResourceSnapshot{
		"m-ok":   {AssetID: "m-ok", AssetKind: "vm", Status: "ok", CollectedAtMs: sampleMs},
		"m-fail": {AssetID: "m-fail", AssetKind: "vm", Status: "failed", CollectedAtMs: sampleMs},
	}
	mOK := searchMachineRow{
		AssetID: "m-ok", Active: &activeTrue,
		SSHCredential: &struct {
			CredentialID   string `json:"credential_id,omitempty"`
			CredentialName string `json:"credential_name,omitempty"`
			Username       string `json:"username,omitempty"`
			SSHPort        int    `json:"ssh_port,omitempty"`
		}{CredentialName: "ssh-root"},
	}
	mFail := mOK
	mFail.AssetID = "m-fail"
	mNoCred := searchMachineRow{AssetID: "m-nocred", Active: &activeTrue}
	mInactive := mOK
	mInactive.AssetID = "m-inactive"
	mInactive.Active = &activeFalse

	if st, hasCred, _ := deriveMachineSSHStatus(mOK, snaps); st != "ok" || !hasCred {
		t.Fatalf("mOK => (%q, %v), want (ok, true)", st, hasCred)
	}
	if st, hasCred, _ := deriveMachineSSHStatus(mFail, snaps); st != "unreachable" || !hasCred {
		t.Fatalf("mFail => (%q, %v), want (unreachable, true)", st, hasCred)
	}
	if st, hasCred, _ := deriveMachineSSHStatus(mNoCred, snaps); st != "no_credential" || hasCred {
		t.Fatalf("mNoCred => (%q, %v), want (no_credential, false)", st, hasCred)
	}
	if st, _, _ := deriveMachineSSHStatus(mInactive, snaps); st != "inactive" {
		t.Fatalf("mInactive => %q, want inactive", st)
	}
	if machineSSHStatusRankBonus("ok") <= machineSSHStatusRankBonus("unreachable") ||
		machineSSHStatusRankBonus("unreachable") <= machineSSHStatusRankBonus("inactive") {
		t.Fatal("expected ranking order ok > unreachable > inactive")
	}
}

func TestDoSQLKingbaseSchemeAndRuntimeSecretFile(t *testing.T) {
	if eng, ok := doSQLEngineForScheme("kingbase"); !ok || eng != "postgres" {
		t.Fatalf("kingbase engine = (%q, %v), want (postgres, true)", eng, ok)
	}
	if eng, ok := doSQLEngineForScheme("opengauss"); !ok || eng != "postgres" {
		t.Fatalf("opengauss engine = (%q, %v), want (postgres, true)", eng, ok)
	}
	canary := "KbTest" + "Pass99!"
	target, err := doSQLConnectionTarget("postgres", "formflow", map[string]string{
		"connection_uri": "kingbase://system:" + canary + "@198.51.100.23/formflow",
	})
	if err != nil {
		t.Fatalf("kingbase connection target failed: %v", err)
	}
	if target.Address != "198.51.100.23:54321" {
		t.Fatalf("kingbase default port address = %q, want 198.51.100.23:54321", target.Address)
	}
	if !strings.HasPrefix(target.DSN, "postgres://") {
		t.Fatalf("kingbase DSN must normalize to postgres:// for pgx, got %q", sanitizeSecretText(target.DSN))
	}

	// Verify runtime opaque 0600 file reader for database credentials.
	dir, err := os.MkdirTemp("", "doops-runtime-opaque-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fp := filepath.Join(dir, "env.json")
	raw, _ := json.Marshal(map[string]string{"connection_uri": "kingbase://system:" + canary + "@198.51.100.23:54321/formflow"})
	if err := os.WriteFile(fp, raw, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := readDoSQLSecretData(context.Background(), api.AgentCredentialBinding{
		ContextKind:   runtimeOpaqueContextKind,
		ContextSocket: fp,
		Keys:          []string{"connection_uri"},
	})
	if err != nil {
		t.Fatalf("readDoSQLSecretData runtime file failed: %v", err)
	}
	if !strings.Contains(data["connection_uri"], "198.51.100.23:54321/formflow") {
		t.Fatalf("unexpected runtime credential content")
	}
}

func TestDoSQLExploreTableScoring(t *testing.T) {
	tables := []doSQLExploreTable{
		{Schema: "public", Table: "sys_user", Comment: "用户表", ApproxRows: 5000, Columns: []doSQLExploreColumn{{Name: "id"}, {Name: "username"}}},
		{Schema: "public", Table: "ff_instance", Comment: "流程表单实例", ApproxRows: 1200, Columns: []doSQLExploreColumn{{Name: "act_form_name", Comment: "车辆预约申请单"}, {Name: "create_time"}}},
		{Schema: "public", Table: "car_visit_booking", Comment: "外来车辆预约记录", ApproxRows: 450, Columns: []doSQLExploreColumn{{Name: "plate_no", Comment: "车牌号"}, {Name: "visit_date"}}},
	}
	ranked := scoreExploreTables(tables, []string{"车辆", "预约", "visit"})
	if len(ranked) != 2 {
		t.Fatalf("expected 2 matched tables, got %d", len(ranked))
	}
	if ranked[0].Table != "car_visit_booking" {
		t.Fatalf("expected car_visit_booking to rank #1, got %q", ranked[0].Table)
	}
}

func TestDoSQLMySQLConnectionURIKeysAndParamAliases(t *testing.T) {
	if !validDatabaseCredentialKeys("mysql", []string{"connection_uri"}) {
		t.Fatal("mysql must accept connection_uri credential keys")
	}
	if !validDatabaseCredentialKeys("mysql", []string{"SPRING_DATASOURCE_URL", "SPRING_DATASOURCE_USERNAME", "SPRING_DATASOURCE_PASSWORD"}) {
		t.Fatal("mysql must continue accepting SPRING_DATASOURCE_* credential keys")
	}
	if !validDatabaseCredentialKeys("", []string{"connection_uri"}) {
		t.Fatal("explore with inferred engine must accept connection_uri")
	}
	if validDatabaseCredentialKeys("postgres", []string{"SPRING_DATASOURCE_URL"}) {
		t.Fatal("postgres must reject SPRING_DATASOURCE_* keys")
	}

	var p1 doSQLParams
	if err := json.Unmarshal([]byte(`{"operation":"explore","credential_ref":"db-1","keywords":"vehicle,visit, 预约 车辆","limit":20,"statement":"SELECT 1"}`), &p1); err != nil {
		t.Fatalf("unmarshal string keywords + limit failed: %v", err)
	}
	if len(p1.Keywords) != 4 || p1.Keywords[0] != "vehicle" || p1.Keywords[3] != "车辆" {
		t.Fatalf("unexpected parsed keywords: %#v", p1.Keywords)
	}
	if p1.Statement != "SELECT 1" || p1.Limit != 20 {
		t.Fatalf("expected statement/limit decoded, got statement=%q limit=%d", p1.Statement, p1.Limit)
	}

	var p2 doSQLParams
	if err := json.Unmarshal([]byte(`{"operation":"explore","credential_ref":"db-1","keywords":["car","booking"]}`), &p2); err != nil {
		t.Fatalf("unmarshal array keywords failed: %v", err)
	}
	if len(p2.Keywords) != 2 || p2.Keywords[1] != "booking" {
		t.Fatalf("unexpected array keywords: %#v", p2.Keywords)
	}
}

func TestDeriveMachineSSHStatusReachabilityAndNonSSH(t *testing.T) {
	activeTrue := true
	sampleMs := int64(1798000000000)
	errRate100 := 100.0
	errRate0 := 0.0
	cpu := 4.6

	makeMachine := func(id, addr string, port int) searchMachineRow {
		return searchMachineRow{
			AssetID: id, Address: addr, Active: &activeTrue,
			LastSampleMs: &sampleMs,
			SSHCredential: &struct {
				CredentialID   string `json:"credential_id,omitempty"`
				CredentialName string `json:"credential_name,omitempty"`
				Username       string `json:"username,omitempty"`
				SSHPort        int    `json:"ssh_port,omitempty"`
			}{CredentialName: "ssh-cred", SSHPort: port},
		}
	}

	snaps := map[string]monitorResourceSnapshot{
		"m-ssh-unreach": {
			AssetID: "m-ssh-unreach", AssetKind: "vm", Status: "critical",
			CollectorMethod: "ssh_skill_script", ErrorRate: &errRate100, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "unreachable", "reason": "ssh_unreachable"},
		},
		"m-ssh-authfail": {
			AssetID: "m-ssh-authfail", AssetKind: "vm", Status: "critical",
			CollectorMethod: "ssh_skill_script", ErrorRate: &errRate100, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "auth_failed", "reason": "auth_failed"},
		},
		"m-win-tcp": {
			AssetID: "m-win-tcp", AssetKind: "vm", Status: "pass",
			CollectorMethod: "tcp_reachability_probe", ErrorRate: &errRate0, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "reachable", "open_ports": []any{int32(3389), int32(445), int32(5985), int32(80)}},
		},
		"m-linux-tcp22": {
			AssetID: "m-linux-tcp22", AssetKind: "vm", Status: "pass",
			CollectorMethod: "tcp_reachability_probe", ErrorRate: &errRate0, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "reachable", "open_ports": []int{22, 80}},
		},
		"m-ssh-warn-ok": {
			AssetID: "m-ssh-warn-ok", AssetKind: "vm", Status: "warning",
			CollectorMethod: "ssh_skill_script", CPUPercent: &cpu, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "reachable"},
		},
		"addr:198.51.100.77": {
			AssetID: "other-id", AssetKind: "vm", Status: "critical",
			CollectorMethod: "ssh_skill_script", ErrorRate: &errRate100, CollectedAtMs: sampleMs,
			Details: map[string]any{"reachability": "unreachable", "reason": "ssh_no_route", "machine_address": "198.51.100.77"},
		},
	}

	if st, _, snap := deriveMachineSSHStatus(makeMachine("m-ssh-unreach", "198.51.100.1", 22), snaps); st != "unreachable" || snapshotSSHReason(snap, st) != "ssh_unreachable" {
		t.Fatalf("m-ssh-unreach => (%q, %q), want (unreachable, ssh_unreachable)", st, snapshotSSHReason(snap, st))
	}
	if st, _, snap := deriveMachineSSHStatus(makeMachine("m-ssh-authfail", "198.51.100.2", 22), snaps); st != "unreachable" || snapshotSSHReason(snap, st) != "auth_failed" {
		t.Fatalf("m-ssh-authfail => (%q, %q), want (unreachable, auth_failed)", st, snapshotSSHReason(snap, st))
	}
	if st, _, snap := deriveMachineSSHStatus(makeMachine("m-win-tcp", "198.51.100.3", 22), snaps); st != "non_ssh" || snapshotSSHReason(snap, st) != "tcp_non_ssh_ports=3389,445,5985,80" {
		t.Fatalf("m-win-tcp => (%q, %q), want (non_ssh, tcp_non_ssh_ports=3389,445,5985,80)", st, snapshotSSHReason(snap, st))
	}
	if st, _, _ := deriveMachineSSHStatus(makeMachine("m-linux-tcp22", "198.51.100.4", 22), snaps); st != "ok" {
		t.Fatalf("m-linux-tcp22 => %q, want ok", st)
	}
	if st, _, _ := deriveMachineSSHStatus(makeMachine("m-ssh-warn-ok", "198.51.100.5", 22), snaps); st != "ok" {
		t.Fatalf("m-ssh-warn-ok => %q, want ok", st)
	}
	if st, _, snap := deriveMachineSSHStatus(makeMachine("m-by-addr", "198.51.100.77", 22), snaps); st != "unreachable" || snapshotSSHReason(snap, st) != "ssh_no_route" {
		t.Fatalf("m-by-addr => (%q, %q), want (unreachable, ssh_no_route)", st, snapshotSSHReason(snap, st))
	}
	if !(machineSSHStatusRankBonus("ok") > machineSSHStatusRankBonus("unverified") &&
		machineSSHStatusRankBonus("unverified") > machineSSHStatusRankBonus("no_credential") &&
		machineSSHStatusRankBonus("no_credential") > machineSSHStatusRankBonus("non_ssh") &&
		machineSSHStatusRankBonus("non_ssh") > machineSSHStatusRankBonus("unreachable") &&
		machineSSHStatusRankBonus("unreachable") > machineSSHStatusRankBonus("inactive")) {
		t.Fatal("unexpected ssh_status rank ordering")
	}
}

func TestDoSQLSharedInstanceReadRetargetingAndBoundaries(t *testing.T) {
	if !isInstanceDefaultDatabase("mysql", "mysql") || !isInstanceDefaultDatabase("postgres", "postgres") || !isInstanceDefaultDatabase("postgres", "kingbase") {
		t.Fatal("expected server default databases to be recognized")
	}
	if isInstanceDefaultDatabase("mysql", "orders") || isInstanceDefaultDatabase("postgres", "billing") {
		t.Fatal("application databases must not be treated as instance defaults")
	}

	canary := "Retarget" + "Canary42!"
	mysqlTarget, err := doSQLConnectionTarget("mysql", "mysql", map[string]string{
		"connection_uri": "mysql://reader:" + canary + "@198.51.100.10:3306/mysql?charset=utf8mb4&parseTime=true",
	})
	if err != nil {
		t.Fatalf("mysql base target failed: %v", err)
	}
	retargetedMySQL, err := retargetDoSQLReadTarget(mysqlTarget, "campus_app")
	if err != nil {
		t.Fatalf("retarget mysql failed: %v", err)
	}
	if retargetedMySQL.Database != "campus_app" || !strings.Contains(retargetedMySQL.DSN, "/campus_app?") || !strings.Contains(retargetedMySQL.DSN, "parseTime=true") {
		t.Fatalf("unexpected retargeted mysql DSN/DB: db=%q", retargetedMySQL.Database)
	}

	pgTarget, err := doSQLConnectionTarget("postgres", "postgres", map[string]string{
		"connection_uri": "postgres://reader:" + canary + "@198.51.100.11:5432,198.51.100.12:5432/postgres?sslmode=require",
	})
	if err != nil {
		t.Fatalf("pg multi-host base target failed: %v", err)
	}
	retargetedPG, err := retargetDoSQLReadTarget(pgTarget, "knowledge_app")
	if err != nil {
		t.Fatalf("retarget pg failed: %v", err)
	}
	if retargetedPG.Database != "knowledge_app" || !strings.Contains(retargetedPG.DSN, "198.51.100.11:5432,198.51.100.12:5432/knowledge_app?sslmode=require") {
		t.Fatalf("unexpected retargeted pg target: db=%q addr=%q", retargetedPG.Database, retargetedPG.Address)
	}

	for _, bad := range []string{"", "campus_app?sslmode=disable", "../etc", "a/b", "db;drop"} {
		if _, err := retargetDoSQLReadTarget(mysqlTarget, bad); err == nil {
			t.Fatalf("expected invalid database_name %q to be rejected", bad)
		}
	}

	// Verify write operations (apply) and locked single-DB bindings NEVER retarget.
	dir, err := os.MkdirTemp("", "doops-runtime-opaque-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	fp := filepath.Join(dir, "env.json")
	raw, _ := json.Marshal(map[string]string{"connection_uri": "mysql://reader:" + canary + "@198.51.100.10:3306/mysql"})
	if err := os.WriteFile(fp, raw, 0600); err != nil {
		t.Fatal(err)
	}
	sharedBinding := api.AgentCredentialBinding{
		CredentialID:  "cred_shared",
		Name:          "shared-mysql",
		Use:           string(CredentialUseDatabase),
		ContextKind:   runtimeOpaqueContextKind,
		ContextSocket: fp,
		Keys:          []string{"connection_uri"},
	}
	// Apply (write) must fail closed with dosql_database_not_bound.
	if _, err := handleDirectDoSQLPrompt(context.Background(), "sess-guard", api.AgentPromptParams{
		Skill:              "dosql",
		Operation:          "apply",
		CredentialBindings: []api.AgentCredentialBinding{sharedBinding},
		SQLDatabase:        "campus_app",
		SQL:                "CREATE TABLE t (id INT)",
	}); err == nil || !strings.Contains(err.Error(), "dosql_database_not_bound") {
		t.Fatalf("apply write across sibling DB must fail with dosql_database_not_bound, got: %v", err)
	}
	// Explicitly locked DatabaseName on grant must also fail closed even for ask.
	lockedBinding := sharedBinding
	lockedBinding.DatabaseName = "mysql"
	if _, err := handleDirectDoSQLPrompt(context.Background(), "sess-guard", api.AgentPromptParams{
		Skill:              "dosql",
		Operation:          "ask",
		CredentialBindings: []api.AgentCredentialBinding{lockedBinding},
		SQLDatabase:        "campus_app",
		SQL:                "SELECT 1",
	}); err == nil || !strings.Contains(err.Error(), "dosql_database_not_bound") {
		t.Fatalf("locked DatabaseName grant must fail with dosql_database_not_bound, got: %v", err)
	}
}

func TestMissingCredentialMarkingAcrossMachinesDatabasesAndRepos(t *testing.T) {
	// 1. Named slice (simulating MongoDB bson.A) for open_ports and missing SSH credential reason.
	type namedAnySlice []any
	winSnap := monitorResourceSnapshot{
		AssetID: "m-win", AssetKind: "vm", Status: "pass",
		CollectorMethod: "tcp_reachability_probe",
		Details: map[string]any{
			"reachability": "reachable",
			"open_ports":   namedAnySlice{int32(3389), int32(445), int32(5985), int32(80)},
		},
	}
	if reason := snapshotSSHReason(&winSnap, "non_ssh"); reason != "tcp_non_ssh_ports=3389,445,5985,80" {
		t.Fatalf("named slice open_ports reason = %q, want tcp_non_ssh_ports=3389,445,5985,80", reason)
	}
	if reason := snapshotSSHReason(nil, "no_credential"); reason != "missing_ssh_credential" {
		t.Fatalf("no_credential ssh reason = %q, want missing_ssh_credential", reason)
	}

	// 2. External catalog database must NOT falsely match unrelated cluster-shared DB credentials.
	sharedMySQL := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-shared", Name: "shared-mysql", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "middlewire", Use: CredentialUseDatabase},
		}},
	}
	namedDBCred := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-biz", Name: "biz-mysql", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "prod", Use: CredentialUseDatabase, DatabaseName: "gradms"},
		}},
	}
	externalRow := catalogRow{
		ID: "cat-ext-1", Kind: "database", Name: "External DB", Cluster: "c1", Instance: "i1",
		Details: map[string]string{"engine": "MySQL", "host": "198.51.100.73", "port": "3306", "database": "default"},
	}
	bindSt, matched := resolveCatalogDatabaseCredentials(externalRow, map[string]*inventoryCredCandidate{"cred-shared": sharedMySQL})
	if bindSt != "unbound" || len(matched) != 0 {
		t.Fatalf("external host DB without matching asset/db binding must be unbound, got (%q, %+v)", bindSt, matched)
	}
	if cs, missing := catalogCredentialStatusFromBinding(bindSt); cs != "missing_credential" || !missing {
		t.Fatalf("catalogCredentialStatusFromBinding(unbound) = (%q, %v), want (missing_credential, true)", cs, missing)
	}
	namedRow := catalogRow{
		ID: "cat-ext-2", Kind: "database", Name: "Grad DB", Cluster: "c1", Instance: "i1",
		Details: map[string]string{"engine": "MySQL", "host": "198.51.100.93", "port": "3306", "database": "gradms"},
	}
	bindNamed, matchedNamed := resolveCatalogDatabaseCredentials(namedRow, map[string]*inventoryCredCandidate{"cred-shared": sharedMySQL, "cred-biz": namedDBCred})
	if bindNamed != "bound" || len(matchedNamed) != 1 || matchedNamed[0]["credential_name"] != "biz-mysql" {
		t.Fatalf("external host DB with matching database_name grant should be bound, got (%q, %+v)", bindNamed, matchedNamed)
	}

	// 3. Repository missing/public/bound credential status.
	gitCred := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-git", Name: "git-cnb", State: CredentialStateActive},
	}
	repoMissing := catalogRow{ID: "r1", Kind: "repository", Details: map[string]string{"url": "https://git.example/org/priv"}}
	if st, _ := resolveCatalogRepositoryCredentialStatus(repoMissing, map[string]*inventoryCredCandidate{"cred-git": gitCred}); st != "missing_credential" {
		t.Fatalf("private/unspecified repo without ref => %q, want missing_credential", st)
	}
	repoPublic := catalogRow{ID: "r2", Kind: "repository", Details: map[string]string{"url": "https://git.example/org/pub"}, Attributes: map[string]any{"visibility": "public"}}
	if st, _ := resolveCatalogRepositoryCredentialStatus(repoPublic, map[string]*inventoryCredCandidate{"cred-git": gitCred}); st != "public_no_credential" {
		t.Fatalf("public repo without ref => %q, want public_no_credential", st)
	}
	repoBound := catalogRow{ID: "r3", Kind: "repository", Details: map[string]string{"url": "https://git.example/org/priv", "credential_ref": "git-cnb"}}
	if st, name := resolveCatalogRepositoryCredentialStatus(repoBound, map[string]*inventoryCredCandidate{"cred-git": gitCred}); st != "bound" || name != "git-cnb" {
		t.Fatalf("bound repo => (%q, %q), want (bound, git-cnb)", st, name)
	}
	repoStaleRef := catalogRow{ID: "r4", Kind: "repository", Details: map[string]string{"url": "https://git.example/org/priv", "credential_ref": "deleted-token"}}
	if st, _ := resolveCatalogRepositoryCredentialStatus(repoStaleRef, map[string]*inventoryCredCandidate{"cred-git": gitCred}); st != "missing_credential" {
		t.Fatalf("repo referencing revoked/missing cred => %q, want missing_credential", st)
	}
}
