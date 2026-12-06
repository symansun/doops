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
