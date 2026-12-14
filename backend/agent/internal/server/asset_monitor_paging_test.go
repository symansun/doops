package server

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// A 7d window can exceed 25k samples for one series. The read path must page
// it (?after_ms=) instead of rejecting it with 422, and walking every page must
// return every stored point exactly once.
func TestAssetMonitorSeriesPagesOversizeWindow(t *testing.T) {
	store, _ := openMetricTestStore(t)
	ctx := context.Background()
	admin, err := store.CreateUser("page-admin")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := store.SetUserAdmin(admin.ID, true); err != nil {
		t.Fatalf("promote admin: %v", err)
	}
	if err := store.MarkAgentOnline(AgentStatus{Cluster: "prod", Instance: "k8s-a", Generation: 1, ConnectedAt: time.Now().UTC(), Mode: "kubernetes"}); err != nil {
		t.Fatalf("mark agent online: %v", err)
	}
	now := time.Now().UnixMilli()
	window := monitorRanges["7d"].Milliseconds()
	val := 1.0
	req := monitorRequest{Cluster: "prod", Instance: "k8s-a"}
	sample := monitorInput{
		monitorAsset: monitorAsset{Type: "app", AssetID: "order-api-0", Namespace: "orders", Origin: "k8s_top"},
		Metric:       "cpu", Unit: "cores",
		monitorPoint: monitorPoint{At: now - window + 1, Status: "ok", Value: &val},
	}
	nowText := formatTime(time.Now().UTC())
	if _, err := store.storeMongoMonitorPoint(ctx, req, sample, "k8s_top", admin.ID, nowText); err != nil {
		t.Fatalf("seed first sample: %v", err)
	}
	var sDoc mongoAssetMonitorSeriesDoc
	if err := store.Collection("observations").FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: "prod"},
		{Key: "series.instance", Value: "k8s-a"},
		{Key: "series.type", Value: "app"},
		{Key: "series.asset_id", Value: "order-api-0"},
		{Key: "series.metric", Value: "cpu"},
		{Key: "series.device_id", Value: ""},
	}).Decode(&sDoc); err != nil {
		t.Fatalf("read series id: %v", err)
	}
	seriesID := sDoc.Series.ID
	const extra = monitorSeriesPageSize + 10
	const chunkSize = 5000
	for start := 0; start < extra; start += chunkSize {
		end := start + chunkSize
		if end > extra {
			end = extra
		}
		batch := make([]any, 0, end-start)
		for i := start; i < end; i++ {
			v := val
			batch = append(batch, mongoAssetMonitorSampleDoc{
				Kind:      "asset_monitor_sample",
				UpdatedAt: nowText,
				Sample: mongoAssetMonitorSampleRecord{
					SeriesID: seriesID,
					AtMs:     now - window + 1000 + int64(i)*1000,
					Status:   "ok",
					Value:    &v,
				},
			})
		}
		if _, err := store.Collection("observations").InsertMany(ctx, batch); err != nil {
			t.Fatalf("seed samples [%d..%d): %v", start, end, err)
		}
	}
	total := extra + 1

	tok, err := store.CreateToken(CreateTokenRequest{Kind: TokenKindUser, UserID: admin.ID, Name: "page-tok", ExpiresAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	auth := TokenAuth{UserID: admin.ID, TokenID: tok.ID, Kind: TokenKindUser}
	base := url.Values{
		"cluster": {"prod"}, "instance": {"k8s-a"},
		"type": {"app"}, "asset_id": {"order-api-0"}, "namespace": {"orders"}, "origin": {"k8s_top"},
		"metric": {"cpu"}, "range": {"7d"}, "end_ms": {strconv.FormatInt(now, 10)},
	}
	readSeries := func(values url.Values) monitorSeries {
		t.Helper()
		anyResult, err := store.ReadAssetMonitor(ctx, auth, values)
		if err != nil {
			t.Fatalf("readAssetMonitor(%v): %v", values, err)
		}
		m, _ := anyResult.(map[string]any)
		list, _ := m["series"].([]monitorSeries)
		if len(list) != 1 {
			t.Fatalf("series = %+v, want exactly the cpu series", list)
		}
		return list[0]
	}

	first := readSeries(base)
	if !first.HasMore || first.NextAfterMs <= 0 {
		t.Fatalf("first page must advertise more data: %+v", first)
	}
	if len(first.Points) != monitorSeriesPageSize {
		t.Fatalf("first page = %d points, want %d", len(first.Points), monitorSeriesPageSize)
	}
	seen := map[int64]bool{}
	for _, p := range first.Points {
		seen[p.At] = true
	}
	lastAt := first.Points[len(first.Points)-1].At
	pages := 1
	for first.HasMore {
		pageValues := url.Values{}
		for k, v := range base {
			pageValues[k] = append([]string(nil), v...)
		}
		pageValues.Set("device_id", "")
		pageValues.Set("after_ms", strconv.FormatInt(first.NextAfterMs, 10))
		page := readSeries(pageValues)
		pages++
		if len(page.Points) == 0 {
			t.Fatalf("empty page after %d", first.NextAfterMs)
		}
		for _, p := range page.Points {
			if p.At <= lastAt {
				t.Fatalf("page point %d not after previous page end %d", p.At, lastAt)
			}
			if seen[p.At] {
				t.Fatalf("duplicate point %d across pages", p.At)
			}
			seen[p.At] = true
		}
		lastAt = page.Points[len(page.Points)-1].At
		if page.HasMore && page.NextAfterMs <= first.NextAfterMs {
			t.Fatalf("cursor did not advance: %d -> %d", first.NextAfterMs, page.NextAfterMs)
		}
		first.HasMore = page.HasMore
		first.NextAfterMs = page.NextAfterMs
	}
	if len(seen) != total {
		t.Fatalf("paged points = %d, want all %d", len(seen), total)
	}
	if pages < 2 {
		t.Fatalf("expected at least two pages, got %d", pages)
	}
}
