package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AssignAgentInstanceWithGrant records the assignment and creates the exact
// target grant in one transaction. The grant_created bit is preserved across
// idempotent retries so a retry cannot change ownership semantics.
func (s *GatewayStore) AssignAgentInstanceWithGrant(
	ctx context.Context,
	instanceID, userID, role, createdBy string,
) (AgentInstanceAssignment, error) {
	instanceID = strings.TrimSpace(instanceID)
	userID = strings.TrimSpace(userID)
	role = strings.TrimSpace(role)
	createdBy = strings.TrimSpace(createdBy)
	if instanceID == "" || userID == "" || role == "" || createdBy == "" {
		return AgentInstanceAssignment{}, fmt.Errorf("%w: assignment", ErrAgentInstanceInvalid)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentInstanceAssignment{}, err
	}
	defer tx.Rollback()

	var status, cluster, instance string
	err = tx.QueryRowContext(ctx,
		`SELECT status, cluster, instance FROM agent_instances WHERE id=?`,
		instanceID,
	).Scan(&status, &cluster, &instance)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentInstanceAssignment{}, ErrAgentInstanceNotFound
	}
	if err != nil {
		return AgentInstanceAssignment{}, err
	}
	if status != "ready" {
		return AgentInstanceAssignment{}, fmt.Errorf("%w: instance is %s", ErrAgentInstanceConflict, status)
	}

	var isAdmin int
	err = tx.QueryRowContext(ctx,
		`SELECT is_admin FROM users WHERE id=? AND disabled=0`,
		userID,
	).Scan(&isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentInstanceAssignment{}, fmt.Errorf("%w: user", ErrAgentInstanceInvalid)
	}
	if err != nil {
		return AgentInstanceAssignment{}, err
	}

	var existingGrantCreated int
	var existingRevokedAt string
	assignmentExists := true
	err = tx.QueryRowContext(ctx,
		`SELECT grant_created, revoked_at FROM agent_instance_assignments WHERE instance_id=? AND user_id=?`,
		instanceID, userID,
	).Scan(&existingGrantCreated, &existingRevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		assignmentExists = false
	} else if err != nil {
		return AgentInstanceAssignment{}, err
	}

	var targetGrantCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM grants WHERE user_id=? AND cluster IN ('*', ?) AND instance IN ('*', ?)`,
		userID, cluster, instance,
	).Scan(&targetGrantCount); err != nil {
		return AgentInstanceAssignment{}, err
	}
	grantCreated := isAdmin == 0 && targetGrantCount == 0
	if assignmentExists && existingRevokedAt == "" && existingGrantCreated != 0 {
		grantCreated = true
	}

	if grantCreated {
		if _, err := tx.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
			insert:    "INSERT INTO grants (user_id, cluster, instance, created_at) VALUES (?, ?, ?, ?)",
			target:    []string{"user_id", "cluster", "instance"},
			doNothing: true,
		}), userID, cluster, instance, formatTime(time.Now().UTC())); err != nil {
			return AgentInstanceAssignment{}, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	grantValue := 0
	if grantCreated {
		grantValue = 1
	}
	if _, err := tx.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
		insert: "INSERT INTO agent_instance_assignments(instance_id,user_id,role,created_by,created_at,revoked_at,grant_created) VALUES(?,?,?,?,?, '', ?)",
		target: []string{"instance_id", "user_id"},
		set:    []string{"role = excluded.role", "created_by = excluded.created_by", "created_at = excluded.created_at", "revoked_at = ''", "grant_created = excluded.grant_created"},
	}), instanceID, userID, role, createdBy, now, grantValue); err != nil {
		return AgentInstanceAssignment{}, err
	}

	if err := tx.QueryRowContext(ctx,
		`SELECT instance_id,user_id,role,created_by,created_at,revoked_at,grant_created FROM agent_instance_assignments WHERE instance_id=? AND user_id=?`,
		instanceID, userID,
	).Scan(
		&instanceID, &userID, &role, &createdBy, &now, &existingRevokedAt, &existingGrantCreated,
	); err != nil {
		return AgentInstanceAssignment{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentInstanceAssignment{}, err
	}
	return AgentInstanceAssignment{
		InstanceID:   instanceID,
		UserID:       userID,
		Role:         role,
		CreatedBy:    createdBy,
		CreatedAt:    now,
		RevokedAt:    existingRevokedAt,
		GrantCreated: existingGrantCreated != 0,
	}, nil
}

// RevokeAgentInstanceAssignment marks an assignment revoked and removes only
// the exact grant created by that assignment, atomically.
func (s *GatewayStore) RevokeAgentInstanceAssignment(ctx context.Context, instanceID, userID string) error {
	instanceID = strings.TrimSpace(instanceID)
	userID = strings.TrimSpace(userID)
	if instanceID == "" || userID == "" {
		return fmt.Errorf("%w: assignment", ErrAgentInstanceInvalid)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var grantCreated int
	var revokedAt string
	if err := tx.QueryRowContext(ctx,
		`SELECT grant_created, revoked_at FROM agent_instance_assignments WHERE instance_id=? AND user_id=?`,
		instanceID, userID,
	).Scan(&grantCreated, &revokedAt); errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	} else if err != nil {
		return err
	} else if revokedAt != "" {
		return sql.ErrNoRows
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_instance_assignments SET revoked_at=? WHERE instance_id=? AND user_id=? AND revoked_at=''`,
		now, instanceID, userID,
	); err != nil {
		return err
	}
	if grantCreated != 0 {
		var cluster, instance string
		if err := tx.QueryRowContext(ctx,
			`SELECT cluster, instance FROM agent_instances WHERE id=?`,
			instanceID,
		).Scan(&cluster, &instance); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM grants WHERE user_id=? AND cluster=? AND instance=?`,
			userID, cluster, instance,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RequestDeleteAgentInstance atomically validates the deleting transition,
// revokes active assignments (and any grants they created), and marks the
// instance deleting inside one transaction. Deleted instances return
// idempotently without error.
func (s *GatewayStore) RequestDeleteAgentInstance(ctx context.Context, instanceID, reason string) (AgentInstance, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return AgentInstance{}, fmt.Errorf("%w: instance id", ErrAgentInstanceInvalid)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentInstance{}, err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	selectSQL := `SELECT ` + agentInstanceColumns + ` FROM agent_instances WHERE id=?`
	if s.dialect == gatewayDialectMySQL {
		selectSQL += ` FOR UPDATE`
	}
	rec, err := scanAgentInstance(tx.QueryRowContext(ctx, selectSQL, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentInstance{}, ErrAgentInstanceNotFound
	}
	if err != nil {
		return AgentInstance{}, err
	}
	if rec.Status == "deleted" {
		return rec, nil
	}
	if allowed := agentOrchestrationStatusTransitions[rec.Status]; allowed == nil {
		return AgentInstance{}, fmt.Errorf("%w: current status %q", ErrAgentInstanceTransition, rec.Status)
	} else if _, ok := allowed["deleting"]; !ok {
		return AgentInstance{}, fmt.Errorf("%w: %s -> deleting", ErrAgentInstanceTransition, rec.Status)
	}

	type activeAssignment struct {
		userID       string
		grantCreated bool
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT user_id, grant_created FROM agent_instance_assignments WHERE instance_id=? AND revoked_at=''`,
		instanceID,
	)
	if err != nil {
		return AgentInstance{}, err
	}
	var active []activeAssignment
	for rows.Next() {
		var userID string
		var grantCreated int
		if err := rows.Scan(&userID, &grantCreated); err != nil {
			_ = rows.Close()
			return AgentInstance{}, err
		}
		active = append(active, activeAssignment{userID: userID, grantCreated: grantCreated != 0})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return AgentInstance{}, err
	}
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if len(active) > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE agent_instance_assignments SET revoked_at=? WHERE instance_id=? AND revoked_at=''`,
			now, instanceID,
		); err != nil {
			return AgentInstance{}, err
		}
		for _, item := range active {
			if !item.grantCreated {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM grants WHERE user_id=? AND cluster=? AND instance=?`,
				item.userID, rec.Cluster, rec.Instance,
			); err != nil {
				return AgentInstance{}, err
			}
		}
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_instances SET status='deleting', failure_reason=?, updated_at=? WHERE id=?`,
		reason, now, instanceID,
	); err != nil {
		return AgentInstance{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentInstance{}, err
	}
	rec.Status = "deleting"
	rec.FailureReason = reason
	rec.UpdatedAt = now
	return rec, nil
}
