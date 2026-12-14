package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const gatewayMongoEdgeRouteSeqDocID = "edge_route_seq"

func mongoEdgeRouteFromRecord(r mongoEdgeRouteRecord) EdgeRoute {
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
	return route
}

func bumpMongoEdgeRouteRevision(ctx context.Context, s *MongoGatewayStore, nowText string) error {
	col := s.Collection(gatewayMongoSchemaCollection)
	var cur struct {
		Version int64 `bson:"version"`
	}
	next := int64(2)
	err := col.FindOne(ctx, bson.D{{Key: "_id", Value: gatewayMongoEdgeRouteRevisionID}}).Decode(&cur)
	if err == nil {
		if cur.Version >= 1 {
			next = cur.Version + 1
		}
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	_, err = col.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoEdgeRouteRevisionID}},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "version", Value: next},
				{Key: "kind", Value: "edge_route_revision"},
				{Key: "updated_at", Value: nowText},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func nextMongoEdgeRouteID(ctx context.Context, s *MongoGatewayStore, nowText string) (int64, error) {
	var seq struct {
		Seq int64 `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)
	err := s.Collection(gatewayMongoSchemaCollection).FindOneAndUpdate(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoEdgeRouteSeqDocID}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: int64(1)}}},
			{Key: "$set", Value: bson.D{
				{Key: "kind", Value: "edge_route_seq"},
				{Key: "updated_at", Value: nowText},
			}},
		},
		opts,
	).Decode(&seq)
	return seq.Seq, err
}

// CreateMongoEdgeRoute normalizes, validates, and inserts an Edge route in MongoDB.
func CreateMongoEdgeRoute(s *MongoGatewayStore, req CreateEdgeRouteRequest) (EdgeRoute, error) {
	if s == nil || s.database == nil {
		return EdgeRoute{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	input, err := validateEdgeRouteInput(edgeRouteInput{
		Hostname: req.Hostname,
		Cluster:  req.Cluster,
		Instance: req.Instance,
		Backend:  req.Backend,
		Mode:     req.Mode,
		Enabled:  !req.Disabled,
		MaxConns: req.MaxConns,
		Note:     req.Note,
	})
	if err != nil {
		return EdgeRoute{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var created EdgeRoute
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		targets := s.Collection("targets")
		var existing mongoEdgeTargetDoc
		findErr := targets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "edge_route"},
			{Key: "edge_route.hostname", Value: input.Hostname},
		}).Decode(&existing)
		switch {
		case findErr == nil:
			return fmt.Errorf("%w: %s is route %d", ErrEdgeRouteExists, input.Hostname, existing.EdgeRoute.ID)
		case errors.Is(findErr, mongo.ErrNoDocuments):
		default:
			return findErr
		}

		nowText := formatTime(time.Now().UTC())
		id, err := nextMongoEdgeRouteID(txCtx, s, nowText)
		if err != nil {
			return err
		}
		rec := mongoEdgeRouteRecord{
			ID:        id,
			Hostname:  input.Hostname,
			Cluster:   input.Cluster,
			Instance:  input.Instance,
			Backend:   input.Backend,
			Mode:      input.Mode,
			Enabled:   input.Enabled,
			MaxConns:  input.MaxConns,
			Note:      input.Note,
			CreatedAt: nowText,
			UpdatedAt: nowText,
		}
		status := "disabled"
		if rec.Enabled {
			status = "enabled"
		}
		if _, err := targets.InsertOne(txCtx, bson.D{
			{Key: "kind", Value: "edge_route"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: nowText},
			{Key: "edge_route", Value: rec},
		}); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return fmt.Errorf("%w: %s", ErrEdgeRouteExists, input.Hostname)
			}
			return err
		}
		if err := bumpMongoEdgeRouteRevision(txCtx, s, nowText); err != nil {
			return err
		}
		created = mongoEdgeRouteFromRecord(rec)
		return nil
	})
	if err != nil {
		return EdgeRoute{}, err
	}
	return created, nil
}

// UpdateMongoEdgeRoute applies a partial update to an existing Edge route in MongoDB.
func UpdateMongoEdgeRoute(s *MongoGatewayStore, id int64, req UpdateEdgeRouteRequest) (EdgeRoute, error) {
	if s == nil || s.database == nil {
		return EdgeRoute{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var updated EdgeRoute
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		targets := s.Collection("targets")
		var doc mongoEdgeTargetDoc
		err := targets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "edge_route"},
			{Key: "edge_route.id", Value: id},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrEdgeRouteNotFound
		}
		if err != nil {
			return err
		}
		current := doc.EdgeRoute
		merged := edgeRouteInput{
			Hostname: current.Hostname,
			Cluster:  current.Cluster,
			Instance: current.Instance,
			Backend:  current.Backend,
			Mode:     current.Mode,
			Enabled:  current.Enabled,
			MaxConns: current.MaxConns,
			Note:     current.Note,
		}
		if req.Cluster != nil {
			merged.Cluster = *req.Cluster
		}
		if req.Instance != nil {
			merged.Instance = *req.Instance
		}
		if req.Backend != nil {
			merged.Backend = *req.Backend
		}
		if req.Mode != nil {
			merged.Mode = *req.Mode
		}
		if req.Enabled != nil {
			merged.Enabled = *req.Enabled
		}
		if req.MaxConns != nil {
			merged.MaxConns = *req.MaxConns
		}
		if req.Note != nil {
			merged.Note = *req.Note
		}
		validated, err := validateEdgeRouteInput(merged)
		if err != nil {
			return err
		}
		nowText := formatTime(time.Now().UTC())
		rec := mongoEdgeRouteRecord{
			ID:        current.ID,
			Hostname:  validated.Hostname,
			Cluster:   validated.Cluster,
			Instance:  validated.Instance,
			Backend:   validated.Backend,
			Mode:      validated.Mode,
			Enabled:   validated.Enabled,
			MaxConns:  validated.MaxConns,
			Note:      validated.Note,
			CreatedAt: current.CreatedAt,
			UpdatedAt: nowText,
		}
		status := "disabled"
		if rec.Enabled {
			status = "enabled"
		}
		if _, err := targets.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "edge_route"},
				{Key: "edge_route.id", Value: id},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: status},
				{Key: "updated_at", Value: nowText},
				{Key: "edge_route", Value: rec},
			}}},
		); err != nil {
			return err
		}
		if err := bumpMongoEdgeRouteRevision(txCtx, s, nowText); err != nil {
			return err
		}
		updated = mongoEdgeRouteFromRecord(rec)
		return nil
	})
	if err != nil {
		return EdgeRoute{}, err
	}
	return updated, nil
}

// DeleteMongoEdgeRoute removes an Edge route and bumps the route revision.
func DeleteMongoEdgeRoute(s *MongoGatewayStore, id int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		res, err := s.Collection("targets").DeleteOne(txCtx, bson.D{
			{Key: "kind", Value: "edge_route"},
			{Key: "edge_route.id", Value: id},
		})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			return ErrEdgeRouteNotFound
		}
		return bumpMongoEdgeRouteRevision(txCtx, s, formatTime(time.Now().UTC()))
	})
}

// ListMongoEdgeRoutes returns all Edge routes sorted by hostname.
func ListMongoEdgeRoutes(s *MongoGatewayStore) ([]EdgeRoute, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cur, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "edge_route"}},
		options.Find().SetSort(bson.D{{Key: "edge_route.hostname", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []EdgeRoute
	for cur.Next(ctx) {
		var doc mongoEdgeTargetDoc
		if err := cur.Decode(&doc); err != nil {
			return nil, err
		}
		out = append(out, mongoEdgeRouteFromRecord(doc.EdgeRoute))
	}
	return out, cur.Err()
}

// CreateMongoEdgeEnrollment mints a new Edge enrollment secret in MongoDB.
func CreateMongoEdgeEnrollment(s *MongoGatewayStore, cluster, instance string) (CreatedEdgeEnrollment, error) {
	if s == nil || s.database == nil {
		return CreatedEdgeEnrollment{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return CreatedEdgeEnrollment{}, errors.New("edge enrollment requires cluster and instance")
	}
	id := "een_" + randomHex(12)
	prefix := "dge_een"
	plain := prefix + "_" + id + "_" + randomHex(32)
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("targets").InsertOne(ctx, bson.D{
		{Key: "kind", Value: "edge_enrollment"},
		{Key: "status", Value: "active"},
		{Key: "updated_at", Value: nowText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: cluster},
			{Key: "instance", Value: instance},
		}},
		{Key: "enrollment", Value: mongoAgentEnrollmentRecord{
			ID:        id,
			Cluster:   cluster,
			Instance:  instance,
			Prefix:    prefix,
			Hash:      tokenFastHash(plain),
			RevokedAt: "",
			CreatedAt: nowText,
		}},
	})
	if err != nil {
		return CreatedEdgeEnrollment{}, err
	}
	return CreatedEdgeEnrollment{ID: id, Prefix: prefix, Plaintext: plain, Cluster: cluster, Instance: instance}, nil
}

// RevokeMongoEdgeEnrollment marks an active Edge enrollment revoked.
func RevokeMongoEdgeEnrollment(s *MongoGatewayStore, id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "edge_enrollment"},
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

// ListMongoEdgeEnrollments lists all Edge enrollments sorted by created_at.
func ListMongoEdgeEnrollments(s *MongoGatewayStore) ([]EdgeEnrollment, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cur, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "edge_enrollment"}},
		options.Find().SetSort(bson.D{{Key: "enrollment.created_at", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []EdgeEnrollment
	for cur.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := cur.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Enrollment
		createdAt, _ := parseTime(rec.CreatedAt)
		out = append(out, EdgeEnrollment{
			ID:        rec.ID,
			Cluster:   rec.Cluster,
			Instance:  rec.Instance,
			Prefix:    rec.Prefix,
			Revoked:   rec.RevokedAt != "",
			CreatedAt: createdAt,
		})
	}
	return out, cur.Err()
}

// UpdateMongoAgentInstanceStatus updates an orchestrated agent_instance's status.
func UpdateMongoAgentInstanceStatus(ctx context.Context, s *MongoGatewayStore, id, status, reason string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	status = strings.TrimSpace(status)
	if _, ok := agentOrchestrationStatuses[status]; !ok {
		return fmt.Errorf("%w: status", ErrAgentInstanceInvalid)
	}
	id = strings.TrimSpace(id)
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		var doc mongoAgentInstanceDoc
		err := s.Collection("targets").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.id", Value: id},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrAgentInstanceNotFound
		}
		if err != nil {
			return err
		}
		current := doc.Instance.Status
		if allowed := agentOrchestrationStatusTransitions[current]; allowed == nil {
			return fmt.Errorf("%w: current status %q", ErrAgentInstanceTransition, current)
		} else if _, ok := allowed[status]; !ok {
			return fmt.Errorf("%w: %s -> %s", ErrAgentInstanceTransition, current, status)
		}
		nowText := time.Now().UTC().Format(time.RFC3339Nano)
		_, err = s.Collection("targets").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_instance"},
				{Key: "instance.id", Value: id},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: status},
				{Key: "updated_at", Value: nowText},
				{Key: "instance.status", Value: status},
				{Key: "instance.failure_reason", Value: reason},
				{Key: "instance.updated_at", Value: nowText},
			}}},
		)
		return err
	})
}

// seedMongoBuiltinSystemMCPServers ensures built-in system MCP servers exist
// and keep their core read/apply tool lists synced on boot.
func seedMongoBuiltinSystemMCPServers(ctx context.Context, s *MongoGatewayStore) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := validateCoreMCPContracts(); err != nil {
		return err
	}
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	skillsCol := s.Collection("skills")

	for _, spec := range builtinSystemMCPServers {
		if len(spec.Args) == 0 {
			return fmt.Errorf("builtin MCP server %q has no domain argument", spec.Slug)
		}
		contract, ok := coreMCPContractForDomain(spec.Args[len(spec.Args)-1])
		if !ok || contract.ServerSlug != spec.Slug {
			return fmt.Errorf("builtin MCP server %q has no matching core contract", spec.Slug)
		}
		readTools := coreMCPReadToolsForTarget(contract.Domain, true)
		applyTools := coreMCPApplyToolsForTarget(contract.Domain, true)

		var existing mongoSkillsAggregateDoc
		err := skillsCol.FindOne(ctx, bson.D{
			{Key: "kind", Value: "platform_mcp_server"},
			{Key: "mcp.slug", Value: spec.Slug},
		}).Decode(&existing)
		if err == nil {
			if existing.MCP.Scope == "system" {
				_, updErr := skillsCol.UpdateOne(
					ctx,
					bson.D{
						{Key: "kind", Value: "platform_mcp_server"},
						{Key: "mcp.slug", Value: spec.Slug},
						{Key: "mcp.scope", Value: "system"},
					},
					bson.D{{Key: "$set", Value: bson.D{
						{Key: "mcp.read_tools", Value: readTools},
						{Key: "mcp.apply_tools", Value: applyTools},
					}}},
				)
				if updErr != nil {
					return updErr
				}
			}
			continue
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return err
		}
		rec := platformMCPServerRecord{
			Slug:            spec.Slug,
			Name:            spec.Name,
			Description:     spec.Description,
			Scope:           "system",
			Transport:       spec.Transport,
			Command:         spec.Command,
			Args:            append([]string(nil), spec.Args...),
			TargetModes:     append([]string(nil), spec.TargetModes...),
			ReadTools:       readTools,
			ApplyTools:      applyTools,
			Enabled:         true,
			AutoStart:       spec.AutoStart,
			ToolTimeoutSecs: spec.ToolTimeoutSecs,
			OwnerID:         "system",
			OwnerName:       "系统内置",
			CreatedAtMs:     nowMs,
			UpdatedAtMs:     nowMs,
		}
		if _, insErr := skillsCol.InsertOne(ctx, buildMongoMCPServerDoc(rec, "{}", "{}", now)); insErr != nil && !mongo.IsDuplicateKeyError(insErr) {
			return insErr
		}
	}
	return nil
}
