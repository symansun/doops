package server

import (
	"time"
)

func webhookTS(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

type webhookEndpointScanner interface {
	Scan(dest ...any) error
}

func scanWebhookEndpoint(scanner webhookEndpointScanner) (*WebhookEndpoint, error) {
	var ep WebhookEndpoint
	var enabled int
	if err := scanner.Scan(&ep.ID, &ep.Name, &ep.Description, &ep.URLHost, &ep.URLSHA256, &enabled,
		&ep.ScopeCluster, &ep.ScopeInstance, &ep.CreatedBy, &ep.CreatedAt, &ep.UpdatedAt,
		&ep.LastSuccessAtMs, &ep.LastFailureAtMs, &ep.LastErrorCategory); err != nil {
		return nil, err
	}
	ep.Enabled = enabled != 0
	return &ep, nil
}

// FinishExecutionAudit writes the terminal audit row and its outbox event in one
// transaction. A delivery can therefore never observe a finished execution that
// has no event, and a crash can never leave an event for an unfinished audit.

// PruneWebhookData deletes terminal deliveries and their events older than
// before. Events with a pending or delivering row are kept whole so a replay
// can still find the original body. It returns how many rows it removed.
