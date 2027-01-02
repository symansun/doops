package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	SshExecMCPToolName       = "ssh_exec"
	GatewaySSHExecMethod     = "gateway/ssh/exec"
	SshExecDefaultTimeoutSec = 60
	SshExecMaxTimeoutSec     = 300
)

type SshExecRequest struct {
	Machine        string   `json:"machine"`
	Command        string   `json:"command,omitempty"`
	Argv           []string `json:"argv,omitempty"`
	Sudo           bool     `json:"sudo,omitempty"`
	SudoUser       string   `json:"sudo_user,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	ForceRetry     bool     `json:"force_retry,omitempty"`
}

type SshExecFailureEntry struct {
	Machine   string
	Name      string
	Address   string
	Error     string
	ExpiresAt time.Time
}

const sshExecFailureCacheTTL = 15 * time.Minute

var sshExecSessionFailures = struct {
	sync.Mutex
	byKey map[string]SshExecFailureEntry
}{byKey: make(map[string]SshExecFailureEntry)}

func sshExecFailureCacheKey(sessionID, machine string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.ToLower(strings.TrimSpace(machine))
}

func isSSHExecCacheableFailure(errMsg string) bool {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	for _, code := range []string{
		"ssh_connection_reset",
		"ssh_connection_refused",
		"ssh_no_route",
		"ssh_timeout",
		"ssh_auth_failed",
		"machine_login_not_found",
		"machine_not_found",
		"target_offline",
		"machine_address_missing",
	} {
		if strings.Contains(lower, code) {
			return true
		}
	}
	return false
}

func LookupSSHExecSessionFailure(sessionID, machine string) (SshExecFailureEntry, bool) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(machine) == "" {
		return SshExecFailureEntry{}, false
	}
	key := sshExecFailureCacheKey(sessionID, machine)
	now := time.Now().UTC()
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	entry, ok := sshExecSessionFailures.byKey[key]
	if !ok {
		return SshExecFailureEntry{}, false
	}
	if now.After(entry.ExpiresAt) {
		delete(sshExecSessionFailures.byKey, key)
		return SshExecFailureEntry{}, false
	}
	return entry, true
}

func RecordSSHExecSessionFailure(sessionID string, selectors []string, entry SshExecFailureEntry) {
	if strings.TrimSpace(sessionID) == "" || !isSSHExecCacheableFailure(entry.Error) {
		return
	}
	now := time.Now().UTC()
	entry.ExpiresAt = now.Add(sshExecFailureCacheTTL)
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	if len(sshExecSessionFailures.byKey) > 256 {
		for k, v := range sshExecSessionFailures.byKey {
			if now.After(v.ExpiresAt) {
				delete(sshExecSessionFailures.byKey, k)
			}
		}
	}
	for _, sel := range selectors {
		if strings.TrimSpace(sel) != "" {
			sshExecSessionFailures.byKey[sshExecFailureCacheKey(sessionID, sel)] = entry
		}
	}
}

func ClearSSHExecSessionFailures(sessionID string) {
	prefix := strings.TrimSpace(sessionID) + "\x00"
	if prefix == "\x00" {
		return
	}
	sshExecSessionFailures.Lock()
	defer sshExecSessionFailures.Unlock()
	for k := range sshExecSessionFailures.byKey {
		if strings.HasPrefix(k, prefix) {
			delete(sshExecSessionFailures.byKey, k)
		}
	}
}

type LocalSSHExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	SshExecRequest
}

type GatewayReverseSSHExecParams struct {
	SearchToken string `json:"search_token"`
	SshExecRequest
}

type SshExecResponse struct {
	OK            bool   `json:"ok"`
	Machine       string `json:"machine"`
	Name          string `json:"name,omitempty"`
	Address       string `json:"address"`
	Cluster       string `json:"cluster"`
	Instance      string `json:"instance"`
	DurationMs    int64  `json:"duration_ms"`
	Output        string `json:"output"`
	Truncated     bool   `json:"truncated,omitempty"`
	CachedFailure bool   `json:"cached_failure,omitempty"`
	Error         string `json:"error,omitempty"`
}

func sshExecMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        SshExecMCPToolName,
		"description": "Execute a Gateway-authorized, audited command on a managed remote machine over SSH using its bound inventory credential. Resolves the machine by asset_id, IP address, or exact name within the logged-in user's authorized scope. Never returns passwords, private keys, or secret payloads. Combine multiple read-only probes into ONE shell script per host instead of sending many sequential commands. Never retry a host that already failed with ssh_connection_reset/refused/no_route/machine_login_not_found (repeated calls short-circuit immediately). Reading local password files (.kbpass, .pgpass, .my.cnf, id_rsa, /etc/shadow) is blocked; use managed DoOps credentials instead.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"machine": map[string]interface{}{
					"type":        "string",
					"description": "Target machine asset_id, IP/address, or exact registered machine name.",
				},
				"command": map[string]interface{}{
					"type":        "string",
					"description": "Remote shell command string (executed via sh -c). Batch related read-only checks into one script. Provide either command or argv.",
				},
				"argv": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "Optional explicit argv array executed directly without shell re-parsing. Takes precedence over command.",
				},
				"sudo": map[string]interface{}{
					"type":        "boolean",
					"description": "Whether to run the command with managed sudo when supported by the target.",
				},
				"sudo_user": map[string]interface{}{
					"type":        "string",
					"description": "Optional target user for sudo (requires sudo=true).",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"description": "Optional command timeout in seconds (default 60, max 300).",
				},
				"force_retry": map[string]interface{}{
					"type":        "boolean",
					"description": "Optional override to bypass the per-session unreachable-host short-circuit cache.",
				},
			},
			"required": []string{"machine"},
		},
	}
}

func NormalizeSSHExecRequest(req SshExecRequest) (SshExecRequest, []string, error) {
	req.Machine = strings.TrimSpace(req.Machine)
	if req.Machine == "" {
		return req, nil, errors.New("ssh_exec requires machine (asset_id, address, or exact name)")
	}
	var cmd []string
	if len(req.Argv) > 0 {
		cmd = make([]string, len(req.Argv))
		copy(cmd, req.Argv)
		if strings.TrimSpace(cmd[0]) == "" {
			return req, nil, errors.New("ssh_exec argv[0] must not be empty")
		}
	} else if strings.TrimSpace(req.Command) != "" {
		cmd = []string{"sh", "-c", req.Command}
	} else {
		return req, nil, errors.New("ssh_exec requires either command or argv")
	}
	req.SudoUser = strings.TrimSpace(req.SudoUser)
	if req.SudoUser != "" {
		if !req.Sudo {
			return req, nil, errors.New("ssh_exec sudo_user requires sudo=true")
		}
		if !ValidSudoUsername(req.SudoUser) {
			return req, nil, errors.New("ssh_exec invalid sudo_user")
		}
	}
	if req.TimeoutSeconds <= 0 {
		req.TimeoutSeconds = SshExecDefaultTimeoutSec
	}
	if req.TimeoutSeconds > SshExecMaxTimeoutSec {
		req.TimeoutSeconds = SshExecMaxTimeoutSec
	}
	if blockedFile, blocked := InspectShellCredentialFileRead(req.Command, req.Argv); blocked {
		return req, nil, fmt.Errorf("ssh_credential_file_read_blocked: reading local credential file %q via ssh_exec is prohibited; use managed DoOps credentials instead", blockedFile)
	}
	return req, cmd, nil
}

func HandleLocalSSHExecBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req LocalSSHExecBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid ssh_exec broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	InventorySearchBroker.Lock()
	binding, ok := InventorySearchBroker.BySession[sessionID]
	InventorySearchBroker.Unlock()
	if !ok || binding.SearchToken == "" || binding.CallGateway == nil {
		http.Error(w, "ssh_exec_unauthorized: no active authorized session", http.StatusUnauthorized)
		return
	}
	norm, _, err := NormalizeSSHExecRequest(req.SshExecRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !binding.ApplyMode {
		if norm.Sudo {
			http.Error(w, "ssh_exec_apply_required: sudo requires an --apply session", http.StatusForbidden)
			return
		}
		var roErr error
		if len(norm.Argv) > 0 {
			roErr = dispatcher.CheckReadOnlyArgv(norm.Argv)
		} else {
			roErr = dispatcher.CheckReadOnlyShell(norm.Command)
		}
		if roErr != nil {
			http.Error(w, roErr.Error(), http.StatusForbidden)
			return
		}
	}
	if !norm.ForceRetry {
		if cached, hit := LookupSSHExecSessionFailure(sessionID, norm.Machine); hit {
			resp := SshExecResponse{
				OK:            false,
				Machine:       cached.Machine,
				Name:          cached.Name,
				Address:       cached.Address,
				CachedFailure: true,
				Error:         cached.Error + " (cached_in_session: host already unreachable in this session; do not retry — pick an active machine with ssh_status=ok via inventory_search)",
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(norm.TimeoutSeconds+20)*time.Second)
	defer cancel()
	raw, err := binding.CallGateway(ctx, GatewaySSHExecMethod, GatewayReverseSSHExecParams{
		SearchToken:    binding.SearchToken,
		SshExecRequest: norm,
	})
	if err != nil {
		errText := SanitizeSecretText(err.Error())
		if isSSHExecCacheableFailure(errText) {
			RecordSSHExecSessionFailure(sessionID, []string{norm.Machine}, SshExecFailureEntry{
				Machine: norm.Machine,
				Error:   errText,
			})
		}
		http.Error(w, errText, http.StatusBadGateway)
		return
	}
	var parsed SshExecResponse
	if json.Unmarshal(raw, &parsed) == nil && !parsed.OK && isSSHExecCacheableFailure(parsed.Error) {
		RecordSSHExecSessionFailure(sessionID, []string{norm.Machine, parsed.Machine, parsed.Address}, SshExecFailureEntry{
			Machine: parsed.Machine,
			Name:    parsed.Name,
			Address: parsed.Address,
			Error:   parsed.Error,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalSSHExecBroker(ctx context.Context, boundSessionID string, req SshExecRequest) (json.RawMessage, error) {
	sockPath := InventorySearchSocketPath()
	client := &http.Client{
		Timeout: time.Duration(req.TimeoutSeconds+25) * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(LocalSSHExecBrokerRequest{
		SessionID:      boundSessionID,
		SshExecRequest: req,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ssh-exec.local/ssh-exec", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("ssh_exec_unavailable: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("ssh_exec_failed (HTTP %d)", resp.StatusCode)
		}
		return nil, errors.New(SanitizeSecretText(msg))
	}
	return json.RawMessage(body), nil
}

func HandleSSHExecMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req SshExecRequest
	if err := json.Unmarshal(rawArgs, &req); err != nil {
		return "", fmt.Errorf("invalid ssh_exec params: %w", err)
	}
	norm, _, err := NormalizeSSHExecRequest(req)
	if err != nil {
		return "", err
	}
	raw, err := callLocalSSHExecBroker(ctx, boundSessionID, norm)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
