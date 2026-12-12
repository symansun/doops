package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestResourceProjectionAcrossEngines(t *testing.T) {
	for _, engine := range []string{"SQLite", "MySQL"} {
		t.Run(engine, func(t *testing.T) {
			var store *GatewayStore
			if engine == "MySQL" {
				store = openGatewayMySQLResourceTestStore(t)
			} else {
				t.Setenv("DOOPS_GATEWAY_STORE", "sqlite")
				var err error
				store, err = OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
				if err != nil {
					t.Fatal(err)
				}
				for _, migration := range []string{"machine_inventory", "agent_resource_sync", "cluster_inventory", "machine_diagnostics", "business_inventory", "asset_catalog", "agent_asset_scope"} {
					ddl, err := os.ReadFile("../../../docs/migrations/" + migration + ".sql")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := store.db.Exec(string(ddl)); err != nil {
						t.Fatal(err)
					}
				}
			}
			defer store.Close()
			t.Run("ledger", func(t *testing.T) { checkResourceProjection(t, store) })
			t.Run("credential_names", func(t *testing.T) { checkProjectionCredentialNames(t, store) })
		})
	}
}

func checkResourceProjection(t *testing.T, store *GatewayStore) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	user, token := createCredentialHTTPUser(t, store, "projection-operator", true)
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	fingerprint := strings.Repeat("a", 64)
	exec(`INSERT INTO inventory_machines(asset_id,name,kind,address,cluster,instance) VALUES ('native','native host','vm','','ops','left'),('assigned','assigned VM','vm','','ops','right')`)
	exec(`INSERT INTO machine_diagnostic_bindings(asset_id,cluster,instance,host_sha256) VALUES ('native','ops','left',?)`, fingerprint)
	exec(`INSERT INTO inventory_agent_assets(cluster,instance,kind,asset_id) VALUES ('ops','left','machine','assigned')`)
	exec(`INSERT INTO inventory_business_systems(asset_id,name,owner,active,revision) VALUES ('orders','Orders','ops',1,1),('other','Other','ops',1,1)`)
	for _, ns := range []string{"a", "b"} {
		exec(`INSERT INTO inventory_business_deployments(asset_id,cluster,instance,namespace,application,database_name,verified_at,verified_by) VALUES ('orders','ops','left',?,'web','','now','operator')`, ns)
	}
	exec(`INSERT INTO inventory_business_deployments(asset_id,cluster,instance,namespace,application,database_name,verified_at,verified_by) VALUES ('other','ops','right','a','web','','now','operator')`)
	exec(`INSERT INTO cluster_inventory_sources(cluster,instance,asset_id,name,kube_system_uid,verified_at,verified_by,scope) VALUES ('ops','left','k8s','Kubernetes','uid-a','now','operator','list_namespaces')`)
	const canary = "RES01-CANARY-PRIVATE"
	webSite := inventoryBusinessWebsite{Name: "Label web-id", Environment: "test", Scheme: "https", Domain: "Portal.Example.Org", Path: "/", Cluster: "ops", Instance: "left"}
	diffSite := inventoryBusinessWebsite{Name: "Label new-site", Environment: "test", Scheme: "https", Domain: "different.example.org", Path: "/", Cluster: "ops", Instance: "left"}
	otherSite := inventoryBusinessWebsite{Name: "Other Portal", Environment: "test", Scheme: "http", Domain: "portal.example.org", Path: "/", Cluster: "ops", Instance: "right"}
	ordersWebsitesJSON := encodeBusinessWebsitesJSON([]inventoryBusinessWebsite{webSite, diffSite})
	otherWebsitesJSON := encodeBusinessWebsitesJSON([]inventoryBusinessWebsite{otherSite})
	exec(`UPDATE inventory_business_systems SET websites_json=? WHERE asset_id='orders'`, ordersWebsitesJSON)
	exec(`UPDATE inventory_business_systems SET websites_json=? WHERE asset_id='other'`, otherWebsitesJSON)
	webSiteRef := "site/" + businessSiteManifestID("orders", webSite)
	diffSiteRef := "site/" + businessSiteManifestID("orders", diffSite)
	otherSiteRef := "site/" + businessSiteManifestID("other", otherSite)
	catalog := func(instance, id, kind, details string) {
		exec(`INSERT INTO inventory_resource_catalog(id,kind,cluster,instance,created_by,name,environment,details,identity_key,revision) VALUES (?,?,'ops',?,?,?,'test',?,?,1)`, id, kind, instance, user.ID, "Label "+id, details, id)
	}
	catalog("left", "db-id", "database", `{"engine":"PostgreSQL","host":"pg.team.svc.cluster.local","port":"5432","database":"orders","extra":"RES01-CANARY-PRIVATE"}`)
	catalog("left", "db-wrong-port", "database", `{"engine":"PostgreSQL","host":"pg.team.svc","port":"5433","database":"orders"}`)
	exec(`INSERT INTO credentials(id,name,scope,owner_id,type,state,created_by,created_at,updated_at,revoked_at) VALUES ('opaque-private-id','ops-db','personal',?,'opaque','active',?,'now','now','')`, user.ID, user.ID)
	grant := func(id, instance, use, namespace, state string) {
		scope, _ := json.Marshal(map[string]string{"cluster": "ops", "instance": instance, "use": use, "namespace": namespace, "note": canary})
		exec(`INSERT INTO credential_grants(id,credential_id,grantee_id,scope_json,state,created_by,created_at,revoked_at) VALUES (?,'opaque-private-id',?,?,?,?, 'now','')`, id, user.ID, string(scope), state, user.ID)
	}
	exec(`INSERT INTO credential_versions(id,credential_id,payload_ciphertext,payload_digest,state,created_by,created_at,promoted_at,revoked_at) VALUES ('v1','opaque-private-id',?,'digest','active',?,'now','now','')`, canary, user.ID)
	grant("z", "left", "opaqueSecret", "b", "active")
	grant("a", "left", "database", "a", "active")
	grant("c", "left", "database", "c", "active")
	grant("d", "right", "opaqueSecret", "d", "active")
	grant("r", "right", "database", "a", "revoked")

	ctx := context.Background()
	agent := &GatewayAgent{Cluster: "ops", Instance: "left", Generation: 1, ConnectedAt: time.Now().UTC()}
	available := true
	for _, instance := range []string{"left", "right"} {
		if err := store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: instance, Generation: 1, ConnectedAt: agent.ConnectedAt, Mode: "linux", KubernetesAvailable: &available}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(snapshot agentResourceSnapshot) targetManifest {
		t.Helper()
		snapshot.canonicalize()
		m, err := store.reconcileAgentResources(ctx, agent, &snapshot, agentResourceDigest(snapshot))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(m)
		for _, private := range []string{canary, "opaque-private-id", "second-private-id", "pg.team.svc", "other-site"} {
			if strings.Contains(string(b), private) {
				t.Errorf("unexpected %q in target manifest", private)
			}
		}
		return m.Manifest
	}
	byRef := func(m targetManifest) map[string]targetManifestResource {
		t.Helper()
		out := map[string]targetManifestResource{}
		for _, r := range m.Resources {
			if _, dup := out[r.Ref]; dup {
				t.Errorf("duplicate reference %s", r.Ref)
			}
			if !validManifestRef(r.Ref) {
				t.Errorf("unusable manifest reference %s", r.Ref)
			}
			out[r.Ref] = r
		}
		return out
	}
	checkState := func(rows map[string]targetManifestResource, ref, want string) {
		t.Helper()
		if got := rows[ref].State; got != want {
			t.Errorf("%s = %q, want %q", ref, got, want)
		}
	}
	snapshot := agentResourceSnapshot{Mode: "linux", KubernetesAvailable: true, Complete: []string{"machine", "cluster", "database"}, Resources: []agentResourceObservation{
		{Kind: "machine", Key: "host", Name: "host", Identity: fingerprint},
		{Kind: "cluster", Key: "current", Name: "current", Identity: "uid-a"},
		{Kind: "database", Key: "team/pg/postgres", Name: "pg", Identity: databaseObservationIdentity("postgres", "pg.team.svc", "5432", "orders")},
		{Kind: "database", Key: "team/candidate/mysql", Name: "candidate"},
	}}
	// DoWeb's site-list supplies a site ID and domain, independently of a catalog ID.
	dir := t.TempDir()
	script := filepath.Join(dir, "site-list")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat <<'JSON'\n{\"sites\":[{\"site_id\":\"portal-release\",\"domain\":\"portal.example.org\",\"extra\":\"RES01-CANARY-PRIVATE\"},{\"site_id\":\"new-site\",\"domain\":\"new.example.org\"}]}\nJSON\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOWEB_NODE", "/bin/sh")
	t.Setenv("DOWEB_SCRIPT", script)
	sites, _ := probeAgentSites(ctx)
	if len(sites) != 2 {
		t.Fatalf("site-list observations = %v", sites)
	}
	snapshot.Resources = append(snapshot.Resources, sites...)
	first := publish(snapshot)
	rows := byRef(first)
	for ref, want := range map[string]string{"machine/native": "verified", "machine/assigned": "unverified", "system/orders": "unverified", "system/other": "", "credential/ops-db": "unverified", webSiteRef: "verified", "database/db-id": "verified", "database/db-wrong-port": "unverified", "cluster/k8s": "verified"} {
		checkState(rows, ref, want)
	}
	checkState(rows, diffSiteRef, "unverified")
	if got := rows["credential/ops-db"].Uses; !slices.Equal(got, []string{"database", "opaqueSecret"}) {
		t.Errorf("uses = %q", got)
	}
	if first.Counts["site"] != 3 || first.Counts["database"] != 3 {
		t.Errorf("unexpected counts after association: %v", first.Counts)
	}
	for _, r := range rows {
		if r.State == "discovered" && (r.Kind == "site" || r.Kind == "database") && (r.CanRegister || r.Reason == "") {
			t.Errorf("missing manual registration boundary: %+v", r)
		}
	}
	// A metadata-only observation cannot create a URL or a database connection.
	for _, r := range rows {
		if r.State != "discovered" || (r.Kind != "site" && r.Kind != "database") {
			continue
		}
		reply := credentialHTTPRequest(t, mux, token, "POST", "/v1/assets/target-manifest", map[string]string{"action": "register", "cluster": "ops", "instance": "left", "ref": r.Ref})
		if reply.Code != 409 || !strings.Contains(reply.Body.String(), "resource_requires_inventory_fields") || !strings.Contains(reply.Body.String(), r.Reason) {
			t.Errorf("register %s: %d %s", r.Ref, reply.Code, reply.Body.String())
		}
	}
	if next := publish(snapshot); next.Revision != first.Revision {
		t.Errorf("identical report advanced revision %d to %d", first.Revision, next.Revision)
	}
	right, err := store.readTargetManifest(ctx, "ops", "right")
	if err != nil {
		t.Fatal(err)
	}
	other := byRef(right.Manifest)
	checkState(other, "system/orders", "")
	checkState(other, "system/other", "unverified")
	checkState(other, otherSiteRef, "unverified")
	if uses := other["credential/ops-db"].Uses; !slices.Equal(uses, []string{"opaqueSecret"}) {
		t.Errorf("right target uses = %v", uses)
	}
	// Verify retired catalog website endpoint fails closed, while system websites + database catalog succeed.
	if retiredReply := credentialHTTPRequest(t, mux, token, "POST", "/v1/assets/catalog", map[string]any{"op": "create", "kind": "website", "cluster": "ops", "instance": "left", "name": "Retired", "details": map[string]string{"scheme": "https", "domain": "new.example.org", "path": "/"}}); retiredReply.Code != 400 || !strings.Contains(retiredReply.Body.String(), "catalog_website_retired") {
		t.Fatalf("expected 400 catalog_website_retired, got %d %s", retiredReply.Code, retiredReply.Body.String())
	}
	newSite := inventoryBusinessWebsite{Name: "Manual entry", Environment: "test", Scheme: "https", Domain: "new.example.org", Path: "/", Cluster: "ops", Instance: "left"}
	sysReply := credentialHTTPRequest(t, mux, token, "POST", "/v1/assets/systems", map[string]any{
		"action":            "update",
		"expected_revision": 1,
		"system": map[string]any{
			"asset_id": "orders",
			"name":     "Orders",
			"owner":    "ops",
			"active":   true,
			"deployments": []map[string]string{
				{"cluster": "ops", "instance": "left", "namespace": "a", "application": "web"},
				{"cluster": "ops", "instance": "left", "namespace": "b", "application": "web"},
			},
			"websites": []inventoryBusinessWebsite{webSite, diffSite, newSite},
		},
	})
	if sysReply.Code != 200 {
		t.Fatalf("manual business system website registration: %d %s", sysReply.Code, sysReply.Body.String())
	}
	checkState(byRef(publish(snapshot)), "site/"+businessSiteManifestID("orders", newSite), "verified")
	dbReq := map[string]any{"op": "create", "kind": "database", "cluster": "ops", "instance": "left", "name": "Manual entry", "details": map[string]string{}}
	if reply := credentialHTTPRequest(t, mux, token, "POST", "/v1/assets/catalog", dbReq); reply.Code != 400 {
		t.Fatalf("incomplete database catalog request: %d %s", reply.Code, reply.Body.String())
	}
	dbReq["details"] = map[string]string{"engine": "MySQL", "host": "candidate.team.svc", "port": "3306", "database": "orders"}
	reply := credentialHTTPRequest(t, mux, token, "POST", "/v1/assets/catalog", dbReq)
	var record struct {
		ID string `json:"id"`
	}
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &record) != nil || record.ID == "" {
		t.Fatalf("manual database registration: %d %s", reply.Code, reply.Body.String())
	}
	checkState(byRef(publish(snapshot)), "database/"+record.ID, "unverified")
	// Distinct credentials may share a legal name across owners. Never combine their permissions.
	otherOwner, err := store.CreateUser("projection-owner")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO credentials(id,name,scope,owner_id,type,state,created_by,created_at,updated_at,revoked_at) VALUES ('second-private-id','ops-db','personal',?,'opaque','active',?,'now','now','')`, otherOwner.ID, otherOwner.ID)
	exec(`INSERT INTO credential_grants(id,credential_id,grantee_id,scope_json,state,created_by,created_at,revoked_at) VALUES ('collision','second-private-id',?,'{"cluster":"ops","instance":"left","use":"database"}','active',?,'now','')`, user.ID, otherOwner.ID)
	collision := byRef(publish(snapshot))["credential/ops-db"]
	if collision.State != "conflict" || collision.Reason == "" || len(collision.Uses) != 0 || collision.CredentialType != "" {
		t.Fatalf("ambiguous credential = %+v", collision)
	}
	exec(`UPDATE credential_grants SET state='revoked' WHERE id='collision'`)
	if uses := byRef(publish(snapshot))["credential/ops-db"].Uses; !slices.Equal(uses, []string{"database", "opaqueSecret"}) {
		t.Errorf("after revoke: uses = %q", uses)
	}
	// Same DoWeb domain with two website routes cannot distinguish their registrations.
	pathSite := inventoryBusinessWebsite{Name: "Label web-path", Environment: "test", Scheme: "https", Domain: "portal.example.org", Path: "/app", Cluster: "ops", Instance: "left"}
	ambiguousJSON := encodeBusinessWebsitesJSON([]inventoryBusinessWebsite{webSite, diffSite, newSite, pathSite})
	exec(`UPDATE inventory_business_systems SET websites_json=? WHERE asset_id='orders'`, ambiguousJSON)
	ambiguous := byRef(publish(snapshot))
	checkState(ambiguous, webSiteRef, "unverified")
	checkState(ambiguous, "site/"+businessSiteManifestID("orders", pathSite), "unverified")
	// An unreachable or unauthenticated API cannot advance a previously verified UID's misses.
	stubKubernetesProbe(t, false)
	unavailable := collectAgentResourceSnapshot(ctx)
	for range 3 {
		checkState(byRef(publish(unavailable)), "cluster/k8s", "verified")
	}
	var misses int
	if err := store.db.QueryRow(`SELECT misses FROM agent_observations WHERE cluster='ops' AND instance='left' AND kind='cluster'`).Scan(&misses); err != nil || misses != 0 {
		t.Fatalf("cluster misses after failed probes = %d, %v", misses, err)
	}
	// A working API with a different UID conflicts; only complete empty lists count towards loss.
	for i := range snapshot.Resources {
		if snapshot.Resources[i].Kind == "cluster" {
			snapshot.Resources[i].Identity = "uid-b"
		}
	}
	checkState(byRef(publish(snapshot)), "cluster/k8s", "conflict")
	missing := agentResourceSnapshot{Mode: "linux", KubernetesAvailable: true, Complete: []string{"database"}}
	for i := 1; i <= 3; i++ {
		want := "verified"
		if i == 3 {
			want = "lost"
		}
		checkState(byRef(publish(missing)), "database/db-id", want)
	}
	checkState(byRef(publish(snapshot)), "database/db-id", "verified")
	// A stored observation must satisfy the same metadata boundary as a fresh report.
	exec(`UPDATE agent_observations SET details=? WHERE cluster='ops' AND instance='left' AND kind='machine'`, `{"kind":"machine","key":"host","name":"token:RES01-CANARY-PRIVATE"}`)
	if _, err := store.readTargetManifest(ctx, "ops", "left"); err == nil || strings.Contains(err.Error(), canary) {
		t.Errorf("unsafe persisted observation: expected a metadata error, got %v", err)
	}
}

func TestResourceProjectionUnavailableCluster(t *testing.T) {
	stubKubernetesProbe(t, false)
	t.Setenv("PATH", t.TempDir())
	snapshot := collectAgentResourceSnapshot(context.Background())
	if !snapshot.valid() || slices.Contains(snapshot.Complete, "cluster") {
		t.Fatalf("unreachable API reported as a complete cluster observation: %v", snapshot.Complete)
	}
}

func TestResourceProjectionDatabaseProbeMetadata(t *testing.T) {
	dir := t.TempDir()
	objects := strings.ReplaceAll(databaseInventorySample, `"image":"postgres:16"`, `"image":"postgres:16","env":[{"name":"POSTGRES_DB","value":"orders"},{"name":"PRIVATE_SETTING","value":"RES01-PROBE-CANARY"}]`)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\ncat <<'JSON'\n{\"items\":"+objects+"}\nJSON\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	rows, complete := probeAgentDatabases(context.Background())
	if !complete || len(rows) != 1 || rows[0].Key != "qa/orders-postgres/postgres" || rows[0].Identity != databaseObservationIdentity("PostgreSQL", "orders.qa.svc.cluster.local", "15432", "orders") || rows[0].Identity == "" {
		t.Fatalf("database observations = %+v, complete = %v", rows, complete)
	}
	wire, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(wire), "PROBE-CANARY") || strings.Contains(string(wire), "orders.qa.svc") {
		t.Fatalf("probe metadata included private material, err = %v", err)
	}
}

func checkProjectionCredentialNames(t *testing.T, store *GatewayStore) {
	t.Helper()
	owner, token := createCredentialHTTPUser(t, store, "name-owner", true)
	other, err := store.CreateUser("name-other")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	available := false
	for _, inst := range []string{"primary", "other"} {
		if err := store.MarkAgentOnline(AgentStatus{Cluster: "names", Instance: inst, Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "linux", KubernetesAvailable: &available}); err != nil {
			t.Fatal(err)
		}
	}
	grantName := func(credentialID, actor, instance string) string {
		t.Helper()
		scope, _ := json.Marshal(map[string]string{"cluster": "names", "instance": instance, "use": "opaqueSecret"})
		id := randomHex(12)
		if _, err := store.db.Exec(`INSERT INTO credential_grants(id,credential_id,grantee_id,scope_json,state,created_by,created_at,revoked_at) VALUES (?,?,?,?,'active',?,'now','')`, id, credentialID, actor, string(scope), actor); err != nil {
			t.Fatal(err)
		}
		return id
	}
	create := func(name, actor string) string {
		t.Helper()
		credential, err := store.CreateCredential(CredentialCreateRequest{Name: name, CreatedBy: actor, OwnerID: actor, Scope: CredentialScopePersonal, Type: CredentialTypeOpaque})
		if err != nil {
			t.Fatalf("creating test credential: %v", err)
		}
		return credential.ID
	}
	read := func(instance string) map[string]targetManifestResource {
		t.Helper()
		reply := credentialHTTPRequest(t, mux, token, "GET", "/v1/assets/target-manifest?cluster=names&instance="+instance, nil)
		var status targetManifestStatus
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &status) != nil {
			t.Fatalf("GET manifest for %s: %d %s", instance, reply.Code, reply.Body.String())
		}
		resources := map[string]targetManifestResource{}
		for _, r := range status.Manifest.Resources {
			if _, exists := resources[r.Ref]; exists {
				t.Fatalf("duplicate ref %s", r.Ref)
			}
			resources[r.Ref] = r
		}
		return resources
	}
	names := []string{"ops db", "研发 数据库", "ops/db", "ops%2Fdb", "ops%20db", ".", "..", "night+ops@dc/100%~", "🗝️ (read-only)", strings.Repeat("库", 128), "Ops DB"}
	for _, name := range names {
		actor := owner.ID
		if name == "Ops DB" {
			actor = other.ID
		}
		grantName(create(name, actor), actor, "primary")
	}
	shared := create("研发 数据库", other.ID)
	grantName(shared, other.ID, "other")
	primary := read("primary")
	if len(primary) != len(names) {
		t.Errorf("projected %d credentials, expected %d", len(primary), len(names))
	}
	for _, name := range names {
		segment := url.PathEscape(name)
		if name == "." || name == ".." {
			segment = strings.Repeat("%2E", len(name))
		}
		ref := "credential/" + segment
		if name == "night+ops@dc/100%~" {
			ref = "credential/night%2Bops%40dc%2F100%25%7E"
		}
		r := primary[ref]
		if r.Name != name || r.State != "unverified" || !slices.Equal(r.Uses, []string{"opaqueSecret"}) || !validManifestRef(ref) {
			t.Errorf("missing or unusable credential ref %q", ref)
		}
	}
	for _, invalid := range []string{"ops db", ".", "bad%", "x%00", "ops%2fdb", "%41", "token%3Dprivate"} {
		if validManifestRef("credential/" + invalid) {
			t.Errorf("accepted noncanonical or unsafe credential segment %q", invalid)
		}
	}
	duplicate := grantName(shared, other.ID, "primary")
	ref := "credential/" + url.PathEscape("研发 数据库")
	if entry := read("primary")[ref]; entry.State != "conflict" || len(entry.Uses) != 0 {
		t.Errorf("same name did not conflict: %+v", entry)
	}
	if entry := read("other")[ref]; entry.State != "unverified" || len(entry.Uses) != 1 {
		t.Errorf("target-local conflict leaked: %+v", entry)
	}
	if _, err := store.db.Exec(`UPDATE credential_grants SET state='revoked' WHERE id=?`, duplicate); err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []string{"token=RES01-NAME-CANARY", "postgres://probe:RES01-NAME-CANARY@db.invalid/app", "reader\nRES01-NAME-CANARY", "user:RES01-NAME-CANARY@tcp(db.invalid:3306)/app"} {
		id := grantName(create(unsafe, owner.ID), owner.ID, "primary")
		reply := credentialHTTPRequest(t, mux, token, "GET", "/v1/assets/target-manifest?cluster=names&instance=primary", nil)
		if reply.Code != 503 || strings.Contains(reply.Body.String(), "RES01-NAME-CANARY") {
			t.Errorf("unsafe metadata disclosure or wrong HTTP status %d", reply.Code)
		}
		if len(read("other")) != 1 {
			t.Fatal("another target was affected by unsafe metadata")
		}
		if _, err := store.db.Exec(`UPDATE credential_grants SET state='revoked' WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
	}
	if len(read("primary")) != len(names) {
		t.Fatal("safe credentials did not recover after revocation")
	}
}

func TestResourceProjectionRepositoryAndAttributes(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_STORE", "sqlite")
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, migration := range []string{"machine_inventory", "agent_resource_sync", "cluster_inventory", "machine_diagnostics", "business_inventory", "asset_catalog", "agent_asset_scope"} {
		ddl, err := os.ReadFile("../../../docs/migrations/" + migration + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(string(ddl)); err != nil {
			t.Fatal(err)
		}
	}
	user, _ := createCredentialHTTPUser(t, store, "attr-operator", true)
	available := true
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "app-01", Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "kubernetes", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO inventory_machines(asset_id,name,kind,address,cluster,instance) VALUES ('m-app','App Node','vm','10.10.0.8','prod','app-01')`)
	exec(`INSERT INTO inventory_business_systems(asset_id,name,owner,active,revision) VALUES ('sys-edu','Edu Portal','alice',1,1)`)
	exec(`INSERT INTO inventory_business_deployments(asset_id,cluster,instance,namespace,application,database_name,verified_at,verified_by) VALUES ('sys-edu','prod','app-01','edu','web','edu_db','now','alice'),('sys-edu','other','node-2','secret-ns','secret-app','secret-db','now','alice')`)
	exec(`INSERT INTO inventory_resource_catalog(id,kind,cluster,instance,created_by,name,environment,details,identity_key,revision) VALUES
		('repo-1','repository','prod','app-01',?,'DoOps Repo','prod','{"provider":"CNB","url":"https://cnb.cool/l8ai/ai/doops.sh","default_branch":"main","credential_ref":"git-cnb","extra":"CANARY-NO-LEAK"}','repo-1',1),
		('img-1','image','prod','app-01',?,'DoOps Image','prod','{"registry":"docker.cnb.cool","repository":"l8ai/ai/doops.sh","version":"v0.3.88"}','img-1',1),
		('db-1','database','prod','app-01',?,'Orders DB','prod','{"engine":"PostgreSQL","host":"pg-private.internal","port":"5432","database":"orders"}','db-1',1),
		('plug-1','plugin:dodns:zone','prod','app-01',?,'Main Zone','prod','{"domain":"example.org","api_token":"CANARY-SECRET-KEY"}','plug-1',1)`,
		user.ID, user.ID, user.ID, user.ID)

	status, err := store.readTargetManifest(context.Background(), "prod", "app-01")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(status.Manifest)
	for _, forbidden := range []string{"CANARY-NO-LEAK", "CANARY-SECRET-KEY", "pg-private.internal", "secret-ns", "secret-app"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("manifest leaked forbidden value %q: %s", forbidden, string(raw))
		}
	}
	byRef := map[string]targetManifestResource{}
	for _, r := range status.Manifest.Resources {
		byRef[r.Ref] = r
	}
	repo := byRef["repository/repo-1"]
	if repo.Kind != "repository" || repo.Attributes["provider"] != "CNB" || repo.Attributes["url"] != "https://cnb.cool/l8ai/ai/doops.sh" || repo.Attributes["default_branch"] != "main" || repo.Attributes["credential_ref"] != "git-cnb" || repo.Attributes["environment"] != "prod" {
		t.Fatalf("unexpected repository manifest entry: %+v", repo)
	}
	img := byRef["image/img-1"]
	if img.Attributes["registry"] != "docker.cnb.cool" || img.Attributes["repository"] != "l8ai/ai/doops.sh" || img.Attributes["version"] != "v0.3.88" {
		t.Fatalf("unexpected image attributes: %+v", img)
	}
	db := byRef["database/db-1"]
	if db.Attributes["engine"] != "PostgreSQL" || db.Attributes["database"] != "orders" {
		t.Fatalf("unexpected database attributes: %+v", db)
	}
	if _, exists := db.Attributes["host"]; exists {
		t.Fatalf("database host key must be omitted from manifest: %+v", db.Attributes)
	}
	mach := byRef["machine/m-app"]
	if mach.Attributes["address"] != "10.10.0.8" {
		t.Fatalf("unexpected machine attributes: %+v", mach)
	}
	sys := byRef["system/sys-edu"]
	if sys.Attributes["owner"] != "alice" || sys.Attributes["deployments"] != "edu/web(db:edu_db)" {
		t.Fatalf("unexpected system attributes: %+v", sys)
	}
	plug := byRef["plugin:dodns:zone/plug-1"]
	if plug.Kind != "plugin:dodns:zone" || plug.Attributes["domain"] != "example.org" {
		t.Fatalf("unexpected plugin attributes: %+v", plug)
	}
	if _, exists := plug.Attributes["api_token"]; exists {
		t.Fatalf("plugin sensitive key must be omitted from manifest: %+v", plug.Attributes)
	}
	refs, err := executionResourceRefs(status.Manifest, json.RawMessage(`{"instruction":"clone https://cnb.cool/l8ai/ai/doops.sh"}`), "doops_agent_prompt", "")
	if err != nil || !slices.Contains(refs, "repository/repo-1") {
		t.Fatalf("executionResourceRefs missed repository URL match: refs=%v err=%v", refs, err)
	}
}

func TestMergeAgentResourcesPreservesDeclaredAttributesWhenObservedPresent(t *testing.T) {
	declaredAttrs := map[string]any{
		"environment": "prod",
		"domain":      "portal.example.org",
	}
	observedAttrs := map[string]any{
		"domain":      "portal.example.org",
		"status_code": "200",
	}
	declared := []declaredAgentResource{
		{
			key:      "site-1",
			identity: "portal.example.org",
			resource: targetManifestResource{
				Ref:        "site/site-1",
				Kind:       "site",
				Name:       "Portal",
				Attributes: declaredAttrs,
			},
		},
	}
	observed := []agentObservationRow{
		{
			seen: "2026-12-08T00:00:00Z",
			agentResourceObservation: agentResourceObservation{
				Kind:       "site",
				Key:        "site-1",
				Name:       "Portal",
				Identity:   "portal.example.org",
				Attributes: observedAttrs,
			},
		},
	}

	merged := mergeAgentResources("prod", declared, observed, 3)
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged resource, got %d", len(merged))
	}
	attrs := merged[0].Attributes
	if attrs["environment"] != "prod" || attrs["domain"] != "portal.example.org" || attrs["status_code"] != "200" {
		t.Fatalf("merged attributes lost declared or observed keys: %+v", attrs)
	}
	if _, exists := declaredAttrs["status_code"]; exists {
		t.Fatalf("mergeAgentResources mutated caller declaredAttrs map")
	}
	if _, exists := observedAttrs["environment"]; exists {
		t.Fatalf("mergeAgentResources mutated caller observedAttrs map")
	}
}

func TestEnrichDeclaredResourceAttributesHandlesNonStringCatalogAttributes(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_STORE", "sqlite")
	store, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, migration := range []string{"machine_inventory", "agent_resource_sync", "cluster_inventory", "machine_diagnostics", "business_inventory", "asset_catalog", "agent_asset_scope"} {
		ddl, err := os.ReadFile("../../../docs/migrations/" + migration + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.Exec(string(ddl)); err != nil {
			t.Fatal(err)
		}
	}
	user, _ := createCredentialHTTPUser(t, store, "nonstring-attr-operator", true)
	available := true
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "web-01", Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "linux", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	dynSite := inventoryBusinessWebsite{Name: "Portal", Environment: "prod", Scheme: "https", Domain: "portal.example.edu", Path: "/", Cluster: "prod", Instance: "web-01"}
	dynWebsitesJSON := encodeBusinessWebsitesJSON([]inventoryBusinessWebsite{dynSite})
	if _, err := store.db.Exec(
		`INSERT INTO inventory_business_systems(asset_id,name,owner,active,revision,websites_json) VALUES ('sys-dyn','Sys Dyn','ops',1,1,?)`,
		dynWebsitesJSON,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(
		`INSERT INTO inventory_resource_catalog(id,kind,cluster,instance,created_by,name,environment,details,identity_key,revision) VALUES
		('db-dyn','database','prod','web-01',?,'OrdersDB','prod','{"engine":"PostgreSQL","host":"pg-secret.internal","port":"5432","database":"orders","replicas":3,"ha":true}','db-dyn',1)`,
		user.ID,
	); err != nil {
		t.Fatal(err)
	}

	status, err := store.readTargetManifest(context.Background(), "prod", "web-01")
	if err != nil {
		t.Fatal(err)
	}
	byRef := map[string]targetManifestResource{}
	for _, r := range status.Manifest.Resources {
		byRef[r.Ref] = r
	}
	site := byRef["site/"+businessSiteManifestID("sys-dyn", dynSite)]
	if site.Attributes["scheme"] != "https" || site.Attributes["domain"] != "portal.example.edu" || site.Attributes["path"] != "/" || site.Attributes["environment"] != "prod" {
		t.Fatalf("site whitelisted string attributes missing: %+v", site)
	}
	db := byRef["database/db-dyn"]
	if db.Attributes["engine"] != "PostgreSQL" || db.Attributes["database"] != "orders" {
		t.Fatalf("database whitelisted string attributes lost when non-string attrs present: %+v", db)
	}
	for _, forbidden := range []string{"host", "port", "replicas", "ha"} {
		if _, exists := db.Attributes[forbidden]; exists {
			t.Fatalf("database RES-01 privacy boundary breached for %q: %+v", forbidden, db.Attributes)
		}
	}
}
