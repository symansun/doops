package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func installCoverageRegisterFixture(t *testing.T, f *machineFixture) {
	t.Helper()
	ctx := context.Background()
	assets := f.store.Collection("assets")
	docs := []any{
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:route/east", Kind: "cluster_inventory_source", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "route", Instance: "east"},
			Source: mongoClusterInventorySourceRecord{Cluster: "route", Instance: "east", AssetID: "C-E", Name: "same", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "tester", Scope: "list_namespaces"},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:route/west", Kind: "cluster_inventory_source", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "route", Instance: "west"},
			Source: mongoClusterInventorySourceRecord{Cluster: "route", Instance: "west", AssetID: "C-W", Name: "same", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "tester", Scope: "list_namespaces"},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:M1", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "route", Instance: "east"},
			Machine: mongoMachineAssetRecord{AssetID: "M1", Name: "host east", Kind: "physical", Cluster: "route", Instance: "east", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:VM", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "route", Instance: "west"},
			Machine: mongoMachineAssetRecord{AssetID: "VM", Name: "private west", Kind: "vm", HostAssetID: "M1", Cluster: "route", Instance: "west", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:NO-SCOPE", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Machine: mongoMachineAssetRecord{AssetID: "NO-SCOPE", Name: "platform host", Kind: "physical", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:route/west:private-node", Kind: "inventory_node_link", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "route", Instance: "west"},
			Link:   mongoNodeLinkRecord{Cluster: "route", Instance: "west", NodeName: "private-node", MachineID: "M1"},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:B1", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "B1", Name: "shared", Owner: "team", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:SYS-OTHER", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "SYS-OTHER", Name: "platform-only", Owner: "team", Active: true, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:B1:route/east:ns:east-app", Kind: "inventory_business_deployment", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "route", Instance: "east"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "B1", Cluster: "route", Instance: "east", Namespace: "ns", Application: "east-app", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:B1:route/west:ns:west-secret", Kind: "inventory_business_deployment", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "route", Instance: "west"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "B1", Cluster: "route", Instance: "west", Namespace: "ns", Application: "west-secret", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin"},
		},
	}
	if _, err := assets.InsertMany(ctx, docs); err != nil {
		t.Fatalf("seed coverage register fixture: %v", err)
	}
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "route", Instance: "east"}); err != nil {
		t.Fatal(err)
	}
}
func TestAssetCoverageRegisterScopeHTTP(t *testing.T) {
	f := newCoverageFixture(t)
	freeze := func(scope, id string, want int) coverageReport {
		t.Helper()
		body := map[string]any{"action": "freeze", "baseline_id": id}
		if scope != "" {
			body["cluster_id"] = scope
			body["expected_revision"] = 2
		}
		data, _ := json.Marshal(body)
		return coverageDecoded(t, coverageHTTP(t, f, f.admin, "POST", "", string(data), want))
	}
	if _, err := f.store.Collection("assets").InsertOne(context.Background(), mongoCoverageBaselineDoc{
		ID:        "asset_coverage_baseline:legacy",
		Kind:      "asset_coverage_baseline",
		UpdatedAt: "2025-01-01T00:00:00Z",
		Baseline:  mongoCoverageBaselineRecord{ID: "legacy", FrozenAt: "2025-01-01T00:00:00Z", FrozenBy: "qa", Snapshot: "[]"},
	}); err != nil {
		t.Fatalf("seed legacy baseline: %v", err)
	}
	installCoverageRegisterFixture(t, f)
	type E = coverageEntry
	east := coverageTarget{"route", "east"}
	save := func(token, scope, doc string, rev int64, entries []E, want int) {
		t.Helper()
		body := map[string]any{"action": "save_register", "register": coverageRegister{doc, entries, rev}}
		if scope != "" {
			body["cluster_id"] = scope
		}
		data, _ := json.Marshal(body)
		coverageHTTP(t, f, token, "POST", "", string(data), want)
	}
	get := func(token, query string) coverageReport {
		t.Helper()
		return coverageDecoded(t, coverageHTTP(t, f, token, "GET", query, "", 200))
	}
	if r := get(f.admin, "?cluster_id=C-E&baseline_id=legacy"); r.State != "scope_unavailable" || r.Accepted != nil {
		t.Fatal(r)
	}
	coverageHTTP(t, f, f.admin, "GET", "?cluster_id=C-E&baseline_id=legacy&format=csv", "", 409)
	if r := get(f.admin, "?cluster_id=C-E&baseline_id=live"); r.State != "register_missing" {
		t.Fatal(r)
	}
	eastEntries := []E{{"machines", "M1", "host east", east}, {"machines", "NEW", "unseen", east}, {"systems", "B1", "shared", east}, {"machines", "VM", "private west", coverageTarget{}}}
	westEntries := []E{{"systems", "B1", "shared", coverageTarget{}}, {"machines", "VM", "private", coverageTarget{}}}
	save(f.user, "C-E", "doc-east", 0, eastEntries, 403)
	save(f.admin, "C-W", "doc-west", 0, eastEntries, 400)
	save(f.admin, "C-E", "doc-east", 0, eastEntries, 200)
	save(f.admin, "C-E", "stale", 0, []E{}, 409)
	save(f.admin, "C-W", "doc-west", 0, westEntries, 200)
	save(f.admin, "", "doc-global", 0, []E{{"machines", "P", "platform manual", coverageTarget{}}}, 200)
	r := freeze("", "all-v2", 200)
	if r.Metrics["machines"].Total != 5 || r.Metrics["systems"].Total != 2 {
		t.Fatal(r)
	}
	eastQ := "?cluster_id=C-E&baseline_id=all-v2"
	r = get(f.admin, eastQ)
	if r.Metrics["machines"].Total != 3 || r.Metrics["machines"].Covered != 0 || r.Metrics["systems"].Total != 1 || r.Metrics["systems"].Covered != 1 || r.RegisterRevision != 1 {
		t.Fatal(r)
	}
	raw := coverageHTTP(t, f, f.user, "GET", eastQ, "", 200)
	for _, secret := range []string{"private west", "west-secret", "private-node", "doc-west", "NO-SCOPE", "platform manual"} {
		if strings.Contains(raw, secret) {
			t.Fatal(secret, raw)
		}
	}
	r = coverageDecoded(t, raw)
	if r.Metrics["machines"].Total != 2 || r.Accepted != nil {
		t.Fatal(r)
	}
	data := coverageHTTP(t, f, f.user, "GET", eastQ+"&kind=machines&status=gap&format=csv", "", 200)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(data, "\uFEFF"))).ReadAll()
	if err != nil || len(rows) != 3 || rows[1][8] != "C-E" || rows[1][9] != "doc-east" {
		t.Fatal(data, err)
	}
	save(f.admin, "C-E", "doc-east-2", 1, eastEntries[:1], 200)
	coverageHTTP(t, f, f.admin, "POST", "", `{"action":"freeze","cluster_id":"C-E","baseline_id":"stale","expected_revision":1}`, 409)
	coverageHTTP(t, f, f.admin, "GET", "?cluster_id=C-E&baseline_id=stale", "", 404)
	r = freeze("C-E", "east-v3", 200)
	if r.Metrics["machines"].Total != 1 || r.Metrics["systems"].Total != 0 {
		t.Fatal(r)
	}
	if r = get(f.admin, "?summary=1"); r.Baseline.ID != "all-v2" {
		t.Fatal(r)
	}
	if r = get(f.admin, "?summary=1&cluster_id=C-E"); r.Baseline.ID != "east-v3" {
		t.Fatal(r)
	}
	if r = get(f.admin, eastQ); r.Metrics["machines"].Total != 3 || r.Document != "doc-east" {
		t.Fatal(r)
	}
	coverageHTTP(t, f, f.user, "GET", "?cluster_id=C-W", "", 404)
	coverageHTTP(t, f, f.admin, "GET", "?cluster_id=same", "", 404)
	coverageHTTP(t, f, f.admin, "GET", "?cluster_id=&summary=1", "", 400)
	coverageHTTP(t, f, f.admin, "GET", "?cluster_id=C-E&cluster_id=C-W", "", 400)
	if _, err := f.store.Collection("targets").DeleteMany(context.Background(), bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: f.userID},
	}); err != nil {
		t.Fatalf("delete grants: %v", err)
	}
	for _, q := range []string{eastQ, eastQ + "&format=csv", "?summary=1&cluster_id=C-E"} {
		coverageHTTP(t, f, f.user, "GET", q, "", 404)
	}
}

func TestAssetCoverageRegisterMembershipsAndEmptyExportHTTP(t *testing.T) {
	f := newCoverageFixture(t)
	installCoverageRegisterFixture(t, f)
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "route", Instance: "west"}); err != nil {
		t.Fatal(err)
	}
	save := func(scope, doc string, revision int, entries []coverageEntry, status int) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"action": "save_register", "cluster_id": scope, "register": coverageRegister{doc, entries, int64(revision)}})
		if err != nil {
			t.Fatal(err)
		}
		coverageHTTP(t, f, f.admin, "POST", "", string(body), status)
	}
	east := coverageEntry{"machines", "DUAL", "east rack", coverageTarget{"route", "east"}}
	west := coverageEntry{"machines", "DUAL", "west rack", coverageTarget{"route", "west"}}
	save("C-E", "duplicate", 0, []coverageEntry{east, east}, 400)
	save("C-E", "east-doc", 0, []coverageEntry{east}, 200)
	save("C-W", "west-doc", 0, []coverageEntry{west}, 200)
	freeze := `{"action":"freeze","baseline_id":"batch"}`
	coverageHTTP(t, f, f.admin, "POST", "", freeze, 200)
	coverageHTTP(t, f, f.admin, "POST", "", freeze, 409)
	save("C-W", "west-next", 1, []coverageEntry{}, 200)
	query := "?baseline_id=batch&kind=machines&status=gap"
	for _, suffix := range []string{"", "&format=csv"} {
		got := coverageHTTP(t, f, f.user, "GET", query+suffix, "", 200)
		if !strings.Contains(got, "east rack") || strings.Contains(got, "west rack") || strings.Contains(got, "west-doc") {
			t.Fatal(got)
		}
		admin := coverageHTTP(t, f, f.admin, "GET", query+suffix, "", 200)
		if !strings.Contains(admin, "west rack") || !strings.Contains(admin, "west-doc") {
			t.Fatal(admin)
		}
	}
	readCSV := func(query string) [][]string {
		t.Helper()
		data := coverageHTTP(t, f, f.user, "GET", "?baseline_id=batch&cluster_id=C-E&kind=machines&format=csv&status="+query, "", 200)
		rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(data, "\uFEFF"))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	full, empty := readCSV("gap"), readCSV("covered")
	if len(full) != 2 || len(empty) != 1 || !slices.Equal(full[0], empty[0]) || !slices.Contains(empty[0], "memberships") {
		t.Fatalf("CSV %v vs %v", full, empty)
	}
}
