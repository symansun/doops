package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGatewayMongoWebhookStoreFailClosedWhenUninitialized(t *testing.T) {
	ctx := context.Background()
	var nilStore *MongoGatewayStore
	if _, err := nilStore.ClaimDueWebhookDelivery(ctx, time.Now()); err == nil {
		t.Fatal("nil MongoGatewayStore ClaimDueWebhookDelivery must fail closed")
	}
	if err := nilStore.CompleteWebhookDelivery(ctx, &webhookDeliveryJob{DeliveryID: "dlv_1", LeaseToken: "lease_1"}, 200); err == nil {
		t.Fatal("nil MongoGatewayStore CompleteWebhookDelivery must fail closed")
	}
	if err := nilStore.FailWebhookDelivery(ctx, &webhookDeliveryJob{DeliveryID: "dlv_1", LeaseToken: "lease_1"}, 500, "http_5xx", time.Now().Add(time.Minute), false); err == nil {
		t.Fatal("nil MongoGatewayStore FailWebhookDelivery must fail closed")
	}
	if _, _, err := nilStore.NextWebhookDueAt(ctx); err == nil {
		t.Fatal("nil MongoGatewayStore NextWebhookDueAt must fail closed")
	}
	if _, _, err := nilStore.PruneWebhookData(ctx, time.Now(), 10); err == nil {
		t.Fatal("nil MongoGatewayStore PruneWebhookData must fail closed")
	}

	emptyStore := &MongoGatewayStore{}
	if _, _, err := emptyStore.NextWebhookDueAt(ctx); err == nil {
		t.Fatal("uninitialized MongoGatewayStore NextWebhookDueAt must fail closed")
	}
}

func TestGatewayMongoOutboxDocBuilders(t *testing.T) {
	now := time.Date(2026, 12, 7, 16, 10, 0, 0, time.UTC)
	epDoc := buildMongoOutboxEndpointDoc(mongoWebhookEndpointRecord{ID: "wh_1", Enabled: 1}, now)
	evDoc := buildMongoOutboxEventDoc(mongoPlatformEventRecord{ID: "ev_1", IdempotencyKey: "idem_1", Type: "agent.connected", BodyJSON: "{}"}, now)
	dlvDoc := buildMongoOutboxDeliveryDoc(mongoWebhookDeliveryRecord{ID: "dlv_1", EndpointID: "wh_1", EventID: "ev_1", Status: "pending"}, now)

	for name, doc := range map[string]bson.D{
		"endpoint": epDoc,
		"event":    evDoc,
		"delivery": dlvDoc,
	} {
		raw, err := bson.MarshalExtJSON(doc, false, false)
		if err != nil {
			t.Fatalf("marshal %s doc: %v", name, err)
		}
		if !strings.Contains(string(raw), `"kind":"`+name+`"`) {
			t.Fatalf("%s doc missing kind field: %s", name, raw)
		}
	}
}

func TestGatewayMongoWebhookStoreLifecycleIntegration(t *testing.T) {
	t.Setenv(secretKeyEnv, "0123456789abcdef0123456789abcdef")
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	urlCipher, err := (*GatewayStore)(nil).encryptSecretWithAAD("https://webhook.example.test/hook", webhookAADURL("wh_mongo"))
	if err != nil {
		t.Fatalf("encrypt URL: %v", err)
	}
	secCipher, err := (*GatewayStore)(nil).encryptSecretWithAAD("webhook-secret-canary", webhookAADSecret("wh_mongo"))
	if err != nil {
		t.Fatalf("encrypt secret: %v", err)
	}
	oldOccurred := now.Add(-48 * time.Hour)
	_, err = store.Collection("outbox").InsertMany(ctx, []any{
		buildMongoOutboxEndpointDoc(mongoWebhookEndpointRecord{
			ID:               "wh_mongo",
			Enabled:          1,
			URLCiphertext:    urlCipher,
			SecretCiphertext: secCipher,
		}, now),
		buildMongoOutboxEventDoc(mongoPlatformEventRecord{
			ID:             "ev_mongo",
			IdempotencyKey: "idem_ev_mongo",
			Type:           "agent.connected",
			BodyJSON:       `{"cluster":"dev"}`,
			OccurredAtMs:   oldOccurred.UnixMilli(),
		}, now),
		buildMongoOutboxDeliveryDoc(mongoWebhookDeliveryRecord{
			ID:              "dlv_mongo",
			EndpointID:      "wh_mongo",
			EventID:         "ev_mongo",
			Status:          "pending",
			NextAttemptAtMs: now.Add(-time.Second).UnixMilli(),
		}, now),
	})
	if err != nil {
		t.Fatalf("seed outbox docs: %v", err)
	}

	dueAt, hasDue, err := store.NextWebhookDueAt(ctx)
	if err != nil || !hasDue || dueAt.IsZero() {
		t.Fatalf("NextWebhookDueAt = (%v, %v, %v)", dueAt, hasDue, err)
	}

	job, err := store.ClaimDueWebhookDelivery(ctx, now)
	if err != nil || job == nil {
		t.Fatalf("ClaimDueWebhookDelivery = (%+v, %v)", job, err)
	}
	if job.Secret != "webhook-secret-canary" || job.URL != "https://webhook.example.test/hook" || job.Attempt != 1 {
		t.Fatalf("unexpected claimed job: %+v", job)
	}

	// Retry path then complete path.
	retryAt := now.Add(5 * time.Second)
	if err := store.FailWebhookDelivery(ctx, job, 503, "http_5xx", retryAt, false); err != nil {
		t.Fatalf("FailWebhookDelivery: %v", err)
	}
	job2, err := store.ClaimDueWebhookDelivery(ctx, retryAt.Add(time.Second))
	if err != nil || job2 == nil || job2.Attempt != 2 {
		t.Fatalf("second ClaimDueWebhookDelivery = (%+v, %v)", job2, err)
	}
	if err := store.CompleteWebhookDelivery(ctx, job2, 200); err != nil {
		t.Fatalf("CompleteWebhookDelivery: %v", err)
	}

	eventsRemoved, deliveriesRemoved, err := store.PruneWebhookData(ctx, now.Add(-time.Hour), 100)
	if err != nil || eventsRemoved != 1 || deliveriesRemoved != 1 {
		t.Fatalf("PruneWebhookData = (%d, %d, %v), want (1, 1, nil)", eventsRemoved, deliveriesRemoved, err)
	}
}
