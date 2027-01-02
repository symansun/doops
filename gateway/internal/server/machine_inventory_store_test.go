package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

var (
	_ machineInventoryStore          = (*MongoGatewayStore)(nil)
	_ workspaceAssetStore            = (*MongoGatewayStore)(nil)
	_ pluginInputCredentialValidator = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoMachineInventoryAndWorkspaceFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore

	req := httptest.NewRequest(http.MethodGet, "/v1/assets/machines", nil)
	if _, err := nilStore.ReadMachineInventory(req, TokenAuth{UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore ReadMachineInventory must fail closed")
	}
	if _, err := nilStore.PostMachineInventory(ctx, TokenAuth{UserID: "usr_1"}, machineInventoryRequest{Action: "create"}, nil); err == nil {
		t.Fatal("nil MongoGatewayStore PostMachineInventory must fail closed")
	}
	if _, _, err := nilStore.LoadMachinesForSSHVerify(ctx, []string{"m-1"}); err == nil {
		t.Fatal("nil MongoGatewayStore LoadMachinesForSSHVerify must fail closed")
	}
	if _, err := nilStore.ResolveMonitorSSHMachines(ctx, monitorRunPlan{}, "usr_1", true, func(inventoryMachine) bool { return true }); err == nil {
		t.Fatal("nil MongoGatewayStore ResolveMonitorSSHMachines must fail closed")
	}
	if err := nilStore.VerifyCredentialRefActiveGlobally(ctx, "cred", agentserver.CredentialUseOpaqueSecret); !errors.Is(err, ErrCredentialGrantDenied) {
		t.Fatalf("nil VerifyCredentialRefActiveGlobally = %v, want ErrCredentialGrantDenied", err)
	}
	if err := nilStore.VerifyCredentialRefBoundForTarget(ctx, "cred", agentserver.CredentialUseOpaqueSecret, "c", "i"); !errors.Is(err, ErrCredentialGrantDenied) {
		t.Fatalf("nil VerifyCredentialRefBoundForTarget = %v, want ErrCredentialGrantDenied", err)
	}

	wsReq := httptest.NewRequest(http.MethodGet, "/v1/assets/workspace?view=targets", nil)
	if _, err := nilStore.ReadWorkspaceAssets(wsReq, TokenAuth{UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore ReadWorkspaceAssets must fail closed")
	}
	if _, err := nilStore.ChangeWorkspaceAsset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/assets/workspace", nil), TokenAuth{UserID: "usr_1"}); err == nil {
		t.Fatal("nil MongoGatewayStore ChangeWorkspaceAsset must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, err := emptyStore.ReadMachineInventory(req, TokenAuth{UserID: "usr_1"}); err == nil {
		t.Fatal("empty MongoGatewayStore ReadMachineInventory must fail closed")
	}
	if _, err := emptyStore.ReadWorkspaceAssets(wsReq, TokenAuth{UserID: "usr_1"}); err == nil {
		t.Fatal("empty MongoGatewayStore ReadWorkspaceAssets must fail closed")
	}
}

func TestGatewayMongoMachineInventoryAndWorkspaceIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "mi-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "prod-east",
		Instance:    "admin",
		Generation:  1,
		ConnectedAt: now,
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}

	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}
	createReq := machineInventoryRequest{
		Action: "create",
		Machine: &machineInventoryInput{
			AssetID:  "node-239",
			Name:     "Edge Node 239",
			Kind:     "physical",
			Address:  "10.0.0.239",
			Tags:     []string{"prod", "edge"},
			Cluster:  "prod-east",
			Instance: "admin",
		},
	}
	created, err := store.PostMachineInventory(ctx, adminAuth, createReq, nil)
	if err != nil {
		t.Fatalf("PostMachineInventory create: %v", err)
	}
	createdMap := created.(map[string]any)
	m := createdMap["machine"].(inventoryMachine)
	if m.Revision != 1 || m.AssetID != "node-239" || m.TargetStatus != "online" {
		t.Fatalf("unexpected created machine: %+v", m)
	}

	// Update with stale revision returns 409 revision_conflict.
	staleRev := int64(99)
	updateReq := machineInventoryRequest{
		Action:           "update",
		ExpectedRevision: &staleRev,
		Machine: &machineInventoryInput{
			AssetID:  "node-239",
			Name:     "Updated Node",
			Kind:     "physical",
			Address:  "10.0.0.239",
			Cluster:  "prod-east",
			Instance: "admin",
		},
	}
	if _, err := store.PostMachineInventory(ctx, adminAuth, updateReq, nil); err == nil {
		t.Fatal("expected revision_conflict on stale expected_revision")
	}
	goodRev := int64(1)
	updateReq.ExpectedRevision = &goodRev
	if _, err := store.PostMachineInventory(ctx, adminAuth, updateReq, nil); err != nil {
		t.Fatalf("PostMachineInventory update: %v", err)
	}

	// Create opaque managed SSH credential and bind it to node-239.
	cred, err := store.CreateCredentialAudited(CredentialCreateRequest{
		Name:      "ssh-edge",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: admin.ID,
	}, 0)
	if err != nil {
		t.Fatalf("CreateCredentialAudited: %v", err)
	}
	port := 2222
	sshUser := "ops"
	if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:       "bind_credential",
		AssetIDs:     []string{"node-239"},
		CredentialID: cred.ID,
		SSHPort:      &port,
		Username:     &sshUser,
	}, nil); err != nil {
		t.Fatalf("PostMachineInventory bind_credential: %v", err)
	}

	loaded, byID, err := store.LoadMachinesForSSHVerify(ctx, []string{"node-239"})
	if err != nil || len(loaded) != 1 || byID["node-239"] != 0 || loaded[0].SSHCredential == nil || loaded[0].SSHCredential.SSHPort != 2222 {
		t.Fatalf("LoadMachinesForSSHVerify = (%+v, %+v, %v)", loaded, byID, err)
	}

	resolved, err := store.ResolveMonitorSSHMachines(ctx, monitorRunPlan{Tags: []string{"edge"}}, admin.ID, true, func(inventoryMachine) bool { return true })
	if err != nil || len(resolved) != 1 || resolved[0].AssetID != "node-239" {
		t.Fatalf("ResolveMonitorSSHMachines = (%+v, %v)", resolved, err)
	}

	// Read inventory filtered by tag.
	readReq := httptest.NewRequest(http.MethodGet, "/v1/assets/machines?tag=edge", nil)
	listRes, err := store.ReadMachineInventory(readReq, adminAuth)
	if err != nil {
		t.Fatalf("ReadMachineInventory: %v", err)
	}
	listed := listRes.(map[string]any)["machines"].([]inventoryMachine)
	if len(listed) != 1 || listed[0].SSHCredential == nil {
		t.Fatalf("unexpected ReadMachineInventory result: %+v", listed)
	}

	// Workspace assign + read + unassign.
	assignTrue := true
	body, _ := json.Marshal(scopeChange{
		workspaceTarget: workspaceTarget{Cluster: "prod-east", Instance: "admin"},
		Kind:            "machine",
		ID:              "node-239",
		Assigned:        &assignTrue,
	})
	if _, err := store.ChangeWorkspaceAsset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/assets/workspace", bytes.NewReader(body)), adminAuth); err != nil {
		t.Fatalf("ChangeWorkspaceAsset assign: %v", err)
	}
	wsRes, err := store.ReadWorkspaceAssets(httptest.NewRequest(http.MethodGet, "/v1/assets/workspace?cluster=prod-east&instance=admin", nil), adminAuth)
	if err != nil {
		t.Fatalf("ReadWorkspaceAssets: %v", err)
	}
	wsAssets := wsRes.(map[string]any)["assets"].([]workspaceAsset)
	if len(wsAssets) != 1 || !wsAssets[0].Assigned {
		t.Fatalf("unexpected workspace assets: %+v", wsAssets)
	}

	if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:   "unbind_credential",
		AssetIDs: []string{"node-239"},
	}, nil); err != nil {
		t.Fatalf("PostMachineInventory unbind_credential: %v", err)
	}
}
