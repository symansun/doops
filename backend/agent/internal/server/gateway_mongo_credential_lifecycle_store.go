package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoCredentialGrantRecord struct {
	ID           string `bson:"id"`
	CredentialID string `bson:"credential_id"`
	GranteeID    string `bson:"grantee_id"`
	ScopeJSON    string `bson:"scope_json"`
	State        string `bson:"state"`
	RevokedAt    string `bson:"revoked_at"`
	CreatedBy    string `bson:"created_by"`
	CreatedAt    string `bson:"created_at"`
}

type mongoCredentialVerificationRecord struct {
	ID           string `bson:"id"`
	CredentialID string `bson:"credential_id"`
	VersionID    string `bson:"version_id"`
	GrantID      string `bson:"grant_id"`
	Use          string `bson:"use"`
	ContextKey   string `bson:"context_key"`
	RequestJSON  string `bson:"request_json"`
	EvidenceJSON string `bson:"evidence_json"`
	Status       string `bson:"status"`
	VerifiedAt   string `bson:"verified_at"`
}

type mongoCredentialMaterializationRecord struct {
	ID            string `bson:"id"`
	CredentialID  string `bson:"credential_id"`
	VersionID     string `bson:"version_id"`
	GrantID       string `bson:"grant_id"`
	Use           string `bson:"use"`
	ContextKey    string `bson:"context_key"`
	RequestJSON   string `bson:"request_json"`
	EvidenceJSON  string `bson:"evidence_json"`
	Status        string `bson:"status"`
	ErrorCategory string `bson:"error_category"`
	CreatedAt     string `bson:"created_at"`
	UpdatedAt     string `bson:"updated_at"`
}

type mongoCredentialBundleRecord struct {
	ID        string   `bson:"id"`
	Name      string   `bson:"name"`
	Scope     string   `bson:"scope"`
	OwnerID   string   `bson:"owner_id"`
	State     string   `bson:"state"`
	CreatedBy string   `bson:"created_by"`
	CreatedAt string   `bson:"created_at"`
	UpdatedAt string   `bson:"updated_at"`
	Items     []string `bson:"items"`
}

type mongoCredentialLifecycleDoc struct {
	Kind            string                               `bson:"kind"`
	Status          string                               `bson:"status"`
	UpdatedAt       string                               `bson:"updated_at"`
	Grant           mongoCredentialGrantRecord           `bson:"grant,omitempty"`
	Verification    mongoCredentialVerificationRecord    `bson:"verification,omitempty"`
	Materialization mongoCredentialMaterializationRecord `bson:"materialization,omitempty"`
	Bundle          mongoCredentialBundleRecord          `bson:"bundle,omitempty"`
}

type mongoPlatformModelPolicyDoc struct {
	Kind      string `bson:"kind"`
	Status    string `bson:"status"`
	UpdatedAt string `bson:"updated_at"`
	Policy    struct {
		ID                 string `bson:"id"`
		SharedCredentialID string `bson:"shared_credential_id"`
		UpdatedBy          string `bson:"updated_by"`
		UpdatedAt          string `bson:"updated_at"`
	} `bson:"policy"`
}

func buildMongoCredentialGrantDoc(grant CredentialGrant, scopeJSON string) bson.D {
	createdText := formatTime(grant.CreatedAt.UTC())
	revokedText := ""
	if grant.RevokedAt != nil && !grant.RevokedAt.IsZero() {
		revokedText = formatTime(grant.RevokedAt.UTC())
	}
	return bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "status", Value: string(grant.State)},
		{Key: "updated_at", Value: createdText},
		{Key: "grant", Value: bson.D{
			{Key: "id", Value: grant.ID},
			{Key: "credential_id", Value: grant.CredentialID},
			{Key: "grantee_id", Value: grant.CreatedBy},
			{Key: "scope_json", Value: scopeJSON},
			{Key: "state", Value: string(grant.State)},
			{Key: "revoked_at", Value: revokedText},
			{Key: "created_by", Value: grant.CreatedBy},
			{Key: "created_at", Value: createdText},
		}},
	}
}

func buildMongoCredentialVerificationDoc(v CredentialVerification, requestJSON, evidenceJSON string) bson.D {
	verifiedUTC := v.VerifiedAt.UTC()
	if verifiedUTC.IsZero() {
		verifiedUTC = time.Now().UTC()
	}
	verifiedText := formatTime(verifiedUTC)
	return bson.D{
		{Key: "kind", Value: "credential_verification"},
		{Key: "status", Value: "verified"},
		{Key: "updated_at", Value: verifiedText},
		{Key: "verification", Value: bson.D{
			{Key: "id", Value: v.ID},
			{Key: "credential_id", Value: v.CredentialID},
			{Key: "version_id", Value: v.VersionID},
			{Key: "grant_id", Value: v.GrantID},
			{Key: "use", Value: string(v.Use)},
			{Key: "context_key", Value: credentialMaterializationContextKey(v.Request)},
			{Key: "request_json", Value: requestJSON},
			{Key: "evidence_json", Value: evidenceJSON},
			{Key: "status", Value: "verified"},
			{Key: "verified_at", Value: verifiedText},
		}},
	}
}

func buildMongoCredentialMaterializationDoc(rec CredentialMaterializationRecord, requestJSON, evidenceJSON string) bson.D {
	createdText := formatTime(rec.CreatedAt.UTC())
	updatedText := formatTime(rec.UpdatedAt.UTC())
	return bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "status", Value: rec.Status},
		{Key: "updated_at", Value: updatedText},
		{Key: "materialization", Value: bson.D{
			{Key: "id", Value: rec.ID},
			{Key: "credential_id", Value: rec.CredentialID},
			{Key: "version_id", Value: rec.VersionID},
			{Key: "grant_id", Value: rec.GrantID},
			{Key: "use", Value: string(rec.Use)},
			{Key: "context_key", Value: rec.ContextKey},
			{Key: "request_json", Value: requestJSON},
			{Key: "evidence_json", Value: evidenceJSON},
			{Key: "status", Value: rec.Status},
			{Key: "error_category", Value: rec.ErrorCategory},
			{Key: "created_at", Value: createdText},
			{Key: "updated_at", Value: updatedText},
		}},
	}
}

func buildMongoCredentialBundleDoc(bundle CredentialBundle) bson.D {
	createdText := formatTime(bundle.CreatedAt.UTC())
	updatedText := formatTime(bundle.UpdatedAt.UTC())
	itemIDs := make([]string, 0, len(bundle.Items))
	for _, item := range bundle.Items {
		itemIDs = append(itemIDs, item.CredentialID)
	}
	return bson.D{
		{Key: "kind", Value: "credential_bundle"},
		{Key: "status", Value: string(bundle.State)},
		{Key: "updated_at", Value: updatedText},
		{Key: "bundle", Value: bson.D{
			{Key: "id", Value: bundle.ID},
			{Key: "name", Value: bundle.Name},
			{Key: "scope", Value: string(bundle.Scope)},
			{Key: "owner_id", Value: bundle.OwnerID},
			{Key: "state", Value: string(bundle.State)},
			{Key: "created_by", Value: bundle.CreatedBy},
			{Key: "created_at", Value: createdText},
			{Key: "updated_at", Value: updatedText},
			{Key: "items", Value: itemIDs},
		}},
	}
}

func credentialGrantFromMongo(rec mongoCredentialGrantRecord) (CredentialGrant, error) {
	grant := CredentialGrant{
		ID:           rec.ID,
		CredentialID: rec.CredentialID,
		State:        CredentialState(rec.State),
		CreatedBy:    rec.CreatedBy,
	}
	if err := json.Unmarshal([]byte(rec.ScopeJSON), &grant.Scope); err != nil {
		return CredentialGrant{}, err
	}
	grant.Scope = normalizeCredentialGrantScope(grant.Scope)
	if rec.CreatedAt != "" {
		grant.CreatedAt, _ = parseTime(rec.CreatedAt)
	}
	if rec.RevokedAt != "" {
		parsed, err := parseTime(rec.RevokedAt)
		if err == nil {
			grant.RevokedAt = &parsed
		}
	}
	return grant, nil
}

// ActiveModelProviderBindings returns all active modelProvider credential+grant
// pairs targeting the specified cluster and instance.
func (s *MongoGatewayStore) ActiveModelProviderBindings(cluster, instance string) ([]modelProviderBinding, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	credsCol := s.Collection("credentials")
	credCursor, err := credsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.state", Value: string(CredentialStateActive)},
			{Key: "credential.type", Value: string(CredentialTypeModelProvider)},
			{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: machineVaultScope}}},
		},
		options.Find().SetSort(bson.D{{Key: "credential.id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer credCursor.Close(ctx)

	resByID := make(map[string]CredentialResource)
	credIDs := make(bson.A, 0)
	for credCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := credCursor.Decode(&doc); err != nil {
			return nil, err
		}
		res := credentialResourceFromMongo(doc.Credential)
		resByID[res.ID] = res
		credIDs = append(credIDs, res.ID)
	}
	if err := credCursor.Err(); err != nil {
		return nil, err
	}
	if len(credIDs) == 0 {
		return []modelProviderBinding{}, nil
	}

	grantCursor, err := credsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: bson.D{{Key: "$in", Value: credIDs}}},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		},
		options.Find().SetSort(bson.D{
			{Key: "grant.credential_id", Value: 1},
			{Key: "grant.id", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer grantCursor.Close(ctx)

	bindings := make([]modelProviderBinding, 0)
	for grantCursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := grantCursor.Decode(&doc); err != nil {
			return nil, err
		}
		grant, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return nil, err
		}
		if grant.Scope.Cluster == cluster && grant.Scope.Instance == instance {
			res, ok := resByID[grant.CredentialID]
			if ok {
				bindings = append(bindings, modelProviderBinding{Resource: res, Grant: grant})
			}
		}
	}
	return bindings, grantCursor.Err()
}

func (s *MongoGatewayStore) modelProviderGrantConflicts(resource CredentialResource, scope CredentialGrantScope) (bool, error) {
	scope = normalizeCredentialGrantScope(scope)
	bindings, err := s.ActiveModelProviderBindings(scope.Cluster, scope.Instance)
	if err != nil {
		return false, err
	}
	credID := strings.TrimSpace(resource.ID)
	for _, binding := range bindings {
		if binding.Resource.ID == credID {
			continue
		}
		if resource.Scope == CredentialScopePersonal {
			if binding.Resource.Scope == CredentialScopePersonal && binding.Resource.OwnerID == resource.OwnerID {
				return true, nil
			}
			continue
		}
		if binding.Resource.Scope == CredentialScopePlatform {
			return true, nil
		}
	}
	return false, nil
}

// PlatformModelPolicy returns the platform-wide shared modelProvider policy
// resolved against active platform credentials in credentials.
func (s *MongoGatewayStore) PlatformModelPolicy() (PlatformModelPolicy, error) {
	if s == nil || s.database == nil {
		return PlatformModelPolicy{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoPlatformModelPolicyDoc
	err := s.Collection("skills").FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_model_policy"},
		{Key: "policy.id", Value: platformModelPolicyRowID},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return PlatformModelPolicy{}, nil
	}
	if err != nil {
		return PlatformModelPolicy{}, err
	}

	policy := PlatformModelPolicy{
		SharedCredentialID: strings.TrimSpace(doc.Policy.SharedCredentialID),
		UpdatedBy:          strings.TrimSpace(doc.Policy.UpdatedBy),
		UpdatedAt:          strings.TrimSpace(doc.Policy.UpdatedAt),
	}
	if policy.SharedCredentialID != "" {
		res, resErr := s.credentialByID(policy.SharedCredentialID)
		if resErr == nil && res.State == CredentialStateActive &&
			res.Scope == CredentialScopePlatform && res.Type == CredentialTypeModelProvider {
			if _, verErr := s.ActiveCredentialVersion(res.ID); verErr == nil {
				policy.SharedCredentialName = res.Name
				policy.SharedModelConfigured = true
				return policy, nil
			}
		}
		policy.SharedCredentialID = ""
	}
	return policy, nil
}

// ClearPlatformSharedModelIfMatches clears the shared platform modelProvider
// credential pointer if it currently references credentialID.
func (s *MongoGatewayStore) ClearPlatformSharedModelIfMatches(credentialID, actorID string) (bool, error) {
	if s == nil || s.database == nil {
		return false, errors.New("gateway_mongodb_store_uninitialized")
	}
	credentialID = strings.TrimSpace(credentialID)
	if credentialID == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_model_policy"},
			{Key: "policy.id", Value: platformModelPolicyRowID},
			{Key: "policy.shared_credential_id", Value: credentialID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: nowText},
			{Key: "policy.shared_credential_id", Value: ""},
			{Key: "policy.updated_by", Value: strings.TrimSpace(actorID)},
			{Key: "policy.updated_at", Value: nowText},
		}}},
	)
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}

// ListCredentialAccess lists active credentials with an active version and
// active grants targeting the given cluster and instance.
func (s *MongoGatewayStore) ListCredentialAccess(actorID, cluster, instance string) ([]CredentialListEntry, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	actorID = strings.TrimSpace(actorID)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if actorID == "" || cluster == "" || instance == "" {
		return nil, fmt.Errorf("credential actor, cluster, and instance are required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	credsCol := s.Collection("credentials")

	verCursor, err := credsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.state", Value: string(CredentialVersionActive)},
		},
		options.Find().SetProjection(bson.D{{Key: "version.credential_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	activeVersionCreds := make(map[string]struct{})
	for verCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := verCursor.Decode(&doc); err != nil {
			verCursor.Close(ctx)
			return nil, err
		}
		if doc.Version.CredentialID != "" {
			activeVersionCreds[doc.Version.CredentialID] = struct{}{}
		}
	}
	if err := verCursor.Err(); err != nil {
		verCursor.Close(ctx)
		return nil, err
	}
	_ = verCursor.Close(ctx)

	credCursor, err := credsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.state", Value: string(CredentialStateActive)},
			{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: machineVaultScope}}},
		},
		options.Find().SetSort(bson.D{{Key: "credential.created_at", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer credCursor.Close(ctx)

	var resources []CredentialResource
	credIDs := make(bson.A, 0)
	for credCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := credCursor.Decode(&doc); err != nil {
			return nil, err
		}
		if _, ok := activeVersionCreds[doc.Credential.ID]; !ok {
			continue
		}
		res := credentialResourceFromMongo(doc.Credential)
		resources = append(resources, res)
		credIDs = append(credIDs, res.ID)
	}
	if err := credCursor.Err(); err != nil {
		return nil, err
	}
	if len(credIDs) == 0 {
		return []CredentialListEntry{}, nil
	}

	grantCursor, err := credsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: bson.D{{Key: "$in", Value: credIDs}}},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		},
		options.Find().SetSort(bson.D{{Key: "grant.created_at", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer grantCursor.Close(ctx)

	grantsByCred := make(map[string][]CredentialGrant)
	for grantCursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := grantCursor.Decode(&doc); err != nil {
			return nil, err
		}
		grant, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return nil, err
		}
		if grant.Scope.Cluster != cluster || grant.Scope.Instance != instance {
			continue
		}
		grantsByCred[grant.CredentialID] = append(grantsByCred[grant.CredentialID], grant)
	}
	if err := grantCursor.Err(); err != nil {
		return nil, err
	}

	entries := make([]CredentialListEntry, 0, len(resources))
	for _, res := range resources {
		grants := grantsByCred[res.ID]
		if len(grants) == 0 {
			continue
		}
		entries = append(entries, CredentialListEntry{
			CredentialResource: res,
			Grants:             grants,
		})
	}
	return entries, nil
}

// CreateCredentialGrantAudited creates or refreshes a target grant for an active
// credential and finishes the associated audit event inside the transaction.
func (s *MongoGatewayStore) CreateCredentialGrantAudited(req CredentialGrantCreateRequest, auditID int64) (CredentialGrant, error) {
	if s == nil || s.database == nil {
		return CredentialGrant{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	req.CredentialID = strings.TrimSpace(req.CredentialID)
	req.CreatedBy = strings.TrimSpace(req.CreatedBy)
	if req.CredentialID == "" || req.CreatedBy == "" {
		return CredentialGrant{}, fmt.Errorf("credential and creator are required")
	}
	resource, err := s.credentialByID(req.CredentialID)
	if err != nil {
		return CredentialGrant{}, err
	}
	if resource.State != CredentialStateActive {
		return CredentialGrant{}, ErrCredentialRevoked
	}
	if !s.canManageCredential(resource, req.CreatedBy) {
		return CredentialGrant{}, ErrCredentialForbidden
	}

	grant := CredentialGrant{
		ID:           "credgrant_" + randomHex(12),
		CredentialID: resource.ID,
		Scope:        normalizeCredentialGrantScope(req.Scope),
		State:        CredentialStateActive,
		CreatedBy:    req.CreatedBy,
		CreatedAt:    time.Now().UTC(),
	}
	if grant.Scope.Use == "" {
		grant.Scope.Use = credentialUseForType(resource.Type)
	}
	if err := validateCredentialGrantScope(grant.Scope); err != nil {
		return CredentialGrant{}, err
	}
	if resource.Type == CredentialTypeModelProvider {
		if grant.Scope.Use != CredentialUseModelProvider {
			return CredentialGrant{}, errors.New("credential_use_mismatch")
		}
		conflict, err := s.modelProviderGrantConflicts(resource, grant.Scope)
		if err != nil {
			return CredentialGrant{}, err
		}
		if conflict {
			return CredentialGrant{}, errors.New("model_provider_already_bound")
		}
	}
	scopeJSON, err := json.Marshal(grant.Scope)
	if err != nil {
		return CredentialGrant{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var resultGrant CredentialGrant
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		cursor, err := creds.Find(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: grant.CredentialID},
				{Key: "grant.state", Value: string(CredentialStateActive)},
			},
			options.Find().SetSort(bson.D{{Key: "grant.id", Value: 1}}),
		)
		if err != nil {
			return err
		}
		var semanticMatches []CredentialGrant
		for cursor.Next(txCtx) {
			var doc mongoCredentialLifecycleDoc
			if err := cursor.Decode(&doc); err != nil {
				cursor.Close(txCtx)
				return err
			}
			existing, parseErr := credentialGrantFromMongo(doc.Grant)
			if parseErr != nil {
				cursor.Close(txCtx)
				return parseErr
			}
			if credentialScopeEqual(existing.Scope, grant.Scope) {
				semanticMatches = append(semanticMatches, existing)
			}
		}
		if err := cursor.Err(); err != nil {
			cursor.Close(txCtx)
			return err
		}
		_ = cursor.Close(txCtx)

		nowText := formatTime(grant.CreatedAt)
		if len(semanticMatches) >= 1 {
			existing := semanticMatches[0]
			needsUpdate := len(semanticMatches) > 1
			if !needsUpdate {
				existingScopeJSON, marshalErr := json.Marshal(existing.Scope)
				if marshalErr != nil {
					return marshalErr
				}
				needsUpdate = string(existingScopeJSON) != string(scopeJSON)
			}
			if needsUpdate {
				if _, err := creds.UpdateOne(
					txCtx,
					bson.D{
						{Key: "kind", Value: "credential_grant"},
						{Key: "grant.id", Value: existing.ID},
					},
					bson.D{{Key: "$set", Value: bson.D{
						{Key: "status", Value: string(CredentialStateActive)},
						{Key: "updated_at", Value: nowText},
						{Key: "grant.scope_json", Value: string(scopeJSON)},
						{Key: "grant.created_by", Value: grant.CreatedBy},
						{Key: "grant.created_at", Value: nowText},
						{Key: "grant.revoked_at", Value: ""},
					}}},
				); err != nil {
					return err
				}
				if _, err := creds.DeleteMany(txCtx, bson.D{
					{Key: "kind", Value: "credential_verification"},
					{Key: "verification.grant_id", Value: existing.ID},
				}); err != nil {
					return err
				}
				existing.Scope = grant.Scope
				existing.CreatedBy = grant.CreatedBy
				existing.CreatedAt = grant.CreatedAt
			}
			if auditID != 0 {
				if err := s.finishAuditInContext(txCtx, auditID, credentialGrantSuccessAudit(existing)); err != nil {
					return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
				}
			}
			resultGrant = existing
			return nil
		}

		revokedCursor, err := creds.Find(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: grant.CredentialID},
				{Key: "grant.grantee_id", Value: grant.CreatedBy},
				{Key: "grant.scope_json", Value: string(scopeJSON)},
				{Key: "grant.state", Value: string(CredentialStateRevoked)},
			},
			options.Find().SetProjection(bson.D{{Key: "grant.id", Value: 1}}),
		)
		if err != nil {
			return err
		}
		var revokedIDs bson.A
		for revokedCursor.Next(txCtx) {
			var doc mongoCredentialLifecycleDoc
			if err := revokedCursor.Decode(&doc); err != nil {
				revokedCursor.Close(txCtx)
				return err
			}
			if doc.Grant.ID != "" {
				revokedIDs = append(revokedIDs, doc.Grant.ID)
			}
		}
		if err := revokedCursor.Err(); err != nil {
			revokedCursor.Close(txCtx)
			return err
		}
		_ = revokedCursor.Close(txCtx)

		if len(revokedIDs) > 0 {
			if _, err := creds.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "credential_verification"},
				{Key: "verification.grant_id", Value: bson.D{{Key: "$in", Value: revokedIDs}}},
			}); err != nil {
				return err
			}
		}

		upsertFilter := bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: grant.CredentialID},
			{Key: "grant.grantee_id", Value: grant.CreatedBy},
			{Key: "grant.scope_json", Value: string(scopeJSON)},
		}
		if _, err := creds.UpdateOne(
			txCtx,
			upsertFilter,
			bson.D{
				{Key: "$setOnInsert", Value: bson.D{
					{Key: "kind", Value: "credential_grant"},
					{Key: "grant.id", Value: grant.ID},
					{Key: "grant.credential_id", Value: grant.CredentialID},
					{Key: "grant.grantee_id", Value: grant.CreatedBy},
					{Key: "grant.scope_json", Value: string(scopeJSON)},
				}},
				{Key: "$set", Value: bson.D{
					{Key: "status", Value: string(grant.State)},
					{Key: "updated_at", Value: nowText},
					{Key: "grant.state", Value: string(grant.State)},
					{Key: "grant.created_by", Value: grant.CreatedBy},
					{Key: "grant.created_at", Value: nowText},
					{Key: "grant.revoked_at", Value: ""},
				}},
			},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			return err
		}

		var doc mongoCredentialLifecycleDoc
		if err := creds.FindOne(txCtx, upsertFilter).Decode(&doc); err != nil {
			return err
		}
		existing, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, credentialGrantSuccessAudit(existing)); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		resultGrant = existing
		return nil
	})
	if err != nil {
		return CredentialGrant{}, err
	}
	return resultGrant, nil
}

func (s *MongoGatewayStore) credentialGrantByID(credentialID, grantID string) (CredentialGrant, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoCredentialLifecycleDoc
	err := s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "grant.id", Value: strings.TrimSpace(grantID)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return CredentialGrant{}, ErrCredentialGrantDenied
	}
	if err != nil {
		return CredentialGrant{}, err
	}
	return credentialGrantFromMongo(doc.Grant)
}

// BeginCredentialGrantRevocation transitions an active grant to revoking.
func (s *MongoGatewayStore) BeginCredentialGrantRevocation(credentialID, grantID, actorID string) (CredentialGrant, error) {
	if s == nil || s.database == nil {
		return CredentialGrant{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(strings.TrimSpace(credentialID))
	if err != nil {
		return CredentialGrant{}, err
	}
	if !s.canManageCredential(resource, strings.TrimSpace(actorID)) {
		return CredentialGrant{}, ErrCredentialForbidden
	}
	grant, err := s.credentialGrantByID(resource.ID, strings.TrimSpace(grantID))
	if err != nil {
		return CredentialGrant{}, err
	}
	if grant.State == CredentialStateRevoked || grant.State == CredentialStateRevoking {
		return grant, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	nowText := formatTime(time.Now().UTC())
	res, err := s.Collection("credentials").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.id", Value: grant.ID},
			{Key: "grant.credential_id", Value: resource.ID},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: string(CredentialStateRevoking)},
			{Key: "updated_at", Value: nowText},
			{Key: "grant.state", Value: string(CredentialStateRevoking)},
			{Key: "grant.revoked_at", Value: ""},
		}}},
	)
	if err != nil {
		return CredentialGrant{}, err
	}
	if res.MatchedCount != 1 {
		return CredentialGrant{}, ErrCredentialGrantDenied
	}
	grant.State = CredentialStateRevoking
	grant.RevokedAt = nil
	return grant, nil
}

func uncleanedCredentialMaterializationsMongo(ctx context.Context, creds *mongo.Collection, credentialID, grantID string) (int64, error) {
	filter := bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "materialization.status", Value: bson.D{{Key: "$nin", Value: bson.A{"cleaned", credentialMaterializationNotApplied, credentialMaterializationAbandonedOffline}}}},
	}
	if strings.TrimSpace(grantID) != "" {
		filter = append(filter, bson.E{Key: "materialization.grant_id", Value: strings.TrimSpace(grantID)})
	}
	return creds.CountDocuments(ctx, filter)
}

func abandonOfflineMaterializationsMongo(ctx context.Context, creds *mongo.Collection, credentialID, grantID string, now time.Time) ([]string, error) {
	filter := bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "materialization.status", Value: bson.D{{Key: "$nin", Value: bson.A{"cleaned", credentialMaterializationNotApplied, credentialMaterializationAbandonedOffline}}}},
	}
	if strings.TrimSpace(grantID) != "" {
		filter = append(filter, bson.E{Key: "materialization.grant_id", Value: strings.TrimSpace(grantID)})
	}
	cursor, err := creds.Find(ctx, filter, options.Find().SetProjection(bson.D{{Key: "materialization.request_json", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var targets []string
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			cursor.Close(ctx)
			return nil, err
		}
		var req CredentialMaterializeRequest
		if err := json.Unmarshal([]byte(doc.Materialization.RequestJSON), &req); err != nil {
			continue
		}
		if target := strings.TrimSpace(req.Cluster) + "/" + strings.TrimSpace(req.Instance); target != "/" && !containsString(targets, target) {
			targets = append(targets, target)
		}
	}
	if err := cursor.Err(); err != nil {
		cursor.Close(ctx)
		return nil, err
	}
	_ = cursor.Close(ctx)
	sort.Strings(targets)

	nowText := formatTime(now.UTC())
	if _, err := creds.UpdateMany(
		ctx,
		filter,
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: credentialMaterializationAbandonedOffline},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.status", Value: credentialMaterializationAbandonedOffline},
			{Key: "materialization.error_category", Value: credentialMaterializationAbandonedOfflineCategory},
			{Key: "materialization.updated_at", Value: nowText},
		}}},
	); err != nil {
		return nil, err
	}
	return targets, nil
}

// FinalizeCredentialGrantRevocation completes a grant revocation once all of its
// materializations are cleaned or not applied.
func (s *MongoGatewayStore) FinalizeCredentialGrantRevocation(credentialID, grantID string, auditID int64) (CredentialGrant, error) {
	if s == nil || s.database == nil {
		return CredentialGrant{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	grant, err := s.credentialGrantByID(strings.TrimSpace(credentialID), strings.TrimSpace(grantID))
	if err != nil {
		return CredentialGrant{}, err
	}
	if grant.State == CredentialStateRevoked {
		if auditID != 0 {
			if err := s.FinishAudit(auditID, credentialGrantSuccessAudit(grant)); err != nil {
				return CredentialGrant{}, fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return grant, nil
	}
	if grant.State != CredentialStateRevoking {
		return CredentialGrant{}, fmt.Errorf("credential grant is not revoking")
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		pending, err := uncleanedCredentialMaterializationsMongo(txCtx, creds, grant.CredentialID, grant.ID)
		if err != nil {
			return err
		}
		if pending != 0 {
			return ErrCredentialCleanupPending
		}
		res, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.id", Value: grant.ID},
				{Key: "grant.credential_id", Value: grant.CredentialID},
				{Key: "grant.state", Value: string(CredentialStateRevoking)},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "grant.state", Value: string(CredentialStateRevoked)},
				{Key: "grant.revoked_at", Value: nowText},
			}}},
		)
		if err != nil {
			return err
		}
		if res.MatchedCount != 1 {
			return ErrCredentialGrantDenied
		}
		if _, err := creds.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "verification.grant_id", Value: grant.ID},
		}); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, credentialGrantSuccessAudit(grant)); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return CredentialGrant{}, err
	}
	grant.State = CredentialStateRevoked
	grant.RevokedAt = &now
	return grant, nil
}

// ForceFinalizeOfflineCredentialGrantRevocation marks uncleaned materializations
// abandoned_offline and finalizes grant revocation in one audited transaction.
func (s *MongoGatewayStore) ForceFinalizeOfflineCredentialGrantRevocation(
	credentialID string,
	grantID string,
	reason string,
	auditID int64,
) (CredentialGrant, []string, error) {
	if s == nil || s.database == nil {
		return CredentialGrant{}, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	grant, err := s.credentialGrantByID(strings.TrimSpace(credentialID), strings.TrimSpace(grantID))
	if err != nil {
		return CredentialGrant{}, nil, err
	}
	if grant.State == CredentialStateRevoked {
		if auditID != 0 {
			finish := credentialGrantSuccessAudit(grant)
			finish.Tail = forceOfflineRevocationAuditSummary(reason, nil)
			if err := s.FinishAudit(auditID, finish); err != nil {
				return CredentialGrant{}, nil, fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return grant, nil, nil
	}
	if grant.State != CredentialStateRevoking {
		return CredentialGrant{}, nil, fmt.Errorf("credential grant is not revoking")
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var abandonedTargets []string
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		targets, err := abandonOfflineMaterializationsMongo(txCtx, creds, grant.CredentialID, grant.ID, now)
		if err != nil {
			return err
		}
		abandonedTargets = targets
		res, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.id", Value: grant.ID},
				{Key: "grant.credential_id", Value: grant.CredentialID},
				{Key: "grant.state", Value: string(CredentialStateRevoking)},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "grant.state", Value: string(CredentialStateRevoked)},
				{Key: "grant.revoked_at", Value: nowText},
			}}},
		)
		if err != nil {
			return err
		}
		if res.MatchedCount != 1 {
			return ErrCredentialGrantDenied
		}
		if _, err := creds.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "verification.grant_id", Value: grant.ID},
		}); err != nil {
			return err
		}
		if auditID != 0 {
			finish := credentialGrantSuccessAudit(grant)
			finish.Tail = forceOfflineRevocationAuditSummary(reason, targets)
			finish.EndedAt = now
			if err := s.finishAuditInContext(txCtx, auditID, finish); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return CredentialGrant{}, nil, err
	}
	grant.State = CredentialStateRevoked
	grant.RevokedAt = &now
	return grant, abandonedTargets, nil
}

// ActiveCredentialGrants returns deduplicated active grants for a credential.
func (s *MongoGatewayStore) ActiveCredentialGrants(credentialID string) ([]CredentialGrant, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: strings.TrimSpace(credentialID)},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		},
		options.Find().SetSort(bson.D{{Key: "grant.id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var grants []CredentialGrant
	seenTargets := make(map[string]struct{})
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		grant, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return nil, err
		}
		targetKey := grant.Scope.Cluster + "\x00" + grant.Scope.Instance
		if _, exists := seenTargets[targetKey]; exists {
			continue
		}
		seenTargets[targetKey] = struct{}{}
		grants = append(grants, grant)
	}
	return grants, cursor.Err()
}

// CredentialGrantsForContext returns active grants matching the given scope or
// ErrCredentialGrantDenied if none match.
func (s *MongoGatewayStore) CredentialGrantsForContext(credentialID string, scope CredentialGrantScope) ([]CredentialGrant, error) {
	grants, err := s.ActiveCredentialGrants(credentialID)
	if err != nil {
		return nil, err
	}
	matches := make([]CredentialGrant, 0, len(grants))
	seenTargets := make(map[string]struct{})
	for _, grant := range grants {
		if credentialScopeEqual(grant.Scope, scope) {
			targetKey := grant.Scope.Cluster + "\x00" + grant.Scope.Instance
			if _, exists := seenTargets[targetKey]; exists {
				continue
			}
			seenTargets[targetKey] = struct{}{}
			matches = append(matches, grant)
		}
	}
	if len(matches) == 0 {
		return nil, ErrCredentialGrantDenied
	}
	return matches, nil
}

// CredentialGrants returns all grants for a credential ordered newest first.
func (s *MongoGatewayStore) CredentialGrants(credentialID string) ([]CredentialGrant, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: strings.TrimSpace(credentialID)},
		},
		options.Find().SetSort(bson.D{
			{Key: "grant.created_at", Value: -1},
			{Key: "grant.id", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	grants := make([]CredentialGrant, 0)
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		grant, err := credentialGrantFromMongo(doc.Grant)
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, cursor.Err()
}

func (s *MongoGatewayStore) credentialGrantUsableInCtx(ctx context.Context, credentialID, grantID string) error {
	creds := s.Collection("credentials")
	var credDoc mongoCredentialAggregateDoc
	err := creds.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: strings.TrimSpace(credentialID)},
	}).Decode(&credDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ErrCredentialRevoked
	}
	if err != nil {
		return err
	}
	if CredentialState(credDoc.Credential.State) != CredentialStateActive {
		return ErrCredentialRevoked
	}
	var grantDoc mongoCredentialLifecycleDoc
	err = creds.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "grant.id", Value: strings.TrimSpace(grantID)},
	}).Decode(&grantDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ErrCredentialRevoked
	}
	if err != nil {
		return err
	}
	if CredentialState(grantDoc.Grant.State) != CredentialStateActive {
		return ErrCredentialRevoked
	}
	return nil
}

// CredentialGrantUsable reports whether both the credential and grant are active.
func (s *MongoGatewayStore) CredentialGrantUsable(credentialID, grantID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.credentialGrantUsableInCtx(ctx, credentialID, grantID)
}

// BeginCredentialRevocation transitions an active credential and its active
// grants to revoking inside one transaction.
func (s *MongoGatewayStore) BeginCredentialRevocation(credentialID, actorID string) (CredentialResource, error) {
	if s == nil || s.database == nil {
		return CredentialResource{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(credentialID)
	if err != nil {
		return CredentialResource{}, err
	}
	if !s.canManageCredential(resource, strings.TrimSpace(actorID)) {
		return CredentialResource{}, ErrCredentialForbidden
	}
	if resource.State == CredentialStateRevoked {
		return resource, nil
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		if resource.State == CredentialStateActive {
			if _, err := creds.UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "credential"},
					{Key: "credential.id", Value: resource.ID},
					{Key: "credential.state", Value: string(CredentialStateActive)},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "status", Value: string(CredentialStateRevoking)},
					{Key: "updated_at", Value: nowText},
					{Key: "credential.state", Value: string(CredentialStateRevoking)},
					{Key: "credential.updated_at", Value: nowText},
				}}},
			); err != nil {
				return err
			}
			resource.State = CredentialStateRevoking
			resource.UpdatedAt = now
		}
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: resource.ID},
				{Key: "grant.state", Value: string(CredentialStateActive)},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoking)},
				{Key: "updated_at", Value: nowText},
				{Key: "grant.state", Value: string(CredentialStateRevoking)},
				{Key: "grant.revoked_at", Value: ""},
			}}},
		); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return CredentialResource{}, err
	}
	return resource, nil
}

// FinalizeCredentialRevocationAudited advances a revoking credential, its
// versions, and its grants to revoked once no materializations remain.
func (s *MongoGatewayStore) FinalizeCredentialRevocationAudited(credentialID string, auditID int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(credentialID)
	if err != nil {
		return err
	}
	if resource.State == CredentialStateRevoked {
		if auditID != 0 {
			if err := s.FinishAudit(auditID, AuditFinish{Status: "success", EndedAt: time.Now().UTC()}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	}
	if resource.State != CredentialStateRevoking {
		return fmt.Errorf("credential is not revoking")
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		pending, err := uncleanedCredentialMaterializationsMongo(txCtx, creds, resource.ID, "")
		if err != nil {
			return err
		}
		if pending != 0 {
			return ErrCredentialCleanupPending
		}
		if _, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.id", Value: resource.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "credential.state", Value: string(CredentialStateRevoked)},
				{Key: "credential.revoked_at", Value: nowText},
				{Key: "credential.updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.credential_id", Value: resource.ID},
				{Key: "version.state", Value: bson.D{{Key: "$ne", Value: string(CredentialVersionRevoked)}}},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialVersionRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "version.state", Value: string(CredentialVersionRevoked)},
				{Key: "version.revoked_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: resource.ID},
				{Key: "grant.state", Value: bson.D{{Key: "$ne", Value: string(CredentialStateRevoked)}}},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "grant.state", Value: string(CredentialStateRevoked)},
				{Key: "grant.revoked_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "inventory_machine_credential"},
			{Key: "binding.credential_id", Value: resource.ID},
		}); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success", EndedAt: now}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
}

// ForceFinalizeOfflineCredentialRevocation abandons uncleaned materializations
// across all grants and advances the credential lifecycle to revoked.
func (s *MongoGatewayStore) ForceFinalizeOfflineCredentialRevocation(
	credentialID string,
	reason string,
	auditID int64,
) ([]string, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	resource, err := s.credentialByID(credentialID)
	if err != nil {
		return nil, err
	}
	if resource.State == CredentialStateRevoked {
		if auditID != 0 {
			if err := s.FinishAudit(auditID, AuditFinish{
				Status:  "success",
				Tail:    forceOfflineRevocationAuditSummary(reason, nil),
				EndedAt: time.Now().UTC(),
			}); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil, nil
	}
	if resource.State != CredentialStateRevoking {
		return nil, fmt.Errorf("credential is not revoking")
	}

	now := time.Now().UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var abandonedTargets []string
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		targets, err := abandonOfflineMaterializationsMongo(txCtx, creds, resource.ID, "", now)
		if err != nil {
			return err
		}
		abandonedTargets = targets
		if _, err := creds.UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.id", Value: resource.ID},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "credential.state", Value: string(CredentialStateRevoked)},
				{Key: "credential.revoked_at", Value: nowText},
				{Key: "credential.updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.credential_id", Value: resource.ID},
				{Key: "version.state", Value: bson.D{{Key: "$ne", Value: string(CredentialVersionRevoked)}}},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialVersionRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "version.state", Value: string(CredentialVersionRevoked)},
				{Key: "version.revoked_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.UpdateMany(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: resource.ID},
				{Key: "grant.state", Value: bson.D{{Key: "$ne", Value: string(CredentialStateRevoked)}}},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: string(CredentialStateRevoked)},
				{Key: "updated_at", Value: nowText},
				{Key: "grant.state", Value: string(CredentialStateRevoked)},
				{Key: "grant.revoked_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if _, err := creds.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "verification.credential_id", Value: resource.ID},
		}); err != nil {
			return err
		}
		if _, err := creds.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "inventory_machine_credential"},
			{Key: "binding.credential_id", Value: resource.ID},
		}); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:  "success",
				Tail:    forceOfflineRevocationAuditSummary(reason, targets),
				EndedAt: now,
			}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return abandonedTargets, nil
}

func recordCredentialVerificationInCtx(ctx context.Context, creds *mongo.Collection, verification CredentialVerification) error {
	verification.CredentialID = strings.TrimSpace(verification.CredentialID)
	verification.VersionID = strings.TrimSpace(verification.VersionID)
	verification.GrantID = strings.TrimSpace(verification.GrantID)
	verification.Request.Payload = nil
	if verification.CredentialID == "" || verification.VersionID == "" || verification.GrantID == "" ||
		!validCredentialUse(verification.Use) || verification.Evidence.Status != "verified" {
		return fmt.Errorf("invalid credential verification")
	}
	requestJSON, err := json.Marshal(verification.Request)
	if err != nil {
		return err
	}
	evidenceJSON, err := json.Marshal(verification.Evidence)
	if err != nil {
		return err
	}
	if verification.ID == "" {
		verification.ID = "credverify_" + randomHex(12)
	}
	contextKey := credentialMaterializationContextKey(verification.Request)
	if verification.VerifiedAt.IsZero() {
		verification.VerifiedAt = time.Now().UTC()
	}
	verifiedText := formatTime(verification.VerifiedAt.UTC())

	_, err = creds.UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "verification.version_id", Value: verification.VersionID},
			{Key: "verification.grant_id", Value: verification.GrantID},
			{Key: "verification.use", Value: string(verification.Use)},
			{Key: "verification.context_key", Value: contextKey},
		},
		bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "credential_verification"},
				{Key: "verification.version_id", Value: verification.VersionID},
				{Key: "verification.grant_id", Value: verification.GrantID},
				{Key: "verification.use", Value: string(verification.Use)},
				{Key: "verification.context_key", Value: contextKey},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: "verified"},
				{Key: "updated_at", Value: verifiedText},
				{Key: "verification.id", Value: verification.ID},
				{Key: "verification.credential_id", Value: verification.CredentialID},
				{Key: "verification.request_json", Value: string(requestJSON)},
				{Key: "verification.evidence_json", Value: string(evidenceJSON)},
				{Key: "verification.status", Value: "verified"},
				{Key: "verification.verified_at", Value: verifiedText},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

// RecordCredentialVerification records a verified credential probe/evidence entry.
func (s *MongoGatewayStore) RecordCredentialVerification(verification CredentialVerification) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return recordCredentialVerificationInCtx(ctx, s.Collection("credentials"), verification)
}

// RecordCredentialVerificationsAudited writes multiple verification records and
// finishes the associated audit record atomically inside one transaction.
func (s *MongoGatewayStore) RecordCredentialVerificationsAudited(
	verifications []CredentialVerification,
	auditID int64,
	finish AuditFinish,
) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		creds := s.Collection("credentials")
		for _, verification := range verifications {
			if err := recordCredentialVerificationInCtx(txCtx, creds, verification); err != nil {
				return err
			}
		}
		if err := s.finishAuditInContext(txCtx, auditID, finish); err != nil {
			return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
		}
		return nil
	})
}

// CredentialVerifications lists verified records for one credential version.
func (s *MongoGatewayStore) CredentialVerifications(credentialID, versionID string) ([]CredentialVerification, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "verification.credential_id", Value: strings.TrimSpace(credentialID)},
			{Key: "verification.version_id", Value: strings.TrimSpace(versionID)},
			{Key: "verification.status", Value: "verified"},
		},
		options.Find().SetSort(bson.D{
			{Key: "verification.grant_id", Value: 1},
			{Key: "verification.use", Value: 1},
			{Key: "verification.context_key", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var verifications []CredentialVerification
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Verification
		v := CredentialVerification{
			ID:           rec.ID,
			CredentialID: rec.CredentialID,
			VersionID:    rec.VersionID,
			GrantID:      rec.GrantID,
			Use:          CredentialUse(rec.Use),
			Status:       rec.Status,
		}
		if err := json.Unmarshal([]byte(rec.RequestJSON), &v.Request); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rec.EvidenceJSON), &v.Evidence); err != nil {
			return nil, err
		}
		if rec.VerifiedAt != "" {
			v.VerifiedAt, _ = parseTime(rec.VerifiedAt)
		}
		verifications = append(verifications, v)
	}
	return verifications, cursor.Err()
}

// AuthorizeCredentialGrant validates actor target access and selects the unique
// active credential grant matching req.
func (s *MongoGatewayStore) AuthorizeCredentialGrant(req CredentialUseRequest) (CredentialResource, CredentialGrant, error) {
	if s == nil || s.database == nil {
		return CredentialResource{}, CredentialGrant{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	req.ActorID = strings.TrimSpace(req.ActorID)
	req.CredentialID = strings.TrimSpace(req.CredentialID)
	req.Credential = strings.TrimSpace(req.Credential)
	req.Scope = normalizeCredentialGrantScope(req.Scope)
	if req.ActorID == "" || (req.CredentialID == "" && req.Credential == "") ||
		req.Scope.Cluster == "" || req.Scope.Instance == "" {
		return CredentialResource{}, CredentialGrant{}, ErrCredentialGrantDenied
	}
	if !s.UserCanUseTarget(req.ActorID, req.Scope.Cluster, req.Scope.Instance) {
		return CredentialResource{}, CredentialGrant{}, ErrCredentialForbidden
	}
	if req.Scope.Use != "" && !validCredentialUse(req.Scope.Use) {
		return CredentialResource{}, CredentialGrant{}, ErrCredentialGrantDenied
	}

	credFilter := bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}
	if req.CredentialID != "" {
		credFilter = append(credFilter, bson.E{Key: "credential.id", Value: req.CredentialID})
	} else {
		credFilter = append(credFilter, bson.E{Key: "credential.name", Value: req.Credential})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	creds := s.Collection("credentials")
	credCursor, err := creds.Find(ctx, credFilter, options.Find().SetSort(bson.D{{Key: "credential.id", Value: 1}}))
	if err != nil {
		return CredentialResource{}, CredentialGrant{}, err
	}
	defer credCursor.Close(ctx)

	var matches []AuthorizedCredentialUse
	otherTarget, invalidScope := false, false
	for credCursor.Next(ctx) {
		var credDoc mongoCredentialAggregateDoc
		if err := credCursor.Decode(&credDoc); err != nil {
			return CredentialResource{}, CredentialGrant{}, err
		}
		resource := credentialResourceFromMongo(credDoc.Credential)

		grantCursor, err := creds.Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "credential_grant"},
				{Key: "grant.credential_id", Value: resource.ID},
				{Key: "grant.state", Value: string(CredentialStateActive)},
			},
			options.Find().SetSort(bson.D{{Key: "grant.id", Value: 1}}),
		)
		if err != nil {
			return CredentialResource{}, CredentialGrant{}, err
		}
		for grantCursor.Next(ctx) {
			var gDoc mongoCredentialLifecycleDoc
			if err := grantCursor.Decode(&gDoc); err != nil {
				grantCursor.Close(ctx)
				return CredentialResource{}, CredentialGrant{}, err
			}
			grant, err := credentialGrantFromMongo(gDoc.Grant)
			if err != nil {
				grantCursor.Close(ctx)
				return CredentialResource{}, CredentialGrant{}, err
			}
			if grant.Scope.Use == "" {
				grant.Scope.Use = credentialUseForType(resource.Type)
			}
			if grant.Scope.Cluster != req.Scope.Cluster || grant.Scope.Instance != req.Scope.Instance {
				otherTarget = true
				continue
			}
			if validateCredentialGrantScope(grant.Scope) != nil {
				invalidScope = true
				continue
			}
			if len(matches) != 0 && matches[len(matches)-1].Resource.ID == resource.ID &&
				credentialScopeEqual(matches[len(matches)-1].Grant.Scope, grant.Scope) {
				continue
			}
			matches = append(matches, AuthorizedCredentialUse{Resource: resource, Grant: grant})
		}
		if err := grantCursor.Err(); err != nil {
			grantCursor.Close(ctx)
			return CredentialResource{}, CredentialGrant{}, err
		}
		_ = grantCursor.Close(ctx)
	}
	if err := credCursor.Err(); err != nil {
		return CredentialResource{}, CredentialGrant{}, err
	}
	if len(matches) == 0 {
		switch {
		case invalidScope:
			return CredentialResource{}, CredentialGrant{}, ErrCredentialBindingScopeInvalid
		case otherTarget:
			return CredentialResource{}, CredentialGrant{}, ErrCredentialBindingTargetMismatch
		}
		return CredentialResource{}, CredentialGrant{}, ErrCredentialGrantDenied
	}
	if len(matches) > 1 {
		return CredentialResource{}, CredentialGrant{}, ErrCredentialAmbiguous
	}
	return matches[0].Resource, matches[0].Grant, nil
}

// AuthorizeCredentialUse authorizes grant use and resolves the credential's active version.
func (s *MongoGatewayStore) AuthorizeCredentialUse(req CredentialUseRequest) (AuthorizedCredentialUse, error) {
	resource, grant, err := s.AuthorizeCredentialGrant(req)
	if err != nil {
		return AuthorizedCredentialUse{}, err
	}
	version, err := s.ActiveCredentialVersion(resource.ID)
	if err != nil {
		return AuthorizedCredentialUse{}, err
	}
	return AuthorizedCredentialUse{Resource: resource, Version: version, Grant: grant}, nil
}

// HasUnpromotedDatabaseBinding reports whether the target has an active opaque
// database grant whose credential still lacks an active version.
func (s *MongoGatewayStore) HasUnpromotedDatabaseBinding(cluster, instance string) (bool, error) {
	if s == nil || s.database == nil {
		return false, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	creds := s.Collection("credentials")
	verCursor, err := creds.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.state", Value: string(CredentialVersionActive)},
		},
		options.Find().SetProjection(bson.D{{Key: "version.credential_id", Value: 1}}),
	)
	if err != nil {
		return false, err
	}
	hasActiveVer := make(map[string]struct{})
	for verCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := verCursor.Decode(&doc); err != nil {
			verCursor.Close(ctx)
			return false, err
		}
		hasActiveVer[doc.Version.CredentialID] = struct{}{}
	}
	if err := verCursor.Err(); err != nil {
		verCursor.Close(ctx)
		return false, err
	}
	_ = verCursor.Close(ctx)

	credCursor, err := creds.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.state", Value: string(CredentialStateActive)},
			{Key: "credential.type", Value: string(CredentialTypeOpaque)},
		},
		options.Find().SetProjection(bson.D{{Key: "credential.id", Value: 1}}),
	)
	if err != nil {
		return false, err
	}
	var unpromotedIDs bson.A
	for credCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := credCursor.Decode(&doc); err != nil {
			credCursor.Close(ctx)
			return false, err
		}
		if _, ok := hasActiveVer[doc.Credential.ID]; !ok && doc.Credential.ID != "" {
			unpromotedIDs = append(unpromotedIDs, doc.Credential.ID)
		}
	}
	if err := credCursor.Err(); err != nil {
		credCursor.Close(ctx)
		return false, err
	}
	_ = credCursor.Close(ctx)
	if len(unpromotedIDs) == 0 {
		return false, nil
	}

	grantCursor, err := creds.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: bson.D{{Key: "$in", Value: unpromotedIDs}}},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		},
	)
	if err != nil {
		return false, err
	}
	defer grantCursor.Close(ctx)

	for grantCursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := grantCursor.Decode(&doc); err != nil {
			return false, err
		}
		var scope CredentialGrantScope
		if err := json.Unmarshal([]byte(doc.Grant.ScopeJSON), &scope); err != nil {
			return false, err
		}
		scope = normalizeCredentialGrantScope(scope)
		if scope.Cluster == cluster && scope.Instance == instance && scope.Use == CredentialUseDatabase {
			return true, nil
		}
	}
	return false, grantCursor.Err()
}

// RecordCredentialMaterializationIntent writes a pending materialization intent
// only while both the credential and grant remain active.
func (s *MongoGatewayStore) RecordCredentialMaterializationIntent(request CredentialMaterializeRequest) (CredentialMaterializationRecord, error) {
	if s == nil || s.database == nil {
		return CredentialMaterializationRecord{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	request.Payload = nil
	contextKey := credentialMaterializationContextKey(request)
	if strings.TrimSpace(request.CredentialID) == "" ||
		strings.TrimSpace(request.VersionID) == "" ||
		strings.TrimSpace(request.GrantID) == "" ||
		contextKey == "" || validateCredentialGrantScope(request.Scope) != nil {
		return CredentialMaterializationRecord{}, ErrCredentialPayloadInvalid
	}
	requestJSON, err := json.Marshal(request)
	if err != nil {
		return CredentialMaterializationRecord{}, err
	}
	now := time.Now().UTC()
	nowText := formatTime(now)
	record := CredentialMaterializationRecord{
		ID:           "credmat_" + randomHex(12),
		CredentialID: request.CredentialID,
		VersionID:    request.VersionID,
		GrantID:      request.GrantID,
		Use:          request.Scope.Use,
		ContextKey:   contextKey,
		Request:      request,
		Status:       "pending",
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := s.credentialGrantUsableInCtx(txCtx, record.CredentialID, record.GrantID); err != nil {
			return err
		}
		creds := s.Collection("credentials")
		keyFilter := bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.version_id", Value: record.VersionID},
			{Key: "materialization.grant_id", Value: record.GrantID},
			{Key: "materialization.use", Value: string(record.Use)},
			{Key: "materialization.context_key", Value: record.ContextKey},
		}
		var existingDoc mongoCredentialLifecycleDoc
		findErr := creds.FindOne(txCtx, keyFilter).Decode(&existingDoc)
		switch {
		case findErr == nil:
			record.prior = &credentialMaterializationPrior{
				status:        existingDoc.Materialization.Status,
				errorCategory: existingDoc.Materialization.ErrorCategory,
				requestJSON:   existingDoc.Materialization.RequestJSON,
				evidenceJSON:  existingDoc.Materialization.EvidenceJSON,
			}
		case !errors.Is(findErr, mongo.ErrNoDocuments):
			return findErr
		}
		_, err := creds.UpdateOne(
			txCtx,
			keyFilter,
			bson.D{
				{Key: "$setOnInsert", Value: bson.D{
					{Key: "kind", Value: "credential_materialization"},
					{Key: "materialization.credential_id", Value: record.CredentialID},
					{Key: "materialization.version_id", Value: record.VersionID},
					{Key: "materialization.grant_id", Value: record.GrantID},
					{Key: "materialization.use", Value: string(record.Use)},
					{Key: "materialization.context_key", Value: record.ContextKey},
					{Key: "materialization.created_at", Value: nowText},
				}},
				{Key: "$set", Value: bson.D{
					{Key: "status", Value: "pending"},
					{Key: "updated_at", Value: nowText},
					{Key: "materialization.id", Value: record.ID},
					{Key: "materialization.request_json", Value: string(requestJSON)},
					{Key: "materialization.evidence_json", Value: "{}"},
					{Key: "materialization.status", Value: "pending"},
					{Key: "materialization.error_category", Value: ""},
					{Key: "materialization.updated_at", Value: nowText},
				}},
			},
			options.UpdateOne().SetUpsert(true),
		)
		return err
	})
	if err != nil {
		return CredentialMaterializationRecord{}, err
	}
	return record, nil
}

// CompleteCredentialMaterialization marks a materialization intent verified with evidence.
func (s *MongoGatewayStore) CompleteCredentialMaterialization(id string, evidence CredentialMaterialization) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	evidenceJSON, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	res, err := s.Collection("credentials").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.id", Value: strings.TrimSpace(id)},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "verified"},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.evidence_json", Value: string(evidenceJSON)},
			{Key: "materialization.status", Value: "verified"},
			{Key: "materialization.error_category", Value: ""},
			{Key: "materialization.updated_at", Value: nowText},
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

// MarkCredentialMaterializationUnknown records an outcome_unknown materialization state.
func (s *MongoGatewayStore) MarkCredentialMaterializationUnknown(id, category string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	nowText := formatTime(time.Now().UTC())
	cat := sanitizeCredentialCategory(category)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("credentials").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.id", Value: strings.TrimSpace(id)},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "outcome_unknown"},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.status", Value: "outcome_unknown"},
			{Key: "materialization.error_category", Value: cat},
			{Key: "materialization.updated_at", Value: nowText},
		}}},
	)
	return err
}

// MarkCredentialMaterializationFailed restores prior state for unchanged errors
// or marks outcome_unknown when the failure could have mutated the target.
func (s *MongoGatewayStore) MarkCredentialMaterializationFailed(intent CredentialMaterializationRecord, category string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	category = sanitizeCredentialCategory(category)
	if !credentialMaterializationUnchangedCategories[category] {
		return s.MarkCredentialMaterializationUnknown(intent.ID, category)
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	filter := bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.id", Value: strings.TrimSpace(intent.ID)},
	}
	if intent.prior != nil {
		_, err := s.Collection("credentials").UpdateOne(
			ctx,
			filter,
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: intent.prior.status},
				{Key: "updated_at", Value: nowText},
				{Key: "materialization.status", Value: intent.prior.status},
				{Key: "materialization.error_category", Value: intent.prior.errorCategory},
				{Key: "materialization.request_json", Value: intent.prior.requestJSON},
				{Key: "materialization.evidence_json", Value: intent.prior.evidenceJSON},
				{Key: "materialization.updated_at", Value: nowText},
			}}},
		)
		return err
	}
	_, err := s.Collection("credentials").UpdateOne(
		ctx,
		filter,
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: credentialMaterializationNotApplied},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.status", Value: credentialMaterializationNotApplied},
			{Key: "materialization.error_category", Value: category},
			{Key: "materialization.updated_at", Value: nowText},
		}}},
	)
	return err
}

// MarkCredentialMaterializationCleaned marks version-scoped materializations cleaned.
func (s *MongoGatewayStore) MarkCredentialMaterializationCleaned(request CredentialMaterializeRequest) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("credentials").UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.version_id", Value: request.VersionID},
			{Key: "materialization.grant_id", Value: request.GrantID},
			{Key: "materialization.use", Value: string(request.Scope.Use)},
			{Key: "materialization.context_key", Value: credentialMaterializationContextKey(request)},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "cleaned"},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.status", Value: "cleaned"},
			{Key: "materialization.error_category", Value: ""},
			{Key: "materialization.updated_at", Value: nowText},
		}}},
	)
	return err
}

// MarkCredentialMaterializationContextCleaned marks credential+context materializations cleaned.
func (s *MongoGatewayStore) MarkCredentialMaterializationContextCleaned(request CredentialMaterializeRequest) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("credentials").UpdateMany(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "materialization.credential_id", Value: request.CredentialID},
			{Key: "materialization.grant_id", Value: request.GrantID},
			{Key: "materialization.use", Value: string(request.Scope.Use)},
			{Key: "materialization.context_key", Value: credentialMaterializationContextKey(request)},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "cleaned"},
			{Key: "updated_at", Value: nowText},
			{Key: "materialization.status", Value: "cleaned"},
			{Key: "materialization.error_category", Value: ""},
			{Key: "materialization.updated_at", Value: nowText},
		}}},
	)
	return err
}

// CredentialMaterializations returns all non-terminal materialization records
// that may still hold target state pending revocation cleanup.
func (s *MongoGatewayStore) CredentialMaterializations(
	credentialID string,
	versionID string,
	grantID string,
) ([]CredentialMaterializationRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	filter := bson.D{
		{Key: "kind", Value: "credential_materialization"},
		{Key: "materialization.credential_id", Value: strings.TrimSpace(credentialID)},
		{Key: "materialization.status", Value: bson.D{{Key: "$nin", Value: bson.A{"cleaned", credentialMaterializationNotApplied, credentialMaterializationAbandonedOffline}}}},
	}
	if strings.TrimSpace(versionID) != "" {
		filter = append(filter, bson.E{Key: "materialization.version_id", Value: strings.TrimSpace(versionID)})
	}
	if strings.TrimSpace(grantID) != "" {
		filter = append(filter, bson.E{Key: "materialization.grant_id", Value: strings.TrimSpace(grantID)})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{
			{Key: "materialization.grant_id", Value: 1},
			{Key: "materialization.use", Value: 1},
			{Key: "materialization.context_key", Value: 1},
			{Key: "materialization.updated_at", Value: -1},
			{Key: "materialization.created_at", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var records []CredentialMaterializationRecord
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Materialization
		record := CredentialMaterializationRecord{
			ID:            rec.ID,
			CredentialID:  rec.CredentialID,
			VersionID:     rec.VersionID,
			GrantID:       rec.GrantID,
			Use:           CredentialUse(rec.Use),
			ContextKey:    rec.ContextKey,
			Status:        rec.Status,
			ErrorCategory: rec.ErrorCategory,
		}
		if err := json.Unmarshal([]byte(rec.RequestJSON), &record.Request); err != nil {
			return nil, err
		}
		if rec.EvidenceJSON != "" && rec.EvidenceJSON != "{}" {
			if err := json.Unmarshal([]byte(rec.EvidenceJSON), &record.Evidence); err != nil {
				return nil, err
			}
		}
		if rec.CreatedAt != "" {
			record.CreatedAt, _ = parseTime(rec.CreatedAt)
		}
		if rec.UpdatedAt != "" {
			record.UpdatedAt, _ = parseTime(rec.UpdatedAt)
		}
		records = append(records, record)
	}
	return records, cursor.Err()
}

// CreateCredentialBundleAudited creates a multi-credential bundle document
// atomically with optional audit completion.
func (s *MongoGatewayStore) CreateCredentialBundleAudited(req CredentialBundleCreateRequest, auditID int64) (CredentialBundle, error) {
	if s == nil || s.database == nil {
		return CredentialBundle{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	req.Name = strings.TrimSpace(req.Name)
	req.OwnerID = strings.TrimSpace(req.OwnerID)
	req.CreatedBy = strings.TrimSpace(req.CreatedBy)
	if req.Name == "" || req.CreatedBy == "" || !validCredentialScope(req.Scope) || len(req.Items) == 0 {
		return CredentialBundle{}, fmt.Errorf("credential bundle metadata and items are required")
	}
	if req.Scope == CredentialScopePersonal {
		if req.OwnerID == "" || req.OwnerID != req.CreatedBy {
			return CredentialBundle{}, ErrCredentialForbidden
		}
	} else {
		req.OwnerID = ""
	}
	items := make([]CredentialBundleItem, 0, len(req.Items))
	seen := make(map[string]struct{}, len(req.Items))
	for _, item := range req.Items {
		item.CredentialID = strings.TrimSpace(item.CredentialID)
		resource, err := s.credentialByID(item.CredentialID)
		if err != nil {
			return CredentialBundle{}, fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
		}
		if !s.canManageCredential(resource, req.CreatedBy) {
			return CredentialBundle{}, ErrCredentialForbidden
		}
		if _, exists := seen[item.CredentialID]; exists {
			return CredentialBundle{}, fmt.Errorf("credential bundle contains a duplicate item")
		}
		seen[item.CredentialID] = struct{}{}
		items = append(items, item)
	}

	now := time.Now().UTC()
	bundle := CredentialBundle{
		ID:        "credbundle_" + randomHex(12),
		Name:      req.Name,
		Scope:     req.Scope,
		OwnerID:   req.OwnerID,
		State:     CredentialStateActive,
		CreatedBy: req.CreatedBy,
		CreatedAt: now,
		UpdatedAt: now,
		Items:     items,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if _, err := s.Collection("credentials").InsertOne(txCtx, buildMongoCredentialBundleDoc(bundle)); err != nil {
			return err
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success", EndedAt: now}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		return nil
	})
	if err != nil {
		return CredentialBundle{}, err
	}
	return bundle, nil
}

// ResolveCredentialBundle resolves an active personal or platform credential bundle
// visible to actorID.
func (s *MongoGatewayStore) ResolveCredentialBundle(actorID, name string) (CredentialBundle, error) {
	if s == nil || s.database == nil {
		return CredentialBundle{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	actorID = strings.TrimSpace(actorID)
	name = strings.TrimSpace(name)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_bundle"},
			{Key: "bundle.name", Value: name},
			{Key: "bundle.state", Value: string(CredentialStateActive)},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "bundle.owner_id", Value: actorID}},
				bson.D{
					{Key: "bundle.scope", Value: string(CredentialScopePlatform)},
					{Key: "bundle.owner_id", Value: ""},
				},
			}},
		},
	)
	if err != nil {
		return CredentialBundle{}, err
	}
	defer cursor.Close(ctx)

	var matches []CredentialBundle
	for cursor.Next(ctx) {
		var doc mongoCredentialLifecycleDoc
		if err := cursor.Decode(&doc); err != nil {
			return CredentialBundle{}, err
		}
		rec := doc.Bundle
		bundle := CredentialBundle{
			ID:        rec.ID,
			Name:      rec.Name,
			Scope:     CredentialScope(rec.Scope),
			OwnerID:   rec.OwnerID,
			State:     CredentialState(rec.State),
			CreatedBy: rec.CreatedBy,
		}
		if rec.CreatedAt != "" {
			bundle.CreatedAt, _ = parseTime(rec.CreatedAt)
		}
		if rec.UpdatedAt != "" {
			bundle.UpdatedAt, _ = parseTime(rec.UpdatedAt)
		}
		sortedIDs := append([]string(nil), rec.Items...)
		sort.Strings(sortedIDs)
		for _, credID := range sortedIDs {
			bundle.Items = append(bundle.Items, CredentialBundleItem{CredentialID: credID})
		}
		matches = append(matches, bundle)
	}
	if err := cursor.Err(); err != nil {
		return CredentialBundle{}, err
	}
	if len(matches) == 0 {
		return CredentialBundle{}, ErrCredentialBundleNotFound
	}
	if len(matches) > 1 {
		return CredentialBundle{}, ErrCredentialAmbiguous
	}
	return matches[0], nil
}

var _ credentialPersistence = (*MongoGatewayStore)(nil)
