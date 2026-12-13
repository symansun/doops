package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoRuntimeMigrator struct {
	ctx    context.Context
	tx     *sql.Tx
	target *MongoGatewayStore
	counts map[string]int64
	seqs   map[string]int64
}

func (m *mongoRuntimeMigrator) trackSeq(name string, id int64) {
	if id > m.seqs[name] {
		m.seqs[name] = id
	}
}

func (m *mongoRuntimeMigrator) insertDocs(collection, kindKey string, docs []any) error {
	if len(docs) == 0 {
		return nil
	}
	col := m.target.Collection(collection)
	for start := 0; start < len(docs); start += gatewayMongoMigrationBatchSize {
		end := start + gatewayMongoMigrationBatchSize
		if end > len(docs) {
			end = len(docs)
		}
		if _, err := col.InsertMany(m.ctx, docs[start:end], options.InsertMany().SetOrdered(false)); err != nil {
			return fmt.Errorf("gateway_mongodb_runtime_insert_failed: %s/%s: %w", collection, kindKey, err)
		}
	}
	m.counts[kindKey] += int64(len(docs))
	return nil
}

func hydrateGatewayMongoRuntimeDocuments(
	ctx context.Context,
	tx *sql.Tx,
	target *MongoGatewayStore,
	dirs *GatewayMongoDataDirs,
) (map[string]int64, error) {
	m := &mongoRuntimeMigrator{
		ctx:    ctx,
		tx:     tx,
		target: target,
		counts: map[string]int64{},
		seqs:   map[string]int64{},
	}
	for _, fn := range []func(*mongoRuntimeMigrator) error{
		hydrateMongoUsersCollection,
		hydrateMongoTargetsCollection,
		hydrateMongoCredentialsCollection,
		hydrateMongoRunsCollection,
		hydrateMongoObservationsCollection,
		hydrateMongoAssetsCollection,
		hydrateMongoSkillsCollection,
		hydrateMongoExecutionsCollection,
		hydrateMongoAuditCollection,
		hydrateMongoOutboxCollection,
		hydrateMongoSystemStateCollection,
	} {
		if err := fn(m); err != nil {
			return nil, err
		}
	}
	if err := hydrateMongoSensitiveFilterFromDataDir(ctx, target, dirs, m.counts); err != nil {
		return nil, err
	}
	return m.counts, nil
}

func migNullTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := parseTime(s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func migFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	c := v.Float64
	return &c
}

func migInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	c := v.Int64
	return &c
}

func migJSONSlice[T any](raw string) []T {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []T{}
	}
	var out []T
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return []T{}
	}
	return out
}

func migJSONMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}
	}
	var out map[string]any
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func hydrateMongoUsersCollection(m *mongoRuntimeMigrator) error {
	var docs []any
	rows, err := m.tx.QueryContext(m.ctx, `SELECT id, name, disabled, created_at, password_hash, is_admin FROM users ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, name, createdAt, pwHash sql.NullString
		var disabled, isAdmin sql.NullInt64
		if err := rows.Scan(&id, &name, &disabled, &createdAt, &pwHash, &isAdmin); err != nil {
			rows.Close()
			return err
		}
		status := "active"
		dInt := 0
		if disabled.Int64 != 0 {
			status = "disabled"
			dInt = 1
		}
		aInt := 0
		if isAdmin.Int64 != 0 {
			aInt = 1
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "user"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: createdAt.String},
			{Key: "user", Value: mongoUserRecord{
				ID:           id.String,
				Name:         strings.TrimSpace(name.String),
				PasswordHash: pwHash.String,
				Disabled:     dInt,
				IsAdmin:      aInt,
				CreatedAt:    createdAt.String,
			}},
		})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("users", "user", docs); err != nil {
		return err
	}

	docs = nil
	tRows, err := m.tx.QueryContext(m.ctx, `SELECT id, kind, user_id, name, prefix, hash, cluster, instance, expires_at, revoked_at, created_at, issued_via, last_used_at, last_used_ip FROM tokens ORDER BY id`)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var id, kind, userID, name, prefix, hash, cluster, instance, expiresAt, revokedAt, createdAt, issuedVia, lastUsedAt, lastUsedIP sql.NullString
		if err := tRows.Scan(&id, &kind, &userID, &name, &prefix, &hash, &cluster, &instance, &expiresAt, &revokedAt, &createdAt, &issuedVia, &lastUsedAt, &lastUsedIP); err != nil {
			tRows.Close()
			return err
		}
		status := "active"
		updatedAt := createdAt.String
		if strings.TrimSpace(revokedAt.String) != "" {
			status = "revoked"
			updatedAt = revokedAt.String
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "token"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: updatedAt},
			{Key: "token", Value: mongoTokenRecord{
				ID:         id.String,
				Kind:       kind.String,
				UserID:     userID.String,
				Name:       name.String,
				Prefix:     prefix.String,
				Hash:       hash.String,
				Cluster:    strings.TrimSpace(cluster.String),
				Instance:   strings.TrimSpace(instance.String),
				ExpiresAt:  expiresAt.String,
				RevokedAt:  revokedAt.String,
				CreatedAt:  createdAt.String,
				IssuedVia:  strings.TrimSpace(issuedVia.String),
				LastUsedAt: lastUsedAt.String,
				LastUsedIP: lastUsedIP.String,
			}},
		})
	}
	if err := tRows.Close(); err != nil {
		return err
	}
	if err := tRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("users", "token", docs)
}

func hydrateMongoTargetsCollection(m *mongoRuntimeMigrator) error {
	var docs []any
	gRows, err := m.tx.QueryContext(m.ctx, `SELECT id, user_id, cluster, instance, created_at FROM grants ORDER BY id`)
	if err != nil {
		return err
	}
	for gRows.Next() {
		var id int64
		var userID, cluster, instance, createdAt sql.NullString
		if err := gRows.Scan(&id, &userID, &cluster, &instance, &createdAt); err != nil {
			gRows.Close()
			return err
		}
		m.trackSeq("grant_id_seq", id)
		docs = append(docs, buildMongoTargetGrantDocWithID(id, userID.String, cluster.String, instance.String, migNullTime(createdAt.String)))
	}
	if err := gRows.Close(); err != nil {
		return err
	}
	if err := gRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "grant", docs); err != nil {
		return err
	}

	docs = nil
	aRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, token_id, remote, status, connected_at, last_seen, updated_at, generation, archived_at, archived_by, release_commit, mode, kubernetes_available FROM agent_status ORDER BY cluster, instance`)
	if err != nil {
		return err
	}
	for aRows.Next() {
		var cluster, instance, tokenID, remote, status, connAt, lastSeen, updatedAt, archAt, archBy, relCommit, mode sql.NullString
		var gen sql.NullInt64
		var kubeAvail sql.NullBool
		if err := aRows.Scan(&cluster, &instance, &tokenID, &remote, &status, &connAt, &lastSeen, &updatedAt, &gen, &archAt, &archBy, &relCommit, &mode, &kubeAvail); err != nil {
			aRows.Close()
			return err
		}
		var kPtr *bool
		if kubeAvail.Valid {
			v := kubeAvail.Bool
			kPtr = &v
		}
		st := strings.TrimSpace(status.String)
		if st == "" {
			st = "offline"
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "status", Value: st},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: instance.String},
			}},
			{Key: "agent", Value: mongoAgentStatusRecord{
				Cluster:             cluster.String,
				Instance:            instance.String,
				TokenID:             tokenID.String,
				Remote:              remote.String,
				ReleaseCommit:       relCommit.String,
				Status:              st,
				Generation:          uint64(max(0, gen.Int64)),
				Mode:                mode.String,
				KubernetesAvailable: kPtr,
				ConnectedAt:         connAt.String,
				LastSeen:            lastSeen.String,
				UpdatedAt:           updatedAt.String,
				ArchivedAt:          archAt.String,
				ArchivedBy:          archBy.String,
			}},
		})
	}
	if err := aRows.Close(); err != nil {
		return err
	}
	if err := aRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "agent_status", docs); err != nil {
		return err
	}

	docs = nil
	aeRows, err := m.tx.QueryContext(m.ctx, `SELECT id, cluster, instance, prefix, hash, revoked_at, confirmed_at, created_at FROM agent_enrollments ORDER BY id`)
	if err != nil {
		return err
	}
	for aeRows.Next() {
		var id, cluster, instance, prefix, hash, revokedAt, confirmedAt, createdAt sql.NullString
		if err := aeRows.Scan(&id, &cluster, &instance, &prefix, &hash, &revokedAt, &confirmedAt, &createdAt); err != nil {
			aeRows.Close()
			return err
		}
		status := "active"
		updatedAt := createdAt.String
		if confirmedAt.String != "" {
			updatedAt = confirmedAt.String
		}
		if revokedAt.String != "" {
			status = "revoked"
			updatedAt = revokedAt.String
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "agent_enrollment"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: updatedAt},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: instance.String},
			}},
			{Key: "enrollment", Value: mongoAgentEnrollmentRecord{
				ID:          id.String,
				Cluster:     cluster.String,
				Instance:    instance.String,
				Prefix:      prefix.String,
				Hash:        hash.String,
				RevokedAt:   revokedAt.String,
				ConfirmedAt: confirmedAt.String,
				CreatedAt:   createdAt.String,
			}},
		})
	}
	if err := aeRows.Close(); err != nil {
		return err
	}
	if err := aeRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "agent_enrollment", docs); err != nil {
		return err
	}

	docs = nil
	ceRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, generation, event, release_commit, remote, enrolled, occurred_at_ms, occurred_at FROM agent_connection_events ORDER BY id`)
	if err != nil {
		return err
	}
	for ceRows.Next() {
		var cluster, instance, ev, relCommit, remote, occAt sql.NullString
		var gen, enrolled, occMs sql.NullInt64
		if err := ceRows.Scan(&cluster, &instance, &gen, &ev, &relCommit, &remote, &enrolled, &occMs, &occAt); err != nil {
			ceRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "agent_connection_event"},
			{Key: "status", Value: ev.String},
			{Key: "updated_at", Value: occAt.String},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: instance.String},
			}},
			{Key: "event", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: instance.String},
				{Key: "generation", Value: uint64(max(0, gen.Int64))},
				{Key: "event", Value: ev.String},
				{Key: "release_commit", Value: relCommit.String},
				{Key: "remote", Value: remote.String},
				{Key: "enrolled", Value: enrolled.Int64 != 0},
				{Key: "occurred_at_ms", Value: occMs.Int64},
				{Key: "occurred_at", Value: occAt.String},
			}},
		})
	}
	if err := ceRows.Close(); err != nil {
		return err
	}
	if err := ceRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "agent_connection_event", docs); err != nil {
		return err
	}

	instTargetByID := map[string][2]string{}
	docs = nil
	aiRows, err := m.tx.QueryContext(m.ctx, `SELECT id, request_id, name, tenant_id, cluster, instance, namespace, gateway_url, image_repository, image_digest, skill_profile, skill_slugs_json, host_access, kubeconfig_source, status, failure_reason, created_by, created_at, updated_at FROM agent_instances ORDER BY id`)
	if err != nil {
		return err
	}
	for aiRows.Next() {
		var id, reqID, name, tenantID, cluster, instance, ns, gwURL, imgRepo, imgDigest, skillProf, skillSlugsJSON, kubeSrc, status, failReason, createdBy, createdAt, updatedAt sql.NullString
		var hostAccess sql.NullInt64
		if err := aiRows.Scan(&id, &reqID, &name, &tenantID, &cluster, &instance, &ns, &gwURL, &imgRepo, &imgDigest, &skillProf, &skillSlugsJSON, &hostAccess, &kubeSrc, &status, &failReason, &createdBy, &createdAt, &updatedAt); err != nil {
			aiRows.Close()
			return err
		}
		instTargetByID[id.String] = [2]string{cluster.String, instance.String}
		docs = append(docs, buildMongoAgentInstanceDoc(AgentInstance{
			ID:              id.String,
			RequestID:       reqID.String,
			Name:            name.String,
			TenantID:        tenantID.String,
			Cluster:         cluster.String,
			Instance:        instance.String,
			Namespace:       ns.String,
			GatewayURL:      gwURL.String,
			ImageRepository: imgRepo.String,
			ImageDigest:     imgDigest.String,
			SkillProfile:    skillProf.String,
			SkillSlugs:      migJSONSlice[string](skillSlugsJSON.String),
			HostAccess:      hostAccess.Int64 != 0,
			Kubeconfig:      kubeSrc.String,
			Status:          status.String,
			FailureReason:   failReason.String,
			CreatedBy:       createdBy.String,
			CreatedAt:       createdAt.String,
			UpdatedAt:       updatedAt.String,
		}))
	}
	if err := aiRows.Close(); err != nil {
		return err
	}
	if err := aiRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "agent_instance", docs); err != nil {
		return err
	}

	docs = nil
	aaRows, err := m.tx.QueryContext(m.ctx, `SELECT instance_id, user_id, role, created_by, created_at, revoked_at, grant_created FROM agent_instance_assignments ORDER BY instance_id, user_id`)
	if err != nil {
		return err
	}
	for aaRows.Next() {
		var instID, userID, role, createdBy, createdAt, revokedAt sql.NullString
		var grantCreated sql.NullInt64
		if err := aaRows.Scan(&instID, &userID, &role, &createdBy, &createdAt, &revokedAt, &grantCreated); err != nil {
			aaRows.Close()
			return err
		}
		t := instTargetByID[instID.String]
		status := "active"
		updatedAt := createdAt.String
		if revokedAt.String != "" {
			status = "revoked"
			updatedAt = revokedAt.String
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "agent_instance_assignment"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: updatedAt},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: t[0]},
				{Key: "instance", Value: t[1]},
			}},
			{Key: "assignment", Value: mongoAgentAssignmentRecord{
				InstanceID:   instID.String,
				UserID:       userID.String,
				Role:         role.String,
				CreatedBy:    createdBy.String,
				CreatedAt:    createdAt.String,
				RevokedAt:    revokedAt.String,
				GrantCreated: grantCreated.Int64 != 0,
			}},
		})
	}
	if err := aaRows.Close(); err != nil {
		return err
	}
	if err := aaRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "agent_instance_assignment", docs); err != nil {
		return err
	}

	docs = nil
	eaRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, status, sessions, remote, generation, connected_at, last_seen, updated_at FROM edge_agent_status ORDER BY cluster, instance`)
	if err != nil {
		return err
	}
	for eaRows.Next() {
		var cluster, instance, status, remote, connAt, lastSeen, updatedAt sql.NullString
		var sessions, gen sql.NullInt64
		if err := eaRows.Scan(&cluster, &instance, &status, &sessions, &remote, &gen, &connAt, &lastSeen, &updatedAt); err != nil {
			eaRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "edge_agent_status"},
			{Key: "status", Value: status.String},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "target", Value: bson.D{{Key: "cluster", Value: cluster.String}, {Key: "instance", Value: instance.String}}},
			{Key: "edge_agent", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: instance.String},
				{Key: "status", Value: status.String},
				{Key: "sessions", Value: int(sessions.Int64)},
				{Key: "remote", Value: remote.String},
				{Key: "generation", Value: uint64(max(0, gen.Int64))},
				{Key: "connected_at", Value: connAt.String},
				{Key: "last_seen", Value: lastSeen.String},
				{Key: "updated_at", Value: updatedAt.String},
			}},
		})
	}
	if err := eaRows.Close(); err != nil {
		return err
	}
	if err := eaRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "edge_agent_status", docs); err != nil {
		return err
	}

	docs = nil
	eeRows, err := m.tx.QueryContext(m.ctx, `SELECT id, cluster, instance, prefix, hash, revoked_at, created_at FROM edge_enrollments ORDER BY id`)
	if err != nil {
		return err
	}
	for eeRows.Next() {
		var id, cluster, instance, prefix, hash, revokedAt, createdAt sql.NullString
		if err := eeRows.Scan(&id, &cluster, &instance, &prefix, &hash, &revokedAt, &createdAt); err != nil {
			eeRows.Close()
			return err
		}
		status := "active"
		if revokedAt.String != "" {
			status = "revoked"
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "edge_enrollment"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: createdAt.String},
			{Key: "target", Value: bson.D{{Key: "cluster", Value: cluster.String}, {Key: "instance", Value: instance.String}}},
			{Key: "enrollment", Value: mongoAgentEnrollmentRecord{
				ID: id.String, Cluster: cluster.String, Instance: instance.String, Prefix: prefix.String, Hash: hash.String, RevokedAt: revokedAt.String, CreatedAt: createdAt.String,
			}},
		})
	}
	if err := eeRows.Close(); err != nil {
		return err
	}
	if err := eeRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "edge_enrollment", docs); err != nil {
		return err
	}

	docs = nil
	erRows, err := m.tx.QueryContext(m.ctx, `SELECT id, hostname, cluster, instance, backend, mode, enabled, max_conns, note, created_at, updated_at FROM edge_routes ORDER BY id`)
	if err != nil {
		return err
	}
	for erRows.Next() {
		var id, enabled, maxConns sql.NullInt64
		var host, cluster, instance, backend, mode, note, createdAt, updatedAt sql.NullString
		if err := erRows.Scan(&id, &host, &cluster, &instance, &backend, &mode, &enabled, &maxConns, &note, &createdAt, &updatedAt); err != nil {
			erRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "edge_route"},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "edge_route", Value: mongoEdgeRouteRecord{
				ID: id.Int64, Hostname: host.String, Cluster: cluster.String, Instance: instance.String,
				Backend: backend.String, Mode: mode.String, Enabled: enabled.Int64 != 0,
				MaxConns: int(maxConns.Int64), Note: note.String, CreatedAt: createdAt.String, UpdatedAt: updatedAt.String,
			}},
		})
	}
	if err := erRows.Close(); err != nil {
		return err
	}
	if err := erRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("targets", "edge_route", docs); err != nil {
		return err
	}

	docs = nil
	prRows, err := m.tx.QueryContext(m.ctx, `SELECT id, host, cluster, instance, upstream, enabled, created_at, updated_at FROM proxy_routes ORDER BY id`)
	if err != nil {
		return err
	}
	for prRows.Next() {
		var id, host, cluster, instance, upstream, createdAt, updatedAt sql.NullString
		var enabled sql.NullInt64
		if err := prRows.Scan(&id, &host, &cluster, &instance, &upstream, &enabled, &createdAt, &updatedAt); err != nil {
			prRows.Close()
			return err
		}
		docs = append(docs, buildMongoProxyRouteDoc(ProxyRoute{
			ID:        id.String,
			Host:      host.String,
			Cluster:   cluster.String,
			Instance:  instance.String,
			Upstream:  upstream.String,
			Enabled:   enabled.Int64 != 0,
			CreatedAt: migNullTime(createdAt.String),
			UpdatedAt: migNullTime(updatedAt.String),
		}))
	}
	if err := prRows.Close(); err != nil {
		return err
	}
	if err := prRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("targets", "proxy_route", docs)
}

func hydrateMongoCredentialsCollection(m *mongoRuntimeMigrator) error {
	var docs []any
	cRows, err := m.tx.QueryContext(m.ctx, `SELECT id, name, scope, owner_id, type, state, created_by, created_at, updated_at, revoked_at, COALESCE(description, '') FROM credentials ORDER BY id`)
	if err != nil {
		return err
	}
	for cRows.Next() {
		var id, name, scope, ownerID, ctype, state, createdBy, createdAt, updatedAt, revokedAt, description sql.NullString
		if err := cRows.Scan(&id, &name, &scope, &ownerID, &ctype, &state, &createdBy, &createdAt, &updatedAt, &revokedAt, &description); err != nil {
			cRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "status", Value: state.String},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "credential", Value: mongoCredentialRecord{
				ID:          id.String,
				Name:        name.String,
				Description: description.String,
				Scope:       scope.String,
				OwnerID:     ownerID.String,
				Type:        ctype.String,
				State:       state.String,
				RevokedAt:   revokedAt.String,
				CreatedBy:   createdBy.String,
				CreatedAt:   createdAt.String,
				UpdatedAt:   updatedAt.String,
			}},
		})
	}
	if err := cRows.Close(); err != nil {
		return err
	}
	if err := cRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential", docs); err != nil {
		return err
	}

	docs = nil
	cvRows, err := m.tx.QueryContext(m.ctx, `SELECT id, credential_id, payload_ciphertext, payload_digest, state, created_by, created_at, promoted_at, revoked_at FROM credential_versions ORDER BY id`)
	if err != nil {
		return err
	}
	for cvRows.Next() {
		var id, credID, cipher, digest, state, createdBy, createdAt, promotedAt, revokedAt sql.NullString
		if err := cvRows.Scan(&id, &credID, &cipher, &digest, &state, &createdBy, &createdAt, &promotedAt, &revokedAt); err != nil {
			cvRows.Close()
			return err
		}
		updatedAt := createdAt.String
		if revokedAt.String != "" {
			updatedAt = revokedAt.String
		} else if promotedAt.String != "" {
			updatedAt = promotedAt.String
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "status", Value: state.String},
			{Key: "updated_at", Value: updatedAt},
			{Key: "version", Value: mongoCredentialVersionRecord{
				ID:                id.String,
				CredentialID:      credID.String,
				PayloadCiphertext: cipher.String,
				PayloadDigest:     digest.String,
				State:             state.String,
				RevokedAt:         revokedAt.String,
				CreatedBy:         createdBy.String,
				CreatedAt:         createdAt.String,
				PromotedAt:        promotedAt.String,
			}},
		})
	}
	if err := cvRows.Close(); err != nil {
		return err
	}
	if err := cvRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential_version", docs); err != nil {
		return err
	}

	docs = nil
	cgRows, err := m.tx.QueryContext(m.ctx, `SELECT id, credential_id, grantee_id, scope_json, state, created_by, created_at, revoked_at FROM credential_grants ORDER BY id`)
	if err != nil {
		return err
	}
	for cgRows.Next() {
		var id, credID, granteeID, scopeJSON, state, createdBy, createdAt, revokedAt sql.NullString
		if err := cgRows.Scan(&id, &credID, &granteeID, &scopeJSON, &state, &createdBy, &createdAt, &revokedAt); err != nil {
			cgRows.Close()
			return err
		}
		updatedAt := createdAt.String
		if revokedAt.String != "" {
			updatedAt = revokedAt.String
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "status", Value: state.String},
			{Key: "updated_at", Value: updatedAt},
			{Key: "grant", Value: mongoCredentialGrantRecord{
				ID:           id.String,
				CredentialID: credID.String,
				GranteeID:    granteeID.String,
				ScopeJSON:    scopeJSON.String,
				State:        state.String,
				RevokedAt:    revokedAt.String,
				CreatedBy:    createdBy.String,
				CreatedAt:    createdAt.String,
			}},
		})
	}
	if err := cgRows.Close(); err != nil {
		return err
	}
	if err := cgRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential_grant", docs); err != nil {
		return err
	}

	docs = nil
	verRows, err := m.tx.QueryContext(m.ctx, `SELECT id, credential_id, version_id, grant_id, `+"`use`"+`, context_key, request_json, evidence_json, status, verified_at FROM credential_verifications ORDER BY id`)
	if err != nil {
		return err
	}
	for verRows.Next() {
		var id, credID, verID, grantID, use, ctxKey, reqJSON, evJSON, status, verAt sql.NullString
		if err := verRows.Scan(&id, &credID, &verID, &grantID, &use, &ctxKey, &reqJSON, &evJSON, &status, &verAt); err != nil {
			verRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential_verification"},
			{Key: "status", Value: status.String},
			{Key: "updated_at", Value: verAt.String},
			{Key: "verification", Value: mongoCredentialVerificationRecord{
				ID:           id.String,
				CredentialID: credID.String,
				VersionID:    verID.String,
				GrantID:      grantID.String,
				Use:          use.String,
				ContextKey:   ctxKey.String,
				RequestJSON:  reqJSON.String,
				EvidenceJSON: evJSON.String,
				Status:       status.String,
				VerifiedAt:   verAt.String,
			}},
		})
	}
	if err := verRows.Close(); err != nil {
		return err
	}
	if err := verRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential_verification", docs); err != nil {
		return err
	}

	docs = nil
	matRows, err := m.tx.QueryContext(m.ctx, `SELECT id, credential_id, version_id, grant_id, `+"`use`"+`, context_key, request_json, evidence_json, status, error_category, created_at, updated_at FROM credential_materializations ORDER BY id`)
	if err != nil {
		return err
	}
	for matRows.Next() {
		var id, credID, verID, grantID, use, ctxKey, reqJSON, evJSON, status, errCat, createdAt, updatedAt sql.NullString
		if err := matRows.Scan(&id, &credID, &verID, &grantID, &use, &ctxKey, &reqJSON, &evJSON, &status, &errCat, &createdAt, &updatedAt); err != nil {
			matRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential_materialization"},
			{Key: "status", Value: status.String},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "materialization", Value: mongoCredentialMaterializationRecord{
				ID:            id.String,
				CredentialID:  credID.String,
				VersionID:     verID.String,
				GrantID:       grantID.String,
				Use:           use.String,
				ContextKey:    ctxKey.String,
				RequestJSON:   reqJSON.String,
				EvidenceJSON:  evJSON.String,
				Status:        status.String,
				ErrorCategory: errCat.String,
				CreatedAt:     createdAt.String,
				UpdatedAt:     updatedAt.String,
			}},
		})
	}
	if err := matRows.Close(); err != nil {
		return err
	}
	if err := matRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential_materialization", docs); err != nil {
		return err
	}

	bundleItems := map[string][]string{}
	biRows, err := m.tx.QueryContext(m.ctx, `SELECT bundle_id, credential_id FROM credential_bundle_items ORDER BY bundle_id, credential_id`)
	if err != nil {
		return err
	}
	for biRows.Next() {
		var bID, cID sql.NullString
		if err := biRows.Scan(&bID, &cID); err != nil {
			biRows.Close()
			return err
		}
		bundleItems[bID.String] = append(bundleItems[bID.String], cID.String)
	}
	if err := biRows.Close(); err != nil {
		return err
	}
	if err := biRows.Err(); err != nil {
		return err
	}

	docs = nil
	cbRows, err := m.tx.QueryContext(m.ctx, `SELECT id, name, scope, owner_id, state, created_by, created_at, updated_at FROM credential_bundles ORDER BY id`)
	if err != nil {
		return err
	}
	for cbRows.Next() {
		var id, name, scope, ownerID, state, createdBy, createdAt, updatedAt sql.NullString
		if err := cbRows.Scan(&id, &name, &scope, &ownerID, &state, &createdBy, &createdAt, &updatedAt); err != nil {
			cbRows.Close()
			return err
		}
		items := bundleItems[id.String]
		if items == nil {
			items = []string{}
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "credential_bundle"},
			{Key: "status", Value: state.String},
			{Key: "updated_at", Value: updatedAt.String},
			{Key: "bundle", Value: mongoCredentialBundleRecord{
				ID:        id.String,
				Name:      name.String,
				Scope:     scope.String,
				OwnerID:   ownerID.String,
				State:     state.String,
				CreatedBy: createdBy.String,
				CreatedAt: createdAt.String,
				UpdatedAt: updatedAt.String,
				Items:     items,
			}},
		})
	}
	if err := cbRows.Close(); err != nil {
		return err
	}
	if err := cbRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "credential_bundle", docs); err != nil {
		return err
	}

	docs = nil
	mcRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, credential_id, ssh_port, username, updated_by, updated_at FROM inventory_machine_credentials ORDER BY asset_id`)
	if err != nil {
		return err
	}
	for mcRows.Next() {
		var assetID, credID, user, upBy, upAt sql.NullString
		var port sql.NullInt64
		if err := mcRows.Scan(&assetID, &credID, &port, &user, &upBy, &upAt); err != nil {
			mcRows.Close()
			return err
		}
		docs = append(docs, mongoMachineCredentialDoc{
			ID:        "inventory_machine_credential:" + assetID.String,
			Kind:      "inventory_machine_credential",
			UpdatedAt: upAt.String,
			Binding: mongoMachineCredentialRecord{
				AssetID:      assetID.String,
				CredentialID: credID.String,
				SSHPort:      int(port.Int64),
				Username:     user.String,
				UpdatedBy:    upBy.String,
				UpdatedAt:    upAt.String,
			},
		})
	}
	if err := mcRows.Close(); err != nil {
		return err
	}
	if err := mcRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "inventory_machine_credential", docs); err != nil {
		return err
	}

	docs = nil
	laRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, username, credential_id, version_id FROM inventory_machine_login_accounts ORDER BY asset_id, username`)
	if err != nil {
		return err
	}
	nowText := formatTime(time.Now().UTC())
	for laRows.Next() {
		var assetID, user, credID, verID sql.NullString
		if err := laRows.Scan(&assetID, &user, &credID, &verID); err != nil {
			laRows.Close()
			return err
		}
		docs = append(docs, mongoMachineLoginAccountDoc{
			ID:        "inventory_machine_login_account:" + assetID.String + ":" + user.String,
			Kind:      "inventory_machine_login_account",
			UpdatedAt: nowText,
			Account: mongoMachineLoginAccountRecord{
				AssetID:      assetID.String,
				Username:     user.String,
				CredentialID: credID.String,
				VersionID:    verID.String,
			},
		})
	}
	if err := laRows.Close(); err != nil {
		return err
	}
	if err := laRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("credentials", "inventory_machine_login_account", docs); err != nil {
		return err
	}

	docs = nil
	lkRows, err := m.tx.QueryContext(m.ctx, `SELECT key_mac FROM inventory_machine_login_key ORDER BY singleton LIMIT 1`)
	if err != nil {
		return err
	}
	for lkRows.Next() {
		var mac sql.NullString
		if err := lkRows.Scan(&mac); err != nil {
			lkRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "_id", Value: "inventory_machine_login_key:singleton"},
			{Key: "kind", Value: "inventory_machine_login_key"},
			{Key: "key_mac", Value: mac.String},
		})
	}
	if err := lkRows.Close(); err != nil {
		return err
	}
	if err := lkRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("credentials", "inventory_machine_login_key", docs)
}

func hydrateMongoRunsCollection(m *mongoRuntimeMigrator) error {
	schedMachines := map[string][]string{}
	smRows, err := m.tx.QueryContext(m.ctx, `SELECT schedule_id, asset_id FROM monitor_schedule_machines ORDER BY schedule_id, asset_id`)
	if err != nil {
		return err
	}
	for smRows.Next() {
		var sid, aid sql.NullString
		if err := smRows.Scan(&sid, &aid); err != nil {
			smRows.Close()
			return err
		}
		schedMachines[sid.String] = append(schedMachines[sid.String], aid.String)
	}
	if err := smRows.Close(); err != nil {
		return err
	}
	if err := smRows.Err(); err != nil {
		return err
	}

	var docs []any
	sRows, err := m.tx.QueryContext(m.ctx, `SELECT id, name, description, enabled, scope_mode, targets_json, tags_json, thresholds_json, interval_seconds, next_run_at_ms, last_run_at_ms, last_run_id, last_status, created_by, created_at, updated_at, skills_json, prompt, command, inputs_json FROM monitor_schedules ORDER BY id`)
	if err != nil {
		return err
	}
	for sRows.Next() {
		var id, name, desc, scopeMode, targetsJ, tagsJ, threshJ, lastRunID, lastStatus, createdBy, createdAt, updatedAt, skillsJ, prompt, cmd, inputsJ sql.NullString
		var enabled, interval, nextMs, lastMs sql.NullInt64
		if err := sRows.Scan(&id, &name, &desc, &enabled, &scopeMode, &targetsJ, &tagsJ, &threshJ, &interval, &nextMs, &lastMs, &lastRunID, &lastStatus, &createdBy, &createdAt, &updatedAt, &skillsJ, &prompt, &cmd, &inputsJ); err != nil {
			sRows.Close()
			return err
		}
		var thresh api.MonitorInspectThresholds
		_ = json.Unmarshal([]byte(threshJ.String), &thresh)
		rec := monitorScheduleRecord{
			ID:              id.String,
			Name:            name.String,
			Description:     desc.String,
			Enabled:         enabled.Int64 != 0,
			ScopeMode:       scopeMode.String,
			Targets:         migJSONSlice[monitorTargetRef](targetsJ.String),
			Tags:            migJSONSlice[string](tagsJ.String),
			MachineIDs:      schedMachines[id.String],
			Skills:          migJSONSlice[string](skillsJ.String),
			Prompt:          prompt.String,
			Command:         cmd.String,
			Inputs:          migJSONMap(inputsJ.String),
			Thresholds:      thresh,
			IntervalSeconds: int(interval.Int64),
			NextRunAtMs:     nextMs.Int64,
			LastRunAtMs:     lastMs.Int64,
			LastRunID:       lastRunID.String,
			LastStatus:      lastStatus.String,
			CreatedBy:       createdBy.String,
			CreatedAt:       createdAt.String,
			UpdatedAt:       updatedAt.String,
		}
		docs = append(docs, buildMongoMonitorScheduleDoc(rec))
	}
	if err := sRows.Close(); err != nil {
		return err
	}
	if err := sRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("runs", "monitor_schedule", docs); err != nil {
		return err
	}

	docs = nil
	now := time.Now().UTC()
	rRows, err := m.tx.QueryContext(m.ctx, `SELECT id, schedule_id, schedule_name, trigger_kind, triggered_by, status, total_targets, total_assets, passed_checks, warning_checks, failed_checks, skipped_checks, offline_targets, metrics_written, started_at_ms, finished_at_ms, duration_ms, summary, prompt, command, skills_json FROM monitor_runs ORDER BY id`)
	if err != nil {
		return err
	}
	for rRows.Next() {
		var id, sID, sName, trigKind, trigBy, status, summary, prompt, cmd, skillsJ sql.NullString
		var totT, totA, passC, warnC, failC, skipC, offT, metW, stMs, finMs, durMs sql.NullInt64
		if err := rRows.Scan(&id, &sID, &sName, &trigKind, &trigBy, &status, &totT, &totA, &passC, &warnC, &failC, &skipC, &offT, &metW, &stMs, &finMs, &durMs, &summary, &prompt, &cmd, &skillsJ); err != nil {
			rRows.Close()
			return err
		}
		docs = append(docs, buildMongoMonitorRunDoc(monitorRunRecord{
			ID:             id.String,
			ScheduleID:     sID.String,
			ScheduleName:   sName.String,
			TriggerKind:    trigKind.String,
			TriggeredBy:    trigBy.String,
			Status:         status.String,
			Skills:         migJSONSlice[string](skillsJ.String),
			Prompt:         prompt.String,
			Command:        cmd.String,
			TotalTargets:   int(totT.Int64),
			TotalAssets:    int(totA.Int64),
			PassedChecks:   int(passC.Int64),
			WarningChecks:  int(warnC.Int64),
			FailedChecks:   int(failC.Int64),
			SkippedChecks:  int(skipC.Int64),
			OfflineTargets: int(offT.Int64),
			MetricsWritten: int(metW.Int64),
			StartedAtMs:    stMs.Int64,
			FinishedAtMs:   finMs.Int64,
			DurationMs:     durMs.Int64,
			Summary:        summary.String,
		}, now))
	}
	if err := rRows.Close(); err != nil {
		return err
	}
	if err := rRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("runs", "monitor_run", docs); err != nil {
		return err
	}

	docs = nil
	riRows, err := m.tx.QueryContext(m.ctx, `SELECT id, run_id, cluster, instance, asset_id, asset_name, asset_kind, strategy, collector_method, status, reason, started_at_ms, finished_at_ms, duration_ms, metrics_json, checks_json, evidence_json, artifact_format, artifact_markdown, artifact_json, raw_output FROM monitor_run_items ORDER BY id`)
	if err != nil {
		return err
	}
	for riRows.Next() {
		var id, stMs, finMs, durMs sql.NullInt64
		var runID, cluster, inst, assetID, assetName, assetKind, strat, colMethod, status, reason, metJ, chkJ, evJ, artFmt, artMD, artJ, rawOut sql.NullString
		if err := riRows.Scan(&id, &runID, &cluster, &inst, &assetID, &assetName, &assetKind, &strat, &colMethod, &status, &reason, &stMs, &finMs, &durMs, &metJ, &chkJ, &evJ, &artFmt, &artMD, &artJ, &rawOut); err != nil {
			riRows.Close()
			return err
		}
		var met api.MonitorInspectMetrics
		_ = json.Unmarshal([]byte(metJ.String), &met)
		rec := monitorRunItemRecord{
			Cluster:          cluster.String,
			Instance:         inst.String,
			AssetID:          assetID.String,
			AssetName:        assetName.String,
			AssetKind:        assetKind.String,
			Strategy:         strat.String,
			CollectorMethod:  colMethod.String,
			Status:           status.String,
			Reason:           reason.String,
			StartedAtMs:      stMs.Int64,
			FinishedAtMs:     finMs.Int64,
			DurationMs:       durMs.Int64,
			Metrics:          met,
			Checks:           migJSONSlice[api.MonitorInspectCheck](chkJ.String),
			ArtifactFormat:   artFmt.String,
			ArtifactMarkdown: artMD.String,
			RawOutput:        rawOut.String,
		}
		if len(artJ.String) > 0 {
			rec.ArtifactJSON = json.RawMessage(artJ.String)
		}
		docs = append(docs, buildMongoMonitorRunItemDoc(runID.String, id.Int64, rec, evJ.String, artJ.String, now))
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("runs", "monitor_run_item", docs); err != nil {
				riRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := riRows.Close(); err != nil {
		return err
	}
	if err := riRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("runs", "monitor_run_item", docs); err != nil {
		return err
	}

	docs = nil
	snRows, err := m.tx.QueryContext(m.ctx, `SELECT id, cluster, instance, asset_id, asset_name, asset_kind, strategy, collector_method, collected_at_ms, run_id, status, cpu_cores, cpu_total_cores, cpu_percent, memory_used_bytes, memory_total_bytes, memory_percent, disk_used_bytes, disk_total_bytes, disk_percent, net_bytes_per_sec, disk_iops, disk_latency_ms, gpu_percent, response_time_ms, error_rate, active_connections, requests_per_sec, uptime_seconds, load_1m, os_info, kernel_info, tags_json, details_json FROM monitor_resource_snapshots ORDER BY id`)
	if err != nil {
		return err
	}
	for snRows.Next() {
		var id, colMs sql.NullInt64
		var cluster, inst, assetID, assetName, assetKind, strat, colMethod, runID, status, osInfo, kernelInfo, tagsJ, detailsJ sql.NullString
		var cpuC, cpuTot, cpuP, memU, memT, memP, diskU, diskT, diskP, netBps, diskIOPS, diskLat, gpuP, respMs, errR, actConn, rps, upSec, load1m sql.NullFloat64
		if err := snRows.Scan(&id, &cluster, &inst, &assetID, &assetName, &assetKind, &strat, &colMethod, &colMs, &runID, &status,
			&cpuC, &cpuTot, &cpuP, &memU, &memT, &memP, &diskU, &diskT, &diskP, &netBps, &diskIOPS, &diskLat, &gpuP,
			&respMs, &errR, &actConn, &rps, &upSec, &load1m, &osInfo, &kernelInfo, &tagsJ, &detailsJ); err != nil {
			snRows.Close()
			return err
		}
		m.trackSeq(gatewayMongoMonitorSnapshotSeqDocID, id.Int64)
		snap := monitorResourceSnapshot{
			Cluster:           cluster.String,
			Instance:          inst.String,
			AssetID:           assetID.String,
			AssetName:         assetName.String,
			AssetKind:         assetKind.String,
			Strategy:          strat.String,
			CollectorMethod:   colMethod.String,
			CollectedAtMs:     colMs.Int64,
			RunID:             runID.String,
			Status:            status.String,
			CPUCores:          migFloatPtr(cpuC),
			CPUTotalCores:     migFloatPtr(cpuTot),
			CPUPercent:        migFloatPtr(cpuP),
			MemoryUsedBytes:   migFloatPtr(memU),
			MemoryTotalBytes:  migFloatPtr(memT),
			MemoryPercent:     migFloatPtr(memP),
			DiskUsedBytes:     migFloatPtr(diskU),
			DiskTotalBytes:    migFloatPtr(diskT),
			DiskPercent:       migFloatPtr(diskP),
			NetBytesPerSec:    migFloatPtr(netBps),
			DiskIOPS:          migFloatPtr(diskIOPS),
			DiskLatencyMs:     migFloatPtr(diskLat),
			GPUPercent:        migFloatPtr(gpuP),
			ResponseTimeMs:    migFloatPtr(respMs),
			ErrorRate:         migFloatPtr(errR),
			ActiveConnections: migFloatPtr(actConn),
			RequestsPerSec:    migFloatPtr(rps),
			UptimeSeconds:     migFloatPtr(upSec),
			Load1m:            migFloatPtr(load1m),
			OSInfo:            osInfo.String,
			KernelInfo:        kernelInfo.String,
			Tags:              migJSONSlice[string](tagsJ.String),
			Details:           migJSONMap(detailsJ.String),
		}
		docs = append(docs, buildMongoMonitorSnapshotDoc(runID.String, id.Int64, snap, now))
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("runs", "monitor_resource_snapshot", docs); err != nil {
				snRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := snRows.Close(); err != nil {
		return err
	}
	if err := snRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("runs", "monitor_resource_snapshot", docs)
}

func hydrateMongoObservationsCollection(m *mongoRuntimeMigrator) error {
	now := time.Now().UTC()
	nowText := formatTime(now)
	var docs []any

	imRows, err := m.tx.QueryContext(m.ctx, `SELECT id, collected_at_ms, run_id, cluster, instance, skill_slug, metric_key, metric_label, value, unit, status FROM inspection_metric_points ORDER BY id`)
	if err != nil {
		return err
	}
	for imRows.Next() {
		var id, colMs sql.NullInt64
		var runID, cluster, inst, skill, key, label, unit, status sql.NullString
		var val sql.NullFloat64
		if err := imRows.Scan(&id, &colMs, &runID, &cluster, &inst, &skill, &key, &label, &val, &unit, &status); err != nil {
			imRows.Close()
			return err
		}
		docs = append(docs, buildMongoInspectionMetricDoc(mongoInspectionMetricPointRecord{
			Seq:           id.Int64,
			Skill:         skill.String,
			Key:           key.String,
			Label:         label.String,
			Unit:          unit.String,
			Cluster:       cluster.String,
			Instance:      inst.String,
			CollectedAtMs: colMs.Int64,
			Value:         val.Float64,
			Status:        status.String,
			RunID:         runID.String,
		}, now))
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("observations", "inspection_metric_point", docs); err != nil {
				imRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := imRows.Close(); err != nil {
		return err
	}
	if err := imRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "inspection_metric_point", docs); err != nil {
		return err
	}

	docs = nil
	plRows, err := m.tx.QueryContext(m.ctx, `SELECT at_ms, online_agents, busy_agents, active_ops, queued_ops, active_sessions, resource_locks FROM platform_load_samples ORDER BY at_ms`)
	if err != nil {
		return err
	}
	for plRows.Next() {
		var atMs, on, busy, actOps, qOps, actSes, rLocks sql.NullInt64
		if err := plRows.Scan(&atMs, &on, &busy, &actOps, &qOps, &actSes, &rLocks); err != nil {
			plRows.Close()
			return err
		}
		obsText := formatTime(time.UnixMilli(atMs.Int64).UTC())
		docs = append(docs, bson.D{
			{Key: "kind", Value: "platform_load_sample"},
			{Key: "status", Value: "recorded"},
			{Key: "observed_at", Value: obsText},
			{Key: "updated_at", Value: nowText},
			{Key: "sample", Value: mongoPlatformLoadSampleRecord{
				AtMs:           atMs.Int64,
				OnlineAgents:   int(on.Int64),
				BusyAgents:     int(busy.Int64),
				ActiveOps:      int(actOps.Int64),
				QueuedOps:      int(qOps.Int64),
				ActiveSessions: int(actSes.Int64),
				ResourceLocks:  int(rLocks.Int64),
			}},
		})
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("observations", "platform_load_sample", docs); err != nil {
				plRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := plRows.Close(); err != nil {
		return err
	}
	if err := plRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "platform_load_sample", docs); err != nil {
		return err
	}

	docs = nil
	amsRows, err := m.tx.QueryContext(m.ctx, `SELECT id, cluster, instance, namespace, type, asset_id, origin, metric, device_id FROM asset_monitor_series ORDER BY id`)
	if err != nil {
		return err
	}
	for amsRows.Next() {
		var id sql.NullInt64
		var cluster, inst, ns, tp, aid, origin, metric, devID sql.NullString
		if err := amsRows.Scan(&id, &cluster, &inst, &ns, &tp, &aid, &origin, &metric, &devID); err != nil {
			amsRows.Close()
			return err
		}
		m.trackSeq(gatewayMongoAssetMonitorSeriesSeqDocID, id.Int64)
		docs = append(docs, mongoAssetMonitorSeriesDoc{
			Kind:      "asset_monitor_series",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Series: mongoAssetMonitorSeriesRecord{
				ID:        id.Int64,
				Cluster:   cluster.String,
				Instance:  inst.String,
				Type:      tp.String,
				AssetID:   aid.String,
				Namespace: ns.String,
				Origin:    origin.String,
				Metric:    metric.String,
				DeviceID:  devID.String,
			},
		})
	}
	if err := amsRows.Close(); err != nil {
		return err
	}
	if err := amsRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "asset_monitor_series", docs); err != nil {
		return err
	}

	docs = nil
	amSmpRows, err := m.tx.QueryContext(m.ctx, `SELECT series_id, at_ms, status, value FROM asset_monitor_samples ORDER BY series_id, at_ms`)
	if err != nil {
		return err
	}
	for amSmpRows.Next() {
		var sid, atMs sql.NullInt64
		var status sql.NullString
		var val sql.NullFloat64
		if err := amSmpRows.Scan(&sid, &atMs, &status, &val); err != nil {
			amSmpRows.Close()
			return err
		}
		docs = append(docs, mongoAssetMonitorSampleDoc{
			Kind:      "asset_monitor_sample",
			UpdatedAt: nowText,
			Sample: mongoAssetMonitorSampleRecord{
				SeriesID: sid.Int64,
				AtMs:     atMs.Int64,
				Status:   status.String,
				Value:    migFloatPtr(val),
			},
		})
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("observations", "asset_monitor_sample", docs); err != nil {
				amSmpRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := amSmpRows.Close(); err != nil {
		return err
	}
	if err := amSmpRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "asset_monitor_sample", docs); err != nil {
		return err
	}

	docs = nil
	amrRows, err := m.tx.QueryContext(m.ctx, `SELECT series_id, threshold, duration_seconds, effective_ms, first_above_ms FROM asset_monitor_rules ORDER BY series_id`)
	if err != nil {
		return err
	}
	for amrRows.Next() {
		var sid, dur, effMs, firstAbove sql.NullInt64
		var thresh sql.NullFloat64
		if err := amrRows.Scan(&sid, &thresh, &dur, &effMs, &firstAbove); err != nil {
			amrRows.Close()
			return err
		}
		docs = append(docs, mongoAssetMonitorRuleDoc{
			Kind:      "asset_monitor_rule",
			UpdatedAt: nowText,
			Rule: mongoAssetMonitorRuleRecord{
				SeriesID:        sid.Int64,
				Threshold:       thresh.Float64,
				DurationSeconds: dur.Int64,
				EffectiveMs:     effMs.Int64,
				FirstAboveMs:    migInt64Ptr(firstAbove),
			},
		})
	}
	if err := amrRows.Close(); err != nil {
		return err
	}
	if err := amrRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "asset_monitor_rule", docs); err != nil {
		return err
	}

	docs = nil
	amaRows, err := m.tx.QueryContext(m.ctx, `SELECT series_id, opened_ms, threshold, duration_seconds, ended_ms, state FROM asset_monitor_alerts ORDER BY series_id, opened_ms`)
	if err != nil {
		return err
	}
	for amaRows.Next() {
		var sid, openMs, dur, endMs sql.NullInt64
		var thresh sql.NullFloat64
		var state sql.NullString
		if err := amaRows.Scan(&sid, &openMs, &thresh, &dur, &endMs, &state); err != nil {
			amaRows.Close()
			return err
		}
		docs = append(docs, mongoAssetMonitorAlertDoc{
			Kind:      "asset_monitor_alert",
			Status:    state.String,
			UpdatedAt: nowText,
			Alert: mongoAssetMonitorAlertRecord{
				SeriesID:        sid.Int64,
				OpenedMs:        openMs.Int64,
				EndedMs:         migInt64Ptr(endMs),
				State:           state.String,
				Threshold:       thresh.Float64,
				DurationSeconds: dur.Int64,
			},
		})
	}
	if err := amaRows.Close(); err != nil {
		return err
	}
	if err := amaRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("observations", "asset_monitor_alert", docs); err != nil {
		return err
	}

	docs = nil
	aoRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, kind, `+"`key`"+`, details, first_seen, last_seen, generation, misses FROM agent_observations ORDER BY cluster, instance, kind, `+"`key`")
	if err != nil {
		return err
	}
	for aoRows.Next() {
		var cluster, inst, kind, key, details, firstSeen, lastSeen sql.NullString
		var gen, misses sql.NullInt64
		if err := aoRows.Scan(&cluster, &inst, &kind, &key, &details, &firstSeen, &lastSeen, &gen, &misses); err != nil {
			aoRows.Close()
			return err
		}
		docs = append(docs, mongoAgentObservationDoc{
			ID:        "agent_observation:" + cluster.String + "/" + inst.String + ":" + kind.String + ":" + key.String,
			Kind:      "agent_observation",
			UpdatedAt: lastSeen.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Obs: mongoAgentObservationRecord{
				Kind:        kind.String,
				Key:         key.String,
				DetailsJSON: details.String,
				FirstSeen:   firstSeen.String,
				LastSeen:    lastSeen.String,
				Generation:  uint64(max(0, gen.Int64)),
				Misses:      int(misses.Int64),
			},
		})
	}
	if err := aoRows.Close(); err != nil {
		return err
	}
	if err := aoRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("observations", "agent_observation", docs)
}

func hydrateMongoAssetsCollection(m *mongoRuntimeMigrator) error {
	nowText := formatTime(time.Now().UTC())

	tagsByAsset := map[string][]string{}
	tRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, tag FROM inventory_machine_tags ORDER BY asset_id, tag`)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var aid, tag sql.NullString
		if err := tRows.Scan(&aid, &tag); err != nil {
			tRows.Close()
			return err
		}
		tagsByAsset[aid.String] = append(tagsByAsset[aid.String], tag.String)
	}
	if err := tRows.Close(); err != nil {
		return err
	}
	if err := tRows.Err(); err != nil {
		return err
	}

	var docs []any
	mRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, name, kind, address, cpu_count, memory_gib, disk_gib, host_asset_id, cluster, instance, revision, active, created_at FROM inventory_machines ORDER BY asset_id`)
	if err != nil {
		return err
	}
	for mRows.Next() {
		var aid, name, kind, addr, hostID, cluster, inst, createdAt sql.NullString
		var cpuCnt, rev, active sql.NullInt64
		var memGiB, diskGiB sql.NullFloat64
		if err := mRows.Scan(&aid, &name, &kind, &addr, &cpuCnt, &memGiB, &diskGiB, &hostID, &cluster, &inst, &rev, &active, &createdAt); err != nil {
			mRows.Close()
			return err
		}
		tags := tagsByAsset[aid.String]
		if tags == nil {
			tags = []string{}
		}
		docs = append(docs, mongoInventoryMachineDoc{
			ID:        "inventory_machine:" + aid.String,
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: createdAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Machine: mongoMachineAssetRecord{
				AssetID:     aid.String,
				Name:        name.String,
				Kind:        kind.String,
				Address:     addr.String,
				CPUCount:    migInt64Ptr(cpuCnt),
				MemoryGiB:   migFloatPtr(memGiB),
				DiskGiB:     migFloatPtr(diskGiB),
				HostAssetID: hostID.String,
				Cluster:     cluster.String,
				Instance:    inst.String,
				CreatedAt:   createdAt.String,
				Revision:    rev.Int64,
				Active:      active.Int64 != 0,
				Tags:        tags,
			},
		})
	}
	if err := mRows.Close(); err != nil {
		return err
	}
	if err := mRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_machine", docs); err != nil {
		return err
	}

	docs = nil
	iaRows, err := m.tx.QueryContext(m.ctx, `SELECT attempt_id, batch_id, receipt FROM inventory_import_attempts ORDER BY attempt_id`)
	if err != nil {
		return err
	}
	for iaRows.Next() {
		var attID sql.NullInt64
		var batchID, receipt sql.NullString
		if err := iaRows.Scan(&attID, &batchID, &receipt); err != nil {
			iaRows.Close()
			return err
		}
		docs = append(docs, mongoInventoryImportAttemptDoc{
			ID:        fmt.Sprintf("inventory_import_attempt:%s:%d", batchID.String, attID.Int64),
			Kind:      "inventory_import_attempt",
			UpdatedAt: nowText,
			Attempt: mongoInventoryImportAttemptRecord{
				BatchID:   batchID.String,
				AttemptID: attID.Int64,
				Receipt:   receipt.String,
			},
		})
	}
	if err := iaRows.Close(); err != nil {
		return err
	}
	if err := iaRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_import_attempt", docs); err != nil {
		return err
	}

	docs = nil
	irRows, err := m.tx.QueryContext(m.ctx, `SELECT id, identity_key, cluster, instance, registry, name, endpoint_url, provider, harbor_version, credential_name, tls_insecure, auto_discovered, enabled, scan_status, last_scanned_at, last_scan_run_id, last_scan_error, project_count, repository_count, tag_count, created_by, created_at, updated_at, revision FROM inventory_image_registries ORDER BY id`)
	if err != nil {
		return err
	}
	for irRows.Next() {
		var id, idKey, cluster, inst, reg, name, epURL, prov, hv, credName, scanSt, lastScanAt, lastScanRun, lastScanErr, crBy, crAt, upAt sql.NullString
		var tlsIns, autoDisc, enabled, projC, repoC, tagC, rev sql.NullInt64
		if err := irRows.Scan(&id, &idKey, &cluster, &inst, &reg, &name, &epURL, &prov, &hv, &credName, &tlsIns, &autoDisc, &enabled, &scanSt, &lastScanAt, &lastScanRun, &lastScanErr, &projC, &repoC, &tagC, &crBy, &crAt, &upAt, &rev); err != nil {
			irRows.Close()
			return err
		}
		docs = append(docs, buildMongoImageRegistryDoc(mongoImageRegistryRecord{
			ID:              id.String,
			IdentityKey:     idKey.String,
			Cluster:         cluster.String,
			Instance:        inst.String,
			Registry:        reg.String,
			Name:            name.String,
			EndpointURL:     epURL.String,
			Provider:        prov.String,
			HarborVersion:   hv.String,
			CredentialName:  credName.String,
			TLSInsecure:     tlsIns.Int64 != 0,
			AutoDiscovered:  autoDisc.Int64 != 0,
			Enabled:         enabled.Int64 != 0,
			ScanStatus:      scanSt.String,
			LastScannedAt:   lastScanAt.String,
			LastScanRunID:   lastScanRun.String,
			LastScanError:   lastScanErr.String,
			ProjectCount:    int(projC.Int64),
			RepositoryCount: int(repoC.Int64),
			TagCount:        int(tagC.Int64),
			CreatedBy:       crBy.String,
			CreatedAt:       crAt.String,
			UpdatedAt:       upAt.String,
			Revision:        rev.Int64,
		}))
	}
	if err := irRows.Close(); err != nil {
		return err
	}
	if err := irRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_image_registry", docs); err != nil {
		return err
	}

	docs = nil
	repRows, err := m.tx.QueryContext(m.ctx, `SELECT id, identity_key, cluster, instance, registry_id, registry, project, repository, image_name, project_public, source_kind, latest_tag, latest_digest, latest_pushed_at, tag_count, artifact_count, pull_count, total_size_bytes, running_count, vuln_critical, vuln_high, vuln_medium, vuln_low, vuln_status, tags_json, workloads_json, first_seen_at, last_seen_at, last_scan_run_id, stale, updated_at FROM inventory_image_repositories ORDER BY id`)
	if err != nil {
		return err
	}
	for repRows.Next() {
		var id, idKey, cluster, inst, regID, reg, proj, repo, imgName, srcKind, lTag, lDig, lPush, vStatus, tagsJ, workJ, firstS, lastS, lastRun, upAt sql.NullString
		var projPub, tagC, artC, pullC, totSz, runC, vc, vh, vm, vl, stale sql.NullInt64
		if err := repRows.Scan(&id, &idKey, &cluster, &inst, &regID, &reg, &proj, &repo, &imgName, &projPub, &srcKind, &lTag, &lDig, &lPush, &tagC, &artC, &pullC, &totSz, &runC, &vc, &vh, &vm, &vl, &vStatus, &tagsJ, &workJ, &firstS, &lastS, &lastRun, &stale, &upAt); err != nil {
			repRows.Close()
			return err
		}
		docs = append(docs, buildMongoImageRepositoryDoc(mongoImageRepositoryRecord{
			ID:             id.String,
			IdentityKey:    idKey.String,
			Cluster:        cluster.String,
			Instance:       inst.String,
			RegistryID:     regID.String,
			Registry:       reg.String,
			Project:        proj.String,
			Repository:     repo.String,
			ImageName:      imgName.String,
			ProjectPublic:  projPub.Int64 != 0,
			SourceKind:     srcKind.String,
			LatestTag:      lTag.String,
			LatestDigest:   lDig.String,
			LatestPushedAt: lPush.String,
			TagCount:       int(tagC.Int64),
			ArtifactCount:  int(artC.Int64),
			PullCount:      int(pullC.Int64),
			TotalSizeBytes: totSz.Int64,
			RunningCount:   int(runC.Int64),
			VulnCritical:   int(vc.Int64),
			VulnHigh:       int(vh.Int64),
			VulnMedium:     int(vm.Int64),
			VulnLow:        int(vl.Int64),
			VulnStatus:     vStatus.String,
			Tags:           migJSONSlice[ImageTagEntry](tagsJ.String),
			Workloads:      migJSONSlice[ImageWorkloadRef](workJ.String),
			FirstSeenAt:    firstS.String,
			LastSeenAt:     lastS.String,
			LastScanRunID:  lastRun.String,
			Stale:          stale.Int64 != 0,
			UpdatedAt:      upAt.String,
		}))
	}
	if err := repRows.Close(); err != nil {
		return err
	}
	if err := repRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_image_repository", docs); err != nil {
		return err
	}

	docs = nil
	rcRows, err := m.tx.QueryContext(m.ctx, `SELECT id, kind, cluster, instance, created_by, name, environment, details, identity_key, revision FROM inventory_resource_catalog ORDER BY id`)
	if err != nil {
		return err
	}
	for rcRows.Next() {
		var id, kind, cluster, inst, crBy, name, env, details, idKey sql.NullString
		var rev sql.NullInt64
		if err := rcRows.Scan(&id, &kind, &cluster, &inst, &crBy, &name, &env, &details, &idKey, &rev); err != nil {
			rcRows.Close()
			return err
		}
		status := "pending"
		if cluster.String != "" && inst.String != "" {
			status = "bound"
		}
		docs = append(docs, mongoResourceCatalogDoc{
			ID:        "inventory_resource_catalog:" + id.String,
			Kind:      "inventory_resource_catalog",
			Status:    status,
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Catalog: mongoResourceCatalogRecord{
				ID:          id.String,
				Kind:        kind.String,
				Cluster:     cluster.String,
				Instance:    inst.String,
				CreatedBy:   crBy.String,
				Name:        name.String,
				Environment: env.String,
				DetailsJSON: details.String,
				IdentityKey: idKey.String,
				Revision:    rev.Int64,
			},
		})
	}
	if err := rcRows.Close(); err != nil {
		return err
	}
	if err := rcRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_resource_catalog", docs); err != nil {
		return err
	}

	docs = nil
	agAssetRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, kind, asset_id FROM inventory_agent_assets ORDER BY cluster, instance, kind, asset_id`)
	if err != nil {
		return err
	}
	for agAssetRows.Next() {
		var cluster, inst, kind, aid sql.NullString
		if err := agAssetRows.Scan(&cluster, &inst, &kind, &aid); err != nil {
			agAssetRows.Close()
			return err
		}
		docs = append(docs, mongoInventoryAgentAssetDoc{
			ID:        "inventory_agent_asset:" + cluster.String + "/" + inst.String + ":" + kind.String + ":" + aid.String,
			Kind:      "inventory_agent_asset",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Asset: mongoInventoryAssetLinkRecord{
				Cluster:  cluster.String,
				Instance: inst.String,
				Kind:     kind.String,
				AssetID:  aid.String,
			},
		})
	}
	if err := agAssetRows.Close(); err != nil {
		return err
	}
	if err := agAssetRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_agent_asset", docs); err != nil {
		return err
	}

	docs = nil
	arsRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, mode, kubernetes_available, supported, manifest_revision, manifest_hash, generated_at, connection_at, observation_hash, last_observed_at, applied_revision FROM agent_resource_state ORDER BY cluster, instance`)
	if err != nil {
		return err
	}
	for arsRows.Next() {
		var cluster, inst, mode, mHash, genAt, connAt, obsHash, lastObsAt sql.NullString
		var kAvail sql.NullBool
		var supp, mRev, appRev sql.NullInt64
		if err := arsRows.Scan(&cluster, &inst, &mode, &kAvail, &supp, &mRev, &mHash, &genAt, &connAt, &obsHash, &lastObsAt, &appRev); err != nil {
			arsRows.Close()
			return err
		}
		var kPtr *bool
		if kAvail.Valid {
			v := kAvail.Bool
			kPtr = &v
		}
		updatedAt := lastObsAt.String
		if updatedAt == "" {
			updatedAt = genAt.String
		}
		if updatedAt == "" {
			updatedAt = connAt.String
		}
		docs = append(docs, mongoAgentResourceStateDoc{
			ID:        "agent_resource_state:" + cluster.String + "/" + inst.String,
			Kind:      "agent_resource_state",
			Status:    "connected",
			UpdatedAt: updatedAt,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			State: mongoAgentResourceStateRecord{
				Mode:                mode.String,
				KubernetesAvailable: kPtr,
				Supported:           supp.Int64 != 0,
				ManifestRevision:    uint64(max(0, mRev.Int64)),
				ManifestHash:        mHash.String,
				GeneratedAt:         genAt.String,
				ConnectionAt:        connAt.String,
				ObservationHash:     obsHash.String,
				LastObservedAt:      lastObsAt.String,
				AppliedRevision:     uint64(max(0, appRev.Int64)),
			},
		})
	}
	if err := arsRows.Close(); err != nil {
		return err
	}
	if err := arsRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "agent_resource_state", docs); err != nil {
		return err
	}

	docs = nil
	cpRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, name, environment, contact, created_by, revision FROM inventory_cluster_profiles ORDER BY asset_id`)
	if err != nil {
		return err
	}
	for cpRows.Next() {
		var aid, name, env, contact, crBy sql.NullString
		var rev sql.NullInt64
		if err := cpRows.Scan(&aid, &name, &env, &contact, &crBy, &rev); err != nil {
			cpRows.Close()
			return err
		}
		docs = append(docs, mongoClusterProfileDoc{
			ID:        "inventory_cluster_profile:" + aid.String,
			Kind:      "inventory_cluster_profile",
			Status:    "active",
			UpdatedAt: nowText,
			Profile: mongoClusterProfileRecord{
				AssetID:     aid.String,
				Name:        name.String,
				Environment: env.String,
				Contact:     contact.String,
				CreatedBy:   crBy.String,
				Revision:    rev.Int64,
			},
		})
	}
	if err := cpRows.Close(); err != nil {
		return err
	}
	if err := cpRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_cluster_profile", docs); err != nil {
		return err
	}

	docs = nil
	csRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, asset_id, name, kube_system_uid, verified_at, verified_by, scope FROM cluster_inventory_sources ORDER BY cluster, instance`)
	if err != nil {
		return err
	}
	for csRows.Next() {
		var cluster, inst, aid, name, uid, vAt, vBy, scope sql.NullString
		if err := csRows.Scan(&cluster, &inst, &aid, &name, &uid, &vAt, &vBy, &scope); err != nil {
			csRows.Close()
			return err
		}
		docs = append(docs, mongoClusterSourceDoc{
			ID:        "cluster_inventory_source:" + cluster.String + "/" + inst.String,
			Kind:      "cluster_inventory_source",
			Status:    "verified",
			UpdatedAt: vAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Source: mongoClusterInventorySourceRecord{
				Cluster:       cluster.String,
				Instance:      inst.String,
				AssetID:       aid.String,
				Name:          name.String,
				KubeSystemUID: uid.String,
				VerifiedAt:    vAt.String,
				VerifiedBy:    vBy.String,
				Scope:         scope.String,
			},
		})
	}
	if err := csRows.Close(); err != nil {
		return err
	}
	if err := csRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "cluster_inventory_source", docs); err != nil {
		return err
	}

	docs = nil
	cnRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, name, uid, namespace_observed_at, pods_listed_at, verified_at, verified_by, scope FROM cluster_inventory_namespaces ORDER BY cluster, instance, name`)
	if err != nil {
		return err
	}
	for cnRows.Next() {
		var cluster, inst, name, uid, nsObs, podL, vAt, vBy, scope sql.NullString
		if err := cnRows.Scan(&cluster, &inst, &name, &uid, &nsObs, &podL, &vAt, &vBy, &scope); err != nil {
			cnRows.Close()
			return err
		}
		docs = append(docs, mongoClusterNamespaceDoc{
			ID:        "cluster_inventory_namespace:" + cluster.String + "/" + inst.String + ":" + name.String,
			Kind:      "cluster_inventory_namespace",
			Status:    "verified",
			UpdatedAt: vAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Namespace: mongoClusterInventoryNamespaceRecord{
				Cluster:             cluster.String,
				Instance:            inst.String,
				Name:                name.String,
				UID:                 uid.String,
				NamespaceObservedAt: nsObs.String,
				PodsListedAt:        podL.String,
				VerifiedAt:          vAt.String,
				VerifiedBy:          vBy.String,
				Scope:               scope.String,
			},
		})
	}
	if err := cnRows.Close(); err != nil {
		return err
	}
	if err := cnRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "cluster_inventory_namespace", docs); err != nil {
		return err
	}

	docs = nil
	nlRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, node_name, machine_id FROM inventory_node_links ORDER BY cluster, instance, node_name`)
	if err != nil {
		return err
	}
	for nlRows.Next() {
		var cluster, inst, nodeName, machineID sql.NullString
		if err := nlRows.Scan(&cluster, &inst, &nodeName, &machineID); err != nil {
			nlRows.Close()
			return err
		}
		docs = append(docs, mongoNodeLinkDoc{
			ID:        "inventory_node_link:" + cluster.String + "/" + inst.String + ":" + nodeName.String,
			Kind:      "inventory_node_link",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Link: mongoNodeLinkRecord{
				Cluster:   cluster.String,
				Instance:  inst.String,
				NodeName:  nodeName.String,
				MachineID: machineID.String,
			},
		})
	}
	if err := nlRows.Close(); err != nil {
		return err
	}
	if err := nlRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_node_link", docs); err != nil {
		return err
	}

	docs = nil
	bsRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, name, owner, active, revision, COALESCE(NULLIF(websites_json,''),'[]') FROM inventory_business_systems ORDER BY asset_id`)
	if err != nil {
		return err
	}
	for bsRows.Next() {
		var aid, name, owner, websitesJSON sql.NullString
		var active, rev sql.NullInt64
		if err := bsRows.Scan(&aid, &name, &owner, &active, &rev, &websitesJSON); err != nil {
			bsRows.Close()
			return err
		}
		docs = append(docs, mongoBusinessSystemDoc{
			ID:        "inventory_business_system:" + aid.String,
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: nowText,
			System: mongoBusinessSystemDetail{
				AssetID:  aid.String,
				Name:     name.String,
				Owner:    owner.String,
				Active:   active.Int64 != 0,
				Revision: rev.Int64,
				Websites: decodeBusinessWebsitesJSON(websitesJSON.String),
			},
		})
	}
	if err := bsRows.Close(); err != nil {
		return err
	}
	if err := bsRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_business_system", docs); err != nil {
		return err
	}

	docs = nil
	bdRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, cluster, instance, namespace, application, database_name, verified_at, verified_by FROM inventory_business_deployments ORDER BY asset_id, cluster, instance, namespace, application, database_name`)
	if err != nil {
		return err
	}
	for bdRows.Next() {
		var aid, cluster, inst, ns, app, dbName, vAt, vBy sql.NullString
		if err := bdRows.Scan(&aid, &cluster, &inst, &ns, &app, &dbName, &vAt, &vBy); err != nil {
			bdRows.Close()
			return err
		}
		docs = append(docs, mongoBusinessDeploymentDoc{
			ID:        "inventory_business_deployment:" + aid.String + ":" + cluster.String + "/" + inst.String + ":" + ns.String + ":" + app.String + ":" + dbName.String,
			Kind:      "inventory_business_deployment",
			Status:    "verified",
			UpdatedAt: vAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Deployment: mongoBusinessDeploymentDetail{
				AssetID:      aid.String,
				Cluster:      cluster.String,
				Instance:     inst.String,
				Namespace:    ns.String,
				Application:  app.String,
				DatabaseName: dbName.String,
				VerifiedAt:   vAt.String,
				VerifiedBy:   vBy.String,
			},
		})
	}
	if err := bdRows.Close(); err != nil {
		return err
	}
	if err := bdRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "inventory_business_deployment", docs); err != nil {
		return err
	}

	docs = nil
	crRegRows, err := m.tx.QueryContext(m.ctx, `SELECT scope, revision, document_ref, entries, updated_by, updated_at FROM asset_coverage_registers ORDER BY scope`)
	if err != nil {
		return err
	}
	for crRegRows.Next() {
		var scope, docRef, entries, upBy, upAt sql.NullString
		var rev sql.NullInt64
		if err := crRegRows.Scan(&scope, &rev, &docRef, &entries, &upBy, &upAt); err != nil {
			crRegRows.Close()
			return err
		}
		docs = append(docs, mongoCoverageRegisterDoc{
			ID:        "asset_coverage_register:" + scope.String,
			Kind:      "asset_coverage_register",
			UpdatedAt: upAt.String,
			Register: mongoCoverageRegisterRecord{
				Kind:        "scope",
				ScopeID:     scope.String,
				EntryKey:    "register",
				Scope:       scope.String,
				Revision:    rev.Int64,
				DocumentRef: docRef.String,
				EntriesJSON: entries.String,
				UpdatedBy:   upBy.String,
				UpdatedAt:   upAt.String,
			},
		})
	}
	if err := crRegRows.Close(); err != nil {
		return err
	}
	if err := crRegRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "asset_coverage_register", docs); err != nil {
		return err
	}

	docs = nil
	cbRows, err := m.tx.QueryContext(m.ctx, `SELECT id, frozen_at, frozen_by, snapshot FROM asset_coverage_baselines ORDER BY id`)
	if err != nil {
		return err
	}
	for cbRows.Next() {
		var id, frAt, frBy, snap sql.NullString
		if err := cbRows.Scan(&id, &frAt, &frBy, &snap); err != nil {
			cbRows.Close()
			return err
		}
		docs = append(docs, mongoCoverageBaselineDoc{
			ID:        "asset_coverage_baseline:" + id.String,
			Kind:      "asset_coverage_baseline",
			UpdatedAt: frAt.String,
			Baseline: mongoCoverageBaselineRecord{
				ID:       id.String,
				FrozenAt: frAt.String,
				FrozenBy: frBy.String,
				Snapshot: snap.String,
			},
		})
	}
	if err := cbRows.Close(); err != nil {
		return err
	}
	if err := cbRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "asset_coverage_baseline", docs); err != nil {
		return err
	}

	docs = nil
	ccvRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster_id, id, frozen_at, frozen_by, snapshot, document_ref, register_revision FROM asset_coverage_cluster_versions ORDER BY cluster_id, id`)
	if err != nil {
		return err
	}
	for ccvRows.Next() {
		var cid, id, frAt, frBy, snap, docRef sql.NullString
		var rev sql.NullInt64
		if err := ccvRows.Scan(&cid, &id, &frAt, &frBy, &snap, &docRef, &rev); err != nil {
			ccvRows.Close()
			return err
		}
		docs = append(docs, mongoCoverageClusterVersionDoc{
			ID:        "asset_coverage_cluster_version:" + cid.String + ":" + id.String,
			Kind:      "asset_coverage_cluster_version",
			UpdatedAt: frAt.String,
			Version: mongoCoverageClusterVersionRecord{
				ClusterID:        cid.String,
				ID:               id.String,
				FrozenAt:         frAt.String,
				FrozenBy:         frBy.String,
				Snapshot:         snap.String,
				DocumentRef:      docRef.String,
				RegisterRevision: rev.Int64,
			},
		})
	}
	if err := ccvRows.Close(); err != nil {
		return err
	}
	if err := ccvRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "asset_coverage_cluster_version", docs); err != nil {
		return err
	}

	docs = nil
	arsnapRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, namespace, asset_id, revision, observed_at, objects FROM asset_runtime_snapshots ORDER BY cluster, instance, namespace`)
	if err != nil {
		return err
	}
	for arsnapRows.Next() {
		var cluster, inst, ns, aid, rev, obsAt, objs sql.NullString
		if err := arsnapRows.Scan(&cluster, &inst, &ns, &aid, &rev, &obsAt, &objs); err != nil {
			arsnapRows.Close()
			return err
		}
		docs = append(docs, mongoRuntimeSnapshotDoc{
			ID:        "asset_runtime_snapshot:" + cluster.String + "/" + inst.String + ":" + ns.String,
			Kind:      "asset_runtime_snapshot",
			UpdatedAt: obsAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Snapshot: mongoRuntimeSnapshotRecord{
				Cluster:    cluster.String,
				Instance:   inst.String,
				Namespace:  ns.String,
				AssetID:    aid.String,
				Revision:   rev.String,
				ObservedAt: obsAt.String,
				Objects:    objs.String,
			},
		})
	}
	if err := arsnapRows.Close(); err != nil {
		return err
	}
	if err := arsnapRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "asset_runtime_snapshot", docs); err != nil {
		return err
	}

	docs = nil
	arbRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, namespace, application, workload_uid, verified_at FROM asset_runtime_bindings ORDER BY cluster, instance, namespace, workload_uid`)
	if err != nil {
		return err
	}
	for arbRows.Next() {
		var cluster, inst, ns, app, wid, vAt sql.NullString
		if err := arbRows.Scan(&cluster, &inst, &ns, &app, &wid, &vAt); err != nil {
			arbRows.Close()
			return err
		}
		docs = append(docs, mongoRuntimeBindingDoc{
			ID:        "asset_workload_binding:" + cluster.String + "/" + inst.String + ":" + ns.String + ":" + wid.String,
			Kind:      "asset_workload_binding",
			UpdatedAt: vAt.String,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Binding: mongoRuntimeBindingRecord{
				Cluster:     cluster.String,
				Instance:    inst.String,
				Namespace:   ns.String,
				Application: app.String,
				Workload:    wid.String,
				VerifiedAt:  vAt.String,
			},
		})
	}
	if err := arbRows.Close(); err != nil {
		return err
	}
	if err := arbRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "asset_workload_binding", docs); err != nil {
		return err
	}

	docs = nil
	mdbRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, cluster, instance, host_sha256 FROM machine_diagnostic_bindings ORDER BY asset_id, cluster, instance`)
	if err != nil {
		return err
	}
	for mdbRows.Next() {
		var aid, cluster, inst, hsha sql.NullString
		if err := mdbRows.Scan(&aid, &cluster, &inst, &hsha); err != nil {
			mdbRows.Close()
			return err
		}
		docs = append(docs, mongoMachineDiagnosticBindingDoc{
			ID:        "machine_diagnostic_binding:" + aid.String + ":" + cluster.String + "/" + inst.String,
			Kind:      "machine_diagnostic_binding",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Binding: mongoMachineDiagnosticBindingRecord{
				AssetID:    aid.String,
				Cluster:    cluster.String,
				Instance:   inst.String,
				HostSHA256: hsha.String,
			},
		})
	}
	if err := mdbRows.Close(); err != nil {
		return err
	}
	if err := mdbRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("assets", "machine_diagnostic_binding", docs); err != nil {
		return err
	}

	docs = nil
	mdsRows, err := m.tx.QueryContext(m.ctx, `SELECT asset_id, cluster, instance, host_sha256, at_ms, generation, payload FROM machine_diagnostic_samples ORDER BY asset_id, at_ms`)
	if err != nil {
		return err
	}
	for mdsRows.Next() {
		var aid, cluster, inst, hsha, payload sql.NullString
		var atMs, gen sql.NullInt64
		if err := mdsRows.Scan(&aid, &cluster, &inst, &hsha, &atMs, &gen, &payload); err != nil {
			mdsRows.Close()
			return err
		}
		docs = append(docs, mongoMachineDiagnosticSampleDoc{
			ID:        fmt.Sprintf("machine_diagnostic_sample:%s:%d", aid.String, atMs.Int64),
			Kind:      "machine_diagnostic_sample",
			UpdatedAt: formatTime(time.UnixMilli(atMs.Int64).UTC()),
			Target:    mongoResourceCatalogTarget{Cluster: cluster.String, Instance: inst.String},
			Sample: mongoMachineDiagnosticSampleRecord{
				AssetID:    aid.String,
				Cluster:    cluster.String,
				Instance:   inst.String,
				HostSHA256: hsha.String,
				AtMs:       atMs.Int64,
				Generation: uint64(max(0, gen.Int64)),
				Payload:    payload.String,
			},
		})
	}
	if err := mdsRows.Close(); err != nil {
		return err
	}
	if err := mdsRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("assets", "machine_diagnostic_sample", docs)
}

func hydrateMongoSkillsCollection(m *mongoRuntimeMigrator) error {
	now := time.Now().UTC()
	var docs []any

	psRows, err := m.tx.QueryContext(m.ctx, `SELECT slug, name, description, scope, category, enabled, skill_md, files_json, sha256, owner_id, owner_name, created_at_ms, updated_at_ms, last_run_at_ms, run_count, file_count, ui_manifest_json, ui_manifest_error FROM platform_skills ORDER BY slug`)
	if err != nil {
		return err
	}
	for psRows.Next() {
		var slug, name, desc, scope, cat, md, filesJ, sha, ownerID, ownerName, uiJ, uiErr sql.NullString
		var enabled, crMs, upMs, lastRunMs, runC, fileC sql.NullInt64
		if err := psRows.Scan(&slug, &name, &desc, &scope, &cat, &enabled, &md, &filesJ, &sha, &ownerID, &ownerName, &crMs, &upMs, &lastRunMs, &runC, &fileC, &uiJ, &uiErr); err != nil {
			psRows.Close()
			return err
		}
		docs = append(docs, buildMongoPlatformSkillDoc(platformSkillRecord{
			Slug:            slug.String,
			Name:            name.String,
			Description:     desc.String,
			Scope:           scope.String,
			Category:        cat.String,
			Enabled:         enabled.Int64 != 0,
			SkillMD:         md.String,
			Files:           migJSONSlice[platformSkillFile](filesJ.String),
			FileCount:       int(fileC.Int64),
			SHA256:          sha.String,
			OwnerID:         ownerID.String,
			OwnerName:       ownerName.String,
			CreatedAtMs:     crMs.Int64,
			UpdatedAtMs:     upMs.Int64,
			LastRunAtMs:     lastRunMs.Int64,
			RunCount:        int(runC.Int64),
			UIManifestJSON:  uiJ.String,
			UIManifestError: uiErr.String,
		}, now))
	}
	if err := psRows.Close(); err != nil {
		return err
	}
	if err := psRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_skill", docs); err != nil {
		return err
	}

	docs = nil
	mcpRows, err := m.tx.QueryContext(m.ctx, `SELECT slug, name, description, scope, transport, command, args_json, url, env_json, headers_json, target_modes_json, read_tools_json, apply_tools_json, enabled, auto_start, tool_timeout_secs, last_probe_status, last_probe_error, last_probe_at_ms, last_latency_ms, tools_json, owner_id, owner_name, created_at_ms, updated_at_ms FROM platform_mcp_servers ORDER BY slug`)
	if err != nil {
		return err
	}
	for mcpRows.Next() {
		var slug, name, desc, scope, transp, cmd, argsJ, urlS, envJ, hdrJ, tmJ, rtJ, atJ, lpSt, lpErr, toolsJ, owID, owName sql.NullString
		var en, autoS, tmo, lpAt, lpLat, crMs, upMs sql.NullInt64
		if err := mcpRows.Scan(&slug, &name, &desc, &scope, &transp, &cmd, &argsJ, &urlS, &envJ, &hdrJ, &tmJ, &rtJ, &atJ, &en, &autoS, &tmo, &lpSt, &lpErr, &lpAt, &lpLat, &toolsJ, &owID, &owName, &crMs, &upMs); err != nil {
			mcpRows.Close()
			return err
		}
		docs = append(docs, buildMongoMCPServerDoc(platformMCPServerRecord{
			Slug:            slug.String,
			Name:            name.String,
			Description:     desc.String,
			Scope:           scope.String,
			Transport:       transp.String,
			Command:         cmd.String,
			Args:            migJSONSlice[string](argsJ.String),
			URL:             urlS.String,
			TargetModes:     migJSONSlice[string](tmJ.String),
			ReadTools:       migJSONSlice[string](rtJ.String),
			ApplyTools:      migJSONSlice[string](atJ.String),
			Enabled:         en.Int64 != 0,
			AutoStart:       autoS.Int64 != 0,
			ToolTimeoutSecs: int(tmo.Int64),
			LastProbeStatus: lpSt.String,
			LastProbeError:  lpErr.String,
			LastProbeAtMs:   lpAt.Int64,
			LastLatencyMs:   lpLat.Int64,
			Tools:           migJSONSlice[mcpToolMeta](toolsJ.String),
			OwnerID:         owID.String,
			OwnerName:       owName.String,
			CreatedAtMs:     crMs.Int64,
			UpdatedAtMs:     upMs.Int64,
		}, envJ.String, hdrJ.String, now))
	}
	if err := mcpRows.Close(); err != nil {
		return err
	}
	if err := mcpRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_mcp_server", docs); err != nil {
		return err
	}

	docs = nil
	pcRows, err := m.tx.QueryContext(m.ctx, `SELECT scenario_id, revision, updated_by, updated_at_ms FROM platform_plugin_config ORDER BY id`)
	if err != nil {
		return err
	}
	for pcRows.Next() {
		var scen, upBy sql.NullString
		var rev, upMs sql.NullInt64
		if err := pcRows.Scan(&scen, &rev, &upBy, &upMs); err != nil {
			pcRows.Close()
			return err
		}
		docs = append(docs, buildMongoPluginConfigDoc(scen.String, rev.Int64, upBy.String, upMs.Int64, now))
	}
	if err := pcRows.Close(); err != nil {
		return err
	}
	if err := pcRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_plugin_config", docs); err != nil {
		return err
	}

	docs = nil
	poRows, err := m.tx.QueryContext(m.ctx, `SELECT plugin_id, enabled, updated_by, updated_at_ms FROM platform_plugin_overrides ORDER BY plugin_id`)
	if err != nil {
		return err
	}
	for poRows.Next() {
		var pID, upBy sql.NullString
		var en, upMs sql.NullInt64
		if err := poRows.Scan(&pID, &en, &upBy, &upMs); err != nil {
			poRows.Close()
			return err
		}
		docs = append(docs, buildMongoPluginOverrideDoc(pID.String, en.Int64 != 0, upBy.String, upMs.Int64, now))
	}
	if err := poRows.Close(); err != nil {
		return err
	}
	if err := poRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_plugin_override", docs); err != nil {
		return err
	}

	docs = nil
	pmRows, err := m.tx.QueryContext(m.ctx, `SELECT shared_credential_id, updated_by, updated_at FROM platform_model_policy ORDER BY id`)
	if err != nil {
		return err
	}
	for pmRows.Next() {
		var credID, upBy, upAt sql.NullString
		if err := pmRows.Scan(&credID, &upBy, &upAt); err != nil {
			pmRows.Close()
			return err
		}
		docs = append(docs, buildMongoPlatformModelPolicyDoc(credID.String, upBy.String, migNullTime(upAt.String)))
	}
	if err := pmRows.Close(); err != nil {
		return err
	}
	if err := pmRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_model_policy", docs); err != nil {
		return err
	}

	docs = nil
	tmpRows, err := m.tx.QueryContext(m.ctx, `SELECT cluster, instance, use_platform_model, updated_by, updated_at FROM target_model_policies ORDER BY cluster, instance`)
	if err != nil {
		return err
	}
	for tmpRows.Next() {
		var cluster, inst, upBy, upAt sql.NullString
		var usePlat sql.NullInt64
		if err := tmpRows.Scan(&cluster, &inst, &usePlat, &upBy, &upAt); err != nil {
			tmpRows.Close()
			return err
		}
		docs = append(docs, buildMongoTargetModelPolicyDoc(cluster.String, inst.String, usePlat.Int64 != 0, upBy.String, migNullTime(upAt.String)))
	}
	if err := tmpRows.Close(); err != nil {
		return err
	}
	if err := tmpRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "target_model_policy", docs); err != nil {
		return err
	}

	docs = nil
	spRows, err := m.tx.QueryContext(m.ctx, `SELECT skill_slug, target_mode, updated_by, updated_at_ms FROM platform_skill_policies ORDER BY skill_slug`)
	if err != nil {
		return err
	}
	for spRows.Next() {
		var slug, mode, upBy sql.NullString
		var upMs sql.NullInt64
		if err := spRows.Scan(&slug, &mode, &upBy, &upMs); err != nil {
			spRows.Close()
			return err
		}
		docs = append(docs, buildMongoSkillPolicyDoc(slug.String, mode.String, upBy.String, upMs.Int64, now))
	}
	if err := spRows.Close(); err != nil {
		return err
	}
	if err := spRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("skills", "platform_skill_policy", docs); err != nil {
		return err
	}

	docs = nil
	sbRows, err := m.tx.QueryContext(m.ctx, `SELECT skill_slug, cluster, instance, created_by, created_at_ms FROM platform_skill_target_bindings ORDER BY skill_slug, cluster, instance`)
	if err != nil {
		return err
	}
	for sbRows.Next() {
		var slug, cluster, inst, crBy sql.NullString
		var crMs sql.NullInt64
		if err := sbRows.Scan(&slug, &cluster, &inst, &crBy, &crMs); err != nil {
			sbRows.Close()
			return err
		}
		docs = append(docs, buildMongoSkillTargetBindingDoc(slug.String, monitorTargetRef{Cluster: cluster.String, Instance: inst.String}, crBy.String, crMs.Int64, now))
	}
	if err := sbRows.Close(); err != nil {
		return err
	}
	if err := sbRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("skills", "platform_skill_target_binding", docs)
}

func hydrateMongoExecutionsCollection(m *mongoRuntimeMigrator) error {
	nowText := formatTime(time.Now().UTC())
	var docs []any

	dtRows, err := m.tx.QueryContext(m.ctx, `SELECT audit_id, operation_id, user_id, cluster, instance, session, command_summary, status, started_at, finished_at, finished_at_ms, task_id, cancel_requested, output FROM detached_tasks ORDER BY audit_id`)
	if err != nil {
		return err
	}
	for dtRows.Next() {
		var auditID, finMs, cancelReq sql.NullInt64
		var opID, uID, cluster, inst, sess, cmdSum, status, stAt, finAt, tID, output sql.NullString
		if err := dtRows.Scan(&auditID, &opID, &uID, &cluster, &inst, &sess, &cmdSum, &status, &stAt, &finAt, &finMs, &tID, &cancelReq, &output); err != nil {
			dtRows.Close()
			return err
		}
		upAt := finAt.String
		if upAt == "" {
			upAt = stAt.String
		}
		if upAt == "" {
			upAt = nowText
		}
		docs = append(docs, mongoExecutionsAggregateDoc{
			Kind:      "detached_task",
			Status:    status.String,
			UpdatedAt: upAt,
			Detached: mongoDetachedTaskRecord{
				AuditID:         auditID.Int64,
				OperationID:     opID.String,
				UserID:          uID.String,
				Cluster:         cluster.String,
				Instance:        inst.String,
				Session:         sess.String,
				CommandSummary:  cmdSum.String,
				Status:          status.String,
				StartedAt:       stAt.String,
				FinishedAt:      finAt.String,
				FinishedAtMs:    finMs.Int64,
				TaskID:          tID.String,
				CancelRequested: cancelReq.Int64 != 0,
				Output:          output.String,
			},
		})
	}
	if err := dtRows.Close(); err != nil {
		return err
	}
	if err := dtRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("executions", "detached_task", docs); err != nil {
		return err
	}

	docs = nil
	erRows, err := m.tx.QueryContext(m.ctx, `SELECT execution_id, tool, cluster, instance, owner_id, agent_boot_id, status, error_text, terminal, terminal_truncated, terminal_bytes, created_at_ms, updated_at_ms, finished_at_ms, expires_at_ms FROM execution_records ORDER BY execution_id`)
	if err != nil {
		return err
	}
	for erRows.Next() {
		var eid, tool, cluster, inst, ownerID, bootID, status, errTxt, term sql.NullString
		var termTrunc, termBytes, crMs, upMs, finMs, expMs sql.NullInt64
		if err := erRows.Scan(&eid, &tool, &cluster, &inst, &ownerID, &bootID, &status, &errTxt, &term, &termTrunc, &termBytes, &crMs, &upMs, &finMs, &expMs); err != nil {
			erRows.Close()
			return err
		}
		docs = append(docs, mongoExecutionsAggregateDoc{
			Kind:      "execution_record",
			Status:    status.String,
			UpdatedAt: formatTime(time.UnixMilli(upMs.Int64).UTC()),
			Execution: mongoExecutionRecord{
				ID:                eid.String,
				Tool:              tool.String,
				Cluster:           cluster.String,
				Instance:          inst.String,
				OwnerID:           ownerID.String,
				AgentBootID:       bootID.String,
				Status:            status.String,
				ErrText:           errTxt.String,
				Terminal:          term.String,
				TerminalTruncated: termTrunc.Int64 != 0,
				TerminalBytes:     termBytes.Int64,
				CreatedAtMs:       crMs.Int64,
				UpdatedAtMs:       upMs.Int64,
				FinishedAtMs:      finMs.Int64,
				ExpiresAtMs:       expMs.Int64,
			},
		})
	}
	if err := erRows.Close(); err != nil {
		return err
	}
	if err := erRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("executions", "execution_record", docs)
}

func hydrateMongoAuditCollection(m *mongoRuntimeMigrator) error {
	var docs []any
	rows, err := m.tx.QueryContext(m.ctx, `SELECT id, user_id, token_id, cluster, instance, action, session, command_summary, status, error, tail, bytes_in, bytes_out, started_at, ended_at, credential_id, credential_version_id, credential_grant_id, resource_version, digest, correlation_id, scope_json, model, input_tokens, output_tokens, total_tokens, started_at_ms, username, token_name, client_ip, user_agent FROM audit_events ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, bytesIn, bytesOut, inTok, outTok, totTok, stMs sql.NullInt64
		var uID, tID, cluster, inst, action, sess, cmdSum, status, errS, tailS, stAt, endAt, credID, credVer, credGrant, resVer, digest, corrID, scopeJ, model, uname, tname, ip, ua sql.NullString
		if err := rows.Scan(&id, &uID, &tID, &cluster, &inst, &action, &sess, &cmdSum, &status, &errS, &tailS, &bytesIn, &bytesOut, &stAt, &endAt, &credID, &credVer, &credGrant, &resVer, &digest, &corrID, &scopeJ, &model, &inTok, &outTok, &totTok, &stMs, &uname, &tname, &ip, &ua); err != nil {
			rows.Close()
			return err
		}
		m.trackSeq(gatewayMongoAuditSeqDocID, id.Int64)
		upAt := endAt.String
		if upAt == "" {
			upAt = stAt.String
		}
		auditFields := bson.D{
			{Key: "id", Value: id.Int64},
			{Key: "user_id", Value: uID.String},
			{Key: "username", Value: uname.String},
			{Key: "token_id", Value: tID.String},
			{Key: "token_name", Value: tname.String},
			{Key: "client_ip", Value: ip.String},
			{Key: "user_agent", Value: ua.String},
			{Key: "cluster", Value: cluster.String},
			{Key: "instance", Value: inst.String},
			{Key: "credential_id", Value: credID.String},
			{Key: "credential_version_id", Value: credVer.String},
			{Key: "credential_grant_id", Value: credGrant.String},
			{Key: "scope_json", Value: scopeJ.String},
			{Key: "resource_version", Value: resVer.String},
			{Key: "digest", Value: digest.String},
			{Key: "correlation_id", Value: corrID.String},
			{Key: "action", Value: action.String},
			{Key: "session", Value: sess.String},
			{Key: "command_summary", Value: cmdSum.String},
			{Key: "status", Value: status.String},
			{Key: "model", Value: model.String},
			{Key: "error", Value: errS.String},
			{Key: "tail", Value: tailS.String},
			{Key: "bytes_in", Value: bytesIn.Int64},
			{Key: "bytes_out", Value: bytesOut.Int64},
			{Key: "ended_at", Value: endAt.String},
			{Key: "started_at_ms", Value: stMs.Int64},
			{Key: "started_at", Value: stAt.String},
		}
		if inTok.Int64 > 0 {
			auditFields = append(auditFields, bson.E{Key: "input_tokens", Value: inTok.Int64})
		}
		if outTok.Int64 > 0 {
			auditFields = append(auditFields, bson.E{Key: "output_tokens", Value: outTok.Int64})
		}
		if totTok.Int64 > 0 {
			auditFields = append(auditFields, bson.E{Key: "total_tokens", Value: totTok.Int64})
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "status", Value: status.String},
			{Key: "updated_at", Value: upAt},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: cluster.String},
				{Key: "instance", Value: inst.String},
			}},
			{Key: "audit", Value: auditFields},
		})
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("audit_events", "audit_event", docs); err != nil {
				rows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("audit_events", "audit_event", docs); err != nil {
		return err
	}

	docs = nil
	nowText := formatTime(time.Now().UTC())
	araRows, err := m.tx.QueryContext(m.ctx, `SELECT audit_id, manifest_revision, resource_refs_json FROM agent_resource_audit ORDER BY audit_id`)
	if err != nil {
		return err
	}
	for araRows.Next() {
		var auditID, mRev sql.NullInt64
		var refsJ sql.NullString
		if err := araRows.Scan(&auditID, &mRev, &refsJ); err != nil {
			araRows.Close()
			return err
		}
		docs = append(docs, bson.D{
			{Key: "kind", Value: "agent_resource_audit"},
			{Key: "status", Value: "recorded"},
			{Key: "updated_at", Value: nowText},
			{Key: "manifest", Value: bson.D{
				{Key: "audit_id", Value: auditID.Int64},
				{Key: "manifest_revision", Value: uint64(max(0, mRev.Int64))},
				{Key: "resource_refs", Value: migJSONSlice[string](refsJ.String)},
			}},
		})
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("audit_events", "agent_resource_audit", docs); err != nil {
				araRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := araRows.Close(); err != nil {
		return err
	}
	if err := araRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("audit_events", "agent_resource_audit", docs)
}

func hydrateMongoOutboxCollection(m *mongoRuntimeMigrator) error {
	now := time.Now().UTC()
	var docs []any

	peRows, err := m.tx.QueryContext(m.ctx, `SELECT id, type, occurred_at_ms, occurred_at, actor_user_id, cluster, instance, correlation_id, body_json, dedupe_key, created_at FROM platform_events ORDER BY id`)
	if err != nil {
		return err
	}
	for peRows.Next() {
		var id, tp, occAt, actor, cluster, inst, corr, bodyJ, dedupe, crAt sql.NullString
		var occMs sql.NullInt64
		if err := peRows.Scan(&id, &tp, &occMs, &occAt, &actor, &cluster, &inst, &corr, &bodyJ, &dedupe, &crAt); err != nil {
			peRows.Close()
			return err
		}
		docs = append(docs, buildMongoOutboxEventDoc(mongoPlatformEventRecord{
			ID:             id.String,
			IdempotencyKey: dedupe.String,
			Type:           tp.String,
			BodyJSON:       bodyJ.String,
			OccurredAtMs:   occMs.Int64,
			OccurredAt:     occAt.String,
			ActorUserID:    actor.String,
			Cluster:        cluster.String,
			Instance:       inst.String,
			CorrelationID:  corr.String,
			CreatedAt:      crAt.String,
		}, now))
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("outbox", "event", docs); err != nil {
				peRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := peRows.Close(); err != nil {
		return err
	}
	if err := peRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("outbox", "event", docs); err != nil {
		return err
	}

	subsByEndpoint := map[string][]string{}
	subRows, err := m.tx.QueryContext(m.ctx, `SELECT endpoint_id, event_type FROM webhook_subscriptions ORDER BY endpoint_id, event_type`)
	if err != nil {
		return err
	}
	for subRows.Next() {
		var epID, et sql.NullString
		if err := subRows.Scan(&epID, &et); err != nil {
			subRows.Close()
			return err
		}
		subsByEndpoint[epID.String] = append(subsByEndpoint[epID.String], et.String)
	}
	if err := subRows.Close(); err != nil {
		return err
	}
	if err := subRows.Err(); err != nil {
		return err
	}

	docs = nil
	weRows, err := m.tx.QueryContext(m.ctx, `SELECT id, name, description, url_ciphertext, url_host, url_sha256, secret_ciphertext, previous_secret_ciphertext, previous_secret_expires_at_ms, enabled, scope_cluster, scope_instance, created_by, created_at, updated_at, last_success_at_ms, last_failure_at_ms, last_error_category, deleted_at FROM webhook_endpoints ORDER BY id`)
	if err != nil {
		return err
	}
	for weRows.Next() {
		var id, name, desc, uCip, uHost, uSha, sCip, psCip, scCl, scIn, crBy, crAt, upAt, errCat, delAt sql.NullString
		var psExp, en, lsMs, lfMs sql.NullInt64
		if err := weRows.Scan(&id, &name, &desc, &uCip, &uHost, &uSha, &sCip, &psCip, &psExp, &en, &scCl, &scIn, &crBy, &crAt, &upAt, &lsMs, &lfMs, &errCat, &delAt); err != nil {
			weRows.Close()
			return err
		}
		evTypes := subsByEndpoint[id.String]
		if evTypes == nil {
			evTypes = []string{}
		}
		docs = append(docs, buildMongoOutboxEndpointDoc(mongoWebhookEndpointRecord{
			ID:                       id.String,
			Name:                     name.String,
			Description:              desc.String,
			URLHost:                  uHost.String,
			URLSHA256:                uSha.String,
			ScopeCluster:             scCl.String,
			ScopeInstance:            scIn.String,
			EventTypes:               evTypes,
			CreatedBy:                crBy.String,
			CreatedAt:                crAt.String,
			UpdatedAt:                upAt.String,
			Enabled:                  int(en.Int64),
			DeletedAt:                delAt.String,
			URLCiphertext:            uCip.String,
			SecretCiphertext:         sCip.String,
			PreviousSecretCiphertext: psCip.String,
			PreviousSecretExpiresMs:  psExp.Int64,
			LastSuccessAtMs:          lsMs.Int64,
			LastFailureAtMs:          lfMs.Int64,
			LastErrorCategory:        errCat.String,
		}, now))
	}
	if err := weRows.Close(); err != nil {
		return err
	}
	if err := weRows.Err(); err != nil {
		return err
	}
	if err := m.insertDocs("outbox", "endpoint", docs); err != nil {
		return err
	}

	docs = nil
	wdRows, err := m.tx.QueryContext(m.ctx, `SELECT id, endpoint_id, event_id, status, attempt, next_attempt_at_ms, lease_token, lease_until_ms, last_response_status, error_category, created_at_ms, updated_at_ms, delivered_at_ms FROM webhook_deliveries ORDER BY id`)
	if err != nil {
		return err
	}
	for wdRows.Next() {
		var id, epID, evID, status, leaseTok, errCat sql.NullString
		var att, nextMs, leaseMs, respSt, crMs, upMs, delMs sql.NullInt64
		if err := wdRows.Scan(&id, &epID, &evID, &status, &att, &nextMs, &leaseTok, &leaseMs, &respSt, &errCat, &crMs, &upMs, &delMs); err != nil {
			wdRows.Close()
			return err
		}
		docs = append(docs, buildMongoOutboxDeliveryDoc(mongoWebhookDeliveryRecord{
			ID:                 id.String,
			EndpointID:         epID.String,
			EventID:            evID.String,
			Status:             status.String,
			Attempt:            int(att.Int64),
			LeaseToken:         leaseTok.String,
			LeaseUntilMs:       leaseMs.Int64,
			NextAttemptAtMs:    nextMs.Int64,
			LastResponseStatus: int(respSt.Int64),
			ErrorCategory:      errCat.String,
			CreatedAtMs:        crMs.Int64,
			UpdatedAtMs:        upMs.Int64,
			DeliveredAtMs:      delMs.Int64,
		}, now))
		if len(docs) >= gatewayMongoMigrationBatchSize {
			if err := m.insertDocs("outbox", "delivery", docs); err != nil {
				wdRows.Close()
				return err
			}
			docs = nil
		}
	}
	if err := wdRows.Close(); err != nil {
		return err
	}
	if err := wdRows.Err(); err != nil {
		return err
	}
	return m.insertDocs("outbox", "delivery", docs)
}

func hydrateMongoSystemStateCollection(m *mongoRuntimeMigrator) error {
	col := m.target.Collection(gatewayMongoSchemaCollection)
	nowText := formatTime(time.Now().UTC())

	skRows, err := m.tx.QueryContext(m.ctx, `SELECT key_mac, created_at FROM gateway_secret_key_check ORDER BY singleton LIMIT 1`)
	if err != nil {
		return err
	}
	if skRows.Next() {
		var mac, crAt sql.NullString
		if err := skRows.Scan(&mac, &crAt); err != nil {
			skRows.Close()
			return err
		}
		if _, err := col.UpdateOne(
			m.ctx,
			bson.D{{Key: "_id", Value: gatewayMongoSecretKeyMarkerID}},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "_id", Value: gatewayMongoSecretKeyMarkerID},
				{Key: "kind", Value: "secret_key_marker"},
				{Key: "key_mac", Value: mac.String},
				{Key: "created_at", Value: crAt.String},
				{Key: "updated_at", Value: nowText},
			}}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			skRows.Close()
			return err
		}
		m.counts["secret_key_marker"] = 1
	}
	if err := skRows.Close(); err != nil {
		return err
	}
	if err := skRows.Err(); err != nil {
		return err
	}

	var edgeVer sql.NullInt64
	if err := m.tx.QueryRowContext(m.ctx, `SELECT COALESCE(MAX(version), 1) FROM edge_route_revision`).Scan(&edgeVer); err != nil {
		return err
	}
	if _, err := col.UpdateOne(
		m.ctx,
		bson.D{{Key: "_id", Value: gatewayMongoEdgeRouteRevisionID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "_id", Value: gatewayMongoEdgeRouteRevisionID},
			{Key: "version", Value: max(1, edgeVer.Int64)},
			{Key: "updated_at", Value: nowText},
		}}},
		options.UpdateOne().SetUpsert(true),
	); err != nil {
		return err
	}
	m.counts["edge_route_revision"] = 1

	seqSpecs := []struct {
		id   string
		kind string
	}{
		{"grant_id_seq", "grant_seq"},
		{gatewayMongoAuditSeqDocID, "audit_seq"},
		{gatewayMongoAssetMonitorSeriesSeqDocID, "asset_monitor_series_seq"},
		{gatewayMongoMonitorSnapshotSeqDocID, "monitor_snapshot_seq"},
	}
	for _, spec := range seqSpecs {
		val := m.seqs[spec.id]
		if val <= 0 {
			continue
		}
		if _, err := col.UpdateOne(
			m.ctx,
			bson.D{{Key: "_id", Value: spec.id}},
			bson.D{{Key: "$max", Value: bson.D{{Key: "seq", Value: val}}},
				{Key: "$set", Value: bson.D{
					{Key: "kind", Value: spec.kind},
					{Key: "updated_at", Value: nowText},
				}}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			return err
		}
		m.counts["sequence"]++
	}
	return nil
}

func hydrateMongoSensitiveFilterFromDataDir(
	ctx context.Context,
	target *MongoGatewayStore,
	dirs *GatewayMongoDataDirs,
	counts map[string]int64,
) error {
	if dirs == nil || strings.TrimSpace(dirs.Source) == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dirs.Source, "sensitive_filter.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var view SensitiveFilterView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("gateway_mongodb_sensitive_filter_decode_failed: %w", err)
	}
	doc := buildMongoSensitiveFilterDoc(view, time.Now().UTC())
	if _, err := target.Collection(gatewayMongoSchemaCollection).ReplaceOne(
		ctx,
		bson.D{{Key: "_id", Value: gatewayMongoSensitiveFilterDocID}},
		doc,
		options.Replace().SetUpsert(true),
	); err != nil {
		return err
	}
	counts["sensitive_filter"] = 1
	return nil
}

// VerifyGatewayMongoRuntimeParity verifies that every hydrated native runtime
// document kind in MongoDB matches the counts recorded during migration.
func VerifyGatewayMongoRuntimeParity(ctx context.Context, report *GatewayMongoMigrationReport, target *MongoGatewayStore) error {
	if report == nil || target == nil {
		return errors.New("gateway_mongodb_verify_input_missing")
	}
	kindCollection := map[string]string{
		"user":                            "users",
		"token":                           "users",
		"grant":                           "targets",
		"agent_status":                    "targets",
		"agent_enrollment":                "targets",
		"agent_connection_event":          "targets",
		"agent_instance":                  "targets",
		"agent_instance_assignment":       "targets",
		"edge_agent_status":               "targets",
		"edge_enrollment":                 "targets",
		"edge_route":                      "targets",
		"proxy_route":                     "targets",
		"credential":                      "credentials",
		"credential_version":              "credentials",
		"credential_grant":                "credentials",
		"credential_verification":         "credentials",
		"credential_materialization":      "credentials",
		"credential_bundle":               "credentials",
		"inventory_machine_credential":    "credentials",
		"inventory_machine_login_account": "credentials",
		"inventory_machine_login_key":     "credentials",
		"monitor_schedule":                "runs",
		"monitor_run":                     "runs",
		"monitor_run_item":                "runs",
		"monitor_resource_snapshot":       "runs",
		"inspection_metric_point":         "observations",
		"platform_load_sample":            "observations",
		"asset_monitor_series":            "observations",
		"asset_monitor_sample":            "observations",
		"asset_monitor_rule":              "observations",
		"asset_monitor_alert":             "observations",
		"agent_observation":               "observations",
		"inventory_machine":               "assets",
		"inventory_import_attempt":        "assets",
		"inventory_image_registry":        "assets",
		"inventory_image_repository":      "assets",
		"inventory_resource_catalog":      "assets",
		"inventory_agent_asset":           "assets",
		"agent_resource_state":            "assets",
		"inventory_cluster_profile":       "assets",
		"cluster_inventory_source":        "assets",
		"cluster_inventory_namespace":     "assets",
		"inventory_node_link":             "assets",
		"inventory_business_system":       "assets",
		"inventory_business_deployment":   "assets",
		"asset_coverage_register":         "assets",
		"asset_coverage_baseline":         "assets",
		"asset_coverage_cluster_version":  "assets",
		"asset_runtime_snapshot":          "assets",
		"asset_workload_binding":          "assets",
		"machine_diagnostic_binding":      "assets",
		"machine_diagnostic_sample":       "assets",
		"platform_skill":                  "skills",
		"platform_mcp_server":             "skills",
		"platform_plugin_config":          "skills",
		"platform_plugin_override":        "skills",
		"platform_model_policy":           "skills",
		"target_model_policy":             "skills",
		"platform_skill_policy":           "skills",
		"platform_skill_target_binding":   "skills",
		"detached_task":                   "executions",
		"execution_record":                "executions",
		"audit_event":                     "audit_events",
		"agent_resource_audit":            "audit_events",
		"event":                           "outbox",
		"endpoint":                        "outbox",
		"delivery":                        "outbox",
	}
	kinds := make([]string, 0, len(kindCollection))
	for k := range kindCollection {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		want := report.RuntimeDocuments[kind]
		col := kindCollection[kind]
		got, err := target.Collection(col).CountDocuments(ctx, bson.D{{Key: "kind", Value: kind}})
		if err != nil {
			return fmt.Errorf("gateway_mongodb_runtime_verify_failed: %s/%s: %w", col, kind, err)
		}
		if got != want {
			return fmt.Errorf("gateway_mongodb_runtime_count_mismatch: %s/%s: migrated %d actual %d", col, kind, want, got)
		}
	}
	return nil
}
