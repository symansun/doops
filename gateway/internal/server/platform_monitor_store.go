package server

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type platformMonitorQuery struct {
	FromMs             int64
	ToMs               int64
	Cluster            string
	UserID             string
	IsAdmin            bool
	IncludeLoadSamples bool
	VisibleTargetKeys  map[string]bool
}

type platformMonitorData struct {
	UserNames        map[string]string
	AdminUsers       map[string]bool
	ConnectionEvents []platformConnectionEventItem
	LoadSamples      []PlatformLoadSample
	WindowEvents     []AuditEvent
	RunningOps       []AuditEvent
}

type platformMonitorReader interface {
	LoadPlatformMonitorData(ctx context.Context, query platformMonitorQuery) (platformMonitorData, error)
}

type mongoPlatformConnectionEventDoc struct {
	Event struct {
		ID            int64  `bson:"id"`
		Cluster       string `bson:"cluster"`
		Instance      string `bson:"instance"`
		Generation    uint64 `bson:"generation"`
		Event         string `bson:"event"`
		ReleaseCommit string `bson:"release_commit"`
		Remote        string `bson:"remote"`
		Enrolled      bool   `bson:"enrolled"`
		OccurredAtMs  int64  `bson:"occurred_at_ms"`
		OccurredAt    string `bson:"occurred_at"`
	} `bson:"event"`
}

type mongoPlatformLoadSampleDoc struct {
	Sample struct {
		AtMs           int64 `bson:"at_ms"`
		OnlineAgents   int   `bson:"online_agents"`
		BusyAgents     int   `bson:"busy_agents"`
		ActiveOps      int   `bson:"active_ops"`
		QueuedOps      int   `bson:"queued_ops"`
		ActiveSessions int   `bson:"active_sessions"`
		ResourceLocks  int   `bson:"resource_locks"`
	} `bson:"sample"`
}

// LoadPlatformMonitorData reads user directory, agent connection events, load
// samples, and audit telemetry from MongoDB for the platform monitor endpoint.
func (s *MongoGatewayStore) LoadPlatformMonitorData(ctx context.Context, query platformMonitorQuery) (platformMonitorData, error) {
	if s == nil || s.database == nil {
		return platformMonitorData{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	data := platformMonitorData{
		UserNames:  make(map[string]string),
		AdminUsers: make(map[string]bool),
	}

	userCursor, err := s.Collection("users").Find(
		ctx,
		bson.D{{Key: "kind", Value: "user"}},
		options.Find().SetProjection(bson.D{
			{Key: "user.id", Value: 1},
			{Key: "user.name", Value: 1},
			{Key: "user.is_admin", Value: 1},
		}),
	)
	if err != nil {
		return platformMonitorData{}, err
	}
	for userCursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := userCursor.Decode(&doc); err != nil {
			_ = userCursor.Close(ctx)
			return platformMonitorData{}, err
		}
		if doc.User.ID != "" {
			data.UserNames[doc.User.ID] = doc.User.Name
			if doc.User.IsAdmin != 0 {
				data.AdminUsers[doc.User.ID] = true
			}
		}
	}
	if err := userCursor.Err(); err != nil {
		_ = userCursor.Close(ctx)
		return platformMonitorData{}, err
	}
	_ = userCursor.Close(ctx)

	grantCursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.cluster", Value: "*"},
			{Key: "grant.instance", Value: "*"},
		},
		options.Find().SetProjection(bson.D{{Key: "grant.user_id", Value: 1}}),
	)
	if err != nil {
		return platformMonitorData{}, err
	}
	for grantCursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := grantCursor.Decode(&doc); err != nil {
			_ = grantCursor.Close(ctx)
			return platformMonitorData{}, err
		}
		if doc.Grant.UserID != "" {
			data.AdminUsers[doc.Grant.UserID] = true
		}
	}
	if err := grantCursor.Err(); err != nil {
		_ = grantCursor.Close(ctx)
		return platformMonitorData{}, err
	}
	_ = grantCursor.Close(ctx)

	connFilter := bson.D{
		{Key: "kind", Value: "agent_connection_event"},
		{Key: "event.occurred_at_ms", Value: bson.D{
			{Key: "$gte", Value: query.FromMs},
			{Key: "$lte", Value: query.ToMs},
		}},
	}
	if query.Cluster != "" {
		connFilter = append(connFilter, bson.E{Key: "event.cluster", Value: query.Cluster})
	}
	connCursor, err := s.Collection("targets").Find(
		ctx,
		connFilter,
		options.Find().SetSort(bson.D{
			{Key: "event.occurred_at_ms", Value: -1},
			{Key: "_id", Value: -1},
		}),
	)
	if err != nil {
		return platformMonitorData{}, err
	}
	var seqID int64
	for connCursor.Next(ctx) {
		var doc mongoPlatformConnectionEventDoc
		if err := connCursor.Decode(&doc); err != nil {
			_ = connCursor.Close(ctx)
			return platformMonitorData{}, err
		}
		ev := doc.Event
		key := tunnelKey(ev.Cluster, ev.Instance)
		if !query.IsAdmin && !query.VisibleTargetKeys[key] {
			continue
		}
		seqID++
		id := ev.ID
		if id <= 0 {
			id = seqID
		}
		occurred := ev.OccurredAt
		if parsed, pErr := agentserver.ParseTime(ev.OccurredAt); pErr == nil {
			occurred = formatOptionalTime(parsed)
		}
		remoteAddr := ev.Remote
		if !query.IsAdmin {
			remoteAddr = ""
		}
		data.ConnectionEvents = append(data.ConnectionEvents, platformConnectionEventItem{
			ID:            id,
			Cluster:       ev.Cluster,
			Instance:      ev.Instance,
			Key:           key,
			Generation:    ev.Generation,
			Event:         ev.Event,
			ReleaseCommit: ev.ReleaseCommit,
			Remote:        remoteAddr,
			Enrolled:      ev.Enrolled,
			OccurredAt:    occurred,
		})
	}
	if err := connCursor.Err(); err != nil {
		_ = connCursor.Close(ctx)
		return platformMonitorData{}, err
	}
	_ = connCursor.Close(ctx)

	if query.IncludeLoadSamples {
		loadCursor, err := s.Collection("observations").Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "platform_load_sample"},
				{Key: "sample.at_ms", Value: bson.D{
					{Key: "$gte", Value: query.FromMs},
					{Key: "$lte", Value: query.ToMs},
				}},
			},
			options.Find().SetSort(bson.D{{Key: "sample.at_ms", Value: 1}}),
		)
		if err != nil {
			return platformMonitorData{}, err
		}
		for loadCursor.Next(ctx) {
			var doc mongoPlatformLoadSampleDoc
			if err := loadCursor.Decode(&doc); err != nil {
				_ = loadCursor.Close(ctx)
				return platformMonitorData{}, err
			}
			data.LoadSamples = append(data.LoadSamples, PlatformLoadSample{
				AtMs:           doc.Sample.AtMs,
				OnlineAgents:   doc.Sample.OnlineAgents,
				BusyAgents:     doc.Sample.BusyAgents,
				ActiveOps:      doc.Sample.ActiveOps,
				QueuedOps:      doc.Sample.QueuedOps,
				ActiveSessions: doc.Sample.ActiveSessions,
				ResourceLocks:  doc.Sample.ResourceLocks,
			})
		}
		if err := loadCursor.Err(); err != nil {
			_ = loadCursor.Close(ctx)
			return platformMonitorData{}, err
		}
		_ = loadCursor.Close(ctx)
	}

	var ownedCredIDs bson.A
	if !query.IsAdmin && strings.TrimSpace(query.UserID) != "" {
		credCursor, err := s.Collection("credentials").Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.owner_id", Value: strings.TrimSpace(query.UserID)},
			},
			options.Find().SetProjection(bson.D{{Key: "credential.id", Value: 1}}),
		)
		if err != nil {
			return platformMonitorData{}, err
		}
		for credCursor.Next(ctx) {
			var doc mongoCredentialAggregateDoc
			if err := credCursor.Decode(&doc); err != nil {
				_ = credCursor.Close(ctx)
				return platformMonitorData{}, err
			}
			if doc.Credential.ID != "" {
				ownedCredIDs = append(ownedCredIDs, doc.Credential.ID)
			}
		}
		if err := credCursor.Err(); err != nil {
			_ = credCursor.Close(ctx)
			return platformMonitorData{}, err
		}
		_ = credCursor.Close(ctx)
	}

	baseFilter := bson.D{
		{Key: "kind", Value: "audit_event"},
		{Key: "$nor", Value: bson.A{
			bson.D{
				{Key: "audit.action", Value: string(ActionAgentUpgrade)},
				{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{"observing", "accepted"}}}},
			},
		}},
	}
	if query.Cluster != "" {
		baseFilter = append(baseFilter, bson.E{Key: "audit.cluster", Value: query.Cluster})
	}
	if !query.IsAdmin {
		ownerOr := bson.A{bson.D{{Key: "audit.user_id", Value: query.UserID}}}
		if len(ownedCredIDs) > 0 {
			ownerOr = append(ownerOr, bson.D{{Key: "audit.credential_id", Value: bson.D{{Key: "$in", Value: ownedCredIDs}}}})
		}
		baseFilter = append(baseFilter, bson.E{Key: "$or", Value: ownerOr})

		targetOr := bson.A{bson.D{{Key: "audit.cluster", Value: ""}, {Key: "audit.instance", Value: ""}}}
		keys := make([]string, 0, len(query.VisibleTargetKeys))
		for k := range query.VisibleTargetKeys {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c, inst, ok := strings.Cut(k, "/")
			if ok && c != "" && inst != "" {
				targetOr = append(targetOr, bson.D{{Key: "audit.cluster", Value: c}, {Key: "audit.instance", Value: inst}})
			}
		}
		baseFilter = append(baseFilter, bson.E{Key: "$and", Value: bson.A{bson.D{{Key: "$or", Value: targetOr}}}})
	}

	windowFilter := append(append(bson.D(nil), baseFilter...), bson.E{
		Key: "audit.started_at_ms",
		Value: bson.D{
			{Key: "$gte", Value: query.FromMs},
			{Key: "$lte", Value: query.ToMs},
		},
	})
	var errWindow error
	data.WindowEvents, errWindow = s.queryPlatformMongoAuditEvents(ctx, windowFilter, 0)
	if errWindow != nil {
		return platformMonitorData{}, errWindow
	}

	runningFilter := append(append(bson.D(nil), baseFilter...), bson.E{
		Key:   "status",
		Value: bson.D{{Key: "$in", Value: bson.A{"running", "executing", "accepted", "observing"}}},
	})
	var errRunning error
	data.RunningOps, errRunning = s.queryPlatformMongoAuditEvents(ctx, runningFilter, 30)
	if errRunning != nil {
		return platformMonitorData{}, errRunning
	}

	return data, nil
}

func (s *MongoGatewayStore) queryPlatformMongoAuditEvents(ctx context.Context, filter bson.D, limit int64) ([]AuditEvent, error) {
	opts := options.Find().SetSort(bson.D{{Key: "audit.id", Value: -1}})
	if limit > 0 {
		opts.SetLimit(limit)
	}
	cursor, err := s.Collection("audit_events").Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []AuditEvent
	for cursor.Next(ctx) {
		var doc mongoAuditDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		r := doc.Audit
		startedAt, _ := agentserver.ParseTime(r.StartedAt)
		ev := AuditEvent{
			ID:             r.ID,
			UserID:         r.UserID,
			Username:       r.Username,
			TokenID:        r.TokenID,
			Cluster:        r.Cluster,
			Instance:       r.Instance,
			Action:         GatewayAction(r.Action),
			Session:        r.Session,
			CommandSummary: r.CommandSummary,
			CorrelationID:  r.CorrelationID,
			Status:         firstNonEmpty(r.Status, doc.Status),
			Error:          r.Error,
			BytesIn:        r.BytesIn,
			BytesOut:       r.BytesOut,
			Model:          r.Model,
			InputTokens:    r.InputTokens,
			OutputTokens:   r.OutputTokens,
			TotalTokens:    r.TotalTokens,
			StartedAt:      startedAt,
		}
		if r.EndedAt != "" {
			if endedAt, pErr := agentserver.ParseTime(r.EndedAt); pErr == nil {
				ev.EndedAt = endedAt
			}
		}
		out = append(out, ev)
	}
	return out, cursor.Err()
}
