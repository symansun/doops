package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"testing"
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
			if file, blocked := agentserver.InspectShellCredentialFileRead(tc.command, tc.argv); !blocked || file == "" {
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
			if file, blocked := agentserver.InspectShellCredentialFileRead(tc.command, tc.argv); blocked {
				t.Fatalf("expected benign command %q argv=%v to be allowed, got blocked file %q", tc.command, tc.argv, file)
			}
		})
	}
}

func TestRedactShellCommandAndTextSecrets(t *testing.T) {
	canary := "CanaryDb" + "9x7Z!2026"
	nestedKsql := `su - kingbase -c "export KSQL_PASSWORD='` + canary + `'; /opt/Kingbase/ES/V8/Server/bin/ksql -h 198.51.100.23 -p 54321 -U system -W '` + canary + `' -d formflow -t -c 'SELECT 1'"`

	scrubbedAST := agentserver.RedactShellCommandSecrets(nestedKsql)
	if strings.Contains(scrubbedAST, canary) {
		t.Fatalf("AST shell scrubber leaked canary: %s", scrubbedAST)
	}
	if !strings.Contains(scrubbedAST, "...REDACTED") {
		t.Fatalf("AST shell scrubber missing redaction marker: %s", scrubbedAST)
	}

	scrubbedText := agentserver.RedactSecretText(nestedKsql)
	if strings.Contains(scrubbedText, canary) {
		t.Fatalf("redactSecretText leaked canary from ksql -W / KSQL_PASSWORD: %s", scrubbedText)
	}

	// Verify .pgpass / .kbpass 5-colon line redaction.
	pgpassLine := "198.51.100.23:54321:*:system:" + canary
	scrubbedPgpass := agentserver.RedactSecretText(pgpassLine)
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
		outAST := agentserver.RedactShellCommandSecrets(sample)
		if strings.Contains(outAST, canary) {
			t.Fatalf("AST scrubber leaked canary in %q -> %q", sample, outAST)
		}
		outText := agentserver.RedactSecretText(sample)
		if strings.Contains(outText, canary) {
			t.Fatalf("redactSecretText leaked canary in %q -> %q", sample, outText)
		}
	}

	// Verify normal timestamps with colons are untouched.
	tsLine := "2026-12-23T14:22:20Z INFO request completed in 12ms"
	if got := agentserver.RedactSecretText(tsLine); got != tsLine {
		t.Fatalf("benign timestamp line was altered: %q -> %q", tsLine, got)
	}
}

func TestSSHExecSessionFailureShortCircuit(t *testing.T) {
	sess := "sess-ssh-cache-test"
	defer agentserver.ClearSSHExecSessionFailures(sess)

	if _, hit := agentserver.LookupSSHExecSessionFailure(sess, "203.0.113.65"); hit {
		t.Fatal("expected empty cache initially")
	}
	agentserver.RecordSSHExecSessionFailure(sess, []string{"203.0.113.65", "srv-203-0-113-65"}, agentserver.SshExecFailureEntry{
		Machine: "srv-203-0-113-65",
		Name:    "后勤报修",
		Address: "203.0.113.65",
		Error:   "ssh_connection_reset",
	})
	got, hit := agentserver.LookupSSHExecSessionFailure(sess, "203.0.113.65")
	if !hit || got.Error != "ssh_connection_reset" {
		t.Fatalf("expected cached ssh_connection_reset by IP, got hit=%v entry=%+v", hit, got)
	}
	gotByID, hitID := agentserver.LookupSSHExecSessionFailure(sess, "srv-203-0-113-65")
	if !hitID || gotByID.Address != "203.0.113.65" {
		t.Fatalf("expected cached failure by asset_id, got hit=%v entry=%+v", hitID, gotByID)
	}
	agentserver.ClearSSHExecSessionFailures(sess)
	if _, stillHit := agentserver.LookupSSHExecSessionFailure(sess, "203.0.113.65"); stillHit {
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
			Scope: agentserver.CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "middlewire", Use: agentserver.CredentialUseDatabase},
		}},
	}
	namedDBCred := &inventoryCredCandidate{
		res: CredentialResource{ID: "cred-biz", Name: "biz-mysql", State: CredentialStateActive},
		grants: []CredentialGrant{{
			State: CredentialStateActive,
			Scope: agentserver.CredentialGrantScope{Cluster: "c1", Instance: "i1", Namespace: "prod", Use: agentserver.CredentialUseDatabase, DatabaseName: "gradms"},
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
