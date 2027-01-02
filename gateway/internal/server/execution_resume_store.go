package server

// Persistence for addressable executions (INT-82a).
//
// INT-72 kept the Gateway's execution records in memory, so a Gateway restart
// turned every unfinished-looking execution into "not found". This file defines
// the persisted record model stored in MongoDB and reloaded when the hub starts.
//
// What is stored: identity, target, tool name, owner, status, the bounded error
// category and the terminal JSON-RPC envelope. Command arguments are never
// stored; the terminal payload is scrubbed with sanitizeSecretText before it is
// written, so a result that echoed a credential cannot persist it.
//
// What is not stored: a live "running" record survives the restart only as a
// definite failure. INT-82b is the task that may distinguish "the Agent crashed"
// from "the Agent has not reconnected yet"; this change must not pretend it can.

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"time"
)

// executionRecordTerminalLimit bounds one stored terminal payload. A tool reply
// is already size-limited by the message queue; this is the second guard so a
// single row cannot grow without bound.
const executionRecordTerminalLimit = 256 * 1024

type executionRecordRow struct {
	id       string
	tool     string
	cluster  string
	instance string
	ownerID  string
	// agentBootID is the Agent process that owned the execution when it was
	// accepted, or agentBootUnknown when that Agent reported none. A restart of
	// that process is what makes a redelivery unsafe (INT-82b).
	agentBootID string
	status      string
	errText     string
	terminal    string
	// terminalTruncated records that terminal is a prefix of a larger payload,
	// and terminalBytes is the original payload size. Both are persisted so a
	// restarted Gateway can still tell "this is the whole result" from "this is
	// 256 KiB of it" instead of handing the caller half a JSON document.
	terminalTruncated bool
	terminalBytes     int64
	createdAt         time.Time
	updatedAt         time.Time
	finishedAt        time.Time
	expiresAt         time.Time
}

// saveExecutionRecord upserts one record. expires_at_ms is the moment the row
// may be deleted: twice the TTL after the terminal state, so GET can answer
// "expired" for one full TTL before the row disappears.

func executionRecordFromMemory(record *executionRecord, ttl time.Duration) executionRecordRow {
	terminal := string(record.terminal)
	originalBytes := int64(len(record.terminal))
	truncated := false
	if len(terminal) > executionRecordTerminalLimit {
		terminal = truncateUTF8Bytes(terminal, executionRecordTerminalLimit)
		truncated = true
	}
	updated := record.updatedAt
	if updated.IsZero() {
		updated = time.Now()
	}
	finished := record.finishedAt
	expires := updated.Add(2 * ttl)
	if !finished.IsZero() {
		expires = finished.Add(2 * ttl)
	}
	return executionRecordRow{
		id: record.id, tool: record.tool, cluster: record.cluster, instance: record.instance,
		ownerID: record.ownerID, agentBootID: record.agentBootID, status: record.status,
		errText:           normalizeUTF8ForStore(agentserver.SanitizeSecretText(record.errText)),
		terminal:          normalizeUTF8ForStore(agentserver.RedactSecretText(terminal)),
		terminalTruncated: truncated, terminalBytes: originalBytes,
		createdAt: record.createdAt, updatedAt: updated, finishedAt: finished, expiresAt: expires,
	}
}

func executionRowTerminal(row executionRecordRow) json.RawMessage {
	if row.terminal == "" {
		return nil
	}
	return json.RawMessage(row.terminal)
}
