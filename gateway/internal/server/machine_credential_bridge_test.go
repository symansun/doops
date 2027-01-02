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
	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/crypto/ssh"
)

func TestMachineCredentialBridgeLifecycleIsolationRevocationAndRedaction(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("b", 32))
	f := monitorEngineFixture(t)
	tenantAllowed := f.user(t, "ops-allowed", ScopeGrant{Cluster: "dev", Instance: "relay-1"})
	tenantOther := f.user(t, "ops-other", ScopeGrant{Cluster: "dev", Instance: "relay-2"})

	adminAuth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatalf("VerifyUserToken(admin): %v", err)
	}
	allowedAuth, err := f.store.VerifyUserToken(tenantAllowed.Plaintext)
	if err != nil {
		t.Fatalf("VerifyUserToken(allowed): %v", err)
	}
	otherAuth, err := f.store.VerifyUserToken(tenantOther.Plaintext)
	if err != nil {
		t.Fatalf("VerifyUserToken(other): %v", err)
	}

	// Register relay-1 in agent_status so machines can bind to it.
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "dev", Instance: "relay-1"}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}

	// Create 3 inventory machines without relay target yet.
	for _, spec := range []struct {
		id, name, addr string
	}{
		{"host-1", "Compute 1", "192.0.2.11"},
		{"host-2", "Compute 2", "192.0.2.12"},
		{"host-no-addr", "No Addr Host", ""},
	} {
		f.http(t, f.admin, "POST", "/v1/assets/machines", `{
			"action": "create",
			"machine": {
				"asset_id": "`+spec.id+`",
				"name": "`+spec.name+`",
				"kind": "vm",
				"address": "`+spec.addr+`"
			}
		}`, 200)
	}

	// Create one managed opaque SSH credential with synthetic canary password and one non-opaque credential.
	const canarySecret = "CANARY_SSH_PASS_DO_NOT_LEAK_9f8e7d"
	sshCred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "fleet-ssh-root",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeOpaque,
		CreatedBy: adminAuth.UserID,
	})
	if err != nil {
		t.Fatalf("CreateCredential ssh: %v", err)
	}
	ver, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: sshCred.ID,
		Payload:      json.RawMessage(`{"data":{"username":"root","password":"` + canarySecret + `"}}`),
		CreatedBy:    adminAuth.UserID,
	})
	if err != nil {
		t.Fatalf("PutCredentialVersion: %v", err)
	}
	grant, err := f.store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: sshCred.ID,
		Scope: agentserver.CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "relay-1",
			Namespace: "doops",
			Use:       agentserver.CredentialUseOpaqueSecret,
		},
		CreatedBy: adminAuth.UserID,
	})
	if err != nil {
		t.Fatalf("CreateCredentialGrant: %v", err)
	}
	if err := f.store.RecordCredentialVerification(CredentialVerification{
		CredentialID: sshCred.ID,
		VersionID:    ver.ID,
		GrantID:      grant.ID,
		Use:          agentserver.CredentialUseOpaqueSecret,
		Request: agentserver.CredentialMaterializeRequest{
			Cluster:  "dev",
			Instance: "relay-1",
		},
		Evidence: agentserver.CredentialMaterialization{
			CredentialID: sshCred.ID,
			VersionID:    ver.ID,
			Status:       "verified",
		},
		Status:     "passed",
		VerifiedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RecordCredentialVerification: %v", err)
	}
	if err := f.store.PromoteCredentialVersion(sshCred.ID, ver.ID, adminAuth.UserID); err != nil {
		t.Fatalf("PromoteCredentialVersion: %v", err)
	}

	tlsCred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "ingress-tls",
		Scope:     CredentialScopePlatform,
		Type:      agentserver.CredentialTypeTLS,
		CreatedBy: adminAuth.UserID,
	})
	if err != nil {
		t.Fatalf("CreateCredential tls: %v", err)
	}

	// Negative guards:
	// 1. Non-admin cannot bind, unbind, or verify_ssh.
	f.http(t, tenantAllowed, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1"],
		"credential_id": "`+sshCred.ID+`"
	}`, 403)
	f.http(t, tenantAllowed, "POST", "/v1/assets/machines", `{
		"action": "unbind_credential",
		"asset_ids": ["host-1"]
	}`, 403)
	f.http(t, tenantAllowed, "POST", "/v1/assets/machines", `{
		"action": "verify_ssh",
		"asset_ids": ["host-1"]
	}`, 403)

	// 2. Non-opaque credential rejected; invalid port rejected; missing machine rejected; unregistered target rejected.
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1"],
		"credential_id": "`+tlsCred.ID+`"
	}`, 400)
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1"],
		"credential_id": "`+sshCred.ID+`",
		"ssh_port": 70000
	}`, 400)
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["missing-host"],
		"credential_id": "`+sshCred.ID+`"
	}`, 404)
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1"],
		"credential_id": "`+sshCred.ID+`",
		"cluster": "dev",
		"instance": "unregistered-relay"
	}`, 400)

	// Success: 1-to-N batch bind across host-1 and host-2 with relay target dev/relay-1 + custom port 2222.
	bindRaw := f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1", "host-2"],
		"credential_id": "`+sshCred.Name+`",
		"ssh_port": 2222,
		"username": "ops",
		"cluster": "dev",
		"instance": "relay-1"
	}`, 200)
	if strings.Contains(string(bindRaw), canarySecret) {
		t.Fatalf("canary secret leaked in bind_credential response")
	}
	var bindResp struct {
		Bound         int    `json:"bound"`
		CredentialID  string `json:"credential_id"`
		ActiveVersion bool   `json:"active_version"`
		GrantReady    bool   `json:"grant_ready"`
	}
	if err := json.Unmarshal(bindRaw, &bindResp); err != nil {
		t.Fatalf("decode bindResp: %v", err)
	}
	if bindResp.Bound != 2 || bindResp.CredentialID != sshCred.ID || !bindResp.ActiveVersion || !bindResp.GrantReady {
		t.Fatalf("unexpected bindResp = %+v", bindResp)
	}

	// GET /v1/assets/machines?credential_id=<id> returns exactly the 2 bound hosts with metadata only.
	filteredRaw := f.http(t, f.admin, "GET", "/v1/assets/machines?credential_id="+sshCred.ID, "", 200)
	if strings.Contains(string(filteredRaw), canarySecret) {
		t.Fatalf("canary secret leaked in GET /v1/assets/machines")
	}
	var listResp struct {
		Machines []inventoryMachine `json:"machines"`
	}
	if err := json.Unmarshal(filteredRaw, &listResp); err != nil {
		t.Fatalf("decode filtered machines: %v", err)
	}
	if len(listResp.Machines) != 2 {
		t.Fatalf("filtered machines = %d, want 2", len(listResp.Machines))
	}
	for _, m := range listResp.Machines {
		if m.SSHCredential == nil || m.SSHCredential.CredentialID != sshCred.ID || m.SSHCredential.SSHPort != 2222 || m.SSHCredential.Username != "ops" {
			t.Fatalf("machine %s ssh_credential = %+v", m.AssetID, m.SSHCredential)
		}
		if m.Cluster != "dev" || m.Instance != "relay-1" {
			t.Fatalf("machine %s target = %s/%s, want dev/relay-1", m.AssetID, m.Cluster, m.Instance)
		}
	}

	// Tenant isolation: tenantAllowed (granted dev/relay-1) sees both; tenantOther sees 0.
	var allowedResp, otherResp struct {
		Machines []inventoryMachine `json:"machines"`
	}
	if err := json.Unmarshal(f.http(t, tenantAllowed, "GET", "/v1/assets/machines", "", 200), &allowedResp); err != nil {
		t.Fatalf("decode allowed machines: %v", err)
	}
	if len(allowedResp.Machines) != 2 || allowedResp.Machines[0].SSHCredential == nil {
		t.Fatalf("tenantAllowed machines = %+v, want 2 with ssh_credential metadata", allowedResp.Machines)
	}
	if err := json.Unmarshal(f.http(t, tenantOther, "GET", "/v1/assets/machines", "", 200), &otherResp); err != nil {
		t.Fatalf("decode other machines: %v", err)
	}
	if len(otherResp.Machines) != 0 {
		t.Fatalf("tenantOther machines = %d, want 0", len(otherResp.Machines))
	}

	// Managed SSH resolution checks: tenantAllowed resolves host-1 -> sshCred.ID/2222/ops; tenantOther denied.
	resolved, err := f.store.resolveMachineManagedSSHCredential(allowedAuth, "host-1")
	if err != nil || resolved == nil || resolved.CredentialID != sshCred.ID || resolved.SSHPort != 2222 || resolved.Username != "ops" || resolved.Address != "192.0.2.11" {
		t.Fatalf("resolveMachineManagedSSHCredential(allowed) = %+v, err=%v", resolved, err)
	}
	if _, err := f.store.resolveMachineManagedSSHCredential(otherAuth, "host-1"); err == nil {
		t.Fatalf("tenantOther must not resolve host-1 managed SSH credential")
	}

	// verify_ssh reports structured per-host failures cleanly (offline relay, missing address, missing machine) with zero secret leakage.
	verifyRaw := f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "verify_ssh",
		"asset_ids": ["host-1", "host-no-addr", "missing-host"]
	}`, 200)
	if strings.Contains(string(verifyRaw), canarySecret) {
		t.Fatalf("canary secret leaked in verify_ssh response")
	}
	var verifyResp struct {
		Total   int                      `json:"total"`
		OK      int                      `json:"ok"`
		Failed  int                      `json:"failed"`
		Results []machineSSHVerifyResult `json:"results"`
	}
	if err := json.Unmarshal(verifyRaw, &verifyResp); err != nil {
		t.Fatalf("decode verifyResp: %v", err)
	}
	if verifyResp.Total != 3 || verifyResp.OK != 0 || verifyResp.Failed != 3 {
		t.Fatalf("unexpected verifyResp counts: %+v", verifyResp)
	}
	if verifyResp.Results[0].ErrorCode != "target_offline" || verifyResp.Results[1].ErrorCode != "machine_address_missing" || verifyResp.Results[2].ErrorCode != "machine_not_found" {
		t.Fatalf("unexpected verifyResp error codes: %+v", verifyResp.Results)
	}

	// Unbind host-2 explicitly; host-1 stays bound.
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "unbind_credential",
		"asset_ids": ["host-2"]
	}`, 200)
	var afterUnbind struct {
		Machines []inventoryMachine `json:"machines"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/assets/machines?credential_id="+sshCred.ID, "", 200), &afterUnbind); err != nil {
		t.Fatalf("decode afterUnbind: %v", err)
	}
	if len(afterUnbind.Machines) != 1 || afterUnbind.Machines[0].AssetID != "host-1" {
		t.Fatalf("afterUnbind = %+v, want only host-1", afterUnbind.Machines)
	}

	// Revoking the credential cleans up remaining inventory_machine_credentials bindings and blocks re-binding.
	if err := f.store.RevokeCredential(sshCred.ID, adminAuth.UserID); err != nil {
		t.Fatalf("RevokeCredential: %v", err)
	}
	var afterRevoke struct {
		Machines []inventoryMachine `json:"machines"`
	}
	if err := json.Unmarshal(f.http(t, f.admin, "GET", "/v1/assets/machines?credential_id="+sshCred.ID, "", 200), &afterRevoke); err != nil {
		t.Fatalf("decode afterRevoke: %v", err)
	}
	if len(afterRevoke.Machines) != 0 {
		t.Fatalf("expected 0 machine bindings after credential revocation, got %+v", afterRevoke.Machines)
	}
	f.http(t, f.admin, "POST", "/v1/assets/machines", `{
		"action": "bind_credential",
		"asset_ids": ["host-1"],
		"credential_id": "`+sshCred.ID+`"
	}`, 409)

	// Audit log must record bind/unbind/verify actions and NEVER contain the canary password.
	canaryRegex := bson.Regex{Pattern: regexp.QuoteMeta(canarySecret)}
	leakCount, err := f.store.Collection("audit_events").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "audit.command_summary", Value: canaryRegex}},
			bson.D{{Key: "audit.tail", Value: canaryRegex}},
		}},
	})
	if err != nil || leakCount != 0 {
		t.Fatalf("audit leak check failed: count=%d err=%v", leakCount, err)
	}
}

func TestMachineCredentialBridgeLiveVerifySSH(t *testing.T) {
	f, adminID, _ := setupSSHConvergedFixture(t)
	adminTok, err := f.store.CreateToken(CreateTokenRequest{Kind: "user", UserID: adminID, Name: "admin-verify-ssh"})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	adminToken := adminTok.Plaintext
	canaryPass := "synth-ssh-canary-aaaa"

	sshPort := startPasswordTestSSHServer(t, "root", canaryPass, false, func(ch ssh.Channel, command string) {
		_, _ = io.WriteString(ch, "demo-linux-01\nLinux 5.15.0\n")
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	})

	httpCall := func(method, path, body string, wantStatus int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, f.server.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+adminToken)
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

	// Register 6 inventory machines sharing the same managed credential to exercise
	// full concurrent verify_ssh worker fan-out without materialization intent races.
	assetIDs := make([]string, 0, 6)
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("live-ssh-host-%d", i)
		assetIDs = append(assetIDs, id)
		httpCall("POST", "/v1/assets/machines", fmt.Sprintf(`{
			"action": "create",
			"machine": {
				"asset_id": %q,
				"name": "Live SSH Host %d",
				"kind": "vm",
				"address": "127.0.0.1"
			}
		}`, id, i), 200)
	}

	cred, err := f.store.CreateCredential(CredentialCreateRequest{
		Name:      "live-ssh-cred",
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

	// Batch-bind all 6 machines to the same managed credential + relay target dev/local + test SSH port.
	assetIDsJSON, _ := json.Marshal(assetIDs)
	bindBody := fmt.Sprintf(`{
		"action": "bind_credential",
		"asset_ids": %s,
		"credential_id": %q,
		"cluster": "dev",
		"instance": "local",
		"ssh_port": %d
	}`, string(assetIDsJSON), cred.ID, sshPort)
	httpCall("POST", "/v1/assets/machines", bindBody, 200)

	// Concurrent verify_ssh across all 6 machines must succeed 6/6 with isolated RuntimeEnvOnly
	// context keys, return hostname + OS, clean up materialization records, and never leak the canary.
	raw := httpCall("POST", "/v1/assets/machines", fmt.Sprintf(`{
		"action": "verify_ssh",
		"asset_ids": %s
	}`, string(assetIDsJSON)), 200)
	if strings.Contains(string(raw), canaryPass) {
		t.Fatalf("canary password leaked in verify_ssh response: %s", string(raw))
	}
	var verifyResp struct {
		Total   int                      `json:"total"`
		OK      int                      `json:"ok"`
		Failed  int                      `json:"failed"`
		Results []machineSSHVerifyResult `json:"results"`
	}
	if err := json.Unmarshal(raw, &verifyResp); err != nil {
		t.Fatalf("decode verifyResp: %v", err)
	}
	if verifyResp.Total != 6 || verifyResp.OK != 6 || verifyResp.Failed != 0 || len(verifyResp.Results) != 6 {
		t.Fatalf("expected 6/6 ok verify_ssh results, got %+v", verifyResp)
	}
	for _, r := range verifyResp.Results {
		if r.Status != "ok" || r.Hostname != "demo-linux-01" || r.OS != "Linux 5.15.0" {
			t.Fatalf("unexpected verify_ssh result: %+v", r)
		}
	}
	uncleaned, err := f.store.Collection("credentials").CountDocuments(context.Background(), bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.credential_id", Value: cred.ID},
		{Key: "status", Value: bson.D{{Key: "$ne", Value: "cleaned"}}},
	})
	if err != nil || uncleaned != 0 {
		t.Fatalf("expected 0 uncleaned runtime-env materializations, got %d (err=%v)", uncleaned, err)
	}
}
