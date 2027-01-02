package hub

import (
	"context"
	"sync"
	"time"

	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

const maxSessionsPerTunnel = 8

type SessionEntry struct {
	Session     *mux.Session
	TunnelID    string
	TenantID    string
	OwnerID     string
	ConnectedAt time.Time
}

type TunnelStatus struct {
	TunnelID      string             `json:"tunnelId"`
	Connected     bool               `json:"connected"`
	SessionCount  int                `json:"sessionCount"`
	ActiveStreams int64              `json:"activeStreams"`
	InflightBytes int64              `json:"inflightBytes"`
	ConnectedAt   *time.Time         `json:"connectedAt,omitempty"`
	Ports         []mux.DetectedPort `json:"ports"`
}

// Hub manages active agent tunnel sessions across all tunnelIds, supporting
// multi-WS least-loaded selection (from doops-edge) and reconnect grace waiting.
type Hub struct {
	mu           sync.RWMutex
	sessions     map[string][]*SessionEntry
	ports        map[string][]mux.DetectedPort
	waiters      map[string][]chan struct{}
	lastActivity map[string]time.Time
}

func New() *Hub {
	return &Hub{
		sessions:     make(map[string][]*SessionEntry),
		ports:        make(map[string][]mux.DetectedPort),
		waiters:      make(map[string][]chan struct{}),
		lastActivity: make(map[string]time.Time),
	}
}

func (h *Hub) Register(entry *SessionEntry) {
	h.mu.Lock()
	list := h.sessions[entry.TunnelID]
	// Prune closed entries and enforce per-tunnel session cap.
	alive := make([]*SessionEntry, 0, len(list)+1)
	for _, existing := range list {
		if !existing.Session.IsClosed() {
			alive = append(alive, existing)
		}
	}
	if len(alive) >= maxSessionsPerTunnel {
		oldest := alive[0]
		alive = alive[1:]
		go oldest.Session.Close()
	}
	alive = append(alive, entry)
	h.sessions[entry.TunnelID] = alive

	waiters := h.waiters[entry.TunnelID]
	delete(h.waiters, entry.TunnelID)
	h.mu.Unlock()

	for _, ch := range waiters {
		close(ch)
	}
}

func (h *Hub) Unregister(entry *SessionEntry) {
	h.mu.Lock()
	list := h.sessions[entry.TunnelID]
	kept := make([]*SessionEntry, 0, len(list))
	for _, item := range list {
		if item != entry && !item.Session.IsClosed() {
			kept = append(kept, item)
		}
	}
	if len(kept) == 0 {
		delete(h.sessions, entry.TunnelID)
		delete(h.ports, entry.TunnelID)
		delete(h.lastActivity, entry.TunnelID)
	} else {
		h.sessions[entry.TunnelID] = kept
	}
	h.mu.Unlock()
}

func (h *Hub) UpdatePorts(tunnelID string, ports []mux.DetectedPort) {
	copied := make([]mux.DetectedPort, len(ports))
	copy(copied, ports)
	h.mu.Lock()
	h.ports[tunnelID] = copied
	h.mu.Unlock()
}

// SelectLeastLoaded picks the connected session for tunnelID with the lowest
// in-flight queued byte count (avoiding piling requests onto a bulk-download WS).
func (h *Hub) SelectLeastLoaded(tunnelID string) *SessionEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	list := h.sessions[tunnelID]
	var best *SessionEntry
	var bestBytes int64
	for _, item := range list {
		if item.Session.IsClosed() {
			continue
		}
		b := item.Session.InflightBytes()
		if best == nil || b < bestBytes {
			best = item
			bestBytes = b
		}
	}
	return best
}

// WaitForSession returns an active session immediately or waits up to grace for reconnect.
func (h *Hub) WaitForSession(ctx context.Context, tunnelID string, grace time.Duration) *SessionEntry {
	if entry := h.SelectLeastLoaded(tunnelID); entry != nil {
		return entry
	}
	if grace <= 0 {
		return nil
	}
	waitCh := make(chan struct{})
	h.mu.Lock()
	if entry := h.selectLeastLoadedLocked(tunnelID); entry != nil {
		h.mu.Unlock()
		return entry
	}
	h.waiters[tunnelID] = append(h.waiters[tunnelID], waitCh)
	h.mu.Unlock()

	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-waitCh:
		return h.SelectLeastLoaded(tunnelID)
	case <-timer.C:
		return h.SelectLeastLoaded(tunnelID)
	case <-ctx.Done():
		return nil
	}
}

func (h *Hub) selectLeastLoadedLocked(tunnelID string) *SessionEntry {
	var best *SessionEntry
	var bestBytes int64
	for _, item := range h.sessions[tunnelID] {
		if item.Session.IsClosed() {
			continue
		}
		b := item.Session.InflightBytes()
		if best == nil || b < bestBytes {
			best = item
			bestBytes = b
		}
	}
	return best
}

func (h *Hub) DisconnectTunnel(tunnelID string) int {
	h.mu.Lock()
	list := h.sessions[tunnelID]
	delete(h.sessions, tunnelID)
	delete(h.ports, tunnelID)
	delete(h.lastActivity, tunnelID)
	h.mu.Unlock()
	for _, item := range list {
		item.Session.Close()
	}
	return len(list)
}

// TouchActivity records real preview traffic for tunnelID so upstream idle
// reapers keep actively browsed containers and sandboxes alive.
func (h *Hub) TouchActivity(tunnelID string, now time.Time) {
	if tunnelID == "" {
		return
	}
	h.mu.Lock()
	if prev, ok := h.lastActivity[tunnelID]; !ok || now.After(prev) {
		h.lastActivity[tunnelID] = now.UTC()
	}
	h.mu.Unlock()
}

// ActivitySnapshot returns the latest recorded preview traffic timestamps per active tunnel.
func (h *Hub) ActivitySnapshot() map[string]time.Time {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]time.Time, len(h.lastActivity))
	for id, ts := range h.lastActivity {
		if len(h.sessions[id]) > 0 {
			out[id] = ts
		}
	}
	return out
}

func (h *Hub) Status(tunnelID string) TunnelStatus {
	h.mu.RLock()
	defer h.mu.RUnlock()
	list := h.sessions[tunnelID]
	st := TunnelStatus{
		TunnelID: tunnelID,
		Ports:    append([]mux.DetectedPort(nil), h.ports[tunnelID]...),
	}
	if st.Ports == nil {
		st.Ports = []mux.DetectedPort{}
	}
	var earliest time.Time
	for _, item := range list {
		if item.Session.IsClosed() {
			continue
		}
		st.Connected = true
		st.SessionCount++
		st.ActiveStreams += item.Session.ActiveStreams()
		st.InflightBytes += item.Session.InflightBytes()
		if earliest.IsZero() || item.ConnectedAt.Before(earliest) {
			earliest = item.ConnectedAt
		}
	}
	if !earliest.IsZero() {
		t := earliest
		st.ConnectedAt = &t
	}
	return st
}

func (h *Hub) Totals() (tunnels int, sessions int, activeStreams int64) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, list := range h.sessions {
		aliveInTunnel := 0
		for _, item := range list {
			if !item.Session.IsClosed() {
				aliveInTunnel++
				sessions++
				activeStreams += item.Session.ActiveStreams()
			}
		}
		if aliveInTunnel > 0 {
			tunnels++
		}
	}
	return tunnels, sessions, activeStreams
}
