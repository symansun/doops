package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoWebhookEndpointRecord struct {
	ID                       string                  `bson:"id"`
	Name                     string                  `bson:"name"`
	Description              string                  `bson:"description"`
	Provider                 string                  `bson:"provider,omitempty"`
	URLHost                  string                  `bson:"url_host"`
	URLSHA256                string                  `bson:"url_sha256"`
	ScopeCluster             string                  `bson:"scope_cluster"`
	ScopeInstance            string                  `bson:"scope_instance"`
	EventTypes               []string                `bson:"event_types"`
	Scenarios                []string                `bson:"scenarios,omitempty"`
	MutationOnly             bool                    `bson:"mutation_only,omitempty"`
	ExcludeInternal          bool                    `bson:"exclude_internal,omitempty"`
	ActorUsernames           []string                `bson:"actor_usernames,omitempty"`
	ProviderOptions          *WebhookProviderOptions `bson:"provider_options,omitempty"`
	CreatedBy                string                  `bson:"created_by"`
	CreatedAt                string                  `bson:"created_at"`
	UpdatedAt                string                  `bson:"updated_at"`
	Enabled                  int                     `bson:"enabled"`
	DeletedAt                string                  `bson:"deleted_at"`
	URLCiphertext            string                  `bson:"url_ciphertext"`
	SecretCiphertext         string                  `bson:"secret_ciphertext"`
	PreviousSecretCiphertext string                  `bson:"previous_secret_ciphertext"`
	PreviousSecretExpiresMs  int64                   `bson:"previous_secret_expires_at_ms"`
	SignSecretCiphertext     string                  `bson:"sign_secret_ciphertext,omitempty"`
	LastSuccessAtMs          int64                   `bson:"last_success_at_ms"`
	LastFailureAtMs          int64                   `bson:"last_failure_at_ms"`
	LastErrorCategory        string                  `bson:"last_error_category"`
}

type mongoPlatformEventRecord struct {
	ID             string `bson:"id"`
	IdempotencyKey string `bson:"idempotency_key"`
	Type           string `bson:"type"`
	BodyJSON       string `bson:"body_json"`
	OccurredAtMs   int64  `bson:"occurred_at_ms"`
	OccurredAt     string `bson:"occurred_at"`
	ActorUserID    string `bson:"actor_user_id"`
	ActorUsername  string `bson:"actor_username,omitempty"`
	ActorKind      string `bson:"actor_kind,omitempty"`
	Scenario       string `bson:"scenario,omitempty"`
	RiskLevel      string `bson:"risk_level,omitempty"`
	Status         string `bson:"status,omitempty"`
	Cluster        string `bson:"cluster"`
	Instance       string `bson:"instance"`
	CorrelationID  string `bson:"correlation_id"`
	CreatedAt      string `bson:"created_at"`
}

type mongoWebhookDeliveryRecord struct {
	ID                 string `bson:"id"`
	EndpointID         string `bson:"endpoint_id"`
	EventID            string `bson:"event_id"`
	Status             string `bson:"status"`
	Attempt            int    `bson:"attempt"`
	LeaseToken         string `bson:"lease_token"`
	LeaseUntilMs       int64  `bson:"lease_until_ms"`
	NextAttemptAtMs    int64  `bson:"next_attempt_at_ms"`
	LastResponseStatus int    `bson:"last_response_status"`
	ErrorCategory      string `bson:"error_category"`
	CreatedAtMs        int64  `bson:"created_at_ms"`
	UpdatedAtMs        int64  `bson:"updated_at_ms"`
	DeliveredAtMs      int64  `bson:"delivered_at_ms"`
}

type mongoOutboxAggregateDoc struct {
	Kind      string                     `bson:"kind"`
	Status    string                     `bson:"status"`
	UpdatedAt string                     `bson:"updated_at"`
	Endpoint  mongoWebhookEndpointRecord `bson:"endpoint,omitempty"`
	Event     mongoPlatformEventRecord   `bson:"event,omitempty"`
	Delivery  mongoWebhookDeliveryRecord `bson:"delivery,omitempty"`
}

func buildMongoOutboxEndpointDoc(ep mongoWebhookEndpointRecord, now time.Time) bson.D {
	status := "enabled"
	if ep.DeletedAt != "" {
		status = "deleted"
	} else if ep.Enabled == 0 {
		status = "disabled"
	}
	return bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "endpoint", Value: ep},
	}
}

func buildMongoOutboxEventDoc(ev mongoPlatformEventRecord, now time.Time) bson.D {
	return bson.D{
		{Key: "kind", Value: "event"},
		{Key: "status", Value: "recorded"},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "event", Value: ev},
	}
}

func buildMongoOutboxDeliveryDoc(d mongoWebhookDeliveryRecord, now time.Time) bson.D {
	return bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "status", Value: d.Status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "delivery", Value: d},
	}
}

type webhookEndpointDeliveryConfig struct {
	URL                   string
	Secret                string
	PreviousSecret        string
	PreviousSecretExpires int64
	Provider              string
	EndpointName          string
	SignSecret            string
	ProviderOptions       *WebhookProviderOptions
}

func (s *MongoGatewayStore) webhookEndpointDestination(ctx context.Context, id string) (webhookEndpointDeliveryConfig, error) {
	if s == nil || s.database == nil {
		return webhookEndpointDeliveryConfig{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoOutboxAggregateDoc
	err := s.Collection("outbox").FindOne(ctx, bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "endpoint.id", Value: id},
		{Key: "endpoint.deleted_at", Value: ""},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return webhookEndpointDeliveryConfig{}, ErrWebhookNotFound
	}
	if err != nil {
		return webhookEndpointDeliveryConfig{}, err
	}
	ep := doc.Endpoint
	u, err := s.decryptSecretWithAAD(ep.URLCiphertext, webhookAADURL(id))
	if err != nil {
		return webhookEndpointDeliveryConfig{}, fmt.Errorf("webhook endpoint %s URL cannot be decrypted: %w", id, err)
	}
	secret, err := s.decryptSecretWithAAD(ep.SecretCiphertext, webhookAADSecret(id))
	if err != nil {
		return webhookEndpointDeliveryConfig{}, err
	}
	previous := ""
	if ep.PreviousSecretCiphertext != "" && ep.PreviousSecretExpiresMs > time.Now().UnixMilli() {
		previous, _ = s.decryptSecretWithAAD(ep.PreviousSecretCiphertext, webhookAADPrevious(id))
	}
	signSecret := ""
	if ep.SignSecretCiphertext != "" {
		signSecret, err = s.decryptSecretWithAAD(ep.SignSecretCiphertext, webhookAADSignSecret(id))
		if err != nil {
			return webhookEndpointDeliveryConfig{}, fmt.Errorf("webhook endpoint %s sign_secret cannot be decrypted: %w", id, err)
		}
	}
	provider := ep.Provider
	if provider == "" {
		provider = WebhookProviderGeneric
	}
	var opts *WebhookProviderOptions
	if ep.ProviderOptions != nil {
		cp := *ep.ProviderOptions
		if len(ep.ProviderOptions.AtMobiles) > 0 {
			cp.AtMobiles = append([]string(nil), ep.ProviderOptions.AtMobiles...)
		}
		opts = &cp
	}
	return webhookEndpointDeliveryConfig{
		URL:                   u,
		Secret:                secret,
		PreviousSecret:        previous,
		PreviousSecretExpires: ep.PreviousSecretExpiresMs,
		Provider:              provider,
		EndpointName:          ep.Name,
		SignSecret:            signSecret,
		ProviderOptions:       opts,
	}, nil
}

func (s *MongoGatewayStore) activeOutboxEndpointIDs(ctx context.Context) (map[string]struct{}, error) {
	cursor, err := s.Collection("outbox").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.enabled", Value: 1},
			{Key: "endpoint.deleted_at", Value: ""},
		},
		options.Find().SetProjection(bson.D{{Key: "endpoint.id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	ids := make(map[string]struct{})
	for cursor.Next(ctx) {
		var doc mongoOutboxAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if doc.Endpoint.ID != "" {
			ids[doc.Endpoint.ID] = struct{}{}
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *MongoGatewayStore) ClaimDueWebhookDelivery(ctx context.Context, now time.Time) (*webhookDeliveryJob, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	enabledEndpoints, err := s.activeOutboxEndpointIDs(ctx)
	if err != nil {
		return nil, err
	}
	if len(enabledEndpoints) == 0 {
		return nil, nil
	}
	endpointIDs := make(bson.A, 0, len(enabledEndpoints))
	for id := range enabledEndpoints {
		endpointIDs = append(endpointIDs, id)
	}

	nowMs := now.UnixMilli()
	lease := randomWebhookID("lease_", 12)
	dueFilter := bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "delivery.endpoint_id", Value: bson.D{{Key: "$in", Value: endpointIDs}}},
		{Key: "$or", Value: bson.A{
			bson.D{
				{Key: "delivery.status", Value: "pending"},
				{Key: "delivery.next_attempt_at_ms", Value: bson.D{{Key: "$lte", Value: nowMs}}},
			},
			bson.D{
				{Key: "delivery.status", Value: "delivering"},
				{Key: "delivery.lease_until_ms", Value: bson.D{{Key: "$lt", Value: nowMs}}},
			},
		}},
	}
	findOpts := options.FindOne().SetSort(bson.D{
		{Key: "delivery.next_attempt_at_ms", Value: 1},
		{Key: "delivery.id", Value: 1},
	})
	var candidateDoc mongoOutboxAggregateDoc
	err = s.Collection("outbox").FindOne(ctx, dueFilter, findOpts).Decode(&candidateDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var eventDoc mongoOutboxAggregateDoc
	err = s.Collection("outbox").FindOne(ctx, bson.D{
		{Key: "kind", Value: "event"},
		{Key: "event.id", Value: candidateDoc.Delivery.EventID},
	}).Decode(&eventDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	claimFilter := bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "delivery.id", Value: candidateDoc.Delivery.ID},
		{Key: "$or", Value: bson.A{
			bson.D{
				{Key: "delivery.status", Value: "pending"},
				{Key: "delivery.next_attempt_at_ms", Value: bson.D{{Key: "$lte", Value: nowMs}}},
			},
			bson.D{
				{Key: "delivery.status", Value: "delivering"},
				{Key: "delivery.lease_until_ms", Value: bson.D{{Key: "$lt", Value: nowMs}}},
			},
		}},
	}
	res, err := s.Collection("outbox").UpdateOne(
		ctx,
		claimFilter,
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: "delivering"},
				{Key: "updated_at", Value: formatTime(now.UTC())},
				{Key: "delivery.status", Value: "delivering"},
				{Key: "delivery.lease_token", Value: lease},
				{Key: "delivery.lease_until_ms", Value: nowMs + 30000},
				{Key: "delivery.updated_at_ms", Value: nowMs},
			}},
			{Key: "$inc", Value: bson.D{{Key: "delivery.attempt", Value: 1}}},
		},
	)
	if err != nil {
		return nil, err
	}
	if res.MatchedCount != 1 {
		return nil, nil
	}

	job := webhookDeliveryJob{
		DeliveryID:    candidateDoc.Delivery.ID,
		EndpointID:    candidateDoc.Delivery.EndpointID,
		EventID:       candidateDoc.Delivery.EventID,
		Attempt:       candidateDoc.Delivery.Attempt + 1,
		LeaseToken:    lease,
		EventType:     eventDoc.Event.Type,
		OccurredAt:    eventDoc.Event.OccurredAt,
		ActorUserID:   eventDoc.Event.ActorUserID,
		ActorUsername: eventDoc.Event.ActorUsername,
		Cluster:       eventDoc.Event.Cluster,
		Instance:      eventDoc.Event.Instance,
		CorrelationID: eventDoc.Event.CorrelationID,
		Body:          []byte(eventDoc.Event.BodyJSON),
	}
	dest, err := s.webhookEndpointDestination(ctx, job.EndpointID)
	if err != nil {
		_, _ = s.Collection("outbox").UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "delivery"},
				{Key: "delivery.id", Value: job.DeliveryID},
				{Key: "delivery.lease_token", Value: lease},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: "pending"},
				{Key: "updated_at", Value: formatTime(now.UTC())},
				{Key: "delivery.status", Value: "pending"},
				{Key: "delivery.lease_token", Value: ""},
				{Key: "delivery.lease_until_ms", Value: int64(0)},
				{Key: "delivery.next_attempt_at_ms", Value: nowMs + 60000},
				{Key: "delivery.updated_at_ms", Value: nowMs},
			}}},
		)
		return nil, err
	}
	job.URL = dest.URL
	job.Secret = dest.Secret
	job.PreviousSecret = dest.PreviousSecret
	job.PreviousSecretExpires = dest.PreviousSecretExpires
	job.Provider = dest.Provider
	job.EndpointName = dest.EndpointName
	job.SignSecret = dest.SignSecret
	job.ProviderOptions = dest.ProviderOptions
	return &job, nil
}

func (s *MongoGatewayStore) CompleteWebhookDelivery(ctx context.Context, job *webhookDeliveryJob, statusCode int) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if job == nil || job.DeliveryID == "" || job.LeaseToken == "" {
		return nil
	}
	nowTime := time.Now().UTC()
	now := nowTime.UnixMilli()
	res, err := s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "delivery"},
			{Key: "delivery.id", Value: job.DeliveryID},
			{Key: "delivery.lease_token", Value: job.LeaseToken},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "delivered"},
			{Key: "updated_at", Value: formatTime(nowTime)},
			{Key: "delivery.status", Value: "delivered"},
			{Key: "delivery.lease_token", Value: ""},
			{Key: "delivery.lease_until_ms", Value: int64(0)},
			{Key: "delivery.last_response_status", Value: statusCode},
			{Key: "delivery.error_category", Value: ""},
			{Key: "delivery.updated_at_ms", Value: now},
			{Key: "delivery.delivered_at_ms", Value: now},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return nil
	}
	_, err = s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.id", Value: job.EndpointID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: formatTime(nowTime)},
			{Key: "endpoint.last_success_at_ms", Value: now},
			{Key: "endpoint.last_error_category", Value: ""},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) FailWebhookDelivery(ctx context.Context, job *webhookDeliveryJob, statusCode int, category string, retryAt time.Time, terminal bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if job == nil || job.DeliveryID == "" || job.LeaseToken == "" {
		return nil
	}
	nowTime := time.Now().UTC()
	now := nowTime.UnixMilli()
	nextStatus := "pending"
	setFields := bson.D{
		{Key: "delivery.lease_token", Value: ""},
		{Key: "delivery.lease_until_ms", Value: int64(0)},
		{Key: "delivery.last_response_status", Value: statusCode},
		{Key: "delivery.error_category", Value: category},
		{Key: "delivery.updated_at_ms", Value: now},
		{Key: "updated_at", Value: formatTime(nowTime)},
	}
	if terminal {
		nextStatus = "failed"
	} else {
		setFields = append(setFields, bson.E{Key: "delivery.next_attempt_at_ms", Value: retryAt.UnixMilli()})
	}
	setFields = append(setFields,
		bson.E{Key: "status", Value: nextStatus},
		bson.E{Key: "delivery.status", Value: nextStatus},
	)
	res, err := s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "delivery"},
			{Key: "delivery.id", Value: job.DeliveryID},
			{Key: "delivery.lease_token", Value: job.LeaseToken},
		},
		bson.D{{Key: "$set", Value: setFields}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return nil
	}
	_, err = s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.id", Value: job.EndpointID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: formatTime(nowTime)},
			{Key: "endpoint.last_failure_at_ms", Value: now},
			{Key: "endpoint.last_error_category", Value: category},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) NextWebhookDueAt(ctx context.Context) (time.Time, bool, error) {
	if s == nil || s.database == nil {
		return time.Time{}, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	enabledEndpoints, err := s.activeOutboxEndpointIDs(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	if len(enabledEndpoints) == 0 {
		return time.Time{}, false, nil
	}
	endpointIDs := make(bson.A, 0, len(enabledEndpoints))
	for id := range enabledEndpoints {
		endpointIDs = append(endpointIDs, id)
	}

	filter := bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "delivery.endpoint_id", Value: bson.D{{Key: "$in", Value: endpointIDs}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "delivery.status", Value: "pending"}},
			bson.D{
				{Key: "delivery.status", Value: "delivering"},
				{Key: "delivery.lease_until_ms", Value: bson.D{{Key: "$gt", Value: int64(0)}}},
			},
		}},
	}
	cursor, err := s.Collection("outbox").Find(
		ctx,
		filter,
		options.Find().SetProjection(bson.D{
			{Key: "delivery.status", Value: 1},
			{Key: "delivery.next_attempt_at_ms", Value: 1},
			{Key: "delivery.lease_until_ms", Value: 1},
		}),
	)
	if err != nil {
		return time.Time{}, false, err
	}
	defer cursor.Close(ctx)

	var earliest int64 = math.MaxInt64
	found := false
	for cursor.Next(ctx) {
		var doc mongoOutboxAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return time.Time{}, false, err
		}
		due := doc.Delivery.LeaseUntilMs
		if doc.Delivery.Status == "pending" {
			due = doc.Delivery.NextAttemptAtMs
		}
		if due < earliest {
			earliest = due
			found = true
		}
	}
	if err := cursor.Err(); err != nil {
		return time.Time{}, false, err
	}
	if !found || earliest <= 0 {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(earliest), true, nil
}

func (s *MongoGatewayStore) PruneWebhookData(ctx context.Context, before time.Time, limit int) (int64, int64, error) {
	if s == nil || s.database == nil {
		return 0, 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	if limit <= 0 {
		limit = 5000
	}
	cutoffMs := before.UTC().UnixMilli()
	var events, deliveries int64

	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		activeCursor, err := s.Collection("outbox").Find(
			txCtx,
			bson.D{
				{Key: "kind", Value: "delivery"},
				{Key: "delivery.status", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "delivering"}}}},
			},
			options.Find().SetProjection(bson.D{{Key: "delivery.event_id", Value: 1}}),
		)
		if err != nil {
			return err
		}
		activeEvents := make(map[string]struct{})
		for activeCursor.Next(txCtx) {
			var doc mongoOutboxAggregateDoc
			if err := activeCursor.Decode(&doc); err != nil {
				activeCursor.Close(txCtx)
				return err
			}
			if doc.Delivery.EventID != "" {
				activeEvents[doc.Delivery.EventID] = struct{}{}
			}
		}
		if err := activeCursor.Err(); err != nil {
			activeCursor.Close(txCtx)
			return err
		}
		_ = activeCursor.Close(txCtx)

		eventCursor, err := s.Collection("outbox").Find(
			txCtx,
			bson.D{
				{Key: "kind", Value: "event"},
				{Key: "event.occurred_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
			},
			options.Find().
				SetLimit(int64(limit)).
				SetProjection(bson.D{{Key: "event.id", Value: 1}}),
		)
		if err != nil {
			return err
		}
		var pruneIDs []string
		for eventCursor.Next(txCtx) {
			var doc mongoOutboxAggregateDoc
			if err := eventCursor.Decode(&doc); err != nil {
				eventCursor.Close(txCtx)
				return err
			}
			if _, busy := activeEvents[doc.Event.ID]; busy || doc.Event.ID == "" {
				continue
			}
			pruneIDs = append(pruneIDs, doc.Event.ID)
		}
		if err := eventCursor.Err(); err != nil {
			eventCursor.Close(txCtx)
			return err
		}
		_ = eventCursor.Close(txCtx)

		for start := 0; start < len(pruneIDs); start += 400 {
			end := start + 400
			if end > len(pruneIDs) {
				end = len(pruneIDs)
			}
			batch := make(bson.A, 0, end-start)
			for _, id := range pruneIDs[start:end] {
				batch = append(batch, id)
			}
			delRes, err := s.Collection("outbox").DeleteMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "delivery"},
					{Key: "delivery.event_id", Value: bson.D{{Key: "$in", Value: batch}}},
				},
			)
			if err != nil {
				return err
			}
			deliveries += delRes.DeletedCount

			evRes, err := s.Collection("outbox").DeleteMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "event"},
					{Key: "event.id", Value: bson.D{{Key: "$in", Value: batch}}},
				},
			)
			if err != nil {
				return err
			}
			events += evRes.DeletedCount
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return events, deliveries, nil
}

var _ webhookPersistence = (*MongoGatewayStore)(nil)
