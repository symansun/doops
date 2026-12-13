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
	Query        string                      `json:"query"`
	Scope        inventorySearchScopeSummary `json:"scope"`
	Total        int                         `json:"total"`
	Returned     int                         `json:"returned"`
	Truncated    bool                        `json:"truncated"`
	CountsByKind map[string]int              `json:"counts_by_kind"`
	Items        []inventorySearchItem       `json:"items"`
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

func loadUserAuthorizedMachines(ctx context.Context, h *GatewayHub, auth TokenAuth) []searchMachineRow {
	machStore := resolveMachineInventoryStore(h)
	if machStore == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/assets/machines", nil)
	if err != nil {
		return nil
	}
	raw, err := machStore.ReadMachineInventory(req, auth)
	if err != nil {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var decoded struct {
		Machines []searchMachineRow `json:"machines"`
	}
	if json.Unmarshal(encoded, &decoded) != nil {
		return nil
	}
	return decoded.Machines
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

	// If caller explicitly filtered to a target they do not have access to, fail closed with empty results.
	if !isAdmin && filterCluster != "" && filterInstance != "" &&
		!h.targetStore.UserCanUseTarget(auth.UserID, filterCluster, filterInstance) {
		return inventorySearchResponse{
			Query:        strings.TrimSpace(req.Query),
			Scope:        inventorySearchScopeSummary{IsAdmin: false, AuthorizedTargetsCount: len(userGrants)},
			CountsByKind: map[string]int{},
			Items:        []inventorySearchItem{},
		}, nil
	}

	var items []inventorySearchItem
	countsByKind := map[string]int{}
	addItem := func(item inventorySearchItem) {
		countsByKind[item.Kind]++
		items = append(items, item)
	}

	// Load user-visible machines once (also used to cross-link bound machines onto credentials).
	var visibleMachines []searchMachineRow
	if kindSet["machine"] || kindSet["credential"] {
		visibleMachines = loadUserAuthorizedMachines(ctx, h, auth)
	}

	// 1. Machines
	if kindSet["machine"] {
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
	}

	// 2. Business Systems & Websites
	if kindSet["system"] || kindSet["website"] {
		if bizStore := resolveBusinessInventoryStore(h); bizStore != nil {
			if systems, sErr := bizStore.ListBusinessInventory(ctx, auth); sErr == nil {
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
			}
		}
	}

	// 3. Clusters
	if kindSet["cluster"] {
		if clStore := resolveClusterInventoryStore(h); clStore != nil {
			if clusters, cErr := clStore.ListInventoryClusters(ctx, auth); cErr == nil {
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
			}
		}
	}

	// 4. Catalog Assets (repository / database / image)
	if catStore := resolveResourceCatalogStore(h); catStore != nil {
		for _, kind := range []string{"repository", "database", "image"} {
			if !kindSet[kind] {
				continue
			}
			rows, rErr := catStore.ListCatalogRows(ctx, auth, kind, nil)
			if rErr != nil {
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
					// Deliberately never expose secrets/passwords; only non-secret coordinates.
					for _, k := range []string{"engine", "database", "credential_ref"} {
						if v := strings.TrimSpace(row.Details[k]); v != "" && safeManifestAttrValue(v) {
							attrs[k] = v
							extra = append(extra, v)
						}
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
		}
	}

	// 5. Credentials (strict per-user scope, zero secret payload ever touched)
	if kindSet["credential"] && h.credentialStore != nil {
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

		type credCandidate struct {
			res       CredentialResource
			grants    []CredentialGrant
			canManage bool
		}
		candidates := map[string]*credCandidate{}

		if isAdmin {
			if list, lErr := h.credentialStore.ListCredentials(CredentialListFilter{}); lErr == nil {
				for _, c := range list {
					if !req.IncludeRevoked && c.State != CredentialStateActive {
						continue
					}
					grants, _ := h.credentialStore.CredentialGrants(c.ID)
					candidates[c.ID] = &credCandidate{res: c, grants: grants, canManage: true}
				}
			}
		} else {
			// A) User's own personal credentials.
			if own, lErr := h.credentialStore.ListCredentials(CredentialListFilter{ActorID: auth.UserID}); lErr == nil {
				for _, c := range own {
					if !req.IncludeRevoked && c.State != CredentialStateActive {
						continue
					}
					grants, _ := h.credentialStore.CredentialGrants(c.ID)
					candidates[c.ID] = &credCandidate{res: c, grants: grants, canManage: true}
				}
			}
			// B) Active credentials bound to any target this user has a grant for.
			seenTargets := map[string]bool{}
			for _, g := range userGrants {
				key := g.Cluster + "/" + g.Instance
				if seenTargets[key] {
					continue
				}
				seenTargets[key] = true
				entries, eErr := h.credentialStore.ListCredentialAccess(auth.UserID, g.Cluster, g.Instance)
				if eErr != nil {
					continue
				}
				for _, entry := range entries {
					if existing, exists := candidates[entry.ID]; exists {
						if !existing.canManage {
							existing.grants = append(existing.grants, entry.Grants...)
						}
						continue
					}
					// Strip management-only identity fields (owner_id/created_by) for non-owned credentials.
					sanitized := CredentialResource{
						ID:          entry.ID,
						Name:        entry.Name,
						Description: entry.Description,
						Scope:       entry.Scope,
						Type:        entry.Type,
						State:       entry.State,
						UpdatedAt:   entry.UpdatedAt,
					}
					candidates[entry.ID] = &credCandidate{res: sanitized, grants: entry.Grants, canManage: false}
				}
			}
		}

		for _, cand := range candidates {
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
	return inventorySearchResponse{
		Query:        strings.TrimSpace(req.Query),
		Scope:        scopeSummary,
		Total:        total,
		Returned:     len(items),
		Truncated:    truncated,
		CountsByKind: countsByKind,
		Items:        items,
	}, nil
}
