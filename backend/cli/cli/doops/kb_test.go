package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKBCLILifecycle(t *testing.T) {
	var seen []string
	var lastWrite map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("Authorization") != "Bearer kb-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/kb":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"storage": "control_plane_mongodb",
				"total":   1,
				"documents": []map[string]any{
					{"id": "kb_1", "path": "runbooks/nginx.md", "scope": "target"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/kb":
			_ = json.NewDecoder(r.Body).Decode(&lastWrite)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "kb_1", "path": lastWrite["path"], "revision": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/kb/kb_1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "kb_1", "path": "runbooks/nginx.md", "content": "# Nginx\n"})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/kb/kb_1":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permanent": false})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/kb/kb_1/restore":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "kb_1", "status": "active"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	t.Setenv("DOOPS_CONFIG", filepath.Join(dir, "config.json"))
	a := AuthStore{}
	a.SetGateway(srv.URL, "kb-tok")
	authBytes, err := json.Marshal(&a)
	if err != nil {
		t.Fatalf("marshal auth: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), authBytes, 0600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}
	servers := []Server{{Name: "demo", Gateway: srv.URL, Cluster: "prod", Instance: "web-01"}}

	var out bytes.Buffer
	if err := runKBCommand([]string{"write", "--target", "demo", "--path", "runbooks/nginx.md", "--category", "runbook", "--tag", "nginx", "--stdin", "--upsert"}, servers, nil, strings.NewReader("# Nginx\n"), &out); err != nil {
		t.Fatalf("kb write: %v", err)
	}
	if lastWrite["cluster"] != "prod" || lastWrite["instance"] != "web-01" || lastWrite["path"] != "runbooks/nginx.md" {
		t.Fatalf("unexpected write payload: %#v", lastWrite)
	}

	out.Reset()
	if err := runKBCommand([]string{"list", "--target", "demo", "--q", "nginx"}, servers, nil, nil, &out); err != nil {
		t.Fatalf("kb list: %v", err)
	}
	if !strings.Contains(out.String(), "runbooks/nginx.md") {
		t.Fatalf("unexpected kb list output: %s", out.String())
	}

	out.Reset()
	if err := runKBCommand([]string{"get", "--target", "demo", "--id", "kb_1", "--raw"}, servers, nil, nil, &out); err != nil {
		t.Fatalf("kb get --raw: %v", err)
	}
	if out.String() != "# Nginx\n" {
		t.Fatalf("kb get --raw = %q, want %q", out.String(), "# Nginx\n")
	}

	out.Reset()
	if err := runKBCommand([]string{"delete", "--target", "demo", "--id", "kb_1"}, servers, nil, nil, &out); err != nil {
		t.Fatalf("kb delete: %v", err)
	}
	out.Reset()
	if err := runKBCommand([]string{"restore", "--target", "demo", "--id", "kb_1"}, servers, nil, nil, &out); err != nil {
		t.Fatalf("kb restore: %v", err)
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 HTTP calls, got %v", seen)
	}
}
