package server

// Inspection retention (SKILL_FIRST_INSPECTION_SPEC.md 3.5).
//
// Artifacts and metric points are append-only without this unit: a scheduled
// inspection that runs eight Skill packages over dozens of targets every hour
// fills the agent host and slows the trend queries forever. The rules below
// keep the store bounded without losing the recent history an operator needs.
//
// Two invariants matter more than the exact numbers:
//   - files are removed before the index rows that name them, because the
//     on-disk inventory is derived from those rows (deleting the rows first
//     would orphan payload directories nothing can find again);
//   - a directory that cannot be removed is logged, and its row is dropped
//     anyway, so one read-only mount cannot make every prune retry forever.

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// monitorArtifactRetentionDaysEnv keeps artifacts for this long by default.
	monitorArtifactRetentionDaysEnv = "DOOPS_MONITOR_ARTIFACT_RETENTION_DAYS"
	// monitorArtifactKeepRunsEnv is the per-schedule floor: the newest N runs of
	// every schedule survive regardless of age.
	monitorArtifactKeepRunsEnv = "DOOPS_MONITOR_ARTIFACT_KEEP_RUNS"
	// monitorMetricRetentionDaysEnv keeps trend points longer than artifacts so
	// the charts stay continuous across artifact expiry.
	monitorMetricRetentionDaysEnv = "DOOPS_MONITOR_METRIC_RETENTION_DAYS"

	defaultMonitorArtifactRetentionDays = 30
	defaultMonitorArtifactKeepRuns      = 50
	defaultMonitorMetricRetentionDays   = 90

	// The post-run trigger is throttled by timeouts.MonitorRetentionMinInterval.
	// The hourly fallback path always scans (force=true), so throttling can never
	// switch the cleanup off.
	// monitorRetentionRunsPerScan bounds one scan so a large backlog drains over
	// several passes instead of one long write lock.
	monitorRetentionRunsPerScan = 50
	// monitorRetentionMetricBatch / monitorRetentionMetricBatches bound the
	// metric prune.
	monitorRetentionMetricBatch   = 500
	monitorRetentionMetricBatches = 20
)

// The metric prune is the one retention statement whose spelling differs per
// backend, so both renderings live here as full literals and
// gatewayMetricPruneBatchFor only picks one. The literals stay in this file on
// purpose: the Gateway runtime SQL audit reads every SQL string outside the
// dialect layer, and pinning the SQLite form here keeps the remaining
// LIMIT-in-IN-subquery site attributed to the retention code that owns it
// instead of hiding it in a renderer file the audit skips.
const (
	// monitorRetentionMetricPruneSQLiteSQL deletes one bounded metric batch on SQLite.
	monitorRetentionMetricPruneSQLiteSQL = "DELETE FROM inspection_metric_points WHERE id IN (SELECT id FROM inspection_metric_points WHERE collected_at_ms < ? ORDER BY collected_at_ms, id LIMIT ?)"
)

func gatewayMetricPruneBatchSQL() string {
	return monitorRetentionMetricPruneSQLiteSQL
}

// monitorRetentionPolicy is the resolved (env or default) retention window.
type monitorRetentionPolicy struct {
	ArtifactDays int
	MetricDays   int
	KeepRuns     int
}

// monitorRetentionResult reports what one scan did. It is logged when something
// was removed and asserted by tests.
type monitorRetentionResult struct {
	RunsDeleted      int
	ItemsDeleted     int64
	MetricsDeleted   int64
	DirsRemoved      int
	DirFailures      int
	SkippedThrottled bool
	SkippedBusy      bool
	// ThrottledFor and ThrottleWindow explain a throttled skip: how long ago
	// the last scan ran and how long the caller must wait for the next one.
	ThrottledFor   time.Duration
	ThrottleWindow time.Duration
}

func (r monitorRetentionResult) changed() bool {
	return r.RunsDeleted > 0 || r.ItemsDeleted > 0 || r.MetricsDeleted > 0 || r.DirsRemoved > 0
}

// summary is the human-readable form used by tests and logs.
func (r monitorRetentionResult) summary() string {
	return fmt.Sprintf("runs=%d items=%d metrics=%d dirs=%d dir_failures=%d throttled=%t busy=%t",
		r.RunsDeleted, r.ItemsDeleted, r.MetricsDeleted, r.DirsRemoved, r.DirFailures, r.SkippedThrottled, r.SkippedBusy)
}

// monitorRetentionWindowLabel renders a retention window for logs. Zero means
// the window is disabled and nothing in it expires.
func monitorRetentionWindowLabel(days int) string {
	if days <= 0 {
		return "kept forever"
	}
	return fmt.Sprintf("%dd", days)
}

// monitorRetentionEnvInt reads a positive integer override, falling back to the
// default for missing, non-numeric, or non-positive values.
func monitorRetentionEnvInt(raw string, def int) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return def
	}
	value, err := strconv.Atoi(trimmed)
	if err != nil || value <= 0 {
		log.Printf("[gateway] ignoring invalid retention override %q; using %d", raw, def)
		return def
	}
	return value
}

// monitorRetentionPolicyFromEnv resolves the retention policy for this process.
func monitorRetentionPolicyFromEnv() monitorRetentionPolicy {
	return monitorRetentionPolicy{
		ArtifactDays: monitorRetentionEnvInt(os.Getenv(monitorArtifactRetentionDaysEnv), defaultMonitorArtifactRetentionDays),
		MetricDays:   monitorRetentionEnvInt(os.Getenv(monitorMetricRetentionDaysEnv), defaultMonitorMetricRetentionDays),
		KeepRuns:     monitorRetentionEnvInt(os.Getenv(monitorArtifactKeepRunsEnv), defaultMonitorArtifactKeepRuns),
	}
}

// artifactCutoffMs is the oldest artifact timestamp still kept. Zero disables
// the window (keep everything).
func (p monitorRetentionPolicy) artifactCutoffMs(now time.Time) int64 {
	if p.ArtifactDays <= 0 {
		return 0
	}
	return now.UTC().Add(-time.Duration(p.ArtifactDays) * 24 * time.Hour).UnixMilli()
}

// metricCutoffMs is the oldest metric sample still kept. Zero disables the
// window (keep everything).
func (p monitorRetentionPolicy) metricCutoffMs(now time.Time) int64 {
	if p.MetricDays <= 0 {
		return 0
	}
	return now.UTC().Add(-time.Duration(p.MetricDays) * 24 * time.Hour).UnixMilli()
}

// monitorRetentionGate is process-wide: scheduled runs and manual HTTP runs can
// finish at the same moment, and two prunes deleting the same directories would
// only produce misleading errors.
var monitorRetentionGate struct {
	mu     sync.Mutex
	lastMs atomic.Int64
	// skipAnnounced makes the throttle observable: the post-run trigger is
	// silent by design, so an operator who sets DOOPS_MONITOR_*_RETENTION_DAYS
	// and watches a run saw nothing and could not tell "throttled" from
	// "nothing expired". One line per throttle window keeps that answer without
	// logging every run.
	skipAnnounced atomic.Bool
}

// monitorRetentionProtectedRuns returns every run id that must survive a scan:
// the newest keepRuns runs of each schedule (the manual "" group included, so
// every schedule and the manual history keep their latest runs) plus every run
// still marked running.

// monitorRetentionRunDirs lists the artifact directories a run still points at.

// monitorRetentionExpiredRunIDs picks the expired candidates of one scan,
// newest first so a large backlog drains predictably.

// PruneMonitorRetention applies the retention policy once.
//
// force=false is the post-run trigger: it returns immediately unless the
// throttle window has elapsed. force=true is the hourly fallback and always
// scans. Both share one mutex so concurrent callers never prune in parallel.

func runMonitorRetentionWithGate(now time.Time, policy monitorRetentionPolicy, force bool, fn func() monitorRetentionResult) monitorRetentionResult {
	var result monitorRetentionResult
	if !monitorRetentionGate.mu.TryLock() {
		result.SkippedBusy = true
		return result
	}
	defer monitorRetentionGate.mu.Unlock()
	nowMs := now.UTC().UnixMilli()
	if force {
		monitorRetentionGate.lastMs.Store(nowMs)
		monitorRetentionGate.skipAnnounced.Store(false)
	} else {
		last := monitorRetentionGate.lastMs.Load()
		throttle := timeouts.MonitorRetentionMinInterval
		if last != 0 && nowMs-last < throttle.Milliseconds() {
			result.SkippedThrottled = true
			result.ThrottledFor = time.Duration(nowMs-last) * time.Millisecond
			result.ThrottleWindow = throttle
			// Once per window: the first skipped run explains itself, the rest
			// stay quiet.
			if monitorRetentionGate.skipAnnounced.CompareAndSwap(false, true) {
				log.Printf("[gateway] monitor retention deferred: last scan %s ago, throttle %s (artifacts=%s metrics=%s before the next scan)",
					result.ThrottledFor.Round(time.Second), throttle,
					monitorRetentionWindowLabel(policy.ArtifactDays), monitorRetentionWindowLabel(policy.MetricDays))
			}
			return result
		}
		monitorRetentionGate.lastMs.Store(nowMs)
		monitorRetentionGate.skipAnnounced.Store(false)
	}
	return fn()
}

// Files first: the directory inventory is derived from these rows, so
// deleting the rows first would leak payload directories forever.

// A directory we cannot remove must not block index cleanup:
// keeping the row would retry the same failure on every scan.

// Resource snapshots follow the artifact window: they are the per-run
// inventory the artifact rows point at.

// pruneMonitorRetentionMetrics drops trend points older than the metric window.
// Points outlive their run on purpose: the charts stay continuous after the
// artifact rows expire, so this delete must not be tied to run deletion.

// maybePruneMonitorRetention is the post-run trigger. It is throttled and
// returns silently inside the window.
func (h *GatewayHub) maybePruneMonitorRetention() {
	rt := hubRuntimeStore(h)
	if rt == nil {
		return
	}
	rt.PruneMonitorRetention(time.Now().UTC(), monitorRetentionPolicyFromEnv(), false)
}
