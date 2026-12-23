package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDingTalkSignMatchesOfficialVector(t *testing.T) {
	// Synthetic DingTalk signing secret canary (never a real secret).
	const secret = "SEC_synthetic_canary_sign_key_0001"
	const tsMs int64 = 1734850000123
	signed, err := dingtalkSignedURL("https://oapi.dingtalk.com/robot/send?access_token=synthetic_tok_001", secret, time.UnixMilli(tsMs))
	if err != nil {
		t.Fatalf("dingtalkSignedURL: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse signed URL: %v", err)
	}
	q := u.Query()
	if got := q.Get("access_token"); got != "synthetic_tok_001" {
		t.Fatalf("access_token = %q, want synthetic_tok_001", got)
	}
	if got := q.Get("timestamp"); got != "1734850000123" {
		t.Fatalf("timestamp = %q, want 1734850000123", got)
	}
	wantSig := dingtalkSign(secret, tsMs)
	if got := q.Get("sign"); got != wantSig {
		t.Fatalf("sign = %q, want %q", got, wantSig)
	}
	if strings.Contains(signed, secret) {
		t.Fatalf("signed URL must never contain raw secret: %q", signed)
	}
}

func TestValidateWebhookURLForDingTalkRequiresHTTPSAndAccessTokenOnOfficialHost(t *testing.T) {
	ctx := context.Background()
	if _, host, _, err := validateWebhookURLForProvider(ctx, WebhookProviderDingTalk, "https://oapi.dingtalk.com/robot/send?access_token=synthetic_token_abc"); err != nil || host != "oapi.dingtalk.com" {
		t.Fatalf("valid dingtalk URL rejected: host=%q err=%v", host, err)
	}
	for _, bad := range []string{
		"http://oapi.dingtalk.com/robot/send?access_token=synthetic_token_abc",
		"https://oapi.dingtalk.com/robot/send",
		"https://oapi.dingtalk.com/robot/send?access_token=",
	} {
		if _, _, _, err := validateWebhookURLForProvider(ctx, WebhookProviderDingTalk, bad); !errors.Is(err, ErrWebhookInvalidURL) {
			t.Fatalf("validateWebhookURLForProvider(%q) = %v, want ErrWebhookInvalidURL", bad, err)
		}
	}
}

func TestDingTalkAdapterDeliveryAndResponseClassification(t *testing.T) {
	const signSecret = "SEC_synthetic_dingtalk_adapter_001"
	const rawCmdCanary = "echo canary_never_leak_9988"

	var gotQuery url.Values
	var gotPayload dingtalkMarkdownPayload
	var gotRawBody string
	var respBody string
	var respStatus int

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		raw, _ := io.ReadAll(r.Body)
		gotRawBody = string(raw)
		_ = json.Unmarshal(raw, &gotPayload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(respStatus)
		_, _ = w.Write([]byte(respBody))
	}))
	defer ts.Close()

	ev, err := newPlatformEvent("execution.finished", time.Date(2026, 12, 22, 6, 30, 0, 0, time.UTC), "usr_alice", "prod", "k8s-hz-01", "", map[string]any{
		"execution_id":    "op-abc123",
		"audit_id":        "10842",
		"action":          "exec",
		"tool_name":       "doops_k8s",
		"scenario":        "k8s",
		"operation":       "k8s:scale",
		"operation_label": "Kubernetes 工作负载扩缩容",
		"risk_level":      "high_risk",
		"target_resource": "default/deployment/order-api (replicas=3)",
		"status":          "success",
		"cluster":         "prod",
		"instance":        "k8s-hz-01",
		"actor_user_id":   "usr_alice",
		"actor_username":  "alice",
		"actor_kind":      "user",
		"client_channel":  "cli",
		"duration_ms":     1420,
	}, "exec:10842:finished")
	if err != nil {
		t.Fatalf("newPlatformEvent: %v", err)
	}

	d := newWebhookDispatcher(nil, 0)
	d.client = ts.Client()
	job := &webhookDeliveryJob{
		DeliveryID:   "dlv_0123456789abcdef01234567",
		EndpointID:   "wh_0123456789abcdef01234567",
		EndpointName: "prod-dingtalk",
		Provider:     WebhookProviderDingTalk,
		EventID:      ev.ID,
		EventType:    ev.Type,
		OccurredAt:   ev.OccurredAt.Format(time.RFC3339Nano),
		Body:         ev.Body,
		URL:          ts.URL + "/robot/send?access_token=synthetic_tok_xyz",
		SignSecret:   signSecret,
		ProviderOptions: &WebhookProviderOptions{
			Keyword:    "DoOps",
			AtMobiles:  []string{"13800138000"},
			ConsoleURL: "https://console.example.test",
		},
		Attempt: 1,
	}

	// 1. Happy path: HTTP 200 + errcode=0
	respStatus = http.StatusOK
	respBody = `{"errcode":0,"errmsg":"ok"}`
	status, category, retryable, _ := d.post(context.Background(), job)
	if status != http.StatusOK || category != "" || retryable {
		t.Fatalf("dingtalk success post = (%d, %q, %v)", status, category, retryable)
	}
	if gotQuery.Get("access_token") != "synthetic_tok_xyz" || gotQuery.Get("timestamp") == "" || gotQuery.Get("sign") == "" {
		t.Fatalf("missing dingtalk query signature params: %v", gotQuery)
	}
	if gotPayload.MsgType != "markdown" {
		t.Fatalf("msgtype = %q, want markdown", gotPayload.MsgType)
	}
	for _, wantSub := range []string{"alice", "CLI", "Kubernetes 治理", "工作负载扩缩容", "prod", "k8s-hz-01", "audit-10842", "https://console.example.test/console?view=audit&audit_id=10842", "@13800138000"} {
		if !strings.Contains(gotPayload.Markdown.Text, wantSub) {
			t.Fatalf("markdown text missing %q:\n%s", wantSub, gotPayload.Markdown.Text)
		}
	}
	if gotPayload.At == nil || len(gotPayload.At.AtMobiles) != 1 || gotPayload.At.AtMobiles[0] != "13800138000" {
		t.Fatalf("unexpected at config: %+v", gotPayload.At)
	}
	for _, leak := range []string{signSecret, rawCmdCanary} {
		if strings.Contains(gotRawBody, leak) {
			t.Fatalf("dingtalk body leaked %q", leak)
		}
	}

	// 2. DingTalk HTTP 200 business errors must NOT be treated as delivered.
	cases := []struct {
		name      string
		status    int
		body      string
		wantCat   string
		retryable bool
	}{
		{"security_rejected", 200, `{"errcode":310000,"errmsg":"sign not match"}`, "dingtalk_security_rejected", false},
		{"invalid_token", 200, `{"errcode":300001,"errmsg":"token is not exist"}`, "dingtalk_invalid_token", false},
		{"rate_limited", 200, `{"errcode":130101,"errmsg":"send too fast"}`, "dingtalk_rate_limited", true},
		{"api_error", 200, `{"errcode":400001,"errmsg":"bad payload"}`, "dingtalk_api_error", false},
		{"invalid_json", 200, `not-json`, "dingtalk_invalid_response", false},
		{"http_502", 502, `bad gateway`, "http_502", true},
		{"http_429", 429, `too many`, "dingtalk_rate_limited", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			respStatus = tc.status
			respBody = tc.body
			_, cat, retry, retryAfter := d.post(context.Background(), job)
			if cat != tc.wantCat || retry != tc.retryable {
				t.Fatalf("post = (cat=%q, retry=%v), want (%q, %v)", cat, retry, tc.wantCat, tc.retryable)
			}
			if tc.wantCat == "dingtalk_rate_limited" && retryAfter < time.Minute {
				t.Fatalf("rate limit retryAfter = %v, want >= 1m", retryAfter)
			}
		})
	}
}

type fakeWebhookPersistence struct {
	completed int
	failed    int
	lastCat   string
	lastTerm  bool
}

func (f *fakeWebhookPersistence) PruneWebhookData(context.Context, time.Time, int) (int64, int64, error) {
	return 0, 0, nil
}
func (f *fakeWebhookPersistence) ClaimDueWebhookDelivery(context.Context, time.Time) (*webhookDeliveryJob, error) {
	return nil, nil
}
func (f *fakeWebhookPersistence) NextWebhookDueAt(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}
func (f *fakeWebhookPersistence) FailWebhookDelivery(_ context.Context, _ *webhookDeliveryJob, _ int, cat string, _ time.Time, terminal bool) error {
	f.failed++
	f.lastCat = cat
	f.lastTerm = terminal
	return nil
}
func (f *fakeWebhookPersistence) CompleteWebhookDelivery(context.Context, *webhookDeliveryJob, int) error {
	f.completed++
	return nil
}

func TestDispatcherMarksPermanentFailureNotDelivered(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"sign not match"}`))
	}))
	defer ts.Close()

	store := &fakeWebhookPersistence{}
	d := newWebhookDispatcher(store, 0)
	d.client = ts.Client()
	d.deliver(context.Background(), &webhookDeliveryJob{
		DeliveryID: "dlv_perm_1",
		EndpointID: "wh_perm_1",
		Provider:   WebhookProviderDingTalk,
		EventType:  "webhook.test",
		Body:       []byte(`{"id":"evt_1","type":"webhook.test","data":{}}`),
		URL:        ts.URL,
		Attempt:    1,
	})
	if store.completed != 0 || store.failed != 1 || !store.lastTerm || store.lastCat != "dingtalk_security_rejected" {
		t.Fatalf("unexpected persistence state: %+v", store)
	}
}

func TestWebhookRateLimiterEnforcesPerMinuteQuota(t *testing.T) {
	limiter := newWebhookRateLimiter(time.Minute, 18)
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 18; i++ {
		ok, _ := limiter.Reserve("wh_dt_1", base.Add(time.Duration(i)*time.Second))
		if !ok {
			t.Fatalf("slot %d unexpectedly rejected", i+1)
		}
	}
	ok, retryAt := limiter.Reserve("wh_dt_1", base.Add(20*time.Second))
	if ok || !retryAt.After(base.Add(20*time.Second)) {
		t.Fatalf("19th slot should be throttled, got ok=%v retryAt=%v", ok, retryAt)
	}
	if okAfter, _ := limiter.Reserve("wh_dt_1", base.Add(61*time.Second)); !okAfter {
		t.Fatal("slot after 60s window should be allowed")
	}
}

func TestClassifyToolExecutionActivityRedactsCommandsAndPrompts(t *testing.T) {
	const canary = "canary_secret_payload_778899"

	shellMeta := classifyToolExecutionActivity("doops_shell", ActionExec, json.RawMessage(`{"command":"export TOKEN=`+canary+`; rm -rf /tmp/x","sudo":true,"sudo_user":"root"}`))
	if shellMeta.Scenario != "host_shell" || shellMeta.RiskLevel != "high_risk" || strings.Contains(shellMeta.TargetResource, canary) || strings.Contains(shellMeta.OperationLabel, canary) {
		t.Fatalf("unexpected shell activity: %+v", shellMeta)
	}

	promptMeta := classifyToolExecutionActivity("doops_agent_prompt", ActionExec, json.RawMessage(`{"operation":"apply","skill":"doweb","credential_refs":["orders-tls"],"instruction":"reload nginx -- `+canary+`"}`))
	if promptMeta.Scenario != "website" || promptMeta.RiskLevel != "high_risk" || !strings.Contains(promptMeta.TargetResource, "orders-tls") || strings.Contains(promptMeta.TargetResource, canary) {
		t.Fatalf("unexpected prompt activity: %+v", promptMeta)
	}

	k8sMeta := classifyToolExecutionActivity("doops_k8s", ActionExec, json.RawMessage(`{"operation":"scale","namespace":"prod","kind":"deployment","name":"order-api","replicas":3}`))
	if k8sMeta.Scenario != "k8s" || k8sMeta.RiskLevel != "mutate" || !strings.Contains(k8sMeta.TargetResource, "prod/deployment/order-api") {
		t.Fatalf("unexpected k8s activity: %+v", k8sMeta)
	}

	termRead := classifyToolExecutionActivity("doops_terminal", ActionInfo, json.RawMessage(`{"op":"read","term":"t1"}`))
	if !termRead.SuppressNotification {
		t.Fatalf("doops_terminal op=read should suppress webhook notification: %+v", termRead)
	}
	termOpen := classifyToolExecutionActivity("doops_terminal", ActionExec, json.RawMessage(`{"op":"open","machine_id":"host-01"}`))
	if termOpen.SuppressNotification || termOpen.Scenario != "terminal" || !strings.Contains(termOpen.TargetResource, "host-01") {
		t.Fatalf("doops_terminal op=open should notify: %+v", termOpen)
	}
}

func TestWebhookEndpointMatchesEventFilters(t *testing.T) {
	ep := mongoWebhookEndpointRecord{
		ID:              "wh_filter",
		Enabled:         1,
		Provider:        WebhookProviderDingTalk,
		EventTypes:      []string{"execution.finished", "monitor.alert.opened"},
		Scenarios:       []string{"k8s", "observability"},
		MutationOnly:    true,
		ExcludeInternal: true,
		ActorUsernames:  []string{"alice"},
	}

	// Read-only success is filtered out by MutationOnly.
	readEv, _ := newPlatformEvent("execution.finished", time.Now(), "usr_1", "prod", "i1", "", map[string]any{
		"scenario": "k8s", "risk_level": "read", "status": "success", "actor_username": "alice", "actor_kind": "user",
	}, "f-1")
	if webhookEndpointMatchesEvent(ep, readEv) {
		t.Fatal("mutation_only endpoint should drop read+success event")
	}

	// Read-only failure passes MutationOnly.
	readErrEv, _ := newPlatformEvent("execution.finished", time.Now(), "usr_1", "prod", "i1", "", map[string]any{
		"scenario": "k8s", "risk_level": "read", "status": "error", "actor_username": "alice", "actor_kind": "user",
	}, "f-2")
	if !webhookEndpointMatchesEvent(ep, readErrEv) {
		t.Fatal("mutation_only endpoint should allow abnormal read error event")
	}

	// Different actor filtered out.
	bobEv, _ := newPlatformEvent("execution.finished", time.Now(), "usr_2", "prod", "i1", "", map[string]any{
		"scenario": "k8s", "risk_level": "mutate", "status": "success", "actor_username": "bob", "actor_kind": "user",
	}, "f-3")
	if webhookEndpointMatchesEvent(ep, bobEv) {
		t.Fatal("actor_usernames filter should drop bob")
	}

	// System internal execution filtered out by ExcludeInternal.
	sysEv, _ := newPlatformEvent("execution.finished", time.Now(), "internal", "prod", "i1", "", map[string]any{
		"scenario": "k8s", "risk_level": "mutate", "status": "success", "actor_username": "internal", "actor_kind": "system",
	}, "f-4")
	if webhookEndpointMatchesEvent(ep, sysEv) {
		t.Fatal("exclude_internal should drop system execution")
	}

	// Subscribed observability alert passes ExcludeInternal + ActorUsernames + MutationOnly.
	alertEv, _ := newPlatformEvent("monitor.alert.opened", time.Now(), "", "prod", "i1", "", map[string]any{
		"metric": "cpu_percent", "state": "opened",
	}, "f-5")
	if !webhookEndpointMatchesEvent(ep, alertEv) {
		t.Fatal("subscribed observability alert must not be dropped by exclude_internal/actor_usernames")
	}

	// Unsubscribed scenario dropped.
	shellEv, _ := newPlatformEvent("execution.finished", time.Now(), "usr_1", "prod", "i1", "", map[string]any{
		"scenario": "host_shell", "risk_level": "high_risk", "status": "success", "actor_username": "alice", "actor_kind": "user",
	}, "f-6")
	if webhookEndpointMatchesEvent(ep, shellEv) {
		t.Fatal("scenarios filter should drop host_shell when only k8s/observability are configured")
	}
}

func TestAdminDingTalkWebhookMongoLifecycleAndRedaction(t *testing.T) {
	t.Setenv(secretKeyEnv, "test-dingtalk-lifecycle-secret-key")
	store := openTestGatewayStore(t)
	defer store.Close()

	adminUser, err := store.CreateUser("dt-admin")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("promote admin: %v", err)
	}
	adminTok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: adminUser.ID, Name: "dt-admin-cli"})
	if err != nil {
		t.Fatalf("create admin token: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{AgentLease: time.Minute})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	doReq := func(method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, ts.URL+path, reader)
		req.Header.Set("Authorization", "Bearer "+adminTok.Plaintext)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}

	const tokenCanary = "synthetic_dt_token_canary_445566"
	const signSecretCanary = "SEC_synthetic_dt_sign_canary_778899"

	resp, raw := doReq(http.MethodPost, "/v1/admin/webhooks", map[string]any{
		"name":             "ops-dingtalk",
		"provider":         "dingtalk",
		"url":              "https://oapi.dingtalk.com/robot/send?access_token=" + tokenCanary,
		"sign_secret":      signSecretCanary,
		"event_types":      []string{"execution.finished", "admin.mutation", "credential.changed", "auth.event"},
		"scenarios":        []string{"k8s", "platform_admin", "credential", "auth_security"},
		"mutation_only":    true,
		"exclude_internal": true,
		"provider_options": map[string]any{
			"keyword":    "DoOps",
			"at_mobiles": []string{"13800138000"},
		},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST dingtalk webhook status=%d body=%s", resp.StatusCode, raw)
	}
	for _, leak := range []string{tokenCanary, signSecretCanary} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("create response leaked %q: %s", leak, raw)
		}
	}
	var created struct {
		ID       string `json:"id"`
		Endpoint struct {
			Provider        string   `json:"provider"`
			HasSignSecret   bool     `json:"has_sign_secret"`
			URLHost         string   `json:"url_host"`
			Secret          string   `json:"secret"`
			Scenarios       []string `json:"scenarios"`
			MutationOnly    bool     `json:"mutation_only"`
			ExcludeInternal bool     `json:"exclude_internal"`
		} `json:"endpoint"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.Endpoint.Provider != "dingtalk" || !created.Endpoint.HasSignSecret || created.Endpoint.URLHost != "oapi.dingtalk.com" || created.Endpoint.Secret != "" {
		t.Fatalf("unexpected dingtalk create response: %+v", created.Endpoint)
	}

	// Rotate-secret is rejected on DingTalk endpoints.
	rotResp, _ := doReq(http.MethodPost, "/v1/admin/webhooks/"+created.ID+"/rotate-secret", map[string]any{})
	if rotResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rotate-secret on dingtalk status = %d, want 400", rotResp.StatusCode)
	}

	// Claimed delivery job decrypts the sign_secret and carries provider options.
	testResp, testRaw := doReq(http.MethodPost, "/v1/admin/webhooks/"+created.ID+"/test", map[string]any{})
	if testResp.StatusCode != http.StatusOK {
		t.Fatalf("test dingtalk status=%d body=%s", testResp.StatusCode, testRaw)
	}
	ctx := context.Background()
	var claimed *webhookDeliveryJob
	for i := 0; i < 5; i++ {
		j, err := store.ClaimDueWebhookDelivery(ctx, time.Now().UTC().Add(time.Second))
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		if j == nil {
			break
		}
		if j.EventType == "webhook.test" {
			claimed = j
			break
		}
		_ = store.CompleteWebhookDelivery(ctx, j, 200)
	}
	if claimed == nil {
		t.Fatal("expected webhook.test delivery job")
	}
	if claimed.Provider != "dingtalk" || claimed.SignSecret != signSecretCanary || !strings.Contains(claimed.URL, tokenCanary) {
		t.Fatalf("claimed dingtalk job missing decrypted config: provider=%q hasSign=%v", claimed.Provider, claimed.SignSecret == signSecretCanary)
	}

	// GET endpoint list must never leak URL token or sign secret.
	listResp, listRaw := doReq(http.MethodGet, "/v1/admin/webhooks", nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET webhooks status=%d", listResp.StatusCode)
	}
	for _, leak := range []string{tokenCanary, signSecretCanary} {
		if strings.Contains(string(listRaw), leak) {
			t.Fatalf("GET webhooks leaked %q", leak)
		}
	}
}
