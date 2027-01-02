package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoImageRegistryRecord struct {
	ID              string `bson:"id"`
	IdentityKey     string `bson:"identity_key"`
	Cluster         string `bson:"cluster"`
	Instance        string `bson:"instance"`
	Registry        string `bson:"registry"`
	Name            string `bson:"name"`
	EndpointURL     string `bson:"endpoint_url"`
	Provider        string `bson:"provider"`
	HarborVersion   string `bson:"harbor_version"`
	CredentialName  string `bson:"credential_name"`
	TLSInsecure     bool   `bson:"tls_insecure"`
	AutoDiscovered  bool   `bson:"auto_discovered"`
	Enabled         bool   `bson:"enabled"`
	ScanStatus      string `bson:"scan_status"`
	LastScannedAt   string `bson:"last_scanned_at"`
	LastScanRunID   string `bson:"last_scan_run_id"`
	LastScanError   string `bson:"last_scan_error"`
	ProjectCount    int    `bson:"project_count"`
	RepositoryCount int    `bson:"repository_count"`
	TagCount        int    `bson:"tag_count"`
	CreatedBy       string `bson:"created_by"`
	CreatedAt       string `bson:"created_at"`
	UpdatedAt       string `bson:"updated_at"`
	Revision        int64  `bson:"revision"`
}

type mongoImageRepositoryRecord struct {
	ID             string             `bson:"id"`
	IdentityKey    string             `bson:"identity_key"`
	Cluster        string             `bson:"cluster"`
	Instance       string             `bson:"instance"`
	RegistryID     string             `bson:"registry_id"`
	Registry       string             `bson:"registry"`
	Project        string             `bson:"project"`
	Repository     string             `bson:"repository"`
	ImageName      string             `bson:"image_name"`
	ProjectPublic  bool               `bson:"project_public"`
	SourceKind     string             `bson:"source_kind"`
	LatestTag      string             `bson:"latest_tag"`
	LatestDigest   string             `bson:"latest_digest"`
	LatestPushedAt string             `bson:"latest_pushed_at"`
	TagCount       int                `bson:"tag_count"`
	ArtifactCount  int                `bson:"artifact_count"`
	PullCount      int                `bson:"pull_count"`
	TotalSizeBytes int64              `bson:"total_size_bytes"`
	RunningCount   int                `bson:"running_count"`
	VulnCritical   int                `bson:"vuln_critical"`
	VulnHigh       int                `bson:"vuln_high"`
	VulnMedium     int                `bson:"vuln_medium"`
	VulnLow        int                `bson:"vuln_low"`
	VulnStatus     string             `bson:"vuln_status"`
	Tags           []ImageTagEntry    `bson:"tags"`
	Workloads      []ImageWorkloadRef `bson:"workloads"`
	FirstSeenAt    string             `bson:"first_seen_at"`
	LastSeenAt     string             `bson:"last_seen_at"`
	LastScanRunID  string             `bson:"last_scan_run_id"`
	Stale          bool               `bson:"stale"`
	UpdatedAt      string             `bson:"updated_at"`
}

type mongoInventoryMachineRecord struct {
	AssetID string   `bson:"asset_id"`
	Name    string   `bson:"name"`
	Address string   `bson:"address"`
	Active  bool     `bson:"active"`
	Tags    []string `bson:"tags"`
}

type mongoImageLedgerAggregateDoc struct {
	Kind      string                      `bson:"kind"`
	Status    string                      `bson:"status"`
	UpdatedAt string                      `bson:"updated_at"`
	Target    bson.D                      `bson:"target,omitempty"`
	Registry  mongoImageRegistryRecord    `bson:"registry,omitempty"`
	Repo      mongoImageRepositoryRecord  `bson:"repo,omitempty"`
	Machine   mongoInventoryMachineRecord `bson:"machine,omitempty"`
}

func buildMongoImageRegistryDoc(rec mongoImageRegistryRecord) bson.D {
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}
	return bson.D{
		{Key: "kind", Value: "inventory_image_registry"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: rec.UpdatedAt},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: rec.Cluster},
			{Key: "instance", Value: rec.Instance},
		}},
		{Key: "registry", Value: rec},
	}
}

func buildMongoImageRepositoryDoc(rec mongoImageRepositoryRecord) bson.D {
	status := "active"
	if rec.Stale {
		status = "stale"
	}
	if rec.Tags == nil {
		rec.Tags = []ImageTagEntry{}
	}
	if rec.Workloads == nil {
		rec.Workloads = []ImageWorkloadRef{}
	}
	return bson.D{
		{Key: "kind", Value: "inventory_image_repository"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: rec.UpdatedAt},
		{Key: "target", Value: bson.D{
			{Key: "cluster", Value: rec.Cluster},
			{Key: "instance", Value: rec.Instance},
		}},
		{Key: "repo", Value: rec},
	}
}

func imageRegistryFromMongo(rec mongoImageRegistryRecord) ImageRegistryRecord {
	return ImageRegistryRecord{
		ID:              rec.ID,
		Cluster:         rec.Cluster,
		Instance:        rec.Instance,
		Registry:        rec.Registry,
		Name:            rec.Name,
		EndpointURL:     rec.EndpointURL,
		Provider:        rec.Provider,
		HarborVersion:   rec.HarborVersion,
		CredentialName:  rec.CredentialName,
		TLSInsecure:     rec.TLSInsecure,
		AutoDiscovered:  rec.AutoDiscovered,
		Enabled:         rec.Enabled,
		ScanStatus:      rec.ScanStatus,
		LastScannedAt:   rec.LastScannedAt,
		LastScanRunID:   rec.LastScanRunID,
		LastScanError:   rec.LastScanError,
		ProjectCount:    rec.ProjectCount,
		RepositoryCount: rec.RepositoryCount,
		TagCount:        rec.TagCount,
		CreatedBy:       rec.CreatedBy,
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
		Revision:        rec.Revision,
	}
}

func imageRepositoryFromMongo(rec mongoImageRepositoryRecord, includeTags bool) ImageRepositoryRecord {
	out := ImageRepositoryRecord{
		ID:             rec.ID,
		Cluster:        rec.Cluster,
		Instance:       rec.Instance,
		RegistryID:     rec.RegistryID,
		Registry:       rec.Registry,
		Project:        rec.Project,
		Repository:     rec.Repository,
		ImageName:      rec.ImageName,
		ProjectPublic:  rec.ProjectPublic,
		SourceKind:     rec.SourceKind,
		LatestTag:      rec.LatestTag,
		LatestDigest:   rec.LatestDigest,
		LatestPushedAt: rec.LatestPushedAt,
		TagCount:       rec.TagCount,
		ArtifactCount:  rec.ArtifactCount,
		PullCount:      rec.PullCount,
		TotalSizeBytes: rec.TotalSizeBytes,
		RunningCount:   rec.RunningCount,
		VulnCritical:   rec.VulnCritical,
		VulnHigh:       rec.VulnHigh,
		VulnMedium:     rec.VulnMedium,
		VulnLow:        rec.VulnLow,
		VulnStatus:     rec.VulnStatus,
		FirstSeenAt:    rec.FirstSeenAt,
		LastSeenAt:     rec.LastSeenAt,
		LastScanRunID:  rec.LastScanRunID,
		Stale:          rec.Stale,
		UpdatedAt:      rec.UpdatedAt,
	}
	if includeTags {
		out.Tags = append([]ImageTagEntry{}, rec.Tags...)
		if out.Tags == nil {
			out.Tags = []ImageTagEntry{}
		}
		out.Workloads = append([]ImageWorkloadRef{}, rec.Workloads...)
		if out.Workloads == nil {
			out.Workloads = []ImageWorkloadRef{}
		}
	}
	return out
}

func (s *MongoGatewayStore) imageLedgerTablesReady(ctx context.Context) bool {
	return s != nil && s.database != nil
}

func (s *MongoGatewayStore) resolveMongoInventoryActor(ctx context.Context, auth TokenAuth) (active bool, isAdmin bool, userName string, err error) {
	if auth.UserID == "system" {
		return true, true, "system", nil
	}
	userID := strings.TrimSpace(auth.UserID)
	if userID == "" {
		return false, false, "", nil
	}
	user, found, err := s.findUserByIDAny(ctx, userID)
	if err != nil {
		return false, false, "", err
	}
	if !found || user.Disabled != 0 {
		return false, false, "", nil
	}
	if tokenID := strings.TrimSpace(auth.TokenID); tokenID != "" {
		var tokDoc mongoUserAggregateDoc
		err := s.Collection("users").FindOne(ctx, bson.D{
			{Key: "kind", Value: "token"},
			{Key: "token.id", Value: tokenID},
			{Key: "token.user_id", Value: userID},
			{Key: "token.kind", Value: string(TokenKindUser)},
		}).Decode(&tokDoc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, false, "", nil
		}
		if err != nil {
			return false, false, "", err
		}
		if _, err := classifyTokenRecord(TokenAuth{
			TokenID: tokDoc.Token.ID,
			UserID:  tokDoc.Token.UserID,
			Kind:    TokenKindUser,
		}, tokDoc.Token.ExpiresAt, tokDoc.Token.RevokedAt, user.Disabled, time.Now().UTC()); err != nil {
			return false, false, "", nil
		}
	}
	return true, user.IsAdmin == 1, user.Name, nil
}

func (s *MongoGatewayStore) verifyImageTargetAuth(ctx context.Context, auth TokenAuth, cluster, instance string) error {
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return err
	}
	if !active || !isAdmin {
		return assetIssue(403, "inventory_forbidden")
	}
	return nil
}

// IngestImageDiscoveryResult persists discovered registries and repositories in
// assets inside one transaction while preserving user-edited registry names and
// marking unobserved repositories stale when scans succeed.
func (s *MongoGatewayStore) IngestImageDiscoveryResult(
	ctx context.Context,
	cluster, instance, runID string,
	payload *ImageDiscoveryPayload,
) (int, int, error) {
	if s == nil || s.database == nil {
		return 0, 0, errors.New("gateway_mongodb_store_uninitialized")
	}
	if payload == nil {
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

	regCount, repoCount := 0, 0
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		assets := s.Collection("assets")
		regIDByHost := map[string]string{}
		regCount = 0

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
			scanErr := agentserver.TruncateUTF8Head(agentserver.SanitizeSecretText(r.LastScanError), 500)
			name := agentserver.TruncateUTF8Head(agentserver.SanitizeSecretText(r.Name), 120)
			if name == "" {
				name = host
			}
			harborVer := agentserver.TruncateUTF8Head(agentserver.SanitizeSecretText(r.HarborVersion), 60)
			identKey := imageRegistryIdentityKey(cluster, instance, host)

			var existingDoc mongoImageLedgerAggregateDoc
			findErr := assets.FindOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_image_registry"},
				{Key: "registry.identity_key", Value: identKey},
			}).Decode(&existingDoc)
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				id := "imgr_" + agentserver.RandomHex(8)
				credName, _ := sanitizeImageCredentialName(r.CredentialName)
				rec := mongoImageRegistryRecord{
					ID:              id,
					IdentityKey:     identKey,
					Cluster:         cluster,
					Instance:        instance,
					Registry:        host,
					Name:            name,
					EndpointURL:     ep,
					Provider:        provider,
					HarborVersion:   harborVer,
					CredentialName:  credName,
					TLSInsecure:     r.TLSInsecure,
					AutoDiscovered:  r.AutoDiscovered,
					Enabled:         true,
					ScanStatus:      scanStatus,
					LastScannedAt:   now,
					LastScanRunID:   runID,
					LastScanError:   scanErr,
					ProjectCount:    r.ProjectCount,
					RepositoryCount: r.RepositoryCount,
					TagCount:        r.TagCount,
					CreatedBy:       "system",
					CreatedAt:       now,
					UpdatedAt:       now,
					Revision:        1,
				}
				if _, err := assets.InsertOne(txCtx, buildMongoImageRegistryDoc(rec)); err != nil {
					return err
				}
				regIDByHost[host] = id
				regCount++
			} else if findErr != nil {
				return findErr
			} else {
				rec := existingDoc.Registry
				if rec.Name == "" {
					rec.Name = name
				}
				rec.EndpointURL = ep
				rec.Provider = provider
				rec.HarborVersion = harborVer
				rec.ScanStatus = scanStatus
				rec.LastScannedAt = now
				rec.LastScanRunID = runID
				rec.LastScanError = scanErr
				rec.ProjectCount = r.ProjectCount
				rec.RepositoryCount = r.RepositoryCount
				rec.TagCount = r.TagCount
				rec.UpdatedAt = now
				rec.Revision++
				if _, err := assets.ReplaceOne(
					txCtx,
					bson.D{
						{Key: "kind", Value: "inventory_image_registry"},
						{Key: "registry.id", Value: rec.ID},
					},
					buildMongoImageRegistryDoc(rec),
				); err != nil {
					return err
				}
				regIDByHost[host] = rec.ID
				regCount++
			}
		}

		// Preload any existing registry IDs for this target so runtime repos link by host.
		regCursor, qErr := assets.Find(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_registry"},
			{Key: "registry.cluster", Value: cluster},
			{Key: "registry.instance", Value: instance},
		}, options.Find().SetProjection(bson.D{{Key: "registry.id", Value: 1}, {Key: "registry.registry", Value: 1}}))
		if qErr == nil {
			for regCursor.Next(txCtx) {
				var doc mongoImageLedgerAggregateDoc
				if regCursor.Decode(&doc) == nil {
					hostKey := strings.ToLower(doc.Registry.Registry)
					if _, exists := regIDByHost[hostKey]; !exists && hostKey != "" {
						regIDByHost[hostKey] = doc.Registry.ID
					}
				}
			}
			_ = regCursor.Close(txCtx)
		}

		existingByIdent := make(map[string]mongoImageRepositoryRecord)
		initialExisting := make([]mongoImageRepositoryRecord, 0)
		existingRepoCursor, existingErr := assets.Find(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_repository"},
			{Key: "repo.cluster", Value: cluster},
			{Key: "repo.instance", Value: instance},
		})
		if existingErr != nil {
			return existingErr
		}
		for existingRepoCursor.Next(txCtx) {
			var doc mongoImageLedgerAggregateDoc
			if err := existingRepoCursor.Decode(&doc); err != nil {
				_ = existingRepoCursor.Close(txCtx)
				return err
			}
			if doc.Repo.IdentityKey != "" {
				existingByIdent[doc.Repo.IdentityKey] = doc.Repo
			}
			initialExisting = append(initialExisting, doc.Repo)
		}
		if err := existingRepoCursor.Err(); err != nil {
			_ = existingRepoCursor.Close(txCtx)
			return err
		}
		_ = existingRepoCursor.Close(txCtx)

		seenKeys := make(map[string]bool, len(payload.Repositories))
		insertsByIdent := make(map[string]mongoImageRepositoryRecord)
		replacesByIdent := make(map[string]mongoImageRepositoryRecord)
		insertOrder := make([]string, 0)
		replaceOrder := make([]string, 0)
		repoCount = 0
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

			identKey := imageRepoIdentityKey(cluster, instance, host, fullRepo)
			seenKeys[identKey] = true
			regID := regIDByHost[host]
			latestTag := agentserver.TruncateUTF8Head(agentserver.SanitizeSecretText(repo.LatestTag), 120)
			latestDigest := agentserver.TruncateUTF8Head(agentserver.SanitizeSecretText(repo.LatestDigest), 120)
			latestPushed := agentserver.TruncateUTF8Head(strings.TrimSpace(repo.LatestPushedAt), 64)

			if existingRec, exists := existingByIdent[identKey]; !exists {
				rec := mongoImageRepositoryRecord{
					ID:             "imgp_" + agentserver.RandomHex(8),
					IdentityKey:    identKey,
					Cluster:        cluster,
					Instance:       instance,
					RegistryID:     regID,
					Registry:       host,
					Project:        project,
					Repository:     fullRepo,
					ImageName:      imageName,
					ProjectPublic:  repo.ProjectPublic,
					SourceKind:     srcKind,
					LatestTag:      latestTag,
					LatestDigest:   latestDigest,
					LatestPushedAt: latestPushed,
					TagCount:       repo.TagCount,
					ArtifactCount:  repo.ArtifactCount,
					PullCount:      repo.PullCount,
					TotalSizeBytes: repo.TotalSizeBytes,
					RunningCount:   repo.RunningCount,
					VulnCritical:   repo.VulnCritical,
					VulnHigh:       repo.VulnHigh,
					VulnMedium:     repo.VulnMedium,
					VulnLow:        repo.VulnLow,
					VulnStatus:     vStatus,
					Tags:           tags,
					Workloads:      workloads,
					FirstSeenAt:    now,
					LastSeenAt:     now,
					LastScanRunID:  runID,
					Stale:          false,
					UpdatedAt:      now,
				}
				existingByIdent[identKey] = rec
				insertsByIdent[identKey] = rec
				insertOrder = append(insertOrder, identKey)
				repoCount++
			} else {
				rec := existingRec
				rec.RegistryID = regID
				rec.Project = project
				rec.ImageName = imageName
				rec.ProjectPublic = repo.ProjectPublic
				rec.SourceKind = srcKind
				rec.LatestTag = latestTag
				rec.LatestDigest = latestDigest
				rec.LatestPushedAt = latestPushed
				rec.TagCount = repo.TagCount
				rec.ArtifactCount = repo.ArtifactCount
				rec.PullCount = repo.PullCount
				rec.TotalSizeBytes = repo.TotalSizeBytes
				rec.RunningCount = repo.RunningCount
				rec.VulnCritical = repo.VulnCritical
				rec.VulnHigh = repo.VulnHigh
				rec.VulnMedium = repo.VulnMedium
				rec.VulnLow = repo.VulnLow
				rec.VulnStatus = vStatus
				rec.Tags = tags
				rec.Workloads = workloads
				rec.LastSeenAt = now
				rec.LastScanRunID = runID
				rec.Stale = false
				rec.UpdatedAt = now
				existingByIdent[identKey] = rec
				if _, isNew := insertsByIdent[identKey]; isNew {
					insertsByIdent[identKey] = rec
				} else {
					if _, seenReplace := replacesByIdent[identKey]; !seenReplace {
						replaceOrder = append(replaceOrder, identKey)
					}
					replacesByIdent[identKey] = rec
				}
				repoCount++
			}
		}

		writeModels := make([]mongo.WriteModel, 0, len(insertOrder)+len(replaceOrder))
		for _, k := range insertOrder {
			writeModels = append(writeModels, mongo.NewInsertOneModel().SetDocument(buildMongoImageRepositoryDoc(insertsByIdent[k])))
		}
		for _, k := range replaceOrder {
			rec := replacesByIdent[k]
			writeModels = append(writeModels, mongo.NewReplaceOneModel().
				SetFilter(bson.D{
					{Key: "kind", Value: "inventory_image_repository"},
					{Key: "repo.id", Value: rec.ID},
				}).
				SetReplacement(buildMongoImageRepositoryDoc(rec)))
		}
		const bulkChunkSize = 200
		for start := 0; start < len(writeModels); start += bulkChunkSize {
			end := start + bulkChunkSize
			if end > len(writeModels) {
				end = len(writeModels)
			}
			if _, err := assets.BulkWrite(txCtx, writeModels[start:end], options.BulkWrite().SetOrdered(false)); err != nil {
				return err
			}
		}

		if repoCount > 0 {
			regErroredByHost := make(map[string]bool, len(payload.Registries))
			for _, reg := range payload.Registries {
				if strings.EqualFold(reg.ScanStatus, "error") {
					regErroredByHost[strings.ToLower(strings.TrimSpace(reg.Registry))] = true
				}
			}
			var staleIDs bson.A
			for _, rec := range initialExisting {
				if rec.Stale || seenKeys[rec.IdentityKey] || rec.ID == "" {
					continue
				}
				if onlyReg != "" && !strings.EqualFold(rec.Registry, onlyReg) {
					continue
				}
				if regErroredByHost[strings.ToLower(rec.Registry)] {
					continue
				}
				staleIDs = append(staleIDs, rec.ID)
			}
			if len(staleIDs) > 0 {
				if _, err := assets.UpdateMany(
					txCtx,
					bson.D{
						{Key: "kind", Value: "inventory_image_repository"},
						{Key: "repo.id", Value: bson.D{{Key: "$in", Value: staleIDs}}},
					},
					bson.D{{Key: "$set", Value: bson.D{
						{Key: "status", Value: "stale"},
						{Key: "updated_at", Value: now},
						{Key: "repo.stale", Value: true},
						{Key: "repo.updated_at", Value: now},
					}}},
				); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return regCount, repoCount, nil
}

// ResolveImageDiscoveryEnvForTarget returns read-only registry and machine metadata
// env variables for image-registry-discovery runs on (cluster, instance).
func (s *MongoGatewayStore) ResolveImageDiscoveryEnvForTarget(ctx context.Context, cluster, instance string) map[string]string {
	if s == nil || s.database == nil {
		return nil
	}
	assets := s.Collection("assets")
	env := map[string]string{}

	regCursor, err := assets.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_image_registry"},
			{Key: "registry.cluster", Value: cluster},
			{Key: "registry.instance", Value: instance},
			{Key: "registry.enabled", Value: true},
		},
		options.Find().SetSort(bson.D{{Key: "registry.registry", Value: 1}}).SetLimit(32),
	)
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
		for regCursor.Next(ctx) {
			var doc mongoImageLedgerAggregateDoc
			if regCursor.Decode(&doc) == nil {
				list = append(list, cfgSource{
					Registry:       doc.Registry.Registry,
					EndpointURL:    doc.Registry.EndpointURL,
					Name:           doc.Registry.Name,
					Provider:       doc.Registry.Provider,
					TLSInsecure:    doc.Registry.TLSInsecure,
					AutoDiscovered: doc.Registry.AutoDiscovered,
					CredentialName: doc.Registry.CredentialName,
				})
			}
		}
		_ = regCursor.Close(ctx)
		if len(list) > 0 {
			if raw, mErr := json.Marshal(list); mErr == nil {
				env["DOOPS_IMAGE_REGISTRY_SOURCES"] = string(raw)
			}
		}
	}

	machineCursor, err := assets.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.active", Value: true},
			{Key: "machine.address", Value: bson.D{{Key: "$ne", Value: ""}}},
		},
		options.Find().SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}),
	)
	if err == nil {
		type machineHint struct {
			AssetID string `json:"asset_id"`
			Name    string `json:"name"`
			Address string `json:"address"`
		}
		var hints []machineHint
		for machineCursor.Next(ctx) && len(hints) < 16 {
			var doc mongoImageLedgerAggregateDoc
			if machineCursor.Decode(&doc) == nil {
				nameLower := strings.ToLower(doc.Machine.Name)
				matched := strings.Contains(nameLower, "harbor") || strings.Contains(nameLower, "registry")
				if !matched {
					for _, tag := range doc.Machine.Tags {
						tLower := strings.ToLower(tag)
						if strings.Contains(tLower, "harbor") || strings.Contains(tLower, "registry") {
							matched = true
							break
						}
					}
				}
				if matched {
					hints = append(hints, machineHint{
						AssetID: doc.Machine.AssetID,
						Name:    doc.Machine.Name,
						Address: doc.Machine.Address,
					})
				}
			}
		}
		_ = machineCursor.Close(ctx)
		if len(hints) > 0 {
			if raw, mErr := json.Marshal(hints); mErr == nil {
				env["DOOPS_IMAGE_MACHINE_HINTS"] = string(raw)
			}
		}
	}

	if len(env) == 0 {
		return nil
	}
	return env
}

// QueryImageLedger queries registries, aggregated project summaries, and
// filtered image repositories visible to auth.
func (s *MongoGatewayStore) QueryImageLedger(ctx context.Context, auth TokenAuth, filter imageLedgerFilter) (imageLedgerResponse, error) {
	resp := imageLedgerResponse{
		Registries:   []ImageRegistryRecord{},
		Projects:     []ImageProjectSummary{},
		Repositories: []ImageRepositoryRecord{},
		Schedules:    []monitorScheduleRecord{},
	}
	if !s.imageLedgerTablesReady(ctx) {
		return resp, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return resp, err
	}
	if !active {
		return resp, nil
	}

	targetGrantCache := make(map[string]bool)
	canSeeTarget := func(cluster, instance string) bool {
		if isAdmin {
			return true
		}
		key := cluster + "\x00" + instance
		if allowed, ok := targetGrantCache[key]; ok {
			return allowed
		}
		allowed := s.UserCanUseTarget(auth.UserID, cluster, instance)
		targetGrantCache[key] = allowed
		return allowed
	}

	assets := s.Collection("assets")

	regFilter := bson.D{{Key: "kind", Value: "inventory_image_registry"}}
	if filter.Cluster != "" {
		regFilter = append(regFilter, bson.E{Key: "registry.cluster", Value: filter.Cluster})
	}
	if filter.Instance != "" {
		regFilter = append(regFilter, bson.E{Key: "registry.instance", Value: filter.Instance})
	}
	regCursor, err := assets.Find(ctx, regFilter, options.Find().SetSort(bson.D{
		{Key: "registry.cluster", Value: 1},
		{Key: "registry.instance", Value: 1},
		{Key: "registry.registry", Value: 1},
	}))
	if err != nil {
		return resp, err
	}
	for regCursor.Next(ctx) {
		var doc mongoImageLedgerAggregateDoc
		if err := regCursor.Decode(&doc); err != nil {
			regCursor.Close(ctx)
			return resp, err
		}
		if !canSeeTarget(doc.Registry.Cluster, doc.Registry.Instance) {
			continue
		}
		resp.Registries = append(resp.Registries, imageRegistryFromMongo(doc.Registry))
	}
	if err := regCursor.Err(); err != nil {
		regCursor.Close(ctx)
		return resp, err
	}
	_ = regCursor.Close(ctx)

	repoFilter := bson.D{{Key: "kind", Value: "inventory_image_repository"}}
	if filter.Cluster != "" {
		repoFilter = append(repoFilter, bson.E{Key: "repo.cluster", Value: filter.Cluster})
	}
	if filter.Instance != "" {
		repoFilter = append(repoFilter, bson.E{Key: "repo.instance", Value: filter.Instance})
	}
	if filter.Registry != "" {
		repoFilter = append(repoFilter, bson.E{Key: "repo.registry", Value: strings.ToLower(filter.Registry)})
	}
	if !filter.IncludeStale {
		repoFilter = append(repoFilter, bson.E{Key: "repo.stale", Value: false})
	}
	repoCursor, err := assets.Find(ctx, repoFilter, options.Find().SetSort(bson.D{
		{Key: "repo.registry", Value: 1},
		{Key: "repo.project", Value: 1},
		{Key: "repo.image_name", Value: 1},
	}))
	if err != nil {
		return resp, err
	}
	defer repoCursor.Close(ctx)

	type projKey struct{ cluster, instance, registry, project string }
	projAgg := map[projKey]*ImageProjectSummary{}
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))

	for repoCursor.Next(ctx) {
		var doc mongoImageLedgerAggregateDoc
		if err := repoCursor.Decode(&doc); err != nil {
			return resp, err
		}
		r := imageRepositoryFromMongo(doc.Repo, filter.IncludeTags)
		if !canSeeTarget(r.Cluster, r.Instance) {
			continue
		}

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
		resp.Repositories = append(resp.Repositories, r)
	}
	if err := repoCursor.Err(); err != nil {
		return resp, err
	}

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

// GetImageRepositoryDetail returns a single image repository with tags and workloads.
func (s *MongoGatewayStore) GetImageRepositoryDetail(ctx context.Context, auth TokenAuth, repoID string) (*ImageRepositoryRecord, error) {
	if !s.imageLedgerTablesReady(ctx) {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, assetIssue(403, "inventory_forbidden")
	}

	var doc mongoImageLedgerAggregateDoc
	err = s.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_image_repository"},
		{Key: "repo.id", Value: strings.TrimSpace(repoID)},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, assetIssue(404, "image_repository_not_found")
	}
	if err != nil {
		return nil, err
	}
	if !isAdmin && !s.UserCanUseTarget(auth.UserID, doc.Repo.Cluster, doc.Repo.Instance) {
		return nil, assetIssue(403, "inventory_forbidden")
	}
	rec := imageRepositoryFromMongo(doc.Repo, true)
	return &rec, nil
}

func (s *MongoGatewayStore) withAuditedAssetMutation(
	ctx context.Context,
	auth TokenAuth,
	action string,
	cluster, instance string,
	fn func(context.Context) error,
) error {
	_, _, userName, _ := s.resolveMongoInventoryActor(ctx, auth)
	auditID, auditErr := s.StartAudit(AuditEvent{
		UserID:         auth.UserID,
		Username:       userName,
		TokenID:        auth.TokenID,
		Cluster:        cluster,
		Instance:       instance,
		Action:         GatewayAction(action),
		CommandSummary: action,
		Status:         "running",
	})
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := fn(txCtx); err != nil {
			return err
		}
		if auditErr == nil && auditID > 0 {
			_ = s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:   "success",
				Cluster:  cluster,
				Instance: instance,
				EndedAt:  time.Now().UTC(),
			})
		}
		return nil
	})
	if err != nil && auditErr == nil && auditID > 0 {
		_ = s.FinishAudit(auditID, AuditFinish{
			Status:   "error",
			Cluster:  cluster,
			Instance: instance,
			Error:    err.Error(),
			EndedAt:  time.Now().UTC(),
		})
	}
	return err
}

// UpsertImageRegistry creates or updates an image registry source with OCC revision checks.
func (s *MongoGatewayStore) UpsertImageRegistry(ctx context.Context, auth TokenAuth, in imageRegistryUpsertInput) (string, error) {
	if s == nil || s.database == nil {
		return "", errors.New("gateway_mongodb_store_uninitialized")
	}
	var savedID string
	err := s.withAuditedAssetMutation(ctx, auth, "asset:images:upsert_registry", in.Cluster, in.Instance, func(txCtx context.Context) error {
		if err := s.verifyImageTargetAuth(txCtx, auth, in.Cluster, in.Instance); err != nil {
			return err
		}
		assets := s.Collection("assets")
		if in.ID != "" {
			if !monitorID(in.ID) {
				return assetIssue(400, "invalid_registry_id")
			}
			var existingDoc mongoImageLedgerAggregateDoc
			err := assets.FindOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_image_registry"},
				{Key: "registry.id", Value: in.ID},
			}).Decode(&existingDoc)
			if errors.Is(err, mongo.ErrNoDocuments) {
				return assetIssue(404, "image_registry_not_found")
			}
			if err != nil {
				return err
			}
			oldRec := existingDoc.Registry
			if err := s.verifyImageTargetAuth(txCtx, auth, oldRec.Cluster, oldRec.Instance); err != nil {
				return err
			}
			if in.ExpectedRevision > 0 && oldRec.Revision != in.ExpectedRevision {
				return assetIssue(409, "record_conflict")
			}
			oldRec.IdentityKey = in.IdentityKey
			oldRec.Cluster = in.Cluster
			oldRec.Instance = in.Instance
			oldRec.Registry = in.Registry
			oldRec.Name = in.Name
			oldRec.EndpointURL = in.EndpointURL
			oldRec.Provider = in.Provider
			oldRec.CredentialName = in.CredentialName
			oldRec.TLSInsecure = in.TLSInsecure
			oldRec.Enabled = in.Enabled
			oldRec.UpdatedAt = in.Now
			oldRec.Revision++
			if _, err := assets.ReplaceOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "inventory_image_registry"},
					{Key: "registry.id", Value: in.ID},
				},
				buildMongoImageRegistryDoc(oldRec),
			); err != nil {
				if mongo.IsDuplicateKeyError(err) {
					return assetIssue(409, "image_registry_exists")
				}
				return err
			}
			savedID = in.ID
			return nil
		}

		savedID = "imgr_" + agentserver.RandomHex(8)
		rec := mongoImageRegistryRecord{
			ID:             savedID,
			IdentityKey:    in.IdentityKey,
			Cluster:        in.Cluster,
			Instance:       in.Instance,
			Registry:       in.Registry,
			Name:           in.Name,
			EndpointURL:    in.EndpointURL,
			Provider:       in.Provider,
			CredentialName: in.CredentialName,
			TLSInsecure:    in.TLSInsecure,
			AutoDiscovered: false,
			Enabled:        in.Enabled,
			ScanStatus:     "pending",
			CreatedBy:      in.ActorID,
			CreatedAt:      in.Now,
			UpdatedAt:      in.Now,
			Revision:       1,
		}
		if _, err := assets.InsertOne(txCtx, buildMongoImageRegistryDoc(rec)); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return assetIssue(409, "image_registry_exists")
			}
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return savedID, nil
}

// DeleteImageRegistry removes a registry source and optionally deletes its repositories.
func (s *MongoGatewayStore) DeleteImageRegistry(ctx context.Context, auth TokenAuth, id string, deleteRepositories bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.withAuditedAssetMutation(ctx, auth, "asset:images:delete_registry", "", "", func(txCtx context.Context) error {
		assets := s.Collection("assets")
		var doc mongoImageLedgerAggregateDoc
		err := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_registry"},
			{Key: "registry.id", Value: id},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return assetIssue(404, "image_registry_not_found")
		}
		if err != nil {
			return err
		}
		if err := s.verifyImageTargetAuth(txCtx, auth, doc.Registry.Cluster, doc.Registry.Instance); err != nil {
			return err
		}
		if _, err := assets.DeleteOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_registry"},
			{Key: "registry.id", Value: id},
		}); err != nil {
			return err
		}
		if deleteRepositories {
			if _, err := assets.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "inventory_image_repository"},
				{Key: "repo.cluster", Value: doc.Registry.Cluster},
				{Key: "repo.instance", Value: doc.Registry.Instance},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "repo.registry_id", Value: id}},
					bson.D{{Key: "repo.registry", Value: strings.ToLower(doc.Registry.Registry)}},
				}},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteImageRepository removes an image repository record from assets.
func (s *MongoGatewayStore) DeleteImageRepository(ctx context.Context, auth TokenAuth, id string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.withAuditedAssetMutation(ctx, auth, "asset:images:delete_repository", "", "", func(txCtx context.Context) error {
		assets := s.Collection("assets")
		var doc mongoImageLedgerAggregateDoc
		err := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_repository"},
			{Key: "repo.id", Value: id},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return assetIssue(404, "image_repository_not_found")
		}
		if err != nil {
			return err
		}
		if err := s.verifyImageTargetAuth(txCtx, auth, doc.Repo.Cluster, doc.Repo.Instance); err != nil {
			return err
		}
		_, err = assets.DeleteOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_image_repository"},
			{Key: "repo.id", Value: id},
		})
		return err
	})
}

var _ imageLedgerPersistence = (*MongoGatewayStore)(nil)
