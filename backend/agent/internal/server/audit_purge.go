package server

import (
	"encoding/json"

	"log"

	"time"
)

// Audit retention and expired-token cleanup limits. Zero retention keeps every
// audit row: the gateway never purges audit history unless the operator opts in.
const (
	// AuditPurgeBatchSize bounds the ordinary rows removed by one retention batch.
	// It is a row count, not a duration, so it stays out of the timeout table:
	// changing it needs a code change (RUNTIME_LIMITS.md, section 1).
	AuditPurgeBatchSize = 5000
	// ExpiredTokenGrace keeps an expired token row after its expiry so operators
	// can still explain recent authentication failures from GET /v1/admin/tokens.
	ExpiredTokenGrace = 7 * 24 * time.Hour
	// AuditRetentionActor is recorded as the purger of scheduled purges. It is
	// deliberately not a user id and not local:uid, so a receipt can never be
	// mistaken for a Gateway user or an interactive local operator.
	AuditRetentionActor = "system:audit-retention"
)

// AuditPurgeResult reports one retention or purge run.
type AuditPurgeResult struct {
	// Before is the retention cutoff. Rows started strictly before it are
	// eligible unless they are protected.
	Before time.Time
	// Deleted is the number of rows removed by this run.
	Deleted int64
	// Batches counts the deletion statements that removed rows.
	Batches int
	// ReceiptID is the audit row that records this run.
	ReceiptID int64
}

// auditPurgeReceipt is the receipt tail. It is updated after every batch so the
// record is accurate even when a later batch fails.
type auditPurgeReceipt struct {
	Before  string `json:"before"`
	Deleted int64  `json:"deleted"`
	Batches int    `json:"batches"`
}

// PurgeAuditBefore requires a current platform admin for remote callers.

// PurgeLocalAuditBefore is for the local maintenance command with direct
// database access only. HTTP handlers must use PurgeAuditBefore for
// authorization.

// PurgeExpiredAudit is the scheduled retention entry point. It records the run
// under AuditRetentionActor, never as a local operator or a Gateway user.

// auditPurgePause runs between deletion batches. Production sleeps the table
// value DOOPS_AUDIT_PURGE_BATCH_PAUSE (100ms by default); tests replace it to
// observe batching without waiting.
var auditPurgePause = func() { time.Sleep(timeouts.AuditPurgeBatchPause) }

// purgeAuditBefore deletes completed audit rows older than before.
//
//   - The receipt is written and completed before the first deletion: a purge
//     whose receipt cannot be written deletes nothing.
//   - Each batch deletes at most AuditPurgeBatchSize ordinary rows and applies
//     the upgrade-evidence rule in the same transaction. The receipt update from
//     its success state back to running shares that transaction, so batches
//     fail one at a time: a failed batch keeps the earlier batches and reopens
//     the receipt as an error with the counts already removed.
//   - Once a batch removes fewer than AuditPurgeBatchSize ordinary rows, the
//     same transaction proves no eligible row remains as of its commit.

// The receipt never reached a terminal state and nothing was deleted,
// so remove it instead of leaving a running row that looks in flight.
// A discard failure is reported alongside: a silently orphaned
// 'running' receipt is indistinguishable from an in-flight purge.

// discardReceipt rolls back a receipt that could not be finalized before any
// deletion ran. A receipt already moved to a terminal state is left in place.
// The delete is retried briefly: on a contended store a transient busy error
// must not strand the running receipt.

// auditPurgeSession is one purge and its receipt. It is confined to one goroutine.

// deleteBatch runs one transaction that deletes the next batch, applies the
// upgrade-evidence rule and records the running counts on the receipt.

// Another writer may have added rows after this transaction took its
// read snapshot. Delete them here so the committed receipt covers
// every row this run removed.

// drainAuditTx deletes one bounded ordinary batch first, and applies the
// upgrade-evidence rule once the ordinary window is drained. Doing ordinary
// batches first ensures multi-million-row tables stay strictly bounded to
// AuditPurgeBatchSize rows per transaction instead of deleting the entire table
// inside one unbounded upgrade-evidence statement.

// reclaimableGatewayTables enumerates logical Gateway maintenance targets that
// maintenance commands may compact to return freed space to MongoDB WiredTiger.
var reclaimableGatewayTables = map[string]bool{
	"audit_events":               true,
	"agent_resource_audit":       true,
	"platform_events":            true,
	"webhook_deliveries":         true,
	"inspection_metric_points":   true,
	"agent_observations":         true,
	"monitor_run_items":          true,
	"monitor_resource_snapshots": true,
}

// auditPurgeFinish turns the receipt counts into a terminal audit update.
func auditPurgeFinish(evidence auditPurgeReceipt, cause error) AuditFinish {
	finish := AuditFinish{Status: "success", EndedAt: time.Now().UTC()}
	if cause != nil {
		// Stable category only: a raw error may carry row data.
		finish.Status, finish.Error = "error", "audit_purge_failed"
	}
	if data, err := json.Marshal(evidence); err == nil {
		finish.Tail = string(data)
	}
	return finish
}

// StartAuditRetention runs audit retention once immediately and then every
// interval. A non-positive retention keeps every row and starts nothing.
func (h *GatewayHub) StartAuditRetention(retention, interval time.Duration) {
	if retention <= 0 {
		log.Printf("[gateway] audit retention disabled; audit events are kept forever (-audit-retention)")
		return
	}
	if interval <= 0 {
		interval = AuditRetentionInterval()
	}
	log.Printf("[gateway] audit retention started (retention=%s, interval=%s, batch=%d, actor=%s)",
		retention, interval, AuditPurgeBatchSize, AuditRetentionActor)
	go func() {
		h.runAuditRetention(retention)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			h.runAuditRetention(retention)
		}
	}()
}

func (h *GatewayHub) runAuditRetention(retention time.Duration) {
	cutoff := time.Now().UTC().Add(-retention)
	result, err := h.lifecycleStore.PurgeExpiredAudit(cutoff)
	if err != nil {
		log.Printf("[gateway] audit retention failed after deleting %d rows in %d batches before %s: %v",
			result.Deleted, result.Batches, result.Before.Format(time.RFC3339), err)
		return
	}
	if result.Deleted > 0 {
		log.Printf("[gateway] audit retention deleted %d rows in %d batches older than %s",
			result.Deleted, result.Batches, result.Before.Format(time.RFC3339))
	}
}

// StartExpiredTokenCleanup deletes tokens expired longer than ExpiredTokenGrace
// once immediately and then every interval. It is independent of audit
// retention: expired credentials must not accumulate either way.
func (h *GatewayHub) StartExpiredTokenCleanup(interval time.Duration) {
	if interval <= 0 {
		interval = ExpiredTokenSweepInterval()
	}
	log.Printf("[gateway] expired token cleanup started (grace=%s, interval=%s)", ExpiredTokenGrace, interval)
	go func() {
		h.pruneExpiredTokens()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			h.pruneExpiredTokens()
		}
	}()
}

func (h *GatewayHub) pruneExpiredTokens() {
	deleted, err := h.lifecycleStore.DeleteExpiredTokens(time.Now().UTC().Add(-ExpiredTokenGrace))
	if err != nil {
		log.Printf("[gateway] expired token cleanup failed: %v", err)
		return
	}
	if deleted > 0 {
		log.Printf("[gateway] removed %d tokens expired more than %s ago", deleted, ExpiredTokenGrace)
	}
}
