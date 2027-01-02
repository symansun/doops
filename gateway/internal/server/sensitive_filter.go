package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"

	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
)

const (
	sensitiveScopeAll     = "all"
	sensitiveScopePrompt  = "prompt"
	sensitiveScopeCommand = "command"

	sensitiveFilterVersion  = 1
	sensitiveRuleLimit      = 500
	sensitiveWhitelistLimit = 500
	sensitiveTextMaxRunes   = 128
	sensitiveNameMaxBytes   = 128
)

var (
	errSensitiveRuleNotFound      = errors.New("sensitive rule not found")
	errSensitiveRuleLimit         = errors.New("sensitive rule limit reached")
	errSensitiveWhitelistNotFound = errors.New("sensitive whitelist entry not found")
	errSensitiveWhitelistExists   = errors.New("sensitive whitelist entry already exists")
	errSensitiveWhitelistLimit    = errors.New("sensitive whitelist limit reached")
	errSensitiveStorage           = errors.New("sensitive filter storage is unavailable")
	errSensitiveInvalid           = errors.New("invalid sensitive filter input")
)

// SensitiveRule is one administrator-managed match rule. Scope decides which
// user-provided text it applies to; the same engine serves prompts and commands.
type SensitiveRule struct {
	ID        string    `json:"id" bson:"id"`
	Text      string    `json:"text" bson:"text"`
	Scope     string    `json:"scope" bson:"scope"`
	Enabled   bool      `json:"enabled" bson:"enabled"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time `json:"updated_at" bson:"updated_at"`

	// match is the normalized form used for matching. It is never serialized.
	match string
}

// SensitiveWhitelistEntry exempts a user or a whole target from the filter.
// An empty Instance on a target entry means every instance in that cluster.
type SensitiveWhitelistEntry struct {
	Kind      string    `json:"kind" bson:"kind"`
	UserID    string    `json:"user_id,omitempty" bson:"user_id,omitempty"`
	Cluster   string    `json:"cluster,omitempty" bson:"cluster,omitempty"`
	Instance  string    `json:"instance,omitempty" bson:"instance,omitempty"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
}

type SensitiveFilterView struct {
	Revision     uint64                     `json:"revision,omitempty" bson:"revision,omitempty"`
	Digest       string                     `json:"digest,omitempty" bson:"digest,omitempty"`
	Enabled      bool                       `json:"enabled" bson:"enabled"`
	Rules        []SensitiveRule            `json:"rules" bson:"rules"`
	Whitelist    []SensitiveWhitelistEntry  `json:"whitelist" bson:"whitelist"`
	GuardToggles map[string]bool            `json:"guard_toggles" bson:"guard_toggles,omitempty"`
	GuardRules   []dispatcher.GuardRuleMeta `json:"guard_rules,omitempty" bson:"-"`
}

type SensitiveRuleInput struct {
	Text  string `json:"text"`
	Scope string `json:"scope"`
}

type SensitiveWhitelistInput struct {
	Kind     string `json:"kind"`
	UserID   string `json:"user_id"`
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}

type sensitiveFilterFile struct {
	Version   int                       `json:"version"`
	Enabled   bool                      `json:"enabled"`
	Rules     []SensitiveRule           `json:"rules"`
	Whitelist []SensitiveWhitelistEntry `json:"whitelist"`
}

// ListSensitiveFilter returns a snapshot for the admin console.

// Enabled is the global switch. New installations default to
// off, so upgrading never starts blocking prompts or commands until an
// administrator explicitly turns the filter on.

// AddSensitiveRules validates the whole batch before changing anything. Exact
// duplicates (case-insensitive text plus scope) are reported as skipped.

// MatchSensitiveText returns the first matching rule ID. A whitelisted user or
// target always wins. A damaged filter file is logged and treated as empty so a
// moderation setting cannot take the Gateway's AI and shell paths offline.

type sensitiveFilterSegment struct {
	text  string
	scope string
}

// sensitiveFilterSegmentsForTool extracts only user-originated text from a
// client tool call. Structured tools and internal calls are outside this
// boundary.
func sensitiveFilterSegmentsForTool(tool string, arguments json.RawMessage) []sensitiveFilterSegment {
	switch tool {
	case "doops_agent_prompt":
		var params api.AgentPromptParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		if strings.TrimSpace(params.Instruction) == "" {
			return nil
		}
		return []sensitiveFilterSegment{{text: params.Instruction, scope: sensitiveScopePrompt}}
	case "doops_shell", "doops_bg":
		var params api.ShellParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		return []sensitiveFilterSegment{{text: params.Command, scope: sensitiveScopeCommand}}
	case "doops_ssh":
		var params api.SSHParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		return []sensitiveFilterSegment{{text: strings.Join(params.Command, " "), scope: sensitiveScopeCommand}}
	case "doops_k8s":
		var params api.K8SParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		cmdText := syntheticK8SCommandForPolicy(params)
		if cmdText == "" {
			return nil
		}
		return []sensitiveFilterSegment{{text: cmdText, scope: sensitiveScopeCommand}}
	case "doops_terminal":
		var params agentserver.TerminalToolParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		if strings.ToLower(strings.TrimSpace(params.Op)) != "input" ||
			strings.ToLower(strings.TrimSpace(params.Source)) != agentserver.TerminalInputSourceAISuggestion {
			return nil
		}
		decoded, err := base64.StdEncoding.DecodeString(params.Data)
		if err != nil {
			return nil
		}
		cmdText := agentserver.NormalizeTerminalSuggestionCommand(decoded)
		if cmdText == "" {
			return nil
		}
		return []sensitiveFilterSegment{{text: cmdText, scope: sensitiveScopeCommand}}
	default:
		return nil
	}
}

func normalizeSensitiveRule(rule *SensitiveRule, now time.Time) bool {
	rule.ID = strings.TrimSpace(rule.ID)
	rawText := strings.TrimSpace(rule.Text)
	if rawText == "" || !validSensitiveText(rawText) {
		return false
	}
	rule.Text = strings.Join(strings.Fields(rawText), " ")
	rule.Scope = normalizeSensitiveScope(rule.Scope)
	if rule.Text == "" || rule.Scope == "" || utf8.RuneCountInString(rule.Text) > sensitiveTextMaxRunes {
		return false
	}
	if rule.ID == "" {
		rule.ID = "sw_" + agentserver.RandomHex(10)
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}
	if rule.UpdatedAt.IsZero() {
		rule.UpdatedAt = rule.CreatedAt
	}
	rule.match = normalizeSensitiveMatchText(rule.Text)
	return true
}

func normalizeSensitiveScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", sensitiveScopeAll:
		return sensitiveScopeAll
	case sensitiveScopePrompt:
		return sensitiveScopePrompt
	case sensitiveScopeCommand:
		return sensitiveScopeCommand
	default:
		return ""
	}
}

func validSensitiveText(text string) bool {
	for _, char := range text {
		if char == '\r' || char == '\n' || char == '\t' || unicode.IsControl(char) {
			return false
		}
	}
	return true
}

func validSensitiveWhitelistEntry(entry SensitiveWhitelistEntry) bool {
	switch entry.Kind {
	case "user":
		return validSensitiveName(entry.UserID) && entry.Cluster == "" && entry.Instance == ""
	case "target":
		return entry.UserID == "" && validSensitiveName(entry.Cluster) &&
			(entry.Instance == "" || validSensitiveName(entry.Instance))
	default:
		return false
	}
}

func validSensitiveName(value string) bool {
	if value == "" || len(value) > sensitiveNameMaxBytes || strings.TrimSpace(value) != value {
		return false
	}
	for _, char := range value {
		if unicode.IsSpace(char) || unicode.IsControl(char) {
			return false
		}
	}
	return true
}

func sensitiveRuleKey(text, scope string) string {
	return normalizeSensitiveMatchText(text) + "\x00" + scope
}

func sensitiveWhitelistKey(kind, userID, cluster, instance string) string {
	return kind + "\x00" + userID + "\x00" + cluster + "\x00" + instance
}

func sensitiveScopeMatches(ruleScope, wanted string) bool {
	return ruleScope == sensitiveScopeAll || ruleScope == wanted
}

func normalizeSensitiveMatchText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// syntheticK8SCommandForPolicy turns structured doops_k8s parameters into a
// canonical kubectl/helm command string so Gateway guard toggles (such as
// deny_k8s_secret_read / deny_k8s_mutation_in_readonly) and command-scope
// sensitive rules apply consistently without touching malformed/non-structured args.
func syntheticK8SCommandForPolicy(params api.K8SParams) string {
	op := strings.ToLower(strings.TrimSpace(params.Operation))
	if op == "" {
		return ""
	}
	kind := strings.ToLower(strings.TrimSpace(params.Kind))
	name := strings.TrimSpace(params.Name)
	resource := strings.TrimSpace(params.Resource)
	ns := strings.TrimSpace(params.Namespace)

	var parts []string
	switch op {
	case "helm-list":
		parts = []string{"helm", "list"}
	case "helm-history":
		parts = []string{"helm", "history", name}
	case "helm-status":
		parts = []string{"helm", "status", name}
	case "helm-values":
		parts = []string{"helm", "get", "values", name}
	case "delete-pod":
		parts = []string{"kubectl", "delete", "pod", name}
	case "rollout-restart":
		parts = []string{"kubectl", "rollout", "restart", resource}
	case "rollout-status":
		parts = []string{"kubectl", "rollout", "status", resource}
	case "configmap-keys":
		parts = []string{"kubectl", "get", "configmaps", name}
	default:
		parts = []string{"kubectl", op}
		if kind != "" {
			parts = append(parts, kind)
		}
		if resource != "" {
			parts = append(parts, resource)
		}
		if name != "" {
			parts = append(parts, name)
		}
	}
	if ns != "" {
		parts = append(parts, "--namespace", ns)
	} else if params.AllNamespaces {
		parts = append(parts, "--all-namespaces")
	}
	if container := strings.TrimSpace(params.Container); container != "" {
		parts = append(parts, "--container", container)
	}
	if out := strings.TrimSpace(params.Output); out != "" {
		parts = append(parts, "--output", out)
	}
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			cleaned = append(cleaned, strings.TrimSpace(p))
		}
	}
	return strings.Join(cleaned, " ")
}
