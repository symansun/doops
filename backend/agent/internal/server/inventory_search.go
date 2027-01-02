package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/user/doops/protocol/api"
)

const (
	gatewayInventorySearchMethod = "gateway/inventory/search"
	inventorySearchDefaultLimit  = 20
	inventorySearchMaxLimit      = 50
	inventorySearchMaxQueryRunes = 256
)

var inventorySearchAllKinds = []string{
	"credential",
	"machine",
	"website",
	"system",
	"cluster",
	"repository",
	"database",
	"image",
}

var inventorySearchAllowedKinds = map[string]bool{
	"credential": true,
	"machine":    true,
	"website":    true,
	"system":     true,
	"cluster":    true,
	"repository": true,
	"database":   true,
	"image":      true,
}

type inventorySearchRequest struct {
	Query             string   `json:"query"`
	Kinds             []string `json:"kinds,omitempty"`
	Cluster           string   `json:"cluster,omitempty"`
	Instance          string   `json:"instance,omitempty"`
	Limit             int      `json:"limit,omitempty"`
	ActiveOnly        bool     `json:"active_only,omitempty"`
	HasSSHCredential  bool     `json:"has_ssh_credential,omitempty"`
	SSHReachable      bool     `json:"ssh_reachable,omitempty"`
	IncludeRelated    bool     `json:"include_related,omitempty"`
	MatchMode         string   `json:"match_mode,omitempty"`
	IncludeRevoked    bool     `json:"include_revoked,omitempty"`
	unboundedInternal bool
}

type inventorySearchScopeSummary struct {
	IsAdmin                bool `json:"is_admin"`
	AuthorizedTargetsCount int  `json:"authorized_targets_count,omitempty"`
}

type inventorySearchItem struct {
	Kind        string         `json:"kind"`
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Target      string         `json:"target,omitempty"`
	State       string         `json:"state,omitempty"`
	Attributes  map[string]any `json:"attributes,omitempty"`
	score       int
}

type inventorySearchResponse struct {
	Query            string                      `json:"query"`
	MatchMode        string                      `json:"match_mode,omitempty"`
	ResolutionStatus string                      `json:"resolution_status,omitempty"`
	AmbiguityHint    string                      `json:"ambiguity_hint,omitempty"`
	Scope            inventorySearchScopeSummary `json:"scope"`
	Total            int                         `json:"total"`
	Returned         int                         `json:"returned"`
	Truncated        bool                        `json:"truncated"`
	Partial          bool                        `json:"partial,omitempty"`
	CountsByKind     map[string]int              `json:"counts_by_kind"`
	SourceStatuses   map[string]string           `json:"source_statuses,omitempty"`
	SourceErrors     map[string]string           `json:"source_errors,omitempty"`
	Items            []inventorySearchItem       `json:"items"`
}

type inventorySearchSessionEntry struct {
	Auth      TokenAuth
	AgentKey  string
	ExpiresAt time.Time
}

var inventorySearchSessions = struct {
	sync.RWMutex
	byToken map[string]inventorySearchSessionEntry
}{byToken: make(map[string]inventorySearchSessionEntry)}

func registerInventorySearchSession(auth TokenAuth, agentKey string, ttl time.Duration) string {
	if ttl <= 0 {
		ttl = doagentPromptExecutionTimeout + 5*time.Minute
	}
	token := "srch_" + randomHex(24)
	now := time.Now().UTC()
	inventorySearchSessions.Lock()
	// Opportunistic sweep of expired entries so the map never grows unbounded.
	for k, v := range inventorySearchSessions.byToken {
		if now.After(v.ExpiresAt) {
			delete(inventorySearchSessions.byToken, k)
		}
	}
	inventorySearchSessions.byToken[token] = inventorySearchSessionEntry{
		Auth:      auth,
		AgentKey:  strings.TrimSpace(agentKey),
		ExpiresAt: now.Add(ttl),
	}
	inventorySearchSessions.Unlock()
	return token
}

func unregisterInventorySearchSession(token string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	inventorySearchSessions.Lock()
	delete(inventorySearchSessions.byToken, token)
	inventorySearchSessions.Unlock()
}

func lookupInventorySearchSession(token, agentKey string) (TokenAuth, bool) {
	token = strings.TrimSpace(token)
	agentKey = strings.TrimSpace(agentKey)
	if token == "" || agentKey == "" {
		return TokenAuth{}, false
	}
	inventorySearchSessions.RLock()
	entry, ok := inventorySearchSessions.byToken[token]
	inventorySearchSessions.RUnlock()
	if !ok {
		return TokenAuth{}, false
	}
	if time.Now().UTC().After(entry.ExpiresAt) {
		unregisterInventorySearchSession(token)
		return TokenAuth{}, false
	}
	if entry.AgentKey != agentKey {
		return TokenAuth{}, false
	}
	return entry.Auth, true
}

type gatewayReverseInventorySearchParams struct {
	SearchToken string `json:"search_token"`
	inventorySearchRequest
}

func makeGatewayReverseRPCHandler(h *GatewayHub) func(*GatewayAgent, string, any, json.RawMessage) {
	return func(agent *GatewayAgent, method string, id any, rawParams json.RawMessage) {
		if h == nil || agent == nil {
			return
		}
		if method == gatewayMonitorReadMethod {
			handleGatewayMonitorReadReverseRPC(h, agent, id, rawParams)
			return
		}
		if method == gatewaySSHExecMethod {
			handleGatewaySSHExecReverseRPC(h, agent, id, rawParams)
			return
		}
		if method == gatewayOpaqueAcquireMethod {
			handleGatewayOpaqueAcquireReverseRPC(h, agent, id, rawParams)
			return
		}
		if method == gatewayOpaqueReleaseMethod {
			handleGatewayOpaqueReleaseReverseRPC(h, agent, id, rawParams)
			return
		}
		if method != gatewayInventorySearchMethod {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &api.RPCError{Code: -32601, Message: "unsupported reverse rpc method"},
			})
			return
		}
		var params gatewayReverseInventorySearchParams
		if err := json.Unmarshal(rawParams, &params); err != nil {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &api.RPCError{Code: -32602, Message: "invalid inventory search params"},
			})
			return
		}
		auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
		if !ok {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &api.RPCError{Code: -32001, Message: "inventory_search_unauthorized"},
			})
			return
		}
		if h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &api.RPCError{Code: -32001, Message: "inventory_search_unauthorized"},
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp, err := executeUserScopedInventorySearch(ctx, h, auth, params.inventorySearchRequest)
		if err != nil {
			_ = agent.writeJSON(api.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &api.RPCError{Code: -32603, Message: err.Error()},
			})
			return
		}
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  resp,
		})
	}
}

type inventorySearchHandler struct {
	hub *GatewayHub
}

func newInventorySearchHandler(h *GatewayHub) *inventorySearchHandler {
	return &inventorySearchHandler{hub: h}
}

func (s *inventorySearchHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := s.hub.authenticateUser(r)
	if err != nil {
		s.hub.writeUserAuthError(w, r, err)
		return
	}
	q := r.URL.Query()
	var kinds []string
	if rawKinds := strings.TrimSpace(q.Get("kinds")); rawKinds != "" {
		for _, part := range strings.Split(rawKinds, ",") {
			if k := strings.ToLower(strings.TrimSpace(part)); k != "" {
				kinds = append(kinds, k)
			}
		}
	}
	limit := inventorySearchDefaultLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	includeRevoked := strings.EqualFold(strings.TrimSpace(q.Get("include_revoked")), "true")
	req := inventorySearchRequest{
		Query:          q.Get("q"),
		Kinds:          kinds,
		Cluster:        strings.TrimSpace(q.Get("cluster")),
		Instance:       strings.TrimSpace(q.Get("instance")),
		Limit:          limit,
		IncludeRevoked: includeRevoked,
	}
	resp, err := executeUserScopedInventorySearch(r.Context(), s.hub, auth, req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSONHTTP(w, resp)
}

type searchMachineRow struct {
	AssetID       string   `json:"asset_id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Address       string   `json:"address"`
	Cluster       string   `json:"cluster"`
	Instance      string   `json:"instance"`
	Active        *bool    `json:"active,omitempty"`
	TargetStatus  string   `json:"target_status,omitempty"`
	LastSeen      string   `json:"last_seen,omitempty"`
	LastSampleMs  *int64   `json:"last_sample_ms,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	SSHCredential *struct {
		CredentialID   string `json:"credential_id,omitempty"`
		CredentialName string `json:"credential_name,omitempty"`
		Username       string `json:"username,omitempty"`
		SSHPort        int    `json:"ssh_port,omitempty"`
	} `json:"ssh_credential,omitempty"`
}

type inventoryMonitorSnapshotLister interface {
	ListLatestMonitorResourceSnapshots(ctx context.Context, auth TokenAuth, isAdmin bool, clusterFilter, kindFilter string) ([]monitorResourceSnapshot, error)
}

func loadMachineMonitorStatuses(ctx context.Context, h *GatewayHub, auth TokenAuth, isAdmin bool, clusterFilter string) map[string]monitorResourceSnapshot {
	out := map[string]monitorResourceSnapshot{}
	if h == nil || h.monitorStore == nil {
		return out
	}
	lister, ok := any(h.monitorStore).(inventoryMonitorSnapshotLister)
	if !ok {
		return out
	}
	snaps, err := lister.ListLatestMonitorResourceSnapshots(ctx, auth, isAdmin, clusterFilter, "")
	if err != nil {
		return out
	}
	for _, snap := range snaps {
		kind := strings.ToLower(strings.TrimSpace(snap.AssetKind))
		if kind != "vm" && kind != "physical" && kind != "machine" && kind != "host" && kind != "server" && !isRemoteMachineSnapshot(snap) {
			continue
		}
		if key := strings.ToLower(strings.TrimSpace(snap.AssetID)); key != "" {
			if prev, exists := out[key]; !exists || snap.CollectedAtMs > prev.CollectedAtMs {
				out[key] = snap
			}
		}
		if snap.Details != nil {
			if addr, ok := snap.Details["machine_address"].(string); ok {
				if addrKey := strings.ToLower(strings.TrimSpace(addr)); addrKey != "" {
					k := "addr:" + addrKey
					if prev, exists := out[k]; !exists || snap.CollectedAtMs > prev.CollectedAtMs {
						out[k] = snap
					}
				}
			}
		}
	}
	return out
}

func snapshotOpenPorts(snap monitorResourceSnapshot) []int {
	if snap.Details == nil {
		return nil
	}
	raw, ok := snap.Details["open_ports"]
	if !ok || raw == nil {
		return nil
	}
	var out []int
	switch v := raw.(type) {
	case []int:
		return append(out, v...)
	case []int32:
		for _, p := range v {
			out = append(out, int(p))
		}
	case []int64:
		for _, p := range v {
			out = append(out, int(p))
		}
	case []float64:
		for _, p := range v {
			out = append(out, int(p))
		}
	case []any:
		for _, elem := range v {
			switch n := elem.(type) {
			case int:
				out = append(out, n)
			case int32:
				out = append(out, int(n))
			case int64:
				out = append(out, int(n))
			case float64:
				out = append(out, int(n))
			}
		}
	default:
		// Handle named slice types such as MongoDB bson.A / primitive.A.
		rv := reflect.ValueOf(raw)
		if rv.Kind() == reflect.Slice {
			for i := 0; i < rv.Len(); i++ {
				switch n := rv.Index(i).Interface().(type) {
				case int:
					out = append(out, n)
				case int32:
					out = append(out, int(n))
				case int64:
					out = append(out, int(n))
				case float64:
					out = append(out, int(n))
				}
			}
		}
	}
	return out
}

func snapshotSSHReason(snap *monitorResourceSnapshot, sshStatus string) string {
	if sshStatus == "no_credential" {
		return "missing_ssh_credential"
	}
	if snap == nil {
		return ""
	}
	if sshStatus == "non_ssh" {
		ports := snapshotOpenPorts(*snap)
		if len(ports) > 0 {
			parts := make([]string, 0, len(ports))
			for _, p := range ports {
				parts = append(parts, strconv.Itoa(p))
			}
			return "tcp_non_ssh_ports=" + strings.Join(parts, ",")
		}
		return "tcp_non_ssh_host"
	}
	if sshStatus != "unreachable" {
		return ""
	}
	if snap.Details != nil {
		if reach, _ := snap.Details["reachability"].(string); strings.EqualFold(strings.TrimSpace(reach), "auth_failed") {
			return "auth_failed"
		}
		if reason, _ := snap.Details["reason"].(string); strings.TrimSpace(reason) != "" {
			return sanitizeSecretText(strings.TrimSpace(reason))
		}
		if detail, _ := snap.Details["detail"].(string); strings.TrimSpace(detail) != "" {
			line := strings.TrimSpace(strings.SplitN(detail, "\n", 2)[0])
			if len(line) > 120 {
				line = line[:120] + "..."
			}
			return sanitizeSecretText(line)
		}
	}
	if st := strings.TrimSpace(snap.Status); st != "" {
		return strings.ToLower(st)
	}
	return "unreachable"
}

func deriveMachineSSHStatus(m searchMachineRow, snapByAsset map[string]monitorResourceSnapshot) (sshStatus string, hasCred bool, snap *monitorResourceSnapshot) {
	active := true
	if m.Active != nil {
		active = *m.Active
	}
	hasCred = m.SSHCredential != nil && (strings.TrimSpace(m.SSHCredential.CredentialName) != "" || strings.TrimSpace(m.SSHCredential.CredentialID) != "")
	if s, ok := snapByAsset[strings.ToLower(strings.TrimSpace(m.AssetID))]; ok {
		cp := s
		snap = &cp
	} else if addrKey := strings.ToLower(strings.TrimSpace(m.Address)); addrKey != "" {
		if s, ok := snapByAsset["addr:"+addrKey]; ok {
			cp := s
			snap = &cp
		}
	}
	if !active {
		return "inactive", hasCred, snap
	}
	if !hasCred {
		return "no_credential", false, snap
	}
	if snap != nil {
		// Remote SSH/TCP probes record failed connectivity as status="critical"
		// with error_rate=100 and details.reachability="unreachable"|"auth_failed".
		// Always check monitorSnapshotOnline before treating status as healthy.
		if !monitorSnapshotOnline(*snap, true) {
			return "unreachable", true, snap
		}
		st := strings.ToLower(strings.TrimSpace(snap.Status))
		switch st {
		case "failed", "error", "unreachable", "offline", "timeout":
			return "unreachable", true, snap
		}
		if strings.EqualFold(strings.TrimSpace(snap.CollectorMethod), "tcp_reachability_probe") {
			sshPort := 22
			if m.SSHCredential != nil && m.SSHCredential.SSHPort > 0 {
				sshPort = m.SSHCredential.SSHPort
			}
			ports := snapshotOpenPorts(*snap)
			if len(ports) > 0 {
				for _, p := range ports {
					if p == sshPort {
						return "ok", true, snap
					}
				}
				return "non_ssh", true, snap
			}
			if snap.Details != nil {
				if detail, _ := snap.Details["detail"].(string); strings.Contains(strings.ToLower(detail), "windows") {
					return "non_ssh", true, snap
				}
			}
		}
		switch st {
		case "ok", "pass", "warning", "critical":
			return "ok", true, snap
		}
	}
	if m.LastSampleMs != nil && *m.LastSampleMs > 0 {
		return "ok", true, snap
	}
	return "unverified", true, snap
}

func machineSSHStatusRankBonus(sshStatus string) int {
	switch sshStatus {
	case "ok":
		return 30
	case "unverified":
		return 10
	case "no_credential":
		return -10
	case "non_ssh":
		return -20
	case "unreachable":
		return -25
	case "inactive":
		return -40
	default:
		return 0
	}
}

func credentialTypeSearchLabel(t CredentialType) string {
	switch t {
	case CredentialTypeRegistry:
		return "镜像仓库"
	case CredentialTypeTLS:
		return "TLS 证书"
	case CredentialTypeOpaque:
		return "通用密钥"
	case CredentialTypeHelmRepository:
		return "Helm 仓库"
	case CredentialTypeGitToken:
		return "Git 令牌"
	case CredentialTypeModelProvider:
		return "模型服务"
	default:
		return string(t)
	}
}

func normalizeInventorySearchKinds(raw []string) (map[string]bool, error) {
	if len(raw) == 0 {
		out := make(map[string]bool, len(inventorySearchAllKinds))
		for _, k := range inventorySearchAllKinds {
			out[k] = true
		}
		return out, nil
	}
	out := make(map[string]bool, len(raw))
	for _, k := range raw {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm == "" {
			continue
		}
		// Accept common plural/synonym aliases cleanly.
		switch norm {
		case "credentials", "cred", "creds":
			norm = "credential"
		case "machines", "host", "hosts":
			norm = "machine"
		case "websites", "site", "sites":
			norm = "website"
		case "systems", "business":
			norm = "system"
		case "clusters", "k8s":
			norm = "cluster"
		case "repositories", "repo", "repos":
			norm = "repository"
		case "databases", "db":
			norm = "database"
		case "images":
			norm = "image"
		}
		if !inventorySearchAllowedKinds[norm] {
			return nil, fmt.Errorf("unsupported search kind: %s", k)
		}
		out[norm] = true
	}
	if len(out) == 0 {
		for _, k := range inventorySearchAllKinds {
			out[k] = true
		}
	}
	return out, nil
}

func normalizeSearchTerms(query string) ([]string, error) {
	trimmed := strings.TrimSpace(query)
	if utf8.RuneCountInString(trimmed) > inventorySearchMaxQueryRunes {
		return nil, errors.New("inventory_search_query_too_long")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return nil, errors.New("inventory_search_query_invalid")
		}
	}
	if trimmed == "" {
		return nil, nil
	}
	fields := strings.Fields(strings.ToLower(trimmed))
	return fields, nil
}

func scoreInventoryMatchWithMode(terms []string, mode, primary, secondary, full string) (int, bool) {
	if len(terms) == 0 {
		return 10, true
	}
	lowPrimary := strings.ToLower(primary)
	lowSecondary := strings.ToLower(secondary)
	lowFull := strings.ToLower(full)
	orMode := strings.EqualFold(strings.TrimSpace(mode), "or")
	score := 0
	matchedTerms := 0
	for _, term := range terms {
		if !strings.Contains(lowFull, term) {
			if !orMode {
				return 0, false
			}
			continue
		}
		matchedTerms++
		switch {
		case lowPrimary == term:
			score += 100
		case strings.HasPrefix(lowPrimary, term):
			score += 75
		case strings.Contains(lowPrimary, term):
			score += 60
		case strings.Contains(lowSecondary, term):
			score += 45
		default:
			score += 25
		}
	}
	if matchedTerms == 0 {
		return 0, false
	}
	if orMode {
		score += matchedTerms * 100
	}
	return score, true
}

func matchesTargetFilter(filterCluster, filterInstance, cluster, instance string) bool {
	if filterCluster != "" && !strings.EqualFold(filterCluster, cluster) {
		return false
	}
	if filterInstance != "" && !strings.EqualFold(filterInstance, instance) {
		return false
	}
	return true
}

func loadUserAuthorizedMachines(ctx context.Context, h *GatewayHub, auth TokenAuth) ([]searchMachineRow, string, error) {
	machStore := resolveMachineInventoryStore(h)
	if machStore == nil {
		return nil, "unavailable", errors.New("machine_inventory_store_unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/assets/machines", nil)
	if err != nil {
		return nil, "failed", err
	}
	raw, err := machStore.ReadMachineInventory(req, auth)
	if err != nil {
		return nil, "failed", err
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, "failed", err
	}
	var decoded struct {
		Machines []searchMachineRow `json:"machines"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, "failed", err
	}
	return decoded.Machines, "ok", nil
}

type inventoryCredCandidate struct {
	res       CredentialResource
	grants    []CredentialGrant
	canManage bool
}

func loadUserAuthorizedCredentials(h *GatewayHub, auth TokenAuth, isAdmin bool, userGrants []StoredGrant, includeRevoked bool) (map[string]*inventoryCredCandidate, string, error) {
	if h == nil || h.credentialStore == nil {
		return nil, "unavailable", errors.New("credential_store_unavailable")
	}
	candidates := map[string]*inventoryCredCandidate{}
	var firstErr error
	partial := false
	if isAdmin {
		list, lErr := h.credentialStore.ListCredentials(CredentialListFilter{})
		if lErr != nil {
			return nil, "failed", lErr
		}
		for _, c := range list {
			if !includeRevoked && c.State != CredentialStateActive {
				continue
			}
			grants, gErr := h.credentialStore.CredentialGrants(c.ID)
			if gErr != nil && firstErr == nil {
				firstErr = gErr
				partial = true
			}
			candidates[c.ID] = &inventoryCredCandidate{res: c, grants: grants, canManage: true}
		}
	} else {
		own, lErr := h.credentialStore.ListCredentials(CredentialListFilter{ActorID: auth.UserID})
		if lErr != nil {
			firstErr = lErr
			partial = true
		} else {
			for _, c := range own {
				if !includeRevoked && c.State != CredentialStateActive {
					continue
				}
				grants, gErr := h.credentialStore.CredentialGrants(c.ID)
				if gErr != nil && firstErr == nil {
					firstErr = gErr
					partial = true
				}
				candidates[c.ID] = &inventoryCredCandidate{res: c, grants: grants, canManage: true}
			}
		}
		seenTargets := map[string]bool{}
		for _, g := range userGrants {
			key := g.Cluster + "/" + g.Instance
			if seenTargets[key] {
				continue
			}
			seenTargets[key] = true
			entries, eErr := h.credentialStore.ListCredentialAccess(auth.UserID, g.Cluster, g.Instance)
			if eErr != nil {
				if firstErr == nil {
					firstErr = eErr
				}
				partial = true
				continue
			}
			for _, entry := range entries {
				if existing, exists := candidates[entry.ID]; exists {
					if !existing.canManage {
						existing.grants = append(existing.grants, entry.Grants...)
					}
					continue
				}
				sanitized := CredentialResource{
					ID:          entry.ID,
					Name:        entry.Name,
					Description: entry.Description,
					Scope:       entry.Scope,
					Type:        entry.Type,
					State:       entry.State,
					UpdatedAt:   entry.UpdatedAt,
				}
				candidates[entry.ID] = &inventoryCredCandidate{res: sanitized, grants: entry.Grants, canManage: false}
			}
		}
	}
	if partial && firstErr != nil {
		return candidates, "failed", firstErr
	}
	return candidates, "ok", nil
}

func resolveCatalogDatabaseCredentials(row catalogRow, candidates map[string]*inventoryCredCandidate) (string, []map[string]any) {
	cluster := strings.TrimSpace(row.Cluster)
	instance := strings.TrimSpace(row.Instance)
	if cluster == "" || instance == "" {
		return "target_unspecified", nil
	}
	engine := strings.ToLower(strings.TrimSpace(row.Details["engine"]))
	host := strings.TrimSpace(row.Details["host"])
	rowDB := strings.TrimSpace(row.Details["database"])
	explicitRef := strings.TrimSpace(row.Details["credential_ref"])
	assetID := strings.TrimSpace(row.Details["database_asset_id"])
	if assetID == "" {
		assetID = strings.TrimSpace(row.ID)
	}
	type matchEntry struct {
		id              string
		name            string
		namespace       string
		databaseAssetID string
		databaseEngine  string
		exactAsset      bool
	}
	var exactMatches, targetMatches []matchEntry
	for _, cand := range candidates {
		if cand.res.State != CredentialStateActive {
			continue
		}
		if explicitRef != "" && !strings.EqualFold(cand.res.Name, explicitRef) && !strings.EqualFold(cand.res.ID, explicitRef) {
			continue
		}
		for _, g := range cand.grants {
			if g.State != CredentialStateActive || g.Scope.Use != CredentialUseDatabase {
				continue
			}
			if !strings.EqualFold(g.Scope.Cluster, cluster) || !strings.EqualFold(g.Scope.Instance, instance) {
				continue
			}
			if engine != "" && strings.TrimSpace(g.Scope.DatabaseEngine) != "" &&
				!strings.EqualFold(strings.TrimSpace(g.Scope.DatabaseEngine), engine) {
				continue
			}
			entry := matchEntry{
				id:              cand.res.ID,
				name:            cand.res.Name,
				namespace:       g.Scope.Namespace,
				databaseAssetID: g.Scope.DatabaseAssetID,
				databaseEngine:  g.Scope.DatabaseEngine,
			}
			if explicitRef != "" {
				entry.exactAsset = true
				exactMatches = append(exactMatches, entry)
			} else if g.Scope.DatabaseAssetID != "" && (g.Scope.DatabaseAssetID == assetID || g.Scope.DatabaseAssetID == row.ID) {
				entry.exactAsset = true
				exactMatches = append(exactMatches, entry)
			} else if g.Scope.DatabaseAssetID == "" {
				// Avoid falsely matching unrelated cluster-level shared DB credentials onto
				// external/explicit-host catalog databases that have no matching database_name
				// or database_asset_id binding.
				if host != "" {
					grantDB := strings.TrimSpace(g.Scope.DatabaseName)
					if grantDB != "" && rowDB != "" && !strings.EqualFold(rowDB, "default") && strings.EqualFold(grantDB, rowDB) {
						exactMatches = append(exactMatches, entry)
					}
					continue
				}
				targetMatches = append(targetMatches, entry)
			}
		}
	}
	chosen := exactMatches
	if len(chosen) == 0 {
		chosen = targetMatches
	}
	if len(chosen) == 0 {
		return "unbound", nil
	}
	// Deduplicate by credential ID
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(chosen))
	sort.Slice(chosen, func(i, j int) bool {
		if chosen[i].name != chosen[j].name {
			return chosen[i].name < chosen[j].name
		}
		return chosen[i].id < chosen[j].id
	})
	for _, m := range chosen {
		if seen[m.id] {
			continue
		}
		seen[m.id] = true
		item := map[string]any{
			"credential_id":   m.id,
			"credential_name": m.name,
		}
		if m.namespace != "" {
			item["namespace"] = m.namespace
		}
		if m.databaseAssetID != "" {
			item["database_asset_id"] = m.databaseAssetID
		}
		if m.databaseEngine != "" {
			item["database_engine"] = m.databaseEngine
		}
		out = append(out, item)
	}
	if len(out) == 1 {
		return "bound", out
	}
	return "ambiguous", out
}

func catalogCredentialStatusFromBinding(bindStatus string) (credStatus string, missing bool) {
	switch bindStatus {
	case "bound":
		return "bound", false
	case "ambiguous":
		return "ambiguous", false
	default:
		return "missing_credential", true
	}
}

func resolveCatalogRepositoryCredentialStatus(row catalogRow, candidates map[string]*inventoryCredCandidate) (status string, credName string) {
	ref := strings.TrimSpace(row.Details["credential_ref"])
	vis := strings.ToLower(strings.TrimSpace(row.Details["visibility"]))
	if vis == "" && row.Attributes != nil {
		if rawVis, ok := row.Attributes["visibility"].(string); ok {
			vis = strings.ToLower(strings.TrimSpace(rawVis))
		}
	}
	if ref == "" {
		if vis == "public" {
			return "public_no_credential", ""
		}
		return "missing_credential", ""
	}
	if candidates == nil {
		return "bound", ref
	}
	for _, cand := range candidates {
		if cand.res.State != CredentialStateActive {
			continue
		}
		if strings.EqualFold(cand.res.Name, ref) || strings.EqualFold(cand.res.ID, ref) {
			return "bound", cand.res.Name
		}
	}
	return "missing_credential", ref
}

func enrichCatalogRowsCredentialStatus(h *GatewayHub, auth TokenAuth, kind string, rows []catalogRow) {
	if h == nil || h.credentialStore == nil || len(rows) == 0 {
		return
	}
	isAdmin := false
	if h.targetStore != nil {
		isAdmin = h.targetStore.UserIsPlatformAdmin(auth.UserID)
	}
	var userGrants []StoredGrant
	if !isAdmin && h.adminStore != nil {
		if g, err := h.adminStore.ListGrants(auth.UserID); err == nil {
			userGrants = g
		}
	}
	candidates, _, err := loadUserAuthorizedCredentials(h, auth, isAdmin, userGrants, false)
	if err != nil && len(candidates) == 0 {
		candidates = nil
	}
	for i := range rows {
		switch kind {
		case "database":
			if candidates == nil {
				continue
			}
			bindStatus, matched := resolveCatalogDatabaseCredentials(rows[i], candidates)
			credStatus, _ := catalogCredentialStatusFromBinding(bindStatus)
			rows[i].CredentialStatus = credStatus
			if len(matched) == 1 {
				if name, _ := matched[0]["credential_name"].(string); name != "" {
					rows[i].CredentialName = name
				}
			}
		case "repository":
			status, name := resolveCatalogRepositoryCredentialStatus(rows[i], candidates)
			rows[i].CredentialStatus = status
			if status == "bound" && name != "" {
				rows[i].CredentialName = name
			}
		}
	}
}

func executeUserScopedInventorySearch(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	req inventorySearchRequest,
) (inventorySearchResponse, error) {
	mode := strings.ToLower(strings.TrimSpace(req.MatchMode))
	if mode != "" && mode != "and" && mode != "or" {
		return inventorySearchResponse{}, fmt.Errorf("unsupported match_mode: %s (use 'and' or 'or')", req.MatchMode)
	}
	effectiveMode := "and"
	if mode == "or" {
		effectiveMode = "or"
	}
	resp, err := runUserScopedInventorySearch(ctx, h, auth, req, effectiveMode)
	if err != nil {
		return resp, err
	}
	// Automatic OR fallback when a multi-keyword AND query returns zero hits.
	terms, _ := normalizeSearchTerms(req.Query)
	if mode == "" && len(terms) > 1 && resp.Total == 0 {
		if fallback, fbErr := runUserScopedInventorySearch(ctx, h, auth, req, "or"); fbErr == nil && fallback.Total > 0 {
			fallback.MatchMode = "or_fallback"
			return fallback, nil
		}
	}
	if mode == "or" {
		resp.MatchMode = "or"
	}
	return resp, nil
}

func runUserScopedInventorySearch(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	req inventorySearchRequest,
	matchMode string,
) (inventorySearchResponse, error) {
	if h == nil || h.targetStore == nil {
		return inventorySearchResponse{}, errors.New("inventory_search_unavailable")
	}
	terms, err := normalizeSearchTerms(req.Query)
	if err != nil {
		return inventorySearchResponse{}, err
	}
	kindSet, err := normalizeInventorySearchKinds(req.Kinds)
	if err != nil {
		return inventorySearchResponse{}, err
	}
	limit := req.Limit
	if !req.unboundedInternal {
		if limit <= 0 {
			limit = inventorySearchDefaultLimit
		}
		if limit > inventorySearchMaxLimit {
			limit = inventorySearchMaxLimit
		}
	}
	filterCluster := strings.TrimSpace(req.Cluster)
	filterInstance := strings.TrimSpace(req.Instance)

	isAdmin := h.targetStore.UserIsPlatformAdmin(auth.UserID)
	var userGrants []StoredGrant
	if !isAdmin && h.adminStore != nil {
		if g, gErr := h.adminStore.ListGrants(auth.UserID); gErr == nil {
			userGrants = g
		}
	}

	// If caller explicitly filtered to a target they do not have access to, fail closed and surface unauthorized status.
	if !isAdmin && filterCluster != "" && filterInstance != "" &&
		!h.targetStore.UserCanUseTarget(auth.UserID, filterCluster, filterInstance) {
		deniedStatuses := make(map[string]string, len(kindSet))
		for k := range kindSet {
			deniedStatuses[k] = "unauthorized"
		}
		return inventorySearchResponse{
			Query:          strings.TrimSpace(req.Query),
			Scope:          inventorySearchScopeSummary{IsAdmin: false, AuthorizedTargetsCount: len(userGrants)},
			Partial:        true,
			CountsByKind:   map[string]int{},
			SourceStatuses: deniedStatuses,
			SourceErrors:   map[string]string{"target": "target_unauthorized"},
			Items:          []inventorySearchItem{},
		}, nil
	}

	var items []inventorySearchItem
	countsByKind := map[string]int{}
	sourceStatuses := map[string]string{}
	sourceErrors := map[string]string{}
	partial := false
	recordSourceIssue := func(kind, status string, err error) {
		sourceStatuses[kind] = status
		partial = true
		if err != nil {
			sourceErrors[kind] = sanitizeSecretText(err.Error())
		} else {
			sourceErrors[kind] = status
		}
	}
	markSourceOK := func(kind string) {
		if _, exists := sourceStatuses[kind]; exists {
			return
		}
		if countsByKind[kind] > 0 {
			sourceStatuses[kind] = "ok"
		} else {
			sourceStatuses[kind] = "empty"
		}
	}
	addItem := func(item inventorySearchItem) {
		countsByKind[item.Kind]++
		items = append(items, item)
	}

	// Load user-visible machines once (also used to cross-link bound machines onto credentials and related systems/websites).
	var visibleMachines []searchMachineRow
	var machineStatus string
	var machineErr error
	var machineSnapshots map[string]monitorResourceSnapshot
	if kindSet["machine"] || kindSet["credential"] || (req.IncludeRelated && (kindSet["system"] || kindSet["website"])) {
		visibleMachines, machineStatus, machineErr = loadUserAuthorizedMachines(ctx, h, auth)
		if machineErr == nil && (kindSet["machine"] || req.IncludeRelated) {
			machineSnapshots = loadMachineMonitorStatuses(ctx, h, auth, isAdmin, filterCluster)
		}
	}

	// 1. Machines
	if kindSet["machine"] {
		if machineErr != nil {
			recordSourceIssue("machine", machineStatus, machineErr)
		} else {
			for _, m := range visibleMachines {
				if !matchesTargetFilter(filterCluster, filterInstance, m.Cluster, m.Instance) {
					continue
				}
				active := true
				if m.Active != nil {
					active = *m.Active
				}
				state := "active"
				if !active {
					state = "inactive"
				}
				sshStatus, hasCred, snap := deriveMachineSSHStatus(m, machineSnapshots)
				if req.ActiveOnly && !active {
					continue
				}
				if req.HasSSHCredential && !hasCred {
					continue
				}
				if req.SSHReachable && (!active || !hasCred || sshStatus == "unreachable" || sshStatus == "non_ssh") {
					continue
				}
				targetStr := ""
				if m.Cluster != "" && m.Instance != "" {
					targetStr = m.Cluster + "/" + m.Instance
				}
				credName := ""
				sshUser := ""
				if m.SSHCredential != nil {
					credName = strings.TrimSpace(m.SSHCredential.CredentialName)
					sshUser = strings.TrimSpace(m.SSHCredential.Username)
				}
				primary := m.Name + " " + m.Address
				secondary := m.AssetID + " " + strings.Join(m.Tags, " ") + " " + credName
				credStatus := "bound"
				missingCred := !hasCred && active
				credKeywords := ""
				if !hasCred {
					credStatus = "missing_credential"
					if active {
						credKeywords = "缺凭据 missing_credential"
					}
				}
				full := strings.Join([]string{primary, secondary, targetStr, m.Kind, state, sshUser, sshStatus, credStatus, credKeywords}, " ")
				if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
					score += machineSSHStatusRankBonus(sshStatus)
					attrs := map[string]any{
						"address":            m.Address,
						"active":             active,
						"has_ssh_credential": hasCred,
						"ssh_status":         sshStatus,
						"credential_status":  credStatus,
					}
					if missingCred {
						attrs["missing_credential"] = true
					}
					if m.Kind != "" {
						attrs["machine_type"] = m.Kind
					}
					if len(m.Tags) > 0 {
						attrs["tags"] = m.Tags
					}
					if credName != "" {
						attrs["ssh_credential_name"] = credName
					}
					if sshUser != "" {
						attrs["ssh_username"] = sshUser
					}
					if snap != nil && snap.CollectedAtMs > 0 {
						attrs["last_probe_ms"] = snap.CollectedAtMs
					} else if m.LastSampleMs != nil && *m.LastSampleMs > 0 {
						attrs["last_probe_ms"] = *m.LastSampleMs
					}
					if reason := snapshotSSHReason(snap, sshStatus); reason != "" {
						attrs["ssh_reason"] = reason
					}
					addItem(inventorySearchItem{
						Kind:       "machine",
						ID:         m.AssetID,
						Name:       m.Name,
						Target:     targetStr,
						State:      state,
						Attributes: attrs,
						score:      score,
					})
				}
			}
			markSourceOK("machine")
		}
	}

	// Load user-visible credential metadata once when searching credentials or enriching database/repository/related rows.
	var credCandidates map[string]*inventoryCredCandidate
	var credStatus string
	var credErr error
	if kindSet["credential"] || kindSet["database"] || kindSet["repository"] || (req.IncludeRelated && (kindSet["system"] || kindSet["website"])) {
		credCandidates, credStatus, credErr = loadUserAuthorizedCredentials(h, auth, isAdmin, userGrants, req.IncludeRevoked)
	}

	// Pre-load database catalog rows when include_related is requested for system/website expansion.
	var relatedCatalogDBs []catalogRow
	if req.IncludeRelated && (kindSet["system"] || kindSet["website"]) {
		if cs := resolveResourceCatalogStore(h); cs != nil {
			if rows, dbErr := cs.ListCatalogRows(ctx, auth, "database", nil); dbErr == nil {
				relatedCatalogDBs = rows
			}
		}
	}

	// 2. Business Systems & Websites
	if kindSet["system"] || kindSet["website"] {
		bizStore := resolveBusinessInventoryStore(h)
		if bizStore == nil {
			if kindSet["system"] {
				recordSourceIssue("system", "unavailable", errors.New("business_inventory_store_unavailable"))
			}
			if kindSet["website"] {
				recordSourceIssue("website", "unavailable", errors.New("business_inventory_store_unavailable"))
			}
		} else if systems, sErr := bizStore.ListBusinessInventory(ctx, auth); sErr != nil {
			if kindSet["system"] {
				recordSourceIssue("system", "failed", sErr)
			}
			if kindSet["website"] {
				recordSourceIssue("website", "failed", sErr)
			}
		} else {
			for _, sys := range systems {
				if req.ActiveOnly && !sys.Active {
					continue
				}
				if kindSet["system"] {
					sysTarget := ""
					deploySummaries := make([]string, 0, len(sys.Deployments))
					targetMatched := filterCluster == "" && filterInstance == ""
					for _, d := range sys.Deployments {
						t := d.Cluster + "/" + d.Instance
						if sysTarget == "" {
							sysTarget = t
						}
						if matchesTargetFilter(filterCluster, filterInstance, d.Cluster, d.Instance) {
							targetMatched = true
						}
						entry := t + "/" + d.Namespace + "/" + d.Application
						if d.Database != "" {
							entry += " db:" + d.Database
						}
						deploySummaries = append(deploySummaries, entry)
					}
					siteURLs := make([]string, 0, len(sys.Websites))
					for _, w := range sys.Websites {
						u := websiteCanonicalIdentity(w)
						siteURLs = append(siteURLs, u)
						if sysTarget == "" && w.Cluster != "" && w.Instance != "" {
							sysTarget = w.Cluster + "/" + w.Instance
						}
						if matchesTargetFilter(filterCluster, filterInstance, w.Cluster, w.Instance) {
							targetMatched = true
						}
					}
					if targetMatched {
						primary := sys.Name
						secondary := sys.AssetID + " " + sys.Owner + " " + strings.Join(siteURLs, " ")
						full := primary + " " + secondary + " " + strings.Join(deploySummaries, " ")
						if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
							state := "active"
							if !sys.Active {
								state = "inactive"
							}
							attrs := map[string]any{
								"owner":          sys.Owner,
								"websites_count": len(sys.Websites),
								"deployments":    deploySummaries,
							}
							if len(siteURLs) > 0 {
								if len(siteURLs) > 8 {
									attrs["websites"] = siteURLs[:8]
								} else {
									attrs["websites"] = siteURLs
								}
							}
							if req.IncludeRelated {
								attachRelatedAssetsForSystem(attrs, sys, "", visibleMachines, machineSnapshots, relatedCatalogDBs, credCandidates)
							}
							addItem(inventorySearchItem{
								Kind:       "system",
								ID:         sys.AssetID,
								Name:       sys.Name,
								Target:     sysTarget,
								State:      state,
								Attributes: attrs,
								score:      score,
							})
						}
					}
				}
				if kindSet["website"] {
					for _, w := range sys.Websites {
						if !matchesTargetFilter(filterCluster, filterInstance, w.Cluster, w.Instance) {
							continue
						}
						canonical := websiteCanonicalIdentity(w)
						siteName := strings.TrimSpace(w.Name)
						if siteName == "" {
							siteName = w.Domain
						}
						targetStr := ""
						if w.Cluster != "" && w.Instance != "" {
							targetStr = w.Cluster + "/" + w.Instance
						}
						primary := siteName + " " + w.Domain
						secondary := canonical + " " + sys.Name + " " + strings.Join(w.Tags, " ")
						full := strings.Join([]string{primary, secondary, sys.AssetID, sys.Owner, targetStr, w.Environment}, " ")
						if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
							attrs := map[string]any{
								"url":         canonical,
								"domain":      w.Domain,
								"system_id":   sys.AssetID,
								"system_name": sys.Name,
							}
							if sys.Owner != "" {
								attrs["owner"] = sys.Owner
							}
							if w.Environment != "" {
								attrs["environment"] = w.Environment
							}
							if len(w.Tags) > 0 {
								attrs["tags"] = w.Tags
							}
							if req.IncludeRelated {
								attachRelatedAssetsForSystem(attrs, sys, w.Domain, visibleMachines, machineSnapshots, relatedCatalogDBs, credCandidates)
							}
							addItem(inventorySearchItem{
								Kind:       "website",
								ID:         sys.AssetID + ":" + canonical,
								Name:       siteName,
								Target:     targetStr,
								State:      map[bool]string{true: "active", false: "inactive"}[sys.Active],
								Attributes: attrs,
								score:      score,
							})
						}
					}
				}
			}
			if kindSet["system"] {
				markSourceOK("system")
			}
			if kindSet["website"] {
				markSourceOK("website")
			}
		}
	}

	// 3. Clusters
	if kindSet["cluster"] {
		clStore := resolveClusterInventoryStore(h)
		if clStore == nil {
			recordSourceIssue("cluster", "unavailable", errors.New("cluster_inventory_store_unavailable"))
		} else if clusters, cErr := clStore.ListInventoryClusters(ctx, auth); cErr != nil {
			recordSourceIssue("cluster", "failed", cErr)
		} else {
			for _, cl := range clusters {
				if !matchesTargetFilter(filterCluster, filterInstance, cl.Cluster, cl.Instance) {
					continue
				}
				nsNames := make([]string, 0, len(cl.Namespaces))
				for _, ns := range cl.Namespaces {
					nsNames = append(nsNames, ns.Name)
				}
				targetStr := cl.Cluster + "/" + cl.Instance
				primary := cl.Name + " " + cl.AssetID
				secondary := targetStr + " " + strings.Join(nsNames, " ")
				full := primary + " " + secondary + " " + cl.Status + " " + cl.Scope
				if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
					attrs := map[string]any{
						"scope":            cl.Scope,
						"namespaces_count": len(cl.Namespaces),
					}
					if len(nsNames) > 0 {
						if len(nsNames) > 15 {
							attrs["namespaces"] = nsNames[:15]
						} else {
							attrs["namespaces"] = nsNames
						}
					}
					addItem(inventorySearchItem{
						Kind:       "cluster",
						ID:         cl.AssetID,
						Name:       cl.Name,
						Target:     targetStr,
						State:      cl.Status,
						Attributes: attrs,
						score:      score,
					})
				}
			}
			markSourceOK("cluster")
		}
	}

	// 4. Catalog Assets (repository / database / image)
	catStore := resolveResourceCatalogStore(h)
	for _, kind := range []string{"repository", "database", "image"} {
		if !kindSet[kind] {
			continue
		}
		if catStore == nil {
			recordSourceIssue(kind, "unavailable", errors.New("resource_catalog_store_unavailable"))
			continue
		}
		rows, rErr := catStore.ListCatalogRows(ctx, auth, kind, nil)
		if rErr != nil {
			recordSourceIssue(kind, "failed", rErr)
			continue
		}
		for _, row := range rows {
			if !matchesTargetFilter(filterCluster, filterInstance, row.Cluster, row.Instance) {
				continue
			}
			targetStr := ""
			if row.Cluster != "" && row.Instance != "" {
				targetStr = row.Cluster + "/" + row.Instance
			}
			attrs := map[string]any{}
			if row.Environment != "" {
				attrs["environment"] = row.Environment
			}
			extra := []string{row.Environment, targetStr}
			switch kind {
			case "repository":
				for _, k := range []string{"provider", "url", "default_branch", "credential_ref", "org", "visibility"} {
					if v := strings.TrimSpace(row.Details[k]); v != "" && safeManifestAttrValue(v) {
						attrs[k] = v
						extra = append(extra, v)
					}
				}
				repoCredStatus, _ := resolveCatalogRepositoryCredentialStatus(row, credCandidates)
				attrs["credential_status"] = repoCredStatus
				if repoCredStatus == "missing_credential" {
					attrs["missing_credential"] = true
					extra = append(extra, "缺凭据", "missing_credential")
				}
			case "database":
				// Deliberately never expose secrets/passwords; only non-secret coordinates and real authorized bindings.
				for _, k := range []string{"engine", "host", "port", "database"} {
					if v := strings.TrimSpace(row.Details[k]); v != "" && safeManifestAttrValue(v) {
						attrs[k] = v
						extra = append(extra, v)
					}
				}
				if credCandidates != nil {
					bindStatus, matched := resolveCatalogDatabaseCredentials(row, credCandidates)
					attrs["binding_status"] = bindStatus
					dbCredStatus, missing := catalogCredentialStatusFromBinding(bindStatus)
					attrs["credential_status"] = dbCredStatus
					if missing {
						attrs["missing_credential"] = true
						extra = append(extra, "缺凭据", "missing_credential")
					}
					if len(matched) > 0 {
						attrs["matched_credentials"] = matched
						for _, mc := range matched {
							if cname, _ := mc["credential_name"].(string); cname != "" {
								extra = append(extra, cname)
							}
						}
						if len(matched) == 1 {
							attrs["credential_ref"] = matched[0]["credential_name"]
							attrs["credential_id"] = matched[0]["credential_id"]
						}
					}
				} else if credErr != nil {
					attrs["binding_status"] = "credential_source_unavailable"
				}
			case "image":
				for _, k := range []string{"registry", "repository", "version", "digest"} {
					if v := strings.TrimSpace(row.Details[k]); v != "" && safeManifestAttrValue(v) {
						attrs[k] = v
						extra = append(extra, v)
					}
				}
			}
			primary := row.Name
			secondary := row.ID + " " + strings.Join(extra, " ")
			full := primary + " " + secondary
			if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
				addItem(inventorySearchItem{
					Kind:       kind,
					ID:         row.ID,
					Name:       row.Name,
					Target:     targetStr,
					Attributes: attrs,
					score:      score,
				})
			}
		}
		markSourceOK(kind)
	}

	// 5. Credentials (strict per-user scope, zero secret payload ever touched)
	if kindSet["credential"] {
		if credErr != nil && len(credCandidates) == 0 {
			recordSourceIssue("credential", credStatus, credErr)
		} else {
			if credErr != nil {
				recordSourceIssue("credential", credStatus, credErr)
			}
			// Cross-link machines strictly from the user's already-filtered visibleMachines.
			machinesByCred := map[string][]string{}
			machineSearchTextByCred := map[string][]string{}
			for _, m := range visibleMachines {
				if m.SSHCredential == nil {
					continue
				}
				label := m.Name
				if m.Address != "" {
					label = fmt.Sprintf("%s(%s)", m.Name, m.Address)
				}
				searchTxt := strings.Join([]string{m.Name, m.Address, m.AssetID, m.SSHCredential.Username}, " ")
				if cid := strings.TrimSpace(m.SSHCredential.CredentialID); cid != "" {
					machinesByCred[cid] = append(machinesByCred[cid], label)
					machineSearchTextByCred[cid] = append(machineSearchTextByCred[cid], searchTxt)
				}
				if cname := strings.TrimSpace(m.SSHCredential.CredentialName); cname != "" {
					machinesByCred[cname] = append(machinesByCred[cname], label)
					machineSearchTextByCred[cname] = append(machineSearchTextByCred[cname], searchTxt)
				}
			}

			for _, cand := range credCandidates {
				c := cand.res
				targetStrings := make([]string, 0, len(cand.grants))
				uses := make([]string, 0, len(cand.grants))
				seenT := map[string]bool{}
				seenU := map[string]bool{}
				targetMatched := filterCluster == "" && filterInstance == ""
				for _, g := range cand.grants {
					if g.State != CredentialStateActive {
						continue
					}
					t := g.Scope.Cluster + "/" + g.Scope.Instance
					if !seenT[t] {
						seenT[t] = true
						targetStrings = append(targetStrings, t)
					}
					if g.Scope.Use != "" && !seenU[string(g.Scope.Use)] {
						seenU[string(g.Scope.Use)] = true
						uses = append(uses, string(g.Scope.Use))
					}
					if matchesTargetFilter(filterCluster, filterInstance, g.Scope.Cluster, g.Scope.Instance) {
						targetMatched = true
					}
				}
				if !targetMatched {
					continue
				}
				sort.Strings(targetStrings)
				sort.Strings(uses)

				boundMachines := machinesByCred[c.ID]
				if len(boundMachines) == 0 {
					boundMachines = machinesByCred[c.Name]
				}
				machineSearch := append([]string{}, machineSearchTextByCred[c.ID]...)
				machineSearch = append(machineSearch, machineSearchTextByCred[c.Name]...)

				typeLabel := credentialTypeSearchLabel(c.Type)
				scopeLabel := "个人 personal"
				if c.Scope == CredentialScopePlatform {
					scopeLabel = "平台 platform"
				}
				primary := c.Name
				secondary := strings.Join([]string{c.Description, typeLabel, string(c.Type), strings.Join(machineSearch, " ")}, " ")
				full := strings.Join([]string{primary, secondary, c.ID, scopeLabel, strings.Join(targetStrings, " "), strings.Join(uses, " ")}, " ")

				if score, ok := scoreInventoryMatchWithMode(terms, matchMode, primary, secondary, full); ok {
					attrs := map[string]any{
						"credential_type": string(c.Type),
						"type_label":      typeLabel,
						"scope":           string(c.Scope),
						"targets":         targetStrings,
						"uses":            uses,
					}
					if len(boundMachines) > 0 {
						attrs["bound_machines_count"] = len(boundMachines)
						if len(boundMachines) > 6 {
							attrs["bound_machines"] = boundMachines[:6]
						} else {
							attrs["bound_machines"] = boundMachines
						}
					}
					targetSummary := ""
					if len(targetStrings) > 0 {
						targetSummary = targetStrings[0]
						if len(targetStrings) > 1 {
							targetSummary += fmt.Sprintf(" (+%d)", len(targetStrings)-1)
						}
					}
					addItem(inventorySearchItem{
						Kind:        "credential",
						ID:          c.ID,
						Name:        c.Name,
						Description: c.Description,
						Target:      targetSummary,
						State:       string(c.State),
						Attributes:  attrs,
						score:       score,
					})
				}
			}
			markSourceOK("credential")
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		return items[i].Name < items[j].Name
	})

	total := len(items)
	truncated := false
	if limit > 0 && total > limit {
		items = items[:limit]
		truncated = true
	}
	if items == nil {
		items = []inventorySearchItem{}
	}
	scopeSummary := inventorySearchScopeSummary{IsAdmin: isAdmin}
	if !isAdmin {
		scopeSummary.AuthorizedTargetsCount = len(userGrants)
	}
	resp := inventorySearchResponse{
		Query:          strings.TrimSpace(req.Query),
		Scope:          scopeSummary,
		Total:          total,
		Returned:       len(items),
		Truncated:      truncated,
		Partial:        partial,
		CountsByKind:   countsByKind,
		SourceStatuses: sourceStatuses,
		Items:          items,
	}
	if resp.Query != "" {
		if total == 0 {
			resp.ResolutionStatus = "unresolved"
		} else if len(countsByKind) == 1 {
			resp.ResolutionStatus = "resolved"
		} else {
			matchedKinds := make([]string, 0, len(countsByKind))
			for k := range countsByKind {
				matchedKinds = append(matchedKinds, k)
			}
			sort.Strings(matchedKinds)
			resp.ResolutionStatus = "ambiguous"
			resp.AmbiguityHint = fmt.Sprintf(
				"query matched multiple asset kinds (%s); verify exact kind, target, and link_kind=verified_edge before connecting or mutating",
				strings.Join(matchedKinds, ", "),
			)
		}
	}
	if len(sourceErrors) > 0 {
		resp.SourceErrors = sourceErrors
	}
	return resp, nil
}

// attachRelatedAssetsForSystem performs 1-hop graph expansion for a matched
// business system or website, surfacing candidate reachable machines and
// databases in the same response so AI sessions avoid multi-round blind sweeps.
func attachRelatedAssetsForSystem(
	attrs map[string]any,
	sys inventoryBusinessSystem,
	siteDomain string,
	machines []searchMachineRow,
	machineSnapshots map[string]monitorResourceSnapshot,
	catalogDBs []catalogRow,
	credCandidates map[string]*inventoryCredCandidate,
) {
	keywords := make([]string, 0, 8)
	addKW := func(raw string) {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if len([]rune(raw)) < 2 {
			return
		}
		for _, existing := range keywords {
			if existing == raw {
				return
			}
		}
		keywords = append(keywords, raw)
	}
	addKW(sys.Name)
	addKW(strings.TrimPrefix(strings.ToLower(sys.AssetID), "sys-"))
	if owner := strings.TrimSpace(sys.Owner); owner != "" {
		addKW(owner)
		// Split compound owner names such as "后勤与安保处" into searchable fragments.
		for _, sep := range []string{"与", "及", "、", "/", " "} {
			if strings.Contains(owner, sep) {
				for _, part := range strings.Split(owner, sep) {
					p := strings.TrimRight(strings.TrimSpace(part), "处部室中心办")
					if len([]rune(p)) >= 2 {
						addKW(p)
					}
				}
			}
		}
	}
	if d := strings.ToLower(strings.TrimSpace(siteDomain)); d != "" {
		addKW(d)
		if hostPrefix, _, ok := strings.Cut(d, "."); ok && len(hostPrefix) >= 3 {
			addKW(hostPrefix)
		}
	}
	deployTargets := map[string]bool{}
	deployDBs := map[string]bool{}
	for _, dep := range sys.Deployments {
		if dep.Cluster != "" && dep.Instance != "" {
			deployTargets[strings.ToLower(dep.Cluster+"/"+dep.Instance)] = true
		}
		if strings.TrimSpace(dep.Application) != "" {
			addKW(dep.Application)
		}
		if strings.TrimSpace(dep.Database) != "" {
			deployDBs[strings.ToLower(strings.TrimSpace(dep.Database))] = true
			addKW(dep.Database)
		}
	}
	for _, site := range sys.Websites {
		if site.Cluster != "" && site.Instance != "" {
			deployTargets[strings.ToLower(site.Cluster+"/"+site.Instance)] = true
		}
	}
	sysBindingTag := strings.ToLower("sys:" + strings.TrimSpace(sys.AssetID))

	type scoredMachine struct {
		score int
		entry map[string]any
	}
	var relMachines []scoredMachine
	for _, m := range machines {
		sshStatus, hasCred, snap := deriveMachineSSHStatus(m, machineSnapshots)
		if sshStatus == "inactive" {
			continue
		}
		hasExplicitSysTag := false
		if sysBindingTag != "sys:" {
			for _, tag := range m.Tags {
				if strings.ToLower(strings.TrimSpace(tag)) == sysBindingTag {
					hasExplicitSysTag = true
					break
				}
			}
		}
		hasDeployTargetEdge := m.Cluster != "" && m.Instance != "" && deployTargets[strings.ToLower(m.Cluster+"/"+m.Instance)]
		hay := strings.ToLower(strings.Join([]string{m.AssetID, m.Name, m.Address, strings.Join(m.Tags, " ")}, " "))
		kwScore := 0
		for _, kw := range keywords {
			if strings.Contains(hay, kw) {
				kwScore += 40
			}
		}
		linkKind := ""
		relation := ""
		score := 0
		switch {
		case hasExplicitSysTag:
			linkKind = "verified_edge"
			relation = "bound_to"
			score = 1000 + kwScore
		case hasDeployTargetEdge:
			linkKind = "verified_edge"
			relation = "deployed_to"
			score = 800 + kwScore
		case kwScore > 0:
			linkKind = "heuristic_match"
			relation = "keyword_candidate"
			score = kwScore
		default:
			continue
		}
		score += machineSSHStatusRankBonus(sshStatus)
		entry := map[string]any{
			"asset_id":           m.AssetID,
			"name":               m.Name,
			"address":            m.Address,
			"link_kind":          linkKind,
			"relation":           relation,
			"has_ssh_credential": hasCred,
			"ssh_status":         sshStatus,
			"credential_status":  map[bool]string{true: "bound", false: "missing_credential"}[hasCred],
		}
		if !hasCred {
			entry["missing_credential"] = true
		}
		if m.Cluster != "" && m.Instance != "" {
			entry["target"] = m.Cluster + "/" + m.Instance
		}
		if m.SSHCredential != nil && strings.TrimSpace(m.SSHCredential.CredentialName) != "" {
			entry["ssh_credential_name"] = strings.TrimSpace(m.SSHCredential.CredentialName)
		}
		if snap != nil && snap.CollectedAtMs > 0 {
			entry["last_probe_ms"] = snap.CollectedAtMs
		} else if m.LastSampleMs != nil && *m.LastSampleMs > 0 {
			entry["last_probe_ms"] = *m.LastSampleMs
		}
		if reason := snapshotSSHReason(snap, sshStatus); reason != "" {
			entry["ssh_reason"] = reason
		}
		relMachines = append(relMachines, scoredMachine{score: score, entry: entry})
	}
	sort.SliceStable(relMachines, func(i, j int) bool {
		return relMachines[i].score > relMachines[j].score
	})
	if len(relMachines) > 0 {
		limit := min(len(relMachines), 8)
		out := make([]map[string]any, 0, limit)
		for i := 0; i < limit; i++ {
			out = append(out, relMachines[i].entry)
		}
		attrs["related_machines"] = out
	}

	type scoredDB struct {
		verified bool
		entry    map[string]any
	}
	var relDBs []scoredDB
	seenDB := map[string]bool{}
	for _, row := range catalogDBs {
		hay := strings.ToLower(strings.Join([]string{
			row.ID, row.Name, row.Details["engine"], row.Details["host"], row.Details["database"],
		}, " "))
		verifiedEdge := deployDBs[strings.ToLower(row.ID)] || deployDBs[strings.ToLower(row.Name)] || deployDBs[strings.ToLower(row.Details["database"])]
		keywordMatched := false
		if !verifiedEdge {
			for _, kw := range keywords {
				if strings.Contains(hay, kw) {
					keywordMatched = true
					break
				}
			}
		}
		if (!verifiedEdge && !keywordMatched) || seenDB[row.ID] {
			continue
		}
		seenDB[row.ID] = true
		linkKind := "heuristic_match"
		relation := "keyword_candidate"
		if verifiedEdge {
			linkKind = "verified_edge"
			relation = "uses_database"
		}
		entry := map[string]any{
			"id":        row.ID,
			"name":      row.Name,
			"link_kind": linkKind,
			"relation":  relation,
		}
		for _, k := range []string{"engine", "host", "port", "database"} {
			if v := strings.TrimSpace(row.Details[k]); v != "" && safeManifestAttrValue(v) {
				entry[k] = v
			}
		}
		if row.Cluster != "" && row.Instance != "" {
			entry["target"] = row.Cluster + "/" + row.Instance
		}
		if credCandidates != nil {
			bindStatus, matched := resolveCatalogDatabaseCredentials(row, credCandidates)
			dbCredStatus, missing := catalogCredentialStatusFromBinding(bindStatus)
			entry["credential_status"] = dbCredStatus
			if missing {
				entry["missing_credential"] = true
			}
			if len(matched) == 1 {
				entry["credential_ref"] = matched[0]["credential_name"]
			}
		}
		relDBs = append(relDBs, scoredDB{verified: verifiedEdge, entry: entry})
	}
	sort.SliceStable(relDBs, func(i, j int) bool {
		if relDBs[i].verified != relDBs[j].verified {
			return relDBs[i].verified
		}
		return false
	})
	if len(relDBs) > 0 {
		limit := min(len(relDBs), 8)
		out := make([]map[string]any, 0, limit)
		for i := 0; i < limit; i++ {
			out = append(out, relDBs[i].entry)
		}
		attrs["related_databases"] = out
	}
}
