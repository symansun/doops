package server

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

const (
	securityAuditWindow  = time.Minute
	securityAuditBurst   = 5
	securityAuditMaxKeys = 4096
)

// securityAuditLimiter bounds best-effort security audit writes (such as 401
// token rejections, 403 authorization denials, and rejected agent/edge
// enrollments) so an unauthenticated scanner or noisy client cannot flood
// audit_events or exhaust Gateway memory.
type securityAuditLimiter struct {
	mu      sync.Mutex
	entries map[string][]time.Time
	window  time.Duration
	burst   int
	maxKeys int
}

func newSecurityAuditLimiter(window time.Duration, burst, maxKeys int) *securityAuditLimiter {
	if window <= 0 {
		window = securityAuditWindow
	}
	if burst <= 0 {
		burst = securityAuditBurst
	}
	if maxKeys <= 0 {
		maxKeys = securityAuditMaxKeys
	}
	return &securityAuditLimiter{
		entries: make(map[string][]time.Time),
		window:  window,
		burst:   burst,
		maxKeys: maxKeys,
	}
}

func (l *securityAuditLimiter) allow(key string, now time.Time) bool {
	if l == nil {
		return true
	}
	cutoff := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.entries) >= l.maxKeys {
		for k, times := range l.entries {
			kept := times[:0]
			for _, ts := range times {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(l.entries, k)
			} else {
				l.entries[k] = kept
			}
		}
		if len(l.entries) >= l.maxKeys {
			for k := range l.entries {
				delete(l.entries, k)
				if len(l.entries) < l.maxKeys {
					break
				}
			}
		}
	}

	times := l.entries[key]
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= l.burst {
		l.entries[key] = kept
		return false
	}
	l.entries[key] = append(kept, now)
	return true
}

func sanitizeAuditRoute(rawPath string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "/"
	}
	clean := path.Clean("/" + trimmed)
	clean = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, clean)
	if len(clean) > 128 {
		clean = clean[:128]
	}
	return clean
}

func recordBestEffortSecurityAudit(store auditPersistence, event AuditEvent, finish AuditFinish) {
	if store == nil {
		return
	}
	id, err := store.StartAudit(event)
	if err != nil {
		log.Printf("[gateway] security audit start failed: action=%s err=%v", event.Action, err)
		return
	}
	if err := store.FinishAudit(id, finish); err != nil {
		log.Printf("[gateway] security audit finish failed: action=%s id=%d err=%v", event.Action, id, err)
	}
}

func recordTokenAuthRejected(store *GatewayStore, opts GatewayHubOptions, limiter *securityAuditLimiter, r *http.Request, authErr error) {
	if store == nil || r == nil || authErr == nil {
		return
	}
	code := authFailureCode(authErr)
	if code == "gateway_auth_unavailable" {
		return
	}
	now := time.Now().UTC()
	clientIP := requestClientIP(r, opts.ConsoleForwardSecret, now)
	userAgent := sanitizeAuditUserAgent(r.UserAgent())
	route := sanitizeAuditRoute(r.URL.Path)

	// Missing or blank Authorization headers (e.g. absent header or empty
	// "Bearer ") carry no token value and must not pollute audit_events
	// (preserving read-only / unauthenticated no-audit contracts); emit a
	// bounded gateway log line only.
	hasPresentedToken := bearerToken(r) != ""
	if !hasPresentedToken && strings.HasPrefix(route, "/v1/git/") {
		if _, password, ok := r.BasicAuth(); ok && strings.TrimSpace(password) != "" {
			hasPresentedToken = true
		}
	}
	if code == "gateway_auth_missing" || !hasPresentedToken {
		key := "tokmiss\x00" + clientIP + "\x00" + route
		if limiter == nil || limiter.allow(key, now) {
			log.Printf("[gateway] auth missing token: method=%s route=%s remote=%s", r.Method, route, clientIP)
		}
		return
	}

	var subject TokenAuth
	var tokenErr *TokenAuthError
	if errors.As(authErr, &tokenErr) && tokenErr.Subject != nil {
		subject = *tokenErr.Subject
	}

	cluster, instance := "", ""
	if route == "/v1/rpc" {
		cluster = adminAuditLabel(strings.TrimSpace(r.URL.Query().Get("cluster")))
		instance = adminAuditLabel(strings.TrimSpace(r.URL.Query().Get("instance")))
	} else if strings.HasPrefix(route, "/v1/git/") {
		if c, inst, _, _, ok := parseGatewayGitPath(r.URL.Path); ok {
			cluster = adminAuditLabel(c)
			instance = adminAuditLabel(inst)
			route = "/v1/git"
		}
	}

	key := "tokrej\x00" + clientIP + "\x00" + route + "\x00" + code + "\x00" + subject.TokenID
	if limiter != nil && !limiter.allow(key, now) {
		return
	}

	status := "error"
	if code == "gateway_auth_revoked" || code == "gateway_auth_user_disabled" {
		status = "blocked"
	}
	summary := fmt.Sprintf("%s %s %s", r.Method, route, code)
	recordBestEffortSecurityAudit(store, AuditEvent{
		UserID:         subject.UserID,
		Username:       subject.UserName,
		TokenID:        subject.TokenID,
		TokenName:      subject.TokenName,
		ClientIP:       clientIP,
		UserAgent:      userAgent,
		Cluster:        cluster,
		Instance:       instance,
		Action:         ActionAuthTokenRejected,
		Session:        "auth-token-rejected",
		CommandSummary: summary,
		StartedAt:      now,
	}, AuditFinish{
		Status:  status,
		Error:   code,
		EndedAt: time.Now().UTC(),
	})
}

func recordAuthForbidden(store *GatewayStore, limiter *securityAuditLimiter, r *http.Request, auth TokenAuth, cluster, instance, reason string) {
	if store == nil || r == nil {
		return
	}
	now := time.Now().UTC()
	route := sanitizeAuditRoute(r.URL.Path)
	cleanCluster := adminAuditLabel(strings.TrimSpace(cluster))
	cleanInstance := adminAuditLabel(strings.TrimSpace(instance))
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "forbidden"
	}
	if strings.HasPrefix(route, "/v1/git/") {
		route = "/v1/git"
	}

	key := "forbid\x00" + auth.UserID + "\x00" + auth.ClientIP + "\x00" + r.Method + "\x00" + route + "\x00" + cleanCluster + "\x00" + cleanInstance + "\x00" + cleanReason
	if limiter != nil && !limiter.allow(key, now) {
		return
	}

	summary := fmt.Sprintf("%s %s %s", r.Method, route, cleanReason)
	recordBestEffortSecurityAudit(store, AuditEvent{
		Cluster:        cleanCluster,
		Instance:       cleanInstance,
		Action:         ActionAuthForbidden,
		Session:        "auth-forbidden",
		CommandSummary: summary,
		StartedAt:      now,
	}.withAuth(auth), AuditFinish{
		Status:  "forbidden",
		Error:   cleanReason,
		EndedAt: time.Now().UTC(),
	})
}

func logAuthForbidden(limiter *securityAuditLimiter, r *http.Request, auth TokenAuth, reason string) {
	if r == nil {
		return
	}
	now := time.Now().UTC()
	route := sanitizeAuditRoute(r.URL.Path)
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "forbidden"
	}
	key := "forbidlog\x00" + auth.UserID + "\x00" + auth.ClientIP + "\x00" + r.Method + "\x00" + route + "\x00" + cleanReason
	if limiter != nil && !limiter.allow(key, now) {
		return
	}
	log.Printf("[gateway] auth forbidden: user_id=%s username=%s token_id=%s remote=%s method=%s route=%s reason=%s",
		auth.UserID, sanitizeAuditUsername(auth.UserName), auth.TokenID, sanitizeAuditClientIP(auth.ClientIP), r.Method, route, cleanReason)
}

type auditPersistence interface {
	StartAudit(AuditEvent) (int64, error)
	FinishAudit(int64, AuditFinish) error
}

func recordAgentConnectRejected(store auditPersistence, consoleForwardSecret []byte, limiter *securityAuditLimiter, r *http.Request, kind, cluster, instance, code string) {
	if r == nil {
		return
	}
	now := time.Now().UTC()
	clientIP := requestClientIP(r, consoleForwardSecret, now)
	userAgent := sanitizeAuditUserAgent(r.UserAgent())
	cleanCluster := adminAuditLabel(strings.TrimSpace(cluster))
	cleanInstance := adminAuditLabel(strings.TrimSpace(instance))
	cleanCode := strings.TrimSpace(code)
	if cleanCode == "" {
		cleanCode = "agent_enrollment_auth_failed"
	}
	log.Printf("[gateway] %s connect rejected: target=%s/%s remote=%s code=%s", kind, cleanCluster, cleanInstance, clientIP, cleanCode)
	if store == nil {
		return
	}

	key := "connrej\x00" + kind + "\x00" + clientIP + "\x00" + cleanCluster + "\x00" + cleanInstance + "\x00" + cleanCode
	if limiter != nil && !limiter.allow(key, now) {
		return
	}

	recordBestEffortSecurityAudit(store, AuditEvent{
		ClientIP:       clientIP,
		UserAgent:      userAgent,
		Cluster:        cleanCluster,
		Instance:       cleanInstance,
		Action:         ActionAgentConnectRejected,
		Session:        kind + "-connect",
		CommandSummary: fmt.Sprintf("%s connect rejected %s", kind, cleanCode),
		StartedAt:      now,
	}, AuditFinish{
		Status:  "blocked",
		Error:   cleanCode,
		EndedAt: time.Now().UTC(),
	})
}
