package server

type monitorAlert struct {
	Opened    int64   `json:"opened_ms"`
	Ended     *int64  `json:"ended_ms"`
	State     string  `json:"state"`
	Threshold float64 `json:"threshold"`
	Duration  int     `json:"duration_seconds"`
}
type monitorSeries struct {
	DeviceID string         `json:"device_id,omitempty"`
	Metric   string         `json:"metric"`
	Unit     string         `json:"unit"`
	Latest   monitorPoint   `json:"latest"`
	Stale    bool           `json:"stale"`
	Points   []monitorPoint `json:"points"`
	Rule     *monitorRule   `json:"rule"`
	Alerts   []monitorAlert `json:"alerts"`
	// HasMore/NextAfterMs page one oversize window: each page keeps at most
	// monitorSeriesPageSize points so server memory stays bounded while the
	// client can still walk the complete series with ?after_ms=.
	HasMore     bool  `json:"has_more,omitempty"`
	NextAfterMs int64 `json:"next_after_ms,omitempty"`
}

// monitorSeriesPageSize bounds one sample page, not the readable window.
const monitorSeriesPageSize = 25000

// Drain and close the series cursor before issuing per-series queries on
// the same transaction: go-sql-driver/mysql rejects overlapping queries on
// one connection with "driver: bad connection" / busy-buffer errors.

func monitorStaleCutoff(at int64) int64 { return at - monitorGap.Milliseconds() }
