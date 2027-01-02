package agentserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	AgentResourceSyncProtocol  = "targetManifestV1"
	AgentResourceObserveMethod = "agent/resources/observe"
	AgentResourceApplyMethod   = "agent/resources/apply"
	TargetManifestMaxBytes     = 256 << 10
	AgentObservationMaxBytes   = 2 << 20
)

var (
	ErrTargetManifestUnavailable = errors.New("target_manifest_unavailable")
	resourceIdentityToken        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
)

type AgentResourceObservation struct {
	Kind               string         `json:"kind"`
	Key                string         `json:"key"`
	Name               string         `json:"name"`
	Identity           string         `json:"identity,omitempty"`
	Count              int            `json:"count,omitempty"`
	Availability       string         `json:"availability,omitempty"`
	AvailabilityReason string         `json:"availability_reason,omitempty"`
	Attributes         map[string]any `json:"attributes,omitempty"`
}

type AgentResourceSnapshot struct {
	Mode                string                     `json:"mode"`
	KubernetesAvailable bool                       `json:"kubernetes_available"`
	Complete            []string                   `json:"complete"`
	Resources           []AgentResourceObservation `json:"resources"`
}

type TargetManifestTarget struct {
	Cluster             string `json:"cluster"`
	Instance            string `json:"instance"`
	Mode                string `json:"mode,omitempty"`
	KubernetesAvailable *bool  `json:"kubernetes_available,omitempty"`
}

type TargetManifestResource struct {
	Ref                string         `json:"ref"`
	Kind               string         `json:"kind"`
	Name               string         `json:"name"`
	State              string         `json:"state"`
	Source             []string       `json:"source"`
	ObservedAt         string         `json:"observed_at,omitempty"`
	Reason             string         `json:"reason,omitempty"`
	Availability       string         `json:"availability,omitempty"`
	AvailabilityReason string         `json:"availability_reason,omitempty"`
	CanRegister        bool           `json:"can_register,omitempty"`
	Count              int            `json:"count,omitempty"`
	CredentialType     string         `json:"credential_type,omitempty"`
	Uses               []string       `json:"uses,omitempty"`
	Attributes         map[string]any `json:"attributes,omitempty"`
}

type TargetManifest struct {
	Target      TargetManifestTarget     `json:"target"`
	Revision    uint64                   `json:"revision"`
	Digest      string                   `json:"digest"`
	GeneratedAt string                   `json:"generated_at"`
	Resources   []TargetManifestResource `json:"resources"`
	Counts      map[string]int           `json:"counts,omitempty"`
	Truncated   bool                     `json:"truncated,omitempty"`
}

func AgentResourceDigest(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:])
}

func (m TargetManifest) ContentDigest() string {
	m.Revision, m.Digest, m.GeneratedAt = 0, "", ""
	m.Resources = slices.Clone(m.Resources)
	for i := range m.Resources {
		m.Resources[i].ObservedAt = ""
	}
	return AgentResourceDigest(m)
}

func ValidAgentResourceMode(mode string) bool {
	return mode == "kubernetes" || mode == "docker" || mode == "linux"
}

func ValidObservationKind(kind string) bool {
	switch kind {
	case "machine", "cluster", "namespace", "container", "site", "database":
		return true
	default:
		return false
	}
}

// Credential creation accepts human-readable names. Keep the stored spelling, but
// never move inline secrets, connection strings or control characters into metadata.
var manifestSensitiveName = regexp.MustCompile(`(?i)@(?:tcp|unix)\(|\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis(?:s)?|sqlserver|mssql|oracle|amqps?)://|\bjdbc:[a-z0-9]+:|://[^/\s]+@|\b(?:pwd|passwd|password|token|api[_-]?key|secret|authorization|cookie)["']?\s*[:=]|\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+`)

func ValidManifestDisplayName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.ValidString(name) && InventoryMetadata(name) && !manifestSensitiveName.MatchString(name)
}

func validOptionalManifestDisplayName(name string) bool {
	return name == "" || ValidManifestDisplayName(name)
}

func ValidObservationToken(value string) bool {
	return resourceIdentityToken.MatchString(value) && InventoryMetadata(value)
}

func validObservationAvailability(value string) bool {
	switch value {
	case "", "endpoint_available", "endpoint_unavailable":
		return true
	default:
		return false
	}
}

// Only database probes have hierarchical keys: namespace/service/engine.
func validObservationKey(kind, key string) bool {
	if !strings.Contains(key, "/") {
		return ValidObservationToken(key)
	}
	parts := strings.Split(key, "/")
	return kind == "database" && len(key) <= 128 && len(parts) == 3 &&
		InventoryNamespacePattern.MatchString(parts[0]) && ValidObservationToken(parts[1]) && CatalogHost(parts[1]) &&
		InventoryNamespacePattern.MatchString(parts[2]) && InventoryMetadata(key)
}

func (r AgentResourceObservation) Valid() bool {
	return ValidObservationKind(r.Kind) && validObservationKey(r.Kind, r.Key) && ValidObservationToken(r.Name) &&
		(r.Identity == "" || ValidObservationToken(r.Identity)) && r.Count >= 0 &&
		validObservationAvailability(r.Availability) && validOptionalManifestDisplayName(r.AvailabilityReason) &&
		(r.Kind == "container" || r.Count == 0)
}

func (s *AgentResourceSnapshot) Canonicalize() {
	slices.Sort(s.Complete)
	slices.SortFunc(s.Resources, func(a, b AgentResourceObservation) int {
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Key, b.Key)
	})
}

func (s AgentResourceSnapshot) Valid() bool {
	if !ValidAgentResourceMode(s.Mode) || len(s.Resources) > 10000 {
		return false
	}
	complete := make(map[string]bool, len(s.Complete))
	for _, kind := range s.Complete {
		if !ValidObservationKind(kind) || complete[kind] || !s.KubernetesAvailable && (kind == "cluster" || kind == "namespace" || kind == "database") {
			return false
		}
		complete[kind] = true
	}
	keys := make(map[string]bool, len(s.Resources))
	for _, resource := range s.Resources {
		key := resource.Kind + "/" + resource.Key
		if keys[key] || !resource.Valid() {
			return false
		}
		keys[key] = true
	}
	return true
}

func DecodeResourceSync(data []byte, limit int, value any) error {
	if len(data) > limit {
		return errors.New("resource_sync_message_too_large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return errors.New("resource_sync_message_invalid")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("resource_sync_message_invalid")
	}
	return nil
}
