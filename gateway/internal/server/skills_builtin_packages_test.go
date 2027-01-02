package server

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// TestBuiltinSkillPackagesEmbedDiskIndexAndReset locks the SF-01 contract: the
// builtin inspection skills are real, embedded directory packages; seeding
// materializes them under <dataDir>/skills/<slug>/ while MongoDB keeps only a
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
		if spec.Slug == "inspect-host" {
			vmHost = spec
		}
	}
	if vmHost == nil {
		t.Fatal("inspect-host spec missing")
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

	// 2. Seeding materializes the package and keeps MongoDB a lightweight index.
	vmDir := filepath.Join(f.store.skillStorageRoot(), "inspect-host")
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
	var skillDoc mongoSkillsAggregateDoc
	if err := f.store.Collection("skills").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: "inspect-host"},
	}).Decode(&skillDoc); err != nil {
		t.Fatalf("query builtin index doc: %v", err)
	}
	if skillDoc.Skill.SkillMD != "" || len(skillDoc.Skill.Files) != 0 {
		t.Fatalf("expected lightweight MongoDB index, got skill_md=%q files=%d", skillDoc.Skill.SkillMD, len(skillDoc.Skill.Files))
	}
	if skillDoc.Skill.FileCount != len(builtinFiles) {
		t.Fatalf("unexpected storage index file_count=%d, want %d", skillDoc.Skill.FileCount, len(builtinFiles))
	}

	// 3. Editing SKILL.md on disk is reflected on the detail read.
	const marker = "SF-01-DISK-EDIT-MARKER"
	if err := os.WriteFile(mdPath, []byte(builtinMD+marker), 0600); err != nil {
		t.Fatalf("edit disk SKILL.md: %v", err)
	}
	beforeUpdatedAt := skillDoc.Skill.UpdatedAtMs
	rec, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, "inspect-host")
	if err != nil {
		t.Fatalf("GetPlatformSkill after disk edit: %v", err)
	}
	var afterDoc mongoSkillsAggregateDoc
	if err := f.store.Collection("skills").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: "inspect-host"},
	}).Decode(&afterDoc); err != nil {
		t.Fatalf("read persisted Skill timestamp after detail read: %v", err)
	}
	if beforeUpdatedAt != afterDoc.Skill.UpdatedAtMs {
		t.Fatalf("detail read unexpectedly rewrote the platform_skills index")
	}
	if !strings.Contains(rec.SkillMD, marker) {
		t.Fatalf("expected disk edit reflected in skill read, got %q", rec.SkillMD)
	}
	detailRaw := f.http(t, f.admin, "GET", "/v1/skills/inspect-host", "", 200)
	if !strings.Contains(string(detailRaw), marker) {
		t.Fatalf("expected disk edit reflected in HTTP detail, got %s", string(detailRaw))
	}

	// 4. reset_system restores the full builtin package, including scripts.
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"upsert","slug":"inspect-host","skill_md":"# 管理员定制正文"}`, 200)
	if entryPath != "" {
		if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
			t.Fatalf("expected upsert to replace the package without scripts, err=%v", err)
		}
	}
	f.http(t, f.admin, "POST", "/v1/skills", `{"action":"reset_system","slug":"inspect-host"}`, 200)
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
	slug := "inspect-host"
	skillDir := filepath.Join(f.store.skillStorageRoot(), slug)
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

	updatedMD := strings.Replace(string(originalMD), "name: 主机资源与安全基线巡检 Skill", "name: 磁盘重载后的主机巡检", 1)
	updatedMD = strings.Replace(updatedMD, "description: 统一只读采集 Agent 本机或受管 SSH 主机的 CPU、内存、去重磁盘容量、物理块设备 I/O、网卡吞吐、NVIDIA GPU、时钟与 NTP 同步、进程与内核安全基线", "description: 磁盘重载后的主机巡检元数据", 1)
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
	var persistedDoc mongoSkillsAggregateDoc
	if err := f.store.Collection("skills").FindOne(context.Background(), bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: slug},
	}).Decode(&persistedDoc); err != nil {
		t.Fatalf("read persisted metadata index: %v", err)
	}
	if persistedDoc.Skill.Name == rec.Name || persistedDoc.Skill.Description == rec.Description || persistedDoc.Skill.Category == rec.Category {
		t.Fatalf("detail read unexpectedly rewrote metadata index: name=%q description=%q category=%q record=%+v",
			persistedDoc.Skill.Name, persistedDoc.Skill.Description, persistedDoc.Skill.Category, rec)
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
	if found {
		t.Fatalf("category filter used disk-only metadata that was not persisted")
	}
	persisted, err := f.store.ListPlatformSkills(context.Background(), TokenAuth{UserID: "system"}, "system", "inspection", false)
	if err != nil || len(persisted) == 0 {
		t.Fatalf("persisted category index was not used: err=%v skills=%v", err, persisted)
	}
}

func TestBuiltinSkillLegacyPackageReceivesManifestMigration(t *testing.T) {
	f := monitorEngineFixture(t)
	slug := "inspect-host"
	skillDir := filepath.Join(f.store.skillStorageRoot(), slug)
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

func TestBuiltinSkillUnmodifiedPreUpgradePackageAutoRefreshesOnBoot(t *testing.T) {
	f := monitorEngineFixture(t)
	ctx := context.Background()
	const slug = "inspect-host"
	skillRoot := f.store.skillStorageRoot()
	skillDir := filepath.Join(skillRoot, slug)
	entryPath := filepath.Join(skillDir, "scripts", "inspect.sh")

	embeddedScript, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("read embedded inspect.sh: %v", err)
	}
	collectScript, err := os.ReadFile(filepath.Join(skillDir, "scripts", "collect.py"))
	if err != nil {
		t.Fatalf("read embedded collect.py: %v", err)
	}
	if !strings.Contains(string(collectScript), `"series":`) {
		t.Fatal("expected current inspect-host collect.py to emit series[]")
	}

	// Simulate an unmodified pre-v0.3.126 Gateway volume: no .builtin-sha256 marker,
	// older inspect.sh on disk, and matching platform_skills.sha256 with created_at_ms == updated_at_ms.
	clearBuiltinSkillMarker(skillRoot, slug)
	staleScript := "#!/usr/bin/env sh\necho 'pre-v0.3.126 legacy script without series'\n"
	if err := os.WriteFile(entryPath, []byte(staleScript), 0700); err != nil {
		t.Fatalf("write stale inspect.sh: %v", err)
	}
	diskMD, diskFiles, ok := readSkillFilesFromRoot(skillRoot, slug)
	if !ok {
		t.Fatal("readSkillFilesFromRoot failed")
	}
	staleSHA := computeSkillSHA256(diskMD, diskFiles)
	var pinnedDoc mongoSkillsAggregateDoc
	if err := f.store.Collection("skills").FindOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: slug},
	}).Decode(&pinnedDoc); err != nil {
		t.Fatalf("read pre-upgrade platform_skill doc: %v", err)
	}
	if _, err := f.store.Collection("skills").UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "platform_skill"},
		{Key: "skill.slug", Value: slug},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "skill.sha256", Value: staleSHA},
		{Key: "skill.updated_at_ms", Value: pinnedDoc.Skill.CreatedAtMs},
		{Key: "skill.owner_id", Value: "system"},
		{Key: "skill.skill_md", Value: ""},
	}}}); err != nil {
		t.Fatalf("pin pre-upgrade platform_skill doc: %v", err)
	}

	if err := f.store.SeedBuiltinSystemSkills(ctx); err != nil {
		t.Fatalf("SeedBuiltinSystemSkills failed: %v", err)
	}
	refreshedScript, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("read refreshed inspect.sh: %v", err)
	}
	if string(refreshedScript) != string(embeddedScript) {
		t.Fatal("unmodified pre-upgrade inspect.sh was not refreshed to embedded builtin")
	}

	// Now verify an admin customization via UpsertPlatformSkill clears the builtin marker
	// and survives subsequent SeedBuiltinSystemSkills restarts untouched.
	customMD := diskMD + "\n<!-- ADMIN_CUSTOMIZED_POLICY -->\n"
	rec, err := f.store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("GetPlatformSkill: %v", err)
	}
	rec.SkillMD = customMD
	if _, err := f.store.UpsertPlatformSkill(ctx, rec); err != nil {
		t.Fatalf("UpsertPlatformSkill admin customization: %v", err)
	}
	if err := f.store.SeedBuiltinSystemSkills(ctx); err != nil {
		t.Fatalf("SeedBuiltinSystemSkills after admin edit: %v", err)
	}
	afterRestart, err := f.store.GetPlatformSkill(ctx, TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("GetPlatformSkill after restart: %v", err)
	}
	if !strings.Contains(afterRestart.SkillMD, "ADMIN_CUSTOMIZED_POLICY") {
		t.Fatal("SeedBuiltinSystemSkills overwrote admin-customized builtin skill")
	}
}

func TestHistoricalSystemSkillWithoutManifestRemainsReadable(t *testing.T) {
	f := monitorEngineFixture(t)
	const slug = "legacy-historical-system-skill"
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

	item, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("read historical system Skill: %v", err)
	}
	if item.Name != "历史挖矿安全巡检" || item.Description != "兼容旧版持久化系统 Skill" || item.Category != "security" {
		t.Fatalf("historical system Skill metadata changed unexpectedly: %+v", item)
	}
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
	item, err := f.store.GetPlatformSkill(context.Background(), TokenAuth{UserID: "system"}, slug)
	if err != nil {
		t.Fatalf("read historical Skill with retired manifest: %v", err)
	}
	if item.UIManifestError == "" || item.HasUIPlugin {
		t.Fatalf("retired manifest was not recorded as an explicit compatibility error: %+v", item)
	}
}

func TestPlatformSkillDocAcceptsMissingOptionalFields(t *testing.T) {
	got := platformSkillFromMongo(mongoPlatformSkillRecord{
		Slug:        "legacy-null-manifest",
		Name:        "空声明历史 Skill",
		Description: "兼容缺少可选声明字段的历史文档",
		Scope:       "system",
		Category:    "inspection",
		Enabled:     true,
		SkillMD:     "---\nname: 空声明历史 Skill\ndescription: 兼容缺少可选声明字段的历史文档\n---\n",
	}, "system", true, false)
	if got.Slug != "legacy-null-manifest" || got.UIManifestJSON != "" || got.UIManifestError != "" || got.HasUIPlugin {
		t.Fatalf("unexpected legacy platform Skill doc conversion: %+v", got)
	}
}

// TestBuiltinSkillMetadataIsPackageDriven locks the package metadata boundary.
// The Gateway may validate and report package metadata, while execution always
// uses the target Agent's doagent path.
func TestBuiltinSkillMetadataIsPackageDriven(t *testing.T) {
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

	if len(builtinSystemSkills) == 0 {
		t.Fatal("expected at least one builtin capability")
	}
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
		if rec.Entrypoint != metadata.Entrypoint {
			t.Fatalf("%s entrypoint = %q, want package metadata %q", spec.Slug, rec.Entrypoint, metadata.Entrypoint)
		}
		if rec.ExecMode != skillExecModeAuto && rec.ExecMode != skillExecModeScript && rec.ExecMode != skillExecModeAgent {
			t.Fatalf("%s has invalid execution metadata %q", spec.Slug, rec.ExecMode)
		}
	}
}

func TestBuiltinSkillRegistryMatchesEmbeddedPackages(t *testing.T) {
	entries, err := fs.ReadDir(builtinSkillPackagesFS, builtinSkillPackagesRoot)
	if err != nil {
		t.Fatalf("read embedded builtin Skill packages: %v", err)
	}
	discovered := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), "_") {
			discovered[entry.Name()] = true
		}
	}
	indexed := make(map[string]bool, len(builtinSystemSkills))
	for _, spec := range builtinSystemSkills {
		if indexed[spec.Slug] {
			t.Fatalf("builtin Skill %q is indexed more than once", spec.Slug)
		}
		indexed[spec.Slug] = true
		if !discovered[spec.Slug] {
			t.Fatalf("builtin Skill %q is indexed but has no embedded package", spec.Slug)
		}
		if _, _, err := loadBuiltinSkillPackage(spec); err != nil {
			t.Fatalf("indexed builtin Skill %q cannot be loaded: %v", spec.Slug, err)
		}
	}
	for slug := range discovered {
		if !indexed[slug] {
			t.Fatalf("embedded builtin Skill %q is not discoverable from the registry", slug)
		}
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
