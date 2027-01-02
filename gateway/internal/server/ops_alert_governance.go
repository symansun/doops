package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	opsAlertGovernanceMaxRequestBytes = 64 * 1024
	opsAlertSilenceMaxDuration        = 30 * 24 * time.Hour
	opsAlertAckDefaultTTL             = 24 * time.Hour
	opsAlertGovernanceMaxItems        = 500
)

type alertSilenceRecord struct {
	ID            string `json:"id"`
	Cluster       string `json:"cluster,omitempty"`
	Instance      string `json:"instance,omitempty"`
	ScheduleID    string `json:"schedule_id,omitempty"`
	AssetID       string `json:"asset_id,omitempty"`
	Reason        string `json:"reason"`
	FreezeChanges bool   `json:"freeze_changes,omitempty"`
	CreatedBy     string `json:"created_by"`
	CreatedAtMs   int64  `json:"created_at_ms"`
	EndsAtMs      int64  `json:"ends_at_ms"`
}

type alertAckRecord struct {
	AlertKey    string `json:"alert_key"`
	Cluster     string `json:"cluster,omitempty"`
	Instance    string `json:"instance,omitempty"`
	Note        string `json:"note,omitempty"`
	AckedBy     string `json:"acked_by"`
	AckedAtMs   int64  `json:"acked_at_ms"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

func alertAckStorageKey(alertKey, cluster, instance string) string {
	key := strings.TrimSpace(alertKey)
	c := strings.TrimSpace(cluster)
	inst := strings.TrimSpace(instance)
	if c == "" || inst == "" {
		return key
	}
	if kc, ki, ok := parseAlertKeyTarget(key); ok && kc == c && ki == inst {
		return key
	}
	return key + "@" + c + "/" + inst
}

func parseAlertKeyTarget(alertKey string) (cluster, instance string, ok bool) {
	key := strings.TrimSpace(alertKey)
	var rest string
	switch {
	case strings.HasPrefix(key, "threshold:"):
		rest = strings.TrimPrefix(key, "threshold:")
		if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			rest = rest[:idx]
		}
	case strings.HasPrefix(key, "resource:"):
		rest = strings.TrimPrefix(key, "resource:")
	case strings.HasPrefix(key, "offline:"):
		rest = strings.TrimPrefix(key, "offline:")
	default:
		return "", "", false
	}
	c, inst, found := strings.Cut(rest, "/")
	if !found || !monitorID(c) || !monitorID(inst) {
		return "", "", false
	}
	return c, inst, true
}

type alertSilenceMatch struct {
	Cluster    string
	Instance   string
	ScheduleID string
	AssetID    string
}

type opsAlertGovernanceSnapshot struct {
	Silences []alertSilenceRecord `json:"silences"`
	Acks     []alertAckRecord     `json:"acks"`
	NowMs    int64                `json:"now_ms"`
}

type opsAlertGovernanceStore struct {
	mu       sync.RWMutex
	path     string
	silences map[string]alertSilenceRecord
	acks     map[string]alertAckRecord
}

var (
	opsAlertGovRegistryMu sync.Mutex
	opsAlertGovRegistry   = map[*GatewayHub]*opsAlertGovernanceStore{}
)

func resolveOpsAlertGovernanceStore(h *GatewayHub) *opsAlertGovernanceStore {
	opsAlertGovRegistryMu.Lock()
	defer opsAlertGovRegistryMu.Unlock()
	if existing, ok := opsAlertGovRegistry[h]; ok {
		return existing
	}
	statePath := ""
	if rt := hubRuntimeStore(h); rt != nil && strings.TrimSpace(rt.StoreDataDir()) != "" {
		statePath = filepath.Join(strings.TrimSpace(rt.StoreDataDir()), "ops_alert_governance.json")
	}
	store := newOpsAlertGovernanceStore(statePath)
	opsAlertGovRegistry[h] = store
	return store
}

func newOpsAlertGovernanceStore(path string) *opsAlertGovernanceStore {
	s := &opsAlertGovernanceStore{
		path:     strings.TrimSpace(path),
		silences: map[string]alertSilenceRecord{},
		acks:     map[string]alertAckRecord{},
	}
	s.loadLocked()
	return s
}

func (s *opsAlertGovernanceStore) loadLocked() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var snap opsAlertGovernanceSnapshot
	if json.Unmarshal(raw, &snap) != nil {
		return
	}
	for _, item := range snap.Silences {
		if item.ID != "" {
			s.silences[item.ID] = item
		}
	}
	for _, item := range snap.Acks {
		if item.AlertKey != "" {
			s.acks[alertAckStorageKey(item.AlertKey, item.Cluster, item.Instance)] = item
		}
	}
}

func (s *opsAlertGovernanceStore) persistLocked(nowMs int64) error {
	if s.path == "" {
		return nil
	}
	snap := s.snapshotLocked(nowMs)
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", s.path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *opsAlertGovernanceStore) pruneLocked(nowMs int64) {
	for id, item := range s.silences {
		if item.EndsAtMs <= nowMs {
			delete(s.silences, id)
		}
	}
	for key, item := range s.acks {
		if item.ExpiresAtMs <= nowMs {
			delete(s.acks, key)
		}
	}
}

func (s *opsAlertGovernanceStore) snapshotLocked(nowMs int64) opsAlertGovernanceSnapshot {
	s.pruneLocked(nowMs)
	silences := make([]alertSilenceRecord, 0, len(s.silences))
	for _, item := range s.silences {
		silences = append(silences, item)
	}
	sort.Slice(silences, func(i, j int) bool {
		if silences[i].EndsAtMs != silences[j].EndsAtMs {
			return silences[i].EndsAtMs < silences[j].EndsAtMs
		}
		return silences[i].ID < silences[j].ID
	})
	acks := make([]alertAckRecord, 0, len(s.acks))
	for _, item := range s.acks {
		acks = append(acks, item)
	}
	sort.Slice(acks, func(i, j int) bool {
		if acks[i].AckedAtMs != acks[j].AckedAtMs {
			return acks[i].AckedAtMs > acks[j].AckedAtMs
		}
		return acks[i].AlertKey < acks[j].AlertKey
	})
	return opsAlertGovernanceSnapshot{Silences: silences, Acks: acks, NowMs: nowMs}
}

func (s *opsAlertGovernanceStore) Snapshot(nowMs int64) opsAlertGovernanceSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked(nowMs)
}

func (s *opsAlertGovernanceStore) IsSilenced(nowMs int64, target alertSilenceMatch) (alertSilenceRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, item := range s.silences {
		if item.EndsAtMs <= nowMs {
			continue
		}
		if alertSilenceMatches(item, target) {
			return item, true
		}
	}
	return alertSilenceRecord{}, false
}

func alertSilenceMatches(rule alertSilenceRecord, target alertSilenceMatch) bool {
	if rule.Cluster != "" && !strings.EqualFold(rule.Cluster, strings.TrimSpace(target.Cluster)) {
		return false
	}
	if rule.Instance != "" && !strings.EqualFold(rule.Instance, strings.TrimSpace(target.Instance)) {
		return false
	}
	if rule.ScheduleID != "" && rule.ScheduleID != strings.TrimSpace(target.ScheduleID) {
		return false
	}
	if rule.AssetID != "" && !strings.EqualFold(rule.AssetID, strings.TrimSpace(target.AssetID)) {
		return false
	}
	return true
}

func (s *opsAlertGovernanceStore) CreateSilence(rec alertSilenceRecord, nowMs int64) (alertSilenceRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(nowMs)
	if len(s.silences) >= opsAlertGovernanceMaxItems {
		return alertSilenceRecord{}, fmt.Errorf("静默规则数量已达上限（%d）", opsAlertGovernanceMaxItems)
	}
	s.silences[rec.ID] = rec
	if err := s.persistLocked(nowMs); err != nil {
		return alertSilenceRecord{}, err
	}
	return rec, nil
}

func (s *opsAlertGovernanceStore) DeleteSilence(id string, nowMs int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(nowMs)
	if _, ok := s.silences[id]; !ok {
		return false, nil
	}
	delete(s.silences, id)
	return true, s.persistLocked(nowMs)
}

func (s *opsAlertGovernanceStore) AckAlert(rec alertAckRecord, nowMs int64) (alertAckRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(nowMs)
	storeKey := alertAckStorageKey(rec.AlertKey, rec.Cluster, rec.Instance)
	if _, exists := s.acks[storeKey]; !exists && len(s.acks) >= opsAlertGovernanceMaxItems {
		return alertAckRecord{}, fmt.Errorf("认领记录数量已达上限（%d）", opsAlertGovernanceMaxItems)
	}
	s.acks[storeKey] = rec
	if err := s.persistLocked(nowMs); err != nil {
		return alertAckRecord{}, err
	}
	return rec, nil
}

func (s *opsAlertGovernanceStore) UnackAlert(alertKey string, nowMs int64) (bool, error) {
	return s.UnackAlertScoped(alertKey, "", "", nowMs)
}

func (s *opsAlertGovernanceStore) UnackAlertScoped(alertKey, cluster, instance string, nowMs int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(nowMs)
	storeKey := alertAckStorageKey(alertKey, cluster, instance)
	if _, ok := s.acks[storeKey]; ok {
		delete(s.acks, storeKey)
		return true, s.persistLocked(nowMs)
	}
	// If an admin clears by bare alert_key without target scope, fall back to exact key match.
	if cluster == "" && instance == "" {
		if _, ok := s.acks[alertKey]; ok {
			delete(s.acks, alertKey)
			return true, s.persistLocked(nowMs)
		}
	}
	return false, nil
}

type opsAlertGovernanceHandler struct {
	hub   *GatewayHub
	store *opsAlertGovernanceStore
}

func newOpsAlertGovernanceHandler(h *GatewayHub) *opsAlertGovernanceHandler {
	return &opsAlertGovernanceHandler{
		hub:   h,
		store: resolveOpsAlertGovernanceStore(h),
	}
}

type opsAlertGovernanceRequest struct {
	Action          string `json:"action"`
	ID              string `json:"id,omitempty"`
	Cluster         string `json:"cluster,omitempty"`
	Instance        string `json:"instance,omitempty"`
	ScheduleID      string `json:"schedule_id,omitempty"`
	AssetID         string `json:"asset_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
	FreezeChanges   bool   `json:"freeze_changes,omitempty"`
	DurationMins    int64  `json:"duration_minutes,omitempty"`
	DurationMinsAlt int64  `json:"duration_mins,omitempty"`
	EndsAtMs        int64  `json:"ends_at_ms,omitempty"`
	AlertKey        string `json:"alert_key,omitempty"`
	Note            string `json:"note,omitempty"`
}

func (r opsAlertGovernanceRequest) effectiveDurationMins() int64 {
	if r.DurationMins > 0 {
		return r.DurationMins
	}
	return r.DurationMinsAlt
}

func (h *opsAlertGovernanceHandler) Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	auth, err := h.hub.authenticateUser(r)
	if err != nil {
		h.hub.writeUserAuthError(w, r, err)
		return
	}
	nowMs := time.Now().UnixMilli()

	isAdmin := h.hub.monitorStore.UserIsPlatformAdmin(auth.UserID)
	actor := auth.UserName
	if actor == "" {
		actor = auth.UserID
	}
	canAccessSilence := func(rec alertSilenceRecord) bool {
		if isAdmin {
			return true
		}
		return rec.Cluster != "" && rec.Instance != "" && h.hub.monitorStore.UserCanUseTarget(auth.UserID, rec.Cluster, rec.Instance)
	}
	canAccessAck := func(rec alertAckRecord) bool {
		if isAdmin {
			return true
		}
		return rec.Cluster != "" && rec.Instance != "" && h.hub.monitorStore.UserCanUseTarget(auth.UserID, rec.Cluster, rec.Instance)
	}
	filterSnapshot := func(raw opsAlertGovernanceSnapshot) opsAlertGovernanceSnapshot {
		if isAdmin {
			return raw
		}
		filteredSilences := make([]alertSilenceRecord, 0, len(raw.Silences))
		for _, s := range raw.Silences {
			if canAccessSilence(s) {
				filteredSilences = append(filteredSilences, s)
			}
		}
		filteredAcks := make([]alertAckRecord, 0, len(raw.Acks))
		for _, a := range raw.Acks {
			if canAccessAck(a) {
				filteredAcks = append(filteredAcks, a)
			}
		}
		out := raw
		out.Silences = filteredSilences
		out.Acks = filteredAcks
		return out
	}

	switch r.Method {
	case http.MethodGet:
		snap := filterSnapshot(h.store.Snapshot(nowMs))
		agentserver.WriteJSONHTTP(w, snap)
		return
	case http.MethodPost:
		var req opsAlertGovernanceRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, opsAlertGovernanceMaxRequestBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
			writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_request", "请求体格式无效")
			return
		}
		switch strings.TrimSpace(req.Action) {
		case "create_silence":
			reason := strings.TrimSpace(req.Reason)
			if reason == "" {
				writeMonitorHTTPError(w, http.StatusBadRequest, "reason_required", "创建维护静默窗口必须填写原因")
				return
			}
			if len(reason) > 240 {
				reason = reason[:240]
			}
			endsAt := req.EndsAtMs
			if endsAt <= 0 && req.effectiveDurationMins() > 0 {
				endsAt = nowMs + req.effectiveDurationMins()*60*1000
			}
			if endsAt <= nowMs || endsAt-nowMs > opsAlertSilenceMaxDuration.Milliseconds() {
				writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_duration", "维护窗口时长必须在 1 分钟至 30 天之间")
				return
			}
			rec := alertSilenceRecord{
				ID:            "sil_" + agentserver.RandomHex(6),
				Cluster:       strings.TrimSpace(req.Cluster),
				Instance:      strings.TrimSpace(req.Instance),
				ScheduleID:    strings.TrimSpace(req.ScheduleID),
				AssetID:       strings.TrimSpace(req.AssetID),
				Reason:        agentserver.SanitizeSecretText(reason),
				FreezeChanges: req.FreezeChanges,
				CreatedBy:     actor,
				CreatedAtMs:   nowMs,
				EndsAtMs:      endsAt,
			}
			if !canAccessSilence(rec) {
				writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "无权在该范围创建维护静默窗口（非平台管理员仅限已授权的具体目标）")
				return
			}
			saved, saveErr := h.store.CreateSilence(rec, nowMs)
			if saveErr != nil {
				writeMonitorHTTPError(w, http.StatusBadRequest, "silence_create_failed", saveErr.Error())
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"silence": saved, "snapshot": filterSnapshot(h.store.Snapshot(nowMs))})
			return
		case "delete_silence":
			id := strings.TrimSpace(req.ID)
			if id == "" {
				writeMonitorHTTPError(w, http.StatusBadRequest, "id_required", "缺少静默规则 id")
				return
			}
			if !isAdmin {
				snap := h.store.Snapshot(nowMs)
				var existing *alertSilenceRecord
				for i := range snap.Silences {
					if snap.Silences[i].ID == id {
						existing = &snap.Silences[i]
						break
					}
				}
				if existing == nil || !canAccessSilence(*existing) || (existing.CreatedBy != actor && existing.CreatedBy != auth.UserID) {
					writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "仅平台管理员或规则创建者可删除该静默规则")
					return
				}
			}
			deleted, delErr := h.store.DeleteSilence(id, nowMs)
			if delErr != nil {
				writeMonitorHTTPError(w, http.StatusInternalServerError, "silence_delete_failed", delErr.Error())
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"deleted": deleted, "snapshot": filterSnapshot(h.store.Snapshot(nowMs))})
			return
		case "ack_alert":
			key := strings.TrimSpace(req.AlertKey)
			if key == "" || len(key) > 256 {
				writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_alert_key", "缺少有效的告警标识 alert_key")
				return
			}
			cluster := strings.TrimSpace(req.Cluster)
			instance := strings.TrimSpace(req.Instance)
			if kc, ki, hasKeyTarget := parseAlertKeyTarget(key); hasKeyTarget {
				if cluster == "" && instance == "" {
					cluster, instance = kc, ki
				} else if cluster != kc || instance != ki {
					writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "告警标识与指定目标不一致，已拒绝跨目标认领")
					return
				}
			}
			if !isAdmin {
				if !monitorID(cluster) || !monitorID(instance) || !h.hub.monitorStore.UserCanUseTarget(auth.UserID, cluster, instance) {
					writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "非平台管理员认领告警必须指定已授权的具体目标（cluster/instance）")
					return
				}
				if strings.HasPrefix(key, "run:") {
					runID := strings.TrimSpace(strings.TrimPrefix(key, "run:"))
					if runID == "" {
						writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_alert_key", "巡检运行告警标识无效")
						return
					}
					_, runItems, runErr := h.hub.monitorStore.GetMonitorRunDetail(r.Context(), auth, runID)
					if runErr != nil {
						writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "当前账号无权认领该巡检记录告警")
						return
					}
					matchedTarget := false
					for _, it := range runItems {
						if it.Cluster == cluster && it.Instance == instance {
							matchedTarget = true
							break
						}
					}
					if !matchedTarget {
						writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "该巡检记录不包含指定授权目标，已拒绝跨目标认领")
						return
					}
				}
				// Prevent non-admins from overwriting an existing active ack created by another user or platform admin.
				targetStoreKey := alertAckStorageKey(key, cluster, instance)
				snap := h.store.Snapshot(nowMs)
				for _, existing := range snap.Acks {
					if alertAckStorageKey(existing.AlertKey, existing.Cluster, existing.Instance) == targetStoreKey {
						if existing.AckedBy != actor && existing.AckedBy != auth.UserID {
							writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "该告警已被其他成员认领，仅平台管理员或原认领人可更新")
							return
						}
					}
				}
			}
			ttlMs := opsAlertAckDefaultTTL.Milliseconds()
			if dur := req.effectiveDurationMins(); dur > 0 && dur <= 7*24*60 {
				ttlMs = dur * 60 * 1000
			}
			note := strings.TrimSpace(req.Note)
			if len(note) > 240 {
				note = note[:240]
			}
			saved, saveErr := h.store.AckAlert(alertAckRecord{
				AlertKey:    key,
				Cluster:     cluster,
				Instance:    instance,
				Note:        agentserver.SanitizeSecretText(note),
				AckedBy:     actor,
				AckedAtMs:   nowMs,
				ExpiresAtMs: nowMs + ttlMs,
			}, nowMs)
			if saveErr != nil {
				writeMonitorHTTPError(w, http.StatusBadRequest, "ack_failed", saveErr.Error())
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"ack": saved, "snapshot": filterSnapshot(h.store.Snapshot(nowMs))})
			return
		case "unack_alert":
			key := strings.TrimSpace(req.AlertKey)
			if key == "" {
				writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_alert_key", "缺少告警标识 alert_key")
				return
			}
			cluster := strings.TrimSpace(req.Cluster)
			instance := strings.TrimSpace(req.Instance)
			if kc, ki, hasKeyTarget := parseAlertKeyTarget(key); hasKeyTarget && cluster == "" && instance == "" {
				cluster, instance = kc, ki
			}
			if !isAdmin {
				snap := h.store.Snapshot(nowMs)
				allowed := false
				for _, a := range snap.Acks {
					if a.AlertKey != key {
						continue
					}
					if (cluster != "" && a.Cluster != cluster) || (instance != "" && a.Instance != instance) {
						continue
					}
					if canAccessAck(a) && (a.AckedBy == actor || a.AckedBy == auth.UserID) {
						cluster, instance = a.Cluster, a.Instance
						allowed = true
						break
					}
				}
				if !allowed {
					writeMonitorHTTPError(w, http.StatusForbidden, "alert_governance_forbidden", "仅平台管理员或原确认人可取消该告警确认")
					return
				}
			}
			deleted, delErr := h.store.UnackAlertScoped(key, cluster, instance, nowMs)
			if delErr != nil {
				writeMonitorHTTPError(w, http.StatusInternalServerError, "unack_failed", delErr.Error())
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"deleted": deleted, "snapshot": filterSnapshot(h.store.Snapshot(nowMs))})
			return
		default:
			writeMonitorHTTPError(w, http.StatusBadRequest, "invalid_action", "不支持的操作类型")
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func makeAlertSilenceSuppressor(store *opsAlertGovernanceStore) func(*webhookDeliveryJob) (bool, string) {
	return func(job *webhookDeliveryJob) (bool, string) {
		if store == nil || job == nil {
			return false, ""
		}
		// Never suppress recovery / resolved notifications so teams always know when incidents heal.
		if job.EventType != "monitor.alert.opened" && job.EventType != "inspection.run.finished" {
			return false, ""
		}
		var env struct {
			Data struct {
				Cluster    string `json:"cluster"`
				Instance   string `json:"instance"`
				AssetID    string `json:"asset_id"`
				ScheduleID string `json:"schedule_id"`
				Status     string `json:"status"`
			} `json:"data"`
		}
		if len(job.Body) > 0 {
			_ = json.Unmarshal(job.Body, &env)
		}
		if job.EventType == "inspection.run.finished" {
			switch strings.ToLower(strings.TrimSpace(env.Data.Status)) {
			case "critical", "warning", "failed", "partial":
			default:
				return false, ""
			}
		}
		rec, matched := store.IsSilenced(time.Now().UnixMilli(), alertSilenceMatch{
			Cluster:    env.Data.Cluster,
			Instance:   env.Data.Instance,
			ScheduleID: env.Data.ScheduleID,
			AssetID:    env.Data.AssetID,
		})
		if !matched {
			return false, ""
		}
		return true, rec.ID
	}
}

func emitScheduleRecoveryIfNeeded(ctx context.Context, h *GatewayHub, prevStatus string, run monitorRunRecord) {
	if h == nil || strings.TrimSpace(run.ScheduleID) == "" || run.Status != "success" {
		return
	}
	switch strings.ToLower(strings.TrimSpace(prevStatus)) {
	case "critical", "warning", "failed", "partial":
	default:
		return
	}
	finishedAt := run.FinishedAtMs
	if finishedAt == 0 {
		finishedAt = time.Now().UnixMilli()
	}
	ev, err := newPlatformEvent("monitor.alert.resolved", time.UnixMilli(finishedAt), run.TriggeredBy, "", "", run.ID, map[string]any{
		"kind":            "schedule_recovery",
		"schedule_id":     run.ScheduleID,
		"schedule_name":   run.ScheduleName,
		"run_id":          run.ID,
		"previous_status": prevStatus,
		"status":          run.Status,
		"summary":         run.Summary,
	}, fmt.Sprintf("schedule:%s:recovery:%s", run.ScheduleID, run.ID))
	if err != nil {
		return
	}
	_, _, _ = h.EnqueueWebhookEvent(ctx, ev)
}
