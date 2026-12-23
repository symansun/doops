package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateYAMLFullTopologicalApplyExportAndDiffRoundTrip(t *testing.T) {
	// In-memory mock Gateway covering all 5 control-plane domains.
	creds := map[string]credentialResource{
		"cred_existing_fw": {ID: "cred_existing_fw", Name: "sec-fw", Scope: "platform", Type: "opaque", State: "active"},
	}
	credGrants := map[string][]credentialGrant{
		"cred_existing_fw": {{
			ID:           "grant_fw_1",
			CredentialID: "cred_existing_fw",
			State:        "active",
			Scope: credentialGrantScope{
				Cluster:      "ops",
				Instance:     "admin",
				Namespace:    "doops",
				Use:          "opaqueSecret",
				RequiredKeys: []string{"host", "password", "username"},
			},
		}},
	}
	credVersions := map[string][]credentialVersion{
		"cred_existing_fw": {{ID: "ver_fw_1", CredentialID: "cred_existing_fw", State: "active"}},
	}
	machines := map[string]cliMachineDetail{}
	systems := map[string]cliBusinessSystem{}
	catalog := map[string][]cliCatalogRow{}
	schedules := []cliMonitorSchedule{}
	nextCredSeq := 1
	nextCatSeq := 1
	var mutationOrder []string

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/credentials" && r.Method == http.MethodGet:
			list := make([]credentialResource, 0, len(creds))
			for _, c := range creds {
				list = append(list, c)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"view": "managed", "credentials": list})

		case r.URL.Path == "/v1/credentials" && r.Method == http.MethodPost:
			var req struct {
				Name  string `json:"name"`
				Scope string `json:"scope"`
				Type  string `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			id := fmt.Sprintf("cred_new_%d", nextCredSeq)
			nextCredSeq++
			c := credentialResource{ID: id, Name: req.Name, Scope: req.Scope, Type: req.Type, State: "active"}
			creds[id] = c
			mutationOrder = append(mutationOrder, "credential.create:"+req.Name)
			_ = json.NewEncoder(w).Encode(c)

		case strings.HasPrefix(r.URL.Path, "/v1/credentials/") && strings.HasSuffix(r.URL.Path, "/grants"):
			cid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/credentials/"), "/grants")
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"grants": credGrants[cid]})
				return
			}
			var body struct {
				Scope credentialGrantScope `json:"scope"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			g := credentialGrant{ID: fmt.Sprintf("grant_%d", len(credGrants[cid])+1), CredentialID: cid, State: "active", Scope: body.Scope}
			credGrants[cid] = append(credGrants[cid], g)
			mutationOrder = append(mutationOrder, "credential.grant:"+creds[cid].Name)
			_ = json.NewEncoder(w).Encode(g)

		case strings.HasPrefix(r.URL.Path, "/v1/credentials/") && strings.HasSuffix(r.URL.Path, "/versions"):
			cid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/credentials/"), "/versions")
			_ = json.NewEncoder(w).Encode(map[string]any{"versions": credVersions[cid]})

		case r.URL.Path == "/v1/assets/machines" && r.Method == http.MethodGet:
			list := make([]cliMachineDetail, 0, len(machines))
			for _, m := range machines {
				list = append(list, m)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"machines": list})

		case r.URL.Path == "/v1/assets/machines" && r.Method == http.MethodPost:
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req["action"] {
			case "create":
				rawM, _ := json.Marshal(req["machine"])
				var m cliMachineDetail
				_ = json.Unmarshal(rawM, &m)
				m.Revision = 1
				machines[m.AssetID] = m
				mutationOrder = append(mutationOrder, "machine.create:"+m.AssetID)
				_ = json.NewEncoder(w).Encode(map[string]any{"machine": m})
			case "update":
				rawM, _ := json.Marshal(req["machine"])
				var m cliMachineDetail
				_ = json.Unmarshal(rawM, &m)
				prev := machines[m.AssetID]
				m.Revision = prev.Revision + 1
				m.SSHCredential = prev.SSHCredential
				machines[m.AssetID] = m
				mutationOrder = append(mutationOrder, "machine.update:"+m.AssetID)
				_ = json.NewEncoder(w).Encode(map[string]any{"machine": m})
			case "bind_credential":
				ids := req["asset_ids"].([]any)
				aid := ids[0].(string)
				cid := req["credential_id"].(string)
				m := machines[aid]
				m.SSHCredential = &struct {
					CredentialID   string `json:"credential_id,omitempty"`
					CredentialName string `json:"credential_name,omitempty"`
					Username       string `json:"username,omitempty"`
					SSHPort        int    `json:"ssh_port,omitempty"`
					Cluster        string `json:"cluster,omitempty"`
					Instance       string `json:"instance,omitempty"`
				}{
					CredentialID:   cid,
					CredentialName: creds[cid].Name,
					Username:       fmt.Sprint(req["username"]),
					SSHPort:        int(req["ssh_port"].(float64)),
					Cluster:        fmt.Sprint(req["cluster"]),
					Instance:       fmt.Sprint(req["instance"]),
				}
				machines[aid] = m
				mutationOrder = append(mutationOrder, "machine.bind:"+aid+":"+creds[cid].Name)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			}

		case r.URL.Path == "/v1/assets/systems" && r.Method == http.MethodGet:
			list := make([]cliBusinessSystem, 0, len(systems))
			for _, s := range systems {
				list = append(list, s)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"systems": list})

		case r.URL.Path == "/v1/assets/systems" && r.Method == http.MethodPost:
			var req cliBusinessInventoryPost
			_ = json.NewDecoder(r.Body).Decode(&req)
			active := true
			if req.System.Active != nil {
				active = *req.System.Active
			}
			rev := int64(1)
			if prev, ok := systems[req.System.AssetID]; ok {
				rev = prev.Revision + 1
			}
			systems[req.System.AssetID] = cliBusinessSystem{
				AssetID:  req.System.AssetID,
				Name:     req.System.Name,
				Owner:    req.System.Owner,
				Active:   active,
				Revision: rev,
				Websites: req.System.Websites,
			}
			mutationOrder = append(mutationOrder, "system."+req.Action+":"+req.System.AssetID)
			_ = json.NewEncoder(w).Encode(map[string]any{"system": systems[req.System.AssetID]})

		case r.URL.Path == "/v1/plugins" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plugins": []map[string]any{{
					"skill_slug": "data-security-platform",
					"manifest": map[string]any{
						"catalog_schemas": []map[string]any{{"key": "dsc_nodes"}},
					},
				}},
			})

		case r.URL.Path == "/v1/assets/catalog" && r.Method == http.MethodGet:
			kind := r.URL.Query().Get("kind")
			rows := catalog[kind]
			if rows == nil {
				rows = []cliCatalogRow{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"records": rows})

		case r.URL.Path == "/v1/assets/catalog" && r.Method == http.MethodPost:
			var req cliCatalogMutation
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Op == "create" {
				req.ID = fmt.Sprintf("cat_%d", nextCatSeq)
				nextCatSeq++
				req.Revision = 1
				catalog[req.Kind] = append(catalog[req.Kind], req.cliCatalogRow)
			} else {
				rows := catalog[req.Kind]
				for i := range rows {
					if rows[i].ID == req.ID {
						req.Revision = rows[i].Revision + 1
						rows[i] = req.cliCatalogRow
					}
				}
				catalog[req.Kind] = rows
			}
			mutationOrder = append(mutationOrder, "catalog."+req.Op+":"+req.Kind+":"+req.Name)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		case r.URL.Path == "/v1/monitor/schedules" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"schedules": schedules, "defaults": map[string]any{}})

		case r.URL.Path == "/v1/monitor/schedules" && r.Method == http.MethodPost:
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			raw, _ := json.Marshal(req)
			var s cliMonitorSchedule
			_ = json.Unmarshal(raw, &s)
			schedules = append(schedules, s)
			mutationOrder = append(mutationOrder, "schedule."+fmt.Sprint(req["action"])+":"+s.ID)
			_ = json.NewEncoder(w).Encode(map[string]any{"schedule": s})

		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	servers := setupSyntheticCLIAuth(t, gateway.URL, "synthetic-token")

	// Intentionally place MonitorSchedule BEFORE Machine BEFORE Credential in YAML to prove topological ordering!
	dir := t.TempDir()
	manifestFile := filepath.Join(dir, "state.yaml")
	manifestYAML := `apiVersion: doops.sh/v1alpha1
kind: MonitorSchedule
metadata:
  id: sched-fw-15m
  name: 出口防火墙定时巡检
spec:
  enabled: true
  interval: 15m
  scope:
    mode: targets
    targets:
      - ops/admin
  skills:
    - sec-firewall-check
  inputs:
    FW_CREDENTIAL: sec-fw
---
apiVersion: doops.sh/v1alpha1
kind: Machine
metadata:
  id: host-198-51-100-5
  name: 数据安全平台-DSC
spec:
  kind: physical
  address: 198.51.100.5
  cpu_count: 64
  tags:
    - active
    - dsc
  ssh:
    credential: sec-dsc-ssh-root
    target: ops/admin
    username: root
    port: 22
---
apiVersion: doops.sh/v1alpha1
kind: BusinessSystem
metadata:
  id: site-db.example.edu
  name: 数据安全一体化平台
spec:
  owner: 信息中心
  active: true
  websites:
    - name: 数据安全一体化平台
      url: https://db.example.edu/
      target: ops/admin
      tags:
        - 安全平台
---
apiVersion: doops.sh/v1alpha1
kind: CatalogAsset
metadata:
  name: dsc-node-01
spec:
  kind: plugin:data-security-platform:dsc_nodes
  environment: prod
  target: ops/admin
  details:
    host: 198.51.100.5
    role: dsc
---
apiVersion: doops.sh/v1alpha1
kind: Credential
metadata:
  name: sec-dsc-ssh-root
spec:
  scope: platform
  type: opaque
  grants:
    - target: ops/admin
      namespace: doops
      use: opaqueSecret
      required_keys:
        - username
        - password
---
apiVersion: doops.sh/v1alpha1
kind: Credential
metadata:
  name: sec-fw
spec:
  scope: platform
  type: opaque
  grants:
    - target: ops/admin
      namespace: doops
      use: opaqueSecret
      required_keys:
        - host
        - username
        - password
`
	if err := os.WriteFile(manifestFile, []byte(manifestYAML), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	// 1. doops diff (zero writes) succeeds even though Machine references edge-a-dsc-ssh-root created in same batch!
	var out bytes.Buffer
	if err := runStateApplyCommand([]string{"--target", "cluster-a-node1", "-f", manifestFile}, servers, nil, &out, true); err != nil {
		t.Fatalf("diff failed: %v", err)
	}
	if len(mutationOrder) != 0 {
		t.Fatalf("diff must not mutate Gateway, got %v", mutationOrder)
	}
	if !strings.Contains(out.String(), `"create": 5`) || !strings.Contains(out.String(), `"unchanged": 1`) {
		t.Fatalf("unexpected diff output:\n%s", out.String())
	}

	// 2. doops apply executes in strict topological order: Credential -> Machine (+bind) -> BusinessSystem -> CatalogAsset -> MonitorSchedule!
	out.Reset()
	if err := runStateApplyCommand([]string{"--target", "cluster-a-node1", "-f", manifestFile}, servers, nil, &out, false); err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	wantOrder := []string{
		"credential.create:sec-dsc-ssh-root",
		"credential.grant:sec-dsc-ssh-root",
		"machine.create:host-198-51-100-5",
		"machine.bind:host-198-51-100-5:sec-dsc-ssh-root",
		"system.create:site-db.example.edu",
		"catalog.create:plugin:data-security-platform:dsc_nodes:dsc-node-01",
		"schedule.create:sched-fw-15m",
	}
	if strings.Join(mutationOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("mutation order mismatch:\ngot:  %v\nwant: %v", mutationOrder, wantOrder)
	}
	if !strings.Contains(out.String(), `"credentials_needing_payload"`) || !strings.Contains(out.String(), `credential configure --target cluster-a-node1 --id cred_new_1`) {
		t.Fatalf("expected needs_payload onboarding command for new credential:\n%s", out.String())
	}

	// 3. Re-running apply is 100% idempotent (0 mutations, 6/6 unchanged).
	mutationOrder = nil
	out.Reset()
	if err := runStateApplyCommand([]string{"--target", "cluster-a-node1", "-f", manifestFile}, servers, nil, &out, false); err != nil {
		t.Fatalf("second apply failed: %v", err)
	}
	if len(mutationOrder) != 0 {
		t.Fatalf("second apply must be no-op, got %v", mutationOrder)
	}
	if !strings.Contains(out.String(), `"unchanged": 6`) {
		t.Fatalf("expected 6 unchanged on second apply:\n%s", out.String())
	}

	// 4. Full export to --out-dir, verify 5 YAML files, then diff against exported dir -> 100% unchanged!
	exportDir := filepath.Join(t.TempDir(), "state")
	out.Reset()
	if err := runStateExportCommand([]string{"--target", "cluster-a-node1", "--out-dir", exportDir}, servers, nil, &out); err != nil {
		t.Fatalf("export --out-dir failed: %v", err)
	}
	for _, fn := range []string{"credentials.yaml", "machines.yaml", "systems.yaml", "catalog.yaml", "schedules.yaml"} {
		if _, err := os.Stat(filepath.Join(exportDir, fn)); err != nil {
			t.Fatalf("expected exported file %s: %v", fn, err)
		}
	}

	out.Reset()
	if err := runStateApplyCommand([]string{"--target", "cluster-a-node1", "-f", exportDir}, servers, nil, &out, true); err != nil {
		t.Fatalf("diff on exported dir failed: %v", err)
	}
	if !strings.Contains(out.String(), `"unchanged": 6`) || !strings.Contains(out.String(), `"create": 0`) || !strings.Contains(out.String(), `"update": 0`) {
		t.Fatalf("export -> diff round-trip must be 100%% unchanged:\n%s", out.String())
	}
}

func TestStateYAMLZeroPlaintextCredentialGuardrails(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "credential_rejects_inline_password_field",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: Credential\nmetadata:\n  name: bad-cred\nspec:\n  type: opaque\n  password: synthetic-forbidden\n",
			want: "secret payload fields are forbidden",
		},
		{
			name: "credential_rejects_inline_data_map",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: Credential\nmetadata:\n  name: bad-cred\nspec:\n  type: opaque\n  data:\n    password: synthetic-forbidden\n",
			want: "secret payload fields are forbidden",
		},
		{
			name: "credential_rejects_key_equals_value_in_required_keys",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: Credential\nmetadata:\n  name: bad-cred\nspec:\n  type: opaque\n  grants:\n    - target: ops/admin\n      namespace: doops\n      use: opaqueSecret\n      required_keys:\n        - password=synthetic-value\n",
			want: "key names only",
		},
		{
			name: "catalog_rejects_retired_website_kind",
			yaml: "apiVersion: doops.sh/v1alpha1\nkind: CatalogAsset\nmetadata:\n  name: old-site\nspec:\n  kind: website\n  details:\n    domain: example.edu\n",
			want: "catalog_website_retired",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "bad.yaml")
			if err := os.WriteFile(f, []byte(tc.yaml), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			_, err := loadStateManifestFiles([]string{f})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
