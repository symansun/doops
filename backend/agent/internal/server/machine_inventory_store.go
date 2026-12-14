package server

import (
	"encoding/json"

	"math"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type machineInventoryInput struct {
	Tags        []string `json:"tags"`
	AssetID     string   `json:"asset_id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Address     string   `json:"address"`
	CPUCount    *int64   `json:"cpu_count"`
	MemoryGiB   *float64 `json:"memory_gib"`
	DiskGiB     *float64 `json:"disk_gib"`
	HostAssetID string   `json:"host_asset_id,omitempty"`
	Cluster     string   `json:"cluster"`
	Instance    string   `json:"instance"`
	CreatedAt   string   `json:"created_at,omitempty"`
}

type inventoryMachine struct {
	machineInventoryInput
	Revision      int64                        `json:"revision"`
	TargetStatus  string                       `json:"target_status"`
	LastSeen      string                       `json:"last_seen,omitempty"`
	LastSampleMs  *int64                       `json:"last_sample_ms,omitempty"`
	LoginAccounts json.RawMessage              `json:"login_accounts,omitempty"`
	SSHCredential *machineSSHCredentialBinding `json:"ssh_credential,omitempty"`
}

var machineAssetID = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]{0,127}$`)
var machineSecretMarker = regexp.MustCompile(`(?i)\b(?:dgw_user_|dga_aen_|sk-[a-zA-Z0-9_-]{16,}|(?:password|token|api[_-]?key|secret|client-key-data|client-certificate-data)\s*[:=])`)

func inventoryMetadata(value string) bool {
	return !machineSecretMarker.MatchString(value) && !credentialScalarContainsInlineMaterial(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func safeMachineID(id string) bool { return machineAssetID.MatchString(id) && inventoryMetadata(id) }

func normalizeMachineCreatedAt(raw string) (string, *machineInventoryProblem) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	invalid := &machineInventoryProblem{http.StatusBadRequest, "invalid_created_at", "created_at must be a YYYY-MM-DD date or RFC3339 timestamp"}
	if len(s) > 64 || !inventoryMetadata(s) {
		return "", invalid
	}
	if len(s) == len("2006-01-02") {
		t, err := time.Parse("2006-01-02", s)
		if err != nil || t.Year() < 1970 || t.Year() > 9999 {
			return "", invalid
		}
		return t.UTC().Format(time.RFC3339), nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() < 1970 || t.Year() > 9999 {
		return "", invalid
	}
	return t.UTC().Format(time.RFC3339), nil
}

func (m machineInventoryInput) validate() *machineInventoryProblem {
	if _, issue := normalizeMachineCreatedAt(m.CreatedAt); issue != nil {
		return issue
	}
	switch {
	case !safeMachineID(m.AssetID):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_asset_id", "asset_id must be a 1–128 character identifier using letters, digits, dots, underscores or hyphens"}
	case strings.TrimSpace(m.Name) == "" || len(m.Name) > 256 || !inventoryMetadata(m.Name):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_name", "name must be a short display name without credential material"}
	case m.Kind != "physical" && m.Kind != "vm":
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_kind", "kind must be physical or vm"}
	case m.Address != "" && (len(m.Address) > 254 || !inventoryMetadata(m.Address) || (net.ParseIP(m.Address) == nil && !managedHelmHostnamePattern.MatchString(strings.TrimSuffix(m.Address, ".")))):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_address", "address must be an IP address or hostname"}
	case m.CPUCount != nil && *m.CPUCount <= 0:
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_cpu_count", "cpu_count must be a positive integer"}
	case !validInventoryCapacity(m.MemoryGiB):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_memory_gib", "memory_gib must be a finite positive number"}
	case !validInventoryCapacity(m.DiskGiB):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_disk_gib", "disk_gib must be a finite positive number"}
	case m.HostAssetID != "" && (m.Kind != "vm" || m.HostAssetID == m.AssetID || !safeMachineID(m.HostAssetID)):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_host_asset_id", "host_asset_id must reference another physical machine and is only allowed for a VM"}
	case (m.Cluster == "") != (m.Instance == ""):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_target", "cluster and instance must be provided together"}
	case m.Cluster == "*" || m.Instance == "*" || !inventoryMetadata(m.Cluster) || !inventoryMetadata(m.Instance):
		return &machineInventoryProblem{http.StatusBadRequest, "invalid_target", "cluster and instance must identify a registered target"}
	}
	return nil
}

// Tags have no authorization meaning. Constrain their shape so they are safe
// metadata in a model-facing list, not connection strings or instructions.
// Supports flat labels ("qa") and single key=value pairs ("院系=计算机", "env=prod").
var machineTagPattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{M}\p{N}._-]*(?:=[\p{L}\p{N}][\p{L}\p{M}\p{N}._-]*)?$`)

func normalizeMachineTags(raw []string) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	invalid := machineBadRequest("invalid_tags", "最多 20 个标签，每个限 32 字，支持标签或 key=value，使用文字、数字、点、横线或下划线，不含凭据")
	if len(raw) > 20 {
		return nil, invalid
	}
	tags := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, s := range raw {
		s = strings.ToLower(strings.TrimSpace(s))
		if utf8.RuneCountInString(s) > 32 || !machineTagPattern.MatchString(s) || !inventoryMetadata(s) {
			return nil, invalid
		}
		if !seen[s] {
			tags = append(tags, s)
			seen[s] = true
		}
	}
	sort.Strings(tags)
	return tags, nil
}

func validInventoryCapacity(n *float64) bool { return n == nil || (*n > 0 && !math.IsInf(*n, 0)) }

// normalizeLoginAccounts returns the account array sorted by username. MySQL
// aggregates without ORDER BY, so the array arrives in an arbitrary order; the
// JSON object field order is the struct's, which matches the json_object()
// spelling both dialects emit.
func normalizeLoginAccounts(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var accounts []struct {
		Username     string `json:"username"`
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(raw, &accounts); err != nil {
		return raw
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Username < accounts[j].Username })
	out, err := json.Marshal(accounts)
	if err != nil {
		return raw
	}
	return out
}
