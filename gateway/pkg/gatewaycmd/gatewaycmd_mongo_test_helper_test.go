package gatewaycmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/user/doops/gateway/internal/server"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const gatewayCmdMongoTestURIEnv = "DOOPS_GATEWAY_MONGODB_TEST_URI"

var (
	gatewayCmdMongoClientOnce sync.Once
	gatewayCmdMongoClient     *mongo.Client
	gatewayCmdMongoClientErr  error
	gatewayCmdMongoDBCounter  atomic.Int64
)

type gatewayCmdMongoEnv struct {
	URI      string
	Database string
	DataDir  string
}

func gatewayCmdMongoTestURI(t testing.TB) string {
	t.Helper()
	uri := strings.TrimSpace(os.Getenv(gatewayCmdMongoTestURIEnv))
	if uri == "" {
		t.Fatalf("%s is not set; start the disposable TLS replica set with: eval \"$(bash backend/scripts/start-test-mongodb-rs.sh start)\"", gatewayCmdMongoTestURIEnv)
	}
	return uri
}

func sharedGatewayCmdMongoClient(t testing.TB) *mongo.Client {
	t.Helper()
	uri := gatewayCmdMongoTestURI(t)
	gatewayCmdMongoClientOnce.Do(func() {
		client, err := mongo.Connect(options.Client().
			ApplyURI(uri).
			SetRetryWrites(true).
			SetMaxPoolSize(32).
			SetServerSelectionTimeout(15 * time.Second))
		if err != nil {
			gatewayCmdMongoClientErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.Ping(ctx, nil); err != nil {
			_ = client.Disconnect(context.Background())
			gatewayCmdMongoClientErr = err
			return
		}
		gatewayCmdMongoClient = client
	})
	if gatewayCmdMongoClientErr != nil {
		t.Fatalf("connect shared gatewaycmd test MongoDB: %v", gatewayCmdMongoClientErr)
	}
	return gatewayCmdMongoClient
}

func randomGatewayCmdHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return hex.EncodeToString(buf)
}

func newGatewayCmdMongoEnv(t testing.TB) gatewayCmdMongoEnv {
	t.Helper()
	uri := gatewayCmdMongoTestURI(t)
	client := sharedGatewayCmdMongoClient(t)
	dbName := fmt.Sprintf("doops_gwcmd_%d_%s", gatewayCmdMongoDBCounter.Add(1), randomGatewayCmdHex(4))
	dataDir := t.TempDir()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = client.Database(dbName).Drop(ctx)
	})
	return gatewayCmdMongoEnv{
		URI:      uri,
		Database: dbName,
		DataDir:  dataDir,
	}
}

func (e gatewayCmdMongoEnv) applyToTestEnv(t testing.TB) {
	t.Helper()
	t.Setenv("DOOPS_GATEWAY_STORE", "mongodb")
	t.Setenv(server.GatewayMongoURIEnv, e.URI)
	t.Setenv(server.GatewayMongoDatabaseEnv, e.Database)
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", e.DataDir)
}

func (e gatewayCmdMongoEnv) envSlice(base []string, extra ...string) []string {
	out := make([]string, 0, len(base)+len(extra)+4)
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "DOOPS_GATEWAY_STORE", server.GatewayMongoURIEnv, server.GatewayMongoDatabaseEnv, "DOOPS_GATEWAY_DATA_DIR":
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		"DOOPS_GATEWAY_STORE=mongodb",
		server.GatewayMongoURIEnv+"="+e.URI,
		server.GatewayMongoDatabaseEnv+"="+e.Database,
		"DOOPS_GATEWAY_DATA_DIR="+e.DataDir,
	)
	out = append(out, extra...)
	return out
}

func (e gatewayCmdMongoEnv) database(t testing.TB) *mongo.Database {
	t.Helper()
	return sharedGatewayCmdMongoClient(t).Database(e.Database)
}

func (e gatewayCmdMongoEnv) openStore(t testing.TB) *server.MongoGatewayStore {
	t.Helper()
	e.applyToTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rt, err := server.OpenGatewayRuntimeStore(ctx, "")
	if err != nil {
		t.Fatalf("OpenGatewayRuntimeStore(mongodb %s): %v", e.Database, err)
	}
	ms, ok := rt.(*server.MongoGatewayStore)
	if !ok {
		_ = rt.CloseStore()
		t.Fatalf("OpenGatewayRuntimeStore returned %T, want *server.MongoGatewayStore", rt)
	}
	t.Cleanup(func() { _ = ms.CloseStore() })
	return ms
}

func (e gatewayCmdMongoEnv) assertDatabaseEmpty(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	names, err := e.database(t).ListCollectionNames(ctx, bson.D{})
	if err != nil {
		t.Fatalf("list collections for %s: %v", e.Database, err)
	}
	if len(names) != 0 {
		t.Fatalf("database %s was opened or bootstrapped unexpectedly (collections=%v)", e.Database, names)
	}
}
