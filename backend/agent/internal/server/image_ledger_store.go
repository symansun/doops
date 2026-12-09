package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/url"
	"regexp"
	"sort"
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
	if s == "" || len(s) > 253 || !inventoryMetadata(s) || credentialScalarContainsInlineMaterial(s) {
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
	if len(s) > 512 || !inventoryMetadata(s) || credentialScalarContainsInlineMaterial(s) {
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
	if len(s) > 128 || !inventoryMetadata(s) || credentialScalarContainsInlineMaterial(s) {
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

func (s *GatewayStore) imageLedgerTablesReady(ctx context.Context) bool {
	if s == nil || s.db == nil {
		return false
	}
	return s.tableExists(ctx, "inventory_image_registries") && s.tableExists(ctx, "inventory_image_repositories")
}

// IngestImageDiscoveryResult persists the Harbor registry sources and image
// repositories discovered by image-registry-discovery for (cluster, instance).
// Existing user-edited registry names and credential_name bindings are preserved.
func (s *GatewayStore) IngestImageDiscoveryResult(
	ctx context.Context,
	cluster, instance, runID string,
	payload *ImageDiscoveryPayload,
) (int, int, error) {
	if s == nil || s.db == nil || payload == nil || !s.imageLedgerTablesReady(ctx) {
		return 0, 0, nil
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return 0, 0, nil
	}
	now := strings.TrimSpace(payload.ScannedAt)
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	onlyReg := strings.ToLower(strings.TrimSpace(payload.OnlyRegistry))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	regIDByHost := map[string]string{}
	regCount := 0
	for _, r := range payload.Registries {
		host, ok := normalizeImageRegistryHost(r.Registry)
		if !ok {
			continue
		}
		ep, ok := normalizeImageEndpointURL(r.EndpointURL)
		if !ok || ep == "" {
			ep = "https://" + host
		}
		provider := strings.TrimSpace(strings.ToLower(r.Provider))
		if provider != "harbor" && provider != "oci" && provider != "runtime" {
			provider = "harbor"
		}
		scanStatus := strings.TrimSpace(strings.ToLower(r.ScanStatus))
		if scanStatus == "" {
			scanStatus = "ok"
		}
		scanErr := truncateUTF8Head(sanitizeSecretText(r.LastScanError), 500)
		name := truncateUTF8Head(sanitizeSecretText(r.Name), 120)
		if name == "" {
			name = host
		}
		harborVer := truncateUTF8Head(sanitizeSecretText(r.HarborVersion), 60)
		identKey := imageRegistryIdentityKey(cluster, instance, host)

		var existingID, existingName, existingCred string
		var existingAuto int
		scanRowErr := tx.QueryRowContext(ctx,
			`SELECT id, name, credential_name, auto_discovered FROM inventory_image_registries WHERE identity_key = ?`,
			identKey,
		).Scan(&existingID, &existingName, &existingCred, &existingAuto)
		if errors.Is(scanRowErr, sql.ErrNoRows) {
			id := "imgr_" + randomHex(8)
			credName, _ := sanitizeImageCredentialName(r.CredentialName)
			_, err = tx.ExecContext(ctx, `INSERT INTO inventory_image_registries (
				id, identity_key, cluster, instance, registry, name, endpoint_url, provider,
				harbor_version, credential_name, tls_insecure, auto_discovered, enabled,
				scan_status, last_scanned_at, last_scan_run_id, last_scan_error,
				project_count, repository_count, tag_count, created_by, created_at, updated_at, revision
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, 'system', ?, ?, 1)`,
				id, identKey, cluster, instance, host, name, ep, provider,
				harborVer, credName, boolToInt(r.TLSInsecure), boolToInt(r.AutoDiscovered),
				scanStatus, now, runID, scanErr,
				r.ProjectCount, r.RepositoryCount, r.TagCount, now, now,
			)
			if err != nil {
				return 0, 0, err
			}
			regIDByHost[host] = id
			regCount++
		} else if scanRowErr != nil {
			return 0, 0, scanRowErr
		} else {
			keepName := existingName
			if keepName == "" {
				keepName = name
			}
			_, err = tx.ExecContext(ctx, `UPDATE inventory_image_registries SET
				name = ?, endpoint_url = ?, provider = ?, harbor_version = ?,
				scan_status = ?, last_scanned_at = ?, last_scan_run_id = ?, last_scan_error = ?,
				project_count = ?, repository_count = ?, tag_count = ?, updated_at = ?, revision = revision + 1
				WHERE id = ?`,
				keepName, ep, provider, harborVer,
				scanStatus, now, runID, scanErr,
				r.ProjectCount, r.RepositoryCount, r.TagCount, now, existingID,
			)
			if err != nil {
				return 0, 0, err
			}
			regIDByHost[host] = existingID
			regCount++
		}
	}

	// Preload any existing registry IDs for this target so runtime repos link when host matches.
	if rows, qErr := tx.QueryContext(ctx, `SELECT id, registry FROM inventory_image_registries WHERE cluster = ? AND instance = ?`, cluster, instance); qErr == nil {
		for rows.Next() {
			var rid, rhost string
			if rows.Scan(&rid, &rhost) == nil {
				if _, ok := regIDByHost[strings.ToLower(rhost)]; !ok {
					regIDByHost[strings.ToLower(rhost)] = rid
				}
			}
		}
		rows.Close()
	}

	seenKeys := make(map[string]bool, len(payload.Repositories))
	repoCount := 0
	for _, repo := range payload.Repositories {
		host, ok := normalizeImageRegistryHost(repo.Registry)
		if !ok {
			continue
		}
		fullRepo := strings.Trim(strings.TrimSpace(repo.Repository), "/")
		project := strings.TrimSpace(repo.Project)
		imageName := strings.Trim(strings.TrimSpace(repo.ImageName), "/")
		if fullRepo == "" || len(fullRepo) > 255 {
			continue
		}
		if project == "" {
			if idx := strings.Index(fullRepo, "/"); idx > 0 {
				project = fullRepo[:idx]
			} else {
				project = "library"
			}
		}
		if imageName == "" {
			imageName = strings.TrimPrefix(fullRepo, project+"/")
		}
		if len(project) > 128 {
			project = project[:128]
		}
		if len(imageName) > 255 {
			imageName = imageName[:255]
		}
		srcKind := strings.TrimSpace(strings.ToLower(repo.SourceKind))
		if srcKind != "harbor" && srcKind != "runtime" && srcKind != "manual" {
			srcKind = "harbor"
		}
		vStatus := strings.TrimSpace(strings.ToLower(repo.VulnStatus))
		if vStatus == "" {
			vStatus = "unscanned"
		}
		tags := repo.Tags
		if tags == nil {
			tags = []ImageTagEntry{}
		}
		if len(tags) > 50 {
			tags = tags[:50]
		}
		workloads := repo.Workloads
		if workloads == nil {
			workloads = []ImageWorkloadRef{}
		}
		if len(workloads) > 50 {
			workloads = workloads[:50]
		}
		tagsRaw, _ := json.Marshal(tags)
		workloadsRaw, _ := json.Marshal(workloads)

		identKey := imageRepoIdentityKey(cluster, instance, host, fullRepo)
		seenKeys[identKey] = true
		regID := regIDByHost[host]

		latestTag := truncateUTF8Head(sanitizeSecretText(repo.LatestTag), 120)
		latestDigest := truncateUTF8Head(sanitizeSecretText(repo.LatestDigest), 120)
		latestPushed := truncateUTF8Head(strings.TrimSpace(repo.LatestPushedAt), 64)

		var existingID string
		rowErr := tx.QueryRowContext(ctx, `SELECT id FROM inventory_image_repositories WHERE identity_key = ?`, identKey).Scan(&existingID)
		if errors.Is(rowErr, sql.ErrNoRows) {
			id := "imgp_" + randomHex(8)
			_, err = tx.ExecContext(ctx, `INSERT INTO inventory_image_repositories (
				id, identity_key, cluster, instance, registry_id, registry, project, repository, image_name,
				project_public, source_kind, latest_tag, latest_digest, latest_pushed_at,
				tag_count, artifact_count, pull_count, total_size_bytes, running_count,
				vuln_critical, vuln_high, vuln_medium, vuln_low, vuln_status,
				tags_json, workloads_json, first_seen_at, last_seen_at, last_scan_run_id, stale, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
				id, identKey, cluster, instance, regID, host, project, fullRepo, imageName,
				boolToInt(repo.ProjectPublic), srcKind, latestTag, latestDigest, latestPushed,
				repo.TagCount, repo.ArtifactCount, repo.PullCount, repo.TotalSizeBytes, repo.RunningCount,
				repo.VulnCritical, repo.VulnHigh, repo.VulnMedium, repo.VulnLow, vStatus,
				string(tagsRaw), string(workloadsRaw), now, now, runID, now,
			)
			if err != nil {
				return 0, 0, err
			}
			repoCount++
		} else if rowErr != nil {
			return 0, 0, rowErr
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE inventory_image_repositories SET
				registry_id = ?, project = ?, image_name = ?, project_public = ?, source_kind = ?,
				latest_tag = ?, latest_digest = ?, latest_pushed_at = ?,
				tag_count = ?, artifact_count = ?, pull_count = ?, total_size_bytes = ?, running_count = ?,
				vuln_critical = ?, vuln_high = ?, vuln_medium = ?, vuln_low = ?, vuln_status = ?,
				tags_json = ?, workloads_json = ?, last_seen_at = ?, last_scan_run_id = ?, stale = 0, updated_at = ?
				WHERE id = ?`,
				regID, project, imageName, boolToInt(repo.ProjectPublic), srcKind,
				latestTag, latestDigest, latestPushed,
				repo.TagCount, repo.ArtifactCount, repo.PullCount, repo.TotalSizeBytes, repo.RunningCount,
				repo.VulnCritical, repo.VulnHigh, repo.VulnMedium, repo.VulnLow, vStatus,
				string(tagsRaw), string(workloadsRaw), now, runID, now, existingID,
			)
			if err != nil {
				return 0, 0, err
			}
			repoCount++
		}
	}

	// Mark repositories on this target (and matching scope) that were not observed in this scan as stale,
	// only when the scan actually produced results (never mark everything stale on an unreachable scan).
	if repoCount > 0 {
		query := `SELECT id, identity_key, registry FROM inventory_image_repositories WHERE cluster = ? AND instance = ? AND stale = 0`
		qArgs := []any{cluster, instance}
		if onlyReg != "" {
			query += ` AND registry = ?`
			qArgs = append(qArgs, onlyReg)
		}
		rows, err := tx.QueryContext(ctx, query, qArgs...)
		if err != nil {
			return 0, 0, err
		}
		var staleIDs []string
		for rows.Next() {
			var id, ikey, rhost string
			if rows.Scan(&id, &ikey, &rhost) == nil {
				if !seenKeys[ikey] {
					// If a Harbor registry had scan_status="error", do not mark its previous repos stale.
					regErrored := false
					for _, reg := range payload.Registries {
						if strings.EqualFold(reg.Registry, rhost) && strings.EqualFold(reg.ScanStatus, "error") {
							regErrored = true
							break
						}
					}
					if !regErrored {
						staleIDs = append(staleIDs, id)
					}
				}
			}
		}
		rows.Close()
		for _, id := range staleIDs {
			if _, err := tx.ExecContext(ctx, `UPDATE inventory_image_repositories SET stale = 1, updated_at = ? WHERE id = ?`, now, id); err != nil {
				return 0, 0, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return regCount, repoCount, nil
}

// ResolveImageDiscoveryEnvForTarget builds read-only metadata environment
// variables injected into image-registry-discovery runs for (cluster, instance).
// Contains ONLY registry metadata and CMDB machine Harbor host hints — never credentials.
func (s *GatewayStore) ResolveImageDiscoveryEnvForTarget(ctx context.Context, cluster, instance string) map[string]string {
	if s == nil || s.db == nil {
		return nil
	}
	env := map[string]string{}

	if s.tableExists(ctx, "inventory_image_registries") {
		rows, err := s.db.QueryContext(ctx, `SELECT registry, endpoint_url, name, provider, tls_insecure, auto_discovered, credential_name
			FROM inventory_image_registries
			WHERE cluster = ? AND instance = ? AND enabled = 1
			ORDER BY registry LIMIT 32`, cluster, instance)
		if err == nil {
			type cfgSource struct {
				Registry       string `json:"registry"`
				EndpointURL    string `json:"endpoint_url"`
				Name           string `json:"name"`
				Provider       string `json:"provider"`
				TLSInsecure    bool   `json:"tls_insecure"`
				AutoDiscovered bool   `json:"auto_discovered"`
				CredentialName string `json:"credential_name,omitempty"`
			}
			var list []cfgSource
			for rows.Next() {
				var item cfgSource
				var tlsInsec, autoDisc int
				if rows.Scan(&item.Registry, &item.EndpointURL, &item.Name, &item.Provider, &tlsInsec, &autoDisc, &item.CredentialName) == nil {
					item.TLSInsecure = tlsInsec != 0
					item.AutoDiscovered = autoDisc != 0
					list = append(list, item)
				}
			}
			rows.Close()
			if len(list) > 0 {
				if raw, mErr := json.Marshal(list); mErr == nil {
					env["DOOPS_IMAGE_REGISTRY_SOURCES"] = string(raw)
				}
			}
		}
	}

	// Provide Harbor/Registry host hints from CMDB machine inventory (metadata only: asset_id, name, address).
	if s.tableExists(ctx, "inventory_machines") {
		rows, err := s.db.QueryContext(ctx, `SELECT m.asset_id, m.name, m.address
			FROM inventory_machines m
			WHERE m.active = 1 AND m.address <> '' AND (
				LOWER(m.name) LIKE '%harbor%'
				OR LOWER(m.name) LIKE '%registry%'
				OR EXISTS (
					SELECT 1 FROM inventory_machine_tags t
					WHERE t.asset_id = m.asset_id AND (LOWER(t.tag) LIKE '%harbor%' OR LOWER(t.tag) LIKE '%registry%')
				)
			)
			ORDER BY m.asset_id LIMIT 16`)
		if err == nil {
			type machineHint struct {
				AssetID string `json:"asset_id"`
				Name    string `json:"name"`
				Address string `json:"address"`
			}
			var hints []machineHint
			for rows.Next() {
				var h machineHint
				if rows.Scan(&h.AssetID, &h.Name, &h.Address) == nil {
					hints = append(hints, h)
				}
			}
			rows.Close()
			if len(hints) > 0 {
				if raw, mErr := json.Marshal(hints); mErr == nil {
					env["DOOPS_IMAGE_MACHINE_HINTS"] = string(raw)
				}
			}
		}
	}

	if len(env) == 0 {
		return nil
	}
	return env
}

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

func (s *GatewayStore) QueryImageLedger(ctx context.Context, auth TokenAuth, filter imageLedgerFilter) (imageLedgerResponse, error) {
	resp := imageLedgerResponse{
		Registries:   []ImageRegistryRecord{},
		Projects:     []ImageProjectSummary{},
		Repositories: []ImageRepositoryRecord{},
		Schedules:    []monitorScheduleRecord{},
	}
	if !s.imageLedgerTablesReady(ctx) {
		return resp, nil
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return resp, err
	}
	defer tx.Rollback()

	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return resp, err
	}
	if !actor.active {
		return resp, nil
	}

	// Pre-load non-admin target grants before opening row cursors; MySQL rejects
	// a second query on the same tx while regRows/repoRows are still streaming.
	type targetGrantPair struct{ cluster, instance string }
	var grantedPairs []targetGrantPair
	if !actor.isAdmin {
		gRows, gErr := tx.QueryContext(ctx, `SELECT cluster, instance FROM grants WHERE user_id = ?`, auth.UserID)
		if gErr != nil {
			return resp, gErr
		}
		for gRows.Next() {
			var p targetGrantPair
			if scanErr := gRows.Scan(&p.cluster, &p.instance); scanErr != nil {
				gRows.Close()
				return resp, scanErr
			}
			grantedPairs = append(grantedPairs, p)
		}
		if gErr := gRows.Err(); gErr != nil {
			gRows.Close()
			return resp, gErr
		}
		gRows.Close()
	}
	canSeeTarget := func(cluster, instance string) bool {
		if actor.isAdmin {
			return true
		}
		for _, g := range grantedPairs {
			if (g.cluster == "*" || g.cluster == cluster) && (g.instance == "*" || g.instance == instance) {
				return true
			}
		}
		return false
	}

	// 1. Load registries
	regQuery := `SELECT id, cluster, instance, registry, name, endpoint_url, provider, harbor_version,
		credential_name, tls_insecure, auto_discovered, enabled, scan_status, last_scanned_at,
		last_scan_run_id, last_scan_error, project_count, repository_count, tag_count,
		created_by, created_at, updated_at, revision
		FROM inventory_image_registries`
	var regConds []string
	var regArgs []any
	if filter.Cluster != "" {
		regConds = append(regConds, "cluster = ?")
		regArgs = append(regArgs, filter.Cluster)
	}
	if filter.Instance != "" {
		regConds = append(regConds, "instance = ?")
		regArgs = append(regArgs, filter.Instance)
	}
	if len(regConds) > 0 {
		regQuery += " WHERE " + strings.Join(regConds, " AND ")
	}
	regQuery += " ORDER BY cluster, instance, registry"

	regRows, err := tx.QueryContext(ctx, regQuery, regArgs...)
	if err != nil {
		return resp, err
	}
	for regRows.Next() {
		var r ImageRegistryRecord
		var tlsInsec, autoDisc, enabled int
		if err := regRows.Scan(
			&r.ID, &r.Cluster, &r.Instance, &r.Registry, &r.Name, &r.EndpointURL, &r.Provider, &r.HarborVersion,
			&r.CredentialName, &tlsInsec, &autoDisc, &enabled, &r.ScanStatus, &r.LastScannedAt,
			&r.LastScanRunID, &r.LastScanError, &r.ProjectCount, &r.RepositoryCount, &r.TagCount,
			&r.CreatedBy, &r.CreatedAt, &r.UpdatedAt, &r.Revision,
		); err != nil {
			regRows.Close()
			return resp, err
		}
		if !canSeeTarget(r.Cluster, r.Instance) {
			continue
		}
		r.TLSInsecure = tlsInsec != 0
		r.AutoDiscovered = autoDisc != 0
		r.Enabled = enabled != 0
		resp.Registries = append(resp.Registries, r)
	}
	regRows.Close()

	// 2. Load repositories
	repoQuery := `SELECT id, cluster, instance, registry_id, registry, project, repository, image_name,
		project_public, source_kind, latest_tag, latest_digest, latest_pushed_at,
		tag_count, artifact_count, pull_count, total_size_bytes, running_count,
		vuln_critical, vuln_high, vuln_medium, vuln_low, vuln_status,
		tags_json, workloads_json, first_seen_at, last_seen_at, last_scan_run_id, stale, updated_at
		FROM inventory_image_repositories`
	var repoConds []string
	var repoArgs []any
	if filter.Cluster != "" {
		repoConds = append(repoConds, "cluster = ?")
		repoArgs = append(repoArgs, filter.Cluster)
	}
	if filter.Instance != "" {
		repoConds = append(repoConds, "instance = ?")
		repoArgs = append(repoArgs, filter.Instance)
	}
	if filter.Registry != "" {
		repoConds = append(repoConds, "LOWER(registry) = ?")
		repoArgs = append(repoArgs, strings.ToLower(filter.Registry))
	}
	if !filter.IncludeStale {
		repoConds = append(repoConds, "stale = 0")
	}
	if len(repoConds) > 0 {
		repoQuery += " WHERE " + strings.Join(repoConds, " AND ")
	}
	repoQuery += " ORDER BY registry, project, image_name"

	repoRows, err := tx.QueryContext(ctx, repoQuery, repoArgs...)
	if err != nil {
		return resp, err
	}

	type projKey struct{ cluster, instance, registry, project string }
	projAgg := map[projKey]*ImageProjectSummary{}
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))

	for repoRows.Next() {
		var r ImageRepositoryRecord
		var pubInt, staleInt int
		var tagsRaw, wkRaw string
		if err := repoRows.Scan(
			&r.ID, &r.Cluster, &r.Instance, &r.RegistryID, &r.Registry, &r.Project, &r.Repository, &r.ImageName,
			&pubInt, &r.SourceKind, &r.LatestTag, &r.LatestDigest, &r.LatestPushedAt,
			&r.TagCount, &r.ArtifactCount, &r.PullCount, &r.TotalSizeBytes, &r.RunningCount,
			&r.VulnCritical, &r.VulnHigh, &r.VulnMedium, &r.VulnLow, &r.VulnStatus,
			&tagsRaw, &wkRaw, &r.FirstSeenAt, &r.LastSeenAt, &r.LastScanRunID, &staleInt, &r.UpdatedAt,
		); err != nil {
			repoRows.Close()
			return resp, err
		}
		if !canSeeTarget(r.Cluster, r.Instance) {
			continue
		}
		r.ProjectPublic = pubInt != 0
		r.Stale = staleInt != 0

		// Aggregate summary & project list across all authorized repos matching cluster/instance/registry
		if r.Stale {
			resp.Summary.StaleReposTotal++
		} else {
			resp.Summary.RepositoriesTotal++
			resp.Summary.TagsTotal += r.TagCount
			if r.RunningCount > 0 {
				resp.Summary.RunningReposTotal++
			}
			resp.Summary.VulnCriticalTotal += r.VulnCritical
			resp.Summary.VulnHighTotal += r.VulnHigh
			resp.Summary.TotalSizeBytes += r.TotalSizeBytes
		}

		pk := projKey{r.Cluster, r.Instance, r.Registry, r.Project}
		pe := projAgg[pk]
		if pe == nil {
			pe = &ImageProjectSummary{
				Cluster:    r.Cluster,
				Instance:   r.Instance,
				Registry:   r.Registry,
				Project:    r.Project,
				Public:     r.ProjectPublic,
				SourceKind: r.SourceKind,
			}
			projAgg[pk] = pe
		}
		if !r.Stale {
			pe.RepositoryCount++
			pe.TagCount += r.TagCount
			if r.RunningCount > 0 {
				pe.RunningCount++
			}
			pe.VulnCritical += r.VulnCritical
			pe.VulnHigh += r.VulnHigh
			if r.LatestPushedAt > pe.LatestPushedAt {
				pe.LatestPushedAt = r.LatestPushedAt
			}
			if r.SourceKind == "harbor" {
				pe.SourceKind = "harbor"
			}
		}

		// Apply row-level filters (project, source_kind, running, vuln, query)
		if filter.Project != "" && r.Project != filter.Project {
			continue
		}
		if filter.SourceKind != "" && r.SourceKind != filter.SourceKind {
			continue
		}
		if filter.OnlyRunning && r.RunningCount <= 0 {
			continue
		}
		if filter.OnlyVulnerable && (r.VulnCritical+r.VulnHigh) <= 0 {
			continue
		}
		if qLower != "" {
			hay := strings.ToLower(r.Registry + " " + r.Project + " " + r.Repository + " " + r.ImageName + " " + r.LatestTag + " " + r.Cluster + "/" + r.Instance)
			if !strings.Contains(hay, qLower) {
				continue
			}
		}
		if filter.IncludeTags {
			_ = json.Unmarshal([]byte(tagsRaw), &r.Tags)
			_ = json.Unmarshal([]byte(wkRaw), &r.Workloads)
		}
		resp.Repositories = append(resp.Repositories, r)
	}
	repoRows.Close()

	for _, pe := range projAgg {
		resp.Projects = append(resp.Projects, *pe)
	}
	sort.Slice(resp.Projects, func(i, j int) bool {
		if resp.Projects[i].Registry != resp.Projects[j].Registry {
			return resp.Projects[i].Registry < resp.Projects[j].Registry
		}
		if resp.Projects[i].Project != resp.Projects[j].Project {
			return resp.Projects[i].Project < resp.Projects[j].Project
		}
		return resp.Projects[i].Cluster+"/"+resp.Projects[i].Instance < resp.Projects[j].Cluster+"/"+resp.Projects[j].Instance
	})

	resp.Summary.RegistriesTotal = len(resp.Registries)
	resp.Summary.ProjectsTotal = len(resp.Projects)
	return resp, nil
}

func (s *GatewayStore) GetImageRepositoryDetail(ctx context.Context, auth TokenAuth, repoID string) (*ImageRepositoryRecord, error) {
	if !s.imageLedgerTablesReady(ctx) {
		return nil, assetIssue(404, "image_repository_not_found")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return nil, err
	}
	if !actor.active {
		return nil, assetIssue(403, "inventory_forbidden")
	}

	var r ImageRepositoryRecord
	var pubInt, staleInt int
	var tagsRaw, wkRaw string
	err = tx.QueryRowContext(ctx, `SELECT id, cluster, instance, registry_id, registry, project, repository, image_name,
		project_public, source_kind, latest_tag, latest_digest, latest_pushed_at,
		tag_count, artifact_count, pull_count, total_size_bytes, running_count,
		vuln_critical, vuln_high, vuln_medium, vuln_low, vuln_status,
		tags_json, workloads_json, first_seen_at, last_seen_at, last_scan_run_id, stale, updated_at
		FROM inventory_image_repositories WHERE id = ?`, strings.TrimSpace(repoID)).Scan(
		&r.ID, &r.Cluster, &r.Instance, &r.RegistryID, &r.Registry, &r.Project, &r.Repository, &r.ImageName,
		&pubInt, &r.SourceKind, &r.LatestTag, &r.LatestDigest, &r.LatestPushedAt,
		&r.TagCount, &r.ArtifactCount, &r.PullCount, &r.TotalSizeBytes, &r.RunningCount,
		&r.VulnCritical, &r.VulnHigh, &r.VulnMedium, &r.VulnLow, &r.VulnStatus,
		&tagsRaw, &wkRaw, &r.FirstSeenAt, &r.LastSeenAt, &r.LastScanRunID, &staleInt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, assetIssue(404, "image_repository_not_found")
	}
	if err != nil {
		return nil, err
	}
	if !actor.isAdmin {
		ok, e := actor.canUseTarget(ctx, tx, r.Cluster, r.Instance)
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, assetIssue(403, "inventory_forbidden")
		}
	}
	r.ProjectPublic = pubInt != 0
	r.Stale = staleInt != 0
	r.Tags = []ImageTagEntry{}
	r.Workloads = []ImageWorkloadRef{}
	_ = json.Unmarshal([]byte(tagsRaw), &r.Tags)
	_ = json.Unmarshal([]byte(wkRaw), &r.Workloads)
	return &r, nil
}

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

func verifyImageTargetAuth(ctx context.Context, tx *sql.Tx, auth TokenAuth, cluster, instance string) error {
	actor, err := resolveInventoryActor(ctx, tx, auth)
	if err != nil {
		return err
	}
	if !actor.active {
		return assetIssue(403, "inventory_forbidden")
	}
	if actor.isAdmin {
		return nil
	}
	ok, err := actor.canUseTarget(ctx, tx, cluster, instance)
	if err != nil {
		return err
	}
	if !ok {
		return assetIssue(403, "inventory_forbidden")
	}
	return nil
}

func (s *GatewayStore) UpsertImageRegistry(ctx context.Context, auth TokenAuth, in imageRegistryUpsertInput) (string, error) {
	var savedID string
	err := s.catalogChange(ctx, auth, "asset:images:upsert_registry", func(tx *sql.Tx) error {
		if err := verifyImageTargetAuth(ctx, tx, auth, in.Cluster, in.Instance); err != nil {
			return err
		}
		if in.ID != "" {
			if !monitorID(in.ID) {
				return assetIssue(400, "invalid_registry_id")
			}
			var oldCluster, oldInstance string
			var oldRev int64
			err := tx.QueryRowContext(ctx, `SELECT cluster, instance, revision FROM inventory_image_registries WHERE id = ?`, in.ID).Scan(&oldCluster, &oldInstance, &oldRev)
			if errors.Is(err, sql.ErrNoRows) {
				return assetIssue(404, "image_registry_not_found")
			}
			if err != nil {
				return err
			}
			if err := verifyImageTargetAuth(ctx, tx, auth, oldCluster, oldInstance); err != nil {
				return err
			}
			if in.ExpectedRevision > 0 && oldRev != in.ExpectedRevision {
				return assetIssue(409, "record_conflict")
			}
			res, err := tx.ExecContext(ctx, gatewayUpdateIgnoreSQL(gatewayDialect(),
				`inventory_image_registries SET identity_key=?, cluster=?, instance=?, registry=?, name=?, endpoint_url=?, provider=?, credential_name=?, tls_insecure=?, enabled=?, updated_at=?, revision=revision+1 WHERE id=?`),
				in.IdentityKey, in.Cluster, in.Instance, in.Registry, in.Name, in.EndpointURL, in.Provider, in.CredentialName, boolToInt(in.TLSInsecure), boolToInt(in.Enabled), in.Now, in.ID,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return assetIssue(409, "image_registry_exists")
			}
			savedID = in.ID
			return nil
		}

		// Create new registry source
		savedID = "imgr_" + randomHex(8)
		res, err := tx.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
			insert: `INSERT INTO inventory_image_registries (
				id, identity_key, cluster, instance, registry, name, endpoint_url, provider,
				harbor_version, credential_name, tls_insecure, auto_discovered, enabled,
				scan_status, last_scanned_at, last_scan_run_id, last_scan_error,
				project_count, repository_count, tag_count, created_by, created_at, updated_at, revision
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, 0, ?, 'pending', '', '', '', 0, 0, 0, ?, ?, ?, 1)`,
			doNothing: true,
		}), savedID, in.IdentityKey, in.Cluster, in.Instance, in.Registry, in.Name, in.EndpointURL, in.Provider, in.CredentialName, boolToInt(in.TLSInsecure), boolToInt(in.Enabled), in.ActorID, in.Now, in.Now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return assetIssue(409, "image_registry_exists")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return savedID, nil
}

func (s *GatewayStore) DeleteImageRegistry(ctx context.Context, auth TokenAuth, id string, deleteRepositories bool) error {
	return s.catalogChange(ctx, auth, "asset:images:delete_registry", func(tx *sql.Tx) error {
		var cluster, instance, regHost string
		err := tx.QueryRowContext(ctx, `SELECT cluster, instance, registry FROM inventory_image_registries WHERE id = ?`, id).Scan(&cluster, &instance, &regHost)
		if errors.Is(err, sql.ErrNoRows) {
			return assetIssue(404, "image_registry_not_found")
		}
		if err != nil {
			return err
		}
		if err := verifyImageTargetAuth(ctx, tx, auth, cluster, instance); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_image_registries WHERE id = ?`, id); err != nil {
			return err
		}
		if deleteRepositories {
			if _, err := tx.ExecContext(ctx, `DELETE FROM inventory_image_repositories WHERE cluster = ? AND instance = ? AND (registry_id = ? OR LOWER(registry) = ?)`, cluster, instance, id, strings.ToLower(regHost)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *GatewayStore) DeleteImageRepository(ctx context.Context, auth TokenAuth, id string) error {
	return s.catalogChange(ctx, auth, "asset:images:delete_repository", func(tx *sql.Tx) error {
		var cluster, instance string
		err := tx.QueryRowContext(ctx, `SELECT cluster, instance FROM inventory_image_repositories WHERE id = ?`, id).Scan(&cluster, &instance)
		if errors.Is(err, sql.ErrNoRows) {
			return assetIssue(404, "image_repository_not_found")
		}
		if err != nil {
			return err
		}
		if err := verifyImageTargetAuth(ctx, tx, auth, cluster, instance); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM inventory_image_repositories WHERE id = ?`, id)
		return err
	})
}
