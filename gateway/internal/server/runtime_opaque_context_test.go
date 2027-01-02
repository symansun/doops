package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestRuntimeOpaqueCredentialMaterializeAndShredCleanup(t *testing.T) {
	ctx := context.Background()
	const canaryID = "LTAI-SYNTHETIC-CANARY-ID"
	const canarySecret = "SYNTHETIC-ALIDNS-SECRET-CANARY-999"

	payload, _ := json.Marshal(map[string]any{
		"data": map[string]string{
			"ALIYUN_ACCESS_KEY_ID":     canaryID,
			"ALIYUN_ACCESS_KEY_SECRET": canarySecret,
		},
	})
	req := agentserver.CredentialMaterializeRequest{
		SessionID:      "sess-dns-opaque-1",
		Cluster:        "prod",
		Instance:       "dns-1",
		CredentialID:   "cred_aaaaaaaaaaaaaaaaaaaaaaaa",
		GrantID:        "credgrant_bbbbbbbbbbbbbbbbbbbbbbbb",
		VersionID:      "credver_cccccccccccccccccccccccc",
		CredentialType: agentserver.CredentialTypeOpaque,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "prod",
			Instance:  "dns-1",
			Namespace: "ops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		RequiredKeys:   []string{"ALIYUN_ACCESS_KEY_ID", "ALIYUN_ACCESS_KEY_SECRET"},
		Payload:        payload,
		RuntimeEnvOnly: true,
	}

	mat, err := agentserver.MaterializeCredential(ctx, req)
	if err != nil {
		t.Fatalf("materializeCredential(RuntimeEnvOnly) failed: %v", err)
	}
	if mat.ContextKind != agentserver.RuntimeOpaqueContextKind {
		t.Fatalf("ContextKind = %q, want %q", mat.ContextKind, agentserver.RuntimeOpaqueContextKind)
	}
	if mat.SecretType != "" {
		t.Fatalf("runtime opaque must not set SecretType, got %q", mat.SecretType)
	}
	if !agentserver.ValidRuntimeOpaqueEnvPath(mat.ContextSocket) {
		t.Fatalf("invalid ContextSocket path %q", mat.ContextSocket)
	}
	if err := validateCredentialMaterializationMetadata(mat); err != nil {
		t.Fatalf("validateCredentialMaterializationMetadata rejected runtime opaque: %v", err)
	}

	// Verify 0600 file inside 0700 dir and valid JSON payload without ever invoking kubectl.
	info, err := os.Stat(mat.ContextSocket)
	if err != nil {
		t.Fatalf("stat runtime opaque file: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("file perm = %o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(mat.ContextSocket))
	if err != nil || dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("dir perm = %v err=%v, want 0700", dirInfo.Mode().Perm(), err)
	}
	raw, err := os.ReadFile(mat.ContextSocket)
	if err != nil {
		t.Fatalf("read runtime opaque file: %v", err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode runtime opaque JSON: %v", err)
	}
	if decoded["ALIYUN_ACCESS_KEY_ID"] != canaryID || decoded["ALIYUN_ACCESS_KEY_SECRET"] != canarySecret {
		t.Fatalf("unexpected decoded payload keys: %v", agentserver.MapKeys(decoded))
	}

	// Metadata JSON returned to Gateway must never contain any secret canary.
	metaJSON, _ := json.Marshal(mat)
	if strings.Contains(string(metaJSON), canaryID) || strings.Contains(string(metaJSON), canarySecret) {
		t.Fatalf("materialization metadata leaked secret canary!")
	}

	// Cleanup must shred & delete file and parent directory.
	if err := agentserver.CleanupCredential(ctx, agentserver.CredentialCleanupRequest{
		CredentialType: agentserver.CredentialTypeOpaque,
		SessionID:      req.SessionID,
		CredentialID:   req.CredentialID,
		GrantID:        req.GrantID,
		VersionID:      req.VersionID,
		Namespace:      req.Scope.Namespace,
		RuntimeEnvOnly: true,
	}); err != nil {
		t.Fatalf("cleanupCredential(RuntimeEnvOnly) failed: %v", err)
	}
	if _, err := os.Stat(mat.ContextSocket); !os.IsNotExist(err) {
		t.Fatalf("expected runtime opaque file deleted after cleanup, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(mat.ContextSocket)); !os.IsNotExist(err) {
		t.Fatalf("expected runtime opaque dir deleted after cleanup, stat err=%v", err)
	}
}

func TestRuntimeOpaqueAcceptsDatabaseUseAndRejectsNonOpaqueOrWrongUse(t *testing.T) {
	ctx := context.Background()
	raw := []byte(`{"data":{"connection_uri":"mysql://app:SYNTHETIC_DB_PASS@127.0.0.1:3306/app"}}`)
	digest := agentserver.RuntimeOpaquePayloadDigest(raw)

	// Database-use opaque credentials (e.g. dosql) must materialize cleanly as 0600 runtime-opaque files.
	dbReq := agentserver.CredentialMaterializeRequest{
		SessionID:      "sess-db-opaque-1",
		Cluster:        "prod",
		Instance:       "db-1",
		CredentialID:   "cred_db_aaaaaaaaaaaaaaaaaaaaaa",
		GrantID:        "credgrant_db_bbbbbbbbbbbbbbbbbb",
		VersionID:      "credver_db_cccccccccccccccccccc",
		CredentialType: agentserver.CredentialTypeOpaque,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "prod",
			Instance:  "db-1",
			Namespace: "ops",
			Use:       agentserver.CredentialUseDatabase,
		},
		RuntimeEnvOnly: true,
	}
	mat, err := agentserver.MaterializeRuntimeOpaqueCredential(ctx, dbReq, map[string]string{
		"connection_uri": "mysql://app:SYNTHETIC_DB_PASS@127.0.0.1:3306/app",
	}, digest)
	if err != nil {
		t.Fatalf("expected runtime opaque to accept CredentialUseDatabase, got: %v", err)
	}
	if !agentserver.ValidRuntimeOpaqueEnvPath(mat.ContextSocket) {
		t.Fatalf("invalid ContextSocket path %q", mat.ContextSocket)
	}
	if cleaned, err := agentserver.CleanupRuntimeOpaqueCredential(agentserver.CredentialCleanupRequest{
		CredentialType: agentserver.CredentialTypeOpaque,
		SessionID:      dbReq.SessionID,
		CredentialID:   dbReq.CredentialID,
		GrantID:        dbReq.GrantID,
		VersionID:      dbReq.VersionID,
		Namespace:      dbReq.Scope.Namespace,
		RuntimeEnvOnly: true,
	}); err != nil || !cleaned {
		t.Fatalf("cleanupRuntimeOpaqueCredential(database) = (%v, %v), want (true, nil)", cleaned, err)
	}

	// Non-runtime uses and non-opaque credential types must still fail closed.
	for _, tc := range []struct {
		name string
		req  agentserver.CredentialMaterializeRequest
	}{
		{
			name: "gitCheckout use",
			req:  agentserver.CredentialMaterializeRequest{CredentialType: agentserver.CredentialTypeOpaque, Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseGitCheckout}},
		},
		{
			name: "imagePull use",
			req:  agentserver.CredentialMaterializeRequest{CredentialType: agentserver.CredentialTypeOpaque, Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseImagePull}},
		},
		{
			name: "tls use",
			req:  agentserver.CredentialMaterializeRequest{CredentialType: agentserver.CredentialTypeOpaque, Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseTLS}},
		},
		{
			name: "non-opaque gitToken type",
			req:  agentserver.CredentialMaterializeRequest{CredentialType: agentserver.CredentialTypeGitToken, Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseOpaqueSecret}},
		},
		{
			name: "non-opaque registry type",
			req:  agentserver.CredentialMaterializeRequest{CredentialType: agentserver.CredentialTypeRegistry, Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseOpaqueSecret}},
		},
	} {
		if _, err := agentserver.MaterializeRuntimeOpaqueCredential(ctx, tc.req, map[string]string{"k": "v"}, digest); err == nil {
			t.Fatalf("expected runtime opaque to reject %s", tc.name)
		}
	}
	if agentserver.ValidRuntimeOpaqueEnvPath("/root/ws/sess/env.json") {
		t.Fatal("workspace path must never pass validRuntimeOpaqueEnvPath")
	}
}

func TestSkillInspectionRuntimeOpaqueCredentialLifecycleAndFailClosed(t *testing.T) {
	skillsRoot := t.TempDir()
	t.Setenv("DOOPS_AGENT_SKILLS_ROOT", skillsRoot)

	f, adminID, _ := setupSSHConvergedFixture(t)
	adminTok, err := f.store.CreateToken(CreateTokenRequest{Kind: "user", UserID: adminID, Name: "admin-opaque-skill"})
	if err != nil {
		t.Fatalf("CreateToken(admin): %v", err)
	}
	otherUser, err := f.store.CreateUser("unprivileged-opaque-user")
	if err != nil {
		t.Fatalf("CreateUser(other): %v", err)
	}
	if err := f.store.GrantUser(otherUser.ID, ScopeGrant{Cluster: "other", Instance: "node-2"}); err != nil {
		t.Fatalf("GrantUser(other): %v", err)
	}
	otherTok, err := f.store.CreateToken(CreateTokenRequest{Kind: "user", UserID: otherUser.ID, Name: "other-opaque-skill"})
	if err != nil {
		t.Fatalf("CreateToken(other): %v", err)
	}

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

	const canaryPass = "SYNTH-OPAQUE-DEVICE-PASS-98765"
	const canaryHost = "198.51.100.42"

	// Create active opaqueSecret credential bound to dev/local.
	cred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "synth-sec-device",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	payload, _ := json.Marshal(map[string]map[string]string{
		"data": {"host": canaryHost, "username": "secbot", "password": canaryPass},
	})
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: cred.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatalf("PutCredentialVersion: %v", err)
	}
	grant, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: cred.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "local",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("CreateCredentialGrant: %v", err)
	}

	// Create a second credential granted to a different target (wrong target check).
	wrongTargetCred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "synth-other-target",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("CreateCredential(wrongTarget): %v", err)
	}
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: wrongTargetCred.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatalf("PutCredentialVersion(wrongTarget): %v", err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: wrongTargetCred.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "other",
			Instance:  "node-2",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatalf("CreateCredentialGrant(wrongTarget): %v", err)
	}

	// Create a database-use opaque credential on dev/local (wrong use check).
	wrongUseCred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "synth-db-use",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		OwnerID:   adminID,
		CreatedBy: adminID,
	})
	if err != nil {
		t.Fatalf("CreateCredential(wrongUse): %v", err)
	}
	if _, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: wrongUseCred.ID,
		Payload:      payload,
		CreatedBy:    adminID,
		Activate:     true,
	}); err != nil {
		t.Fatalf("PutCredentialVersion(wrongUse): %v", err)
	}
	if _, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: wrongUseCred.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "local",
			Namespace: "doops",
			Use:       agentserver.CredentialUseDatabase,
		},
		CreatedBy: adminID,
	}); err != nil {
		t.Fatalf("CreateCredentialGrant(wrongUse): %v", err)
	}

	// Register a deterministic Skill plugin declaring credential_ref (opaqueSecret).
	// The script verifies DOOPS_CRED_FILE_DEVICE_CRED exists with mode 0600,
	// validates JSON content without printing plaintext, records the path to a
	// marker file so the test can confirm post-run shredding, and also prints a
	// patterned password=<canary> line to prove output redaction.
	pathMarker := filepath.Join(t.TempDir(), "cred-file-path.txt")
	pluginYAML := `apiVersion: doops.sh/v1alpha1
kind: SkillPlugin
plugin:
  id: skill.synth-device-check
  name: Synthetic Device Check
  description: Synthetic runtime opaque credential test plugin
  category: security
capabilities:
  target_modes:
    - kubernetes
    - docker
    - linux
  requires_skills:
    - synth-device-check
ui:
  inputs:
    - key: DEVICE_CRED
      label: 设备凭据
      type: credential_ref
      credential_use: opaqueSecret
      required: true
`
	inspectScript := fmt.Sprintf(`#!/usr/bin/env sh
set -eu
cred_file="${DOOPS_CRED_FILE_DEVICE_CRED:-}"
if [ -z "$cred_file" ] || [ ! -f "$cred_file" ]; then
  echo "missing DOOPS_CRED_FILE_DEVICE_CRED" >&2
  exit 2
fi
printf '%%s' "$cred_file" > %q
python3 - "$cred_file" <<'PY'
import json, os, stat, sys
p = sys.argv[1]
mode = stat.S_IMODE(os.stat(p).st_mode)
assert mode == 0o600, f"bad mode {oct(mode)}"
data = json.load(open(p, "r", encoding="utf-8"))
assert data.get("host") == %q, "host mismatch"
assert data.get("username") == "secbot", "user mismatch"
assert data.get("password") == %q, "pass mismatch"
print("## Device Check\n")
print("debug line: password=" + data["password"])
fence = chr(96) * 3
print(fence + "json")
print(json.dumps({
  "status": "pass",
  "summary": f"verified {data['host']} via managed credential",
  "checks": [{"id": "dev.auth", "name": "Managed Auth", "category": "security", "status": "pass", "value": data["host"]}],
}))
print(fence)
PY
`, pathMarker, canaryHost, canaryPass)

	upsertBody, _ := json.Marshal(map[string]any{
		"action":   "upsert",
		"slug":     "synth-device-check",
		"scope":    "system",
		"category": "security",
		"skill_md": "---\nname: synth-device-check\ndescription: Synthetic runtime opaque test\nentrypoint: scripts/inspect.sh\nexec_mode: script\n---\n# Test\n",
		"files": []map[string]string{
			{"path": "plugin.yaml", "content": pluginYAML},
			{"path": "scripts/inspect.sh", "content": inspectScript},
		},
	})
	httpCall(adminTok.Plaintext, http.MethodPost, "/v1/skills", string(upsertBody), http.StatusOK)

	// 1. GIVEN valid active opaqueSecret credential WHEN manual run executes
	// THEN script reads 0600 DOOPS_CRED_FILE_DEVICE_CRED, output redacts canary,
	// file & dir are shredded, and DB materialization is marked cleaned.
	manualRaw := httpCall(adminTok.Plaintext, http.MethodPost, "/v1/monitor/runs", `{
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["synth-device-check"],
		"inputs": {"DEVICE_CRED": "synth-sec-device"}
	}`, http.StatusOK)
	if strings.Contains(string(manualRaw), canaryPass) {
		t.Fatalf("canary secret leaked in manual monitor run response")
	}
	var manualResp struct {
		Run   monitorRunRecord       `json:"run"`
		Items []monitorRunItemRecord `json:"items"`
	}
	if err := json.Unmarshal(manualRaw, &manualResp); err != nil {
		t.Fatalf("decode manualResp: %v", err)
	}
	if manualResp.Run.Status != "success" || len(manualResp.Items) != 1 || manualResp.Items[0].Status != "pass" {
		t.Fatalf("expected manual run pass, got run=%+v items=%+v", manualResp.Run, manualResp.Items)
	}
	if !strings.Contains(manualResp.Items[0].ArtifactMarkdown, canaryHost) {
		t.Fatalf("expected host %s in artifact markdown, got %q", canaryHost, manualResp.Items[0].ArtifactMarkdown)
	}
	// Verify ephemeral file and dir were shredded on exit.
	credFilePathBytes, err := os.ReadFile(pathMarker)
	if err != nil {
		t.Fatalf("read pathMarker: %v", err)
	}
	credFilePath := strings.TrimSpace(string(credFilePathBytes))
	if !agentserver.ValidRuntimeOpaqueEnvPath(credFilePath) {
		t.Fatalf("unexpected cred file path %q", credFilePath)
	}
	if _, err := os.Stat(credFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected cred file shredded after run, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(credFilePath)); !os.IsNotExist(err) {
		t.Fatalf("expected cred dir removed after run, stat err=%v", err)
	}
	// Verify zero pending DB materializations remain and at least one row was recorded as cleaned.
	mats, err := f.store.CredentialMaterializations(cred.ID, "", grant.ID)
	if err != nil {
		t.Fatalf("CredentialMaterializations: %v", err)
	}
	if len(mats) != 0 {
		t.Fatalf("expected 0 pending materializations after manual run cleanup, got %+v", mats)
	}
	cleanedCount, err := f.store.Collection("credentials").CountDocuments(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.credential_id", Value: cred.ID},
			{Key: "materialization.grant_id", Value: grant.ID},
			{Key: "materialization.status", Value: "cleaned"},
		},
	)
	if err != nil {
		t.Fatalf("query cleaned materializations: %v", err)
	}
	if cleanedCount < 1 {
		t.Fatalf("expected >=1 cleaned materialization record after manual run, got %d", cleanedCount)
	}

	// 2. GIVEN a schedule with inputs WHEN RunDueMonitorSchedules executes
	// THEN ScheduleCreatedBy authorizes materialization and run succeeds cleanly.
	schedRaw := httpCall(adminTok.Plaintext, http.MethodPost, "/v1/monitor/schedules", `{
		"action": "create",
		"name": "Scheduled Opaque Check",
		"enabled": true,
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["synth-device-check"],
		"inputs": {"DEVICE_CRED": "synth-sec-device"},
		"interval_seconds": 300
	}`, http.StatusOK)
	var schedResp struct {
		Schedule monitorScheduleRecord `json:"schedule"`
	}
	if err := json.Unmarshal(schedRaw, &schedResp); err != nil {
		t.Fatalf("decode schedResp: %v", err)
	}
	if _, err := f.store.Collection("runs").UpdateOne(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "monitor_schedule"},
			{Key: "schedule.id", Value: schedResp.Schedule.ID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "schedule.next_run_at_ms", Value: time.Now().Add(-time.Minute).UnixMilli()},
		}}},
	); err != nil {
		t.Fatalf("force schedule due: %v", err)
	}
	_ = os.Remove(pathMarker)
	dueRuns := f.hub.RunDueMonitorSchedules(context.Background(), time.Now().UTC())
	if len(dueRuns) != 1 || dueRuns[0].Status != "success" {
		t.Fatalf("expected scheduled run success, got %+v", dueRuns)
	}
	schedFilePathBytes, err := os.ReadFile(pathMarker)
	if err != nil {
		t.Fatalf("expected scheduled run to execute script with DOOPS_CRED_FILE: %v", err)
	}
	if _, err := os.Stat(strings.TrimSpace(string(schedFilePathBytes))); !os.IsNotExist(err) {
		t.Fatalf("expected scheduled run cred file shredded, stat err=%v", err)
	}
	mats, err = f.store.CredentialMaterializations(cred.ID, "", grant.ID)
	if err != nil {
		t.Fatalf("CredentialMaterializations(after schedule): %v", err)
	}
	if len(mats) != 0 {
		t.Fatalf("expected 0 pending materializations after scheduled run cleanup, got %+v", mats)
	}
	cleanedAfterSched, err := f.store.Collection("credentials").CountDocuments(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.credential_id", Value: cred.ID},
			{Key: "materialization.grant_id", Value: grant.ID},
			{Key: "materialization.status", Value: "cleaned"},
		},
	)
	if err != nil {
		t.Fatalf("query cleaned materializations after schedule: %v", err)
	}
	if cleanedAfterSched <= cleanedCount {
		t.Fatalf("expected scheduled run to record & clean a new materialization (before=%d after=%d)", cleanedCount, cleanedAfterSched)
	}

	// 3. Denied authority: unprivileged user without target grant is rejected (403).
	httpCall(otherTok.Plaintext, http.MethodPost, "/v1/monitor/runs", `{
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["synth-device-check"],
		"inputs": {"DEVICE_CRED": "synth-sec-device"}
	}`, http.StatusForbidden)

	// 4. Wrong target credential is rejected fail-closed (400).
	httpCall(adminTok.Plaintext, http.MethodPost, "/v1/monitor/runs", `{
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["synth-device-check"],
		"inputs": {"DEVICE_CRED": "synth-other-target"}
	}`, http.StatusBadRequest)

	// 5. Wrong use (database instead of opaqueSecret) is rejected fail-closed (400).
	httpCall(adminTok.Plaintext, http.MethodPost, "/v1/monitor/runs", `{
		"scope_mode": "targets",
		"targets": [{"cluster": "dev", "instance": "local"}],
		"skills": ["synth-device-check"],
		"inputs": {"DEVICE_CRED": "synth-db-use"}
	}`, http.StatusBadRequest)

	// 6. Direct prepareSkillRuntimeOpaqueCredentials fail-closed checks:
	// empty/system actor & wrong-use credential must never succeed.
	sk, err := f.hub.monitorStore.GetPlatformSkill(context.Background(), TokenAuth{UserID: adminID}, "synth-device-check")
	if err != nil {
		t.Fatalf("GetPlatformSkill: %v", err)
	}
	if _, _, err := f.hub.prepareSkillRuntimeOpaqueCredentials(
		context.Background(), TokenAuth{UserID: "system"}, sk, monitorTargetRef{Cluster: "dev", Instance: "local"},
		"sess-sys-fail", map[string]string{"DEVICE_CRED": "synth-sec-device"},
	); err == nil {
		t.Fatal("expected system actor without user ID to fail closed")
	}
	if _, _, err := f.hub.prepareSkillRuntimeOpaqueCredentials(
		context.Background(), TokenAuth{UserID: adminID}, sk, monitorTargetRef{Cluster: "dev", Instance: "local"},
		"sess-wrong-use", map[string]string{"DEVICE_CRED": "synth-db-use"},
	); err == nil {
		t.Fatal("expected database-use credential to fail closed for opaqueSecret input")
	}

	// 7. Revocation: once credential grant is revoked, scheduled run fails closed
	// without ever executing the script.
	if _, err := f.store.BeginCredentialGrantRevocation(cred.ID, grant.ID, adminID); err != nil {
		t.Fatalf("BeginCredentialGrantRevocation: %v", err)
	}
	if _, err := f.store.FinalizeCredentialGrantRevocation(cred.ID, grant.ID, 0); err != nil {
		t.Fatalf("FinalizeCredentialGrantRevocation: %v", err)
	}
	_ = os.Remove(pathMarker)
	if _, err := f.store.Collection("runs").UpdateOne(
		context.Background(),
		bson.D{
			{Key: "kind", Value: "monitor_schedule"},
			{Key: "schedule.id", Value: schedResp.Schedule.ID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "schedule.next_run_at_ms", Value: time.Now().Add(-time.Minute).UnixMilli()},
		}}},
	); err != nil {
		t.Fatalf("force schedule due after revoke: %v", err)
	}
	revokedRuns := f.hub.RunDueMonitorSchedules(context.Background(), time.Now().UTC())
	if len(revokedRuns) != 1 || revokedRuns[0].Status == "success" {
		t.Fatalf("expected scheduled run after grant revocation to fail closed, got %+v", revokedRuns)
	}
	if _, err := os.Stat(pathMarker); !os.IsNotExist(err) {
		t.Fatalf("script must never execute after credential grant revocation")
	}
}
