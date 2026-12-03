package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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
		Type:      CredentialTypeOpaque,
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
		Scope: CredentialGrantScope{
			Cluster:   "dev",
			Instance:  "relay-1",
			Namespace: "doops",
			Use:       CredentialUseOpaqueSecret,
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
		Use:          CredentialUseOpaqueSecret,
		Request: CredentialMaterializeRequest{
			Cluster:  "dev",
			Instance: "relay-1",
		},
		Evidence: CredentialMaterialization{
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
		Type:      CredentialTypeTLS,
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
	var leakCount int
	if err := f.store.readDB().QueryRow(`SELECT COUNT(1) FROM audit_events WHERE command_summary LIKE ? OR tail LIKE ?`, "%"+canarySecret+"%", "%"+canarySecret+"%").Scan(&leakCount); err != nil || leakCount != 0 {
		t.Fatalf("audit leak check failed: count=%d err=%v", leakCount, err)
	}
}
