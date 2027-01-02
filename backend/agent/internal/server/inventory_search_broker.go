package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	inventorySearchMCPToolName = "inventory_search"
	envInventorySearchSock     = "DOOPS_INVENTORY_SEARCH_SOCK"
)

type gatewayReverseRPCCaller func(ctx context.Context, method string, params any) (json.RawMessage, error)

type activeInventorySearchBinding struct {
	bindID      string
	searchToken string
	ApplyMode   bool
	callGateway gatewayReverseRPCCaller
}

type localInventorySearchBrokerRequest struct {
	SessionID string `json:"session_id"`
	inventorySearchRequest
}

var inventorySearchBroker = struct {
	sync.Mutex
	socketPath string
	listener   net.Listener
	server     *http.Server
	bySession  map[string]activeInventorySearchBinding
}{bySession: make(map[string]activeInventorySearchBinding)}

func inventorySearchSocketPath() string {
	if custom := strings.TrimSpace(os.Getenv(envInventorySearchSock)); custom != "" {
		return custom
	}
	candidate := filepath.Join(workspaceRoot(), ".inventory-search.sock")
	if len(candidate) <= 95 {
		return candidate
	}
	sum := sha256.Sum256([]byte(candidate))
	return filepath.Join("/tmp", "doops-inv-"+hex.EncodeToString(sum[:6])+".sock")
}

func ensureInventorySearchBrokerLocked(sockPath string) error {
	if inventorySearchBroker.listener != nil && inventorySearchBroker.socketPath == sockPath {
		return nil
	}
	if inventorySearchBroker.server != nil {
		_ = inventorySearchBroker.server.Close()
		inventorySearchBroker.server = nil
		inventorySearchBroker.listener = nil
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0700); err != nil {
		return err
	}
	_ = os.Remove(sockPath)
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(sockPath)
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/search", handleLocalInventorySearchBrokerHTTP)
	mux.HandleFunc("/monitor-read", handleLocalMonitorReadBrokerHTTP)
	mux.HandleFunc("/readonly-exec", handleLocalReadOnlyExecBrokerHTTP)
	mux.HandleFunc("/skill-exec", handleLocalSkillExecBrokerHTTP)
	mux.HandleFunc("/ssh-exec", handleLocalSSHExecBrokerHTTP)
	srv := &http.Server{Handler: mux}
	inventorySearchBroker.socketPath = sockPath
	inventorySearchBroker.listener = listener
	inventorySearchBroker.server = srv
	go func() {
		_ = srv.Serve(listener)
	}()
	return nil
}

// bindSessionInventorySearch attaches an ephemeral Gateway-issued search_token
// to an active doops_agent_prompt session on the Agent's 0600 local broker
// socket and returns an idempotent unbind closure.
func bindSessionInventorySearch(sessionID, searchToken string, caller gatewayReverseRPCCaller) func() {
	return bindSessionInventorySearchWithOptions(sessionID, searchToken, false, caller)
}

func bindSessionInventorySearchWithOptions(sessionID, searchToken string, applyMode bool, caller gatewayReverseRPCCaller) func() {
	sessionID = strings.TrimSpace(sessionID)
	searchToken = strings.TrimSpace(searchToken)
	if sessionID == "" || searchToken == "" || caller == nil {
		return func() {}
	}
	bindID := "sbind_" + randomHex(12)
	sockPath := inventorySearchSocketPath()
	inventorySearchBroker.Lock()
	_ = ensureInventorySearchBrokerLocked(sockPath)
	inventorySearchBroker.bySession[sessionID] = activeInventorySearchBinding{
		bindID:      bindID,
		searchToken: searchToken,
		ApplyMode:   applyMode,
		callGateway: caller,
	}
	inventorySearchBroker.Unlock()
	return func() {
		inventorySearchBroker.Lock()
		if cur, ok := inventorySearchBroker.bySession[sessionID]; ok && cur.bindID == bindID {
			delete(inventorySearchBroker.bySession, sessionID)
		}
		inventorySearchBroker.Unlock()
		clearSSHExecSessionFailures(sessionID)
	}
}

func handleLocalInventorySearchBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localInventorySearchBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid search broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		http.Error(w, "inventory_search_unavailable: no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.callGateway(ctx, gatewayInventorySearchMethod, gatewayReverseInventorySearchParams{
		SearchToken:            binding.searchToken,
		inventorySearchRequest: req.inventorySearchRequest,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalInventorySearchBroker(ctx context.Context, boundSessionID string, req inventorySearchRequest) (inventorySearchResponse, error) {
	sockPath := inventorySearchSocketPath()
	client := &http.Client{
		Timeout: 22 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localInventorySearchBrokerRequest{
		SessionID:              boundSessionID,
		inventorySearchRequest: req,
	})
	if err != nil {
		return inventorySearchResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://inventory-search.local/search", bytes.NewReader(payload))
	if err != nil {
		return inventorySearchResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return inventorySearchResponse{}, fmt.Errorf("inventory_search_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return inventorySearchResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("inventory_search_failed (HTTP %d)", resp.StatusCode)
		}
		return inventorySearchResponse{}, errors.New(msg)
	}
	var parsed inventorySearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return inventorySearchResponse{}, fmt.Errorf("inventory_search_invalid_response: %v", err)
	}
	return parsed, nil
}

func inventorySearchMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        inventorySearchMCPToolName,
		"description": "Search DoOps platform assets, websites, machines, clusters, repositories, databases, images, and non-secret credential metadata (including credential remarks/description, bound machines, and machine SSH reachability status) within the current logged-in user's authorized global scope. Never returns secret payloads. Tip: pass active_only=true, ssh_reachable=true (or has_ssh_credential=true) to skip offline/unmanaged hosts, include_related=true to expand system/website -> related machines & databases in ONE call, and match_mode='or' for multi-synonym queries (automatic OR fallback also runs when strict AND yields 0 results).",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"query": map[string]interface{}{
					"type":        "string",
					"description": "Space-separated keywords matching name, credential description/remark, IP address, domain, URL, tag, machine name, owner, or target cluster/instance. Empty string lists top visible items.",
				},
				"kinds": map[string]interface{}{
					"type":        "array",
					"description": "Optional resource kinds filter: credential, machine, website, system, cluster, repository, database, image.",
					"items": map[string]interface{}{
						"type": "string",
						"enum": inventorySearchAllKinds,
					},
				},
				"cluster": map[string]interface{}{
					"type":        "string",
					"description": "Optional target cluster filter.",
				},
				"instance": map[string]interface{}{
					"type":        "string",
					"description": "Optional target instance filter.",
				},
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum number of results to return (default 20, max 50).",
				},
				"active_only": map[string]interface{}{
					"type":        "boolean",
					"description": "When true, exclude inactive machines, systems, and websites.",
				},
				"has_ssh_credential": map[string]interface{}{
					"type":        "boolean",
					"description": "When true, only return machines that have a bound SSH credential.",
				},
				"ssh_reachable": map[string]interface{}{
					"type":        "boolean",
					"description": "When true, only return active machines with a bound SSH credential whose latest ssh_status is not unreachable or non_ssh (skips offline, auth-failed, and Windows/no-SSH hosts).",
				},
				"include_related": map[string]interface{}{
					"type":        "boolean",
					"description": "When true, enrich matched systems and websites with 1-hop related_machines (including ssh_status) and related_databases in a single call.",
				},
				"match_mode": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"and", "or"},
					"description": "Keyword matching mode: 'and' (default, with automatic OR fallback when multi-term AND returns 0) or 'or' (union ranked by term overlap).",
				},
			},
			"additionalProperties": false,
		},
	}
}

func handleInventorySearchMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req inventorySearchRequest
	if len(bytes.TrimSpace(rawArgs)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawArgs))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return "", fmt.Errorf("invalid inventory_search arguments: %v", err)
		}
	}
	// Never allow arbitrary callers via MCP to pull revoked credentials by default.
	req.IncludeRevoked = false
	resp, err := callLocalInventorySearchBroker(ctx, boundSessionID, req)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
