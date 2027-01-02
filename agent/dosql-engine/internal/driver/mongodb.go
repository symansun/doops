package driver

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/user/doops/dosql-engine/internal/cred"
	"github.com/user/doops/dosql-engine/internal/policy"
)

type mongoEngine struct {
	client *mongo.Client
	dbName string
}

func openMongo(ctx context.Context, target *cred.Target, effectiveDB string, timeout time.Duration) (Engine, error) {
	uri := strings.TrimSpace(target.RawURI)
	if uri == "" || !strings.HasPrefix(strings.ToLower(uri), "mongodb") {
		u := &url.URL{
			Scheme: "mongodb",
			Host:   fmt.Sprintf("%s:%d", target.Host, target.Port),
			Path:   "/" + effectiveDB,
		}
		if target.User != "" {
			if target.Password != "" {
				u.User = url.UserPassword(target.User, target.Password)
			} else {
				u.User = url.User(target.User)
			}
		}
		q := url.Values{}
		if target.AuthSource != "" {
			q.Set("authSource", target.AuthSource)
		}
		u.RawQuery = q.Encode()
		uri = u.String()
	}

	opts := options.Client().
		ApplyURI(uri).
		SetConnectTimeout(minDuration(timeout, 15*time.Second)).
		SetServerSelectionTimeout(minDuration(timeout, 15*time.Second))

	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, err
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, err
	}
	dbName := effectiveDB
	if dbName == "" {
		dbName = "admin"
	}
	return &mongoEngine{client: client, dbName: dbName}, nil
}

func (m *mongoEngine) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return m.client.Disconnect(ctx)
}

func (m *mongoEngine) Ping(ctx context.Context) (PingInfo, error) {
	start := time.Now()
	var buildInfo struct {
		Version string `bson:"version"`
	}
	if err := m.client.Database(m.dbName).RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&buildInfo); err != nil {
		if err2 := m.client.Ping(ctx, nil); err2 != nil {
			return PingInfo{}, err2
		}
		buildInfo.Version = "mongodb"
	}
	return PingInfo{
		Version:   buildInfo.Version,
		CurrentDB: m.dbName,
		LatencyMs: time.Since(start).Milliseconds(),
	}, nil
}

func (m *mongoEngine) Explore(ctx context.Context, opts ExploreOptions) (ExploreResult, error) {
	start := time.Now()
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 200
	}
	res := ExploreResult{
		Engine:           "mongodb",
		Database:         m.dbName,
		ReadOnlyEnforced: true,
		Tables:           []TableInfo{},
	}

	if dbs, err := m.client.ListDatabaseNames(ctx, bson.D{}); err == nil {
		for _, name := range dbs {
			if !cred.IsSystemOrDefaultDatabase("mongodb", name) {
				res.Databases = append(res.Databases, name)
			}
		}
		sort.Strings(res.Databases)
	}

	targetDBs := []string{m.dbName}
	if cred.IsSystemOrDefaultDatabase("mongodb", m.dbName) && len(res.Databases) > 0 {
		targetDBs = res.Databases
	}

	var all []TableInfo
	for _, dbName := range targetDBs {
		colls, err := m.client.Database(dbName).ListCollectionNames(ctx, bson.D{})
		if err != nil {
			if len(targetDBs) == 1 {
				res.DurationMs = time.Since(start).Milliseconds()
				return res, err
			}
			continue
		}
		sort.Strings(colls)
		for _, c := range colls {
			score := scoreKeywordMatch(opts.Keywords, c, dbName)
			if len(opts.Keywords) == 0 || score > 0 {
				all = append(all, TableInfo{
					Database: dbName,
					Name:     c,
					Score:    score,
				})
			}
		}
	}

	res.TotalTables = len(all)
	if len(all) > maxItems {
		res.Truncated = true
		all = all[:maxItems]
	}
	res.Tables = all
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func (m *mongoEngine) Query(_ context.Context, _ string, _ int) (QueryResult, error) {
	return QueryResult{}, errors.New("mongodb uses RunMongo structured command interface")
}

func (m *mongoEngine) Execute(_ context.Context, _ []string) (ExecResult, error) {
	return ExecResult{}, errors.New("mongodb uses RunMongo structured command interface")
}

func (m *mongoEngine) ListTables(ctx context.Context) ([]string, error) {
	colls, err := m.client.Database(m.dbName).ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	sort.Strings(colls)
	return colls, nil
}

func (m *mongoEngine) LedgerState(_ context.Context) (bool, map[string]string, error) {
	return false, nil, errors.New("migrate_unsupported_engine: mongodb")
}

func (m *mongoEngine) ApplyMigration(_ context.Context, _, _ string, _ []string) (int64, error) {
	return 0, errors.New("migrate_unsupported_engine: mongodb")
}

func (m *mongoEngine) RunMongo(ctx context.Context, cmd policy.MongoCommand, maxRows int) (any, error) {
	db := m.client.Database(m.dbName)
	limit := cmd.Limit
	if limit <= 0 || (maxRows > 0 && int(limit) > maxRows) {
		limit = int64(maxRows)
	}
	if limit <= 0 {
		limit = 200
	}

	switch cmd.Op {
	case "listDatabases":
		return m.client.ListDatabaseNames(ctx, bson.D{})
	case "listCollections":
		return db.ListCollectionNames(ctx, bson.D{})
	case "count":
		filter := cmd.Filter
		if filter == nil {
			filter = map[string]any{}
		}
		cnt, err := db.Collection(cmd.Collection).CountDocuments(ctx, filter)
		return map[string]any{"count": cnt}, err
	case "find":
		filter := cmd.Filter
		if filter == nil {
			filter = map[string]any{}
		}
		findOpts := options.Find().SetLimit(limit + 1)
		if len(cmd.Projection) > 0 {
			findOpts.SetProjection(cmd.Projection)
		}
		if len(cmd.Sort) > 0 {
			findOpts.SetSort(cmd.Sort)
		}
		cur, err := db.Collection(cmd.Collection).Find(ctx, filter, findOpts)
		if err != nil {
			return nil, err
		}
		defer cur.Close(ctx)
		var docs []bson.M
		if err := cur.All(ctx, &docs); err != nil {
			return nil, err
		}
		truncated := false
		if int64(len(docs)) > limit {
			docs = docs[:limit]
			truncated = true
		}
		return map[string]any{
			"documents": docs,
			"row_count": len(docs),
			"truncated": truncated,
		}, nil
	case "aggregate":
		cur, err := db.Collection(cmd.Collection).Aggregate(ctx, cmd.Pipeline)
		if err != nil {
			return nil, err
		}
		defer cur.Close(ctx)
		var docs []bson.M
		for cur.Next(ctx) {
			if int64(len(docs)) >= limit {
				return map[string]any{"documents": docs, "row_count": len(docs), "truncated": true}, nil
			}
			var doc bson.M
			if err := cur.Decode(&doc); err != nil {
				return nil, err
			}
			docs = append(docs, doc)
		}
		return map[string]any{"documents": docs, "row_count": len(docs), "truncated": false}, cur.Err()
	case "collStats":
		var out bson.M
		err := db.RunCommand(ctx, bson.D{{Key: "collStats", Value: cmd.Collection}}).Decode(&out)
		return out, err
	case "serverStatus":
		var out bson.M
		err := db.RunCommand(ctx, bson.D{{Key: "serverStatus", Value: 1}}).Decode(&out)
		return out, err
	case "insertOne":
		res, err := db.Collection(cmd.Collection).InsertOne(ctx, cmd.Document)
		if err != nil {
			return nil, err
		}
		return map[string]any{"inserted_id": res.InsertedID}, nil
	case "updateOne":
		res, err := db.Collection(cmd.Collection).UpdateOne(ctx, cmd.Filter, cmd.Update)
		if err != nil {
			return nil, err
		}
		return map[string]any{"matched_count": res.MatchedCount, "modified_count": res.ModifiedCount}, nil
	case "updateMany":
		res, err := db.Collection(cmd.Collection).UpdateMany(ctx, cmd.Filter, cmd.Update)
		if err != nil {
			return nil, err
		}
		return map[string]any{"matched_count": res.MatchedCount, "modified_count": res.ModifiedCount}, nil
	case "deleteOne":
		res, err := db.Collection(cmd.Collection).DeleteOne(ctx, cmd.Filter)
		if err != nil {
			return nil, err
		}
		return map[string]any{"deleted_count": res.DeletedCount}, nil
	case "deleteMany":
		res, err := db.Collection(cmd.Collection).DeleteMany(ctx, cmd.Filter)
		if err != nil {
			return nil, err
		}
		return map[string]any{"deleted_count": res.DeletedCount}, nil
	default:
		return nil, fmt.Errorf("unsupported mongodb op: %s", cmd.Op)
	}
}
