package server

import (
	"context"
	"time"
)

// webhookPersistence is the outbox contract used by the delivery worker.
// The worker only needs event/delivery lifecycle operations and must not know
// about the SQL handle owned by GatewayStore.
type webhookPersistence interface {
	PruneWebhookData(context.Context, time.Time, int) (int64, int64, error)
	ClaimDueWebhookDelivery(context.Context, time.Time) (*webhookDeliveryJob, error)
	NextWebhookDueAt(context.Context) (time.Time, bool, error)
	FailWebhookDelivery(context.Context, *webhookDeliveryJob, int, string, time.Time, bool) error
	CompleteWebhookDelivery(context.Context, *webhookDeliveryJob, int) error
}

var _ webhookPersistence = (*GatewayStore)(nil)
