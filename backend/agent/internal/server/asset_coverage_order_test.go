package server

import (
	"context"
	"reflect"
	"testing"
)

// assetCoverageOrderFixture exercises baseline ordering: a later month must
// come first, two freezes in the same second compare by their fractional part
// (RFC3339Nano trims trailing zeros, so ".5Z" and ".25Z" have different widths),
// and two baselines frozen at the exact same instant are separated by id descending.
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
