package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFleetUpgradeCatalogPolicyAndMirrorRewrite(t *testing.T) {
	st := &fleetUpgradeStore{
		policies: make(map[string]FleetClusterPolicy),
		rollouts: make(map[string]FleetRollout),
	}
	digest := "sha256:" + strings.Repeat("d", 64)
	commit := strings.Repeat("e", 40)

	// Invalid commit rejected.
	if _, err := st.UpsertRelease(context.Background(), FleetReleaseRecord{
		Version:    "v0.3.219",
		Commit:     "short",
		AgentImage: "docker.cnb.cool/l8ai/ai/doops.sh@" + digest,
	}); err == nil {
		t.Fatal("expected invalid commit rejection")
	}

	rel, err := st.UpsertRelease(context.Background(), FleetReleaseRecord{
		Version:    "v0.3.219",
		Commit:     commit,
		AgentImage: "docker.cnb.cool/l8ai/ai/doops.sh@" + digest,
		Channel:    "stable",
		Notes:      "automated fleet upgrades",
		CreatedBy:  "admin",
	})
	if err != nil {
		t.Fatalf("UpsertRelease: %v", err)
	}
	if rel.ID == "" || rel.Version != "v0.3.219" {
		t.Fatalf("unexpected release: %+v", rel)
	}

	rewritten, err := rewriteImageWithMirrorRepository(rel.AgentImage, "registry.internal.example/worker-a/doops.sh")
	if err != nil {
		t.Fatalf("rewriteImageWithMirrorRepository: %v", err)
	}
	if rewritten != "registry.internal.example/worker-a/doops.sh@"+digest {
		t.Fatalf("rewritten = %q, want preserved digest", rewritten)
	}

	pol, err := st.UpsertPolicy(context.Background(), FleetClusterPolicy{
		Cluster:               "prod-cluster",
		DelegateInstance:      "admin",
		ImageMirrorRepository: "registry.internal.example/doops/doops-agent",
		SyncMirror:            true,
		TargetOverrides: map[string]FleetTargetOverride{
			"worker-a": {Namespace: "worker-a", ImageMirrorRepository: "registry.internal.example/worker-a/doops.sh"},
		},
	})
	if err != nil {
		t.Fatalf("UpsertPolicy: %v", err)
	}
	if pol.DelegateInstance != "admin" || pol.TargetOverrides["worker-a"].ImageMirrorRepository != "registry.internal.example/worker-a/doops.sh" {
		t.Fatalf("unexpected policy: %+v", pol)
	}
}

func TestFleetUpgradeRolloutCanaryPauseResumeAndAutoRollback(t *testing.T) {
	digest := "sha256:" + strings.Repeat("f", 64)
	targetCommit := strings.Repeat("1", 40)
	oldCommit := strings.Repeat("9", 40)

	reg := &AgentRegistry{
		sessions:    make(map[string]*GatewayAgent),
		generations: make(map[string]uint64),
		changed:     make(map[string]chan struct{}),
		retired:     make(map[string][]string),
	}
	reg.sessions[tunnelKey("prod-cluster", "admin")] = &GatewayAgent{
		Cluster: "prod-cluster", Instance: "admin", Key: "prod-cluster/admin",
		ReleaseVersion: "v0.3.220", ReleaseCommit: targetCommit, BootID: "boot-admin",
		UpgradeAudit: true, DelegateUpgrade: true,
	}
	reg.sessions[tunnelKey("prod-cluster", "worker-b")] = &GatewayAgent{
		Cluster: "prod-cluster", Instance: "worker-b", Key: "prod-cluster/worker-b",
		ReleaseVersion: "v0.3.210", ReleaseCommit: oldCommit, BootID: "boot-worker-b-old",
	}
	reg.sessions[tunnelKey("prod-cluster", "worker-a")] = &GatewayAgent{
		Cluster: "prod-cluster", Instance: "worker-a", Key: "prod-cluster/worker-a",
		ReleaseVersion: "v0.3.210", ReleaseCommit: oldCommit, BootID: "boot-worker-a-old",
	}

	hub := &GatewayHub{
		registry: reg,
		bgCtx:    context.Background(),
	}
	svc := newFleetUpgradeService(hub)
	svc.pollInterval = 15 * time.Millisecond
	svc.reconnectTimeout = 250 * time.Millisecond
	svc.jobTimeout = 5 * time.Second

	rel, err := svc.store.UpsertRelease(context.Background(), FleetReleaseRecord{
		Version:    "v0.3.219",
		Commit:     targetCommit,
		AgentImage: "docker.cnb.cool/l8ai/ai/doops.sh@" + digest,
		Channel:    "stable",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.store.UpsertPolicy(context.Background(), FleetClusterPolicy{
		Cluster:          "prod-cluster",
		DelegateInstance: "admin",
		SyncMirror:       true,
		TargetOverrides: map[string]FleetTargetOverride{
			"worker-a": {Namespace: "worker-a", ImageMirrorRepository: "registry.internal.example/worker-a/doops.sh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var rollbackCalled bool
	var mirrorSynced bool

	svc.invoker = func(_ context.Context, cluster, instance, tool string, args map[string]interface{}) (string, error) {
		if tool != agentserver.DelegateUpgradeTool || instance != "admin" {
			return "", fmt.Errorf("unexpected tool=%s on %s/%s", tool, cluster, instance)
		}
		action, _ := args["action"].(string)
		targetInst, _ := args["target_instance"].(string)
		phase, _ := args["phase"].(string)
		switch action {
		case "mirror_sync":
			mu.Lock()
			mirrorSynced = true
			mu.Unlock()
			enc, _ := json.Marshal(agentserver.DelegateUpgradeResult{Action: "mirror_sync", Outcome: "synced", Message: "synced to Harbor"})
			return string(enc), nil
		case "start":
			jobName := agentserver.DelegateUpgradeJobName(fmt.Sprint(args["operation_id"]), phase)
			if phase == "rollback" {
				mu.Lock()
				rollbackCalled = true
				mu.Unlock()
			}
			enc, _ := json.Marshal(agentserver.DelegateUpgradeResult{
				Action: "start", Outcome: "accepted", Job: jobName, JobNamespace: "doops",
				Namespace: targetInst, Workload: "doops-agent",
			})
			return string(enc), nil
		case "observe":
			if phase == "apply" && targetInst == "worker-a" {
				// Simulate worker-a reconnecting with the new boot ID and expected commit!
				reg.mu.Lock()
				reg.sessions[tunnelKey("prod-cluster", "worker-a")] = &GatewayAgent{
					Cluster: "prod-cluster", Instance: "worker-a", Key: "prod-cluster/worker-a",
					ReleaseVersion: "v0.3.220", ReleaseCommit: targetCommit, BootID: "boot-worker-a-new",
				}
				reg.mu.Unlock()
				svc.NotifyAgentRegistered(reg.Get("prod-cluster", "worker-a"))
			}
			// Notice worker-b does NOT update its commit -> triggers Gateway reconnect verification failure + auto-rollback!
			enc, _ := json.Marshal(agentserver.DelegateUpgradeResult{
				Action: "observe", Outcome: "succeeded", Job: fmt.Sprint(args["job"]), JobNamespace: "doops",
			})
			return string(enc), nil
		default:
			return "", fmt.Errorf("unexpected action %s", action)
		}
	}

	canary := true
	pause := true
	drain := false
	rollout, err := svc.StartRollout(context.Background(), TokenAuth{UserID: "u-admin", UserName: "admin"}, fleetRolloutRequest{
		ReleaseID:      rel.ID,
		Mode:           "apply",
		CanaryFirst:    &canary,
		BatchSize:      2,
		PauseOnFailure: &pause,
		WaitForDrain:   &drain,
		Targets: []fleetTargetRefSpec{
			{Cluster: "prod-cluster", Instance: "worker-b"}, // Wave 1 (canary): fails reconnect -> auto-rollback -> pauses rollout!
			{Cluster: "prod-cluster", Instance: "worker-a"}, // Wave 2: stays pending until resumed, then mirror_sync + apply + verified!
		},
	})
	if err != nil {
		t.Fatalf("StartRollout: %v", err)
	}

	// Wait for Wave 1 failure to trigger auto-pause.
	waitUntil := time.Now().Add(4 * time.Second)
	var pausedRollout FleetRollout
	for time.Now().Before(waitUntil) {
		r, _ := svc.store.GetRollout(rollout.ID)
		if r.Status == "paused" {
			pausedRollout = r
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pausedRollout.Status != "paused" {
		t.Fatalf("expected rollout paused after Wave 1 failure, got %+v", pausedRollout)
	}
	mu.Lock()
	rb := rollbackCalled
	mu.Unlock()
	if !rb {
		t.Fatal("expected automatic delegate rollback when canary failed Gateway reconnect verification")
	}
	if pausedRollout.Targets[0].Phase != "rolled_back" || pausedRollout.Targets[1].Phase != "pending" {
		t.Fatalf("expected xct=rolled_back and zlm=pending, got %+v", pausedRollout.Targets)
	}

	// Resume Wave 2: zlm should mirror_sync, upgrade via delegate, and pass Gateway reconnect verification!
	if _, err := svc.ResumeRollout(context.Background(), TokenAuth{UserID: "u-admin", UserName: "admin"}, rollout.ID); err != nil {
		t.Fatalf("ResumeRollout: %v", err)
	}
	waitUntil = time.Now().Add(4 * time.Second)
	var finalRollout FleetRollout
	for time.Now().Before(waitUntil) {
		r, _ := svc.store.GetRollout(rollout.ID)
		if r.Status != "running" {
			finalRollout = r
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	ms := mirrorSynced
	mu.Unlock()
	if !ms {
		t.Fatal("expected mirror_sync to run for zlm override repository")
	}
	if finalRollout.Targets[1].Phase != "succeeded" || finalRollout.Targets[1].VerifiedCommit != targetCommit {
		t.Fatalf("expected zlm succeeded with verified commit, got %+v", finalRollout.Targets[1])
	}
}

func TestFleetUpgradeHTTPRoutesAdminOnlyAndMongoPersistence(t *testing.T) {
	store := openTestGatewayStore(t)
	hub := NewGatewayHubRuntime(store, GatewayHubOptions{
		AuditRetention:   24 * time.Hour,
		WebhookRetention: 24 * time.Hour,
	})
	defer hub.CloseTunnels()

	adminUser, err := store.CreateUserWithPassword(CreateUserRequest{Name: "upgrade-admin", Password: "AdminUpgrade!Pass99"})
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if err := store.SetUserAdmin(adminUser.ID, true); err != nil {
		t.Fatalf("set admin: %v", err)
	}
	if _, err := store.CreateUserWithPassword(CreateUserRequest{Name: "upgrade-user", Password: "UserUpgrade!Pass99"}); err != nil {
		t.Fatalf("create user: %v", err)
	}

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	login := func(username, password string) string {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		resp, err := srv.Client().Post(srv.URL+"/v1/auth/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("login %s: %v", username, err)
		}
		defer resp.Body.Close()
		var parsed struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || parsed.Token == "" {
			t.Fatalf("decode token for %s failed", username)
		}
		return parsed.Token
	}
	adminTok := login("upgrade-admin", "AdminUpgrade!Pass99")
	userTok := login("upgrade-user", "UserUpgrade!Pass99")

	call := func(method, path, token string, body any) (int, []byte) {
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, srv.URL+path, reader)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	// Unauthenticated and non-admin callers must be rejected.
	if code, _ := call(http.MethodGet, "/v1/admin/upgrades/overview", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("unauth overview = %d, want 401", code)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/admin/upgrades/overview", nil},
		{http.MethodPost, "/v1/admin/upgrades/releases", map[string]string{"version": "v0.3.219"}},
		{http.MethodPut, "/v1/admin/upgrades/policies", map[string]string{"cluster": "prod-cluster"}},
		{http.MethodPost, "/v1/admin/upgrades/rollouts", map[string]any{"targets": []map[string]string{{"cluster": "prod-cluster", "instance": "admin"}}}},
	} {
		if code, _ := call(tc.method, tc.path, userTok, tc.body); code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s = %d, want 403", tc.method, tc.path, code)
		}
	}

	// Admin registers a release and cluster policy, then verifies MongoDB reload persistence.
	digest := "sha256:" + strings.Repeat("a", 64)
	commit := strings.Repeat("b", 40)
	code, raw := call(http.MethodPost, "/v1/admin/upgrades/releases", adminTok, map[string]any{
		"version":     "v0.3.219",
		"commit":      commit,
		"agent_image": "docker.cnb.cool/l8ai/ai/doops.sh@" + digest,
		"channel":     "stable",
	})
	if code != http.StatusOK {
		t.Fatalf("create release = %d body=%s", code, raw)
	}
	code, raw = call(http.MethodPut, "/v1/admin/upgrades/policies", adminTok, map[string]any{
		"cluster":                 "prod-cluster",
		"delegate_instance":       "admin",
		"image_mirror_repository": "registry.internal.example/doops/doops-agent",
		"sync_mirror":             true,
	})
	if code != http.StatusOK {
		t.Fatalf("upsert policy = %d body=%s", code, raw)
	}

	// Reload from MongoDB system_state into a fresh store instance.
	reloaded := newFleetUpgradeStore(hub)
	if _, ok := reloaded.GetRelease("v0.3.219"); !ok {
		t.Fatal("release catalog did not persist to MongoDB system_state")
	}
	if pol, ok := reloaded.GetPolicy("prod-cluster"); !ok || pol.DelegateInstance != "admin" || !pol.SyncMirror {
		t.Fatalf("cluster policy did not persist to MongoDB system_state: %+v", pol)
	}

	code, raw = call(http.MethodGet, "/v1/admin/upgrades/overview", adminTok, nil)
	if code != http.StatusOK {
		t.Fatalf("admin overview = %d body=%s", code, raw)
	}
	var ov FleetUpgradeOverviewResponse
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.LatestRelease == nil || ov.LatestRelease.Version != "v0.3.219" || len(ov.Policies) != 1 {
		t.Fatalf("unexpected admin overview: %+v", ov)
	}
}
