package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const (
	terminalWSTicketTTL         = 30 * time.Second
	terminalWSTicketCap         = 4096
	terminalWSReadWaitMS        = 8000
	terminalWSLegacyPollDelay   = 250 * time.Millisecond
	terminalWSCallTimeout       = 18 * time.Second
	terminalWSWriteTimeout      = 10 * time.Second
	terminalWSPingInterval      = 20 * time.Second
	terminalWSMaxMessageBytes   = 128 * 1024
	terminalWSInputChunkBytes   = 32 * 1024
	terminalWSFlowHighWaterByte = 512 * 1024
	terminalWSFlowPauseMax      = 1000 * time.Millisecond
)

// 1-byte binary frame headers aligned with ttyd / Teleport conventions:
//
//	0x00: raw UTF-8 terminal stdin (C->S) / stdout (S->C)
//	0x01: resize JSON {"cols":N,"rows":M} (C->S)
//	0x02: heartbeat ping/pong (bidirectional)
//	0x03: flow-control ack {"ack":bytes} (C->S) / cursor update {"cursor":N} (S->C)
//	0x04: control/lifecycle JSON {"type":"ready"|"exit"|"error"|"truncated",...} (S->C)
const (
	terminalWSFrameData    byte = 0x00
	terminalWSFrameResize  byte = 0x01
	terminalWSFramePing    byte = 0x02
	terminalWSFrameAck     byte = 0x03
	terminalWSFrameControl byte = 0x04
)

type terminalWSTicket struct {
	auth      TokenAuth
	cluster   string
	instance  string
	sessionID string
	term      string
	cursor    int64
	cols      int
	rows      int
	replay    bool
	expiresAt time.Time
}

type terminalWSTicketRequest struct {
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
	SessionID string `json:"session_id"`
	Term      string `json:"term,omitempty"`
	Cursor    int64  `json:"cursor,omitempty"`
	Cols      int    `json:"cols,omitempty"`
	Rows      int    `json:"rows,omitempty"`
	Replay    bool   `json:"replay,omitempty"`
}

type terminalWSTicketResponse struct {
	Ticket           string `json:"ticket"`
	ExpiresInSeconds int    `json:"expires_in_seconds"`
	WSPath           string `json:"ws_path"`
}

type terminalToolResultPayload struct {
	OK        bool                   `json:"ok"`
	Term      string                 `json:"term"`
	Cursor    int64                  `json:"cursor"`
	Data      string                 `json:"data"`
	Alive     *bool                  `json:"alive"`
	Exit      int                    `json:"exit"`
	Truncated bool                   `json:"truncated"`
	Cwd       string                 `json:"cwd"`
	Features  map[string]interface{} `json:"features"`
}

type terminalWSHandler struct {
	hub     *GatewayHub
	mu      sync.Mutex
	tickets map[string]terminalWSTicket
	nowFn   func() time.Time
}

func newTerminalWSHandler(h *GatewayHub) *terminalWSHandler {
	return &terminalWSHandler{
		hub:     h,
		tickets: make(map[string]terminalWSTicket),
		nowFn:   time.Now,
	}
}

func (h *terminalWSHandler) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *terminalWSHandler) issueTicket(t terminalWSTicket) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	now := h.now()
	t.expiresAt = now.Add(terminalWSTicketTTL)

	h.mu.Lock()
	defer h.mu.Unlock()
	for k, existing := range h.tickets {
		if now.After(existing.expiresAt) {
			delete(h.tickets, k)
		}
	}
	if len(h.tickets) >= terminalWSTicketCap {
		return "", errors.New("terminal_ws_ticket_capacity_exceeded")
	}
	h.tickets[token] = t
	return token, nil
}

func (h *terminalWSHandler) consumeTicket(token string) (terminalWSTicket, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return terminalWSTicket{}, false
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tickets[token]
	if !ok {
		return terminalWSTicket{}, false
	}
	delete(h.tickets, token)
	if now.After(t.expiresAt) {
		return terminalWSTicket{}, false
	}
	return t, true
}

func validateTerminalWSOrigin(r *http.Request) bool {
	if agentserver.CheckWebSocketOrigin(r) {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if r.TLS != nil && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	reqHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if reqHost == "" {
		return false
	}
	if idx := strings.Index(reqHost, ","); idx >= 0 {
		reqHost = strings.TrimSpace(reqHost[:idx])
	}
	return strings.EqualFold(u.Host, reqHost)
}

func clampTerminalDims(cols, rows int) (int, int) {
	if cols < 1 || cols > 500 {
		cols = 80
	}
	if rows < 1 || rows > 200 {
		rows = 24
	}
	return cols, rows
}

// HandleTicket serves POST /v1/terminal/ws-ticket.
// Issues a 30-second single-use ticket bound to the authenticated user and authorized target
// so browsers never place long-lived Bearer tokens in WebSocket URLs.
func (h *terminalWSHandler) HandleTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.hub.authenticateUser(r)
	if err != nil {
		h.hub.writeUserAuthError(w, r, err)
		return
	}

	var req terminalWSTicketRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "invalid JSON body",
		})
		return
	}
	cluster := strings.TrimSpace(req.Cluster)
	instance := strings.TrimSpace(req.Instance)
	sessionID := strings.TrimSpace(req.SessionID)
	term := strings.TrimSpace(req.Term)
	if cluster == "" || instance == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "target_required",
			Code:    "target_required",
			Message: "cluster and instance are required",
		})
		return
	}
	if err := agentserver.ValidateSession(sessionID); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_session",
			Code:    "invalid_session",
			Message: err.Error(),
		})
		return
	}
	if req.Cursor < 0 {
		req.Cursor = 0
	}
	if h.hub.targetStore == nil || !h.hub.targetStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:   "target_forbidden",
			Code:    "target_forbidden",
			Message: "当前账号无权操作该目标。",
		})
		return
	}

	cols, rows := clampTerminalDims(req.Cols, req.Rows)
	token, err := h.issueTicket(terminalWSTicket{
		auth:      auth,
		cluster:   cluster,
		instance:  instance,
		sessionID: sessionID,
		term:      term,
		cursor:    req.Cursor,
		cols:      cols,
		rows:      rows,
		replay:    req.Replay,
	})
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:   "ticket_issue_failed",
			Code:    "ticket_issue_failed",
			Message: err.Error(),
		})
		return
	}
	agentserver.WriteJSONHTTP(w, terminalWSTicketResponse{
		Ticket:           token,
		ExpiresInSeconds: int(terminalWSTicketTTL / time.Second),
		WSPath:           "/v1/terminal/ws",
	})
}

func decodeTerminalWSToolResult(raw string) (terminalToolResultPayload, error) {
	var p terminalToolResultPayload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &p); err != nil {
		return p, fmt.Errorf("invalid terminal tool payload: %w", err)
	}
	return p, nil
}

// HandleWS serves GET /v1/terminal/ws?ticket=<single-use-ticket>.
// Upgrades to a binary WebSocket stream that bridges directly to the target Agent's
// doops_terminal PTY over the audited Gateway tunnel.
func (h *terminalWSHandler) HandleWS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	ticket, ok := h.consumeTicket(r.URL.Query().Get("ticket"))
	if !ok {
		agentserver.WriteDoopsError(w, http.StatusUnauthorized, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_terminal_ticket",
			Code:    "invalid_terminal_ticket",
			Message: "终端连接凭证无效或已过期，请重连。",
		})
		return
	}
	if h.hub.targetStore == nil || !h.hub.targetStore.UserCanUseTarget(ticket.auth.UserID, ticket.cluster, ticket.instance) {
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:   "target_forbidden",
			Code:    "target_forbidden",
			Message: "当前账号无权操作该目标。",
		})
		return
	}
	// Resolve the WS upgrade's real client IP. Promote it when the ticket IP
	// was empty or an internal BFF/loopback address; audit mismatches across
	// distinct public IPs while remaining dual-stack compatible.
	wsClientIP := requestClientIP(r, h.hub.opts.ConsoleForwardSecret, time.Now().UTC())
	if wsClientIP != "" {
		if ticket.auth.ClientIP == "" || isPrivateOrLoopbackIP(ticket.auth.ClientIP) {
			ticket.auth.ClientIP = wsClientIP
		} else if !isPrivateOrLoopbackIP(wsClientIP) && wsClientIP != ticket.auth.ClientIP {
			log.Printf("[gateway] terminal_ws_ip_mismatch: user=%s target=%s/%s ticket_ip=%s ws_ip=%s",
				ticket.auth.UserID, ticket.cluster, ticket.instance, ticket.auth.ClientIP, wsClientIP)
			if h.hub.runtimeStore != nil {
				now := time.Now().UTC()
				if warnID, auditErr := h.hub.runtimeStore.StartAudit(AuditEvent{
					Cluster:        ticket.cluster,
					Instance:       ticket.instance,
					Action:         GatewayAction("terminal:ip_mismatch"),
					Session:        ticket.sessionID,
					CommandSummary: fmt.Sprintf("terminal:ip_mismatch ticket_ip=%s ws_ip=%s", ticket.auth.ClientIP, wsClientIP),
					StartedAt:      now,
				}.withAuth(ticket.auth)); auditErr == nil {
					_ = h.hub.runtimeStore.FinishAudit(warnID, AuditFinish{
						Status:  "warning",
						Error:   "ticket_ip_mismatch",
						EndedAt: now,
					})
				}
			}
		}
	}

	upgrader := websocket.Upgrader{
		ReadBufferSize:  32 * 1024,
		WriteBufferSize: 64 * 1024,
		CheckOrigin:     validateTerminalWSOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(terminalWSMaxMessageBytes)

	var writeMu sync.Mutex
	writeFrame := func(frameType byte, payload []byte) error {
		buf := make([]byte, 1+len(payload))
		buf[0] = frameType
		copy(buf[1:], payload)
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(terminalWSWriteTimeout))
		return conn.WriteMessage(websocket.BinaryMessage, buf)
	}
	writeControl := func(msg map[string]interface{}) error {
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		return writeFrame(terminalWSFrameControl, b)
	}

	ctx, cancel := context.WithCancel(contextWithInternalAuditAuth(r.Context(), ticket.auth))
	defer cancel()

	// Register an authenticated terminal audit token stamped with Gateway's
	// immutable TokenAuth so the Agent can emit terminal:exec child audits via
	// gateway/audit/subcommand without ever trusting Agent-supplied user/IP.
	termAuditToken := registerInventorySearchSessionWithAudit(
		ticket.auth, tunnelKey(ticket.cluster, ticket.instance), ticket.sessionID, 0, ticket.term, "terminal", 24*time.Hour,
	)
	defer unregisterInventorySearchSession(termAuditToken)

	// relayAgentTerminalFrame dispatches doops_terminal I/O frames directly over
	// the live Agent tunnel without writing a per-frame audit_events row (avoiding
	// the 8s op=read poll flood and per-keystroke audit_event_seq contention).
	// Session lifecycle (terminal:open / terminal:close) and semantic executed
	// commands (terminal:exec via gateway/audit/subcommand) are audited cleanly.
	callTerminal := func(args map[string]interface{}, auditToken string) (terminalToolResultPayload, error) {
		args["session_id"] = ticket.sessionID
		callCtx, callCancel := context.WithTimeout(ctx, terminalWSCallTimeout)
		defer callCancel()
		return relayAgentTerminalFrame(callCtx, h.hub, ticket.cluster, ticket.instance, args, auditToken, ticket.auth.UserID)
	}

	// 1. Open or resume the PTY session on the target Agent.
	var (
		termID     = ticket.term
		resumed    = ticket.term != ""
		cursor     = ticket.cursor
		cwd        string
		features   map[string]interface{}
		initData   []byte
		openedAt   = time.Now().UTC()
		bytesIn    int64
		bytesOut   int64
		exitCode   *int
		closeAudit = false
	)
	if termID != "" {
		readCursor := cursor
		if ticket.replay {
			readCursor = 0
		}
		probe, probeErr := callTerminal(map[string]interface{}{
			"op":     "read",
			"term":   termID,
			"cursor": readCursor,
		}, termAuditToken)
		if probeErr != nil {
			_ = writeControl(map[string]interface{}{"type": "error", "error": probeErr.Error()})
			return
		}
		if probe.Alive != nil && !*probe.Alive {
			_ = writeControl(map[string]interface{}{"type": "exit", "exit": probe.Exit, "cursor": probe.Cursor})
			return
		}
		cursor = probe.Cursor
		cwd = probe.Cwd
		features = probe.Features
		if probe.Truncated {
			_ = writeControl(map[string]interface{}{"type": "truncated"})
		}
		if probe.Data != "" {
			if decoded, decErr := base64.StdEncoding.DecodeString(probe.Data); decErr == nil {
				initData = decoded
			}
		}
	} else {
		opened, openErr := callTerminal(map[string]interface{}{
			"op":   "open",
			"cols": ticket.cols,
			"rows": ticket.rows,
		}, termAuditToken)
		if openErr != nil {
			_ = writeControl(map[string]interface{}{"type": "error", "error": openErr.Error()})
			return
		}
		if strings.TrimSpace(opened.Term) == "" {
			_ = writeControl(map[string]interface{}{"type": "error", "error": "Agent 没有返回终端句柄"})
			return
		}
		termID = opened.Term
		cursor = opened.Cursor
		cwd = opened.Cwd
		features = opened.Features
	}

	targetHost := ""
	if h.hub != nil && h.hub.registry != nil {
		if liveAgent := h.hub.registry.Get(ticket.cluster, ticket.instance); liveAgent != nil {
			targetHost = liveAgent.Hostname
		}
	}
	if h.hub != nil && h.hub.runtimeStore != nil {
		openSummary := fmt.Sprintf("terminal:open term=%s", termID)
		if resumed {
			openSummary += " resume=true"
		}
		if targetHost != "" {
			openSummary += " host=" + targetHost
		}
		if openAuditID, auditErr := h.hub.runtimeStore.StartAudit(AuditEvent{
			Cluster:        ticket.cluster,
			Instance:       ticket.instance,
			Action:         GatewayAction("terminal:open"),
			Session:        ticket.sessionID,
			CorrelationID:  termID,
			CommandSummary: openSummary,
			StartedAt:      openedAt,
		}.withAuth(ticket.auth)); auditErr == nil {
			_ = h.hub.runtimeStore.FinishAudit(openAuditID, AuditFinish{
				Status:  "success",
				EndedAt: time.Now().UTC(),
			})
			closeAudit = true
		}
	}
	var bytesMu sync.Mutex
	defer func() {
		if !closeAudit || h.hub == nil || h.hub.runtimeStore == nil {
			return
		}
		closedAt := time.Now().UTC()
		bytesMu.Lock()
		inTotal, outTotal := bytesIn, bytesOut
		codePtr := exitCode
		bytesMu.Unlock()
		dur := closedAt.Sub(openedAt).Round(time.Millisecond)
		closeSummary := fmt.Sprintf("terminal:close term=%s duration=%s", termID, dur)
		if targetHost != "" {
			closeSummary += " host=" + targetHost
		}
		if codePtr != nil {
			closeSummary += fmt.Sprintf(" exit=%d", *codePtr)
		}
		if closeAuditID, auditErr := h.hub.runtimeStore.StartAudit(AuditEvent{
			Cluster:        ticket.cluster,
			Instance:       ticket.instance,
			Action:         GatewayAction("terminal:close"),
			Session:        ticket.sessionID,
			CorrelationID:  termID,
			CommandSummary: closeSummary,
			StartedAt:      closedAt,
		}.withAuth(ticket.auth)); auditErr == nil {
			_ = h.hub.runtimeStore.FinishAudit(closeAuditID, AuditFinish{
				Status:   "success",
				BytesIn:  inTotal,
				BytesOut: outTotal,
				EndedAt:  closedAt,
			})
		}
	}()

	if err := writeControl(map[string]interface{}{
		"type":     "ready",
		"term":     termID,
		"cursor":   cursor,
		"cwd":      cwd,
		"features": features,
	}); err != nil {
		return
	}
	if len(initData) > 0 {
		if err := writeFrame(terminalWSFrameData, initData); err != nil {
			return
		}
	}

	// Flow-control state: tracks bytes sent to browser that have not been acked via 0x03.
	var (
		flowMu       sync.Mutex
		unackedBytes int64
		flowNotify   = make(chan struct{}, 1)
	)
	signalFlow := func() {
		select {
		case flowNotify <- struct{}{}:
		default:
		}
	}

	// 2. PTY stdout reader goroutine (Agent -> Browser).
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		longPoll := false
		if features != nil {
			if lp, ok := features["long_poll"].(bool); ok && lp {
				longPoll = true
			}
		}
		for {
			if ctx.Err() != nil {
				return
			}
			// Backpressure: pause PTY reads briefly if browser unacked window exceeds high-water mark.
			flowMu.Lock()
			overHighWater := unackedBytes >= terminalWSFlowHighWaterByte
			flowMu.Unlock()
			if overHighWater {
				pauseTimer := time.NewTimer(terminalWSFlowPauseMax)
				select {
				case <-ctx.Done():
					pauseTimer.Stop()
					return
				case <-flowNotify:
					pauseTimer.Stop()
				case <-pauseTimer.C:
				}
			}

			startedAt := time.Now()
			payload, readErr := callTerminal(map[string]interface{}{
				"op":      "read",
				"term":    termID,
				"cursor":  cursor,
				"wait_ms": terminalWSReadWaitMS,
			}, "")
			if readErr != nil {
				if ctx.Err() == nil {
					_ = writeControl(map[string]interface{}{"type": "error", "error": readErr.Error()})
					cancel()
				}
				return
			}
			if payload.Features != nil {
				if lp, ok := payload.Features["long_poll"].(bool); ok && lp {
					longPoll = true
				}
			}
			if payload.Truncated {
				if err := writeControl(map[string]interface{}{"type": "truncated"}); err != nil {
					cancel()
					return
				}
			}
			if payload.Cursor > cursor {
				cursor = payload.Cursor
			}
			if payload.Data != "" {
				decoded, decErr := base64.StdEncoding.DecodeString(payload.Data)
				if decErr == nil && len(decoded) > 0 {
					if err := writeFrame(terminalWSFrameData, decoded); err != nil {
						cancel()
						return
					}
					bytesMu.Lock()
					bytesOut += int64(len(decoded))
					bytesMu.Unlock()
					flowMu.Lock()
					unackedBytes += int64(len(decoded))
					flowMu.Unlock()
					if curBytes, mErr := json.Marshal(map[string]interface{}{"cursor": cursor}); mErr == nil {
						_ = writeFrame(terminalWSFrameAck, curBytes)
					}
				}
			}
			if payload.Alive != nil && !*payload.Alive {
				code := payload.Exit
				bytesMu.Lock()
				exitCode = &code
				bytesMu.Unlock()
				_ = writeControl(map[string]interface{}{"type": "exit", "exit": payload.Exit, "cursor": cursor})
				cancel()
				return
			}
			if payload.Data == "" && !longPoll && time.Since(startedAt) < terminalWSLegacyPollDelay {
				sleepTimer := time.NewTimer(terminalWSLegacyPollDelay)
				select {
				case <-ctx.Done():
					sleepTimer.Stop()
					return
				case <-sleepTimer.C:
				}
			}
		}
	}()

	// 3. Keepalive heartbeat goroutine (uses time.NewTimer, never leaks).
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		timer := time.NewTimer(terminalWSPingInterval)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := writeFrame(terminalWSFramePing, nil); err != nil {
					cancel()
					return
				}
				timer.Reset(terminalWSPingInterval)
			}
		}
	}()

	// 4. Browser -> Agent input & control loop.
	lastAuthCheck := time.Now()
	for {
		msgType, msg, readErr := conn.ReadMessage()
		if readErr != nil {
			cancel()
			break
		}
		if len(msg) == 0 {
			continue
		}
		if msgType != websocket.BinaryMessage && msgType != websocket.TextMessage {
			continue
		}
		frameType := msg[0]
		body := msg[1:]
		switch frameType {
		case terminalWSFrameData:
			if len(body) == 0 {
				continue
			}
			if time.Since(lastAuthCheck) >= 10*time.Second {
				lastAuthCheck = time.Now()
				if (h.hub.credentialStore != nil && h.hub.credentialStore.validateUserTokenAuth(ticket.auth) != nil) ||
					(h.hub.targetStore != nil && !h.hub.targetStore.UserCanUseTarget(ticket.auth.UserID, ticket.cluster, ticket.instance)) {
					_ = writeControl(map[string]interface{}{"type": "error", "error": "session_revoked"})
					cancel()
					break
				}
			}
			bytesMu.Lock()
			bytesIn += int64(len(body))
			bytesMu.Unlock()
			for offset := 0; offset < len(body); offset += terminalWSInputChunkBytes {
				end := offset + terminalWSInputChunkBytes
				if end > len(body) {
					end = len(body)
				}
				encoded := base64.StdEncoding.EncodeToString(body[offset:end])
				if _, err := callTerminal(map[string]interface{}{
					"op":   "input",
					"term": termID,
					"data": encoded,
				}, ""); err != nil {
					_ = writeControl(map[string]interface{}{"type": "error", "error": err.Error()})
					cancel()
					break
				}
			}
		case terminalWSFrameResize:
			var sz struct {
				Cols int `json:"cols"`
				Rows int `json:"rows"`
			}
			if json.Unmarshal(body, &sz) == nil && sz.Cols > 0 && sz.Rows > 0 {
				c, rw := clampTerminalDims(sz.Cols, sz.Rows)
				_, _ = callTerminal(map[string]interface{}{
					"op":   "resize",
					"term": termID,
					"cols": c,
					"rows": rw,
				}, "")
			}
		case terminalWSFramePing:
			_ = writeFrame(terminalWSFramePing, body)
		case terminalWSFrameAck:
			var ack struct {
				Ack int64 `json:"ack"`
			}
			if json.Unmarshal(body, &ack) == nil && ack.Ack > 0 {
				flowMu.Lock()
				unackedBytes -= ack.Ack
				if unackedBytes < 0 {
					unackedBytes = 0
				}
				flowMu.Unlock()
				signalFlow()
			}
		}
	}

	<-readerDone
	<-heartbeatDone
}

// relayAgentTerminalFrame sends one doops_terminal tools/call directly over the
// live Agent WebSocket without generating an audit_events row per poll/keystroke.
func relayAgentTerminalFrame(
	ctx context.Context,
	hub *GatewayHub,
	cluster, instance string,
	args map[string]interface{},
	auditToken, auditUserID string,
) (terminalToolResultPayload, error) {
	if hub == nil || hub.registry == nil {
		return terminalToolResultPayload{}, fmt.Errorf("target offline: %s/%s", cluster, instance)
	}
	if hub.IsDraining() {
		return terminalToolResultPayload{}, fmt.Errorf("gateway_draining: the Gateway is restarting")
	}
	agent := hub.registry.Wait(ctx, cluster, instance, hub.opts.TargetReconnectGrace)
	if agent == nil || agent.Cluster != cluster || agent.Instance != instance {
		return terminalToolResultPayload{}, fmt.Errorf("target offline: %s/%s", cluster, instance)
	}
	rawArgs, err := json.Marshal(args)
	if err != nil {
		return terminalToolResultPayload{}, fmt.Errorf("invalid terminal args: %w", err)
	}
	var out strings.Builder
	relayErr := agent.relayToolCall(ctx, api.ToolCallParams{
		Name:        "doops_terminal",
		Arguments:   rawArgs,
		SearchToken: auditToken,
		AuditUserID: auditUserID,
	}, terminalWSCallTimeout, func(msg gatewayWSMessage) error {
		if _, ok := msg.Parsed["id"]; !ok {
			return nil
		}
		if result, ok := msg.Parsed["result"].(map[string]interface{}); ok {
			text := resultContentText(result)
			isErr := false
			if rawErr, exists := result["isError"]; exists && fmt.Sprintf("%v", rawErr) == "true" {
				isErr = true
			}
			if text != "" {
				out.WriteString(text)
			}
			if isErr {
				if text != "" {
					return errors.New(agentserver.SanitizeSecretText(text))
				}
				return errors.New("terminal_tool_error")
			}
		} else if rpcErr, ok := msg.Parsed["error"]; ok && rpcErr != nil {
			if detail, ok := rpcErr.(map[string]interface{}); ok {
				if msgText := agentserver.StringField(detail, "message"); msgText != "" {
					return errors.New(agentserver.SanitizeSecretText(msgText))
				}
			}
			return fmt.Errorf("%v", rpcErr)
		}
		return nil
	})
	if relayErr != nil {
		return terminalToolResultPayload{}, relayErr
	}
	return decodeTerminalWSToolResult(out.String())
}
