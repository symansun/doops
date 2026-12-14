package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ machineDiagnosticStore = (*MongoGatewayStore)(nil)

type mongoMachineDiagnosticBindingDoc struct {
	ID        string                              `bson:"_id,omitempty"`
	Kind      string                              `bson:"kind"`
	UpdatedAt string                              `bson:"updated_at"`
	Target    mongoResourceCatalogTarget          `bson:"target"`
	Binding   mongoMachineDiagnosticBindingRecord `bson:"binding"`
}

type mongoMachineDiagnosticSampleRecord struct {
	AssetID    string `bson:"asset_id"`
	Cluster    string `bson:"cluster"`
	Instance   string `bson:"instance"`
	HostSHA256 string `bson:"host_sha256"`
	AtMs       int64  `bson:"at_ms"`
	Generation uint64 `bson:"generation"`
	Payload    string `bson:"payload"`
}

type mongoMachineDiagnosticSampleDoc struct {
	ID        string                             `bson:"_id,omitempty"`
	Kind      string                             `bson:"kind"`
	UpdatedAt string                             `bson:"updated_at"`
	Target    mongoResourceCatalogTarget         `bson:"target"`
	Sample    mongoMachineDiagnosticSampleRecord `bson:"sample"`
}

func (s *MongoGatewayStore) ReadMachineDiagnostic(ctx context.Context, auth TokenAuth, q url.Values) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	bad := monitorErr(400, "invalid_diagnostic_query")
	for k, values := range q {
		switch k {
		case "cluster", "instance", "asset_id", "range", "to_ms", "at_ms", "pid", "start_ticks":
		default:
			return nil, bad
		}
		if len(values) != 1 {
			return nil, bad
		}
	}
	id, cluster, instance := q.Get("asset_id"), q.Get("cluster"), q.Get("instance")
	duration, ok := monitorRanges[q.Get("range")]
	if !ok || !safeMachineID(id) || !safeMachineID(cluster) || !safeMachineID(instance) {
		return nil, bad
	}
	now := time.Now().UnixMilli()
	to := now
	var err error
	if q.Has("to_ms") {
		to, err = strconv.ParseInt(q.Get("to_ms"), 10, 64)
		if err != nil || to > now || to < now-int64((7*24*time.Hour)/time.Millisecond) {
			return nil, bad
		}
	}
	from := to - duration.Milliseconds()
	var exact, pid, ticks int64
	if q.Has("pid") || q.Has("at_ms") || q.Has("start_ticks") {
		for name, dest := range map[string]*int64{"at_ms": &exact, "pid": &pid, "start_ticks": &ticks} {
			*dest, err = strconv.ParseInt(q.Get(name), 10, 64)
			if err != nil {
				return nil, bad
			}
		}
		if exact < from || exact > to || pid < 1 || ticks < 0 {
			return nil, bad
		}
	}

	if err := s.authorizeMongoInventory(ctx, auth, inventoryRequest{Cluster: cluster, Instance: instance}); err != nil {
		return nil, err
	}

	assets := s.Collection("assets")
	var mDoc mongoInventoryMachineDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: id},
		{Key: "machine.cluster", Value: cluster},
		{Key: "machine.instance", Value: instance},
	}).Decode(&mDoc); errors.Is(err, mongo.ErrNoDocuments) {
		return nil, monitorErr(404, "machine_target_unavailable")
	} else if err != nil {
		return nil, err
	}

	fp := ""
	var bindDoc mongoMachineDiagnosticBindingDoc
	if bErr := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "machine_diagnostic_binding"},
		{Key: "binding.asset_id", Value: id},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}).Decode(&bindDoc); bErr == nil {
		fp = bindDoc.Binding.HostSHA256
	} else if !errors.Is(bErr, mongo.ErrNoDocuments) {
		return nil, bErr
	}

	root := os.Getenv("DOOPS_MACHINE_DIAGNOSTICS_ROOT")
	result := map[string]any{"from_ms": from, "to_ms": to, "sample": nil, "evidence_mode": "tunnel"}
	if root != "" {
		result["evidence_mode"] = "mount"
	}
	if fp == "" {
		result["gap"] = "binding_missing"
		return result, nil
	}

	var v *diagnosticSample
	if root != "" {
		v, err = readDiagnosticSample(root, id, cluster, instance, from, to, exact)
	} else {
		var generation uint64
		v, generation, err = s.cachedMongoDiagnostic(ctx, id, cluster, instance, fp, from, to, exact)
		if v != nil {
			result["generation"] = generation
		}
	}
	if err != nil {
		return nil, err
	}
	if v == nil {
		result["gap"] = "sample_missing"
		return result, nil
	}
	if !v.valid(id, cluster, instance, fp) {
		return nil, monitorErr(503, "invalid_host_sample")
	}
	if pid == 0 {
		var prev *diagnosticSample
		if root != "" {
			prev, err = readDiagnosticSample(root, id, cluster, instance, from, v.At-1, 0)
		} else {
			prev, _, err = s.cachedMongoDiagnostic(ctx, id, cluster, instance, fp, from, v.At-1, 0)
		}
		if err != nil {
			return nil, err
		}
		if prev != nil && !prev.valid(id, cluster, instance, fp) {
			return nil, monitorErr(503, "invalid_host_sample")
		}
		result["comparison"] = compareDiagnosticSamples(prev, v)
	}

	v.Fingerprint = ""
	apps, err := s.diagnosticMongoDeployments(ctx, v)
	if err != nil {
		return nil, err
	}
	var selected *diagnosticApplication
	for i := range v.Processes {
		p := &v.Processes[i]
		if p.Deployment == nil {
			continue
		}
		a := apps[*p.Deployment]
		if a == nil {
			p.Deployment = nil
			continue
		}
		if int64(p.PID) == pid && *p.Start == ticks {
			selected = a
		}
	}
	if pid > 0 {
		if selected == nil {
			return nil, monitorErr(404, "process_application_unavailable")
		}
		series, err := s.diagnosticMongoAppSeries(ctx, cluster, instance, selected.Namespace, selected.Application, from, to)
		if err != nil {
			return nil, err
		}
		selected.Series = series
		result["application"] = selected
	}
	sort.Slice(v.Processes, func(i, j int) bool {
		a, b := v.Processes[i], v.Processes[j]
		if *a.RSS == *b.RSS {
			return a.PID < b.PID
		}
		return *a.RSS > *b.RSS
	})
	result["sample"] = v
	return result, nil
}

func (s *MongoGatewayStore) cachedMongoDiagnostic(ctx context.Context, id, cluster, instance, fp string, from, to, exact int64) (*diagnosticSample, uint64, error) {
	if exact != 0 {
		from = exact
		to = exact
	}
	var doc mongoMachineDiagnosticSampleDoc
	err := s.Collection("assets").FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "machine_diagnostic_sample"},
			{Key: "sample.asset_id", Value: id},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "sample.host_sha256", Value: fp},
			{Key: "sample.at_ms", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
		},
		options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
	).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var v diagnosticSample
	if decodeStrictCredentialPayload([]byte(doc.Sample.Payload), &v) != nil || v.At != doc.Sample.AtMs {
		return nil, 0, monitorErr(503, "invalid_host_sample")
	}
	return &v, doc.Sample.Generation, nil
}

func (s *MongoGatewayStore) diagnosticMongoDeployments(ctx context.Context, v *diagnosticSample) (map[diagnosticApp]*diagnosticApplication, error) {
	assets := s.Collection("assets")
	sysNames := map[string]string{}
	sCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_business_system"}})
	if err != nil {
		return nil, err
	}
	for sCursor.Next(ctx) {
		var doc mongoBusinessSystemDoc
		if err := sCursor.Decode(&doc); err != nil {
			_ = sCursor.Close(ctx)
			return nil, err
		}
		sysNames[doc.System.AssetID] = doc.System.Name
	}
	if err := sCursor.Err(); err != nil {
		_ = sCursor.Close(ctx)
		return nil, err
	}
	_ = sCursor.Close(ctx)

	dCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_deployment"},
		{Key: "target.cluster", Value: v.Cluster},
		{Key: "target.instance", Value: v.Instance},
	})
	if err != nil {
		return nil, err
	}
	defer dCursor.Close(ctx)

	type depRow struct {
		detail mongoBusinessDeploymentDetail
		name   string
	}
	var filtered []depRow
	sampleSec := diagnosticVerifiedAtArg(v.At)
	for dCursor.Next(ctx) {
		var doc mongoBusinessDeploymentDoc
		if err := dCursor.Decode(&doc); err != nil {
			return nil, err
		}
		sysName, ok := sysNames[doc.Deployment.AssetID]
		if !ok {
			continue
		}
		verifiedTime, err := parseTime(doc.Deployment.VerifiedAt)
		if err != nil || verifiedTime.Unix() > sampleSec {
			continue
		}
		filtered = append(filtered, depRow{detail: doc.Deployment, name: sysName})
	}
	if err := dCursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(filtered, func(i, j int) bool {
		a, b := filtered[i].detail, filtered[j].detail
		if a.AssetID != b.AssetID {
			return a.AssetID < b.AssetID
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Application != b.Application {
			return a.Application < b.Application
		}
		return a.DatabaseName < b.DatabaseName
	})

	apps := map[diagnosticApp]*diagnosticApplication{}
	for _, row := range filtered {
		k := diagnosticApp{SystemID: row.detail.AssetID, Namespace: row.detail.Namespace, Application: row.detail.Application}
		a := apps[k]
		if a == nil {
			a = &diagnosticApplication{diagnosticApp: k, Name: row.name, Verified: row.detail.VerifiedAt, Databases: []string{}, Series: []diagnosticMetric{}}
			apps[k] = a
		}
		if row.detail.DatabaseName != "" {
			a.Databases = append(a.Databases, row.detail.DatabaseName)
		}
		if row.detail.VerifiedAt > a.Verified {
			a.Verified = row.detail.VerifiedAt
		}
	}
	return apps, nil
}

func (s *MongoGatewayStore) diagnosticMongoAppSeries(ctx context.Context, cluster, instance, namespace, app string, from, to int64) ([]diagnosticMetric, error) {
	obs := s.Collection("observations")
	type seriesKey struct {
		metric string
		device string
	}
	latest := map[seriesKey]diagnosticMetric{}

	// 1. Query normalized asset_monitor_series -> asset_monitor_sample docs.
	sCur, err := obs.Find(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_series"},
		{Key: "series.cluster", Value: cluster},
		{Key: "series.instance", Value: instance},
		{Key: "series.namespace", Value: namespace},
		{Key: "series.type", Value: "app"},
		{Key: "series.asset_id", Value: app},
		{Key: "series.origin", Value: "exporter"},
	})
	if err != nil {
		return nil, err
	}
	var seriesDocs []mongoAssetMonitorSeriesDoc
	for sCur.Next(ctx) {
		var sd mongoAssetMonitorSeriesDoc
		if err := sCur.Decode(&sd); err != nil {
			_ = sCur.Close(ctx)
			return nil, err
		}
		seriesDocs = append(seriesDocs, sd)
	}
	if err := sCur.Err(); err != nil {
		_ = sCur.Close(ctx)
		return nil, err
	}
	_ = sCur.Close(ctx)
	for _, sd := range seriesDocs {
		var sampleDoc mongoAssetMonitorSampleDoc
		err := obs.FindOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "asset_monitor_sample"},
				{Key: "sample.series_id", Value: sd.Series.ID},
				{Key: "sample.at_ms", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			},
			options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
		).Decode(&sampleDoc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return nil, err
		}
		k := seriesKey{metric: sd.Series.Metric, device: sd.Series.DeviceID}
		if prev, ok := latest[k]; !ok || sampleDoc.Sample.AtMs > prev.At {
			latest[k] = diagnosticMetric{
				Metric: sd.Series.Metric,
				Device: sd.Series.DeviceID,
				Unit:   monitorUnits[sd.Series.Metric],
				At:     sampleDoc.Sample.AtMs,
				Value:  sampleDoc.Sample.Value,
				Status: sampleDoc.Sample.Status,
			}
		}
	}

	// 2. Also include any denormalized sample documents if present.
	cursor, err := obs.Find(ctx, bson.D{
		{Key: "kind", Value: "asset_monitor_sample"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
		{Key: "sample.namespace", Value: namespace},
		{Key: "sample.type", Value: "app"},
		{Key: "sample.asset_id", Value: app},
		{Key: "sample.origin", Value: "exporter"},
		{Key: "sample.at_ms", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
	})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	for cursor.Next(ctx) {
		var doc struct {
			Sample struct {
				Metric string   `bson:"metric"`
				Device string   `bson:"device_id"`
				AtMs   int64    `bson:"at_ms"`
				Status string   `bson:"status"`
				Value  *float64 `bson:"value"`
			} `bson:"sample"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if doc.Sample.Metric == "" {
			continue
		}
		k := seriesKey{metric: doc.Sample.Metric, device: doc.Sample.Device}
		if prev, ok := latest[k]; !ok || doc.Sample.AtMs > prev.At {
			latest[k] = diagnosticMetric{
				Metric: doc.Sample.Metric,
				Device: doc.Sample.Device,
				Unit:   monitorUnits[doc.Sample.Metric],
				At:     doc.Sample.AtMs,
				Value:  doc.Sample.Value,
				Status: doc.Sample.Status,
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	out := make([]diagnosticMetric, 0, len(latest))
	for _, m := range latest {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Metric != out[j].Metric {
			return out[i].Metric < out[j].Metric
		}
		return out[i].Device < out[j].Device
	})
	return out, nil
}

func (s *MongoGatewayStore) CheckDiagnosticTarget(ctx context.Context, auth TokenAuth, req diagnosticRequest, agent *GatewayAgent) (diagnosticBinding, error) {
	var state diagnosticBinding
	if s == nil || s.database == nil {
		return state, errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.checkMongoDiagnosticTarget(ctx, auth, req, agent)
}

func (s *MongoGatewayStore) checkMongoDiagnosticTarget(ctx context.Context, auth TokenAuth, req diagnosticRequest, agent *GatewayAgent) (diagnosticBinding, error) {
	var state diagnosticBinding
	if err := s.authorizeMongoInventory(ctx, auth, inventoryRequest{Cluster: req.Cluster, Instance: req.Instance}); err != nil {
		return state, err
	}
	if req.Action == "bind" {
		active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
		if err != nil {
			return state, err
		}
		if !active || !isAdmin {
			return state, monitorErr(403, "inventory_forbidden")
		}
	}

	assets := s.Collection("assets")
	var mDoc mongoInventoryMachineDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: req.AssetID},
		{Key: "machine.cluster", Value: req.Cluster},
		{Key: "machine.instance", Value: req.Instance},
	}).Decode(&mDoc); errors.Is(err, mongo.ErrNoDocuments) {
		return state, monitorErr(404, "machine_target_unavailable")
	} else if err != nil {
		return state, err
	}
	state.revision = mDoc.Machine.Revision

	var bindDoc mongoMachineDiagnosticBindingDoc
	if bErr := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "machine_diagnostic_binding"},
		{Key: "binding.asset_id", Value: req.AssetID},
		{Key: "target.cluster", Value: req.Cluster},
		{Key: "target.instance", Value: req.Instance},
	}).Decode(&bindDoc); bErr == nil {
		state.fp = bindDoc.Binding.HostSHA256
	} else if !errors.Is(bErr, mongo.ErrNoDocuments) {
		return state, bErr
	}

	if os.Getenv("DOOPS_MACHINE_DIAGNOSTICS_ROOT") != "" {
		return state, monitorErr(409, "diagnostic_mount_read_only")
	}
	if req.Action == "bind" && state.fp != "" {
		return state, monitorErr(409, "host_already_bound")
	}
	if req.Action == "refresh" && state.fp == "" {
		return state, monitorErr(409, "binding_missing")
	}
	if agent == nil || agent.TokenID == "" {
		return state, monitorErr(409, "claimed_agent_required")
	}

	targets := s.Collection("targets")
	agentCnt, err := targets.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: req.Cluster},
		{Key: "target.instance", Value: req.Instance},
		{Key: "agent.generation", Value: agent.Generation},
		{Key: "agent.token_id", Value: agent.TokenID},
		{Key: "agent.status", Value: "online"},
		{Key: "agent.archived_at", Value: ""},
	}, options.Count().SetLimit(1))
	if err != nil {
		return state, err
	}
	enrollCnt, err := targets.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "agent_enrollment"},
		{Key: "enrollment.id", Value: agent.TokenID},
		{Key: "enrollment.cluster", Value: req.Cluster},
		{Key: "enrollment.instance", Value: req.Instance},
		{Key: "enrollment.confirmed_at", Value: bson.D{{Key: "$ne", Value: ""}}},
		{Key: "enrollment.revoked_at", Value: ""},
	}, options.Count().SetLimit(1))
	if err != nil {
		return state, err
	}
	if agentCnt == 0 || enrollCnt == 0 {
		return state, monitorErr(409, "claimed_agent_required")
	}
	return state, nil
}

func (s *MongoGatewayStore) PersistDiagnosticSample(
	ctx context.Context,
	auth TokenAuth,
	req diagnosticRequest,
	agent *GatewayAgent,
	priorState diagnosticBinding,
	fp string,
	sample diagnosticSample,
	auditID int64,
) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	var newSample bool
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		current, err := s.checkMongoDiagnosticTarget(txCtx, auth, req, agent)
		if err != nil {
			return err
		}
		if current != priorState {
			return monitorErr(409, "diagnostic_target_changed")
		}
		now := time.Now()
		if sample.At > now.UnixMilli() || sample.At < now.Add(-diagnosticFreshness).UnixMilli() {
			return monitorErr(409, "host_sample_stale")
		}
		assets := s.Collection("assets")
		nowText := formatTime(now.UTC())
		if req.Action == "bind" {
			bindDoc := mongoMachineDiagnosticBindingDoc{
				ID:        "machine_diagnostic_binding:" + req.AssetID + ":" + req.Cluster + "/" + req.Instance,
				Kind:      "machine_diagnostic_binding",
				UpdatedAt: nowText,
				Target:    mongoResourceCatalogTarget{Cluster: req.Cluster, Instance: req.Instance},
				Binding: mongoMachineDiagnosticBindingRecord{
					AssetID:    req.AssetID,
					Cluster:    req.Cluster,
					Instance:   req.Instance,
					HostSHA256: fp,
				},
			}
			if _, err := assets.InsertOne(txCtx, bindDoc); err != nil {
				if mongo.IsDuplicateKeyError(err) {
					return monitorErr(409, "host_already_bound")
				}
				return err
			}
		}

		payload, err := json.Marshal(sample)
		if err != nil {
			return err
		}

		var latest int64
		var prior string
		var latestDoc mongoMachineDiagnosticSampleDoc
		lErr := assets.FindOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "machine_diagnostic_sample"},
				{Key: "sample.asset_id", Value: req.AssetID},
			},
			options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
		).Decode(&latestDoc)
		if lErr == nil {
			latest = latestDoc.Sample.AtMs
			prior = latestDoc.Sample.Payload
		} else if !errors.Is(lErr, mongo.ErrNoDocuments) {
			return lErr
		}

		if sample.At < latest || (sample.At == latest && string(payload) != prior) {
			return monitorErr(409, "host_sample_stale")
		}
		newSample = sample.At > latest
		if newSample {
			sampleDoc := mongoMachineDiagnosticSampleDoc{
				ID:        "machine_diagnostic_sample:" + req.AssetID + ":" + strconv.FormatInt(sample.At, 10),
				Kind:      "machine_diagnostic_sample",
				UpdatedAt: nowText,
				Target:    mongoResourceCatalogTarget{Cluster: req.Cluster, Instance: req.Instance},
				Sample: mongoMachineDiagnosticSampleRecord{
					AssetID:    req.AssetID,
					Cluster:    req.Cluster,
					Instance:   req.Instance,
					HostSHA256: fp,
					AtMs:       sample.At,
					Generation: agent.Generation,
					Payload:    string(payload),
				},
			}
			if _, err := assets.InsertOne(txCtx, sampleDoc); err != nil {
				return err
			}
		}
		if _, err := assets.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "machine_diagnostic_sample"},
			{Key: "sample.asset_id", Value: req.AssetID},
			{Key: "sample.at_ms", Value: bson.D{{Key: "$lt", Value: now.Add(-8 * 24 * time.Hour).UnixMilli()}}},
		}); err != nil {
			return err
		}
		summary := fmt.Sprintf("%s generation=%d at_ms=%d", req.AssetID, agent.Generation, sample.At)
		if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success", CommandSummary: summary}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"at_ms": sample.At, "generation": agent.Generation, "new_sample": newSample}, nil
}
