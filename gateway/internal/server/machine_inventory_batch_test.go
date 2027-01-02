package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestMachineInventoryBatchRequestValidation(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name: "valid set_lifecycle inactive",
			body: `{"action":"set_lifecycle","asset_ids":["m1","m2"],"lifecycle_state":"inactive"}`,
		},
		{
			name:     "set_lifecycle invalid state",
			body:     `{"action":"set_lifecycle","asset_ids":["m1"],"lifecycle_state":"archived"}`,
			wantCode: "invalid_lifecycle_state",
		},
		{
			name:     "set_lifecycle empty asset_ids",
			body:     `{"action":"set_lifecycle","asset_ids":[],"lifecycle_state":"inactive"}`,
			wantCode: "invalid_inventory_request",
		},
		{
			name:     "set_lifecycle unexpected tags",
			body:     `{"action":"set_lifecycle","asset_ids":["m1"],"lifecycle_state":"inactive","add_tags":["x"]}`,
			wantCode: "invalid_inventory_request",
		},
		{
			name: "valid set_tags",
			body: `{"action":"set_tags","asset_ids":["m1"],"add_tags":["sys=portal"],"remove_tags":["old"]}`,
		},
		{
			name:     "set_tags missing both lists",
			body:     `{"action":"set_tags","asset_ids":["m1"]}`,
			wantCode: "invalid_tags",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/assets/machines", bytes.NewBufferString(tc.body))
			_, err := readInventoryRequest(httptest.NewRecorder(), req)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			p := publicInventoryProblem(err)
			if p.code != tc.wantCode {
				t.Fatalf("code = %q (%v), want %q", p.code, err, tc.wantCode)
			}
		})
	}
}

func TestBusinessInventoryBatchSetActiveValidation(t *testing.T) {
	okReq := httptest.NewRequest(http.MethodPost, "/v1/assets/systems", bytes.NewBufferString(`{"action":"batch_set_active","asset_ids":["sys-a","sys-b"],"active":false}`))
	if _, err := readBusinessRequest(httptest.NewRecorder(), okReq); err != nil {
		t.Fatalf("expected valid batch_set_active, got %v", err)
	}
	badReq := httptest.NewRequest(http.MethodPost, "/v1/assets/systems", bytes.NewBufferString(`{"action":"batch_set_active","asset_ids":["sys-a"]}`))
	if _, err := readBusinessRequest(httptest.NewRecorder(), badReq); err == nil {
		t.Fatal("expected missing active to fail")
	}
}

func TestApplyMachineLifecycleTags(t *testing.T) {
	got, err := applyMachineLifecycleTags([]string{"active", "sys=erp", "zone=a1"}, "inactive")
	if err != nil {
		t.Fatalf("inactive transition failed: %v", err)
	}
	want := []string{"inactive", "sys=erp", "zone=a1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got, err = applyMachineLifecycleTags(got, "active")
	if err != nil {
		t.Fatalf("active transition failed: %v", err)
	}
	want = []string{"active", "sys=erp", "zone=a1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Preserve existing retired alias when already inactive.
	got, err = applyMachineLifecycleTags([]string{"retired", "active", "env=lab"}, "inactive")
	if err != nil {
		t.Fatalf("retired preserve failed: %v", err)
	}
	want = []string{"env=lab", "retired"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestGatewayMongoInventoryBatchLifecycleAndTagsIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "batch-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	viewer, err := store.CreateUserWithPassword(CreateUserRequest{Name: "batch-viewer", Password: "ViewerCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser viewer: %v", err)
	}
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}
	viewerAuth := TokenAuth{Kind: TokenKindUser, UserID: viewer.ID}

	for _, id := range []string{"srv-1", "srv-2"} {
		if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
			Action: "create",
			Machine: &machineInventoryInput{
				AssetID: id,
				Name:    "Server " + id,
				Kind:    "vm",
				Address: "10.0.1.10",
				Tags:    []string{"active", "zone=dc1"},
			},
		}, nil); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	// Non-admin must be rejected with 403.
	if _, err := store.PostMachineInventory(ctx, viewerAuth, machineInventoryRequest{
		Action:         "set_lifecycle",
		AssetIDs:       []string{"srv-1"},
		LifecycleState: "inactive",
	}, nil); publicInventoryProblem(err).status != http.StatusForbidden {
		t.Fatalf("viewer set_lifecycle = %v, want 403", err)
	}

	// Batch mark offline (including one missing ID).
	res, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:         "set_lifecycle",
		AssetIDs:       []string{"srv-1", "srv-2", "srv-missing"},
		LifecycleState: "inactive",
	}, nil)
	if err != nil {
		t.Fatalf("set_lifecycle inactive: %v", err)
	}
	mRes := res.(map[string]any)
	if mRes["updated"].(int) != 2 || len(mRes["missing_ids"].([]string)) != 1 {
		t.Fatalf("unexpected set_lifecycle result: %#v", mRes)
	}

	// Idempotent repeat does not bump revision again.
	res2, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:         "set_lifecycle",
		AssetIDs:       []string{"srv-1"},
		LifecycleState: "inactive",
	}, nil)
	if err != nil {
		t.Fatalf("idempotent set_lifecycle: %v", err)
	}
	if res2.(map[string]any)["unchanged"].(int) != 1 {
		t.Fatalf("expected unchanged=1 on repeat, got %#v", res2)
	}

	// Batch add & remove tags.
	tagRes, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:     "set_tags",
		AssetIDs:   []string{"srv-1", "srv-2"},
		AddTags:    []string{"sys=portal", "tier=core"},
		RemoveTags: []string{"zone=dc1"},
	}, nil)
	if err != nil {
		t.Fatalf("set_tags: %v", err)
	}
	if tagRes.(map[string]any)["updated"].(int) != 2 {
		t.Fatalf("expected updated=2 for set_tags, got %#v", tagRes)
	}

	// Verify readback reflects inactive + updated tags and revision == 3.
	readReq := httptest.NewRequest(http.MethodGet, "/v1/assets/machines", nil)
	listed, err := store.ReadMachineInventory(readReq, adminAuth)
	if err != nil {
		t.Fatalf("ReadMachineInventory: %v", err)
	}
	rows := listed.(map[string]any)["machines"].([]inventoryMachine)
	if len(rows) != 2 {
		t.Fatalf("expected 2 machines, got %d", len(rows))
	}
	wantTags := []string{"inactive", "sys=portal", "tier=core"}
	for _, row := range rows {
		if !reflect.DeepEqual(row.Tags, wantTags) || row.Revision != 3 {
			t.Fatalf("machine %s tags=%v rev=%d, want tags=%v rev=3", row.AssetID, row.Tags, row.Revision, wantTags)
		}
	}

	// Invalid secret marker in add_tags is rejected.
	if _, err := store.PostMachineInventory(ctx, adminAuth, machineInventoryRequest{
		Action:   "set_tags",
		AssetIDs: []string{"srv-1"},
		AddTags:  []string{"token=secret"},
	}, nil); err == nil || !strings.Contains(publicInventoryProblem(err).code, "invalid_tags") {
		t.Fatalf("expected invalid_tags rejection, got %v", err)
	}

	// Business system batch_set_active.
	activeTrue := true
	if _, err := store.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action: "create",
		System: &businessSystemInput{
			AssetID: "sys-portal",
			Name:    "Portal",
			Owner:   "Platform",
			Active:  &activeTrue,
		},
	}, nil); err != nil {
		t.Fatalf("create business system: %v", err)
	}
	inactive := false
	if _, err := store.PostBusinessInventory(ctx, viewerAuth, businessInventoryRequest{
		Action:   "batch_set_active",
		AssetIDs: []string{"sys-portal"},
		Active:   &inactive,
	}, nil); businessProblem(err).status != http.StatusForbidden {
		t.Fatalf("viewer batch_set_active = %v, want 403", err)
	}
	sysRes, err := store.PostBusinessInventory(ctx, adminAuth, businessInventoryRequest{
		Action:   "batch_set_active",
		AssetIDs: []string{"sys-portal", "sys-missing"},
		Active:   &inactive,
	}, nil)
	if err != nil {
		t.Fatalf("batch_set_active: %v", err)
	}
	if sysRes.(map[string]any)["updated"].(int) != 1 || len(sysRes.(map[string]any)["missing_ids"].([]string)) != 1 {
		t.Fatalf("unexpected batch_set_active result: %#v", sysRes)
	}
}
