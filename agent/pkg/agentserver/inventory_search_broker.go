package agentserver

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
	EnvInventorySearchSock     = "DOOPS_INVENTORY_SEARCH_SOCK"
)

type GatewayReverseRPCCaller func(ctx context.Context, method string, params any) (json.RawMessage, error)

type ActiveInventorySearchBinding struct {
	BindID      string `json:"-" yaml:"-"`
	SearchToken string `json:"-" yaml:"-"`
	ApplyMode   bool
	CallGateway GatewayReverseRPCCaller `json:"-" yaml:"-"`
}

type localInventorySearchBrokerRequest struct {
	SessionID string `json:"session_id"`
	InventorySearchRequest
}

var InventorySearchBroker = struct {
	sync.Mutex
	socketPath string
	listener   net.Listener
	server     *http.Server
	BySession  map[string]ActiveInventorySearchBinding `json:"-" yaml:"-"`
}{BySession: make(map[string]ActiveInventorySearchBinding)}

func InventorySearchSocketPath() string {
	if custom := strings.TrimSpace(os.Getenv(EnvInventorySearchSock)); custom != "" {
		return custom
	}
	candidate := filepath.Join(WorkspaceRoot(), ".inventory-search.sock")
	if len(candidate) <= 95 {
		return candidate
	}
	sum := sha256.Sum256([]byte(candidate))
	return filepath.Join("/tmp", "doops-inv-"+hex.EncodeToString(sum[:6])+".sock")
}

func ensureInventorySearchBrokerLocked(sockPath string) error {
	if InventorySearchBroker.listener != nil && InventorySearchBroker.socketPath == sockPath {
		return nil
	}
	if InventorySearchBroker.server != nil {
		_ = InventorySearchBroker.server.Close()
		InventorySearchBroker.server = nil
		InventorySearchBroker.listener = nil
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
	mux.HandleFunc("/readonly-exec", HandleLocalReadOnlyExecBrokerHTTP)
	mux.HandleFunc("/skill-exec", handleLocalSkillExecBrokerHTTP)
	mux.HandleFunc("/ssh-exec", HandleLocalSSHExecBrokerHTTP)
	srv := &http.Server{Handler: mux}
	InventorySearchBroker.socketPath = sockPath
	InventorySearchBroker.listener = listener
	InventorySearchBroker.server = srv
	go func() {
		_ = srv.Serve(listener)
	}()
	return nil
}

// bindSessionInventorySearch attaches an ephemeral Gateway-issued search_token
// to an active doops_agent_prompt session on the Agent's 0600 local broker
// socket and returns an idempotent unbind closure.
func BindSessionInventorySearch(sessionID, searchToken string, caller GatewayReverseRPCCaller) func() {
	return BindSessionInventorySearchWithOptions(sessionID, searchToken, false, caller)
}

func BindSessionInventorySearchWithOptions(sessionID, searchToken string, applyMode bool, caller GatewayReverseRPCCaller) func() {
	sessionID = strings.TrimSpace(sessionID)
	searchToken = strings.TrimSpace(searchToken)
	if sessionID == "" || searchToken == "" || caller == nil {
		return func() {}
	}
	bindID := "sbind_" + RandomHex(12)
	sockPath := InventorySearchSocketPath()
	InventorySearchBroker.Lock()
	_ = ensureInventorySearchBrokerLocked(sockPath)
	InventorySearchBroker.BySession[sessionID] = ActiveInventorySearchBinding{
		BindID:      bindID,
		SearchToken: searchToken,
		ApplyMode:   applyMode,
		CallGateway: caller,
	}
	InventorySearchBroker.Unlock()
	return func() {
		InventorySearchBroker.Lock()
		if cur, ok := InventorySearchBroker.BySession[sessionID]; ok && cur.BindID == bindID {
			delete(InventorySearchBroker.BySession, sessionID)
		}
		InventorySearchBroker.Unlock()
		ClearSSHExecSessionFailures(sessionID)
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
	InventorySearchBroker.Lock()
	binding, ok := InventorySearchBroker.BySession[sessionID]
	InventorySearchBroker.Unlock()
	if !ok || binding.SearchToken == "" || binding.CallGateway == nil {
		http.Error(w, "inventory_search_unavailable: no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.CallGateway(ctx, GatewayInventorySearchMethod, GatewayReverseInventorySearchParams{
		SearchToken:            binding.SearchToken,
		InventorySearchRequest: req.InventorySearchRequest,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalInventorySearchBroker(ctx context.Context, boundSessionID string, req InventorySearchRequest) (InventorySearchResponse, error) {
	sockPath := InventorySearchSocketPath()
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
		InventorySearchRequest: req,
	})
	if err != nil {
		return InventorySearchResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://inventory-search.local/search", bytes.NewReader(payload))
	if err != nil {
		return InventorySearchResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return InventorySearchResponse{}, fmt.Errorf("inventory_search_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return InventorySearchResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("inventory_search_failed (HTTP %d)", resp.StatusCode)
		}
		return InventorySearchResponse{}, errors.New(msg)
	}
	var parsed InventorySearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return InventorySearchResponse{}, fmt.Errorf("inventory_search_invalid_response: %v", err)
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
						"enum": InventorySearchAllKinds,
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
	var req InventorySearchRequest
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
