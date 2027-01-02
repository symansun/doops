package server

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTerminalWSTicketLifecycleAndSecurityBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	h := newTerminalWSHandler(nil)
	h.nowFn = func() time.Time { return now }

	// 1. Single-use ticket can be consumed once and replay is rejected.
	tok, err := h.issueTicket(terminalWSTicket{
		auth:      TokenAuth{UserID: "usr_alice"},
		cluster:   "cluster-a",
		instance:  "node-a",
		sessionID: "sess-ws-1",
		cols:      120,
		rows:      40,
	})
	if err != nil {
		t.Fatalf("issueTicket: %v", err)
	}
	got, ok := h.consumeTicket(tok)
	if !ok || got.auth.UserID != "usr_alice" || got.cols != 120 || got.rows != 40 {
		t.Fatalf("expected valid ticket on first consume, got ok=%v ticket=%+v", ok, got)
	}
	if _, replayOK := h.consumeTicket(tok); replayOK {
		t.Fatalf("expected replayed ticket to be rejected")
	}

	// 2. Expired ticket fails closed.
	tok2, err := h.issueTicket(terminalWSTicket{
		auth:      TokenAuth{UserID: "usr_bob"},
		cluster:   "cluster-a",
		instance:  "node-a",
		sessionID: "sess-ws-2",
	})
	if err != nil {
		t.Fatalf("issueTicket(2): %v", err)
	}
	now = now.Add(terminalWSTicketTTL + time.Second)
	if _, expiredOK := h.consumeTicket(tok2); expiredOK {
		t.Fatalf("expected expired ticket to fail closed")
	}

	// 3. Same-origin check allows matching Host / X-Forwarded-Host and rejects cross-origin.
	reqSame := httptest.NewRequest(http.MethodGet, "https://ops.example.com/v1/terminal/ws", nil)
	reqSame.Host = "ops.example.com"
	reqSame.Header.Set("Origin", "https://ops.example.com")
	if !validateTerminalWSOrigin(reqSame) {
		t.Fatalf("expected same-origin WS request to pass")
	}
	reqCross := httptest.NewRequest(http.MethodGet, "https://ops.example.com/v1/terminal/ws", nil)
	reqCross.Host = "ops.example.com"
	reqCross.Header.Set("Origin", "https://evil.example.net")
	if validateTerminalWSOrigin(reqCross) {
		t.Fatalf("expected cross-origin WS request to be rejected")
	}

	// 4. HandleWS rejects missing/invalid ticket with 401 before upgrade.
	rec := httptest.NewRecorder()
	reqNoTicket := httptest.NewRequest(http.MethodGet, "/v1/terminal/ws?ticket=bogus", nil)
	h.HandleWS(rec, reqNoTicket)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid ticket, got %d body=%s", rec.Code, rec.Body.String())
	}
	var errResp agentserver.DoopsErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || !strings.Contains(errResp.Code, "invalid_terminal_ticket") {
		t.Fatalf("expected invalid_terminal_ticket error payload, got %q", rec.Body.String())
	}
}
