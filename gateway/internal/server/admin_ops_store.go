package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoAgentInstanceRecord struct {
	ID              string   `bson:"id"`
	RequestID       string   `bson:"request_id"`
	Name            string   `bson:"name"`
	TenantID        string   `bson:"tenant_id"`
	Cluster         string   `bson:"cluster"`
	Instance        string   `bson:"instance"`
	Namespace       string   `bson:"namespace"`
	GatewayURL      string   `bson:"gateway_url"`
	ImageRepository string   `bson:"image_repository"`
	ImageDigest     string   `bson:"image_digest"`
	SkillProfile    string   `bson:"skill_profile"`
	SkillSlugs      []string `bson:"skill_slugs"`
	HostAccess      bool     `bson:"host_access"`
	Kubeconfig      string   `bson:"kubeconfig_source"`
	Status          string   `bson:"status"`
	FailureReason   string   `bson:"failure_reason"`
	CreatedBy       string   `bson:"created_by"`
	CreatedAt       string   `bson:"created_at"`
	UpdatedAt       string   `bson:"updated_at"`
}

type mongoAgentAssignmentRecord struct {
	InstanceID   string `bson:"instance_id"`
	UserID       string `bson:"user_id"`
	Role         string `bson:"role"`
	CreatedBy    string `bson:"created_by"`
	CreatedAt    string `bson:"created_at"`
	RevokedAt    string `bson:"revoked_at"`
	GrantCreated bool   `bson:"grant_created"`
}

type mongoAgentInstanceDoc struct {
	Kind       string                     `bson:"kind"`
	Status     string                     `bson:"status"`
	UpdatedAt  string                     `bson:"updated_at"`
	Target     bson.D                     `bson:"target"`
	Instance   mongoAgentInstanceRecord   `bson:"instance,omitempty"`
	Assignment mongoAgentAssignmentRecord `bson:"assignment,omitempty"`
}

func buildMongoAgentInstanceDoc(rec AgentInstance) bson.D {
	slugs := append([]string(nil), rec.SkillSlugs...)
	if slugs == nil {
		slugs = []string{}
	}
	return bson.D{
		{Key: "kind", Value: "agent_instance"},
		{Key: "status", Value: rec.Status},
		{Key: "updated_at", Value: rec.UpdatedAt},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: rec.Cluster},
			{Key: "instance", Value: rec.Instance},
		}},
		{Key: "instance", Value: mongoAgentInstanceRecord{
			ID:              rec.ID,
			RequestID:       rec.RequestID,
			Name:            rec.Name,
			TenantID:        rec.TenantID,
			Cluster:         rec.Cluster,
			Instance:        rec.Instance,
			Namespace:       rec.Namespace,
			GatewayURL:      rec.GatewayURL,
			ImageRepository: rec.ImageRepository,
			ImageDigest:     rec.ImageDigest,
			SkillProfile:    rec.SkillProfile,
			SkillSlugs:      slugs,
			HostAccess:      rec.HostAccess,
			Kubeconfig:      rec.Kubeconfig,
			Status:          rec.Status,
			FailureReason:   rec.FailureReason,
			CreatedBy:       rec.CreatedBy,
			CreatedAt:       rec.CreatedAt,
			UpdatedAt:       rec.UpdatedAt,
		}},
	}
}

func agentInstanceFromMongo(rec mongoAgentInstanceRecord) AgentInstance {
	slugs := append([]string(nil), rec.SkillSlugs...)
	if slugs == nil {
		slugs = []string{}
	}
	return AgentInstance{
		ID:              rec.ID,
		RequestID:       rec.RequestID,
		Name:            rec.Name,
		TenantID:        rec.TenantID,
		Cluster:         rec.Cluster,
		Instance:        rec.Instance,
		Namespace:       rec.Namespace,
		GatewayURL:      rec.GatewayURL,
		ImageRepository: rec.ImageRepository,
		ImageDigest:     rec.ImageDigest,
		SkillProfile:    rec.SkillProfile,
		SkillSlugs:      slugs,
		HostAccess:      rec.HostAccess,
		Kubeconfig:      rec.Kubeconfig,
		Status:          rec.Status,
		FailureReason:   rec.FailureReason,
		CreatedBy:       rec.CreatedBy,
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
	}
}

func (s *MongoGatewayStore) findAgentInstanceInContext(ctx context.Context, filter bson.D) (AgentInstance, bool, error) {
	var doc mongoAgentInstanceDoc
	err := s.Collection("targets").FindOne(ctx, filter).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return AgentInstance{}, false, nil
	}
	if err != nil {
		return AgentInstance{}, false, err
	}
	return agentInstanceFromMongo(doc.Instance), true, nil
}

func (s *MongoGatewayStore) CreateAgentInstance(ctx context.Context, req AgentInstanceCreateRequest) (AgentInstance, error) {
	if s == nil || s.database == nil {
		return AgentInstance{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	if req.Kubeconfig == "" {
		req.Kubeconfig = "serviceAccount"
	}
	if err := validateAgentInstanceCreateRequest(req); err != nil {
		return AgentInstance{}, err
	}
	req.SkillSlugs = normalizeAgentSkillSlugs(req.SkillSlugs)

	var result AgentInstance
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if existing, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.request_id", Value: req.RequestID},
		}); err != nil {
			return err
		} else if ok {
			if sameAgentInstanceCreateRequest(existing, req) {
				result = existing
				return nil
			}
			return fmt.Errorf("%w: request_id already used", ErrAgentInstanceConflict)
		}

		activeStatuses := bson.D{{Key: "$nin", Value: bson.A{"deleted", "failed"}}}
		if _, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.cluster", Value: req.Cluster},
			{Key: "instance.instance", Value: req.Instance},
			{Key: "instance.status", Value: activeStatuses},
		}); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("%w: cluster/instance already exists", ErrAgentInstanceConflict)
		}

		if _, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.name", Value: req.Name},
			{Key: "instance.status", Value: activeStatuses},
		}); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("%w: name already exists", ErrAgentInstanceConflict)
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		rec := AgentInstance{
			ID:              "ai-" + agentserver.RandomHex(16),
			RequestID:       req.RequestID,
			Name:            req.Name,
			TenantID:        req.TenantID,
			Cluster:         req.Cluster,
			Instance:        req.Instance,
			Namespace:       req.Namespace,
			GatewayURL:      req.GatewayURL,
			ImageRepository: req.ImageRepository,
			ImageDigest:     req.ImageDigest,
			SkillProfile:    req.SkillProfile,
			SkillSlugs:      req.SkillSlugs,
			HostAccess:      false,
			Kubeconfig:      "serviceAccount",
			Status:          "pending",
			CreatedBy:       req.CreatedBy,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if _, err := s.Collection("targets").InsertOne(txCtx, buildMongoAgentInstanceDoc(rec)); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return fmt.Errorf("%w: agent instance already exists", ErrAgentInstanceConflict)
			}
			return err
		}
		result = rec
		return nil
	})
	if err != nil && errors.Is(err, ErrAgentInstanceConflict) {
		if existing, ok, lookupErr := s.findAgentInstanceInContext(ctx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.request_id", Value: req.RequestID},
		}); lookupErr == nil && ok {
			if sameAgentInstanceCreateRequest(existing, req) {
				return existing, nil
			}
			return AgentInstance{}, fmt.Errorf("%w: request_id already used", ErrAgentInstanceConflict)
		}
	}
	return result, err
}

func (s *MongoGatewayStore) GetAgentInstance(ctx context.Context, id string) (AgentInstance, error) {
	if s == nil || s.database == nil {
		return AgentInstance{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	rec, ok, err := s.findAgentInstanceInContext(ctx, bson.D{
		{Key: "kind", Value: "agent_instance"},
		{Key: "instance.id", Value: id},
	})
	if err != nil {
		return AgentInstance{}, err
	}
	if !ok {
		return AgentInstance{}, ErrAgentInstanceNotFound
	}
	return rec, nil
}

func (s *MongoGatewayStore) ListAgentInstances(ctx context.Context) ([]AgentInstance, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "agent_instance"}},
		options.Find().SetSort(bson.D{
			{Key: "instance.created_at", Value: -1},
			{Key: "instance.id", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []AgentInstance
	for cursor.Next(ctx) {
		var doc mongoAgentInstanceDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		out = append(out, agentInstanceFromMongo(doc.Instance))
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) ListAgentAssignments(ctx context.Context, instanceID string) ([]AgentInstanceAssignment, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_instance_assignment"},
			{Key: "assignment.instance_id", Value: instanceID},
		},
		options.Find().SetSort(bson.D{
			{Key: "assignment.created_at", Value: 1},
			{Key: "assignment.user_id", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []AgentInstanceAssignment
	for cursor.Next(ctx) {
		var doc mongoAgentInstanceDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		a := doc.Assignment
		out = append(out, AgentInstanceAssignment{
			InstanceID:   a.InstanceID,
			UserID:       a.UserID,
			Role:         a.Role,
			CreatedBy:    a.CreatedBy,
			CreatedAt:    a.CreatedAt,
			RevokedAt:    a.RevokedAt,
			GrantCreated: a.GrantCreated,
		})
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) AssignAgentInstanceWithGrant(
	ctx context.Context,
	instanceID, userID, role, createdBy string,
) (AgentInstanceAssignment, error) {
	if s == nil || s.database == nil {
		return AgentInstanceAssignment{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	instanceID = strings.TrimSpace(instanceID)
	userID = strings.TrimSpace(userID)
	role = strings.TrimSpace(role)
	createdBy = strings.TrimSpace(createdBy)
	if instanceID == "" || userID == "" || role == "" || createdBy == "" {
		return AgentInstanceAssignment{}, fmt.Errorf("%w: assignment", ErrAgentInstanceInvalid)
	}

	var result AgentInstanceAssignment
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		inst, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.id", Value: instanceID},
		})
		if err != nil {
			return err
		}
		if !ok {
			return ErrAgentInstanceNotFound
		}
		if inst.Status != "ready" {
			return fmt.Errorf("%w: instance is %s", ErrAgentInstanceConflict, inst.Status)
		}

		userRec, userFound, err := s.findUserByIDAny(txCtx, userID)
		if err != nil {
			return err
		}
		if !userFound || userRec.Disabled != 0 {
			return fmt.Errorf("%w: user", ErrAgentInstanceInvalid)
		}

		var existingDoc mongoAgentInstanceDoc
		assignmentExists := true
		err = s.Collection("targets").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance_assignment"},
			{Key: "assignment.instance_id", Value: instanceID},
			{Key: "assignment.user_id", Value: userID},
		}).Decode(&existingDoc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			assignmentExists = false
		} else if err != nil {
			return err
		}

		targetGrantCount, err := s.Collection("targets").CountDocuments(txCtx, bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: userID},
			{Key: "grant.cluster", Value: bson.D{{Key: "$in", Value: bson.A{"*", inst.Cluster}}}},
			{Key: "grant.instance", Value: bson.D{{Key: "$in", Value: bson.A{"*", inst.Instance}}}},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}

		grantCreated := userRec.IsAdmin == 0 && targetGrantCount == 0
		if assignmentExists && existingDoc.Assignment.RevokedAt == "" && existingDoc.Assignment.GrantCreated {
			grantCreated = true
		}

		if grantCreated {
			if _, err := s.upsertTargetGrantInContext(txCtx, userID, inst.Cluster, inst.Instance); err != nil {
				return err
			}
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		rec := mongoAgentAssignmentRecord{
			InstanceID:   instanceID,
			UserID:       userID,
			Role:         role,
			CreatedBy:    createdBy,
			CreatedAt:    now,
			RevokedAt:    "",
			GrantCreated: grantCreated,
		}
		_, err = s.Collection("targets").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_instance_assignment"},
				{Key: "assignment.instance_id", Value: instanceID},
				{Key: "assignment.user_id", Value: userID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "kind", Value: "agent_instance_assignment"},
				{Key: "status", Value: "active"},
				{Key: "updated_at", Value: now},
				{Key: "target", Value: bson.D{
					{Key: "cluster", Value: inst.Cluster},
					{Key: "instance", Value: inst.Instance},
				}},
				{Key: "assignment", Value: rec},
			}}},
			options.UpdateOne().SetUpsert(true),
		)
		if err != nil {
			return err
		}
		result = AgentInstanceAssignment{
			InstanceID:   instanceID,
			UserID:       userID,
			Role:         role,
			CreatedBy:    createdBy,
			CreatedAt:    now,
			RevokedAt:    "",
			GrantCreated: grantCreated,
		}
		return nil
	})
	return result, err
}

func (s *MongoGatewayStore) RevokeAgentInstanceAssignment(ctx context.Context, instanceID, userID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	instanceID = strings.TrimSpace(instanceID)
	userID = strings.TrimSpace(userID)
	if instanceID == "" || userID == "" {
		return fmt.Errorf("%w: assignment", ErrAgentInstanceInvalid)
	}
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		var doc mongoAgentInstanceDoc
		err := s.Collection("targets").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance_assignment"},
			{Key: "assignment.instance_id", Value: instanceID},
			{Key: "assignment.user_id", Value: userID},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return sql.ErrNoRows
		}
		if err != nil {
			return err
		}
		if doc.Assignment.RevokedAt != "" {
			return sql.ErrNoRows
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := s.Collection("targets").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_instance_assignment"},
				{Key: "assignment.instance_id", Value: instanceID},
				{Key: "assignment.user_id", Value: userID},
				{Key: "assignment.revoked_at", Value: ""},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: "revoked"},
				{Key: "updated_at", Value: now},
				{Key: "assignment.revoked_at", Value: now},
			}}},
		); err != nil {
			return err
		}
		if doc.Assignment.GrantCreated {
			inst, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
				{Key: "kind", Value: "agent_instance"},
				{Key: "instance.id", Value: instanceID},
			})
			if err != nil {
				return err
			}
			if !ok {
				return ErrAgentInstanceNotFound
			}
			if _, err := s.Collection("targets").DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "grant"},
				{Key: "grant.user_id", Value: userID},
				{Key: "grant.cluster", Value: inst.Cluster},
				{Key: "grant.instance", Value: inst.Instance},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *MongoGatewayStore) RequestDeleteAgentInstance(ctx context.Context, instanceID, reason string) (AgentInstance, error) {
	if s == nil || s.database == nil {
		return AgentInstance{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return AgentInstance{}, fmt.Errorf("%w: instance id", ErrAgentInstanceInvalid)
	}
	var result AgentInstance
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findAgentInstanceInContext(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance"},
			{Key: "instance.id", Value: instanceID},
		})
		if err != nil {
			return err
		}
		if !ok {
			return ErrAgentInstanceNotFound
		}
		if rec.Status == "deleted" {
			result = rec
			return nil
		}
		if allowed := agentOrchestrationStatusTransitions[rec.Status]; allowed == nil {
			return fmt.Errorf("%w: current status %q", ErrAgentInstanceTransition, rec.Status)
		} else if _, ok := allowed["deleting"]; !ok {
			return fmt.Errorf("%w: %s -> deleting", ErrAgentInstanceTransition, rec.Status)
		}

		cursor, err := s.Collection("targets").Find(txCtx, bson.D{
			{Key: "kind", Value: "agent_instance_assignment"},
			{Key: "assignment.instance_id", Value: instanceID},
			{Key: "assignment.revoked_at", Value: ""},
		})
		if err != nil {
			return err
		}
		type activeAssignment struct {
			userID       string
			grantCreated bool
		}
		var active []activeAssignment
		for cursor.Next(txCtx) {
			var doc mongoAgentInstanceDoc
			if err := cursor.Decode(&doc); err != nil {
				_ = cursor.Close(txCtx)
				return err
			}
			active = append(active, activeAssignment{
				userID:       doc.Assignment.UserID,
				grantCreated: doc.Assignment.GrantCreated,
			})
		}
		if err := cursor.Err(); err != nil {
			_ = cursor.Close(txCtx)
			return err
		}
		_ = cursor.Close(txCtx)

		now := time.Now().UTC().Format(time.RFC3339Nano)
		if len(active) > 0 {
			if _, err := s.Collection("targets").UpdateMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "agent_instance_assignment"},
					{Key: "assignment.instance_id", Value: instanceID},
					{Key: "assignment.revoked_at", Value: ""},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "status", Value: "revoked"},
					{Key: "updated_at", Value: now},
					{Key: "assignment.revoked_at", Value: now},
				}}},
			); err != nil {
				return err
			}
			for _, item := range active {
				if !item.grantCreated {
					continue
				}
				if _, err := s.Collection("targets").DeleteOne(txCtx, bson.D{
					{Key: "kind", Value: "grant"},
					{Key: "grant.user_id", Value: item.userID},
					{Key: "grant.cluster", Value: rec.Cluster},
					{Key: "grant.instance", Value: rec.Instance},
				}); err != nil {
					return err
				}
			}
		}

		if _, err := s.Collection("targets").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_instance"},
				{Key: "instance.id", Value: instanceID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: "deleting"},
				{Key: "updated_at", Value: now},
				{Key: "instance.status", Value: "deleting"},
				{Key: "instance.failure_reason", Value: reason},
				{Key: "instance.updated_at", Value: now},
			}}},
		); err != nil {
			return err
		}
		rec.Status = "deleting"
		rec.FailureReason = reason
		rec.UpdatedAt = now
		result = rec
		return nil
	})
	return result, err
}

func webhookEndpointFromMongo(rec mongoWebhookEndpointRecord) *WebhookEndpoint {
	events := append([]string(nil), rec.EventTypes...)
	sort.Strings(events)
	scenarios := append([]string(nil), rec.Scenarios...)
	sort.Strings(scenarios)
	actors := append([]string(nil), rec.ActorUsernames...)
	sort.Strings(actors)
	provider := rec.Provider
	if provider == "" {
		provider = WebhookProviderGeneric
	}
	var opts *WebhookProviderOptions
	if rec.ProviderOptions != nil {
		cp := *rec.ProviderOptions
		if len(rec.ProviderOptions.AtMobiles) > 0 {
			cp.AtMobiles = append([]string(nil), rec.ProviderOptions.AtMobiles...)
		}
		opts = &cp
	}
	return &WebhookEndpoint{
		ID:                rec.ID,
		Name:              rec.Name,
		Description:       rec.Description,
		Provider:          provider,
		HasSignSecret:     strings.TrimSpace(rec.SignSecretCiphertext) != "",
		URLHost:           rec.URLHost,
		URLSHA256:         rec.URLSHA256,
		Enabled:           rec.Enabled != 0,
		ScopeCluster:      rec.ScopeCluster,
		ScopeInstance:     rec.ScopeInstance,
		EventTypes:        events,
		Scenarios:         scenarios,
		MutationOnly:      rec.MutationOnly,
		ExcludeInternal:   rec.ExcludeInternal,
		ActorUsernames:    actors,
		ProviderOptions:   opts,
		CreatedBy:         rec.CreatedBy,
		CreatedAt:         rec.CreatedAt,
		UpdatedAt:         rec.UpdatedAt,
		LastSuccessAtMs:   rec.LastSuccessAtMs,
		LastFailureAtMs:   rec.LastFailureAtMs,
		LastErrorCategory: rec.LastErrorCategory,
	}
}

func (s *MongoGatewayStore) CreateWebhookEndpoint(ctx context.Context, in WebhookCreateInput) (*WebhookEndpoint, string, error) {
	if s == nil || s.database == nil {
		return nil, "", errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := validateWebhookName(in.Name); err != nil {
		return nil, "", err
	}
	if len(strings.TrimSpace(in.Description)) > webhookMaxDescription {
		return nil, "", ErrWebhookNameInvalid
	}
	provider, err := normalizeWebhookProvider(in.Provider)
	if err != nil {
		return nil, "", err
	}
	if err := validateWebhookScope(in.ScopeCluster, in.ScopeInstance); err != nil {
		return nil, "", err
	}
	events, err := normalizeWebhookEventTypes(in.EventTypes)
	if err != nil {
		return nil, "", err
	}
	scenarios, err := normalizeWebhookScenarios(in.Scenarios)
	if err != nil {
		return nil, "", err
	}
	actors, err := normalizeWebhookActorUsernames(in.ActorUsernames)
	if err != nil {
		return nil, "", err
	}
	signSecret, err := validateWebhookSignSecret(in.SignSecret)
	if err != nil {
		return nil, "", err
	}
	providerOpts, err := normalizeWebhookProviderOptions(in.ProviderOptions)
	if err != nil {
		return nil, "", err
	}
	normalized, host, digest, err := validateWebhookURLForProvider(ctx, provider, in.URL)
	if err != nil {
		return nil, "", err
	}
	count, err := s.Collection("outbox").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "endpoint.deleted_at", Value: ""},
	})
	if err != nil {
		return nil, "", err
	}
	if count >= webhookMaxEndpoints {
		return nil, "", ErrWebhookLimitExceeded
	}
	id := randomWebhookID("wh_", 12)
	secret := randomWebhookID("", webhookSecretBytes)
	urlCipher, err := s.encryptSecretWithAAD(normalized, webhookAADURL(id))
	if err != nil {
		return nil, "", err
	}
	secretCipher, err := s.encryptSecretWithAAD(secret, webhookAADSecret(id))
	if err != nil {
		return nil, "", err
	}
	signSecretCipher := ""
	if signSecret != "" {
		signSecretCipher, err = s.encryptSecretWithAAD(signSecret, webhookAADSignSecret(id))
		if err != nil {
			return nil, "", err
		}
	}
	now := time.Now().UTC()
	nowText := webhookTS(now)
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	sort.Strings(events)
	rec := mongoWebhookEndpointRecord{
		ID:                   id,
		Name:                 strings.TrimSpace(in.Name),
		Description:          strings.TrimSpace(in.Description),
		Provider:             provider,
		URLHost:              host,
		URLSHA256:            digest,
		ScopeCluster:         strings.TrimSpace(in.ScopeCluster),
		ScopeInstance:        strings.TrimSpace(in.ScopeInstance),
		EventTypes:           events,
		Scenarios:            scenarios,
		MutationOnly:         in.MutationOnly,
		ExcludeInternal:      in.ExcludeInternal,
		ActorUsernames:       actors,
		ProviderOptions:      providerOpts,
		CreatedBy:            in.CreatedBy,
		CreatedAt:            nowText,
		UpdatedAt:            nowText,
		Enabled:              agentserver.BoolInt(enabled),
		URLCiphertext:        urlCipher,
		SecretCiphertext:     secretCipher,
		SignSecretCiphertext: signSecretCipher,
	}
	if _, err := s.Collection("outbox").InsertOne(ctx, buildMongoOutboxEndpointDoc(rec, now)); err != nil {
		return nil, "", err
	}
	ep, err := s.GetWebhookEndpoint(ctx, id)
	if err != nil {
		return nil, "", err
	}
	return ep, secret, nil
}

func (s *MongoGatewayStore) GetWebhookEndpoint(ctx context.Context, id string) (*WebhookEndpoint, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoOutboxAggregateDoc
	err := s.Collection("outbox").FindOne(ctx, bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "endpoint.id", Value: id},
		{Key: "endpoint.deleted_at", Value: ""},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrWebhookNotFound
	}
	if err != nil {
		return nil, err
	}
	return webhookEndpointFromMongo(doc.Endpoint), nil
}

func (s *MongoGatewayStore) ListWebhookEndpoints(ctx context.Context) ([]*WebhookEndpoint, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("outbox").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.deleted_at", Value: ""},
		},
		options.Find().
			SetSort(bson.D{
				{Key: "endpoint.created_at", Value: -1},
				{Key: "endpoint.id", Value: -1},
			}).
			SetLimit(webhookMaxEndpoints),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := make([]*WebhookEndpoint, 0, 8)
	for cursor.Next(ctx) {
		var doc mongoOutboxAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		out = append(out, webhookEndpointFromMongo(doc.Endpoint))
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) UpdateWebhookEndpoint(ctx context.Context, id string, in WebhookUpdateInput) (*WebhookEndpoint, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ep, err := s.GetWebhookEndpoint(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		if err := validateWebhookName(*in.Name); err != nil {
			return nil, err
		}
		ep.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		if len(strings.TrimSpace(*in.Description)) > webhookMaxDescription {
			return nil, ErrWebhookNameInvalid
		}
		ep.Description = strings.TrimSpace(*in.Description)
	}
	if in.Provider != nil {
		provider, err := normalizeWebhookProvider(*in.Provider)
		if err != nil {
			return nil, err
		}
		ep.Provider = provider
	}
	cluster, instance := ep.ScopeCluster, ep.ScopeInstance
	if in.ScopeCluster != nil {
		cluster = strings.TrimSpace(*in.ScopeCluster)
	}
	if in.ScopeInstance != nil {
		instance = strings.TrimSpace(*in.ScopeInstance)
	}
	if err := validateWebhookScope(cluster, instance); err != nil {
		return nil, err
	}
	ep.ScopeCluster, ep.ScopeInstance = cluster, instance
	if in.Enabled != nil {
		ep.Enabled = *in.Enabled
	}
	if in.MutationOnly != nil {
		ep.MutationOnly = *in.MutationOnly
	}
	if in.ExcludeInternal != nil {
		ep.ExcludeInternal = *in.ExcludeInternal
	}
	var events []string
	if in.EventTypesSet {
		events, err = normalizeWebhookEventTypes(in.EventTypes)
		if err != nil {
			return nil, err
		}
		sort.Strings(events)
	}
	var scenarios []string
	if in.ScenariosSet {
		scenarios, err = normalizeWebhookScenarios(in.Scenarios)
		if err != nil {
			return nil, err
		}
	}
	var actors []string
	if in.ActorUsernamesSet {
		actors, err = normalizeWebhookActorUsernames(in.ActorUsernames)
		if err != nil {
			return nil, err
		}
	}
	var providerOpts *WebhookProviderOptions
	if in.ProviderOptionsSet {
		providerOpts, err = normalizeWebhookProviderOptions(in.ProviderOptions)
		if err != nil {
			return nil, err
		}
	}
	urlCipher, host, digest := "", "", ""
	if in.URL != nil {
		normalized, h, d, err := validateWebhookURLForProvider(ctx, ep.Provider, *in.URL)
		if err != nil {
			return nil, err
		}
		urlCipher, err = s.encryptSecretWithAAD(normalized, webhookAADURL(id))
		if err != nil {
			return nil, err
		}
		host, digest = h, d
	}
	signSecretCipher := ""
	updateSignSecret := false
	if in.ClearSignSecret {
		updateSignSecret = true
		signSecretCipher = ""
	} else if in.SignSecret != nil && strings.TrimSpace(*in.SignSecret) != "" {
		validatedSecret, err := validateWebhookSignSecret(*in.SignSecret)
		if err != nil {
			return nil, err
		}
		signSecretCipher, err = s.encryptSecretWithAAD(validatedSecret, webhookAADSignSecret(id))
		if err != nil {
			return nil, err
		}
		updateSignSecret = true
	}

	now := time.Now().UTC()
	nowText := webhookTS(now)
	status := "disabled"
	if ep.Enabled {
		status = "enabled"
	}
	setFields := bson.D{
		{Key: "status", Value: status},
		{Key: "updated_at", Value: nowText},
		{Key: "endpoint.name", Value: ep.Name},
		{Key: "endpoint.description", Value: ep.Description},
		{Key: "endpoint.provider", Value: ep.Provider},
		{Key: "endpoint.scope_cluster", Value: ep.ScopeCluster},
		{Key: "endpoint.scope_instance", Value: ep.ScopeInstance},
		{Key: "endpoint.enabled", Value: agentserver.BoolInt(ep.Enabled)},
		{Key: "endpoint.mutation_only", Value: ep.MutationOnly},
		{Key: "endpoint.exclude_internal", Value: ep.ExcludeInternal},
		{Key: "endpoint.updated_at", Value: nowText},
	}
	if urlCipher != "" {
		setFields = append(setFields,
			bson.E{Key: "endpoint.url_ciphertext", Value: urlCipher},
			bson.E{Key: "endpoint.url_host", Value: host},
			bson.E{Key: "endpoint.url_sha256", Value: digest},
		)
	}
	if updateSignSecret {
		setFields = append(setFields, bson.E{Key: "endpoint.sign_secret_ciphertext", Value: signSecretCipher})
	}
	if in.EventTypesSet {
		setFields = append(setFields, bson.E{Key: "endpoint.event_types", Value: events})
	}
	if in.ScenariosSet {
		setFields = append(setFields, bson.E{Key: "endpoint.scenarios", Value: scenarios})
	}
	if in.ActorUsernamesSet {
		setFields = append(setFields, bson.E{Key: "endpoint.actor_usernames", Value: actors})
	}
	if in.ProviderOptionsSet {
		setFields = append(setFields, bson.E{Key: "endpoint.provider_options", Value: providerOpts})
	}

	if err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		res, err := s.Collection("outbox").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "endpoint"},
				{Key: "endpoint.id", Value: id},
				{Key: "endpoint.deleted_at", Value: ""},
			},
			bson.D{{Key: "$set", Value: setFields}},
		)
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return ErrWebhookNotFound
		}
		if !ep.Enabled {
			if _, err := s.Collection("outbox").UpdateMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "delivery"},
					{Key: "delivery.endpoint_id", Value: id},
					{Key: "delivery.status", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "delivering"}}}},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "status", Value: "failed"},
					{Key: "updated_at", Value: nowText},
					{Key: "delivery.status", Value: "failed"},
					{Key: "delivery.error_category", Value: "endpoint_disabled"},
					{Key: "delivery.updated_at_ms", Value: now.UnixMilli()},
				}}},
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.GetWebhookEndpoint(ctx, id)
}

func (s *MongoGatewayStore) DeleteWebhookEndpoint(ctx context.Context, id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	nowText := webhookTS(now)
	res, err := s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.id", Value: id},
			{Key: "endpoint.deleted_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "deleted"},
			{Key: "updated_at", Value: nowText},
			{Key: "endpoint.deleted_at", Value: nowText},
			{Key: "endpoint.enabled", Value: 0},
			{Key: "endpoint.updated_at", Value: nowText},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrWebhookNotFound
	}
	_, _ = s.Collection("outbox").UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "delivery"},
			{Key: "delivery.endpoint_id", Value: id},
			{Key: "delivery.status", Value: bson.D{{Key: "$in", Value: bson.A{"pending", "delivering"}}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "failed"},
			{Key: "updated_at", Value: nowText},
			{Key: "delivery.status", Value: "failed"},
			{Key: "delivery.error_category", Value: "endpoint_deleted"},
			{Key: "delivery.updated_at_ms", Value: now.UnixMilli()},
		}}},
	)
	return nil
}

func (s *MongoGatewayStore) RotateWebhookSecret(ctx context.Context, id string) (string, error) {
	if s == nil || s.database == nil {
		return "", errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoOutboxAggregateDoc
	err := s.Collection("outbox").FindOne(ctx, bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "endpoint.id", Value: id},
		{Key: "endpoint.deleted_at", Value: ""},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", ErrWebhookNotFound
	}
	if err != nil {
		return "", err
	}
	oldSecret, err := s.decryptSecretWithAAD(doc.Endpoint.SecretCiphertext, webhookAADSecret(doc.Endpoint.ID))
	if err != nil {
		return "", err
	}
	secret := randomWebhookID("", webhookSecretBytes)
	cipher, err := s.encryptSecretWithAAD(secret, webhookAADSecret(doc.Endpoint.ID))
	if err != nil {
		return "", err
	}
	previousCipher, err := s.encryptSecretWithAAD(oldSecret, webhookAADPrevious(doc.Endpoint.ID))
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	nowText := webhookTS(now)
	expires := now.Add(webhookPreviousSecretTTL).UnixMilli()
	res, err := s.Collection("outbox").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "endpoint"},
			{Key: "endpoint.id", Value: id},
			{Key: "endpoint.deleted_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: nowText},
			{Key: "endpoint.previous_secret_ciphertext", Value: previousCipher},
			{Key: "endpoint.previous_secret_expires_at_ms", Value: expires},
			{Key: "endpoint.secret_ciphertext", Value: cipher},
			{Key: "endpoint.updated_at", Value: nowText},
		}}},
	)
	if err != nil {
		return "", err
	}
	if res.MatchedCount == 0 {
		return "", ErrWebhookNotFound
	}
	return secret, nil
}

func (s *MongoGatewayStore) enqueuePlatformEventInContext(ctx context.Context, ev PlatformEvent) (string, bool, error) {
	if ev.DedupeKey != "" {
		var existing mongoOutboxAggregateDoc
		err := s.Collection("outbox").FindOne(ctx, bson.D{
			{Key: "kind", Value: "event"},
			{Key: "event.idempotency_key", Value: ev.DedupeKey},
		}).Decode(&existing)
		if err == nil && existing.Event.ID != "" {
			return existing.Event.ID, false, nil
		}
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return "", false, err
		}
	}

	enrichPlatformEventActorUsername(ctx, s, &ev)

	now := time.Now().UTC()
	nowText := webhookTS(now)
	eventDoc := buildMongoOutboxEventDoc(mongoPlatformEventRecord{
		ID:             ev.ID,
		IdempotencyKey: ev.DedupeKey,
		Type:           ev.Type,
		BodyJSON:       string(ev.Body),
		OccurredAtMs:   ev.OccurredAt.UnixMilli(),
		OccurredAt:     ev.OccurredAt.UTC().Format(time.RFC3339Nano),
		ActorUserID:    ev.ActorUserID,
		ActorUsername:  ev.ActorUsername,
		ActorKind:      ev.ActorKind,
		Scenario:       ev.Scenario,
		RiskLevel:      ev.RiskLevel,
		Status:         ev.Status,
		Cluster:        ev.Cluster,
		Instance:       ev.Instance,
		CorrelationID:  ev.CorrelationID,
		CreatedAt:      nowText,
	}, now)
	if _, err := s.Collection("outbox").InsertOne(ctx, eventDoc); err != nil {
		if mongo.IsDuplicateKeyError(err) && ev.DedupeKey != "" {
			var existing mongoOutboxAggregateDoc
			if lookupErr := s.Collection("outbox").FindOne(ctx, bson.D{
				{Key: "kind", Value: "event"},
				{Key: "event.idempotency_key", Value: ev.DedupeKey},
			}).Decode(&existing); lookupErr == nil && existing.Event.ID != "" {
				return existing.Event.ID, false, nil
			}
		}
		return "", false, err
	}

	// Scheduled inspections that explicitly report zero meaningful activity and
	// zero risks/offline gaps are recorded in the event log without waking
	// external webhook channels, preventing empty-report noise.
	if isQuietIdleInspectionEvent(ev) {
		return ev.ID, true, nil
	}

	cursor, err := s.Collection("outbox").Find(ctx, bson.D{
		{Key: "kind", Value: "endpoint"},
		{Key: "endpoint.enabled", Value: 1},
		{Key: "endpoint.deleted_at", Value: ""},
		{Key: "endpoint.event_types", Value: ev.Type},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "endpoint.scope_cluster", Value: ""}},
			bson.D{
				{Key: "endpoint.scope_cluster", Value: ev.Cluster},
				{Key: "endpoint.scope_instance", Value: bson.D{{Key: "$in", Value: bson.A{"", ev.Instance}}}},
			},
		}},
	})
	if err != nil {
		return "", false, err
	}
	var endpointIDs []string
	for cursor.Next(ctx) {
		var doc mongoOutboxAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			_ = cursor.Close(ctx)
			return "", false, err
		}
		if doc.Endpoint.ID != "" && webhookEndpointMatchesEvent(doc.Endpoint, ev) {
			endpointIDs = append(endpointIDs, doc.Endpoint.ID)
		}
	}
	if err := cursor.Err(); err != nil {
		_ = cursor.Close(ctx)
		return "", false, err
	}
	_ = cursor.Close(ctx)

	if len(endpointIDs) > 0 {
		nowMs := now.UnixMilli()
		docs := make([]any, 0, len(endpointIDs))
		for _, endpointID := range endpointIDs {
			docs = append(docs, buildMongoOutboxDeliveryDoc(mongoWebhookDeliveryRecord{
				ID:              webhookDeliveryID(endpointID, ev.ID),
				EndpointID:      endpointID,
				EventID:         ev.ID,
				Status:          "pending",
				Attempt:         0,
				NextAttemptAtMs: nowMs,
				CreatedAtMs:     nowMs,
				UpdatedAtMs:     nowMs,
			}, now))
		}
		if _, err := s.Collection("outbox").InsertMany(ctx, docs); err != nil {
			return "", false, err
		}
	}
	return ev.ID, true, nil
}

func (s *MongoGatewayStore) EnqueuePlatformEvent(ctx context.Context, ev PlatformEvent) (string, bool, error) {
	if s == nil || s.database == nil {
		return "", false, errors.New("gateway_mongodb_store_uninitialized")
	}
	var (
		id       string
		inserted bool
	)
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		var innerErr error
		id, inserted, innerErr = s.enqueuePlatformEventInContext(txCtx, ev)
		return innerErr
	})
	if err != nil {
		return "", false, err
	}
	if inserted && s.webhookWake != nil {
		s.webhookWake()
	}
	return id, inserted, nil
}

func (s *MongoGatewayStore) EnqueueWebhookTestEvent(ctx context.Context, endpointID, actor string) (string, error) {
	if s == nil || s.database == nil {
		return "", errors.New("gateway_mongodb_store_uninitialized")
	}
	ep, err := s.GetWebhookEndpoint(ctx, endpointID)
	if err != nil {
		return "", err
	}
	if !ep.Enabled {
		return "", ErrWebhookEndpointDisabled
	}
	actorName := actor
	if u, err := s.FindUserByID(actor); err == nil && strings.TrimSpace(u.Name) != "" {
		actorName = u.Name
	}
	ev, err := newPlatformEvent("webhook.test", time.Now().UTC(), actor, ep.ScopeCluster, ep.ScopeInstance, "", map[string]any{
		"endpoint_id":    ep.ID,
		"endpoint_name":  ep.Name,
		"requested_by":   actor,
		"actor_user_id":  actor,
		"actor_username": actorName,
		"actor_kind":     "user",
		"scenario":       "platform_admin",
		"risk_level":     "read",
		"status":         "success",
	}, "")
	if err != nil {
		return "", err
	}
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		now := time.Now().UTC()
		nowMs := now.UnixMilli()
		nowText := webhookTS(now)
		if _, err := s.Collection("outbox").InsertOne(txCtx, buildMongoOutboxEventDoc(mongoPlatformEventRecord{
			ID:             ev.ID,
			IdempotencyKey: "",
			Type:           ev.Type,
			BodyJSON:       string(ev.Body),
			OccurredAtMs:   ev.OccurredAt.UnixMilli(),
			OccurredAt:     ev.OccurredAt.UTC().Format(time.RFC3339Nano),
			ActorUserID:    ev.ActorUserID,
			ActorUsername:  ev.ActorUsername,
			ActorKind:      ev.ActorKind,
			Scenario:       ev.Scenario,
			RiskLevel:      ev.RiskLevel,
			Status:         ev.Status,
			Cluster:        ev.Cluster,
			Instance:       ev.Instance,
			CorrelationID:  ev.CorrelationID,
			CreatedAt:      nowText,
		}, now)); err != nil {
			return err
		}
		_, err := s.Collection("outbox").InsertOne(txCtx, buildMongoOutboxDeliveryDoc(mongoWebhookDeliveryRecord{
			ID:              webhookDeliveryID(endpointID, ev.ID),
			EndpointID:      endpointID,
			EventID:         ev.ID,
			Status:          "pending",
			Attempt:         0,
			NextAttemptAtMs: nowMs,
			CreatedAtMs:     nowMs,
			UpdatedAtMs:     nowMs,
		}, now))
		return err
	})
	if err != nil {
		return "", err
	}
	if s.webhookWake != nil {
		s.webhookWake()
	}
	return ev.ID, nil
}

func (s *MongoGatewayStore) ListWebhookDeliveries(ctx context.Context, endpointID string, limit int) ([]WebhookDelivery, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	cursor, err := s.Collection("outbox").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "delivery"},
			{Key: "delivery.endpoint_id", Value: endpointID},
		},
		options.Find().
			SetSort(bson.D{
				{Key: "delivery.created_at_ms", Value: -1},
				{Key: "delivery.id", Value: -1},
			}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := make([]WebhookDelivery, 0)
	for cursor.Next(ctx) {
		var doc mongoOutboxAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		d := doc.Delivery
		out = append(out, WebhookDelivery{
			ID:              d.ID,
			EndpointID:      d.EndpointID,
			EventID:         d.EventID,
			Status:          d.Status,
			Attempt:         d.Attempt,
			NextAttemptAtMs: d.NextAttemptAtMs,
			ResponseStatus:  d.LastResponseStatus,
			ErrorCategory:   d.ErrorCategory,
			CreatedAtMs:     d.CreatedAtMs,
			UpdatedAtMs:     d.UpdatedAtMs,
			DeliveredAtMs:   d.DeliveredAtMs,
		})
	}
	return out, cursor.Err()
}

var _ adminPersistence = (*MongoGatewayStore)(nil)
