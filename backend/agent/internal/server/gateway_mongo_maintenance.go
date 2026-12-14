package server

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// PurgeLocalAuditStore deletes completed audit rows older than before on a
// MongoDB GatewayRuntimeStore using the local OS uid as the receipt actor.
func PurgeLocalAuditStore(store GatewayRuntimeStore, before time.Time) (int64, error) {
	typed, ok := asMongoGatewayStore(store)
	if !ok {
		return 0, errors.New("audit_purge_backend_unsupported")
	}
	if typed.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	actor := fmt.Sprintf("local:uid:%d", os.Geteuid())
	result, err := typed.purgeMongoAuditBefore(TokenAuth{UserID: actor, UserName: actor}, before)
	return result.Deleted, err
}

// ReclaimStoreTables validates reclaimable table names on MongoDB (WiredTiger
// reclaims deleted space asynchronously without an offline VACUUM).
func ReclaimStoreTables(ctx context.Context, store GatewayRuntimeStore, tables ...string) error {
	typed, ok := asMongoGatewayStore(store)
	if !ok {
		return errors.New("storage_reclaim_backend_unsupported")
	}
	if typed.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	for _, t := range tables {
		if !reclaimableGatewayTables[strings.TrimSpace(t)] {
			return fmt.Errorf("reclaim_table_not_allowed: %q", t)
		}
	}
	return ctx.Err()
}

// PreviewStoreSecretRotation previews secret key rotation on a MongoDB store.
func PreviewStoreSecretRotation(ctx context.Context, store GatewayRuntimeStore) (SecretRotationPreview, error) {
	typed, ok := asMongoGatewayStore(store)
	if !ok {
		return SecretRotationPreview{}, errors.New("secret_rotation_backend_unsupported")
	}
	return mongoSecretRotator{store: typed}.preview(ctx)
}

// RotateStoreSecretKey rotates the encryption master key on a MongoDB store.
func RotateStoreSecretKey(ctx context.Context, store GatewayRuntimeStore, opts SecretRotationOptions) (SecretRotationReport, error) {
	typed, ok := asMongoGatewayStore(store)
	if !ok {
		return SecretRotationReport{}, errors.New("secret_rotation_backend_unsupported")
	}
	return mongoSecretRotator{store: typed}.rotate(ctx, opts)
}

type mongoSecretRotator struct {
	store *MongoGatewayStore
}

// preview counts the MongoDB credential payloads rotate would rewrite without
// mutating any document.
func (r mongoSecretRotator) preview(ctx context.Context) (SecretRotationPreview, error) {
	s := r.store
	var preview SecretRotationPreview
	if s == nil || s.database == nil {
		return preview, errors.New("gateway_mongodb_store_uninitialized")
	}
	ring, err := secretKeyRingFromEnv()
	if err != nil {
		return preview, err
	}
	rows, err := r.loadPayloadRows(ctx)
	if err != nil {
		return preview, err
	}
	for _, row := range rows {
		present, requiresPrevious, err := classifySecretPayload(ring, row)
		if err != nil {
			return preview, err
		}
		if !present {
			continue
		}
		if requiresPrevious {
			if row.table == secretRotationTableVault {
				preview.MachineLoginVault++
			} else {
				preview.CredentialVersions++
			}
		} else {
			preview.AlreadyPrimary++
		}
	}
	return preview, nil
}

// rotate re-encrypts all MongoDB credential payloads under the primary
// DOOPS_GATEWAY_SECRET_KEY in bounded transactions, verifies no payload still
// requires the previous key, and advances system_state/secret_key_marker.
func (r mongoSecretRotator) rotate(ctx context.Context, opts SecretRotationOptions) (SecretRotationReport, error) {
	s := r.store
	var report SecretRotationReport
	if s == nil || s.database == nil {
		return report, errors.New("gateway_mongodb_store_uninitialized")
	}
	ring, err := secretKeyRingFromEnv()
	if err != nil {
		return report, err
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultSecretRotationBatchSize
	}

	allRows, err := r.loadPayloadRows(ctx)
	if err != nil {
		return report, err
	}
	var credRows, vaultRows []secretPayloadRow
	for _, row := range allRows {
		if row.table == secretRotationTableVault {
			vaultRows = append(vaultRows, row)
		} else {
			credRows = append(credRows, row)
		}
	}

	batch := 0
	for _, group := range []struct {
		rows    []secretPayloadRow
		counter *int
	}{
		{credRows, &report.CredentialVersions},
		{vaultRows, &report.MachineLoginVault},
	} {
		for offset := 0; offset < len(group.rows); offset += batchSize {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			end := offset + batchSize
			if end > len(group.rows) {
				end = len(group.rows)
			}
			chunk := group.rows[offset:end]
			if opts.BeforeBatchRewrite != nil {
				if err := opts.BeforeBatchRewrite(batch + 1); err != nil {
					return report, err
				}
			}
			rewritten, skipped, already, err := r.rewritePayloadBatch(ctx, ring, chunk)
			*group.counter += rewritten
			report.Skipped += skipped
			report.AlreadyPrimary += already
			if err != nil {
				return report, err
			}
			batch++
			if opts.AfterBatchCommit != nil {
				if err := opts.AfterBatchCommit(batch); err != nil {
					return report, err
				}
			}
		}
	}

	// Self-check: verify zero payloads still depend on the previous key before
	// moving secret_key_marker.
	checkRows, err := r.loadPayloadRows(ctx)
	if err != nil {
		return report, err
	}
	pending := 0
	for _, row := range checkRows {
		present, requiresPrevious, err := classifySecretPayload(ring, row)
		if err != nil {
			return report, err
		}
		if present && requiresPrevious {
			pending++
		}
	}
	if pending != 0 {
		return report, fmt.Errorf("%w: %d stored payloads", ErrSecretRotationIncomplete, pending)
	}
	if opts.BeforeMarkerCommit != nil {
		if err := opts.BeforeMarkerCommit(); err != nil {
			return report, err
		}
	}
	if err := r.commitKeyMarker(ctx); err != nil {
		return report, err
	}
	return report, nil
}

func (r mongoSecretRotator) loadPayloadRows(ctx context.Context) ([]secretPayloadRow, error) {
	s := r.store
	credsColl := s.Collection("credentials")

	// Load credential metadata for scope/type lookup.
	credMeta := map[string]mongoCredentialRecord{}
	cur, err := credsColl.Find(ctx, bson.D{{Key: "kind", Value: "credential"}})
	if err != nil {
		return nil, err
	}
	for cur.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := cur.Decode(&doc); err != nil {
			_ = cur.Close(ctx)
			return nil, err
		}
		if doc.Credential.ID != "" {
			credMeta[doc.Credential.ID] = doc.Credential
		}
	}
	if err := cur.Err(); err != nil {
		_ = cur.Close(ctx)
		return nil, err
	}
	_ = cur.Close(ctx)

	// Load machine login account bindings (read-only) for vault AAD resolution.
	vaultByVersion := map[string]mongoMachineLoginAccountRecord{}
	vaultCur, err := credsColl.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_account"}})
	if err != nil {
		return nil, err
	}
	for vaultCur.Next(ctx) {
		var doc struct {
			Account mongoMachineLoginAccountRecord `bson:"account"`
		}
		if err := vaultCur.Decode(&doc); err != nil {
			_ = vaultCur.Close(ctx)
			return nil, err
		}
		if doc.Account.VersionID != "" {
			vaultByVersion[doc.Account.VersionID] = doc.Account
		}
	}
	if err := vaultCur.Err(); err != nil {
		_ = vaultCur.Close(ctx)
		return nil, err
	}
	_ = vaultCur.Close(ctx)

	// Load all non-empty credential_version documents in version.id order.
	verCur, err := credsColl.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.payload_ciphertext", Value: bson.D{{Key: "$ne", Value: ""}}},
		},
		options.Find().SetSort(bson.D{{Key: "version.id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer verCur.Close(ctx)

	var out []secretPayloadRow
	for verCur.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := verCur.Decode(&doc); err != nil {
			return nil, err
		}
		meta, ok := credMeta[doc.Version.CredentialID]
		if !ok {
			continue
		}
		if meta.Scope == string(machineVaultScope) {
			acct, hasAcct := vaultByVersion[doc.Version.ID]
			if !hasAcct {
				continue
			}
			out = append(out, secretPayloadRow{
				table:        secretRotationTableVault,
				versionID:    doc.Version.ID,
				credentialID: doc.Version.CredentialID,
				assetID:      acct.AssetID,
				username:     acct.Username,
				ciphertext:   doc.Version.PayloadCiphertext,
				digest:       doc.Version.PayloadDigest,
			})
			continue
		}
		out = append(out, secretPayloadRow{
			table:          secretRotationTableCredentialVersions,
			versionID:      doc.Version.ID,
			credentialID:   doc.Version.CredentialID,
			credentialType: CredentialType(meta.Type),
			ciphertext:     doc.Version.PayloadCiphertext,
			digest:         doc.Version.PayloadDigest,
		})
	}
	if err := verCur.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r mongoSecretRotator) rewritePayloadBatch(ctx context.Context, ring secretKeyRing, rows []secretPayloadRow) (rewritten, skipped, already int, err error) {
	s := r.store
	credsColl := s.Collection("credentials")
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		rewritten, skipped, already = 0, 0, 0
		for _, row := range rows {
			if err := txCtx.Err(); err != nil {
				return err
			}
			prefix, aad := secretPayloadAAD(row)
			raw, err := decodeSecretEnvelope(row.ciphertext, prefix)
			if err != nil {
				return err
			}
			if raw == nil {
				continue
			}
			if _, err := openSecretEnvelopeRaw(ring.primary, raw, aad); err == nil {
				already++
				continue
			}
			plain, err := openSecretEnvelopeRaw(ring.previous, raw, aad)
			if err != nil {
				return fmt.Errorf("%w: table %s", ErrSecretRotationPayload, row.table)
			}
			next, err := encryptSecretEnvelope(plain, aad, prefix)
			discardSecret(plain)
			if err != nil {
				return err
			}
			res, err := credsColl.UpdateOne(txCtx, bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.id", Value: row.versionID},
				{Key: "version.payload_ciphertext", Value: row.ciphertext},
			}, bson.D{
				{Key: "$set", Value: bson.D{
					{Key: "version.payload_ciphertext", Value: next},
					{Key: "updated_at", Value: formatTime(time.Now().UTC())},
				}},
			})
			if err != nil {
				return err
			}
			if res.MatchedCount == 0 {
				skipped++
				continue
			}
			rewritten++
		}
		return nil
	})
	return rewritten, skipped, already, err
}

func (r mongoSecretRotator) commitKeyMarker(ctx context.Context) error {
	s := r.store
	mac, err := secretKeyMACFromEnv()
	if err != nil {
		return err
	}
	nowText := formatTime(time.Now().UTC())
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		_, err := s.Collection(gatewayMongoSchemaCollection).UpdateOne(
			txCtx,
			bson.D{{Key: "_id", Value: gatewayMongoSecretKeyMarkerID}},
			bson.D{
				{Key: "$set", Value: bson.D{
					{Key: "kind", Value: "secret_key_marker"},
					{Key: "key_mac", Value: mac},
					{Key: "updated_at", Value: nowText},
				}},
				{Key: "$setOnInsert", Value: bson.D{
					{Key: "_id", Value: gatewayMongoSecretKeyMarkerID},
					{Key: "created_at", Value: nowText},
				}},
			},
			options.UpdateOne().SetUpsert(true),
		)
		return err
	})
}

func exportMongoAuditEventsGzip(ctx context.Context, store *MongoGatewayStore, destPath string, cutoff time.Time, includeUnresolved bool) (auditExportSectionSummary, error) {
	if store == nil || store.database == nil {
		return auditExportSectionSummary{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_open_failed: %w", err)
	}
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	bw := bufio.NewWriterSize(gz, 256<<10)

	excludedStatuses := bson.A{"running", "executing", "outcome_unknown"}
	if includeUnresolved {
		excludedStatuses = bson.A{"running", "executing"}
	}
	cutoffMs := cutoff.UTC().UnixMilli()
	filter := bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.started_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		{Key: "audit.action", Value: bson.D{{Key: "$ne", Value: "audit:purge"}}},
		{Key: "status", Value: bson.D{{Key: "$nin", Value: excludedStatuses}}},
	}

	cur, err := store.Collection("audit_events").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "audit.id", Value: 1}}),
	)
	if err != nil {
		cleanupTmp()
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_query_failed: %w", err)
	}
	defer cur.Close(ctx)

	// Load agent_resource_audit attachments indexed by manifest.audit_id so
	// exported JSONL lines preserve _resource_audit evidence parity.
	resAuditByID := map[int64]map[string]any{}
	if rCur, rErr := store.Collection("audit_events").Find(ctx, bson.D{
		{Key: "kind", Value: "agent_resource_audit"},
	}); rErr == nil {
		for rCur.Next(ctx) {
			var doc mongoAgentResourceAuditDoc
			if rCur.Decode(&doc) == nil && doc.Manifest.AuditID > 0 {
				refs := doc.Manifest.ResourceRefs
				if refs == nil {
					refs = []string{}
				}
				refsJSON, _ := json.Marshal(refs)
				resAuditByID[doc.Manifest.AuditID] = map[string]any{
					"manifest_revision":  doc.Manifest.ManifestRevision,
					"resource_refs":      refs,
					"resource_refs_json": string(refsJSON),
				}
			}
		}
		_ = rCur.Close(ctx)
	}

	var minID, maxID, totalRows, resourceMap int64
	for cur.Next(ctx) {
		var wrapper struct {
			Audit bson.M `bson:"audit"`
		}
		if err := cur.Decode(&wrapper); err != nil {
			cleanupTmp()
			return auditExportSectionSummary{}, fmt.Errorf("audit_export_scan_failed: %w", err)
		}
		if wrapper.Audit == nil {
			continue
		}
		rowID := exportInt64(wrapper.Audit["id"])
		if ra, ok := resAuditByID[rowID]; ok {
			wrapper.Audit["_resource_audit"] = ra
			resourceMap++
		}
		line, err := json.Marshal(wrapper.Audit)
		if err != nil {
			cleanupTmp()
			return auditExportSectionSummary{}, fmt.Errorf("audit_export_marshal_failed: %w", err)
		}
		if _, err := bw.Write(line); err != nil {
			cleanupTmp()
			return auditExportSectionSummary{}, fmt.Errorf("audit_export_write_failed: %w", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			cleanupTmp()
			return auditExportSectionSummary{}, fmt.Errorf("audit_export_write_failed: %w", err)
		}
		if minID == 0 || rowID < minID {
			minID = rowID
		}
		if rowID > maxID {
			maxID = rowID
		}
		totalRows++
	}
	if err := cur.Err(); err != nil {
		cleanupTmp()
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_rows_failed: %w", err)
	}

	if err := bw.Flush(); err != nil {
		cleanupTmp()
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_flush_failed: %w", err)
	}
	if err := gz.Close(); err != nil {
		cleanupTmp()
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_gzip_close_failed: %w", err)
	}
	if err := f.Sync(); err != nil {
		cleanupTmp()
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_fsync_failed: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_close_failed: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return auditExportSectionSummary{}, fmt.Errorf("audit_export_rename_failed: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if err := writeSHA256Sidecar(destPath, digest); err != nil {
		return auditExportSectionSummary{}, err
	}
	return auditExportSectionSummary{
		File:        filepath.Base(destPath),
		Rows:        totalRows,
		MinID:       minID,
		MaxID:       maxID,
		ResourceMap: resourceMap,
		Bytes:       cw.n,
		SHA256:      digest,
	}, nil
}

func exportMongoPlatformEventsGzip(ctx context.Context, store *MongoGatewayStore, destPath string, cutoff time.Time) (platformEventExportSummary, error) {
	if store == nil || store.database == nil {
		return platformEventExportSummary{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	activeEvents, err := activeMongoOutboxEventIDs(ctx, store)
	if err != nil {
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_active_failed: %w", err)
	}

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_open_failed: %w", err)
	}
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	bw := bufio.NewWriterSize(gz, 256<<10)

	cutoffMs := cutoff.UTC().UnixMilli()
	cur, err := store.Collection("outbox").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "event"},
			{Key: "event.occurred_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		},
		options.Find().SetSort(bson.D{{Key: "event.occurred_at_ms", Value: 1}, {Key: "event.id", Value: 1}}),
	)
	if err != nil {
		cleanupTmp()
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_query_failed: %w", err)
	}
	defer cur.Close(ctx)

	var totalRows, maxOccurredMs int64
	var maxID string
	for cur.Next(ctx) {
		var wrapper struct {
			Event mongoPlatformEventRecord `bson:"event"`
		}
		if err := cur.Decode(&wrapper); err != nil {
			cleanupTmp()
			return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_scan_failed: %w", err)
		}
		ev := wrapper.Event
		if ev.ID == "" || activeEvents[ev.ID] {
			continue
		}
		line, err := json.Marshal(map[string]any{
			"id":              ev.ID,
			"idempotency_key": ev.IdempotencyKey,
			"type":            ev.Type,
			"body_json":       ev.BodyJSON,
			"occurred_at_ms":  ev.OccurredAtMs,
			"occurred_at":     ev.OccurredAt,
			"actor_user_id":   ev.ActorUserID,
			"cluster":         ev.Cluster,
			"instance":        ev.Instance,
			"correlation_id":  ev.CorrelationID,
			"created_at":      ev.CreatedAt,
		})
		if err != nil {
			cleanupTmp()
			return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_marshal_failed: %w", err)
		}
		if _, err := bw.Write(line); err != nil {
			cleanupTmp()
			return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_write_failed: %w", err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			cleanupTmp()
			return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_write_failed: %w", err)
		}
		if ev.OccurredAtMs > maxOccurredMs || (ev.OccurredAtMs == maxOccurredMs && ev.ID > maxID) {
			maxOccurredMs = ev.OccurredAtMs
			maxID = ev.ID
		}
		totalRows++
	}
	if err := cur.Err(); err != nil {
		cleanupTmp()
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_rows_failed: %w", err)
	}

	if err := bw.Flush(); err != nil {
		cleanupTmp()
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_flush_failed: %w", err)
	}
	if err := gz.Close(); err != nil {
		cleanupTmp()
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_gzip_close_failed: %w", err)
	}
	if err := f.Sync(); err != nil {
		cleanupTmp()
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_fsync_failed: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_close_failed: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return platformEventExportSummary{}, fmt.Errorf("audit_export_platform_rename_failed: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if err := writeSHA256Sidecar(destPath, digest); err != nil {
		return platformEventExportSummary{}, err
	}
	return platformEventExportSummary{
		File:          filepath.Base(destPath),
		Rows:          totalRows,
		MaxOccurredMs: maxOccurredMs,
		MaxID:         maxID,
		Bytes:         cw.n,
		SHA256:        digest,
	}, nil
}

func activeMongoOutboxEventIDs(ctx context.Context, store *MongoGatewayStore) (map[string]bool, error) {
	active := map[string]bool{}
	cur, err := store.Collection("outbox").Find(ctx, bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "delivery.status", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "delivering"}}}},
	})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var wrapper struct {
			Delivery struct {
				EventID string `bson:"event_id"`
			} `bson:"delivery"`
		}
		if err := cur.Decode(&wrapper); err != nil {
			return nil, err
		}
		if wrapper.Delivery.EventID != "" {
			active[wrapper.Delivery.EventID] = true
		}
	}
	return active, cur.Err()
}

func purgeExportedMongoAuditRows(ctx context.Context, store *MongoGatewayStore, cutoff time.Time, maxID int64, includeUnresolved bool, archiveSHA256, cosKey string) (deleted int64, batches int, receiptID int64, err error) {
	actor := fmt.Sprintf("local:uid:%d", os.Geteuid())
	receiptID, err = store.StartAudit(AuditEvent{
		UserID:         actor,
		Username:       sanitizeAuditUsername(actor),
		Action:         GatewayAction("audit:purge"),
		Status:         "running",
		CommandSummary: fmt.Sprintf("audit export purge before %s max_id=%d", formatTime(cutoff.UTC()), maxID),
	})
	if err != nil {
		return 0, 0, 0, err
	}
	excludedStatuses := bson.A{"running", "executing", "outcome_unknown"}
	if includeUnresolved {
		excludedStatuses = bson.A{"running", "executing"}
	}
	cutoffMs := cutoff.UTC().UnixMilli()
	res, delErr := store.Collection("audit_events").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "audit.id", Value: bson.D{{Key: "$lte", Value: maxID}, {Key: "$ne", Value: receiptID}}},
		{Key: "audit.started_at_ms", Value: bson.D{{Key: "$lt", Value: cutoffMs}}},
		{Key: "audit.action", Value: bson.D{{Key: "$ne", Value: "audit:purge"}}},
		{Key: "status", Value: bson.D{{Key: "$nin", Value: excludedStatuses}}},
	})
	if delErr != nil {
		_ = store.FinishAudit(receiptID, AuditFinish{Status: "error", Error: delErr.Error(), EndedAt: time.Now().UTC()})
		return 0, 0, receiptID, delErr
	}
	deleted = res.DeletedCount
	if deleted > 0 {
		batches = 1
	}
	tailRaw, _ := json.Marshal(auditExportPurgeReceiptTail{
		Before:            formatTime(cutoff.UTC()),
		Deleted:           deleted,
		Batches:           batches,
		ArchiveSHA256:     archiveSHA256,
		COSKey:            cosKey,
		IncludeUnresolved: includeUnresolved,
	})
	if finishErr := store.FinishAudit(receiptID, AuditFinish{
		Status:  "success",
		Tail:    string(tailRaw),
		EndedAt: time.Now().UTC(),
	}); finishErr != nil {
		return deleted, batches, receiptID, finishErr
	}
	return deleted, batches, receiptID, nil
}

func purgeExportedMongoPlatformEvents(ctx context.Context, store *MongoGatewayStore, maxOccurredMs int64, maxID string) (eventsDeleted, deliveriesDeleted int64, err error) {
	active, err := activeMongoOutboxEventIDs(ctx, store)
	if err != nil {
		return 0, 0, err
	}
	cur, err := store.Collection("outbox").Find(ctx, bson.D{
		{Key: "kind", Value: "event"},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "event.occurred_at_ms", Value: bson.D{{Key: "$lt", Value: maxOccurredMs}}}},
			bson.D{
				{Key: "event.occurred_at_ms", Value: maxOccurredMs},
				{Key: "event.id", Value: bson.D{{Key: "$lte", Value: maxID}}},
			},
		}},
	})
	if err != nil {
		return 0, 0, err
	}
	var ids []string
	for cur.Next(ctx) {
		var wrapper struct {
			Event struct {
				ID string `bson:"id"`
			} `bson:"event"`
		}
		if err := cur.Decode(&wrapper); err != nil {
			_ = cur.Close(ctx)
			return 0, 0, err
		}
		if wrapper.Event.ID != "" && !active[wrapper.Event.ID] {
			ids = append(ids, wrapper.Event.ID)
		}
	}
	if err := cur.Err(); err != nil {
		_ = cur.Close(ctx)
		return 0, 0, err
	}
	_ = cur.Close(ctx)
	if len(ids) == 0 {
		return 0, 0, nil
	}
	delDeliveries, err := store.Collection("outbox").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "delivery"},
		{Key: "delivery.event_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "delivery.status", Value: bson.D{{Key: "$nin", Value: bson.A{"pending", "delivering"}}}},
	})
	if err != nil {
		return 0, 0, err
	}
	delEvents, err := store.Collection("outbox").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "event"},
		{Key: "event.id", Value: bson.D{{Key: "$in", Value: ids}}},
	})
	if err != nil {
		return 0, delDeliveries.DeletedCount, err
	}
	return delEvents.DeletedCount, delDeliveries.DeletedCount, nil
}

func backupMongoCollectionsTarGz(ctx context.Context, store *MongoGatewayStore, destPath string, excluded map[string]bool) (storeBackupArchiveInfo, []storeBackupTableSummary, int64, error) {
	if store == nil || store.database == nil {
		return storeBackupArchiveInfo{}, nil, 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	collNames := make([]string, 0, len(gatewayMongoAggregateCollections))
	for name := range gatewayMongoAggregateCollections {
		if excluded[name] {
			continue
		}
		collNames = append(collNames, name)
	}
	sort.Strings(collNames)

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_open_failed: %w", err)
	}
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	tw := tar.NewWriter(gz)

	var summaries []storeBackupTableSummary
	var totalRows int64
	now := time.Now().UTC()

	for _, name := range collNames {
		collTmp, err := os.CreateTemp(filepath.Dir(destPath), ".collection-"+name+"-")
		if err != nil {
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_table_tmp_failed: collection=%s: %w", name, err)
		}
		collTmpPath := collTmp.Name()
		collHasher := sha256.New()
		collCW := &countingWriter{w: io.MultiWriter(collTmp, collHasher)}
		collBW := bufio.NewWriterSize(collCW, 128<<10)

		cur, err := store.Collection(name).Find(ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_query_failed: collection=%s: %w", name, err)
		}
		var rowCount int64
		for cur.Next(ctx) {
			extJSON, err := bson.MarshalExtJSON(cur.Current, false, false)
			if err != nil {
				_ = cur.Close(ctx)
				_ = collTmp.Close()
				_ = os.Remove(collTmpPath)
				cleanupTmp()
				return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_marshal_failed: collection=%s: %w", name, err)
			}
			if _, err := collBW.Write(extJSON); err != nil {
				_ = cur.Close(ctx)
				_ = collTmp.Close()
				_ = os.Remove(collTmpPath)
				cleanupTmp()
				return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_write_failed: collection=%s: %w", name, err)
			}
			if err := collBW.WriteByte('\n'); err != nil {
				_ = cur.Close(ctx)
				_ = collTmp.Close()
				_ = os.Remove(collTmpPath)
				cleanupTmp()
				return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_write_failed: collection=%s: %w", name, err)
			}
			rowCount++
		}
		curErr := cur.Err()
		closeErr := cur.Close(ctx)
		if curErr != nil || closeErr != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			if curErr != nil {
				return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_rows_failed: collection=%s: %w", name, curErr)
			}
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_rows_close_failed: collection=%s: %w", name, closeErr)
		}
		if err := collBW.Flush(); err != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_flush_failed: collection=%s: %w", name, err)
		}
		if _, err := collTmp.Seek(0, io.SeekStart); err != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_seek_failed: collection=%s: %w", name, err)
		}
		hdr := &tar.Header{
			Name:    "tables/" + name + ".jsonl",
			Mode:    0600,
			Size:    collCW.n,
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_tar_header_failed: collection=%s: %w", name, err)
		}
		if _, err := io.Copy(tw, collTmp); err != nil {
			_ = collTmp.Close()
			_ = os.Remove(collTmpPath)
			cleanupTmp()
			return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_tar_copy_failed: collection=%s: %w", name, err)
		}
		_ = collTmp.Close()
		_ = os.Remove(collTmpPath)

		summaries = append(summaries, storeBackupTableSummary{
			Name:    name,
			Columns: []string{"_id", "kind", "document"},
			Rows:    rowCount,
			SHA256:  hex.EncodeToString(collHasher.Sum(nil)),
		})
		totalRows += rowCount
	}

	if err := tw.Close(); err != nil {
		cleanupTmp()
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_tar_close_failed: %w", err)
	}
	if err := gz.Close(); err != nil {
		cleanupTmp()
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_gzip_close_failed: %w", err)
	}
	if err := f.Sync(); err != nil {
		cleanupTmp()
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_fsync_failed: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_file_close_failed: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return storeBackupArchiveInfo{}, nil, 0, fmt.Errorf("store_backup_rename_failed: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if err := writeSHA256Sidecar(destPath, digest); err != nil {
		return storeBackupArchiveInfo{}, nil, 0, err
	}
	return storeBackupArchiveInfo{
		File:   filepath.Base(destPath),
		Bytes:  cw.n,
		SHA256: digest,
	}, summaries, totalRows, nil
}
