package store

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrBootstrapConsumed = errors.New("store: bootstrap token already redeemed")
	ErrSessionRevoked    = errors.New("store: preview session revoked or expired")
	ErrRouteNotFound     = errors.New("store: edge route not found")
)

type PreviewSession struct {
	SessionID  string
	TunnelID   string
	TargetPort int
	UserID     string
	TenantID   string
	ExpiresAt  time.Time
}

// EdgeRoute maps an SNI hostname (exact or single-level "*.example.com") to a
// tunnel target for Mode A (L4 TLS-Passthrough, aligned with doops-edge).
// Setting Enabled=false on an exact hostname acts as a deny rule overriding a wildcard.
type EdgeRoute struct {
	ID        string    `json:"id"`
	Hostname  string    `json:"hostname"`
	TunnelID  string    `json:"tunnelId"`
	Backend   string    `json:"backend"` // e.g. "192.168.150.228:443"
	Mode      string    `json:"mode"`    // "tls-passthrough"
	Enabled   bool      `json:"enabled"`
	MaxConns  int       `json:"maxConns,omitempty"`
	Note      string    `json:"note,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// EdgeRouteSnapshot is an immutable, lock-free lookup table for the L4 hot path.
type EdgeRouteSnapshot struct {
	Version  int64
	Exact    map[string]EdgeRoute // exact hostname -> route
	Wildcard map[string]EdgeRoute // parent domain (without "*.") -> route
}

// Match applies exact -> single-level wildcard -> miss priority.
// An exact match with Enabled=false explicitly denies even if a wildcard matches.
func (s *EdgeRouteSnapshot) Match(sni string) (EdgeRoute, bool) {
	if s == nil {
		return EdgeRoute{}, false
	}
	host := normalizeHostname(sni)
	if host == "" {
		return EdgeRoute{}, false
	}
	if r, ok := s.Exact[host]; ok {
		if !r.Enabled {
			return EdgeRoute{}, false
		}
		return r, true
	}
	if idx := strings.IndexByte(host, '.'); idx > 0 && idx < len(host)-1 {
		parent := host[idx+1:]
		if r, ok := s.Wildcard[parent]; ok && r.Enabled {
			return r, true
		}
	}
	return EdgeRoute{}, false
}

// Store abstracts ephemeral session state, single-use bootstrap anti-replay,
// and L4 Edge routing tables so a Redis/SQLite implementation can be plugged in
// without touching gateway handlers.
type Store interface {
	RedeemBootstrap(bootstrapID string, session PreviewSession) error
	AuthorizeSession(sessionID, tunnelID string, targetPort int) (PreviewSession, error)
	LookupSession(sessionID string) (PreviewSession, error)
	RevokeTunnel(tunnelID string)

	UpsertEdgeRoute(route EdgeRoute) EdgeRoute
	DeleteEdgeRoute(hostname string) error
	ListEdgeRoutes() []EdgeRoute
	EdgeSnapshot() *EdgeRouteSnapshot
}

type MemoryStore struct {
	mu                 sync.RWMutex
	consumedBootstraps map[string]time.Time
	sessions           map[string]PreviewSession
	edgeRoutes         map[string]EdgeRoute
	edgeVersion        int64
	edgeSnap           atomic.Pointer[EdgeRouteSnapshot]
}

func NewMemoryStore() *MemoryStore {
	s := &MemoryStore{
		consumedBootstraps: make(map[string]time.Time),
		sessions:           make(map[string]PreviewSession),
		edgeRoutes:         make(map[string]EdgeRoute),
	}
	s.edgeSnap.Store(&EdgeRouteSnapshot{
		Exact:    map[string]EdgeRoute{},
		Wildcard: map[string]EdgeRoute{},
	})
	return s
}

func (s *MemoryStore) RedeemBootstrap(bootstrapID string, session PreviewSession) error {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, exp := range s.consumedBootstraps {
		if now.After(exp) {
			delete(s.consumedBootstraps, k)
		}
	}
	for k, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, k)
		}
	}
	if _, used := s.consumedBootstraps[bootstrapID]; used {
		return ErrBootstrapConsumed
	}
	s.consumedBootstraps[bootstrapID] = session.ExpiresAt
	s.sessions[session.SessionID] = session
	return nil
}

func (s *MemoryStore) AuthorizeSession(sessionID, tunnelID string, targetPort int) (PreviewSession, error) {
	now := time.Now().UTC()
	s.mu.RLock()
	sess, ok := s.sessions[sessionID]
	s.mu.RUnlock()
	if !ok || now.After(sess.ExpiresAt) || sess.TunnelID != tunnelID || sess.TargetPort != targetPort {
		return PreviewSession{}, ErrSessionRevoked
	}
	return sess, nil
}

func (s *MemoryStore) LookupSession(sessionID string) (PreviewSession, error) {
	now := time.Now().UTC()
	s.mu.RLock()
	sess, ok := s.sessions[sessionID]
	s.mu.RUnlock()
	if !ok || now.After(sess.ExpiresAt) {
		return PreviewSession{}, ErrSessionRevoked
	}
	return sess, nil
}

func (s *MemoryStore) RevokeTunnel(tunnelID string) {
	s.mu.Lock()
	for id, sess := range s.sessions {
		if sess.TunnelID == tunnelID {
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
}

// SweepExpired purges expired anti-replay bootstrap entries and preview sessions.
func (s *MemoryStore) SweepExpired(now time.Time) (sweptBootstraps int, sweptSessions int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.consumedBootstraps {
		if now.After(exp) {
			delete(s.consumedBootstraps, k)
			sweptBootstraps++
		}
	}
	for k, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, k)
			sweptSessions++
		}
	}
	return sweptBootstraps, sweptSessions
}

func (s *MemoryStore) UpsertEdgeRoute(route EdgeRoute) EdgeRoute {
	route.Hostname = normalizeHostname(route.Hostname)
	if route.Mode == "" {
		route.Mode = "tls-passthrough"
	}
	route.UpdatedAt = time.Now().UTC()

	s.mu.Lock()
	s.edgeRoutes[route.Hostname] = route
	s.rebuildEdgeSnapshotLocked()
	s.mu.Unlock()
	return route
}

func (s *MemoryStore) DeleteEdgeRoute(hostname string) error {
	key := normalizeHostname(hostname)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.edgeRoutes[key]; !ok {
		return ErrRouteNotFound
	}
	delete(s.edgeRoutes, key)
	s.rebuildEdgeSnapshotLocked()
	return nil
}

func (s *MemoryStore) ListEdgeRoutes() []EdgeRoute {
	s.mu.RLock()
	out := make([]EdgeRoute, 0, len(s.edgeRoutes))
	for _, r := range s.edgeRoutes {
		out = append(out, r)
	}
	s.mu.RUnlock()
	return out
}

func (s *MemoryStore) EdgeSnapshot() *EdgeRouteSnapshot {
	return s.edgeSnap.Load()
}

func (s *MemoryStore) rebuildEdgeSnapshotLocked() {
	s.edgeVersion++
	snap := &EdgeRouteSnapshot{
		Version:  s.edgeVersion,
		Exact:    make(map[string]EdgeRoute),
		Wildcard: make(map[string]EdgeRoute),
	}
	for host, r := range s.edgeRoutes {
		if parent, isWild := strings.CutPrefix(host, "*."); isWild && parent != "" {
			snap.Wildcard[parent] = r
		} else {
			snap.Exact[host] = r
		}
	}
	s.edgeSnap.Store(snap)
}

func normalizeHostname(raw string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
}
