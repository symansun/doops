package agentserver

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	DoagentLiveTurnSchema      = "doops.sh/agent-live-turn/v1"
	AgentTurnMaxBufferedEvents = 4096
	agentTurnMaxBufferedBytes  = 4 * 1024 * 1024 // 4 MiB per live turn
	agentTurnRecentTTL         = 30 * time.Second
	agentTurnMaxRecent         = 16
	agentTurnMaxInstruction    = 64 * 1024
	agentTurnWatcherQueueSize  = 256
)

type agentTurnBufferedEvent struct {
	Seq   int64
	Event NotificationEvent
	Bytes int
}

type agentTurnStatusView struct {
	Active          bool   `json:"active"`
	TurnID          string `json:"turn_id,omitempty"`
	ExecutionID     string `json:"execution_id,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	Instruction     string `json:"instruction,omitempty"`
	IsExtension     bool   `json:"is_extension,omitempty"`
	BufferTruncated bool   `json:"buffer_truncated,omitempty"`
	HasOutputEvents bool   `json:"has_output_events,omitempty"`
	LatestSeq       int64  `json:"latest_seq,omitempty"`
	StartedAt       int64  `json:"started_at,omitempty"`
}

type agentLivePromptTurn struct {
	sessionID   string
	turnID      string
	executionID string
	instruction string
	isExtension bool
	startedAt   time.Time
	cancel      context.CancelFunc
	hub         *agentPromptTurnHub

	done chan struct{}

	mu              sync.Mutex
	events          []agentTurnBufferedEvent
	bufferedBytes   int
	bufferTruncated bool
	hasOutputEvents bool
	latestSeq       int64
	subscribers     map[chan agentTurnBufferedEvent]struct{}
	finished        bool
	finishedAt      time.Time
	terminalRaw     []byte
}

type agentPromptTurnHub struct {
	mu        sync.Mutex
	active    map[string]*agentLivePromptTurn // keyed by doopsSessionID
	recent    map[string]*agentLivePromptTurn // keyed by turnID
	recentTTL time.Duration
}

func NewAgentPromptTurnHub() *agentPromptTurnHub {
	return &agentPromptTurnHub{
		active:    make(map[string]*agentLivePromptTurn),
		recent:    make(map[string]*agentLivePromptTurn),
		recentTTL: agentTurnRecentTTL,
	}
}

func (gw *Gateway) PromptTurnHub() *agentPromptTurnHub {
	gw.liveTurnsOnce.Do(func() {
		if gw.liveTurns == nil {
			gw.liveTurns = NewAgentPromptTurnHub()
		}
	})
	return gw.liveTurns
}

func (h *agentPromptTurnHub) pruneRecentLocked(now time.Time) {
	ttl := h.recentTTL
	if ttl <= 0 {
		ttl = agentTurnRecentTTL
	}
	for id, turn := range h.recent {
		turn.mu.Lock()
		expired := turn.finished && now.Sub(turn.finishedAt) > ttl
		turn.mu.Unlock()
		if expired {
			delete(h.recent, id)
		}
	}
	for len(h.recent) > agentTurnMaxRecent {
		var oldestID string
		var oldestTime time.Time
		for id, turn := range h.recent {
			turn.mu.Lock()
			ft := turn.finishedAt
			turn.mu.Unlock()
			if oldestID == "" || ft.Before(oldestTime) {
				oldestID = id
				oldestTime = ft
			}
		}
		if oldestID == "" {
			break
		}
		delete(h.recent, oldestID)
	}
}

func (h *agentPromptTurnHub) Begin(
	sessionID string,
	turnID string,
	executionID string,
	instruction string,
	isExtension bool,
	cancel context.CancelFunc,
) *agentLivePromptTurn {
	now := time.Now()
	if len(instruction) > agentTurnMaxInstruction {
		instruction = instruction[:agentTurnMaxInstruction]
	}
	turn := &agentLivePromptTurn{
		sessionID:   sessionID,
		turnID:      turnID,
		executionID: executionID,
		instruction: instruction,
		isExtension: isExtension,
		startedAt:   now,
		cancel:      cancel,
		hub:         h,
		done:        make(chan struct{}),
		subscribers: make(map[chan agentTurnBufferedEvent]struct{}),
	}
	h.mu.Lock()
	h.pruneRecentLocked(now)
	for id, old := range h.recent {
		if old.sessionID == sessionID {
			delete(h.recent, id)
		}
	}
	h.active[sessionID] = turn
	h.mu.Unlock()
	return turn
}

func (t *agentLivePromptTurn) Publish(evt NotificationEvent) int64 {
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return 0
	}
	t.latestSeq++
	seq := t.latestSeq
	evt.Seq = seq
	if evt.Kind == "acp_update" || evt.Data != "" {
		t.hasOutputEvents = true
	}
	size := len(evt.Data) + len(evt.Kind) + len(evt.Tool) + len(evt.Status) + len(evt.Path) + 32
	buffered := agentTurnBufferedEvent{Seq: seq, Event: evt, Bytes: size}
	if size <= agentTurnMaxBufferedBytes {
		t.events = append(t.events, buffered)
		t.bufferedBytes += size
		for len(t.events) > AgentTurnMaxBufferedEvents || t.bufferedBytes > agentTurnMaxBufferedBytes {
			t.bufferedBytes -= t.events[0].Bytes
			t.events = t.events[1:]
			t.bufferTruncated = true
		}
	} else {
		t.bufferTruncated = true
	}
	for ch := range t.subscribers {
		select {
		case ch <- buffered:
		default:
			// Evict lagged watcher so a slow consumer never stalls the live Agent turn.
			delete(t.subscribers, ch)
			close(ch)
		}
	}
	t.mu.Unlock()
	return seq
}

func (t *agentLivePromptTurn) Finish(terminal interface{}) {
	raw, err := json.Marshal(terminal)
	if err != nil {
		raw, _ = json.Marshal(BuildErrorResponse(nil, -32603, "agent_turn_terminal_unmarshalable"))
	}
	now := time.Now()
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	t.finishedAt = now
	t.terminalRaw = raw
	close(t.done)
	t.mu.Unlock()

	if t.hub != nil {
		t.hub.mu.Lock()
		if t.hub.active[t.sessionID] == t {
			delete(t.hub.active, t.sessionID)
		}
		t.hub.recent[t.turnID] = t
		t.hub.pruneRecentLocked(now)
		t.hub.mu.Unlock()
	}
}

func (t *agentLivePromptTurn) finishIfMissing(fallback interface{}) {
	t.mu.Lock()
	already := t.finished
	t.mu.Unlock()
	if !already {
		t.Finish(fallback)
	}
}

func (t *agentLivePromptTurn) statusView() agentTurnStatusView {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return agentTurnStatusView{Active: false}
	}
	return agentTurnStatusView{
		Active:          true,
		TurnID:          t.turnID,
		ExecutionID:     t.executionID,
		SessionID:       t.sessionID,
		Instruction:     t.instruction,
		IsExtension:     t.isExtension,
		BufferTruncated: t.bufferTruncated,
		HasOutputEvents: t.hasOutputEvents,
		LatestSeq:       t.latestSeq,
		StartedAt:       t.startedAt.UnixMilli(),
	}
}

func (t *agentLivePromptTurn) unsubscribe(ch chan agentTurnBufferedEvent) {
	t.mu.Lock()
	delete(t.subscribers, ch)
	t.mu.Unlock()
}

func (t *agentLivePromptTurn) terminalBytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.terminalRaw) == 0 {
		return nil
	}
	out := make([]byte, len(t.terminalRaw))
	copy(out, t.terminalRaw)
	return out
}

func (h *agentPromptTurnHub) Status(sessionID string) agentTurnStatusView {
	h.mu.Lock()
	h.pruneRecentLocked(time.Now())
	turn := h.active[sessionID]
	h.mu.Unlock()
	if turn == nil {
		return agentTurnStatusView{Active: false}
	}
	return turn.statusView()
}

func (h *agentPromptTurnHub) lookupForAttach(sessionID, turnID string) *agentLivePromptTurn {
	turnID = strings.TrimSpace(turnID)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneRecentLocked(time.Now())
	if active := h.active[sessionID]; active != nil {
		if turnID == "" || active.turnID == turnID || active.executionID == turnID {
			return active
		}
	}
	if turnID != "" {
		if recent := h.recent[turnID]; recent != nil && recent.sessionID == sessionID {
			return recent
		}
		for _, recent := range h.recent {
			if recent.sessionID == sessionID && (recent.turnID == turnID || recent.executionID == turnID) {
				return recent
			}
		}
	}
	return nil
}

func (h *agentPromptTurnHub) Cancel(sessionID, turnID string) (canceled bool, activeTurnID string) {
	turnID = strings.TrimSpace(turnID)
	h.mu.Lock()
	turn := h.active[sessionID]
	h.mu.Unlock()
	if turn == nil {
		return false, ""
	}
	if turnID != "" && turn.turnID != turnID && turn.executionID != turnID {
		return false, ""
	}
	turn.mu.Lock()
	finished := turn.finished
	cancelFn := turn.cancel
	id := turn.turnID
	turn.mu.Unlock()
	if finished || cancelFn == nil {
		return false, ""
	}
	cancelFn()
	return true, id
}

func writeRewrittenTerminal(reqID interface{}, raw []byte, writeJSON func(interface{})) {
	if len(raw) == 0 {
		writeJSON(BuildErrorResponse(reqID, -32603, "agent_turn_terminal_missing"))
		return
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope) == 0 {
		writeJSON(BuildErrorResponse(reqID, -32603, "agent_turn_terminal_invalid"))
		return
	}
	envelope["id"] = reqID
	writeJSON(envelope)
}

func (h *agentPromptTurnHub) Attach(
	ctx context.Context,
	reqID interface{},
	sessionID string,
	turnID string,
	afterSeq int64,
	skipReplay bool,
	pushProgress notificationSender,
	writeJSON func(interface{}),
) {
	turn := h.lookupForAttach(sessionID, turnID)
	if turn == nil {
		payload, _ := json.Marshal(map[string]interface{}{
			"attached":   false,
			"not_active": true,
		})
		writeJSON(BuildSuccessResponse(reqID, string(payload)))
		return
	}

	turn.mu.Lock()
	var replay []agentTurnBufferedEvent
	if !skipReplay {
		for _, item := range turn.events {
			if item.Seq > afterSeq {
				replay = append(replay, item)
			}
		}
	}
	replayedUpTo := turn.latestSeq
	truncated := turn.bufferTruncated
	alreadyFinished := turn.finished
	var ch chan agentTurnBufferedEvent
	if !alreadyFinished {
		ch = make(chan agentTurnBufferedEvent, agentTurnWatcherQueueSize)
		turn.subscribers[ch] = struct{}{}
	}
	turn.mu.Unlock()

	if ch != nil {
		defer turn.unsubscribe(ch)
	}

	metaJSON, _ := json.Marshal(map[string]interface{}{
		"turn_id":          turn.turnID,
		"execution_id":     turn.executionID,
		"latest_seq":       replayedUpTo,
		"buffer_truncated": truncated,
		"is_extension":     turn.isExtension,
	})
	pushProgress(NotificationEvent{Kind: "turn_attached", Data: string(metaJSON)})

	for _, item := range replay {
		if ctx.Err() != nil {
			return
		}
		pushProgress(item.Event)
	}

	if alreadyFinished {
		writeRewrittenTerminal(reqID, turn.terminalBytes(), writeJSON)
		return
	}

	for {
		select {
		case item, ok := <-ch:
			if !ok {
				writeJSON(BuildErrorResponse(reqID, -32009, "attach_stream_lagged"))
				return
			}
			if item.Seq > replayedUpTo && item.Seq > afterSeq {
				pushProgress(item.Event)
			}
		case <-turn.done:
			for {
				select {
				case item, ok := <-ch:
					if !ok {
						writeRewrittenTerminal(reqID, turn.terminalBytes(), writeJSON)
						return
					}
					if item.Seq > replayedUpTo && item.Seq > afterSeq {
						pushProgress(item.Event)
					}
				default:
					writeRewrittenTerminal(reqID, turn.terminalBytes(), writeJSON)
					return
				}
			}
		case <-ctx.Done():
			// Watcher disconnected (browser refresh, network blip, or web/gateway restart).
			// Never cancel the live turn running on this Agent.
			return
		}
	}
}
