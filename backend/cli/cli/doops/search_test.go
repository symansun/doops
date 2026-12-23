package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunSearchCommandQueriesGatewayV1Search(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"query":"门户","total":1,"returned":1,"truncated":false,"counts_by_kind":{"system":1},"items":[{"kind":"system","id":"sys-1","name":"统一门户"}]}`))
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	auth := &AuthStore{}
	auth.SetGateway(srv.URL, "tok-search-test")
	if err := auth.Save(); err != nil {
		t.Fatal(err)
	}
	servers := []Server{{Name: "prod", Gateway: srv.URL, Cluster: "c1", Instance: "i1"}}
	var out bytes.Buffer
	if err := runSearchCommand([]string{"--target", "prod", "--kinds", "system,website", "--limit", "10", "门户"}, servers, nil, &out); err != nil {
		t.Fatalf("runSearchCommand error: %v", err)
	}
	if gotPath != "/v1/search" {
		t.Fatalf("path = %q, want /v1/search", gotPath)
	}
	if gotAuth != "Bearer tok-search-test" {
		t.Fatalf("auth = %q", gotAuth)
	}
	for _, want := range []string{"kinds=system%2Cwebsite", "limit=10", "q=%E9%97%A8%E6%88%B7"} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("raw query %q missing %q", gotQuery, want)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out.String())
	}
	if decoded["total"] != float64(1) {
		t.Fatalf("decoded total = %v, want 1", decoded["total"])
	}
}
