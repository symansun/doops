package server

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	_ assetMonitorStore          = (*MongoGatewayStore)(nil)
	_ monitorOverviewExtrasStore = (*MongoGatewayStore)(nil)
)

const gatewayMongoAssetMonitorSeriesSeqDocID = "asset_monitor_series_seq"
const gatewayMongoMonitorSnapshotSeqDocID = "monitor_resource_snapshot_seq"

type mongoAssetMonitorSeriesRecord struct {
	ID        int64  `bson:"id"`
	Cluster   string `bson:"cluster"`
	Instance  string `bson:"instance"`
	Type      string `bson:"type"`
	AssetID   string `bson:"asset_id"`
	Namespace string `bson:"namespace"`
	Origin    string `bson:"origin"`
	Metric    string `bson:"metric"`
	DeviceID  string `bson:"device_id"`
}

type mongoAssetMonitorSeriesDoc struct {
	Kind      string                        `bson:"kind"`
	UpdatedAt string                        `bson:"updated_at"`
	Target    mongoResourceCatalogTarget    `bson:"target"`
	Series    mongoAssetMonitorSeriesRecord `bson:"series"`
}

type mongoAssetMonitorSampleRecord struct {
	SeriesID int64    `bson:"series_id"`
	AtMs     int64    `bson:"at_ms"`
	Status   string   `bson:"status"`
	Value    *float64 `bson:"value"`
}

type mongoAssetMonitorSampleDoc struct {
	Kind      string                        `bson:"kind"`
	UpdatedAt string                        `bson:"updated_at"`
	Sample    mongoAssetMonitorSampleRecord `bson:"sample"`
}

type mongoAssetMonitorRuleRecord struct {
	SeriesID        int64   `bson:"series_id"`
	Threshold       float64 `bson:"threshold"`
	DurationSeconds int64   `bson:"duration_seconds"`
	EffectiveMs     int64   `bson:"effective_ms"`
	FirstAboveMs    *int64  `bson:"first_above_ms"`
}

type mongoAssetMonitorRuleDoc struct {
	Kind      string                      `bson:"kind"`
	UpdatedAt string                      `bson:"updated_at"`
	Rule      mongoAssetMonitorRuleRecord `bson:"rule"`
}

type mongoAssetMonitorAlertRecord struct {
	SeriesID        int64   `bson:"series_id"`
	OpenedMs        int64   `bson:"opened_ms"`
	EndedMs         *int64  `bson:"ended_ms"`
	State           string  `bson:"state"`
	Threshold       float64 `bson:"threshold"`
	DurationSeconds int64   `bson:"duration_seconds"`
}

type mongoAssetMonitorAlertDoc struct {
	Kind      string                       `bson:"kind"`
	Status    string                       `bson:"status"`
	UpdatedAt string                       `bson:"updated_at"`
	Alert     mongoAssetMonitorAlertRecord `bson:"alert"`
}

func (s *MongoGatewayStore) nextAssetMonitorSequence(ctx context.Context, seqDocID, kind string) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	var seq struct {
		Seq int64 `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().
		SetUpsert(true).
		SetReturnDocument(options.After)
	err := s.Collection(gatewayMongoSchemaCollection).FindOneAndUpdate(
		ctx,
		bson.D{{Key: "_id", Value: seqDocID}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: int64(1)}}},
			{Key: "$set", Value: bson.D{
				{Key: "kind", Value: kind},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}},
		},
		opts,
	).Decode(&seq)
	if err != nil {
		return 0, err
	}
	if seq.Seq <= 0 {
		return 0, errors.New("gateway_mongodb_seq_invalid")
	}
	return seq.Seq, nil
}

func (s *MongoGatewayStore) AuthorizeAssetMonitor(ctx context.Context, auth TokenAuth, req monitorRequest, admin bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if !monitorID(req.Cluster) || !monitorID(req.Instance) || (req.ClusterID != "" && !monitorID(req.ClusterID)) {
		return monitorErr(400, "invalid_monitor_target")
	}
	action := "discover"
	if admin {
		action = "import"
	}
	if err := s.authorizeMongoInventory(ctx, auth, inventoryRequest{Action: action, Cluster: req.Cluster, Instance: req.Instance}); err != nil {
		return err
	}
	agentFilter := bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: req.Cluster},
		{Key: "target.instance", Value: req.Instance},
	}
	if req.Action != "" {
		agentFilter = append(agentFilter, bson.E{Key: "agent.archived_at", Value: ""})
	}
	agentCount, err := s.Collection("targets").CountDocuments(ctx, agentFilter, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if agentCount == 0 {
		return monitorErr(404, "monitor_target_unknown")
	}
	if req.ClusterID != "" {
		boundCount, err := s.Collection("assets").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "target.cluster", Value: req.Cluster},
			{Key: "target.instance", Value: req.Instance},
			{Key: "source.asset_id", Value: req.ClusterID},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if boundCount == 0 {
			return monitorErr(403, "monitor_source_outside_cluster")
		}
	}
	return nil
}

func (s *MongoGatewayStore) ReadAssetMonitor(ctx context.Context, auth TokenAuth, q url.Values) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if q.Has("view") {
		return s.readMongoMonitorSummary(ctx, auth, q)
	}
	for k, v := range q {
		switch k {
		case "cluster", "instance", "cluster_id", "namespace", "type", "asset_id", "origin", "metric", "device_id", "range", "end_ms", "after_ms":
		default:
			return nil, monitorErr(400, "invalid_monitor_query")
		}
		if len(v) != 1 {
			return nil, monitorErr(400, "invalid_monitor_query")
		}
	}
	req := monitorRequest{
		Cluster:      q.Get("cluster"),
		Instance:     q.Get("instance"),
		ClusterID:    q.Get("cluster_id"),
		monitorAsset: monitorAsset{Type: q.Get("type"), AssetID: q.Get("asset_id"), Namespace: q.Get("namespace"), Origin: q.Get("origin")},
		Metric:       q.Get("metric"),
		DeviceID:     q.Get("device_id"),
	}
	r := q.Get("range")
	if !q.Has("range") {
		r = "1h"
	}
	window, ok := monitorRanges[r]
	if !ok || (q.Has("device_id") && (req.Metric == "" || !validMonitorDevice(req.Metric, req.DeviceID))) || (req.Type != "" && !monitorKinds[req.Type]) || (req.Namespace != "" && !agentserver.InventoryNamespacePattern.MatchString(req.Namespace)) || (req.Origin != "" && !monitorOrigins[req.Origin]) || (req.Metric != "" && monitorUnits[req.Metric] == "") {
		return nil, monitorErr(400, "invalid_monitor_query")
	}
	if err := s.AuthorizeAssetMonitor(ctx, auth, req, false); err != nil {
		return nil, err
	}
	to := time.Now().UnixMilli()
	if q.Has("end_ms") {
		end, err := strconv.ParseInt(q.Get("end_ms"), 10, 64)
		if err != nil || end <= 0 || end > to || req.AssetID == "" {
			return nil, monitorErr(400, "invalid_monitor_window_end")
		}
		to = end
	}

	obs := s.Collection("observations")
	filter := bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: req.Cluster},
		{Key: "series.instance", Value: req.Instance},
	}
	if req.Type != "" {
		filter = append(filter, bson.E{Key: "series.type", Value: req.Type})
	}
	if q.Has("namespace") {
		filter = append(filter, bson.E{Key: "series.namespace", Value: req.Namespace})
	}
	if req.Origin != "" {
		filter = append(filter, bson.E{Key: "series.origin", Value: req.Origin})
	}
	if req.Metric != "" {
		filter = append(filter, bson.E{Key: "series.metric", Value: req.Metric})
	}
	if q.Has("device_id") {
		filter = append(filter, bson.E{Key: "series.device_id", Value: req.DeviceID})
	}

	var afterMs int64
	if q.Has("after_ms") {
		parsed, err := strconv.ParseInt(q.Get("after_ms"), 10, 64)
		if err != nil || parsed <= 0 || req.AssetID == "" || req.Metric == "" || !q.Has("device_id") {
			return nil, monitorErr(400, "invalid_monitor_query")
		}
		afterMs = parsed
	}
	if req.AssetID == "" {
		cursor, err := obs.Find(ctx, filter)
		if err != nil {
			return nil, err
		}
		defer cursor.Close(ctx)
		seen := map[monitorAsset]bool{}
		assets := []monitorAsset{}
		for cursor.Next(ctx) {
			var doc mongoAssetMonitorSeriesDoc
			if err := cursor.Decode(&doc); err != nil {
				return nil, err
			}
			a := monitorAsset{
				Type:      doc.Series.Type,
				AssetID:   doc.Series.AssetID,
				Namespace: doc.Series.Namespace,
				Origin:    doc.Series.Origin,
			}
			if !seen[a] {
				seen[a] = true
				assets = append(assets, a)
			}
		}
		if err := cursor.Err(); err != nil {
			return nil, err
		}
		sort.Slice(assets, func(i, j int) bool {
			if assets[i].Type != assets[j].Type {
				return assets[i].Type < assets[j].Type
			}
			if assets[i].Namespace != assets[j].Namespace {
				return assets[i].Namespace < assets[j].Namespace
			}
			if assets[i].AssetID != assets[j].AssetID {
				return assets[i].AssetID < assets[j].AssetID
			}
			return assets[i].Origin < assets[j].Origin
		})
		return map[string]any{"assets": assets}, nil
	}

	if !monitorValidAsset(req.monitorAsset) || req.Origin == "" {
		return nil, monitorErr(400, "monitor_detail_requires_type_asset_origin")
	}
	filter = append(filter,
		bson.E{Key: "series.asset_id", Value: req.AssetID},
		bson.E{Key: "series.namespace", Value: req.Namespace},
		bson.E{Key: "series.origin", Value: req.Origin},
	)
	cursor, err := obs.Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "series.metric", Value: 1}, {Key: "series.device_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var refs []mongoAssetMonitorSeriesRecord
	for cursor.Next(ctx) {
		var doc mongoAssetMonitorSeriesDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		refs = append(refs, doc.Series)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}

	from := to - window.Milliseconds()
	list := make([]monitorSeries, 0, len(refs))
	for _, ref := range refs {
		series, found, err := s.readMongoMonitorSeries(ctx, ref.ID, ref.Metric, from, to, afterMs)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		series.DeviceID = ref.DeviceID
		list = append(list, series)
	}
	return map[string]any{
		"from_ms":    from,
		"to_ms":      to,
		"max_gap_ms": monitorGap.Milliseconds(),
		"asset":      req.monitorAsset,
		"series":     list,
	}, nil
}

func (s *MongoGatewayStore) readMongoMonitorSeries(ctx context.Context, seriesID int64, metric string, from, to, afterMs int64) (monitorSeries, bool, error) {
	obs := s.Collection("observations")
	out := monitorSeries{
		Metric: metric,
		Unit:   monitorUnits[metric],
		Points: []monitorPoint{},
		Alerts: []monitorAlert{},
	}

	var latestDoc mongoAssetMonitorSampleDoc
	err := obs.FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "sample.series_id", Value: seriesID},
			{Key: "sample.at_ms", Value: bson.D{{Key: "$lte", Value: to}}},
		},
		options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
	).Decode(&latestDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	out.Latest = monitorPoint{
		At:     latestDoc.Sample.AtMs,
		Status: latestDoc.Sample.Status,
		Value:  latestDoc.Sample.Value,
	}
	out.Stale = out.Latest.Status != "not_applicable" && out.Latest.At < monitorStaleCutoff(to)

	pointCur, err := obs.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "sample.series_id", Value: seriesID},
			{Key: "sample.at_ms", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}, {Key: "$gt", Value: afterMs}}},
		},
		options.Find().SetSort(bson.D{{Key: "sample.at_ms", Value: 1}}).SetLimit(monitorSeriesPageSize+1),
	)
	if err != nil {
		return out, false, err
	}
	defer pointCur.Close(ctx)
	for pointCur.Next(ctx) {
		var pDoc mongoAssetMonitorSampleDoc
		if err := pointCur.Decode(&pDoc); err != nil {
			return out, false, err
		}
		out.Points = append(out.Points, monitorPoint{
			At:     pDoc.Sample.AtMs,
			Status: pDoc.Sample.Status,
			Value:  pDoc.Sample.Value,
		})
	}
	if err := pointCur.Err(); err != nil {
		return out, false, err
	}
	if len(out.Points) > monitorSeriesPageSize {
		out.Points = out.Points[:monitorSeriesPageSize]
		out.HasMore = true
		out.NextAfterMs = out.Points[len(out.Points)-1].At
	}

	var ruleDoc mongoAssetMonitorRuleDoc
	rErr := obs.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_rule"},
		{Key: "rule.series_id", Value: seriesID},
	}).Decode(&ruleDoc)
	if rErr == nil {
		thresh := ruleDoc.Rule.Threshold
		out.Rule = &monitorRule{Threshold: &thresh, Duration: int(ruleDoc.Rule.DurationSeconds)}
	} else if !errors.Is(rErr, mongo.ErrNoDocuments) {
		return out, false, rErr
	}

	alertCur, err := obs.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_alert"},
			{Key: "alert.series_id", Value: seriesID},
			{Key: "alert.opened_ms", Value: bson.D{{Key: "$lte", Value: to}}},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "alert.ended_ms", Value: nil}},
				bson.D{{Key: "alert.ended_ms", Value: bson.D{{Key: "$gte", Value: from}}}},
			}},
		},
		options.Find().SetSort(bson.D{{Key: "alert.opened_ms", Value: -1}}),
	)
	if err != nil {
		return out, false, err
	}
	defer alertCur.Close(ctx)
	for alertCur.Next(ctx) {
		var aDoc mongoAssetMonitorAlertDoc
		if err := alertCur.Decode(&aDoc); err != nil {
			return out, false, err
		}
		a := monitorAlert{
			Opened:    aDoc.Alert.OpenedMs,
			Ended:     aDoc.Alert.EndedMs,
			State:     aDoc.Alert.State,
			Threshold: aDoc.Alert.Threshold,
			Duration:  int(aDoc.Alert.DurationSeconds),
		}
		if a.Ended != nil && *a.Ended > to {
			a.Ended = nil
			a.State = "open"
		}
		if a.State == "open" && out.Stale {
			end := out.Latest.At + monitorGap.Milliseconds()
			a.State = "interrupted"
			a.Ended = &end
			if end < from {
				continue
			}
		}
		out.Alerts = append(out.Alerts, a)
	}
	if err := alertCur.Err(); err != nil {
		return out, false, err
	}
	return out, true, nil
}

func (s *MongoGatewayStore) readMongoMonitorSummary(ctx context.Context, auth TokenAuth, q url.Values) (monitorSummary, error) {
	now := time.Now().UnixMilli()
	result := monitorSummary{To: now, PageSize: monitorAlertPageSize, Items: []monitorIncident{}}
	for k, v := range q {
		if (k != "view" && k != "cluster_id" && k != "state" && k != "page") || len(v) != 1 {
			return result, monitorErr(400, "invalid_monitor_summary_query")
		}
	}
	state := q.Get("state")
	if q.Get("view") != "alerts" || (q.Has("state") && state != "open" && state != "missing") || (q.Has("cluster_id") && !monitorID(q.Get("cluster_id"))) {
		return result, monitorErr(400, "invalid_monitor_summary_query")
	}
	page := int64(1)
	if q.Has("page") {
		n, err := strconv.ParseInt(q.Get("page"), 10, 32)
		if err != nil || n < 1 || state == "" {
			return result, monitorErr(400, "invalid_monitor_summary_page")
		}
		page = n
	}

	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return result, err
	}
	if !active {
		return result, nil
	}

	clusterSources := map[string]bool{}
	if q.Has("cluster_id") {
		cCur, err := s.Collection("assets").Find(ctx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "source.asset_id", Value: q.Get("cluster_id")},
		})
		if err != nil {
			return result, err
		}
		for cCur.Next(ctx) {
			var doc mongoClusterSourceDoc
			if cCur.Decode(&doc) == nil {
				clusterSources[tunnelKey(doc.Source.Cluster, doc.Source.Instance)] = true
			}
		}
		cCur.Close(ctx)
	}

	var grants []mongoScopeGrantRecord
	if !isAdmin {
		gCur, err := s.Collection("targets").Find(ctx, bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: auth.UserID},
		})
		if err != nil {
			return result, err
		}
		for gCur.Next(ctx) {
			var gDoc mongoTargetAggregateDoc
			if gCur.Decode(&gDoc) == nil {
				grants = append(grants, gDoc.Grant)
			}
		}
		gCur.Close(ctx)
	}
	canAccess := func(cluster, instance string) bool {
		if q.Has("cluster_id") && !clusterSources[tunnelKey(cluster, instance)] {
			return false
		}
		if isAdmin {
			return true
		}
		for _, g := range grants {
			if (g.Cluster == "*" || g.Cluster == cluster) && (g.Instance == "*" || g.Instance == instance) {
				return true
			}
		}
		return false
	}

	aCur, err := s.Collection("targets").Find(ctx, bson.D{{Key: "kind", Value: "agent_status"}})
	if err != nil {
		return result, err
	}
	sources := map[string]string{}
	for aCur.Next(ctx) {
		var aDoc mongoTargetAggregateDoc
		if err := aCur.Decode(&aDoc); err != nil {
			aCur.Close(ctx)
			return result, err
		}
		if canAccess(aDoc.Agent.Cluster, aDoc.Agent.Instance) {
			sources[tunnelKey(aDoc.Agent.Cluster, aDoc.Agent.Instance)] = aDoc.Agent.Status
		}
	}
	if err := aCur.Err(); err != nil {
		aCur.Close(ctx)
		return result, err
	}
	aCur.Close(ctx)
	result.Sources = len(sources)
	if result.Sources == 0 {
		return result, nil
	}

	obs := s.Collection("observations")
	sCur, err := obs.Find(
		ctx,
		bson.D{{Key: "kind", Value: "asset_monitor_series"}},
		options.Find().SetSort(bson.D{{Key: "series.id", Value: 1}}),
	)
	if err != nil {
		return result, err
	}
	defer sCur.Close(ctx)

	hasSeries := map[string]bool{}
	openAlertsBySeries := map[int64]int64{}
	alCur, err := obs.Find(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_alert"},
		{Key: "alert.state", Value: "open"},
	})
	if err != nil {
		return result, err
	}
	for alCur.Next(ctx) {
		var aDoc mongoAssetMonitorAlertDoc
		if alCur.Decode(&aDoc) == nil {
			openAlertsBySeries[aDoc.Alert.SeriesID] = aDoc.Alert.OpenedMs
		}
	}
	alCur.Close(ctx)

	cutoff := monitorStaleCutoff(now)
	matched := []monitorIncident{}
	for sCur.Next(ctx) {
		var doc mongoAssetMonitorSeriesDoc
		if err := sCur.Decode(&doc); err != nil {
			return result, err
		}
		k := tunnelKey(doc.Series.Cluster, doc.Series.Instance)
		conn, ok := sources[k]
		if !ok {
			continue
		}
		hasSeries[k] = true

		var latestDoc mongoAssetMonitorSampleDoc
		lErr := obs.FindOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "asset_monitor_sample"},
				{Key: "sample.series_id", Value: doc.Series.ID},
			},
			options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
		).Decode(&latestDoc)
		if errors.Is(lErr, mongo.ErrNoDocuments) {
			continue
		}
		if lErr != nil {
			return result, lErr
		}

		openedMs, hasOpenAlert := openAlertsBySeries[doc.Series.ID]
		var reason string
		switch {
		case latestDoc.Sample.Status == "not_applicable":
			reason = ""
		case latestDoc.Sample.Status == "missing":
			reason = "missing"
		case latestDoc.Sample.AtMs < cutoff:
			reason = "stale"
		case hasOpenAlert:
			reason = "threshold"
		}
		var itemState string
		switch reason {
		case "threshold":
			itemState = "open"
			result.Open++
		case "stale", "missing":
			itemState = "missing"
			result.Missing++
		}
		if state != "" && itemState == state {
			var openedPtr *int64
			if hasOpenAlert {
				v := openedMs
				openedPtr = &v
			}
			matched = append(matched, monitorIncident{
				monitorAsset: monitorAsset{
					Type:      doc.Series.Type,
					AssetID:   doc.Series.AssetID,
					Namespace: doc.Series.Namespace,
					Origin:    doc.Series.Origin,
				},
				Cluster:    doc.Series.Cluster,
				Instance:   doc.Series.Instance,
				Connection: conn,
				Metric:     doc.Series.Metric,
				DeviceID:   doc.Series.DeviceID,
				State:      itemState,
				Reason:     reason,
				At:         latestDoc.Sample.AtMs,
				Opened:     openedPtr,
			})
		}
	}
	if err := sCur.Err(); err != nil {
		return result, err
	}

	for k := range sources {
		if !hasSeries[k] {
			result.Unmonitored++
		}
	}
	if state == "" {
		return result, nil
	}
	start := int((page - 1) * monitorAlertPageSize)
	if start < len(matched) {
		end := start + monitorAlertPageSize
		if end > len(matched) {
			end = len(matched)
		}
		result.Items = matched[start:end]
	}
	return result, nil
}

func (s *MongoGatewayStore) CommitAssetMonitorAction(
	ctx context.Context,
	auth TokenAuth,
	req monitorRequest,
	samples []monitorInput,
	origin string,
	auditID int64,
) (map[string]any, bool, error) {
	if s == nil || s.database == nil {
		return nil, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	var events []PlatformEvent
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		events = nil
		if err := s.AuthorizeAssetMonitor(txCtx, auth, req, true); err != nil {
			return err
		}

		now := time.Now().UTC()
		nowMs := now.UnixMilli()
		nowText := formatTime(now)

		switch req.Action {
		case "rule":
			ev, err := s.saveMongoMonitorRule(txCtx, req, nowMs, nowText, auth.UserID)
			if err != nil {
				return err
			}
			events = append(events, ev...)
		case "delete_rule":
			ev, err := s.deleteMongoMonitorRule(txCtx, req, nowMs, auth.UserID)
			if err != nil {
				return err
			}
			events = append(events, ev...)
		default:
			for _, p := range samples {
				ev, err := s.storeMongoMonitorPoint(txCtx, req, p, origin, auth.UserID, nowText)
				if err != nil {
					return err
				}
				events = append(events, ev...)
			}
		}

		for _, ev := range events {
			if _, _, err := s.enqueuePlatformEventInContext(txCtx, ev); err != nil {
				return err
			}
		}
		if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	out := map[string]any{"action": req.Action, "accepted": len(samples)}
	return out, len(events) > 0, nil
}

func mongoMonitorSeriesFilter(req monitorRequest, a monitorAsset, origin, metric, device string) bson.D {
	return bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: req.Cluster},
		{Key: "series.instance", Value: req.Instance},
		{Key: "series.type", Value: a.Type},
		{Key: "series.asset_id", Value: a.AssetID},
		{Key: "series.namespace", Value: a.Namespace},
		{Key: "series.origin", Value: origin},
		{Key: "series.metric", Value: metric},
		{Key: "series.device_id", Value: device},
	}
}

func (s *MongoGatewayStore) closeMongoMonitorAlert(ctx context.Context, seriesID, at int64, state, nowText string) (monitorAlertClose, bool, error) {
	obs := s.Collection("observations")
	var doc mongoAssetMonitorAlertDoc
	err := obs.FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_alert"},
			{Key: "alert.series_id", Value: seriesID},
			{Key: "alert.state", Value: "open"},
		},
		options.FindOne().SetSort(bson.D{{Key: "alert.opened_ms", Value: -1}}),
	).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return monitorAlertClose{}, false, nil
	}
	if err != nil {
		return monitorAlertClose{}, false, err
	}
	closed := monitorAlertClose{
		OpenedMs:  doc.Alert.OpenedMs,
		Threshold: doc.Alert.Threshold,
		Duration:  doc.Alert.DurationSeconds,
	}
	res, err := obs.UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_alert"},
			{Key: "alert.series_id", Value: seriesID},
			{Key: "alert.state", Value: "open"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: state},
			{Key: "updated_at", Value: nowText},
			{Key: "alert.ended_ms", Value: at},
			{Key: "alert.state", Value: state},
		}}},
	)
	if err != nil {
		return closed, false, err
	}
	return closed, res.ModifiedCount > 0, nil
}

func (s *MongoGatewayStore) closeMongoRuleReconfiguredAlert(ctx context.Context, req monitorRequest, seriesID, at int64, actor, nowText string) ([]PlatformEvent, error) {
	obs := s.Collection("observations")
	var latestDoc mongoAssetMonitorSampleDoc
	hasLatest := false
	err := obs.FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "sample.series_id", Value: seriesID},
		},
		options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
	).Decode(&latestDoc)
	if err == nil {
		hasLatest = true
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	ended, state := at, "reconfigured"
	if hasLatest && at-latestDoc.Sample.AtMs > monitorGap.Milliseconds() {
		ended, state = latestDoc.Sample.AtMs+monitorGap.Milliseconds(), "interrupted"
	}
	closed, ok, err := s.closeMongoMonitorAlert(ctx, seriesID, ended, state, nowText)
	if err != nil || !ok {
		return nil, err
	}
	p := monitorInput{monitorAsset: req.monitorAsset, Metric: req.Metric, DeviceID: req.DeviceID}
	ev, err := monitorAlertEvent(req, p, seriesID, "monitor.alert.resolved", closed, ended, actor)
	if err != nil {
		return nil, err
	}
	return []PlatformEvent{ev}, nil
}

func (s *MongoGatewayStore) saveMongoMonitorRule(ctx context.Context, req monitorRequest, at int64, nowText, actor string) ([]PlatformEvent, error) {
	obs := s.Collection("observations")
	var sDoc mongoAssetMonitorSeriesDoc
	err := obs.FindOne(ctx, mongoMonitorSeriesFilter(req, req.monitorAsset, req.Origin, req.Metric, req.DeviceID)).Decode(&sDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, monitorErr(404, "monitor_series_not_found")
	}
	if err != nil {
		return nil, err
	}

	var existing mongoAssetMonitorRuleDoc
	findErr := obs.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_rule"},
		{Key: "rule.series_id", Value: sDoc.Series.ID},
	}).Decode(&existing)
	changed := false
	if errors.Is(findErr, mongo.ErrNoDocuments) {
		doc := mongoAssetMonitorRuleDoc{
			Kind:      "asset_monitor_rule",
			UpdatedAt: nowText,
			Rule: mongoAssetMonitorRuleRecord{
				SeriesID:        sDoc.Series.ID,
				Threshold:       *req.Threshold,
				DurationSeconds: int64(req.Duration),
				EffectiveMs:     at,
				FirstAboveMs:    nil,
			},
		}
		if _, err := obs.InsertOne(ctx, doc); err != nil {
			return nil, err
		}
		changed = true
	} else if findErr != nil {
		return nil, findErr
	} else if existing.Rule.Threshold != *req.Threshold || existing.Rule.DurationSeconds != int64(req.Duration) {
		if _, err := obs.UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "asset_monitor_rule"},
				{Key: "rule.series_id", Value: sDoc.Series.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "rule.threshold", Value: *req.Threshold},
				{Key: "rule.duration_seconds", Value: int64(req.Duration)},
				{Key: "rule.effective_ms", Value: at},
				{Key: "rule.first_above_ms", Value: nil},
			}}},
		); err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return nil, nil
	}
	return s.closeMongoRuleReconfiguredAlert(ctx, req, sDoc.Series.ID, at, actor, nowText)
}

func (s *MongoGatewayStore) deleteMongoMonitorRule(ctx context.Context, req monitorRequest, at int64, actor string) ([]PlatformEvent, error) {
	obs := s.Collection("observations")
	var sDoc mongoAssetMonitorSeriesDoc
	err := obs.FindOne(ctx, mongoMonitorSeriesFilter(req, req.monitorAsset, req.Origin, req.Metric, req.DeviceID)).Decode(&sDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, monitorErr(404, "monitor_series_not_found")
	}
	if err != nil {
		return nil, err
	}
	res, err := obs.DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_rule"},
		{Key: "rule.series_id", Value: sDoc.Series.ID},
	})
	if err != nil || res.DeletedCount == 0 {
		return nil, err
	}
	return s.closeMongoRuleReconfiguredAlert(ctx, req, sDoc.Series.ID, at, actor, formatTime(time.Now().UTC()))
}

func floatPtrEqual(a, b *float64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (s *MongoGatewayStore) storeMongoMonitorPoint(ctx context.Context, req monitorRequest, p monitorInput, origin, actor, nowText string) ([]PlatformEvent, error) {
	obs := s.Collection("observations")
	seriesFilter := mongoMonitorSeriesFilter(req, p.monitorAsset, origin, p.Metric, p.DeviceID)
	var sDoc mongoAssetMonitorSeriesDoc
	err := obs.FindOne(ctx, seriesFilter).Decode(&sDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		id, seqErr := s.nextAssetMonitorSequence(ctx, gatewayMongoAssetMonitorSeriesSeqDocID, "asset_monitor_series_seq")
		if seqErr != nil {
			return nil, seqErr
		}
		sDoc = mongoAssetMonitorSeriesDoc{
			Kind:      "asset_monitor_series",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: req.Cluster, Instance: req.Instance},
			Series: mongoAssetMonitorSeriesRecord{
				ID:        id,
				Cluster:   req.Cluster,
				Instance:  req.Instance,
				Type:      p.Type,
				AssetID:   p.AssetID,
				Namespace: p.Namespace,
				Origin:    origin,
				Metric:    p.Metric,
				DeviceID:  p.DeviceID,
			},
		}
		if _, insErr := obs.InsertOne(ctx, sDoc); insErr != nil {
			if mongo.IsDuplicateKeyError(insErr) {
				if reErr := obs.FindOne(ctx, seriesFilter).Decode(&sDoc); reErr != nil {
					return nil, reErr
				}
			} else {
				return nil, insErr
			}
		}
	} else if err != nil {
		return nil, err
	}

	var latestSample mongoAssetMonitorSampleDoc
	hasLast := false
	err = obs.FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "sample.series_id", Value: sDoc.Series.ID},
		},
		options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
	).Decode(&latestSample)
	if err == nil {
		hasLast = true
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	if hasLast && p.At <= latestSample.Sample.AtMs {
		var exactDoc mongoAssetMonitorSampleDoc
		eErr := obs.FindOne(ctx, bson.D{
			{Key: "kind", Value: "asset_monitor_sample"},
			{Key: "sample.series_id", Value: sDoc.Series.ID},
			{Key: "sample.at_ms", Value: p.At},
		}).Decode(&exactDoc)
		if eErr == nil && exactDoc.Sample.Status == p.Status && floatPtrEqual(exactDoc.Sample.Value, p.Value) {
			return nil, nil
		}
		return nil, monitorErr(409, "monitor_sample_conflict")
	}

	if _, err := obs.InsertOne(ctx, mongoAssetMonitorSampleDoc{
		Kind:      "asset_monitor_sample",
		UpdatedAt: nowText,
		Sample: mongoAssetMonitorSampleRecord{
			SeriesID: sDoc.Series.ID,
			AtMs:     p.At,
			Status:   p.Status,
			Value:    p.Value,
		},
	}); err != nil {
		return nil, err
	}

	var ruleDoc mongoAssetMonitorRuleDoc
	rErr := obs.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_rule"},
		{Key: "rule.series_id", Value: sDoc.Series.ID},
	}).Decode(&ruleDoc)
	if errors.Is(rErr, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if rErr != nil || p.At < ruleDoc.Rule.EffectiveMs {
		return nil, rErr
	}

	var events []PlatformEvent
	threshold := ruleDoc.Rule.Threshold
	duration := ruleDoc.Rule.DurationSeconds
	since := ruleDoc.Rule.FirstAboveMs
	gap := hasLast && p.At-latestSample.Sample.AtMs > monitorGap.Milliseconds()
	if gap || p.Status != "ok" {
		ended := p.At
		if gap {
			ended = latestSample.Sample.AtMs + monitorGap.Milliseconds()
		}
		if closed, ok, err := s.closeMongoMonitorAlert(ctx, sDoc.Series.ID, ended, "interrupted", nowText); err != nil {
			return nil, err
		} else if ok {
			ev, err := monitorAlertEvent(req, p, sDoc.Series.ID, "monitor.alert.resolved", closed, ended, actor)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		}
		since = nil
	}
	if p.Status == "ok" && *p.Value > threshold {
		if since == nil {
			v := p.At
			since = &v
		}
		if p.At-*since >= duration*1000 {
			openCnt, err := obs.CountDocuments(ctx, bson.D{
				{Key: "kind", Value: "asset_monitor_alert"},
				{Key: "alert.series_id", Value: sDoc.Series.ID},
				{Key: "alert.state", Value: "open"},
			}, options.Count().SetLimit(1))
			if err != nil {
				return nil, err
			}
			if openCnt == 0 {
				_, err := obs.InsertOne(ctx, mongoAssetMonitorAlertDoc{
					Kind:      "asset_monitor_alert",
					Status:    "open",
					UpdatedAt: nowText,
					Alert: mongoAssetMonitorAlertRecord{
						SeriesID:        sDoc.Series.ID,
						OpenedMs:        p.At,
						EndedMs:         nil,
						State:           "open",
						Threshold:       threshold,
						DurationSeconds: duration,
					},
				})
				if err != nil {
					// MySQL asset_monitor_one_open rejects a second open row and the
					// writer uses INSERT IGNORE. A duplicate here is the same rejection.
					if !mongo.IsDuplicateKeyError(err) {
						return nil, err
					}
				} else {
					ev, err := monitorAlertEvent(req, p, sDoc.Series.ID, "monitor.alert.opened", monitorAlertClose{OpenedMs: p.At, Threshold: threshold, Duration: duration}, p.At, actor)
					if err != nil {
						return nil, err
					}
					events = append(events, ev)
				}
			}
		}
	} else {
		since = nil
		if closed, ok, err := s.closeMongoMonitorAlert(ctx, sDoc.Series.ID, p.At, "recovered", nowText); err != nil {
			return nil, err
		} else if ok {
			ev, err := monitorAlertEvent(req, p, sDoc.Series.ID, "monitor.alert.resolved", closed, p.At, actor)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		}
	}

	if _, err := obs.UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_rule"},
			{Key: "rule.series_id", Value: sDoc.Series.ID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: nowText},
			{Key: "rule.first_above_ms", Value: since},
		}}},
	); err != nil {
		return nil, err
	}
	return events, nil
}

func (s *MongoGatewayStore) insertMongoResourceSnapshot(ctx context.Context, snap monitorResourceSnapshot, now time.Time) error {
	seq, err := s.nextAssetMonitorSequence(ctx, gatewayMongoMonitorSnapshotSeqDocID, "monitor_snapshot_seq")
	if err != nil {
		return err
	}
	_, err = s.Collection("runs").InsertOne(ctx, buildMongoMonitorSnapshotDoc("", seq, snap, now))
	return err
}

func (s *MongoGatewayStore) EnrichMonitorResourceIssues(ctx context.Context, resources []monitorResourceSnapshot) {
	if s == nil || s.database == nil || len(resources) == 0 {
		return
	}
	runIDSet := map[string]struct{}{}
	runIDs := make([]string, 0)
	for _, r := range resources {
		if r.RunID == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(r.Status)) {
		case "warning", "critical", "error", "failed":
			if _, seen := runIDSet[r.RunID]; !seen {
				runIDSet[r.RunID] = struct{}{}
				runIDs = append(runIDs, r.RunID)
			}
		}
	}
	if len(runIDs) == 0 {
		return
	}
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run_item"},
			{Key: "item.run_id", Value: bson.D{{Key: "$in", Value: runIDs}}},
		},
		options.Find().SetSort(bson.D{{Key: "item.seq", Value: -1}}),
	)
	if err != nil {
		return
	}
	defer cursor.Close(ctx)

	type itemFindings struct {
		issues []monitorResourceIssue
		reason string
	}
	byAssetKey := map[string]itemFindings{}
	byStrategyKey := map[string]itemFindings{}
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			continue
		}
		it := doc.Item
		abnormal := make([]monitorResourceIssue, 0)
		for _, c := range it.Checks {
			st := strings.ToLower(strings.TrimSpace(c.Status))
			if st != "warning" && st != "critical" && st != "error" && st != "failed" {
				continue
			}
			abnormal = append(abnormal, monitorResourceIssue{
				ID:       strings.TrimSpace(c.ID),
				Name:     strings.TrimSpace(c.Name),
				Category: strings.ToLower(strings.TrimSpace(c.Category)),
				Status:   st,
				Value:    truncateMonitorIssueText(strings.TrimSpace(c.Value), 80),
				Detail:   truncateMonitorIssueText(strings.TrimSpace(c.Detail), 160),
			})
		}
		sort.SliceStable(abnormal, func(i, j int) bool {
			return monitorIssueSeverityRank(abnormal[i].Status) < monitorIssueSeverityRank(abnormal[j].Status)
		})
		if len(abnormal) > 6 {
			abnormal = abnormal[:6]
		}
		f := itemFindings{issues: abnormal, reason: strings.TrimSpace(it.Reason)}
		assetKey := it.RunID + "\x00" + it.Cluster + "\x00" + it.Instance + "\x00" + it.AssetID
		if _, exists := byAssetKey[assetKey]; !exists {
			byAssetKey[assetKey] = f
		}
		if it.Strategy != "" {
			stratKey := it.RunID + "\x00" + it.Cluster + "\x00" + it.Instance + "\x00" + it.Strategy
			if _, exists := byStrategyKey[stratKey]; !exists {
				byStrategyKey[stratKey] = f
			}
		}
	}

	for i := range resources {
		r := &resources[i]
		if r.RunID == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(r.Status)) {
		case "warning", "critical", "error", "failed":
		default:
			continue
		}
		assetKey := r.RunID + "\x00" + r.Cluster + "\x00" + r.Instance + "\x00" + r.AssetID
		f, ok := byAssetKey[assetKey]
		if !ok && r.Strategy != "" {
			stratKey := r.RunID + "\x00" + r.Cluster + "\x00" + r.Instance + "\x00" + r.Strategy
			f, ok = byStrategyKey[stratKey]
		}
		if !ok {
			continue
		}
		if len(f.issues) > 0 {
			r.Issues = f.issues
		}
		r.IssueSummary = formatMonitorResourceIssueSummary(f.issues, f.reason)
	}
}

func (s *MongoGatewayStore) ReadOpenThresholdAlerts(ctx context.Context, auth TokenAuth, isAdmin bool, clusterFilter string) []monitorOpenThresholdAlert {
	out := []monitorOpenThresholdAlert{}
	if s == nil || s.database == nil {
		return out
	}
	obs := s.Collection("observations")
	sFilter := bson.D{{Key: "kind", Value: "asset_monitor_series"}}
	if clusterFilter != "" {
		sFilter = append(sFilter, bson.E{Key: "series.cluster", Value: clusterFilter})
	}
	sCur, err := obs.Find(ctx, sFilter)
	if err != nil {
		return out
	}
	seriesByID := map[int64]mongoAssetMonitorSeriesRecord{}
	for sCur.Next(ctx) {
		var sDoc mongoAssetMonitorSeriesDoc
		if sCur.Decode(&sDoc) == nil {
			seriesByID[sDoc.Series.ID] = sDoc.Series
		}
	}
	sCur.Close(ctx)
	if len(seriesByID) == 0 {
		return out
	}

	aCur, err := obs.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_monitor_alert"},
			{Key: "alert.state", Value: "open"},
		},
		options.Find().SetSort(bson.D{{Key: "alert.opened_ms", Value: -1}}),
	)
	if err != nil {
		return out
	}
	defer aCur.Close(ctx)
	targetCache := map[string]bool{}
	for aCur.Next(ctx) {
		var aDoc mongoAssetMonitorAlertDoc
		if aCur.Decode(&aDoc) != nil {
			continue
		}
		ser, ok := seriesByID[aDoc.Alert.SeriesID]
		if !ok {
			continue
		}
		if !isAdmin {
			k := ser.Cluster + "\x00" + ser.Instance
			allowed, cached := targetCache[k]
			if !cached {
				allowed, _ = s.userHasGrantInContext(ctx, auth.UserID, ser.Cluster, ser.Instance)
				targetCache[k] = allowed
			}
			if !allowed {
				continue
			}
		}
		out = append(out, monitorOpenThresholdAlert{
			Cluster:         ser.Cluster,
			Instance:        ser.Instance,
			AssetType:       ser.Type,
			AssetID:         ser.AssetID,
			Namespace:       ser.Namespace,
			Origin:          ser.Origin,
			Metric:          ser.Metric,
			DeviceID:        ser.DeviceID,
			Threshold:       aDoc.Alert.Threshold,
			DurationSeconds: int(aDoc.Alert.DurationSeconds),
			OpenedMs:        aDoc.Alert.OpenedMs,
		})
		if len(out) >= 50 {
			break
		}
	}
	return out
}

func (s *MongoGatewayStore) ReadMonitorTrendBuckets(
	ctx context.Context, auth TokenAuth, isAdmin bool, fromMs, toMs int64, bucketCount int, clusterFilter, kindFilter string,
) ([]monitorTrendBucket, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	out := make([]monitorTrendBucket, bucketCount)
	span := toMs - fromMs
	if span <= 0 {
		span = 1
	}
	for i := 0; i < bucketCount; i++ {
		out[i] = monitorTrendBucket{
			StartMs: fromMs + (span*int64(i))/int64(bucketCount),
			EndMs:   fromMs + (span*int64(i+1))/int64(bucketCount),
		}
	}

	filter := bson.D{
		{Key: "kind", Value: "monitor_resource_snapshot"},
		{Key: "snap.collected_at_ms", Value: bson.D{
			{Key: "$gte", Value: fromMs},
			{Key: "$lte", Value: toMs},
		}},
	}
	if clusterFilter != "" {
		filter = append(filter, bson.E{Key: "snap.cluster", Value: clusterFilter})
	}
	if kindFilter != "" {
		filter = append(filter, bson.E{Key: "snap.asset_kind", Value: kindFilter})
	}

	trendProj := bson.D{
		{Key: "snap.cluster", Value: 1},
		{Key: "snap.instance", Value: 1},
		{Key: "snap.asset_kind", Value: 1},
		{Key: "snap.asset_id", Value: 1},
		{Key: "snap.strategy", Value: 1},
		{Key: "snap.collector_method", Value: 1},
		{Key: "snap.collected_at_ms", Value: 1},
		{Key: "snap.cpu_percent", Value: 1},
		{Key: "snap.memory_percent", Value: 1},
		{Key: "snap.disk_percent", Value: 1},
	}

	cursor, err := s.Collection("runs").Find(
		ctx,
		filter,
		options.Find().
			SetSort(bson.D{{Key: "snap.collected_at_ms", Value: 1}}).
			SetProjection(trendProj),
	)
	if err != nil {
		return out, err
	}
	defer cursor.Close(ctx)

	type acc struct {
		cpuSum, memSum, diskSum float64
		cpuCnt, memCnt, diskCnt int
		cpuMax, memMax, diskMax float64
	}
	accs := make([]acc, bucketCount)
	targetCache := map[string]bool{}
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return out, err
		}
		if kindFilter == "" && !isMonitorFleetHostOrClusterSnapshot(monitorSnapshotFromMongo(doc.Snap)) {
			continue
		}
		if doc.Snap.CPUPercent == nil && doc.Snap.MemoryPercent == nil && doc.Snap.DiskPercent == nil {
			continue
		}
		if !isAdmin {
			k := doc.Snap.Cluster + "\x00" + doc.Snap.Instance
			allowed, cached := targetCache[k]
			if !cached {
				allowed, _ = s.userHasGrantInContext(ctx, auth.UserID, doc.Snap.Cluster, doc.Snap.Instance)
				targetCache[k] = allowed
			}
			if !allowed {
				continue
			}
		}
		idx := int(((doc.Snap.CollectedAtMs - fromMs) * int64(bucketCount)) / span)
		if idx < 0 {
			idx = 0
		} else if idx >= bucketCount {
			idx = bucketCount - 1
		}
		out[idx].Samples++
		if doc.Snap.CPUPercent != nil {
			v := *doc.Snap.CPUPercent
			accs[idx].cpuSum += v
			accs[idx].cpuCnt++
			if v > accs[idx].cpuMax {
				accs[idx].cpuMax = v
			}
		}
		if doc.Snap.MemoryPercent != nil {
			v := *doc.Snap.MemoryPercent
			accs[idx].memSum += v
			accs[idx].memCnt++
			if v > accs[idx].memMax {
				accs[idx].memMax = v
			}
		}
		if doc.Snap.DiskPercent != nil {
			v := *doc.Snap.DiskPercent
			accs[idx].diskSum += v
			accs[idx].diskCnt++
			if v > accs[idx].diskMax {
				accs[idx].diskMax = v
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return out, err
	}
	for i := range out {
		if accs[i].cpuCnt > 0 {
			out[i].AvgCPUPercent = monitorFloatPtr(accs[i].cpuSum / float64(accs[i].cpuCnt))
			out[i].MaxCPUPercent = monitorFloatPtr(accs[i].cpuMax)
		}
		if accs[i].memCnt > 0 {
			out[i].AvgMemoryPercent = monitorFloatPtr(accs[i].memSum / float64(accs[i].memCnt))
			out[i].MaxMemoryPercent = monitorFloatPtr(accs[i].memMax)
		}
		if accs[i].diskCnt > 0 {
			out[i].AvgDiskPercent = monitorFloatPtr(accs[i].diskSum / float64(accs[i].diskCnt))
			out[i].MaxDiskPercent = monitorFloatPtr(accs[i].diskMax)
		}
	}
	return out, nil
}
