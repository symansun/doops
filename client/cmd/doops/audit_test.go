package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAuditListSupportsClientIPQueryAndUTF8Truncation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audit" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"events": []map[string]any{
				{
					"id":              101,
					"user_id":         "usr_1",
					"username":        "alice",
					"token_id":        "tok_1",
					"client_ip":       "198.51.100.77",
					"user_agent":      "doops-cli/test",
					"cluster":         "prod",
					"instance":        "node-1",
					"action":          "terminal:exec",
					"session":         "sess-1",
					"command_summary": "[host:nsenter] " + strings.Repeat("运维宿主机安全审计命令", 10) + " --done",
					"status":          "success",
					"started_at":      "2027-01-02T12:00:00Z",
				},
			},
		})
	}))
	defer srv.Close()

	auth := &AuthStore{}
	auth.SetGateway(srv.URL, "tok-canary")
	if err := auth.Save(); err != nil {
		t.Fatalf("auth.Save: %v", err)
	}
	servers := []Server{{Name: "prod-node", Gateway: srv.URL, Cluster: "prod", Instance: "node-1"}}

	// Table output: verifies --client-ip, --q, CLIENT_IP column, and valid UTF-8 Chinese truncation.
	var tableOut bytes.Buffer
	if err := runAuditList([]string{"--target", "prod-node", "--client-ip", "198.51.100.77", "--q", "nsenter"}, servers, nil, &tableOut); err != nil {
		t.Fatalf("runAuditList table: %v", err)
	}
	if !strings.Contains(gotQuery, "client_ip=198.51.100.77") || !strings.Contains(gotQuery, "q=nsenter") {
		t.Fatalf("expected client_ip and q query params, got %q", gotQuery)
	}
	outStr := tableOut.String()
	if !strings.Contains(outStr, "CLIENT_IP") || !strings.Contains(outStr, "198.51.100.77") {
		t.Fatalf("table output missing CLIENT_IP column/value:\n%s", outStr)
	}
	if !utf8.ValidString(outStr) {
		t.Fatalf("table output contains invalid UTF-8 after truncation: %q", outStr)
	}

	// JSON output: preserves client_ip and user_agent fields.
	var jsonOut bytes.Buffer
	if err := runAuditList([]string{"--target", "prod-node", "--json"}, servers, nil, &jsonOut); err != nil {
		t.Fatalf("runAuditList json: %v", err)
	}
	var parsed cliAuditResponse
	if err := json.Unmarshal(jsonOut.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal json output: %v", err)
	}
	if len(parsed.Events) != 1 || parsed.Events[0].ClientIP != "198.51.100.77" || parsed.Events[0].UserAgent != "doops-cli/test" {
		t.Fatalf("json output dropped client_ip or user_agent: %+v", parsed.Events)
	}
}
