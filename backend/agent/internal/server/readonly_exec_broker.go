package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/user/doops/agent/internal/dispatcher"
	"github.com/user/doops/agent/pkg/protocol"
)

const (
	readonlyExecMCPToolName        = "readonly_exec"
	readonlyExecDefaultTimeoutSec  = 30
	readonlyExecMaxTimeoutSec      = 120
	readonlyExecMaxOutputBytes     = 256 * 1024
	readonlyAskGuardProtocol       = "readonlyAskGuard"
	readonlyAskGuardSchema         = "doops.sh/readonly-ask-guard/v1"
	envRequireReadOnlyAskGuard     = "DOOPS_REQUIRE_READONLY_ASK_GUARD"
)

type readonlyExecRequest struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type localReadOnlyExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	readonlyExecRequest
}

type readonlyExecResponse struct {
	OK         bool   `json:"ok"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated,omitempty"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr,omitempty"`
}

func readonlyAskGuardCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":    readonlyAskGuardSchema,
		"readonlyAskGuard": true,
		"tool":             coreMCPRuntimeToolName(mcpDomainDoops, readonlyExecMCPToolName),
	}
}

func readonlyAskGuardCapabilityCompatible(value interface{}) bool {
	return protocol.CapabilityMatches(value, readonlyAskGuardCapability())
}

func requireReadOnlyAskGuard() bool {
	return strings.TrimSpace(os.Getenv(envRequireReadOnlyAskGuard)) == "1"
}

var readonlyAskGuardRegistry = struct {
	sync.RWMutex
	supported map[string]bool
}{supported: make(map[string]bool)}

func readonlyAskGuardAgentKey(agent *GatewayAgent) string {
	if agent == nil {
		return ""
	}
	return agent.Key + "\x00" + agent.BootID + "\x00" + fmt.Sprintf("%d", agent.Generation)
}

func setAgentReadOnlyAskGuard(agent *GatewayAgent, supported bool) {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return
	}
	readonlyAskGuardRegistry.Lock()
	readonlyAskGuardRegistry.supported[key] = supported
	readonlyAskGuardRegistry.Unlock()
}

func agentSupportsReadOnlyAskGuard(agent *GatewayAgent) bool {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return false
	}
	readonlyAskGuardRegistry.RLock()
	supported := readonlyAskGuardRegistry.supported[key]
	readonlyAskGuardRegistry.RUnlock()
	return supported
}

func probeAgentReadOnlyAskGuard(ctx context.Context, hub *GatewayHub, agent *GatewayAgent) bool {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return false
	}
	readonlyAskGuardRegistry.RLock()
	supported, known := readonlyAskGuardRegistry.supported[key]
	readonlyAskGuardRegistry.RUnlock()
	if known {
		return supported
	}
	if hub == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rawOut, err := hub.RunInternalToolCall(probeCtx, agent.Cluster, agent.Instance, skillsInspectTool, map[string]any{
		"session_id": "ro-guard-probe-" + randomHex(4),
	})
	if err != nil {
		return false
	}
	var parsed struct {
		ReadOnlyAskGuard bool `json:"readonly_ask_guard,omitempty"`
	}
	supported = json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed) == nil && parsed.ReadOnlyAskGuard
	setAgentReadOnlyAskGuard(agent, supported)
	return supported
}

func enrichClientCapabilitiesWithReadOnlyAskGuard(agent *GatewayAgent, caps map[string]interface{}) map[string]interface{} {
	if caps == nil || !agentSupportsReadOnlyAskGuard(agent) {
		return caps
	}
	protocols, _ := caps["protocols"].(map[string]interface{})
	if protocols == nil {
		protocols = map[string]interface{}{}
		caps["protocols"] = protocols
	}
	protocols[readonlyAskGuardProtocol] = readonlyAskGuardCapability()
	return caps
}

func readonlyExecMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        readonlyExecMCPToolName,
		"description": "Execute a read-only diagnostic shell command on the local target host/container during non-apply ask sessions. Enforces strict POSIX shell AST read-only validation (blocks file writes, privilege escalation, K8s/Helm/Docker/systemd mutations, credential file reads, and arbitrary script interpreters) and automatically redacts secret patterns from output.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"command": map[string]interface{}{
					"type":        "string",
					"description": "Read-only diagnostic command (e.g. kubectl get pods -A, ps aux, df -h, ss -tulpn, journalctl -n 100).",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"minimum":     5,
					"maximum":     readonlyExecMaxTimeoutSec,
					"description": "Execution timeout in seconds (default 30, max 120).",
				},
			},
			"required":             []string{"command"},
			"additionalProperties": false,
		},
	}
}

func executeReadOnlyShellCommand(ctx context.Context, req readonlyExecRequest) (readonlyExecResponse, error) {
	cmdStr := strings.TrimSpace(req.Command)
	if cmdStr == "" {
		return readonlyExecResponse{}, errors.New("readonly_exec requires a non-empty command")
	}
	if err := dispatcher.CheckReadOnlyShell(cmdStr); err != nil {
		return readonlyExecResponse{}, err
	}
	if err := dispatcher.Check(cmdStr); err != nil {
		return readonlyExecResponse{}, err
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = readonlyExecDefaultTimeoutSec
	}
	if timeoutSec < 5 {
		timeoutSec = 5
	}
	if timeoutSec > readonlyExecMaxTimeoutSec {
		timeoutSec = readonlyExecMaxTimeoutSec
	}
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(execCtx, "bash", "-c", cmdStr)
	cmd.Env = agentSanitizedChildEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutBuf := &boundedOutputBuffer{limit: readonlyExecMaxOutputBytes}
	stderrBuf := &boundedOutputBuffer{limit: readonlyExecMaxOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return readonlyExecResponse{}, fmt.Errorf("readonly_exec_start_failed: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-execCtx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-waitCh
	}
	durationMs := time.Since(started).Milliseconds()
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	redactedStdout := redactSecretText(stdoutBuf.String())
	redactedStderr := redactSecretText(stderrBuf.String())
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		if redactedStderr != "" {
			redactedStderr += "\n"
		}
		redactedStderr += fmt.Sprintf("readonly_exec_timeout: exceeded %ds", timeoutSec)
		if exitCode == 0 {
			exitCode = 124
		}
	}
	return readonlyExecResponse{
		OK:         exitCode == 0 && execCtx.Err() == nil,
		ExitCode:   exitCode,
		DurationMs: durationMs,
		Truncated:  stdoutBuf.Truncated() || stderrBuf.Truncated(),
		Stdout:     redactedStdout,
		Stderr:     redactedStderr,
	}, nil
}

func handleLocalReadOnlyExecBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localReadOnlyExecBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid readonly_exec broker request", http.StatusBadRequest)
		return
	}
	resp, err := executeReadOnlyShellCommand(r.Context(), req.readonlyExecRequest)
	if err != nil {
		var blocked *dispatcher.BlockedError
		if errors.As(err, &blocked) {
			http.Error(w, blocked.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, sanitizeSecretText(err.Error()), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func callLocalReadOnlyExecBroker(ctx context.Context, boundSessionID string, req readonlyExecRequest) (readonlyExecResponse, error) {
	sockPath := inventorySearchSocketPath()
	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = readonlyExecDefaultTimeoutSec
	}
	client := &http.Client{
		Timeout: time.Duration(timeoutSec+10) * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	body, err := json.Marshal(localReadOnlyExecBrokerRequest{
		SessionID:           boundSessionID,
		readonlyExecRequest: req,
	})
	if err != nil {
		return readonlyExecResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://doops.local/readonly-exec", bytes.NewReader(body))
	if err != nil {
		return readonlyExecResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return readonlyExecResponse{}, fmt.Errorf("readonly_exec_unavailable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return readonlyExecResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return readonlyExecResponse{}, errors.New(strings.TrimSpace(string(raw)))
	}
	var out readonlyExecResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return readonlyExecResponse{}, err
	}
	return out, nil
}

func handleReadOnlyExecMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req readonlyExecRequest
	if len(bytes.TrimSpace(rawArgs)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawArgs))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return "", errors.New("invalid readonly_exec arguments")
		}
	}
	if err := dispatcher.CheckReadOnlyShell(req.Command); err != nil {
		return "", err
	}
	resp, err := callLocalReadOnlyExecBroker(ctx, boundSessionID, req)
	if err != nil {
		return "", err
	}
	encoded, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
