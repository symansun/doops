package server

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const gatewayMongoSchemaVersion = 1

const (
	gatewayMongoSchemaCollection = "system_state"
	gatewayMongoSchemaDocumentID = "gateway_schema"
)

// MongoGatewayStore owns the MongoDB connection and transaction boundary for
// the Gateway control plane. It is deliberately not wired into the runtime
// backend selector until every persistence contract has a Mongo
// implementation.
type MongoGatewayStore struct {
	client   *mongo.Client
	database *mongo.Database
	name     string

	dataDir       string
	sanitizedHost string

	tokenUsageMu       sync.Mutex
	tokenUsageLast     map[string]tokenUsageStamp
	tokenUsageInterval time.Duration
	webhookWake        func()
	policyCache        *gatewayGuardPolicyCache
	auditSeq           *auditSeqAllocator
}

type GatewayMongoOpenOptions struct {
	URI      string
	Database string
	Timeout  time.Duration
}

func ValidateGatewayMongoOpenOptions(opts GatewayMongoOpenOptions) error {
	return ValidateGatewayMongoPreflightOptions(GatewayMongoPreflightOptions{
		URI:             opts.URI,
		Database:        opts.Database,
		ConfirmDatabase: opts.Database,
		Timeout:         opts.Timeout,
	})
}

// OpenGatewayMongoStore validates the target before creating any collection or
// index. A non-empty destination is rejected so an accidental database name
// cannot merge with unrelated data.
func OpenGatewayMongoStore(ctx context.Context, opts GatewayMongoOpenOptions) (*MongoGatewayStore, error) {
	if err := ValidateGatewayMongoOpenOptions(opts); err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	databaseName := strings.Trim(strings.TrimSpace(opts.Database), "/")
	preflight, err := runGatewayMongoRuntimePreflight(ctx, GatewayMongoPreflightOptions{
		URI:             opts.URI,
		Database:        databaseName,
		ConfirmDatabase: databaseName,
		Timeout:         timeout,
	})
	if err != nil {
		return nil, fmt.Errorf("gateway_mongodb_preflight_failed: %w", err)
	}
	if !preflight.Empty {
		if err := validateGatewayMongoRuntimeCollections(preflight.CollectionNames); err != nil {
			return nil, err
		}
		client, err := mongo.Connect(options.Client().
			ApplyURI(opts.URI).
			SetRetryWrites(true).
			SetServerSelectionTimeout(timeout))
		if err != nil {
			return nil, fmt.Errorf("gateway_mongodb_connect_failed: %w", err)
		}
		var state struct {
			ID string `bson:"_id"`
		}
		markerCtx, markerCancel := context.WithTimeout(ctx, timeout)
		err = client.Database(databaseName).Collection(gatewayMongoSchemaCollection).
			FindOne(markerCtx, bson.D{{Key: "_id", Value: gatewayMongoSchemaDocumentID}}).Decode(&state)
		markerCancel()
		_ = client.Disconnect(context.Background())
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errors.New("gateway_mongodb_schema_marker_missing")
		}
		if err != nil {
			return nil, fmt.Errorf("gateway_mongodb_schema_marker_read_failed: %w", err)
		}
	}
	if !preflight.Transactions || preflight.ReplicaSet == "" {
		return nil, errors.New("gateway_mongodb_transactions_unavailable")
	}

	client, err := mongo.Connect(options.Client().
		ApplyURI(opts.URI).
		SetRetryWrites(true).
		SetServerSelectionTimeout(timeout))
	if err != nil {
		return nil, fmt.Errorf("gateway_mongodb_connect_failed: %w", err)
	}
	store := &MongoGatewayStore{
		client:      client,
		database:    client.Database(databaseName),
		name:        databaseName,
		policyCache: newGatewayGuardPolicyCache(),
		auditSeq:    newAuditSeqAllocator(),
	}
	if err := store.bootstrap(ctx); err != nil {
		_ = store.Close(context.Background())
		return nil, err
	}
	return store, nil
}

// gatewayMongoAggregateCollections lists the 11 canonical MongoDB collections
// owned by the Gateway control-plane store.
var gatewayMongoAggregateCollections = map[string]struct{}{
	"users": {}, "targets": {}, "credentials": {}, "runs": {}, "observations": {},
	"assets": {}, "skills": {}, "executions": {}, "audit_events": {}, "outbox": {}, "system_state": {},
}

func validateGatewayMongoRuntimeCollections(names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := gatewayMongoAggregateCollections[name]; !ok {
			if name == "run_item_artifacts" {
				continue
			}
			return fmt.Errorf("gateway_mongodb_collection_unknown: %s", name)
		}
		seen[name] = struct{}{}
	}
	for name := range gatewayMongoAggregateCollections {
		if _, ok := seen[name]; !ok {
			return fmt.Errorf("gateway_mongodb_collection_missing: %s", name)
		}
	}
	return nil
}

func (s *MongoGatewayStore) secretGCM() (cipher.AEAD, error) {
	return secretGCM()
}

func (s *MongoGatewayStore) encryptSecretWithAAD(plaintext string, aad []byte) (string, error) {
	return encryptSecretWithAAD(plaintext, aad)
}

func (s *MongoGatewayStore) decryptSecretWithAAD(ciphertext string, aad []byte) (string, error) {
	return decryptSecretWithAAD(ciphertext, aad)
}

func (s *MongoGatewayStore) Collection(name string) *mongo.Collection {
	return s.database.Collection(name)
}

func (s *MongoGatewayStore) DatabaseName() string { return s.name }

func (s *MongoGatewayStore) Close(ctx context.Context) error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Disconnect(ctx)
}

// WithTransaction runs one idempotent unit of work in a replica-set
// transaction. Callers must use the callback context for every operation that
// belongs to the transaction.
func (s *MongoGatewayStore) WithTransaction(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.client == nil {
		return errors.New("gateway_mongodb_store_closed")
	}
	session, err := s.client.StartSession()
	if err != nil {
		return fmt.Errorf("gateway_mongodb_session_failed: %w", err)
	}
	defer session.EndSession(context.Background())
	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if err := fn(txCtx); err != nil {
			return nil, err
		}
		return nil, nil
	})
	if err != nil {
		return fmt.Errorf("gateway_mongodb_transaction_failed: %w", err)
	}
	return nil
}

func (s *MongoGatewayStore) bootstrap(ctx context.Context) error {
	names := make([]string, 0, len(gatewayMongoAggregateCollections))
	for name := range gatewayMongoAggregateCollections {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := s.database.CreateCollection(ctx, name); err != nil {
			var commandErr mongo.CommandError
			if !errors.As(err, &commandErr) || commandErr.Code != 48 {
				return fmt.Errorf("gateway_mongodb_collection_bootstrap_failed: %s: %w", name, err)
			}
		}
		indexes, err := gatewayMongoCollectionIndexes(name)
		if err != nil {
			return err
		}
		if len(indexes) == 0 {
			continue
		}
		if err := createMongoIndexes(ctx, s.Collection(name), name, indexes); err != nil {
			return err
		}
	}
	if err := s.verifySchemaVersion(ctx); err != nil {
		return err
	}
	return migrateMongoCatalogWebsitesToBusinessSystems(ctx, s)
}

func createMongoIndexes(ctx context.Context, coll *mongo.Collection, collection string, indexes []mongo.IndexModel) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
	}
	view := coll.Indexes()
	_, err := view.CreateMany(ctx, indexes)
	if err == nil {
		return nil
	}
	if !mongoIndexSpecConflict(err) {
		return fmt.Errorf("gateway_mongodb_index_bootstrap_failed: %s: %w", collection, err)
	}
	// A previous release may have created the same index name with a stricter key
	// (credential name was global). Drop those names and recreate the current spec.
	for _, model := range indexes {
		indexName := mongoIndexOptionName(model)
		if indexName == "" {
			continue
		}
		if dropErr := view.DropOne(ctx, indexName); dropErr != nil && !mongoIndexMissing(dropErr) {
			return fmt.Errorf("gateway_mongodb_index_bootstrap_failed: %s: drop %s: %w", collection, indexName, dropErr)
		}
	}
	if _, err = view.CreateMany(ctx, indexes); err != nil {
		return fmt.Errorf("gateway_mongodb_index_bootstrap_failed: %s: %w", collection, err)
	}
	return nil
}

func mongoIndexOptionName(model mongo.IndexModel) string {
	if model.Options == nil {
		return ""
	}
	applied := options.IndexOptions{}
	for _, apply := range model.Options.List() {
		if err := apply(&applied); err != nil {
			return ""
		}
	}
	if applied.Name == nil {
		return ""
	}
	return *applied.Name
}

func mongoIndexSpecConflict(err error) bool {
	var commandErr mongo.CommandError
	if errors.As(err, &commandErr) && (commandErr.Code == 85 || commandErr.Code == 86) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "indexoptionsconflict") || strings.Contains(msg, "indexkeyspecsconflict")
}

func mongoIndexMissing(err error) bool {
	var commandErr mongo.CommandError
	if errors.As(err, &commandErr) && (commandErr.Code == 27 || commandErr.Code == 26) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "indexnotfound") || strings.Contains(msg, "ns not found")
}

func (s *MongoGatewayStore) verifySchemaVersion(ctx context.Context) error {
	state := s.Collection(gatewayMongoSchemaCollection)
	var current struct {
		ID      string `bson:"_id"`
		Version int    `bson:"version"`
	}
	err := state.FindOne(ctx, bson.D{{Key: "_id", Value: gatewayMongoSchemaDocumentID}}).Decode(&current)
	if errors.Is(err, mongo.ErrNoDocuments) {
		_, err = state.InsertOne(ctx, bson.D{
			{Key: "_id", Value: gatewayMongoSchemaDocumentID},
			{Key: "version", Value: gatewayMongoSchemaVersion},
			{Key: "updated_at", Value: time.Now().UTC()},
		})
		if mongo.IsDuplicateKeyError(err) {
			return s.verifySchemaVersion(ctx)
		}
		if err != nil {
			return fmt.Errorf("gateway_mongodb_schema_version_write_failed: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("gateway_mongodb_schema_version_read_failed: %w", err)
	}
	if current.Version != gatewayMongoSchemaVersion {
		return fmt.Errorf("gateway_mongodb_schema_version_mismatch: have %d want %d", current.Version, gatewayMongoSchemaVersion)
	}
	return nil
}

func gatewayMongoCollectionIndexes(name string) ([]mongo.IndexModel, error) {
	if _, ok := gatewayMongoAggregateCollections[name]; !ok {
		return nil, fmt.Errorf("gateway_mongodb_collection_unknown: %s", name)
	}
	models := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "updated_at", Value: -1}},
			Options: options.Index().SetName("kind_target_updated"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}, {Key: "updated_at", Value: -1}},
			Options: options.Index().SetName("status_updated"),
		},
	}
	switch name {
	case "users":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "user.id", Value: 1}},
				Options: options.Index().SetName("user_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "user"}, {Key: "user.id", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "user.name", Value: 1}},
				Options: options.Index().SetName("user_name_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "user"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "token.id", Value: 1}},
				Options: options.Index().SetName("token_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "token"}}),
			},
		)
	case "targets":
		models = append(models,
			mongo.IndexModel{
				Keys: bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}},
				Options: options.Index().SetName("target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{
					{Key: "kind", Value: "agent_instance"},
					{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "provisioning", "waiting_for_agent", "verifying", "ready", "degraded", "deleting"}}}},
				}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "instance.id", Value: 1}},
				Options: options.Index().SetName("agent_instance_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_instance"}, {Key: "instance.id", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "instance.request_id", Value: 1}},
				Options: options.Index().SetName("agent_instance_request_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_instance"}, {Key: "instance.request_id", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "assignment.instance_id", Value: 1}, {Key: "assignment.user_id", Value: 1}},
				Options: options.Index().SetName("agent_assignment_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_instance_assignment"}, {Key: "assignment.instance_id", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}},
				Options: options.Index().SetName("agent_status_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_status"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "enrollment.id", Value: 1}},
				Options: options.Index().SetName("agent_enrollment_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_enrollment"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "enrollment.id", Value: 1}},
				Options: options.Index().SetName("edge_enrollment_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "edge_enrollment"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "grant.id", Value: 1}},
				Options: options.Index().SetName("grant_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "grant"}, {Key: "grant.id", Value: bson.D{{Key: "$gt", Value: int64(0)}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "grant.user_id", Value: 1}, {Key: "grant.cluster", Value: 1}, {Key: "grant.instance", Value: 1}},
				Options: options.Index().SetName("grant_user_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "grant"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "route.id", Value: 1}},
				Options: options.Index().SetName("proxy_route_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "proxy_route"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "route.host", Value: 1}},
				Options: options.Index().SetName("proxy_route_host_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "proxy_route"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "edge_route.hostname", Value: 1}},
				Options: options.Index().SetName("edge_route_hostname_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "edge_route"}, {Key: "edge_route.hostname", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}},
				Options: options.Index().SetName("edge_agent_status_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "edge_agent_status"}}),
			},
		)
	case "assets":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}},
				Options: options.Index().SetName("agent_resource_state_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_resource_state"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "registry.id", Value: 1}},
				Options: options.Index().SetName("image_registry_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_image_registry"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "registry.identity_key", Value: 1}},
				Options: options.Index().SetName("image_registry_identity_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_image_registry"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "repo.id", Value: 1}},
				Options: options.Index().SetName("image_repo_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_image_repository"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "repo.identity_key", Value: 1}},
				Options: options.Index().SetName("image_repo_identity_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_image_repository"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "catalog.id", Value: 1}},
				Options: options.Index().SetName("catalog_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_resource_catalog"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "catalog.kind", Value: 1}, {Key: "catalog.cluster", Value: 1}, {Key: "catalog.instance", Value: 1}, {Key: "catalog.identity_key", Value: 1}},
				Options: options.Index().SetName("catalog_identity_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_resource_catalog"}, {Key: "catalog.cluster", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "catalog.kind", Value: 1}, {Key: "catalog.created_by", Value: 1}, {Key: "catalog.identity_key", Value: 1}},
				Options: options.Index().SetName("catalog_pending_identity_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_resource_catalog"}, {Key: "catalog.cluster", Value: ""}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "machine.asset_id", Value: 1}},
				Options: options.Index().SetName("inventory_machine_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_machine"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "asset.cluster", Value: 1}, {Key: "asset.instance", Value: 1}, {Key: "asset.kind", Value: 1}, {Key: "asset.asset_id", Value: 1}},
				Options: options.Index().SetName("inventory_agent_asset_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_agent_asset"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "attempt.batch_id", Value: 1}, {Key: "attempt.attempt_id", Value: 1}},
				Options: options.Index().SetName("inventory_import_attempt_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_import_attempt"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}},
				Options: options.Index().SetName("cluster_inventory_source_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "cluster_inventory_source"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "namespace.name", Value: 1}},
				Options: options.Index().SetName("cluster_inventory_namespace_target_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "cluster_inventory_namespace"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "profile.asset_id", Value: 1}},
				Options: options.Index().SetName("cluster_profile_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_cluster_profile"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "system.asset_id", Value: 1}},
				Options: options.Index().SetName("business_system_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_business_system"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "link.node_name", Value: 1}},
				Options: options.Index().SetName("node_link_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_node_link"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "snapshot.namespace", Value: 1}},
				Options: options.Index().SetName("asset_runtime_snapshot_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_runtime_snapshot"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "binding.namespace", Value: 1}, {Key: "binding.workload", Value: 1}},
				Options: options.Index().SetName("asset_workload_binding_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_workload_binding"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "baseline.id", Value: 1}},
				Options: options.Index().SetName("asset_coverage_baseline_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_coverage_baseline"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "register.kind", Value: 1}, {Key: "register.scope_id", Value: 1}, {Key: "register.entry_key", Value: 1}},
				Options: options.Index().SetName("asset_coverage_register_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_coverage_register"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "version.cluster_id", Value: 1}, {Key: "version.id", Value: 1}},
				Options: options.Index().SetName("asset_coverage_cluster_version_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_coverage_cluster_version"}}),
			},
		)
	case "credentials":
		models = append(models,
			mongo.IndexModel{
				// MySQL credentials.UNIQUE(scope, owner_id, name). Name is not global:
				// two owners, or revoked and active rows, may share a credential name.
				Keys: bson.D{
					{Key: "credential.scope", Value: 1},
					{Key: "credential.owner_id", Value: 1},
					{Key: "credential.name", Value: 1},
				},
				Options: options.Index().SetName("credential_name_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "credential.id", Value: 1}},
				Options: options.Index().SetName("credential_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "version.id", Value: 1}},
				Options: options.Index().SetName("credential_version_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_version"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "version.credential_id", Value: 1}},
				Options: options.Index().SetName("credential_version_active_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_version"}, {Key: "version.state", Value: string(CredentialVersionActive)}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "grant.id", Value: 1}},
				Options: options.Index().SetName("credential_grant_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_grant"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "bundle.id", Value: 1}},
				Options: options.Index().SetName("credential_bundle_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_bundle"}}),
			},
			mongo.IndexModel{
				// MySQL credential_bundles.UNIQUE(owner_id, name).
				Keys: bson.D{
					{Key: "bundle.owner_id", Value: 1},
					{Key: "bundle.name", Value: 1},
				},
				Options: options.Index().SetName("credential_bundle_name_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_bundle"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "materialization.id", Value: 1}},
				Options: options.Index().SetName("credential_materialization_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_materialization"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "verification.version_id", Value: 1},
					{Key: "verification.grant_id", Value: 1},
					{Key: "verification.use", Value: 1},
					{Key: "verification.context_key", Value: 1},
				},
				Options: options.Index().SetName("credential_verification_key_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_verification"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "materialization.version_id", Value: 1},
					{Key: "materialization.grant_id", Value: 1},
					{Key: "materialization.use", Value: 1},
					{Key: "materialization.context_key", Value: 1},
				},
				Options: options.Index().SetName("credential_materialization_key_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "credential_materialization"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "binding.asset_id", Value: 1}},
				Options: options.Index().SetName("inventory_machine_credential_asset_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inventory_machine_credential"}}),
			},
		)
	case "runs":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "schedule.id", Value: 1}, {Key: "run.id", Value: 1}},
				Options: options.Index().SetName("schedule_run_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "run"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "schedule.id", Value: 1}},
				Options: options.Index().SetName("monitor_schedule_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_schedule"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "run.id", Value: 1}},
				Options: options.Index().SetName("monitor_run_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_run"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "item.run_id", Value: 1}, {Key: "item.seq", Value: 1}},
				Options: options.Index().SetName("monitor_run_item_run_seq").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_run_item"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "item.cluster", Value: 1},
					{Key: "item.instance", Value: 1},
					{Key: "item.strategy", Value: 1},
					{Key: "item.id", Value: -1},
				},
				Options: options.Index().SetName("monitor_run_item_series_id").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_run_item"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "run.started_at_ms", Value: -1}},
				Options: options.Index().SetName("monitor_run_started_desc").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_run"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "snap.collected_at_ms", Value: -1},
					{Key: "snap.seq", Value: -1},
				},
				Options: options.Index().SetName("monitor_snapshot_time").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "snap.cluster", Value: 1},
					{Key: "snap.instance", Value: 1},
					{Key: "snap.asset_kind", Value: 1},
					{Key: "snap.asset_id", Value: 1},
					{Key: "snap.collected_at_ms", Value: -1},
				},
				Options: options.Index().SetName("monitor_snapshot_target_time").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "monitor_resource_snapshot"}}),
			},
		)
	case "skills":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "skill.slug", Value: 1}},
				Options: options.Index().SetName("skill_slug_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_skill"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "mcp.slug", Value: 1}},
				Options: options.Index().SetName("mcp_slug_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_mcp_server"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "policy.skill_slug", Value: 1}},
				Options: options.Index().SetName("skill_policy_slug_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_skill_policy"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "binding.skill_slug", Value: 1},
					{Key: "binding.cluster", Value: 1},
					{Key: "binding.instance", Value: 1},
				},
				Options: options.Index().SetName("skill_binding_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_skill_target_binding"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "config.id", Value: 1}},
				Options: options.Index().SetName("plugin_config_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_plugin_config"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "override.plugin_id", Value: 1}},
				Options: options.Index().SetName("plugin_override_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_plugin_override"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "policy.id", Value: 1}},
				Options: options.Index().SetName("platform_model_policy_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_model_policy"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "policy.cluster", Value: 1},
					{Key: "policy.instance", Value: 1},
				},
				Options: options.Index().SetName("target_model_policy_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "target_model_policy"}}),
			},
		)
	case "observations":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "metric.key", Value: 1}, {Key: "observed_at", Value: -1}},
				Options: options.Index().SetName("target_metric_time"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "sample.at_ms", Value: 1}},
				Options: options.Index().SetName("platform_load_sample_at_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "platform_load_sample"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "metric.skill", Value: 1}, {Key: "metric.key", Value: 1}, {Key: "observed_at_ms", Value: -1}},
				Options: options.Index().SetName("inspection_metric_skill_key_time").SetPartialFilterExpression(bson.D{{Key: "kind", Value: "inspection_metric_point"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "target.cluster", Value: 1}, {Key: "target.instance", Value: 1}, {Key: "obs.kind", Value: 1}, {Key: "obs.key", Value: 1}},
				Options: options.Index().SetName("agent_observation_key_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_observation"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{
					{Key: "series.cluster", Value: 1},
					{Key: "series.instance", Value: 1},
					{Key: "series.type", Value: 1},
					{Key: "series.asset_id", Value: 1},
					{Key: "series.namespace", Value: 1},
					{Key: "series.origin", Value: 1},
					{Key: "series.metric", Value: 1},
					{Key: "series.device_id", Value: 1},
				},
				Options: options.Index().SetName("asset_monitor_series_key_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_monitor_series"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "series.id", Value: 1}},
				Options: options.Index().SetName("asset_monitor_series_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_monitor_series"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "sample.series_id", Value: 1}, {Key: "sample.at_ms", Value: 1}},
				Options: options.Index().SetName("asset_monitor_sample_series_time_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_monitor_sample"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "rule.series_id", Value: 1}},
				Options: options.Index().SetName("asset_monitor_rule_series_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_monitor_rule"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "alert.series_id", Value: 1}, {Key: "alert.opened_ms", Value: 1}},
				Options: options.Index().SetName("asset_monitor_alert_series_opened_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "asset_monitor_alert"}}),
			},
			mongo.IndexModel{
				Keys: bson.D{{Key: "alert.series_id", Value: 1}},
				Options: options.Index().SetName("asset_monitor_alert_one_open").SetUnique(true).SetPartialFilterExpression(bson.D{
					{Key: "kind", Value: "asset_monitor_alert"},
					{Key: "alert.state", Value: "open"},
				}),
			},
		)
	case "executions":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "execution.id", Value: 1}},
				Options: options.Index().SetName("execution_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "execution_record"}, {Key: "execution.id", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "detached.audit_id", Value: 1}},
				Options: options.Index().SetName("detached_task_audit_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "detached_task"}, {Key: "detached.audit_id", Value: bson.D{{Key: "$gt", Value: int64(0)}}}}),
			},
		)
	case "audit_events":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "audit.id", Value: 1}},
				Options: options.Index().SetName("audit_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "audit_event"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "audit.started_at_ms", Value: -1}},
				Options: options.Index().SetName("audit_started_ms_idx"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "audit.client_ip", Value: 1}, {Key: "audit.id", Value: -1}},
				Options: options.Index().SetName("audit_client_ip_id_desc"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "audit.user_id", Value: 1}, {Key: "audit.id", Value: -1}},
				Options: options.Index().SetName("audit_user_id_desc"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "audit.action", Value: 1}, {Key: "audit.id", Value: -1}},
				Options: options.Index().SetName("audit_action_id_desc"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "audit.correlation_id", Value: 1}, {Key: "audit.id", Value: -1}},
				Options: options.Index().SetName("audit_correlation_id_desc"),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "manifest.audit_id", Value: 1}},
				Options: options.Index().SetName("agent_resource_audit_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "agent_resource_audit"}, {Key: "manifest.audit_id", Value: bson.D{{Key: "$gt", Value: int64(0)}}}}),
			},
		)
	case "outbox":
		models = append(models,
			mongo.IndexModel{
				Keys:    bson.D{{Key: "event.idempotency_key", Value: 1}},
				Options: options.Index().SetName("event_idempotency_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "event"}, {Key: "event.idempotency_key", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "event.id", Value: 1}},
				Options: options.Index().SetName("event_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "event"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "endpoint.id", Value: 1}},
				Options: options.Index().SetName("endpoint_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "endpoint"}}),
			},
			mongo.IndexModel{
				Keys:    bson.D{{Key: "delivery.id", Value: 1}},
				Options: options.Index().SetName("delivery_id_unique").SetUnique(true).SetPartialFilterExpression(bson.D{{Key: "kind", Value: "delivery"}}),
			},
		)
	case "system_state":
		models = []mongo.IndexModel{
			{
				Keys:    bson.D{{Key: "kind", Value: 1}, {Key: "updated_at", Value: -1}},
				Options: options.Index().SetName("kind_updated"),
			},
		}
	}
	return models, nil
}

// AgentEnrollment is the stored record for one agent registration credential.
// Plaintext is never stored.
type AgentEnrollment struct {
	ID        string    `json:"id"`
	Cluster   string    `json:"cluster"`
	Instance  string    `json:"instance"`
	Prefix    string    `json:"prefix"`
	Revoked   bool      `json:"revoked"`
	Enforced  bool      `json:"enforced"`
	CreatedAt time.Time `json:"created_at"`
}

// CreatedAgentEnrollment is returned once, when the credential is issued.
type CreatedAgentEnrollment struct {
	ID        string `json:"id"`
	Prefix    string `json:"prefix"`
	Plaintext string `json:"-"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
}

func agentEnrollmentIDFromPlaintext(token string) string {
	parts := strings.Split(strings.TrimSpace(token), "_")
	if len(parts) != 5 || parts[0] != "dga" || parts[1] != "aen" || parts[2] != "aen" || parts[3] == "" || parts[4] == "" {
		return ""
	}
	return "aen_" + parts[3]
}

type tokenUsageStamp struct {
	at time.Time
	ip string
}

// gatewayStoreBackend reads DOOPS_GATEWAY_STORE. DoOps Gateway uses MongoDB
// exclusively as its control-plane storage engine; empty or "mongodb" selects
// mongodb, and any other value (including retired "sqlite" or "mysql") fails
// closed at startup rather than falling back silently.
func gatewayStoreBackend() (string, error) {
	switch backend := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_STORE")); backend {
	case "", "mongodb":
		return "mongodb", nil
	default:
		return "", fmt.Errorf("gateway_store_invalid: DOOPS_GATEWAY_STORE=%q is not a supported backend (allowed: mongodb)", backend)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
