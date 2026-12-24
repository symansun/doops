package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func setupSyntheticCLIAuth(t *testing.T, gatewayURL, token string) []Server {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DOOPS_CONFIG", filepath.Join(dir, "config.json"))
	a := AuthStore{}
	a.SetGateway(gatewayURL, token)
	data, err := json.Marshal(&a)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "auth.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return []Server{{Name: "cluster-a-node1", Gateway: gatewayURL, Cluster: "cluster-a", Instance: "admin"}}
}

func TestAssetSystemWebsiteRemovePreservesDeploymentsAndVerifies(t *testing.T) {
	var mu sync.Mutex
	systems := []cliBusinessSystem{
		{
			AssetID:  "sys-portal-demo",
			Name:     "示例门户系统",
			Owner:    "ops",
			Active:   true,
			Revision: 5,
			Deployments: []cliBusinessDeployment{
				{Cluster: "cluster-a", Instance: "admin", Namespace: "prod", Application: "portal", VerifiedAt: "2026-12-01T00:00:00Z"},
				{Cluster: "cluster-a", Instance: "admin", Namespace: "prod", Application: "api", VerifiedAt: "2026-12-01T00:00:00Z"},
			},
			Websites: []cliBusinessWebsite{
				{Name: "遗留旧站", Scheme: "https", Domain: "legacy.example.edu", Path: "/", Cluster: "cluster-a", Instance: "admin"},
				{Name: "主门户", Scheme: "https", Domain: "portal.campus.example.edu", Path: "/", Cluster: "cluster-a", Instance: "admin"},
			},
		},
	}
	postCount := 0
	var lastRawPost string

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-token" {
			http.Error(w, `{"code":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/assets/systems" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"systems": systems})
		case http.MethodPost:
			postCount++
			body, _ := io.ReadAll(r.Body)
			lastRawPost = string(body)
			if strings.Contains(lastRawPost, "deployments") || strings.Contains(lastRawPost, "verified_at") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"invalid_verified_at","message":"核验时间由服务端记录"}`))
				return
			}
			var req cliBusinessInventoryPost
			if err := json.Unmarshal(body, &req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.Action != "update" || req.ExpectedRevision == nil || *req.ExpectedRevision != systems[0].Revision {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"revision_conflict","message":"系统已被修改"}`))
				return
			}
			systems[0].Websites = req.System.Websites
			systems[0].Revision++
			_ = json.NewEncoder(w).Encode(map[string]any{"asset_id": systems[0].AssetID, "revision": systems[0].Revision})
		}
	}))
	defer gateway.Close()

	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	// 1. List by uppercase URL without trailing slash matches canonical identity.
	var listOut bytes.Buffer
	if err := runAssetCommand([]string{"system", "list", "--target", "cluster-a-node1", "--url", "HTTPS://LEGACY.EXAMPLE.EDU"}, servers, nil, &listOut); err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if !strings.Contains(listOut.String(), "sys-portal-demo") || !strings.Contains(listOut.String(), `"canonical_url": "https://legacy.example.edu/"`) {
		t.Fatalf("unexpected list output: %s", listOut.String())
	}

	// 2. Dry-run makes zero POSTs and reports impact + expected_revision.
	var dryOut bytes.Buffer
	if err := runAssetCommand([]string{"system", "website-remove", "--target", "cluster-a-node1", "--url", "HTTPS://LEGACY.EXAMPLE.EDU", "--dry-run"}, servers, nil, &dryOut); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if postCount != 0 {
		t.Fatalf("expected 0 POSTs during dry-run, got %d", postCount)
	}
	if !strings.Contains(dryOut.String(), `"dry_run": true`) || !strings.Contains(dryOut.String(), `"expected_revision": 5`) || !strings.Contains(dryOut.String(), `"remaining_websites_count": 1`) {
		t.Fatalf("unexpected dry-run output: %s", dryOut.String())
	}

	// 3. Real execution omits deployments, passes expected_revision=5, and verifies removal.
	var runOut bytes.Buffer
	if err := runAssetCommand([]string{"system", "website-remove", "--target", "cluster-a-node1", "--url", "https://legacy.example.edu/"}, servers, nil, &runOut); err != nil {
		t.Fatalf("website-remove failed: %v", err)
	}
	if postCount != 1 {
		t.Fatalf("expected 1 POST, got %d", postCount)
	}
	var got map[string]any
	if err := json.Unmarshal(runOut.Bytes(), &got); err != nil {
		t.Fatalf("decode output: %v (%s)", err, runOut.String())
	}
	if got["verified"] != true || got["revision"] != float64(6) || got["remaining_websites_count"] != float64(1) || got["system_deleted"] != false {
		t.Fatalf("unexpected remove output: %+v", got)
	}
	if len(systems[0].Deployments) != 2 {
		t.Fatalf("deployments should remain untouched, got %d", len(systems[0].Deployments))
	}
}

func TestAssetSystemWebsiteRemoveAmbiguousFailsClosed(t *testing.T) {
	systems := []cliBusinessSystem{
		{AssetID: "sys-a", Name: "系统A", Owner: "ops", Active: true, Revision: 1, Websites: []cliBusinessWebsite{{Name: "站点", Scheme: "https", Domain: "dup.example.edu", Path: "/"}}},
		{AssetID: "sys-b", Name: "系统B", Owner: "ops", Active: true, Revision: 2, Websites: []cliBusinessWebsite{{Name: "站点", Scheme: "https", Domain: "dup.example.edu", Path: "/"}}},
	}
	postCount := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			postCount++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"systems": systems})
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var out bytes.Buffer
	err := runAssetCommand([]string{"system", "website-remove", "--target", "cluster-a-node1", "--url", "https://dup.example.edu/"}, servers, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "ambiguous_website_match") || !strings.Contains(err.Error(), "sys-a") || !strings.Contains(err.Error(), "sys-b") {
		t.Fatalf("expected ambiguous_website_match error naming both systems, got: %v", err)
	}
	if postCount != 0 {
		t.Fatalf("ambiguous match must not send POST, got %d", postCount)
	}
}

func TestAssetSystemWebsiteRemoveEmptySystemGuard(t *testing.T) {
	systems := []cliBusinessSystem{
		{
			AssetID:  "sys-only",
			Name:     "单站系统",
			Owner:    "ops",
			Active:   true,
			Revision: 3,
			Websites: []cliBusinessWebsite{{Name: "唯一站", Scheme: "https", Domain: "only.example.edu", Path: "/"}},
		},
	}
	var actions []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"systems": systems})
			return
		}
		var req cliBusinessInventoryPost
		_ = json.NewDecoder(r.Body).Decode(&req)
		actions = append(actions, req.Action)
		if req.Action == "delete" {
			systems = nil
			_ = json.NewEncoder(w).Encode(map[string]any{"asset_id": req.AssetID, "deleted": true})
			return
		}
		systems[0].Websites = req.System.Websites
		systems[0].Revision++
		_ = json.NewEncoder(w).Encode(map[string]any{"asset_id": systems[0].AssetID, "revision": systems[0].Revision})
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	// Default preserves empty system with warning.
	var out1 bytes.Buffer
	if err := runAssetCommand([]string{"system", "website-remove", "--target", "cluster-a-node1", "--url", "https://only.example.edu/"}, servers, nil, &out1); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(actions) != 1 || actions[0] != "update" || !strings.Contains(out1.String(), `"empty_system_warning": true`) {
		t.Fatalf("expected update + empty_system_warning, got actions=%v out=%s", actions, out1.String())
	}

	// Re-seed and test explicit --delete-empty-system.
	systems = []cliBusinessSystem{
		{
			AssetID:  "sys-only",
			Name:     "单站系统",
			Owner:    "ops",
			Active:   true,
			Revision: 4,
			Websites: []cliBusinessWebsite{{Name: "唯一站", Scheme: "https", Domain: "only.example.edu", Path: "/"}},
		},
	}
	var out2 bytes.Buffer
	if err := runAssetCommand([]string{"system", "website-remove", "--target", "cluster-a-node1", "--url", "https://only.example.edu/", "--delete-empty-system"}, servers, nil, &out2); err != nil {
		t.Fatalf("unexpected error with --delete-empty-system: %v", err)
	}
	if len(actions) != 2 || actions[1] != "delete" || !strings.Contains(out2.String(), `"system_deleted": true`) {
		t.Fatalf("expected delete action, got actions=%v out=%s", actions, out2.String())
	}
}

func TestAssetCatalogRejectsRetiredWebsiteAndSupportsCRUD(t *testing.T) {
	records := []cliCatalogRow{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/assets/catalog" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"records": records})
			return
		}
		var req cliCatalogMutation
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Op {
		case "create":
			req.ID = "cat-db-1"
			req.Revision = 1
			records = append(records, req.cliCatalogRow)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID})
		case "delete":
			records = nil
			_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID})
		}
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	var out bytes.Buffer
	if err := runAssetCommand([]string{"catalog", "list", "--target", "cluster-a-node1", "--kind", "website"}, servers, nil, &out); err == nil || !strings.Contains(err.Error(), "catalog_website_retired") {
		t.Fatalf("expected catalog_website_retired error, got: %v", err)
	}

	out.Reset()
	if err := runAssetCommand([]string{
		"catalog", "create", "--target", "cluster-a-node1", "--kind", "database",
		"--name", "exam-db", "--bound-target", "cluster-a/node-1",
		"--detail", "engine=PostgreSQL", "--detail", "host=db.internal", "--detail", "port=5432", "--detail", "database=exam",
	}, servers, nil, &out); err != nil {
		t.Fatalf("catalog create failed: %v", err)
	}
	if !strings.Contains(out.String(), `"id": "cat-db-1"`) || !strings.Contains(out.String(), `"verified": true`) {
		t.Fatalf("unexpected catalog create output: %s", out.String())
	}

	out.Reset()
	if err := runAssetCommand([]string{"catalog", "delete", "--target", "cluster-a-node1", "--kind", "database", "--id", "cat-db-1"}, servers, nil, &out); err != nil {
		t.Fatalf("catalog delete failed: %v", err)
	}
	if !strings.Contains(out.String(), `"deleted": true`) || !strings.Contains(out.String(), `"verified": true`) {
		t.Fatalf("unexpected catalog delete output: %s", out.String())
	}
}

func TestCLICredentialStatusAndMachineSSHCredentialPreserved(t *testing.T) {
	var row cliCatalogRow
	if err := json.Unmarshal([]byte(`{"id":"db-1","kind":"database","name":"orders","credential_status":"missing_credential","credential_name":""}`), &row); err != nil {
		t.Fatalf("unmarshal cliCatalogRow failed: %v", err)
	}
	encodedRow, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal cliCatalogRow failed: %v", err)
	}
	if !strings.Contains(string(encodedRow), `"credential_status":"missing_credential"`) {
		t.Fatalf("cliCatalogRow dropped credential_status: %s", encodedRow)
	}

	var detail cliMachineDetail
	if err := json.Unmarshal([]byte(`{"asset_id":"m-1","name":"web-1","kind":"vm","address":"198.51.100.10","ssh_credential":{"credential_id":"cred_1","credential_name":"ssh-root","username":"root","ssh_port":22}}`), &detail); err != nil {
		t.Fatalf("unmarshal cliMachineDetail failed: %v", err)
	}
	summary := cliMachineSummary{
		AssetID:       detail.AssetID,
		Name:          detail.Name,
		Kind:          detail.Kind,
		Address:       detail.Address,
		SSHCredential: detail.SSHCredential,
	}
	encodedSummary, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal cliMachineSummary failed: %v", err)
	}
	if !strings.Contains(string(encodedSummary), `"credential_name":"ssh-root"`) {
		t.Fatalf("cliMachineSummary dropped ssh_credential: %s", encodedSummary)
	}
}
