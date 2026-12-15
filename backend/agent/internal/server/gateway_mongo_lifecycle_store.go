package server

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

const (
	gatewayMongoSecretKeyMarkerID   = "secret_key_marker"
	gatewayMongoEdgeRouteRevisionID = "edge_route_revision"
)

func (s *MongoGatewayStore) StoreBackend() string { return "mongodb" }

func (s *MongoGatewayStore) StoreLocation() string {
	if s == nil {
		return "mongodb"
	}
	if s.sanitizedHost != "" {
		return "mongodb " + s.sanitizedHost + "/" + s.name
	}
	return "mongodb " + s.name
}

func (s *MongoGatewayStore) StoreDataDir() string {
	if s == nil {
		return ""
	}
	return s.dataDir
}

func (s *MongoGatewayStore) AuditStorageMode() string { return "database" }
func (s *MongoGatewayStore) AuditDocDir() string      { return "" }

func (s *MongoGatewayStore) CloseStore() error {
	return s.Close(context.Background())
}

func (s *MongoGatewayStore) setWebhookWake(fn func()) {
	if s == nil {
		return
	}
	s.webhookWake = fn
}

func (s *MongoGatewayStore) VerifySecretKey() (GatewaySecretKeyState, error) {
	if s == nil || s.database == nil {
		return GatewaySecretKeyAbsent, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var markerDoc struct {
		KeyMAC string `bson:"key_mac"`
	}
	markerErr := s.Collection(gatewayMongoSchemaCollection).FindOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoSecretKeyMarkerID}},
	).Decode(&markerDoc)
	if markerErr != nil && !errors.Is(markerErr, mongo.ErrNoDocuments) {
		return GatewaySecretKeyAbsent, markerErr
	}
	marker := secretKeyMarker{
		present: markerErr == nil && markerDoc.KeyMAC != "",
		mac:     markerDoc.KeyMAC,
	}

	ring, ringErr := secretKeyRingFromEnv()
	if ringErr != nil && !errors.Is(ringErr, ErrSecretKeyUnavailable) {
		return GatewaySecretKeyAbsent, ringErr
	}

	if marker.present {
		if ringErr != nil {
			return GatewaySecretKeyAbsent, ErrSecretKeyUnavailable
		}
		if marker.matches(ring.primary) {
			return GatewaySecretKeyReady, nil
		}
		if marker.matches(ring.previous) {
			return GatewaySecretKeyRotationPending, nil
		}
		return GatewaySecretKeyAbsent, ErrSecretKeyMismatch
	}

	if ringErr != nil {
		n, err := s.Collection("credentials").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.payload_ciphertext", Value: bson.D{{Key: "$ne", Value: ""}}},
		}, options.Count().SetLimit(1))
		if err != nil {
			return GatewaySecretKeyAbsent, err
		}
		if n > 0 {
			return GatewaySecretKeyAbsent, ErrSecretKeyUnavailable
		}
		return GatewaySecretKeyAbsent, nil
	}

	if err := s.proveMongoSecretKey(ctx, ring.primary); err != nil {
		return GatewaySecretKeyAbsent, err
	}
	mac := secretKeyMACValue(ring.primary)
	if _, err := s.Collection(gatewayMongoSchemaCollection).UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoSecretKeyMarkerID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "_id", Value: gatewayMongoSecretKeyMarkerID},
			{Key: "kind", Value: "secret_key_marker"},
			{Key: "key_mac", Value: mac},
			{Key: "created_at", Value: formatTime(time.Now().UTC())},
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
		}}},
		options.UpdateOne().SetUpsert(true),
	); err != nil {
		return GatewaySecretKeyAbsent, err
	}
	return GatewaySecretKeyReady, nil
}

func (s *MongoGatewayStore) proveMongoSecretKey(ctx context.Context, key []byte) error {
	cur, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.payload_ciphertext", Value: bson.D{{Key: "$ne", Value: ""}}},
		},
		options.Find().SetSort(bson.D{
			{Key: "version.created_at", Value: -1},
			{Key: "version.id", Value: -1},
		}),
	)
	if err != nil {
		return err
	}
	defer cur.Close(ctx)

	for cur.Next(ctx) {
		var verDoc mongoCredentialAggregateDoc
		if err := cur.Decode(&verDoc); err != nil {
			return err
		}
		var credDoc mongoCredentialAggregateDoc
		err = s.Collection("credentials").FindOne(ctx, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.id", Value: verDoc.Version.CredentialID},
		}).Decode(&credDoc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return err
		}
		var aad []byte
		if credDoc.Credential.Scope == string(machineVaultScope) {
			var acctDoc mongoMachineLoginAccountDoc
			err = s.Collection("credentials").FindOne(ctx, bson.D{
				{Key: "kind", Value: "inventory_machine_login_account"},
				{Key: "account.version_id", Value: verDoc.Version.ID},
			}).Decode(&acctDoc)
			if errors.Is(err, mongo.ErrNoDocuments) {
				continue
			}
			if err != nil {
				return err
			}
			aad = machineLoginAAD(credDoc.Credential.ID, verDoc.Version.ID, verDoc.Version.PayloadDigest, acctDoc.Account.AssetID, acctDoc.Account.Username)
		} else {
			aad = credentialPayloadAAD(credDoc.Credential.ID, verDoc.Version.ID, CredentialType(credDoc.Credential.Type), verDoc.Version.PayloadDigest)
		}
		plain, openErr := openSecretEnvelopeWithKey(key, verDoc.Version.PayloadCiphertext, aad)
		if openErr != nil {
			return ErrSecretKeyMismatch
		}
		discardSecret(plain)
		return nil
	}
	return cur.Err()
}

func (s *MongoGatewayStore) RecoverInterruptedExecutions() error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	now := time.Now().UTC()
	nowText := formatTime(now)
	recoverAuditStatus := func(fromStatus, toStatus, msg string) error {
		cur, err := s.Collection("audit_events").Find(ctx, bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "status", Value: fromStatus},
		})
		if err != nil {
			return err
		}
		defer cur.Close(ctx)
		for cur.Next(ctx) {
			var doc mongoAuditDoc
			if err := cur.Decode(&doc); err != nil {
				return err
			}
			nextErr := msg
			if strings.TrimSpace(doc.Audit.Error) != "" {
				nextErr = doc.Audit.Error + "; " + msg
			}
			if _, err := s.Collection("audit_events").UpdateOne(
				ctx,
				bson.D{
					{Key: "kind", Value: "audit_event"},
					{Key: "audit.id", Value: doc.Audit.ID},
					{Key: "status", Value: fromStatus},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "status", Value: toStatus},
					{Key: "updated_at", Value: nowText},
					{Key: "audit.status", Value: toStatus},
					{Key: "audit.error", Value: nextErr},
					{Key: "audit.ended_at", Value: nowText},
				}}},
			); err != nil {
				return err
			}
		}
		return cur.Err()
	}
	if err := recoverAuditStatus("executing", "outcome_unknown", interruptedExecutionError); err != nil {
		return err
	}
	if err := recoverAuditStatus("running", "error", interruptedAdmissionError); err != nil {
		return err
	}
	if err := s.recoverAndPruneDetachedTasks(now); err != nil {
		return err
	}
	return s.recoverInterruptedMongoMonitorRuns(ctx, now)
}

func (s *MongoGatewayStore) recoverInterruptedMongoMonitorRuns(ctx context.Context, now time.Time) error {
	cutoffMs := now.Add(-monitorScheduleRunTimeout).UnixMilli()
	finishedAtMs := now.UTC().UnixMilli()
	nowText := formatTime(now.UTC())
	runsCol := s.Collection("runs")
	cur, err := runsCol.Find(ctx, bson.D{
		{Key: "kind", Value: "monitor_run"},
		{Key: "run.status", Value: "running"},
		{Key: "run.started_at_ms", Value: bson.D{
			{Key: "$gt", Value: int64(0)},
			{Key: "$lt", Value: cutoffMs},
		}},
	})
	if err != nil {
		return err
	}
	var stale []monitorRunRecord
	for cur.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cur.Decode(&doc); err != nil {
			_ = cur.Close(ctx)
			return err
		}
		stale = append(stale, monitorRunRecord{
			ID:          doc.Run.ID,
			ScheduleID:  doc.Run.ScheduleID,
			StartedAtMs: doc.Run.StartedAtMs,
		})
	}
	if err := cur.Err(); err != nil {
		_ = cur.Close(ctx)
		return err
	}
	_ = cur.Close(ctx)
	for _, run := range stale {
		durationMs := finishedAtMs - run.StartedAtMs
		if durationMs < 0 {
			durationMs = 0
		}
		if _, err := runsCol.UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "monitor_run"},
				{Key: "run.id", Value: run.ID},
				{Key: "run.status", Value: "running"},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: "failed"},
				{Key: "updated_at", Value: nowText},
				{Key: "run.status", Value: "failed"},
				{Key: "run.finished_at_ms", Value: finishedAtMs},
				{Key: "run.duration_ms", Value: durationMs},
				{Key: "run.summary", Value: interruptedMonitorRunSummary},
			}}},
		); err != nil {
			return err
		}
		if strings.TrimSpace(run.ScheduleID) != "" {
			if _, err := runsCol.UpdateOne(
				ctx,
				bson.D{
					{Key: "kind", Value: "monitor_schedule"},
					{Key: "schedule.id", Value: run.ScheduleID},
					{Key: "schedule.last_run_id", Value: run.ID},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: nowText},
					{Key: "schedule.last_status", Value: "failed"},
					{Key: "schedule.updated_at", Value: nowText},
				}}},
			); err != nil {
				return err
			}
		}
	}
	return nil
}

type mongoEdgeRouteRecord struct {
	ID        int64  `bson:"id"`
	Hostname  string `bson:"hostname"`
	Cluster   string `bson:"cluster"`
	Instance  string `bson:"instance"`
	Backend   string `bson:"backend"`
	Mode      string `bson:"mode"`
	Enabled   bool   `bson:"enabled"`
	MaxConns  int    `bson:"max_conns"`
	Note      string `bson:"note"`
	CreatedAt string `bson:"created_at"`
	UpdatedAt string `bson:"updated_at"`
}

type mongoEdgeTargetDoc struct {
	Kind      string               `bson:"kind"`
	EdgeRoute mongoEdgeRouteRecord `bson:"edge_route,omitempty"`
}

func (s *MongoGatewayStore) LoadEdgeRouteSnapshot() (*edgeRouteSnapshot, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var revDoc struct {
		Version int64 `bson:"version"`
	}
	version := int64(1)
	err := s.Collection(gatewayMongoSchemaCollection).FindOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoEdgeRouteRevisionID}},
	).Decode(&revDoc)
	if err == nil && revDoc.Version > 0 {
		version = revDoc.Version
	} else if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}

	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "edge_route"}},
		options.Find().SetSort(bson.D{{Key: "edge_route.hostname", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var routes []EdgeRoute
	for cursor.Next(ctx) {
		var doc mongoEdgeTargetDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		r := doc.EdgeRoute
		route := EdgeRoute{
			ID:       r.ID,
			Hostname: r.Hostname,
			Cluster:  r.Cluster,
			Instance: r.Instance,
			Backend:  r.Backend,
			Mode:     r.Mode,
			Enabled:  r.Enabled,
			MaxConns: r.MaxConns,
			Note:     r.Note,
		}
		if r.CreatedAt != "" {
			route.CreatedAt, _ = parseTime(r.CreatedAt)
		}
		if r.UpdatedAt != "" {
			route.UpdatedAt, _ = parseTime(r.UpdatedAt)
		}
		routes = append(routes, route)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return newEdgeRouteSnapshot(version, routes)
}

func (s *MongoGatewayStore) MarkEdgeAgentOnline(cluster, instance, remote string, sessions int, generation uint64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	_, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "edge_agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "edge_agent_status"},
				{Key: "target", Value: bson.D{
					{Key: "cluster", Value: cluster},
					{Key: "instance", Value: instance},
				}},
				{Key: "edge_agent.connected_at", Value: nowText},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: "online"},
				{Key: "updated_at", Value: nowText},
				{Key: "edge_agent.cluster", Value: cluster},
				{Key: "edge_agent.instance", Value: instance},
				{Key: "edge_agent.status", Value: "online"},
				{Key: "edge_agent.sessions", Value: sessions},
				{Key: "edge_agent.remote", Value: remote},
				{Key: "edge_agent.generation", Value: generation},
				{Key: "edge_agent.last_seen", Value: nowText},
				{Key: "edge_agent.updated_at", Value: nowText},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *MongoGatewayStore) MarkEdgeAgentOffline(cluster, instance string, sessions int) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	_, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "edge_agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "edge_agent_status"},
				{Key: "target", Value: bson.D{
					{Key: "cluster", Value: cluster},
					{Key: "instance", Value: instance},
				}},
				{Key: "edge_agent.connected_at", Value: ""},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: "offline"},
				{Key: "updated_at", Value: nowText},
				{Key: "edge_agent.cluster", Value: cluster},
				{Key: "edge_agent.instance", Value: instance},
				{Key: "edge_agent.status", Value: "offline"},
				{Key: "edge_agent.sessions", Value: sessions},
				{Key: "edge_agent.remote", Value: ""},
				{Key: "edge_agent.generation", Value: uint64(0)},
				{Key: "edge_agent.last_seen", Value: nowText},
				{Key: "edge_agent.updated_at", Value: nowText},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *MongoGatewayStore) DeleteExpiredTokens(now time.Time) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cutoff := now.UTC()
	cursor, err := s.Collection("users").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.expires_at", Value: bson.D{{Key: "$ne", Value: ""}}},
		},
		options.Find().SetProjection(bson.D{
			{Key: "token.id", Value: 1},
			{Key: "token.expires_at", Value: 1},
		}),
	)
	if err != nil {
		return 0, err
	}
	defer cursor.Close(ctx)
	var expiredIDs bson.A
	for cursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return 0, err
		}
		if doc.Token.ExpiresAt == "" {
			continue
		}
		exp, parseErr := parseTime(doc.Token.ExpiresAt)
		if parseErr != nil {
			continue
		}
		if !exp.After(cutoff) && doc.Token.ID != "" {
			expiredIDs = append(expiredIDs, doc.Token.ID)
		}
	}
	if err := cursor.Err(); err != nil {
		return 0, err
	}
	if len(expiredIDs) == 0 {
		return 0, nil
	}
	res, err := s.Collection("users").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: bson.D{{Key: "$in", Value: expiredIDs}}},
	})
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

func (s *MongoGatewayStore) PurgeAuditBefore(auth TokenAuth, before time.Time) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	if !s.UserIsPlatformAdmin(auth.UserID) {
		return 0, ErrUnauthorized
	}
	result, err := s.purgeMongoAuditBefore(auth, before)
	return result.Deleted, err
}

func (s *MongoGatewayStore) PurgeExpiredAudit(before time.Time) (AuditPurgeResult, error) {
	if s == nil || s.database == nil {
		return AuditPurgeResult{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.purgeMongoAuditBefore(TokenAuth{UserID: AuditRetentionActor, UserName: AuditRetentionActor}, before)
}

func mongoUpgradeTailFields(tail string) (job, outcome string) {
	if !strings.HasPrefix(strings.TrimSpace(tail), "{") {
		return "", ""
	}
	var doc struct {
		Result struct {
			Job     string `json:"job"`
			Outcome string `json:"outcome"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(tail), &doc); err != nil {
		return "", ""
	}
	return doc.Result.Job, doc.Result.Outcome
}

func (s *MongoGatewayStore) purgeMongoAuditBefore(auth TokenAuth, before time.Time) (AuditPurgeResult, error) {
	result := AuditPurgeResult{Before: before.UTC()}
	if s == nil {
		return result, errors.New("gateway_mongodb_store_uninitialized")
	}
	db := s.database
	if db == nil {
		return result, errors.New("gateway_mongodb_store_uninitialized")
	}
	cutoffMs := before.UTC().UnixMilli()
	receiptEvent := AuditEvent{
		UserID:         auth.UserID,
		Username:       sanitizeAuditUsername(auth.UserName),
		TokenID:        auth.TokenID,
		TokenName:      sanitizeAuditTokenName(auth.TokenName),
		ClientIP:       sanitizeAuditClientIP(auth.ClientIP),
		UserAgent:      sanitizeAuditUserAgent(auth.UserAgent),
		Session:        "audit-purge",
		Action:         GatewayAction("audit:purge"),
		Status:         "running",
		CommandSummary: fmt.Sprintf("audit:purge before=%s", formatTime(result.Before)),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	col := db.Collection("audit_events")

	txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		result.ReceiptID = 0
		result.Deleted = 0
		result.Batches = 0

		receiptID, idErr := s.nextAuditEventID(txCtx)
		if idErr != nil {
			return idErr
		}
		prepared, prepErr := prepareMongoAuditStartDoc(receiptID, receiptEvent)
		if prepErr != nil {
			return prepErr
		}
		if _, insErr := col.InsertOne(txCtx, prepared.Doc); insErr != nil {
			return fmt.Errorf("gateway_mongodb_audit_insert_failed: %w", insErr)
		}
		result.ReceiptID = receiptID

		// 1. Delete eligible non-upgrade audit rows (protecting active/unresolved
		//    states and all audit:purge receipts).
		ordRes, delErr := col.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.id", Value: bson.D{{Key: "$ne", Value: receiptID}}},
			{Key: "audit.action", Value: bson.D{{Key: "$nin", Value: bson.A{"audit:purge", "agent:upgrade"}}}},
			{Key: "status", Value: bson.D{{Key: "$nin", Value: bson.A{"running", "executing", "outcome_unknown"}}}},
			{Key: "audit.started_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		})
		if delErr != nil {
			return delErr
		}
		result.Deleted += ordRes.DeletedCount
		if ordRes.DeletedCount > 0 {
			result.Batches++
		}

		// 2. Delete eligible agent:upgrade rows: terminal/non-pending rows older than
		//    cutoff, plus accepted/observing rows superseded by a later terminal
		//    (succeeded/failed) observation for the exact (cluster, instance, correlation_id, job).
		upgCur, upgErr := col.Find(txCtx, bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.action", Value: "agent:upgrade"},
		})
		if upgErr != nil {
			return upgErr
		}
		type upgradeKey struct{ cluster, instance, corr, job string }
		maxTerminal := map[upgradeKey]int64{}
		var upgDocs []mongoAuditRecord
		for upgCur.Next(txCtx) {
			var wrap mongoAuditDoc
			if decErr := upgCur.Decode(&wrap); decErr != nil {
				_ = upgCur.Close(txCtx)
				return decErr
			}
			rec := wrap.Audit
			upgDocs = append(upgDocs, rec)
			if (rec.Status == "success" || rec.Status == "error") && rec.CorrelationID != "" {
				job, outcome := mongoUpgradeTailFields(rec.Tail)
				if job != "" && (outcome == "succeeded" || outcome == "failed") {
					k := upgradeKey{rec.Cluster, rec.Instance, rec.CorrelationID, job}
					if rec.ID > maxTerminal[k] {
						maxTerminal[k] = rec.ID
					}
				}
			}
		}
		_ = upgCur.Close(txCtx)
		var delUpgradeIDs bson.A
		for _, rec := range upgDocs {
			if rec.ID == receiptID || rec.StartedAtMs >= cutoffMs {
				continue
			}
			if rec.Status == "running" || rec.Status == "executing" || rec.Status == "outcome_unknown" {
				continue
			}
			if rec.Status == "accepted" || rec.Status == "observing" {
				if rec.CorrelationID == "" {
					continue
				}
				job, _ := mongoUpgradeTailFields(rec.Tail)
				if job == "" {
					continue
				}
				k := upgradeKey{rec.Cluster, rec.Instance, rec.CorrelationID, job}
				if maxTerminal[k] <= rec.ID {
					continue
				}
			}
			delUpgradeIDs = append(delUpgradeIDs, rec.ID)
		}
		if len(delUpgradeIDs) > 0 {
			uRes, uErr := col.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "audit_event"},
				{Key: "audit.id", Value: bson.D{{Key: "$in", Value: delUpgradeIDs}}},
			})
			if uErr != nil {
				return uErr
			}
			result.Deleted += uRes.DeletedCount
			if uRes.DeletedCount > 0 {
				result.Batches++
			}
		}

		receipt := auditPurgeReceipt{Before: formatTime(result.Before), Deleted: result.Deleted, Batches: result.Batches}
		raw, _ := json.Marshal(receipt)
		return s.finishAuditInContext(txCtx, receiptID, AuditFinish{
			Status:  "success",
			Tail:    string(raw),
			EndedAt: time.Now().UTC(),
		})
	})
	if txErr != nil {
		result.ReceiptID = 0
		result.Deleted = 0
		result.Batches = 0
		return result, txErr
	}
	return result, nil
}

func (s *MongoGatewayStore) MatchSensitiveText(userID, cluster, instance, text, scope string) (string, bool) {
	if s == nil || s.database == nil {
		return "", false
	}
	wantedScope := normalizeSensitiveScope(scope)
	if wantedScope == "" || wantedScope == sensitiveScopeAll {
		return "", false
	}
	normalizedText := normalizeSensitiveMatchText(text)
	if normalizedText == "" {
		return "", false
	}
	view, err := s.ListSensitiveFilter()
	if err != nil || !view.Enabled {
		return "", false
	}
	userID = strings.TrimSpace(userID)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	for _, entry := range view.Whitelist {
		switch entry.Kind {
		case "user":
			if userID != "" && entry.UserID == userID {
				return "", false
			}
		case "target":
			if cluster != "" && entry.Cluster == cluster && (entry.Instance == "" || entry.Instance == instance) {
				return "", false
			}
		}
	}
	for _, rule := range view.Rules {
		if !rule.Enabled || !sensitiveScopeMatches(rule.Scope, wantedScope) {
			continue
		}
		match := normalizeSensitiveMatchText(rule.Text)
		if match != "" && strings.Contains(normalizedText, match) {
			return rule.ID, true
		}
	}
	return "", false
}

func (s *MongoGatewayStore) ListAgentEnrollments() ([]AgentEnrollment, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "agent_enrollment"}},
		options.Find().SetSort(bson.D{{Key: "enrollment.created_at", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []AgentEnrollment
	for cursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Enrollment
		created, _ := parseTime(rec.CreatedAt)
		out = append(out, AgentEnrollment{
			ID:        rec.ID,
			Cluster:   rec.Cluster,
			Instance:  rec.Instance,
			Prefix:    rec.Prefix,
			Revoked:   rec.RevokedAt != "",
			Enforced:  rec.RevokedAt == "" && rec.ConfirmedAt != "",
			CreatedAt: created,
		})
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) CreateAgentEnrollment(cluster, instance string) (CreatedAgentEnrollment, error) {
	if s == nil || s.database == nil {
		return CreatedAgentEnrollment{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return CreatedAgentEnrollment{}, errors.New("agent enrollment requires cluster and instance")
	}
	id := "aen_" + randomHex(12)
	prefix := "dga_aen"
	plain := prefix + "_" + id + "_" + randomHex(32)
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	doc := buildMongoAgentEnrollmentDoc(mongoAgentEnrollmentRecord{
		ID:        id,
		Cluster:   cluster,
		Instance:  instance,
		Prefix:    prefix,
		Hash:      tokenFastHash(plain),
		CreatedAt: nowText,
	}, time.Now().UTC())
	if _, err := s.Collection("targets").InsertOne(ctx, doc); err != nil {
		return CreatedAgentEnrollment{}, err
	}
	return CreatedAgentEnrollment{ID: id, Prefix: prefix, Plaintext: plain, Cluster: cluster, Instance: instance}, nil
}

func (s *MongoGatewayStore) RevokeAgentEnrollment(id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_enrollment"},
			{Key: "enrollment.id", Value: strings.TrimSpace(id)},
			{Key: "enrollment.revoked_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "revoked"},
			{Key: "updated_at", Value: nowText},
			{Key: "enrollment.revoked_at", Value: nowText},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type mongoExecutionRecord struct {
	ID                string `bson:"id"`
	Tool              string `bson:"tool"`
	Cluster           string `bson:"cluster"`
	Instance          string `bson:"instance"`
	OwnerID           string `bson:"owner_id"`
	AgentBootID       string `bson:"agent_boot_id"`
	Status            string `bson:"status"`
	ErrText           string `bson:"error_text"`
	Terminal          string `bson:"terminal"`
	TerminalTruncated bool   `bson:"terminal_truncated"`
	TerminalBytes     int64  `bson:"terminal_bytes"`
	CreatedAtMs       int64  `bson:"created_at_ms"`
	UpdatedAtMs       int64  `bson:"updated_at_ms"`
	FinishedAtMs      int64  `bson:"finished_at_ms"`
	ExpiresAtMs       int64  `bson:"expires_at_ms"`
}

type mongoDetachedTaskRecord struct {
	AuditID         int64  `bson:"audit_id"`
	OperationID     string `bson:"operation_id"`
	UserID          string `bson:"user_id"`
	Cluster         string `bson:"cluster"`
	Instance        string `bson:"instance"`
	Session         string `bson:"session"`
	CommandSummary  string `bson:"command_summary"`
	Status          string `bson:"status"`
	StartedAt       string `bson:"started_at"`
	FinishedAt      string `bson:"finished_at"`
	FinishedAtMs    int64  `bson:"finished_at_ms"`
	TaskID          string `bson:"task_id"`
	CancelRequested bool   `bson:"cancel_requested"`
	Output          string `bson:"output"`
}

type mongoExecutionsAggregateDoc struct {
	Kind      string                  `bson:"kind"`
	Status    string                  `bson:"status"`
	UpdatedAt string                  `bson:"updated_at"`
	Execution mongoExecutionRecord    `bson:"execution,omitempty"`
	Detached  mongoDetachedTaskRecord `bson:"detached,omitempty"`
}

func (s *MongoGatewayStore) saveExecutionRecord(record *executionRecord, ttl time.Duration) error {
	if s == nil || s.database == nil || record == nil {
		return nil
	}
	row := executionRecordFromMemory(record, ttl)
	var finishedMs int64
	if !row.finishedAt.IsZero() {
		finishedMs = row.finishedAt.UTC().UnixMilli()
	}
	rec := mongoExecutionRecord{
		ID:                row.id,
		Tool:              row.tool,
		Cluster:           row.cluster,
		Instance:          row.instance,
		OwnerID:           row.ownerID,
		AgentBootID:       row.agentBootID,
		Status:            row.status,
		ErrText:           row.errText,
		Terminal:          row.terminal,
		TerminalTruncated: row.terminalTruncated,
		TerminalBytes:     row.terminalBytes,
		CreatedAtMs:       row.createdAt.UTC().UnixMilli(),
		UpdatedAtMs:       row.updatedAt.UTC().UnixMilli(),
		FinishedAtMs:      finishedMs,
		ExpiresAtMs:       row.expiresAt.UTC().UnixMilli(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "execution_record"},
			{Key: "execution.id", Value: row.id},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "kind", Value: "execution_record"},
			{Key: "status", Value: row.status},
			{Key: "updated_at", Value: formatTime(row.updatedAt.UTC())},
			{Key: "execution", Value: rec},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *MongoGatewayStore) loadExecutionRecords(now time.Time) ([]executionRecordRow, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cursor, err := s.Collection("executions").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "execution_record"},
			{Key: "execution.expires_at_ms", Value: bson.D{{Key: "$gt", Value: now.UnixMilli()}}},
		},
		options.Find().SetSort(bson.D{{Key: "execution.updated_at_ms", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []executionRecordRow
	for cursor.Next(ctx) {
		var doc mongoExecutionsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		r := doc.Execution
		row := executionRecordRow{
			id:                r.ID,
			tool:              r.Tool,
			cluster:           r.Cluster,
			instance:          r.Instance,
			ownerID:           r.OwnerID,
			agentBootID:       r.AgentBootID,
			status:            r.Status,
			errText:           r.ErrText,
			terminal:          r.Terminal,
			terminalTruncated: r.TerminalTruncated,
			terminalBytes:     r.TerminalBytes,
			createdAt:         time.UnixMilli(r.CreatedAtMs),
			updatedAt:         time.UnixMilli(r.UpdatedAtMs),
			expiresAt:         time.UnixMilli(r.ExpiresAtMs),
		}
		if r.FinishedAtMs > 0 {
			row.finishedAt = time.UnixMilli(r.FinishedAtMs)
		}
		out = append(out, row)
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) purgeExecutionRecords(now time.Time) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "execution_record"},
		{Key: "execution.expires_at_ms", Value: bson.D{{Key: "$lte", Value: now.UnixMilli()}}},
	})
	return err
}

func (s *MongoGatewayStore) recoverAndPruneDetachedTasks(now time.Time) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	utc := now.UTC()
	nowText := formatTime(utc)
	if _, err := s.Collection("executions").UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "detached.status", Value: "running"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "outcome_unknown"},
			{Key: "updated_at", Value: nowText},
			{Key: "detached.status", Value: "outcome_unknown"},
			{Key: "detached.finished_at", Value: nowText},
			{Key: "detached.finished_at_ms", Value: utc.UnixMilli()},
		}}},
	); err != nil {
		return err
	}
	cutoffMs := utc.Add(-detachedTaskRetention).UnixMilli()
	_, err := s.Collection("executions").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "detached_task"},
		{Key: "detached.status", Value: bson.D{{Key: "$ne", Value: "running"}}},
		{Key: "detached.finished_at_ms", Value: bson.D{
			{Key: "$gt", Value: int64(0)},
			{Key: "$lt", Value: cutoffMs},
		}},
	})
	return err
}

func (s *MongoGatewayStore) loadDetachedTasks() ([]detachedTask, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cursor, err := s.Collection("executions").Find(ctx, bson.D{{Key: "kind", Value: "detached_task"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []detachedTask
	for cursor.Next(ctx) {
		var doc mongoExecutionsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		d := doc.Detached
		t := detachedTask{
			AuditID:         d.AuditID,
			OperationID:     d.OperationID,
			UserID:          d.UserID,
			Cluster:         d.Cluster,
			Instance:        d.Instance,
			Session:         d.Session,
			CommandSummary:  d.CommandSummary,
			Status:          d.Status,
			TaskID:          d.TaskID,
			CancelRequested: d.CancelRequested,
			output:          d.Output,
		}
		t.StartedAt, _ = parseTime(d.StartedAt)
		if d.FinishedAt != "" {
			t.FinishedAt, _ = parseTime(d.FinishedAt)
		}
		out = append(out, t)
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) upsertDetachedTask(task detachedTask) error {
	if s == nil || s.database == nil {
		return nil
	}
	finishedRaw := ""
	var finishedMs int64
	if !task.FinishedAt.IsZero() {
		finishedRaw = formatTime(task.FinishedAt.UTC())
		finishedMs = task.FinishedAt.UTC().UnixMilli()
	}
	rec := mongoDetachedTaskRecord{
		AuditID:         task.AuditID,
		OperationID:     task.OperationID,
		UserID:          task.UserID,
		Cluster:         task.Cluster,
		Instance:        task.Instance,
		Session:         task.Session,
		CommandSummary:  task.CommandSummary,
		Status:          task.Status,
		StartedAt:       formatTime(task.StartedAt.UTC()),
		FinishedAt:      finishedRaw,
		FinishedAtMs:    finishedMs,
		TaskID:          task.TaskID,
		CancelRequested: task.CancelRequested,
		Output:          redactSecretText(task.output),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "detached.audit_id", Value: task.AuditID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "status", Value: task.Status},
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			{Key: "detached", Value: rec},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *MongoGatewayStore) updateDetachedTaskOutput(auditID int64, taskID, output string) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "detached.audit_id", Value: auditID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			{Key: "detached.task_id", Value: taskID},
			{Key: "detached.output", Value: output},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) finishDetachedTask(auditID int64, status string, finishedAt time.Time) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	utc := finishedAt.UTC()
	_, err := s.Collection("executions").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "detached.audit_id", Value: auditID},
			{Key: "detached.status", Value: "running"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: status},
			{Key: "updated_at", Value: formatTime(utc)},
			{Key: "detached.status", Value: status},
			{Key: "detached.finished_at", Value: formatTime(utc)},
			{Key: "detached.finished_at_ms", Value: utc.UnixMilli()},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) deleteDetachedTask(auditID int64) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "detached_task"},
		{Key: "detached.audit_id", Value: auditID},
	})
	return err
}

func (s *MongoGatewayStore) markDetachedTaskCancelRequested(auditID int64) error {
	if s == nil || s.database == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.Collection("executions").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "detached_task"},
			{Key: "detached.audit_id", Value: auditID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			{Key: "detached.cancel_requested", Value: true},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) FinishExecutionAudit(ctx context.Context, id int64, finish AuditFinish, ev PlatformEvent) error {
	if id == 0 {
		return nil
	}
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	inserted := false
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := s.finishAuditInContext(txCtx, id, finish); err != nil {
			return err
		}
		var innerInserted bool
		_, innerInserted, err := s.enqueuePlatformEventInContext(txCtx, ev)
		if err != nil {
			return err
		}
		inserted = innerInserted
		return nil
	})
	if err != nil {
		return err
	}
	if inserted && s.webhookWake != nil {
		s.webhookWake()
	}
	return nil
}

func (s *MongoGatewayStore) MarkExecutionDispatched(id int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("audit_events").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.id", Value: id},
			{Key: "status", Value: "running"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "executing"},
			{Key: "updated_at", Value: nowText},
			{Key: "audit.status", Value: "executing"},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *MongoGatewayStore) MarkExecutionUncertain(id int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("audit_events").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.id", Value: id},
			{Key: "status", Value: "executing"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "outcome_unknown"},
			{Key: "updated_at", Value: nowText},
			{Key: "audit.status", Value: "outcome_unknown"},
			{Key: "audit.error", Value: "execution owner no longer active; machine terminal evidence required"},
			{Key: "audit.ended_at", Value: nowText},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *MongoGatewayStore) FinalizeExecution(id int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := s.MarkExecutionUncertain(id); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("audit_events").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.id", Value: id},
			{Key: "status", Value: "running"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "error"},
			{Key: "updated_at", Value: nowText},
			{Key: "audit.status", Value: "error"},
			{Key: "audit.error", Value: interruptedAdmissionError},
			{Key: "audit.ended_at", Value: nowText},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 1 {
		return nil
	}
	status, err := s.AuditEventStatus(id)
	if err != nil {
		return err
	}
	if status == "running" || status == "executing" {
		return fmt.Errorf("execution audit %d remains %s", id, status)
	}
	return nil
}

func (s *MongoGatewayStore) AuditEventStatus(id int64) (string, error) {
	if s == nil || s.database == nil {
		return "", errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var doc struct {
		Status string `bson:"status"`
	}
	err := s.Collection("audit_events").FindOne(ctx, bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.id", Value: id},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", sql.ErrNoRows
	}
	if err != nil {
		return "", err
	}
	return doc.Status, nil
}

func (s *MongoGatewayStore) UnresolvedExecutions(cluster, instance string) ([]AuditEvent, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	filter := bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{"executing", "outcome_unknown"}}}},
	}
	if cluster != "" && instance != "" {
		filter = append(filter,
			bson.E{Key: "audit.cluster", Value: cluster},
			bson.E{Key: "audit.instance", Value: instance},
		)
	}
	cursor, err := s.Collection("audit_events").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "audit.id", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	events := make([]AuditEvent, 0)
	for cursor.Next(ctx) {
		var doc mongoAuditDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		r := doc.Audit
		startedAt, err := parseTime(r.StartedAt)
		if err != nil {
			return nil, fmt.Errorf("execution audit %d started_at: %w", r.ID, err)
		}
		ev := AuditEvent{
			ID:             r.ID,
			UserID:         r.UserID,
			TokenID:        r.TokenID,
			Cluster:        r.Cluster,
			Instance:       r.Instance,
			Action:         GatewayAction(r.Action),
			Session:        r.Session,
			CommandSummary: r.CommandSummary,
			Status:         r.Status,
			Error:          r.Error,
			StartedAt:      startedAt,
		}
		if r.EndedAt != "" {
			endedAt, err := parseTime(r.EndedAt)
			if err != nil {
				return nil, fmt.Errorf("execution audit %d ended_at: %w", r.ID, err)
			}
			ev.EndedAt = endedAt
		}
		events = append(events, ev)
	}
	return events, cursor.Err()
}

func (s *MongoGatewayStore) monitorArtifactRoot() string {
	if s == nil || s.dataDir == "" || s.dataDir == "." {
		return ""
	}
	return filepath.Join(s.dataDir, "artifacts")
}

// RecordAgentResourceAudit records manifest provenance for an active audit
// event only while the exact agent connection generation remains online.
func (s *MongoGatewayStore) RecordAgentResourceAudit(ctx context.Context, auditID int64, cluster, instance string, generation uint64, connectedAt time.Time, manifestRevision uint64, refs []string) (bool, error) {
	if s == nil || s.database == nil {
		return false, errors.New("target_manifest_audit_unavailable")
	}
	if auditID <= 0 || strings.TrimSpace(cluster) == "" || strings.TrimSpace(instance) == "" {
		return false, nil
	}
	count, err := s.Collection("audit_events").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.id", Value: auditID},
		{Key: "audit.cluster", Value: cluster},
		{Key: "audit.instance", Value: instance},
	})
	if err != nil {
		return false, errors.New("target_manifest_audit_unavailable")
	}
	if count == 0 {
		return false, nil
	}
	onlineCount, err := s.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
		{Key: "status", Value: "online"},
		{Key: "agent.generation", Value: generation},
		{Key: "agent.connected_at", Value: formatTime(connectedAt)},
	})
	if err != nil {
		return false, errors.New("target_manifest_audit_unavailable")
	}
	if onlineCount == 0 {
		return false, nil
	}
	if refs == nil {
		refs = []string{}
	}
	doc := bson.D{
		{Key: "kind", Value: "agent_resource_audit"},
		{Key: "status", Value: "recorded"},
		{Key: "updated_at", Value: formatTime(time.Now().UTC())},
		{Key: "manifest", Value: bson.D{
			{Key: "audit_id", Value: auditID},
			{Key: "manifest_revision", Value: manifestRevision},
			{Key: "resource_refs", Value: refs},
		}},
	}
	if _, err := s.Collection("audit_events").InsertOne(ctx, doc); err != nil {
		return false, errors.New("target_manifest_audit_unavailable")
	}
	return true, nil
}

// VerifyEdgeEnrollment validates a plaintext Edge enrollment secret against the
// targets collection and lazily upgrades legacy bcrypt hashes.
func (s *MongoGatewayStore) VerifyEdgeEnrollment(token, cluster, instance string) (EdgeEnrollment, error) {
	if s == nil || s.database == nil {
		return EdgeEnrollment{}, ErrUnauthorized
	}
	token = strings.TrimSpace(token)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if token == "" || cluster == "" || instance == "" {
		return EdgeEnrollment{}, ErrUnauthorized
	}
	id := edgeEnrollmentIDFromPlaintext(token)
	if id == "" {
		return EdgeEnrollment{}, ErrUnauthorized
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoTargetAggregateDoc
	err := s.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "edge_enrollment"},
		{Key: "enrollment.id", Value: id},
	}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return EdgeEnrollment{}, ErrUnauthorized
		}
		return EdgeEnrollment{}, err
	}
	rec := doc.Enrollment
	if rec.RevokedAt != "" || rec.Cluster != cluster || rec.Instance != instance {
		return EdgeEnrollment{}, ErrUnauthorized
	}
	switch {
	case isTokenFastHash(rec.Hash):
		if !hmac.Equal([]byte(rec.Hash), []byte(tokenFastHash(token))) {
			return EdgeEnrollment{}, ErrUnauthorized
		}
	case isLegacyTokenHash(rec.Hash):
		if bcrypt.CompareHashAndPassword([]byte(rec.Hash), legacyTokenBcryptDigest(token)) != nil {
			return EdgeEnrollment{}, ErrUnauthorized
		}
		_, _ = s.Collection("targets").UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "edge_enrollment"},
				{Key: "enrollment.id", Value: rec.ID},
				{Key: "enrollment.hash", Value: rec.Hash},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "enrollment.hash", Value: tokenFastHash(token)},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		)
	default:
		return EdgeEnrollment{}, ErrUnauthorized
	}
	createdAt, _ := parseTime(rec.CreatedAt)
	return EdgeEnrollment{
		ID:        rec.ID,
		Cluster:   rec.Cluster,
		Instance:  rec.Instance,
		Prefix:    rec.Prefix,
		CreatedAt: createdAt,
	}, nil
}

// PruneOfflineAgentStatus removes expired offline agent_status records,
// connection events, load samples, and triggers monitor history retention.
func (s *MongoGatewayStore) PruneOfflineAgentStatus(now time.Time) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	agents, err := s.ListAgentStatus()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var deleted int64
	for _, agent := range agents {
		if !offlineInstanceExpired(agent, now) {
			continue
		}
		res, delErr := s.Collection("targets").DeleteOne(ctx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: agent.Cluster},
			{Key: "target.instance", Value: agent.Instance},
			{Key: "status", Value: "offline"},
		})
		if delErr != nil {
			return deleted, delErr
		}
		deleted += res.DeletedCount
	}
	connCutoff := now.UTC().Add(-offlineInstanceRetention()).UnixMilli()
	if _, err := s.Collection("targets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "agent_connection_event"},
		{Key: "event.occurred_at_ms", Value: bson.D{{Key: "$lt", Value: connCutoff}}},
	}); err != nil {
		slog.Warn("could not prune mongodb agent connection events", "error", err)
	}
	loadCutoff := now.UTC().Add(-timeouts.PlatformLoadSampleRetention).UnixMilli()
	if _, err := s.Collection("observations").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "platform_load_sample"},
		{Key: "sample.at_ms", Value: bson.D{{Key: "$lt", Value: loadCutoff}}},
	}); err != nil {
		slog.Warn("could not prune mongodb platform load samples", "error", err)
	}
	s.PruneMonitorRetention(now, monitorRetentionPolicyFromEnv(), true)
	return deleted, nil
}

// PruneMonitorRetention applies the artifact and metric retention policy on
// MongoDB using the shared process throttle gate.
func (s *MongoGatewayStore) PruneMonitorRetention(now time.Time, policy monitorRetentionPolicy, force bool) monitorRetentionResult {
	if s == nil || s.database == nil {
		return monitorRetentionResult{}
	}
	return runMonitorRetentionWithGate(now, policy, force, func() monitorRetentionResult {
		return s.pruneMongoMonitorRetentionLocked(now, policy)
	})
}

func (s *MongoGatewayStore) pruneMongoMonitorRetentionLocked(now time.Time, policy monitorRetentionPolicy) monitorRetentionResult {
	var result monitorRetentionResult
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	protected, err := s.mongoProtectedMonitorRuns(ctx, policy.KeepRuns)
	if err != nil {
		log.Printf("[gateway] mongodb monitor retention skipped: protected-run lookup failed: %v", err)
		return result
	}
	expired, err := s.mongoExpiredMonitorRunIDs(ctx, policy.artifactCutoffMs(now), monitorRetentionRunsPerScan)
	if err != nil {
		log.Printf("[gateway] mongodb monitor retention skipped: expired-run lookup failed: %v", err)
		return result
	}
	runsCol := s.Collection("runs")
	artifactRoot := s.monitorArtifactRoot()
	for _, runID := range expired {
		if protected[runID] {
			continue
		}
		if dirs, dirErr := s.mongoMonitorRunArtifactDirs(ctx, runID); dirErr == nil {
			for _, dir := range dirs {
				if artifactRoot == "" {
					continue
				}
				if rmErr := removeMonitorArtifactDirAtRootErr(artifactRoot, dir); rmErr != nil {
					result.DirFailures++
					log.Printf("[gateway] mongodb monitor retention run %s: remove artifact dir %s failed: %v", runID, dir, rmErr)
					continue
				}
				result.DirsRemoved++
			}
		}
		var itemsDeleted, runsDeleted int64
		txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
			itemsRes, err := runsCol.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "monitor_run_item"},
				{Key: "item.run_id", Value: runID},
			})
			if err != nil {
				return err
			}
			if _, err := s.Collection("run_item_artifacts").DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: mongoMonitorArtifactChunkKind},
				{Key: "run_id", Value: runID},
			}); err != nil {
				return err
			}
			runRes, err := runsCol.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "monitor_run"},
				{Key: "run.id", Value: runID},
				{Key: "run.status", Value: bson.D{{Key: "$ne", Value: "running"}}},
			})
			if err != nil {
				return err
			}
			itemsDeleted = itemsRes.DeletedCount
			runsDeleted = runRes.DeletedCount
			return nil
		})
		if txErr != nil {
			log.Printf("[gateway] mongodb monitor retention run %s: delete failed: %v", runID, txErr)
			continue
		}
		result.ItemsDeleted += itemsDeleted
		result.RunsDeleted += int(runsDeleted)
	}
	if cutoffMs := policy.artifactCutoffMs(now); cutoffMs > 0 {
		if _, err := runsCol.DeleteMany(ctx, bson.D{
			{Key: "kind", Value: "monitor_resource_snapshot"},
			{Key: "snap.collected_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		}); err != nil {
			log.Printf("[gateway] mongodb monitor retention: snapshot prune failed: %v", err)
		}
	}
	if cutoffMs := policy.metricCutoffMs(now); cutoffMs > 0 {
		res, err := s.Collection("observations").DeleteMany(ctx, bson.D{
			{Key: "kind", Value: "inspection_metric_point"},
			{Key: "observed_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		})
		if err != nil {
			log.Printf("[gateway] mongodb monitor retention: metric prune failed: %v", err)
		} else {
			result.MetricsDeleted = res.DeletedCount
		}
	}
	return result
}

func (s *MongoGatewayStore) mongoProtectedMonitorRuns(ctx context.Context, keepRuns int) (map[string]bool, error) {
	if keepRuns <= 0 {
		keepRuns = defaultMonitorArtifactKeepRuns
	}
	protected := map[string]bool{}
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_run"}},
		options.Find().
			SetSort(bson.D{{Key: "run.started_at_ms", Value: -1}, {Key: "run.id", Value: -1}}).
			SetProjection(bson.D{
				{Key: "run.id", Value: 1},
				{Key: "run.schedule_id", Value: 1},
				{Key: "run.status", Value: 1},
			}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	perSchedule := map[string]int{}
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if doc.Run.Status == "running" {
			protected[doc.Run.ID] = true
			continue
		}
		if perSchedule[doc.Run.ScheduleID] < keepRuns {
			protected[doc.Run.ID] = true
			perSchedule[doc.Run.ScheduleID]++
		}
	}
	return protected, cursor.Err()
}

func (s *MongoGatewayStore) mongoExpiredMonitorRunIDs(ctx context.Context, cutoffMs int64, limit int) ([]string, error) {
	if cutoffMs <= 0 {
		return nil, nil
	}
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run"},
			{Key: "run.started_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
			{Key: "run.status", Value: bson.D{{Key: "$ne", Value: "running"}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "run.started_at_ms", Value: -1}, {Key: "run.id", Value: -1}}).
			SetLimit(int64(limit)).
			SetProjection(bson.D{{Key: "run.id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var ids []string
	for cursor.Next(ctx) {
		var doc mongoRunsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if doc.Run.ID != "" {
			ids = append(ids, doc.Run.ID)
		}
	}
	return ids, cursor.Err()
}

func (s *MongoGatewayStore) mongoMonitorRunArtifactDirs(ctx context.Context, runID string) ([]string, error) {
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "monitor_run_item"},
			{Key: "item.run_id", Value: runID},
		},
		options.Find().SetProjection(bson.D{{Key: "item.artifact_dir", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	seen := map[string]bool{}
	var dirs []string
	for cursor.Next(ctx) {
		var doc struct {
			Item struct {
				ArtifactDir string `bson:"artifact_dir"`
			} `bson:"item"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		dir := strings.TrimSpace(doc.Item.ArtifactDir)
		if dir != "" && !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs, cursor.Err()
}

// Keep unused imports check clean if sort/log/hmac/bcrypt are all used.
var (
	_ = log.Printf
	_ = sort.Strings
	_ = hmac.Equal
	_ = bcrypt.DefaultCost
)
