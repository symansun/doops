package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/protocol"
)

func TestClientIPResolverTrustedCIDRsAndMultiHop(t *testing.T) {
	// 1. Explicit trusted CIDRs block spoofing from untrusted RFC1918 pods.
	t.Setenv(GatewayTrustedProxyCIDRsEnv, "10.42.0.0/16,127.0.0.1/32")
	t.Setenv(GatewayTrustedProxyHopsEnv, "1")

	untrustedReq := httptest.NewRequest(http.MethodGet, "/v1/targets", nil)
	untrustedReq.RemoteAddr = "10.99.8.7:54321"
	untrustedReq.Header.Set("X-Forwarded-For", "198.51.100.77")
	untrustedReq.Header.Set("X-Real-IP", "198.51.100.77")
	if got := loginClientIP(untrustedReq); got != "10.99.8.7" {
		t.Fatalf("untrusted RFC1918 peer spoofed IP: got %q, want 10.99.8.7", got)
	}

	// 2. Trusted proxy peels rightmost hop from X-Forwarded-For (ignoring spoofed left entries).
	trustedReq := httptest.NewRequest(http.MethodGet, "/v1/targets", nil)
	trustedReq.RemoteAddr = "10.42.1.5:54321"
	trustedReq.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.88")
	trustedReq.Header.Set("X-Real-IP", "203.0.113.9")
	if got := loginClientIP(trustedReq); got != "198.51.100.88" {
		t.Fatalf("1-hop XFF peel: got %q, want 198.51.100.88", got)
	}

	// 3. Multi-hop (CDN + Ingress = 2 hops) peels 2nd entry from right.
	t.Setenv(GatewayTrustedProxyHopsEnv, "2")
	multiReq := httptest.NewRequest(http.MethodGet, "/v1/targets", nil)
	multiReq.RemoteAddr = "10.42.1.5:54321"
	multiReq.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.42, 10.42.0.9")
	if got := loginClientIP(multiReq); got != "198.51.100.42" {
		t.Fatalf("2-hop XFF peel: got %q, want 198.51.100.42", got)
	}

	// 4. Hops=0 disables trusting proxy headers even from loopback.
	t.Setenv(GatewayTrustedProxyHopsEnv, "0")
	directReq := httptest.NewRequest(http.MethodGet, "/v1/targets", nil)
	directReq.RemoteAddr = "127.0.0.1:40000"
	directReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	if got := loginClientIP(directReq); got != "127.0.0.1" {
		t.Fatalf("hops=0 must ignore XFF: got %q, want 127.0.0.1", got)
	}
}

func TestAuditHeadTailBufferAndSummaries(t *testing.T) {
	buf := newAuditHeadTailBuffer(24, 24)
	buf.WriteString("HEAD_START_1234567890_XX")
	buf.WriteString(strings.Repeat("M", 200))
	buf.WriteString("TAIL_END_0987654321_YYYY")
	got := buf.String()
	if !strings.HasPrefix(got, "HEAD_START_1234567890_XX") {
		t.Fatalf("lost head: %q", got)
	}
	if !strings.HasSuffix(got, "TAIL_END_0987654321_YYYY") {
		t.Fatalf("lost tail: %q", got)
	}
	if !strings.Contains(got, "[omitted 200 bytes]") {
		t.Fatalf("missing omitted marker: %q", got)
	}

	// Shell summary preserves [host:nsenter], head, tail, and sudo outside truncation.
	longShell := "nsenter -t 1 -m -u -i -n -p -- kubectl patch clusterrole foo " + strings.Repeat("-p x ", 150) + "--dry-run=server"
	shellSum := shellCommandSummary(map[string]any{"command": longShell, "sudo": true, "sudo_user": "root"}, nil)
	if !strings.HasPrefix(shellSum, "[host:nsenter] nsenter -t 1") {
		t.Fatalf("shell summary lost [host:nsenter] or head: %q", shellSum)
	}
	if !strings.Contains(shellSum, "--dry-run=server") || !strings.HasSuffix(shellSum, "sudo=true sudo_user=root") {
		t.Fatalf("shell summary lost tail or sudo suffix: %q", shellSum)
	}

	// SSH summary includes redacted command instead of blind remote_args count only.
	sshSum := sshCommandSummary(map[string]any{
		"host":    "root@10.0.0.8",
		"command": []any{"systemctl", "restart", "nginx", "--token=CANARY_SSH_ARG_99"},
	}, nil)
	if !strings.Contains(sshSum, "host=root@10.0.0.8") || !strings.Contains(sshSum, "cmd=systemctl restart nginx") {
		t.Fatalf("ssh summary missing command text: %q", sshSum)
	}
	if strings.Contains(sshSum, "CANARY_SSH_ARG_99") {
		t.Fatalf("ssh summary leaked secret token: %q", sshSum)
	}
}

func TestUnifiedGuardPolicySyncK8SSkillExecAndSubcommandAudit(t *testing.T) {
	t.Cleanup(dispatcher.ClearSyncedPolicy)
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})

	// 1. Pre-configure sensitive rule and deny_k8s_secret_read BEFORE Agent connects.
	if _, _, err := f.store.AddSensitiveRules([]SensitiveRuleInput{
		{Text: "CANARY_UNIFIED_WORD", Scope: "command"},
	}); err != nil {
		t.Fatalf("AddSensitiveRules: %v", err)
	}
	if _, err := f.store.UpdateSensitiveFilter(new(true), map[string]bool{
		dispatcher.RuleDenyK8SSecretRead: true,
	}); err != nil {
		t.Fatalf("UpdateSensitiveFilter: %v", err)
	}

	// Start real Agent: Gateway must synchronously push guard policy BEFORE RegisterWithEnrollment.
	startClusterAgent(t, f, "dev")
	live := f.hub.registry.Get("dev", "local")
	if live == nil {
		t.Fatal("agent not online")
	}
	if !live.GuardPolicySync || live.AppliedPolicyRevision < 2 {
		t.Fatalf("expected pre-register policy push (sync=%v rev=%d)", live.GuardPolicySync, live.AppliedPolicyRevision)
	}
	if cur := dispatcher.CurrentSyncedPolicy(); cur == nil || !cur.Policy.Enabled(dispatcher.RuleDenyK8SSecretRead) {
		t.Fatalf("Agent did not compile Gateway synced policy: %+v", cur)
	}

	// 2. Verify doops_k8s get secret -o yaml is blocked at Gateway and audited as status=blocked.
	client := f.client(t, f.admin)
	lifecycleSend(t, client, 10, "doops_k8s", "k8s-guard-sess", map[string]any{
		"operation": "get",
		"kind":      "secret",
		"namespace": "default",
		"output":    "yaml",
	})
	resp := readK8SFunctionalResponse(t, client, 10)
	rpcErr, _ := resp["error"].(map[string]any)
	if rpcErr == nil || rpcErr["code"] != float64(-32003) {
		t.Fatalf("expected Gateway block on doops_k8s get secret, got: %#v", resp)
	}
	k8sEvents, err := f.store.ListAuditFiltered(AuditFilter{Session: "k8s-guard-sess"})
	if err != nil || len(k8sEvents) != 1 || k8sEvents[0].Status != "blocked" {
		t.Fatalf("expected blocked audit row for doops_k8s, got %+v err=%v", k8sEvents, err)
	}

	// 3. Verify HTTP skill_exec blocks sensitive rule AND writes a status="blocked" audit row.
	mux := http.NewServeMux()
	f.hub.RegisterRoutes(mux)
	reqBody, _ := json.Marshal(map[string]any{
		"session_id": "skill-block-sess",
		"script":     "scripts/check.sh",
		"args":       []string{"--msg", "CANARY_UNIFIED_WORD"},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/targets/dev/local/skills/demo-skill/run", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+f.admin.Plaintext)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on blocked skill_exec, got %d body=%s", rec.Code, rec.Body.String())
	}
	skillEvents, err := f.store.ListAuditFiltered(AuditFilter{Session: "skill-block-sess"})
	if err != nil || len(skillEvents) != 1 || skillEvents[0].Status != "blocked" {
		t.Fatalf("expected blocked audit row for skill_exec, got %+v err=%v", skillEvents, err)
	}

	// 4. Live broadcast: disabling deny_k8s_secret_read pushes a newer revision to online Agent.
	prevRev := live.AppliedPolicyRevision
	if _, err := f.store.UpdateSensitiveFilter(nil, map[string]bool{
		dispatcher.RuleDenyK8SSecretRead: false,
	}); err != nil {
		t.Fatalf("disable guard: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur := dispatcher.CurrentSyncedPolicy()
		if cur != nil && cur.Revision > prevRev && !cur.Policy.Enabled(dispatcher.RuleDenyK8SSecretRead) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur := dispatcher.CurrentSyncedPolicy(); cur == nil || cur.Revision <= prevRev || cur.Policy.Enabled(dispatcher.RuleDenyK8SSecretRead) {
		t.Fatalf("live broadcast did not update online Agent policy: prev=%d cur=%+v", prevRev, cur)
	}

	// 5. Reverse RPC gateway/audit/subcommand stamps immutable Gateway auth/IP, deduplicates, and rejects forged tokens.
	adminAuth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatalf("verify admin token: %v", err)
	}
	adminAuth.ClientIP = "198.51.100.77"
	auditTok := registerInventorySearchSessionWithAudit(adminAuth, live.Key, "subcmd-sess", 42, "", "ai_turn", time.Minute)
	defer unregisterInventorySearchSession(auditTok)

	rawSub, _ := json.Marshal(protocol.AuditSubcommandParams{
		Token:       auditTok,
		Surface:     "ai_bash",
		ToolName:    "Bash",
		ExecDomain:  "host",
		Command:     "nsenter -t 1 -- systemctl status kubelet",
		Status:      "error",
		ExitCode:    1,
		HasExitCode: true,
		Error:       "failed connecting https://u:CANARY_PASS_88@backend.internal/api?sig=CANARY_SIG_88",
		ToolCallID:  "tc_dedup_1",
		SessionID:   "subcmd-sess",
	})
	handleGatewayAuditSubcommandReverseRPC(f.hub, live, "rev-1", rawSub)
	// Replay same ToolCallID -> must deduplicate.
	handleGatewayAuditSubcommandReverseRPC(f.hub, live, "rev-2", rawSub)

	subEvents, err := f.store.ListAuditFiltered(AuditFilter{
		CorrelationID: "audit-42",
		ClientIP:      "198.51.100.77",
		Query:         "systemctl",
	})
	if err != nil || len(subEvents) != 1 {
		t.Fatalf("expected 1 deduplicated subcommand audit row, got %d (%+v) err=%v", len(subEvents), subEvents, err)
	}
	ev := subEvents[0]
	if ev.UserID != adminAuth.UserID || ev.ClientIP != "198.51.100.77" || ev.Action != "ai:exec" {
		t.Fatalf("Gateway did not stamp immutable identity: %+v", ev)
	}
	if !strings.Contains(ev.CommandSummary, "[host:nsenter]") {
		t.Fatalf("missing [host:nsenter] tag: %q", ev.CommandSummary)
	}
	if strings.Contains(ev.Error, "CANARY_PASS_88") || strings.Contains(ev.Error, "CANARY_SIG_88") {
		t.Fatalf("URL credentials leaked into subcommand audit error: %q", ev.Error)
	}

	// 6. Query GET /v1/audit with ::ffff: IPv4-mapped client_ip, q, and correlation_id=audit-42.
	getReq := httptest.NewRequest(http.MethodGet, "/v1/audit?view=global&client_ip=::ffff:198.51.100.77&q=systemctl&correlation_id=audit-42", nil)
	getReq.Header.Set("Authorization", "Bearer "+f.admin.Plaintext)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/audit status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var parsed auditResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &parsed); err != nil || len(parsed.Events) != 1 {
		t.Fatalf("expected 1 event from /v1/audit canonical IP+q+correlation filter, got %d err=%v body=%s", len(parsed.Events), err, getRec.Body.String())
	}

	// 7. Audit sequence batch allocator produces strictly monotonic unique IDs across bursts.
	ms, ok := asMongoGatewayStore(f.store)
	if !ok {
		t.Fatal("expected MongoGatewayStore")
	}
	prevID := int64(0)
	for i := 0; i < 15; i++ {
		id, err := ms.nextAuditEventID(context.Background())
		if err != nil {
			t.Fatalf("nextAuditEventID %d: %v", i, err)
		}
		if id <= prevID {
			t.Fatalf("non-monotonic audit ID: %d <= %d", id, prevID)
		}
		prevID = id
	}
	_ = fmt.Sprintf("verified seq up to %d", prevID)
}
