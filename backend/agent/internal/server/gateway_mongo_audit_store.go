package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const gatewayMongoAuditSeqDocID = "audit_event_seq"

type mongoAuditStartDoc struct {
	ID         int64
	Doc        bson.D
	StartedAt  time.Time
	Normalized AuditEvent
}

func prepareMongoAuditStartDoc(id int64, event AuditEvent) (mongoAuditStartDoc, error) {
	if id <= 0 {
		return mongoAuditStartDoc{}, errors.New("gateway_mongodb_audit_id_invalid")
	}
	if event.StartedAt.IsZero() {
		event.StartedAt = time.Now().UTC()
	}
	scopeJSON, err := credentialAuditScopeJSON(event.Scope)
	if err != nil {
		return mongoAuditStartDoc{}, err
	}
	startedUTC := event.StartedAt.UTC()
	startedText := formatTime(startedUTC)
	username := sanitizeAuditUsername(event.Username)
	tokenName := sanitizeAuditTokenName(event.TokenName)
	clientIP := sanitizeAuditClientIP(event.ClientIP)
	userAgent := sanitizeAuditUserAgent(event.UserAgent)
	commandSummary := strings.ToValidUTF8(event.CommandSummary, "\uFFFD")
	status := firstNonEmpty(event.Status, "running")
	model := strings.TrimSpace(event.Model)

	doc := bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: startedText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: event.Cluster},
			{Key: "instance", Value: event.Instance},
		}},
		{Key: "audit", Value: bson.D{
			{Key: "id", Value: id},
			{Key: "user_id", Value: event.UserID},
			{Key: "username", Value: username},
			{Key: "token_id", Value: event.TokenID},
			{Key: "token_name", Value: tokenName},
			{Key: "client_ip", Value: clientIP},
			{Key: "user_agent", Value: userAgent},
			{Key: "cluster", Value: event.Cluster},
			{Key: "instance", Value: event.Instance},
			{Key: "credential_id", Value: event.CredentialID},
			{Key: "credential_version_id", Value: event.VersionID},
			{Key: "credential_grant_id", Value: event.GrantID},
			{Key: "scope_json", Value: scopeJSON},
			{Key: "resource_version", Value: event.ResourceVersion},
			{Key: "digest", Value: event.Digest},
			{Key: "correlation_id", Value: event.CorrelationID},
			{Key: "action", Value: string(event.Action)},
			{Key: "session", Value: event.Session},
			{Key: "command_summary", Value: commandSummary},
			{Key: "status", Value: status},
			{Key: "model", Value: model},
			{Key: "error", Value: ""},
			{Key: "tail", Value: ""},
			{Key: "ended_at", Value: ""},
			{Key: "started_at_ms", Value: startedUTC.UnixMilli()},
			{Key: "started_at", Value: startedText},
		}},
	}
	return mongoAuditStartDoc{
		ID:         id,
		Doc:        doc,
		StartedAt:  startedUTC,
		Normalized: event,
	}, nil
}

func prepareMongoAuditFinishUpdate(finish AuditFinish) (AuditFinish, bson.D, error) {
	finish = normalizeAuditFinishDefaults(finish)
	scopeJSON, err := credentialAuditScopeJSON(finish.Scope)
	if err != nil {
		return AuditFinish{}, nil, err
	}
	cleanError := strings.ToValidUTF8(utf8Tail(redactSecretText(finish.Error), 1200), "\uFFFD")
	cleanTail := strings.ToValidUTF8(trimTail(finish.Tail, 8192), "\uFFFD")
	model := strings.TrimSpace(finish.Model)
	totalTokens := finish.TotalTokens
	if totalTokens == 0 && (finish.InputTokens > 0 || finish.OutputTokens > 0) {
		totalTokens = finish.InputTokens + finish.OutputTokens
	}
	endedText := formatTime(finish.EndedAt.UTC())

	setFields := bson.D{
		{Key: "status", Value: finish.Status},
		{Key: "updated_at", Value: endedText},
		{Key: "audit.status", Value: finish.Status},
		{Key: "audit.error", Value: cleanError},
		{Key: "audit.tail", Value: cleanTail},
		{Key: "audit.bytes_in", Value: finish.BytesIn},
		{Key: "audit.bytes_out", Value: finish.BytesOut},
		{Key: "audit.ended_at", Value: endedText},
	}
	if model != "" {
		setFields = append(setFields, bson.E{Key: "audit.model", Value: model})
	}
	if finish.InputTokens > 0 {
		setFields = append(setFields, bson.E{Key: "audit.input_tokens", Value: finish.InputTokens})
	}
	if finish.OutputTokens > 0 {
		setFields = append(setFields, bson.E{Key: "audit.output_tokens", Value: finish.OutputTokens})
	}
	if totalTokens > 0 {
		setFields = append(setFields, bson.E{Key: "audit.total_tokens", Value: totalTokens})
	}
	if finish.CommandSummary != "" {
		setFields = append(setFields, bson.E{Key: "audit.command_summary", Value: strings.ToValidUTF8(finish.CommandSummary, "\uFFFD")})
	}
	if finish.Cluster != "" {
		setFields = append(setFields, bson.E{Key: "target.cluster", Value: finish.Cluster}, bson.E{Key: "audit.cluster", Value: finish.Cluster})
	}
	if finish.Instance != "" {
		setFields = append(setFields, bson.E{Key: "target.instance", Value: finish.Instance}, bson.E{Key: "audit.instance", Value: finish.Instance})
	}
	if finish.VersionID != "" {
		setFields = append(setFields, bson.E{Key: "audit.credential_version_id", Value: finish.VersionID})
	}
	if finish.GrantID != "" {
		setFields = append(setFields, bson.E{Key: "audit.credential_grant_id", Value: finish.GrantID})
	}
	if scopeJSON != "" {
		setFields = append(setFields, bson.E{Key: "audit.scope_json", Value: scopeJSON})
	}
	if finish.ResourceVersion != "" {
		setFields = append(setFields, bson.E{Key: "audit.resource_version", Value: finish.ResourceVersion})
	}
	if finish.Digest != "" {
		setFields = append(setFields, bson.E{Key: "audit.digest", Value: finish.Digest})
	}
	return finish, bson.D{{Key: "$set", Value: setFields}}, nil
}

func (s *MongoGatewayStore) nextAuditEventID(ctx context.Context) (int64, error) {
	if s == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	db := s.database
	if db == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	var seq struct {
		Seq int64 `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().
		SetUpsert(true).
		SetReturnDocument(options.After)
	err := db.Collection(gatewayMongoSchemaCollection).FindOneAndUpdate(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoAuditSeqDocID}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: int64(1)}}},
			{Key: "$set", Value: bson.D{
				{Key: "kind", Value: "audit_seq"},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}},
		},
		opts,
	).Decode(&seq)
	if err != nil {
		return 0, fmt.Errorf("gateway_mongodb_audit_seq_failed: %w", err)
	}
	if seq.Seq <= 0 {
		return 0, errors.New("gateway_mongodb_audit_seq_invalid")
	}
	return seq.Seq, nil
}

func (s *MongoGatewayStore) StartAudit(event AuditEvent) (int64, error) {
	if s == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	db := s.database
	if db == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	id, err := s.nextAuditEventID(ctx)
	if err != nil {
		return 0, err
	}
	prepared, err := prepareMongoAuditStartDoc(id, event)
	if err != nil {
		return 0, err
	}
	if _, err := db.Collection("audit_events").InsertOne(ctx, prepared.Doc); err != nil {
		return 0, fmt.Errorf("gateway_mongodb_audit_insert_failed: %w", err)
	}
	return id, nil
}

func (s *MongoGatewayStore) FinishAudit(id int64, finish AuditFinish) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.finishAuditInContext(ctx, id, finish)
}

func (s *MongoGatewayStore) finishAuditInContext(ctx context.Context, id int64, finish AuditFinish) error {
	if id == 0 {
		return nil
	}
	if id < 0 {
		return errors.New("gateway_mongodb_audit_id_invalid")
	}
	if s == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	db := s.database
	if db == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	normalized, updateDoc, err := prepareMongoAuditFinishUpdate(finish)
	if err != nil {
		return err
	}

	res, err := db.Collection("audit_events").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.id", Value: id},
			{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{"running", "executing"}}}},
		},
		updateDoc,
	)
	if err != nil {
		return fmt.Errorf("gateway_mongodb_audit_finish_failed: %w", err)
	}
	if res.MatchedCount == 1 {
		return nil
	}

	var existing struct {
		Status string `bson:"status"`
	}
	err = db.Collection("audit_events").FindOne(ctx, bson.D{{Key: "kind", Value: "audit_event"}, {Key: "audit.id", Value: id}}).Decode(&existing)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return fmt.Errorf("gateway_mongodb_audit_not_found: audit-%d", id)
	}
	if err != nil {
		return fmt.Errorf("gateway_mongodb_audit_lookup_failed: %w", err)
	}
	if existing.Status == "running" || existing.Status == "executing" {
		return fmt.Errorf("gateway_mongodb_audit_not_transitioned: audit-%d", id)
	}
	if existing.Status != normalized.Status {
		return fmt.Errorf("%w: audit-%d is %s, requested %s", errAuditTerminalConflict, id, existing.Status, normalized.Status)
	}
	return nil
}

var _ auditPersistence = (*MongoGatewayStore)(nil)
