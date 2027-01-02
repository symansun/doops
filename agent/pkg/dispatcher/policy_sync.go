package dispatcher

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/user/doops/protocol/protocol"
)

// GuardSocketRequiredEnv instructs /app/doops-shell to fail closed if the
// Agent's local guard.sock Unix domain socket is unreachable. Set automatically
// on managed do-agent subprocesses; unset in standalone unit tests.
const GuardSocketRequiredEnv = "DOOPS_GUARD_SOCKET_REQUIRED"

// SensitiveCommandBlockedCategory is the stable public error code returned when
// a Gateway-configured sensitive rule denies a command. Rule text is never
// echoed back to callers.
const SensitiveCommandBlockedCategory = "sensitive_command_blocked"

const sensitiveCommandBlockedHint = "命令命中平台统一安全拦截规则，请调整后重试"

type compiledSensitiveRule struct {
	id         string
	normalized string
}

// CompiledGuardPolicy is an immutable, pre-compiled snapshot of Gateway's
// single source of truth interception policy. Hot-path command evaluation reads
// this snapshot with zero MongoDB calls, zero disk reads, and zero env lookups.
type CompiledGuardPolicy struct {
	Revision          uint64
	Digest            string
	Policy            GuardPolicy
	SensitiveEnabled  bool
	TargetWhitelisted bool
	WhitelistedUsers  map[string]struct{}
	CommandRules      []compiledSensitiveRule
}

// NormalizeSensitiveMatchText matches Gateway's whitespace-folded lowercase
// substring matching semantics.
func NormalizeSensitiveMatchText(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.Join(fields, " "))
}

// CompileGuardPolicySnapshot compiles a Gateway GuardPolicySnapshot into an
// immutable runtime evaluator.
func CompileGuardPolicySnapshot(snap protocol.GuardPolicySnapshot) (*CompiledGuardPolicy, error) {
	if snap.Revision == 0 {
		return nil, errors.New("guard policy snapshot revision must be > 0")
	}
	compiled := &CompiledGuardPolicy{
		Revision:          snap.Revision,
		Digest:            strings.TrimSpace(snap.Digest),
		Policy:            GuardPolicy(NormalizedGuardPolicy(snap.GuardToggles)),
		SensitiveEnabled:  snap.SensitiveEnabled,
		TargetWhitelisted: snap.TargetWhitelisted,
		WhitelistedUsers:  make(map[string]struct{}, len(snap.WhitelistedUserIDs)),
	}
	for _, uid := range snap.WhitelistedUserIDs {
		if trimmed := strings.TrimSpace(uid); trimmed != "" {
			compiled.WhitelistedUsers[trimmed] = struct{}{}
		}
	}
	for _, r := range snap.Rules {
		if !r.Enabled {
			continue
		}
		scope := strings.ToLower(strings.TrimSpace(r.Scope))
		if scope != "" && scope != "all" && scope != "command" {
			continue
		}
		norm := NormalizeSensitiveMatchText(r.Pattern)
		if norm == "" {
			continue
		}
		compiled.CommandRules = append(compiled.CommandRules, compiledSensitiveRule{
			id:         strings.TrimSpace(r.ID),
			normalized: norm,
		})
	}
	return compiled, nil
}

// MatchSensitiveCommand checks whether command hits any enabled command-scope
// sensitive rule when not exempt via target or user whitelist.
func (c *CompiledGuardPolicy) MatchSensitiveCommand(command, userID string) (string, bool) {
	if c == nil || !c.SensitiveEnabled || c.TargetWhitelisted || len(c.CommandRules) == 0 {
		return "", false
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		if _, exempt := c.WhitelistedUsers[uid]; exempt {
			return "", false
		}
	}
	haystack := NormalizeSensitiveMatchText(command)
	if haystack == "" {
		return "", false
	}
	for _, r := range c.CommandRules {
		if strings.Contains(haystack, r.normalized) {
			return r.id, true
		}
	}
	return "", false
}

var (
	syncedGuardPolicy        atomic.Pointer[CompiledGuardPolicy]
	legacyGuardEnvWarnOnce   sync.Once
	guardSessionMu           sync.RWMutex
	guardSessionUserMap      = map[string]string{}
	guardDenialReporterMu    sync.RWMutex
	guardDenialReporterFn    func(sessionID, cwd, command, rule, errMsg string)
)

// ApplySyncedPolicy installs a Gateway-pushed policy snapshot as the sole
// active guard policy for this Agent process.
func ApplySyncedPolicy(snap protocol.GuardPolicySnapshot) (*CompiledGuardPolicy, error) {
	compiled, err := CompileGuardPolicySnapshot(snap)
	if err != nil {
		return nil, err
	}
	syncedGuardPolicy.Store(compiled)
	logLegacyGuardEnvDeprecationOnce(compiled.Revision)
	return compiled, nil
}

// CurrentSyncedPolicy returns the active Gateway-synced policy snapshot, or nil
// before the first sync (standalone or pre-connect boot).
func CurrentSyncedPolicy() *CompiledGuardPolicy {
	return syncedGuardPolicy.Load()
}

// ClearSyncedPolicy resets the synced policy pointer (for tests).
func ClearSyncedPolicy() {
	syncedGuardPolicy.Store(nil)
}

// EffectiveGuardPolicy returns the Gateway-synced guard toggles when connected
// and synced, falling back to GuardPolicyFromEnv() only before first sync or
// in standalone unit tests.
func EffectiveGuardPolicy() GuardPolicy {
	if cur := syncedGuardPolicy.Load(); cur != nil {
		return cur.Policy
	}
	return GuardPolicyFromEnv()
}

func logLegacyGuardEnvDeprecationOnce(revision uint64) {
	legacyGuardEnvWarnOnce.Do(func() {
		var set []string
		for _, envName := range []string{
			EnabledGuardsEnv,
			DisabledGuardsEnv,
			K8SReadOnlyEnv,
			AgentSelfInstallGuardEnv,
			RulesEnv,
			PolicyEnv,
		} {
			if strings.TrimSpace(os.Getenv(envName)) != "" {
				set = append(set, envName)
			}
		}
		if len(set) > 0 {
			log.Printf("[guard-policy] Gateway policy rev=%d is authoritative; deprecated Agent-local guard env(s) ignored for toggles: %s",
				revision, strings.Join(set, ", "))
		}
	})
}

// BindGuardSession associates an active DoOps session with its Gateway-verified
// user ID so guard.sock evaluates per-user sensitive-rule whitelists accurately.
func BindGuardSession(sessionID, userID string) {
	sessionID = strings.TrimSpace(sessionID)
	userID = strings.TrimSpace(userID)
	if sessionID == "" {
		return
	}
	guardSessionMu.Lock()
	if userID == "" {
		delete(guardSessionUserMap, sessionID)
	} else {
		guardSessionUserMap[sessionID] = userID
	}
	guardSessionMu.Unlock()
}

// UnbindGuardSession removes a session's user binding when the session ends.
func UnbindGuardSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	guardSessionMu.Lock()
	delete(guardSessionUserMap, sessionID)
	guardSessionMu.Unlock()
}

func guardSessionUserID(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	guardSessionMu.RLock()
	uid := guardSessionUserMap[sessionID]
	guardSessionMu.RUnlock()
	return uid
}

// SetGuardDenialReporter registers a callback fired whenever guard.sock denies
// a subprocess command so doops-agent can immediately report a blocked audit
// event to Gateway.
func SetGuardDenialReporter(fn func(sessionID, cwd, command, rule, errMsg string)) {
	guardDenialReporterMu.Lock()
	guardDenialReporterFn = fn
	guardDenialReporterMu.Unlock()
}

func notifyGuardDenial(sessionID, cwd, command, rule, errMsg string) {
	guardDenialReporterMu.RLock()
	fn := guardDenialReporterFn
	guardDenialReporterMu.RUnlock()
	if fn != nil {
		fn(sessionID, cwd, command, rule, errMsg)
	}
}

// CheckCommandWithContext evaluates command against the authoritative policy
// (Gateway-synced snapshot if present, otherwise env fallback), respecting
// session self-install confirmation and per-user/target whitelists.
func CheckCommandWithContext(command, cwd, sessionID, userID string, sessionConfirmed bool) error {
	compiled := syncedGuardPolicy.Load()
	policy := GuardPolicyFromEnv()
	if compiled != nil {
		policy = compiled.Policy
	}
	if !sessionConfirmed && policy.Enabled(RuleAgentSelfInstallConfirm) {
		if sessionID != "" && IsAgentSelfInstallConfirmedForSession(sessionID) {
			sessionConfirmed = true
		} else if cwd != "" && IsAgentSelfInstallConfirmedForCWD(cwd) {
			sessionConfirmed = true
		}
	}
	if err := checkWithPolicyOpts(command, policy, sessionConfirmed); err != nil {
		return err
	}
	if compiled != nil {
		if _, blocked := compiled.MatchSensitiveCommand(command, userID); blocked {
			return &BlockedError{
				Rule: SensitiveCommandBlockedCategory,
				Hint: sensitiveCommandBlockedHint,
			}
		}
	}
	return nil
}

// CheckArgvWithContext evaluates a direct argv execution (no shell in between)
// against the authoritative policy.
func CheckArgvWithContext(name string, args []string, cwd, sessionID, userID string, sessionConfirmed bool) error {
	policy := EffectiveGuardPolicy()
	if err := checkArgvWithPolicy(policy, name, args...); err != nil {
		return err
	}
	words := []string{name}
	for _, arg := range args {
		if !plainArgument.MatchString(arg) {
			arg = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		}
		words = append(words, arg)
	}
	return CheckCommandWithContext(strings.Join(words, " "), cwd, sessionID, userID, sessionConfirmed)
}

// StartGuardSocket eagerly starts the Agent's read-only 0600 guard.sock Unix
// domain socket so /app/doops-shell subprocesses always evaluate against the
// Agent's in-memory Gateway-synced policy without writing sensitive rules to disk.
func StartGuardSocket() error {
	return ensureSelfInstallGuardSocket()
}

// GuardSocketRequest is the JSON IPC payload spoken over guard.sock.
type GuardSocketRequest struct {
	Op        string   `json:"op"`                   // check | self_install_status
	Kind      string   `json:"kind,omitempty"`       // shell | argv
	Command   string   `json:"command,omitempty"`    // for kind=shell
	Argv      []string `json:"argv,omitempty"`       // for kind=argv
	CWD       string   `json:"cwd,omitempty"`        // caller working directory
	SessionID string   `json:"session_id,omitempty"` // optional explicit session
}

// GuardSocketResponse is returned over guard.sock. It never includes raw
// sensitive-word rule patterns.
type GuardSocketResponse struct {
	Allowed   bool   `json:"allowed"`
	Confirmed bool   `json:"confirmed,omitempty"`
	Rule      string `json:"rule,omitempty"`
	Hint      string `json:"hint,omitempty"`
	Error     string `json:"error,omitempty"`
	Revision  uint64 `json:"revision,omitempty"`
}

func handleGuardSocketJSON(conn net.Conn, rawLine string) {
	var req GuardSocketRequest
	if err := json.Unmarshal([]byte(rawLine), &req); err != nil {
		writeGuardSocketJSON(conn, GuardSocketResponse{Allowed: false, Error: "invalid_guard_request"})
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" && strings.TrimSpace(req.CWD) != "" {
		sessionID = SessionIDFromWorkspaceCWD(req.CWD)
	}
	var confirmed bool
	if sessionID != "" {
		selfInstallGuardMu.RLock()
		_, confirmed = selfInstallConfirmedMap[sessionID]
		selfInstallGuardMu.RUnlock()
	}
	if req.Op == "self_install_status" {
		writeGuardSocketJSON(conn, GuardSocketResponse{Allowed: true, Confirmed: confirmed})
		return
	}
	if req.Op != "check" {
		writeGuardSocketJSON(conn, GuardSocketResponse{Allowed: false, Error: "unsupported_guard_op"})
		return
	}

	userID := guardSessionUserID(sessionID)
	var rev uint64
	if cur := syncedGuardPolicy.Load(); cur != nil {
		rev = cur.Revision
	}
	var checkErr error
	var cmdSummary string
	switch strings.ToLower(strings.TrimSpace(req.Kind)) {
	case "argv":
		if len(req.Argv) == 0 {
			writeGuardSocketJSON(conn, GuardSocketResponse{Allowed: false, Error: "empty_argv", Revision: rev})
			return
		}
		cmdSummary = strings.Join(req.Argv, " ")
		checkErr = CheckArgvWithContext(req.Argv[0], req.Argv[1:], req.CWD, sessionID, userID, confirmed)
	default:
		cmdSummary = req.Command
		checkErr = CheckCommandWithContext(req.Command, req.CWD, sessionID, userID, confirmed)
	}
	if checkErr != nil {
		resp := GuardSocketResponse{
			Allowed:  false,
			Error:    checkErr.Error(),
			Revision: rev,
		}
		var blocked *BlockedError
		if errors.As(checkErr, &blocked) {
			resp.Rule = blocked.Rule
			resp.Hint = blocked.Hint
		}
		notifyGuardDenial(sessionID, req.CWD, cmdSummary, resp.Rule, resp.Error)
		writeGuardSocketJSON(conn, resp)
		return
	}
	writeGuardSocketJSON(conn, GuardSocketResponse{Allowed: true, Revision: rev})
}

func writeGuardSocketJSON(conn net.Conn, resp GuardSocketResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(b, '\n'))
}

// QueryGuardSocketCheck queries doops-agent's in-memory guard policy via
// guard.sock. The second return value is false when the socket does not exist
// or cannot be reached (e.g. standalone CLI/unit-test execution).
func QueryGuardSocketCheck(req GuardSocketRequest) (GuardSocketResponse, bool) {
	req.Op = "check"
	conn, err := net.DialTimeout("unix", selfInstallSocketPath(), 500*time.Millisecond)
	if err != nil {
		return GuardSocketResponse{}, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1 * time.Second))
	payload, err := json.Marshal(req)
	if err != nil {
		return GuardSocketResponse{Allowed: false, Error: fmt.Sprintf("marshal guard request: %v", err)}, true
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return GuardSocketResponse{Allowed: false, Error: fmt.Sprintf("guard_socket_write_failed: %v", err)}, true
	}
	line, err := bufio.NewReaderSize(conn, 64*1024).ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return GuardSocketResponse{Allowed: false, Error: fmt.Sprintf("guard_socket_read_failed: %v", err)}, true
	}
	var resp GuardSocketResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		return GuardSocketResponse{Allowed: false, Error: fmt.Sprintf("guard_socket_invalid_response: %v", err)}, true
	}
	return resp, true
}
