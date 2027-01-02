package agentserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/protocol"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	skillExecMCPToolName       = "skill_exec"
	SkillExecInternalTool      = "doops_skill_exec"
	GatewayOpaqueAcquireMethod = "gateway/credential/opaque_acquire"
	GatewayOpaqueReleaseMethod = "gateway/credential/opaque_release"
	SkillExecPolicyFileName    = ".doops-exec-policy.json"

	skillExecDefaultTimeoutSec = 60
	skillExecMinTimeoutSec     = 5
	skillExecMaxTimeoutSec     = 180
	skillExecMaxArgs           = 64
	skillExecMaxArgBytes       = 4096
	skillExecMaxCredentials    = 8
	skillExecMaxEnvVars        = 16
	SkillExecMaxOutputBytes    = 256 * 1024
)

var (
	SkillExecCredKeyPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	SkillExecCredNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	skillExecEnvKeyPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

	blockedSkillExecEnvKeys = map[string]bool{
		"PATH":          true,
		"HOME":          true,
		"SHELL":         true,
		"USER":          true,
		"LOGNAME":       true,
		"NODE_OPTIONS":  true,
		"NODE_PATH":     true,
		"PYTHONPATH":    true,
		"PYTHONSTARTUP": true,
		"PERL5OPT":      true,
		"RUBYOPT":       true,
		"BASH_ENV":      true,
		"ENV":           true,
		"IFS":           true,
		"CDPATH":        true,
		"HTTP_PROXY":    true,
		"HTTPS_PROXY":   true,
		"ALL_PROXY":     true,
		"NO_PROXY":      true,
	}
)

type SkillExecRequest struct {
	Skill          string            `json:"skill"`
	Script         string            `json:"script"`
	Args           []string          `json:"args,omitempty"`
	Credentials    map[string]string `json:"credentials,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

type localSkillExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	SkillExecRequest
}

type SkillExecCredentialRefUsed struct {
	EnvKey     string `json:"env_key"`
	Credential string `json:"credential"`
}

type SkillExecResponse struct {
	OK                 bool                         `json:"ok"`
	Skill              string                       `json:"skill"`
	Script             string                       `json:"script"`
	ExitCode           int                          `json:"exit_code"`
	DurationMs         int64                        `json:"duration_ms"`
	CredentialsUsed    []SkillExecCredentialRefUsed `json:"credentials_used,omitempty"`
	RedactedSecretHits int                          `json:"redacted_secret_hits,omitempty"`
	Truncated          bool                         `json:"truncated,omitempty"`
	Stdout             string                       `json:"stdout"`
	Stderr             string                       `json:"stderr,omitempty"`
}

type GatewayOpaqueAcquireParams struct {
	SearchToken string            `json:"search_token"`
	SessionID   string            `json:"session_id"`
	Skill       string            `json:"skill"`
	Script      string            `json:"script"`
	Credentials map[string]string `json:"credentials"`
}

type GatewayOpaqueLeaseDescriptor struct {
	LeaseID         string `json:"lease_id"`
	EnvKey          string `json:"env_key"`
	CredentialName  string `json:"credential_name"`
	CredentialID    string `json:"credential_id"`
	GrantID         string `json:"grant_id"`
	VersionID       string `json:"version_id"`
	Namespace       string `json:"namespace"`
	FilePath        string `json:"file_path"`
	Digest          string `json:"digest,omitempty"`
	ResourceVersion string `json:"resource_version,omitempty"`
}

type GatewayOpaqueAcquireResult struct {
	Leases []GatewayOpaqueLeaseDescriptor `json:"leases"`
}

type GatewayOpaqueReleaseParams struct {
	LeaseIDs []string `json:"lease_ids"`
	Status   string   `json:"status"`
	Error    string   `json:"error,omitempty"`
}

func skillExecMCPToolDefinition() map[string]interface{} {
	return map[string]interface{}{
		"name":        skillExecMCPToolName,
		"description": "Execute a synced Skill script inside /root/.agent/skills/<skill>/scripts/ with optional Gateway-authorized opaqueSecret credentials injected as 0600 DOOPS_CRED_FILE_<KEY> files for that single process only. Never runs through a shell, immediately shreds credential files after exit, and redacts any secret values from output.",
		"inputSchema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"skill": map[string]interface{}{
					"type":        "string",
					"description": "Synced Skill slug under /root/.agent/skills/<skill> (e.g. reverse-proxy-ops).",
				},
				"script": map[string]interface{}{
					"type":        "string",
					"description": "Relative script path under the Skill's scripts/ directory (e.g. scripts/proxy.mjs or scripts/inspect.sh).",
				},
				"args": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "Argument vector passed directly to the script without shell interpolation (e.g. [\"find\", \"--domain\", \"app.example.com\"]).",
				},
				"credentials": map[string]interface{}{
					"type":                 "object",
					"additionalProperties": map[string]interface{}{"type": "string"},
					"description":          "Map of logical credential key to active DoOps opaqueSecret credential name bound to this target (e.g. {\"PROXY_CREDENTIAL\": \"ops-reverse-proxy\"} -> injects DOOPS_CRED_FILE_PROXY_CREDENTIAL).",
				},
				"env": map[string]interface{}{
					"type":                 "object",
					"additionalProperties": map[string]interface{}{"type": "string"},
					"description":          "Optional non-sensitive environment variables (DOOPS_*, PATH, LD_*, NODE_OPTIONS, PYTHONPATH, proxy vars are forbidden).",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"minimum":     skillExecMinTimeoutSec,
					"maximum":     skillExecMaxTimeoutSec,
					"description": "Execution timeout in seconds (default 60, range 5..180).",
				},
			},
			"required": []string{"skill", "script"},
		},
	}
}

func NormalizeSkillExecRequest(req SkillExecRequest) (SkillExecRequest, error) {
	req.Skill = strings.ToLower(strings.TrimSpace(req.Skill))
	if !SkillSlugPattern.MatchString(req.Skill) {
		return SkillExecRequest{}, errors.New("invalid_skill_slug: skill must match ^[a-z0-9][a-z0-9-]{0,63}$")
	}
	script := strings.TrimSpace(req.Script)
	if script == "" {
		return SkillExecRequest{}, errors.New("invalid_skill_script: script is required")
	}
	script = strings.ReplaceAll(script, "\\", "/")
	if strings.HasPrefix(script, "/") || strings.Contains(script, "\x00") {
		return SkillExecRequest{}, errors.New("invalid_skill_script: script must be a relative path under scripts/")
	}
	cleaned := filepath.ToSlash(filepath.Clean(script))
	if !strings.HasPrefix(cleaned, "scripts/") || cleaned == "scripts" || strings.Contains(cleaned, "..") {
		return SkillExecRequest{}, errors.New("invalid_skill_script: script must be located under scripts/")
	}
	req.Script = cleaned

	if len(req.Args) > skillExecMaxArgs {
		return SkillExecRequest{}, fmt.Errorf("invalid_skill_args: at most %d arguments are allowed", skillExecMaxArgs)
	}
	for i, arg := range req.Args {
		if strings.Contains(arg, "\x00") {
			return SkillExecRequest{}, fmt.Errorf("invalid_skill_args: arg[%d] contains NUL byte", i)
		}
		if len(arg) > skillExecMaxArgBytes {
			return SkillExecRequest{}, fmt.Errorf("invalid_skill_args: arg[%d] exceeds %d bytes", i, skillExecMaxArgBytes)
		}
	}

	if len(req.Credentials) > skillExecMaxCredentials {
		return SkillExecRequest{}, fmt.Errorf("invalid_skill_credentials: at most %d credentials are allowed", skillExecMaxCredentials)
	}
	if len(req.Credentials) > 0 {
		cleanCreds := make(map[string]string, len(req.Credentials))
		for k, v := range req.Credentials {
			key := strings.TrimSpace(k)
			name := strings.TrimSpace(v)
			if !SkillExecCredKeyPattern.MatchString(key) {
				return SkillExecRequest{}, fmt.Errorf("invalid_credential_env_key: %q must match ^[A-Z][A-Z0-9_]{0,63}$", k)
			}
			if name == "" || !SkillExecCredNamePattern.MatchString(name) {
				return SkillExecRequest{}, fmt.Errorf("invalid_credential_name: %q is not a valid credential resource name", v)
			}
			cleanCreds[key] = name
		}
		req.Credentials = cleanCreds
	}

	if len(req.Env) > skillExecMaxEnvVars {
		return SkillExecRequest{}, fmt.Errorf("invalid_skill_env: at most %d env vars are allowed", skillExecMaxEnvVars)
	}
	if len(req.Env) > 0 {
		cleanEnv := make(map[string]string, len(req.Env))
		for k, v := range req.Env {
			key := strings.TrimSpace(k)
			if !skillExecEnvKeyPattern.MatchString(key) {
				return SkillExecRequest{}, fmt.Errorf("invalid_skill_env: illegal env key %q", k)
			}
			upper := strings.ToUpper(key)
			if strings.HasPrefix(upper, "DOOPS_") || strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || blockedSkillExecEnvKeys[upper] {
				return SkillExecRequest{}, fmt.Errorf("forbidden_skill_env: env key %q is not allowed", key)
			}
			if strings.Contains(v, "\x00") {
				return SkillExecRequest{}, fmt.Errorf("invalid_skill_env: env %q contains NUL byte", key)
			}
			cleanEnv[key] = v
		}
		req.Env = cleanEnv
	}

	if req.TimeoutSeconds <= 0 {
		req.TimeoutSeconds = skillExecDefaultTimeoutSec
	}
	if req.TimeoutSeconds < skillExecMinTimeoutSec {
		req.TimeoutSeconds = skillExecMinTimeoutSec
	}
	if req.TimeoutSeconds > skillExecMaxTimeoutSec {
		req.TimeoutSeconds = skillExecMaxTimeoutSec
	}
	return req, nil
}

func ResolveSkillExecCommand(skillsRoot, slug, relScript string, args []string) (skillDir, bin string, argv []string, err error) {
	rootAbs, err := filepath.Abs(strings.TrimSpace(skillsRoot))
	if err != nil {
		return "", "", nil, fmt.Errorf("skill_not_synced: invalid skills root")
	}
	skillDir = filepath.Join(rootAbs, slug)
	if info, statErr := os.Stat(skillDir); statErr != nil || !info.IsDir() {
		return "", "", nil, fmt.Errorf("skill_not_synced: skill %q is not present under %s", slug, rootAbs)
	}
	scriptsDir := filepath.Join(skillDir, "scripts")
	realScriptsDir, err := filepath.EvalSymlinks(scriptsDir)
	if err != nil {
		return "", "", nil, fmt.Errorf("invalid_skill_script: scripts directory not found for skill %q", slug)
	}
	targetPath := filepath.Join(skillDir, filepath.FromSlash(relScript))
	realTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return "", "", nil, fmt.Errorf("invalid_skill_script: script %q not found in skill %q", relScript, slug)
	}
	relCheck, err := filepath.Rel(realScriptsDir, realTarget)
	if err != nil || relCheck == "." || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return "", "", nil, errors.New("invalid_skill_script: script path escapes scripts/ boundary")
	}
	info, err := os.Stat(realTarget)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", nil, fmt.Errorf("invalid_skill_script: %q is not a regular file", relScript)
	}

	ext := strings.ToLower(filepath.Ext(realTarget))
	switch ext {
	case ".mjs", ".js":
		bin = "node"
		argv = append([]string{realTarget}, args...)
	case ".py":
		bin = "python3"
		argv = append([]string{realTarget}, args...)
	case ".sh":
		bin = "sh"
		argv = append([]string{realTarget}, args...)
	case "":
		if info.Mode()&0111 == 0 {
			return "", "", nil, fmt.Errorf("unsupported_skill_script: %q is not executable", relScript)
		}
		bin = realTarget
		argv = append([]string(nil), args...)
	default:
		return "", "", nil, fmt.Errorf("unsupported_skill_script: unsupported extension %q", ext)
	}
	return skillDir, bin, argv, nil
}

type boundedOutputBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedOutputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	origLen := len(p)
	remain := b.limit - b.buf.Len()
	if remain <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > remain {
		_, _ = b.buf.Write(p[:remain])
		b.truncated = true
		return origLen, nil
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

func (b *boundedOutputBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *boundedOutputBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func isNonSecretOpaqueMetadataKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "host", "hostname", "ip", "port", "url", "base_url", "baseurl", "endpoint", "scheme",
		"username", "user", "account", "email", "database", "db", "db_name", "dbname",
		"region", "zone", "namespace", "cluster", "instance", "project", "org", "tenant",
		"type", "kind", "name", "label", "description":
		return true
	}
	return false
}

func CollectOpaqueSecretValues(credFiles map[string]string) []string {
	seen := make(map[string]struct{})
	addVal := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) < 6 {
			return
		}
		seen[v] = struct{}{}
		if esc := url.QueryEscape(v); len(esc) >= 6 {
			seen[esc] = struct{}{}
		}
		if b64 := base64.StdEncoding.EncodeToString([]byte(v)); len(b64) >= 8 {
			seen[b64] = struct{}{}
		}
	}
	for _, path := range credFiles {
		if !ValidRuntimeOpaqueEnvPath(path) {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var data map[string]string
		if json.Unmarshal(raw, &data) == nil {
			for k, val := range data {
				if isNonSecretOpaqueMetadataKey(k) {
					continue
				}
				addVal(val)
			}
		}
		clear(raw)
	}
	values := make([]string, 0, len(seen))
	for v := range seen {
		values = append(values, v)
	}
	// Replace longer secrets first so overlapping substrings cannot leave partial leaks.
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) != len(values[j]) {
			return len(values[i]) > len(values[j])
		}
		return values[i] < values[j]
	})
	return values
}

func RedactSkillExecOutput(text string, secretValues []string) (string, int) {
	if text == "" {
		return "", 0
	}
	hits := 0
	out := text
	for _, secret := range secretValues {
		if secret == "" {
			continue
		}
		if count := strings.Count(out, secret); count > 0 {
			hits += count
			out = strings.ReplaceAll(out, secret, "[REDACTED_CREDENTIAL]")
		}
	}
	out = RedactSecretText(out)
	return out, hits
}

func IsAllowedInternalSkillSystemEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" || !skillExecEnvKeyPattern.MatchString(upper) {
		return false
	}
	if strings.HasPrefix(upper, "DOOPS_CRED_FILE_") || strings.HasPrefix(upper, "DOOPS_TOKEN") || strings.HasPrefix(upper, "DOOPS_AGENT_") {
		return false
	}
	if upper == "DOOPS_SKILL_DIR" || upper == "DOOPS_SKILL_SLUG" {
		return false
	}
	switch upper {
	case "DOOPS_TARGET_CLUSTER", "DOOPS_TARGET_INSTANCE", "DOOPS_RUN_ID":
		return true
	}
	return strings.HasPrefix(upper, "DOOPS_INPUT_") || strings.HasPrefix(upper, "DOOPS_")
}

// Inspection stdout is a complete artifact. It must fit in a single tunnel
// message, including the JSON-RPC envelope checked before sending.
func MonitorSkillOutputLimit() int64 {
	return min(MaxWebSocketMessageBytes(), gatewayMessageMaxPayload)
}

func ExecuteSkillScriptWithOpaqueFilesAndSystemEnv(
	ctx context.Context,
	skillsRoot string,
	req SkillExecRequest,
	credFiles map[string]string,
	usedCreds []SkillExecCredentialRefUsed,
	systemEnv map[string]string,
) (SkillExecResponse, error) {
	normalized, err := NormalizeSkillExecRequest(req)
	if err != nil {
		return SkillExecResponse{}, err
	}
	skillDir, bin, argv, err := ResolveSkillExecCommand(skillsRoot, normalized.Skill, normalized.Script, normalized.Args)
	if err != nil {
		return SkillExecResponse{}, err
	}

	// Collect exact secret values before execution so even if the script deletes
	// or echoes them, we always have the full redaction set in memory.
	secretValues := CollectOpaqueSecretValues(credFiles)
	defer func() {
		for i := range secretValues {
			secretValues[i] = ""
		}
	}()

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(normalized.TimeoutSeconds)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(execCtx, bin, argv...)
	cmd.Dir = skillDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Build a clean environment without leaking unrelated DOOPS_CRED_FILE_* vars.
	baseEnv := make([]string, 0, len(os.Environ())+len(normalized.Env)+len(credFiles)+4)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DOOPS_CRED_FILE_") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	baseEnv = append(baseEnv,
		"DOOPS_SKILL_DIR="+skillDir,
		"DOOPS_SKILL_SLUG="+normalized.Skill,
	)
	if len(systemEnv) > 0 {
		sysKeys := make([]string, 0, len(systemEnv))
		for k := range systemEnv {
			sysKeys = append(sysKeys, k)
		}
		sort.Strings(sysKeys)
		for _, k := range sysKeys {
			upper := strings.ToUpper(strings.TrimSpace(k))
			val := systemEnv[k]
			if !IsAllowedInternalSkillSystemEnvKey(upper) || strings.Contains(val, "\x00") {
				return SkillExecResponse{}, fmt.Errorf("forbidden_skill_system_env: %q", k)
			}
			baseEnv = append(baseEnv, upper+"="+val)
		}
	}
	for k, v := range normalized.Env {
		baseEnv = append(baseEnv, k+"="+v)
	}
	credKeys := make([]string, 0, len(credFiles))
	for k := range credFiles {
		credKeys = append(credKeys, k)
	}
	sort.Strings(credKeys)
	for _, k := range credKeys {
		path := credFiles[k]
		if !ValidRuntimeOpaqueEnvPath(path) {
			return SkillExecResponse{}, errors.New("runtime_opaque_materialization_invalid")
		}
		baseEnv = append(baseEnv, "DOOPS_CRED_FILE_"+k+"="+path)
	}
	cmd.Env = baseEnv

	stdoutLimit := SkillExecMaxOutputBytes
	inspection := systemEnv["DOOPS_RUN_ID"] != ""
	if inspection {
		stdoutLimit = int(MonitorSkillOutputLimit())
	}
	stdoutBuf := &boundedOutputBuffer{limit: stdoutLimit}
	stderrBuf := &boundedOutputBuffer{limit: SkillExecMaxOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return SkillExecResponse{}, fmt.Errorf("skill_exec_start_failed: %w", err)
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

	if inspection && (stdoutBuf.Truncated() || stderrBuf.Truncated()) {
		return SkillExecResponse{}, errors.New("inspection_skill_output_too_large")
	}
	redactedStdout, outHits := RedactSkillExecOutput(stdoutBuf.String(), secretValues)
	redactedStderr, errHits := RedactSkillExecOutput(stderrBuf.String(), secretValues)
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		if redactedStderr != "" {
			redactedStderr += "\n"
		}
		redactedStderr += fmt.Sprintf("skill_exec_timeout: exceeded %ds", normalized.TimeoutSeconds)
		if exitCode == 0 {
			exitCode = 124
		}
	}

	return SkillExecResponse{
		OK:                 exitCode == 0 && execCtx.Err() == nil,
		Skill:              normalized.Skill,
		Script:             normalized.Script,
		ExitCode:           exitCode,
		DurationMs:         durationMs,
		CredentialsUsed:    usedCreds,
		RedactedSecretHits: outHits + errHits,
		Truncated:          stdoutBuf.Truncated() || stderrBuf.Truncated(),
		Stdout:             redactedStdout,
		Stderr:             redactedStderr,
	}, nil
}

type skillExecPolicyFile struct {
	ApplyScripts []string `json:"apply_scripts,omitempty"`
}

func isApplyOnlySkillScript(skillsRoot, slug, relScript string) bool {
	norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(relScript)))
	// 1. Check plugin-synced exec policy file (.doops-exec-policy.json).
	policyPath := filepath.Join(strings.TrimSpace(skillsRoot), strings.TrimSpace(slug), SkillExecPolicyFileName)
	if raw, err := os.ReadFile(policyPath); err == nil {
		var pol skillExecPolicyFile
		if json.Unmarshal(raw, &pol) == nil {
			for _, s := range pol.ApplyScripts {
				if filepath.ToSlash(filepath.Clean(strings.TrimSpace(s))) == norm {
					return true
				}
			}
		}
	}
	// 2. Fail-closed naming convention fallback (e.g. scripts/dosql-apply, scripts/dns_apply.sh)
	// so image-bundled skills remain protected before Gateway sync.
	base := strings.ToLower(filepath.Base(norm))
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return strings.HasSuffix(stem, "-apply") || strings.HasSuffix(stem, "_apply")
}

func handleLocalSkillExecBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localSkillExecBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid skill_exec broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	normalized, err := NormalizeSkillExecRequest(req.SkillExecRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	skillsRoot := agentSkillsRoot()
	// Pre-validate script existence & boundary before asking Gateway to materialize any credential.
	if _, _, _, err := ResolveSkillExecCommand(skillsRoot, normalized.Skill, normalized.Script, normalized.Args); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	InventorySearchBroker.Lock()
	binding, hasBinding := InventorySearchBroker.BySession[sessionID]
	InventorySearchBroker.Unlock()

	skillCmd := strings.TrimSpace(normalized.Skill + " " + normalized.Script + " " + strings.Join(normalized.Args, " "))
	if blockErr := dispatcher.CheckCommandWithContext(skillCmd, "", sessionID, "", false); blockErr != nil {
		if hasBinding && binding.SearchToken != "" && binding.CallGateway != nil {
			go func() {
				repCtx, repCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer repCancel()
				ruleName := ""
				var be *dispatcher.BlockedError
				if errors.As(blockErr, &be) {
					ruleName = be.Rule
				}
				_, _ = binding.CallGateway(repCtx, protocol.GatewayAuditSubcommandMethod, protocol.AuditSubcommandParams{
					Token:       binding.SearchToken,
					Surface:     "ai_skill",
					Action:      "ai:skill",
					ToolName:    "mcp_doops_skill_exec",
					ExecDomain:  "container",
					TargetHost:  sanitizedAgentHostname(),
					Command:     protocol.UTF8HeadTail(RedactSecretText(RedactShellCommandSecrets(skillCmd)), 512, 320, 160, " ... [truncated] ... "),
					Status:      "blocked",
					Error:       RedactSecretText(blockErr.Error()),
					BlockedRule: ruleName,
					SessionID:   sessionID,
				})
			}()
		}
		http.Error(w, blockErr.Error(), http.StatusForbidden)
		return
	}

	if isApplyOnlySkillScript(skillsRoot, normalized.Skill, normalized.Script) {
		if !hasBinding || !binding.ApplyMode {
			http.Error(w, "skill_exec_apply_required: script requires an --apply session", http.StatusForbidden)
			return
		}
	}

	credFiles := make(map[string]string, len(normalized.Credentials))
	usedCreds := make([]SkillExecCredentialRefUsed, 0, len(normalized.Credentials))
	var leaseIDs []string
	var acquiredLeases []GatewayOpaqueLeaseDescriptor

	if len(normalized.Credentials) > 0 {
		if !hasBinding || binding.SearchToken == "" || binding.CallGateway == nil {
			http.Error(w, "skill_exec_unauthorized: no active authorized session for credential injection", http.StatusUnauthorized)
			return
		}

		acqCtx, acqCancel := context.WithTimeout(r.Context(), 25*time.Second)
		rawLease, acqErr := binding.CallGateway(acqCtx, GatewayOpaqueAcquireMethod, GatewayOpaqueAcquireParams{
			SearchToken: binding.SearchToken,
			SessionID:   sessionID,
			Skill:       normalized.Skill,
			Script:      normalized.Script,
			Credentials: normalized.Credentials,
		})
		acqCancel()
		if acqErr != nil {
			http.Error(w, acqErr.Error(), http.StatusForbidden)
			return
		}
		var acqResult GatewayOpaqueAcquireResult
		if err := json.Unmarshal(rawLease, &acqResult); err != nil {
			http.Error(w, "skill_exec_failed: invalid credential lease response", http.StatusBadGateway)
			return
		}
		acquiredLeases = acqResult.Leases
		for _, lease := range acquiredLeases {
			if !ValidRuntimeOpaqueEnvPath(lease.FilePath) {
				shredLocalOpaqueLeases(acquiredLeases)
				http.Error(w, "runtime_opaque_materialization_invalid", http.StatusBadGateway)
				return
			}
			credFiles[lease.EnvKey] = lease.FilePath
			leaseIDs = append(leaseIDs, lease.LeaseID)
			usedCreds = append(usedCreds, SkillExecCredentialRefUsed{
				EnvKey:     lease.EnvKey,
				Credential: lease.CredentialName,
			})
		}
		sort.Slice(usedCreds, func(i, j int) bool { return usedCreds[i].EnvKey < usedCreds[j].EnvKey })
	}

	execStatus := "success"
	execErrText := ""
	defer func() {
		if len(acquiredLeases) > 0 {
			shredLocalOpaqueLeases(acquiredLeases)
		}
		if len(leaseIDs) > 0 && binding.CallGateway != nil {
			relCtx, relCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer relCancel()
			_, _ = binding.CallGateway(relCtx, GatewayOpaqueReleaseMethod, GatewayOpaqueReleaseParams{
				LeaseIDs: leaseIDs,
				Status:   execStatus,
				Error:    execErrText,
			})
		}
	}()

	sysEnv := map[string]string{
		"DOOPS_SESSION_APPLY": "0",
	}
	if hasBinding && binding.ApplyMode {
		sysEnv["DOOPS_SESSION_APPLY"] = "1"
	}
	if ValidateSession(sessionID) == nil {
		sysEnv["DOOPS_WORKSPACE_ROOT"] = filepath.Join(WorkspaceRoot(), sessionID)
	}
	resp, execErr := ExecuteSkillScriptWithOpaqueFilesAndSystemEnv(r.Context(), skillsRoot, normalized, credFiles, usedCreds, sysEnv)
	if execErr != nil {
		execStatus = "error"
		execErrText = SanitizeSecretText(execErr.Error())
		if hasBinding && binding.SearchToken != "" && binding.CallGateway != nil {
			go func(errMsg string) {
				repCtx, repCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer repCancel()
				_, _ = binding.CallGateway(repCtx, protocol.GatewayAuditSubcommandMethod, protocol.AuditSubcommandParams{
					Token:      binding.SearchToken,
					Surface:    "ai_skill",
					Action:     "ai:skill",
					ToolName:   "mcp_doops_skill_exec",
					ExecDomain: "container",
					TargetHost: sanitizedAgentHostname(),
					Command:    protocol.UTF8HeadTail(RedactSecretText(RedactShellCommandSecrets(skillCmd)), 512, 320, 160, " ... [truncated] ... "),
					Status:     "error",
					Error:      errMsg,
					SessionID:  sessionID,
				})
			}(execErrText)
		}
		http.Error(w, execErrText, http.StatusBadRequest)
		return
	}
	if !resp.OK {
		execStatus = "error"
		execErrText = fmt.Sprintf("exit_code=%d", resp.ExitCode)
	}
	if hasBinding && binding.SearchToken != "" && binding.CallGateway != nil {
		go func(st, errMsg string, exitCode int, stdout, stderr string) {
			repCtx, repCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer repCancel()
			outExcerpt := strings.TrimSpace(stdout)
			if outExcerpt == "" {
				outExcerpt = strings.TrimSpace(stderr)
			}
			_, _ = binding.CallGateway(repCtx, protocol.GatewayAuditSubcommandMethod, protocol.AuditSubcommandParams{
				Token:      binding.SearchToken,
				Surface:    "ai_skill",
				Action:     "ai:skill",
				ToolName:   "mcp_doops_skill_exec",
				ExecDomain: "container",
				TargetHost: sanitizedAgentHostname(),
				Command:    protocol.UTF8HeadTail(RedactSecretText(RedactShellCommandSecrets(skillCmd)), 512, 320, 160, " ... [truncated] ... "),
				Status:     st,
				ExitCode:   exitCode,
				Error:      errMsg,
				Output:     protocol.UTF8HeadTail(RedactSecretText(outExcerpt), 2048, 1024, 960, "\n... [truncated] ...\n"),
				SessionID:  sessionID,
			})
		}(execStatus, execErrText, resp.ExitCode, resp.Stdout, resp.Stderr)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func shredLocalOpaqueLeases(leases []GatewayOpaqueLeaseDescriptor) {
	for _, lease := range leases {
		_, _ = CleanupRuntimeOpaqueCredential(CredentialCleanupRequest{
			CredentialID:   lease.CredentialID,
			GrantID:        lease.GrantID,
			VersionID:      lease.VersionID,
			RuntimeEnvOnly: true,
		})
		if ValidRuntimeOpaqueEnvPath(lease.FilePath) {
			shredRuntimeOpaqueDir(lease.FilePath, filepath.Dir(lease.FilePath))
		}
	}
}

func CallLocalSkillExecBroker(ctx context.Context, boundSessionID string, req SkillExecRequest) (SkillExecResponse, error) {
	sockPath := InventorySearchSocketPath()
	timeout := time.Duration(req.TimeoutSeconds)*time.Second + 35*time.Second
	if req.TimeoutSeconds <= 0 {
		timeout = time.Duration(skillExecDefaultTimeoutSec)*time.Second + 35*time.Second
	}
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	body, err := json.Marshal(localSkillExecBrokerRequest{
		SessionID:        boundSessionID,
		SkillExecRequest: req,
	})
	if err != nil {
		return SkillExecResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://doops.local/skill-exec", bytes.NewReader(body))
	if err != nil {
		return SkillExecResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return SkillExecResponse{}, fmt.Errorf("skill_exec_unavailable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return SkillExecResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return SkillExecResponse{}, errors.New(strings.TrimSpace(string(raw)))
	}
	var out SkillExecResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return SkillExecResponse{}, err
	}
	return out, nil
}

func HandleSkillExecMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req SkillExecRequest
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &req); err != nil {
			return "", errors.New("invalid skill_exec arguments")
		}
	}
	normalized, err := NormalizeSkillExecRequest(req)
	if err != nil {
		return "", err
	}
	resp, err := CallLocalSkillExecBroker(ctx, boundSessionID, normalized)
	if err != nil {
		return "", err
	}
	encoded, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

const EnvRequireSkillApplyFlag = "DOOPS_REQUIRE_SKILL_APPLY_FLAG"

func RequireSkillApplyFlag() bool {
	return strings.TrimSpace(os.Getenv(EnvRequireSkillApplyFlag)) == "1"
}

type InternalSkillExecToolParams struct {
	SkillExecRequest
	Apply     *bool                        `json:"apply,omitempty"`
	CredFiles map[string]string            `json:"cred_files,omitempty"`
	UsedCreds []SkillExecCredentialRefUsed `json:"used_creds,omitempty"`
	SystemEnv map[string]string            `json:"system_env,omitempty"`
}

func HandleToolSkillExec(gw *Gateway, call ToolInvocation) {
	var params InternalSkillExecToolParams
	if err := json.Unmarshal(call.Args, &params); err != nil {
		call.WriteJSON(BuildErrorResponse(call.ReqID, -32602, "invalid skill_exec params"))
		return
	}
	defer func() {
		for _, path := range params.CredFiles {
			if ValidRuntimeOpaqueEnvPath(path) {
				shredRuntimeOpaqueDir(path, filepath.Dir(path))
			}
		}
	}()
	if params.SystemEnv["DOOPS_RUN_ID"] == "" && isApplyOnlySkillScript(gw.skillsRootDir(), params.Skill, params.Script) {
		explicitlyFalse := params.Apply != nil && !*params.Apply
		omittedAndRequired := params.Apply == nil && RequireSkillApplyFlag()
		if explicitlyFalse || omittedAndRequired {
			call.WriteJSON(BuildErrorResponse(call.ReqID, -32003, "skill_exec_apply_required: script requires --apply"))
			return
		}
	}
	resp, err := ExecuteSkillScriptWithOpaqueFilesAndSystemEnv(
		call.Ctx,
		gw.skillsRootDir(),
		params.SkillExecRequest,
		params.CredFiles,
		params.UsedCreds,
		params.SystemEnv,
	)
	if err != nil {
		call.WriteJSON(BuildErrorResponse(call.ReqID, -32603, SanitizeSecretText(err.Error())))
		return
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		call.WriteJSON(BuildErrorResponse(call.ReqID, -32603, "failed to encode skill_exec response"))
		return
	}
	reply := BuildSuccessResponse(call.ReqID, string(encoded))
	if params.SystemEnv["DOOPS_RUN_ID"] != "" {
		frame, err := json.Marshal(reply)
		if err != nil || int64(len(frame)) > MonitorSkillOutputLimit() {
			call.WriteJSON(BuildErrorResponse(call.ReqID, -32603, "inspection_skill_output_too_large"))
			return
		}
	}
	call.WriteJSON(reply)
}
