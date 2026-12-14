package server

import (
	"fmt"
	"strings"
	"time"
)

const monitorSeriesKey = `cluster=? AND instance=? AND type=? AND asset_id=? AND namespace=? AND origin=? AND metric=? AND device_id=?`

func monitorKey(req monitorRequest, a monitorAsset, origin, metric, device string) []any {
	return []any{req.Cluster, req.Instance, a.Type, a.AssetID, a.Namespace, origin, metric, device}
}

type monitorAlertClose struct {
	OpenedMs  int64
	Threshold float64
	Duration  int64
}

// monitorAlertEvent builds the outbound event for one alert transition. It is
// called inside the sample transaction so the alert row and its webhook event
// commit together or not at all.
func monitorAlertEvent(req monitorRequest, p monitorInput, seriesID int64, eventType string, closed monitorAlertClose, ended int64, actor string) (PlatformEvent, error) {
	at := ended
	if at == 0 {
		at = closed.OpenedMs
	}
	state := "opened"
	if strings.HasSuffix(eventType, ".resolved") {
		state = "resolved"
	}
	data := map[string]any{
		"cluster":          req.Cluster,
		"instance":         req.Instance,
		"series_id":        seriesID,
		"asset_type":       p.Type,
		"asset_id":         p.AssetID,
		"namespace":        p.Namespace,
		"metric":           p.Metric,
		"device_id":        p.DeviceID,
		"state":            state,
		"opened_ms":        closed.OpenedMs,
		"ended_ms":         ended,
		"threshold":        closed.Threshold,
		"duration_seconds": closed.Duration,
	}
	return newPlatformEvent(eventType, time.UnixMilli(at), actor, req.Cluster, req.Instance, "", data,
		fmt.Sprintf("monitor:%d:%d:%s", seriesID, closed.OpenedMs, state))
}

// Preserve the actual end of an incident if its source stopped before the rule edit/deletion.
