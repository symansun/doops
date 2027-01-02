package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	subcommandAuditDedupCap       = 4096
	subcommandAuditOutputMaxBytes = 4096
	subcommandAuditOutputHead     = 1536
	subcommandAuditOutputTail     = 2560
)

var subcommandAuditDedup = struct {
	mu    sync.Mutex
	order []string
	seen  map[string]struct{}
}{
	seen: make(map[string]struct{}),
}

func markSubcommandAuditSeen(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	subcommandAuditDedup.mu.Lock()
	defer subcommandAuditDedup.mu.Unlock()
	if _, dup := subcommandAuditDedup.seen[key]; dup {
		return true
	}
	if len(subcommandAuditDedup.order) >= subcommandAuditDedupCap {
		evict := subcommandAuditDedup.order[0]
		subcommandAuditDedup.order = subcommandAuditDedup.order[1:]
		delete(subcommandAuditDedup.seen, evict)
	}
	subcommandAuditDedup.order = append(subcommandAuditDedup.order, key)
	subcommandAuditDedup.seen[key] = struct{}{}
	return false
}

// handleGatewayAuditSubcommandReverseRPC records durable, redacted child audit
// events reported by the Agent for PTY commands, AI Bash/tool sub-commands,
// skill_exec runs, and guard.sock denials.
//
// Operator identity (user_id, username, token_id, client_ip, user_agent) and
// target coordinates (cluster, instance) are stamped exclusively from Gateway's
// in-memory authenticated session binding — never trusted from Agent payloads.
func handleGatewayAuditSubcommandReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params protocol.AuditSubcommandParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32602, Message: "invalid subcommand audit params"},
		})
		return
	}
	entry, ok := lookupInventorySearchSessionEntry(params.Token, agent.Key)
	if !ok {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32001, Message: "subcommand_audit_unauthorized"},
		})
		return
	}

	correlationID := ""
	if entry.ParentAuditID > 0 {
		correlationID = fmt.Sprintf("audit-%d", entry.ParentAuditID)
	} else if trimmedTerm := strings.TrimSpace(params.TermID); trimmedTerm != "" && auditCorrelationIDPattern.MatchString(trimmedTerm) {
		correlationID = trimmedTerm
	} else if entry.TermID != "" {
		correlationID = entry.TermID
	}

	toolCallID := strings.TrimSpace(params.ToolCallID)
	if toolCallID != "" {
		dedupKey := fmt.Sprintf("%s|%s|%s|%s", agent.Key, correlationID, strings.ToLower(strings.TrimSpace(params.Surface)), toolCallID)
		if markSubcommandAuditSeen(dedupKey) {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result:  map[string]any{"ok": true, "deduplicated": true},
			})
			return
		}
	}

	action, defaultStatus := mapSubcommandAuditSurface(params.Surface, params.Action)
	status := normalizeSubcommandAuditStatus(params.Status, defaultStatus, params.ExitCode, params.HasExitCode, params.Error)

	sessionID := strings.TrimSpace(entry.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(params.SessionID)
	}
	if sessionID == "" {
		sessionID = "subcommand"
	}

	summary := formatSubcommandAuditSummary(params, agent.Hostname)
	// Always scrub URLs before secret redaction (see audit_error_scrub_sites_test.go).
	cleanErr := scrubAuditError(strings.TrimSpace(params.Error))
	cleanTail := ""
	if rawOut := strings.TrimSpace(params.Output); rawOut != "" {
		redactedOut := agentserver.SanitizeSecretText(scrubURLCredentials(rawOut))
		cleanTail = protocol.UTF8HeadTail(redactedOut, subcommandAuditOutputMaxBytes, subcommandAuditOutputHead, subcommandAuditOutputTail, "\n... [truncated] ...\n")
	}

	endedAt := time.Now().UTC()
	startedAt := endedAt
	if params.DurationMs > 0 && params.DurationMs < int64(24*time.Hour/time.Millisecond) {
		startedAt = endedAt.Add(-time.Duration(params.DurationMs) * time.Millisecond)
	}

	ev := AuditEvent{
		Cluster:        agent.Cluster,
		Instance:       agent.Instance,
		Action:         action,
		Session:        sessionID,
		CorrelationID:  correlationID,
		CommandSummary: summary,
		Status:         status,
		Error:          cleanErr,
		Tail:           cleanTail,
		BytesIn:        int64(len(params.Command)),
		BytesOut:       int64(len(params.Output)),
		StartedAt:      startedAt,
		EndedAt:        endedAt,
	}.withAuth(entry.Auth)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	auditID, err := persistCompletedSubcommandAudit(ctx, h, ev)
	if err != nil {
		log.Printf("[gateway] subcommand audit persist failed: target=%s surface=%s err=%v", agent.Key, params.Surface, err)
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32603, Message: "subcommand_audit_persist_failed"},
		})
		return
	}
	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"ok": true, "audit_id": auditID},
	})
}

func mapSubcommandAuditSurface(surface, explicitAction string) (GatewayAction, string) {
	switch strings.ToLower(strings.TrimSpace(surface)) {
	case "pty", "terminal":
		return GatewayAction("terminal:exec"), "success"
	case "ai_skill", "skill_exec":
		return GatewayAction("skill:exec"), "success"
	case "guard_blocked":
		return GatewayAction("guard:blocked"), "blocked"
	case "ai_bash", "ai_tool", "ai_k8s", "ai_write":
		return GatewayAction("ai:exec"), "success"
	}
	switch strings.ToLower(strings.TrimSpace(explicitAction)) {
	case "terminal:exec":
		return GatewayAction("terminal:exec"), "success"
	case "skill:exec", "ai:skill":
		return GatewayAction("skill:exec"), "success"
	case "guard:blocked":
		return GatewayAction("guard:blocked"), "blocked"
	case "ai:exec", "ai:k8s":
		return GatewayAction("ai:exec"), "success"
	default:
		return ActionExec, "success"
	}
}

func normalizeSubcommandAuditStatus(raw, fallback string, exitCode int, hasExit bool, errMsg string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success", "error", "blocked", "timeout", "canceled", "failed":
		return strings.ToLower(strings.TrimSpace(raw))
	}
	if fallback == "blocked" {
		return "blocked"
	}
	if strings.TrimSpace(errMsg) != "" {
		return "error"
	}
	if (hasExit || exitCode != 0) && exitCode != 0 {
		return "error"
	}
	return fallback
}

func formatSubcommandAuditSummary(params protocol.AuditSubcommandParams, agentHostname string) string {
	rawCmd := strings.TrimSpace(params.Command)
	redactedCmd := agentserver.RedactSecretText(agentserver.RedactShellCommandSecrets(rawCmd))
	redactedCmd = strings.Join(strings.Fields(redactedCmd), " ")

	var tags []string
	if strings.EqualFold(strings.TrimSpace(params.ExecDomain), "host") {
		if ok, hostKind := protocol.ClassifyHostAccess(redactedCmd); ok {
			tags = append(tags, "[host:"+hostKind+"]")
		} else {
			tags = append(tags, "[host:host_ns]")
		}
	} else if ok, hostKind := protocol.ClassifyHostAccess(redactedCmd); ok {
		tags = append(tags, "[host:"+hostKind+"]")
	}

	targetHost := sanitizeReportedHostname(params.TargetHost)
	if targetHost == "" {
		targetHost = sanitizeReportedHostname(agentHostname)
	}
	if targetHost != "" {
		tags = append(tags, "[host="+targetHost+"]")
	}
	if toolName := strings.TrimSpace(params.ToolName); toolName != "" && !strings.EqualFold(toolName, "Bash") {
		if len(toolName) > 48 {
			toolName = toolName[:48]
		}
		tags = append(tags, "[tool="+toolName+"]")
	}
	if rule := strings.TrimSpace(params.BlockedRule); rule != "" {
		if len(rule) > 48 {
			rule = rule[:48]
		}
		tags = append(tags, "[rule="+rule+"]")
	}

	prefix := ""
	if len(tags) > 0 {
		prefix = strings.Join(tags, " ") + " "
	}
	suffix := ""
	if params.HasExitCode || params.ExitCode != 0 {
		suffix = fmt.Sprintf(" (exit=%d)", params.ExitCode)
	}
	if redactedCmd == "" {
		redactedCmd = strings.TrimSpace(params.Surface)
		if redactedCmd == "" {
			redactedCmd = "subcommand"
		}
	}
	budget := 512 - len(prefix) - len(suffix)
	if budget < 64 {
		budget = 64
	}
	headBytes := (budget * 2) / 3
	tailBytes := budget - headBytes - len(auditSummaryTruncSep)
	if tailBytes < 16 {
		tailBytes = 16
	}
	return prefix + protocol.UTF8HeadTail(redactedCmd, budget, headBytes, tailBytes, auditSummaryTruncSep) + suffix
}

// persistCompletedSubcommandAudit inserts a terminal child audit row in a
// single MongoDB InsertOne write when backed by MongoGatewayStore, avoiding
// separate StartAudit + FinishAudit writes for high-volume sub-command events.
func persistCompletedSubcommandAudit(ctx context.Context, h *GatewayHub, ev AuditEvent) (int64, error) {
	if h == nil || h.runtimeStore == nil {
		return 0, fmt.Errorf("audit_store_unavailable")
	}
	if ms, ok := asMongoGatewayStore(h.runtimeStore); ok && ms != nil && ms.database != nil {
		id, err := ms.nextAuditEventID(ctx)
		if err != nil {
			return 0, err
		}
		startedUTC := ev.StartedAt.UTC()
		endedUTC := ev.EndedAt.UTC()
		if startedUTC.IsZero() {
			startedUTC = time.Now().UTC()
		}
		if endedUTC.IsZero() {
			endedUTC = startedUTC
		}
		startedText := formatTime(startedUTC)
		endedText := formatTime(endedUTC)
		cleanErr := strings.ToValidUTF8(agentserver.Utf8Tail(agentserver.RedactSecretText(ev.Error), 1200), "\uFFFD")
		cleanTail := strings.ToValidUTF8(protocol.UTF8HeadTail(ev.Tail, 8192, 3072, 5120, "\n... [truncated] ...\n"), "\uFFFD")
		status := firstNonEmpty(ev.Status, "success")
		doc := bson.D{
			{Key: "kind", Value: "audit_event"},
			{Key: "status", Value: status},
			{Key: "updated_at", Value: endedText},
			{Key: "target", Value: bson.D{
				{Key: "cluster", Value: ev.Cluster},
				{Key: "instance", Value: ev.Instance},
			}},
			{Key: "audit", Value: bson.D{
				{Key: "id", Value: id},
				{Key: "user_id", Value: ev.UserID},
				{Key: "username", Value: sanitizeAuditUsername(ev.Username)},
				{Key: "token_id", Value: ev.TokenID},
				{Key: "token_name", Value: sanitizeAuditTokenName(ev.TokenName)},
				{Key: "client_ip", Value: sanitizeAuditClientIP(ev.ClientIP)},
				{Key: "user_agent", Value: sanitizeAuditUserAgent(ev.UserAgent)},
				{Key: "cluster", Value: ev.Cluster},
				{Key: "instance", Value: ev.Instance},
				{Key: "credential_id", Value: ""},
				{Key: "credential_version_id", Value: ""},
				{Key: "credential_grant_id", Value: ""},
				{Key: "scope_json", Value: ""},
				{Key: "resource_version", Value: ""},
				{Key: "digest", Value: ""},
				{Key: "correlation_id", Value: ev.CorrelationID},
				{Key: "action", Value: string(ev.Action)},
				{Key: "session", Value: ev.Session},
				{Key: "command_summary", Value: strings.ToValidUTF8(ev.CommandSummary, "\uFFFD")},
				{Key: "status", Value: status},
				{Key: "model", Value: ""},
				{Key: "error", Value: cleanErr},
				{Key: "tail", Value: cleanTail},
				{Key: "bytes_in", Value: ev.BytesIn},
				{Key: "bytes_out", Value: ev.BytesOut},
				{Key: "started_at_ms", Value: startedUTC.UnixMilli()},
				{Key: "started_at", Value: startedText},
				{Key: "ended_at", Value: endedText},
			}},
		}
		if _, err := ms.Collection("audit_events").InsertOne(ctx, doc); err != nil {
			return 0, fmt.Errorf("gateway_mongodb_subcommand_audit_insert_failed: %w", err)
		}
		return id, nil
	}
	id, err := h.runtimeStore.StartAudit(ev)
	if err != nil {
		return 0, err
	}
	_ = h.runtimeStore.FinishAudit(id, AuditFinish{
		Status:   ev.Status,
		Error:    ev.Error,
		Tail:     ev.Tail,
		BytesIn:  ev.BytesIn,
		BytesOut: ev.BytesOut,
		EndedAt:  ev.EndedAt,
	})
	return id, nil
}
