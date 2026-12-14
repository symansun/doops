package server

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type credentialUpdateHTTPBody struct {
	Description string `json:"description"`
}

// handleCredentialPatch updates non-secret credential metadata (currently
// description) with owner/admin authorization, mutation locking, and durable
// audit. Implemented as a package-level helper to respect the GatewayHub
// method ceiling in ARCHITECTURE_CONVERGENCE_RFC.md.
func handleCredentialPatch(
	h *GatewayHub,
	w http.ResponseWriter,
	r *http.Request,
	auth TokenAuth,
	resource CredentialResource,
) {
	if !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	var body credentialUpdateHTTPBody
	if err := decodeCredentialJSON(w, r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	description, err := normalizeCredentialDescription(body.Description)
	if err != nil {
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	unlock, err := h.acquireCredentialMutationLocks(r.Context(), []string{resource.ID})
	if err != nil {
		http.Error(w, "operation canceled", http.StatusConflict)
		return
	}
	defer unlock()
	if h.credentialStore.validateUserTokenAuth(auth) != nil || !h.canRotateCredential(auth.UserID, resource) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	auditID, ok := h.requireCredentialAudit(
		w, auth, ActionCredentialMetadata, resource.ID, "credential update description",
	)
	if !ok {
		return
	}
	updated, err := updateCredentialDescriptionAudited(
		h.credentialStore, resource.ID, description, auth.UserID, auditID,
	)
	if err != nil {
		_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
		http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
		return
	}
	writeJSONHTTP(w, updated)
}

func updateCredentialDescriptionAudited(
	store credentialPersistence,
	credentialID string,
	description string,
	actorID string,
	auditID int64,
) (CredentialResource, error) {
	if mongoStore, ok := asMongoGatewayStore(store); ok {
		return updateCredentialDescriptionMongo(mongoStore, credentialID, description, actorID, auditID)
	}
	if s, ok := store.(interface {
		UpdateCredentialDescriptionAudited(string, string, string, int64) (CredentialResource, error)
	}); ok {
		return s.UpdateCredentialDescriptionAudited(credentialID, description, actorID, auditID)
	}
	return CredentialResource{}, ErrCredentialForbidden
}

func updateCredentialDescriptionMongo(
	s *MongoGatewayStore,
	credentialID string,
	description string,
	actorID string,
	auditID int64,
) (CredentialResource, error) {
	if s == nil || s.database == nil {
		return CredentialResource{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	credentialID = strings.TrimSpace(credentialID)
	actorID = strings.TrimSpace(actorID)
	normalized, err := normalizeCredentialDescription(description)
	if err != nil {
		return CredentialResource{}, err
	}
	precheck, err := s.credentialByID(credentialID)
	if err != nil {
		return CredentialResource{}, err
	}
	if precheck.State != CredentialStateActive {
		return CredentialResource{}, ErrCredentialRevoked
	}
	if !s.canManageCredential(precheck, actorID) {
		return CredentialResource{}, ErrCredentialForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var updated CredentialResource
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		var doc mongoCredentialAggregateDoc
		err := s.Collection("credentials").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.id", Value: credentialID},
			{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: machineVaultScope}}},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrCredentialNotFound
		}
		if err != nil {
			return err
		}
		resource := credentialResourceFromMongo(doc.Credential)
		if resource.State != CredentialStateActive {
			return ErrCredentialRevoked
		}
		now := time.Now().UTC()
		nowText := formatTime(now)
		res, err := s.Collection("credentials").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "credential"},
				{Key: "credential.id", Value: resource.ID},
				{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: machineVaultScope}}},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "credential.description", Value: normalized},
				{Key: "credential.updated_at", Value: nowText},
			}}},
		)
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return ErrCredentialNotFound
		}
		if auditID != 0 {
			if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success", EndedAt: now}); err != nil {
				return fmt.Errorf("%w: %v", ErrCredentialAuditUnavailable, err)
			}
		}
		resource.Description = normalized
		resource.UpdatedAt = now
		updated = resource
		return nil
	})
	if err != nil {
		return CredentialResource{}, err
	}
	return updated, nil
}
