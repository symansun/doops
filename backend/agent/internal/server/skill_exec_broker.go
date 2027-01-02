package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/user/doops/protocol/api"
)

const (
	skillExecMCPToolName       = "skill_exec"
	skillExecInternalTool      = "doops_skill_exec"
	gatewayOpaqueAcquireMethod = "gateway/credential/opaque_acquire"
	gatewayOpaqueReleaseMethod = "gateway/credential/opaque_release"
	skillExecPolicyFileName    = ".doops-exec-policy.json"

	skillExecDefaultTimeoutSec = 60
	skillExecMinTimeoutSec     = 5
	skillExecMaxTimeoutSec     = 180
	skillExecMaxArgs           = 64
	skillExecMaxArgBytes       = 4096
	skillExecMaxCredentials    = 8
	skillExecMaxEnvVars        = 16
	skillExecMaxOutputBytes    = 256 * 1024
)

var (
	skillExecCredKeyPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	skillExecCredNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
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

type skillExecRequest struct {
	Skill          string            `json:"skill"`
	Script         string            `json:"script"`
	Args           []string          `json:"args,omitempty"`
	Credentials    map[string]string `json:"credentials,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

type localSkillExecBrokerRequest struct {
	SessionID string `json:"session_id"`
	skillExecRequest
}

type skillExecCredentialRefUsed struct {
	EnvKey     string `json:"env_key"`
	Credential string `json:"credential"`
}

type skillExecResponse struct {
	OK                 bool                         `json:"ok"`
	Skill              string                       `json:"skill"`
	Script             string                       `json:"script"`
	ExitCode           int                          `json:"exit_code"`
	DurationMs         int64                        `json:"duration_ms"`
	CredentialsUsed    []skillExecCredentialRefUsed `json:"credentials_used,omitempty"`
	RedactedSecretHits int                          `json:"redacted_secret_hits,omitempty"`
	Truncated          bool                         `json:"truncated,omitempty"`
	Stdout             string                       `json:"stdout"`
	Stderr             string                       `json:"stderr,omitempty"`
}

type gatewayOpaqueAcquireParams struct {
	SearchToken string            `json:"search_token"`
	SessionID   string            `json:"session_id"`
	Skill       string            `json:"skill"`
	Script      string            `json:"script"`
	Credentials map[string]string `json:"credentials"`
}

type gatewayOpaqueLeaseDescriptor struct {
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

type gatewayOpaqueAcquireResult struct {
	Leases []gatewayOpaqueLeaseDescriptor `json:"leases"`
}

type gatewayOpaqueReleaseParams struct {
	LeaseIDs []string `json:"lease_ids"`
	Status   string   `json:"status"`
	Error    string   `json:"error,omitempty"`
}

type activeOpaqueLeaseEntry struct {
	LeaseID         string
	AgentKey        string
	AuditID         int64
	Request         CredentialMaterializeRequest
	ResourceVersion string
	Digest          string
	CreatedAt       time.Time
}

var activeOpaqueLeases = struct {
	sync.Mutex
	byID map[string]activeOpaqueLeaseEntry
}{byID: make(map[string]activeOpaqueLeaseEntry)}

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

func normalizeSkillExecRequest(req skillExecRequest) (skillExecRequest, error) {
	req.Skill = strings.ToLower(strings.TrimSpace(req.Skill))
	if !skillSlugPattern.MatchString(req.Skill) {
		return skillExecRequest{}, errors.New("invalid_skill_slug: skill must match ^[a-z0-9][a-z0-9-]{0,63}$")
	}
	script := strings.TrimSpace(req.Script)
	if script == "" {
		return skillExecRequest{}, errors.New("invalid_skill_script: script is required")
	}
	script = strings.ReplaceAll(script, "\\", "/")
	if strings.HasPrefix(script, "/") || strings.Contains(script, "\x00") {
		return skillExecRequest{}, errors.New("invalid_skill_script: script must be a relative path under scripts/")
	}
	cleaned := filepath.ToSlash(filepath.Clean(script))
	if !strings.HasPrefix(cleaned, "scripts/") || cleaned == "scripts" || strings.Contains(cleaned, "..") {
		return skillExecRequest{}, errors.New("invalid_skill_script: script must be located under scripts/")
	}
	req.Script = cleaned

	if len(req.Args) > skillExecMaxArgs {
		return skillExecRequest{}, fmt.Errorf("invalid_skill_args: at most %d arguments are allowed", skillExecMaxArgs)
	}
	for i, arg := range req.Args {
		if strings.Contains(arg, "\x00") {
			return skillExecRequest{}, fmt.Errorf("invalid_skill_args: arg[%d] contains NUL byte", i)
		}
		if len(arg) > skillExecMaxArgBytes {
			return skillExecRequest{}, fmt.Errorf("invalid_skill_args: arg[%d] exceeds %d bytes", i, skillExecMaxArgBytes)
		}
	}

	if len(req.Credentials) > skillExecMaxCredentials {
		return skillExecRequest{}, fmt.Errorf("invalid_skill_credentials: at most %d credentials are allowed", skillExecMaxCredentials)
	}
	if len(req.Credentials) > 0 {
		cleanCreds := make(map[string]string, len(req.Credentials))
		for k, v := range req.Credentials {
			key := strings.TrimSpace(k)
			name := strings.TrimSpace(v)
			if !skillExecCredKeyPattern.MatchString(key) {
				return skillExecRequest{}, fmt.Errorf("invalid_credential_env_key: %q must match ^[A-Z][A-Z0-9_]{0,63}$", k)
			}
			if name == "" || !skillExecCredNamePattern.MatchString(name) {
				return skillExecRequest{}, fmt.Errorf("invalid_credential_name: %q is not a valid credential resource name", v)
			}
			cleanCreds[key] = name
		}
		req.Credentials = cleanCreds
	}

	if len(req.Env) > skillExecMaxEnvVars {
		return skillExecRequest{}, fmt.Errorf("invalid_skill_env: at most %d env vars are allowed", skillExecMaxEnvVars)
	}
	if len(req.Env) > 0 {
		cleanEnv := make(map[string]string, len(req.Env))
		for k, v := range req.Env {
			key := strings.TrimSpace(k)
			if !skillExecEnvKeyPattern.MatchString(key) {
				return skillExecRequest{}, fmt.Errorf("invalid_skill_env: illegal env key %q", k)
			}
			upper := strings.ToUpper(key)
			if strings.HasPrefix(upper, "DOOPS_") || strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || blockedSkillExecEnvKeys[upper] {
				return skillExecRequest{}, fmt.Errorf("forbidden_skill_env: env key %q is not allowed", key)
			}
			if strings.Contains(v, "\x00") {
				return skillExecRequest{}, fmt.Errorf("invalid_skill_env: env %q contains NUL byte", key)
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

func resolveSkillExecCommand(skillsRoot, slug, relScript string, args []string) (skillDir, bin string, argv []string, err error) {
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

func collectOpaqueSecretValues(credFiles map[string]string) []string {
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
		if !validRuntimeOpaqueEnvPath(path) {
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

func redactSkillExecOutput(text string, secretValues []string) (string, int) {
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
	out = redactSecretText(out)
	return out, hits
}

func isAllowedInternalSkillSystemEnvKey(key string) bool {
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
func monitorSkillOutputLimit() int64 {
	return min(maxWebSocketMessageBytes(), gatewayMessageMaxPayload)
}

func executeSkillScriptWithOpaqueFiles(
	ctx context.Context,
	skillsRoot string,
	req skillExecRequest,
	credFiles map[string]string,
	usedCreds []skillExecCredentialRefUsed,
) (skillExecResponse, error) {
	return executeSkillScriptWithOpaqueFilesAndSystemEnv(ctx, skillsRoot, req, credFiles, usedCreds, nil)
}

func executeSkillScriptWithOpaqueFilesAndSystemEnv(
	ctx context.Context,
	skillsRoot string,
	req skillExecRequest,
	credFiles map[string]string,
	usedCreds []skillExecCredentialRefUsed,
	systemEnv map[string]string,
) (skillExecResponse, error) {
	normalized, err := normalizeSkillExecRequest(req)
	if err != nil {
		return skillExecResponse{}, err
	}
	skillDir, bin, argv, err := resolveSkillExecCommand(skillsRoot, normalized.Skill, normalized.Script, normalized.Args)
	if err != nil {
		return skillExecResponse{}, err
	}

	// Collect exact secret values before execution so even if the script deletes
	// or echoes them, we always have the full redaction set in memory.
	secretValues := collectOpaqueSecretValues(credFiles)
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
			if !isAllowedInternalSkillSystemEnvKey(upper) || strings.Contains(val, "\x00") {
				return skillExecResponse{}, fmt.Errorf("forbidden_skill_system_env: %q", k)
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
		if !validRuntimeOpaqueEnvPath(path) {
			return skillExecResponse{}, errors.New("runtime_opaque_materialization_invalid")
		}
		baseEnv = append(baseEnv, "DOOPS_CRED_FILE_"+k+"="+path)
	}
	cmd.Env = baseEnv

	stdoutLimit := skillExecMaxOutputBytes
	inspection := systemEnv["DOOPS_RUN_ID"] != ""
	if inspection {
		stdoutLimit = int(monitorSkillOutputLimit())
	}
	stdoutBuf := &boundedOutputBuffer{limit: stdoutLimit}
	stderrBuf := &boundedOutputBuffer{limit: skillExecMaxOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return skillExecResponse{}, fmt.Errorf("skill_exec_start_failed: %w", err)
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
		return skillExecResponse{}, errors.New("inspection_skill_output_too_large")
	}
	redactedStdout, outHits := redactSkillExecOutput(stdoutBuf.String(), secretValues)
	redactedStderr, errHits := redactSkillExecOutput(stderrBuf.String(), secretValues)
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		if redactedStderr != "" {
			redactedStderr += "\n"
		}
		redactedStderr += fmt.Sprintf("skill_exec_timeout: exceeded %ds", normalized.TimeoutSeconds)
		if exitCode == 0 {
			exitCode = 124
		}
	}

	return skillExecResponse{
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
	policyPath := filepath.Join(strings.TrimSpace(skillsRoot), strings.TrimSpace(slug), skillExecPolicyFileName)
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

// ── Agent-side UDS Broker (/skill-exec) & MCP Client ──────────────────────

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
	normalized, err := normalizeSkillExecRequest(req.skillExecRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	skillsRoot := agentSkillsRoot()
	// Pre-validate script existence & boundary before asking Gateway to materialize any credential.
	if _, _, _, err := resolveSkillExecCommand(skillsRoot, normalized.Skill, normalized.Script, normalized.Args); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	inventorySearchBroker.Lock()
	binding, hasBinding := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()

	if isApplyOnlySkillScript(skillsRoot, normalized.Skill, normalized.Script) {
		if !hasBinding || !binding.ApplyMode {
			http.Error(w, "skill_exec_apply_required: script requires an --apply session", http.StatusForbidden)
			return
		}
	}

	credFiles := make(map[string]string, len(normalized.Credentials))
	usedCreds := make([]skillExecCredentialRefUsed, 0, len(normalized.Credentials))
	var leaseIDs []string
	var acquiredLeases []gatewayOpaqueLeaseDescriptor

	if len(normalized.Credentials) > 0 {
		if !hasBinding || binding.searchToken == "" || binding.callGateway == nil {
			http.Error(w, "skill_exec_unauthorized: no active authorized session for credential injection", http.StatusUnauthorized)
			return
		}

		acqCtx, acqCancel := context.WithTimeout(r.Context(), 25*time.Second)
		rawLease, acqErr := binding.callGateway(acqCtx, gatewayOpaqueAcquireMethod, gatewayOpaqueAcquireParams{
			SearchToken: binding.searchToken,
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
		var acqResult gatewayOpaqueAcquireResult
		if err := json.Unmarshal(rawLease, &acqResult); err != nil {
			http.Error(w, "skill_exec_failed: invalid credential lease response", http.StatusBadGateway)
			return
		}
		acquiredLeases = acqResult.Leases
		for _, lease := range acquiredLeases {
			if !validRuntimeOpaqueEnvPath(lease.FilePath) {
				shredLocalOpaqueLeases(acquiredLeases)
				http.Error(w, "runtime_opaque_materialization_invalid", http.StatusBadGateway)
				return
			}
			credFiles[lease.EnvKey] = lease.FilePath
			leaseIDs = append(leaseIDs, lease.LeaseID)
			usedCreds = append(usedCreds, skillExecCredentialRefUsed{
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
		if len(leaseIDs) > 0 && binding.callGateway != nil {
			relCtx, relCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer relCancel()
			_, _ = binding.callGateway(relCtx, gatewayOpaqueReleaseMethod, gatewayOpaqueReleaseParams{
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
	if validateSession(sessionID) == nil {
		sysEnv["DOOPS_WORKSPACE_ROOT"] = filepath.Join(workspaceRoot(), sessionID)
	}
	resp, execErr := executeSkillScriptWithOpaqueFilesAndSystemEnv(r.Context(), skillsRoot, normalized, credFiles, usedCreds, sysEnv)
	if execErr != nil {
		execStatus = "error"
		execErrText = sanitizeSecretText(execErr.Error())
		http.Error(w, execErrText, http.StatusBadRequest)
		return
	}
	if !resp.OK {
		execStatus = "error"
		execErrText = fmt.Sprintf("exit_code=%d", resp.ExitCode)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func shredLocalOpaqueLeases(leases []gatewayOpaqueLeaseDescriptor) {
	for _, lease := range leases {
		_, _ = cleanupRuntimeOpaqueCredential(CredentialCleanupRequest{
			CredentialID:   lease.CredentialID,
			GrantID:        lease.GrantID,
			VersionID:      lease.VersionID,
			RuntimeEnvOnly: true,
		})
		if validRuntimeOpaqueEnvPath(lease.FilePath) {
			shredRuntimeOpaqueDir(lease.FilePath, filepath.Dir(lease.FilePath))
		}
	}
}

func callLocalSkillExecBroker(ctx context.Context, boundSessionID string, req skillExecRequest) (skillExecResponse, error) {
	sockPath := inventorySearchSocketPath()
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
		skillExecRequest: req,
	})
	if err != nil {
		return skillExecResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://doops.local/skill-exec", bytes.NewReader(body))
	if err != nil {
		return skillExecResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return skillExecResponse{}, fmt.Errorf("skill_exec_unavailable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return skillExecResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return skillExecResponse{}, errors.New(strings.TrimSpace(string(raw)))
	}
	var out skillExecResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return skillExecResponse{}, err
	}
	return out, nil
}

func handleSkillExecMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req skillExecRequest
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &req); err != nil {
			return "", errors.New("invalid skill_exec arguments")
		}
	}
	normalized, err := normalizeSkillExecRequest(req)
	if err != nil {
		return "", err
	}
	resp, err := callLocalSkillExecBroker(ctx, boundSessionID, normalized)
	if err != nil {
		return "", err
	}
	encoded, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// ── Gateway-side Opaque Credential Lease (Standalone Functions, Zero *GatewayHub Methods) ──

func acquireOpaqueCredentialLeases(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	cluster, instance, sessionID, summary string,
	credentials map[string]string,
) ([]gatewayOpaqueLeaseDescriptor, []activeOpaqueLeaseEntry, error) {
	if len(credentials) == 0 {
		return nil, nil, nil
	}
	if h == nil || h.credentialStore == nil {
		return nil, nil, ErrCredentialGrantDenied
	}
	actorID := strings.TrimSpace(auth.UserID)
	if actorID == "" || actorID == "system" {
		return nil, nil, ErrCredentialGrantDenied
	}

	keys := make([]string, 0, len(credentials))
	for k := range credentials {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	descriptors := make([]gatewayOpaqueLeaseDescriptor, 0, len(keys))
	entries := make([]activeOpaqueLeaseEntry, 0, len(keys))
	agentKey := strings.TrimSpace(cluster) + "/" + strings.TrimSpace(instance)

	rollback := func(errCategory string) {
		releaseOpaqueCredentialEntries(h, entries, "error", errCategory)
	}

	for _, envKey := range keys {
		credName := strings.TrimSpace(credentials[envKey])
		if !skillExecCredKeyPattern.MatchString(envKey) {
			rollback("invalid_credential_env_key")
			return nil, nil, fmt.Errorf("invalid_credential_env_key: %q", envKey)
		}
		if credName == "" || !skillExecCredNamePattern.MatchString(credName) {
			rollback("invalid_credential_name")
			return nil, nil, fmt.Errorf("invalid_credential_name: %q", credName)
		}

		resolved, err := h.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
			ActorID:    actorID,
			Credential: credName,
			Scope: CredentialGrantScope{
				Cluster:  cluster,
				Instance: instance,
				Use:      CredentialUseOpaqueSecret,
			},
		})
		if err != nil {
			// Also allow opaque credentials granted with use=database so plugins
			// such as dosql can consume managed database credentials via 0600
			// DOOPS_CRED_FILE_<KEY> files without exposing plaintext payloads.
			if dbResolved, dbErr := h.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
				ActorID:    actorID,
				Credential: credName,
				Scope: CredentialGrantScope{
					Cluster:  cluster,
					Instance: instance,
					Use:      CredentialUseDatabase,
				},
			}); dbErr == nil {
				resolved, err = dbResolved, nil
			}
		}
		if err != nil {
			rollback(credentialOperationErrorCategory(err))
			return nil, nil, err
		}
		if resolved.Resource.Type != CredentialTypeOpaque {
			rollback("credential_type_unsupported")
			return nil, nil, errors.New("credential_type_unsupported: skill_exec only accepts opaque credentials (opaqueSecret or database)")
		}
		if resolved.Grant.Scope.Use != CredentialUseOpaqueSecret && resolved.Grant.Scope.Use != CredentialUseDatabase {
			rollback("credential_grant_denied")
			return nil, nil, ErrCredentialGrantDenied
		}

		scope := normalizeCredentialGrantScope(resolved.Grant.Scope)
		scope.Use = resolved.Grant.Scope.Use
		targetAudit := credentialTargetAudit(scope, resolved.Grant.ID)
		auditID, auditErr := h.credentialStore.StartAudit(AuditEvent{
			Cluster:        targetAudit.Cluster,
			Instance:       targetAudit.Instance,
			CredentialID:   resolved.Resource.ID,
			VersionID:      resolved.Version.ID,
			GrantID:        resolved.Grant.ID,
			Scope:          targetAudit.Scope,
			CorrelationID:  "skillexec_" + randomHex(12),
			Action:         ActionCredentialUse,
			Session:        sessionID,
			CommandSummary: summary,
			StartedAt:      time.Now().UTC(),
		}.withAuth(auth))
		if auditErr != nil {
			rollback("credential_audit_unavailable")
			return nil, nil, ErrCredentialAuditUnavailable
		}

		ref := CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
		mat, req, matErr := h.materializeCredentialVersion(
			ctx, cluster, instance, sessionID,
			resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
			materializeRuntimeEnvOnly,
		)
		if matErr != nil {
			_ = h.credentialStore.FinishAudit(auditID, AuditFinish{
				Status:  "error",
				Scope:   targetAudit.Scope,
				Error:   credentialOperationErrorCategory(matErr),
				EndedAt: time.Now().UTC(),
			})
			rollback(credentialOperationErrorCategory(matErr))
			if scope.Use == CredentialUseDatabase && strings.Contains(matErr.Error(), "runtime_opaque_context_invalid") {
				return nil, nil, fmt.Errorf("%w: target Agent does not yet accept use=database runtime opaque credentials; upgrade target Agent to >= v0.3.318", matErr)
			}
			return nil, nil, matErr
		}
		if mat.ContextKind != runtimeOpaqueContextKind || !validRuntimeOpaqueEnvPath(mat.ContextSocket) {
			_ = h.cleanupRuntimeOpaqueVersion(context.Background(), req)
			_ = h.credentialStore.FinishAudit(auditID, AuditFinish{
				Status:  "error",
				Scope:   targetAudit.Scope,
				Error:   "runtime_opaque_materialization_invalid",
				EndedAt: time.Now().UTC(),
			})
			rollback("runtime_opaque_materialization_invalid")
			return nil, nil, errors.New("runtime_opaque_materialization_invalid")
		}

		leaseID := "oplease_" + randomHex(12)
		entries = append(entries, activeOpaqueLeaseEntry{
			LeaseID:         leaseID,
			AgentKey:        agentKey,
			AuditID:         auditID,
			Request:         req,
			ResourceVersion: mat.ResourceVersion,
			Digest:          mat.Digest,
			CreatedAt:       time.Now().UTC(),
		})
		descriptors = append(descriptors, gatewayOpaqueLeaseDescriptor{
			LeaseID:         leaseID,
			EnvKey:          envKey,
			CredentialName:  resolved.Resource.Name,
			CredentialID:    resolved.Resource.ID,
			GrantID:         resolved.Grant.ID,
			VersionID:       resolved.Version.ID,
			Namespace:       scope.Namespace,
			FilePath:        mat.ContextSocket,
			Digest:          mat.Digest,
			ResourceVersion: mat.ResourceVersion,
		})
	}
	return descriptors, entries, nil
}

func releaseOpaqueCredentialEntries(h *GatewayHub, entries []activeOpaqueLeaseEntry, status, errText string) {
	if h == nil {
		return
	}
	if status == "" {
		status = "success"
	}
	for _, entry := range entries {
		cleanCtx, cancel := context.WithTimeout(withoutReconnectWait(context.Background()), 10*time.Second)
		if h.cleanupRuntimeOpaqueVersion(cleanCtx, entry.Request) == nil && h.credentialStore != nil {
			_ = h.credentialStore.MarkCredentialMaterializationCleaned(entry.Request)
		}
		cancel()
		if h.credentialStore != nil && entry.AuditID > 0 {
			_ = h.credentialStore.FinishAudit(entry.AuditID, AuditFinish{
				Status:          status,
				Scope:           credentialTargetAudit(entry.Request.Scope, entry.Request.GrantID).Scope,
				ResourceVersion: entry.ResourceVersion,
				Digest:          entry.Digest,
				Error:           sanitizeSecretText(errText),
				EndedAt:         time.Now().UTC(),
			})
		}
	}
}

func handleGatewayOpaqueAcquireReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayOpaqueAcquireParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32602, Message: "invalid opaque_acquire params"},
		})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32001, Message: "skill_exec_unauthorized"},
		})
		return
	}
	cluster, instance, hasSep := strings.Cut(agent.Key, "/")
	if !hasSep || cluster == "" || instance == "" {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32603, Message: "invalid_agent_identity"},
		})
		return
	}
	summary := fmt.Sprintf("skill_exec %s/%s", strings.TrimSpace(params.Skill), strings.TrimSpace(params.Script))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	descriptors, entries, err := acquireOpaqueCredentialLeases(
		ctx, h, auth, cluster, instance, strings.TrimSpace(params.SessionID), summary, params.Credentials,
	)
	if err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32003, Message: err.Error()},
		})
		return
	}
	activeOpaqueLeases.Lock()
	// Sweep stale leases older than 30 minutes to prevent unbounded growth.
	cutoff := time.Now().UTC().Add(-30 * time.Minute)
	for k, v := range activeOpaqueLeases.byID {
		if v.CreatedAt.Before(cutoff) {
			delete(activeOpaqueLeases.byID, k)
		}
	}
	for _, entry := range entries {
		activeOpaqueLeases.byID[entry.LeaseID] = entry
	}
	activeOpaqueLeases.Unlock()

	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  gatewayOpaqueAcquireResult{Leases: descriptors},
	})
}

func handleGatewayOpaqueReleaseReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayOpaqueReleaseParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &api.RPCError{Code: -32602, Message: "invalid opaque_release params"},
		})
		return
	}
	var matched []activeOpaqueLeaseEntry
	activeOpaqueLeases.Lock()
	for _, lid := range params.LeaseIDs {
		if entry, ok := activeOpaqueLeases.byID[lid]; ok && entry.AgentKey == agent.Key {
			matched = append(matched, entry)
			delete(activeOpaqueLeases.byID, lid)
		}
	}
	activeOpaqueLeases.Unlock()

	releaseOpaqueCredentialEntries(h, matched, params.Status, params.Error)
	_ = agent.writeJSON(api.JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  map[string]any{"released": len(matched)},
	})
}

// ── Agent Internal Tool Handler (for Gateway HTTP / CLI `doops skill run`) ──

const envRequireSkillApplyFlag = "DOOPS_REQUIRE_SKILL_APPLY_FLAG"

func requireSkillApplyFlag() bool {
	return strings.TrimSpace(os.Getenv(envRequireSkillApplyFlag)) == "1"
}

type internalSkillExecToolParams struct {
	skillExecRequest
	Apply     *bool                        `json:"apply,omitempty"`
	CredFiles map[string]string            `json:"cred_files,omitempty"`
	UsedCreds []skillExecCredentialRefUsed `json:"used_creds,omitempty"`
	SystemEnv map[string]string            `json:"system_env,omitempty"`
}

func handleToolSkillExec(gw *Gateway, call toolInvocation) {
	var params internalSkillExecToolParams
	if err := json.Unmarshal(call.args, &params); err != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32602, "invalid skill_exec params"))
		return
	}
	defer func() {
		for _, path := range params.CredFiles {
			if validRuntimeOpaqueEnvPath(path) {
				shredRuntimeOpaqueDir(path, filepath.Dir(path))
			}
		}
	}()
	if params.SystemEnv["DOOPS_RUN_ID"] == "" && isApplyOnlySkillScript(gw.skillsRootDir(), params.Skill, params.Script) {
		explicitlyFalse := params.Apply != nil && !*params.Apply
		omittedAndRequired := params.Apply == nil && requireSkillApplyFlag()
		if explicitlyFalse || omittedAndRequired {
			call.writeJSON(buildErrorResponse(call.reqID, -32003, "skill_exec_apply_required: script requires --apply"))
			return
		}
	}
	resp, err := executeSkillScriptWithOpaqueFilesAndSystemEnv(
		call.ctx,
		gw.skillsRootDir(),
		params.skillExecRequest,
		params.CredFiles,
		params.UsedCreds,
		params.SystemEnv,
	)
	if err != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32603, sanitizeSecretText(err.Error())))
		return
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32603, "failed to encode skill_exec response"))
		return
	}
	reply := buildSuccessResponse(call.reqID, string(encoded))
	if params.SystemEnv["DOOPS_RUN_ID"] != "" {
		frame, err := json.Marshal(reply)
		if err != nil || int64(len(frame)) > monitorSkillOutputLimit() {
			call.writeJSON(buildErrorResponse(call.reqID, -32603, "inspection_skill_output_too_large"))
			return
		}
	}
	call.writeJSON(reply)
}
