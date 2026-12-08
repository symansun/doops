package server

import (
	"context"
	"net/url"
	"testing"
	"time"
)

var (
	_ assetMonitorStore          = (*MongoGatewayStore)(nil)
	_ monitorOverviewExtrasStore = (*MongoGatewayStore)(nil)
)

func TestGatewayMongoAssetMonitorFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore
	auth := TokenAuth{Kind: TokenKindUser, UserID: "usr_1"}

	if _, err := nilStore.ReadAssetMonitor(ctx, auth, url.Values{}); err == nil {
		t.Fatal("nil ReadAssetMonitor must fail closed")
	}
	if err := nilStore.AuthorizeAssetMonitor(ctx, auth, monitorRequest{}, false); err == nil {
		t.Fatal("nil AuthorizeAssetMonitor must fail closed")
	}
	if _, _, err := nilStore.CommitAssetMonitorAction(ctx, auth, monitorRequest{}, false, nil, "", "", 0, 0); err == nil {
		t.Fatal("nil CommitAssetMonitorAction must fail closed")
	}
	if _, err := nilStore.ReadMonitorTrendBuckets(ctx, auth, true, 0, 1000, 4, "", ""); err == nil {
		t.Fatal("nil ReadMonitorTrendBuckets must fail closed")
	}

	empty := &MongoGatewayStore{}
	if _, err := empty.ReadAssetMonitor(ctx, auth, url.Values{}); err == nil {
		t.Fatal("empty ReadAssetMonitor must fail closed")
	}
	if err := empty.AuthorizeAssetMonitor(ctx, auth, monitorRequest{}, false); err == nil {
		t.Fatal("empty AuthorizeAssetMonitor must fail closed")
	}
	if _, _, err := empty.CommitAssetMonitorAction(ctx, auth, monitorRequest{}, false, nil, "", "", 0, 0); err == nil {
		t.Fatal("empty CommitAssetMonitorAction must fail closed")
	}
	if _, err := empty.ReadMonitorTrendBuckets(ctx, auth, true, 0, 1000, 4, "", ""); err == nil {
		t.Fatal("empty ReadMonitorTrendBuckets must fail closed")
	}
}

func TestGatewayMongoAssetMonitorAndOverviewExtrasIntegration(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	admin, err := store.CreateUserWithPassword(CreateUserRequest{Name: "mon-admin", Password: "AdminCanary!Pass9"})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("SetUserAdmin: %v", err)
	}
	if err := store.MarkAgentOnline(AgentStatus{
		Cluster:     "zheyin",
		Instance:    "admin",
		Generation:  9,
		ConnectedAt: now,
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("MarkAgentOnline: %v", err)
	}
	adminAuth := TokenAuth{Kind: TokenKindUser, UserID: admin.ID}

	if got := store.ResolveHostAssetID(ctx, "zheyin", "admin"); got != "admin" {
		t.Fatalf("ResolveHostAssetID fallback = %q, want admin", got)
	}

	t0 := now.Add(-20 * time.Second).UnixMilli()
	vLow := 1.0
	ingestReq := monitorRequest{
		Action:   "ingest",
		Cluster:  "zheyin",
		Instance: "admin",
	}
	out, hasEvents, err := store.CommitAssetMonitorAction(ctx, adminAuth, ingestReq, false, []monitorInput{
		{
			monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1"},
			Metric:       "cpu",
			Unit:         "cores",
			monitorPoint: monitorPoint{At: t0, Status: "ok", Value: &vLow},
		},
	}, "exporter", "", 0, 0)
	if err != nil || hasEvents || out["accepted"] != 1 {
		t.Fatalf("initial ingest = (%+v, %v, %v)", out, hasEvents, err)
	}

	thresh := 2.0
	ruleReq := monitorRequest{
		Action:       "rule",
		Cluster:      "zheyin",
		Instance:     "admin",
		monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1", Origin: "exporter"},
		Metric:       "cpu",
		monitorRule:  monitorRule{Threshold: &thresh, Duration: 5},
	}
	if _, _, err := store.CommitAssetMonitorAction(ctx, adminAuth, ruleReq, false, nil, "", "", 0, 0); err != nil {
		t.Fatalf("save rule: %v", err)
	}

	vHigh := 4.5
	t1 := now.Add(1 * time.Second).UnixMilli()
	t2 := now.Add(7 * time.Second).UnixMilli()
	if _, _, err := store.CommitAssetMonitorAction(ctx, adminAuth, ingestReq, false, []monitorInput{
		{monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1"}, Metric: "cpu", Unit: "cores", monitorPoint: monitorPoint{At: t1, Status: "ok", Value: &vHigh}},
	}, "exporter", "", 0, 0); err != nil {
		t.Fatalf("ingest breach start: %v", err)
	}
	_, openedEvents, err := store.CommitAssetMonitorAction(ctx, adminAuth, ingestReq, false, []monitorInput{
		{monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1"}, Metric: "cpu", Unit: "cores", monitorPoint: monitorPoint{At: t2, Status: "ok", Value: &vHigh}},
	}, "exporter", "", 0, 0)
	if err != nil || !openedEvents {
		t.Fatalf("ingest breach open = (%v, %v), want openedEvents=true", openedEvents, err)
	}

	openAlerts := store.ReadOpenThresholdAlerts(ctx, adminAuth, true, "zheyin")
	if len(openAlerts) != 1 || openAlerts[0].AssetID != "h-1" {
		t.Fatalf("ReadOpenThresholdAlerts = %+v", openAlerts)
	}
	summaryRaw, err := store.ReadAssetMonitor(ctx, adminAuth, url.Values{"view": {"alerts"}, "state": {"open"}})
	if err != nil {
		t.Fatalf("ReadAssetMonitor summary: %v", err)
	}
	summary := summaryRaw.(monitorSummary)
	if summary.Open != 1 || len(summary.Items) != 1 {
		t.Fatalf("unexpected monitorSummary: %+v", summary)
	}

	t3 := now.Add(12 * time.Second).UnixMilli()
	_, resolvedEvents, err := store.CommitAssetMonitorAction(ctx, adminAuth, ingestReq, false, []monitorInput{
		{monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1"}, Metric: "cpu", Unit: "cores", monitorPoint: monitorPoint{At: t3, Status: "ok", Value: &vLow}},
	}, "exporter", "", 0, 0)
	if err != nil || !resolvedEvents {
		t.Fatalf("ingest recovery = (%v, %v), want resolvedEvents=true", resolvedEvents, err)
	}
	if after := store.ReadOpenThresholdAlerts(ctx, adminAuth, true, "zheyin"); len(after) != 0 {
		t.Fatalf("expected 0 open alerts after recovery, got %+v", after)
	}

	collectReq := monitorRequest{Action: "collect", Mode: "host", Cluster: "zheyin", Instance: "admin"}
	t4 := now.Add(15 * time.Second).UnixMilli()
	if _, _, err := store.CommitAssetMonitorAction(ctx, adminAuth, collectReq, true, []monitorInput{
		{monitorAsset: monitorAsset{Type: "machine", AssetID: "h-1"}, Metric: "cpu", Unit: "cores", monitorPoint: monitorPoint{At: t4, Status: "ok", Value: &vHigh}},
	}, "agent_host", "", 9, 0); err != nil {
		t.Fatalf("native host collect bridge: %v", err)
	}
	snaps, err := store.ListLatestMonitorResourceSnapshots(ctx, adminAuth, true, "zheyin", "")
	if err != nil || len(snaps) == 0 {
		t.Fatalf("ListLatestMonitorResourceSnapshots = (%+v, %v)", snaps, err)
	}
	if buckets, err := store.ReadMonitorTrendBuckets(ctx, adminAuth, true, now.Add(-time.Minute).UnixMilli(), t4+1000, 4, "zheyin", ""); err != nil || len(buckets) != 4 {
		t.Fatalf("ReadMonitorTrendBuckets = (%+v, %v)", buckets, err)
	}
}
