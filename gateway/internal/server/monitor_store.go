package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoMonitorRunItemRecord struct {
	Seq              int64                     `bson:"seq"`
	ID               int64                     `bson:"id"`
	RunID            string                    `bson:"run_id"`
	Cluster          string                    `bson:"cluster"`
	Instance         string                    `bson:"instance"`
	AssetID          string                    `bson:"asset_id"`
	AssetName        string                    `bson:"asset_name"`
	AssetKind        string                    `bson:"asset_kind"`
	Strategy         string                    `bson:"strategy"`
	CollectorMethod  string                    `bson:"collector_method"`
	Status           string                    `bson:"status"`
	Reason           string                    `bson:"reason"`
	StartedAtMs      int64                     `bson:"started_at_ms"`
	FinishedAtMs     int64                     `bson:"finished_at_ms"`
	DurationMs       int64                     `bson:"duration_ms"`
	Metrics          api.MonitorInspectMetrics `bson:"metrics"`
	Checks           []api.MonitorInspectCheck `bson:"checks"`
	EvidenceJSON     string                    `bson:"evidence_json"`
	ArtifactFormat   string                    `bson:"artifact_format"`
	ArtifactMarkdown string                    `bson:"artifact_markdown"`
	ArtifactJSON     string                    `bson:"artifact_json"`
	RawOutput        string                    `bson:"raw_output"`
}

type mongoMonitorSnapshotRecord struct {
	Seq               int64          `bson:"seq"`
	ID                int64          `bson:"id"`
	Cluster           string         `bson:"cluster"`
	Instance          string         `bson:"instance"`
	AssetID           string         `bson:"asset_id"`
	AssetName         string         `bson:"asset_name"`
	AssetKind         string         `bson:"asset_kind"`
	Strategy          string         `bson:"strategy"`
	CollectorMethod   string         `bson:"collector_method"`
	CollectedAtMs     int64          `bson:"collected_at_ms"`
	RunID             string         `bson:"run_id"`
	Status            string         `bson:"status"`
	CPUCores          *float64       `bson:"cpu_cores,omitempty"`
	CPUTotalCores     *float64       `bson:"cpu_total_cores,omitempty"`
	CPUPercent        *float64       `bson:"cpu_percent,omitempty"`
	MemoryUsedBytes   *float64       `bson:"memory_used_bytes,omitempty"`
	MemoryTotalBytes  *float64       `bson:"memory_total_bytes,omitempty"`
	MemoryPercent     *float64       `bson:"memory_percent,omitempty"`
	DiskUsedBytes     *float64       `bson:"disk_used_bytes,omitempty"`
	DiskTotalBytes    *float64       `bson:"disk_total_bytes,omitempty"`
	DiskPercent       *float64       `bson:"disk_percent,omitempty"`
	NetBytesPerSec    *float64       `bson:"net_bytes_per_sec,omitempty"`
	DiskIOPS          *float64       `bson:"disk_iops,omitempty"`
	DiskLatencyMs     *float64       `bson:"disk_latency_ms,omitempty"`
	GPUPercent        *float64       `bson:"gpu_percent,omitempty"`
	ResponseTimeMs    *float64       `bson:"response_time_ms,omitempty"`
	ErrorRate         *float64       `bson:"error_rate,omitempty"`
	ActiveConnections *float64       `bson:"active_connections,omitempty"`
	RequestsPerSec    *float64       `bson:"requests_per_sec,omitempty"`
	UptimeSeconds     *float64       `bson:"uptime_seconds,omitempty"`
	Load1m            *float64       `bson:"load_1m,omitempty"`
	OSInfo            string         `bson:"os_info"`
	KernelInfo        string         `bson:"kernel_info"`
	Tags              []string       `bson:"tags"`
	Details           map[string]any `bson:"details,omitempty"`
}

type mongoInspectionMetricPointRecord struct {
	Seq           int64   `bson:"seq"`
	Skill         string  `bson:"skill"`
	Key           string  `bson:"key"`
	Label         string  `bson:"label"`
	Unit          string  `bson:"unit"`
	Cluster       string  `bson:"cluster"`
	Instance      string  `bson:"instance"`
	CollectedAtMs int64   `bson:"collected_at_ms"`
	Value         float64 `bson:"value"`
	Status        string  `bson:"status"`
	RunID         string  `bson:"run_id"`
}

type mongoRunsAggregateDoc struct {
	Kind      string                     `bson:"kind"`
	Status    string                     `bson:"status"`
	UpdatedAt string                     `bson:"updated_at"`
	Schedule  monitorScheduleRecord      `bson:"schedule,omitempty"`
	Run       monitorRunRecord           `bson:"run,omitempty"`
	Item      mongoMonitorRunItemRecord  `bson:"item,omitempty"`
	Snap      mongoMonitorSnapshotRecord `bson:"snap,omitempty"`
}

type mongoInspectionMetricDoc struct {
	Kind         string                           `bson:"kind"`
	Status       string                           `bson:"status"`
	UpdatedAt    string                           `bson:"updated_at"`
	ObservedAt   string                           `bson:"observed_at"`
	ObservedAtMs int64                            `bson:"observed_at_ms"`
	Target       bson.D                           `bson:"target"`
	Metric       mongoInspectionMetricPointRecord `bson:"metric"`
}

func buildMongoMonitorScheduleDoc(rec monitorScheduleRecord) bson.D {
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}
	if rec.Targets == nil {
		rec.Targets = []monitorTargetRef{}
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	rec.Skills = normalizeSkillSlugs(rec.Skills)
	rec.Thresholds = normalizeMonitorThresholds(rec.Thresholds)
	return bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: rec.UpdatedAt},
		{Key: "schedule", Value: rec},
	}
}

func buildMongoMonitorRunDoc(run monitorRunRecord, now time.Time) bson.D {
	run.Skills = normalizeSkillSlugs(run.Skills)
	return bson.D{
		{Key: "kind", Value: "monitor_run"},
		{Key: "status", Value: run.Status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "run", Value: run},
	}
}

// mongoMonitorArtifactChunkDoc stores one shard of an oversized artifact
// payload. MongoDB documents have a hard 16 MiB limit, so a single item's
// artifact can exceed one document; shards live in their own collection and are
// reassembled on read. Nothing is truncated.
type mongoMonitorArtifactChunkDoc struct {
	Kind   string `bson:"kind"`
	RunID  string `bson:"run_id"`
	ItemID int64  `bson:"item_id"`
	Field  string `bson:"field"`
	Part   int    `bson:"part"`
	Data   string `bson:"data"`
}

const mongoMonitorArtifactChunkKind = "monitor_run_item_artifact"

func appendMongoArtifactChunkDocs(docs []any, runID string, itemID int64, field, value string) []any {
	for i, part := range splitUTF8Chunks(value, monitorArtifactStorageChunkBytes) {
		docs = append(docs, mongoMonitorArtifactChunkDoc{
			Kind:   mongoMonitorArtifactChunkKind,
			RunID:  runID,
			ItemID: itemID,
			Field:  field,
			Part:   i,
			Data:   part,
		})
	}
	return docs
}

func buildMongoMonitorRunItemDoc(runID string, seq int64, item monitorRunItemRecord, evidenceJSON, artifactJSONStr string, now time.Time) bson.D {
	checks := item.Checks
	if checks == nil {
		checks = []api.MonitorInspectCheck{}
	}
	return bson.D{
		{Key: "kind", Value: "monitor_run_item"},
		{Key: "status", Value: item.Status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "item", Value: mongoMonitorRunItemRecord{
			Seq:              seq,
			ID:               seq,
			RunID:            runID,
			Cluster:          item.Cluster,
			Instance:         item.Instance,
			AssetID:          item.AssetID,
			AssetName:        item.AssetName,
			AssetKind:        item.AssetKind,
			Strategy:         item.Strategy,
			CollectorMethod:  item.CollectorMethod,
			Status:           item.Status,
			Reason:           item.Reason,
			StartedAtMs:      item.StartedAtMs,
			FinishedAtMs:     item.FinishedAtMs,
			DurationMs:       item.DurationMs,
			Metrics:          item.Metrics,
			Checks:           checks,
			EvidenceJSON:     evidenceJSON,
			ArtifactFormat:   item.ArtifactFormat,
			ArtifactMarkdown: sanitizeArtifact(item.ArtifactMarkdown),
			ArtifactJSON:     artifactJSONStr,
			RawOutput:        sanitizeArtifact(item.RawOutput),
		}},
	}
}

func buildMongoMonitorSnapshotDoc(runID string, seq int64, s monitorResourceSnapshot, now time.Time) bson.D {
	tags := s.Tags
	if tags == nil {
		tags = []string{}
	}
	return bson.D{
		{Key: "kind", Value: "monitor_resource_snapshot"},
		{Key: "status", Value: s.Status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "snap", Value: mongoMonitorSnapshotRecord{
			Seq:               seq,
			ID:                seq,
			Cluster:           s.Cluster,
			Instance:          s.Instance,
			AssetID:           s.AssetID,
			AssetName:         s.AssetName,
			AssetKind:         s.AssetKind,
			Strategy:          s.Strategy,
			CollectorMethod:   s.CollectorMethod,
			CollectedAtMs:     s.CollectedAtMs,
			RunID:             runID,
			Status:            s.Status,
			CPUCores:          s.CPUCores,
			CPUTotalCores:     s.CPUTotalCores,
			CPUPercent:        s.CPUPercent,
			MemoryUsedBytes:   s.MemoryUsedBytes,
			MemoryTotalBytes:  s.MemoryTotalBytes,
			MemoryPercent:     s.MemoryPercent,
			DiskUsedBytes:     s.DiskUsedBytes,
			DiskTotalBytes:    s.DiskTotalBytes,
			DiskPercent:       s.DiskPercent,
			NetBytesPerSec:    s.NetBytesPerSec,
			DiskIOPS:          s.DiskIOPS,
			DiskLatencyMs:     s.DiskLatencyMs,
			GPUPercent:        s.GPUPercent,
			ResponseTimeMs:    s.ResponseTimeMs,
			ErrorRate:         s.ErrorRate,
			ActiveConnections: s.ActiveConnections,
			RequestsPerSec:    s.RequestsPerSec,
			UptimeSeconds:     s.UptimeSeconds,
			Load1m:            s.Load1m,
			OSInfo:            s.OSInfo,
			KernelInfo:        s.KernelInfo,
			Tags:              tags,
			Details:           s.Details,
		}},
	}
}

func buildMongoInspectionMetricDoc(pt mongoInspectionMetricPointRecord, now time.Time) bson.D {
	observedText := formatTime(time.UnixMilli(pt.CollectedAtMs).UTC())
	return bson.D{
		{Key: "kind", Value: "inspection_metric_point"},
		{Key: "status", Value: pt.Status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "observed_at", Value: observedText},
		{Key: "observed_at_ms", Value: pt.CollectedAtMs},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: pt.Cluster},
			{Key: "instance", Value: pt.Instance},
		}},
		{Key: "metric", Value: pt},
	}
}

func monitorScheduleFromDoc(rec monitorScheduleRecord) monitorScheduleRecord {
	if rec.Targets == nil {
		rec.Targets = []monitorTargetRef{}
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	rec.Skills = normalizeSkillSlugs(rec.Skills)
	rec.Prompt = strings.TrimSpace(rec.Prompt)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.Thresholds = normalizeMonitorThresholds(rec.Thresholds)
	return rec
}

func monitorSnapshotFromMongo(rec mongoMonitorSnapshotRecord) monitorResourceSnapshot {
	tags := append([]string{}, rec.Tags...)
	if tags == nil {
		tags = []string{}
	}
	return monitorResourceSnapshot{
		ID:                rec.ID,
		Cluster:           rec.Cluster,
		Instance:          rec.Instance,
		AssetID:           rec.AssetID,
		AssetName:         rec.AssetName,
		AssetKind:         rec.AssetKind,
		Strategy:          rec.Strategy,
		CollectorMethod:   rec.CollectorMethod,
		CollectedAtMs:     rec.CollectedAtMs,
		RunID:             rec.RunID,
		Status:            rec.Status,
		CPUCores:          rec.CPUCores,
		CPUTotalCores:     rec.CPUTotalCores,
		CPUPercent:        rec.CPUPercent,
		MemoryUsedBytes:   rec.MemoryUsedBytes,
		MemoryTotalBytes:  rec.MemoryTotalBytes,
		MemoryPercent:     rec.MemoryPercent,
		DiskUsedBytes:     rec.DiskUsedBytes,
		DiskTotalBytes:    rec.DiskTotalBytes,
		DiskPercent:       rec.DiskPercent,
		NetBytesPerSec:    rec.NetBytesPerSec,
		DiskIOPS:          rec.DiskIOPS,
		DiskLatencyMs:     rec.DiskLatencyMs,
		GPUPercent:        rec.GPUPercent,
		ResponseTimeMs:    rec.ResponseTimeMs,
		ErrorRate:         rec.ErrorRate,
		ActiveConnections: rec.ActiveConnections,
		RequestsPerSec:    rec.RequestsPerSec,
		UptimeSeconds:     rec.UptimeSeconds,
		Load1m:            rec.Load1m,
		OSInfo:            rec.OSInfo,
		KernelInfo:        rec.KernelInfo,
		Tags:              tags,
		Details:           rec.Details,
	}
}

// GetMonitorSchedule returns one monitor schedule by ID or sql.ErrNoRows.
func (s *MongoGatewayStore) GetMonitorSchedule(ctx context.Context, id string) (monitorScheduleRecord, error) {
	if s == nil || s.database == nil {
		return monitorScheduleRecord{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoRunsAggregateDoc
	err := s.Collection("runs").FindOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.id", Value: id},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return monitorScheduleRecord{}, sql.ErrNoRows
	}
	if err != nil {
		return monitorScheduleRecord{}, err
	}
	return monitorScheduleFromDoc(doc.Schedule), nil
}

// SaveMonitorSchedule creates or updates one monitor schedule in runs.
func (s *MongoGatewayStore) SaveMonitorSchedule(ctx context.Context, rec monitorScheduleRecord, isUpdate bool) (monitorScheduleRecord, error) {
	if s == nil || s.database == nil {
		return rec, errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	nowStr := formatTime(now)
	rec.Skills = normalizeSkillSlugs(rec.Skills)
	rec.Prompt = strings.TrimSpace(rec.Prompt)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.Thresholds = normalizeMonitorThresholds(rec.Thresholds)
	if rec.Targets == nil {
		rec.Targets = []monitorTargetRef{}
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}

	runsCol := s.Collection("runs")
	if !isUpdate {
		if rec.ID == "" {
			rec.ID = "sched_" + agentserver.RandomHex(8)
		}
		rec.CreatedAt = nowStr
		rec.UpdatedAt = nowStr
		if rec.Enabled && rec.NextRunAtMs <= 0 {
			rec.NextRunAtMs = now.Add(time.Duration(rec.IntervalSeconds) * time.Second).UnixMilli()
		}
		if _, err := runsCol.InsertOne(ctx, buildMongoMonitorScheduleDoc(rec)); err != nil {
			return rec, err
		}
		return s.GetMonitorSchedule(ctx, rec.ID)
	}

	var existingDoc mongoRunsAggregateDoc
	err := runsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.id", Value: rec.ID},
	}).Decode(&existingDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return rec, sql.ErrNoRows
	}
	if err != nil {
		return rec, err
	}
	existing := existingDoc.Schedule
	rec.CreatedBy = existing.CreatedBy
	rec.CreatedAt = existing.CreatedAt
	rec.LastRunAtMs = existing.LastRunAtMs
	rec.LastRunID = existing.LastRunID
	rec.LastStatus = existing.LastStatus
	rec.UpdatedAt = nowStr
	if rec.Enabled && rec.NextRunAtMs <= 0 {
		rec.NextRunAtMs = now.Add(time.Duration(rec.IntervalSeconds) * time.Second).UnixMilli()
	}
	if _, err := runsCol.ReplaceOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_schedule"},
			{Key: "schedule.id", Value: rec.ID},
		},
		buildMongoMonitorScheduleDoc(rec),
	); err != nil {
		return rec, err
	}
	return s.GetMonitorSchedule(ctx, rec.ID)
}

// ToggleMonitorSchedule updates a schedule's enabled flag and advances due timestamps.
func (s *MongoGatewayStore) ToggleMonitorSchedule(ctx context.Context, id string, enabled bool) (monitorScheduleRecord, error) {
	if s == nil || s.database == nil {
		return monitorScheduleRecord{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	cur, err := s.GetMonitorSchedule(ctx, id)
	if err != nil {
		return cur, err
	}
	now := time.Now().UTC()
	nextRun := cur.NextRunAtMs
	if enabled && nextRun <= now.UnixMilli() {
		nextRun = now.Add(time.Duration(cur.IntervalSeconds) * time.Second).UnixMilli()
	}
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	nowStr := formatTime(now)
	if _, err := s.Collection("runs").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_schedule"},
			{Key: "schedule.id", Value: id},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: status},
			{Key: "updated_at", Value: nowStr},
			{Key: "schedule.enabled", Value: enabled},
			{Key: "schedule.next_run_at_ms", Value: nextRun},
			{Key: "schedule.updated_at", Value: nowStr},
		}}},
	); err != nil {
		return cur, err
	}
	return s.GetMonitorSchedule(ctx, id)
}

// DeleteMonitorSchedule removes a monitor schedule by ID.
func (s *MongoGatewayStore) DeleteMonitorSchedule(ctx context.Context, id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	res, err := s.Collection("runs").DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_schedule"},
		{Key: "schedule.id", Value: id},
	})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ClaimDueMonitorSchedules atomically picks up to limit due schedules and advances next_run_at_ms.
func (s *MongoGatewayStore) ClaimDueMonitorSchedules(ctx context.Context, now time.Time, limit int) ([]monitorScheduleRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if limit <= 0 {
		limit = 4
	}
	nowUTC := now.UTC()
	nowMs := nowUTC.UnixMilli()
	nowStr := formatTime(nowUTC)

	var claimed []monitorScheduleRecord
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		runsCol := s.Collection("runs")
		cursor, err := runsCol.Find(
			txCtx,
			bson.D{
				{Key: "kind", Value: "monitor_schedule"},
				{Key: "schedule.enabled", Value: true},
				{Key: "schedule.next_run_at_ms", Value: bson.D{
					{Key: "$gt", Value: int64(0)},
					{Key: "$lte", Value: nowMs},
				}},
			},
			options.Find().
				SetSort(bson.D{
					{Key: "schedule.next_run_at_ms", Value: 1},
					{Key: "schedule.id", Value: 1},
				}).
				SetLimit(int64(limit)),
		)
		if err != nil {
			return err
		}
		claimed = nil
		for cursor.Next(txCtx) {
			var doc mongoRunsAggregateDoc
			if err := cursor.Decode(&doc); err != nil {
				cursor.Close(txCtx)
				return err
			}
			claimed = append(claimed, monitorScheduleFromDoc(doc.Schedule))
		}
		if err := cursor.Err(); err != nil {
			cursor.Close(txCtx)
			return err
		}
		_ = cursor.Close(txCtx)

		for i := range claimed {
			stepMs := int64(claimed[i].IntervalSeconds) * 1000
			if stepMs < 60_000 {
				stepMs = 60_000
			}
			nextMs := nowMs + stepMs
			if _, err := runsCol.UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "monitor_schedule"},
					{Key: "schedule.id", Value: claimed[i].ID},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: nowStr},
					{Key: "schedule.next_run_at_ms", Value: nextMs},
					{Key: "schedule.updated_at", Value: nowStr},
				}}},
			); err != nil {
				return err
			}
			claimed[i].NextRunAtMs = nextMs
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// CreateMonitorRun persists a new running monitor execution record.
func (s *MongoGatewayStore) CreateMonitorRun(ctx context.Context, run monitorRunRecord) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	_, err := s.Collection("runs").InsertOne(ctx, buildMongoMonitorRunDoc(run, time.Now().UTC()))
	return err
}

// PersistMonitorRunResults atomically records run items, resource snapshots,
// extracted inspection metrics, bridged asset monitor series, final run status,
// schedule summary, and outbox platform events.
func (s *MongoGatewayStore) PersistMonitorRunResults(
	ctx context.Context,
	run monitorRunRecord,
	items []monitorRunItemRecord,
	snapshots []monitorResourceSnapshot,
	seriesPoints []monitorSeriesBridgeEntry,
) (int, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	nowStr := formatTime(now)
	var written int

	for _, item := range items {
		if len(item.ArtifactMarkdown) > monitorArtifactStorageChunkBytes ||
			len(item.RawOutput) > monitorArtifactStorageChunkBytes ||
			len(item.ArtifactJSON) > monitorArtifactStorageChunkBytes {
			if err := ensureMongoRunItemArtifactIndexes(ctx, s); err != nil {
				return 0, err
			}
			break
		}
	}

	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		written = 0
		runsCol := s.Collection("runs")
		obsCol := s.Collection("observations")

		extractions := make([]monitorMetricExtraction, len(items))
		for i := range items {
			extractions[i] = extractInspectionMetricForItem(run, items[i])
		}

		if len(items) > 0 {
			itemDocs := make([]any, 0, len(items))
			var chunkDocs []any
			for i, item := range items {
				evidence := sanitizeMonitorEvidence(item.Evidence)
				if extraction := extractions[i]; len(extraction.Points) > 0 || extraction.Skipped > 0 {
					if evidence == nil {
						evidence = map[string]any{}
					}
					evidence["inspection_metrics"] = map[string]any{
						"extracted": len(extraction.Points),
						"skipped":   extraction.Skipped,
					}
				}
				evidenceJSON, _ := json.Marshal(evidence)
				artifactJSONStr := ""
				if len(item.ArtifactJSON) > 0 && json.Valid(item.ArtifactJSON) {
					candidate := agentserver.RedactSecretText(string(item.ArtifactJSON))
					if json.Valid([]byte(candidate)) {
						artifactJSONStr = candidate
					}
				}
				// MongoDB caps one document at 16 MiB. Oversized payloads are
				// sharded into their own documents instead of being dropped.
				itemID := int64(i + 1)
				markdown := sanitizeArtifact(item.ArtifactMarkdown)
				rawOutput := sanitizeArtifact(item.RawOutput)
				inline := item
				inline.ArtifactMarkdown = ""
				inline.RawOutput = ""
				if len(markdown) > monitorArtifactStorageChunkBytes {
					chunkDocs = appendMongoArtifactChunkDocs(chunkDocs, run.ID, itemID, "artifact_markdown", markdown)
				} else {
					inline.ArtifactMarkdown = markdown
				}
				if len(rawOutput) > monitorArtifactStorageChunkBytes {
					chunkDocs = appendMongoArtifactChunkDocs(chunkDocs, run.ID, itemID, "raw_output", rawOutput)
				} else {
					inline.RawOutput = rawOutput
				}
				inlineArtifactJSON := artifactJSONStr
				if len(artifactJSONStr) > monitorArtifactStorageChunkBytes {
					chunkDocs = appendMongoArtifactChunkDocs(chunkDocs, run.ID, itemID, "artifact_json", artifactJSONStr)
					inlineArtifactJSON = ""
				}
				itemDocs = append(itemDocs, buildMongoMonitorRunItemDoc(run.ID, itemID, inline, string(evidenceJSON), inlineArtifactJSON, now))
			}
			if _, err := runsCol.InsertMany(txCtx, itemDocs); err != nil {
				return err
			}
			if len(chunkDocs) > 0 {
				if _, err := s.Collection("run_item_artifacts").InsertMany(txCtx, chunkDocs); err != nil {
					return err
				}
			}
		}

		providedSnapshotTargets := make(map[string]bool, len(snapshots))
		pendingSnaps := make([]monitorResourceSnapshot, 0, len(snapshots)+len(items))
		for _, snap := range snapshots {
			providedSnapshotTargets[tunnelKey(snap.Cluster, snap.Instance)] = true
			pendingSnaps = append(pendingSnaps, snap)
		}

		metricDocs := make([]any, 0)
		var metricSeq int64
		for i, ext := range extractions {
			if len(ext.Points) == 0 || ext.SkillSlug == "" || i >= len(items) {
				continue
			}
			it := items[i]
			for _, pt := range ext.Points {
				metricSeq++
				status := pt.Status
				if status == "" {
					status = it.Status
				}
				metricDocs = append(metricDocs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
					Seq:           metricSeq,
					Skill:         ext.SkillSlug,
					Key:           pt.Key,
					Label:         pt.Label,
					Unit:          pt.Unit,
					Cluster:       it.Cluster,
					Instance:      it.Instance,
					CollectedAtMs: ext.CollectedAtMs,
					Value:         pt.Value,
					Status:        status,
					RunID:         run.ID,
				}, now))
			}
			if !providedSnapshotTargets[tunnelKey(it.Cluster, it.Instance)] {
				if snap, ok := buildInspectionMetricSnapshot(run, it, ext); ok {
					pendingSnaps = append(pendingSnaps, snap)
				}
			}
		}

		if len(pendingSnaps) > 0 {
			startSeq, err := reserveMongoSequenceBlock(txCtx, s, gatewayMongoMonitorSnapshotSeqDocID, "monitor_snapshot_seq", int64(len(pendingSnaps)))
			if err != nil {
				return err
			}
			snapDocs := make([]any, 0, len(pendingSnaps))
			for idx, snap := range pendingSnaps {
				snapDocs = append(snapDocs, buildMongoMonitorSnapshotDoc(run.ID, startSeq+int64(idx), snap, now))
			}
			if _, err := runsCol.InsertMany(txCtx, snapDocs); err != nil {
				return err
			}
		}

		if len(metricDocs) > 0 {
			if _, err := obsCol.InsertMany(txCtx, metricDocs); err != nil {
				return err
			}
		}

		bridged, monitorEvents, err := bridgeMongoMonitorSeriesPoints(txCtx, s, run, items, extractions, seriesPoints, now, nowStr)
		if err != nil {
			return err
		}

		written = len(metricDocs) + bridged + len(pendingSnaps)
		run.MetricsWritten = written
		if _, err := runsCol.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "monitor_run"},
				{Key: "run.id", Value: run.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: run.Status},
				{Key: "updated_at", Value: nowStr},
				{Key: "run.status", Value: run.Status},
				{Key: "run.total_targets", Value: run.TotalTargets},
				{Key: "run.total_assets", Value: run.TotalAssets},
				{Key: "run.passed_checks", Value: run.PassedChecks},
				{Key: "run.warning_checks", Value: run.WarningChecks},
				{Key: "run.failed_checks", Value: run.FailedChecks},
				{Key: "run.skipped_checks", Value: run.SkippedChecks},
				{Key: "run.offline_targets", Value: run.OfflineTargets},
				{Key: "run.metrics_written", Value: run.MetricsWritten},
				{Key: "run.finished_at_ms", Value: run.FinishedAtMs},
				{Key: "run.duration_ms", Value: run.DurationMs},
				{Key: "run.summary", Value: run.Summary},
				{Key: "run.ai_analysis", Value: run.AIAnalysis},
			}}},
		); err != nil {
			return err
		}

		if run.ScheduleID != "" {
			_, _ = runsCol.UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "monitor_schedule"},
					{Key: "schedule.id", Value: run.ScheduleID},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: nowStr},
					{Key: "schedule.last_run_at_ms", Value: run.StartedAtMs},
					{Key: "schedule.last_run_id", Value: run.ID},
					{Key: "schedule.last_status", Value: run.Status},
					{Key: "schedule.updated_at", Value: nowStr},
				}}},
			)
		}

		finishedAt := run.FinishedAtMs
		if finishedAt == 0 {
			finishedAt = time.Now().UnixMilli()
		}
		evCluster, evInstance, inspectionPayload := buildInspectionRunWebhookPayload(run, items, finishedAt)
		inspectionEvent, err := newPlatformEvent("inspection.run.finished", time.UnixMilli(finishedAt), run.TriggeredBy, evCluster, evInstance, run.ID, inspectionPayload, fmt.Sprintf("inspection:%s:finished", run.ID))
		if err != nil {
			return err
		}
		for _, ev := range append(monitorEvents, inspectionEvent) {
			if _, _, err := s.enqueuePlatformEventInContext(txCtx, ev); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if s.webhookWake != nil {
		s.webhookWake()
	}
	return written, nil
}

func reserveMongoSequenceBlock(ctx context.Context, s *MongoGatewayStore, seqDocID, kind string, count int64) (int64, error) {
	if count <= 0 {
		return 0, nil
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
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: count}}},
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
	start := seq.Seq - count + 1
	if start <= 0 {
		return 0, errors.New("gateway_mongodb_seq_invalid")
	}
	return start, nil
}

func bridgeMongoMonitorSeriesPoints(
	ctx context.Context,
	s *MongoGatewayStore,
	run monitorRunRecord,
	items []monitorRunItemRecord,
	extractions []monitorMetricExtraction,
	seriesPoints []monitorSeriesBridgeEntry,
	now time.Time,
	nowStr string,
) (int, []PlatformEvent, error) {
	merged := append([]monitorSeriesBridgeEntry(nil), seriesPoints...)
	hostAssetCache := make(map[string]string, len(items))
	resolveTargetHostAsset := func(cluster, instance string) string {
		k := tunnelKey(cluster, instance)
		if cached, ok := hostAssetCache[k]; ok {
			return cached
		}
		assetID := instance
		cursor, err := s.Collection("assets").Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "inventory_machine"},
				{Key: "machine.cluster", Value: cluster},
				{Key: "machine.instance", Value: instance},
			},
			options.Find().SetProjection(bson.D{
				{Key: "machine.asset_id", Value: 1},
				{Key: "machine.kind", Value: 1},
			}),
		)
		if err == nil {
			var bestID string
			bestVM := false
			for cursor.Next(ctx) {
				var doc mongoInventoryMachineDoc
				if cursor.Decode(&doc) != nil {
					continue
				}
				cand := doc.Machine.AssetID
				if !monitorID(cand) {
					continue
				}
				isVM := doc.Machine.Kind == "vm"
				if bestID == "" || (isVM && !bestVM) || (isVM == bestVM && cand < bestID) {
					bestID = cand
					bestVM = isVM
				}
			}
			_ = cursor.Close(ctx)
			if bestID != "" {
				assetID = bestID
			}
		}
		hostAssetCache[k] = assetID
		return assetID
	}

	type seriesDedupKey struct {
		cluster, instance, assetType, assetID, ns, origin, metric, device string
	}
	seenSeries := make(map[seriesDedupKey]bool, len(merged))
	for _, entry := range merged {
		p := entry.Point
		seenSeries[seriesDedupKey{entry.Cluster, entry.Instance, p.Type, p.AssetID, p.Namespace, p.Origin, p.Metric, p.DeviceID}] = true
	}

	nowMs := now.UnixMilli()
	for i, item := range items {
		for _, pt := range extractArtifactSeriesPoints(item.ArtifactJSON) {
			k := seriesDedupKey{item.Cluster, item.Instance, pt.Type, pt.AssetID, pt.Namespace, pt.Origin, pt.Metric, pt.DeviceID}
			if seenSeries[k] {
				continue
			}
			seenSeries[k] = true
			merged = append(merged, monitorSeriesBridgeEntry{
				Cluster:  item.Cluster,
				Instance: item.Instance,
				Point:    pt,
			})
		}
		collectedAt := monitorMetricCollectedAtMs(run, item)
		if i < len(extractions) && extractions[i].CollectedAtMs > 0 {
			collectedAt = extractions[i].CollectedAtMs
		}
		if collectedAt > nowMs {
			collectedAt = nowMs
		}
		hostID := resolveTargetHostAsset(item.Cluster, item.Instance)
		for _, pt := range deriveArtifactSeriesPoints(item, collectedAt, hostID) {
			k := seriesDedupKey{item.Cluster, item.Instance, pt.Type, pt.AssetID, pt.Namespace, pt.Origin, pt.Metric, pt.DeviceID}
			if seenSeries[k] {
				continue
			}
			seenSeries[k] = true
			merged = append(merged, monitorSeriesBridgeEntry{
				Cluster:  item.Cluster,
				Instance: item.Instance,
				Point:    pt,
			})
		}
	}

	if len(merged) == 0 {
		return 0, nil, nil
	}
	bridged := 0
	var monitorEvents []PlatformEvent
	for _, entry := range merged {
		pt := entry.Point
		origin := pt.Origin
		if !monitorOrigins[origin] {
			continue
		}
		in := monitorInput{
			DeviceID:     pt.DeviceID,
			monitorAsset: monitorAsset{Type: pt.Type, AssetID: pt.AssetID, Namespace: pt.Namespace},
			Metric:       pt.Metric,
			Unit:         pt.Unit,
			monitorPoint: monitorPoint{At: pt.AtMs, Status: pt.Status, Value: pt.Value},
		}
		if !in.valid(now) {
			continue
		}
		req := monitorRequest{Cluster: entry.Cluster, Instance: entry.Instance}
		events, err := s.storeMongoMonitorPoint(ctx, req, in, origin, "", nowStr)
		if err == nil {
			monitorEvents = append(monitorEvents, events...)
			bridged++
		}
	}
	return bridged, monitorEvents, nil
}

func monitorRunItemFromMongo(rec mongoMonitorRunItemRecord) monitorRunItemRecord {
	item := monitorRunItemRecord{
		ID:               rec.ID,
		RunID:            rec.RunID,
		Cluster:          rec.Cluster,
		Instance:         rec.Instance,
		AssetID:          rec.AssetID,
		AssetName:        rec.AssetName,
		AssetKind:        rec.AssetKind,
		Strategy:         rec.Strategy,
		CollectorMethod:  rec.CollectorMethod,
		Status:           rec.Status,
		Reason:           rec.Reason,
		StartedAtMs:      rec.StartedAtMs,
		FinishedAtMs:     rec.FinishedAtMs,
		DurationMs:       rec.DurationMs,
		Metrics:          rec.Metrics,
		Checks:           append([]api.MonitorInspectCheck{}, rec.Checks...),
		ArtifactFormat:   rec.ArtifactFormat,
		ArtifactMarkdown: rec.ArtifactMarkdown,
		RawOutput:        rec.RawOutput,
		ArtifactState:    monitorArtifactStatePresent,
	}
	if item.Checks == nil {
		item.Checks = []api.MonitorInspectCheck{}
	}
	if rec.EvidenceJSON != "" {
		_ = json.Unmarshal([]byte(rec.EvidenceJSON), &item.Evidence)
	}
	item.DispatchMode = monitorItemDispatchMode(item.Evidence)
	if compact, ok := compactValidJSON(rec.ArtifactJSON); ok {
		item.ArtifactJSON = compact
	}
	return item
}

func (s *MongoGatewayStore) loadVisibleRunItemsByRunIDs(ctx context.Context, auth TokenAuth, isAdmin bool, runIDs []string) (map[string][]monitorRunItemRecord, error) {
	byRun := make(map[string][]monitorRunItemRecord, len(runIDs))
	if len(runIDs) == 0 {
		return byRun, nil
	}
	idList := make(bson.A, 0, len(runIDs))
	for _, id := range runIDs {
		idList = append(idList, id)
	}
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run_item"},
			{Key: "item.run_id", Value: bson.D{{Key: "$in", Value: idList}}},
		},
		options.Find().SetSort(bson.D{
			{Key: "item.run_id", Value: 1},
			{Key: "item.seq", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	targetCache := make(map[string]bool)
	canSeeTarget := func(cluster, instance string) bool {
		if isAdmin {
			return true
		}
		k := cluster + "\x00" + instance
		if ok, cached := targetCache[k]; cached {
			return ok
		}
		ok := s.UserCanUseTarget(auth.UserID, cluster, instance)
		targetCache[k] = ok
		return ok
	}

	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if !canSeeTarget(doc.Item.Cluster, doc.Item.Instance) {
			continue
		}
		item := monitorRunItemFromMongo(doc.Item)
		byRun[item.RunID] = append(byRun[item.RunID], item)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	if err := attachMongoArtifactChunks(ctx, s, byRun); err != nil {
		return nil, err
	}
	return byRun, nil
}

// attachMongoArtifactChunks reassembles oversized artifact payloads that were
// stored as separate shard documents. Items without shards are untouched.
func attachMongoArtifactChunks(ctx context.Context, s *MongoGatewayStore, byRun map[string][]monitorRunItemRecord) error {
	runIDs := make([]string, 0, len(byRun))
	hasItems := false
	for runID, items := range byRun {
		if len(items) == 0 {
			continue
		}
		runIDs = append(runIDs, runID)
		hasItems = true
	}
	if !hasItems {
		return nil
	}
	idList := make(bson.A, 0, len(runIDs))
	for _, id := range runIDs {
		idList = append(idList, id)
	}
	cursor, err := s.Collection("run_item_artifacts").Find(ctx, bson.D{
		{Key: "kind", Value: mongoMonitorArtifactChunkKind},
		{Key: "run_id", Value: bson.D{{Key: "$in", Value: idList}}},
	}, options.Find().SetSort(bson.D{
		{Key: "run_id", Value: 1},
		{Key: "item_id", Value: 1},
		{Key: "field", Value: 1},
		{Key: "part", Value: 1},
	}))
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)

	type chunkKey struct {
		runID  string
		itemID int64
		field  string
	}
	parts := make(map[chunkKey][]string)
	for cursor.Next(ctx) {
		var doc mongoMonitorArtifactChunkDoc
		if err := cursor.Decode(&doc); err != nil {
			return err
		}
		key := chunkKey{runID: doc.RunID, itemID: doc.ItemID, field: doc.Field}
		parts[key] = append(parts[key], doc.Data)
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	if len(parts) == 0 {
		return nil
	}
	joined := make(map[chunkKey]string, len(parts))
	for key, chunks := range parts {
		joined[key] = strings.Join(chunks, "")
	}
	for runID, items := range byRun {
		for i := range items {
			key := func(field string) chunkKey {
				return chunkKey{runID: runID, itemID: items[i].ID, field: field}
			}
			if v, ok := joined[key("artifact_markdown")]; ok {
				items[i].ArtifactMarkdown = v
			}
			if v, ok := joined[key("raw_output")]; ok {
				items[i].RawOutput = v
			}
			if v, ok := joined[key("artifact_json")]; ok {
				items[i].ArtifactJSON = json.RawMessage(v)
			}
		}
	}
	return nil
}

// ListMonitorRunsFiltered lists monitor runs visible to auth with target-grant
// projection for non-admin callers.
func (s *MongoGatewayStore) ListMonitorRunsFiltered(ctx context.Context, auth TokenAuth, filter monitorRunListFilter) ([]monitorRunRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	isAdmin := s.UserIsPlatformAdmin(auth.UserID)
	runsCol := s.Collection("runs")

	runFilter := bson.D{{Key: "kind", Value: "monitor_run"}}
	if filter.ScheduleID != "" {
		runFilter = append(runFilter, bson.E{Key: "run.schedule_id", Value: filter.ScheduleID})
	}
	if filter.Skill != "" {
		runFilter = append(runFilter, bson.E{Key: "run.skills", Value: filter.Skill})
	}
	if filter.Status != "" && isAdmin {
		runFilter = append(runFilter, bson.E{Key: "run.status", Value: filter.Status})
	}
	if before := filter.Before; before != nil {
		runFilter = append(runFilter, bson.E{Key: "$or", Value: bson.A{
			bson.M{"run.started_at_ms": bson.M{"$lt": before.StartedAtMs}},
			bson.M{"run.started_at_ms": before.StartedAtMs, "run.id": bson.M{"$lt": before.ID}},
		}})
	}
	if filter.Cluster != "" && filter.Instance != "" {
		projection := bson.D{{Key: "item.run_id", Value: 1}}
		if filter.RepositoryID != "" {
			projection = append(projection, bson.E{Key: "item.evidence_json", Value: 1})
		}
		itemCursor, err := runsCol.Find(ctx, bson.D{
			{Key: "kind", Value: "monitor_run_item"},
			{Key: "item.cluster", Value: filter.Cluster},
			{Key: "item.instance", Value: filter.Instance},
		}, options.Find().SetProjection(projection))
		if err != nil {
			return nil, err
		}
		idSet := make(map[string]struct{})
		runIDs := make(bson.A, 0)
		for itemCursor.Next(ctx) {
			var doc mongoRunsAggregateDoc
			if err := itemCursor.Decode(&doc); err != nil {
				_ = itemCursor.Close(ctx)
				return nil, err
			}
			if doc.Item.RunID != "" {
				if filter.RepositoryID != "" {
					var evidence struct {
						RepositoryID string `json:"repository_id"`
					}
					if json.Unmarshal([]byte(doc.Item.EvidenceJSON), &evidence) != nil || evidence.RepositoryID != filter.RepositoryID {
						continue
					}
				}
				if _, seen := idSet[doc.Item.RunID]; !seen {
					idSet[doc.Item.RunID] = struct{}{}
					runIDs = append(runIDs, doc.Item.RunID)
				}
			}
		}
		_ = itemCursor.Close(ctx)
		if err := itemCursor.Err(); err != nil {
			return nil, err
		}
		if len(runIDs) == 0 {
			return []monitorRunRecord{}, nil
		}
		runFilter = append(runFilter, bson.E{Key: "run.id", Value: bson.D{{Key: "$in", Value: runIDs}}})
	}

	findOpts := options.Find().SetSort(bson.D{
		{Key: "run.started_at_ms", Value: -1},
		{Key: "run.id", Value: -1},
	})
	if isAdmin || filter.RepositoryID != "" {
		findOpts.SetLimit(int64(limit))
	}

	cursor, err := runsCol.Find(ctx, runFilter, findOpts)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	candidates := make([]monitorRunRecord, 0)
	candidateIDs := make([]string, 0)
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		run := doc.Run
		run.Skills = normalizeSkillSlugs(run.Skills)
		candidates = append(candidates, run)
		candidateIDs = append(candidateIDs, run.ID)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	if isAdmin || len(candidates) == 0 {
		return candidates, nil
	}

	byRun, err := s.loadVisibleRunItemsByRunIDs(ctx, auth, false, candidateIDs)
	if err != nil {
		return nil, err
	}
	out := make([]monitorRunRecord, 0, len(candidates))
	for _, run := range candidates {
		vis := byRun[run.ID]
		if len(vis) == 0 && run.TriggeredBy != auth.UserID {
			continue
		}
		if len(vis) > 0 {
			run = projectMonitorRunForVisibleItems(run, vis)
		} else if run.TotalTargets > 0 || run.TotalAssets > 0 {
			run.AIAnalysis = nil
		}
		if filter.Status != "" && run.Status != filter.Status {
			continue
		}
		out = append(out, run)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// GetMonitorRunDetail returns a run and its visible items or sql.ErrNoRows.
func (s *MongoGatewayStore) GetMonitorRunDetail(ctx context.Context, auth TokenAuth, runID string) (monitorRunRecord, []monitorRunItemRecord, error) {
	if s == nil || s.database == nil {
		return monitorRunRecord{}, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoRunsAggregateDoc
	err := s.Collection("runs").FindOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_run"},
		{Key: "run.id", Value: runID},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return monitorRunRecord{}, nil, sql.ErrNoRows
	}
	if err != nil {
		return monitorRunRecord{}, nil, err
	}
	run := doc.Run
	run.Skills = normalizeSkillSlugs(run.Skills)
	run.ArtifactState = monitorArtifactStatePresent

	isAdmin := s.UserIsPlatformAdmin(auth.UserID)
	byRun, err := s.loadVisibleRunItemsByRunIDs(ctx, auth, isAdmin, []string{run.ID})
	if err != nil {
		return run, nil, err
	}
	items := byRun[run.ID]
	if items == nil {
		items = []monitorRunItemRecord{}
	}
	if !isAdmin && len(items) == 0 && run.TriggeredBy != auth.UserID {
		return run, nil, sql.ErrNoRows
	}
	if !isAdmin && len(items) > 0 {
		run = projectMonitorRunForVisibleItems(run, items)
	} else if !isAdmin && (run.TotalTargets > 0 || run.TotalAssets > 0) {
		run.AIAnalysis = nil
	}
	attachMongoMonitorRunItemDiffs(ctx, s, run, items)
	return run, items, nil
}

func ensureMongoRunItemArtifactIndexes(ctx context.Context, s *MongoGatewayStore) error {
	if s == nil || s.database == nil {
		return nil
	}
	return createMongoIndexes(ctx, s.Collection("run_item_artifacts"), "run_item_artifacts", []mongo.IndexModel{
		{
			Keys: bson.D{
				{Key: "kind", Value: 1},
				{Key: "run_id", Value: 1},
				{Key: "item_id", Value: 1},
				{Key: "field", Value: 1},
				{Key: "part", Value: 1},
			},
			Options: options.Index().SetName("run_item_artifacts_lookup"),
		},
	})
}

const monitorRunDiffCandidateLimit int64 = 12

// attachMongoMonitorRunItemDiffs populates item.Diff by comparing each item
// against the previous terminal run of the same (cluster, instance, strategy)
// series in (run.started_at_ms DESC, item.id DESC) order.
//
// Uses bounded indexed lookups with lightweight projections and batches both
// monitor_run metadata queries and artifact chunk reassembly to keep
// GetMonitorRunDetail fast across large fleets.
func attachMongoMonitorRunItemDiffs(ctx context.Context, s *MongoGatewayStore, run monitorRunRecord, items []monitorRunItemRecord) {
	if s == nil || s.database == nil || run.StartedAtMs <= 0 || len(items) == 0 {
		return
	}
	runsCol := s.Collection("runs")
	itemProj := bson.D{
		{Key: "item.id", Value: 1},
		{Key: "item.run_id", Value: 1},
		{Key: "item.cluster", Value: 1},
		{Key: "item.instance", Value: 1},
		{Key: "item.strategy", Value: 1},
		{Key: "item.asset_id", Value: 1},
		{Key: "item.status", Value: 1},
		{Key: "item.artifact_json", Value: 1},
		{Key: "item.checks", Value: 1},
	}

	// Step 1: fetch top bounded candidates per unique (cluster, instance, strategy) series.
	type seriesKey struct{ cluster, instance, strategy string }
	seriesCandidates := make(map[seriesKey][]monitorRunItemRecord, len(items))
	runIDSet := make(map[string]struct{})
	runIDs := make(bson.A, 0, len(items))

	for i := range items {
		if items[i].Evidence["repository_version"] != nil {
			continue
		}
		sk := seriesKey{items[i].Cluster, items[i].Instance, items[i].Strategy}
		if _, loaded := seriesCandidates[sk]; loaded {
			continue
		}
		itemCursor, err := runsCol.Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "monitor_run_item"},
				{Key: "item.cluster", Value: sk.cluster},
				{Key: "item.instance", Value: sk.instance},
				{Key: "item.strategy", Value: sk.strategy},
				{Key: "item.run_id", Value: bson.D{{Key: "$ne", Value: run.ID}}},
			},
			options.Find().
				SetSort(bson.D{{Key: "item.id", Value: -1}}).
				SetLimit(monitorRunDiffCandidateLimit).
				SetProjection(itemProj),
		)
		if err != nil {
			seriesCandidates[sk] = nil
			continue
		}
		cands := make([]monitorRunItemRecord, 0, 4)
		for itemCursor.Next(ctx) {
			var doc mongoRunsAggregateDoc
			if err := itemCursor.Decode(&doc); err != nil {
				break
			}
			rec := monitorRunItemFromMongo(doc.Item)
			cands = append(cands, rec)
			if rec.RunID != "" {
				if _, seen := runIDSet[rec.RunID]; !seen {
					runIDSet[rec.RunID] = struct{}{}
					runIDs = append(runIDs, rec.RunID)
				}
			}
		}
		_ = itemCursor.Close(ctx)
		seriesCandidates[sk] = cands
	}

	if len(runIDs) == 0 {
		return
	}

	// Step 2: batch-fetch terminal prior monitor_run metadata in ONE query.
	runProj := bson.D{
		{Key: "run.id", Value: 1},
		{Key: "run.started_at_ms", Value: 1},
		{Key: "run.status", Value: 1},
	}
	runCursor, err := runsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run"},
			{Key: "run.id", Value: bson.D{{Key: "$in", Value: runIDs}}},
			{Key: "run.status", Value: bson.D{{Key: "$nin", Value: bson.A{"", "running"}}}},
			{Key: "run.started_at_ms", Value: bson.D{{Key: "$lt", Value: run.StartedAtMs}}},
		},
		options.Find().SetProjection(runProj),
	)
	if err != nil {
		return
	}
	priorRuns := make(map[string]monitorRunRecord, len(runIDs))
	for runCursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := runCursor.Decode(&doc); err != nil {
			break
		}
		if doc.Run.ID != "" {
			priorRuns[doc.Run.ID] = doc.Run
		}
	}
	_ = runCursor.Close(ctx)
	if len(priorRuns) == 0 {
		return
	}

	// Step 3: pick the winning prior item per item and batch-fetch any sharded artifacts.
	type winner struct {
		itemIndex int
		prevItem  monitorRunItemRecord
		prevRun   monitorRunRecord
	}
	winners := make([]winner, 0, len(items))
	shardsByRun := make(map[string][]monitorRunItemRecord)

	for i := range items {
		if items[i].Evidence["repository_version"] != nil {
			continue
		}
		sk := seriesKey{items[i].Cluster, items[i].Instance, items[i].Strategy}
		cands := seriesCandidates[sk]
		var (
			bestItem monitorRunItemRecord
			bestRun  monitorRunRecord
			found    bool
		)
		// cands are sorted by item.id DESC. Prefer highest prevRun.StartedAtMs, breaking ties by highest item.id.
		for _, cand := range cands {
			pr, ok := priorRuns[cand.RunID]
			if !ok {
				continue
			}
			if !found || pr.StartedAtMs > bestRun.StartedAtMs || (pr.StartedAtMs == bestRun.StartedAtMs && cand.ID > bestItem.ID) {
				bestItem = cand
				bestRun = pr
				found = true
			}
		}
		if !found {
			continue
		}
		winners = append(winners, winner{itemIndex: i, prevItem: bestItem, prevRun: bestRun})
		if len(bestItem.ArtifactJSON) == 0 {
			shardsByRun[bestItem.RunID] = append(shardsByRun[bestItem.RunID], bestItem)
		}
	}

	if len(shardsByRun) > 0 {
		if err := attachMongoArtifactChunks(ctx, s, shardsByRun); err == nil {
			rehydrated := make(map[int64]monitorRunItemRecord)
			for _, list := range shardsByRun {
				for _, rec := range list {
					rehydrated[rec.ID] = rec
				}
			}
			for wi := range winners {
				if rec, ok := rehydrated[winners[wi].prevItem.ID]; ok {
					winners[wi].prevItem = rec
				}
			}
		}
	}

	// Step 4: compute metric & check diffs.
	for _, w := range winners {
		curr := items[w.itemIndex]
		diff := &monitorRunDiff{
			PreviousRunID:  w.prevRun.ID,
			PreviousAtMs:   w.prevRun.StartedAtMs,
			PreviousStatus: w.prevRun.Status,
			StatusChanged:  run.Status != "" && w.prevRun.Status != run.Status,
			MetricDeltas:   []monitorMetricDelta{},
			AddedChecks:    []api.MonitorInspectCheck{},
			ResolvedChecks: []api.MonitorInspectCheck{},
			ChangedChecks:  []monitorRunCheckChange{},
		}
		prevPoints, _ := extractMonitorArtifactMetrics(w.prevItem.ArtifactJSON, w.prevRun.Status)
		currPoints, _ := extractMonitorArtifactMetrics(curr.ArtifactJSON, curr.Status)
		diff.MetricDeltas = buildMonitorMetricDeltas(prevPoints, currPoints)
		diff.AddedChecks, diff.ResolvedChecks, diff.ChangedChecks = buildMonitorCheckDiff(w.prevItem.Checks, curr.Checks)
		items[w.itemIndex].Diff = diff
	}
}

// ListInspectionMetricSeries returns time-series points grouped by metric_key
// ordered oldest-to-newest.
func (s *MongoGatewayStore) ListInspectionMetricSeries(ctx context.Context, cluster, instance, skill string, fromMs, toMs int64, directOnly bool) ([]monitorMetricSeries, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("observations").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inspection_metric_point"},
			{Key: "metric.skill", Value: skill},
			{Key: "metric.cluster", Value: cluster},
			{Key: "metric.instance", Value: instance},
			{Key: "observed_at_ms", Value: bson.D{
				{Key: "$gte", Value: fromMs},
				{Key: "$lte", Value: toMs},
			}},
		},
		options.Find().
			SetSort(bson.D{
				{Key: "observed_at_ms", Value: 1},
				{Key: "metric.seq", Value: 1},
			}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	runIDs := make(map[string]bool)
	byKey := make(map[string]*monitorMetricSeries)
	for cursor.Next(ctx) {
		var doc mongoInspectionMetricDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		m := doc.Metric
		if directOnly && m.RunID != "" {
			runIDs[m.RunID] = false
		}
		series, ok := byKey[m.Key]
		if !ok {
			series = &monitorMetricSeries{Key: m.Key}
			byKey[m.Key] = series
		}
		if series.Label == "" && m.Label != "" {
			series.Label = m.Label
		}
		if series.Unit == "" && m.Unit != "" {
			series.Unit = m.Unit
		}
		series.Points = append(series.Points, monitorMetricSeriesPoint{
			AtMs:   m.CollectedAtMs,
			Value:  m.Value,
			Status: m.Status,
			RunID:  m.RunID,
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}

	if len(runIDs) > 0 {
		if err := markDirectMetricRuns(ctx, s.Collection("runs"), cluster, instance, skill, runIDs); err != nil {
			return nil, err
		}
	}
	out := make([]monitorMetricSeries, 0, len(byKey))
	for _, series := range byKey {
		if directOnly {
			keep := series.Points[:0]
			for _, point := range series.Points {
				if runIDs[point.RunID] {
					keep = append(keep, point)
				}
			}
			series.Points = keep
			if len(keep) == 0 {
				continue
			}
		}
		sort.Slice(series.Points, func(i, j int) bool {
			if series.Points[i].AtMs != series.Points[j].AtMs {
				return series.Points[i].AtMs < series.Points[j].AtMs
			}
			return series.Points[i].RunID < series.Points[j].RunID
		})
		downsampleMonitorMetricSeries(series, fromMs, toMs)
		out = append(out, *series)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// A relay also records SSH samples under its own target. Check the originating
// run items before bucketing. A mixed run cannot identify an individual point.
func markDirectMetricRuns(ctx context.Context, collection *mongo.Collection, cluster, instance, skill string, runs map[string]bool) error {
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	cursor, err := collection.Find(ctx, bson.M{
		"kind": "monitor_run_item", "item.cluster": cluster, "item.instance": instance,
		"item.run_id": bson.M{"$in": ids},
	}, options.Find().SetProjection(bson.M{
		"item.run_id": 1, "item.asset_kind": 1, "item.asset_id": 1, "item.collector_method": 1,
	}))
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return err
		}
		markDirectMetricItem(runs, skill, doc.Item)
	}
	return cursor.Err()
}

func markDirectMetricItem(runs map[string]bool, skill string, item mongoMonitorRunItemRecord) {
	if _, tracked := runs[item.RunID]; !tracked {
		return
	}
	if item.AssetKind != "skill" || item.CollectorMethod == "ssh_skill_script" {
		delete(runs, item.RunID)
	} else if item.AssetID == skill {
		runs[item.RunID] = true
	}
}

// ListLatestInspectionMetrics aggregates the latest metric value per (skill, key).
func (s *MongoGatewayStore) ListLatestInspectionMetrics(
	ctx context.Context,
	skills []string,
	keys []string,
	allowTarget func(cluster, instance string) bool,
) ([]monitorLatestMetricItem, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(skills) == 0 || len(keys) == 0 {
		return []monitorLatestMetricItem{}, nil
	}
	pairs := make([]monitorLatestMetricPair, 0, len(skills)*len(keys))
	for _, sk := range skills {
		for _, k := range keys {
			pairs = append(pairs, monitorLatestMetricPair{Skill: sk, Key: k})
		}
	}
	return s.ListLatestInspectionMetricPairs(ctx, pairs, allowTarget)
}

// ListLatestInspectionMetricPairs aggregates latest values across authorized targets per pair.
func (s *MongoGatewayStore) ListLatestInspectionMetricPairs(
	ctx context.Context,
	pairs []monitorLatestMetricPair,
	allowTarget func(cluster, instance string) bool,
) ([]monitorLatestMetricItem, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(pairs) == 0 {
		return []monitorLatestMetricItem{}, nil
	}
	type aggBucket struct {
		item monitorLatestMetricItem
		sum  float64
	}
	obsCol := s.Collection("observations")
	out := make([]monitorLatestMetricItem, 0, len(pairs))
	seenPairs := make(map[string]bool, len(pairs))

	for _, pair := range pairs {
		pairKey := pair.Skill + "\x00" + pair.Key
		if seenPairs[pairKey] {
			continue
		}
		seenPairs[pairKey] = true

		cursor, err := obsCol.Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "inspection_metric_point"},
				{Key: "metric.skill", Value: pair.Skill},
				{Key: "metric.key", Value: pair.Key},
			},
			options.Find().
				SetSort(bson.D{
					{Key: "observed_at_ms", Value: -1},
					{Key: "metric.seq", Value: -1},
				}).
				SetLimit(latestMonitorMetricsRowsPerPair),
		)
		if err != nil {
			return nil, err
		}

		seenTarget := make(map[string]bool)
		var b *aggBucket
		for cursor.Next(ctx) {
			var doc mongoInspectionMetricDoc
			if err := cursor.Decode(&doc); err != nil {
				_ = cursor.Close(ctx)
				return nil, err
			}
			m := doc.Metric
			if allowTarget != nil && !allowTarget(m.Cluster, m.Instance) {
				continue
			}
			targetKey := m.Cluster + "\x00" + m.Instance
			if seenTarget[targetKey] {
				continue
			}
			seenTarget[targetKey] = true

			if b == nil {
				b = &aggBucket{
					item: monitorLatestMetricItem{
						Skill:            pair.Skill,
						Key:              pair.Key,
						Label:            m.Label,
						Unit:             m.Unit,
						Max:              m.Value,
						Latest:           m.Value,
						LatestAtMs:       m.CollectedAtMs,
						Status:           m.Status,
						ReportingTargets: 1,
					},
					sum: m.Value,
				}
				continue
			}
			b.item.ReportingTargets++
			b.sum += m.Value
			if m.Value > b.item.Max {
				b.item.Max = m.Value
			}
			if m.CollectedAtMs > b.item.LatestAtMs {
				b.item.LatestAtMs = m.CollectedAtMs
				b.item.Latest = m.Value
				if m.Status != "" {
					b.item.Status = m.Status
				}
			}
			if b.item.Label == "" && m.Label != "" {
				b.item.Label = m.Label
			}
			if b.item.Unit == "" && m.Unit != "" {
				b.item.Unit = m.Unit
			}
		}
		cErr := cursor.Err()
		_ = cursor.Close(ctx)
		if cErr != nil {
			return nil, cErr
		}
		if b != nil {
			if b.item.ReportingTargets > 0 {
				b.item.Avg = math.Round((b.sum/float64(b.item.ReportingTargets))*10000) / 10000
			}
			out = append(out, b.item)
		}
	}
	return out, nil
}

// ListMonitorTargetsByTags resolves unique active machine targets matching any supplied tag.
func (s *MongoGatewayStore) ListMonitorTargetsByTags(ctx context.Context, tags []string) ([]monitorTargetRef, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(tags) == 0 {
		return nil, nil
	}
	tagVals := make(bson.A, 0, len(tags))
	for _, t := range tags {
		tagVals = append(tagVals, t)
	}
	cursor, err := s.Collection("assets").Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.active", Value: true},
		{Key: "machine.tags", Value: bson.D{{Key: "$in", Value: tagVals}}},
	})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	seen := make(map[string]bool)
	targets := make([]monitorTargetRef, 0)
	for cursor.Next(ctx) {
		var doc struct {
			Machine struct {
				Cluster  string `bson:"cluster"`
				Instance string `bson:"instance"`
			} `bson:"machine"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		k := doc.Machine.Cluster + "\x00" + doc.Machine.Instance
		if doc.Machine.Cluster != "" && doc.Machine.Instance != "" && !seen[k] {
			seen[k] = true
			targets = append(targets, monitorTargetRef{
				Cluster:  doc.Machine.Cluster,
				Instance: doc.Machine.Instance,
			})
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Cluster != targets[j].Cluster {
			return targets[i].Cluster < targets[j].Cluster
		}
		return targets[i].Instance < targets[j].Instance
	})
	return targets, cursor.Err()
}

// ListLatestMonitorResourceSnapshots returns the newest snapshot per
// (cluster, instance, asset_kind, asset_id) visible to auth.
func (s *MongoGatewayStore) ListLatestMonitorResourceSnapshots(ctx context.Context, auth TokenAuth, isAdmin bool, clusterFilter, kindFilter string) ([]monitorResourceSnapshot, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	filter := bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}}
	if clusterFilter != "" {
		filter = append(filter, bson.E{Key: "snap.cluster", Value: clusterFilter})
	}
	if kindFilter != "" {
		filter = append(filter, bson.E{Key: "snap.asset_kind", Value: kindFilter})
	}

	cursor, err := s.Collection("runs").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{
			{Key: "snap.collected_at_ms", Value: -1},
			{Key: "snap.seq", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	type resourceKey struct{ cluster, instance, kind, id string }
	seen := make(map[resourceKey]bool)
	targetCache := make(map[string]bool)
	canSeeTarget := func(cluster, instance string) bool {
		if isAdmin {
			return true
		}
		k := cluster + "\x00" + instance
		if ok, cached := targetCache[k]; cached {
			return ok
		}
		ok := s.UserCanUseTarget(auth.UserID, cluster, instance)
		targetCache[k] = ok
		return ok
	}

	out := make([]monitorResourceSnapshot, 0)
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if !canSeeTarget(doc.Snap.Cluster, doc.Snap.Instance) {
			continue
		}
		rk := resourceKey{doc.Snap.Cluster, doc.Snap.Instance, doc.Snap.AssetKind, doc.Snap.AssetID}
		if seen[rk] {
			continue
		}
		seen[rk] = true
		out = append(out, monitorSnapshotFromMongo(doc.Snap))
	}
	return out, cursor.Err()
}

// CountMonitorRuns returns the count of runs visible to auth.
func (s *MongoGatewayStore) CountMonitorRuns(ctx context.Context, auth TokenAuth, isAdmin bool) (int, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	runsCol := s.Collection("runs")
	if isAdmin {
		count, err := runsCol.CountDocuments(ctx, bson.D{{Key: "kind", Value: "monitor_run"}})
		return int(count), err
	}
	itemCursor, err := runsCol.Find(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_run_item"}},
		options.Find().SetProjection(bson.D{
			{Key: "item.run_id", Value: 1},
			{Key: "item.cluster", Value: 1},
			{Key: "item.instance", Value: 1},
		}),
	)
	if err != nil {
		return 0, err
	}
	visibleRunIDs := make(map[string]struct{})
	targetCache := make(map[string]bool)
	for itemCursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := itemCursor.Decode(&doc); err != nil {
			_ = itemCursor.Close(ctx)
			return 0, err
		}
		if doc.Item.RunID == "" {
			continue
		}
		k := doc.Item.Cluster + "\x00" + doc.Item.Instance
		allowed, ok := targetCache[k]
		if !ok {
			allowed = s.UserCanUseTarget(auth.UserID, doc.Item.Cluster, doc.Item.Instance)
			targetCache[k] = allowed
		}
		if allowed {
			visibleRunIDs[doc.Item.RunID] = struct{}{}
		}
	}
	if err := itemCursor.Err(); err != nil {
		_ = itemCursor.Close(ctx)
		return 0, err
	}
	_ = itemCursor.Close(ctx)

	runIDs := make(bson.A, 0, len(visibleRunIDs))
	for id := range visibleRunIDs {
		runIDs = append(runIDs, id)
	}
	orConds := bson.A{bson.D{{Key: "run.triggered_by", Value: auth.UserID}}}
	if len(runIDs) > 0 {
		orConds = append(orConds, bson.D{{Key: "run.id", Value: bson.D{{Key: "$in", Value: runIDs}}}})
	}
	count, err := runsCol.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "monitor_run"},
		{Key: "$or", Value: orConds},
	})
	return int(count), err
}

// ListMonitorResourceHistory returns chronological resource snapshots in [fromMs, toMs].
func (s *MongoGatewayStore) ListMonitorResourceHistory(ctx context.Context, cluster, instance, assetKind, assetID string, fromMs, toMs int64) ([]monitorResourceSnapshot, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	filter := bson.D{
		{Key: "kind", Value: "monitor_resource_snapshot"},
		{Key: "snap.cluster", Value: cluster},
		{Key: "snap.instance", Value: instance},
		{Key: "snap.asset_id", Value: assetID},
		{Key: "snap.collected_at_ms", Value: bson.D{
			{Key: "$gte", Value: fromMs},
			{Key: "$lte", Value: toMs},
		}},
	}
	if assetKind != "" {
		filter = append(filter, bson.E{Key: "snap.asset_kind", Value: assetKind})
	}
	cursor, err := s.Collection("runs").Find(
		ctx,
		filter,
		options.Find().
			SetSort(bson.D{
				{Key: "snap.collected_at_ms", Value: 1},
				{Key: "snap.seq", Value: 1},
			}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	points := make([]monitorResourceSnapshot, 0)
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		points = append(points, monitorSnapshotFromMongo(doc.Snap))
	}
	return points, cursor.Err()
}

// RecordPlatformSkillRun increments run counters and timestamps for each Skill slug.
func (s *MongoGatewayStore) RecordPlatformSkillRun(ctx context.Context, slugs []string, atMs int64) {
	if s == nil || s.database == nil || len(slugs) == 0 {
		return
	}
	if atMs <= 0 {
		atMs = time.Now().UnixMilli()
	}
	nowText := formatTime(time.Now().UTC())
	skillsCol := s.Collection("skills")
	for _, slug := range slugs {
		_, _ = skillsCol.UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "platform_skill"},
				{Key: "skill.slug", Value: slug},
			},
			bson.D{
				{Key: "$inc", Value: bson.D{{Key: "skill.run_count", Value: 1}}},
				{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: nowText},
					{Key: "skill.last_run_at_ms", Value: atMs},
				}},
			},
		)
	}
}

// queryMongoRecentAbnormalRunsForCluster returns the latest terminal abnormal
// inspection run per distinct schedule/skill series within window for cluster
// (or all clusters when cluster is empty). Digest/meta plugins whose items
// declare has_meaningful_activity or digest_kind are automatically excluded so
// fleet health summaries never recursively digest themselves or activity audits.
func queryMongoRecentAbnormalRunsForCluster(
	ctx context.Context,
	s *MongoGatewayStore,
	cluster string,
	window time.Duration,
	limit int,
) ([]fleetAbnormalRunDigest, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	if window <= 0 {
		window = 24 * time.Hour
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	cutoffMs := time.Now().UTC().Add(-window).UnixMilli()
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run"},
			{Key: "run.finished_at_ms", Value: bson.D{{Key: "$gte", Value: cutoffMs}}},
			{Key: "run.status", Value: bson.D{{Key: "$in", Value: bson.A{"success", "critical", "warning", "failed", "partial"}}}},
		},
		options.Find().
			SetSort(bson.D{
				{Key: "run.started_at_ms", Value: -1},
				{Key: "run.id", Value: -1},
			}).
			SetLimit(120),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	seenSeries := make(map[string]bool)
	abnormalRuns := make([]monitorRunRecord, 0, limit)
	abnormalIDs := make(bson.A, 0, limit)
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		run := doc.Run
		run.Skills = normalizeSkillSlugs(run.Skills)
		seriesKey := strings.TrimSpace(run.ScheduleID)
		if seriesKey == "" {
			seriesKey = "skills:" + strings.Join(run.Skills, ",")
		}
		if seenSeries[seriesKey] {
			continue
		}
		seenSeries[seriesKey] = true
		switch run.Status {
		case "critical", "warning", "failed", "partial":
			abnormalRuns = append(abnormalRuns, run)
			abnormalIDs = append(abnormalIDs, run.ID)
		}
		if len(abnormalRuns) >= limit*2 {
			break
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	if len(abnormalRuns) == 0 {
		return nil, nil
	}

	// Fetch lightweight item projections for candidate abnormal runs so we can
	// scope by cluster, skip digest-kind runs without hardcoded slugs, and
	// collect concrete grouped abnormal check details.
	itemFilter := bson.D{
		{Key: "kind", Value: "monitor_run_item"},
		{Key: "item.run_id", Value: bson.D{{Key: "$in", Value: abnormalIDs}}},
	}
	if cluster != "" {
		itemFilter = append(itemFilter, bson.E{Key: "item.cluster", Value: cluster})
	}
	itemCursor, err := s.Collection("runs").Find(
		ctx,
		itemFilter,
		options.Find().SetProjection(bson.D{
			{Key: "item.run_id", Value: 1},
			{Key: "item.cluster", Value: 1},
			{Key: "item.instance", Value: 1},
			{Key: "item.asset_id", Value: 1},
			{Key: "item.asset_name", Value: 1},
			{Key: "item.status", Value: 1},
			{Key: "item.reason", Value: 1},
			{Key: "item.checks", Value: 1},
			{Key: "item.artifact_json", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer itemCursor.Close(ctx)

	type lightItem struct {
		runID        string
		cluster      string
		instance     string
		assetID      string
		assetName    string
		status       string
		reason       string
		checks       []api.MonitorInspectCheck
		artifactJSON string
	}
	itemsByRun := make(map[string][]lightItem, len(abnormalRuns))
	digestRuns := make(map[string]bool)
	for itemCursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := itemCursor.Decode(&doc); err != nil {
			return nil, err
		}
		it := doc.Item
		if strings.Contains(it.ArtifactJSON, `"has_meaningful_activity"`) || strings.Contains(it.ArtifactJSON, `"digest_kind"`) {
			digestRuns[it.RunID] = true
		}
		itemsByRun[it.RunID] = append(itemsByRun[it.RunID], lightItem{
			runID:        it.RunID,
			cluster:      it.Cluster,
			instance:     it.Instance,
			assetID:      it.AssetID,
			assetName:    it.AssetName,
			status:       it.Status,
			reason:       it.Reason,
			checks:       it.Checks,
			artifactJSON: it.ArtifactJSON,
		})
	}
	if err := itemCursor.Err(); err != nil {
		return nil, err
	}

	skillMetaMap := loadMongoSkillCategoryPillarMap(ctx, s)

	type groupedIssue struct {
		rank         int
		name         string
		status       string
		count        int
		sampleAsset  string
		sampleDetail string
	}

	out := make([]fleetAbnormalRunDigest, 0, limit)
	for _, run := range abnormalRuns {
		if digestRuns[run.ID] {
			continue
		}
		runItems := itemsByRun[run.ID]
		if cluster != "" && len(runItems) == 0 {
			continue
		}
		groups := make(map[string]*groupedIssue)
		for _, it := range runItems {
			assetLabel := cleanDigestAssetLabel(it.assetName)
			if assetLabel == "" {
				assetLabel = strings.TrimSpace(it.assetID)
			}
			if assetLabel == "" && it.instance != "" {
				assetLabel = strings.Trim(it.cluster+"/"+it.instance, "/")
			}
			if strings.HasSuffix(assetLabel, " Skill") && it.instance != "" {
				assetLabel = strings.Trim(it.cluster+"/"+it.instance, "/")
			}
			hasCheckIssue := false
			for _, ck := range it.checks {
				if monitorCheckIsNonAlert(ck) {
					continue
				}
				st := strings.ToLower(strings.TrimSpace(ck.Status))
				if st != "critical" && st != "warning" && st != "error" {
					continue
				}
				hasCheckIssue = true
				name := strings.TrimSpace(ck.Name)
				if name == "" {
					name = strings.TrimSpace(ck.ID)
				}
				if name == "" {
					name = "巡检异常"
				}
				gKey := st + "|" + nonEmptyOr(strings.TrimSpace(ck.ID), name)
				g, ok := groups[gKey]
				if !ok {
					detail := strings.TrimSpace(agentserver.RedactSecretText(nonEmptyOr(ck.Detail, ck.Value)))
					g = &groupedIssue{
						rank:         monitorIssueSeverityRank(st),
						name:         truncateMonitorIssueText(agentserver.RedactSecretText(name), 40),
						status:       st,
						sampleAsset:  truncateMonitorIssueText(agentserver.RedactSecretText(assetLabel), 48),
						sampleDetail: truncateMonitorIssueText(detail, 84),
					}
					groups[gKey] = g
				}
				g.count++
			}
			if !hasCheckIssue && (it.status == "critical" || it.status == "error" || it.status == "offline" || it.status == "warning") {
				st := strings.ToLower(strings.TrimSpace(it.status))
				reason := strings.TrimSpace(agentserver.RedactSecretText(nonEmptyOr(it.reason, it.status)))
				gKey := st + "|item|" + reason
				g, ok := groups[gKey]
				if !ok {
					g = &groupedIssue{
						rank:         monitorIssueSeverityRank(st),
						name:         truncateMonitorIssueText(reason, 40),
						status:       st,
						sampleAsset:  truncateMonitorIssueText(agentserver.RedactSecretText(assetLabel), 48),
						sampleDetail: "",
					}
					groups[gKey] = g
				}
				g.count++
			}
		}

		sortedGroups := make([]*groupedIssue, 0, len(groups))
		for _, g := range groups {
			sortedGroups = append(sortedGroups, g)
		}
		sort.Slice(sortedGroups, func(i, j int) bool {
			if sortedGroups[i].rank != sortedGroups[j].rank {
				return sortedGroups[i].rank < sortedGroups[j].rank
			}
			if sortedGroups[i].count != sortedGroups[j].count {
				return sortedGroups[i].count > sortedGroups[j].count
			}
			return sortedGroups[i].name < sortedGroups[j].name
		})
		topIssues := make([]string, 0, 4)
		for i, g := range sortedGroups {
			if i >= 4 {
				break
			}
			var line string
			if g.count > 1 {
				if g.sampleDetail != "" {
					line = fmt.Sprintf("%s（%d 项，例：%s %s）", g.name, g.count, g.sampleAsset, g.sampleDetail)
				} else {
					line = fmt.Sprintf("%s（%d 项，例：%s）", g.name, g.count, g.sampleAsset)
				}
			} else {
				if g.sampleDetail != "" && g.sampleAsset != "" {
					line = fmt.Sprintf("%s · %s：%s", g.sampleAsset, g.name, g.sampleDetail)
				} else if g.sampleAsset != "" {
					line = fmt.Sprintf("%s · %s", g.sampleAsset, g.name)
				} else {
					line = nonEmptyOr(g.sampleDetail, g.name)
				}
			}
			topIssues = append(topIssues, truncateMonitorIssueText(line, 130))
		}

		verdict := ""
		aiVerdictLevel := ""
		aiHeadline := ""
		var aiActionable []string
		if run.AIAnalysis != nil && run.AIAnalysis.Status == "completed" {
			verdict = truncateMonitorIssueText(strings.TrimSpace(agentserver.RedactSecretText(run.AIAnalysis.Verdict)), 140)
			aiVerdictLevel = strings.ToLower(strings.TrimSpace(run.AIAnalysis.VerdictLevel))
			aiHeadline = truncateMonitorIssueText(strings.TrimSpace(agentserver.RedactSecretText(run.AIAnalysis.Headline)), 140)
			for _, act := range run.AIAnalysis.ActionableItems {
				if len(aiActionable) >= 4 {
					break
				}
				entry := strings.TrimSpace(agentserver.RedactSecretText(act.Title))
				if asset := strings.TrimSpace(agentserver.RedactSecretText(act.Asset)); asset != "" {
					entry = asset + " · " + entry
				}
				if detail := strings.TrimSpace(agentserver.RedactSecretText(act.Detail)); detail != "" {
					entry = entry + "：" + detail
				}
				if entry != "" {
					aiActionable = append(aiActionable, truncateMonitorIssueText(entry, 130))
				}
			}
			// When Stage-2 AI explicitly understood all raw signals as normal/baseline and
			// no target is offline or execution-failed, suppress the run from abnormal digests.
			if aiVerdictLevel == "healthy" && len(run.AIAnalysis.ActionableItems) == 0 && run.OfflineTargets == 0 && run.Status != "failed" {
				continue
			}
		}
		runCat := ""
		runPillar := ""
		for _, slug := range run.Skills {
			if sm, ok := skillMetaMap[strings.ToLower(strings.TrimSpace(slug))]; ok {
				if sm.Category == "security" {
					runCat = "security"
					if sm.Pillar != "" {
						runPillar = sm.Pillar
					}
					break
				}
				if runCat == "" && sm.Category != "" {
					runCat = sm.Category
				}
			}
		}
		if runCat == "security" && runPillar == "" {
			runPillar = "defense"
		}
		out = append(out, fleetAbnormalRunDigest{
			RunID:             run.ID,
			ScheduleName:      truncateMonitorIssueText(strings.TrimSpace(agentserver.RedactSecretText(nonEmptyOr(run.ScheduleName, strings.Join(run.Skills, ",")))), 64),
			Skills:            run.Skills,
			Category:          runCat,
			Pillar:            runPillar,
			Status:            run.Status,
			FinishedAtMs:      run.FinishedAtMs,
			CriticalCount:     run.FailedChecks,
			WarningCount:      run.WarningChecks,
			OfflineCount:      run.OfflineTargets,
			TotalAssets:       run.TotalAssets,
			Summary:           truncateMonitorIssueText(strings.TrimSpace(agentserver.RedactSecretText(run.Summary)), 120),
			AIVerdict:         verdict,
			AIVerdictLevel:    aiVerdictLevel,
			AIHeadline:        aiHeadline,
			AIActionableCount: len(aiActionable),
			AIActionable:      aiActionable,
			TopIssues:         topIssues,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

type skillCategoryPillarMeta struct {
	Slug     string
	Name     string
	Category string
	Pillar   string
	Enabled  bool
	IsDigest bool
}

func cleanDigestAssetLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, " · "); idx > 0 {
		suffix := strings.TrimSpace(s[idx+len(" · "):])
		if strings.HasSuffix(suffix, "Skill") || strings.Contains(suffix, "巡检") || strings.Contains(suffix, "治理") {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return s
}

func loadMongoSkillCategoryPillarMap(ctx context.Context, s *MongoGatewayStore) map[string]skillCategoryPillarMeta {
	out := make(map[string]skillCategoryPillarMeta)
	if s == nil || s.database == nil {
		return out
	}
	cursor, err := s.Collection("skills").Find(
		ctx,
		bson.D{{Key: "kind", Value: "platform_skill"}},
		options.Find().SetProjection(bson.D{
			{Key: "skill.slug", Value: 1},
			{Key: "skill.name", Value: 1},
			{Key: "skill.category", Value: 1},
			{Key: "skill.enabled", Value: 1},
			{Key: "skill.ui_manifest_json", Value: 1},
		}),
	)
	if err != nil {
		return out
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			continue
		}
		slug := strings.ToLower(strings.TrimSpace(doc.Skill.Slug))
		if slug == "" {
			continue
		}
		cat := strings.ToLower(strings.TrimSpace(doc.Skill.Category))
		pillar := ""
		isDigest := false
		if m := decodeStoredSkillUIManifest(doc.Skill.UIManifestJSON); m != nil {
			if c := strings.ToLower(strings.TrimSpace(m.Plugin.Category)); c != "" {
				cat = c
			}
			pillar = strings.ToLower(strings.TrimSpace(m.Plugin.Pillar))
			for _, ci := range m.Capabilities.CatalogInputs {
				switch strings.ToLower(strings.TrimSpace(ci)) {
				case "target_audit_sessions", "fleet_health_digest", "security_posture_digest":
					isDigest = true
				}
			}
		}
		out[slug] = skillCategoryPillarMeta{
			Slug:     slug,
			Name:     strings.TrimSpace(doc.Skill.Name),
			Category: cat,
			Pillar:   pillar,
			Enabled:  doc.Skill.Enabled,
			IsDigest: isDigest,
		}
	}
	return out
}

func queryMongoRecentSecurityAuthEvents(ctx context.Context, s *MongoGatewayStore, window time.Duration) securityAuthEventSummary {
	var out securityAuthEventSummary
	if s == nil || s.database == nil {
		return out
	}
	if window <= 0 {
		window = 24 * time.Hour
	}
	cutoffMs := time.Now().UTC().Add(-window).UnixMilli()
	cursor, err := s.Collection("audit_events").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.started_at_ms", Value: bson.D{{Key: "$gte", Value: cutoffMs}}},
			{Key: "audit.action", Value: bson.D{{Key: "$in", Value: bson.A{
				string(ActionAuthLoginFailed),
				string(ActionAuthLoginRateLimited),
				string(ActionAuthForbidden),
			}}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "audit.id", Value: -1}}).
			SetLimit(200),
	)
	if err != nil {
		return out
	}
	defer cursor.Close(ctx)

	type authAuditRow struct {
		Audit struct {
			Action   string `bson:"action"`
			UserID   string `bson:"user_id"`
			Username string `bson:"username"`
			ClientIP string `bson:"client_ip"`
		} `bson:"audit"`
	}
	ipCounts := map[string]int{}
	actorCounts := map[string]int{}
	userCache := map[string]string{}
	for cursor.Next(ctx) {
		var row authAuditRow
		if err := cursor.Decode(&row); err != nil {
			continue
		}
		switch row.Audit.Action {
		case string(ActionAuthLoginFailed):
			out.LoginFailedCount++
		case string(ActionAuthLoginRateLimited):
			out.RateLimitedCount++
		case string(ActionAuthForbidden):
			out.ForbiddenCount++
		}
		if ip := strings.TrimSpace(row.Audit.ClientIP); ip != "" {
			ipCounts[ip]++
		}
		actor := strings.TrimSpace(row.Audit.Username)
		uid := strings.TrimSpace(row.Audit.UserID)
		if (actor == "" || actor == uid) && strings.HasPrefix(uid, "usr_") {
			if cached, ok := userCache[uid]; ok {
				actor = cached
			} else if u, found, err := s.findUserByIDAny(ctx, uid); err == nil && found && strings.TrimSpace(u.Name) != "" {
				actor = strings.TrimSpace(u.Name)
				userCache[uid] = actor
			}
		}
		if actor != "" && !strings.HasPrefix(actor, "usr_") {
			actorCounts[actor]++
		}
	}
	type kv struct {
		k string
		n int
	}
	topKeys := func(m map[string]int, maxN int) []string {
		arr := make([]kv, 0, len(m))
		for k, n := range m {
			arr = append(arr, kv{k: k, n: n})
		}
		sort.Slice(arr, func(i, j int) bool {
			if arr[i].n != arr[j].n {
				return arr[i].n > arr[j].n
			}
			return arr[i].k < arr[j].k
		})
		res := make([]string, 0, min(len(arr), maxN))
		for i, item := range arr {
			if i >= maxN {
				break
			}
			res = append(res, fmt.Sprintf("%s(%d次)", item.k, item.n))
		}
		return res
	}
	out.TopSourceIPs = topKeys(ipCounts, 5)
	out.TopActors = topKeys(actorCounts, 5)
	return out
}

var _ monitorPersistence = (*MongoGatewayStore)(nil)
