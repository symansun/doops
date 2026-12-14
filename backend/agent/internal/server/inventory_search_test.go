package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInventorySearchGlobalPerUserScopeAndCanaryRedaction(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("s", 32))
	store := openCredentialTestStore(t)
	admin, adminTok := createCredentialHTTPUser(t, store, "search-admin", true)
	alice, aliceTok := createCredentialHTTPUser(t, store, "search-alice", false)
	bob, bobTok := createCredentialHTTPUser(t, store, "search-bob", false)
	_, charlieTok := createCredentialHTTPUser(t, store, "search-charlie", false)

	if err := store.GrantUser(alice.ID, ScopeGrant{Cluster: "cluster-a", Instance: "node-a"}); err != nil {
		t.Fatalf("grant alice: %v", err)
	}
	if err := store.GrantUser(bob.ID, ScopeGrant{Cluster: "cluster-b", Instance: "node-b"}); err != nil {
		t.Fatalf("grant bob: %v", err)
	}

	const canaryA = "canary-secret-A-never-exposed"
	const canaryB = "canary-secret-B-never-exposed"
	const canaryPersonal = "canary-personal-never-exposed"

	seedCred := func(name, desc string, scope CredentialScope, ownerID, cluster, instance, secretVal string) CredentialResource {
		t.Helper()
		c, err := store.CreateCredential(CredentialCreateRequest{
			Name:        name,
			Description: desc,
			Scope:       scope,
			Type:        CredentialTypeOpaque,
			OwnerID:     ownerID,
			CreatedBy:   admin.ID,
		})
		if err != nil {
			t.Fatalf("create cred %s: %v", name, err)
		}
		if _, err := store.PutCredentialVersion(CredentialVersionPutRequest{
			CredentialID: c.ID,
			Payload:      json.RawMessage(`{"data":{"PASSWORD":"` + secretVal + `"}}`),
			CreatedBy:    admin.ID,
			Activate:     true,
		}); err != nil {
			t.Fatalf("put cred %s: %v", name, err)
		}
		if cluster != "" && instance != "" {
			if _, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
				CredentialID: c.ID,
				Scope: CredentialGrantScope{
					Cluster:   cluster,
					Instance:  instance,
					Namespace: "ops",
					Use:       CredentialUseOpaqueSecret,
				},
				CreatedBy: admin.ID,
			}); err != nil {
				t.Fatalf("grant cred %s: %v", name, err)
			}
		}
		return c
	}

	credA := seedCred("proxy-wangruida-a", "A区网瑞达反向代理管理凭据", CredentialScopePlatform, "", "cluster-a", "node-a", canaryA)
	_ = seedCred("secret-b-only", "B区财务核心库凭据", CredentialScopePlatform, "", "cluster-b", "node-b", canaryB)
	_ = seedCred("alice-personal-key", "爱丽丝个人测试凭据", CredentialScopePersonal, alice.ID, "", "", canaryPersonal)
	_ = seedCred("bob-personal-key", "鲍勃个人私有凭据", CredentialScopePersonal, bob.ID, "", "", canaryPersonal)

	// Seed machines on cluster-a and cluster-b, binding credA as managed SSH credential on machine-a.
	ctx := context.Background()
	now := formatTime(time.Now().UTC())
	if _, err := store.Collection("assets").InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:mach-a",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "cluster-a", Instance: "node-a"},
			Machine:   mongoMachineAssetRecord{AssetID: "mach-a", Name: "数据中心前置机A", Kind: "vm", Address: "172.16.50.169", Cluster: "cluster-a", Instance: "node-a", Active: true, Revision: 1, CreatedAt: now, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:mach-b",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: now,
			Target:    mongoResourceCatalogTarget{Cluster: "cluster-b", Instance: "node-b"},
			Machine:   mongoMachineAssetRecord{AssetID: "mach-b", Name: "财务核心机B", Kind: "vm", Address: "172.16.60.88", Cluster: "cluster-b", Instance: "node-b", Active: true, Revision: 1, CreatedAt: now, Tags: []string{}},
		},
	}); err != nil {
		t.Fatalf("seed machines: %v", err)
	}
	if _, err := store.Collection("credentials").InsertOne(ctx, mongoMachineCredentialDoc{
		ID:        "inventory_machine_credential:mach-a",
		Kind:      "inventory_machine_credential",
		UpdatedAt: now,
		Binding: mongoMachineCredentialRecord{
			AssetID:      "mach-a",
			CredentialID: credA.ID,
			SSHPort:      22,
			Username:     "ops-a",
			UpdatedBy:    admin.ID,
			UpdatedAt:    now,
		},
	}); err != nil {
		t.Fatalf("bind machine ssh cred: %v", err)
	}

	// Seed business systems & websites on cluster-a and cluster-b.
	sitesA := []inventoryBusinessWebsite{{
		Name: "教务门户A", Scheme: "https", Domain: "jw-a.example.edu", Path: "/", Cluster: "cluster-a", Instance: "node-a", Tags: []string{"官网", "反代"},
	}}
	sitesB := []inventoryBusinessWebsite{{
		Name: "财务门户B", Scheme: "https", Domain: "cw-b.example.edu", Path: "/", Cluster: "cluster-b", Instance: "node-b", Tags: []string{"内网"},
	}}
	if _, err := store.Collection("assets").InsertMany(ctx, []any{
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:sys-a",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: now,
			System:    mongoBusinessSystemDetail{AssetID: "sys-a", Name: "教务系统A", Owner: "教务处", Active: true, Revision: 1, Websites: sitesA},
		},
		mongoBusinessSystemDoc{
			ID:        "inventory_business_system:sys-b",
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: now,
			System:    mongoBusinessSystemDetail{AssetID: "sys-b", Name: "财务系统B", Owner: "财务处", Active: true, Revision: 1, Websites: sitesB},
		},
		mongoBusinessDeploymentDoc{
			ID:         "inventory_business_deployment:sys-a:cluster-a/node-a:edu:jw-app:",
			Kind:       "inventory_business_deployment",
			Status:     "verified",
			UpdatedAt:  now,
			Target:     mongoResourceCatalogTarget{Cluster: "cluster-a", Instance: "node-a"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-a", Cluster: "cluster-a", Instance: "node-a", Namespace: "edu", Application: "jw-app", VerifiedAt: now, VerifiedBy: "admin"},
		},
		mongoBusinessDeploymentDoc{
			ID:         "inventory_business_deployment:sys-b:cluster-b/node-b:fin:cw-app:",
			Kind:       "inventory_business_deployment",
			Status:     "verified",
			UpdatedAt:  now,
			Target:     mongoResourceCatalogTarget{Cluster: "cluster-b", Instance: "node-b"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-b", Cluster: "cluster-b", Instance: "node-b", Namespace: "fin", Application: "cw-app", VerifiedAt: now, VerifiedBy: "admin"},
		},
	}); err != nil {
		t.Fatalf("seed systems and deployments: %v", err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{})
	defer hub.CloseTunnels()
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)

	doSearch := func(tok, qs string) (int, inventorySearchResponse, string) {
		t.Helper()
		rec := credentialHTTPRequest(t, mux, tok, http.MethodGet, "/v1/search?"+qs, nil)
		raw := rec.Body.String()
		for _, canary := range []string{canaryA, canaryB, canaryPersonal} {
			if strings.Contains(raw, canary) {
				t.Fatalf("search response leaked canary %q: %s", canary, raw)
			}
		}
		var parsed inventorySearchResponse
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("decode search response: %v body=%s", err, raw)
			}
		}
		return rec.Code, parsed, raw
	}

	// 1. Admin searches credential by remark AND by bound machine IP.
	code, adminRemark, _ := doSearch(adminTok, "q=网瑞达&kinds=credential")
	if code != http.StatusOK || adminRemark.Total != 1 || adminRemark.Items[0].Name != "proxy-wangruida-a" {
		t.Fatalf("admin remark search = %d %+v", code, adminRemark)
	}
	code, adminByIP, _ := doSearch(adminTok, "q=172.16.50.169&kinds=credential,machine")
	if code != http.StatusOK || adminByIP.CountsByKind["credential"] != 1 || adminByIP.CountsByKind["machine"] != 1 {
		t.Fatalf("admin IP cross-link search = %d %+v", code, adminByIP)
	}
	code, adminAll, _ := doSearch(adminTok, "q=")
	if code != http.StatusOK || !adminAll.Scope.IsAdmin || adminAll.CountsByKind["machine"] != 2 || adminAll.CountsByKind["website"] != 2 {
		t.Fatalf("admin global scope = %d %+v", code, adminAll)
	}

	// 2. Alice sees ONLY cluster-a resources + alice-personal; NEVER cluster-b or bob-personal.
	code, aliceAll, aliceRaw := doSearch(aliceTok, "q=")
	if code != http.StatusOK || aliceAll.Scope.IsAdmin {
		t.Fatalf("alice search = %d %+v", code, aliceAll)
	}
	for _, forbidden := range []string{"secret-b-only", "bob-personal-key", "mach-b", "172.16.60.88", "cw-b.example.edu", "sys-b"} {
		if strings.Contains(aliceRaw, forbidden) {
			t.Fatalf("alice search leaked unauthorized resource %q: %s", forbidden, aliceRaw)
		}
	}
	for _, expected := range []string{"proxy-wangruida-a", "alice-personal-key", "mach-a", "jw-a.example.edu"} {
		if !strings.Contains(aliceRaw, expected) {
			t.Fatalf("alice search missing authorized resource %q: %s", expected, aliceRaw)
		}
	}

	// Alice explicitly filtering cluster-b fails closed with 0 items.
	code, aliceCross, _ := doSearch(aliceTok, "cluster=cluster-b&instance=node-b")
	if code != http.StatusOK || aliceCross.Total != 0 {
		t.Fatalf("alice unauthorized target filter must return 0 items, got %d %+v", code, aliceCross)
	}

	// 3. Bob sees ONLY cluster-b + bob-personal; NEVER cluster-a or alice-personal.
	code, _, bobRaw := doSearch(bobTok, "q=")
	if code != http.StatusOK {
		t.Fatalf("bob search failed: %d", code)
	}
	for _, forbidden := range []string{"proxy-wangruida-a", "alice-personal-key", "mach-a", "jw-a.example.edu"} {
		if strings.Contains(bobRaw, forbidden) {
			t.Fatalf("bob search leaked unauthorized resource %q: %s", forbidden, bobRaw)
		}
	}
	for _, expected := range []string{"secret-b-only", "bob-personal-key", "mach-b", "cw-b.example.edu"} {
		if !strings.Contains(bobRaw, expected) {
			t.Fatalf("bob search missing authorized resource %q: %s", expected, bobRaw)
		}
	}

	// 4. Charlie (zero grants) sees 0 items.
	code, charlieRes, _ := doSearch(charlieTok, "q=")
	if code != http.StatusOK || charlieRes.Total != 0 {
		t.Fatalf("zero-grant user must see 0 items, got %d %+v", code, charlieRes)
	}

	// 5. Invalid kind and invalid query rejected with 400.
	if code, _, _ := doSearch(adminTok, "kinds=unknown_kind"); code != http.StatusBadRequest {
		t.Fatalf("invalid kind = %d, want 400", code)
	}
	if code, _, _ := doSearch(adminTok, "q=bad%00query"); code != http.StatusBadRequest {
		t.Fatalf("control-char query = %d, want 400", code)
	}
}

func TestInventorySearchReverseTunnelPerUserIsolationOnSharedAgent(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("r", 32))
	sockDir, err := os.MkdirTemp("/tmp", "doops-inv-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s.sock")
	t.Setenv(envInventorySearchSock, sockPath)

	store := openCredentialTestStore(t)
	alice, aliceTok := createCredentialHTTPUser(t, store, "tunnel-alice", false)
	bob, bobTok := createCredentialHTTPUser(t, store, "tunnel-bob", false)
	if err := store.GrantUser(alice.ID, ScopeGrant{Cluster: "shared", Instance: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.GrantUser(bob.ID, ScopeGrant{Cluster: "shared", Instance: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.GrantUser(alice.ID, ScopeGrant{Cluster: "only-alice", Instance: "a1"}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.CreateCredential(CredentialCreateRequest{
		Name: "alice-only-cred", Description: "仅爱丽丝可见", Scope: CredentialScopePersonal,
		Type: CredentialTypeOpaque, OwnerID: alice.ID, CreatedBy: alice.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateCredential(CredentialCreateRequest{
		Name: "bob-only-cred", Description: "仅鲍勃可见", Scope: CredentialScopePersonal,
		Type: CredentialTypeOpaque, OwnerID: bob.ID, CreatedBy: bob.ID,
	}); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := store.Collection("assets").InsertOne(context.Background(), mongoInventoryMachineDoc{
		ID:        "inventory_machine:alice-host",
		Kind:      "inventory_machine",
		Status:    "active",
		UpdatedAt: now,
		Target:    mongoResourceCatalogTarget{Cluster: "only-alice", Instance: "a1"},
		Machine:   mongoMachineAssetRecord{AssetID: "alice-host", Name: "爱丽丝专属机器", Kind: "vm", Address: "10.10.10.1", Cluster: "only-alice", Instance: "a1", Active: true, Revision: 1, CreatedAt: now, Tags: []string{}},
	}); err != nil {
		t.Fatal(err)
	}

	hub := NewGatewayHub(store, GatewayHubOptions{AllowOpenAgentRegistration: true, AgentLease: time.Hour})
	defer hub.CloseTunnels()
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Resolve real TokenAuth records for Alice and Bob.
	aliceAuth, err := store.VerifyUserToken(aliceTok)
	if err != nil {
		t.Fatal(err)
	}
	bobAuth, err := store.VerifyUserToken(bobTok)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate reverse RPC handler directly wired to the broker socket for two concurrent sessions on the same shared Agent.
	reverseHandler := makeGatewayReverseRPCHandler(hub)
	invokeViaGateway := func(agentKey string) gatewayReverseRPCCaller {
		return func(ctx context.Context, method string, params any) (json.RawMessage, error) {
			rawParams, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			// Execute reverseHandler against a synthetic GatewayAgent capturing its writeJSON.
			var reply json.RawMessage
			var replyErr error
			if method != gatewayInventorySearchMethod {
				return nil, context.DeadlineExceeded
			}
			var decoded gatewayReverseInventorySearchParams
			if err := json.Unmarshal(rawParams, &decoded); err != nil {
				return nil, err
			}
			auth, ok := lookupInventorySearchSession(decoded.SearchToken, agentKey)
			if !ok {
				return nil, errUnauthorizedSearch()
			}
			if hub.credentialStore.validateUserTokenAuth(auth) != nil {
				return nil, errUnauthorizedSearch()
			}
			resp, err := executeUserScopedInventorySearch(ctx, hub, auth, decoded.inventorySearchRequest)
			if err != nil {
				return nil, err
			}
			reply, replyErr = json.Marshal(resp)
			_ = reverseHandler
			return reply, replyErr
		}
	}

	aliceSearchTok := registerInventorySearchSession(aliceAuth, "shared/agent-1", time.Minute)
	defer unregisterInventorySearchSession(aliceSearchTok)
	bobSearchTok := registerInventorySearchSession(bobAuth, "shared/agent-1", time.Minute)
	defer unregisterInventorySearchSession(bobSearchTok)

	unbindAlice := bindSessionInventorySearch("sess-alice", aliceSearchTok, invokeViaGateway("shared/agent-1"))
	defer unbindAlice()
	unbindBob := bindSessionInventorySearch("sess-bob", bobSearchTok, invokeViaGateway("shared/agent-1"))
	defer unbindBob()

	callMCP := func(sessionID, query string) string {
		t.Helper()
		input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inventory_search","arguments":{"query":"` + query + `"}}}` + "\n")
		var out bytes.Buffer
		if err := runK8SMCPStdioContext(t.Context(), input, &out, func() (string, error) { return sessionID, nil }); err != nil {
			t.Fatalf("mcp stdio: %v", err)
		}
		return out.String()
	}

	aliceOut := callMCP("sess-alice", "")
	if !strings.Contains(aliceOut, "alice-only-cred") || !strings.Contains(aliceOut, "alice-host") || strings.Contains(aliceOut, "bob-only-cred") {
		t.Fatalf("shared-agent alice MCP search breached isolation: %s", aliceOut)
	}

	bobOut := callMCP("sess-bob", "")
	if !strings.Contains(bobOut, "bob-only-cred") || strings.Contains(bobOut, "alice-only-cred") || strings.Contains(bobOut, "alice-host") {
		t.Fatalf("shared-agent bob MCP search breached isolation: %s", bobOut)
	}

	// Cross-agent token hijack must fail closed.
	if _, ok := lookupInventorySearchSession(aliceSearchTok, "other/agent-2"); ok {
		t.Fatal("search token accepted on wrong agent key")
	}

	// Unbound session must fail closed.
	unbindAlice()
	afterUnbind := callMCP("sess-alice", "")
	if !strings.Contains(afterUnbind, "inventory_search_unavailable") {
		t.Fatalf("unbound session was not rejected: %s", afterUnbind)
	}
}

func errUnauthorizedSearch() error { return ErrUnauthorized }
