package agentserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	McpSyncTool    = "doops_mcp_sync"
	McpInspectTool = "doops_mcp_inspect"
)

var (
	McpSlugPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
	mcpEnvKeyPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	mcpHeaderKeyCheck = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

type McpToolMeta struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

type AgentMCPServerEntry struct {
	Name            string            `json:"name"`
	Transport       string            `json:"transport"` // stdio | http | sse
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	URL             string            `json:"url,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	AutoStart       bool              `json:"auto_start"`
	ToolTimeoutSecs int               `json:"tool_timeout_secs,omitempty"`
	TargetModes     []string          `json:"target_modes,omitempty"`
	ReadTools       []string          `json:"read_tools,omitempty"`
	ApplyTools      []string          `json:"apply_tools,omitempty"`
	ProbedTools     []string          `json:"probed_tools,omitempty"`
}

type mcpSyncParams struct {
	SessionID string                `json:"session_id"`
	Servers   []AgentMCPServerEntry `json:"servers"`
	Probe     bool                  `json:"probe,omitempty"`
}

type mcpInspectParams struct {
	SessionID  string               `json:"session_id"`
	ServerName string               `json:"server_name,omitempty"`
	Probe      bool                 `json:"probe,omitempty"`
	AdHoc      *AgentMCPServerEntry `json:"ad_hoc,omitempty"`
}

type mcpServerInfo struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

type McpInspectServerResult struct {
	Name            string            `json:"name"`
	Builtin         bool              `json:"builtin"`
	Transport       string            `json:"transport"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	URL             string            `json:"url,omitempty"`
	AutoStart       bool              `json:"auto_start"`
	ToolTimeoutSecs int               `json:"tool_timeout_secs,omitempty"`
	TargetModes     []string          `json:"target_modes,omitempty"`
	ReadTools       []string          `json:"read_tools,omitempty"`
	ApplyTools      []string          `json:"apply_tools,omitempty"`
	Status          string            `json:"status"` // ok | error | configured
	Error           string            `json:"error,omitempty"`
	LatencyMs       int64             `json:"latency_ms,omitempty"`
	ServerInfo      *mcpServerInfo    `json:"server_info,omitempty"`
	Tools           []McpToolMeta     `json:"tools"`
	EnvKeys         []string          `json:"env_keys,omitempty"`
	HeaderKeys      []string          `json:"header_keys,omitempty"`
	Headers         map[string]string `json:"-"`
}

func doagentCustomMCPPath() string {
	return filepath.Join(filepath.Dir(doagentSettingsPath()), "doops-mcp-servers.json")
}

func readCustomMCPServers() []AgentMCPServerEntry {
	data, err := os.ReadFile(doagentCustomMCPPath())
	if err != nil {
		return nil
	}
	var entries []AgentMCPServerEntry
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	out := make([]AgentMCPServerEntry, 0, len(entries))
	seen := map[string]bool{"doops": true}
	for _, e := range entries {
		name := strings.ToLower(strings.TrimSpace(e.Name))
		if !McpSlugPattern.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		e.Name = name
		out = append(out, e)
	}
	return out
}

func WriteCustomMCPServers(entries []AgentMCPServerEntry) error {
	clean := make([]AgentMCPServerEntry, 0, len(entries))
	seen := map[string]bool{"doops": true}
	for _, e := range entries {
		name := strings.ToLower(strings.TrimSpace(e.Name))
		if !McpSlugPattern.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		e.Name = name
		if e.ToolTimeoutSecs <= 0 {
			e.ToolTimeoutSecs = 120
		}
		clean = append(clean, e)
	}
	encoded, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic0600(doagentCustomMCPPath(), append(encoded, '\n'))
}

func expandPluginMCPArgsForAgent(serverSlug string, args []string) []string {
	if len(args) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(args))
	skillDir := ""
	if McpSlugPattern.MatchString(serverSlug) {
		skillDir = filepath.Join(agentSkillsRoot(), serverSlug)
	}
	for _, a := range args {
		if skillDir != "" && strings.HasPrefix(a, "${SKILL_DIR}/") {
			rel := strings.TrimPrefix(a, "${SKILL_DIR}/")
			if norm, err := ValidateSkillRelPath(rel); err == nil {
				out = append(out, filepath.Join(skillDir, filepath.FromSlash(norm)))
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func McpEntryToDoagentSetting(e AgentMCPServerEntry) map[string]any {
	timeout := e.ToolTimeoutSecs
	if timeout <= 0 {
		timeout = 120
	}
	env := make(map[string]string, len(e.Env)+2)
	for k, v := range e.Env {
		env[k] = v
	}
	entry := map[string]any{
		"name":              e.Name,
		"capabilities":      []string{"tools"},
		"auto_start":        e.AutoStart,
		"tool_timeout_secs": timeout,
		"required":          false,
		"status":            "Unknown",
	}
	if e.Transport == "http" || e.Transport == "sse" {
		entry["transport"] = e.Transport
		entry["url"] = e.URL
		if len(e.Headers) > 0 {
			entry["headers"] = e.Headers
		}
	} else {
		// Provide non-secret local broker socket & workspace root base so
		// plugin stdio MCP servers can delegate per-call credential leases
		// through the audited local /skill-exec UDS broker without holding
		// any credential payloads or static env files.
		if _, ok := env["DOOPS_BROKER_SOCKET"]; !ok {
			env["DOOPS_BROKER_SOCKET"] = InventorySearchSocketPath()
		}
		if _, ok := env["DOOPS_WORKSPACE_ROOT_BASE"]; !ok {
			env["DOOPS_WORKSPACE_ROOT_BASE"] = WorkspaceRoot()
		}
		entry["command"] = e.Command
		entry["args"] = expandPluginMCPArgsForAgent(e.Name, e.Args)
		entry["env"] = env
		entry["cwd"] = nil
	}
	return entry
}

func EffectiveDoagentMCPServers() []map[string]any {
	out := make([]map[string]any, 0, len(doagentRuntimeMCPServers)+5)
	out = append(out, doagentRuntimeMCPServers...)
	if k8sSrv, ok := k8sExternalMCPServerSetting(); ok {
		out = append(out, k8sSrv)
	}
	for _, custom := range readCustomMCPServers() {
		out = append(out, McpEntryToDoagentSetting(custom))
	}
	return out
}

func customSyncedMCPAllowedTools() []string {
	return customSyncedMCPToolsForServer("", true, "")
}

func customSyncedMCPReadTools(targetMode string) []string {
	return customSyncedMCPToolsForServer("", false, targetMode)
}

// customSyncedMCPToolsForServer returns mcp_<server>_<tool> names for either
// all synced custom MCP servers (serverName == "") or one specific plugin MCP
// server (exact match on serverName), preventing cross-plugin tool bleed in
// apply mode.
func customSyncedMCPToolsForServer(serverName string, apply bool, targetMode string) []string {
	custom := readCustomMCPServers()
	if len(custom) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, srv := range custom {
		if serverName != "" && srv.Name != serverName {
			continue
		}
		if !mcpServerSupportsTargetMode(srv.TargetModes, targetMode) {
			continue
		}
		allowed := srv.ReadTools
		if apply {
			allowed = append(append([]string(nil), allowed...), srv.ApplyTools...)
		}
		probed := make(map[string]bool, len(srv.ProbedTools))
		for _, tool := range srv.ProbedTools {
			probed[tool] = true
		}
		for _, tool := range allowed {
			tool = strings.TrimSpace(tool)
			if tool == "" || !probed[tool] {
				continue
			}
			full := "mcp_" + srv.Name + "_" + tool
			if !seen[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	sort.Strings(out)
	return out
}

func mcpServerSupportsTargetMode(declared []string, targetMode string) bool {
	if len(declared) == 0 || strings.TrimSpace(targetMode) == "" {
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(targetMode))
	for _, allowed := range declared {
		if strings.ToLower(strings.TrimSpace(allowed)) == mode {
			return true
		}
	}
	return false
}

func EffectiveDoagentPermissions() map[string]any {
	allow := []string{"mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_kb_read"}
	allow = append(allow, k8sExternalMCPRuntimeToolNames()...)
	allow = append(allow, customSyncedMCPAllowedTools()...)
	return map[string]any{
		"default_mode": "restricted",
		"presets": map[string]any{
			"always_allow": allow,
			"always_deny":  []string{},
		},
		"timeout_seconds": 30,
	}
}

func normalizeMCPToolList(field string, list []string) ([]string, error) {
	if len(list) > 32 {
		return nil, fmt.Errorf("%s contains too many tools", field)
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		name := strings.TrimSpace(raw)
		if !PluginMCPToolNamePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid %s tool name", field)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func ValidateMCPServerEntry(e *AgentMCPServerEntry) error {
	e.Name = strings.ToLower(strings.TrimSpace(e.Name))
	if !McpSlugPattern.MatchString(e.Name) {
		return errors.New("invalid mcp server name")
	}
	e.Transport = strings.ToLower(strings.TrimSpace(e.Transport))
	if e.Transport == "" {
		e.Transport = "stdio"
	}
	switch e.Transport {
	case "stdio":
		e.Command = strings.TrimSpace(e.Command)
		if e.Command == "" || len(e.Command) > 512 || strings.ContainsAny(e.Command, "\r\n\x00") {
			return errors.New("stdio mcp server requires a valid command")
		}
		if len(e.Args) > 64 {
			return errors.New("too many mcp server args")
		}
		for _, a := range e.Args {
			if len(a) > 1024 || strings.ContainsRune(a, '\x00') {
				return errors.New("invalid mcp server arg")
			}
		}
	case "http", "sse":
		e.URL = strings.TrimSpace(e.URL)
		if len(e.URL) > 1024 || strings.ContainsAny(e.URL, " \r\n\t\x00") {
			return errors.New("http/sse mcp server requires a valid http(s) url")
		}
		parsedURL, err := url.Parse(e.URL)
		if err != nil || parsedURL == nil ||
			(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") ||
			parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.Fragment != "" {
			return errors.New("http/sse mcp server requires a valid http(s) url without userinfo or fragment")
		}
	default:
		return errors.New("unsupported mcp transport (use stdio, http, or sse)")
	}
	if len(e.Env) > 32 {
		return errors.New("too many env vars")
	}
	for k, v := range e.Env {
		if !mcpEnvKeyPattern.MatchString(k) || len(v) > 2048 || strings.ContainsRune(v, '\x00') {
			return fmt.Errorf("invalid env key/value: %s", k)
		}
	}
	if len(e.Headers) > 24 {
		return errors.New("too many http headers")
	}
	for k, v := range e.Headers {
		if !mcpHeaderKeyCheck.MatchString(k) || len(v) > 2048 || strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("invalid header: %s", k)
		}
	}
	if e.ToolTimeoutSecs <= 0 {
		e.ToolTimeoutSecs = 120
	}
	if e.ToolTimeoutSecs > 1800 {
		e.ToolTimeoutSecs = 1800
	}
	var err error
	if e.ReadTools, err = normalizeMCPToolList("read_tools", e.ReadTools); err != nil {
		return err
	}
	if e.ApplyTools, err = normalizeMCPToolList("apply_tools", e.ApplyTools); err != nil {
		return err
	}
	if e.TargetModes, err = normalizeTargetModes(e.TargetModes); err != nil {
		return err
	}
	return nil
}

func normalizeTargetModes(modes []string) ([]string, error) {
	if len(modes) > 3 {
		return nil, errors.New("too many target modes")
	}
	seen := make(map[string]bool, len(modes))
	out := make([]string, 0, len(modes))
	for _, raw := range modes {
		mode := strings.ToLower(strings.TrimSpace(raw))
		if !ValidAgentResourceMode(mode) {
			return nil, fmt.Errorf("invalid target mode: %s", mode)
		}
		if !seen[mode] {
			seen[mode] = true
			out = append(out, mode)
		}
	}
	return out, nil
}

// probeMCPServer performs a real MCP JSON-RPC 2.0 initialize + tools/list handshake
// over stdio or HTTP/SSE and returns real serverInfo, tool definitions, and latency.
func ProbeMCPServer(ctx context.Context, entry AgentMCPServerEntry) McpInspectServerResult {
	started := time.Now()
	res := McpInspectServerResult{
		Name:            entry.Name,
		Builtin:         entry.Name == "doops",
		Transport:       entry.Transport,
		Command:         entry.Command,
		Args:            entry.Args,
		URL:             entry.URL,
		AutoStart:       entry.AutoStart,
		ToolTimeoutSecs: entry.ToolTimeoutSecs,
		TargetModes:     append([]string(nil), entry.TargetModes...),
		ReadTools:       append([]string(nil), entry.ReadTools...),
		ApplyTools:      append([]string(nil), entry.ApplyTools...),
		Tools:           []McpToolMeta{},
		EnvKeys:         sortedMapKeys(entry.Env),
		HeaderKeys:      sortedMapKeys(entry.Headers),
	}
	if res.Transport == "" {
		res.Transport = "stdio"
	}
	probeCtx, cancel := context.WithTimeout(ctx, Timeouts.MCPProbeTimeout)
	defer cancel()

	var (
		info  *mcpServerInfo
		tools []McpToolMeta
		err   error
	)
	if res.Transport == "http" || res.Transport == "sse" {
		info, tools, err = ProbeHTTPMCP(probeCtx, entry)
	} else {
		info, tools, err = probeStdioMCP(probeCtx, entry)
	}
	res.LatencyMs = time.Since(started).Milliseconds()
	if err != nil {
		res.Status = "error"
		res.Error = TrimTail(SanitizeSecretText(err.Error()), 300)
		return res
	}
	res.Status = "ok"
	res.ServerInfo = info
	if tools != nil {
		res.Tools = tools
	}
	return res
}

type mcpRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func parseMCPInitializeResult(raw json.RawMessage) *mcpServerInfo {
	var parsed struct {
		ServerInfo *mcpServerInfo `json:"serverInfo"`
	}
	if json.Unmarshal(raw, &parsed) == nil && parsed.ServerInfo != nil {
		return parsed.ServerInfo
	}
	return nil
}

func parseMCPToolsListResult(raw json.RawMessage) ([]McpToolMeta, error) {
	var parsed struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make([]McpToolMeta, 0, len(parsed.Tools))
	for _, t := range parsed.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		out = append(out, McpToolMeta{
			Name:        t.Name,
			Description: TrimTail(strings.TrimSpace(t.Description), 300),
			InputSchema: t.InputSchema,
		})
	}
	return out, nil
}

func probeStdioMCP(ctx context.Context, entry AgentMCPServerEntry) (*mcpServerInfo, []McpToolMeta, error) {
	cmd := exec.CommandContext(ctx, entry.Command, expandPluginMCPArgsForAgent(entry.Name, entry.Args)...)
	extra := make([]string, 0, len(entry.Env))
	for k, v := range entry.Env {
		extra = append(extra, k+"="+v)
	}
	cmd.Env = agentSanitizedChildEnv(extra...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"doops-agent","version":"1.0"}}}` + "\n"
	if _, err := io.WriteString(stdin, initReq); err != nil {
		return nil, nil, err
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	readByID := func(wantID string) (mcpRPCMessage, error) {
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var msg mcpRPCMessage
			if json.Unmarshal([]byte(line), &msg) != nil {
				continue
			}
			if strings.TrimSpace(string(msg.ID)) == wantID {
				if msg.Error != nil {
					return msg, fmt.Errorf("mcp rpc error %d: %s", msg.Error.Code, msg.Error.Message)
				}
				return msg, nil
			}
		}
		if err := scanner.Err(); err != nil {
			return mcpRPCMessage{}, err
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return mcpRPCMessage{}, fmt.Errorf("mcp stdio closed before response %s: %s", wantID, TrimTail(errMsg, 200))
		}
		return mcpRPCMessage{}, fmt.Errorf("mcp stdio closed before response %s", wantID)
	}

	initResp, err := readByID("1")
	if err != nil {
		return nil, nil, err
	}
	info := parseMCPInitializeResult(initResp.Result)

	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`+"\n"); err != nil {
		return info, nil, err
	}
	toolsResp, err := readByID("2")
	if err != nil {
		return info, nil, err
	}
	tools, err := parseMCPToolsListResult(toolsResp.Result)
	return info, tools, err
}

func ProbeHTTPMCP(ctx context.Context, entry AgentMCPServerEntry) (*mcpServerInfo, []McpToolMeta, error) {
	// Never follow HTTP redirects when probing MCP servers: redirects can pivot
	// to internal metadata addresses or forward custom secret headers cross-origin.
	client := &http.Client{
		Timeout: Timeouts.MCPProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	sessionHeader := ""

	postRPC := func(payload string, expectResponse bool) (mcpRPCMessage, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, entry.URL, strings.NewReader(payload))
		if err != nil {
			return mcpRPCMessage{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionHeader != "" {
			req.Header.Set("Mcp-Session-Id", sessionHeader)
		}
		for k, v := range entry.Headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return mcpRPCMessage{}, err
		}
		defer resp.Body.Close()
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionHeader = sid
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return mcpRPCMessage{}, fmt.Errorf("http %d: %s", resp.StatusCode, TrimTail(strings.TrimSpace(string(bodyBytes)), 200))
		}
		if !expectResponse {
			return mcpRPCMessage{}, nil
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		var candidate []byte
		if strings.Contains(ct, "text/event-stream") {
			for _, line := range strings.Split(string(bodyBytes), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "data:") {
					d := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
					if strings.HasPrefix(d, "{") {
						candidate = []byte(d)
						break
					}
				}
			}
		} else {
			candidate = bytes.TrimSpace(bodyBytes)
		}
		if len(candidate) == 0 {
			return mcpRPCMessage{}, errors.New("empty mcp http response")
		}
		var msg mcpRPCMessage
		if err := json.Unmarshal(candidate, &msg); err != nil {
			return mcpRPCMessage{}, fmt.Errorf("invalid mcp json response: %w", err)
		}
		if msg.Error != nil {
			return msg, fmt.Errorf("mcp rpc error %d: %s", msg.Error.Code, msg.Error.Message)
		}
		return msg, nil
	}

	initResp, err := postRPC(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"doops-agent","version":"1.0"}}}`, true)
	if err != nil {
		return nil, nil, err
	}
	info := parseMCPInitializeResult(initResp.Result)
	_, _ = postRPC(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, false)
	toolsResp, err := postRPC(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`, true)
	if err != nil {
		return info, nil, err
	}
	tools, err := parseMCPToolsListResult(toolsResp.Result)
	return info, tools, err
}

func sortedMapKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func readActiveSettingsMCPServers() []AgentMCPServerEntry {
	out := make([]AgentMCPServerEntry, 0, 4)
	seen := map[string]bool{}
	declared := make(map[string]AgentMCPServerEntry)
	for _, entry := range readCustomMCPServers() {
		declared[entry.Name] = entry
	}
	if data, err := os.ReadFile(doagentSettingsPath()); err == nil {
		var settings struct {
			MCPServers []struct {
				Name            string            `json:"name"`
				Transport       string            `json:"transport"`
				Command         string            `json:"command"`
				Args            []string          `json:"args"`
				URL             string            `json:"url"`
				Env             map[string]string `json:"env"`
				Headers         map[string]string `json:"headers"`
				AutoStart       bool              `json:"auto_start"`
				ToolTimeoutSecs int               `json:"tool_timeout_secs"`
			} `json:"mcp_servers"`
		}
		if json.Unmarshal(data, &settings) == nil {
			for _, s := range settings.MCPServers {
				name := strings.ToLower(strings.TrimSpace(s.Name))
				if name == "" || seen[name] {
					continue
				}
				seen[name] = true
				tr := strings.ToLower(strings.TrimSpace(s.Transport))
				if tr == "" {
					if s.URL != "" {
						tr = "http"
					} else {
						tr = "stdio"
					}
				}
				entry := AgentMCPServerEntry{
					Name:            name,
					Transport:       tr,
					Command:         s.Command,
					Args:            s.Args,
					URL:             s.URL,
					Env:             s.Env,
					Headers:         s.Headers,
					AutoStart:       s.AutoStart,
					ToolTimeoutSecs: s.ToolTimeoutSecs,
				}
				if metadata, ok := declared[name]; ok {
					entry.TargetModes = append([]string(nil), metadata.TargetModes...)
					entry.ReadTools = append([]string(nil), metadata.ReadTools...)
					entry.ApplyTools = append([]string(nil), metadata.ApplyTools...)
					entry.ProbedTools = append([]string(nil), metadata.ProbedTools...)
				}
				out = append(out, entry)
			}
		}
	}
	if len(out) == 0 {
		for _, domain := range []string{"doops"} {
			out = append(out, AgentMCPServerEntry{
				Name:            domain,
				Transport:       "stdio",
				Command:         "/app/doops-agent",
				Args:            []string{"mcp-stdio", "--domain", domain},
				AutoStart:       true,
				ToolTimeoutSecs: McpToolTimeoutSeconds(),
			})
		}
	}
	return out
}

func (gw *Gateway) handleToolMCPSync(call ToolInvocation) {
	reqID, writeJSON := call.ReqID, call.WriteJSON
	var params mcpSyncParams
	if err := json.Unmarshal(call.Args, &params); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid mcp sync params"))
		return
	}
	clean := make([]AgentMCPServerEntry, 0, len(params.Servers))
	seen := map[string]bool{"doops": true}
	for i := range params.Servers {
		entry := params.Servers[i]
		if err := ValidateMCPServerEntry(&entry); err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
			return
		}
		if seen[entry.Name] {
			continue
		}
		seen[entry.Name] = true
		clean = append(clean, entry)
	}

	var probeResults []McpInspectServerResult
	if params.Probe && len(clean) > 0 {
		probeResults = make([]McpInspectServerResult, len(clean))
		var wg sync.WaitGroup
		for i, entry := range clean {
			wg.Add(1)
			go func(idx int, e AgentMCPServerEntry) {
				defer wg.Done()
				r := ProbeMCPServer(call.Ctx, e)
				probeResults[idx] = r
				if r.Status == "ok" && len(r.Tools) > 0 {
					names := make([]string, 0, len(r.Tools))
					for _, t := range r.Tools {
						names = append(names, t.Name)
					}
					clean[idx].ProbedTools = names
				}
			}(i, entry)
		}
		wg.Wait()
	}

	modelProviderSettingsMu.Lock()
	defer modelProviderSettingsMu.Unlock()
	if err := WriteCustomMCPServers(clean); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "mcp_sync_write_failed: "+err.Error()))
		return
	}
	// Preserve existing model/provider fields untouched when updating mcp_servers.
	existingModel := map[string]any{}
	if data, err := os.ReadFile(doagentSettingsPath()); err == nil {
		var existing map[string]any
		if json.Unmarshal(data, &existing) == nil {
			for _, key := range modelSettingsKeys {
				if val, ok := existing[key]; ok {
					existingModel[key] = val
				}
			}
		}
	}
	if err := WriteDoagentSettings(existingModel); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "mcp_settings_update_failed: "+err.Error()))
		return
	}

	out, _ := json.Marshal(map[string]any{
		"synced_count":  len(clean),
		"total_servers": len(doagentRuntimeMCPServers) + len(clean),
		"settings_path": doagentSettingsPath(),
		"probe_results": probeResults,
	})
	writeJSON(BuildSuccessResponse(reqID, string(out)))
}

func (gw *Gateway) handleToolMCPInspect(call ToolInvocation) {
	reqID, writeJSON := call.ReqID, call.WriteJSON
	var params mcpInspectParams
	if err := json.Unmarshal(call.Args, &params); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid mcp inspect params"))
		return
	}

	if params.AdHoc != nil {
		entry := *params.AdHoc
		if err := ValidateMCPServerEntry(&entry); err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
			return
		}
		res := ProbeMCPServer(call.Ctx, entry)
		out, _ := json.Marshal(map[string]any{
			"settings_path": doagentSettingsPath(),
			"servers":       []McpInspectServerResult{res},
		})
		writeJSON(BuildSuccessResponse(reqID, string(out)))
		return
	}

	entries := readActiveSettingsMCPServers()
	wantName := strings.ToLower(strings.TrimSpace(params.ServerName))
	if wantName != "" {
		filtered := make([]AgentMCPServerEntry, 0, 1)
		for _, e := range entries {
			if e.Name == wantName {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	results := make([]McpInspectServerResult, len(entries))
	if params.Probe {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for i, entry := range entries {
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, e AgentMCPServerEntry) {
				defer wg.Done()
				defer func() { <-sem }()
				results[idx] = ProbeMCPServer(call.Ctx, e)
			}(i, entry)
		}
		wg.Wait()
	} else {
		for i, e := range entries {
			results[i] = McpInspectServerResult{
				Name:            e.Name,
				Builtin:         e.Name == "doops",
				Transport:       e.Transport,
				Command:         e.Command,
				Args:            e.Args,
				URL:             e.URL,
				AutoStart:       e.AutoStart,
				ToolTimeoutSecs: e.ToolTimeoutSecs,
				TargetModes:     append([]string(nil), e.TargetModes...),
				ReadTools:       append([]string(nil), e.ReadTools...),
				ApplyTools:      append([]string(nil), e.ApplyTools...),
				Status:          "configured",
				Tools:           []McpToolMeta{},
				EnvKeys:         sortedMapKeys(e.Env),
				HeaderKeys:      sortedMapKeys(e.Headers),
			}
		}
	}

	out, _ := json.Marshal(map[string]any{
		"settings_path": doagentSettingsPath(),
		"servers":       results,
	})
	writeJSON(BuildSuccessResponse(reqID, string(out)))
}
