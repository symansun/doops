package server

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const doAppPluginPath = "/v1/plugins/doapp"

func doAppJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Exercise the real Gateway mux, target grant, Mongo inventory and audit lookup
// against an isolated origin. The execution event is synthetic test evidence.
func doAppFixture(t *testing.T, o doAppOrigin, src doAppSource) (*executionLifecycleFixture, CreatedToken, doAppOperation) {
	t.Helper()
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: o.Cluster, Instance: o.Instance}); err != nil {
		t.Fatal(err)
	}
	op := f.user(t, "doapp-operator", ScopeGrant{Cluster: o.Cluster, Instance: o.Instance})
	active := true
	ns := src.Namespace
	if ns == "" {
		ns = "default"
	}
	sys := businessSystemInput{AssetID: o.BusinessSystemRef, Name: "Test Business", Owner: "ops", Active: &active,
		Deployments: []inventoryBusinessDeployment{{Cluster: o.Cluster, Instance: o.Instance, Namespace: ns, Application: "test-app"}}}
	if o.Domain != "" {
		sys.Websites = []inventoryBusinessWebsite{{Cluster: o.Cluster, Instance: o.Instance, Name: "Test", Scheme: "https", Domain: o.Domain, Path: "/"}}
	}
	f.http(t, f.admin, "POST", "/v1/assets/systems", doAppJSON(t, businessInventoryRequest{Action: "create", System: &sys}), 200)
	return f, op, doAppOperation{Cluster: o.Cluster, Instance: o.Instance, OriginID: o.OriginID, Action: "deliver", Reviewed: true, Revision: 1, Source: &src}
}

func doAppEvidence(t *testing.T, f *executionLifecycleFixture, op CreatedToken, d doAppOperation) string {
	t.Helper()
	auth, err := f.store.VerifyUserToken(op.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	event := AuditEvent{Cluster: d.Cluster, Instance: d.Instance, Action: ActionExec, CommandSummary: "synthetic isolated fixture"}
	if d.RequestID != "" && d.Source.Service == agentserver.BlueGreenName(d.RequestID) {
		event.Session = d.Source.Service
		event.CommandSummary = "doops_k8s blue-green-install namespace=" + d.Source.Namespace + " resource=deployment/" + event.Session + " image=registry.test/courses:" + d.Version
	}
	audit, err := f.store.StartAudit(event.withAuth(auth))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.FinishAudit(audit, AuditFinish{Status: "success"}); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(audit, 10)
}

// Optional local interop probe for the independent DoApp test listener.
func TestDoAppPluginLocalInterop(t *testing.T) {
	file := os.Getenv("DOOPS_DOAPP_E2E_SOURCE")
	if file == "" {
		t.Skip("use a disposable loopback listener and explicit local source fixture")
	}
	c, on, err := loadDoAppConfig()
	if err != nil || !on {
		t.Fatal("invalid isolated DoApp config")
	}
	u, _ := url.Parse(c.URL)
	if !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("test requires a literal loopback listener")
	}
	var src doAppSource
	b, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(b, &src) != nil {
		t.Fatal("invalid synthetic source")
	}
	f, op, d := doAppFixture(t, c.Origins[0], src)
	action := doAppOperation{Cluster: d.Cluster, Instance: d.Instance, OriginID: d.OriginID, Action: "requests"}
	if phase := os.Getenv("DOOPS_DOAPP_E2E_PHASE"); phase == "candidate" || phase == "restored" {
		action.Action = "status"
		var receipt doAppReceipt
		raw := f.http(t, op, "POST", doAppPluginPath, doAppJSON(t, action), 200)
		if json.Unmarshal(raw, &receipt) != nil || len(receipt.Sites) != 1 {
			t.Fatal("one live baseline expected")
		}
		s := receipt.Sites[0]
		expires, err := time.Parse(time.RFC3339Nano, s.ActiveExpiresAt)
		if err != nil || !expires.After(time.Now()) || s.Revision != 1 || s.State != "verified" || s.ActiveService != "courses" || s.ActiveVersion != "v2" ||
			s.ActiveNamespace != "teaching" || s.ActiveUID != "service-7" || s.GatewaysTotal == 0 || s.GatewaysApplied != s.GatewaysTotal {
			t.Fatal("active version, identity or gateway acknowledgement missing")
		}
		if phase == "restored" {
			if receipt.Revision != 2 || receipt.State != "ready" || !receipt.RolledBack {
				t.Fatal("rollback changed the candidate")
			}
			return
		}
		action.Action, d.Revision = "requests", 2
	}
	var jobs struct{ Requests []doAppRequest }
	raw := f.http(t, op, "POST", doAppPluginPath, doAppJSON(t, action), 200)
	if json.Unmarshal(raw, &jobs) != nil || int64(len(jobs.Requests)) != d.Revision || jobs.Requests[0].State != "pending" {
		t.Fatal("one pending application expected")
	}
	job := jobs.Requests[0]
	action.Action, action.RequestID = "claim", job.ID
	var claimed doAppRequest
	raw = f.http(t, op, "POST", doAppPluginPath, doAppJSON(t, action), 200)
	if json.Unmarshal(raw, &claimed) != nil || claimed.ID != job.ID || claimed.State != "claimed" {
		t.Fatal("claim not confirmed")
	}
	d.RequestID, d.Version, d.RollbackVersion = job.ID, job.Version, job.RollbackVersion
	if d.Revision == 2 && d.Source.Service != agentserver.BlueGreenName(job.ID) {
		t.Fatal("candidate service does not match the deployment request")
	}
	d.EvidenceRef = doAppEvidence(t, f, op, d)
	for _, q := range []doAppOperation{d, {Cluster: d.Cluster, Instance: d.Instance, OriginID: d.OriginID, Action: "status"}} {
		var receipt doAppReceipt
		raw := f.http(t, op, "POST", doAppPluginPath, doAppJSON(t, q), 200)
		if json.Unmarshal(raw, &receipt) != nil || receipt.Revision != d.Revision || receipt.OriginID != d.OriginID || receipt.State != "ready" {
			t.Fatalf("unexpected %s receipt: %s", q.Action, raw)
		}
		t.Logf("%s confirmed origin=%s revision=%d state=%s", q.Action, receipt.OriginID, receipt.Revision, receipt.State)
	}
}

func TestDoAppPluginHTTP(t *testing.T) {
	t.Setenv("DOOPS_DOAPP_CONFIG", "")
	o := doAppOrigin{Cluster: "dev", Instance: "local", TargetRef: "campus-test", BusinessSystemRef: "SYS-1", OriginID: "course", Domain: "course.example.test"}
	src := doAppSource{Type: "host", Host: "app.internal", Scheme: "https", Port: 8443, EntryPath: "/index.html"}
	f, op, d := doAppFixture(t, o, src)
	d.EvidenceRef = doAppEvidence(t, f, op, d)
	auth, err := f.store.VerifyUserToken(op.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	cert, key := credentialTestCertificate(t, "pkcs8")
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(cert)) {
		t.Fatal("missing client trust root")
	}
	var calls atomic.Int32
	var mode atomic.Int32
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if len(r.TLS.VerifiedChains) == 0 || r.Header.Get("X-DoOps-Connection") != "campus" || r.Header.Get("X-DoOps-Target") != o.TargetRef || r.Header.Get("X-DoOps-System") != o.BusinessSystemRef || r.Header.Get("X-DoOps-Actor") != auth.UserID || r.Header.Get("X-Request-ID") == "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("invalid plugin identity")
		}
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			http.Redirect(w, r, "/forbidden-redirect", 307)
			return
		case 2:
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":"conflict","message":"secret-canary"}`)
			return
		case 3:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"origin_not_found"}`)
			return
		case 4:
			fmt.Fprint(w, `{"originId":"other","revision":2,"state":"ready","updatedAt":"2026-01-01T00:00:00Z"}`)
			return
		}
		const base = "/integrations/doops/v1"
		res := doAppReceipt{OriginID: o.OriginID, Revision: 1, State: "ready", Sites: []doAppSite{}, UpdatedAt: time.Now()}
		pending := doAppRequest{ID: "req-1", TargetRef: o.TargetRef, BusinessSystemRef: o.BusinessSystemRef, Version: "v2", RollbackVersion: "v1", State: "pending", UpdatedAt: time.Now()}
		var out any
		switch r.Method + " " + r.URL.Path {
		case "PUT " + base + "/origins/course":
			var sent struct {
				TargetRef, BusinessSystemRef, Version, RequestID string
				Source                                           doAppSource
				Verification                                     struct {
					CheckedAt, ExpiresAt         time.Time
					EvidenceRef, RollbackVersion string
				}
			}
			if json.NewDecoder(r.Body).Decode(&sent) != nil || sent.TargetRef != o.TargetRef || sent.BusinessSystemRef != o.BusinessSystemRef || sent.Source != src || sent.Verification.EvidenceRef != d.EvidenceRef || sent.Verification.ExpiresAt.Sub(sent.Verification.CheckedAt) != 15*time.Minute || sent.Version != "v2" || sent.Verification.RollbackVersion != "v1" || sent.RequestID != "req-1" {
				t.Error("incorrect delivery payload")
			}
			out = res
		case "GET " + base + "/origins/course/status":
			res.Sites = []doAppSite{{Slug: "course-public", Revision: 1, State: "pending_sync"}}
			res.State = "pending_sync"
			out = res
		case "POST " + base + "/origins/course/withdraw":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"revision":2}` {
				t.Error("invalid withdrawal")
			}
			res.State = "withdrawn"
			res.Revision = 2
			out = res
		case "GET " + base + "/requests":
			if r.URL.Query().Get("businessSystemRef") != o.BusinessSystemRef || r.URL.Query().Get("targetRef") != o.TargetRef {
				t.Error("unscoped request list")
			}
			// A valid history can exceed a single receipt's 256 KiB cap.
			history := make([]doAppRequest, 1600)
			for i := range history {
				history[i] = pending
				history[i].ID = fmt.Sprintf("req-%d", i+1)
			}
			out = map[string]any{"requests": history}
		case "POST " + base + "/requests/req-1/decision":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["action"] != "claim" || body["businessSystemRef"] != o.BusinessSystemRef || body["targetRef"] != o.TargetRef {
				t.Error("unscoped decision")
			}
			pending.State = "claimed"
			out = pending
		default:
			t.Errorf("unexpected private route: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	ts.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	ts.StartTLS()
	defer ts.Close()
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		filename := filepath.Join(dir, name)
		if err := os.WriteFile(filename, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return filename
	}
	c := doAppConfig{URL: ts.URL, Connection: "campus", Origins: []doAppOrigin{o},
		CertFile: write("client.pem", cert), KeyFile: write("key.pem", key), CAFile: write("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})))}
	const query = doAppPluginPath + "?cluster=dev&instance=local"
	if raw := f.http(t, op, "GET", query, "", 200); !strings.Contains(string(raw), `"enabled":false`) {
		t.Fatal(string(raw))
	}
	t.Setenv("DOOPS_DOAPP_CONFIG", write("config.json", doAppJSON(t, c)))
	restart := func() {
		mux := http.NewServeMux()
		f.hub.RegisterRoutes(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		f.server = srv
	}
	restart()
	unauthorized := f.user(t, "elsewhere", ScopeGrant{Cluster: "dev", Instance: "unrelated"})
	f.http(t, CreatedToken{}, "GET", query, "", 401)
	f.http(t, unauthorized, "GET", query, "", 403)
	if raw := string(f.http(t, op, "GET", query, "", 200)); !strings.Contains(raw, `"originId":"course"`) || !strings.Contains(raw, `"domain":"course.example.test"`) || strings.Contains(raw, "key.pem") {
		t.Fatal(raw)
	}
	d.Version, d.RollbackVersion, d.RequestID = "v2", "v1", "req-1"
	post := func(task doAppOperation, want int) string {
		t.Helper()
		return string(f.http(t, op, "POST", doAppPluginPath, doAppJSON(t, task), want))
	}
	f.http(t, unauthorized, "POST", doAppPluginPath, doAppJSON(t, d), 403)
	f.http(t, f.admin, "POST", doAppPluginPath, doAppJSON(t, d), 409)
	f.http(t, op, "POST", doAppPluginPath, strings.TrimSuffix(doAppJSON(t, d), "}")+`,"skipTLS":true}`, 400)
	bad := d
	bad.Reviewed = false
	post(bad, 400)
	bad = d
	bad.OriginID = "another"
	post(bad, 403)
	bad = d
	bad.Source = &doAppSource{Type: "host", Host: "127.0.0.1", Port: 80, Scheme: "http"}
	post(bad, 400)
	bad.Source = &doAppSource{Type: "kubernetes", Namespace: "other", Service: "svc", UID: "uid-1", Port: 80, Scheme: "http"}
	post(bad, 403)
	bad = d
	bad.EvidenceRef = "123456789"
	post(bad, 409)
	for _, event := range []struct {
		status string
		ended  time.Time
	}{
		{"error", time.Now()}, {"success", time.Now().Add(-16 * time.Minute)},
	} {
		id, err := f.store.StartAudit(AuditEvent{Cluster: o.Cluster, Instance: o.Instance, Action: ActionExec, StartedAt: event.ended.Add(-time.Second)}.withAuth(auth))
		if err != nil {
			t.Fatal(err)
		}
		if err = f.store.FinishAudit(id, AuditFinish{Status: event.status, EndedAt: event.ended}); err != nil {
			t.Fatal(err)
		}
		bad.EvidenceRef = strconv.FormatInt(id, 10)
		post(bad, 409)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid operation reached the connector")
	}
	q := doAppOperation{Cluster: o.Cluster, Instance: o.Instance, OriginID: o.OriginID, Action: "requests"}
	if list := post(q, 200); len(list) <= 256<<10 || !strings.Contains(list, `"id":"req-1600"`) || strings.Count(list, `"state":"pending"`) != 1600 {
		t.Fatal("missing request history")
	}
	q.RequestID, q.Action = "req-1", "claim"
	if !strings.Contains(post(q, 200), `"state":"claimed"`) {
		t.Fatal("unconfirmed decision")
	}
	if !strings.Contains(post(d, 200), `"state":"ready"`) {
		t.Fatal("no delivery receipt")
	}
	q.Action, q.RequestID = "status", ""
	if !strings.Contains(post(q, 200), `"slug":"course-public"`) {
		t.Fatal("missing site receipt")
	}
	q.Action, q.Revision = "withdraw", 2
	if !strings.Contains(post(q, 200), `"state":"withdrawn"`) {
		t.Fatal("unconfirmed withdrawal")
	}
	mode.Store(1)
	post(d, 502)
	if calls.Load() != 6 {
		t.Fatal("redirect followed")
	}
	mode.Store(2)
	if strings.Contains(post(d, 409), "secret-canary") {
		t.Fatal("upstream error leaked")
	}
	q.Action, q.Revision = "status", 0
	mode.Store(3)
	if !strings.Contains(post(q, 200), `"state":"unregistered"`) {
		t.Fatal("unknown initial status")
	}
	mode.Store(4)
	post(q, 502)
	events, err := f.store.ListAuditFiltered(AuditFilter{UserID: auth.UserID, Action: "doapp:deliver", Status: "success"})
	if err != nil || len(events) != 1 || !strings.Contains(events[0].CommandSummary, "reviewed=true evidence="+d.EvidenceRef) {
		t.Fatalf("wrong audited delivery count %d %v", len(events), err)
	}

	before := calls.Load()
	write("key.pem", "")
	restart()
	post(d, 503)
	write("key.pem", key)
	write("ca.pem", cert)
	restart()
	post(d, 502)
	grants, err := f.store.ListGrants(auth.UserID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("operator grant unavailable: %v", err)
	}
	if err = f.store.DeleteGrant(grants[0].ID); err != nil {
		t.Fatal(err)
	}
	f.http(t, op, "GET", query, "", 403)
	post(d, 403)
	if calls.Load() != before {
		t.Fatal("invalid credentials or revoked operator reached the connector")
	}
}

func TestDoAppPluginReceiptOwnership(t *testing.T) {
	op := doAppOperation{Action: "status"}
	origin := doAppOrigin{OriginID: "course"}
	for _, sites := range []string{"null", "[]", `[{"slug":"test","state":"verified","revision":2}]`} {
		body := fmt.Sprintf(`{"originId":"course","revision":1,"state":"published","updatedAt":"2026-01-01T00:00:00Z","sites":%s}`, sites)
		if _, issue := op.receipt(origin, []byte(body)); issue != doAppUnknown {
			t.Fatal("accepted incomplete site ownership evidence")
		}
	}
	body := []byte(`{"originId":"course","revision":2,"state":"withdrawn","updatedAt":"2026-01-01T00:00:00Z","sites":[{"slug":"course","state":"verified","revision":1}]}`)
	if _, issue := op.receipt(origin, body); issue != nil {
		t.Fatal("withdrawal lost a published site")
	}
}

func TestDoAppPluginGatewayReceipt(t *testing.T) {
	for _, v := range []struct {
		applied, total int
		valid          bool
	}{{0, 2, true}, {1, 2, true}, {2, 2, true}, {-1, 2, false}, {3, 2, false}, {0, -1, false}} {
		raw := fmt.Sprintf(`{"originId":"course","revision":1,"state":"pending_sync","updatedAt":"2026-01-01T00:00:00Z","sites":[{"slug":"course","revision":1,"state":"pending_sync","gatewaysApplied":%d,"gatewaysTotal":%d}]}`, v.applied, v.total)
		got, issue := (doAppOperation{Action: "status"}).receipt(doAppOrigin{OriginID: "course"}, []byte(raw))
		if (issue == nil) != v.valid {
			t.Fatalf("unexpected result for %d/%d", v.applied, v.total)
		}
		if v.valid {
			s := got.(doAppReceipt).Sites[0]
			if s.GatewaysApplied != v.applied || s.GatewaysTotal != v.total {
				t.Fatalf("lost gateway progress: %+v", s)
			}
		}
	}
}
