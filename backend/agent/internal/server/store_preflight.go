package server

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	GatewayMongoURIEnv      = "DOOPS_GATEWAY_MONGODB_URI"
	GatewayMongoDatabaseEnv = "DOOPS_GATEWAY_MONGODB_DATABASE"
)

type GatewayMongoPreflightOptions struct {
	URI             string
	Database        string
	ConfirmDatabase string
	Timeout         time.Duration
}

type GatewayMongoPreflightResult struct {
	Status          string   `json:"status"`
	Database        string   `json:"database,omitempty"`
	TLS             bool     `json:"tls"`
	ReplicaSet      string   `json:"replica_set,omitempty"`
	Transactions    bool     `json:"transactions"`
	Empty           bool     `json:"empty"`
	Collections     int      `json:"collections"`
	CollectionNames []string `json:"collection_names,omitempty"`
	FailureCategory string   `json:"failure_category,omitempty"`
}

func ValidateGatewayMongoPreflightOptions(opts GatewayMongoPreflightOptions) error {
	raw := strings.TrimSpace(opts.URI)
	if raw == "" {
		return errors.New("gateway_mongodb_uri_missing")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "mongodb" && parsed.Scheme != "mongodb+srv") {
		return errors.New("gateway_mongodb_uri_invalid")
	}
	if parsed.User != nil {
		if _, ok := parsed.User.Password(); !ok {
			return errors.New("gateway_mongodb_uri_invalid")
		}
	}
	database := strings.Trim(strings.TrimSpace(opts.Database), "/")
	if database == "" {
		database = strings.Trim(parsed.Path, "/")
	}
	if database == "" || strings.Contains(database, "/") {
		return errors.New("gateway_mongodb_database_missing")
	}
	if strings.TrimSpace(opts.ConfirmDatabase) == "" || strings.TrimSpace(opts.ConfirmDatabase) != database {
		return errors.New("gateway_mongodb_database_confirmation_mismatch")
	}
	if parsed.Scheme != "mongodb+srv" {
		query := parsed.Query()
		tls := strings.EqualFold(query.Get("tls"), "true") || strings.EqualFold(query.Get("ssl"), "true")
		if !tls {
			return errors.New("gateway_mongodb_tls_required")
		}
	}
	return nil
}

func RunGatewayMongoPreflight(ctx context.Context, opts GatewayMongoPreflightOptions) (GatewayMongoPreflightResult, error) {
	return runGatewayMongoPreflight(ctx, opts, true)
}

func runGatewayMongoRuntimePreflight(ctx context.Context, opts GatewayMongoPreflightOptions) (GatewayMongoPreflightResult, error) {
	return runGatewayMongoPreflight(ctx, opts, false)
}

func runGatewayMongoPreflight(ctx context.Context, opts GatewayMongoPreflightOptions, requireEmpty bool) (GatewayMongoPreflightResult, error) {
	result := GatewayMongoPreflightResult{Status: "failed"}
	if err := ValidateGatewayMongoPreflightOptions(opts); err != nil {
		result.FailureCategory = err.Error()
		return result, err
	}
	parsed, _ := url.Parse(opts.URI)
	databaseName := strings.Trim(strings.TrimSpace(opts.Database), "/")
	if databaseName == "" {
		databaseName = strings.Trim(parsed.Path, "/")
	}
	result.Database = databaseName
	result.TLS = parsed.Scheme == "mongodb+srv" || strings.EqualFold(parsed.Query().Get("tls"), "true") || strings.EqualFold(parsed.Query().Get("ssl"), "true")
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client, err := mongo.Connect(options.Client().ApplyURI(opts.URI).SetServerSelectionTimeout(timeout))
	if err != nil {
		result.FailureCategory = "gateway_mongodb_connect_failed"
		return result, fmt.Errorf("%s: %w", result.FailureCategory, err)
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(checkCtx, nil); err != nil {
		result.FailureCategory = "gateway_mongodb_ping_failed"
		return result, fmt.Errorf("%s: %w", result.FailureCategory, err)
	}

	var hello bson.M
	if err := client.Database("admin").RunCommand(checkCtx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		result.FailureCategory = "gateway_mongodb_hello_failed"
		return result, fmt.Errorf("%s: %w", result.FailureCategory, err)
	}
	if replicaSet, ok := hello["setName"].(string); ok {
		result.ReplicaSet = replicaSet
	}
	if result.ReplicaSet == "" {
		result.FailureCategory = "gateway_mongodb_replica_set_required"
		return result, errors.New(result.FailureCategory)
	}
	if _, ok := hello["logicalSessionTimeoutMinutes"]; !ok {
		result.FailureCategory = "gateway_mongodb_transactions_unavailable"
		return result, errors.New(result.FailureCategory)
	}
	result.Transactions = true

	collections, err := client.Database(databaseName).ListCollectionNames(checkCtx, bson.D{})
	if err != nil {
		result.FailureCategory = "gateway_mongodb_list_collections_failed"
		return result, fmt.Errorf("%s: %w", result.FailureCategory, err)
	}
	result.CollectionNames = append([]string(nil), collections...)
	result.Collections = len(collections)
	result.Empty = len(collections) == 0
	if requireEmpty && !result.Empty {
		result.FailureCategory = "gateway_mongodb_destination_not_empty"
		return result, errors.New(result.FailureCategory)
	}
	result.Status = "ready"
	return result, nil
}
