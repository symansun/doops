package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoCredentialRecord struct {
	ID          string `bson:"id"`
	Name        string `bson:"name"`
	Description string `bson:"description,omitempty"`
	Scope       string `bson:"scope"`
	OwnerID     string `bson:"owner_id"`
	Type        string `bson:"type"`
	State       string `bson:"state"`
	RevokedAt   string `bson:"revoked_at"`
	CreatedBy   string `bson:"created_by"`
	CreatedAt   string `bson:"created_at"`
	UpdatedAt   string `bson:"updated_at"`
}

type mongoCredentialVersionRecord struct {
	ID                string `bson:"id"`
	CredentialID      string `bson:"credential_id"`
	PayloadCiphertext string `bson:"payload_ciphertext"`
	PayloadDigest     string `bson:"payload_digest"`
	State             string `bson:"state"`
	RevokedAt         string `bson:"revoked_at"`
	CreatedBy         string `bson:"created_by"`
	CreatedAt         string `bson:"created_at"`
	PromotedAt        string `bson:"promoted_at"`
}

type mongoCredentialAggregateDoc struct {
	Kind       string                       `bson:"kind"`
	Status     string                       `bson:"status"`
	UpdatedAt  string                       `bson:"updated_at"`
	Credential mongoCredentialRecord        `bson:"credential,omitempty"`
	Version    mongoCredentialVersionRecord `bson:"version,omitempty"`
}

func buildMongoCredentialDoc(resource CredentialResource) bson.D {
	updatedText := formatTime(resource.UpdatedAt.UTC())
	createdText := formatTime(resource.CreatedAt.UTC())
	revokedText := ""
	if resource.RevokedAt != nil && !resource.RevokedAt.IsZero() {
		revokedText = formatTime(resource.RevokedAt.UTC())
	}
	return bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "status", Value: string(resource.State)},
		{Key: "updated_at", Value: updatedText},
		{Key: "credential", Value: bson.D{
			{Key: "id", Value: resource.ID},
			{Key: "name", Value: resource.Name},
			{Key: "description", Value: resource.Description},
			{Key: "scope", Value: string(resource.Scope)},
			{Key: "owner_id", Value: resource.OwnerID},
			{Key: "type", Value: string(resource.Type)},
			{Key: "state", Value: string(resource.State)},
			{Key: "revoked_at", Value: revokedText},
			{Key: "created_by", Value: resource.CreatedBy},
			{Key: "created_at", Value: createdText},
			{Key: "updated_at", Value: updatedText},
		}},
	}
}

func buildMongoCredentialVersionDoc(version CredentialVersion, ciphertext string, now time.Time) bson.D {
	createdText := formatTime(version.CreatedAt.UTC())
	updatedText := formatTime(now.UTC())
	promotedText := ""
	if version.PromotedAt != nil && !version.PromotedAt.IsZero() {
		promotedText = formatTime(version.PromotedAt.UTC())
	}
	revokedText := ""
	if version.RevokedAt != nil && !version.RevokedAt.IsZero() {
		revokedText = formatTime(version.RevokedAt.UTC())
	}
	return bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "status", Value: string(version.State)},
		{Key: "updated_at", Value: updatedText},
		{Key: "version", Value: bson.D{
			{Key: "id", Value: version.ID},
			{Key: "credential_id", Value: version.CredentialID},
			{Key: "payload_ciphertext", Value: ciphertext},
			{Key: "payload_digest", Value: version.PayloadDigest},
			{Key: "state", Value: string(version.State)},
			{Key: "revoked_at", Value: revokedText},
			{Key: "created_by", Value: version.CreatedBy},
			{Key: "created_at", Value: createdText},
			{Key: "promoted_at", Value: promotedText},
		}},
	}
}

func credentialResourceFromMongo(rec mongoCredentialRecord) CredentialResource {
	res := CredentialResource{
		ID:          rec.ID,
		Name:        rec.Name,
		Description: rec.Description,
		Scope:       CredentialScope(rec.Scope),
		OwnerID:     rec.OwnerID,
		Type:        agentserver.CredentialType(rec.Type),
		State:       CredentialState(rec.State),
		CreatedBy:   rec.CreatedBy,
	}
	if rec.CreatedAt != "" {
		res.CreatedAt, _ = agentserver.ParseTime(rec.CreatedAt)
	}
	if rec.UpdatedAt != "" {
		res.UpdatedAt, _ = agentserver.ParseTime(rec.UpdatedAt)
	}
	if rec.RevokedAt != "" {
		parsed, err := agentserver.ParseTime(rec.RevokedAt)
		if err == nil {
			res.RevokedAt = &parsed
		}
	}
	return res
}

func credentialVersionFromMongo(rec mongoCredentialVersionRecord) CredentialVersion {
	ver := CredentialVersion{
		ID:            rec.ID,
		CredentialID:  rec.CredentialID,
		PayloadDigest: rec.PayloadDigest,
		State:         CredentialVersionState(rec.State),
		CreatedBy:     rec.CreatedBy,
	}
	if rec.CreatedAt != "" {
		ver.CreatedAt, _ = agentserver.ParseTime(rec.CreatedAt)
	}
	if rec.PromotedAt != "" {
		parsed, err := agentserver.ParseTime(rec.PromotedAt)
		if err == nil {
			ver.PromotedAt = &parsed
		}
	}
	if rec.RevokedAt != "" {
		parsed, err := agentserver.ParseTime(rec.RevokedAt)
		if err == nil {
			ver.RevokedAt = &parsed
		}
	}
	return ver
}

func (s *MongoGatewayStore) canManageCredential(resource CredentialResource, actorID string) bool {
	if resource.Scope == CredentialScopePersonal {
		return resource.OwnerID == actorID || s.UserIsPlatformAdmin(actorID)
	}
	return s.UserIsPlatformAdmin(actorID)
}

// CreateCredentialAudited creates a credential metadata document in credentials
// and atomically binds/finishes the audit record when auditID is non-zero.
func (s *MongoGatewayStore) CreateCredentialAudited(req CredentialCreateRequest, auditID int64) (CredentialResource, error) {
	if s == nil || s.database == nil {
		return CredentialResource{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	req.Name = strings.TrimSpace(req.Name)
	req.OwnerID = strings.TrimSpace(req.OwnerID)
	req.CreatedBy = strings.TrimSpace(req.CreatedBy)
	if req.Name == "" || req.CreatedBy == "" {
		return CredentialResource{}, fmt.Errorf("credential name and creator are required")
	}
	description, err := normalizeCredentialDescription(req.Description)
	if err != nil {
		return CredentialResource{}, err
	}
	if !validCredentialScope(req.Scope) || !agentserver.ValidCredentialType(req.Type) {
		return CredentialResource{}, fmt.Errorf("invalid credential scope or type")
	}
	if req.Scope == CredentialScopePersonal && req.OwnerID == "" {
		return CredentialResource{}, fmt.Errorf("personal credential owner is required")
	}
	if req.Scope == CredentialScopePlatform {
		req.OwnerID = ""
	}
	now := time.Now().UTC()
	resource := CredentialResource{
		ID:          "cred_" + agentserver.RandomHex(12),
		Name:        req.Name,
		Description: description,
		Scope:       req.Scope,
		OwnerID:     req.OwnerID,
		Type:        req.Type,
		State:       CredentialStateActive,
		CreatedBy:   req.CreatedBy,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		if _, err := s.Collection("credentials").InsertOne(txCtx, buildMongoCredentialDoc(resource)); err != nil {
			return err
		}
		if auditID != 0 {
			res, err := s.Collection("audit_events").UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "audit_event"},
					{Key: "audit.id", Value: auditID},
					{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{"running", "executing"}}}},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "audit.credential_id", Value: resource.ID},
					{Key: "audit.session", Value: resource.ID},
				}}},
			)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
			if res.MatchedCount == 0 {
				return fmt.Errorf("%w: audit-%d not active", ErrCredentialAuditUnavailable, auditID)
			}
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success", EndedAt: now}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return CredentialResource{}, err
	}
	return resource, nil
}

func (s *MongoGatewayStore) credentialByID(id string) (CredentialResource, error) {
	if s == nil || s.database == nil {
		return CredentialResource{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoCredentialAggregateDoc
	err := s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: strings.TrimSpace(id)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return CredentialResource{}, ErrCredentialNotFound
	}
	if err != nil {
		return CredentialResource{}, err
	}
	return credentialResourceFromMongo(doc.Credential), nil
}

// CredentialByID returns one credential metadata record, excluding internal
// machine vault credentials.
func (s *MongoGatewayStore) CredentialByID(id string) (CredentialResource, error) {
	return s.credentialByID(id)
}

// ListCredentials returns credential metadata filtered by owner and/or scope,
// always excluding internal machine vault credentials.
func (s *MongoGatewayStore) ListCredentials(filter CredentialListFilter) ([]CredentialResource, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	clauses := bson.A{
		bson.D{{Key: "kind", Value: "credential"}},
	}
	if actorID := strings.TrimSpace(filter.ActorID); actorID != "" {
		clauses = append(clauses, bson.D{
			{Key: "credential.scope", Value: string(CredentialScopePersonal)},
			{Key: "credential.owner_id", Value: actorID},
		})
	}
	if filter.Scope != "" {
		if !validCredentialScope(filter.Scope) {
			return nil, fmt.Errorf("invalid credential scope")
		}
		clauses = append(clauses, bson.D{{Key: "credential.scope", Value: string(filter.Scope)}})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{{Key: "$and", Value: clauses}},
		options.Find().SetSort(bson.D{{Key: "credential.created_at", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var resources []CredentialResource
	for cursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		resources = append(resources, credentialResourceFromMongo(doc.Credential))
	}
	return resources, cursor.Err()
}

// PutCredentialVersionAudited encrypts and stores a staged or immediately active
// credential version atomically with audit completion.
func (s *MongoGatewayStore) PutCredentialVersionAudited(req CredentialVersionPutRequest, auditID int64) (CredentialVersion, error) {
	if s == nil || s.database == nil {
		return CredentialVersion{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	req.CredentialID = strings.TrimSpace(req.CredentialID)
	req.CreatedBy = strings.TrimSpace(req.CreatedBy)
	if req.CredentialID == "" || req.CreatedBy == "" {
		return CredentialVersion{}, fmt.Errorf("credential id and creator are required")
	}
	if len(req.Payload) == 0 || !json.Valid(req.Payload) {
		return CredentialVersion{}, agentserver.ErrCredentialPayloadInvalid
	}
	resource, err := s.credentialByID(req.CredentialID)
	if err != nil {
		return CredentialVersion{}, err
	}
	if resource.State != CredentialStateActive {
		return CredentialVersion{}, ErrCredentialRevoked
	}
	if !s.canManageCredential(resource, req.CreatedBy) {
		return CredentialVersion{}, ErrCredentialForbidden
	}
	if err := agentserver.ValidateCredentialPayload(resource.Type, req.Payload); err != nil {
		return CredentialVersion{}, agentserver.ErrCredentialPayloadInvalid
	}

	digest := credentialPayloadDigest(req.Payload)
	now := time.Now().UTC()
	nowText := formatTime(now)
	version := CredentialVersion{
		ID:            "credver_" + agentserver.RandomHex(12),
		CredentialID:  resource.ID,
		PayloadDigest: digest,
		State:         CredentialVersionStaged,
		CreatedBy:     req.CreatedBy,
		CreatedAt:     now,
	}
	if req.Activate {
		version.State = CredentialVersionActive
		version.PromotedAt = &now
	}
	ciphertext, err := s.encryptSecretWithAAD(string(req.Payload), credentialPayloadAAD(resource.ID, version.ID, resource.Type, digest))
	if err != nil {
		return CredentialVersion{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		if req.Activate {
			if _, err := creds.UpdateMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "credential_version"},
					{Key: "version.credential_id", Value: resource.ID},
					{Key: "version.state", Value: string(CredentialVersionActive)},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "status", Value: string(CredentialVersionSuperseded)},
					{Key: "updated_at", Value: nowText},
					{Key: "version.state", Value: string(CredentialVersionSuperseded)},
				}}},
			); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		if _, err := creds.InsertOne(txCtx, buildMongoCredentialVersionDoc(version, ciphertext, now)); err != nil {
			return err
		}
		if _, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.id", Value: resource.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "credential.updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:    "success",
				VersionID: version.ID,
				EndedAt:   now,
			}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return CredentialVersion{}, err
	}
	return version, nil
}

// CredentialVersionByID returns one stored version metadata record.
func (s *MongoGatewayStore) CredentialVersionByID(credentialID, versionID string) (CredentialVersion, error) {
	if s == nil || s.database == nil {
		return CredentialVersion{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoCredentialAggregateDoc
	err := s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "version.id", Value: strings.TrimSpace(versionID)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return CredentialVersion{}, ErrCredentialVersionNotFound
	}
	if err != nil {
		return CredentialVersion{}, err
	}
	return credentialVersionFromMongo(doc.Version), nil
}

// CredentialVersionByState returns a single version in the requested lifecycle state.
func (s *MongoGatewayStore) CredentialVersionByState(credentialID string, state CredentialVersionState) (CredentialVersion, error) {
	if s == nil || s.database == nil {
		return CredentialVersion{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoCredentialAggregateDoc
	err := s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "version.state", Value: string(state)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return CredentialVersion{}, ErrCredentialVersionNotFound
	}
	if err != nil {
		return CredentialVersion{}, err
	}
	return credentialVersionFromMongo(doc.Version), nil
}

// CredentialVersions lists all versions for a credential ordered newest first.
func (s *MongoGatewayStore) CredentialVersions(credentialID string) ([]CredentialVersion, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.credential_id", Value: strings.TrimSpace(credentialID)},
		},
		options.Find().SetSort(bson.D{
			{Key: "version.created_at", Value: -1},
			{Key: "version.id", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	versions := make([]CredentialVersion, 0)
	for cursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		versions = append(versions, credentialVersionFromMongo(doc.Version))
	}
	return versions, cursor.Err()
}

// loadMongoManagedCredentialDetails batch-loads version and grant metadata for
// a set of already-authorized credential IDs in two indexed MongoDB queries,
// excluding encrypted payload ciphertext from the wire projection.
func loadMongoManagedCredentialDetails(
	ctx context.Context,
	s *MongoGatewayStore,
	ids []string,
) (map[string][]CredentialVersion, map[string][]CredentialGrant, error) {
	versionsByID := make(map[string][]CredentialVersion, len(ids))
	grantsByID := make(map[string][]CredentialGrant, len(ids))
	if len(ids) == 0 {
		return versionsByID, grantsByID, nil
	}
	if s == nil {
		return nil, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	db := s.database
	if db == nil {
		return nil, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cleanIDs := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id != "" {
			cleanIDs = append(cleanIDs, id)
		}
	}
	if len(cleanIDs) == 0 {
		return versionsByID, grantsByID, nil
	}

	col := db.Collection("credentials")

	verCur, err := col.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.credential_id", Value: bson.D{{Key: "$in", Value: cleanIDs}}},
		},
		options.Find().
			SetProjection(bson.D{{Key: "version.payload_ciphertext", Value: 0}}).
			SetSort(bson.D{
				{Key: "version.created_at", Value: -1},
				{Key: "version.id", Value: -1},
			}),
	)
	if err != nil {
		return nil, nil, err
	}
	defer verCur.Close(ctx)
	for verCur.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := verCur.Decode(&doc); err != nil {
			return nil, nil, err
		}
		v := credentialVersionFromMongo(doc.Version)
		versionsByID[v.CredentialID] = append(versionsByID[v.CredentialID], v)
	}
	if err := verCur.Err(); err != nil {
		return nil, nil, err
	}

	grantCur, err := col.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: bson.D{{Key: "$in", Value: cleanIDs}}},
		},
		options.Find().SetSort(bson.D{
			{Key: "grant.created_at", Value: -1},
			{Key: "grant.id", Value: -1},
		}),
	)
	if err != nil {
		return nil, nil, err
	}
	defer grantCur.Close(ctx)
	for grantCur.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := grantCur.Decode(&doc); err != nil {
			return nil, nil, err
		}
		g, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return nil, nil, err
		}
		grantsByID[g.CredentialID] = append(grantsByID[g.CredentialID], g)
	}
	if err := grantCur.Err(); err != nil {
		return nil, nil, err
	}

	return versionsByID, grantsByID, nil
}

// ActiveCredentialVersion returns the active version for an active credential.
func (s *MongoGatewayStore) ActiveCredentialVersion(credentialID string) (CredentialVersion, error) {
	if s == nil || s.database == nil {
		return CredentialVersion{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(credentialID)
	if err != nil {
		return CredentialVersion{}, err
	}
	if resource.State != CredentialStateActive {
		return CredentialVersion{}, ErrCredentialRevoked
	}
	return s.CredentialVersionByState(resource.ID, CredentialVersionActive)
}

// ResolveCredentialPayload decrypts a non-revoked credential version payload
// bound with AAD over resource ID, version ID, type, and payload digest.
func (s *MongoGatewayStore) ResolveCredentialPayload(credentialID, versionID string) (json.RawMessage, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	credentialID = strings.TrimSpace(credentialID)
	versionID = strings.TrimSpace(versionID)

	resource, err := s.credentialByID(credentialID)
	if errors.Is(err, ErrCredentialNotFound) {
		return nil, ErrCredentialVersionNotFound
	}
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoCredentialAggregateDoc
	err = s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.credential_id", Value: credentialID},
		{Key: "version.id", Value: versionID},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrCredentialVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	if resource.State == CredentialStateRevoked || CredentialVersionState(doc.Version.State) == CredentialVersionRevoked {
		return nil, ErrCredentialRevoked
	}
	plain, err := s.decryptSecretWithAAD(doc.Version.PayloadCiphertext, credentialPayloadAAD(resource.ID, doc.Version.ID, resource.Type, doc.Version.PayloadDigest))
	if err != nil {
		return nil, err
	}
	return json.RawMessage(plain), nil
}

// PromoteCredentialVersionAudited promotes a staged version to active,
// superseding any prior active version inside one transaction.
func (s *MongoGatewayStore) PromoteCredentialVersionAudited(credentialID, versionID, actorID string, auditID int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(credentialID)
	if err != nil {
		return err
	}
	if resource.State != CredentialStateActive {
		return ErrCredentialRevoked
	}
	if !s.canManageCredential(resource, strings.TrimSpace(actorID)) {
		return ErrCredentialForbidden
	}
	version, err := s.CredentialVersionByID(resource.ID, versionID)
	if err != nil {
		return err
	}
	if version.State != CredentialVersionStaged {
		return fmt.Errorf("credential version is not staged")
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.credential_id", Value: resource.ID},
				{Key: "version.state", Value: string(CredentialVersionActive)},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialVersionSuperseded)},
				{Key: "updated_at", Value: nowText},
				{Key: "version.state", Value: string(CredentialVersionSuperseded)},
			}}},
		); err != nil {
			return err
		}
		promoteRes, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.id", Value: version.ID},
				{Key: "version.state", Value: string(CredentialVersionStaged)},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialVersionActive)},
				{Key: "updated_at", Value: nowText},
				{Key: "version.state", Value: string(CredentialVersionActive)},
				{Key: "version.promoted_at", Value: nowText},
			}}},
		)
		if err != nil {
			return err
		}
		if promoteRes.MatchedCount == 0 {
			return fmt.Errorf("credential version is not staged")
		}
		if _, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.id", Value: resource.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "credential.updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:    "success",
				VersionID: version.ID,
				EndedAt:   now,
			}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
}
