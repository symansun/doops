package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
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
	"knowledge",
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
	"knowledge":  true,
}

type inventorySearchRequest struct {
	Query             string   `json:"query"`
	Kinds             []string `json:"kinds,omitempty"`
	Cluster           string   `json:"cluster,omitempty"`
	Instance          string   `json:"instance,omitempty"`
	Limit             int      `json:"limit,omitempty"`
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
	Query          string                      `json:"query"`
	Scope          inventorySearchScopeSummary `json:"scope"`
	Total          int                         `json:"total"`
	Returned       int                         `json:"returned"`
	Truncated      bool                        `json:"truncated"`
	Partial        bool                        `json:"partial,omitempty"`
	CountsByKind   map[string]int              `json:"counts_by_kind"`
	SourceStatuses map[string]string           `json:"source_statuses,omitempty"`
	SourceErrors   map[string]string           `json:"source_errors,omitempty"`
	Items          []inventorySearchItem       `json:"items"`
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
		if method == gatewayKBReadMethod {
			handleGatewayKBReadReverseRPC(h, agent, id, rawParams)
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
	Tags          []string `json:"tags,omitempty"`
	SSHCredential *struct {
		CredentialID   string `json:"credential_id,omitempty"`
		CredentialName string `json:"credential_name,omitempty"`
		Username       string `json:"username,omitempty"`
		SSHPort        int    `json:"ssh_port,omitempty"`
	} `json:"ssh_credential,omitempty"`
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
		case "kb", "knowledge_base", "knowledge-base", "doc", "docs", "runbook", "postmortem":
			norm = "knowledge"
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

func scoreInventoryMatch(terms []string, primary, secondary, full string) (int, bool) {
	if len(terms) == 0 {
		return 10, true
	}
	lowPrimary := strings.ToLower(primary)
	lowSecondary := strings.ToLower(secondary)
	lowFull := strings.ToLower(full)
	score := 0
	for _, term := range terms {
		if !strings.Contains(lowFull, term) {
			return 0, false
		}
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
			if g.Scope.DatabaseAssetID != "" && (g.Scope.DatabaseAssetID == assetID || g.Scope.DatabaseAssetID == row.ID) {
				entry.exactAsset = true
				exactMatches = append(exactMatches, entry)
			} else if g.Scope.DatabaseAssetID == "" {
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

func executeUserScopedInventorySearch(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	req inventorySearchRequest,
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

	// Load user-visible machines once (also used to cross-link bound machines onto credentials).
	var visibleMachines []searchMachineRow
	var machineStatus string
	var machineErr error
	if kindSet["machine"] || kindSet["credential"] {
		visibleMachines, machineStatus, machineErr = loadUserAuthorizedMachines(ctx, h, auth)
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
				full := strings.Join([]string{primary, secondary, targetStr, m.Kind, state, sshUser}, " ")
				if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
					attrs := map[string]any{
						"address": m.Address,
						"active":  active,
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
						if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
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
						if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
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
				if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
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

	// Load user-visible credential metadata once when searching credentials or enriching database catalog rows.
	var credCandidates map[string]*inventoryCredCandidate
	var credStatus string
	var credErr error
	if kindSet["credential"] || kindSet["database"] {
		credCandidates, credStatus, credErr = loadUserAuthorizedCredentials(h, auth, isAdmin, userGrants, req.IncludeRevoked)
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
			if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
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

				if score, ok := scoreInventoryMatch(terms, primary, secondary, full); ok {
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

	// 6. Control-Plane Knowledge Base (global + cluster + target scoped)
	if kindSet["knowledge"] {
		kbItems, kbStatus, kbErr := searchControlPlaneKnowledgeItems(ctx, h, auth, terms, filterCluster, filterInstance)
		if kbErr != nil {
			recordSourceIssue("knowledge", kbStatus, kbErr)
		} else {
			for _, item := range kbItems {
				addItem(item)
			}
			markSourceOK("knowledge")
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
	if len(sourceErrors) > 0 {
		resp.SourceErrors = sourceErrors
	}
	return resp, nil
}
