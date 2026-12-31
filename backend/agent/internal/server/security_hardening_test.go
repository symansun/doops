package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memorySecurityAuditStore struct {
	mu       sync.Mutex
	audits   []AuditEvent
	finishes map[int64]AuditFinish
	nextID   int64
	enroll   AgentEnrollment
}

func (m *memorySecurityAuditStore) MarkAllAgentsOffline() error             { return nil }
func (m *memorySecurityAuditStore) ListAgentStatus() ([]AgentStatus, error) { return nil, nil }
func (m *memorySecurityAuditStore) TargetHasActiveAgentEnrollment(string, string) (bool, error) {
	return true, nil
}
func (m *memorySecurityAuditStore) ConfirmAgentEnrollment(string) error { return nil }
func (m *memorySecurityAuditStore) VerifyAgentEnrollment(token, cluster, instance string) (AgentEnrollment, error) {
	if token == "dga_aen_synthetic_valid_probe_token_0123456789abcdef" && cluster == "qa-cluster" && instance == "admin" {
		return m.enroll, nil
	}
	return AgentEnrollment{}, ErrUnauthorized
}
func (m *memorySecurityAuditStore) MarkAgentOnline(AgentStatus) error { return nil }
func (m *memorySecurityAuditStore) MarkAgentOffline(string, string, uint64, time.Time) error {
	return nil
}
func (m *memorySecurityAuditStore) TouchAgentsContext(context.Context, []AgentHeartbeatUpdate) error {
	return nil
}
func (m *memorySecurityAuditStore) RecordPlatformLoadSample(PlatformLoadSample) error { return nil }
func (m *memorySecurityAuditStore) UserCanUseTarget(string, string, string) bool      { return false }
func (m *memorySecurityAuditStore) UserIsPlatformAdmin(string) bool                   { return false }
func (m *memorySecurityAuditStore) StartAudit(ev AuditEvent) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	ev.ID = m.nextID
	m.audits = append(m.audits, ev)
	return ev.ID, nil
}
func (m *memorySecurityAuditStore) FinishAudit(id int64, fin AuditFinish) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.finishes == nil {
		m.finishes = make(map[int64]AuditFinish)
	}
	m.finishes[id] = fin
	return nil
}

func TestAgentConnectNonWebSocketProbeIsAudited(t *testing.T) {
	store := &memorySecurityAuditStore{
		enroll: AgentEnrollment{ID: "enr_1", Cluster: "qa-cluster", Instance: "admin"},
	}
	reg, err := NewAgentRegistry(store)
	if err != nil {
		t.Fatalf("NewAgentRegistry: %v", err)
	}
	handler := NewAgentRegistrationHandler(reg, 10*time.Second, newGatewayMessageBudget(1024), false)
	handler.securityAudit = newSecurityAuditLimiter(time.Minute, 10, 64)

	// Plain HTTP GET (no WebSocket Upgrade) with a valid enrollment token must
	// still record an audit event so token-oracle probes cannot stay invisible.
	req := httptest.NewRequest(http.MethodGet, "/v1/agent/connect?cluster=qa-cluster&instance=admin", nil)
	req.RemoteAddr = "198.51.100.88:54321"
	req.Header.Set("Authorization", "Bearer dga_aen_synthetic_valid_probe_token_0123456789abcdef")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plain HTTP GET /v1/agent/connect = %d, want 400", rec.Code)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.audits) != 1 {
		t.Fatalf("expected 1 audit event for non-WS probe, got %d", len(store.audits))
	}
	ev := store.audits[0]
	fin := store.finishes[ev.ID]
	if ev.Action != ActionAgentConnectRejected || fin.Error != "agent_connect_upgrade_failed" {
		t.Fatalf("unexpected audit event: action=%q err=%q", ev.Action, fin.Error)
	}
	if ev.Cluster != "qa-cluster" || ev.Instance != "admin" || ev.ClientIP != "198.51.100.88" {
		t.Fatalf("unexpected audit metadata: %+v", ev)
	}
}

func TestAgentSessionReplacedFromDifferentRemoteAuditsAndNotifies(t *testing.T) {
	store := &memorySecurityAuditStore{}
	reg, err := NewAgentRegistry(store)
	if err != nil {
		t.Fatalf("NewAgentRegistry: %v", err)
	}
	var notified []string
	reg.onSessionReplaced = func(cluster, instance, oldRemote, newRemote string) {
		notified = append(notified, cluster+"/"+instance+":"+oldRemote+"->"+newRemote)
	}

	// Register initial online agent from IP A.
	a1 := &GatewayAgent{
		Key:       "qa-cluster/admin",
		Cluster:   "qa-cluster",
		Instance:  "admin",
		RuntimeID: "rt-1",
		Remote:    "10.0.0.10",
	}
	if err := reg.RegisterWithEnrollment(a1, "enr_1"); err != nil {
		t.Fatalf("register initial agent: %v", err)
	}

	// Replacing from the same IP (normal reconnect) must not trigger takeover alert.
	aSame := &GatewayAgent{
		Key:       "qa-cluster/admin",
		Cluster:   "qa-cluster",
		Instance:  "admin",
		RuntimeID: "rt-1b",
		Remote:    "10.0.0.10",
	}
	if err := reg.RegisterWithEnrollment(aSame, "enr_1"); err != nil {
		t.Fatalf("register same-IP reconnect: %v", err)
	}
	if len(notified) != 0 {
		t.Fatalf("same-IP reconnect must not trigger takeover alert, got %v", notified)
	}

	// Simulate an attacker / rogue agent replacing the live session from IP B.
	a2 := &GatewayAgent{
		Key:       "qa-cluster/admin",
		Cluster:   "qa-cluster",
		Instance:  "admin",
		RuntimeID: "rt-2",
		Remote:    "203.0.113.77",
	}
	if err := reg.RegisterWithEnrollment(a2, "enr_1"); err != nil {
		t.Fatalf("register replacing agent: %v", err)
	}
	if len(notified) != 1 || notified[0] != "qa-cluster/admin:10.0.0.10->203.0.113.77" {
		t.Fatalf("expected takeover notification, got %v", notified)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.audits) != 1 || store.audits[0].Action != "agent:session_replaced" || store.audits[0].ClientIP != "203.0.113.77" {
		t.Fatalf("unexpected takeover audit events: %+v", store.audits)
	}
	if got := webhookActionDisplayLabel("agent:session_replaced"); !strings.Contains(got, "接替") {
		t.Fatalf("unexpected display label for agent:session_replaced: %q", got)
	}
	if got := webhookActionDisplayLabel("agent:connect_rejected"); !strings.Contains(got, "被拒") {
		t.Fatalf("unexpected display label for agent:connect_rejected: %q", got)
	}
}

func TestDoSqlPluginManifestValidatesStrictly(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "..", "..", "plugins", "dosql", "plugin.yaml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	manifest, _, err := parseSkillUIManifestYAML("dosql", string(raw))
	if err != nil {
		t.Fatalf("plugins/dosql/plugin.yaml failed strict Gateway validation: %v", err)
	}
	if manifest == nil || manifest.MCPServer == nil || manifest.MCPServer.Slug != "dosql" {
		t.Fatalf("unexpected parsed dosql manifest: %+v", manifest)
	}
	if len(manifest.MCPServer.ReadTools) != 5 || len(manifest.MCPServer.ApplyTools) != 2 {
		t.Fatalf("unexpected dosql MCP tool split: read=%v apply=%v", manifest.MCPServer.ReadTools, manifest.MCPServer.ApplyTools)
	}
}
