package server

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

type mongoUserRecord struct {
	ID           string `bson:"id"`
	Name         string `bson:"name"`
	PasswordHash string `bson:"password_hash"`
	Disabled     int    `bson:"disabled"`
	IsAdmin      int    `bson:"is_admin"`
	CreatedAt    string `bson:"created_at"`
}

type mongoTokenRecord struct {
	ID         string `bson:"id"`
	Kind       string `bson:"kind"`
	UserID     string `bson:"user_id"`
	Name       string `bson:"name"`
	Prefix     string `bson:"prefix"`
	Hash       string `bson:"hash"`
	Cluster    string `bson:"cluster"`
	Instance   string `bson:"instance"`
	ExpiresAt  string `bson:"expires_at"`
	RevokedAt  string `bson:"revoked_at"`
	CreatedAt  string `bson:"created_at"`
	IssuedVia  string `bson:"issued_via"`
	LastUsedAt string `bson:"last_used_at,omitempty"`
	LastUsedIP string `bson:"last_used_ip,omitempty"`
}

type mongoUserAggregateDoc struct {
	Kind      string           `bson:"kind"`
	Status    string           `bson:"status"`
	UpdatedAt string           `bson:"updated_at"`
	User      mongoUserRecord  `bson:"user,omitempty"`
	Token     mongoTokenRecord `bson:"token,omitempty"`
}

func buildMongoUserDoc(user GatewayUser, disabled, isAdmin bool) bson.D {
	status := "active"
	disabledInt := 0
	if disabled {
		status = "disabled"
		disabledInt = 1
	}
	adminInt := 0
	if isAdmin {
		adminInt = 1
	}
	createdText := formatTime(user.CreatedAt.UTC())
	return bson.D{
		{Key: "kind", Value: "user"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: createdText},
		{Key: "user", Value: bson.D{
			{Key: "id", Value: user.ID},
			{Key: "name", Value: strings.TrimSpace(user.Name)},
			{Key: "password_hash", Value: user.PasswordHash},
			{Key: "disabled", Value: disabledInt},
			{Key: "is_admin", Value: adminInt},
			{Key: "created_at", Value: createdText},
		}},
	}
}

func buildMongoTokenDoc(req CreateTokenRequest, id, prefix, hash, name, expiresText string, createdAt time.Time) bson.D {
	createdText := formatTime(createdAt.UTC())
	return bson.D{
		{Key: "kind", Value: "token"},
		{Key: "status", Value: "active"},
		{Key: "updated_at", Value: createdText},
		{Key: "token", Value: bson.D{
			{Key: "id", Value: id},
			{Key: "kind", Value: string(req.Kind)},
			{Key: "user_id", Value: req.UserID},
			{Key: "name", Value: name},
			{Key: "prefix", Value: prefix},
			{Key: "hash", Value: hash},
			{Key: "cluster", Value: strings.TrimSpace(req.Cluster)},
			{Key: "instance", Value: strings.TrimSpace(req.Instance)},
			{Key: "expires_at", Value: expiresText},
			{Key: "revoked_at", Value: ""},
			{Key: "created_at", Value: createdText},
			{Key: "issued_via", Value: strings.TrimSpace(req.IssuedVia)},
		}},
	}
}

func (s *MongoGatewayStore) findUserByNameAny(ctx context.Context, name string) (mongoUserRecord, bool, error) {
	if s == nil || s.database == nil {
		return mongoUserRecord{}, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.name", Value: strings.TrimSpace(name)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return mongoUserRecord{}, false, nil
	}
	if err != nil {
		return mongoUserRecord{}, false, err
	}
	return doc.User, true, nil
}

func (s *MongoGatewayStore) findUserByIDAny(ctx context.Context, id string) (mongoUserRecord, bool, error) {
	if s == nil || s.database == nil {
		return mongoUserRecord{}, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.id", Value: strings.TrimSpace(id)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return mongoUserRecord{}, false, nil
	}
	if err != nil {
		return mongoUserRecord{}, false, err
	}
	return doc.User, true, nil
}

func (s *MongoGatewayStore) VerifyUserPassword(name, password string) (GatewayUser, error) {
	if s == nil || s.database == nil {
		return GatewayUser{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "user"},
		{Key: "user.name", Value: strings.TrimSpace(name)},
		{Key: "user.disabled", Value: 0},
	}).Decode(&doc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return GatewayUser{}, err
	}

	hash := dummyPasswordHash
	stored := false
	var user GatewayUser
	if err == nil && doc.User.PasswordHash != "" {
		candidate := []byte(doc.User.PasswordHash)
		if _, costErr := bcrypt.Cost(candidate); costErr != nil {
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
			return GatewayUser{}, costErr
		}
		hash = candidate
		stored = true
		user = GatewayUser{
			ID:           doc.User.ID,
			Name:         doc.User.Name,
			PasswordHash: doc.User.PasswordHash,
		}
		user.CreatedAt, _ = agentserver.ParseTime(doc.User.CreatedAt)
	}
	compareErr := bcrypt.CompareHashAndPassword(hash, []byte(password))
	if !stored || errors.Is(compareErr, bcrypt.ErrMismatchedHashAndPassword) {
		return GatewayUser{}, ErrUnauthorized
	}
	if compareErr != nil {
		return GatewayUser{}, compareErr
	}
	return user, nil
}

func (s *MongoGatewayStore) lookupLoginAuditSubject(name string) (userID, userName string, disabled bool, found bool) {
	if s == nil || s.database == nil {
		return "", "", false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec, ok, err := s.findUserByNameAny(ctx, name)
	if err != nil || !ok {
		return "", "", false, false
	}
	return rec.ID, rec.Name, rec.Disabled != 0, true
}

func (s *MongoGatewayStore) CreateToken(req CreateTokenRequest) (CreatedToken, error) {
	if s == nil || s.database == nil {
		return CreatedToken{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	if req.Kind != TokenKindUser {
		return CreatedToken{}, fmt.Errorf("only user tokens are supported")
	}
	if strings.TrimSpace(req.UserID) == "" {
		return CreatedToken{}, fmt.Errorf("user token requires user id")
	}
	id := "tok_" + agentserver.RandomHex(12)
	prefix := "dgw_" + string(req.Kind) + "_" + agentserver.RandomHex(4)
	secret := agentserver.RandomHex(32)
	plain := prefix + "_" + id + "_" + secret
	hash := tokenFastHash(plain)
	createdAt := time.Now().UTC()
	expires := ""
	if !req.ExpiresAt.IsZero() {
		expires = formatTime(req.ExpiresAt.UTC())
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = string(req.Kind) + " token"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	doc := buildMongoTokenDoc(req, id, prefix, hash, name, expires, createdAt)
	if _, err := s.Collection("users").InsertOne(ctx, doc); err != nil {
		return CreatedToken{}, err
	}
	return CreatedToken{ID: id, Prefix: prefix, Plaintext: plain, Name: name, CreatedAt: createdAt, ExpiresAt: req.ExpiresAt.UTC()}, nil
}

func (s *MongoGatewayStore) RevokeToken(id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("token id is required")
	}
	nowText := formatTime(time.Now().UTC())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := s.Collection("users").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.id", Value: id},
			{Key: "token.revoked_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: "revoked"},
			{Key: "updated_at", Value: nowText},
			{Key: "token.revoked_at", Value: nowText},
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

func (s *MongoGatewayStore) verifyMongoTokenHash(ctx context.Context, token, tokenID, hash string) error {
	switch {
	case isTokenFastHash(hash):
		if !hmac.Equal([]byte(hash), []byte(tokenFastHash(token))) {
			return authFailure(AuthFailureInvalid)
		}
		return nil
	case isLegacyTokenHash(hash):
		if bcrypt.CompareHashAndPassword([]byte(hash), legacyTokenBcryptDigest(token)) != nil {
			return authFailure(AuthFailureInvalid)
		}
		fastHash := tokenFastHash(token)
		_, _ = s.Collection("users").UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "token"},
				{Key: "token.id", Value: tokenID},
				{Key: "token.hash", Value: hash},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "token.hash", Value: fastHash},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		)
		return nil
	default:
		return authFailure(AuthFailureInvalid)
	}
}

func (s *MongoGatewayStore) VerifyUserToken(token string) (TokenAuth, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return TokenAuth{}, authFailure(AuthFailureMissing)
	}
	tokenID := tokenIDFromPlaintext(token)
	if tokenID == "" {
		return TokenAuth{}, authFailure(AuthFailureInvalid)
	}
	if s == nil || s.database == nil {
		return TokenAuth{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: tokenID},
		{Key: "token.kind", Value: string(TokenKindUser)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return TokenAuth{}, authFailure(AuthFailureInvalid)
	}
	if err != nil {
		return TokenAuth{}, err
	}
	tok := doc.Token
	user, found, err := s.findUserByIDAny(ctx, tok.UserID)
	if err != nil {
		return TokenAuth{}, err
	}
	if !found {
		return TokenAuth{}, authFailure(AuthFailureInvalid)
	}
	if err := s.verifyMongoTokenHash(ctx, token, tok.ID, tok.Hash); err != nil {
		return TokenAuth{}, err
	}
	return classifyTokenRecord(TokenAuth{
		TokenID:   tok.ID,
		UserID:    tok.UserID,
		UserName:  user.Name,
		TokenName: tok.Name,
		Kind:      TokenKindUser,
		Cluster:   tok.Cluster,
		Instance:  tok.Instance,
	}, tok.ExpiresAt, tok.RevokedAt, user.Disabled, time.Now().UTC())
}

func (s *MongoGatewayStore) TouchTokenUsage(tokenID, clientIP string, now time.Time) {
	if s == nil || s.database == nil {
		return
	}
	tokenID = strings.TrimSpace(tokenID)
	if tokenID == "" {
		return
	}
	nowUTC := now.UTC()
	if nowUTC.IsZero() {
		nowUTC = time.Now().UTC()
	}
	ip := sanitizeAuditClientIP(clientIP)

	interval := s.tokenUsageInterval
	if interval <= 0 {
		interval = defaultTokenUsageTouchInterval
	}

	s.tokenUsageMu.Lock()
	if prev, ok := s.tokenUsageLast[tokenID]; ok {
		if prev.ip == ip && nowUTC.Sub(prev.at) < interval {
			s.tokenUsageMu.Unlock()
			return
		}
	}
	s.tokenUsageMu.Unlock()

	nowText := formatTime(nowUTC)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.Collection("users").UpdateOne(
		ctx,
		bson.D{{Key: "kind", Value: "token"}, {Key: "token.id", Value: tokenID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "token.last_used_at", Value: nowText},
			{Key: "token.last_used_ip", Value: ip},
		}}},
	); err != nil {
		return
	}

	s.tokenUsageMu.Lock()
	if s.tokenUsageLast == nil {
		s.tokenUsageLast = make(map[string]tokenUsageStamp)
	}
	if len(s.tokenUsageLast) >= tokenUsageCacheMaxEntries {
		cutoff := nowUTC.Add(-interval)
		for k, v := range s.tokenUsageLast {
			if v.at.Before(cutoff) {
				delete(s.tokenUsageLast, k)
			}
		}
		if len(s.tokenUsageLast) >= tokenUsageCacheMaxEntries {
			for k := range s.tokenUsageLast {
				delete(s.tokenUsageLast, k)
				if len(s.tokenUsageLast) < tokenUsageCacheMaxEntries {
					break
				}
			}
		}
	}
	s.tokenUsageLast[tokenID] = tokenUsageStamp{at: nowUTC, ip: ip}
	s.tokenUsageMu.Unlock()
}

func (s *MongoGatewayStore) CurrentUserTokenInfo(auth TokenAuth) (TokenInfo, bool, error) {
	if s == nil || s.database == nil {
		return TokenInfo{}, false, errors.New("gateway_mongodb_store_uninitialized")
	}
	if auth.Kind != TokenKindUser || auth.TokenID == "" || auth.UserID == "" {
		return TokenInfo{}, false, authFailure(AuthFailureInvalid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: auth.TokenID},
		{Key: "token.user_id", Value: auth.UserID},
		{Key: "token.kind", Value: string(auth.Kind)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return TokenInfo{}, false, authFailure(AuthFailureInvalid)
	}
	if err != nil {
		return TokenInfo{}, false, err
	}
	user, found, err := s.findUserByIDAny(ctx, auth.UserID)
	if err != nil {
		return TokenInfo{}, false, err
	}
	if !found {
		return TokenInfo{}, false, authFailure(AuthFailureInvalid)
	}
	tok := doc.Token
	if _, err := classifyTokenRecord(auth, tok.ExpiresAt, tok.RevokedAt, user.Disabled, time.Now().UTC()); err != nil {
		return TokenInfo{}, false, err
	}
	info := TokenInfo{
		ID:        tok.ID,
		Kind:      tok.Kind,
		UserID:    tok.UserID,
		UserName:  user.Name,
		Name:      tok.Name,
		IssuedVia: tok.IssuedVia,
	}
	if tok.ExpiresAt != "" {
		parsed, err := agentserver.ParseTime(tok.ExpiresAt)
		if err != nil {
			return TokenInfo{}, false, authFailure(AuthFailureInvalidExpiry)
		}
		info.ExpiresAt = &parsed
	}
	info.CreatedAt, err = agentserver.ParseTime(tok.CreatedAt)
	if err != nil {
		return TokenInfo{}, false, fmt.Errorf("invalid token issuance metadata")
	}
	return info, user.IsAdmin == 1, nil
}

func (s *MongoGatewayStore) MaybeRenewPasswordLoginToken(auth TokenAuth, ttl, maxLifetime time.Duration, now time.Time) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if auth.Kind != TokenKindUser || auth.TokenID == "" {
		return nil
	}
	ttl, maxLifetime = normalizeLoginTokenLifetimes(ttl, maxLifetime)
	now = now.UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: auth.TokenID},
		{Key: "token.kind", Value: string(TokenKindUser)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	if err != nil {
		return err
	}
	tok := doc.Token
	if tok.IssuedVia != tokenIssuedViaPasswordLogin || tok.RevokedAt != "" || tok.ExpiresAt == "" {
		return nil
	}
	exp, err := agentserver.ParseTime(tok.ExpiresAt)
	if err != nil {
		return err
	}
	createdAt, err := agentserver.ParseTime(tok.CreatedAt)
	if err != nil {
		return err
	}
	lead := loginTokenRenewLead(ttl)
	if exp.Sub(now) >= ttl-lead {
		return nil
	}
	newExp := now.Add(ttl)
	deadline := createdAt.Add(maxLifetime)
	if newExp.After(deadline) {
		newExp = deadline
	}
	if !newExp.After(exp) {
		return nil
	}
	newExpText := formatTime(newExp)
	_, err = s.Collection("users").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.id", Value: auth.TokenID},
			{Key: "token.issued_via", Value: tokenIssuedViaPasswordLogin},
			{Key: "token.revoked_at", Value: ""},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "token.expires_at", Value: newExpText},
			{Key: "updated_at", Value: formatTime(now)},
		}}},
	)
	return err
}

func (s *MongoGatewayStore) RevokeExcessPasswordLoginTokens(userID, keepTokenID string, cap int, now time.Time) (int, error) {
	if s == nil || s.database == nil {
		return 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	if cap <= 0 || userID == "" {
		return 0, nil
	}
	now = now.UTC()
	nowText := formatTime(now)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	filter := bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.user_id", Value: userID},
		{Key: "token.kind", Value: string(TokenKindUser)},
		{Key: "token.issued_via", Value: tokenIssuedViaPasswordLogin},
		{Key: "token.revoked_at", Value: ""},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "token.expires_at", Value: ""}},
			bson.D{{Key: "token.expires_at", Value: bson.D{{Key: "$gt", Value: nowText}}}},
		}},
	}
	opts := options.Find().SetSort(bson.D{
		{Key: "token.created_at", Value: 1},
		{Key: "token.id", Value: 1},
	})
	cursor, err := s.Collection("users").Find(ctx, filter, opts)
	if err != nil {
		return 0, err
	}
	defer cursor.Close(ctx)

	var tokenIDs []string
	for cursor.Next(ctx) {
		var doc mongoUserAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return 0, err
		}
		tokenIDs = append(tokenIDs, doc.Token.ID)
	}
	if err := cursor.Err(); err != nil {
		return 0, err
	}
	if len(tokenIDs) <= cap {
		return 0, nil
	}
	revoked := 0
	overflow := len(tokenIDs) - cap
	for _, id := range tokenIDs {
		if overflow <= 0 {
			break
		}
		if id == keepTokenID {
			continue
		}
		res, err := s.Collection("users").UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "token"},
				{Key: "token.id", Value: id},
				{Key: "token.revoked_at", Value: ""},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "status", Value: "revoked"},
				{Key: "updated_at", Value: nowText},
				{Key: "token.revoked_at", Value: nowText},
			}}},
		)
		if err != nil {
			return revoked, err
		}
		if res.MatchedCount > 0 {
			revoked++
			overflow--
		}
	}
	return revoked, nil
}

func (s *MongoGatewayStore) validateUserTokenAuth(auth TokenAuth) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if auth.Kind != TokenKindUser || auth.TokenID == "" || auth.UserID == "" {
		return authFailure(AuthFailureInvalid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var tokenDoc mongoUserAggregateDoc
	err := s.Collection("users").FindOne(ctx, bson.D{
		{Key: "kind", Value: "token"},
		{Key: "token.id", Value: auth.TokenID},
		{Key: "token.kind", Value: string(auth.Kind)},
	}).Decode(&tokenDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return authFailure(AuthFailureInvalid)
	}
	if err != nil {
		return err
	}
	if tokenDoc.Token.UserID != auth.UserID {
		return authFailure(AuthFailureInvalid)
	}
	user, found, err := s.findUserByIDAny(ctx, tokenDoc.Token.UserID)
	if err != nil {
		return err
	}
	if !found {
		return authFailure(AuthFailureInvalid)
	}
	_, err = classifyTokenRecord(auth, tokenDoc.Token.ExpiresAt, tokenDoc.Token.RevokedAt, user.Disabled, time.Now().UTC())
	return err
}

var _ authPersistence = (*MongoGatewayStore)(nil)
