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
