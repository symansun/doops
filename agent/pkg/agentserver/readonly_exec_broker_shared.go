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
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	ReadonlyExecMCPToolName       = "readonly_exec"
	readonlyExecDefaultTimeoutSec = 30
	readonlyExecMaxTimeoutSec     = 120
	readonlyExecMaxOutputBytes    = 256 * 1024
)

type ReadonlyExecRequest struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type LocalReadOnlyExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	ReadonlyExecRequest
}

type readonlyExecResponse struct {
	OK         bool   `json:"ok"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated,omitempty"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr,omitempty"`
}

func readonlyExecMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        ReadonlyExecMCPToolName,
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

func ExecuteReadOnlyShellCommand(ctx context.Context, req ReadonlyExecRequest) (readonlyExecResponse, error) {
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

	redactedStdout := RedactSecretText(stdoutBuf.String())
	redactedStderr := RedactSecretText(stderrBuf.String())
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

func HandleLocalReadOnlyExecBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req LocalReadOnlyExecBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid readonly_exec broker request", http.StatusBadRequest)
		return
	}
	resp, err := ExecuteReadOnlyShellCommand(r.Context(), req.ReadonlyExecRequest)
	if err != nil {
		var blocked *dispatcher.BlockedError
		if errors.As(err, &blocked) {
			http.Error(w, blocked.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, SanitizeSecretText(err.Error()), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func callLocalReadOnlyExecBroker(ctx context.Context, boundSessionID string, req ReadonlyExecRequest) (readonlyExecResponse, error) {
	sockPath := InventorySearchSocketPath()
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
	body, err := json.Marshal(LocalReadOnlyExecBrokerRequest{
		SessionID:           boundSessionID,
		ReadonlyExecRequest: req,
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
	var req ReadonlyExecRequest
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
