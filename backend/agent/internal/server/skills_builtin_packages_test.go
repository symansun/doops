package server

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestBuiltinSkillPackagesEmbedDiskIndexAndReset locks the SF-01 contract: the
// builtin inspection skills are real, embedded directory packages; seeding
// materializes them under <dbDir>/skills/<slug>/ while SQLite keeps only a
// lightweight index; editing SKILL.md on disk is visible on the next read; and
// reset_system restores the whole package including scripts.
func TestBuiltinSkillPackagesEmbedDiskIndexAndReset(t *testing.T) {
	f := monitorEngineFixture(t)

	// 0. The embed pattern must carry underscore-prefixed fixtures too
	// (//go:embed all:skills_builtin); _embedcheck is not a real Skill package.
	if _, err := fs.ReadFile(builtinSkillPackagesFS, "skills_builtin/_embedcheck/README.md"); err != nil {
		t.Fatalf("expected embedded _embedcheck fixture: %v", err)
	}

	// 1. Every builtin spec loads its real package from the embed.
	var vmHost *defaultSystemSkillSpec
	for i := range builtinSystemSkills {
		spec := &builtinSystemSkills[i]
		skillMD, _, err := loadBuiltinSkillPackage(*spec)
		if err != nil {
			t.Fatalf("load builtin package %s: %v", spec.Slug, err)
		}
		if !strings.HasPrefix(strings.TrimSpace(skillMD), "---") {
			t.Fatalf("builtin package %s SKILL.md missing frontmatter", spec.Slug)
		}
		if spec.Slug == "inspect-vm-host" {
			vmHost = spec
		}
	}
	if vmHost == nil {
		t.Fatal("inspect-vm-host spec missing")
	}
	builtinMD, builtinFiles, err := loadBuiltinSkillPackage(*vmHost)
	if err != nil {
		t.Fatalf("load vm-host package: %v", err)
	}
	entryPath := resolveSkillEntrypoint(builtinMD, builtinFiles)
	entryContent := ""
	if entryPath != "" {
		found := false
		for _, file := range builtinFiles {
			if file.Path == entryPath {
				entryContent = file.Content
				found = true
			}
		}
		if !found {
			t.Fatalf("entrypoint %q not attached to package (files=%+v)", entryPath, builtinFiles)
		}
	}

	// 2. Seeding materializes the package and keeps SQLite a lightweight index.
	vmDir := filepath.Join(f.store.dbDir, "skills", "inspect-vm-host")
	mdPath := filepath.Join(vmDir, "SKILL.md")
	diskMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("expected builtin SKILL.md materialized at %s: %v", mdPath, err)
	}
	if string(diskMD) != builtinMD {
		t.Fatalf("materialized SKILL.md does not match embedded package")
	}
	var scriptPath string
	if entryPath != "" {
		scriptPath = filepath.Join(vmDir, filepath.FromSlash(entryPath))
		diskScript, err := os.ReadFile(scriptPath)
		if err != nil {
			t.Fatalf("expected builtin entrypoint materialized at %s: %v", scriptPath, err)
		}
		if string(diskScript) != entryContent {
			t.Fatalf("materialized entrypoint does not match embedded package")
		}
	}
	var dbMD, filesJSON, storageDir string
	var fileCount int
	if err := f.store.db.QueryRowContext(context.Background(),
		`SELECT skill_md, files_json, file_count, storage_dir FROM platform_skills WHERE slug=?`,
		"inspect-vm-host").Scan(&dbMD, &filesJSON, &fileCount, &storageDir); err != nil {
		t.Fatalf("query builtin index row: %v", err)
	}
	if dbMD != "" || filesJSON != "[]" {
		t.Fatalf("expected lightweight SQLite index, got skill_md=%q files_json=%q", dbMD, filesJSON)
	}
	if storageDir != "skills/inspect-vm-host" || fileCount != len(builtinFiles) {
		t.Fatalf("unexpected storage index storage_dir=%q file_count=%d", storageDir, fileCount)
	}

	// 3. Editing SKILL.md on disk is reflected on the next read (acceptance red line 1).
	const marker = "SF-01-DISK-EDIT-MARKER"
	if err := os.WriteFile(mdPath, []byte(builtinMD+marker), 0600); err != nil {
		t.Fatalf("edit disk SKILL.md: %v", err)
	}
	rec, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, "inspect-vm-host")
	if err != nil {
		t.Fatalf("GetPlatformSkill after disk edit: %v", err)
	}
	if !strings.Contains(rec.SkillMD, marker) {
		t.Fatalf("expected disk edit reflected in skill read, got %q", rec.SkillMD)
	}
	detailRaw := f.http(t, f.admin, "GET", "/v1/skills/inspect-vm-host", "", 200)
	if !strings.Contains(string(detailRaw), marker) {
		t.Fatalf("expected disk edit reflected in HTTP detail, got %s", string(detailRaw))
	}

	// 4. reset_system restores the full builtin package, including scripts.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"upsert","slug":"inspect-vm-host","skill_md":"# 管理员定制正文"}`, 200)
	if entryPath != "" {
		if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
			t.Fatalf("expected upsert to replace the package without scripts, err=%v", err)
		}
	}
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"reset_system","slug":"inspect-vm-host"}`, 200)
	resetMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read SKILL.md after reset: %v", err)
	}
	if string(resetMD) != builtinMD {
		t.Fatalf("expected reset to restore builtin SKILL.md")
	}
	if entryPath != "" {
		resetScript, err := os.ReadFile(scriptPath)
		if err != nil {
			t.Fatalf("expected reset to restore builtin scripts: %v", err)
		}
		if string(resetScript) != entryContent {
			t.Fatalf("expected reset to restore builtin script content")
		}
	}
}

func TestBuiltinSkillDiskMetadataDrivesIndex(t *testing.T) {
	f := monitorEngineFixture(t)
	slug := "inspect-vm-host"
	skillDir := filepath.Join(f.store.dbDir, "skills", slug)
	mdPath := filepath.Join(skillDir, "SKILL.md")
	manifestPath := filepath.Join(skillDir, "plugin.yaml")
	originalMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read builtin SKILL.md: %v", err)
	}
	originalManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read builtin plugin.yaml: %v", err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(mdPath, originalMD, 0600)
		_ = os.WriteFile(manifestPath, originalManifest, 0600)
	})

	updatedMD := strings.Replace(string(originalMD), "name: 虚机与物理机系统巡检 Skill", "name: 磁盘重载后的主机巡检", 1)
	updatedMD = strings.Replace(updatedMD, "description: 只读采集主机与虚机 CPU、内存、去重磁盘容量、物理块设备 I/O、网卡吞吐、NVIDIA GPU、进程与内核安全基线", "description: 磁盘重载后的主机巡检元数据", 1)
	updatedManifest := strings.Replace(string(originalManifest), "  category: observability", "  category: ops", 1)
	if updatedMD == string(originalMD) || updatedManifest == string(originalManifest) {
		t.Fatal("builtin metadata fixture did not contain expected source fields")
	}
	if err := os.WriteFile(mdPath, []byte(updatedMD), 0600); err != nil {
		t.Fatalf("write updated SKILL.md: %v", err)
	}
	if err := os.WriteFile(manifestPath, []byte(updatedManifest), 0600); err != nil {
		t.Fatalf("write updated plugin.yaml: %v", err)
	}

	rec, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("read disk metadata: %v", err)
	}
	if rec.Name != "磁盘重载后的主机巡检" || rec.Description != "磁盘重载后的主机巡检元数据" || rec.Category != "ops" {
		t.Fatalf("disk metadata did not drive index: %+v", rec)
	}
	var dbName, dbDescription, dbCategory string
	if err := f.store.db.QueryRowContext(context.Background(), `SELECT name, description, category FROM platform_skills WHERE slug=?`, slug).Scan(&dbName, &dbDescription, &dbCategory); err != nil {
		t.Fatalf("read refreshed metadata index: %v", err)
	}
	if dbName != rec.Name || dbDescription != rec.Description || dbCategory != rec.Category {
		t.Fatalf("metadata index is stale: name=%q description=%q category=%q record=%+v", dbName, dbDescription, dbCategory, rec)
	}
	filtered, err := f.store.ListPlatformSkills(context.Background(), TokenAuth{UserID: "system"}, "system", "ops", false)
	if err != nil {
		t.Fatalf("list refreshed metadata: %v", err)
	}
	found := false
	for _, item := range filtered {
		if item.Slug == slug {
			found = true
		}
	}
	if !found {
		t.Fatalf("category filter did not use refreshed package metadata")
	}
}

func TestBuiltinSkillLegacyPackageReceivesManifestMigration(t *testing.T) {
	f := monitorEngineFixture(t)
	slug := "inspect-vm-host"
	skillDir := filepath.Join(f.store.dbDir, "skills", slug)
	mdPath := filepath.Join(skillDir, "SKILL.md")
	manifestPath := filepath.Join(skillDir, "plugin.yaml")
	entryPath := filepath.Join(skillDir, "scripts", "inspect.sh")
	originalManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read embedded manifest: %v", err)
	}
	originalScript, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("read embedded entrypoint: %v", err)
	}
	legacyMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read legacy skill body: %v", err)
	}
	const marker = "LEGACY_PACKAGE_EDIT"
	if err := os.WriteFile(mdPath, append(legacyMD, []byte(marker)...), 0600); err != nil {
		t.Fatalf("write legacy skill body: %v", err)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatalf("remove legacy manifest: %v", err)
	}

	if err := f.store.SeedBuiltinSystemSkills(context.Background()); err != nil {
		t.Fatalf("migrate legacy builtin package: %v", err)
	}
	migratedManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read migrated manifest: %v", err)
	}
	if string(migratedManifest) != string(originalManifest) {
		t.Fatalf("migration changed the embedded manifest")
	}
	migratedMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("read migrated skill body: %v", err)
	}
	if !strings.Contains(string(migratedMD), marker) {
		t.Fatalf("migration discarded the administrator skill edit")
	}
	migratedScript, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("read migrated entrypoint: %v", err)
	}
	if string(migratedScript) != string(originalScript) {
		t.Fatalf("migration changed the administrator entrypoint")
	}
	rec, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("read migrated skill: %v", err)
	}
	if rec.UIManifestError != "" || rec.UIManifestJSON == "" {
		t.Fatalf("migrated package has invalid UI metadata: %+v", rec)
	}
}

func TestHistoricalSystemSkillWithoutManifestRemainsReadable(t *testing.T) {
	f := monitorEngineFixture(t)
	const slug = "inspect-crypto-mining"
	const skillMD = "---\nname: 历史挖矿安全巡检\ndescription: 兼容旧版持久化系统 Skill\nexec_mode: agent\n---\n\n# Legacy Skill\n"
	if _, err := f.store.UpsertPlatformSkill(context.Background(), platformSkillRecord{
		Slug:        slug,
		Name:        "旧名称",
		Description: "旧描述",
		Scope:       "system",
		Category:    "security",
		Enabled:     true,
		SkillMD:     skillMD,
	}); err != nil {
		t.Fatalf("seed historical system Skill: %v", err)
	}

	items, err := f.store.ListPlatformSkills(context.Background(), TokenAuth{UserID: "system"}, "system", "", false)
	if err != nil {
		t.Fatalf("list historical system Skill: %v", err)
	}
	for _, item := range items {
		if item.Slug != slug {
			continue
		}
		if item.Name != "历史挖矿安全巡检" || item.Description != "兼容旧版持久化系统 Skill" || item.Category != "security" {
			t.Fatalf("historical system Skill metadata changed unexpectedly: %+v", item)
		}
		return
	}
	t.Fatalf("historical system Skill %q was not returned", slug)
}

func TestHistoricalSystemSkillWithRetiredManifestInputRemainsReadable(t *testing.T) {
	f := monitorEngineFixture(t)
	const slug = "legacy-retired-catalog-input"
	const skillMD = "---\nname: 历史目录 Skill\ndescription: 保留历史声明并记录兼容错误\nexec_mode: agent\n---\n"
	if _, err := f.store.UpsertPlatformSkill(context.Background(), platformSkillRecord{
		Slug:        slug,
		Name:        "历史目录 Skill",
		Description: "保留历史声明并记录兼容错误",
		Scope:       "system",
		Category:    "inspection",
		Enabled:     true,
		SkillMD:     skillMD,
	}); err != nil {
		t.Fatalf("seed historical system Skill: %v", err)
	}
	manifestPath := filepath.Join(f.store.skillStorageRoot(), slug, "plugin.yaml")
	retiredManifest := "apiVersion: doops.sh/v1alpha1\nkind: SkillPlugin\nplugin:\n  id: skill." + slug + "\n  name: 历史目录 Skill\n  category: infrastructure\ncapabilities:\n  catalog_inputs:\n    - retired_catalog\n"
	if err := os.WriteFile(manifestPath, []byte(retiredManifest), 0600); err != nil {
		t.Fatalf("write retired manifest: %v", err)
	}
	items, err := f.store.ListPlatformSkills(context.Background(), TokenAuth{UserID: "system"}, "system", "", false)
	if err != nil {
		t.Fatalf("list historical Skill with retired manifest: %v", err)
	}
	for _, item := range items {
		if item.Slug == slug {
			if item.UIManifestError == "" || item.HasUIPlugin {
				t.Fatalf("retired manifest was not recorded as an explicit compatibility error: %+v", item)
			}
			return
		}
	}
	t.Fatalf("historical Skill %q was not returned", slug)
}

func TestPlatformSkillRowAcceptsLegacyNullColumns(t *testing.T) {
	row := legacyNullPlatformSkillRow{}
	store := &GatewayStore{}
	got, err := store.scanPlatformSkillRow(row, "system", true, false)
	if err != nil {
		t.Fatalf("scan legacy platform Skill row: %v", err)
	}
	if got.Slug != "legacy-null-manifest" || got.UIManifestJSON != "" || got.UIManifestError != "" {
		t.Fatalf("unexpected legacy platform Skill row: %+v", got)
	}
}

type legacyNullPlatformSkillRow struct{}

func (legacyNullPlatformSkillRow) Scan(dest ...any) error {
	values := []any{
		"legacy-null-manifest", "空声明历史 Skill", "兼容旧数据库 NULL 声明列", "system", "inspection",
		1, "---\nname: 空声明历史 Skill\ndescription: 兼容旧数据库 NULL 声明列\n---\n", "[]", 0,
		nil, "", "", "", int64(0), int64(0), int64(0), 0, nil, nil,
	}
	for i, target := range dest {
		value := values[i]
		switch typed := target.(type) {
		case *string:
			if value != nil {
				*typed = value.(string)
			}
		case *int:
			*typed = value.(int)
		case *int64:
			*typed = value.(int64)
		case *sql.NullString:
			if value == nil {
				*typed = sql.NullString{}
				continue
			}
			*typed = sql.NullString{String: value.(string), Valid: true}
		default:
			return fmt.Errorf("unsupported scan target %T", target)
		}
	}
	return nil
}

// TestBuiltinSkillDispatchIsPackageDriven locks the SF-02 / D9 contract: neither
// the builtin spec nor the platform skill record may carry a builtin_strategy /
// strategy_id side channel. Dispatch is derived purely from the Skill package
// (entrypoint + exec_mode), and all eight builtin capabilities stay executable:
// the six script-backed packages dispatch to their entrypoint script, the two
// AI-driven packages dispatch to the agent prompt path.
func TestBuiltinSkillDispatchIsPackageDriven(t *testing.T) {
	requireNoStrategySideChannel(t, reflect.TypeOf(defaultSystemSkillSpec{}))
	requireNoStrategySideChannel(t, reflect.TypeOf(platformSkillRecord{}))

	specType := reflect.TypeOf(defaultSystemSkillSpec{})
	for _, name := range []string{"Name", "Description", "Category", "Entrypoint"} {
		if _, ok := specType.FieldByName(name); ok {
			t.Fatalf("defaultSystemSkillSpec must not duplicate package metadata field %s", name)
		}
	}
	recType := reflect.TypeOf(platformSkillRecord{})
	for _, name := range []string{"Entrypoint", "ExecMode"} {
		if _, ok := recType.FieldByName(name); !ok {
			t.Fatalf("platformSkillRecord must declare %s", name)
		}
	}

	if len(builtinSystemSkills) != 12 {
		t.Fatalf("expected 12 builtin capabilities, got %d", len(builtinSystemSkills))
	}
	var scriptSeen, agentSeen, autoSeen int
	for i := range builtinSystemSkills {
		spec := builtinSystemSkills[i]
		md, files, err := loadBuiltinSkillPackage(spec)
		if err != nil {
			t.Fatalf("load builtin package %s: %v", spec.Slug, err)
		}
		metadata, err := parseBuiltinSkillPackageMetadata(spec.Slug, md, files)
		if err != nil {
			t.Fatalf("parse builtin package metadata %s: %v", spec.Slug, err)
		}
		rec := platformSkillRecord{Slug: spec.Slug, Name: metadata.Name, Description: metadata.Description, Category: metadata.Category, SkillMD: md, Files: files}
		rec.Entrypoint = resolveSkillEntrypoint(rec.SkillMD, rec.Files)
		rec.ExecMode = resolveSkillExecMode(rec.SkillMD, rec.Entrypoint)
		if rec.ExecMode == skillExecModeAuto {
			autoSeen++
		}
		if rec.Entrypoint != metadata.Entrypoint {
			t.Fatalf("%s entrypoint = %q, want package metadata %q", spec.Slug, rec.Entrypoint, metadata.Entrypoint)
		}
		mode := resolveSkillDispatchMode(rec, false)
		if metadata.Entrypoint != "" {
			scriptSeen++
			if mode != skillExecModeScript {
				t.Fatalf("%s must dispatch to script, got %q", spec.Slug, mode)
			}
			if got := findSkillExecutableScript(rec); got != metadata.Entrypoint {
				t.Fatalf("%s runnable script = %q, want %q", spec.Slug, got, metadata.Entrypoint)
			}
			if mode := resolveSkillDispatchMode(rec, true); mode != skillExecModeAgent {
				t.Fatalf("%s with a custom action must defer to the agent path, got %q", spec.Slug, mode)
			}
		} else {
			agentSeen++
			if mode != skillExecModeAgent {
				t.Fatalf("%s without entrypoint must dispatch to agent, got %q", spec.Slug, mode)
			}
			if got := findSkillExecutableScript(rec); got != "" {
				t.Fatalf("%s must not advertise a runnable script, got %q", spec.Slug, got)
			}
		}
	}
	if scriptSeen != 10 || agentSeen != 2 || autoSeen != 12 {
		t.Fatalf("unexpected dispatch split: script=%d agent=%d auto=%d", scriptSeen, agentSeen, autoSeen)
	}

	// exec_mode: script without a real entrypoint must degrade to the agent path.
	degraded := platformSkillRecord{Slug: "degraded", SkillMD: "---\nname: x\ndescription: y\nexec_mode: script\n---\n", ExecMode: skillExecModeScript}
	if mode := resolveSkillDispatchMode(degraded, false); mode != skillExecModeAgent {
		t.Fatalf("script without entrypoint must degrade to agent, got %q", mode)
	}

	// An explicit exec_mode: agent keeps an entrypoint-bearing Skill on the AI path.
	agentDeclared := platformSkillRecord{Slug: "inspect-vm-host", Entrypoint: "scripts/inspect.sh", ExecMode: skillExecModeAgent}
	if mode := resolveSkillDispatchMode(agentDeclared, false); mode != skillExecModeAgent {
		t.Fatalf("explicit exec_mode agent must stay agent, got %q", mode)
	}

	// shellSingleQuote must keep hostile slugs inert.
	if got := shellSingleQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("unexpected shellSingleQuote: %s", got)
	}
}

func requireNoStrategySideChannel(t *testing.T, typ reflect.Type) {
	t.Helper()
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Name == "DriverMode" || f.Name == "StrategyID" {
			t.Fatalf("%s still declares the removed strategy field %s", typ.Name(), f.Name)
		}
		tag := strings.ToLower(f.Tag.Get("json"))
		if strings.Contains(tag, "driver_mode") || strings.Contains(tag, "strategy_id") {
			t.Fatalf("%s field %s still exposes dead json tag %q", typ.Name(), f.Name, tag)
		}
	}
}
