package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	var dir, digest string
	var bytes int64
	if err := f.store.db.QueryRow(
		"SELECT artifact_dir, artifact_bytes, artifact_sha256 FROM monitor_run_items WHERE run_id=? AND asset_id=?",
		runID,
		slug,
	).Scan(&dir, &bytes, &digest); err != nil {
		t.Fatalf("read artifact index: %v", err)
	}
	if dir == "" || bytes <= 0 || digest == "" {
		t.Fatalf("artifact index incomplete: dir=%q bytes=%d digest=%q item=%q", dir, bytes, digest, item.ArtifactDir)
	}
	root := f.store.monitorArtifactRoot()
	if root == "" {
		t.Fatalf("artifact root is empty")
	}
	itemDir := filepath.Join(root, filepath.FromSlash(dir))
	read := func(name string) string {
		body, err := os.ReadFile(filepath.Join(itemDir, name))
		if err != nil {
			t.Fatalf("read artifact %s: %v", name, err)
		}
		return string(body)
	}
	markdown := read(monitorArtifactMarkdownName)
	payload := read(monitorArtifactJSONName)
	raw := read(monitorArtifactRawName)
	if strings.TrimSpace(markdown) == "" || !json.Valid([]byte(payload)) {
		t.Fatalf("artifact files are incomplete")
	}
	hash := sha256.New()
	var size int64
	for _, file := range []struct {
		name string
		body string
	}{
		{monitorArtifactMarkdownName, markdown},
		{monitorArtifactJSONName, payload},
		{monitorArtifactRawName, raw},
	} {
		if file.body == "" {
			continue
		}
		fmt.Fprintf(hash, "%s\x00%d\x00", file.name, len(file.body))
		_, _ = hash.Write([]byte(file.body))
		size += int64(len(file.body))
	}
	if size != bytes || hex.EncodeToString(hash.Sum(nil)) != digest {
		t.Fatalf("artifact index does not match files: bytes=%d/%d digest=%s/%s", bytes, size, digest, hex.EncodeToString(hash.Sum(nil)))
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
