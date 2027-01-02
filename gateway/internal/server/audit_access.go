package server

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	errInvalidAuditFilter      = errors.New("invalid audit filter")
	auditCorrelationIDPattern  = regexp.MustCompile(`^(?:audit-[1-9][0-9]{0,18}|term_[A-Za-z0-9_-]{4,64})$`)
)

// Platform admins see every event. Other users see their own events and the
// events that reference a credential they own. The scope is applied in SQL
// before LIMIT, so another user's events cannot fill the page.
func (h *GatewayHub) visibleAuditEvents(auth TokenAuth, query url.Values) ([]AuditEvent, error) {
	isAdmin := h.adminStore.UserIsPlatformAdmin(auth.UserID)
	if strings.TrimSpace(query.Get("view")) == "global" && !isAdmin {
		return nil, ErrUnauthorized
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "self" {
		userID = auth.UserID
	}
	if !isAdmin && userID != "" && userID != auth.UserID {
		return nil, ErrUnauthorized
	}
	rawUsername := query.Get("username")
	if err := validateAuditFilterValue("username", rawUsername, 128); err != nil {
		return nil, err
	}
	username := strings.TrimSpace(rawUsername)
	if !isAdmin && username != "" && auth.UserName != "" && !strings.EqualFold(username, auth.UserName) {
		return nil, ErrUnauthorized
	}
	rawTokenID := query.Get("token_id")
	if err := validateAuditFilterValue("token_id", rawTokenID, 64); err != nil {
		return nil, err
	}
	tokenID := strings.TrimSpace(rawTokenID)
	rawClientIP := query.Get("client_ip")
	if err := validateAuditFilterValue("client_ip", rawClientIP, 64); err != nil {
		return nil, err
	}
	clientIP := strings.TrimSpace(rawClientIP)
	if canon := canonicalIPString(clientIP); canon != "" {
		clientIP = canon
	}
	rawQuery := query.Get("q")
	if err := validateAuditFilterValue("q", rawQuery, 128); err != nil {
		return nil, err
	}
	searchQuery := strings.TrimSpace(rawQuery)
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	filter := AuditFilter{
		UserID: userID, Username: username, TokenID: tokenID, ClientIP: clientIP,
		Cluster: query.Get("cluster"), Instance: query.Get("instance"),
		Session: query.Get("session"), Action: GatewayAction(query.Get("action")),
		Status: query.Get("status"), Query: searchQuery, Limit: limit,
		CorrelationID: strings.TrimSpace(query.Get("correlation_id")),
	}
	if value := query.Get("before_id"); value != "" {
		before, err := strconv.ParseInt(value, 10, 64)
		if err != nil || before < 1 {
			return nil, fmt.Errorf("%w: before_id must be a positive integer", errInvalidAuditFilter)
		}
		filter.BeforeID = before
	}
	if filter.CorrelationID != "" &&
		!upgradeAuditIDPattern.MatchString(filter.CorrelationID) &&
		!auditCorrelationIDPattern.MatchString(filter.CorrelationID) {
		return nil, fmt.Errorf("%w: invalid correlation_id", errInvalidAuditFilter)
	}
	for _, entry := range []struct {
		name string
		dest *time.Time
	}{{"since", &filter.Since}, {"until", &filter.Until}} {
		if value := query.Get(entry.name); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				return nil, fmt.Errorf("%w: %s must be RFC3339", errInvalidAuditFilter, entry.name)
			}
			*entry.dest = parsed
		}
	}
	if !filter.Since.IsZero() && !filter.Until.IsZero() && !filter.Since.Before(filter.Until) {
		return nil, fmt.Errorf("%w: since must be before until", errInvalidAuditFilter)
	}
	if value := query.Get("hide_upgrade_observe"); value != "" {
		if value != "true" && value != "false" {
			return nil, fmt.Errorf("%w: hide_upgrade_observe must be true or false", errInvalidAuditFilter)
		}
		filter.HideUpgradeObserve = value == "true"
	}
	if !isAdmin {
		filter.VisibleToUser = auth.UserID
	}
	events, err := h.adminStore.ListAuditFiltered(filter)
	if err != nil {
		return nil, err
	}
	return events, h.adminStore.LoadManifestAudit(context.Background(), events)
}

func validateAuditFilterValue(name, raw string, maxLen int) error {
	if raw == "" {
		return nil
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: %s contains control characters", errInvalidAuditFilter, name)
	}
	if len(strings.TrimSpace(raw)) > maxLen {
		return fmt.Errorf("%w: %s exceeds maximum length", errInvalidAuditFilter, name)
	}
	return nil
}

const interruptedExecutionError = "gateway restarted before execution completion was recorded; outcome unknown; machine terminal evidence required"

const interruptedAdmissionError = "gateway operation ended without a persisted terminal result"

const interruptedMonitorRunSummary = "Gateway restarted before monitor run completion was recorded"

// auditPersistence is the minimal lifecycle contract used by security and
// rejected-registration audit paths.
type auditPersistence interface {
	StartAudit(AuditEvent) (int64, error)
	FinishAudit(int64, AuditFinish) error
}
