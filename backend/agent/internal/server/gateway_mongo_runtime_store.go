package server

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/user/doops/agent/internal/dispatcher"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const gatewayMongoSensitiveFilterDocID = "sensitive_filter"

type mongoAuditRecord struct {
	ID              int64  `bson:"id"`
	UserID          string `bson:"user_id"`
	Username        string `bson:"username"`
	TokenID         string `bson:"token_id"`
	TokenName       string `bson:"token_name"`
	ClientIP        string `bson:"client_ip"`
	UserAgent       string `bson:"user_agent"`
	Cluster         string `bson:"cluster"`
	Instance        string `bson:"instance"`
	CredentialID    string `bson:"credential_id"`
	VersionID       string `bson:"credential_version_id"`
	GrantID         string `bson:"credential_grant_id"`
	ScopeJSON       string `bson:"scope_json"`
	ResourceVersion string `bson:"resource_version"`
	Digest          string `bson:"digest"`
	CorrelationID   string `bson:"correlation_id"`
	Action          string `bson:"action"`
	Session         string `bson:"session"`
	CommandSummary  string `bson:"command_summary"`
	Status          string `bson:"status"`
	Error           string `bson:"error"`
	Tail            string `bson:"tail"`
	BytesIn         int64  `bson:"bytes_in"`
	BytesOut        int64  `bson:"bytes_out"`
	Model           string `bson:"model"`
	InputTokens     int64  `bson:"input_tokens"`
	OutputTokens    int64  `bson:"output_tokens"`
	TotalTokens     int64  `bson:"total_tokens"`
	StartedAt       string `bson:"started_at"`
	StartedAtMs     int64  `bson:"started_at_ms"`
	EndedAt         string `bson:"ended_at"`
}

type mongoAuditDoc struct {
	Kind      string           `bson:"kind"`
	Status    string           `bson:"status"`
	UpdatedAt string           `bson:"updated_at"`
	Audit     mongoAuditRecord `bson:"audit"`
}

type mongoProxyRouteRecord struct {
	ID        string `bson:"id"`
	Host      string `bson:"host"`
	Cluster   string `bson:"cluster"`
	Instance  string `bson:"instance"`
	Upstream  string `bson:"upstream"`
	Enabled   bool   `bson:"enabled"`
	CreatedAt string `bson:"created_at"`
	UpdatedAt string `bson:"updated_at"`
}

type mongoProxyRouteDoc struct {
	Kind      string                `bson:"kind"`
	Status    string                `bson:"status"`
	UpdatedAt string                `bson:"updated_at"`
	Target    bson.D                `bson:"target"`
	Route     mongoProxyRouteRecord `bson:"route"`
}

type mongoSensitiveFilterDoc struct {
	ID        string              `bson:"_id"`
	Kind      string              `bson:"kind"`
	Status    string              `bson:"status"`
	UpdatedAt string              `bson:"updated_at"`
	Filter    SensitiveFilterView `bson:"filter"`
}

func buildMongoProxyRouteDoc(route ProxyRoute) bson.D {
	status := "disabled"
	if route.Enabled {
		status = "enabled"
	}
	createdText := formatTime(route.CreatedAt.UTC())
	updatedText := formatTime(route.UpdatedAt.UTC())
	return bson.D{
		{Key: "kind", Value: "proxy_route"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: updatedText},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: route.Cluster},
			{Key: "instance", Value: route.Instance},
		}},
		{Key: "route", Value: mongoProxyRouteRecord{
			ID:        route.ID,
			Host:      route.Host,
			Cluster:   route.Cluster,
			Instance:  route.Instance,
			Upstream:  route.Upstream,
			Enabled:   route.Enabled,
			CreatedAt: createdText,
			UpdatedAt: updatedText,
		}},
	}
}

func buildMongoSensitiveFilterDoc(view SensitiveFilterView, now time.Time) bson.D {
	status := "disabled"
	if view.Enabled {
		status = "enabled"
	}
	if view.Rules == nil {
		view.Rules = []SensitiveRule{}
	}
	if view.Whitelist == nil {
		view.Whitelist = []SensitiveWhitelistEntry{}
	}
	view.GuardToggles = dispatcher.NormalizedGuardPolicy(view.GuardToggles)
	view.GuardRules = nil
	return bson.D{
		{Key: "_id", Value: gatewayMongoSensitiveFilterDocID},
		{Key: "kind", Value: "sensitive_filter"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "filter", Value: view},
	}
}

func proxyRouteFromMongo(rec mongoProxyRouteRecord) ProxyRoute {
	out := ProxyRoute{
		ID:       rec.ID,
		Host:     rec.Host,
		Cluster:  rec.Cluster,
		Instance: rec.Instance,
		Upstream: rec.Upstream,
		Enabled:  rec.Enabled,
	}
	if rec.CreatedAt != "" {
		out.CreatedAt, _ = parseTime(rec.CreatedAt)
	}
	if rec.UpdatedAt != "" {
		out.UpdatedAt, _ = parseTime(rec.UpdatedAt)
	}
	return out
}

// ListAuditFiltered queries audit_events using the supplied filter criteria
// ordered newest ID first.
func (s *MongoGatewayStore) ListAuditFiltered(filter AuditFilter) ([]AuditEvent, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	conds := bson.A{bson.D{{Key: "kind", Value: "audit_event"}}}
	if filter.BeforeID > 0 {
		conds = append(conds, bson.D{{Key: "audit.id", Value: bson.D{{Key: "$lt", Value: filter.BeforeID}}}})
	}
	if v := strings.TrimSpace(filter.CorrelationID); v != "" {
		conds = append(conds, bson.D{{Key: "audit.correlation_id", Value: v}})
	}
	if !filter.Since.IsZero() {
		conds = append(conds, bson.D{{Key: "audit.started_at_ms", Value: bson.D{{Key: "$gte", Value: filter.Since.UTC().UnixMilli()}}}})
	}
	if !filter.Until.IsZero() {
		conds = append(conds, bson.D{{Key: "audit.started_at_ms", Value: bson.D{{Key: "$lt", Value: filter.Until.UTC().UnixMilli()}}}})
	}
	if filter.HideUpgradeObserve {
		conds = append(conds, bson.D{{Key: "$nor", Value: bson.A{
			bson.D{
				{Key: "audit.action", Value: "agent:upgrade"},
				{Key: "audit.status", Value: "observing"},
			},
		}}})
	}
	if v := strings.TrimSpace(filter.UserID); v != "" {
		conds = append(conds, bson.D{{Key: "audit.user_id", Value: v}})
	}
	if v := strings.TrimSpace(filter.Username); v != "" {
		conds = append(conds, bson.D{{Key: "audit.username", Value: bson.Regex{Pattern: "^" + regexp.QuoteMeta(v) + "$", Options: "i"}}})
	}
	if v := strings.TrimSpace(filter.TokenID); v != "" {
		conds = append(conds, bson.D{{Key: "audit.token_id", Value: v}})
	}
	if v := strings.TrimSpace(filter.ClientIP); v != "" {
		conds = append(conds, bson.D{{Key: "audit.client_ip", Value: v}})
	}
	if v := strings.TrimSpace(filter.Cluster); v != "" {
		conds = append(conds, bson.D{{Key: "audit.cluster", Value: v}})
	}
	if v := strings.TrimSpace(filter.Instance); v != "" {
		conds = append(conds, bson.D{{Key: "audit.instance", Value: v}})
	}
	if v := strings.TrimSpace(filter.Session); v != "" {
		conds = append(conds, bson.D{{Key: "audit.session", Value: v}})
	}
	if v := strings.TrimSpace(string(filter.Action)); v != "" {
		conds = append(conds, bson.D{{Key: "audit.action", Value: v}})
	}
	if v := strings.TrimSpace(filter.Status); v != "" {
		conds = append(conds, bson.D{{Key: "audit.status", Value: v}})
	}
	if v := strings.TrimSpace(filter.VisibleToUser); v != "" {
		ownedCursor, err := s.Collection("credentials").Find(ctx, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.owner_id", Value: v},
		}, options.Find().SetProjection(bson.D{{Key: "credential.id", Value: 1}}))
		if err != nil {
			return nil, err
		}
		ownedIDs := make(bson.A, 0)
		for ownedCursor.Next(ctx) {
			var doc mongoCredentialAggregateDoc
			if ownedCursor.Decode(&doc) == nil && doc.Credential.ID != "" {
				ownedIDs = append(ownedIDs, doc.Credential.ID)
			}
		}
		if err := ownedCursor.Err(); err != nil {
			_ = ownedCursor.Close(ctx)
			return nil, err
		}
		_ = ownedCursor.Close(ctx)
		if len(ownedIDs) > 0 {
			conds = append(conds, bson.D{{Key: "$or", Value: bson.A{
				bson.D{{Key: "audit.user_id", Value: v}},
				bson.D{{Key: "audit.credential_id", Value: bson.D{{Key: "$in", Value: ownedIDs}}}},
			}}})
		} else {
			conds = append(conds, bson.D{{Key: "audit.user_id", Value: v}})
		}
	}

	cursor, err := s.Collection("audit_events").Find(
		ctx,
		bson.D{{Key: "$and", Value: conds}},
		options.Find().
			SetSort(bson.D{{Key: "audit.id", Value: -1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var events []AuditEvent
	for cursor.Next(ctx) {
		var doc mongoAuditDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		r := doc.Audit
		ev := AuditEvent{
			ID:              r.ID,
			UserID:          r.UserID,
			Username:        r.Username,
			TokenID:         r.TokenID,
			TokenName:       r.TokenName,
			ClientIP:        r.ClientIP,
			UserAgent:       r.UserAgent,
			Cluster:         r.Cluster,
			Instance:        r.Instance,
			CredentialID:    r.CredentialID,
			VersionID:       r.VersionID,
			GrantID:         r.GrantID,
			ResourceVersion: r.ResourceVersion,
			Digest:          r.Digest,
			CorrelationID:   r.CorrelationID,
			Action:          GatewayAction(r.Action),
			Session:         r.Session,
			CommandSummary:  r.CommandSummary,
			Status:          r.Status,
			Error:           r.Error,
			Tail:            r.Tail,
			BytesIn:         r.BytesIn,
			BytesOut:        r.BytesOut,
			Model:           r.Model,
			InputTokens:     r.InputTokens,
			OutputTokens:    r.OutputTokens,
			TotalTokens:     r.TotalTokens,
		}
		if r.ScopeJSON != "" {
			var scope CredentialGrantScope
			if err := json.Unmarshal([]byte(r.ScopeJSON), &scope); err != nil {
				return nil, err
			}
			ev.Scope = &scope
		}
		if r.StartedAt != "" {
			ev.StartedAt, _ = parseTime(r.StartedAt)
		}
		if r.EndedAt != "" {
			ev.EndedAt, _ = parseTime(r.EndedAt)
		}
		events = append(events, ev)
	}
	return events, cursor.Err()
}

// ActiveRegistryBindings lists active registry credential+grant pairs matching (cluster, instance).
func (s *MongoGatewayStore) ActiveRegistryBindings(cluster, instance string) ([]registryAuthBinding, error) {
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
			{Key: "credential.type", Value: string(CredentialTypeRegistry)},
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
		return []registryAuthBinding{}, nil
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

	bindings := make([]registryAuthBinding, 0)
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
			if res, ok := resByID[grant.CredentialID]; ok {
				bindings = append(bindings, registryAuthBinding{Resource: res, Grant: grant})
			}
		}
	}
	return bindings, grantCursor.Err()
}

func (s *MongoGatewayStore) resolveVisibleMachineAddress(ctx context.Context, auth TokenAuth, assetID string, allowSystemUID bool) (string, error) {
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return "", err
	}
	if !active && !(allowSystemUID && strings.TrimSpace(auth.UserID) == "system") {
		return "", errMachineLoginTargetUnavailable
	}
	if strings.TrimSpace(auth.UserID) == "system" && allowSystemUID {
		isAdmin = true
	}

	var doc struct {
		Machine struct {
			Cluster  string `bson:"cluster"`
			Instance string `bson:"instance"`
			Address  string `bson:"address"`
		} `bson:"machine"`
	}
	err = s.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: assetID},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", errMachineLoginTargetUnavailable
	}
	if err != nil {
		return "", err
	}
	if !isAdmin {
		c := strings.TrimSpace(doc.Machine.Cluster)
		inst := strings.TrimSpace(doc.Machine.Instance)
		if c == "" || inst == "" || !s.UserCanUseTarget(auth.UserID, c, inst) {
			return "", errMachineLoginTargetUnavailable
		}
	}
	address := strings.TrimSpace(doc.Machine.Address)
	if address == "" {
		return "", errMachineTargetAddressMissing
	}
	return address, nil
}

func (s *MongoGatewayStore) resolveMachineLogin(auth TokenAuth, assetID, requestedUser string) (*resolvedMachineLogin, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	assetID = strings.TrimSpace(assetID)
	requestedUser = strings.TrimSpace(requestedUser)
	if !safeMachineID(assetID) {
		return nil, errMachineLoginTargetUnavailable
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	address, err := s.resolveVisibleMachineAddress(ctx, auth, assetID, false)
	if err != nil {
		return nil, err
	}
	if _, err := s.secretGCM(); err != nil {
		return nil, err
	}

	credsCol := s.Collection("credentials")
	acctFilter := bson.D{
		{Key: "kind", Value: "inventory_machine_login_account"},
		{Key: "account.asset_id", Value: assetID},
	}
	if requestedUser != "" {
		acctFilter = append(acctFilter, bson.E{Key: "account.username", Value: requestedUser})
	}
	cursor, err := credsCol.Find(ctx, acctFilter, options.Find().SetSort(bson.D{{Key: "account.username", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	type acctMatch struct {
		username  string
		credID    string
		versionID string
	}
	var matched []acctMatch
	for cursor.Next(ctx) {
		var doc struct {
			Account struct {
				Username     string `bson:"username"`
				CredentialID string `bson:"credential_id"`
				VersionID    string `bson:"version_id"`
			} `bson:"account"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		matched = append(matched, acctMatch{
			username:  doc.Account.Username,
			credID:    doc.Account.CredentialID,
			versionID: doc.Account.VersionID,
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, errMachineLoginNotFound
	}
	if len(matched) > 1 {
		names := make([]string, len(matched))
		for i, m := range matched {
			names[i] = m.username
		}
		return nil, fmt.Errorf("%w: specify username (%s)", errMachineLoginUsernameRequired, strings.Join(names, ", "))
	}

	chosen := matched[0]
	var vaultCred, vaultVer mongoCredentialAggregateDoc
	if err := credsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: chosen.credID},
		{Key: "credential.scope", Value: machineVaultScope},
		{Key: "credential.type", Value: string(CredentialTypeOpaque)},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}).Decode(&vaultCred); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, ErrCredentialPayloadInvalid
		}
		return nil, err
	}
	if err := credsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: chosen.versionID},
		{Key: "version.credential_id", Value: chosen.credID},
		{Key: "version.state", Value: string(CredentialVersionActive)},
	}).Decode(&vaultVer); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, ErrCredentialPayloadInvalid
		}
		return nil, err
	}

	var keyDoc mongoMachineLoginKeyDoc
	keyErr := credsCol.FindOne(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_key"}}).Decode(&keyDoc)
	if keyErr == nil && keyDoc.KeyMAC != "" {
		mac, macErr := machineLoginMAC("vault-key", "v1")
		if macErr != nil {
			return nil, macErr
		}
		if !hmac.Equal([]byte(keyDoc.KeyMAC), []byte(mac)) {
			return nil, ErrSecretKeyUnavailable
		}
	} else if keyErr != nil && !errors.Is(keyErr, mongo.ErrNoDocuments) {
		return nil, keyErr
	}

	plain, err := s.decryptSecretWithAAD(
		vaultVer.Version.PayloadCiphertext,
		machineLoginAAD(chosen.credID, chosen.versionID, vaultVer.Version.PayloadDigest, assetID, chosen.username),
	)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(plain), &payload); err != nil || payload.Data["username"] != chosen.username || payload.Data["password"] == "" {
		return nil, ErrCredentialPayloadInvalid
	}
	return &resolvedMachineLogin{
		AssetID:      assetID,
		Address:      address,
		Username:     chosen.username,
		Password:     payload.Data["password"],
		CredentialID: chosen.credID,
		VersionID:    chosen.versionID,
	}, nil
}

func (s *MongoGatewayStore) resolveMachineManagedSSHCredential(auth TokenAuth, assetID string) (*resolvedManagedMachineSSH, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	assetID = strings.TrimSpace(assetID)
	if !safeMachineID(assetID) {
		return nil, errMachineLoginTargetUnavailable
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	address, err := s.resolveVisibleMachineAddress(ctx, auth, assetID, true)
	if err != nil {
		return nil, err
	}

	credsCol := s.Collection("credentials")
	var bindDoc struct {
		Binding struct {
			CredentialID string `bson:"credential_id"`
			SSHPort      int    `bson:"ssh_port"`
			Username     string `bson:"username"`
		} `bson:"binding"`
	}
	err = credsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_credential"},
		{Key: "binding.asset_id", Value: assetID},
	}).Decode(&bindDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	res, err := s.credentialByID(bindDoc.Binding.CredentialID)
	if err != nil || res.State != CredentialStateActive {
		return nil, ErrCredentialRevoked
	}
	sshPort := bindDoc.Binding.SSHPort
	if sshPort <= 0 {
		sshPort = 22
	}
	return &resolvedManagedMachineSSH{
		AssetID:      assetID,
		Address:      address,
		CredentialID: bindDoc.Binding.CredentialID,
		SSHPort:      sshPort,
		Username:     bindDoc.Binding.Username,
	}, nil
}

// ProxyRouteByHost resolves a reverse proxy route by normalized host.
func (s *MongoGatewayStore) ProxyRouteByHost(host string) (ProxyRoute, error) {
	if s == nil || s.database == nil {
		return ProxyRoute{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	normalized, err := normalizeProxyHost(host)
	if err != nil {
		return ProxyRoute{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var doc mongoProxyRouteDoc
	err = s.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "proxy_route"},
		{Key: "route.host", Value: normalized},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ProxyRoute{}, sql.ErrNoRows
	}
	if err != nil {
		return ProxyRoute{}, err
	}
	return proxyRouteFromMongo(doc.Route), nil
}

// ListProxyRoutes returns all persisted proxy routes sorted by host.
func (s *MongoGatewayStore) ListProxyRoutes() ([]ProxyRoute, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("targets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "proxy_route"}},
		options.Find().SetSort(bson.D{{Key: "route.host", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var routes []ProxyRoute
	for cursor.Next(ctx) {
		var doc mongoProxyRouteDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		routes = append(routes, proxyRouteFromMongo(doc.Route))
	}
	return routes, cursor.Err()
}

// UpsertProxyRoute creates or updates a reverse proxy route with optimistic timestamp checks.
func (s *MongoGatewayStore) UpsertProxyRoute(input ProxyRouteInput) (ProxyRoute, error) {
	if s == nil || s.database == nil {
		return ProxyRoute{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	input, err := normalizeProxyRouteInput(input, false)
	if err != nil {
		return ProxyRoute{}, err
	}
	route := ProxyRoute{
		ID:       input.ID,
		Host:     input.Host,
		Cluster:  input.Cluster,
		Instance: input.Instance,
		Upstream: input.Upstream,
		Enabled:  input.Enabled,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		targets := s.Collection("targets")
		now := time.Now().UTC()
		if route.ID == "" {
			route.ID = "route_" + randomHex(12)
			route.CreatedAt, route.UpdatedAt = now, now
			if _, err := targets.InsertOne(txCtx, buildMongoProxyRouteDoc(route)); err != nil {
				if mongo.IsDuplicateKeyError(err) {
					return ErrProxyRouteHostInUse
				}
				return err
			}
			return nil
		}

		var existingDoc mongoProxyRouteDoc
		err := targets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "proxy_route"},
			{Key: "route.id", Value: route.ID},
		}).Decode(&existingDoc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return sql.ErrNoRows
		}
		if err != nil {
			return err
		}
		prev := proxyRouteFromMongo(existingDoc.Route)
		route.CreatedAt = prev.CreatedAt
		if input.ExpectUpdatedAt != nil && !input.ExpectUpdatedAt.Equal(prev.UpdatedAt) {
			return ErrProxyRouteStale
		}
		if !now.After(prev.UpdatedAt) {
			now = prev.UpdatedAt.Add(time.Nanosecond)
		}
		route.UpdatedAt = now
		if _, err := targets.ReplaceOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "proxy_route"},
				{Key: "route.id", Value: route.ID},
			},
			buildMongoProxyRouteDoc(route),
		); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return ErrProxyRouteHostInUse
			}
			return err
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrProxyRouteHostInUse):
			return ProxyRoute{}, ErrProxyRouteHostInUse
		case errors.Is(err, ErrProxyRouteStale):
			return ProxyRoute{}, ErrProxyRouteStale
		case errors.Is(err, sql.ErrNoRows):
			return ProxyRoute{}, sql.ErrNoRows
		}
		return ProxyRoute{}, err
	}
	return route, nil
}

// DeleteProxyRoute removes a proxy route by ID or returns sql.ErrNoRows.
func (s *MongoGatewayStore) DeleteProxyRoute(id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	res, err := s.Collection("targets").DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "proxy_route"},
		{Key: "route.id", Value: strings.TrimSpace(id)},
	})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *MongoGatewayStore) loadSensitiveFilterInCtx(ctx context.Context) (SensitiveFilterView, error) {
	var doc mongoSensitiveFilterDoc
	err := s.Collection(gatewayMongoSchemaCollection).FindOne(ctx, bson.D{
		{Key: "_id", Value: gatewayMongoSensitiveFilterDocID},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return SensitiveFilterView{
			Enabled:      false,
			Rules:        []SensitiveRule{},
			Whitelist:    []SensitiveWhitelistEntry{},
			GuardToggles: dispatcher.NormalizedGuardPolicy(nil),
			GuardRules:   dispatcher.GuardCatalog(),
		}, nil
	}
	if err != nil {
		return SensitiveFilterView{}, err
	}
	view := doc.Filter
	if view.Rules == nil {
		view.Rules = []SensitiveRule{}
	}
	if view.Whitelist == nil {
		view.Whitelist = []SensitiveWhitelistEntry{}
	}
	view.GuardToggles = dispatcher.NormalizedGuardPolicy(view.GuardToggles)
	view.GuardRules = dispatcher.GuardCatalog()
	return view, nil
}

func (s *MongoGatewayStore) saveSensitiveFilterInCtx(ctx context.Context, view SensitiveFilterView) error {
	_, err := s.Collection(gatewayMongoSchemaCollection).ReplaceOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoSensitiveFilterDocID}},
		buildMongoSensitiveFilterDoc(view, time.Now().UTC()),
		options.Replace().SetUpsert(true),
	)
	return err
}

// ListSensitiveFilter returns the sensitive-filter configuration stored in system_state.
func (s *MongoGatewayStore) ListSensitiveFilter() (SensitiveFilterView, error) {
	if s == nil || s.database == nil {
		return SensitiveFilterView{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.loadSensitiveFilterInCtx(ctx)
}

// SetSensitiveFilterEnabled toggles the global sensitive-filter switch.
func (s *MongoGatewayStore) SetSensitiveFilterEnabled(enabled bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		view.Enabled = enabled
		return s.saveSensitiveFilterInCtx(txCtx, view)
	})
}

// SetGuardToggles updates administrator-managed built-in guard rule switches
// inside system_state.sensitive_filter. Unknown guard IDs are rejected.
func (s *MongoGatewayStore) SetGuardToggles(patch map[string]bool) (map[string]bool, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	for id := range patch {
		if !dispatcher.IsKnownGuardID(id) {
			return nil, fmt.Errorf("%w: unknown guard rule %q", errSensitiveInvalid, id)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var updated map[string]bool
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		next := dispatcher.NormalizedGuardPolicy(view.GuardToggles)
		for id, on := range patch {
			next[id] = on
		}
		view.GuardToggles = next
		updated = next
		return s.saveSensitiveFilterInCtx(txCtx, view)
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// AddSensitiveRules validates and appends sensitive filter rules deduplicating existing entries.
func (s *MongoGatewayStore) AddSensitiveRules(inputs []SensitiveRuleInput) ([]SensitiveRule, []string, error) {
	if s == nil || s.database == nil {
		return nil, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(inputs) == 0 {
		return nil, nil, fmt.Errorf("%w: no rules provided", errSensitiveInvalid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var created []SensitiveRule
	var skipped []string
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		if len(view.Rules) >= sensitiveRuleLimit {
			return errSensitiveRuleLimit
		}
		now := time.Now().UTC()
		seen := make(map[string]bool, len(view.Rules)+len(inputs))
		for _, r := range view.Rules {
			seen[sensitiveRuleKey(r.Text, r.Scope)] = true
		}
		created = make([]SensitiveRule, 0, len(inputs))
		skipped = make([]string, 0)
		for index, input := range inputs {
			rule := SensitiveRule{
				Text:      input.Text,
				Scope:     input.Scope,
				Enabled:   true,
				CreatedAt: now,
				UpdatedAt: now,
			}
			if !normalizeSensitiveRule(&rule, now) {
				return fmt.Errorf("%w: invalid rule at index %d", errSensitiveInvalid, index)
			}
			key := sensitiveRuleKey(rule.Text, rule.Scope)
			if seen[key] {
				skipped = append(skipped, rule.Text)
				continue
			}
			if len(view.Rules)+len(created) >= sensitiveRuleLimit {
				return errSensitiveRuleLimit
			}
			seen[key] = true
			created = append(created, rule)
		}
		if len(created) == 0 {
			return nil
		}
		view.Rules = append(view.Rules, created...)
		return s.saveSensitiveFilterInCtx(txCtx, view)
	})
	if err != nil {
		return nil, nil, err
	}
	return created, skipped, nil
}

// SetSensitiveRuleEnabled enables or disables one sensitive rule by ID.
func (s *MongoGatewayStore) SetSensitiveRuleEnabled(id string, enabled bool) (SensitiveRule, error) {
	if s == nil || s.database == nil {
		return SensitiveRule{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return SensitiveRule{}, errSensitiveRuleNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var updated SensitiveRule
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		for i := range view.Rules {
			if view.Rules[i].ID == id {
				view.Rules[i].Enabled = enabled
				view.Rules[i].UpdatedAt = time.Now().UTC()
				updated = view.Rules[i]
				return s.saveSensitiveFilterInCtx(txCtx, view)
			}
		}
		return errSensitiveRuleNotFound
	})
	if err != nil {
		return SensitiveRule{}, err
	}
	return updated, nil
}

// DeleteSensitiveRule removes one sensitive rule by ID.
func (s *MongoGatewayStore) DeleteSensitiveRule(id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errSensitiveRuleNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		for i := range view.Rules {
			if view.Rules[i].ID == id {
				next := make([]SensitiveRule, 0, len(view.Rules)-1)
				next = append(next, view.Rules[:i]...)
				next = append(next, view.Rules[i+1:]...)
				view.Rules = next
				return s.saveSensitiveFilterInCtx(txCtx, view)
			}
		}
		return errSensitiveRuleNotFound
	})
}

// AddSensitiveWhitelist validates and appends a sensitive filter whitelist entry.
func (s *MongoGatewayStore) AddSensitiveWhitelist(input SensitiveWhitelistInput) (SensitiveWhitelistEntry, error) {
	if s == nil || s.database == nil {
		return SensitiveWhitelistEntry{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	entry := SensitiveWhitelistEntry{
		Kind:     strings.ToLower(strings.TrimSpace(input.Kind)),
		UserID:   strings.TrimSpace(input.UserID),
		Cluster:  strings.TrimSpace(input.Cluster),
		Instance: strings.TrimSpace(input.Instance),
	}
	if !validSensitiveWhitelistEntry(entry) {
		return SensitiveWhitelistEntry{}, fmt.Errorf("%w: invalid whitelist entry", errSensitiveInvalid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		key := sensitiveWhitelistKey(entry.Kind, entry.UserID, entry.Cluster, entry.Instance)
		for _, existing := range view.Whitelist {
			if sensitiveWhitelistKey(existing.Kind, existing.UserID, existing.Cluster, existing.Instance) == key {
				return errSensitiveWhitelistExists
			}
		}
		if len(view.Whitelist) >= sensitiveWhitelistLimit {
			return errSensitiveWhitelistLimit
		}
		entry.CreatedAt = time.Now().UTC()
		view.Whitelist = append(view.Whitelist, entry)
		return s.saveSensitiveFilterInCtx(txCtx, view)
	})
	if err != nil {
		return SensitiveWhitelistEntry{}, err
	}
	return entry, nil
}

// DeleteSensitiveWhitelist removes an existing sensitive filter whitelist entry.
func (s *MongoGatewayStore) DeleteSensitiveWhitelist(input SensitiveWhitelistInput) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	userID := strings.TrimSpace(input.UserID)
	cluster := strings.TrimSpace(input.Cluster)
	instance := strings.TrimSpace(input.Instance)
	if kind != "user" && kind != "target" {
		return errSensitiveWhitelistNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		view, err := s.loadSensitiveFilterInCtx(txCtx)
		if err != nil {
			return err
		}
		for i, entry := range view.Whitelist {
			if entry.Kind == kind && entry.UserID == userID && entry.Cluster == cluster && entry.Instance == instance {
				next := make([]SensitiveWhitelistEntry, 0, len(view.Whitelist)-1)
				next = append(next, view.Whitelist[:i]...)
				next = append(next, view.Whitelist[i+1:]...)
				view.Whitelist = next
				return s.saveSensitiveFilterInCtx(txCtx, view)
			}
		}
		return errSensitiveWhitelistNotFound
	})
}

var _ runtimePersistence = (*MongoGatewayStore)(nil)
