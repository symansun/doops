package server

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type builtinSkillE2EMetric struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type builtinSkillE2EPayload struct {
	Status  string                  `json:"status"`
	Metrics []builtinSkillE2EMetric `json:"metrics"`
	Checks  []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	} `json:"checks"`
}

func builtinSkillE2EMetrics(t *testing.T, raw json.RawMessage) (string, map[string]float64) {
	t.Helper()
	var payload builtinSkillE2EPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode artifact JSON: %v; %s", err, raw)
	}
	metrics := make(map[string]float64, len(payload.Metrics))
	for _, metric := range payload.Metrics {
		var value float64
		if err := json.Unmarshal(metric.Value, &value); err != nil {
			t.Fatalf("metric %s is not numeric: %v", metric.Key, err)
		}
		metrics[metric.Key] = value
	}
	return payload.Status, metrics
}

func builtinSkillE2EVerifyArtifactFiles(t *testing.T, f *executionLifecycleFixture, runID, slug string, item monitorRunItemRecord) {
	t.Helper()
	ctx := context.Background()
	var doc mongoRunsAggregateDoc
	if err := f.store.Collection("runs").FindOne(ctx, bson.D{
		{Key: "kind", Value: "monitor_run_item"},
		{Key: "item.run_id", Value: runID},
		{Key: "item.asset_id", Value: slug},
	}).Decode(&doc); err != nil {
		t.Fatalf("read persisted monitor run item: %v", err)
	}
	markdown := doc.Item.ArtifactMarkdown
	payload := doc.Item.ArtifactJSON

	cursor, err := f.store.Collection("run_item_artifacts").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: mongoMonitorArtifactChunkKind},
			{Key: "run_id", Value: runID},
			{Key: "item_id", Value: doc.Item.ID},
		},
		options.Find().SetSort(bson.D{{Key: "field", Value: 1}, {Key: "part", Value: 1}}),
	)
	if err != nil {
		t.Fatalf("list artifact chunks: %v", err)
	}
	defer cursor.Close(ctx)
	var mdBuf, jsonBuf strings.Builder
	for cursor.Next(ctx) {
		var chunk mongoMonitorArtifactChunkDoc
		if err := cursor.Decode(&chunk); err != nil {
			t.Fatalf("decode artifact chunk: %v", err)
		}
		switch chunk.Field {
		case "markdown":
			mdBuf.WriteString(chunk.Data)
		case "json":
			jsonBuf.WriteString(chunk.Data)
		}
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("iterate artifact chunks: %v", err)
	}
	if mdBuf.Len() > 0 {
		markdown = mdBuf.String()
	}
	if jsonBuf.Len() > 0 {
		payload = jsonBuf.String()
	}
	if strings.TrimSpace(markdown) == "" || !json.Valid([]byte(payload)) {
		t.Fatalf("persisted artifact payloads are incomplete: markdown_len=%d json_valid=%v", len(markdown), json.Valid([]byte(payload)))
	}
	if item.ArtifactState != "" && item.ArtifactState != "present" {
		t.Fatalf("expected artifact_state=present, got %q", item.ArtifactState)
	}
}

func builtinSkillE2EVerifyMetricSeries(t *testing.T, f *executionLifecycleFixture, operator CreatedToken, slug, runID string, metrics map[string]float64) {
	t.Helper()
	query := url.Values{"skill": []string{slug}, "target": []string{"dev/local"}, "range": []string{"1h"}}
	raw := f.http(t, operator, "GET", "/v1/monitor/metrics?"+query.Encode(), "", 200)
	var response struct {
		Series []struct {
			Key    string `json:"key"`
			Points []struct {
				Value float64 `json:"value"`
				RunID string  `json:"run_id"`
			} `json:"points"`
		} `json:"series"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatalf("decode metric series: %v", err)
	}
	seen := map[string]bool{}
	for _, series := range response.Series {
		for _, point := range series.Points {
			if point.RunID != runID {
				continue
			}
			if expected, ok := metrics[series.Key]; ok && expected != point.Value {
				t.Fatalf("metric %s=%v, want %v", series.Key, point.Value, expected)
			}
			seen[series.Key] = true
		}
	}
	for key := range metrics {
		if !seen[key] {
			t.Fatalf("metric %s missing from series", key)
		}
	}
}
