package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Uses the registered Gateway route, real tokens, a loopback HTTP server and an
// isolated test MongoDB database. No production schema or data is touched.
func newCoverageFixture(t *testing.T) *machineFixture {
	t.Helper()
	return newMachineFixture(t)
}
func coverageHTTP(t *testing.T, f *machineFixture, token, method, query, body string, want int) string {
	t.Helper()
	req, err := http.NewRequest(method, f.server.URL+"/v1/assets/coverage"+query, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("%s %s: HTTP %d want %d: %s (%v)", method, query, res.StatusCode, want, data, err)
	}
	if want == 200 && strings.Contains(query, "format=csv") && !strings.HasPrefix(res.Header.Get("Content-Type"), "text/csv") {
		t.Fatal(res.Header)
	}
	return string(data)
}
func coverageDecoded(t *testing.T, raw string) coverageReport {
	t.Helper()
	var report coverageReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	return report
}
func TestAssetCoverageFreezeAndReauthorizeHTTP(t *testing.T) {
	f := newCoverageFixture(t)
	get := func(user, q string) string { return coverageHTTP(t, f, user, "GET", q, "", 200) }
	post := func(user, body string, want int) string { return coverageHTTP(t, f, user, "POST", "", body, want) }
	if r := coverageDecoded(t, get(f.admin, "")); r.State != "missing" || r.Accepted != nil {
		t.Fatal(r)
	}
	const empty = `{"action":"freeze","baseline_id":"empty"}`
	post(f.user, empty, 403)
	r := coverageDecoded(t, post(f.admin, empty, 200))
	if r.Accepted != nil || r.Metrics["machines"].Percent != nil || r.Metrics["systems"].Passed != nil {
		t.Fatal(r)
	}
	post(f.admin, empty, 409)
	ctx := context.Background()
	assets := f.store.Collection("assets")
	if _, err := assets.InsertMany(ctx, []any{
		mongoInventoryMachineDoc{
			ID: "inventory_machine:M1", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "private"},
			Machine: mongoMachineAssetRecord{AssetID: "M1", Name: "Host-Private", Kind: "physical", Cluster: "ops", Instance: "private", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:M2", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "work"},
			Machine: mongoMachineAssetRecord{AssetID: "M2", Name: "=SUM(1)", Kind: "vm", HostAssetID: "M1", Cluster: "ops", Instance: "work", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:M3", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "work"},
			Machine: mongoMachineAssetRecord{AssetID: "M3", Name: "offline server", Kind: "physical", Cluster: "ops", Instance: "work", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:M4", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Machine: mongoMachineAssetRecord{AssetID: "M4", Name: "unbound", Kind: "physical", Active: true, Revision: 1, Tags: []string{}},
		},
		mongoInventoryMachineDoc{
			ID: "inventory_machine:MR", Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			Machine: mongoMachineAssetRecord{AssetID: "MR", Name: "retired", Kind: "physical", Active: false, Revision: 1, Tags: []string{}},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:ops/work", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "work"},
			Source: mongoClusterInventorySourceRecord{Cluster: "ops", Instance: "work", AssetID: "C1", Name: "cluster", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin", Scope: "list_namespaces"},
		},
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:ops/private", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "private"},
			Source: mongoClusterInventorySourceRecord{Cluster: "ops", Instance: "private", AssetID: "C1", Name: "cluster", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin", Scope: "list_namespaces"},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:ops/work:node-a", Kind: "inventory_node_link", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "work"},
			Link:   mongoNodeLinkRecord{Cluster: "ops", Instance: "work", NodeName: "node-a", MachineID: "M2"},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:ops/private:hidden-node", Kind: "inventory_node_link", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "private"},
			Link:   mongoNodeLinkRecord{Cluster: "ops", Instance: "private", NodeName: "hidden-node", MachineID: "M2"},
		},
		mongoNodeLinkDoc{
			ID: "inventory_node_link:ops/private:hidden-node-b", Kind: "inventory_node_link", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "private"},
			Link:   mongoNodeLinkRecord{Cluster: "ops", Instance: "private", NodeName: "hidden-node-b", MachineID: "M3"},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:B1", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "B1", Name: "system", Owner: "Team", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:B2", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "B2", Name: "missing", Owner: "Team", Active: true, Revision: 1},
		},
		mongoBusinessSystemDoc{
			ID: "inventory_business_system:B3", Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
			System: mongoBusinessSystemDetail{AssetID: "B3", Name: "retired business", Owner: "Team", Active: false, Revision: 1},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:B1:ops/private:ns:private-app:", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "private"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "B1", Cluster: "ops", Instance: "private", Namespace: "ns", Application: "private-app", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin"},
		},
		mongoBusinessDeploymentDoc{
			ID: "inventory_business_deployment:B1:ops/work:ns:public-app:", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
			Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "work"},
			Deployment: mongoBusinessDeploymentDetail{AssetID: "B1", Cluster: "ops", Instance: "work", Namespace: "ns", Application: "public-app", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	const freeze = `{"action":"freeze","baseline_id":"nov","verified_hosts":[{"machine_id":"M2","host_id":"M1","revision":1}]}`
	live := coverageDecoded(t, get(f.admin, "?baseline_id=live"))
	if live.Metrics["machines"].Covered != 2 {
		t.Fatal(live)
	}
	r = coverageDecoded(t, post(f.admin, freeze, 200))
	if r.Metrics["machines"].Total != 4 || r.Metrics["machines"].Covered != 3 || r.Metrics["machines"].Shortfall != 1 || r.Metrics["systems"].Total != 2 || r.Metrics["systems"].Covered != 1 || r.Accepted == nil || *r.Accepted {
		t.Fatalf("bad snapshot: %+v", r)
	}
	// Snapshot content is immutable even after the manager edits or deletes an edge.
	if _, err := assets.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: "M2"},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "machine.name", Value: "renamed"},
		{Key: "machine.host_asset_id", Value: ""},
		{Key: "machine.revision", Value: int64(2)},
	}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_node_link"},
		{Key: "link.node_name", Value: "node-a"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_system"},
		{Key: "system.asset_id", Value: "B1"},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "system.active", Value: false}}}}); err != nil {
		t.Fatal(err)
	}
	f.open(t)
	if historical := get(f.admin, "?baseline_id=nov"); !strings.Contains(historical, "=SUM(1)") || strings.Contains(historical, "renamed") {
		t.Fatal(historical)
	}
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "ops", Instance: "work"}); err != nil {
		t.Fatal(err)
	}
	visible := get(f.user, "?baseline_id=nov")
	for _, hidden := range []string{"Host-Private", "M1", "private-app", "hidden-node", "unbound"} {
		if strings.Contains(visible, hidden) {
			t.Fatalf("hidden %s in %s", hidden, visible)
		}
	}
	r = coverageDecoded(t, visible)
	if r.Metrics["machines"].Total != 2 || r.Metrics["machines"].Covered != 1 || r.Metrics["systems"].Covered != 1 || r.Scope != "visible" || r.Accepted != nil {
		t.Fatal(visible)
	}
	data := get(f.user, "?baseline_id=nov&kind=machines&status=covered&format=csv")
	cells, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(data, "\uFEFF"))).ReadAll()
	if err != nil || len(cells) != 2 || cells[1][4] != "M2" || cells[1][5] != "'=SUM(1)" || strings.Contains(data, "private") {
		t.Fatal(data, err)
	}
	if err := f.store.GrantUser(f.userID, ScopeGrant{Cluster: "ops", Instance: "private"}); err != nil {
		t.Fatal(err)
	}
	r = coverageDecoded(t, get(f.user, "?baseline_id=nov"))
	if r.Metrics["machines"].Covered != 3 {
		t.Fatal(r)
	}
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: f.userID},
		{Key: "grant.instance", Value: "work"},
	}); err != nil {
		t.Fatal(err)
	}
	visible = get(f.user, "?baseline_id=nov")
	if strings.Contains(visible, "M2") || strings.Contains(visible, "node-a") || strings.Contains(visible, "public-app") || !strings.Contains(visible, "private-app") {
		t.Fatal(visible)
	}
	if _, err := f.store.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: f.userID},
	}); err != nil {
		t.Fatal(err)
	}
	r = coverageDecoded(t, get(f.user, "?baseline_id=nov"))
	if len(r.Rows) != 0 || r.Metrics["systems"].Total != 0 {
		t.Fatal(r)
	}
	if strings.Count(get(f.user, "?baseline_id=nov&format=csv"), "\n") != 1 {
		t.Fatal("revoke failed in CSV")
	}
	post(f.admin, strings.Replace(freeze, `"nov"`, `"stale"`, 1), 409)
	forbiddenFreeze, err := f.store.ListAuditFiltered(AuditFilter{Action: "inventory:coverage:freeze", Status: "forbidden", Limit: 100})
	if err != nil || len(forbiddenFreeze) != 1 {
		t.Fatal(len(forbiddenFreeze), err)
	}
	exportEvents, err := f.store.ListAuditFiltered(AuditFilter{Action: "inventory:coverage:export", Status: "success", Limit: 100})
	if err != nil || len(exportEvents) != 2 {
		t.Fatal(len(exportEvents), err)
	}
	for _, q := range []string{"?scope=platform", "?kind=machines&kind=systems", "?format=x", "?status=", "?baseline_id=%ZZ"} {
		coverageHTTP(t, f, f.admin, "GET", q, "", 400)
	}
	coverageHTTP(t, f, "", "GET", "", "", 401)
	coverageHTTP(t, f, f.admin, "PUT", "", "", 405)
}
func TestAssetCoverageDoubleThresholdHTTP(t *testing.T) {
	ctx := context.Background()
	f := newCoverageFixture(t)
	assets := f.store.Collection("assets")
	docs := []any{
		mongoClusterSourceDoc{
			ID: "cluster_inventory_source:ops/a", Kind: "cluster_inventory_source", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
			Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "a"},
			Source: mongoClusterInventorySourceRecord{Cluster: "ops", Instance: "a", AssetID: "c", Name: "C", VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin", Scope: "list_namespaces"},
		},
	}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprint(i)
		docs = append(docs,
			mongoInventoryMachineDoc{
				ID: "inventory_machine:" + id, Kind: "inventory_machine", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
				Target:  mongoResourceCatalogTarget{Cluster: "ops", Instance: "a"},
				Machine: mongoMachineAssetRecord{AssetID: id, Name: id, Kind: "physical", Cluster: "ops", Instance: "a", Active: true, Revision: 1, Tags: []string{}},
			},
			mongoBusinessSystemDoc{
				ID: "inventory_business_system:" + id, Kind: "inventory_business_system", Status: "active", UpdatedAt: "2025-01-01T00:00:00Z",
				System: mongoBusinessSystemDetail{AssetID: id, Name: id, Owner: "team", Active: true, Revision: 1},
			},
		)
		if i < 5 {
			docs = append(docs,
				mongoNodeLinkDoc{
					ID: "inventory_node_link:ops/a:node-" + id, Kind: "inventory_node_link", UpdatedAt: "2025-01-01T00:00:00Z",
					Target: mongoResourceCatalogTarget{Cluster: "ops", Instance: "a"},
					Link:   mongoNodeLinkRecord{Cluster: "ops", Instance: "a", NodeName: "node-" + id, MachineID: id},
				},
				mongoBusinessDeploymentDoc{
					ID: "inventory_business_deployment:" + id + ":ops/a:ns:app-" + id + ":", Kind: "inventory_business_deployment", Status: "verified", UpdatedAt: "2025-01-01T00:00:00Z",
					Target:     mongoResourceCatalogTarget{Cluster: "ops", Instance: "a"},
					Deployment: mongoBusinessDeploymentDetail{AssetID: id, Cluster: "ops", Instance: "a", Namespace: "ns", Application: "app-" + id, VerifiedAt: "2025-01-01T00:00:00Z", VerifiedBy: "admin"},
				},
			)
		}
	}
	if _, err := assets.InsertMany(ctx, docs); err != nil {
		t.Fatal(err)
	}
	r := coverageDecoded(t, coverageHTTP(t, f, f.admin, "POST", "", `{"action":"freeze","baseline_id":"boundary"}`, 200))
	for _, m := range r.Metrics {
		if m.Total != 5 || m.Covered != 4 || m.Shortfall != 0 || m.Percent == nil || *m.Percent != 80 {
			t.Fatal(m)
		}
	}
	if r.Accepted == nil || !*r.Accepted {
		t.Fatal(r.Accepted)
	}
	gap := coverageDecoded(t, coverageHTTP(t, f, f.admin, "GET", "?kind=systems&status=gap", "", 200))
	if len(gap.Rows) != 1 || gap.Rows[0].AssetID != "5" || gap.Metrics["machines"].Total != 5 {
		t.Fatal(gap)
	}
	if _, err := assets.UpdateMany(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_deployment"},
		{Key: "deployment.asset_id", Value: "4"},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "deployment.verified_at", Value: "2999-01-01T00:00:00Z"}}}}); err != nil {
		t.Fatal(err)
	}
	r = coverageDecoded(t, coverageHTTP(t, f, f.admin, "POST", "", `{"action":"freeze","baseline_id":"second"}`, 200))
	if r.Accepted == nil || *r.Accepted || r.Metrics["systems"].Shortfall != 1 {
		t.Fatal(r)
	}
	if !bytes.Contains([]byte(coverageHTTP(t, f, f.admin, "GET", "?baseline_id=boundary", "", 200)), []byte(`"accepted":true`)) {
		t.Fatal("old version changed")
	}
}

func TestAssetCoverageLifecycleUpgradeAndSummaryHTTP(t *testing.T) {
	f := newMachineFixture(t)
	machine := machineInventoryInput{AssetID: "srv", Name: "线下待接入", Kind: "physical"}
	f.save(t, "create", machine, 0, 200)
	const retire = `{"action":"set_machine_active","machine_id":"srv","active":false,"expected_revision":1}`
	machine.Name = "当前登记名称"
	f.save(t, "update", machine, 1, 200)
	// Reopening the Gateway store preserves existing machine records.
	f.open(t)
	get := func(token, q string) coverageReport {
		return coverageDecoded(t, coverageHTTP(t, f, token, "GET", q, "", 200))
	}
	getSummary := func(token string) coverageReport {
		raw := coverageHTTP(t, f, token, "GET", "?summary=1", "", 200)
		var keys map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 5 {
			t.Fatal(keys)
		}
		for _, k := range []string{"scope", "state", "baseline", "metrics", "accepted"} {
			if _, ok := keys[k]; !ok {
				t.Fatal(raw)
			}
		}
		return coverageDecoded(t, raw)
	}
	if initial := getSummary(f.admin); initial.State != "missing" || initial.Baseline != nil {
		t.Fatal(initial)
	}
	freeze := func(id string) {
		coverageHTTP(t, f, f.admin, "POST", "", fmt.Sprintf(`{"action":"freeze","baseline_id":%q}`, id), 200)
	}
	freeze("before")
	change := func(token string, active bool, rev, want int) string {
		return coverageHTTP(t, f, token, "POST", "", fmt.Sprintf(`{"action":"set_machine_active","machine_id":"srv","active":%t,"expected_revision":%d}`, active, rev), want)
	}
	change(f.user, false, 2, 403)
	change(f.admin, false, 1, 409)
	change(f.admin, true, 2, 409)
	coverageHTTP(t, f, f.admin, "POST", "", strings.Replace(retire, `"srv"`, `"absent"`, 1), 404)
	coverageHTTP(t, f, f.admin, "POST", "", `{"action":"set_machine_active","machine_id":"srv","expected_revision":2}`, 400)
	retired := coverageDecoded(t, change(f.admin, false, 2, 200))
	if retired.Metrics["machines"].Total != 0 || len(retired.Lifecycle) != 1 || retired.Lifecycle[0].Active || retired.Lifecycle[0].Revision != 3 {
		t.Fatal(retired)
	}
	change(f.admin, false, 2, 409)
	f.save(t, "update", machine, 2, 409)
	if m := f.list(t, f.admin); len(m) != 1 || m[0].Revision != 3 {
		t.Fatal(m)
	}
	if old := getSummary(f.admin); old.Baseline.ID != "before" || old.Metrics["machines"].Total != 1 {
		t.Fatal(old)
	}
	freeze("retired")
	if latest := getSummary(f.admin); latest.Baseline.ID != "retired" || latest.Metrics["machines"].Total != 0 {
		t.Fatal(latest)
	}
	hidden := get(f.user, "?baseline_id=live")
	if len(hidden.Lifecycle) > 0 {
		t.Fatal(hidden)
	}
	restored := coverageDecoded(t, change(f.admin, true, 3, 200))
	if restored.Lifecycle[0].Revision != 4 || restored.Metrics["machines"].Total != 1 {
		t.Fatal(restored)
	}
	if hist := get(f.admin, "?baseline_id=retired"); len(hist.Rows) != 0 || hist.Lifecycle != nil {
		t.Fatal(hist)
	}
	freeze("restored")
	if scoped := getSummary(f.user); scoped.Scope != "visible" || scoped.Metrics["machines"].Total != 0 || scoped.Accepted != nil {
		t.Fatal(scoped)
	}
	for _, query := range []string{"?summary=0", "?summary=1&kind=all", "?summary=1&format=csv", "?summary=1&summary=1"} {
		coverageHTTP(t, f, f.admin, "GET", query, "", 400)
	}
	events, err := f.store.ListAuditFiltered(AuditFilter{
		Action: "inventory:coverage:set_machine_active",
		Status: "success",
		Limit:  100,
	})
	if err != nil {
		t.Fatal(err)
	}
	successes := 0
	for _, ev := range events {
		if ev.CommandSummary == "machine_id=srv active=true->false revision=2->3" || ev.CommandSummary == "machine_id=srv active=false->true revision=3->4" {
			successes++
		}
	}
	if successes != 2 {
		t.Fatal(successes)
	}
}

var assetCoverageOrderFixture = []struct {
	id       string
	frozenAt string
}{
	{"BL-2026-Q0", "2025-12-01T00:00:00.25Z"},
	{"BL-2026-Q1", "2026-01-05T10:00:00.25Z"},
	{"BL-2026-Q2", "2026-01-05T10:00:00.5Z"},
	{"BL-2026-Q3", "2026-02-01T00:00:00Z"},
	{"BL-2026-Q4a", "2026-03-01T00:00:00Z"},
	{"BL-2026-Q4b", "2026-03-01T00:00:00Z"},
}

var assetCoverageOrderWant = []string{"BL-2026-Q4b", "BL-2026-Q4a", "BL-2026-Q3", "BL-2026-Q2", "BL-2026-Q1", "BL-2026-Q0"}

func TestAssetCoverageBaselineOrder(t *testing.T) {
	f := newCoverageFixture(t)
	ctx := context.Background()
	for _, row := range assetCoverageOrderFixture {
		if _, err := f.store.Collection("assets").InsertOne(ctx, mongoCoverageBaselineDoc{
			ID:        "asset_coverage_baseline:" + row.id,
			Kind:      "asset_coverage_baseline",
			UpdatedAt: row.frozenAt,
			Baseline: mongoCoverageBaselineRecord{
				ID:       row.id,
				FrozenAt: row.frozenAt,
				FrozenBy: "qa",
				Snapshot: "[]",
			},
		}); err != nil {
			t.Fatalf("seed baseline %s: %v", row.id, err)
		}
	}
	report := coverageDecoded(t, coverageHTTP(t, f, f.admin, "GET", "", "", 200))
	reportIDs := make([]string, 0, len(report.Baselines))
	for _, baseline := range report.Baselines {
		reportIDs = append(reportIDs, baseline.ID)
	}
	if !reflect.DeepEqual(reportIDs, assetCoverageOrderWant) {
		t.Fatalf("coverage report listed baselines %v, want %v", reportIDs, assetCoverageOrderWant)
	}
	summary := coverageDecoded(t, coverageHTTP(t, f, f.admin, "GET", "?summary=1", "", 200))
	if summary.Baseline == nil || summary.Baseline.ID != assetCoverageOrderWant[0] {
		t.Fatalf("default baseline = %v, want %s", summary.Baseline, assetCoverageOrderWant[0])
	}
}
