package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCatalogBusinessWorkflows(t *testing.T) {
	f := newMachineFixture(t)
	hub := NewGatewayHub(f.store, GatewayHubOptions{})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	call := func(token, path string, body map[string]any, want int) string {
		t.Helper()
		m := "GET"
		var b []byte
		if body != nil {
			m = "POST"
			b, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(m, "/v1/assets/"+path, strings.NewReader(string(b)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: wanted %d got %d: %s", m, path, want, w.Code, w.Body)
		}
		return w.Body.String()
	}
	idOf := func(s string) string {
		var v struct{ ID string }
		if err := json.Unmarshal([]byte(s), &v); err != nil || v.ID == "" {
			t.Fatal("missing created id")
		}
		return v.ID
	}
	entry := map[string]any{"kind": "database", "op": "create", "name": "orders", "details": map[string]string{"engine": "PostgreSQL", "host": "db.example.test", "port": "5432", "database": "orders"}}
	entry["attributes"] = map[string]any{
		"tier":     "gold",
		"replicas": 3,
		"labels":   []any{"critical", "billing"},
		"capacity": map[string]any{"unit": "GiB", "value": 256},
	}
	id := idOf(call(f.user, "catalog", entry, 200))
	var created struct {
		Details    map[string]string `json:"details"`
		Attributes map[string]any    `json:"attributes"`
	}
	var listed struct {
		Records []struct {
			ID         string            `json:"id"`
			Details    map[string]string `json:"details"`
			Attributes map[string]any    `json:"attributes"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(call(f.user, "catalog?kind=database", nil, 200)), &listed); err != nil {
		t.Fatal(err)
	}
	for _, record := range listed.Records {
		if record.ID == id {
			created.Details = record.Details
			created.Attributes = record.Attributes
		}
	}
	if created.Attributes == nil && len(listed.Records) > 0 {
		created.Details = listed.Records[0].Details
		created.Attributes = listed.Records[0].Attributes
	}
	if created.Details["tier"] != "gold" || created.Attributes["replicas"] == nil {
		t.Fatalf("dynamic attributes were not preserved: details=%+v attributes=%+v", created.Details, created.Attributes)
	}
	call(f.user, "catalog", entry, 409)
	if strings.Contains(call(f.admin, "catalog?kind=database", nil, 200), id) {
		t.Fatal("private pending record visible")
	}
	entry["op"] = "update"
	entry["id"] = id
	entry["revision"] = 1
	entry["cluster"] = "denied"
	entry["instance"] = "missing"
	call(f.user, "catalog", entry, 403)
	delete(entry, "cluster")
	delete(entry, "instance")
	call(f.admin, "catalog", entry, 409)
	entry["name"] = "订单库"
	call(f.user, "catalog", entry, 200)
	call(f.user, "catalog", entry, 409)
	entry["revision"] = 2
	entry["op"] = "delete"
	call(f.user, "catalog", entry, 200)
	pr := map[string]any{"op": "create", "name": "QA cluster", "environment": "QA", "contact": "tests"}
	call(f.user, "cluster-profiles", pr, 403)
	pid := idOf(call(f.admin, "cluster-profiles", pr, 200))
	if strings.Contains(call(f.user, "cluster-profiles", nil, 200), pid) {
		t.Fatal("pending cluster must stay hidden from non-admin")
	}
	pr["id"] = pid
	pr["revision"] = 1
	pr["op"] = "update"
	call(f.user, "cluster-profiles", pr, 403)
	call(f.admin, "cluster-profiles", pr, 200)
	pr["revision"] = 2
	pr["op"] = "delete"
	call(f.user, "cluster-profiles", pr, 403)
	call(f.admin, "cluster-profiles", pr, 200)

	// Cross-creator ownership boundary on target-bound catalog rows:
	// Non-admin granted a target can read admin-created rows on that target,
	// can create/edit/delete their own rows, and cannot modify/delete admin's rows.
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: "shared"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "ops", Instance: "shared"}); err != nil {
		t.Fatal(err)
	}
	adminDB := map[string]any{
		"kind": "database", "op": "create", "name": "admin-shared-db",
		"cluster": "ops", "instance": "shared",
		"details": map[string]string{"engine": "PostgreSQL", "host": "shared.db.test", "port": "5432", "database": "shared"},
	}
	adminDBID := idOf(call(f.admin, "catalog", adminDB, 200))
	if !strings.Contains(call(f.user, "catalog?kind=database", nil, 200), adminDBID) {
		t.Fatal("granted non-admin should be able to view target-bound catalog row")
	}
	adminDB["id"] = adminDBID
	adminDB["revision"] = 1
	adminDB["op"] = "update"
	adminDB["name"] = "hijacked"
	call(f.user, "catalog", adminDB, 403)
	adminDB["op"] = "delete"
	call(f.user, "catalog", adminDB, 403)
	call(f.admin, "catalog", adminDB, 200)
	for _, r := range []catalogRow{
		{Kind: "website", Details: map[string]string{"scheme": "https", "domain": "example.test", "path": "/?token=synthetic"}},
		{Kind: "image", Details: map[string]string{"registry": "u:p@host", "repository": "a/b", "version": "main"}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://user:pass@github.com/org/repo", "default_branch": "main", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "http://github.com/org/repo", "default_branch": "main", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/repo?token=canary", "default_branch": "main", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/../repo", "default_branch": "main", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/repo", "default_branch": "main.lock", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/repo", "default_branch": "a..b", "credential_ref": ""}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/repo", "default_branch": "main", "credential_ref": "https://evil.example/tok"}},
		{Kind: "repository", Details: map[string]string{"provider": "GitHub", "url": "https://github.com/org/repo", "default_branch": "main", "credential_ref": "UpperCaseNotAllowed"}},
		{Kind: "repository", Details: map[string]string{"provider": "SVN", "url": "https://github.com/org/repo", "default_branch": "main", "credential_ref": ""}},
	} {
		if _, ok := catalogIdentity(r); ok {
			t.Fatalf("invalid resource accepted: %+v", r)
		}
	}

	// Code repository asset CRUD, canonical URL deduplication, and optional credential_ref.
	repoEntry := map[string]any{
		"kind": "repository", "op": "create", "name": "doops-main", "environment": "prod",
		"details": map[string]string{
			"provider": "CNB", "url": "https://cnb.cool/l8ai/ai/doops.sh", "default_branch": "main", "credential_ref": "git-cnb",
		},
	}
	repoID := idOf(call(f.user, "catalog", repoEntry, 200))
	// Canonical host/case and .git suffix deduplicate to the same identity_key.
	dupRepo := map[string]any{
		"kind": "repository", "op": "create", "name": "doops-dup", "environment": "prod",
		"details": map[string]string{
			"provider": "GitLab", "url": "https://CNB.COOL/l8ai/ai/doops.sh.git", "default_branch": "main", "credential_ref": "",
		},
	}
	call(f.user, "catalog", dupRepo, 409)
	// Public repository with empty credential_ref succeeds.
	pubRepo := map[string]any{
		"kind": "repository", "op": "create", "name": "doops-public", "environment": "shared",
		"details": map[string]string{
			"provider": "GitHub", "url": "https://github.com/symansun/doops", "default_branch": "release/v1", "credential_ref": "",
		},
	}
	pubID := idOf(call(f.user, "catalog", pubRepo, 200))
	listBody := call(f.user, "catalog?kind=repository", nil, 200)
	if !strings.Contains(listBody, repoID) || !strings.Contains(listBody, pubID) {
		t.Fatalf("expected both repositories in catalog list: %s", listBody)
	}
	call(f.user, "catalog", map[string]any{"kind": "repository", "op": "delete", "id": repoID, "revision": 1}, 200)
	call(f.user, "catalog", map[string]any{"kind": "repository", "op": "delete", "id": pubID, "revision": 1}, 200)

	// Retired website catalog kind must fail cleanly with 400 catalog_website_retired on both GET and POST.
	if body := call(f.admin, "catalog?kind=website", nil, 400); !strings.Contains(body, "catalog_website_retired") {
		t.Fatalf("GET ?kind=website = %s, want catalog_website_retired", body)
	}
	if body := call(f.admin, "catalog", map[string]any{
		"kind": "website", "op": "create", "name": "legacy-portal",
		"details": map[string]string{"scheme": "https", "domain": "portal.example.test", "path": "/"},
	}, 400); !strings.Contains(body, "catalog_website_retired") {
		t.Fatalf("POST kind=website = %s, want catalog_website_retired", body)
	}
}

func TestCatalogDynamicAttributesStayBoundedAndRoundTrip(t *testing.T) {
	stored, ok := catalogStoredValuesForWrite(catalogRow{
		Kind: "database",
		Details: map[string]string{
			"engine": "PostgreSQL",
			"host":   "db.example.test",
			"port":   "5432",
			"tier":   "gold",
		},
		Attributes: map[string]any{
			"replicas":  float64(3),
			"placement": map[string]any{"zone": "a"},
		},
	}, nil)
	if !ok {
		t.Fatal("valid dynamic attributes were rejected")
	}
	raw, err := json.Marshal(catalogStoredValuesMap(stored))
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := catalogStoredValuesFromJSON(raw, "database", nil)
	if err != nil {
		t.Fatal(err)
	}
	if roundTrip.Details["tier"] != "gold" {
		t.Fatalf("dynamic string detail was not preserved: %#v", roundTrip.Details)
	}
	if got, ok := roundTrip.Attributes["replicas"].(float64); !ok || got != 3 {
		t.Fatalf("dynamic numeric attribute was not preserved: %#v", roundTrip.Attributes)
	}
	if _, ok := roundTrip.Attributes["placement"]; !ok {
		t.Fatalf("dynamic nested attribute was not preserved: %#v", roundTrip.Attributes)
	}

	if _, ok := catalogStoredValuesForWrite(catalogRow{
		Kind: "database",
		Details: map[string]string{
			"engine": "PostgreSQL",
			"host":   "db.example.test",
			"port":   "5432",
		},
		Attributes: map[string]any{"token": "synthetic-secret-canary"},
	}, nil); ok {
		t.Fatal("sensitive attribute was accepted")
	}
}
