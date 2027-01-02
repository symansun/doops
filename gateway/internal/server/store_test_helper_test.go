package server

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	sharedTestMongoClientOnce sync.Once
	sharedTestMongoClient     *mongo.Client
	sharedTestMongoClientErr  error
	closedTestMongoClientOnce sync.Once
	closedTestMongoClient     *mongo.Client
	sharedTestMongoDBMu       sync.Mutex
	sharedTestMongoDBFree     []string
	sharedTestMongoDBCounter  atomic.Int64
)

func disconnectedTestMongoClient() *mongo.Client {
	closedTestMongoClientOnce.Do(func() {
		client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1"))
		if err == nil {
			_ = client.Disconnect(context.Background())
			closedTestMongoClient = client
		}
	})
	return closedTestMongoClient
}

func popPooledTestMongoDB() (string, bool) {
	sharedTestMongoDBMu.Lock()
	defer sharedTestMongoDBMu.Unlock()
	if len(sharedTestMongoDBFree) == 0 {
		return "", false
	}
	n := len(sharedTestMongoDBFree) - 1
	name := sharedTestMongoDBFree[n]
	sharedTestMongoDBFree = sharedTestMongoDBFree[:n]
	return name, true
}

func pushPooledTestMongoDB(name string) {
	sharedTestMongoDBMu.Lock()
	sharedTestMongoDBFree = append(sharedTestMongoDBFree, name)
	sharedTestMongoDBMu.Unlock()
}

func sharedGatewayMongoTestClient(t testing.TB) *mongo.Client {
	t.Helper()
	uri := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	if uri == "" {
		t.Fatalf("DOOPS_GATEWAY_MONGODB_TEST_URI is not set; start the disposable TLS replica set with: eval \"$(bash backend/scripts/start-test-mongodb-rs.sh start)\"")
	}
	sharedTestMongoClientOnce.Do(func() {
		client, err := mongo.Connect(options.Client().
			ApplyURI(uri).
			SetRetryWrites(true).
			SetMaxPoolSize(64).
			SetServerSelectionTimeout(15 * time.Second))
		if err != nil {
			sharedTestMongoClientErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.Ping(ctx, nil); err != nil {
			_ = client.Disconnect(context.Background())
			sharedTestMongoClientErr = err
			return
		}
		sharedTestMongoClient = client
	})
	if sharedTestMongoClientErr != nil {
		t.Fatalf("connect shared test MongoDB: %v", sharedTestMongoClientErr)
	}
	return sharedTestMongoClient
}

func resetPooledTestMongoDB(ctx context.Context, db *mongo.Database) error {
	for name := range gatewayMongoAggregateCollections {
		var filter bson.D
		if name == gatewayMongoSchemaCollection {
			filter = bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: gatewayMongoSchemaDocumentID}}}}
		} else {
			filter = bson.D{}
		}
		if _, err := db.Collection(name).DeleteMany(ctx, filter); err != nil {
			return err
		}
	}
	_, _ = db.Collection("run_item_artifacts").DeleteMany(ctx, bson.D{})
	return nil
}

// testMongoStore wraps *MongoGatewayStore with test-only convenience helpers so
// migrated tests do not require adding methods to production *MongoGatewayStore.
type testMongoStore struct {
	*MongoGatewayStore
	dbName string
}

// openTestGatewayStore acquires an isolated, pre-bootstrapped MongoDB database
// from a process-wide pool and resets it automatically on test cleanup.
func openTestGatewayStore(t testing.TB) *testMongoStore {
	t.Helper()
	return openTestGatewayStoreWithOptions(t, testMongoStoreOptions{
		dataDir:      t.TempDir(),
		seedBuiltins: true,
	})
}

type testMongoStoreOptions struct {
	dataDir      string
	seedBuiltins bool
	dedicatedDB  string
}

func openTestGatewayStoreWithDataDir(t testing.TB, dataDir string) *testMongoStore {
	t.Helper()
	return openTestGatewayStoreWithOptions(t, testMongoStoreOptions{
		dataDir:      dataDir,
		seedBuiltins: true,
	})
}

func openTestGatewayStoreUnseeded(t testing.TB) *testMongoStore {
	t.Helper()
	return openTestGatewayStoreWithOptions(t, testMongoStoreOptions{
		dataDir:      t.TempDir(),
		seedBuiltins: false,
	})
}

func openTestGatewayStoreDedicated(t testing.TB, dbName, dataDir string, seedBuiltins bool) *testMongoStore {
	t.Helper()
	if dbName == "" {
		dbName = fmt.Sprintf("doops_test_ded_%d_%s", sharedTestMongoDBCounter.Add(1), agentserver.RandomHex(4))
	}
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	return openTestGatewayStoreWithOptions(t, testMongoStoreOptions{
		dataDir:      dataDir,
		seedBuiltins: seedBuiltins,
		dedicatedDB:  dbName,
	})
}

// reopenTestGatewayStore opens a fresh *MongoGatewayStore handle against the
// exact same database and dataDir as prev without resetting data, for testing
// persistence and recovery across Gateway restarts.
func reopenTestGatewayStore(t testing.TB, prev *testMongoStore, seedBuiltins bool) *testMongoStore {
	t.Helper()
	client := sharedGatewayMongoTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ms := &MongoGatewayStore{
		client:   client,
		database: client.Database(prev.dbName),
		name:     prev.dbName,
		dataDir:  prev.dataDir,
	}
	if err := ms.bootstrap(ctx); err != nil {
		t.Fatalf("reopen test MongoDB %s: %v", prev.dbName, err)
	}
	if seedBuiltins {
		if err := seedMongoBuiltinSystemSkills(ctx, ms); err != nil {
			t.Fatalf("seed builtin skills on reopen: %v", err)
		}
		if err := seedMongoBuiltinSystemMCPServers(ctx, ms); err != nil {
			t.Fatalf("seed builtin MCP servers on reopen: %v", err)
		}
	}
	return &testMongoStore{MongoGatewayStore: ms, dbName: prev.dbName}
}

func openTestGatewayStoreWithOptions(t testing.TB, opts testMongoStoreOptions) *testMongoStore {
	t.Helper()
	client := sharedGatewayMongoTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var dbName string
	pooled := false
	freshBootstrap := false
	if opts.dedicatedDB != "" {
		dbName = opts.dedicatedDB
	} else if recycled, ok := popPooledTestMongoDB(); ok {
		dbName = recycled
		pooled = true
	} else {
		dbName = fmt.Sprintf("doops_test_p%d_%s", sharedTestMongoDBCounter.Add(1), agentserver.RandomHex(3))
		pooled = true
		freshBootstrap = true
		bootStore := &MongoGatewayStore{
			client:   client,
			database: client.Database(dbName),
			name:     dbName,
		}
		if err := bootStore.bootstrap(ctx); err != nil {
			t.Fatalf("bootstrap pooled test MongoDB %s: %v", dbName, err)
		}
	}

	ms := &MongoGatewayStore{
		client:      client,
		database:    client.Database(dbName),
		name:        dbName,
		dataDir:     opts.dataDir,
		policyCache: newGatewayGuardPolicyCache(),
	}
	t.Cleanup(dispatcher.ClearSyncedPolicy)
	if !pooled {
		if err := ms.bootstrap(ctx); err != nil {
			t.Fatalf("bootstrap dedicated test MongoDB %s: %v", dbName, err)
		}
	} else if !freshBootstrap {
		// Recycled DBs are already cleaned in t.Cleanup before returning to the
		// free list, so no duplicate DeleteMany sweep is needed here.
	}

	if opts.seedBuiltins {
		if err := seedMongoBuiltinSystemSkills(ctx, ms); err != nil {
			t.Fatalf("seed builtin skills in test MongoDB: %v", err)
		}
		if err := seedMongoBuiltinSystemMCPServers(ctx, ms); err != nil {
			t.Fatalf("seed builtin MCP servers in test MongoDB: %v", err)
		}
	}

	if pooled {
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanCancel()
			if err := resetPooledTestMongoDB(cleanCtx, client.Database(dbName)); err == nil {
				pushPooledTestMongoDB(dbName)
			} else {
				_ = client.Database(dbName).Drop(cleanCtx)
			}
		})
	} else {
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanCancel()
			_ = client.Database(dbName).Drop(cleanCtx)
		})
	}

	return &testMongoStore{MongoGatewayStore: ms, dbName: dbName}
}

// Close detaches this test handle onto a real disconnected *mongo.Client so
// closed-store tests observe ErrClientDisconnected (matching production Close)
// without disconnecting the shared *mongo.Client or causing nil-database panics
// if an async teardown goroutine is still draining.
func (s *testMongoStore) Close() error {
	if s != nil && s.MongoGatewayStore != nil {
		if closedClient := disconnectedTestMongoClient(); closedClient != nil {
			s.MongoGatewayStore.client = closedClient
			s.MongoGatewayStore.database = closedClient.Database(s.dbName)
		} else {
			s.MongoGatewayStore.database = nil
		}
	}
	return nil
}
func (s *testMongoStore) CloseStore() error { return s.Close() }
func (s *testMongoStore) unwrapMongoGatewayStore() *MongoGatewayStore {
	if s == nil {
		return nil
	}
	return s.MongoGatewayStore
}

func (s *testMongoStore) CreateUser(name string) (GatewayUser, error) {
	return s.MongoGatewayStore.CreateUserWithPassword(CreateUserRequest{Name: name})
}

func (s *testMongoStore) SetUserDisabled(userID string, disabled bool) error {
	return s.MongoGatewayStore.SetUserDisabledByAdmin("test-admin", userID, disabled)
}

func (s *testMongoStore) ListAudit(limit int) ([]AuditEvent, error) {
	return s.MongoGatewayStore.ListAuditFiltered(AuditFilter{Limit: limit})
}

func (s *testMongoStore) DeleteAuditBefore(before time.Time) (int64, error) {
	return PurgeLocalAuditStore(s.MongoGatewayStore, before)
}

func (s *testMongoStore) PurgeLocalAuditBefore(before time.Time) (int64, error) {
	return PurgeLocalAuditStore(s.MongoGatewayStore, before)
}

func (s *testMongoStore) ReclaimTables(ctx context.Context, tables ...string) error {
	return ReclaimStoreTables(ctx, s.MongoGatewayStore, tables...)
}

func (s *testMongoStore) PreviewSecretRotation(ctx context.Context) (SecretRotationPreview, error) {
	return PreviewStoreSecretRotation(ctx, s.MongoGatewayStore)
}

func (s *testMongoStore) RotateSecretKey(ctx context.Context, opts SecretRotationOptions) (SecretRotationReport, error) {
	return RotateStoreSecretKey(ctx, s.MongoGatewayStore, opts)
}

func (s *testMongoStore) CreateCredential(req CredentialCreateRequest) (CredentialResource, error) {
	return s.MongoGatewayStore.CreateCredentialAudited(req, 0)
}

func (s *testMongoStore) CreateCredentialBundle(req CredentialBundleCreateRequest) (CredentialBundle, error) {
	return s.MongoGatewayStore.CreateCredentialBundleAudited(req, 0)
}

func (s *testMongoStore) CreateCredentialGrant(req CredentialGrantCreateRequest) (CredentialGrant, error) {
	return s.MongoGatewayStore.CreateCredentialGrantAudited(req, 0)
}

func (s *testMongoStore) PutCredentialVersion(req CredentialVersionPutRequest) (CredentialVersion, error) {
	return s.MongoGatewayStore.PutCredentialVersionAudited(req, 0)
}

func (s *testMongoStore) PromoteCredentialVersion(credentialID, versionID, actorID string) error {
	return s.MongoGatewayStore.PromoteCredentialVersionAudited(credentialID, versionID, actorID, 0)
}

func (s *testMongoStore) RevokeCredential(credentialID, actorID string) error {
	res, err := s.MongoGatewayStore.BeginCredentialRevocation(credentialID, actorID)
	if err != nil {
		return err
	}
	if res.State == CredentialStateRevoked {
		return nil
	}
	return s.MongoGatewayStore.FinalizeCredentialRevocationAudited(credentialID, 0)
}

func (s *testMongoStore) FinalizeCredentialRevocation(credentialID string) error {
	return s.MongoGatewayStore.FinalizeCredentialRevocationAudited(credentialID, 0)
}

func (s *testMongoStore) RevokeCredentialGrant(credentialID, grantID, actorID string) (CredentialGrant, error) {
	grant, err := s.MongoGatewayStore.BeginCredentialGrantRevocation(credentialID, grantID, actorID)
	if err != nil {
		return CredentialGrant{}, err
	}
	if grant.State == CredentialStateRevoked {
		return grant, nil
	}
	return s.MongoGatewayStore.FinalizeCredentialGrantRevocation(credentialID, grantID, 0)
}

func (s *testMongoStore) CreateEdgeRoute(req CreateEdgeRouteRequest) (agentserver.EdgeRoute, error) {
	return CreateMongoEdgeRoute(s.MongoGatewayStore, req)
}

func (s *testMongoStore) UpdateEdgeRoute(id int64, req UpdateEdgeRouteRequest) (agentserver.EdgeRoute, error) {
	return UpdateMongoEdgeRoute(s.MongoGatewayStore, id, req)
}

func (s *testMongoStore) DeleteEdgeRoute(id int64) error {
	return DeleteMongoEdgeRoute(s.MongoGatewayStore, id)
}

func (s *testMongoStore) ListEdgeRoutes() ([]agentserver.EdgeRoute, error) {
	return ListMongoEdgeRoutes(s.MongoGatewayStore)
}

func (s *testMongoStore) CreateEdgeEnrollment(cluster, instance string) (CreatedEdgeEnrollment, error) {
	return CreateMongoEdgeEnrollment(s.MongoGatewayStore, cluster, instance)
}

func (s *testMongoStore) RevokeEdgeEnrollment(id string) error {
	return RevokeMongoEdgeEnrollment(s.MongoGatewayStore, id)
}

func (s *testMongoStore) ListEdgeEnrollments() ([]EdgeEnrollment, error) {
	return ListMongoEdgeEnrollments(s.MongoGatewayStore)
}

func (s *testMongoStore) UpdateAgentInstanceStatus(ctx context.Context, id, status, reason string) error {
	return UpdateMongoAgentInstanceStatus(ctx, s.MongoGatewayStore, id, status, reason)
}

func (s *testMongoStore) SeedBuiltinSystemSkills(ctx context.Context) error {
	return seedMongoBuiltinSystemSkills(ctx, s.MongoGatewayStore)
}

func (s *testMongoStore) SeedBuiltinSystemMCPServers(ctx context.Context) error {
	return seedMongoBuiltinSystemMCPServers(ctx, s.MongoGatewayStore)
}

func (s *testMongoStore) skillStorageRoot() string {
	return mongoSkillStorageRoot(s.dataDir)
}

func TestOpenTestGatewayStorePoolPerformance(t *testing.T) {
	for i := 0; i < 3; i++ {
		st := openTestGatewayStore(t)
		u, err := st.CreateUser(fmt.Sprintf("pool-user-%d", i))
		if err != nil || u.ID == "" {
			t.Fatalf("CreateUser(%d) = (%+v, %v)", i, u, err)
		}
	}
}
