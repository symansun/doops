package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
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
	ID        string                        `bson:"_id,omitempty"`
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
	ID        string                        `bson:"_id,omitempty"`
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
	ID        string                      `bson:"_id,omitempty"`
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
	ID        string                       `bson:"_id,omitempty"`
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

func (s *MongoGatewayStore) ResolveHostAssetID(ctx context.Context, cluster, instance string) string {
	if s == nil || s.database == nil {
		return instance
	}
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.cluster", Value: cluster},
			{Key: "machine.instance", Value: instance},
		},
		options.Find().SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}),
	)
	if err != nil {
		return instance
	}
	defer cursor.Close(ctx)
	var firstNonVM string
	for cursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if cursor.Decode(&doc) != nil {
			continue
		}
		if !monitorID(doc.Machine.AssetID) {
			continue
		}
		if doc.Machine.Kind == "vm" {
			return doc.Machine.AssetID
		}
		if firstNonVM == "" {
			firstNonVM = doc.Machine.AssetID
		}
	}
	if firstNonVM != "" {
		return firstNonVM
	}
	return instance
}

func (s *MongoGatewayStore) ListAppProbeTargets(ctx context.Context, cluster, instance string) []api.AppProbeTarget {
	targets := []api.AppProbeTarget{}
	if s == nil || s.database == nil {
		return targets
	}
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "resource_catalog"},
			{Key: "catalog.kind", Value: "website"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		options.Find().SetSort(bson.D{{Key: "catalog.id", Value: 1}}).SetLimit(32),
	)
	if err != nil {
		return targets
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoResourceCatalogDoc
		if cursor.Decode(&doc) != nil {
			continue
		}
		var d map[string]string
		if json.Unmarshal([]byte(doc.Catalog.DetailsJSON), &d) != nil {
			continue
		}
		scheme, domain, p := d["scheme"], d["domain"], d["path"]
		if (scheme != "http" && scheme != "https") || !catalogHost(domain) || !strings.HasPrefix(p, "/") {
			continue
		}
		assetID := domain
		if !monitorID(assetID) {
			if monitorID(doc.Catalog.Name) {
				assetID = doc.Catalog.Name
			} else {
				continue
			}
		}
		targets = append(targets, api.AppProbeTarget{AssetID: assetID, URL: scheme + "://" + domain + p})
	}
	return targets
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
		case "cluster", "instance", "cluster_id", "namespace", "type", "asset_id", "origin", "metric", "device_id", "range", "end_ms":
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
	if !ok || (q.Has("device_id") && (req.Metric == "" || !validMonitorDevice(req.Metric, req.DeviceID))) || (req.Type != "" && !monitorKinds[req.Type]) || (req.Namespace != "" && !inventoryNamespacePattern.MatchString(req.Namespace)) || (req.Origin != "" && !monitorOrigins[req.Origin]) || (req.Metric != "" && monitorUnits[req.Metric] == "") {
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
		series, found, err := s.readMongoMonitorSeries(ctx, ref.ID, ref.Metric, from, to)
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

func (s *MongoGatewayStore) readMongoMonitorSeries(ctx context.Context, seriesID int64, metric string, from, to int64) (monitorSeries, bool, error) {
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
			{Key: "sample.at_ms", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
		},
		options.Find().SetSort(bson.D{{Key: "sample.at_ms", Value: 1}}).SetLimit(25001),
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
	if len(out.Points) > 25000 {
		return out, false, monitorErr(422, "monitor_window_too_dense")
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
	native bool,
	samples []monitorInput,
	origin, runtimeName string,
	generation uint64,
	auditID int64,
) (map[string]any, bool, error) {
	if s == nil || s.database == nil {
		return nil, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	var events []PlatformEvent
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		events = nil
		if err := s.AuthorizeAssetMonitor(txCtx, auth, req, !native); err != nil {
			return err
		}
		if native {
			cnt, err := s.Collection("targets").CountDocuments(txCtx, bson.D{
				{Key: "kind", Value: "agent_status"},
				{Key: "target.cluster", Value: req.Cluster},
				{Key: "target.instance", Value: req.Instance},
				{Key: "agent.generation", Value: generation},
				{Key: "agent.status", Value: "online"},
			}, options.Count().SetLimit(1))
			if err != nil {
				return err
			}
			if cnt == 0 {
				return monitorErr(409, "monitor_target_changed")
			}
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
			if native && len(samples) > 0 {
				collectMode := req.Mode
				if collectMode == "" {
					collectMode = "k8s_pods"
				}
				if err := s.bridgeMongoNativeMonitorCollectToSnapshots(txCtx, req, collectMode, samples, runtimeName, now); err != nil {
					return err
				}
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
	if runtimeName != "" {
		out["runtime"] = runtimeName
	}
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
				{Key: "alert.opened_ms", Value: p.At},
			}, options.Count().SetLimit(1))
			if err != nil {
				return nil, err
			}
			if openCnt == 0 {
				if _, err := obs.InsertOne(ctx, mongoAssetMonitorAlertDoc{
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
				}); err != nil {
					return nil, err
				}
				ev, err := monitorAlertEvent(req, p, sDoc.Series.ID, "monitor.alert.opened", monitorAlertClose{OpenedMs: p.At, Threshold: threshold, Duration: duration}, p.At, actor)
				if err != nil {
					return nil, err
				}
				events = append(events, ev)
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

func (s *MongoGatewayStore) bridgeMongoNativeMonitorCollectToSnapshots(
	ctx context.Context,
	req monitorRequest,
	mode string,
	samples []monitorInput,
	runtimeName string,
	now time.Time,
) error {
	switch mode {
	case "host":
		return s.bridgeMongoNativeHostSnapshot(ctx, req, samples, now)
	case "apps":
		for _, snap := range buildNativeAppSnapshots(req, samples, now) {
			if err := s.insertMongoResourceSnapshot(ctx, snap, now); err != nil {
				return err
			}
		}
		return nil
	case "containers":
		if snap, ok := buildNativeContainerSnapshot(req, samples, runtimeName, now); ok {
			return s.insertMongoResourceSnapshot(ctx, snap, now)
		}
		return nil
	case "k8s_pods":
		if snap, ok := buildNativeK8sPodsSnapshot(req, samples, now); ok {
			return s.insertMongoResourceSnapshot(ctx, snap, now)
		}
		return nil
	default:
		return nil
	}
}

func (s *MongoGatewayStore) bridgeMongoNativeHostSnapshot(ctx context.Context, req monitorRequest, samples []monitorInput, now time.Time) error {
	assetID := req.Instance
	var collectedAt int64
	var cpuCores, memUsed *float64
	type mountAcc struct {
		mount           string
		total, used, av float64
		hasTot, hasUsed bool
		hasAvail        bool
	}
	type diskAcc struct {
		dev                                      string
		rIOPS, wIOPS, rBps, wBps, rLatMs, wLatMs *float64
	}
	mounts := map[string]*mountAcc{}
	disks := map[string]*diskAcc{}
	nets := map[string]float64{}
	hasSample := false

	for _, sm := range samples {
		if sm.Type != "machine" {
			continue
		}
		if sm.AssetID != "" {
			assetID = sm.AssetID
		}
		if sm.At > collectedAt {
			collectedAt = sm.At
		}
		if sm.Status != "ok" || sm.Value == nil {
			continue
		}
		v := *sm.Value
		hasSample = true
		switch sm.Metric {
		case "cpu":
			cp := v
			cpuCores = &cp
		case "memory":
			cp := v
			memUsed = &cp
		case "network":
			if sm.DeviceID != "" {
				nets[sm.DeviceID] = v
			}
		case "storage", "storage_total", "storage_available":
			if sm.DeviceID == "" {
				continue
			}
			m := mounts[sm.DeviceID]
			if m == nil {
				m = &mountAcc{mount: sm.DeviceID}
				mounts[sm.DeviceID] = m
			}
			switch sm.Metric {
			case "storage":
				m.used, m.hasUsed = v, true
			case "storage_total":
				m.total, m.hasTot = v, true
			case "storage_available":
				m.av, m.hasAvail = v, true
			}
		case "disk_read_iops", "disk_write_iops", "disk_read_bytes_per_second", "disk_write_bytes_per_second", "disk_read_latency_ms", "disk_write_latency_ms":
			if sm.DeviceID == "" {
				continue
			}
			d := disks[sm.DeviceID]
			if d == nil {
				d = &diskAcc{dev: sm.DeviceID}
				disks[sm.DeviceID] = d
			}
			cp := v
			switch sm.Metric {
			case "disk_read_iops":
				d.rIOPS = &cp
			case "disk_write_iops":
				d.wIOPS = &cp
			case "disk_read_bytes_per_second":
				d.rBps = &cp
			case "disk_write_bytes_per_second":
				d.wBps = &cp
			case "disk_read_latency_ms":
				d.rLatMs = &cp
			case "disk_write_latency_ms":
				d.wLatMs = &cp
			}
		}
	}
	if !hasSample {
		return nil
	}
	if collectedAt <= 0 {
		collectedAt = now.UnixMilli()
	}

	assetKind := "vm"
	assetName := assetID
	tags := []string{}
	var cpuTotalCores, memTotalBytes *float64
	var mDoc mongoInventoryMachineDoc
	if err := s.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: assetID},
	}).Decode(&mDoc); err == nil {
		if strings.TrimSpace(mDoc.Machine.Name) != "" {
			assetName = mDoc.Machine.Name
		}
		if mDoc.Machine.Kind == "physical" || mDoc.Machine.Kind == "vm" {
			assetKind = mDoc.Machine.Kind
		}
		if mDoc.Machine.CPUCount != nil && *mDoc.Machine.CPUCount > 0 {
			tot := float64(*mDoc.Machine.CPUCount)
			cpuTotalCores = &tot
		}
		if mDoc.Machine.MemoryGiB != nil && *mDoc.Machine.MemoryGiB > 0 {
			tot := *mDoc.Machine.MemoryGiB * 1024 * 1024 * 1024
			memTotalBytes = &tot
		}
		for _, tag := range mDoc.Machine.Tags {
			if strings.TrimSpace(tag) != "" {
				tags = append(tags, tag)
			}
		}
		sort.Strings(tags)
	}
	if cpuTotalCores == nil || memTotalBytes == nil {
		var prevDoc mongoRunsAggregateDoc
		if err := s.Collection("runs").FindOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "monitor_resource_snapshot"},
				{Key: "snap.cluster", Value: req.Cluster},
				{Key: "snap.instance", Value: req.Instance},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "snap.asset_kind", Value: bson.D{{Key: "$in", Value: bson.A{"vm", "physical"}}}}},
					bson.D{
						{Key: "snap.asset_kind", Value: "skill"},
						{Key: "$or", Value: bson.A{
							bson.D{{Key: "snap.strategy", Value: "skill:inspect-host"}},
							bson.D{{Key: "snap.asset_id", Value: "inspect-host"}},
						}},
					},
				}},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "snap.cpu_total_cores", Value: bson.D{{Key: "$gt", Value: 0}}}},
					bson.D{{Key: "snap.memory_total_bytes", Value: bson.D{{Key: "$gt", Value: 0}}}},
				}},
			},
			options.FindOne().SetSort(bson.D{{Key: "snap.collected_at_ms", Value: -1}, {Key: "snap.seq", Value: -1}}),
		).Decode(&prevDoc); err == nil {
			if cpuTotalCores == nil && prevDoc.Snap.CPUTotalCores != nil && *prevDoc.Snap.CPUTotalCores > 0 {
				v := *prevDoc.Snap.CPUTotalCores
				cpuTotalCores = &v
			}
			if memTotalBytes == nil && prevDoc.Snap.MemoryTotalBytes != nil && *prevDoc.Snap.MemoryTotalBytes > 0 {
				v := *prevDoc.Snap.MemoryTotalBytes
				memTotalBytes = &v
			}
		}
	}

	snap := monitorResourceSnapshot{
		Cluster:          req.Cluster,
		Instance:         req.Instance,
		AssetID:          assetID,
		AssetName:        assetName,
		AssetKind:        assetKind,
		Strategy:         "agent_host",
		CollectorMethod:  "agent_host",
		CollectedAtMs:    collectedAt,
		Status:           "ok",
		CPUCores:         cpuCores,
		CPUTotalCores:    cpuTotalCores,
		MemoryUsedBytes:  memUsed,
		MemoryTotalBytes: memTotalBytes,
		Tags:             tags,
		Details:          map[string]any{"source": "asset_monitor_collect"},
	}
	if cpuCores != nil && cpuTotalCores != nil && *cpuTotalCores > 0 {
		pct := math.Min(100, math.Max(0, (*cpuCores / *cpuTotalCores)*100))
		snap.CPUPercent = &pct
	}
	if memUsed != nil && memTotalBytes != nil && *memTotalBytes > 0 {
		pct := math.Min(100, math.Max(0, (*memUsed / *memTotalBytes)*100))
		snap.MemoryPercent = &pct
	}
	if len(mounts) > 0 {
		keys := make([]string, 0, len(mounts))
		for k := range mounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var totalSum, usedSum, peakPct float64
		hasPeak := false
		mountRows := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			m := mounts[k]
			row := map[string]any{"mount": m.mount}
			if m.hasTot {
				row["total_bytes"] = m.total
				totalSum += m.total
			}
			if m.hasUsed {
				row["used_bytes"] = m.used
				usedSum += m.used
			}
			if m.hasAvail {
				row["avail_bytes"] = m.av
			}
			if m.hasTot && m.total > 0 && m.hasUsed {
				pct := math.Min(100, math.Max(0, (m.used/m.total)*100))
				row["used_pct"] = pct
				if !hasPeak || pct > peakPct {
					peakPct = pct
					hasPeak = true
				}
			}
			mountRows = append(mountRows, row)
		}
		if totalSum > 0 {
			snap.DiskTotalBytes = &totalSum
		}
		if usedSum > 0 || totalSum > 0 {
			snap.DiskUsedBytes = &usedSum
		}
		if hasPeak {
			snap.DiskPercent = &peakPct
		}
		snap.Details["mounts"] = mountRows
	}
	if len(nets) > 0 {
		keys := make([]string, 0, len(nets))
		for k := range nets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var netSum float64
		netRows := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			netSum += nets[k]
			netRows = append(netRows, map[string]any{"device_id": k, "bytes_per_sec": nets[k]})
		}
		snap.NetBytesPerSec = &netSum
		snap.Details["networks"] = netRows
	}
	if len(disks) > 0 {
		keys := make([]string, 0, len(disks))
		for k := range disks {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var iopsSum, maxLat float64
		hasIOPS, hasLat := false, false
		diskRows := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			d := disks[k]
			row := map[string]any{"device_id": d.dev}
			if d.rIOPS != nil {
				row["read_iops"] = *d.rIOPS
				iopsSum += *d.rIOPS
				hasIOPS = true
			}
			if d.wIOPS != nil {
				row["write_iops"] = *d.wIOPS
				iopsSum += *d.wIOPS
				hasIOPS = true
			}
			if d.rBps != nil {
				row["read_bytes_per_sec"] = *d.rBps
			}
			if d.wBps != nil {
				row["write_bytes_per_sec"] = *d.wBps
			}
			if d.rLatMs != nil {
				row["read_latency_ms"] = *d.rLatMs
				if !hasLat || *d.rLatMs > maxLat {
					maxLat = *d.rLatMs
					hasLat = true
				}
			}
			if d.wLatMs != nil {
				row["write_latency_ms"] = *d.wLatMs
				if !hasLat || *d.wLatMs > maxLat {
					maxLat = *d.wLatMs
					hasLat = true
				}
			}
			diskRows = append(diskRows, row)
		}
		if hasIOPS {
			snap.DiskIOPS = &iopsSum
		}
		if hasLat {
			snap.DiskLatencyMs = &maxLat
		}
		snap.Details["disks"] = diskRows
	}
	snap.Status = nativeHostSnapshotStatus(snap.CPUPercent, snap.MemoryPercent, snap.DiskPercent)
	return s.insertMongoResourceSnapshot(ctx, snap, now)
}

func buildNativeAppSnapshots(req monitorRequest, samples []monitorInput, now time.Time) []monitorResourceSnapshot {
	type appAcc struct {
		assetID     string
		collectedAt int64
		respMs      *float64
		errRate     *float64
		activeConn  *float64
		rps         *float64
	}
	apps := map[string]*appAcc{}
	for _, sm := range samples {
		if sm.Type != "app" || sm.AssetID == "" || sm.Status != "ok" || sm.Value == nil {
			continue
		}
		a := apps[sm.AssetID]
		if a == nil {
			a = &appAcc{assetID: sm.AssetID}
			apps[sm.AssetID] = a
		}
		if sm.At > a.collectedAt {
			a.collectedAt = sm.At
		}
		cp := *sm.Value
		switch sm.Metric {
		case "response_time_ms":
			a.respMs = &cp
		case "error_rate":
			a.errRate = &cp
		case "active_connections":
			a.activeConn = &cp
		case "requests":
			a.rps = &cp
		}
	}
	keys := make([]string, 0, len(apps))
	for k := range apps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]monitorResourceSnapshot, 0, len(keys))
	for _, k := range keys {
		a := apps[k]
		if a.collectedAt <= 0 {
			a.collectedAt = now.UnixMilli()
		}
		status := "ok"
		if a.errRate != nil {
			if *a.errRate >= 100 {
				status = "critical"
			} else if *a.errRate > 0 {
				status = "warning"
			}
		}
		out = append(out, monitorResourceSnapshot{
			Cluster:           req.Cluster,
			Instance:          req.Instance,
			AssetID:           a.assetID,
			AssetName:         a.assetID,
			AssetKind:         "app",
			Strategy:          "app_probe",
			CollectorMethod:   "app_probe",
			CollectedAtMs:     a.collectedAt,
			Status:            status,
			ResponseTimeMs:    a.respMs,
			ErrorRate:         a.errRate,
			ActiveConnections: a.activeConn,
			RequestsPerSec:    a.rps,
			Tags:              []string{},
			Details:           map[string]any{"source": "asset_monitor_collect"},
		})
	}
	return out
}

func buildNativeContainerSnapshot(req monitorRequest, samples []monitorInput, runtimeName string, now time.Time) (monitorResourceSnapshot, bool) {
	type containerAcc struct {
		name             string
		cpu, mem, memLim *float64
	}
	byName := map[string]*containerAcc{}
	var collectedAt int64
	for _, sm := range samples {
		if sm.Type != "container" || sm.AssetID == "" {
			continue
		}
		if sm.At > collectedAt {
			collectedAt = sm.At
		}
		if sm.Status != "ok" || sm.Value == nil {
			continue
		}
		c := byName[sm.AssetID]
		if c == nil {
			c = &containerAcc{name: sm.AssetID}
			byName[sm.AssetID] = c
		}
		cp := *sm.Value
		switch sm.Metric {
		case "cpu":
			c.cpu = &cp
		case "memory":
			c.mem = &cp
		case "memory_limit":
			c.memLim = &cp
		}
	}
	if len(byName) == 0 {
		return monitorResourceSnapshot{}, false
	}
	if collectedAt <= 0 {
		collectedAt = now.UnixMilli()
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	var cpuSum, memSum, memLimSum float64
	hasCPU, hasMem, hasLim := false, false, false
	rows := make([]map[string]any, 0, len(names))
	for _, name := range names {
		c := byName[name]
		row := map[string]any{"name": c.name}
		if c.cpu != nil {
			row["cpu_cores"] = *c.cpu
			cpuSum += *c.cpu
			hasCPU = true
		}
		if c.mem != nil {
			row["memory_bytes"] = *c.mem
			memSum += *c.mem
			hasMem = true
		}
		if c.memLim != nil {
			row["memory_limit_bytes"] = *c.memLim
			memLimSum += *c.memLim
			hasLim = true
		}
		rows = append(rows, row)
	}
	label := req.Instance + " 容器"
	if runtimeName != "" {
		label += " (" + runtimeName + ")"
	}
	snap := monitorResourceSnapshot{
		Cluster:         req.Cluster,
		Instance:        req.Instance,
		AssetID:         req.Instance + ":containers",
		AssetName:       label,
		AssetKind:       "container",
		Strategy:        "container_stats",
		CollectorMethod: "container_stats",
		CollectedAtMs:   collectedAt,
		Status:          "ok",
		Tags:            []string{},
		Details: map[string]any{
			"source":     "asset_monitor_collect",
			"runtime":    runtimeName,
			"containers": rows,
		},
	}
	if hasCPU {
		snap.CPUCores = &cpuSum
	}
	if hasMem {
		snap.MemoryUsedBytes = &memSum
	}
	if hasLim && memLimSum > 0 {
		snap.MemoryTotalBytes = &memLimSum
		if hasMem {
			pct := math.Min(100, math.Max(0, (memSum/memLimSum)*100))
			snap.MemoryPercent = &pct
		}
	}
	return snap, true
}

func buildNativeK8sPodsSnapshot(req monitorRequest, samples []monitorInput, now time.Time) (monitorResourceSnapshot, bool) {
	if req.Namespace == "" {
		return monitorResourceSnapshot{}, false
	}
	var collectedAt int64
	var cpuSum, memSum float64
	hasCPU, hasMem := false, false
	pods := map[string]bool{}
	for _, sm := range samples {
		if sm.Type != "app" || sm.Namespace != req.Namespace {
			continue
		}
		if sm.At > collectedAt {
			collectedAt = sm.At
		}
		if sm.AssetID != "" {
			pods[sm.AssetID] = true
		}
		if sm.Status != "ok" || sm.Value == nil {
			continue
		}
		switch sm.Metric {
		case "cpu":
			cpuSum += *sm.Value
			hasCPU = true
		case "memory":
			memSum += *sm.Value
			hasMem = true
		}
	}
	if len(pods) == 0 {
		return monitorResourceSnapshot{}, false
	}
	if collectedAt <= 0 {
		collectedAt = now.UnixMilli()
	}
	snap := monitorResourceSnapshot{
		Cluster:         req.Cluster,
		Instance:        req.Instance,
		AssetID:         "k8s-ns:" + req.Namespace,
		AssetName:       req.Cluster + "/" + req.Namespace + " Pods",
		AssetKind:       "app",
		Strategy:        "k8s_top",
		CollectorMethod: "k8s_api",
		CollectedAtMs:   collectedAt,
		Status:          "ok",
		Tags:            []string{},
		Details: map[string]any{
			"source":    "asset_monitor_collect",
			"namespace": req.Namespace,
			"pod_count": len(pods),
		},
	}
	if hasCPU {
		snap.CPUCores = &cpuSum
	}
	if hasMem {
		snap.MemoryUsedBytes = &memSum
	}
	return snap, true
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
	} else {
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "snap.asset_kind", Value: bson.D{{Key: "$in", Value: bson.A{"vm", "physical", "k8s"}}}}},
			bson.D{
				{Key: "snap.asset_kind", Value: "skill"},
				{Key: "snap.strategy", Value: bson.D{{Key: "$in", Value: bson.A{"skill:inspect-host", "skill:inspect-k8s-cluster"}}}},
			},
		}})
	}

	cursor, err := s.Collection("runs").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "snap.collected_at_ms", Value: 1}}).SetLimit(10000),
	)
	if err != nil {
		return out, err
	}
	defer cursor.Close(ctx)

	type acc struct {
		cpuSum, memSum, diskSum float64
		cpuCnt, memCnt, diskCnt int
		cpuMax, memMax          float64
	}
	accs := make([]acc, bucketCount)
	targetCache := map[string]bool{}
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return out, err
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
			accs[idx].diskSum += *doc.Snap.DiskPercent
			accs[idx].diskCnt++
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
		}
	}
	return out, nil
}
