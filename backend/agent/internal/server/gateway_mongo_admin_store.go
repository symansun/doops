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
	"golang.org/x/crypto/bcrypt"
)

const gatewayMongoGrantSeqDocID = "grant_id_seq"

var errMongoAuditProbeAbort = errors.New("gateway_mongodb_audit_probe_abort")

type mongoAgentResourceAuditDoc struct {
	Kind     string `bson:"kind"`
	Manifest struct {
		AuditID          int64    `bson:"audit_id"`
		ManifestRevision uint64   `bson:"manifest_revision"`
		ResourceRefs     []string `bson:"resource_refs"`
	} `bson:"manifest"`
}

func (s *MongoGatewayStore) startMutationAudit(event AuditEvent) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	id, err := s.StartAudit(event)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	probeErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := s.finishAuditInContext(txCtx, id, AuditFinish{Status: "success"}); err != nil {
			return err
		}
		return errMongoAuditProbeAbort
	})
	if probeErr != nil && !errors.Is(probeErr, errMongoAuditProbeAbort) {
		return 0, probeErr
	}
	return id, nil
}

func (s *MongoGatewayStore) LoadManifestAudit(ctx context.Context, events []AuditEvent) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(events) == 0 {
		return nil
	}
	ids := make(bson.A, len(events))
	at := make(map[int64]int, len(events))
	for i, e := range events {
		ids[i] = e.ID
		at[e.ID] = i
	}
	cursor, err := s.Collection("audit_events").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_resource_audit"},
			{Key: "manifest.audit_id", Value: bson.D{{Key: "$in", Value: ids}}},
		},
	)
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoAgentResourceAuditDoc
		if err := cursor.Decode(&doc); err != nil {
			return err
		}
		idx, ok := at[doc.Manifest.AuditID]
		if !ok {
			continue
		}
		events[idx].ManifestRevision = doc.Manifest.ManifestRevision
		events[idx].ResourceRefs = doc.Manifest.ResourceRefs
	}
	return cursor.Err()
}

func (s *MongoGatewayStore) SetUserAdmin(userID string, admin bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	userID = strings.TrimSpace(userID)
	val := 0
	if admin {
		val = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := s.Collection("users").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "user"},
			{Key: "user.id", Value: userID},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "user.is_admin", Value: val},
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

func (s *MongoGatewayStore) CreateUserWithPassword(req CreateUserRequest) (GatewayUser, error) {
	if s == nil || s.database == nil {
		return GatewayUser{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return GatewayUser{}, fmt.Errorf("user name is required")
	}
	passwordHash := ""
	if strings.TrimSpace(req.Password) != "" {
		hash, err := hashPassword(req.Password)
		if err != nil {
			return GatewayUser{}, err
		}
		passwordHash = hash
	}
	user := GatewayUser{
		ID:           "usr_" + randomHex(12),
		Name:         name,
		PasswordHash: passwordHash,
		CreatedAt:    time.Now().UTC(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	doc := buildMongoUserDoc(user, false, false)
	if _, err := s.Collection("users").InsertOne(ctx, doc); err != nil {
		return GatewayUser{}, err
	}
	return user, nil
}

func (s *MongoGatewayStore) ListUsers() ([]UserSummary, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	grantCounts := make(map[string]int)
	grantCursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "grant"}},
		options.Find().SetProjection(bson.D{{Key: "grant.user_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	for grantCursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := grantCursor.Decode(&doc); err != nil {
			_ = grantCursor.Close(ctx)
			return nil, err
		}
		if doc.Grant.UserID != "" {
			grantCounts[doc.Grant.UserID]++
		}
	}
	if err := grantCursor.Err(); err != nil {
		_ = grantCursor.Close(ctx)
		return nil, err
	}
	_ = grantCursor.Close(ctx)

	cursor, err := s.Collection("users").Find(
		ctx,
		bson.D{{Key: "kind", Value: "user"}},
		options.Find().SetSort(bson.D{{Key: "user.created_at", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var users []UserSummary
	for cursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.User
		createdAt, _ := parseTime(rec.CreatedAt)
		users = append(users, UserSummary{
			ID:         rec.ID,
			Name:       rec.Name,
			Disabled:   rec.Disabled != 0,
			HasPasswrd: strings.TrimSpace(rec.PasswordHash) != "",
			GrantCount: grantCounts[rec.ID],
			IsAdmin:    rec.IsAdmin != 0 && rec.Disabled == 0,
			CreatedAt:  createdAt,
		})
	}
	return users, cursor.Err()
}

func gatewayUserFromMongo(rec mongoUserRecord) GatewayUser {
	user := GatewayUser{
		ID:           rec.ID,
		Name:         rec.Name,
		PasswordHash: rec.PasswordHash,
	}
	user.CreatedAt, _ = parseTime(rec.CreatedAt)
	return user
}

func (s *MongoGatewayStore) FindUserByID(id string) (GatewayUser, error) {
	if s == nil || s.database == nil {
		return GatewayUser{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rec, ok, err := s.findUserByIDAny(ctx, id)
	if err != nil {
		return GatewayUser{}, err
	}
	if !ok {
		return GatewayUser{}, sql.ErrNoRows
	}
	return gatewayUserFromMongo(rec), nil
}

func (s *MongoGatewayStore) FindUserByName(name string) (GatewayUser, error) {
	if s == nil || s.database == nil {
		return GatewayUser{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rec, ok, err := s.findUserByNameAny(ctx, name)
	if err != nil {
		return GatewayUser{}, err
	}
	if !ok || rec.Disabled != 0 {
		return GatewayUser{}, sql.ErrNoRows
	}
	return gatewayUserFromMongo(rec), nil
}

func (s *MongoGatewayStore) FindUserByNameAny(name string) (GatewayUser, error) {
	if s == nil || s.database == nil {
		return GatewayUser{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rec, ok, err := s.findUserByNameAny(ctx, name)
	if err != nil {
		return GatewayUser{}, err
	}
	if !ok {
		return GatewayUser{}, sql.ErrNoRows
	}
	return gatewayUserFromMongo(rec), nil
}

func (s *MongoGatewayStore) SetUserDisabledByAdmin(actorUserID, targetUserID string, disabled bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	actorUserID = strings.TrimSpace(actorUserID)
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		return fmt.Errorf("user id is required")
	}
	val := 0
	status := "active"
	if disabled {
		val = 1
		status = "disabled"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findUserByIDAny(txCtx, targetUserID)
		if err != nil {
			return err
		}
		if !ok {
			return sql.ErrNoRows
		}
		if disabled {
			if actorUserID != "" && actorUserID == targetUserID {
				return ErrCannotDisableSelf
			}
			if rec.IsAdmin == 1 && rec.Disabled == 0 {
				otherActiveAdmins, err := s.Collection("users").CountDocuments(txCtx, bson.D{
					{Key: "kind", Value: "user"},
					{Key: "user.is_admin", Value: 1},
					{Key: "user.disabled", Value: 0},
					{Key: "user.id", Value: bson.D{{Key: "$ne", Value: targetUserID}}},
				})
				if err != nil {
					return err
				}
				if otherActiveAdmins == 0 {
					return ErrCannotDisableLastAdmin
				}
			}
		}
		nowText := formatTime(time.Now().UTC())
		if _, err := s.Collection("users").UpdateOne(
			txCtx,
			bson.D{{Key: "kind", Value: "user"}, {Key: "user.id", Value: targetUserID}},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "user.disabled", Value: val},
				{Key: "status", Value: status},
				{Key: "updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		if disabled {
			if _, err := s.Collection("users").DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "token"},
				{Key: "token.user_id", Value: targetUserID},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *MongoGatewayStore) DisableUserSelf(userID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return sql.ErrNoRows
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findUserByIDAny(txCtx, userID)
		if err != nil {
			return err
		}
		if !ok {
			return sql.ErrNoRows
		}
		if rec.Disabled != 0 {
			return nil
		}
		if rec.IsAdmin != 0 {
			otherActiveAdmins, err := s.Collection("users").CountDocuments(txCtx, bson.D{
				{Key: "kind", Value: "user"},
				{Key: "user.is_admin", Value: 1},
				{Key: "user.disabled", Value: 0},
				{Key: "user.id", Value: bson.D{{Key: "$ne", Value: userID}}},
			})
			if err != nil {
				return err
			}
			if otherActiveAdmins == 0 {
				return ErrCannotDisableLastAdmin
			}
		}
		nowText := formatTime(time.Now().UTC())
		if _, err := s.Collection("users").UpdateOne(
			txCtx,
			bson.D{{Key: "kind", Value: "user"}, {Key: "user.id", Value: userID}},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "user.disabled", Value: 1},
				{Key: "status", Value: "disabled"},
				{Key: "updated_at", Value: nowText},
			}}},
		); err != nil {
			return err
		}
		_, err = s.Collection("users").DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.user_id", Value: userID},
		})
		return err
	})
}

func (s *MongoGatewayStore) DeleteUser(userID string) error {
	return s.DeleteUserByAdmin("", userID)
}

func (s *MongoGatewayStore) DeleteUserByAdmin(actorUserID, targetUserID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	actorUserID = strings.TrimSpace(actorUserID)
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		return fmt.Errorf("user id is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findUserByIDAny(txCtx, targetUserID)
		if err != nil {
			return err
		}
		if !ok {
			return sql.ErrNoRows
		}
		if actorUserID != "" && actorUserID == targetUserID {
			return ErrCannotDeleteSelf
		}
		if rec.IsAdmin == 1 && rec.Disabled == 0 {
			otherActiveAdmins, err := s.Collection("users").CountDocuments(txCtx, bson.D{
				{Key: "kind", Value: "user"},
				{Key: "user.is_admin", Value: 1},
				{Key: "user.disabled", Value: 0},
				{Key: "user.id", Value: bson.D{{Key: "$ne", Value: targetUserID}}},
			})
			if err != nil {
				return err
			}
			if otherActiveAdmins == 0 {
				return ErrCannotDeleteLastAdmin
			}
		}
		if err := s.checkMongoUserDeleteBlockers(txCtx, targetUserID); err != nil {
			return err
		}
		if _, err := s.Collection("users").DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.user_id", Value: targetUserID},
		}); err != nil {
			return err
		}
		if _, err := s.Collection("targets").DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: targetUserID},
		}); err != nil {
			return err
		}
		res, err := s.Collection("users").DeleteOne(txCtx, bson.D{
			{Key: "kind", Value: "user"},
			{Key: "user.id", Value: targetUserID},
		})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *MongoGatewayStore) checkMongoUserDeleteBlockers(ctx context.Context, userID string) error {
	creds := s.Collection("credentials")
	oneOpt := options.Count().SetLimit(1)

	activeChecks := []bson.D{
		{
			{Key: "kind", Value: "credential"},
			{Key: "credential.owner_id", Value: userID},
			{Key: "credential.state", Value: bson.D{{Key: "$ne", Value: string(CredentialStateRevoked)}}},
		},
		{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.grantee_id", Value: userID},
			{Key: "grant.state", Value: bson.D{{Key: "$in", Value: bson.A{string(CredentialStateActive), string(CredentialStateRevoking)}}}},
		},
		{
			{Key: "kind", Value: "credential_bundle"},
			{Key: "bundle.owner_id", Value: userID},
			{Key: "bundle.state", Value: bson.D{{Key: "$ne", Value: string(CredentialStateRevoked)}}},
		},
	}
	for _, filter := range activeChecks {
		n, err := creds.CountDocuments(ctx, filter, oneOpt)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrUserHasActiveCredentials
		}
	}

	refChecks := []bson.D{
		{
			{Key: "kind", Value: "credential"},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "credential.owner_id", Value: userID}},
				bson.D{{Key: "credential.created_by", Value: userID}},
			}},
		},
		{
			{Key: "kind", Value: "credential_version"},
			{Key: "version.created_by", Value: userID},
		},
		{
			{Key: "kind", Value: "credential_grant"},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "grant.grantee_id", Value: userID}},
				bson.D{{Key: "grant.created_by", Value: userID}},
			}},
		},
		{
			{Key: "kind", Value: "credential_bundle"},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "bundle.owner_id", Value: userID}},
				bson.D{{Key: "bundle.created_by", Value: userID}},
			}},
		},
	}
	for _, filter := range refChecks {
		n, err := creds.CountDocuments(ctx, filter, oneOpt)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrUserHasReferencedResources
		}
	}
	n, err := s.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "agent_instance_assignment"},
		{Key: "assignment.user_id", Value: userID},
	}, oneOpt)
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrUserHasReferencedResources
	}
	return nil
}

func (s *MongoGatewayStore) SetUserPassword(userID, password string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("user id is required")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findUserByIDAny(txCtx, userID)
		if err != nil {
			return err
		}
		if !ok || rec.Disabled != 0 {
			return sql.ErrNoRows
		}
		_, err = s.Collection("users").UpdateOne(
			txCtx,
			bson.D{{Key: "kind", Value: "user"}, {Key: "user.id", Value: userID}, {Key: "user.disabled", Value: 0}},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "user.password_hash", Value: hash},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		)
		return err
	})
}

func (s *MongoGatewayStore) ChangeUserPassword(userID, currentpassword, newpassword string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := validateSelfServicePassword(newpassword); err != nil {
		return err
	}
	userID = strings.TrimSpace(userID)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		rec, ok, err := s.findUserByIDAny(txCtx, userID)
		if err != nil {
			return err
		}
		if !ok || rec.Disabled != 0 {
			return ErrUnauthorized
		}
		if rec.PasswordHash == "" || bcrypt.CompareHashAndPassword([]byte(rec.PasswordHash), []byte(currentpassword)) != nil {
			return ErrUnauthorized
		}
		if bcrypt.CompareHashAndPassword([]byte(rec.PasswordHash), []byte(newpassword)) == nil {
			return ErrPasswordPolicy
		}
		hash, err := hashPassword(newpassword)
		if err != nil {
			return err
		}
		if _, err := s.Collection("users").UpdateOne(
			txCtx,
			bson.D{{Key: "kind", Value: "user"}, {Key: "user.id", Value: userID}},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "user.password_hash", Value: hash},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		); err != nil {
			return err
		}
		_, err = s.Collection("users").DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.user_id", Value: userID},
		})
		return err
	})
}

func (s *MongoGatewayStore) mongoUserNamesByID(ctx context.Context) (map[string]string, error) {
	cursor, err := s.Collection("users").Find(
		ctx,
		bson.D{{Key: "kind", Value: "user"}},
		options.Find().SetProjection(bson.D{{Key: "user.id", Value: 1}, {Key: "user.name", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	names := make(map[string]string)
	for cursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		if doc.User.ID != "" {
			names[doc.User.ID] = doc.User.Name
		}
	}
	return names, cursor.Err()
}

func (s *MongoGatewayStore) ListTokens(kind TokenKind) ([]TokenInfo, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	userNames, err := s.mongoUserNamesByID(ctx)
	if err != nil {
		return nil, err
	}
	filter := bson.D{{Key: "kind", Value: "token"}}
	if trimmed := strings.TrimSpace(string(kind)); trimmed != "" {
		filter = append(filter, bson.E{Key: "token.kind", Value: trimmed})
	}
	cursor, err := s.Collection("users").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "token.created_at", Value: -1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var tokens []TokenInfo
	for cursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		tok := doc.Token
		info := TokenInfo{
			ID:       tok.ID,
			Kind:     tok.Kind,
			UserID:   tok.UserID,
			UserName: userNames[tok.UserID],
			Name:     tok.Name,
			Prefix:   tok.Prefix,
			Cluster:  tok.Cluster,
			Instance: tok.Instance,
			Revoked:  tok.RevokedAt != "",
		}
		if tok.ExpiresAt != "" {
			parsed, parseErr := parseTime(tok.ExpiresAt)
			if parseErr != nil {
				return nil, authFailure(AuthFailureInvalidExpiry)
			}
			info.ExpiresAt = &parsed
		}
		if tok.CreatedAt != "" {
			info.CreatedAt, _ = parseTime(tok.CreatedAt)
		}
		if tok.LastUsedAt != "" {
			if parsed, parseErr := parseTime(tok.LastUsedAt); parseErr == nil {
				info.LastUsedAt = &parsed
			}
		}
		if tok.LastUsedIP != "" {
			info.LastUsedIP = tok.LastUsedIP
		}
		tokens = append(tokens, info)
	}
	return tokens, cursor.Err()
}

func (s *MongoGatewayStore) nextGrantID(ctx context.Context) (int64, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	var seq struct {
		Seq int64 `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().
		SetUpsert(true).
		SetReturnDocument(options.After)
	err := s.Collection(gatewayMongoSchemaCollection).FindOneAndUpdate(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoGrantSeqDocID}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "seq", Value: int64(1)}}},
			{Key: "$set", Value: bson.D{
				{Key: "kind", Value: "grant_seq"},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}},
		},
		opts,
	).Decode(&seq)
	if err != nil {
		return 0, fmt.Errorf("gateway_mongodb_grant_seq_failed: %w", err)
	}
	if seq.Seq <= 0 {
		return 0, errors.New("gateway_mongodb_grant_seq_invalid")
	}
	return seq.Seq, nil
}

func (s *MongoGatewayStore) upsertTargetGrantInContext(ctx context.Context, userID, cluster, instance string) (bool, error) {
	count, err := s.Collection("targets").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: userID},
			{Key: "grant.cluster", Value: cluster},
			{Key: "grant.instance", Value: instance},
		},
		options.Count().SetLimit(1),
	)
	if err != nil {
		return false, err
	}
	if count > 0 {
		return false, nil
	}
	grantID, err := s.nextGrantID(ctx)
	if err != nil {
		return false, err
	}
	doc := buildMongoTargetGrantDocWithID(grantID, userID, cluster, instance, time.Now().UTC())
	if _, err := s.Collection("targets").InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *MongoGatewayStore) GrantUser(userID string, grant ScopeGrant) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("user id is required")
	}
	cluster := strings.TrimSpace(grant.Cluster)
	instance := strings.TrimSpace(grant.Instance)
	if cluster == "" {
		cluster = "*"
	}
	if instance == "" {
		instance = "*"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := s.upsertTargetGrantInContext(ctx, userID, cluster, instance)
	return err
}

func (s *MongoGatewayStore) ListGrants(userID string) ([]StoredGrant, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	userNames, err := s.mongoUserNamesByID(ctx)
	if err != nil {
		return nil, err
	}
	filter := bson.D{{Key: "kind", Value: "grant"}}
	if trimmed := strings.TrimSpace(userID); trimmed != "" {
		filter = append(filter, bson.E{Key: "grant.user_id", Value: trimmed})
	}
	cursor, err := s.Collection("targets").Find(
		ctx,
		filter,
		options.Find().SetSort(bson.D{{Key: "grant.id", Value: 1}, {Key: "grant.created_at", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var grants []StoredGrant
	for cursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Grant
		g := StoredGrant{
			ID:       rec.ID,
			UserID:   rec.UserID,
			UserName: userNames[rec.UserID],
			Cluster:  rec.Cluster,
			Instance: rec.Instance,
		}
		if rec.CreatedAt != "" {
			g.CreatedAt, _ = parseTime(rec.CreatedAt)
		}
		grants = append(grants, g)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(grants, func(i, j int) bool {
		return grants[i].ID < grants[j].ID
	})
	return grants, nil
}

func (s *MongoGatewayStore) DeleteGrant(id int64) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := s.Collection("targets").DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.id", Value: id},
	})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func agentStatusFromMongo(rec mongoAgentStatusRecord) AgentStatus {
	agent := AgentStatus{
		Cluster:             rec.Cluster,
		Instance:            rec.Instance,
		TokenID:             rec.TokenID,
		Remote:              rec.Remote,
		ReleaseCommit:       rec.ReleaseCommit,
		Status:              rec.Status,
		Generation:          rec.Generation,
		Mode:                rec.Mode,
		KubernetesAvailable: rec.KubernetesAvailable,
		ArchivedBy:          rec.ArchivedBy,
	}
	if rec.ConnectedAt != "" {
		agent.ConnectedAt, _ = parseTime(rec.ConnectedAt)
	}
	if rec.LastSeen != "" {
		agent.LastSeen, _ = parseTime(rec.LastSeen)
	}
	if rec.UpdatedAt != "" {
		agent.UpdatedAt, _ = parseTime(rec.UpdatedAt)
	}
	if rec.ArchivedAt != "" {
		agent.ArchivedAt, _ = parseTime(rec.ArchivedAt)
	}
	return agent
}

func (s *MongoGatewayStore) findAgentStatusInContext(ctx context.Context, cluster, instance string) (AgentStatus, error) {
	var doc mongoTargetAggregateDoc
	err := s.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return AgentStatus{}, ErrAgentStatusNotFound
	}
	if err != nil {
		return AgentStatus{}, err
	}
	return agentStatusFromMongo(doc.Agent), nil
}

func (s *MongoGatewayStore) ArchiveAgentStatus(cluster, instance, actorID string, at time.Time) (AgentStatus, error) {
	if s == nil || s.database == nil {
		return AgentStatus{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var result AgentStatus
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		agent, err := s.findAgentStatusInContext(txCtx, cluster, instance)
		if err != nil {
			return err
		}
		if agent.Status == "online" {
			return ErrAgentStatusOnline
		}
		if agent.ArchivedAt.IsZero() {
			archivedAt := at.UTC()
			archivedText := formatTime(archivedAt)
			if _, err := s.Collection("targets").UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "agent_status"},
					{Key: "target.cluster", Value: cluster},
					{Key: "target.instance", Value: instance},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "agent.archived_at", Value: archivedText},
					{Key: "agent.archived_by", Value: actorID},
					{Key: "updated_at", Value: formatTime(time.Now().UTC())},
				}}},
			); err != nil {
				return err
			}
			agent.ArchivedAt = archivedAt
			agent.ArchivedBy = actorID
		}
		result = agent
		return nil
	})
	return result, err
}

func (s *MongoGatewayStore) UnarchiveAgentStatus(cluster, instance string) (AgentStatus, error) {
	if s == nil || s.database == nil {
		return AgentStatus{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := s.Collection("targets").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "agent.archived_at", Value: ""},
			{Key: "agent.archived_by", Value: ""},
			{Key: "updated_at", Value: formatTime(time.Now().UTC())},
		}}},
	)
	if err != nil {
		return AgentStatus{}, err
	}
	if res.MatchedCount == 0 {
		return AgentStatus{}, ErrAgentStatusNotFound
	}
	return s.findAgentStatusInContext(ctx, cluster, instance)
}

func (s *MongoGatewayStore) DeleteOfflineAgentStatus(cluster, instance string) (AgentDecommissionResult, error) {
	if s == nil || s.database == nil {
		return AgentDecommissionResult{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return AgentDecommissionResult{}, fmt.Errorf("cluster and instance are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var remaining AgentRemainingReferences
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		agent, err := s.findAgentStatusInContext(txCtx, cluster, instance)
		if err != nil {
			return err
		}
		if agent.Status == "online" {
			return ErrAgentStatusOnline
		}
		res, err := s.Collection("targets").DeleteOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "agent.status", Value: "offline"},
		})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			current, err := s.findAgentStatusInContext(txCtx, cluster, instance)
			if err != nil {
				return err
			}
			if current.Status == "online" {
				return ErrAgentStatusOnline
			}
			return ErrAgentStatusNotFound
		}
		remaining, err = s.countMongoAgentRemainingReferences(txCtx, cluster, instance)
		return err
	})
	if err != nil {
		return AgentDecommissionResult{}, err
	}
	return AgentDecommissionResult{
		Cluster:   cluster,
		Instance:  instance,
		Deleted:   true,
		Remaining: remaining,
	}, nil
}

func (s *MongoGatewayStore) countMongoAgentRemainingReferences(ctx context.Context, cluster, instance string) (AgentRemainingReferences, error) {
	var remaining AgentRemainingReferences
	cursor, err := s.Collection("credentials").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.state", Value: bson.D{{Key: "$in", Value: bson.A{string(CredentialStateActive), string(CredentialStateRevoking)}}}},
		},
		options.Find().SetProjection(bson.D{
			{Key: "grant.state", Value: 1},
			{Key: "grant.scope_json", Value: 1},
			{Key: "target.cluster", Value: 1},
			{Key: "target.instance", Value: 1},
		}),
	)
	if err != nil {
		return AgentRemainingReferences{}, err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc struct {
			Target struct {
				Cluster  string `bson:"cluster"`
				Instance string `bson:"instance"`
			} `bson:"target"`
			Grant struct {
				State     CredentialState `bson:"state"`
				ScopeJSON string          `bson:"scope_json"`
			} `bson:"grant"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return AgentRemainingReferences{}, err
		}
		grantCluster := strings.TrimSpace(doc.Target.Cluster)
		grantInstance := strings.TrimSpace(doc.Target.Instance)
		if doc.Grant.ScopeJSON != "" {
			var scope struct {
				Cluster  string `json:"cluster"`
				Instance string `json:"instance"`
			}
			if json.Unmarshal([]byte(doc.Grant.ScopeJSON), &scope) == nil {
				if c := strings.TrimSpace(scope.Cluster); c != "" {
					grantCluster = c
				}
				if i := strings.TrimSpace(scope.Instance); i != "" {
					grantInstance = i
				}
			}
		}
		if grantCluster != cluster || grantInstance != instance {
			continue
		}
		if doc.Grant.State == CredentialStateActive {
			remaining.ActiveCredentialGrants++
		} else if doc.Grant.State == CredentialStateRevoking {
			remaining.RevokingCredentialGrants++
		}
	}
	if err := cursor.Err(); err != nil {
		return AgentRemainingReferences{}, err
	}

	routes, err := s.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "proxy_route"},
		{Key: "route.cluster", Value: cluster},
		{Key: "route.instance", Value: instance},
	})
	if err != nil {
		return AgentRemainingReferences{}, err
	}
	remaining.ProxyRoutes = int(routes)

	grants, err := s.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.cluster", Value: cluster},
		{Key: "grant.instance", Value: instance},
	})
	if err != nil {
		return AgentRemainingReferences{}, err
	}
	remaining.UserGrants = int(grants)
	return remaining, nil
}
