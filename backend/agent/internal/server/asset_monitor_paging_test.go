package server

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"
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
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	req := monitorRequest{Cluster: "prod", Instance: "k8s-a"}
	sample := monitorInput{
		monitorAsset: monitorAsset{Type: "app", AssetID: "order-api-0", Namespace: "orders", Origin: "k8s_top"},
		Metric:       "cpu", Unit: "cores",
		monitorPoint: monitorPoint{At: now - window + 1, Status: "ok", Value: &val},
	}
	if _, err := storeMonitorPoint(ctx, tx, req, sample, "k8s_top", admin.ID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("seed first sample: %v", err)
	}
	var seriesID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM asset_monitor_series WHERE cluster=? AND instance=? AND type=? AND asset_id=? AND metric=? AND device_id=''`,
		"prod", "k8s-a", "app", "order-api-0", "cpu").Scan(&seriesID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("read series id: %v", err)
	}
	const extra = monitorSeriesPageSize + 10
	for i := 0; i < extra; i++ {
		if _, err := tx.ExecContext(ctx, `INSERT INTO asset_monitor_samples(series_id,at_ms,status,value) VALUES(?,?,?,?)`,
			seriesID, now-window+1000+int64(i)*1000, "ok", val); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed sample %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed tx: %v", err)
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
		anyResult, err := store.readAssetMonitor(ctx, auth, values)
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
