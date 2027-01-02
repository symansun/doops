package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/protocol"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	gatewayMongoAuditSeqDocID = "audit_event_seq"
	auditSeqBatchSize         = int64(1000)
)

// auditSeqAllocator leases contiguous ID blocks from system_state.audit_event_seq
// in batches of 1000 to eliminate per-event WriteConflict hotspots under high
// concurrency while preserving strictly increasing unique audit IDs across
// Gateway restarts and replicas.
type auditSeqAllocator struct {
	mu      sync.Mutex
	current int64
	limit   int64
}

func newAuditSeqAllocator() *auditSeqAllocator {
	return &auditSeqAllocator{}
}

func (a *auditSeqAllocator) Next(ctx context.Context, db *mongo.Database) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current < a.limit {
		a.current++
		return a.current, nil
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
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: auditSeqBatchSize}}},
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
	start := seq.Seq - auditSeqBatchSize + 1
	if start <= 0 {
		start = 1
	}
	a.current = start
	a.limit = seq.Seq
	return a.current, nil
}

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
	cleanError := strings.ToValidUTF8(agentserver.Utf8Tail(agentserver.RedactSecretText(finish.Error), 1200), "\uFFFD")
	cleanTail := strings.ToValidUTF8(protocol.UTF8HeadTail(finish.Tail, 8192, 3072, 5120, "\n... [truncated] ...\n"), "\uFFFD")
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
	if s.auditSeq != nil {
		return s.auditSeq.Next(ctx, db)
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

func isNoisyAuditSummaryForTargetContext(summary string) bool {
	s := strings.ToLower(strings.TrimSpace(summary))
	if s == "" {
		return false
	}
	if strings.Contains(s, "doops_terminal") && (strings.Contains(s, "op=read") || strings.Contains(s, "op=resize") || strings.Contains(s, "op=close")) {
		return true
	}
	if strings.Contains(s, "doops_agent_prompt") && (strings.Contains(s, "mode=metadata") || strings.Contains(s, "mode=history") || strings.Contains(s, "mode=sessions") || strings.Contains(s, "mode=status") || strings.Contains(s, "mode=attach")) {
		return true
	}
	for _, pfx := range []string{
		"doops_skill_sync", "doops_mcp_sync", "doops_skill_exec", "doops_cos_sync",
		"doops_node_info", "doops_task_status", "doops_workspace_begin", "doops_workspace_chunk",
		"doops_workspace_pull_chunk", "doops_credential_materialize", "doops_credential_cleanup",
	} {
		if strings.HasPrefix(s, pfx) {
			return true
		}
	}
	return false
}

// queryMongoTargetAuditSessionsForTarget returns recent, redacted, non-internal
// Gateway audit rows for one (cluster, instance) target so audit/observability
// plugins can correlate Agent-local logs with authoritative DoOps usernames.
func queryMongoTargetAuditSessionsForTarget(
	ctx context.Context,
	s *MongoGatewayStore,
	cluster, instance string,
	window time.Duration,
	limit int,
) ([]map[string]string, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return nil, nil
	}
	if window <= 0 {
		window = 24 * time.Hour
	}
	if limit <= 0 || limit > 400 {
		limit = 250
	}
	cutoffMs := time.Now().UTC().Add(-window).UnixMilli()
	// Exclude high-volume automated schedule/polling audit rows at the MongoDB
	// query level so busy hub Agents running frequent schedules never crowd out
	// real human sessions within the row cap.
	cursor, err := s.Collection("audit_events").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "audit.cluster", Value: cluster},
			{Key: "audit.instance", Value: instance},
			{Key: "audit.started_at_ms", Value: bson.D{{Key: "$gte", Value: cutoffMs}}},
			{Key: "audit.user_id", Value: bson.D{{Key: "$nin", Value: bson.A{"", "internal", "system", "proxy"}}}},
			{Key: "audit.session", Value: bson.D{{Key: "$not", Value: bson.Regex{Pattern: `^(?:skill-inspect-|run-ai-|monitor-|ssh-mon-|ssh-cmd-|tcp-mon-|inspect-cmd-|prompt-inspect-)|-json-\d+-\d+$`}}}},
			{Key: "audit.command_summary", Value: bson.D{{Key: "$not", Value: bson.Regex{Pattern: `^(?:doops_skill_sync|doops_mcp_sync|doops_skill_exec|doops_cos_sync|doops_node_info|doops_task_status|doops_workspace_begin|doops_workspace_chunk|doops_workspace_pull_chunk|doops_credential_materialize|doops_credential_cleanup)\b|\bdoops_terminal\b.*\bop=(?:read|resize|close)\b|\bdoops_agent_prompt\b.*\bmode=(?:metadata|history|sessions|status|attach)\b`}}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "audit.id", Value: -1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	type auditEventRowDoc struct {
		Audit struct {
			ID             int64  `bson:"id"`
			UserID         string `bson:"user_id"`
			Username       string `bson:"username"`
			TokenName      string `bson:"token_name"`
			ClientIP       string `bson:"client_ip"`
			UserAgent      string `bson:"user_agent"`
			Action         string `bson:"action"`
			Session        string `bson:"session"`
			CommandSummary string `bson:"command_summary"`
			Status         string `bson:"status"`
			Error          string `bson:"error"`
			StartedAt      string `bson:"started_at"`
		} `bson:"audit"`
	}

	type auditUserMeta struct {
		name    string
		isAdmin bool
	}
	userCache := make(map[string]auditUserMeta)
	rows := make([]map[string]string, 0, 64)
	for cursor.Next(ctx) {
		var doc auditEventRowDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		a := doc.Audit
		uid := strings.TrimSpace(a.UserID)
		uname := strings.TrimSpace(a.Username)
		sess := strings.TrimSpace(a.Session)
		if uid == "internal" || uid == "system" || uid == "proxy" || uname == "internal" || uname == "system" || uname == "proxy" {
			continue
		}
		if strings.HasPrefix(sess, "skill-inspect-") || strings.HasPrefix(sess, "run-ai-") || strings.HasPrefix(sess, "monitor-") {
			continue
		}
		if isNoisyAuditSummaryForTargetContext(a.CommandSummary) {
			continue
		}
		isAdmin := strings.EqualFold(uname, "admin")
		if strings.HasPrefix(uid, "usr_") {
			if cached, ok := userCache[uid]; ok {
				if uname == "" || uname == uid {
					uname = cached.name
				}
				isAdmin = cached.isAdmin
			} else {
				meta := auditUserMeta{name: uname, isAdmin: isAdmin}
				if u, found, lookupErr := s.findUserByIDAny(ctx, uid); lookupErr == nil && found {
					if strings.TrimSpace(u.Name) != "" {
						meta.name = strings.TrimSpace(u.Name)
					}
					meta.isAdmin = u.IsAdmin != 0
				}
				userCache[uid] = meta
				if uname == "" || uname == uid {
					uname = meta.name
				}
				isAdmin = meta.isAdmin
			}
		}
		if uname == "" && uid == "" {
			continue
		}
		isAdminStr := "false"
		if isAdmin {
			isAdminStr = "true"
		}
		row := map[string]string{
			"session":         sess,
			"username":        uname,
			"user_id":         uid,
			"is_admin":        isAdminStr,
			"token_name":      agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(a.TokenName)), 48),
			"client_ip":       sanitizeAuditClientIP(a.ClientIP),
			"user_agent":      agentserver.TruncateUTF8Head(sanitizeAuditUserAgent(a.UserAgent), 64),
			"action":          strings.TrimSpace(a.Action),
			"command_summary": agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(a.CommandSummary)), 160),
			"status":          strings.TrimSpace(a.Status),
			"started_at":      strings.TrimSpace(a.StartedAt),
		}
		if cleanErr := agentserver.TruncateUTF8Head(agentserver.RedactSecretText(strings.TrimSpace(a.Error)), 96); cleanErr != "" {
			row["error"] = cleanErr
		}
		rows = append(rows, row)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}
