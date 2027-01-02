package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/crypto/ssh"
)

func TestMonitorSSHMachinesLiveOnDemandScheduledIsolationAndRedaction(t *testing.T) {
	f, adminID, _ := setupSSHConvergedFixture(t)
	adminTok, err := f.store.CreateToken(CreateTokenRequest{Kind: "user", UserID: adminID, Name: "admin-ssh-mon"})
	if err != nil {
		t.Fatalf("CreateToken(admin): %v", err)
	}
	otherUser, err := f.store.CreateUser("tenant-isolated")
	if err != nil {
		t.Fatalf("CreateUser(other): %v", err)
	}
	if err := f.store.GrantUser(otherUser.ID, ScopeGrant{Cluster: "other", Instance: "node-1"}); err != nil {
		t.Fatalf("GrantUser(other): %v", err)
	}
	otherTok, err := f.store.CreateToken(CreateTokenRequest{Kind: "user", UserID: otherUser.ID, Name: "other-ssh-mon"})
	if err != nil {
		t.Fatalf("CreateToken(other): %v", err)
	}

	canaryPass := "synth-mon-ssh-canary-aaaa"
	sshPort := startPasswordTestSSHServer(t, "root", canaryPass, false, func(ch ssh.Channel, command string) {
		if strings.Contains(command, "gzip -dc | sh") || strings.Contains(command, "python3 -") || strings.Contains(command, "sh -s") {
			// Emit protocol-compliant Markdown+JSON inspection artifact just like inspect-host/scripts/inspect.sh.
			out := "## 主机资源与安全基线巡检\n\n```json\n" +
				`{"status":"pass","summary":"CPU/内存/磁盘均正常","metrics":[{"key":"cpu_percent","value":12.5},{"key":"memory_percent","value":34.0},{"key":"disk_percent","value":22.0}],"checks":[{"id":"host.cpu","name":"CPU 使用率","category":"cpu","status":"pass","value":"12.5%","threshold":"< 80%","detail":"正常"}]}` +
				"\n```\n"
			_, _ = io.WriteString(ch, out)
		} else {
			_, _ = io.WriteString(ch, "demo-ssh-node\n")
		}
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	})

	httpCall := func(token, method, path, body string, wantStatus int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, f.server.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
		}
		return raw
	}

	// Create 3 agentless machines tagged "batch-a" + 1 machine with missing address.
	assetIDs := []string{"ssh-mon-1", "ssh-mon-2", "ssh-mon-3"}
	for i, id := range assetIDs {
		httpCall(adminTok.Plaintext, "POST", "/v1/assets/machines", fmt.Sprintf(`{
			"action": "create",
			"machine": {
				"asset_id": %q,
				"name": "SSH Node %d",
				"kind": "vm",
				"address": "127.0.0.1",
				"tags": ["batch-a"]
			}
		}`, id, i+1), 200)
	}
	httpCall(adminTok.Plaintext, "POST", "/v1/assets/machines", `{
		"action": "create",
		"machine": {
			"asset_id": "ssh-mon-noaddr",
			"name": "SSH No Addr",
			"kind": "vm",
			"address": ""
		}
	}`, 200)

	// Create active managed opaque SSH credential granted to relay dev/local.
	cred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "mon-ssh-cred",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{
		"data": {"username": "root", "password": canaryPass},
	})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: cred.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatalf("PutCredentialVersion: %v", err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: cred.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "local",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatalf("CreateCredentialGrant: %v", err)
	}

	// Bind all 3 machines + relay dev/local + test SSH port.
	idsJSON, _ := json.Marshal(assetIDs)
	httpCall(adminTok.Plaintext, "POST", "/v1/assets/machines", fmt.Sprintf(`{
		"action": "bind_credential",
		"asset_ids": %s,
		"credential_id": %q,
		"cluster": "dev",
		"instance": "local",
		"ssh_port": %d
	}`, string(idsJSON), cred.ID, sshPort), 200)

	// 1. On-demand batch Skill inspection over managed SSH (3 concurrent hosts).
	runRaw := httpCall(adminTok.Plaintext, "POST", "/v1/monitor/runs", fmt.Sprintf(`{
		"scope_mode": "ssh_machines",
		"machine_ids": %s,
		"skills": ["inspect-host"]
	}`, string(idsJSON)), 200)
	if strings.Contains(string(runRaw), canaryPass) {
		t.Fatalf("canary password leaked in monitor run response")
	}
	var runResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(runRaw, &runResp); err != nil {
		t.Fatalf("decode runResp: %v", err)
	}
	if runResp.Run.Status != "success" || runResp.Run.TotalTargets != 3 || runResp.Run.TotalAssets != 3 || runResp.Run.PassedChecks < 3 {
		t.Fatalf("unexpected on-demand ssh_machines run: %+v", runResp.Run)
	}
	for _, it := range runResp.Items {
		if it.Status != "pass" || it.CollectorMethod != "ssh_skill_script" || it.AssetKind != "vm" {
			t.Fatalf("unexpected ssh run item: %+v", it)
		}
	}

	// Verify zero uncleaned RuntimeEnvOnly materialization documents after concurrent run.
	uncleaned, err := f.store.Collection("credentials").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.credential_id", Value: cred.ID},
		{Key: "materialization.status", Value: bson.D{{Key: "$ne", Value: "cleaned"}}},
	})
	if err != nil || uncleaned != 0 {
		t.Fatalf("expected 0 uncleaned materializations, got %d (err=%v)", uncleaned, err)
	}

	// 2. On-demand command execution over managed SSH by tag discovery ("batch-a").
	cmdRaw := httpCall(adminTok.Plaintext, "POST", "/v1/monitor/runs", `{
		"scope_mode": "ssh_machines",
		"tags": ["batch-a"],
		"command": "hostname"
	}`, 200)
	var cmdResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(cmdRaw, &cmdResp); err != nil {
		t.Fatalf("decode cmdResp: %v", err)
	}
	if cmdResp.Run.TotalTargets != 3 || len(cmdResp.Items) != 3 {
		t.Fatalf("expected 3 tag-discovered ssh command items, got run=%+v items=%d", cmdResp.Run, len(cmdResp.Items))
	}
	if cmdResp.Items[0].CollectorMethod != "ssh_command" {
		t.Fatalf("expected collector_method=ssh_command, got %q", cmdResp.Items[0].CollectorMethod)
	}

	// 3. Structured error check when machine lacks management address.
	noAddrRaw := httpCall(adminTok.Plaintext, "POST", "/v1/monitor/runs", `{
		"scope_mode": "ssh_machines",
		"machine_ids": ["ssh-mon-noaddr"],
		"skills": ["inspect-host"]
	}`, 200)
	var noAddrResp struct {
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(noAddrRaw, &noAddrResp); err != nil || len(noAddrResp.Items) != 1 || noAddrResp.Items[0].Reason != "machine_address_missing" {
		t.Fatalf("expected machine_address_missing item, got %s", string(noAddrRaw))
	}

	// 4. Create schedule with scope_mode=ssh_machines & explicit machine_ids, verify persistence,
	// tenant isolation, and automatic scheduled execution via RunDueMonitorSchedules.
	schedRaw := httpCall(adminTok.Plaintext, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Daily SSH Host Inspection",
		"scope_mode": "ssh_machines",
		"machine_ids": ["ssh-mon-1", "ssh-mon-2"],
		"skills": ["inspect-host"],
		"interval_seconds": 3600
	}`, 200)
	var schedResp struct {
		Schedule monitorScheduleRecord `json:"schedule"`
	}
	if err := json.Unmarshal(schedRaw, &schedResp); err != nil {
		t.Fatalf("decode schedResp: %v", err)
	}
	if schedResp.Schedule.ScopeMode != monitorScopeSSHMachines || len(schedResp.Schedule.MachineIDs) != 2 {
		t.Fatalf("unexpected saved schedule: %+v", schedResp.Schedule)
	}

	// Non-admin without dev/local grant must not see the ssh_machines schedule and cannot create one.
	httpCall(otherTok.Plaintext, "POST", "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Unauthorized SSH Schedule",
		"scope_mode": "ssh_machines",
		"skills": ["inspect-host"],
		"interval_seconds": 3600
	}`, 403)
	otherSchedRaw := httpCall(otherTok.Plaintext, "GET", "/v1/monitor/schedules", "", 200)
	var otherSchedList struct {
		Schedules []monitorScheduleRecord `json:"schedules"`
	}
	_ = json.Unmarshal(otherSchedRaw, &otherSchedList)
	if len(otherSchedList.Schedules) != 0 {
		t.Fatalf("unauthorized tenant must not see ssh_machines schedule, got %+v", otherSchedList.Schedules)
	}
	// Non-admin attempting manual ssh_machines run for dev/local machines gets 0 allowed targets.
	otherRunRaw := httpCall(otherTok.Plaintext, "POST", "/v1/monitor/runs", `{
		"scope_mode": "ssh_machines",
		"machine_ids": ["ssh-mon-1"],
		"skills": ["inspect-host"]
	}`, 200)
	var otherRunResp struct {
		Run monitorRunRecord `json:"run"`
	}
	_ = json.Unmarshal(otherRunRaw, &otherRunResp)
	if otherRunResp.Run.TotalTargets != 0 || otherRunResp.Run.TotalAssets != 0 {
		t.Fatalf("unauthorized tenant must not inspect dev/local ssh machine, got %+v", otherRunResp.Run)
	}

	// Trigger due scheduled execution.
	now := time.Now().UTC()
	if _, err := f.store.Collection("runs").UpdateOne(context.Background(), bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.id", Value: schedResp.Schedule.ID},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "schedule.next_run_at_ms", Value: now.Add(-time.Second).UnixMilli()},
	}}}); err != nil {
		t.Fatalf("mark schedule due: %v", err)
	}
	dueRuns := f.hub.RunDueMonitorSchedules(context.Background(), now)
	if len(dueRuns) != 1 || dueRuns[0].Status != "success" || dueRuns[0].TotalTargets != 2 || dueRuns[0].TotalAssets != 2 || dueRuns[0].TriggerKind != "scheduled" {
		t.Fatalf("unexpected scheduled ssh_machines runs: %+v", dueRuns)
	}

	// Delete schedule and verify the schedule (with embedded machine_ids) is removed.
	httpCall(adminTok.Plaintext, "POST", "/v1/monitor/schedules", fmt.Sprintf(`{"action":"delete","id":%q}`, schedResp.Schedule.ID), 200)
	leftover, err := f.store.Collection("runs").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.id", Value: schedResp.Schedule.ID},
	})
	if err != nil || leftover != 0 {
		t.Fatalf("expected 0 leftover schedule docs after delete, got %d (err=%v)", leftover, err)
	}

	// Audit + run items must never contain the canary password.
	canaryRegex := bson.D{{Key: "$regex", Value: regexp.QuoteMeta(canaryPass)}}
	leakAudit, _ := f.store.Collection("audit_events").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "audit.command_summary", Value: canaryRegex}},
			bson.D{{Key: "audit.tail", Value: canaryRegex}},
		}},
	})
	leakItems, _ := f.store.Collection("runs").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "monitor_run_item"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "item.evidence_json", Value: canaryRegex}},
			bson.D{{Key: "item.raw_output", Value: canaryRegex}},
			bson.D{{Key: "item.artifact_markdown", Value: canaryRegex}},
		}},
	})
	if leakAudit != 0 || leakItems != 0 {
		t.Fatalf("canary password leaked into persistence: audit=%d items=%d", leakAudit, leakItems)
	}
}

func TestMonitorSSHMachineHardwareSpecBackfill(t *testing.T) {
	f, _, _ := setupSSHConvergedFixture(t)
	ctx := context.Background()

	// Seed two machines: m-empty has nil hardware specs; m-preset has operator-entered cpu_count=16 and disk_gib=500.
	nowText := formatTime(time.Now().UTC())
	presetCPU := int64(16)
	presetDisk := float64(500)
	if _, err := f.store.Collection("assets").InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:m-empty",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: "dev", Instance: "local"},
			Machine: mongoMachineAssetRecord{
				AssetID:   "m-empty",
				Name:      "App Empty",
				Kind:      "vm",
				Address:   "10.10.0.1",
				Cluster:   "dev",
				Instance:  "local",
				CreatedAt: nowText,
				Active:    true,
				Tags:      []string{},
			},
		},
		mongoInventoryMachineDoc{
			ID:        "inventory_machine:m-preset",
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: "dev", Instance: "local"},
			Machine: mongoMachineAssetRecord{
				AssetID:   "m-preset",
				Name:      "App Preset",
				Kind:      "vm",
				Address:   "10.10.0.2",
				CPUCount:  &presetCPU,
				DiskGiB:   &presetDisk,
				Cluster:   "dev",
				Instance:  "local",
				CreatedAt: nowText,
				Active:    true,
				Tags:      []string{},
			},
		},
	}); err != nil {
		t.Fatalf("seed machines: %v", err)
	}

	run := monitorRunRecord{ID: "run_bf_1", StartedAtMs: time.Now().UnixMilli()}
	artifact := json.RawMessage(`{
		"schema": "doops.evidence/v1",
		"metrics": [
			{"key": "cpu_total_cores", "label": "CPU 核数", "value": 8, "unit": "cores"},
			{"key": "memory_total_bytes", "label": "总内存", "value": 34359738368, "unit": "bytes"},
			{"key": "disk_total_bytes", "label": "总磁盘", "value": 214748364800, "unit": "bytes"}
		]
	}`)
	items := []monitorRunItemRecord{
		{
			RunID:        run.ID,
			Cluster:      "dev",
			Instance:     "local",
			AssetID:      "m-empty",
			AssetKind:    "vm",
			Strategy:     "skill:host-check",
			Status:       "pass",
			ArtifactJSON: artifact,
			Evidence:     map[string]any{"machine_asset_id": "m-empty"},
		},
		{
			RunID:        run.ID,
			Cluster:      "dev",
			Instance:     "local",
			AssetID:      "m-preset",
			AssetKind:    "vm",
			Strategy:     "skill:host-check",
			Status:       "pass",
			ArtifactJSON: artifact,
			Evidence:     map[string]any{"machine_asset_id": "m-preset"},
		},
	}

	patches := extractMachineHardwareSpecPatches(run, items)
	if len(patches) != 2 {
		t.Fatalf("expected 2 hardware spec patches, got %+v", patches)
	}
	if patches[0].CPUCount == nil || *patches[0].CPUCount != 8 ||
		patches[0].MemoryGiB == nil || *patches[0].MemoryGiB != 32 ||
		patches[0].DiskGiB == nil || *patches[0].DiskGiB != 200 {
		t.Fatalf("unexpected extracted spec patch: %+v", patches[0])
	}

	filled, err := backfillMongoMachineHardwareSpecs(ctx, f.store.MongoGatewayStore, patches)
	if err != nil {
		t.Fatalf("backfill failed: %v", err)
	}
	if filled != 2 {
		t.Fatalf("expected 2 updated machines, got %d", filled)
	}

	var emptyDoc mongoInventoryMachineDoc
	if err := f.store.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: "m-empty"},
	}).Decode(&emptyDoc); err != nil {
		t.Fatalf("read m-empty: %v", err)
	}
	if emptyDoc.Machine.CPUCount == nil || *emptyDoc.Machine.CPUCount != 8 ||
		emptyDoc.Machine.MemoryGiB == nil || *emptyDoc.Machine.MemoryGiB != 32 ||
		emptyDoc.Machine.DiskGiB == nil || *emptyDoc.Machine.DiskGiB != 200 {
		t.Fatalf("m-empty expected 8/32/200, got %+v", emptyDoc.Machine)
	}

	// Operator-entered cpu_count=16 and disk_gib=500 must be preserved; only missing memory_gib=32 is filled.
	var presetDoc mongoInventoryMachineDoc
	if err := f.store.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: "m-preset"},
	}).Decode(&presetDoc); err != nil {
		t.Fatalf("read m-preset: %v", err)
	}
	if presetDoc.Machine.CPUCount == nil || *presetDoc.Machine.CPUCount != 16 ||
		presetDoc.Machine.MemoryGiB == nil || *presetDoc.Machine.MemoryGiB != 32 ||
		presetDoc.Machine.DiskGiB == nil || *presetDoc.Machine.DiskGiB != 500 {
		t.Fatalf("m-preset must preserve existing specs (16/32/500), got %+v", presetDoc.Machine)
	}
}

func TestNonSSHMachineTCPProbeRoutingAndValidation(t *testing.T) {
	var win inventoryMachine
	win.AssetID = "win-1"
	win.Name = "WinSrv"
	win.Address = "172.16.60.39"
	win.Tags = []string{"active", "os=windows"}
	win.SSHCredential = &machineSSHCredentialBinding{CredentialID: "cred_1"}
	if got := nonSSHMachineProbeOS(win, "inspect-host"); got != "windows" {
		t.Fatalf("expected windows probe profile even with RDP credential, got %q", got)
	}
	if got := nonSSHMachineProbeOS(win, "host-security"); got != "" {
		t.Fatalf("non-inspect-host skill must not route to TCP probe, got %q", got)
	}
	var linux inventoryMachine
	linux.AssetID = "lin-1"
	linux.Name = "LinSrv"
	linux.Address = "198.51.100.210"
	linux.Tags = []string{"active", "os=linux"}
	if got := nonSSHMachineProbeOS(linux, "inspect-host"); got != "" {
		t.Fatalf("linux machine must stay on SSH path, got %q", got)
	}
	var netdev inventoryMachine
	netdev.AssetID = "net-1"
	netdev.Name = "WAF"
	netdev.Address = "172.16.70.85"
	netdev.Tags = []string{"active", "os=network-device"}
	if got := nonSSHMachineProbeOS(netdev, "inspect-host"); got != "network-device" {
		t.Fatalf("expected network-device probe profile, got %q", got)
	}
	var unknownNoCred inventoryMachine
	unknownNoCred.AssetID = "unk-1"
	unknownNoCred.Name = "Unk"
	unknownNoCred.Address = "172.16.60.106"
	unknownNoCred.Tags = []string{"active", "os=unknown"}
	if got := nonSSHMachineProbeOS(unknownNoCred, "inspect-host"); got != "unknown" {
		t.Fatalf("expected unknown probe profile when no SSH cred, got %q", got)
	}

	if !isSafeProbeAddress("172.16.60.39") || !isSafeProbeAddress("host-01.example.internal") {
		t.Fatalf("valid IP/hostname rejected")
	}
	if isSafeProbeAddress("172.16.60.39; rm -rf /") || isSafeProbeAddress("") {
		t.Fatalf("unsafe address accepted")
	}

	cmd := buildTCPReachabilityProbeCommand("172.16.60.39", "WinSrv", "windows", probePortsForNonSSHOS("windows"))
	if !strings.Contains(cmd, "doops.inspect/v1") || !strings.Contains(cmd, "3389") || !strings.Contains(cmd, "host.reachability") {
		t.Fatalf("unexpected TCP probe command: %s", cmd)
	}
}

func TestDedupeMonitorOverviewPreservesRemoteSSHAndTCPMachines(t *testing.T) {
	now := time.Now().UnixMilli()
	cpu10 := 10.0
	errZero := 0.0
	errFull := 100.0
	resources := []monitorResourceSnapshot{
		{
			Cluster: "prod", Instance: "relay-1", AssetID: "inspect-host", AssetKind: "skill",
			Strategy: "skill:inspect-host", CollectorMethod: "agent_skill",
			CollectedAtMs: now, Status: "pass", CPUPercent: &cpu10,
		},
		{
			Cluster: "prod", Instance: "relay-1", AssetID: "vm-linux-01", AssetKind: "vm",
			Strategy: "skill:inspect-host", CollectorMethod: "ssh_skill_script",
			CollectedAtMs: now - 3_600_000, Status: "pass", CPUPercent: &cpu10,
			Details: map[string]any{"reachability": "reachable"},
		},
		{
			Cluster: "prod", Instance: "relay-1", AssetID: "win-01", AssetKind: "physical",
			Strategy: "skill:inspect-host", CollectorMethod: "tcp_reachability_probe",
			CollectedAtMs: now - 3_600_000, Status: "pass", ErrorRate: &errZero,
			Details: map[string]any{"reachability": "reachable", "open_ports": []int{3389, 445}},
		},
		{
			Cluster: "prod", Instance: "relay-1", AssetID: "vm-down-01", AssetKind: "vm",
			Strategy: "skill:inspect-host", CollectorMethod: "ssh_skill_script",
			CollectedAtMs: now - 3_600_000, Status: "critical", ErrorRate: &errFull,
			Details: map[string]any{"reachability": "unreachable", "reason": "ssh_unreachable"},
		},
	}

	got := dedupeMonitorOverviewHostSnapshots(resources)
	if len(got) != 4 {
		t.Fatalf("expected all 4 snapshots (1 relay skill + 3 remote CMDB machines) preserved, got %d", len(got))
	}
	if !monitorSnapshotOnline(got[1], true) {
		t.Fatalf("reachable SSH machine must be online")
	}
	if !monitorSnapshotOnline(got[2], true) {
		t.Fatalf("reachable TCP machine must be online")
	}
	if monitorSnapshotOnline(got[3], true) {
		t.Fatalf("unreachable SSH machine must be offline even when relay Agent is online")
	}
}

func TestBuildRemoteMachineResourceSnapshotsCoversReachableFailedTCPAndSecuritySkip(t *testing.T) {
	now := time.Now().UnixMilli()
	run := monitorRunRecord{ID: "run_snap_test", FinishedAtMs: now}
	// Production inspect-host carries category="inspection" (not "resource"); both failed and degraded reachable items must persist snapshots.
	resourceSkills := []platformSkillRecord{{Slug: "inspect-host", Category: "inspection"}}
	securitySkills := []platformSkillRecord{{Slug: "host-security", Category: "security"}}

	items := []monitorRunItemRecord{
		{
			RunID: run.ID, Cluster: "c", Instance: "relay", AssetID: "vm-ok", AssetName: "Linux OK",
			AssetKind: "vm", Strategy: "skill:inspect-host", CollectorMethod: "ssh_skill_script",
			Status: "pass", FinishedAtMs: now,
			ArtifactJSON: json.RawMessage(`{"schema":"doops.inspect/v1","skill":"inspect-host","status":"pass","metrics":[{"key":"cpu_percent","value":12.5},{"key":"memory_percent","value":45.0},{"key":"disk_percent","value":30.0}],"top_cpu_processes":[{"name":"nginx","cpu_percent":4.2}]}`),
			Evidence:     map[string]any{"machine_address": "10.0.0.10"},
		},
		{
			RunID: run.ID, Cluster: "c", Instance: "relay", AssetID: "vm-auth-fail", AssetName: "Linux Bad Cred",
			AssetKind: "vm", Strategy: "skill:inspect-host", CollectorMethod: "ssh_skill_script",
			Status: "critical", Reason: "auth_failed", FinishedAtMs: now,
			Checks: []api.MonitorInspectCheck{{ID: "skill.ssh_script", Status: "critical", Detail: "ssh: unable to authenticate"}},
		},
		{
			RunID: run.ID, Cluster: "c", Instance: "relay", AssetID: "win-ok", AssetName: "Win RDP",
			AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "tcp_reachability_probe",
			Status: "pass", FinishedAtMs: now,
			ArtifactJSON: json.RawMessage(`{"schema":"doops.inspect/v1","skill":"inspect-host","status":"pass","os_info":"windows","open_ports":[3389,445],"series":[{"metric":"response_time_ms","value":1.8},{"metric":"error_rate","value":0}]}`),
		},
		{
			RunID: run.ID, Cluster: "c", Instance: "relay", AssetID: "win-down", AssetName: "Win Down",
			AssetKind: "physical", Strategy: "skill:inspect-host", CollectorMethod: "tcp_reachability_probe",
			Status: "critical", FinishedAtMs: now,
			ArtifactJSON: json.RawMessage(`{"schema":"doops.inspect/v1","skill":"inspect-host","status":"critical","os_info":"windows","open_ports":[],"series":[{"metric":"response_time_ms","value":0},{"metric":"error_rate","value":100}]}`),
		},
	}

	snaps := buildRemoteMachineResourceSnapshots(run, items, resourceSkills)
	if len(snaps) != 4 {
		t.Fatalf("expected 4 remote machine snapshots, got %d", len(snaps))
	}
	if snaps[0].CPUPercent == nil || *snaps[0].CPUPercent != 12.5 || snaps[0].Details["reachability"] != "reachable" {
		t.Fatalf("unexpected reachable Linux snapshot: %+v", snaps[0])
	}
	if procs, ok := snaps[0].Details["top_processes"].([]any); !ok || len(procs) != 1 {
		t.Fatalf("expected top_processes forwarded into snapshot details, got %#v", snaps[0].Details["top_processes"])
	}
	if snaps[1].Details["reachability"] != "auth_failed" || snaps[1].ErrorRate == nil || *snaps[1].ErrorRate != 100 {
		t.Fatalf("unexpected auth_failed Linux snapshot: %+v", snaps[1])
	}
	if snaps[2].Details["reachability"] != "reachable" || snaps[2].ResponseTimeMs == nil || *snaps[2].ResponseTimeMs != 1.8 {
		t.Fatalf("unexpected reachable Windows TCP snapshot: %+v", snaps[2])
	}
	if snaps[3].Details["reachability"] != "unreachable" || snaps[3].ErrorRate == nil || *snaps[3].ErrorRate != 100 {
		t.Fatalf("unexpected unreachable Windows TCP snapshot: %+v", snaps[3])
	}

	// Non-resource skill (host-security) must NOT overwrite host resource snapshots.
	secItems := []monitorRunItemRecord{{
		RunID: run.ID, Cluster: "c", Instance: "relay", AssetID: "vm-ok", AssetName: "Linux OK",
		AssetKind: "vm", Strategy: "skill:host-security", CollectorMethod: "ssh_skill_script",
		Status: "warning", FinishedAtMs: now,
		ArtifactJSON: json.RawMessage(`{"schema":"doops.inspect/v1","skill":"host-security","status":"warning","checks":[{"id":"sec.auth","status":"warning"}]}`),
	}}
	if gotSec := buildRemoteMachineResourceSnapshots(run, secItems, securitySkills); len(gotSec) != 0 {
		t.Fatalf("expected 0 snapshots for security-only skill, got %d", len(gotSec))
	}
}
