package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"log"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	imageDiscoverySkillSlug = "image-registry-discovery"
	imageLedgerGZPrefix     = "<!--DOOPS_IMAGE_LEDGER_GZ:"
	imageLedgerGZSuffix     = "-->"
	maxImageLedgerGZBytes   = 8 * 1024 * 1024
)

var imageRegistryHostPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,240}(?::[0-9]{1,5})?$`)

type ImageRegistryRecord struct {
	ID              string `json:"id"`
	Cluster         string `json:"cluster"`
	Instance        string `json:"instance"`
	Registry        string `json:"registry"`
	Name            string `json:"name"`
	EndpointURL     string `json:"endpoint_url"`
	Provider        string `json:"provider"`
	HarborVersion   string `json:"harbor_version"`
	CredentialName  string `json:"credential_name"`
	TLSInsecure     bool   `json:"tls_insecure"`
	AutoDiscovered  bool   `json:"auto_discovered"`
	Enabled         bool   `json:"enabled"`
	ScanStatus      string `json:"scan_status"`
	LastScannedAt   string `json:"last_scanned_at"`
	LastScanRunID   string `json:"last_scan_run_id"`
	LastScanError   string `json:"last_scan_error"`
	ProjectCount    int    `json:"project_count"`
	RepositoryCount int    `json:"repository_count"`
	TagCount        int    `json:"tag_count"`
	CreatedBy       string `json:"created_by"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	Revision        int64  `json:"revision"`
}

type ImageTagEntry struct {
	Name         string `json:"name" bson:"name"`
	Digest       string `json:"digest,omitempty" bson:"digest,omitempty"`
	SizeBytes    int64  `json:"size_bytes,omitempty" bson:"size_bytes,omitempty"`
	PushedAt     string `json:"pushed_at,omitempty" bson:"pushed_at,omitempty"`
	PulledAt     string `json:"pulled_at,omitempty" bson:"pulled_at,omitempty"`
	Arch         string `json:"arch,omitempty" bson:"arch,omitempty"`
	OS           string `json:"os,omitempty" bson:"os,omitempty"`
	VulnCritical int    `json:"vuln_critical,omitempty" bson:"vuln_critical,omitempty"`
	VulnHigh     int    `json:"vuln_high,omitempty" bson:"vuln_high,omitempty"`
	VulnMedium   int    `json:"vuln_medium,omitempty" bson:"vuln_medium,omitempty"`
	VulnLow      int    `json:"vuln_low,omitempty" bson:"vuln_low,omitempty"`
	ScanStatus   string `json:"scan_status,omitempty" bson:"scan_status,omitempty"`
}

type ImageWorkloadRef struct {
	Namespace string `json:"namespace" bson:"namespace"`
	Kind      string `json:"kind" bson:"kind"`
	Name      string `json:"name" bson:"name"`
	Tag       string `json:"tag" bson:"tag"`
}

type ImageRepositoryRecord struct {
	ID             string             `json:"id"`
	Cluster        string             `json:"cluster"`
	Instance       string             `json:"instance"`
	RegistryID     string             `json:"registry_id,omitempty"`
	Registry       string             `json:"registry"`
	Project        string             `json:"project"`
	Repository     string             `json:"repository"`
	ImageName      string             `json:"image_name"`
	ProjectPublic  bool               `json:"project_public"`
	SourceKind     string             `json:"source_kind"`
	LatestTag      string             `json:"latest_tag"`
	LatestDigest   string             `json:"latest_digest"`
	LatestPushedAt string             `json:"latest_pushed_at"`
	TagCount       int                `json:"tag_count"`
	ArtifactCount  int                `json:"artifact_count"`
	PullCount      int                `json:"pull_count"`
	TotalSizeBytes int64              `json:"total_size_bytes"`
	RunningCount   int                `json:"running_count"`
	VulnCritical   int                `json:"vuln_critical"`
	VulnHigh       int                `json:"vuln_high"`
	VulnMedium     int                `json:"vuln_medium"`
	VulnLow        int                `json:"vuln_low"`
	VulnStatus     string             `json:"vuln_status"`
	Tags           []ImageTagEntry    `json:"tags,omitempty"`
	Workloads      []ImageWorkloadRef `json:"workloads,omitempty"`
	FirstSeenAt    string             `json:"first_seen_at"`
	LastSeenAt     string             `json:"last_seen_at"`
	LastScanRunID  string             `json:"last_scan_run_id,omitempty"`
	Stale          bool               `json:"stale"`
	UpdatedAt      string             `json:"updated_at"`
}

type ImageProjectSummary struct {
	Cluster         string `json:"cluster"`
	Instance        string `json:"instance"`
	Registry        string `json:"registry"`
	Project         string `json:"project"`
	Public          bool   `json:"public"`
	SourceKind      string `json:"source_kind"`
	RepositoryCount int    `json:"repository_count"`
	TagCount        int    `json:"tag_count"`
	RunningCount    int    `json:"running_count"`
	VulnCritical    int    `json:"vuln_critical"`
	VulnHigh        int    `json:"vuln_high"`
	LatestPushedAt  string `json:"latest_pushed_at"`
}

type ImageLedgerSummary struct {
	RegistriesTotal   int   `json:"registries_total"`
	ProjectsTotal     int   `json:"projects_total"`
	RepositoriesTotal int   `json:"repositories_total"`
	TagsTotal         int   `json:"tags_total"`
	RunningReposTotal int   `json:"running_repos_total"`
	VulnCriticalTotal int   `json:"vuln_critical_total"`
	VulnHighTotal     int   `json:"vuln_high_total"`
	StaleReposTotal   int   `json:"stale_repos_total"`
	TotalSizeBytes    int64 `json:"total_size_bytes"`
}

type ImageDiscoveryPayload struct {
	ScannedAt    string                     `json:"scanned_at"`
	OnlyRegistry string                     `json:"only_registry"`
	AuthSources  []string                   `json:"auth_sources"`
	Registries   []imageDiscoveredRegistry  `json:"registries"`
	Repositories []imageDiscoveredRepoEntry `json:"repositories"`
}

type imageDiscoveredRegistry struct {
	Registry        string `json:"registry"`
	EndpointURL     string `json:"endpoint_url"`
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	HarborVersion   string `json:"harbor_version"`
	TLSInsecure     bool   `json:"tls_insecure"`
	AutoDiscovered  bool   `json:"auto_discovered"`
	CredentialName  string `json:"credential_name"`
	ScanStatus      string `json:"scan_status"`
	LastScanError   string `json:"last_scan_error"`
	ProjectCount    int    `json:"project_count"`
	RepositoryCount int    `json:"repository_count"`
	TagCount        int    `json:"tag_count"`
}

type imageDiscoveredRepoEntry struct {
	Registry       string             `json:"registry"`
	EndpointURL    string             `json:"endpoint_url"`
	Project        string             `json:"project"`
	Repository     string             `json:"repository"`
	ImageName      string             `json:"image_name"`
	ProjectPublic  bool               `json:"project_public"`
	SourceKind     string             `json:"source_kind"`
	ArtifactCount  int                `json:"artifact_count"`
	PullCount      int                `json:"pull_count"`
	TagCount       int                `json:"tag_count"`
	LatestTag      string             `json:"latest_tag"`
	LatestDigest   string             `json:"latest_digest"`
	LatestPushedAt string             `json:"latest_pushed_at"`
	TotalSizeBytes int64              `json:"total_size_bytes"`
	VulnCritical   int                `json:"vuln_critical"`
	VulnHigh       int                `json:"vuln_high"`
	VulnMedium     int                `json:"vuln_medium"`
	VulnLow        int                `json:"vuln_low"`
	VulnStatus     string             `json:"vuln_status"`
	RunningCount   int                `json:"running_count"`
	Workloads      []ImageWorkloadRef `json:"workloads"`
	Tags           []ImageTagEntry    `json:"tags"`
}

func imageRegistryIdentityKey(cluster, instance, registry string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(cluster) + "\x00" + strings.TrimSpace(instance) + "\x00" + strings.ToLower(strings.TrimSpace(registry))))
	return hex.EncodeToString(sum[:])
}

func imageRepoIdentityKey(cluster, instance, registry, repository string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(cluster) + "\x00" + strings.TrimSpace(instance) + "\x00" + strings.ToLower(strings.TrimSpace(registry)) + "\x00" + strings.TrimSpace(repository)))
	return hex.EncodeToString(sum[:])
}

func normalizeImageRegistryHost(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 253 || !agentserver.InventoryMetadata(s) || agentserver.CredentialScalarContainsInlineMaterial(s) {
		return "", false
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.User != nil || u.Host == "" {
			return "", false
		}
		s = u.Host
	}
	s = strings.ToLower(strings.TrimSpace(strings.SplitN(s, "/", 2)[0]))
	s = strings.TrimSuffix(s, ":80")
	s = strings.TrimSuffix(s, ":443")
	if !imageRegistryHostPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

func normalizeImageEndpointURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if len(s) > 512 || !agentserver.InventoryMetadata(s) || agentserver.CredentialScalarContainsInlineMaterial(s) {
		return "", false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" && cleanPath != "/" {
		return "", false
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), true
}

func sanitizeImageCredentialName(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if len(s) > 128 || !agentserver.InventoryMetadata(s) || agentserver.CredentialScalarContainsInlineMaterial(s) {
		return "", false
	}
	if !monitorID(s) {
		return "", false
	}
	return s, true
}

// extractImageLedgerTrailer pulls the optional lossless gzipped JSON trailer
// emitted by image-registry-discovery and returns the cleaned display text plus
// the decoded payload (if present).
func extractImageLedgerTrailer(raw string) (string, *ImageDiscoveryPayload) {
	start := strings.Index(raw, imageLedgerGZPrefix)
	if start < 0 {
		return raw, nil
	}
	end := strings.Index(raw[start:], imageLedgerGZSuffix)
	if end < 0 {
		return strings.TrimRight(raw[:start], "\r\n "), nil
	}
	b64 := strings.TrimSpace(raw[start+len(imageLedgerGZPrefix) : start+end])
	cleaned := strings.TrimRight(raw[:start]+raw[start+end+len(imageLedgerGZSuffix):], "\r\n ")

	compressed, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(compressed) == 0 || len(compressed) > maxImageLedgerGZBytes {
		return cleaned, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return cleaned, nil
	}
	defer zr.Close()
	rawJSON, err := io.ReadAll(io.LimitReader(zr, maxImageLedgerGZBytes+1))
	if err != nil || len(rawJSON) == 0 || len(rawJSON) > maxImageLedgerGZBytes {
		return cleaned, nil
	}
	var payload ImageDiscoveryPayload
	if json.Unmarshal(rawJSON, &payload) != nil {
		return cleaned, nil
	}
	return cleaned, &payload
}

func parseImageDiscoveryPayloadFromArtifact(artifactJSON json.RawMessage) *ImageDiscoveryPayload {
	if len(artifactJSON) == 0 {
		return nil
	}
	var payload ImageDiscoveryPayload
	if json.Unmarshal(artifactJSON, &payload) != nil {
		return nil
	}
	if len(payload.Registries) == 0 && len(payload.Repositories) == 0 {
		return nil
	}
	return &payload
}

func cleanSkillArtifactSidecars(sk platformSkillRecord, rawOut string) (string, *ImageDiscoveryPayload) {
	if !strings.Contains(rawOut, imageLedgerGZPrefix) && !skillDeclaresCatalogInput(sk, "image_registry_sources") {
		return rawOut, nil
	}
	return extractImageLedgerTrailer(rawOut)
}

func ingestSkillArtifactSidecars(
	ctx context.Context,
	store monitorPersistence,
	sk platformSkillRecord,
	target monitorTargetRef,
	runID string,
	trailer *ImageDiscoveryPayload,
	item *monitorRunItemRecord,
) {
	if store == nil || item == nil {
		return
	}
	payload := trailer
	if payload == nil && skillDeclaresCatalogInput(sk, "image_registry_sources") {
		payload = parseImageDiscoveryPayloadFromArtifact(item.ArtifactJSON)
	}
	if payload == nil {
		return
	}
	ingestCtx, ingestCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	regN, repoN, ingestErr := store.IngestImageDiscoveryResult(ingestCtx, target.Cluster, target.Instance, runID, payload)
	ingestCancel()
	if ingestErr == nil {
		if item.Evidence == nil {
			item.Evidence = map[string]any{}
		}
		item.Evidence["image_ledger_registries_synced"] = regN
		item.Evidence["image_ledger_repositories_synced"] = repoN
	} else {
		log.Printf("[gateway] image ledger ingest failed (%s/%s): %v", target.Cluster, target.Instance, ingestErr)
	}
}

// IngestImageDiscoveryResult persists the Harbor registry sources and image
// repositories discovered by image-registry-discovery for (cluster, instance).
// Existing user-edited registry names and credential_name bindings are preserved.

// Preload any existing registry IDs for this target so runtime repos link when host matches.

// Mark repositories on this target (and matching scope) that were not observed in this scan as stale,
// only when the scan actually produced results (never mark everything stale on an unreachable scan).

// If a Harbor registry had scan_status="error", do not mark its previous repos stale.

// ResolveImageDiscoveryEnvForTarget builds read-only metadata environment
// variables injected into image-registry-discovery runs for (cluster, instance).
// Contains ONLY registry metadata and CMDB machine Harbor host hints — never credentials.

// Provide Harbor/Registry host hints from CMDB machine inventory (metadata only: asset_id, name, address).

type imageLedgerFilter struct {
	Cluster        string
	Instance       string
	Registry       string
	Project        string
	Query          string
	SourceKind     string
	OnlyRunning    bool
	OnlyVulnerable bool
	IncludeStale   bool
	IncludeTags    bool
}

type imageLedgerResponse struct {
	Registries   []ImageRegistryRecord   `json:"registries"`
	Projects     []ImageProjectSummary   `json:"projects"`
	Repositories []ImageRepositoryRecord `json:"repositories"`
	Summary      ImageLedgerSummary      `json:"summary"`
	Schedules    []monitorScheduleRecord `json:"schedules"`
}

// Aggregate summary & project list across all authorized repos matching cluster/instance/registry

// Apply row-level filters (project, source_kind, running, vuln, query)

type imageRegistryUpsertInput struct {
	ID               string
	ExpectedRevision int64
	IdentityKey      string
	Cluster          string
	Instance         string
	Registry         string
	Name             string
	EndpointURL      string
	Provider         string
	CredentialName   string
	TLSInsecure      bool
	Enabled          bool
	ActorID          string
	Now              string
}

// Create new registry source

// imageLedgerPersistence is the domain boundary used by image ledger HTTP
// handlers so repository catalog reads and scan triggers depend on contract
// operations rather than SQL handles or the concrete GatewayStore type.
type imageLedgerPersistence interface {
	auditPersistence

	UserIsPlatformAdmin(string) bool
	UserCanUseTarget(string, string, string) bool
	AuthorizeCredentialUse(CredentialUseRequest) (AuthorizedCredentialUse, error)
	imageLedgerTablesReady(context.Context) bool
	QueryImageLedger(context.Context, TokenAuth, imageLedgerFilter) (imageLedgerResponse, error)
	GetImageRepositoryDetail(context.Context, TokenAuth, string) (*ImageRepositoryRecord, error)
	UpsertImageRegistry(context.Context, TokenAuth, imageRegistryUpsertInput) (string, error)
	DeleteImageRegistry(context.Context, TokenAuth, string, bool) error
	DeleteImageRepository(context.Context, TokenAuth, string) error
	ListMonitorSchedules(context.Context) ([]monitorScheduleRecord, error)
	GetPlatformSkill(context.Context, TokenAuth, string) (platformSkillRecord, error)
}
