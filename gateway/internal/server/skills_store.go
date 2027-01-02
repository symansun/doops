package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func mongoSkillStorageRoot(dataDir string) string {
	dir := strings.TrimSpace(dataDir)
	if dir == "" || dir == "." {
		return ""
	}
	return filepath.Join(dir, "skills")
}

func seedMongoBuiltinSystemSkills(ctx context.Context, s *MongoGatewayStore) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if err := requireBuiltinSkillPackages(); err != nil {
		return err
	}
	root := mongoSkillStorageRoot(s.dataDir)
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	skillsCol := s.Collection("skills")

	for _, spec := range builtinSystemSkills {
		skillMD, files, err := loadBuiltinSkillPackage(spec)
		if err != nil {
			return err
		}
		embeddedSHA := computeSkillSHA256(skillMD, files)

		var existingDoc mongoSkillsAggregateDoc
		err = skillsCol.FindOne(ctx, bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "skill.slug", Value: spec.Slug},
		}).Decode(&existingDoc)
		hasExisting := err == nil
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return err
		}
		stored := storedBuiltinSkillMeta{}
		if hasExisting {
			stored = storedBuiltinSkillMeta{
				exists:      true,
				sha256:      strings.TrimSpace(existingDoc.Skill.SHA256),
				ownerID:     strings.TrimSpace(existingDoc.Skill.OwnerID),
				createdAtMs: existingDoc.Skill.CreatedAtMs,
				updatedAtMs: existingDoc.Skill.UpdatedAtMs,
				hasInlineMD: strings.TrimSpace(existingDoc.Skill.SkillMD) != "",
			}
		}

		effectiveMD := skillMD
		effectiveFiles := files
		if root != "" {
			if diskMD, diskFiles, ok := readSkillFilesFromRoot(root, spec.Slug); ok {
				diskSHA := computeSkillSHA256(diskMD, diskFiles)
				if shouldAutoRefreshOnDiskBuiltinSkill(root, spec.Slug, diskSHA, embeddedSHA, stored) {
					if _, err := writeSkillFilesToRoot(root, spec.Slug, skillMD, files); err != nil {
						return err
					}
					writeBuiltinSkillMarker(root, spec.Slug, embeddedSHA)
				} else {
					migratedFiles := mergeEmbeddedBuiltinManifest(diskFiles, files)
					if len(migratedFiles) != len(diskFiles) {
						if _, err := writeSkillFilesToRoot(root, spec.Slug, diskMD, migratedFiles); err != nil {
							return err
						}
					}
					effectiveMD = diskMD
					effectiveFiles = migratedFiles
				}
			} else {
				customizedFromDB := false
				if hasExisting {
					if strings.TrimSpace(existingDoc.Skill.SkillMD) != "" {
						effectiveMD = existingDoc.Skill.SkillMD
						customizedFromDB = true
					}
					if len(existingDoc.Skill.Files) > 0 {
						effectiveFiles = existingDoc.Skill.Files
						customizedFromDB = true
					}
				}
				effectiveFiles = mergeEmbeddedBuiltinManifest(effectiveFiles, files)
				if _, err := writeSkillFilesToRoot(root, spec.Slug, effectiveMD, effectiveFiles); err != nil {
					return err
				}
				if !customizedFromDB && computeSkillSHA256(effectiveMD, effectiveFiles) == embeddedSHA {
					writeBuiltinSkillMarker(root, spec.Slug, embeddedSHA)
				}
			}
		}

		metadata, err := parseBuiltinSkillPackageMetadata(spec.Slug, effectiveMD, effectiveFiles)
		if err != nil {
			return err
		}
		sha := computeSkillSHA256(effectiveMD, effectiveFiles)
		fileCount := len(effectiveFiles)
		_, uiManifestJSON, uiManifestErr := parseSkillUIManifestFromFiles(spec.Slug, effectiveFiles)
		uiManifestErrStr := ""
		if uiManifestErr != nil {
			uiManifestJSON = ""
			uiManifestErrStr = uiManifestErr.Error()
		}

		if !hasExisting {
			doc := buildMongoPlatformSkillDoc(platformSkillRecord{
				Slug:            spec.Slug,
				Name:            metadata.Name,
				Description:     metadata.Description,
				Scope:           "system",
				Category:        metadata.Category,
				Enabled:         true,
				SkillMD:         "",
				Files:           []agentserver.PlatformSkillFile{},
				FileCount:       fileCount,
				SHA256:          sha,
				OwnerID:         "system",
				OwnerName:       "DoOps 系统内置",
				CreatedAtMs:     nowMs,
				UpdatedAtMs:     nowMs,
				UIManifestJSON:  uiManifestJSON,
				UIManifestError: uiManifestErrStr,
			}, now)
			if _, err := skillsCol.InsertOne(ctx, doc); err != nil && !mongo.IsDuplicateKeyError(err) {
				return err
			}
			continue
		}

		setDoc := bson.D{
			{Key: "skill.name", Value: metadata.Name},
			{Key: "skill.description", Value: metadata.Description},
			{Key: "skill.category", Value: metadata.Category},
			{Key: "skill.file_count", Value: fileCount},
			{Key: "skill.sha256", Value: sha},
			{Key: "skill.ui_manifest_json", Value: uiManifestJSON},
			{Key: "skill.ui_manifest_error", Value: uiManifestErrStr},
		}
		if root != "" {
			setDoc = append(setDoc,
				bson.E{Key: "skill.skill_md", Value: ""},
				bson.E{Key: "skill.files", Value: []agentserver.PlatformSkillFile{}},
			)
		}
		if _, err := skillsCol.UpdateOne(ctx, bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "skill.slug", Value: spec.Slug},
		}, bson.D{{Key: "$set", Value: setDoc}}); err != nil {
			return err
		}
	}
	for _, slug := range retiredBuiltinSystemSkills {
		delRes, err := skillsCol.DeleteOne(ctx, bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "skill.slug", Value: slug},
			{Key: "skill.scope", Value: "system"},
			{Key: "skill.owner_id", Value: "system"},
		})
		if err != nil {
			return err
		}
		if delRes != nil && delRes.DeletedCount > 0 && root != "" {
			_ = os.RemoveAll(filepath.Join(root, slug))
			clearBuiltinSkillMarker(root, slug)
		}
	}
	return nil
}

type mongoPlatformMCPServerRecord struct {
	Slug            string   `bson:"slug"`
	Name            string   `bson:"name"`
	Description     string   `bson:"description"`
	Scope           string   `bson:"scope"`
	Transport       string   `bson:"transport"`
	Command         string   `bson:"command"`
	Args            []string `bson:"args"`
	URL             string   `bson:"url"`
	EnvStored       string   `bson:"env_stored"`
	HeadersStored   string   `bson:"headers_stored"`
	TargetModes     []string `bson:"target_modes"`
	ReadTools       []string `bson:"read_tools"`
	ApplyTools      []string `bson:"apply_tools"`
	Enabled         bool     `bson:"enabled"`
	AutoStart       bool     `bson:"auto_start"`
	ToolTimeoutSecs int      `bson:"tool_timeout_secs"`
	LastProbeStatus string   `bson:"last_probe_status"`
	LastProbeError  string   `bson:"last_probe_error"`
	LastProbeAtMs   int64    `bson:"last_probe_at_ms"`
	LastLatencyMs   int64    `bson:"last_latency_ms"`
	ToolsJSON       string   `bson:"tools_json"`
	OwnerID         string   `bson:"owner_id"`
	OwnerName       string   `bson:"owner_name"`
	CreatedAtMs     int64    `bson:"created_at_ms"`
	UpdatedAtMs     int64    `bson:"updated_at_ms"`
}

type mongoPlatformSkillRecord struct {
	Slug            string                          `bson:"slug"`
	Name            string                          `bson:"name"`
	Description     string                          `bson:"description"`
	Scope           string                          `bson:"scope"`
	Category        string                          `bson:"category"`
	Enabled         bool                            `bson:"enabled"`
	SkillMD         string                          `bson:"skill_md"`
	Files           []agentserver.PlatformSkillFile `bson:"files"`
	FileCount       int                             `bson:"file_count"`
	SHA256          string                          `bson:"sha256"`
	OwnerID         string                          `bson:"owner_id"`
	OwnerName       string                          `bson:"owner_name"`
	CreatedAtMs     int64                           `bson:"created_at_ms"`
	UpdatedAtMs     int64                           `bson:"updated_at_ms"`
	LastRunAtMs     int64                           `bson:"last_run_at_ms"`
	RunCount        int                             `bson:"run_count"`
	UIManifestJSON  string                          `bson:"ui_manifest_json"`
	UIManifestError string                          `bson:"ui_manifest_error"`
}

type mongoSkillPolicyRecord struct {
	SkillSlug   string `bson:"skill_slug"`
	TargetMode  string `bson:"target_mode"`
	UpdatedBy   string `bson:"updated_by"`
	UpdatedAtMs int64  `bson:"updated_at_ms"`
}

type mongoSkillTargetBindingRecord struct {
	SkillSlug   string `bson:"skill_slug"`
	Cluster     string `bson:"cluster"`
	Instance    string `bson:"instance"`
	CreatedBy   string `bson:"created_by"`
	CreatedAtMs int64  `bson:"created_at_ms"`
}

type mongoPluginConfigRecord struct {
	ID          string `bson:"id"`
	ScenarioID  string `bson:"scenario_id"`
	Revision    int64  `bson:"revision"`
	UpdatedBy   string `bson:"updated_by"`
	UpdatedAtMs int64  `bson:"updated_at_ms"`
}

type mongoPluginOverrideRecord struct {
	PluginID    string `bson:"plugin_id"`
	Enabled     bool   `bson:"enabled"`
	UpdatedBy   string `bson:"updated_by"`
	UpdatedAtMs int64  `bson:"updated_at_ms"`
}

type mongoTargetModelPolicyRecord struct {
	Cluster          string `bson:"cluster"`
	Instance         string `bson:"instance"`
	UsePlatformModel bool   `bson:"use_platform_model"`
	UpdatedBy        string `bson:"updated_by"`
	UpdatedAt        string `bson:"updated_at"`
}

type mongoSkillsAggregateDoc struct {
	Kind        string                        `bson:"kind"`
	Status      string                        `bson:"status"`
	UpdatedAt   string                        `bson:"updated_at"`
	MCP         mongoPlatformMCPServerRecord  `bson:"mcp,omitempty"`
	Skill       mongoPlatformSkillRecord      `bson:"skill,omitempty"`
	Policy      mongoSkillPolicyRecord        `bson:"policy,omitempty"`
	Binding     mongoSkillTargetBindingRecord `bson:"binding,omitempty"`
	Config      mongoPluginConfigRecord       `bson:"config,omitempty"`
	Override    mongoPluginOverrideRecord     `bson:"override,omitempty"`
	TargetModel mongoTargetModelPolicyRecord  `bson:"target_model,omitempty"`
}

type mongoMonitorScheduleDoc struct {
	Kind      string                `bson:"kind"`
	Status    string                `bson:"status"`
	UpdatedAt string                `bson:"updated_at"`
	Schedule  monitorScheduleRecord `bson:"schedule"`
}

func buildMongoMCPServerDoc(rec platformMCPServerRecord, envStored, headersStored string, now time.Time) bson.D {
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}
	toolsRaw, _ := json.Marshal(rec.Tools)
	if len(toolsRaw) == 0 || string(toolsRaw) == "null" {
		toolsRaw = []byte("[]")
	}
	return bson.D{
		{Key: "kind", Value: "platform_mcp_server"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "mcp", Value: mongoPlatformMCPServerRecord{
			Slug:            rec.Slug,
			Name:            rec.Name,
			Description:     rec.Description,
			Scope:           rec.Scope,
			Transport:       rec.Transport,
			Command:         rec.Command,
			Args:            rec.Args,
			URL:             rec.URL,
			EnvStored:       envStored,
			HeadersStored:   headersStored,
			TargetModes:     rec.TargetModes,
			ReadTools:       rec.ReadTools,
			ApplyTools:      rec.ApplyTools,
			Enabled:         rec.Enabled,
			AutoStart:       rec.AutoStart,
			ToolTimeoutSecs: rec.ToolTimeoutSecs,
			LastProbeStatus: rec.LastProbeStatus,
			LastProbeError:  rec.LastProbeError,
			LastProbeAtMs:   rec.LastProbeAtMs,
			LastLatencyMs:   rec.LastLatencyMs,
			ToolsJSON:       string(toolsRaw),
			OwnerID:         rec.OwnerID,
			OwnerName:       rec.OwnerName,
			CreatedAtMs:     rec.CreatedAtMs,
			UpdatedAtMs:     rec.UpdatedAtMs,
		}},
	}
}

func buildMongoPlatformSkillDoc(rec platformSkillRecord, now time.Time) bson.D {
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}
	files := rec.Files
	if files == nil {
		files = []agentserver.PlatformSkillFile{}
	}
	return bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "skill", Value: mongoPlatformSkillRecord{
			Slug:            rec.Slug,
			Name:            rec.Name,
			Description:     rec.Description,
			Scope:           rec.Scope,
			Category:        rec.Category,
			Enabled:         rec.Enabled,
			SkillMD:         rec.SkillMD,
			Files:           files,
			FileCount:       rec.FileCount,
			SHA256:          rec.SHA256,
			OwnerID:         rec.OwnerID,
			OwnerName:       rec.OwnerName,
			CreatedAtMs:     rec.CreatedAtMs,
			UpdatedAtMs:     rec.UpdatedAtMs,
			LastRunAtMs:     rec.LastRunAtMs,
			RunCount:        rec.RunCount,
			UIManifestJSON:  rec.UIManifestJSON,
			UIManifestError: rec.UIManifestError,
		}},
	}
}

func buildMongoSkillPolicyDoc(slug, mode, actorID string, nowMs int64, now time.Time) bson.D {
	return bson.D{
		{Key: "kind", Value: "platform_skill_policy"},
		{Key: "status", Value: mode},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "policy", Value: mongoSkillPolicyRecord{
			SkillSlug:   slug,
			TargetMode:  mode,
			UpdatedBy:   actorID,
			UpdatedAtMs: nowMs,
		}},
	}
}

func buildMongoSkillTargetBindingDoc(slug string, target monitorTargetRef, actorID string, nowMs int64, now time.Time) bson.D {
	return bson.D{
		{Key: "kind", Value: "platform_skill_target_binding"},
		{Key: "status", Value: "active"},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "binding", Value: mongoSkillTargetBindingRecord{
			SkillSlug:   slug,
			Cluster:     target.Cluster,
			Instance:    target.Instance,
			CreatedBy:   actorID,
			CreatedAtMs: nowMs,
		}},
	}
}

func buildMongoPluginConfigDoc(scenarioID string, revision int64, actor string, nowMs int64, now time.Time) bson.D {
	return bson.D{
		{Key: "kind", Value: "platform_plugin_config"},
		{Key: "status", Value: scenarioID},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "config", Value: mongoPluginConfigRecord{
			ID:          pluginConfigRowID,
			ScenarioID:  scenarioID,
			Revision:    revision,
			UpdatedBy:   actor,
			UpdatedAtMs: nowMs,
		}},
	}
}

func buildMongoPluginOverrideDoc(pluginID string, enabled bool, actor string, nowMs int64, now time.Time) bson.D {
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	return bson.D{
		{Key: "kind", Value: "platform_plugin_override"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: formatTime(now.UTC())},
		{Key: "override", Value: mongoPluginOverrideRecord{
			PluginID:    pluginID,
			Enabled:     enabled,
			UpdatedBy:   actor,
			UpdatedAtMs: nowMs,
		}},
	}
}

func buildMongoPlatformModelPolicyDoc(credentialID, actorID string, updatedAt time.Time) bson.D {
	updatedText := formatTime(updatedAt.UTC())
	return bson.D{
		{Key: "kind", Value: "platform_model_policy"},
		{Key: "status", Value: "active"},
		{Key: "updated_at", Value: updatedText},
		{Key: "policy", Value: bson.D{
			{Key: "id", Value: platformModelPolicyRowID},
			{Key: "shared_credential_id", Value: credentialID},
			{Key: "updated_by", Value: actorID},
			{Key: "updated_at", Value: updatedText},
		}},
	}
}

func buildMongoTargetModelPolicyDoc(cluster, instance string, usePlatformModel bool, actorID string, updatedAt time.Time) bson.D {
	updatedText := formatTime(updatedAt.UTC())
	status := "target_only"
	if usePlatformModel {
		status = "platform_allowed"
	}
	return bson.D{
		{Key: "kind", Value: "target_model_policy"},
		{Key: "status", Value: status},
		{Key: "updated_at", Value: updatedText},
		{Key: "policy", Value: mongoTargetModelPolicyRecord{
			Cluster:          cluster,
			Instance:         instance,
			UsePlatformModel: usePlatformModel,
			UpdatedBy:        actorID,
			UpdatedAt:        updatedText,
		}},
	}
}

// LookupUserNameByID resolves a user's display name from users.
func (s *MongoGatewayStore) LookupUserNameByID(ctx context.Context, userID string) (string, bool) {
	if s == nil || s.database == nil || strings.TrimSpace(userID) == "" {
		return "", false
	}
	user, found, err := s.findUserByIDAny(ctx, strings.TrimSpace(userID))
	if err != nil || !found {
		return "", false
	}
	trimmed := strings.TrimSpace(user.Name)
	return trimmed, trimmed != ""
}

// ListMonitorSchedules reads monitor schedule records from the runs collection.
func (s *MongoGatewayStore) ListMonitorSchedules(ctx context.Context) ([]monitorScheduleRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("runs").Find(
		ctx,
		bson.D{{Key: "kind", Value: "monitor_schedule"}},
		options.Find().SetSort(bson.D{
			{Key: "schedule.enabled", Value: -1},
			{Key: "schedule.created_at", Value: -1},
			{Key: "schedule.id", Value: -1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	out := []monitorScheduleRecord{}
	for cursor.Next(ctx) {
		var doc mongoMonitorScheduleDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := doc.Schedule
		if rec.Targets == nil {
			rec.Targets = []monitorTargetRef{}
		}
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		rec.Skills = normalizeSkillSlugs(rec.Skills)
		rec.Prompt = strings.TrimSpace(rec.Prompt)
		rec.Command = strings.TrimSpace(rec.Command)
		rec.Thresholds = normalizeMonitorThresholds(rec.Thresholds)
		out = append(out, rec)
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) encodePlatformMCPSecretMap(slug, field string, m map[string]string) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return s.encryptSecretWithAAD(string(raw), mcpSecretAAD(slug, field))
}

func (s *MongoGatewayStore) decodePlatformMCPSecretMap(slug, field, stored string) (map[string]string, error) {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" || trimmed == "{}" {
		return nil, nil
	}
	plain := trimmed
	if hasSecretEnvelopePrefix(trimmed, secretEnvelopePrefixV2) {
		var err error
		plain, err = s.decryptSecretWithAAD(trimmed, mcpSecretAAD(slug, field))
		if err != nil {
			return nil, err
		}
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *MongoGatewayStore) platformMCPServerFromMongo(rec mongoPlatformMCPServerRecord, isAdmin bool) (platformMCPServerRecord, error) {
	out := platformMCPServerRecord{
		Slug:            rec.Slug,
		Name:            rec.Name,
		Description:     rec.Description,
		Scope:           rec.Scope,
		Transport:       rec.Transport,
		Command:         rec.Command,
		Args:            append([]string{}, rec.Args...),
		URL:             rec.URL,
		Enabled:         rec.Enabled,
		AutoStart:       rec.AutoStart,
		ToolTimeoutSecs: rec.ToolTimeoutSecs,
		TargetModes:     append([]string{}, rec.TargetModes...),
		ReadTools:       append([]string{}, rec.ReadTools...),
		ApplyTools:      append([]string{}, rec.ApplyTools...),
		LastProbeStatus: rec.LastProbeStatus,
		LastProbeError:  rec.LastProbeError,
		LastProbeAtMs:   rec.LastProbeAtMs,
		LastLatencyMs:   rec.LastLatencyMs,
		OwnerID:         rec.OwnerID,
		OwnerName:       rec.OwnerName,
		CreatedAtMs:     rec.CreatedAtMs,
		UpdatedAtMs:     rec.UpdatedAtMs,
	}
	if out.Args == nil {
		out.Args = []string{}
	}
	if out.TargetModes == nil {
		out.TargetModes = []string{}
	}
	if out.ReadTools == nil {
		out.ReadTools = []string{}
	}
	if out.ApplyTools == nil {
		out.ApplyTools = []string{}
	}
	out.Tools = []agentserver.McpToolMeta{}
	if strings.TrimSpace(rec.ToolsJSON) != "" {
		_ = json.Unmarshal([]byte(rec.ToolsJSON), &out.Tools)
	}
	envMap, err := s.decodePlatformMCPSecretMap(rec.Slug, "env", rec.EnvStored)
	if err != nil {
		return out, err
	}
	headersMap, err := s.decodePlatformMCPSecretMap(rec.Slug, "headers", rec.HeadersStored)
	if err != nil {
		return out, err
	}
	out.Env = envMap
	out.Headers = headersMap
	out.EnvKeys = mcpSortedKeys(envMap)
	out.HeaderKeys = mcpSortedKeys(headersMap)
	if out.Scope != "system" {
		out.CanEdit = isAdmin
		out.CanDelete = isAdmin
	}
	return out, nil
}

// ListPlatformMCPServers lists visible MCP server definitions ordered with
// system servers first, then newest updated_at_ms, then slug.
func (s *MongoGatewayStore) ListPlatformMCPServers(ctx context.Context, auth TokenAuth) ([]platformMCPServerRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	cursor, err := s.Collection("skills").Find(ctx, bson.D{{Key: "kind", Value: "platform_mcp_server"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	out := []platformMCPServerRecord{}
	for cursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec, err := s.platformMCPServerFromMongo(doc.MCP, isAdmin)
		if err != nil {
			return nil, err
		}
		if !isAdmin && rec.Scope != "system" && (!rec.Enabled || rec.OwnerID != auth.UserID) {
			continue
		}
		out = append(out, rec)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		sysI := out[i].Scope == "system"
		sysJ := out[j].Scope == "system"
		if sysI != sysJ {
			return sysI
		}
		if out[i].UpdatedAtMs != out[j].UpdatedAtMs {
			return out[i].UpdatedAtMs > out[j].UpdatedAtMs
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

// GetPlatformMCPServer returns one MCP server visible to auth or sql.ErrNoRows.
func (s *MongoGatewayStore) GetPlatformMCPServer(ctx context.Context, auth TokenAuth, slug string) (platformMCPServerRecord, error) {
	if s == nil || s.database == nil {
		return platformMCPServerRecord{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	var doc mongoSkillsAggregateDoc
	err := s.Collection("skills").FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_mcp_server"},
		{Key: "mcp.slug", Value: slug},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return platformMCPServerRecord{}, sql.ErrNoRows
	}
	if err != nil {
		return platformMCPServerRecord{}, err
	}
	rec, err := s.platformMCPServerFromMongo(doc.MCP, isAdmin)
	if err != nil {
		return rec, err
	}
	if !isAdmin && rec.Scope != "system" && (!rec.Enabled || rec.OwnerID != auth.UserID) {
		return platformMCPServerRecord{}, sql.ErrNoRows
	}
	return rec, nil
}

// UpsertPlatformMCPServer stores a custom MCP server with encrypted env and header maps.
func (s *MongoGatewayStore) UpsertPlatformMCPServer(ctx context.Context, rec platformMCPServerRecord) (platformMCPServerRecord, error) {
	if s == nil || s.database == nil {
		return rec, errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = nowMs
	}
	rec.UpdatedAtMs = nowMs
	rec.Scope = "custom"
	envStored, err := s.encodePlatformMCPSecretMap(rec.Slug, "env", rec.Env)
	if err != nil {
		return rec, err
	}
	headersStored, err := s.encodePlatformMCPSecretMap(rec.Slug, "headers", rec.Headers)
	if err != nil {
		return rec, err
	}
	rec.EnvKeys = mcpSortedKeys(rec.Env)
	rec.HeaderKeys = mcpSortedKeys(rec.Headers)

	args := rec.Args
	if args == nil {
		args = []string{}
	}
	targetModes := rec.TargetModes
	if targetModes == nil {
		targetModes = []string{}
	}
	readTools := rec.ReadTools
	if readTools == nil {
		readTools = []string{}
	}
	applyTools := rec.ApplyTools
	if applyTools == nil {
		applyTools = []string{}
	}
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}

	_, err = s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_mcp_server"},
			{Key: "mcp.slug", Value: rec.Slug},
		},
		bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "platform_mcp_server"},
				{Key: "mcp.slug", Value: rec.Slug},
				{Key: "mcp.scope", Value: "custom"},
				{Key: "mcp.tools_json", Value: "[]"},
				{Key: "mcp.owner_id", Value: rec.OwnerID},
				{Key: "mcp.owner_name", Value: rec.OwnerName},
				{Key: "mcp.last_probe_error", Value: ""},
				{Key: "mcp.created_at_ms", Value: rec.CreatedAtMs},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: status},
				{Key: "updated_at", Value: formatTime(now)},
				{Key: "mcp.name", Value: rec.Name},
				{Key: "mcp.description", Value: rec.Description},
				{Key: "mcp.transport", Value: rec.Transport},
				{Key: "mcp.command", Value: rec.Command},
				{Key: "mcp.args", Value: args},
				{Key: "mcp.url", Value: rec.URL},
				{Key: "mcp.env_stored", Value: envStored},
				{Key: "mcp.headers_stored", Value: headersStored},
				{Key: "mcp.target_modes", Value: targetModes},
				{Key: "mcp.read_tools", Value: readTools},
				{Key: "mcp.apply_tools", Value: applyTools},
				{Key: "mcp.enabled", Value: rec.Enabled},
				{Key: "mcp.auto_start", Value: rec.AutoStart},
				{Key: "mcp.tool_timeout_secs", Value: rec.ToolTimeoutSecs},
				{Key: "mcp.updated_at_ms", Value: rec.UpdatedAtMs},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return rec, err
}

// TogglePlatformMCPServer updates enabled state for a custom MCP server.
func (s *MongoGatewayStore) TogglePlatformMCPServer(ctx context.Context, slug string, enabled bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	res, err := s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_mcp_server"},
			{Key: "mcp.slug", Value: slug},
			{Key: "mcp.scope", Value: "custom"},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: status},
			{Key: "updated_at", Value: formatTime(now)},
			{Key: "mcp.enabled", Value: enabled},
			{Key: "mcp.updated_at_ms", Value: now.UnixMilli()},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeletePlatformMCPServer deletes a custom MCP server by slug.
func (s *MongoGatewayStore) DeletePlatformMCPServer(ctx context.Context, slug string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	res, err := s.Collection("skills").DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "platform_mcp_server"},
		{Key: "mcp.slug", Value: slug},
		{Key: "mcp.scope", Value: "custom"},
	})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SavePlatformMCPProbeResult persists sanitized probe diagnostics and tool metadata.
func (s *MongoGatewayStore) SavePlatformMCPProbeResult(ctx context.Context, res agentserver.McpInspectServerResult) {
	if s == nil || s.database == nil {
		return
	}
	toolsJSON, _ := json.Marshal(res.Tools)
	now := time.Now().UTC()
	_, _ = s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_mcp_server"},
			{Key: "mcp.slug", Value: res.Name},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "updated_at", Value: formatTime(now)},
			{Key: "mcp.last_probe_status", Value: res.Status},
			{Key: "mcp.last_probe_error", Value: agentserver.TrimTail(agentserver.SanitizeSecretText(res.Error), 300)},
			{Key: "mcp.last_probe_at_ms", Value: now.UnixMilli()},
			{Key: "mcp.last_latency_ms", Value: res.LatencyMs},
			{Key: "mcp.tools_json", Value: string(toolsJSON)},
		}}},
	)
}

func (s *MongoGatewayStore) reconcilePluginDeclaredMCPServer(
	ctx context.Context,
	previousManifest, nextManifest *SkillPluginManifest,
	enabled bool,
	ownerID, ownerName string,
) {
	if s == nil || s.database == nil {
		return
	}
	var prevSlug, nextSlug string
	if previousManifest != nil && previousManifest.MCPServer != nil {
		prevSlug = previousManifest.MCPServer.Slug
	}
	if nextManifest != nil && nextManifest.MCPServer != nil {
		nextSlug = nextManifest.MCPServer.Slug
	}
	if prevSlug != "" && prevSlug != nextSlug && prevSlug != agentserver.McpDomainDoops {
		_ = s.DeletePlatformMCPServer(ctx, prevSlug)
	}
	if nextManifest == nil || nextManifest.MCPServer == nil {
		return
	}
	ms := nextManifest.MCPServer
	if ms.Slug == "" || ms.Slug == agentserver.McpDomainDoops {
		return
	}
	if existing, err := s.GetPlatformMCPServer(ctx, TokenAuth{UserID: "system"}, ms.Slug); err == nil && existing.Scope == "system" {
		return
	}
	_, _ = s.UpsertPlatformMCPServer(ctx, platformMCPServerRecord{
		Slug:            ms.Slug,
		Name:            ms.Name,
		Description:     ms.Description,
		Scope:           "custom",
		Transport:       ms.Transport,
		Command:         ms.Command,
		Args:            append([]string(nil), ms.Args...),
		URL:             ms.URL,
		TargetModes:     append([]string(nil), nextManifest.Capabilities.TargetModes...),
		ReadTools:       append([]string(nil), ms.ReadTools...),
		ApplyTools:      append([]string(nil), ms.ApplyTools...),
		Enabled:         enabled,
		AutoStart:       true,
		ToolTimeoutSecs: ms.ToolTimeoutSecs,
		OwnerID:         ownerID,
		OwnerName:       ownerName,
	})
}

func platformSkillFromMongo(rec mongoPlatformSkillRecord, userID string, isAdmin, includeBody bool) platformSkillRecord {
	out := platformSkillRecord{
		Slug:            rec.Slug,
		Name:            rec.Name,
		Description:     rec.Description,
		Scope:           rec.Scope,
		Category:        rec.Category,
		Enabled:         rec.Enabled,
		SHA256:          rec.SHA256,
		OwnerID:         rec.OwnerID,
		OwnerName:       rec.OwnerName,
		CreatedAtMs:     rec.CreatedAtMs,
		UpdatedAtMs:     rec.UpdatedAtMs,
		LastRunAtMs:     rec.LastRunAtMs,
		RunCount:        rec.RunCount,
		UIManifestJSON:  rec.UIManifestJSON,
		UIManifestError: rec.UIManifestError,
	}
	if rec.FileCount > 0 {
		out.FileCount = rec.FileCount
	} else {
		out.FileCount = len(rec.Files)
	}
	if includeBody {
		out.SkillMD = rec.SkillMD
		out.Files = append([]agentserver.PlatformSkillFile(nil), rec.Files...)
	}
	out.HasUIPlugin = out.UIManifestJSON != "" && out.UIManifestError == ""
	out.Entrypoint = resolveSkillEntrypoint(rec.SkillMD, rec.Files)
	out.ExecMode = resolveSkillExecMode(rec.SkillMD, out.Entrypoint)
	if out.Scope == "system" {
		out.CanEdit = isAdmin
		out.CanDelete = isAdmin && !isBuiltinSystemSkill(out.Slug)
	} else {
		out.CanEdit = isAdmin || (userID != "" && out.OwnerID == userID)
		out.CanDelete = out.CanEdit
	}
	return out
}

func (s *MongoGatewayStore) filterVisibleSkillTargets(auth TokenAuth, isAdmin bool, targets []monitorTargetRef) []monitorTargetRef {
	if len(targets) == 0 {
		return []monitorTargetRef{}
	}
	if isAdmin || auth.UserID == "system" {
		out := make([]monitorTargetRef, len(targets))
		copy(out, targets)
		return out
	}
	out := make([]monitorTargetRef, 0, len(targets))
	for _, t := range targets {
		if s.UserCanUseTarget(auth.UserID, t.Cluster, t.Instance) {
			out = append(out, t)
		}
	}
	return out
}

func (s *MongoGatewayStore) hydrateSkillTargetPolicies(ctx context.Context, auth TokenAuth, isAdmin bool, records []platformSkillRecord) {
	if len(records) == 0 || s == nil || s.database == nil {
		return
	}
	skillsCol := s.Collection("skills")
	modes := make(map[string]string)
	if cursor, err := skillsCol.Find(ctx, bson.D{{Key: "kind", Value: "platform_skill_policy"}}); err == nil {
		for cursor.Next(ctx) {
			var doc mongoSkillsAggregateDoc
			if cursor.Decode(&doc) == nil {
				if norm, ok := normalizeSkillTargetMode(doc.Policy.TargetMode); ok {
					modes[doc.Policy.SkillSlug] = norm
				}
			}
		}
		_ = cursor.Close(ctx)
	}

	bindings := make(map[string][]monitorTargetRef)
	if cursor, err := skillsCol.Find(
		ctx,
		bson.D{{Key: "kind", Value: "platform_skill_target_binding"}},
		options.Find().SetSort(bson.D{
			{Key: "binding.skill_slug", Value: 1},
			{Key: "binding.cluster", Value: 1},
			{Key: "binding.instance", Value: 1},
		}),
	); err == nil {
		for cursor.Next(ctx) {
			var doc mongoSkillsAggregateDoc
			if cursor.Decode(&doc) == nil {
				bindings[doc.Binding.SkillSlug] = append(bindings[doc.Binding.SkillSlug], monitorTargetRef{
					Cluster:  doc.Binding.Cluster,
					Instance: doc.Binding.Instance,
				})
			}
		}
		_ = cursor.Close(ctx)
	}

	for i := range records {
		rec := &records[i]
		mode, ok := modes[rec.Slug]
		if !ok {
			mode = defaultSkillTargetMode(rec.Scope)
		}
		rec.TargetMode = mode
		if mode == skillTargetModeAll {
			rec.TargetBindings = []monitorTargetRef{}
		} else {
			rec.TargetBindings = s.filterVisibleSkillTargets(auth, isAdmin, bindings[rec.Slug])
		}
	}
}

// ListPlatformSkills lists Skills visible to auth ordered with system skills first.
func (s *MongoGatewayStore) ListPlatformSkills(ctx context.Context, auth TokenAuth, scopeFilter, categoryFilter string, includeBody bool) ([]platformSkillRecord, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	filter := bson.D{{Key: "kind", Value: "platform_skill"}}
	if scopeFilter == "system" || scopeFilter == "custom" {
		filter = append(filter, bson.E{Key: "skill.scope", Value: scopeFilter})
	}
	if !isAdmin {
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "skill.scope", Value: "system"}},
			bson.D{{Key: "skill.owner_id", Value: auth.UserID}},
		}})
	}

	cursor, err := s.Collection("skills").Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	filtered := []platformSkillRecord{}
	skillRoot := mongoSkillStorageRoot(s.dataDir)
	for cursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		rec := platformSkillFromMongo(doc.Skill, auth.UserID, isAdmin, includeBody)
		if includeBody {
			if err := applySkillDiskState(skillRoot, &rec, true); err != nil {
				return nil, err
			}
		}
		if categoryFilter != "" && rec.Category != categoryFilter {
			continue
		}
		filtered = append(filtered, rec)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(filtered, func(i, j int) bool {
		sysI := filtered[i].Scope == "system"
		sysJ := filtered[j].Scope == "system"
		if sysI != sysJ {
			return sysI
		}
		if filtered[i].Category != filtered[j].Category {
			return filtered[i].Category < filtered[j].Category
		}
		return filtered[i].Slug < filtered[j].Slug
	})
	s.hydrateSkillTargetPolicies(ctx, auth, isAdmin, filtered)
	if !isAdmin {
		visible := make([]platformSkillRecord, 0, len(filtered))
		for _, rec := range filtered {
			if rec.Scope == "system" && rec.TargetMode == skillTargetModeTargets && len(rec.TargetBindings) == 0 {
				continue
			}
			visible = append(visible, rec)
		}
		filtered = visible
	}
	return filtered, nil
}

// GetPlatformSkill returns one Skill visible to auth or sql.ErrNoRows.
func (s *MongoGatewayStore) GetPlatformSkill(ctx context.Context, auth TokenAuth, slug string) (platformSkillRecord, error) {
	if s == nil || s.database == nil {
		return platformSkillRecord{}, errors.New("gateway_mongodb_store_uninitialized")
	}
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	var doc mongoSkillsAggregateDoc
	err := s.Collection("skills").FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: slug},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return platformSkillRecord{}, sql.ErrNoRows
	}
	if err != nil {
		return platformSkillRecord{}, err
	}
	rec := platformSkillFromMongo(doc.Skill, auth.UserID, isAdmin, true)
	if err := applySkillDiskState(mongoSkillStorageRoot(s.dataDir), &rec, true); err != nil {
		return platformSkillRecord{}, err
	}
	if !isAdmin && rec.Scope != "system" && rec.OwnerID != auth.UserID {
		return platformSkillRecord{}, sql.ErrNoRows
	}
	single := []platformSkillRecord{rec}
	s.hydrateSkillTargetPolicies(ctx, auth, isAdmin, single)
	if !isAdmin && single[0].Scope == "system" && single[0].TargetMode == skillTargetModeTargets && len(single[0].TargetBindings) == 0 {
		return platformSkillRecord{}, sql.ErrNoRows
	}
	return single[0], nil
}

// UpsertPlatformSkill validates the UI plugin manifest and stores the Skill in MongoDB.
func (s *MongoGatewayStore) UpsertPlatformSkill(ctx context.Context, rec platformSkillRecord) (platformSkillRecord, error) {
	if s == nil || s.database == nil {
		return rec, errors.New("gateway_mongodb_store_uninitialized")
	}
	_, uiManifestJSON, uiManifestErr := parseSkillUIManifestFromFiles(rec.Slug, rec.Files)
	if uiManifestErr != nil {
		return rec, uiManifestErr
	}
	rec.UIManifestJSON = uiManifestJSON
	rec.UIManifestError = ""
	rec.HasUIPlugin = uiManifestJSON != ""

	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = nowMs
	}
	rec.UpdatedAtMs = nowMs
	rec.SHA256 = computeSkillSHA256(rec.SkillMD, rec.Files)
	rec.FileCount = len(rec.Files)
	rec.Entrypoint = resolveSkillEntrypoint(rec.SkillMD, rec.Files)
	rec.ExecMode = resolveSkillExecMode(rec.SkillMD, rec.Entrypoint)

	files := rec.Files
	if files == nil {
		files = []agentserver.PlatformSkillFile{}
	}
	dbSkillMD := rec.SkillMD
	dbFiles := files
	if root := mongoSkillStorageRoot(s.dataDir); root != "" {
		if _, err := writeSkillFilesToRoot(root, rec.Slug, rec.SkillMD, files); err != nil {
			return rec, err
		}
		syncBuiltinSkillMarkerOnUpsert(root, rec.Slug, rec.SHA256)
		// Content lives on the Gateway filesystem; MongoDB keeps only the lightweight metadata index.
		dbSkillMD = ""
		dbFiles = []agentserver.PlatformSkillFile{}
	}
	status := "disabled"
	if rec.Enabled {
		status = "enabled"
	}

	_, err := s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "skill.slug", Value: rec.Slug},
		},
		bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "kind", Value: "platform_skill"},
				{Key: "skill.slug", Value: rec.Slug},
				{Key: "skill.owner_id", Value: rec.OwnerID},
				{Key: "skill.owner_name", Value: rec.OwnerName},
				{Key: "skill.created_at_ms", Value: rec.CreatedAtMs},
				{Key: "skill.last_run_at_ms", Value: rec.LastRunAtMs},
				{Key: "skill.run_count", Value: rec.RunCount},
			}},
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: status},
				{Key: "updated_at", Value: formatTime(now)},
				{Key: "skill.name", Value: rec.Name},
				{Key: "skill.description", Value: rec.Description},
				{Key: "skill.scope", Value: rec.Scope},
				{Key: "skill.category", Value: rec.Category},
				{Key: "skill.enabled", Value: rec.Enabled},
				{Key: "skill.skill_md", Value: dbSkillMD},
				{Key: "skill.files", Value: dbFiles},
				{Key: "skill.file_count", Value: rec.FileCount},
				{Key: "skill.sha256", Value: rec.SHA256},
				{Key: "skill.updated_at_ms", Value: rec.UpdatedAtMs},
				{Key: "skill.ui_manifest_json", Value: rec.UIManifestJSON},
				{Key: "skill.ui_manifest_error", Value: rec.UIManifestError},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return rec, err
	}
	mode, bindings, policyErr := s.GetSkillTargetPolicy(ctx, rec.Slug, rec.Scope)
	if policyErr == nil {
		rec.TargetMode = mode
		rec.TargetBindings = bindings
	} else {
		rec.TargetMode = defaultSkillTargetMode(rec.Scope)
		rec.TargetBindings = []monitorTargetRef{}
	}
	return rec, nil
}

// TogglePlatformSkill enables or disables a Skill by slug.
func (s *MongoGatewayStore) TogglePlatformSkill(ctx context.Context, slug string, enabled bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	res, err := s.Collection("skills").UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_skill"},
			{Key: "skill.slug", Value: slug},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: status},
			{Key: "updated_at", Value: formatTime(now)},
			{Key: "skill.enabled", Value: enabled},
			{Key: "skill.updated_at_ms", Value: now.UnixMilli()},
		}}},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeletePlatformSkill removes a non-builtin Skill and cleans up its policies,
// target bindings, and plugin overrides.
func (s *MongoGatewayStore) DeletePlatformSkill(ctx context.Context, slug string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	if isBuiltinSystemSkill(slug) {
		return errors.New("system_skill_protected")
	}
	skillsCol := s.Collection("skills")
	res, err := skillsCol.DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: slug},
	})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return sql.ErrNoRows
	}
	_, _ = skillsCol.DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "platform_plugin_override"},
		{Key: "override.plugin_id", Value: "skill." + slug},
	})
	_, _ = skillsCol.DeleteOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_policy"},
		{Key: "policy.skill_slug", Value: slug},
	})
	_, _ = skillsCol.DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_target_binding"},
		{Key: "binding.skill_slug", Value: slug},
	})
	if root := mongoSkillStorageRoot(s.dataDir); root != "" && agentserver.SkillSlugPattern.MatchString(slug) {
		_ = os.RemoveAll(filepath.Join(root, slug))
	}
	return nil
}

// GetSkillTargetPolicy returns a Skill's target_mode and explicit bound targets.
func (s *MongoGatewayStore) GetSkillTargetPolicy(ctx context.Context, slug, scope string) (string, []monitorTargetRef, error) {
	if s == nil || s.database == nil {
		return "", nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	mode := defaultSkillTargetMode(scope)
	skillsCol := s.Collection("skills")

	var policyDoc mongoSkillsAggregateDoc
	err := skillsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_policy"},
		{Key: "policy.skill_slug", Value: slug},
	}).Decode(&policyDoc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return mode, nil, err
	}
	if err == nil {
		if normalized, ok := normalizeSkillTargetMode(policyDoc.Policy.TargetMode); ok {
			mode = normalized
		}
	}
	if mode == skillTargetModeAll {
		return skillTargetModeAll, []monitorTargetRef{}, nil
	}

	cursor, err := skillsCol.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_skill_target_binding"},
			{Key: "binding.skill_slug", Value: slug},
		},
		options.Find().SetSort(bson.D{
			{Key: "binding.cluster", Value: 1},
			{Key: "binding.instance", Value: 1},
		}),
	)
	if err != nil {
		return mode, nil, err
	}
	defer cursor.Close(ctx)

	targets := []monitorTargetRef{}
	for cursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return mode, nil, err
		}
		targets = append(targets, monitorTargetRef{
			Cluster:  doc.Binding.Cluster,
			Instance: doc.Binding.Instance,
		})
	}
	return mode, targets, cursor.Err()
}

// SkillAllowedOnTarget reports whether a Skill is allowed to execute on (cluster, instance).
func (s *MongoGatewayStore) SkillAllowedOnTarget(ctx context.Context, skill platformSkillRecord, cluster, instance string) (bool, error) {
	if s == nil || s.database == nil {
		return false, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return false, nil
	}
	mode := defaultSkillTargetMode(skill.Scope)
	skillsCol := s.Collection("skills")

	var policyDoc mongoSkillsAggregateDoc
	err := skillsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_policy"},
		{Key: "policy.skill_slug", Value: skill.Slug},
	}).Decode(&policyDoc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return false, err
	}
	if err == nil {
		if normalized, ok := normalizeSkillTargetMode(policyDoc.Policy.TargetMode); ok {
			mode = normalized
		}
	}
	if mode == skillTargetModeAll {
		return true, nil
	}

	count, err := skillsCol.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_target_binding"},
		{Key: "binding.skill_slug", Value: skill.Slug},
		{Key: "binding.cluster", Value: cluster},
		{Key: "binding.instance", Value: instance},
	}, options.Count().SetLimit(1))
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// SetSkillTargetPolicy atomically updates a Skill's target_mode and allowlist.
func (s *MongoGatewayStore) SetSkillTargetPolicy(ctx context.Context, slug, targetMode string, targets []monitorTargetRef, actorID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	actorID = strings.TrimSpace(actorID)

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		skillsCol := s.Collection("skills")
		if _, err := skillsCol.ReplaceOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "platform_skill_policy"},
				{Key: "policy.skill_slug", Value: slug},
			},
			buildMongoSkillPolicyDoc(slug, targetMode, actorID, nowMs, now),
			options.Replace().SetUpsert(true),
		); err != nil {
			return err
		}
		if _, err := skillsCol.DeleteMany(txCtx, bson.D{
			{Key: "kind", Value: "platform_skill_target_binding"},
			{Key: "binding.skill_slug", Value: slug},
		}); err != nil {
			return err
		}
		if targetMode == skillTargetModeTargets && len(targets) > 0 {
			docs := make([]any, 0, len(targets))
			for _, t := range targets {
				docs = append(docs, buildMongoSkillTargetBindingDoc(slug, t, actorID, nowMs, now))
			}
			if _, err := skillsCol.InsertMany(txCtx, docs); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListAgentReconcileSkills returns Skills to auto-mount and restricted slugs
// to remove on (cluster, instance).
func (s *MongoGatewayStore) ListAgentReconcileSkills(ctx context.Context, cluster, instance string) ([]platformSkillRecord, map[string]bool, error) {
	if s == nil || s.database == nil {
		return nil, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	skillsCol := s.Collection("skills")

	modes := make(map[string]string)
	pCursor, err := skillsCol.Find(ctx, bson.D{{Key: "kind", Value: "platform_skill_policy"}})
	if err != nil {
		return nil, nil, err
	}
	for pCursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := pCursor.Decode(&doc); err != nil {
			pCursor.Close(ctx)
			return nil, nil, err
		}
		if norm, ok := normalizeSkillTargetMode(doc.Policy.TargetMode); ok {
			modes[doc.Policy.SkillSlug] = norm
		}
	}
	if err := pCursor.Err(); err != nil {
		pCursor.Close(ctx)
		return nil, nil, err
	}
	_ = pCursor.Close(ctx)

	bound := make(map[string]bool)
	bCursor, err := skillsCol.Find(ctx, bson.D{
		{Key: "kind", Value: "platform_skill_target_binding"},
		{Key: "binding.cluster", Value: cluster},
		{Key: "binding.instance", Value: instance},
	})
	if err != nil {
		return nil, nil, err
	}
	for bCursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := bCursor.Decode(&doc); err != nil {
			bCursor.Close(ctx)
			return nil, nil, err
		}
		bound[doc.Binding.SkillSlug] = true
	}
	if err := bCursor.Err(); err != nil {
		bCursor.Close(ctx)
		return nil, nil, err
	}
	_ = bCursor.Close(ctx)

	sCursor, err := skillsCol.Find(
		ctx,
		bson.D{{Key: "kind", Value: "platform_skill"}},
		options.Find().SetSort(bson.D{{Key: "skill.slug", Value: 1}}),
	)
	if err != nil {
		return nil, nil, err
	}
	defer sCursor.Close(ctx)

	sysAuth := TokenAuth{UserID: "system"}
	var toMount []platformSkillRecord
	restricted := make(map[string]bool)
	for sCursor.Next(ctx) {
		var doc mongoSkillsAggregateDoc
		if err := sCursor.Decode(&doc); err != nil {
			return nil, nil, err
		}
		sk := doc.Skill
		mode, ok := modes[sk.Slug]
		if !ok {
			mode = defaultSkillTargetMode(sk.Scope)
		}
		isBound := bound[sk.Slug]
		if sk.Enabled && (isBound || (sk.Scope == "custom" && mode == skillTargetModeAll)) {
			rec := platformSkillFromMongo(sk, sysAuth.UserID, true, true)
			if err := applySkillDiskState(mongoSkillStorageRoot(s.dataDir), &rec, true); err != nil {
				return nil, nil, err
			}
			single := []platformSkillRecord{rec}
			s.hydrateSkillTargetPolicies(ctx, sysAuth, true, single)
			toMount = append(toMount, single[0])
			continue
		}
		if mode == skillTargetModeTargets && !isBound {
			restricted[sk.Slug] = true
		}
	}
	if toMount == nil {
		toMount = []platformSkillRecord{}
	}
	return toMount, restricted, sCursor.Err()
}

func (s *MongoGatewayStore) getPluginConfigInCtx(ctx context.Context) (pluginConfigRecord, map[string]bool, error) {
	cfg := pluginConfigRecord{
		Configured: false,
		ScenarioID: defaultPluginScenarioID,
		Revision:   0,
	}
	skillsCol := s.Collection("skills")
	var doc mongoSkillsAggregateDoc
	err := skillsCol.FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_plugin_config"},
		{Key: "config.id", Value: pluginConfigRowID},
	}).Decode(&doc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return cfg, nil, err
	}
	if err == nil {
		cfg.Configured = true
		cfg.ScenarioID = strings.TrimSpace(doc.Config.ScenarioID)
		if cfg.ScenarioID == "" {
			cfg.ScenarioID = defaultPluginScenarioID
		}
		cfg.Revision = doc.Config.Revision
		cfg.UpdatedBy = doc.Config.UpdatedBy
		cfg.UpdatedAtMs = doc.Config.UpdatedAtMs
	}

	cursor, err := skillsCol.Find(
		ctx,
		bson.D{{Key: "kind", Value: "platform_plugin_override"}},
		options.Find().SetSort(bson.D{{Key: "override.plugin_id", Value: 1}}),
	)
	if err != nil {
		return cfg, nil, err
	}
	defer cursor.Close(ctx)
	overrides := make(map[string]bool)
	for cursor.Next(ctx) {
		var oDoc mongoSkillsAggregateDoc
		if err := cursor.Decode(&oDoc); err != nil {
			return cfg, nil, err
		}
		overrides[oDoc.Override.PluginID] = oDoc.Override.Enabled
	}
	return cfg, overrides, cursor.Err()
}

// GetPluginConfig returns the platform plugin scenario configuration and overrides.
func (s *MongoGatewayStore) GetPluginConfig(ctx context.Context) (pluginConfigRecord, map[string]bool, error) {
	if s == nil || s.database == nil {
		return pluginConfigRecord{}, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.getPluginConfigInCtx(ctx)
}

func (s *MongoGatewayStore) loadSystemL2Manifests(ctx context.Context) map[string]*SkillPluginManifest {
	out := make(map[string]*SkillPluginManifest)
	if s == nil || s.database == nil {
		return out
	}
	skills, err := s.ListPlatformSkills(ctx, TokenAuth{UserID: "system"}, "system", "", false)
	if err != nil {
		return out
	}
	for _, sk := range skills {
		if sk.Scope != "system" {
			continue
		}
		if m := decodeStoredSkillUIManifest(sk.UIManifestJSON); m != nil && strings.TrimSpace(sk.UIManifestError) == "" {
			out["skill."+sk.Slug] = m
		}
	}
	return out
}

// MutatePluginConfig previews or atomically applies a plugin scenario/override change with OCC.
func (s *MongoGatewayStore) MutatePluginConfig(ctx context.Context, params pluginMutationParams) (PluginMutationResponse, error) {
	var resp PluginMutationResponse
	if s == nil || s.database == nil {
		return resp, errors.New("gateway_mongodb_store_uninitialized")
	}

	schedules, err := s.ListMonitorSchedules(ctx)
	if err != nil {
		return resp, err
	}
	systemL2 := s.loadSystemL2Manifests(ctx)

	if params.DryRun {
		cfg, beforeOverrides, err := s.getPluginConfigInCtx(ctx)
		if err != nil {
			return resp, err
		}
		if cfg.Revision != params.ExpectedRevision {
			return resp, &pluginRevisionConflictError{CurrentRevision: cfg.Revision}
		}
		afterScenario, afterOverrides, err := computePluginMutationTarget(cfg.ScenarioID, beforeOverrides, params, systemL2)
		if err != nil {
			return resp, err
		}
		diff := computePluginDiff(cfg.ScenarioID, beforeOverrides, afterScenario, afterOverrides, schedules, systemL2)
		return PluginMutationResponse{
			DryRun:     true,
			Revision:   cfg.Revision,
			ScenarioID: afterScenario,
			Customized: countActivePluginOverrides(afterScenario, afterOverrides, systemL2) > 0,
			Diff:       diff,
		}, nil
	}

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		cfg, beforeOverrides, err := s.getPluginConfigInCtx(txCtx)
		if err != nil {
			return err
		}
		if cfg.Revision != params.ExpectedRevision {
			return &pluginRevisionConflictError{CurrentRevision: cfg.Revision}
		}
		afterScenario, afterOverrides, err := computePluginMutationTarget(cfg.ScenarioID, beforeOverrides, params, systemL2)
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		nowMs := now.UnixMilli()
		nextRev := cfg.Revision + 1
		skillsCol := s.Collection("skills")

		switch params.Action {
		case "apply_scenario", "reset":
			if _, err := skillsCol.DeleteMany(txCtx, bson.D{{Key: "kind", Value: "platform_plugin_override"}}); err != nil {
				return err
			}
		case "set_plugin":
			if val, keep := afterOverrides[params.PluginID]; keep {
				if _, err := skillsCol.ReplaceOne(
					txCtx,
					bson.D{
						{Key: "kind", Value: "platform_plugin_override"},
						{Key: "override.plugin_id", Value: params.PluginID},
					},
					buildMongoPluginOverrideDoc(params.PluginID, val, params.Actor, nowMs, now),
					options.Replace().SetUpsert(true),
				); err != nil {
					return err
				}
			} else {
				if _, err := skillsCol.DeleteOne(txCtx, bson.D{
					{Key: "kind", Value: "platform_plugin_override"},
					{Key: "override.plugin_id", Value: params.PluginID},
				}); err != nil {
					return err
				}
			}
		case "clear_override":
			if _, err := skillsCol.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "platform_plugin_override"},
				{Key: "override.plugin_id", Value: params.PluginID},
			}); err != nil {
				return err
			}
		default:
			return fmt.Errorf("invalid_plugin_request")
		}

		if _, err := skillsCol.ReplaceOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "platform_plugin_config"},
				{Key: "config.id", Value: pluginConfigRowID},
			},
			buildMongoPluginConfigDoc(afterScenario, nextRev, params.Actor, nowMs, now),
			options.Replace().SetUpsert(true),
		); err != nil {
			return err
		}

		diff := computePluginDiff(cfg.ScenarioID, beforeOverrides, afterScenario, afterOverrides, schedules, systemL2)
		resp = PluginMutationResponse{
			DryRun:     false,
			Revision:   nextRev,
			ScenarioID: afterScenario,
			Customized: countActivePluginOverrides(afterScenario, afterOverrides, systemL2) > 0,
			Diff:       diff,
		}
		return nil
	})
	return resp, err
}

// SetPlatformSharedModel updates the platform shared modelProvider policy.
func (s *MongoGatewayStore) SetPlatformSharedModel(credentialID, actorID string) (PlatformModelPolicy, string, error) {
	if s == nil || s.database == nil {
		return PlatformModelPolicy{}, "", errors.New("gateway_mongodb_store_uninitialized")
	}
	credentialID = strings.TrimSpace(credentialID)
	actorID = strings.TrimSpace(actorID)

	prev, err := s.PlatformModelPolicy()
	if err != nil {
		return PlatformModelPolicy{}, "", err
	}
	if credentialID != "" {
		res, err := s.credentialByID(credentialID)
		if err != nil {
			return PlatformModelPolicy{}, "", err
		}
		if res.State != CredentialStateActive {
			return PlatformModelPolicy{}, "", ErrCredentialRevoked
		}
		if res.Scope != CredentialScopePlatform || res.Type != agentserver.CredentialTypeModelProvider {
			return PlatformModelPolicy{}, "", errors.New("shared_model_requires_platform_model_provider")
		}
		if _, err := s.ActiveCredentialVersion(res.ID); err != nil {
			return PlatformModelPolicy{}, "", errors.New("shared_model_requires_active_version")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	now := time.Now().UTC()
	if _, err := s.Collection("skills").ReplaceOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "platform_model_policy"},
			{Key: "policy.id", Value: platformModelPolicyRowID},
		},
		buildMongoPlatformModelPolicyDoc(credentialID, actorID, now),
		options.Replace().SetUpsert(true),
	); err != nil {
		return PlatformModelPolicy{}, "", err
	}
	next, err := s.PlatformModelPolicy()
	return next, prev.SharedCredentialID, err
}

// TargetUsesPlatformModel reports whether (cluster, instance) may inherit the
// platform shared modelProvider (defaults to true when absent).
func (s *MongoGatewayStore) TargetUsesPlatformModel(cluster, instance string) (bool, error) {
	if s == nil || s.database == nil {
		return true, errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var doc struct {
		Policy mongoTargetModelPolicyRecord `bson:"policy"`
	}
	err := s.Collection("skills").FindOne(ctx, bson.D{
		{Key: "kind", Value: "target_model_policy"},
		{Key: "policy.cluster", Value: cluster},
		{Key: "policy.instance", Value: instance},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	return doc.Policy.UsePlatformModel, nil
}

// ListTargetModelPolicies returns explicit per-target platform-model flags.
func (s *MongoGatewayStore) ListTargetModelPolicies() (map[string]bool, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cursor, err := s.Collection("skills").Find(ctx, bson.D{{Key: "kind", Value: "target_model_policy"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	out := make(map[string]bool)
	for cursor.Next(ctx) {
		var doc struct {
			Policy mongoTargetModelPolicyRecord `bson:"policy"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		out[tunnelKey(doc.Policy.Cluster, doc.Policy.Instance)] = doc.Policy.UsePlatformModel
	}
	return out, cursor.Err()
}

// SetTargetUsePlatformModel persists whether (cluster, instance) inherits the
// platform shared modelProvider.
func (s *MongoGatewayStore) SetTargetUsePlatformModel(cluster, instance string, usePlatformModel bool, actorID string) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		return errors.New("cluster and instance are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := s.Collection("skills").ReplaceOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "target_model_policy"},
			{Key: "policy.cluster", Value: cluster},
			{Key: "policy.instance", Value: instance},
		},
		buildMongoTargetModelPolicyDoc(cluster, instance, usePlatformModel, strings.TrimSpace(actorID), time.Now().UTC()),
		options.Replace().SetUpsert(true),
	)
	return err
}

// ResolveEffectiveModelProvider resolves the effective modelProvider credential
// using the 3-tier precedence: caller personal -> target platform -> platform shared.
func (s *MongoGatewayStore) ResolveEffectiveModelProvider(userID, cluster, instance string) (*ResolvedModelProvider, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	bindings, err := s.ActiveModelProviderBindings(cluster, instance)
	if err != nil {
		return nil, err
	}
	userID = strings.TrimSpace(userID)
	var targetPlatform *modelProviderBinding
	for i := range bindings {
		b := bindings[i]
		if b.Resource.Scope == CredentialScopePersonal {
			if userID != "" && b.Resource.OwnerID == userID {
				ver, verErr := s.ActiveCredentialVersion(b.Resource.ID)
				if verErr == nil {
					return &ResolvedModelProvider{
						Resource: b.Resource,
						Version:  ver,
						Grant:    b.Grant,
						Source:   modelSourcePersonal,
						OwnerID:  userID,
					}, nil
				}
			}
			continue
		}
		if b.Resource.Scope == CredentialScopePlatform && targetPlatform == nil {
			bCopy := b
			targetPlatform = &bCopy
		}
	}
	if targetPlatform != nil {
		ver, verErr := s.ActiveCredentialVersion(targetPlatform.Resource.ID)
		if verErr == nil {
			return &ResolvedModelProvider{
				Resource: targetPlatform.Resource,
				Version:  ver,
				Grant:    targetPlatform.Grant,
				Source:   modelSourceTarget,
			}, nil
		}
	}
	usePlatform, err := s.TargetUsesPlatformModel(cluster, instance)
	if err != nil {
		return nil, err
	}
	if !usePlatform {
		return nil, nil
	}
	policy, err := s.PlatformModelPolicy()
	if err != nil || !policy.SharedModelConfigured || policy.SharedCredentialID == "" {
		return nil, err
	}
	res, err := s.credentialByID(policy.SharedCredentialID)
	if err != nil {
		return nil, nil
	}
	ver, err := s.ActiveCredentialVersion(res.ID)
	if err != nil {
		return nil, err
	}
	return &ResolvedModelProvider{
		Resource: res,
		Version:  ver,
		Grant: CredentialGrant{
			ID:           sharedModelGrantID(cluster, instance),
			CredentialID: res.ID,
			Scope: agentserver.CredentialGrantScope{
				Cluster:   cluster,
				Instance:  instance,
				Namespace: "default",
				Use:       agentserver.CredentialUseModelProvider,
			},
			State: CredentialStateActive,
		},
		Source: modelSourcePlatform,
	}, nil
}

var _ skillsPersistence = (*MongoGatewayStore)(nil)
