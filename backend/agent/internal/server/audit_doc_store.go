package server

import (
	"bufio"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"

	"strings"
	"time"
)

const (
	auditStorageEnv       = "DOOPS_AUDIT_STORAGE"
	auditStorageModeDB    = "db"
	auditStorageModeFile  = "file"
	auditDocPointerPrefix = `{"$audit_doc":`
	auditDocMaxScanBytes  = 1 << 20 // 1 MiB per JSONL audit record line
)

var auditDocDateFilePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.jsonl$`)
var auditDocDateDirPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type auditDocPointer struct {
	Doc    string `json:"$audit_doc"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type auditDocRecord struct {
	ID              int64                 `json:"id"`
	UserID          string                `json:"user_id,omitempty"`
	Username        string                `json:"username,omitempty"`
	TokenID         string                `json:"token_id,omitempty"`
	TokenName       string                `json:"token_name,omitempty"`
	ClientIP        string                `json:"client_ip,omitempty"`
	UserAgent       string                `json:"user_agent,omitempty"`
	Cluster         string                `json:"cluster,omitempty"`
	Instance        string                `json:"instance,omitempty"`
	CredentialID    string                `json:"credential_id,omitempty"`
	VersionID       string                `json:"credential_version_id,omitempty"`
	GrantID         string                `json:"credential_grant_id,omitempty"`
	Scope           *CredentialGrantScope `json:"scope,omitempty"`
	ResourceVersion string                `json:"resource_version,omitempty"`
	Digest          string                `json:"digest,omitempty"`
	CorrelationID   string                `json:"correlation_id,omitempty"`
	Action          string                `json:"action"`
	Session         string                `json:"session,omitempty"`
	CommandSummary  string                `json:"command_summary,omitempty"`
	Status          string                `json:"status"`
	Error           string                `json:"error,omitempty"`
	Tail            string                `json:"tail,omitempty"`
	BytesIn         int64                 `json:"bytes_in,omitempty"`
	BytesOut        int64                 `json:"bytes_out,omitempty"`
	Model           string                `json:"model,omitempty"`
	InputTokens     int64                 `json:"input_tokens,omitempty"`
	OutputTokens    int64                 `json:"output_tokens,omitempty"`
	TotalTokens     int64                 `json:"total_tokens,omitempty"`
	StartedAtMs     int64                 `json:"started_at_ms"`
	StartedAt       string                `json:"started_at"`
	EndedAt         string                `json:"ended_at,omitempty"`
}

// AuditStorageMode reports whether audit payloads stay inline in the database
// ("db", the default) or are written File-First as documents under
// <dataDir>/audit/ ("file").

// AuditDocDir returns the File-First audit document root (<dataDir>/audit)
// when DOOPS_AUDIT_STORAGE=file is active, or "" in db mode.

func gatewayAuditStorageMode() (string, error) {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv(auditStorageEnv))); mode {
	case "", auditStorageModeDB:
		return auditStorageModeDB, nil
	case auditStorageModeFile:
		return auditStorageModeFile, nil
	default:
		return "", fmt.Errorf("gateway_audit_storage_invalid: %s=%q is not supported (allowed: db, file)", auditStorageEnv, mode)
	}
}

// initAuditStorage validates DOOPS_AUDIT_STORAGE and, in file mode, ensures
// <dataDir>/audit/{docs,records} exist with mode 0700 and are writable. Fails
// closed on any invalid setting or unwritable directory.

// auditActionExternalizesTail keeps small SQL-inspected control-plane tails
// (upgrade evidence checked by audit_purge.go and maintenance receipts) inline
// in audit_events.tail while externalizing all operational output tails.
func auditActionExternalizesTail(action GatewayAction) bool {
	switch string(action) {
	case string(ActionAgentUpgrade), "audit:purge", "audit:scrub":
		return false
	default:
		return true
	}
}

func cleanAuditDocRelPath(raw string) (string, bool) {
	rel := filepath.ToSlash(strings.TrimSpace(raw))
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.Contains(rel, "\x00") || filepath.IsAbs(raw) {
		return "", false
	}
	parts := strings.Split(rel, "/")
	if len(parts) != 2 {
		return "", false
	}
	if !auditDocDateDirPattern.MatchString(parts[0]) {
		return "", false
	}
	file := parts[1]
	if file == "" || file == "." || file == ".." || !strings.HasPrefix(file, "audit_") || !strings.HasSuffix(file, ".txt") {
		return "", false
	}
	return rel, true
}

func parseAuditDocPointer(raw string) (auditDocPointer, bool) {
	if !strings.HasPrefix(raw, auditDocPointerPrefix) {
		return auditDocPointer{}, false
	}
	var ptr auditDocPointer
	if err := json.Unmarshal([]byte(raw), &ptr); err != nil {
		return auditDocPointer{}, false
	}
	clean, ok := cleanAuditDocRelPath(ptr.Doc)
	if !ok {
		return auditDocPointer{}, false
	}
	ptr.Doc = clean
	return ptr, true
}

// Bound in-flight map against leaked entries if callers skip FinishAudit.

func auditEventToDocRecord(ev AuditEvent) auditDocRecord {
	started := ev.StartedAt.UTC()
	if started.IsZero() {
		started = time.Now().UTC()
	}
	endedStr := ""
	if !ev.EndedAt.IsZero() {
		endedStr = formatTime(ev.EndedAt.UTC())
	}
	return auditDocRecord{
		ID:              ev.ID,
		UserID:          ev.UserID,
		Username:        ev.Username,
		TokenID:         ev.TokenID,
		TokenName:       ev.TokenName,
		ClientIP:        ev.ClientIP,
		UserAgent:       ev.UserAgent,
		Cluster:         ev.Cluster,
		Instance:        ev.Instance,
		CredentialID:    ev.CredentialID,
		VersionID:       ev.VersionID,
		GrantID:         ev.GrantID,
		Scope:           ev.Scope,
		ResourceVersion: ev.ResourceVersion,
		Digest:          ev.Digest,
		CorrelationID:   ev.CorrelationID,
		Action:          string(ev.Action),
		Session:         ev.Session,
		CommandSummary:  ev.CommandSummary,
		Status:          ev.Status,
		Error:           ev.Error,
		Tail:            ev.Tail,
		BytesIn:         ev.BytesIn,
		BytesOut:        ev.BytesOut,
		Model:           ev.Model,
		InputTokens:     ev.InputTokens,
		OutputTokens:    ev.OutputTokens,
		TotalTokens:     ev.TotalTokens,
		StartedAtMs:     started.UnixMilli(),
		StartedAt:       formatTime(started),
		EndedAt:         endedStr,
	}
}

func docRecordToAuditEvent(rec auditDocRecord) AuditEvent {
	ev := AuditEvent{
		ID:              rec.ID,
		UserID:          rec.UserID,
		Username:        rec.Username,
		TokenID:         rec.TokenID,
		TokenName:       rec.TokenName,
		ClientIP:        rec.ClientIP,
		UserAgent:       rec.UserAgent,
		Cluster:         rec.Cluster,
		Instance:        rec.Instance,
		CredentialID:    rec.CredentialID,
		VersionID:       rec.VersionID,
		GrantID:         rec.GrantID,
		Scope:           rec.Scope,
		ResourceVersion: rec.ResourceVersion,
		Digest:          rec.Digest,
		CorrelationID:   rec.CorrelationID,
		Action:          GatewayAction(rec.Action),
		Session:         rec.Session,
		CommandSummary:  rec.CommandSummary,
		Status:          rec.Status,
		Error:           rec.Error,
		Tail:            rec.Tail,
		BytesIn:         rec.BytesIn,
		BytesOut:        rec.BytesOut,
		Model:           rec.Model,
		InputTokens:     rec.InputTokens,
		OutputTokens:    rec.OutputTokens,
		TotalTokens:     rec.TotalTokens,
	}
	if rec.StartedAt != "" {
		ev.StartedAt, _ = parseTime(rec.StartedAt)
	} else if rec.StartedAtMs > 0 {
		ev.StartedAt = time.UnixMilli(rec.StartedAtMs).UTC()
	}
	if rec.EndedAt != "" {
		ev.EndedAt, _ = parseTime(rec.EndedAt)
	}
	return ev
}

// appendAuditDocRecord appends a single completed audit document line to
// <dataDir>/audit/records/YYYY-MM-DD.jsonl (mode 0600).

// queryAuditDocRecords reads historical File-First audit documents under
// <dataDir>/audit/records/YYYY-MM-DD.jsonl in reverse chronological order so
// ListAuditFiltered seamlessly serves records purged from the hot DB index.

// Newest day first.

// Within a day file, newest records are at the end; sort descending by ID.

// readJSONLLineBounded reads a single newline-delimited line from br up to
// maxBytes. If a single line exceeds maxBytes, the remainder of that line is
// drained so subsequent lines in the same day's audit log remain readable
// instead of blacking out the entire day file.
func readJSONLLineBounded(br *bufio.Reader, maxBytes int) (line []byte, oversized bool, err error) {
	for {
		chunk, isPrefix, readErr := br.ReadLine()
		if !oversized {
			if len(line)+len(chunk) > maxBytes {
				oversized = true
				line = nil
			} else if len(chunk) > 0 {
				line = append(line, chunk...)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && (len(line) > 0 || oversized) {
				return line, oversized, nil
			}
			return line, oversized, readErr
		}
		if !isPrefix {
			return line, oversized, nil
		}
	}
}

func readAuditDocFileFiltered(path string, filter AuditFilter, seenIDs map[int64]bool, ownedCreds map[string]bool) ([]AuditEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64<<10)
	var matches []AuditEvent
	for {
		rawLine, oversized, readErr := readJSONLLineBounded(br, auditDocMaxScanBytes)
		if oversized {
			log.Printf("[gateway] skipping oversized audit doc record in %s (exceeds %d bytes)", filepath.Base(path), auditDocMaxScanBytes)
			if errors.Is(readErr, io.EOF) {
				break
			}
			continue
		}
		if len(rawLine) > 0 {
			line := strings.TrimSpace(string(rawLine))
			if line != "" {
				var rec auditDocRecord
				if err := json.Unmarshal([]byte(line), &rec); err == nil {
					if !seenIDs[rec.ID] && auditDocMatchesFilter(rec, filter, ownedCreds) {
						matches = append(matches, docRecordToAuditEvent(rec))
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return matches, nil
			}
			return matches, readErr
		}
	}
	return matches, nil
}

func auditDocMatchesFilter(rec auditDocRecord, filter AuditFilter, ownedCreds map[string]bool) bool {
	if filter.BeforeID > 0 && rec.ID >= filter.BeforeID {
		return false
	}
	if v := strings.TrimSpace(filter.CorrelationID); v != "" && rec.CorrelationID != v {
		return false
	}
	if !filter.Since.IsZero() && rec.StartedAtMs < filter.Since.UTC().UnixMilli() {
		return false
	}
	if !filter.Until.IsZero() && rec.StartedAtMs >= filter.Until.UTC().UnixMilli() {
		return false
	}
	if filter.HideUpgradeObserve && rec.Action == string(ActionAgentUpgrade) && rec.Status == "observing" {
		return false
	}
	if v := strings.TrimSpace(filter.UserID); v != "" && rec.UserID != v {
		return false
	}
	if v := strings.TrimSpace(filter.Username); v != "" && !strings.EqualFold(rec.Username, v) {
		return false
	}
	if v := strings.TrimSpace(filter.TokenID); v != "" && rec.TokenID != v {
		return false
	}
	if v := strings.TrimSpace(filter.ClientIP); v != "" && rec.ClientIP != v {
		return false
	}
	if v := strings.TrimSpace(filter.Cluster); v != "" && rec.Cluster != v {
		return false
	}
	if v := strings.TrimSpace(filter.Instance); v != "" && rec.Instance != v {
		return false
	}
	if v := strings.TrimSpace(filter.Session); v != "" && rec.Session != v {
		return false
	}
	if v := strings.TrimSpace(string(filter.Action)); v != "" && rec.Action != v {
		return false
	}
	if v := strings.TrimSpace(filter.Status); v != "" && rec.Status != v {
		return false
	}
	if v := strings.TrimSpace(filter.VisibleToUser); v != "" {
		if rec.UserID != v && !ownedCreds[rec.CredentialID] {
			return false
		}
	}
	return true
}

// readAuditDocDateFileIDs returns the set of audit event IDs already recorded
// in <dataDir>/audit/records/<date>.jsonl so backfill sync stays idempotent.

// pruneExpiredAuditDocs removes local <dataDir>/audit/records/YYYY-MM-DD.jsonl
// files and <dataDir>/audit/docs/YYYY-MM-DD directories strictly older than
// keepDays days before nowUTC.
