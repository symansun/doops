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

func TestMachinesMetadataOnly(t *testing.T) {
	const canary = "synthetic-private-value"
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/assets/machines" || strings.Join(r.URL.Query()["tag"], ",") != "test,blue" || r.Header.Get("Authorization") != "Bearer synthetic-session" {
			t.Error("incorrect inventory request")
		}
		w.Write([]byte(`{"machines":[{"asset_id":"test-vm","created_at":"2025-10-20T00:00:00Z","tags":["test","blue"],"login_accounts":[{"username":"` + canary + `"}],"password":"` + canary + `"}]}`))
	}))
	defer gateway.Close()
	dir := t.TempDir()
	t.Setenv("DOOPS_CONFIG", filepath.Join(dir, "config.json"))
	a := AuthStore{}
	a.SetGateway(gateway.URL, "synthetic-session")
	data, err := json.Marshal(&a)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "auth.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runMachines([]string{"--target", "route", "--tag", "test", "--tag", "blue"}, []Server{{Name: "route", Gateway: gateway.URL, Cluster: "a", Instance: "b"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "test-vm") || !strings.Contains(out.String(), "2025-10-20T00:00:00Z") || strings.Contains(out.String(), canary) || strings.Contains(out.String(), "login_accounts") {
		t.Fatal("unexpected metadata projection")
	}
}

func TestMachinesDeleteDryRunAndVerifyNoSecrets(t *testing.T) {
	const canary = "synthetic-ssh-secret-canary"
	machines := []map[string]any{
		{
			"asset_id":       "vm-old-1",
			"name":           "退役节点",
			"kind":           "vm",
			"address":        "192.168.10.99",
			"cluster":        "cluster-a",
			"instance":       "admin",
			"revision":       2,
			"tags":           []string{"legacy"},
			"login_accounts": []map[string]string{{"username": canary}},
		},
	}
	postCount := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/assets/machines" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"machines": machines})
			return
		}
		postCount++
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["action"] != "delete" {
			t.Errorf("expected delete action, got %v", req["action"])
		}
		machines = []map[string]any{}
		_ = json.NewEncoder(w).Encode(map[string]any{"deleted": 1})
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var dryOut bytes.Buffer
	if err := runMachines([]string{"delete", "--target", "cluster-a-node1", "--id", "vm-old-1", "--dry-run"}, servers, nil, &dryOut); err != nil {
		t.Fatalf("dry-run delete failed: %v", err)
	}
	if postCount != 0 || strings.Contains(dryOut.String(), canary) || strings.Contains(dryOut.String(), "login_accounts") {
		t.Fatalf("dry-run leaked secret or mutated: postCount=%d out=%s", postCount, dryOut.String())
	}

	var runOut bytes.Buffer
	if err := runMachines([]string{"delete", "--target", "cluster-a-node1", "--id", "vm-old-1"}, servers, nil, &runOut); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if postCount != 1 || !strings.Contains(runOut.String(), `"verified": true`) || strings.Contains(runOut.String(), canary) {
		t.Fatalf("unexpected delete result: postCount=%d out=%s", postCount, runOut.String())
	}
}
