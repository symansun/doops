package server

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func openGatewayMongoIntegrationStore(t *testing.T) *MongoGatewayStore {
	t.Helper()
	uri := os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI")
	if uri == "" {
		t.Skip("DOOPS_GATEWAY_MONGODB_TEST_URI is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetRetryWrites(true))
	if err != nil {
		t.Fatalf("connect MongoDB: %v", err)
	}
	store := &MongoGatewayStore{client: client, database: client.Database("doops_gateway_store_test"), name: "doops_gateway_store_test"}
	t.Cleanup(func() {
		_ = store.database.Drop(context.Background())
		_ = store.Close(context.Background())
	})
	if err := store.bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap MongoDB store: %v", err)
	}
	return store
}

func TestMongoGatewayStoreBootstrapIsCompleteAndIdempotent(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	if err := store.bootstrap(ctx); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	names, err := store.database.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		t.Fatalf("list collections: %v", err)
	}
	if len(names) != len(gatewayMongoAggregateCollections) {
		t.Fatalf("collections = %d (%v), want %d", len(names), names, len(gatewayMongoAggregateCollections))
	}
	for _, name := range names {
		if _, ok := gatewayMongoAggregateCollections[name]; !ok {
			t.Errorf("unexpected collection %s", name)
		}
	}
	var state struct {
		Version int `bson:"version"`
	}
	if err := store.Collection(gatewayMongoSchemaCollection).FindOne(ctx, bson.D{{Key: "_id", Value: gatewayMongoSchemaDocumentID}}).Decode(&state); err != nil {
		t.Fatalf("read schema state: %v", err)
	}
	if state.Version != gatewayMongoSchemaVersion {
		t.Fatalf("schema version = %d, want %d", state.Version, gatewayMongoSchemaVersion)
	}
}

func TestMongoGatewayStoreReopensPopulatedDatabase(t *testing.T) {
	uri := os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI")
	if uri == "" {
		t.Skip("DOOPS_GATEWAY_MONGODB_TEST_URI is not set")
	}
	database := "doops_gateway_reopen_test"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetRetryWrites(true))
	if err != nil {
		t.Fatalf("connect MongoDB: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Database(database).Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	seed := &MongoGatewayStore{client: client, database: client.Database(database), name: database}
	if err := seed.bootstrap(ctx); err != nil {
		t.Fatalf("seed bootstrap: %v", err)
	}
	store, err := OpenGatewayMongoStore(ctx, GatewayMongoOpenOptions{
		URI:      uri,
		Database: database,
		Timeout:  10 * time.Second,
	})
	if err != nil {
		t.Fatalf("reopen populated Mongo store: %v", err)
	}
	defer store.Close(context.Background())
}

func TestMongoGatewayStoreTransactionCommitsAndRollsBack(t *testing.T) {
	store := openGatewayMongoIntegrationStore(t)
	ctx := context.Background()
	users := store.Collection("users")
	if err := store.WithTransaction(ctx, func(txCtx context.Context) error {
		_, err := users.InsertOne(txCtx, bson.D{{Key: "kind", Value: "user"}, {Key: "user", Value: bson.D{{Key: "name", Value: "transaction-user"}}}})
		return err
	}); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
	count, err := users.CountDocuments(ctx, bson.D{{Key: "user.name", Value: "transaction-user"}})
	if err != nil {
		t.Fatalf("count committed user: %v", err)
	}
	if count != 1 {
		t.Fatalf("committed users = %d, want 1", count)
	}

	rollback := errors.New("force rollback")
	err = store.WithTransaction(ctx, func(txCtx context.Context) error {
		if _, err := users.InsertOne(txCtx, bson.D{{Key: "kind", Value: "user"}, {Key: "user", Value: bson.D{{Key: "name", Value: "rollback-user"}}}}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback error = %v, want %v", err, rollback)
	}
	count, err = users.CountDocuments(ctx, bson.D{{Key: "user.name", Value: "rollback-user"}})
	if err != nil {
		t.Fatalf("count rolled back user: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled back users = %d, want 0", count)
	}
}

func TestValidateGatewayMongoRuntimeCollectionsRejectsUnknownCollections(t *testing.T) {
	names := make([]string, 0, len(gatewayMongoAggregateCollections))
	for name := range gatewayMongoAggregateCollections {
		names = append(names, name)
	}
	if err := validateGatewayMongoRuntimeCollections(names); err != nil {
		t.Fatalf("known collections rejected: %v", err)
	}
	names = append(names, "legacy")
	err := validateGatewayMongoRuntimeCollections(names)
	if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_collection_unknown") {
		t.Fatalf("unknown collection error = %v", err)
	}
}
