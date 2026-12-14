package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	skillSyncTool           = "doops_skill_sync"
	maxSkillMarkdownBytes   = 512 * 1024
	maxSkillFileBytes       = 256 * 1024
	maxSkillTotalBytes      = 1024 * 1024
	maxSkillAttachmentFiles = 16
)

var (
	skillSlugPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	skillPathSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

type platformSkillFile struct {
	Path    string `json:"path" bson:"path"`
	Content string `json:"content" bson:"content"`
}

type platformSkillRecord struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`    // system | custom
	Category    string `json:"category"` // inspection | security | ops
	// Entrypoint and ExecMode are derived from the Skill package itself
	// (SKILL.md frontmatter plus files); there is no builtin_strategy /
	// strategy_id side channel (SKILL_FIRST_INSPECTION_SPEC.md 2.3, defect D9).
	Entrypoint      string              `json:"entrypoint,omitempty"`
	ExecMode        string              `json:"exec_mode,omitempty"` // auto | script | agent
	Enabled         bool                `json:"enabled"`
	SkillMD         string              `json:"skill_md,omitempty"`
	Files           []platformSkillFile `json:"files,omitempty"`
	FileCount       int                 `json:"file_count"`
	SHA256          string              `json:"sha256"`
	OwnerID         string              `json:"owner_id"`
	OwnerName       string              `json:"owner_name"`
	CreatedAtMs     int64               `json:"created_at_ms"`
	UpdatedAtMs     int64               `json:"updated_at_ms"`
	LastRunAtMs     int64               `json:"last_run_at_ms,omitempty"`
	RunCount        int                 `json:"run_count"`
	CanEdit         bool                `json:"can_edit"`
	CanDelete       bool                `json:"can_delete"`
	TargetMode      string              `json:"target_mode"`
	TargetBindings  []monitorTargetRef  `json:"target_bindings"`
	UIManifestJSON  string              `json:"ui_manifest_json,omitempty"`
	UIManifestError string              `json:"ui_manifest_error,omitempty"`
	HasUIPlugin     bool                `json:"has_ui_plugin,omitempty"`
}

func computeSkillSHA256(skillMD string, files []platformSkillFile) string {
	h := sha256.New()
	h.Write([]byte(skillMD))
	h.Write([]byte{0})
	for _, f := range files {
		h.Write([]byte(f.Path))
		h.Write([]byte{0})
		h.Write([]byte(f.Content))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func parseSkillFrontmatter(md string) (name, desc string) {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, "---") {
		return "", ""
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", ""
	}
	header := rest[:idx]
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "name" && name == "" {
			name = v
		} else if k == "description" && desc == "" {
			desc = v
		}
	}
	return name, desc
}

func validateSkillRelPath(raw string) (string, error) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if cleaned == "" || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	norm := path.Clean(cleaned)
	if norm == "." || norm == ".." || strings.HasPrefix(norm, "../") || strings.Contains(norm, "/../") || strings.EqualFold(norm, "SKILL.md") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	if len(norm) > 180 {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	for _, seg := range strings.Split(norm, "/") {
		if !skillPathSegmentPattern.MatchString(seg) {
			return "", fmt.Errorf("invalid_skill_file_path")
		}
	}
	return norm, nil
}

func sanitizeSkillFiles(files []platformSkillFile) ([]platformSkillFile, int, error) {
	if len(files) > maxSkillAttachmentFiles {
		return nil, 0, fmt.Errorf("too_many_skill_files")
	}
	seen := make(map[string]bool, len(files))
	out := make([]platformSkillFile, 0, len(files))
	totalBytes := 0
	for _, f := range files {
		p, err := validateSkillRelPath(f.Path)
		if err != nil {
			return nil, 0, err
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		if len(f.Content) > maxSkillFileBytes {
			return nil, 0, fmt.Errorf("skill_file_too_large")
		}
		totalBytes += len(f.Content)
		out = append(out, platformSkillFile{Path: p, Content: f.Content})
	}
	return out, totalBytes, nil
}

// Skills are loaded and executed by doagent on the target Agent. The package
// metadata remains available to the Gateway for validation, authorization and
// evidence only.
const (
	skillExecModeAuto   = "auto"
	skillExecModeScript = "script"
	skillExecModeAgent  = "agent"
)

func skillFilesContain(files []platformSkillFile, p string) bool {
	for _, f := range files {
		if f.Path == p {
			return true
		}
	}
	return false
}

// resolveSkillEntrypoint returns the deterministic entry script declared by the
// package: an explicit SKILL.md frontmatter entrypoint wins, otherwise
// scripts/inspect.sh is auto-detected. The declared path must exist in the
// package; an empty result means the Skill has no deterministic script.
func resolveSkillEntrypoint(skillMD string, files []platformSkillFile) string {
	if declared := strings.TrimSpace(skillFrontmatterValue(skillMD, "entrypoint")); declared != "" {
		if norm, err := validateSkillRelPath(declared); err == nil && skillFilesContain(files, norm) {
			return norm
		}
	}
	if skillFilesContain(files, "scripts/inspect.sh") {
		return "scripts/inspect.sh"
	}
	return ""
}

// resolveSkillExecMode resolves the declared exec_mode of a Skill package.
// Unknown or absent values are auto; script without a resolvable entrypoint
// degrades to agent so a run never fails on a missing script.
func resolveSkillExecMode(skillMD, entrypoint string) string {
	switch strings.ToLower(strings.TrimSpace(skillFrontmatterValue(skillMD, "exec_mode"))) {
	case skillExecModeScript:
		if entrypoint == "" {
			return skillExecModeAgent
		}
		return skillExecModeScript
	case skillExecModeAgent:
		return skillExecModeAgent
	default:
		return skillExecModeAuto
	}
}

// shellSingleQuote renders a value as one POSIX shell word for the managed SSH relay.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// SeedBuiltinSystemSkills indexes every builtin Skill package and materializes
// its real directory under <dbDir>/skills/<slug>/. An existing package on disk
// is authoritative and is never overwritten here, so an admin edit survives a
// restart. Legacy packages missing the embedded plugin manifest receive that
// declaration during migration before the package is validated.
func (s *GatewayStore) SeedBuiltinSystemSkills(ctx context.Context) error {
	nowMs := time.Now().UnixMilli()
	for _, spec := range builtinSystemSkills {
		skillMD, files, err := loadBuiltinSkillPackage(spec)
		if err != nil {
			return err
		}
		storageDir, effectiveMD, effectiveFiles, err := s.materializeBuiltinSkillPackage(ctx, spec, skillMD, files)
		if err != nil {
			return err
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
		dbSkillMD := effectiveMD
		dbFilesJSON := "[]"
		if storageDir != "" {
			// Content lives on the Gateway filesystem; SQLite keeps only the lightweight metadata index.
			dbSkillMD = ""
		} else {
			raw, _ := json.Marshal(effectiveFiles)
			dbFilesJSON = string(raw)
		}
		_, err = s.db.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
			insert: `INSERT INTO platform_skills (
			slug, name, description, scope, category,
			enabled, skill_md, files_json, file_count, storage_dir, sha256, owner_id, owner_name,
			created_at_ms, updated_at_ms, last_run_at_ms, run_count, ui_manifest_json, ui_manifest_error
		) VALUES (?, ?, ?, 'system', ?, 1, ?, ?, ?, ?, ?, 'system', 'DoOps 系统内置', ?, ?, 0, 0, ?, ?)`,
			// slug is the primary key; the follow-up UPDATE is what refreshes a row
			// seeded by an older build, so a duplicate here must not be rewritten.
			target:    []string{"slug"},
			doNothing: true,
		}),
			spec.Slug, metadata.Name, metadata.Description, metadata.Category,
			dbSkillMD, dbFilesJSON, fileCount, storageDir, sha, nowMs, nowMs, uiManifestJSON, uiManifestErrStr)
		if err != nil {
			return err
		}
		if storageDir != "" {
			// Rows seeded by an older build kept the full body in SQLite; fold them onto
			// the disk-backed index without touching any admin-edited on-disk body.
			if _, err := s.db.ExecContext(ctx, `UPDATE platform_skills
				SET name=?, description=?, category=?, skill_md='', files_json='[]', file_count=?, storage_dir=?, sha256=?, ui_manifest_json=?, ui_manifest_error=?
				WHERE slug=?`, metadata.Name, metadata.Description, metadata.Category, fileCount, storageDir, sha, uiManifestJSON, uiManifestErrStr, spec.Slug); err != nil {
				return err
			}
		} else {
			if _, err := s.db.ExecContext(ctx, `UPDATE platform_skills
				SET ui_manifest_json=?, ui_manifest_error=?
				WHERE slug=?`, uiManifestJSON, uiManifestErrStr, spec.Slug); err != nil {
				return err
			}
		}
	}
	root := s.skillStorageRoot()
	for _, slug := range retiredBuiltinSystemSkills {
		res, err := s.db.ExecContext(ctx, `DELETE FROM platform_skills WHERE slug=? AND scope='system' AND owner_id='system'`, slug)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 && root != "" {
			_ = os.RemoveAll(filepath.Join(root, slug))
			clearBuiltinSkillMarker(root, slug)
		}
	}
	return nil
}

const builtinSkillMarkerDirName = ".builtin-sha256"

func readBuiltinSkillMarker(root, slug string) string {
	if root == "" || !skillSlugPattern.MatchString(slug) {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(root, builtinSkillMarkerDirName, slug))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func writeBuiltinSkillMarker(root, slug, sha string) {
	if root == "" || sha == "" || !skillSlugPattern.MatchString(slug) {
		return
	}
	dir := filepath.Join(root, builtinSkillMarkerDirName)
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, slug), []byte(sha+"\n"), 0600)
}

func clearBuiltinSkillMarker(root, slug string) {
	if root == "" || !skillSlugPattern.MatchString(slug) {
		return
	}
	_ = os.Remove(filepath.Join(root, builtinSkillMarkerDirName, slug))
}

func embeddedBuiltinSkillSHA(slug string) string {
	for _, spec := range builtinSystemSkills {
		if spec.Slug == slug {
			md, files, err := loadBuiltinSkillPackage(spec)
			if err != nil {
				return ""
			}
			return computeSkillSHA256(md, files)
		}
	}
	return ""
}

func syncBuiltinSkillMarkerOnUpsert(root, slug, sha string) {
	if root == "" || !isBuiltinSystemSkill(slug) {
		return
	}
	if emb := embeddedBuiltinSkillSHA(slug); emb != "" && emb == sha {
		writeBuiltinSkillMarker(root, slug, sha)
	} else {
		clearBuiltinSkillMarker(root, slug)
	}
}

type storedBuiltinSkillMeta struct {
	exists      bool
	sha256      string
	ownerID     string
	createdAtMs int64
	updatedAtMs int64
	hasInlineMD bool
}

func shouldAutoRefreshOnDiskBuiltinSkill(root, slug, diskSHA, embeddedSHA string, stored storedBuiltinSkillMeta) bool {
	if diskSHA == "" || embeddedSHA == "" {
		return false
	}
	if diskSHA == embeddedSHA {
		writeBuiltinSkillMarker(root, slug, embeddedSHA)
		return false
	}
	if marker := readBuiltinSkillMarker(root, slug); marker != "" {
		if marker == diskSHA {
			return true
		}
		clearBuiltinSkillMarker(root, slug)
		return false
	}
	// Pre-marker upgrade path (<= v0.3.125): refresh only if the on-disk SHA still
	// matches the persisted index SHA and the skill was never customized via upsert.
	if !stored.exists || stored.sha256 == "" || diskSHA != stored.sha256 {
		return false
	}
	if stored.ownerID != "" && stored.ownerID != "system" {
		return false
	}
	if stored.hasInlineMD {
		return false
	}
	return stored.updatedAtMs == 0 || stored.updatedAtMs == stored.createdAtMs
}

func loadStoredBuiltinSkillMeta(ctx context.Context, s *GatewayStore, slug string) storedBuiltinSkillMeta {
	var sha, ownerID, skillMD string
	var createdAtMs, updatedAtMs int64
	err := s.db.QueryRowContext(ctx,
		`SELECT sha256, owner_id, created_at_ms, updated_at_ms, skill_md FROM platform_skills WHERE slug=?`,
		slug,
	).Scan(&sha, &ownerID, &createdAtMs, &updatedAtMs, &skillMD)
	if err != nil {
		return storedBuiltinSkillMeta{}
	}
	return storedBuiltinSkillMeta{
		exists:      true,
		sha256:      strings.TrimSpace(sha),
		ownerID:     strings.TrimSpace(ownerID),
		createdAtMs: createdAtMs,
		updatedAtMs: updatedAtMs,
		hasInlineMD: strings.TrimSpace(skillMD) != "",
	}
}

// materializeBuiltinSkillPackage resolves the effective content for one builtin
// package (admin-edited disk > legacy admin-edited DB body > embedded default)
// and writes it to <dbDir>/skills/<slug>/ on first use (or refreshes unmodified
// builtin packages across Gateway upgrades). It returns the relative storage dir
// ("" when filesystem storage is disabled) plus the content actually in effect.
func (s *GatewayStore) materializeBuiltinSkillPackage(ctx context.Context, spec defaultSystemSkillSpec, skillMD string, files []platformSkillFile) (string, string, []platformSkillFile, error) {
	root := s.skillStorageRoot()
	if root == "" {
		return "", skillMD, files, nil
	}
	embeddedSHA := computeSkillSHA256(skillMD, files)
	if diskMD, diskFiles, ok := s.readSkillFilesFromDisk(spec.Slug); ok {
		diskSHA := computeSkillSHA256(diskMD, diskFiles)
		stored := loadStoredBuiltinSkillMeta(ctx, s, spec.Slug)
		if shouldAutoRefreshOnDiskBuiltinSkill(root, spec.Slug, diskSHA, embeddedSHA, stored) {
			if _, err := s.writeSkillFilesToDisk(spec.Slug, skillMD, files); err != nil {
				return "", "", nil, err
			}
			writeBuiltinSkillMarker(root, spec.Slug, embeddedSHA)
			return "skills/" + spec.Slug, skillMD, files, nil
		}
		migratedFiles := mergeEmbeddedBuiltinManifest(diskFiles, files)
		if len(migratedFiles) != len(diskFiles) {
			if _, err := s.writeSkillFilesToDisk(spec.Slug, diskMD, migratedFiles); err != nil {
				return "", "", nil, err
			}
		}
		diskFiles = migratedFiles
		return "skills/" + spec.Slug, diskMD, diskFiles, nil
	}
	effectiveMD := skillMD
	effectiveFiles := files
	customizedFromDB := false
	if dbMD, dbFiles, ok := s.storedBuiltinSkillContent(ctx, spec.Slug); ok {
		if strings.TrimSpace(dbMD) != "" {
			effectiveMD = dbMD
			customizedFromDB = true
		}
		if len(dbFiles) > 0 {
			effectiveFiles = dbFiles
			customizedFromDB = true
		}
	}
	effectiveFiles = mergeEmbeddedBuiltinManifest(effectiveFiles, files)
	if _, err := s.writeSkillFilesToDisk(spec.Slug, effectiveMD, effectiveFiles); err != nil {
		return "", "", nil, err
	}
	if !customizedFromDB && computeSkillSHA256(effectiveMD, effectiveFiles) == embeddedSHA {
		writeBuiltinSkillMarker(root, spec.Slug, embeddedSHA)
	}
	return "skills/" + spec.Slug, effectiveMD, effectiveFiles, nil
}

func mergeEmbeddedBuiltinManifest(files, embeddedFiles []platformSkillFile) []platformSkillFile {
	for _, file := range files {
		if isPluginManifestFilePath(file.Path) {
			return files
		}
	}
	for _, file := range embeddedFiles {
		if !isPluginManifestFilePath(file.Path) {
			continue
		}
		merged := append([]platformSkillFile(nil), files...)
		merged = append(merged, file)
		sort.Slice(merged, func(i, j int) bool { return merged[i].Path < merged[j].Path })
		return merged
	}
	return files
}

// storedBuiltinSkillContent returns the body an older build persisted in SQLite.
// New stores keep only the disk-backed index, in which case ok is false.
func (s *GatewayStore) storedBuiltinSkillContent(ctx context.Context, slug string) (string, []platformSkillFile, bool) {
	var skillMD, filesJSON string
	if err := s.db.QueryRowContext(ctx, `SELECT skill_md, files_json FROM platform_skills WHERE slug=?`, slug).Scan(&skillMD, &filesJSON); err != nil {
		return "", nil, false
	}
	var files []platformSkillFile
	if filesJSON != "" && filesJSON != "[]" {
		_ = json.Unmarshal([]byte(filesJSON), &files)
	}
	if strings.TrimSpace(skillMD) == "" && len(files) == 0 {
		return "", nil, false
	}
	return skillMD, files, true
}

func (s *GatewayStore) skillStorageRoot() string {
	if s.dbDir == "" || s.dbDir == "." {
		return ""
	}
	return filepath.Join(s.dbDir, "skills")
}

// skillFileMode keeps packaged entry scripts executable after materialization.
// The shipped inspect.sh files are 0755 (SF-07 pinned that), the Skill runner
// invokes the entrypoint by path, and a 0600 copy would silently lose the mode.
// Everything else is data and stays 0600.
func skillFileMode(path string) os.FileMode {
	slash := filepath.ToSlash(path)
	if strings.HasPrefix(slash, "scripts/") || strings.HasSuffix(slash, ".sh") {
		return 0700
	}
	return 0600
}

func (s *GatewayStore) writeSkillFilesToDisk(slug, skillMD string, files []platformSkillFile) (string, error) {
	return writeSkillFilesToRoot(s.skillStorageRoot(), slug, skillMD, files)
}

func writeSkillFilesToRoot(root, slug, skillMD string, files []platformSkillFile) (string, error) {
	if root == "" {
		return "", nil
	}
	if !skillSlugPattern.MatchString(slug) {
		return "", errors.New("invalid skill slug")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	targetDir := filepath.Join(root, slug)
	tmpDir, err := os.MkdirTemp(root, ".stage-"+slug+"-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	if err := os.WriteFile(filepath.Join(tmpDir, "SKILL.md"), []byte(skillMD), 0600); err != nil {
		return "", err
	}
	for _, f := range files {
		dst := filepath.Join(tmpDir, filepath.FromSlash(f.Path))
		rel, err := filepath.Rel(tmpDir, dst)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return "", errors.New("invalid skill attachment path")
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, []byte(f.Content), skillFileMode(f.Path)); err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(targetDir); err != nil {
		return "", err
	}
	if err := os.Rename(tmpDir, targetDir); err != nil {
		return "", err
	}
	return "skills/" + slug, nil
}

func (s *GatewayStore) readSkillFilesFromDisk(slug string) (string, []platformSkillFile, bool) {
	return readSkillFilesFromRoot(s.skillStorageRoot(), slug)
}

func readSkillFilesFromRoot(root, slug string) (string, []platformSkillFile, bool) {
	if root == "" || !skillSlugPattern.MatchString(slug) {
		return "", nil, false
	}
	dir := filepath.Join(root, slug)
	mdBytes, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return "", nil, false
	}
	files := []platformSkillFile{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "SKILL.md" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		files = append(files, platformSkillFile{Path: rel, Content: string(data)})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return string(mdBytes), files, true
}

func (s *GatewayStore) ListPlatformSkills(ctx context.Context, auth TokenAuth, scopeFilter, categoryFilter string, includeBody bool) ([]platformSkillRecord, error) {
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	args := []any{}
	where := []string{"1=1"}
	if scopeFilter == "system" || scopeFilter == "custom" {
		where = append(where, "scope=?")
		args = append(args, scopeFilter)
	}
	if !isAdmin {
		where = append(where, "(scope='system' OR owner_id=?)")
		args = append(args, auth.UserID)
	}
	query := `SELECT slug, name, description, scope, category,
		enabled, skill_md, files_json, file_count, storage_dir, sha256, owner_id, owner_name,
		created_at_ms, updated_at_ms, last_run_at_ms, run_count, ui_manifest_json, ui_manifest_error
		FROM platform_skills WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY CASE scope WHEN 'system' THEN 0 ELSE 1 END, category, slug`
	rows, err := s.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []platformSkillRecord{}
	for rows.Next() {
		rec, err := s.scanPlatformSkillRow(rows, auth.UserID, isAdmin, includeBody)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	filtered := out[:0]
	for i := range out {
		if includeBody {
			if err := s.loadSkillDiskState(&out[i], true); err != nil {
				return nil, err
			}
		}
		if categoryFilter != "" && out[i].Category != categoryFilter {
			continue
		}
		filtered = append(filtered, out[i])
	}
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

func (s *GatewayStore) GetPlatformSkill(ctx context.Context, auth TokenAuth, slug string) (platformSkillRecord, error) {
	isAdmin := auth.UserID == "system" || (auth.UserID != "" && s.UserIsPlatformAdmin(auth.UserID))
	row := s.readDB().QueryRowContext(ctx, `SELECT slug, name, description, scope, category,
		enabled, skill_md, files_json, file_count, storage_dir, sha256, owner_id, owner_name,
		created_at_ms, updated_at_ms, last_run_at_ms, run_count, ui_manifest_json, ui_manifest_error
		FROM platform_skills WHERE slug=?`, slug)
	rec, err := s.scanPlatformSkillRow(row, auth.UserID, isAdmin, true)
	if err != nil {
		return rec, err
	}
	if !isAdmin && rec.Scope != "system" && rec.OwnerID != auth.UserID {
		return platformSkillRecord{}, sql.ErrNoRows
	}
	if err := s.loadSkillDiskState(&rec, true); err != nil {
		return platformSkillRecord{}, err
	}
	single := []platformSkillRecord{rec}
	s.hydrateSkillTargetPolicies(ctx, auth, isAdmin, single)
	if !isAdmin && single[0].Scope == "system" && single[0].TargetMode == skillTargetModeTargets && len(single[0].TargetBindings) == 0 {
		return platformSkillRecord{}, sql.ErrNoRows
	}
	return single[0], nil
}

type skillRowScanner interface {
	Scan(dest ...any) error
}

func (s *GatewayStore) scanPlatformSkillRow(sc skillRowScanner, userID string, isAdmin bool, includeBody bool) (platformSkillRecord, error) {
	var (
		rec            platformSkillRecord
		enabled        int
		skillMD        string
		filesJSON      string
		fileCount      int
		storageDir     sql.NullString
		uiManifestJSON sql.NullString
		uiManifestErr  sql.NullString
	)
	if err := sc.Scan(
		&rec.Slug, &rec.Name, &rec.Description, &rec.Scope, &rec.Category,
		&enabled, &skillMD, &filesJSON, &fileCount, &storageDir, &rec.SHA256, &rec.OwnerID, &rec.OwnerName,
		&rec.CreatedAtMs, &rec.UpdatedAtMs, &rec.LastRunAtMs, &rec.RunCount,
		&uiManifestJSON, &uiManifestErr,
	); err != nil {
		return rec, err
	}
	rec.UIManifestJSON = uiManifestJSON.String
	rec.UIManifestError = uiManifestErr.String
	rec.Enabled = enabled != 0
	var legacyFiles []platformSkillFile
	if filesJSON != "" && filesJSON != "[]" {
		_ = json.Unmarshal([]byte(filesJSON), &legacyFiles)
	}
	if fileCount > 0 {
		rec.FileCount = fileCount
	} else {
		rec.FileCount = len(legacyFiles)
	}
	if includeBody {
		rec.SkillMD = skillMD
		rec.Files = legacyFiles
	}
	rec.HasUIPlugin = rec.UIManifestJSON != "" && rec.UIManifestError == ""
	// The execution contract is part of the package: resolve it from the effective
	// SKILL.md + files so an on-disk edit takes effect on the very next read.
	rec.Entrypoint = resolveSkillEntrypoint(rec.SkillMD, rec.Files)
	rec.ExecMode = resolveSkillExecMode(rec.SkillMD, rec.Entrypoint)
	if rec.Scope == "system" {
		rec.CanEdit = isAdmin
		rec.CanDelete = isAdmin && !isBuiltinSystemSkill(rec.Slug)
	} else {
		rec.CanEdit = isAdmin || (userID != "" && rec.OwnerID == userID)
		rec.CanDelete = rec.CanEdit
	}
	return rec, nil
}

// loadSkillDiskState loads the effective Skill package into the returned record.
// Reads never repair or rewrite the platform_skills index.
func (s *GatewayStore) loadSkillDiskState(rec *platformSkillRecord, includeBody bool) error {
	return applySkillDiskState(s.skillStorageRoot(), rec, includeBody)
}

func applySkillDiskState(root string, rec *platformSkillRecord, includeBody bool) error {
	diskMD, diskFiles, ok := readSkillFilesFromRoot(root, rec.Slug)
	if !ok {
		return nil
	}
	if rec.Scope == "system" && isBuiltinSystemSkill(rec.Slug) {
		metadata, err := parseBuiltinSkillPackageMetadata(rec.Slug, diskMD, diskFiles)
		if err != nil {
			return err
		}
		rec.Name = metadata.Name
		rec.Description = metadata.Description
		rec.Category = metadata.Category
	} else if rec.Scope == "system" {
		name, description := parseSkillFrontmatter(diskMD)
		if strings.TrimSpace(name) == "" || strings.TrimSpace(description) == "" {
			return fmt.Errorf("legacy_system_skill_invalid_frontmatter: %s", rec.Slug)
		}
		rec.Name = strings.TrimSpace(name)
		rec.Description = strings.TrimSpace(description)
		manifest, manifestJSON, manifestErr := parseSkillUIManifestFromFiles(rec.Slug, diskFiles)
		if manifestErr != nil {
			rec.UIManifestJSON = ""
			rec.UIManifestError = manifestErr.Error()
		} else {
			rec.UIManifestJSON = manifestJSON
			rec.UIManifestError = ""
		}
		if manifest != nil {
			category, err := platformSkillCategoryFromPluginCategory(manifest.Plugin.Category)
			if err != nil {
				rec.UIManifestJSON = ""
				rec.UIManifestError = err.Error()
				manifest = nil
			}
			if manifest != nil {
				rec.Category = category
			}
		}
	}
	diskSHA := computeSkillSHA256(diskMD, diskFiles)
	if diskSHA != rec.SHA256 {
		_, newManifestJSON, newManifestErr := parseSkillUIManifestFromFiles(rec.Slug, diskFiles)
		newErrStr := ""
		if newManifestErr != nil {
			newManifestJSON = ""
			newErrStr = newManifestErr.Error()
		}
		rec.SHA256 = diskSHA
		rec.FileCount = len(diskFiles)
		rec.UIManifestJSON = newManifestJSON
		rec.UIManifestError = newErrStr
	}
	effectiveMD, effectiveFiles := diskMD, diskFiles
	if includeBody {
		rec.SkillMD = diskMD
		rec.Files = diskFiles
	}
	rec.FileCount = len(diskFiles)
	rec.Entrypoint = resolveSkillEntrypoint(effectiveMD, effectiveFiles)
	rec.ExecMode = resolveSkillExecMode(effectiveMD, rec.Entrypoint)
	rec.HasUIPlugin = rec.UIManifestJSON != "" && rec.UIManifestError == ""
	return nil
}

func (s *GatewayStore) UpsertPlatformSkill(ctx context.Context, rec platformSkillRecord) (platformSkillRecord, error) {
	_, uiManifestJSON, uiManifestErr := parseSkillUIManifestFromFiles(rec.Slug, rec.Files)
	if uiManifestErr != nil {
		return rec, uiManifestErr
	}
	rec.UIManifestJSON = uiManifestJSON
	rec.UIManifestError = ""
	rec.HasUIPlugin = uiManifestJSON != ""

	nowMs := time.Now().UnixMilli()
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = nowMs
	}
	rec.UpdatedAtMs = nowMs
	rec.SHA256 = computeSkillSHA256(rec.SkillMD, rec.Files)
	rec.FileCount = len(rec.Files)
	rec.Entrypoint = resolveSkillEntrypoint(rec.SkillMD, rec.Files)
	rec.ExecMode = resolveSkillExecMode(rec.SkillMD, rec.Entrypoint)

	storageDir, diskErr := s.writeSkillFilesToDisk(rec.Slug, rec.SkillMD, rec.Files)
	if diskErr == nil && storageDir != "" {
		syncBuiltinSkillMarkerOnUpsert(s.skillStorageRoot(), rec.Slug, rec.SHA256)
	}
	dbSkillMD := rec.SkillMD
	dbFilesJSON := "[]"
	if diskErr == nil && storageDir != "" {
		// Content lives on the Gateway filesystem; SQLite keeps only the lightweight metadata index.
		dbSkillMD = ""
		dbFilesJSON = "[]"
	} else {
		raw, _ := json.Marshal(rec.Files)
		dbFilesJSON = string(raw)
	}

	enabledInt := 0
	if rec.Enabled {
		enabledInt = 1
	}
	_, err := s.db.ExecContext(ctx, gatewayUpsertSQL(gatewayUpsert{
		insert: "INSERT INTO platform_skills (\n\t\tslug, name, description, scope, category,\n\t\tenabled, skill_md, files_json, file_count, storage_dir, sha256, owner_id, owner_name,\n\t\tcreated_at_ms, updated_at_ms, last_run_at_ms, run_count, ui_manifest_json, ui_manifest_error\n\t) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		target: []string{"slug"},
		set: []string{
			"name=excluded.name",
			"description=excluded.description",
			"scope=excluded.scope",
			"category=excluded.category",
			"enabled=excluded.enabled",
			"skill_md=excluded.skill_md",
			"files_json=excluded.files_json",
			"file_count=excluded.file_count",
			"storage_dir=excluded.storage_dir",
			"sha256=excluded.sha256",
			"updated_at_ms=excluded.updated_at_ms",
			"ui_manifest_json=excluded.ui_manifest_json",
			"ui_manifest_error=excluded.ui_manifest_error",
		},
	}),
		rec.Slug, rec.Name, rec.Description, rec.Scope, rec.Category,
		enabledInt, dbSkillMD, dbFilesJSON, rec.FileCount, storageDir, rec.SHA256, rec.OwnerID, rec.OwnerName,
		rec.CreatedAtMs, rec.UpdatedAtMs, rec.LastRunAtMs, rec.RunCount, rec.UIManifestJSON, rec.UIManifestError,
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

func (s *GatewayStore) TogglePlatformSkill(ctx context.Context, slug string, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE platform_skills SET enabled=?, updated_at_ms=? WHERE slug=?`, v, time.Now().UnixMilli(), slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *GatewayStore) DeletePlatformSkill(ctx context.Context, slug string) error {
	if isBuiltinSystemSkill(slug) {
		return errors.New("system_skill_protected")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM platform_skills WHERE slug=?`, slug)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if root := s.skillStorageRoot(); root != "" && skillSlugPattern.MatchString(slug) {
		_ = os.RemoveAll(filepath.Join(root, slug))
	}
	s.cleanupSkillPluginOverride(ctx, slug)
	s.DeleteSkillTargetPolicy(ctx, slug)
	return nil
}

func (s *GatewayStore) reconcilePluginDeclaredMCPServer(
	ctx context.Context,
	previousManifest, nextManifest *SkillPluginManifest,
	enabled bool,
	ownerID, ownerName string,
) {
	if s == nil {
		return
	}
	var prevSlug, nextSlug string
	if previousManifest != nil && previousManifest.MCPServer != nil {
		prevSlug = previousManifest.MCPServer.Slug
	}
	if nextManifest != nil && nextManifest.MCPServer != nil {
		nextSlug = nextManifest.MCPServer.Slug
	}
	if prevSlug != "" && prevSlug != nextSlug && prevSlug != mcpDomainDoops && prevSlug != mcpDomainDoSQL {
		_ = s.DeletePlatformMCPServer(ctx, prevSlug)
	}
	if nextManifest == nil || nextManifest.MCPServer == nil {
		return
	}
	ms := nextManifest.MCPServer
	if ms.Slug == "" || ms.Slug == mcpDomainDoops || ms.Slug == mcpDomainDoSQL {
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
		Enabled:         enabled,
		AutoStart:       true,
		ToolTimeoutSecs: ms.ToolTimeoutSecs,
		TargetModes:     append([]string(nil), nextManifest.Capabilities.TargetModes...),
		ReadTools:       append([]string(nil), ms.ReadTools...),
		ApplyTools:      append([]string(nil), ms.ApplyTools...),
		OwnerID:         ownerID,
		OwnerName:       ownerName,
	})
}

func (s *GatewayStore) RecordPlatformSkillRun(ctx context.Context, slugs []string, atMs int64) {
	if len(slugs) == 0 {
		return
	}
	if atMs <= 0 {
		atMs = time.Now().UnixMilli()
	}
	for _, slug := range slugs {
		_, _ = s.db.ExecContext(ctx, `UPDATE platform_skills SET run_count=run_count+1, last_run_at_ms=? WHERE slug=?`, atMs, slug)
	}
}

type skillMutationRequest struct {
	Action      string              `json:"action"` // upsert | toggle | delete | reset_system | sync | set_targets | run
	Slug        string              `json:"slug"`
	Name        string              `json:"name,omitempty"`
	Description string              `json:"description,omitempty"`
	Scope       string              `json:"scope,omitempty"`
	Category    string              `json:"category,omitempty"`
	Enabled     *bool               `json:"enabled,omitempty"`
	SkillMD     string              `json:"skill_md,omitempty"`
	Files       []platformSkillFile `json:"files,omitempty"`
	TargetMode  string              `json:"target_mode,omitempty"`
	Targets     []monitorTargetRef  `json:"targets,omitempty"`
	Prompt      string              `json:"prompt,omitempty"`
}

func writeSkillHTTPError(w http.ResponseWriter, status int, code, msg string) {
	writeDoopsError(w, status, "", doopsErrorResponse{Error: code, Code: code, Message: msg})
}

func (h *GatewayHub) HandlePlatformSkills(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	subPath := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/skills"), "/")

	switch r.Method {
	case http.MethodGet:
		if subPath != "" {
			if targetSlug, suffix, hasSlash := strings.Cut(subPath, "/"); hasSlash {
				if suffix == "targets" {
					h.handleSkillTargetsGet(w, r, auth, targetSlug)
					return
				}
				writeSkillHTTPError(w, 404, "skill_route_invalid", "不支持的 Skill 路径")
				return
			}
			if !skillSlugPattern.MatchString(subPath) {
				writeSkillHTTPError(w, 400, "invalid_skill_slug", "Skill 标识仅支持小写字母、数字和连字符")
				return
			}
			rec, err := h.skillsStore.GetPlatformSkill(r.Context(), auth, subPath)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					writeSkillHTTPError(w, 404, "skill_not_found", "Skill 不存在或无权查看")
					return
				}
				writeSkillHTTPError(w, 503, "skill_store_unavailable", "无法读取 Skill 详情")
				return
			}
			writeJSONHTTP(w, map[string]any{"skill": rec})
			return
		}
		q := r.URL.Query()
		includeBody := q.Get("include_body") == "1" || q.Get("include_body") == "true"
		items, err := h.skillsStore.ListPlatformSkills(r.Context(), auth, strings.TrimSpace(q.Get("scope")), strings.TrimSpace(q.Get("category")), includeBody)
		if err != nil {
			writeSkillHTTPError(w, 503, "skill_store_unavailable", "无法读取 Skill 列表")
			return
		}
		resp := map[string]any{"skills": items}
		if rawTarget := strings.TrimSpace(q.Get("target")); rawTarget != "" {
			cluster, instance, ok := strings.Cut(rawTarget, "/")
			if !ok || !monitorID(cluster) || !monitorID(instance) {
				writeSkillHTTPError(w, 400, "invalid_target", "目标格式应为 cluster/instance")
				return
			}
			if !h.skillsStore.UserIsPlatformAdmin(auth.UserID) && !h.skillsStore.UserCanUseTarget(auth.UserID, cluster, instance) {
				writeSkillHTTPError(w, 403, "target_forbidden", "当前账号无权查看该目标已加载的 Skill")
				return
			}
			callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(r.Context(), auth), 20*time.Second)
			rawOut, callErr := h.RunInternalToolCall(callCtx, cluster, instance, skillsInspectTool, map[string]any{
				"session_id": "skills-inspect-" + randomHex(4),
			})
			cancel()
			if callErr != nil {
				resp["agent_error"] = trimTail(sanitizeSecretText(callErr.Error()), 200)
			} else {
				var parsed struct {
					Root   string                 `json:"root"`
					Skills []agentLoadedSkillInfo `json:"skills"`
				}
				if json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed) == nil {
					resp["agent_skills_root"] = parsed.Root
					resp["agent_skills"] = parsed.Skills
				}
			}
		}
		writeJSONHTTP(w, resp)

	case http.MethodPut:
		targetSlug, suffix, hasSlash := strings.Cut(subPath, "/")
		if !hasSlash || suffix != "targets" {
			writeSkillHTTPError(w, 405, "method_not_allowed", "仅支持 PUT /v1/skills/<slug>/targets")
			return
		}
		h.handleSkillTargetsPut(w, r, auth, targetSlug)

	case http.MethodPost:
		if subPath != "" && subPath != "run" {
			writeSkillHTTPError(w, 405, "method_not_allowed", "不支持对该路径 POST")
			return
		}
		var req skillMutationRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSkillTotalBytes+64*1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			writeSkillHTTPError(w, 400, "invalid_skill_json", "Skill 请求格式无效或超出 1 MiB 大小限制")
			return
		}
		isAdmin := h.skillsStore.UserIsPlatformAdmin(auth.UserID)
		action := strings.TrimSpace(req.Action)
		if subPath == "run" {
			action = "run"
		} else if action == "" {
			action = "upsert"
		}
		slug := strings.ToLower(strings.TrimSpace(req.Slug))
		if action == "set_targets" {
			h.executeSkillSetTargets(w, r, auth, slug, req.TargetMode, req.Targets)
			return
		}
		auditID, startErr := h.skillsStore.StartAudit(AuditEvent{
			Action:         GatewayAction("skill:" + action),
			Session:        "skills-registry",
			CommandSummary: fmt.Sprintf("action=%s slug=%s", action, slug),
		}.withAuth(auth))
		if startErr != nil {
			writeSkillHTTPError(w, http.StatusServiceUnavailable, "audit_unavailable", "审计服务不可用，已拒绝 Skill 变更")
			return
		}
		auditStatus := "success"
		auditErr := ""
		defer func() {
			if auditID <= 0 {
				return
			}
			if err := h.skillsStore.FinishAudit(auditID, AuditFinish{Status: auditStatus, Error: auditErr}); err != nil {
				log.Printf("[gateway] skill audit finish failed: id=%d action=%s err=%v", auditID, action, err)
			}
		}()
		writeSkillMutationError := func(status int, code, msg string) {
			auditStatus = "error"
			auditErr = code
			writeSkillHTTPError(w, status, code, msg)
		}

		switch action {
		case "upsert":
			if !skillSlugPattern.MatchString(slug) {
				writeSkillMutationError(400, "invalid_skill_slug", "Skill 标识（slug）必须为 1–63 位小写字母、数字或连字符")
				return
			}
			if len(strings.TrimSpace(req.SkillMD)) == 0 {
				writeSkillMutationError(400, "skill_md_required", "SKILL.md 正文不能为空")
				return
			}
			if len(req.SkillMD) > maxSkillMarkdownBytes {
				writeSkillMutationError(400, "skill_md_too_large", "SKILL.md 超过 512 KiB 限制")
				return
			}
			cleanFiles, filesBytes, err := sanitizeSkillFiles(req.Files)
			if err != nil {
				writeSkillMutationError(400, err.Error(), "Skill 附属文件路径非法或超过大小限制")
				return
			}
			if len(req.SkillMD)+filesBytes > maxSkillTotalBytes {
				writeSkillMutationError(400, "skill_total_too_large", "Skill 总大小超过 1 MiB 限制")
				return
			}

			existing, existErr := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
			exists := existErr == nil
			scope := "custom"
			if exists {
				scope = existing.Scope
				if scope == "system" && !isAdmin {
					writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可修改系统 Skill")
					return
				}
				if scope == "custom" && !isAdmin && existing.OwnerID != auth.UserID {
					writeSkillMutationError(403, "skill_owner_required", "无权修改其他用户上传的自定义 Skill")
					return
				}
				if scope == "custom" && strings.TrimSpace(req.Scope) == "system" {
					if !isAdmin {
						writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可将自定义 Skill 晋升为系统插件")
						return
					}
					scope = "system"
				}
			} else if strings.TrimSpace(req.Scope) == "system" {
				if !isAdmin {
					writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可创建系统 Skill")
					return
				}
				scope = "system"
			}
			if exists && scope == "system" && len(cleanFiles) == 0 {
				for _, file := range existing.Files {
					if isPluginManifestFilePath(file.Path) {
						cleanFiles = append(cleanFiles, file)
						break
					}
				}
				filesBytes = 0
				for _, file := range cleanFiles {
					filesBytes += len(file.Content)
				}
			}
			if len(req.SkillMD)+filesBytes > maxSkillTotalBytes {
				writeSkillMutationError(400, "skill_total_too_large", "Skill 总大小超过 1 MiB 限制")
				return
			}

			fmName, fmDesc := parseSkillFrontmatter(req.SkillMD)
			name := strings.TrimSpace(req.Name)
			if name == "" {
				name = fmName
			}
			if name == "" {
				name = slug
			}
			desc := strings.TrimSpace(req.Description)
			if desc == "" {
				desc = fmDesc
			}

			category := strings.TrimSpace(req.Category)
			switch category {
			case "inspection", "security", "ops":
			default:
				if exists {
					category = existing.Category
				} else {
					category = "inspection"
				}
			}

			// Execution dispatch lives in the package: validate the declared
			// exec_mode / entrypoint pair so a saved Skill is always runnable.
			declaredExecMode := strings.ToLower(strings.TrimSpace(skillFrontmatterValue(req.SkillMD, "exec_mode")))
			if declaredExecMode != "" && declaredExecMode != skillExecModeAuto && declaredExecMode != skillExecModeScript && declaredExecMode != skillExecModeAgent {
				writeSkillMutationError(400, "invalid_skill_exec_mode", "exec_mode 仅支持 auto、script 或 agent")
				return
			}
			declaredEntry := strings.TrimSpace(skillFrontmatterValue(req.SkillMD, "entrypoint"))
			if declaredEntry != "" {
				if norm, err := validateSkillRelPath(declaredEntry); err != nil || !skillFilesContain(cleanFiles, norm) {
					writeSkillMutationError(400, "skill_entrypoint_missing", "SKILL.md 声明的 entrypoint 必须在 files 中真实存在")
					return
				}
			}
			if declaredExecMode == skillExecModeScript && resolveSkillEntrypoint(req.SkillMD, cleanFiles) == "" {
				writeSkillMutationError(400, "skill_entrypoint_missing", "exec_mode 为 script 时必须声明可用的 entrypoint 脚本")
				return
			}
			// PLG-02: strictly validate optional plugin.yaml before saving so invalid
			// L2 manifests fail atomically without leaving partial files on disk.
			parsedManifest, _, manifestErr := parseSkillUIManifestFromFiles(slug, cleanFiles)
			if manifestErr != nil {
				writeSkillMutationError(400, "invalid_plugin_manifest", "plugin.yaml 校验失败："+manifestErr.Error())
				return
			}

			enabled := true
			if req.Enabled != nil {
				enabled = *req.Enabled
			} else if exists {
				enabled = existing.Enabled
			}

			ownerID := auth.UserID
			ownerName := auth.UserID
			if dbUserName, ok := h.skillsStore.LookupUserNameByID(r.Context(), auth.UserID); ok {
				ownerName = dbUserName
			}
			if exists {
				ownerID = existing.OwnerID
				ownerName = existing.OwnerName
			}

			saved, err := h.skillsStore.UpsertPlatformSkill(r.Context(), platformSkillRecord{
				Slug:        slug,
				Name:        name,
				Description: desc,
				Scope:       scope,
				Category:    category,
				Enabled:     enabled,
				SkillMD:     req.SkillMD,
				Files:       cleanFiles,
				OwnerID:     ownerID,
				OwnerName:   ownerName,
				CreatedAtMs: existing.CreatedAtMs,
				LastRunAtMs: existing.LastRunAtMs,
				RunCount:    existing.RunCount,
			})
			if err != nil {
				writeSkillMutationError(503, "skill_save_failed", "保存 Skill 失败")
				return
			}
			if saved.Scope == "system" && isAdmin {
				var prevManifest *SkillPluginManifest
				if exists {
					prevManifest = decodeStoredSkillUIManifest(existing.UIManifestJSON)
				}
				h.skillsStore.reconcilePluginDeclaredMCPServer(r.Context(), prevManifest, parsedManifest, saved.Enabled, ownerID, ownerName)
			}
			saved.CanEdit = true
			saved.CanDelete = saved.Scope == "custom" || (saved.Scope == "system" && isAdmin && !isBuiltinSystemSkill(saved.Slug))
			writeJSONHTTP(w, map[string]any{"skill": saved})

		case "toggle":
			if !skillSlugPattern.MatchString(slug) || req.Enabled == nil {
				writeSkillMutationError(400, "invalid_toggle_request", "请提供有效的 Skill 标识与开关状态")
				return
			}
			existing, err := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
			if err != nil {
				writeSkillMutationError(404, "skill_not_found", "Skill 不存在")
				return
			}
			if existing.Scope == "system" && !isAdmin {
				writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可开关系统 Skill")
				return
			}
			if existing.Scope == "custom" && !isAdmin && existing.OwnerID != auth.UserID {
				writeSkillMutationError(403, "skill_owner_required", "无权修改其他用户的自定义 Skill")
				return
			}
			if err := h.skillsStore.TogglePlatformSkill(r.Context(), slug, *req.Enabled); err != nil {
				writeSkillMutationError(503, "skill_toggle_failed", "更新 Skill 开关失败")
				return
			}
			if existing.Scope == "system" {
				if m := decodeStoredSkillUIManifest(existing.UIManifestJSON); m != nil && m.MCPServer != nil {
					_ = h.skillsStore.TogglePlatformMCPServer(r.Context(), m.MCPServer.Slug, *req.Enabled)
				}
			}
			updated, _ := h.skillsStore.GetPlatformSkill(r.Context(), auth, slug)
			writeJSONHTTP(w, map[string]any{"skill": updated})

		case "delete":
			if !skillSlugPattern.MatchString(slug) {
				writeSkillMutationError(400, "invalid_skill_slug", "请提供有效的 Skill 标识")
				return
			}
			existing, err := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
			if err != nil {
				writeSkillMutationError(404, "skill_not_found", "Skill 不存在")
				return
			}
			if isBuiltinSystemSkill(slug) {
				writeSkillMutationError(409, "system_skill_protected", "系统内置 Skill 不允许删除，可关闭或编辑覆盖")
				return
			}
			if existing.Scope == "system" && !isAdmin {
				writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可卸载已安装的平台插件")
				return
			}
			if existing.Scope == "custom" && !isAdmin && existing.OwnerID != auth.UserID {
				writeSkillMutationError(403, "skill_owner_required", "无权删除其他用户的自定义 Skill")
				return
			}
			prevMode, prevBoundTargets, _ := h.skillsStore.GetSkillTargetPolicy(r.Context(), slug, existing.Scope)
			if err := h.skillsStore.DeletePlatformSkill(r.Context(), slug); err != nil {
				writeSkillMutationError(503, "skill_delete_failed", "删除 Skill 失败")
				return
			}
			if prevMode == skillTargetModeTargets {
				for _, t := range prevBoundTargets {
					if h.getAgent(t.Cluster, t.Instance) != nil {
						_ = h.removeSkillFromAgent(r.Context(), auth, t, slug)
					}
				}
			}
			if existing.Scope == "system" {
				if m := decodeStoredSkillUIManifest(existing.UIManifestJSON); m != nil && m.MCPServer != nil {
					_ = h.skillsStore.DeletePlatformMCPServer(r.Context(), m.MCPServer.Slug)
				}
			}
			writeJSONHTTP(w, map[string]any{"deleted": slug})

		case "reset_system":
			if !isAdmin {
				writeSkillMutationError(403, "system_skill_admin_required", "仅平台管理员可重置系统 Skill")
				return
			}
			var found *defaultSystemSkillSpec
			for i := range builtinSystemSkills {
				if builtinSystemSkills[i].Slug == slug {
					found = &builtinSystemSkills[i]
					break
				}
			}
			if found == nil {
				writeSkillMutationError(404, "builtin_skill_not_found", "未找到对应的系统内置 Skill 模板")
				return
			}
			// Restore the full builtin package (SKILL.md plus scripts) from the embed,
			// not just the Markdown body.
			builtinMD, builtinFiles, err := loadBuiltinSkillPackage(*found)
			if err != nil {
				writeSkillMutationError(500, "builtin_skill_load_failed", "加载系统内置 Skill 包失败")
				return
			}
			metadata, err := parseBuiltinSkillPackageMetadata(found.Slug, builtinMD, builtinFiles)
			if err != nil {
				writeSkillMutationError(500, "builtin_skill_metadata_invalid", "系统内置 Skill 包元数据无效")
				return
			}
			existing, _ := h.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, slug)
			saved, err := h.skillsStore.UpsertPlatformSkill(r.Context(), platformSkillRecord{
				Slug:        found.Slug,
				Name:        metadata.Name,
				Description: metadata.Description,
				Scope:       "system",
				Category:    metadata.Category,
				Enabled:     true,
				SkillMD:     builtinMD,
				Files:       builtinFiles,
				OwnerID:     "system",
				OwnerName:   "DoOps 系统内置",
				CreatedAtMs: existing.CreatedAtMs,
				LastRunAtMs: existing.LastRunAtMs,
				RunCount:    existing.RunCount,
			})
			if err != nil {
				writeSkillMutationError(503, "skill_reset_failed", "重置系统 Skill 失败")
				return
			}
			saved.CanEdit = true
			saved.CanDelete = false
			writeJSONHTTP(w, map[string]any{"skill": saved})

		case "sync":
			results, err := h.syncSkillsToTargets(r.Context(), auth, slug, req.Targets)
			if err != nil {
				writeSkillMutationError(400, "skill_sync_failed", err.Error())
				return
			}
			writeJSONHTTP(w, map[string]any{"results": results})

		case "run":
			status, code, msg := h.handleSkillActionRun(w, r, auth, slug, req.Targets, req.Prompt)
			if status != 200 {
				writeSkillMutationError(status, code, msg)
				return
			}

		default:
			writeSkillMutationError(400, "invalid_skill_action", "不支持的 Skill 操作")
		}

	default:
		w.Header().Set("Allow", "GET, POST, PUT")
		writeSkillHTTPError(w, 405, "method_not_allowed", "仅支持 GET / POST / PUT")
	}
}

type skillSyncTargetResult struct {
	Cluster     string `json:"cluster"`
	Instance    string `json:"instance"`
	Action      string `json:"action,omitempty"` // mount | unmount | sync
	SyncedCount int    `json:"synced_count"`
	Status      string `json:"status"` // ok | offline | error | skipped
	Detail      string `json:"detail,omitempty"`
}

func skillOwnedOrSystem(sk platformSkillRecord, auth TokenAuth) bool {
	if sk.Scope == "system" {
		return true
	}
	return auth.UserID != "" && sk.OwnerID == auth.UserID
}

func (h *GatewayHub) syncSkillsToTargets(ctx context.Context, auth TokenAuth, slug string, requested []monitorTargetRef) ([]skillSyncTargetResult, error) {
	var skills []platformSkillRecord
	if slug != "" {
		rec, err := h.skillsStore.GetPlatformSkill(ctx, auth, slug)
		if err != nil {
			return nil, fmt.Errorf("skill %q not found or forbidden", slug)
		}
		if !skillOwnedOrSystem(rec, auth) {
			return nil, fmt.Errorf("skill %q is a custom skill owned by another user and cannot be synced", slug)
		}
		skills = []platformSkillRecord{rec}
	} else {
		all, err := h.skillsStore.ListPlatformSkills(ctx, auth, "", "", true)
		if err != nil {
			return nil, err
		}
		for _, item := range all {
			if item.Enabled && skillOwnedOrSystem(item, auth) {
				skills = append(skills, item)
			}
		}
	}

	plan := monitorRunPlan{
		TriggeredBy: auth.UserID,
		Auth:        auth,
		ScopeMode:   "all_online",
		Targets:     requested,
	}
	if len(requested) > 0 {
		plan.ScopeMode = "targets"
	}
	targets := h.resolveMonitorPlanTargets(ctx, plan)
	results := make([]skillSyncTargetResult, 0, len(targets))

	for _, t := range targets {
		if h.getAgent(t.Cluster, t.Instance) == nil {
			results = append(results, skillSyncTargetResult{
				Cluster: t.Cluster, Instance: t.Instance, Action: "sync", Status: "offline", Detail: "目标 Agent 当前离线",
			})
			continue
		}
		allowedSkills := make([]platformSkillRecord, 0, len(skills))
		for _, sk := range skills {
			allowed, err := h.skillsStore.SkillAllowedOnTarget(ctx, sk, t.Cluster, t.Instance)
			if err == nil && allowed {
				allowedSkills = append(allowedSkills, sk)
			}
		}
		if len(allowedSkills) == 0 {
			st := "ok"
			detail := "该目标 Agent 无待同步的已绑定 Skill"
			if slug != "" {
				st = "skipped"
				detail = "Skill 未挂载到该目标 Agent（skill_target_not_bound）"
			}
			results = append(results, skillSyncTargetResult{
				Cluster: t.Cluster, Instance: t.Instance, Action: "sync", SyncedCount: 0, Status: st, Detail: detail,
			})
			continue
		}
		synced := 0
		var lastErr string
		for _, sk := range allowedSkills {
			if err := h.syncOneSkillToAgent(ctx, auth, t, sk); err != nil {
				lastErr = err.Error()
			} else {
				synced++
			}
		}
		st := "ok"
		detail := fmt.Sprintf("已同步 %d / %d 个 Skill 到 Agent", synced, len(allowedSkills))
		if lastErr != "" && synced == 0 {
			st = "error"
			detail = lastErr
		} else if lastErr != "" {
			st = "error"
			detail += "（部分失败：" + lastErr + "）"
		}
		results = append(results, skillSyncTargetResult{
			Cluster: t.Cluster, Instance: t.Instance, Action: "sync", SyncedCount: synced, Status: st, Detail: detail,
		})
	}
	return results, nil
}

var skillSyncBusyBackoffs = []time.Duration{
	500 * time.Millisecond,
	1 * time.Second,
	2 * time.Second,
}

func (h *GatewayHub) syncOneSkillToAgent(ctx context.Context, auth TokenAuth, target monitorTargetRef, sk platformSkillRecord) error {
	payload := map[string]any{
		"session_id": "skill-sync",
		"slug":       sk.Slug,
		"skill_md":   sk.SkillMD,
		"files":      filterAgentSyncSkillFiles(sk.Files),
		"remove":     false,
	}
	var lastErr error
	for attempt := 0; attempt <= len(skillSyncBusyBackoffs); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(skillSyncBusyBackoffs[attempt-1])
			select {
			case <-ctx.Done():
				timer.Stop()
				return lastErr
			case <-timer.C:
			}
		}
		callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 15*time.Second)
		_, err := h.RunInternalToolCall(callCtx, target.Cluster, target.Instance, skillSyncTool, payload)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		if !strings.Contains(strings.ToLower(err.Error()), "target busy") {
			return err
		}
	}
	return lastErr
}
