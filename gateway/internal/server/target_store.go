package server

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

var _ targetPersistence = (*MongoGatewayStore)(nil)

type mongoAgentStatusRecord struct {
	Cluster             string `bson:"cluster"`
	Instance            string `bson:"instance"`
	TokenID             string `bson:"token_id"`
	Remote              string `bson:"remote"`
	ReleaseVersion      string `bson:"release_version,omitempty"`
	ReleaseCommit       string `bson:"release_commit"`
	PodNamespace        string `bson:"pod_namespace,omitempty"`
	Status              string `bson:"status"`
	Generation          uint64 `bson:"generation"`
	Mode                string `bson:"mode"`
	KubernetesAvailable *bool  `bson:"kubernetes_available,omitempty"`
	ConnectedAt         string `bson:"connected_at"`
	LastSeen            string `bson:"last_seen"`
	UpdatedAt           string `bson:"updated_at"`
	ArchivedAt          string `bson:"archived_at"`
	ArchivedBy          string `bson:"archived_by"`
}

type mongoAgentEnrollmentRecord struct {
	ID          string `bson:"id"`
	Cluster     string `bson:"cluster"`
	Instance    string `bson:"instance"`
	Prefix      string `bson:"prefix"`
	Hash        string `bson:"hash"`
	RevokedAt   string `bson:"revoked_at"`
	ConfirmedAt string `bson:"confirmed_at"`
	CreatedAt   string `bson:"created_at"`
}

type mongoScopeGrantRecord struct {
	ID        int64  `bson:"id,omitempty"`
	UserID    string `bson:"user_id"`
	Cluster   string `bson:"cluster"`
	Instance  string `bson:"instance"`
	CreatedAt string `bson:"created_at"`
}

type mongoPlatformLoadSampleRecord struct {
	AtMs           int64 `bson:"at_ms"`
	OnlineAgents   int   `bson:"online_agents"`
	BusyAgents     int   `bson:"busy_agents"`
	ActiveOps      int   `bson:"active_ops"`
	QueuedOps      int   `bson:"queued_ops"`
	ActiveSessions int   `bson:"active_sessions"`
	ResourceLocks  int   `bson:"resource_locks"`
}

type mongoTargetAggregateDoc struct {
	Kind       string                     `bson:"kind"`
	Status     string                     `bson:"status"`
	UpdatedAt  string                     `bson:"updated_at"`
	Agent      mongoAgentStatusRecord     `bson:"agent,omitempty"`
	Enrollment mongoAgentEnrollmentRecord `bson:"enrollment,omitempty"`
	Grant      mongoScopeGrantRecord      `bson:"grant,omitempty"`
}

func buildMongoAgentStatusDoc(agent AgentStatus, now time.Time) bson.D {
	connectedUTC := agent.ConnectedAt.UTC()
	if connectedUTC.IsZero() {
		connectedUTC = now.UTC()
	}
	lastSeenUTC := agent.LastSeen.UTC()
	if lastSeenUTC.IsZero() {
		lastSeenUTC = now.UTC()
	}
	updatedUTC := agent.UpdatedAt.UTC()
	if updatedUTC.IsZero() {
		updatedUTC = now.UTC()
	}
	status := strings.TrimSpace(agent.Status)
	if status == "" {
		status = "online"
	}
	archivedText := ""
	if !agent.ArchivedAt.IsZero() {
		archivedText = formatTime(agent.ArchivedAt.UTC())
	}
	updatedText := formatTime(updatedUTC)
	agentDoc := bson.D{
		{Key: "cluster", Value: agent.Cluster},
		{Key: "instance", Value: agent.Instance},
		{Key: "token_id", Value: agent.TokenID},
		{Key: "remote", Value: agent.Remote},
		{Key: "release_version", Value: agent.ReleaseVersion},
		{Key: "release_commit", Value: agent.ReleaseCommit},
		{Key: "pod_namespace", Value: agent.PodNamespace},
		{Key: "status", Value: status},
		{Key: "generation", Value: agent.Generation},
		{Key: "mode", Value: agent.Mode},
	}
	if agent.KubernetesAvailable != nil {
		agentDoc = append(agentDoc, bson.E{Key: "kubernetes_available", Value: *agent.KubernetesAvailable})
	}
	agentDoc = append(agentDoc,
		bson.E{Key: "connected_at", Value: formatTime(connectedUTC)},
		bson.E{Key: "last_seen", Value: formatTime(lastSeenUTC)},
		bson.E{Key: "updated_at", Value: updatedText},
		bson.E{Key: "archived_at", Value: archivedText},
		bson.E{Key: "archived_by", Value: agent.ArchivedBy},
	)
	return bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: updatedText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: agent.Cluster},
			{Key: "instance", Value: agent.Instance},
		}},
		{Key: "agent", Value: agentDoc},
	}
}

func buildMongoAgentConnectionEventDoc(cluster, instance string, generation uint64, event, releaseCommit, remote string, enrolled bool, at time.Time) bson.D {
	occurredUTC := at.UTC()
	occurredText := formatTime(occurredUTC)
	return bson.D{
		{Key: "kind", Value: "agent_connection_event"},
		{Key: "status", Value: event},
		{Key: "updated_at", Value: occurredText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: cluster},
			{Key: "instance", Value: instance},
		}},
		{Key: "event", Value: bson.D{
			{Key: "cluster", Value: cluster},
			{Key: "instance", Value: instance},
			{Key: "generation", Value: generation},
			{Key: "event", Value: event},
			{Key: "release_commit", Value: releaseCommit},
			{Key: "remote", Value: remote},
			{Key: "enrolled", Value: enrolled},
			{Key: "occurred_at_ms", Value: occurredUTC.UnixMilli()},
			{Key: "occurred_at", Value: occurredText},
		}},
	}
}

func buildMongoAgentEnrollmentDoc(rec mongoAgentEnrollmentRecord, updatedAt time.Time) bson.D {
	status := "active"
	if rec.RevokedAt != "" {
		status = "revoked"
	}
	return bson.D{
		{Key: "kind", Value: "agent_enrollment"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(updatedAt.UTC())},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: rec.Cluster},
			{Key: "instance", Value: rec.Instance},
		}},
		{Key: "enrollment", Value: rec},
	}
}

func buildMongoTargetGrantDoc(userID, cluster, instance string, createdAt time.Time) bson.D {
	return buildMongoTargetGrantDocWithID(0, userID, cluster, instance, createdAt)
}

func buildMongoTargetGrantDocWithID(id int64, userID, cluster, instance string, createdAt time.Time) bson.D {
	createdText := formatTime(createdAt.UTC())
	grantDoc := bson.D{}
	if id > 0 {
		grantDoc = append(grantDoc, bson.E{Key: "id", Value: id})
	}
	grantDoc = append(grantDoc,
		bson.E{Key: "user_id", Value: userID},
		bson.E{Key: "cluster", Value: cluster},
		bson.E{Key: "instance", Value: instance},
		bson.E{Key: "created_at", Value: createdText},
	)
	return bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "status", Value: "active"},
		{Key: "updated_at", Value: createdText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: cluster},
			{Key: "instance", Value: instance},
		}},
		{Key: "grant", Value: grantDoc},
	}
}

func buildMongoPlatformLoadSampleUpdate(sample PlatformLoadSample, now time.Time) bson.D {
	nowUTC := now.UTC()
	nowText := formatTime(nowUTC)
	observedText := formatTime(time.UnixMilli(sample.AtMs).UTC())
	return bson.D{
		{Key: "$setOnInsert", Value: bson.D{
			{Key: "kind", Value: "platform_load_sample"},
			{Key: "status", Value: "recorded"},
			{Key: "sample.at_ms", Value: sample.AtMs},
		}},
		{Key: "$set", Value: bson.D{
			{Key: "observed_at", Value: observedText},
			{Key: "updated_at", Value: nowText},
		}},
		{Key: "$max", Value: bson.D{
			{Key: "sample.online_agents", Value: sample.OnlineAgents},
			{Key: "sample.busy_agents", Value: sample.BusyAgents},
			{Key: "sample.active_ops", Value: sample.ActiveOps},
			{Key: "sample.queued_ops", Value: sample.QueuedOps},
			{Key: "sample.active_sessions", Value: sample.ActiveSessions},
			{Key: "sample.resource_locks", Value: sample.ResourceLocks},
		}},
	}
}

func (s *MongoGatewayStore) recordAgentConnectionEvent(ctx context.Context, cluster, instance string, generation uint64, event, releaseCommit, remote string, enrolled bool, at time.Time) {
	if s == nil || s.database == nil {
		return
	}
	doc := buildMongoAgentConnectionEventDoc(cluster, instance, generation, event, releaseCommit, remote, enrolled, at)
	if _, err := s.Collection("targets").InsertOne(ctx, doc); err != nil {
		log.Printf("[gateway] mongodb connection event %s for %s/%s failed: %v", event, cluster, instance, err)
	}
	var eventType, status string
	switch event {
	case "online":
		eventType = "agent.connected"
		status = "connected"
	case "offline":
		eventType = "agent.disconnected"
		status = "offline"
	default:
		return
	}
	ev, err := newPlatformEvent(eventType, at, "", cluster, instance, "", map[string]any{
		"cluster":        cluster,
		"instance":       instance,
		"generation":     generation,
		"release_commit": releaseCommit,
		"enrolled":       enrolled,
		"scenario":       "observability",
		"risk_level":     "alert",
		"status":         status,
	}, fmt.Sprintf("agent:%s:%s:%d:%s", cluster, instance, generation, eventType))
	if err != nil {
		log.Printf("[gateway] webhook event %s for %s/%s build failed: %v", eventType, cluster, instance, err)
		return
	}
	if _, _, err := s.EnqueuePlatformEvent(ctx, ev); err != nil {
		log.Printf("[gateway] webhook event %s for %s/%s enqueue failed: %v", eventType, cluster, instance, err)
	}
}

// MarkAgentOnline marks an agent target online in targets, resets transient
// connection-scoped sync fields in assets inside a transaction, and records
// best-effort connection lifecycle events.
func (s *MongoGatewayStore) MarkAgentOnline(agent AgentStatus) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if strings.TrimSpace(agent.Cluster) == "" || strings.TrimSpace(agent.Instance) == "" {
		return fmt.Errorf("cluster and instance are required")
	}
	now := time.Now().UTC()
	if agent.ConnectedAt.IsZero() {
		agent.ConnectedAt = now
	}
	if agent.LastSeen.IsZero() {
		agent.LastSeen = now
	}
	agent.UpdatedAt = now
	agent.Status = "online"
	agent.ArchivedAt = time.Time{}
	agent.ArchivedBy = ""

	connectedUTC := agent.ConnectedAt.UTC()
	nowText := formatTime(now)
	connectedText := formatTime(connectedUTC)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		targets := s.Collection("targets")
		filter := bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: agent.Cluster},
			{Key: "target.instance", Value: agent.Instance},
		}
		if agent.ReleaseCommit == "" || agent.ReleaseVersion == "" || agent.PodNamespace == "" {
			var existing mongoTargetAggregateDoc
			findErr := targets.FindOne(txCtx, filter).Decode(&existing)
			if findErr == nil {
				if agent.ReleaseCommit == "" && existing.Agent.ReleaseCommit != "" {
					agent.ReleaseCommit = existing.Agent.ReleaseCommit
				}
				if agent.ReleaseVersion == "" && existing.Agent.ReleaseVersion != "" {
					agent.ReleaseVersion = existing.Agent.ReleaseVersion
				}
				if agent.PodNamespace == "" && existing.Agent.PodNamespace != "" {
					agent.PodNamespace = existing.Agent.PodNamespace
				}
			} else if !errors.Is(findErr, mongo.ErrNoDocuments) {
				return findErr
			}
		}

		doc := buildMongoAgentStatusDoc(agent, now)
		if _, err := targets.ReplaceOne(txCtx, filter, doc, options.Replace().SetUpsert(true)); err != nil {
			return err
		}

		assets := s.Collection("assets")
		assetFilter := bson.D{
			{Key: "kind", Value: "agent_resource_state"},
			{Key: "target.cluster", Value: agent.Cluster},
			{Key: "target.instance", Value: agent.Instance},
		}
		assetUpdate := bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "agent_resource_state"},
				{Key: "target", Value: bson.D{
					{Key: "cluster", Value: agent.Cluster},
					{Key: "instance", Value: agent.Instance},
				}},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: "connected"},
				{Key: "updated_at", Value: nowText},
				{Key: "state.supported", Value: agent.resourceSync},
				{Key: "state.connection_at", Value: connectedText},
				{Key: "state.last_observed_at", Value: ""},
				{Key: "state.applied_revision", Value: int64(0)},
			}},
		}
		if _, err := assets.UpdateOne(txCtx, assetFilter, assetUpdate, options.UpdateOne().SetUpsert(true)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}

	enrolled := agent.TokenID == ""
	s.recordAgentConnectionEvent(ctx, agent.Cluster, agent.Instance, agent.Generation, "online", agent.ReleaseCommit, agent.Remote, enrolled, connectedUTC)
	return nil
}

// MarkAgentOffline marks an online generation offline and records disconnect
// lifecycle events only when the target was online at the matching generation.
func (s *MongoGatewayStore) MarkAgentOffline(cluster, instance string, generation uint64, lastSeen time.Time) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return nil
	}
	if lastSeen.IsZero() {
		lastSeen = time.Now().UTC()
	}
	seenUTC := lastSeen.UTC()
	nowText := formatTime(time.Now().UTC())
	seenText := formatTime(seenUTC)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var before mongoTargetAggregateDoc
	err := s.Collection("targets").FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "agent.generation", Value: generation},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "offline"},
			{Key: "updated_at", Value: nowText},
			{Key: "agent.status", Value: "offline"},
			{Key: "agent.last_seen", Value: seenText},
			{Key: "agent.updated_at", Value: nowText},
		}}},
		options.FindOneAndUpdate().SetReturnDocument(options.Before),
	).Decode(&before)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil
		}
		return err
	}

	if before.Status == "online" || before.Agent.Status == "online" {
		enrolled := before.Agent.TokenID == ""
		s.recordAgentConnectionEvent(ctx, cluster, instance, generation, "offline", before.Agent.ReleaseCommit, before.Agent.Remote, enrolled, seenUTC)
	}
	return nil
}

// MarkAllAgentsOffline transitions all currently online agent_status documents
// to offline on Gateway startup.
func (s *MongoGatewayStore) MarkAllAgentsOffline() error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("targets").UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "status", Value: "online"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "offline"},
			{Key: "updated_at", Value: nowText},
			{Key: "agent.status", Value: "offline"},
			{Key: "agent.updated_at", Value: nowText},
		}}},
	)
	return err
}

// TouchAgentsContext updates last_seen timestamps in bulk for online agent
// sessions matching their current generation.
func (s *MongoGatewayStore) TouchAgentsContext(ctx context.Context, updates []AgentHeartbeatUpdate) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(updates) == 0 {
		return nil
	}
	ordered := append([]AgentHeartbeatUpdate(nil), updates...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Cluster != ordered[j].Cluster {
			return ordered[i].Cluster < ordered[j].Cluster
		}
		if ordered[i].Instance != ordered[j].Instance {
			return ordered[i].Instance < ordered[j].Instance
		}
		return ordered[i].Generation < ordered[j].Generation
	})

	now := time.Now().UTC()
	nowText := formatTime(now)
	models := make([]mongo.WriteModel, 0, len(ordered))
	for _, u := range ordered {
		cluster := strings.TrimSpace(u.Cluster)
		instance := strings.TrimSpace(u.Instance)
		if cluster == "" || instance == "" {
			continue
		}
		lastSeen := u.LastSeen
		if lastSeen.IsZero() {
			lastSeen = now
		}
		model := mongo.NewUpdateOneModel().
			SetFilter(bson.D{
				{Key: "kind", Value: "agent_status"},
				{Key: "target.cluster", Value: cluster},
				{Key: "target.instance", Value: instance},
				{Key: "agent.generation", Value: u.Generation},
				{Key: "status", Value: "online"},
			}).
			SetUpdate(bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "agent.last_seen", Value: formatTime(lastSeen.UTC())},
				{Key: "agent.updated_at", Value: nowText},
			}}})
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil
	}
	_, err := s.Collection("targets").BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true))
	return err
}

// ListAgentStatus returns every agent_status document ordered by cluster and instance.
func (s *MongoGatewayStore) ListAgentStatus() ([]AgentStatus, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "agent_status"}},
		options.Find().SetSort(bson.D{
			{Key: "target.cluster", Value: 1},
			{Key: "target.instance", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var out []AgentStatus
	for cursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Agent
		agent := AgentStatus{
			Cluster:             rec.Cluster,
			Instance:            rec.Instance,
			TokenID:             rec.TokenID,
			Remote:              rec.Remote,
			ReleaseVersion:      rec.ReleaseVersion,
			ReleaseCommit:       rec.ReleaseCommit,
			PodNamespace:        rec.PodNamespace,
			Status:              rec.Status,
			Generation:          rec.Generation,
			Mode:                rec.Mode,
			KubernetesAvailable: rec.KubernetesAvailable,
			ArchivedBy:          rec.ArchivedBy,
		}
		if rec.ConnectedAt != "" {
			agent.ConnectedAt, _ = agentserver.ParseTime(rec.ConnectedAt)
		}
		if rec.LastSeen != "" {
			agent.LastSeen, _ = agentserver.ParseTime(rec.LastSeen)
		}
		if rec.UpdatedAt != "" {
			agent.UpdatedAt, _ = agentserver.ParseTime(rec.UpdatedAt)
		}
		if rec.ArchivedAt != "" {
			agent.ArchivedAt, _ = agentserver.ParseTime(rec.ArchivedAt)
		}
		out = append(out, agent)
	}
	return out, cursor.Err()
}

// TargetHasActiveAgentEnrollment reports whether this target already accepted
// a connection carrying one of its enrollment tokens (unrevoked and confirmed).
// Until confirmed, the target stays open so an existing Agent keeps its session.
func (s *MongoGatewayStore) TargetHasActiveAgentEnrollment(cluster, instance string) (bool, error) {
	if s == nil || s.database == nil {
		return false, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	count, err := s.Collection("targets").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_enrollment"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "enrollment.revoked_at", Value: ""},
			{Key: "enrollment.confirmed_at", Value: bson.D{{Key: "$ne", Value: ""}}},
		},
		options.Count().SetLimit(1),
	)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// ConfirmAgentEnrollment marks an active agent enrollment as confirmed.
func (s *MongoGatewayStore) ConfirmAgentEnrollment(id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_enrollment"},
			{Key: "enrollment.id", Value: id},
			{Key: "enrollment.revoked_at", Value: ""},
			{Key: "enrollment.confirmed_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: nowText},
			{Key: "enrollment.confirmed_at", Value: nowText},
		}}},
	)
	return err
}

// VerifyAgentEnrollment validates a plaintext enrollment secret against the
// target's active enrollment record and lazily upgrades legacy bcrypt hashes.
func (s *MongoGatewayStore) VerifyAgentEnrollment(token, cluster, instance string) (AgentEnrollment, error) {
	if s == nil || s.database == nil {
		return AgentEnrollment{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	token = strings.TrimSpace(token)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	id := agentEnrollmentIDFromPlaintext(token)
	if token == "" || cluster == "" || instance == "" || id == "" {
		return AgentEnrollment{}, ErrUnauthorized
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoTargetAggregateDoc
	err := s.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "agent_enrollment"},
		{Key: "enrollment.id", Value: id},
	}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return AgentEnrollment{}, ErrUnauthorized
		}
		return AgentEnrollment{}, err
	}

	rec := doc.Enrollment
	if rec.RevokedAt != "" || rec.Cluster != cluster || rec.Instance != instance {
		return AgentEnrollment{}, ErrUnauthorized
	}

	switch {
	case isTokenFastHash(rec.Hash):
		if !hmac.Equal([]byte(tokenFastHash(token)), []byte(rec.Hash)) {
			return AgentEnrollment{}, ErrUnauthorized
		}
	case isLegacyTokenHash(rec.Hash):
		if err := bcrypt.CompareHashAndPassword([]byte(rec.Hash), legacyTokenBcryptDigest(token)); err != nil {
			return AgentEnrollment{}, ErrUnauthorized
		}
		upgraded := tokenFastHash(token)
		_, _ = s.Collection("targets").UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "agent_enrollment"},
				{Key: "enrollment.id", Value: rec.ID},
				{Key: "enrollment.hash", Value: rec.Hash},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "enrollment.hash", Value: upgraded},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		)
	default:
		return AgentEnrollment{}, ErrUnauthorized
	}

	createdAt, _ := agentserver.ParseTime(rec.CreatedAt)
	return AgentEnrollment{
		ID:        rec.ID,
		Cluster:   rec.Cluster,
		Instance:  rec.Instance,
		Prefix:    rec.Prefix,
		Revoked:   false,
		Enforced:  rec.RevokedAt == "" && rec.ConfirmedAt != "",
		CreatedAt: createdAt,
	}, nil
}

// RecordPlatformLoadSample upserts one platform load window in observations
// taking the element-wise maximum across all six load counters.
func (s *MongoGatewayStore) RecordPlatformLoadSample(sample PlatformLoadSample) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	if sample.AtMs <= 0 {
		sample.AtMs = now.UnixMilli()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("observations").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_load_sample"},
			{Key: "sample.at_ms", Value: sample.AtMs},
		},
		buildMongoPlatformLoadSampleUpdate(sample, now),
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

// UserIsPlatformAdmin reports whether the user exists, is active, and carries
// the platform administrator flag.
func (s *MongoGatewayStore) UserIsPlatformAdmin(userID string) bool {
	if s == nil || s.database == nil {
		return false
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	count, err := s.Collection("users").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "user"},
			{Key: "user.id", Value: userID},
			{Key: "user.disabled", Value: 0},
			{Key: "user.is_admin", Value: 1},
		},
		options.Count().SetLimit(1),
	)
	return err == nil && count > 0
}

// UserCanUseTarget reports whether an active user is a platform admin or holds
// a wildcard/exact grant covering cluster and instance.
func (s *MongoGatewayStore) UserCanUseTarget(userID, cluster, instance string) bool {
	if s == nil || s.database == nil {
		return false
	}
	userID = strings.TrimSpace(userID)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if userID == "" || cluster == "" || instance == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var userDoc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "user"},
			{Key: "user.id", Value: userID},
			{Key: "user.disabled", Value: 0},
		},
	).Decode(&userDoc)
	if err != nil {
		return false
	}
	if userDoc.User.IsAdmin == 1 {
		return true
	}

	count, err := s.Collection("targets").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: userID},
			{Key: "grant.cluster", Value: bson.D{{Key: "$in", Value: bson.A{"*", cluster}}}},
			{Key: "grant.instance", Value: bson.D{{Key: "$in", Value: bson.A{"*", instance}}}},
		},
		options.Count().SetLimit(1),
	)
	return err == nil && count > 0
}
