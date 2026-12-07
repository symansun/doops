package server

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const interruptedExecutionError = "gateway restarted before execution completion was recorded; outcome unknown; machine terminal evidence required"
const interruptedAdmissionError = "gateway operation ended without a persisted terminal result"
const interruptedMonitorRunSummary = "Gateway restarted before monitor run completion was recorded"

// MarkExecutionDispatched must succeed before sending an operation to an agent.
func (s *GatewayStore) MarkExecutionDispatched(id int64) error {
	result, err := s.db.Exec(`UPDATE audit_events SET status = 'executing'
		WHERE id = ? AND status = 'running'`, id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// MarkExecutionUncertain requires the caller to first exclude a live operation.
// Losing the execution owner does not establish that the remote operation stopped.
func (s *GatewayStore) MarkExecutionUncertain(id int64) error {
	result, err := s.db.Exec(`UPDATE audit_events
		SET status = 'outcome_unknown',
			error = 'execution owner no longer active; machine terminal evidence required',
			ended_at = ?
		WHERE id = ? AND status = 'executing'`, formatTime(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// gatewayAuditAppendErrorSQL renders the "keep the first error and append the
// second" expression the three interrupted-execution statements share. The
// active dialect decides between SQLite's || operator and MySQL's CONCAT(); both
// return NULL when either operand is NULL, so a NULL append can never turn a
// stored error into a silent partial string. gatewayAuditAppendErrorSQL is
// exposed to the tests as a function so the NULL check runs the same expression
// the store runs, not a copy.
func gatewayAuditAppendErrorSQL(dialect gatewaySQLDialect) string {
	return gatewayConcatFor(dialect, "error", "'; '", "?")
}

// FinalizeExecution closes an operation that still owns a lease after the
// normal audit write failed. A dispatched operation is conservatively unknown;
// an undispatched admission record is a definitive failure.
func (s *GatewayStore) FinalizeExecution(id int64) error {
	if err := s.MarkExecutionUncertain(id); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	result, err := s.db.Exec(`UPDATE audit_events
		SET status = 'error',
			error = CASE WHEN error = '' THEN ? ELSE `+gatewayAuditAppendErrorSQL(gatewayDialect())+` END,
			ended_at = ?
		WHERE id = ? AND status = 'running'`,
		interruptedAdmissionError, interruptedAdmissionError, formatTime(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil {
		return err
	} else if affected == 1 {
		return nil
	}

	var status string
	if err := s.db.QueryRow("SELECT status FROM audit_events WHERE id = ?", id).Scan(&status); err != nil {
		return err
	}
	if status == "running" || status == "executing" {
		return fmt.Errorf("execution audit %d remains %s", id, status)
	}
	return nil
}

func (s *GatewayStore) AuditEventStatus(id int64) (string, error) {
	var status string
	if err := s.db.QueryRow("SELECT status FROM audit_events WHERE id = ?", id).Scan(&status); err != nil {
		return "", err
	}
	return status, nil
}

// RecoverInterruptedExecutions runs at hub construction, before accepting work.
func (s *GatewayStore) RecoverInterruptedExecutions() error {
	if _, err := s.db.Exec(`UPDATE audit_events
		SET status = 'outcome_unknown',
			error = CASE WHEN error = '' THEN ? ELSE `+gatewayAuditAppendErrorSQL(gatewayDialect())+` END,
			ended_at = ?
		WHERE status = 'executing'`,
		interruptedExecutionError, interruptedExecutionError, formatTime(time.Now().UTC())); err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE audit_events
		SET status = 'error',
			error = CASE WHEN error = '' THEN ? ELSE `+gatewayAuditAppendErrorSQL(gatewayDialect())+` END,
			ended_at = ?
		WHERE status = 'running'`,
		interruptedAdmissionError, interruptedAdmissionError, formatTime(time.Now().UTC())); err != nil {
		return err
	}
	if err := s.recoverAndPruneDetachedTasks(time.Now().UTC()); err != nil {
		return err
	}
	return s.RecoverInterruptedMonitorRuns(time.Now().UTC())
}

// RecoverInterruptedMonitorRuns closes scheduled runs that outlived the
// execution timeout before the Gateway restarted. Recent running rows remain
// untouched because they may still belong to an active process in tests or a
// controlled store reopen.
func (s *GatewayStore) RecoverInterruptedMonitorRuns(now time.Time) error {
	cutoffMs := now.Add(-monitorScheduleRunTimeout).UnixMilli()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id, schedule_id, started_at_ms
		FROM monitor_runs
		WHERE status = 'running' AND started_at_ms > 0 AND started_at_ms < ?`, cutoffMs)
	if err != nil {
		return err
	}
	type staleMonitorRun struct {
		id          string
		scheduleID  string
		startedAtMs int64
	}
	var stale []staleMonitorRun
	for rows.Next() {
		var run staleMonitorRun
		if err := rows.Scan(&run.id, &run.scheduleID, &run.startedAtMs); err != nil {
			rows.Close()
			return err
		}
		stale = append(stale, run)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	finishedAtMs := now.UnixMilli()
	updatedAt := formatTime(now.UTC())
	for _, run := range stale {
		durationMs := finishedAtMs - run.startedAtMs
		if durationMs < 0 {
			durationMs = 0
		}
		result, err := tx.Exec(`UPDATE monitor_runs SET
			status='failed', finished_at_ms=?, duration_ms=?, summary=?
			WHERE id=? AND status='running'`,
			finishedAtMs, durationMs, interruptedMonitorRunSummary, run.id)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 || run.scheduleID == "" {
			continue
		}
		if _, err := tx.Exec(`UPDATE monitor_schedules SET last_status='failed', updated_at=?
			WHERE id=? AND last_run_id=?`, updatedAt, run.scheduleID, run.id); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// UnresolvedExecutions includes dispatched executions without terminal evidence
// and historical unknown outcomes. Admission rows are not remote executions.
// Only a complete target pair narrows the query; blockers are never limited.
func (s *GatewayStore) UnresolvedExecutions(cluster, instance string) ([]AuditEvent, error) {
	query := `SELECT id, user_id, token_id, cluster, instance, action, session,
		command_summary, status, error, started_at, ended_at
		FROM audit_events WHERE status IN ('executing', 'outcome_unknown')`
	var args []any
	if cluster != "" && instance != "" {
		query += " AND cluster = ? AND instance = ?"
		args = append(args, cluster, instance)
	}
	query += " ORDER BY id DESC"
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		var started, ended string
		if err := rows.Scan(&event.ID, &event.UserID, &event.TokenID, &event.Cluster,
			&event.Instance, &event.Action, &event.Session, &event.CommandSummary,
			&event.Status, &event.Error, &started, &ended); err != nil {
			return nil, err
		}
		event.StartedAt, err = parseTime(started)
		if err != nil {
			return nil, fmt.Errorf("execution audit %d started_at: %w", event.ID, err)
		}
		if ended != "" {
			event.EndedAt, err = parseTime(ended)
			if err != nil {
				return nil, fmt.Errorf("execution audit %d ended_at: %w", event.ID, err)
			}
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}
