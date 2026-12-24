package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"

	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
	"github.com/user/doops/agent/internal/dispatcher"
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

type sensitiveFilterState struct {
	file sensitiveFilterFile
}

// ListSensitiveFilter returns a snapshot for the admin console.

// SetSensitiveFilterEnabled is the global switch. New installations default to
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
// boundary. A dosql prompt carries SQL outside its instruction, so that SQL is
// treated as command text instead of bypassing the filter.
func sensitiveFilterSegmentsForTool(tool string, arguments json.RawMessage) []sensitiveFilterSegment {
	switch tool {
	case "doops_agent_prompt":
		var params api.AgentPromptParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		segments := make([]sensitiveFilterSegment, 0, 3)
		if strings.TrimSpace(params.Instruction) != "" {
			segments = append(segments, sensitiveFilterSegment{text: params.Instruction, scope: sensitiveScopePrompt})
		}
		for _, sql := range []string{params.SQL, params.SQLVerification} {
			if strings.TrimSpace(sql) != "" {
				segments = append(segments, sensitiveFilterSegment{text: sql, scope: sensitiveScopeCommand})
			}
		}
		return segments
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
	case "doops_terminal":
		var params terminalToolParams
		if json.Unmarshal(arguments, &params) != nil {
			return nil
		}
		if strings.ToLower(strings.TrimSpace(params.Op)) != "input" ||
			strings.ToLower(strings.TrimSpace(params.Source)) != terminalInputSourceAISuggestion {
			return nil
		}
		decoded, err := base64.StdEncoding.DecodeString(params.Data)
		if err != nil {
			return nil
		}
		cmdText := normalizeTerminalSuggestionCommand(decoded)
		if cmdText == "" {
			return nil
		}
		return []sensitiveFilterSegment{{text: cmdText, scope: sensitiveScopeCommand}}
	default:
		return nil
	}
}

func normalizeSensitiveFilter(file *sensitiveFilterFile) {
	now := time.Now().UTC()
	rules := make([]SensitiveRule, 0, len(file.Rules))
	seen := make(map[string]bool, len(file.Rules))
	for _, rule := range file.Rules {
		if !normalizeSensitiveRule(&rule, now) {
			continue
		}
		key := sensitiveRuleKey(rule.Text, rule.Scope)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(rules) >= sensitiveRuleLimit {
			break
		}
		rules = append(rules, rule)
	}
	sort.SliceStable(rules, func(left, right int) bool {
		return rules[left].CreatedAt.Before(rules[right].CreatedAt)
	})
	file.Rules = rules

	whitelist := make([]SensitiveWhitelistEntry, 0, len(file.Whitelist))
	whitelistSeen := make(map[string]bool, len(file.Whitelist))
	for _, entry := range file.Whitelist {
		entry.Kind = strings.ToLower(strings.TrimSpace(entry.Kind))
		entry.UserID = strings.TrimSpace(entry.UserID)
		entry.Cluster = strings.TrimSpace(entry.Cluster)
		entry.Instance = strings.TrimSpace(entry.Instance)
		if !validSensitiveWhitelistEntry(entry) {
			continue
		}
		key := sensitiveWhitelistKey(entry.Kind, entry.UserID, entry.Cluster, entry.Instance)
		if whitelistSeen[key] {
			continue
		}
		whitelistSeen[key] = true
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = now
		}
		if len(whitelist) >= sensitiveWhitelistLimit {
			break
		}
		whitelist = append(whitelist, entry)
	}
	file.Whitelist = whitelist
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
		rule.ID = "sw_" + randomHex(10)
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
