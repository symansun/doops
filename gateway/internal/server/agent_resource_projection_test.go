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

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestResourceProjectionAcrossEngines(t *testing.T) {
	t.Run("MongoDB", func(t *testing.T) {
		store := openTestGatewayStore(t)
		defer store.Close()
		t.Run("ledger", func(t *testing.T) { checkResourceProjection(t, store) })
		t.Run("credential_names", func(t *testing.T) { checkProjectionCredentialNames(t, store) })
	})
}

func checkResourceProjection(t *testing.T, store *testMongoStore) {
	t.Helper()
	ctx := context.Background()
	user, token := createCredentialHTTPUser(t, store, "projection-operator", true)
	mux := http.NewServeMux()
	NewGatewayHub(store, GatewayHubOptions{}).RegisterRoutes(mux)
	const canary = "RES01-CANARY-PRIVATE"
	webSite := inventoryBusinessWebsite{Name: "Label web-id", Environment: "test", Scheme: "https", Domain: "Portal.Example.Org", Path: "/", Cluster: "ops", Instance: "left"}
	diffSite := inventoryBusinessWebsite{Name: "Label new-site", Environment: "test", Scheme: "https", Domain: "different.example.org", Path: "/", Cluster: "ops", Instance: "left"}
	otherSite := inventoryBusinessWebsite{Name: "Other Portal", Environment: "test", Scheme: "http", Domain: "portal.example.org", Path: "/", Cluster: "ops", Instance: "right"}
	webSiteRef := "site/" + businessSiteManifestID("orders", webSite)
	diffSiteRef := "site/" + businessSiteManifestID("orders", diffSite)
	otherSiteRef := "site/" + businessSiteManifestID("other", otherSite)
	now := formatTime(time.Now().UTC())
	assets := store.Collection("assets")
	credsColl := store.Collection("credentials")
	if _, err := assets.InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID: "inventory_machine:native", Kind: "inventory_machine", Status: "active", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Machine: mongoMachineAssetRecord{AssetID: "native", Name: "native host", Kind: "vm", Cluster: "ops", Instance: "left", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:assigned", Kind: "inventory_machine", Status: "active", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "right"},
			Machine: mongoMachineAssetRecord{AssetID: "assigned", Name: "assigned VM", Kind: "vm", Cluster: "ops", Instance: "right", Active: true, Revision: 1, Tags: []string{}},
		},
		bson.D{
			{Key: "kind", Value: "inventory_agent_asset"},
			{Key: "updated_at", Value: now},
			{Key: "target", Value: mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"}},
			{Key: "asset", Value: mongoInventoryAssetLinkRecord{Cluster: "ops", Instance: "left", Kind: "machine", AssetID: "assigned"}},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:orders", Kind: "inventory_business_system", Status: "active", UpdatedAt: now,
			System: mongoBusinessSystemDetail{AssetID: "orders", Name: "Orders", Owner: "ops", Active: true, Revision: 1, Websites: []inventoryBusinessWebsite{webSite, diffSite}},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:other", Kind: "inventory_business_system", Status: "active", UpdatedAt: now,
			System: mongoBusinessSystemDetail{AssetID: "other", Name: "Other", Owner: "ops", Active: true, Revision: 1, Websites: []inventoryBusinessWebsite{otherSite}},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:orders:ops/left:a:web:", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: now,
			Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "orders", Cluster: "ops", Instance: "left", Namespace: "a", Application: "web", VerifiedAt: "now", VerifiedBy: "operator"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:orders:ops/left:b:web:", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: now,
			Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "orders", Cluster: "ops", Instance: "left", Namespace: "b", Application: "web", VerifiedAt: "now", VerifiedBy: "operator"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:other:ops/right:a:web:", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: now,
			Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "right"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "other", Cluster: "ops", Instance: "right", Namespace: "a", Application: "web", VerifiedAt: "now", VerifiedBy: "operator"},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:ops/left", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: now,
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Source: mongoClusterInventorySourceRecord{Cluster: "ops", Instance: "left", AssetID: "k8s", Name: "Kubernetes", KubeSystemUID: "uid-a", VerifiedAt: "now", VerifiedBy: "operator", Scope: "list_namespaces"},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:db-id", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Catalog: mongoResourceCatalogRecord{ID: "db-id", Kind: "database", Cluster: "ops", Instance: "left", CreatedBy: user.ID, Name: "Label db-id", Environment: "test", DetailsJSON: `{"engine":"PostgreSQL","host":"pg.team.svc.cluster.local","port":"5432","database":"orders","extra":"RES01-CANARY-PRIVATE"}`, IdentityKey: "db-id", Revision: 1},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:db-wrong-port", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "left"},
			Catalog: mongoResourceCatalogRecord{ID: "db-wrong-port", Kind: "database", Cluster: "ops", Instance: "left", CreatedBy: user.ID, Name: "Label db-wrong-port", Environment: "test", DetailsJSON: `{"engine":"PostgreSQL","host":"pg.team.svc","port":"5433","database":"orders"}`, IdentityKey: "db-wrong-port", Revision: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := credsColl.InsertMany(ctx, []any{
		mongoCredentialAggregateDoc{
			Kind: "credential", Status: "active", UpdatedAt: now,
			Credential: mongoCredentialRecord{ID: "opaque-private-id", Name: "ops-db", Scope: "personal", OwnerID: user.ID, Type: "opaque", State: "active", CreatedBy: user.ID, CreatedAt: "now", UpdatedAt: "now"},
		},
		mongoCredentialAggregateDoc{
			Kind: "credential_version", Status: "active", UpdatedAt: now,
			Version: mongoCredentialVersionRecord{ID: "v1", CredentialID: "opaque-private-id", PayloadCiphertext: canary, PayloadDigest: "digest", State: "active", CreatedBy: user.ID, CreatedAt: "now", PromotedAt: "now"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	grant := func(id, instance, use, namespace, state string) {
		t.Helper()
		scope, _ := json.Marshal(map[string]string{"cluster": "ops", "instance": instance, "use": use, "namespace": namespace, "note": canary})
		if _, err := credsColl.InsertOne(ctx, mongoCredentialLifecycleDoc{
			Kind: "credential_grant", Status: state, UpdatedAt: now,
			Grant: mongoCredentialGrantRecord{ID: id, CredentialID: "opaque-private-id", GranteeID: user.ID, ScopeJSON: string(scope), State: state, CreatedBy: user.ID, CreatedAt: "now"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	grant("z", "left", "opaqueSecret", "b", "active")
	grant("a", "left", "database", "a", "active")
	grant("c", "left", "database", "c", "active")
	grant("d", "right", "opaqueSecret", "d", "active")
	grant("r", "right", "database", "a", "revoked")

	agent := &GatewayAgent{Cluster: "ops", Instance: "left", Generation: 1, ConnectedAt: time.Now().UTC()}
	available := true
	for _, instance := range []string{"left", "right"} {
		if err := store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: instance, Generation: 1, ConnectedAt: agent.ConnectedAt, Mode: "linux", KubernetesAvailable: &available}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(snapshot agentserver.AgentResourceSnapshot) agentserver.TargetManifest {
		t.Helper()
		snapshot.Canonicalize()
		m, err := store.ReconcileAgentResources(ctx, agent, &snapshot, agentserver.AgentResourceDigest(snapshot))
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
	byRef := func(m agentserver.TargetManifest) map[string]agentserver.TargetManifestResource {
		t.Helper()
		out := map[string]agentserver.TargetManifestResource{}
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
	checkState := func(rows map[string]agentserver.TargetManifestResource, ref, want string) {
		t.Helper()
		if got := rows[ref].State; got != want {
			t.Errorf("%s = %q, want %q", ref, got, want)
		}
	}
	snapshot := agentserver.AgentResourceSnapshot{Mode: "linux", KubernetesAvailable: true, Complete: []string{"machine", "cluster", "database"}, Resources: []agentserver.AgentResourceObservation{
		{Kind: "machine", Key: "host", Name: "host", Identity: strings.Repeat("a", 64)},
		{Kind: "cluster", Key: "current", Name: "current", Identity: "uid-a"},
		{Kind: "database", Key: "team/pg/postgres", Name: "pg", Identity: agentserver.DatabaseObservationIdentity("postgres", "pg.team.svc", "5432", "orders")},
		{Kind: "database", Key: "team/candidate/mysql", Name: "candidate"},
	}}
	// Observed site entries supply a site ID and domain independently of a catalog ID.
	sites := []agentserver.AgentResourceObservation{
		{Kind: "site", Key: "portal-release", Name: "portal-release", Identity: siteObservationIdentity("portal.example.org")},
		{Kind: "site", Key: "new-site", Name: "new-site", Identity: siteObservationIdentity("new.example.org")},
	}
	snapshot.Resources = append(snapshot.Resources, sites...)
	first := publish(snapshot)
	rows := byRef(first)
	for ref, want := range map[string]string{"machine/native": "unverified", "machine/assigned": "unverified", "system/orders": "unverified", "system/other": "", "credential/ops-db": "unverified", webSiteRef: "verified", "database/db-id": "verified", "database/db-wrong-port": "unverified", "cluster/k8s": "verified"} {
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
	right, err := store.ReadTargetManifest(ctx, "ops", "right")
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
	if _, err := credsColl.InsertMany(ctx, []any{
		mongoCredentialAggregateDoc{
			Kind: "credential", Status: "active", UpdatedAt: now,
			Credential: mongoCredentialRecord{ID: "second-private-id", Name: "ops-db", Scope: "personal", OwnerID: otherOwner.ID, Type: "opaque", State: "active", CreatedBy: otherOwner.ID, CreatedAt: "now", UpdatedAt: "now"},
		},
		mongoCredentialLifecycleDoc{
			Kind: "credential_grant", Status: "active", UpdatedAt: now,
			Grant: mongoCredentialGrantRecord{ID: "collision", CredentialID: "second-private-id", GranteeID: user.ID, ScopeJSON: `{"cluster":"ops","instance":"left","use":"database"}`, State: "active", CreatedBy: otherOwner.ID, CreatedAt: "now"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	collision := byRef(publish(snapshot))["credential/ops-db"]
	if collision.State != "conflict" || collision.Reason == "" || len(collision.Uses) != 0 || collision.CredentialType != "" {
		t.Fatalf("ambiguous credential = %+v", collision)
	}
	if _, err := credsColl.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.id", Value: "collision"},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "status", Value: "revoked"},
		{Key: "grant.state", Value: "revoked"},
	}}}); err != nil {
		t.Fatal(err)
	}
	if uses := byRef(publish(snapshot))["credential/ops-db"].Uses; !slices.Equal(uses, []string{"database", "opaqueSecret"}) {
		t.Errorf("after revoke: uses = %q", uses)
	}
	// Same DoWeb domain with two website routes cannot distinguish their registrations.
	pathSite := inventoryBusinessWebsite{Name: "Label web-path", Environment: "test", Scheme: "https", Domain: "portal.example.org", Path: "/app", Cluster: "ops", Instance: "left"}
	if _, err := assets.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_system"},
		{Key: "system.asset_id", Value: "orders"},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "system.websites", Value: []inventoryBusinessWebsite{webSite, diffSite, newSite, pathSite}}}}}); err != nil {
		t.Fatal(err)
	}
	ambiguous := byRef(publish(snapshot))
	checkState(ambiguous, webSiteRef, "unverified")
	checkState(ambiguous, "site/"+businessSiteManifestID("orders", pathSite), "unverified")
	// An unreachable or unauthenticated API cannot advance a previously verified UID's misses.
	stubKubernetesProbe(t, false)
	unavailable := agentserver.CollectAgentResourceSnapshot(ctx)
	for range 3 {
		checkState(byRef(publish(unavailable)), "cluster/k8s", "verified")
	}
	var clusterObs mongoAgentObservationDoc
	if err := store.Collection("observations").FindOne(ctx, bson.D{
		{Key: "kind", Value: "agent_observation"},
		{Key: "target.cluster", Value: "ops"},
		{Key: "target.instance", Value: "left"},
		{Key: "obs.kind", Value: "cluster"},
	}).Decode(&clusterObs); err != nil || clusterObs.Obs.Misses != 0 {
		t.Fatalf("cluster misses after failed probes = %d, %v", clusterObs.Obs.Misses, err)
	}
	// A working API with a different UID conflicts; only complete empty lists count towards loss.
	for i := range snapshot.Resources {
		if snapshot.Resources[i].Kind == "cluster" {
			snapshot.Resources[i].Identity = "uid-b"
		}
	}
	checkState(byRef(publish(snapshot)), "cluster/k8s", "conflict")
	missing := agentserver.AgentResourceSnapshot{Mode: "linux", KubernetesAvailable: true, Complete: []string{"database"}}
	for i := 1; i <= 3; i++ {
		want := "verified"
		if i == 3 {
			want = "lost"
		}
		checkState(byRef(publish(missing)), "database/db-id", want)
	}
	checkState(byRef(publish(snapshot)), "database/db-id", "verified")
	// A stored observation must satisfy the same metadata boundary as a fresh report.
	updated, err := store.Collection("observations").UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "agent_observation"},
		{Key: "target.cluster", Value: "ops"},
		{Key: "target.instance", Value: "left"},
		{Key: "obs.kind", Value: "machine"},
		{Key: "obs.key", Value: "host"},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "obs.details_json", Value: `{"kind":"machine","key":"host","name":"token:RES01-CANARY-PRIVATE"}`},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ModifiedCount != 1 {
		t.Fatalf("expected to modify one stored machine observation, matched %d, modified %d", updated.MatchedCount, updated.ModifiedCount)
	}
	if _, err := store.ReadTargetManifest(ctx, "ops", "left"); err == nil || !strings.Contains(err.Error(), "invalid_agent_observations") || strings.Contains(err.Error(), canary) {
		t.Error("expected a sanitized metadata error for the unsafe persisted observation")
	}
}

func TestResourceProjectionUnavailableCluster(t *testing.T) {
	stubKubernetesProbe(t, false)
	t.Setenv("PATH", t.TempDir())
	snapshot := agentserver.CollectAgentResourceSnapshot(context.Background())
	if !snapshot.Valid() || slices.Contains(snapshot.Complete, "cluster") {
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
	rows, complete := agentserver.ProbeAgentDatabases(context.Background())
	if !complete || len(rows) != 1 || rows[0].Key != "qa/orders-postgres/postgres" || rows[0].Identity != agentserver.DatabaseObservationIdentity("PostgreSQL", "orders.qa.svc.cluster.local", "15432", "orders") || rows[0].Identity == "" {
		t.Fatalf("database observations = %+v, complete = %v", rows, complete)
	}
	wire, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(wire), "PROBE-CANARY") || strings.Contains(string(wire), "orders.qa.svc") {
		t.Fatalf("probe metadata included private material, err = %v", err)
	}
}

func checkProjectionCredentialNames(t *testing.T, store *testMongoStore) {
	t.Helper()
	ctx := context.Background()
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
	credsColl := store.Collection("credentials")
	grantName := func(credentialID, actor, instance string) string {
		t.Helper()
		scope, _ := json.Marshal(map[string]string{"cluster": "names", "instance": instance, "use": "opaqueSecret"})
		id := agentserver.RandomHex(12)
		if _, err := credsColl.InsertOne(ctx, mongoCredentialLifecycleDoc{
			Kind: "credential_grant", Status: "active", UpdatedAt: "now",
			Grant: mongoCredentialGrantRecord{ID: id, CredentialID: credentialID, GranteeID: actor, ScopeJSON: string(scope), State: "active", CreatedBy: actor, CreatedAt: "now"},
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	create := func(name, actor string) string {
		t.Helper()
		credential, err := store.CreateCredential(CredentialCreateRequest{Name: name, CreatedBy: actor, OwnerID: actor, Scope: CredentialScopePersonal, Type: agentserver.CredentialTypeOpaque})
		if err != nil {
			t.Fatalf("creating test credential: %v", err)
		}
		return credential.ID
	}
	read := func(instance string) map[string]agentserver.TargetManifestResource {
		t.Helper()
		reply := credentialHTTPRequest(t, mux, token, "GET", "/v1/assets/target-manifest?cluster=names&instance="+instance, nil)
		var status targetManifestStatus
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &status) != nil {
			t.Fatalf("GET manifest for %s: %d %s", instance, reply.Code, reply.Body.String())
		}
		resources := map[string]agentserver.TargetManifestResource{}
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
	if _, err := credsColl.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.id", Value: duplicate},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "status", Value: "revoked"},
		{Key: "grant.state", Value: "revoked"},
	}}}); err != nil {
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
		if _, err := credsColl.UpdateOne(ctx, bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.id", Value: id},
		}, bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "revoked"},
			{Key: "grant.state", Value: "revoked"},
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(read("primary")) != len(names) {
		t.Fatal("safe credentials did not recover after revocation")
	}
}

func TestResourceProjectionRepositoryAndAttributes(t *testing.T) {
	ctx := context.Background()
	store := openTestGatewayStore(t)
	defer store.Close()
	user, _ := createCredentialHTTPUser(t, store, "attr-operator", true)
	available := true
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "app-01", Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "kubernetes", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := store.Collection("assets").InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID: "inventory_machine:m-app", Kind: "inventory_machine", Status: "active", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Machine: mongoMachineAssetRecord{AssetID: "m-app", Name: "App Node", Kind: "vm", Address: "10.10.0.8", Cluster: "prod", Instance: "app-01", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:sys-edu", Kind: "inventory_business_system", Status: "active", UpdatedAt: now,
			System: mongoBusinessSystemDetail{AssetID: "sys-edu", Name: "Edu Portal", Owner: "alice", Active: true, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys-edu:prod/app-01:edu:web:edu_db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: now,
			Target:     mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-edu", Cluster: "prod", Instance: "app-01", Namespace: "edu", Application: "web", DatabaseName: "edu_db", VerifiedAt: "now", VerifiedBy: "alice"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:sys-edu:other/node-2:secret-ns:secret-app:secret-db", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: now,
			Target:     mongoResourceCatalogTarget{Cluster: "other", Instance: "node-2"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "sys-edu", Cluster: "other", Instance: "node-2", Namespace: "secret-ns", Application: "secret-app", DatabaseName: "secret-db", VerifiedAt: "now", VerifiedBy: "alice"},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:repo-1", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Catalog: mongoResourceCatalogRecord{ID: "repo-1", Kind: "repository", Cluster: "prod", Instance: "app-01", CreatedBy: user.ID, Name: "DoOps Repo", Environment: "prod", DetailsJSON: `{"provider":"CNB","url":"https://cnb.cool/l8ai/ai/doops.sh","default_branch":"main","credential_ref":"git-cnb","extra":"CANARY-NO-LEAK"}`, IdentityKey: "repo-1", Revision: 1},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:img-1", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Catalog: mongoResourceCatalogRecord{ID: "img-1", Kind: "image", Cluster: "prod", Instance: "app-01", CreatedBy: user.ID, Name: "DoOps Image", Environment: "prod", DetailsJSON: `{"registry":"docker.cnb.cool","repository":"l8ai/ai/doops.sh","version":"v0.3.88"}`, IdentityKey: "img-1", Revision: 1},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:db-1", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Catalog: mongoResourceCatalogRecord{ID: "db-1", Kind: "database", Cluster: "prod", Instance: "app-01", CreatedBy: user.ID, Name: "Orders DB", Environment: "prod", DetailsJSON: `{"engine":"PostgreSQL","host":"pg-private.internal","port":"5432","database":"orders"}`, IdentityKey: "db-1", Revision: 1},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:plug-1", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "app-01"},
			Catalog: mongoResourceCatalogRecord{ID: "plug-1", Kind: "plugin:dodns:zone", Cluster: "prod", Instance: "app-01", CreatedBy: user.ID, Name: "Main Zone", Environment: "prod", DetailsJSON: `{"domain":"example.org","api_token":"CANARY-SECRET-KEY"}`, IdentityKey: "plug-1", Revision: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}

	status, err := store.ReadTargetManifest(ctx, "prod", "app-01")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(status.Manifest)
	for _, forbidden := range []string{"CANARY-NO-LEAK", "CANARY-SECRET-KEY", "pg-private.internal", "secret-ns", "secret-app"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("manifest leaked forbidden value %q: %s", forbidden, string(raw))
		}
	}
	byRef := map[string]agentserver.TargetManifestResource{}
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
			resource: agentserver.TargetManifestResource{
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
			AgentResourceObservation: agentserver.AgentResourceObservation{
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
	ctx := context.Background()
	store := openTestGatewayStore(t)
	defer store.Close()
	user, _ := createCredentialHTTPUser(t, store, "nonstring-attr-operator", true)
	available := true
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "web-01", Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "linux", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	dynSite := inventoryBusinessWebsite{Name: "Portal", Environment: "prod", Scheme: "https", Domain: "portal.example.edu", Path: "/", Cluster: "prod", Instance: "web-01"}
	now := formatTime(time.Now().UTC())
	if _, err := store.Collection("assets").InsertMany(ctx, []any{
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:sys-dyn", Kind: "inventory_business_system", Status: "active", UpdatedAt: now,
			System: mongoBusinessSystemDetail{AssetID: "sys-dyn", Name: "Sys Dyn", Owner: "ops", Active: true, Revision: 1, Websites: []inventoryBusinessWebsite{dynSite}},
		},
		mongoResourceCatalogDoc{
			ID: "inventory_resource_catalog:db-dyn", Kind: "inventory_resource_catalog", Status: "bound", UpdatedAt: now,
			Target:  mongoResourceCatalogTarget{Cluster: "prod", Instance: "web-01"},
			Catalog: mongoResourceCatalogRecord{ID: "db-dyn", Kind: "database", Cluster: "prod", Instance: "web-01", CreatedBy: user.ID, Name: "OrdersDB", Environment: "prod", DetailsJSON: `{"engine":"PostgreSQL","host":"pg-secret.internal","port":"5432","database":"orders","replicas":3,"ha":true}`, IdentityKey: "db-dyn", Revision: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}

	status, err := store.ReadTargetManifest(ctx, "prod", "web-01")
	if err != nil {
		t.Fatal(err)
	}
	byRef := map[string]agentserver.TargetManifestResource{}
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
