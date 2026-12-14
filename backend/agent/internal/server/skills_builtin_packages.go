package server

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// Builtin (system) inspection capabilities are shipped as real, editable Skill
// directory packages under skills_builtin/<slug>/. The package is the single
// source of truth: SKILL.md and scripts/ live on disk, while Go keeps only the
// metadata index below. Nothing in this file inlines SKILL.md bodies or script
// content, so editing a package file is enough to change the next execution.
//
// The directory layout and frontmatter contract follow
// backend/docs/design/SKILL_FIRST_INSPECTION_SPEC.md section 2.
//
//go:embed all:skills_builtin
var builtinSkillPackagesFS embed.FS

const builtinSkillPackagesRoot = "skills_builtin"

// defaultSystemSkillSpec is the immutable index of one builtin Skill package.
// The package files own its name, description, category, entrypoint, and
// execution declarations. Keeping only the slug here prevents a second
// runtime registry from drifting away from the embedded package.
type defaultSystemSkillSpec struct {
	Slug string
}

// builtinSystemSkills is derived from the embedded package directories. The
// package tree is the authoritative Skill registry, so adding or removing a
// package cannot silently leave a stale slug-only index behind.
var builtinSystemSkills = discoverBuiltinSkillSpecs()

// retiredBuiltinSystemSkills lists formerly embedded builtin Skills that have
// been merged into the 5 core builtin Skills, moved to optional external
// plugins (plugins/harbor), or retired. On startup, SeedBuiltinSystemSkills
// removes only rows still owned by the builtin seeder (scope="system",
// owner_id="system") so an admin-installed external plugin (such as
// plugins/harbor with owner_id="usr_...") is never deleted.
var retiredBuiltinSystemSkills = []string{
	"asset-inventory",
	"attack-surface-scan",
	"gpu-governance",
	"image-registry-discovery",
	"inspect-backup-health",
	"inspect-container-runtime",
	"inspect-database",
	"inspect-package-vuln",
	"inspect-proxy-evasion",
}

func discoverBuiltinSkillSpecs() []defaultSystemSkillSpec {
	entries, err := fs.ReadDir(builtinSkillPackagesFS, builtinSkillPackagesRoot)
	if err != nil {
		panic(fmt.Sprintf("discover builtin skills: %v", err))
	}
	specs := make([]defaultSystemSkillSpec, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		specs = append(specs, defaultSystemSkillSpec{Slug: entry.Name()})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Slug < specs[j].Slug })
	if len(specs) == 0 {
		panic("discover builtin skills: no package directories found")
	}
	return specs
}

type builtinSkillPackageMetadata struct {
	Name        string
	Description string
	Category    string
	Entrypoint  string
}

func parseBuiltinSkillPackageMetadata(slug, skillMD string, files []platformSkillFile) (builtinSkillPackageMetadata, error) {
	name, description := parseSkillFrontmatter(skillMD)
	if strings.TrimSpace(name) == "" || strings.TrimSpace(description) == "" {
		return builtinSkillPackageMetadata{}, fmt.Errorf("builtin_skill_invalid_frontmatter: %s", slug)
	}
	manifest, _, err := parseSkillUIManifestFromFiles(slug, files)
	if err != nil {
		return builtinSkillPackageMetadata{}, fmt.Errorf("builtin_skill_invalid_manifest: %s: %w", slug, err)
	}
	if manifest == nil {
		return builtinSkillPackageMetadata{}, fmt.Errorf("builtin_skill_manifest_missing: %s", slug)
	}
	category, err := platformSkillCategoryFromPluginCategory(manifest.Plugin.Category)
	if err != nil {
		return builtinSkillPackageMetadata{}, fmt.Errorf("builtin_skill_invalid_category: %s: %w", slug, err)
	}
	return builtinSkillPackageMetadata{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		Category:    category,
		Entrypoint:  resolveSkillEntrypoint(skillMD, files),
	}, nil
}

// platformSkillCategoryFromPluginCategory is the explicit projection from the
// plugin manifest taxonomy to the legacy Skill list filter. The manifest is the
// source of truth; this mapping is only an API representation boundary.
func platformSkillCategoryFromPluginCategory(category string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "security":
		return "security", nil
	case "ops":
		return "ops", nil
	case "observability", "infrastructure", "delivery", "data":
		return "inspection", nil
	default:
		return "", fmt.Errorf("unsupported plugin category %q", category)
	}
}

func isBuiltinSystemSkill(slug string) bool {
	for i := range builtinSystemSkills {
		if builtinSystemSkills[i].Slug == slug {
			return true
		}
	}
	return false
}

// loadBuiltinSkillPackage reads one embedded Skill package: SKILL.md plus every
// attachment (sorted by relative path), and resolves the entrypoint. It fails
// closed when the package or its declared entrypoint is missing so a broken
// embed is caught at startup instead of silently degrading to a prompt run.
func loadBuiltinSkillPackage(spec defaultSystemSkillSpec) (string, []platformSkillFile, error) {
	dir := path.Join(builtinSkillPackagesRoot, spec.Slug)
	mdBytes, err := fs.ReadFile(builtinSkillPackagesFS, path.Join(dir, "SKILL.md"))
	if err != nil {
		return "", nil, fmt.Errorf("builtin skill %s: SKILL.md missing: %w", spec.Slug, err)
	}
	skillMD := string(mdBytes)

	files := []platformSkillFile{}
	walkErr := fs.WalkDir(builtinSkillPackagesFS, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, dir), "/")
		if strings.EqualFold(rel, "SKILL.md") {
			return nil
		}
		data, readErr := fs.ReadFile(builtinSkillPackagesFS, p)
		if readErr != nil {
			return readErr
		}
		files = append(files, platformSkillFile{Path: rel, Content: string(data)})
		return nil
	})
	if walkErr != nil {
		return "", nil, fmt.Errorf("builtin skill %s: walk package: %w", spec.Slug, walkErr)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	entrypoint := resolveSkillEntrypoint(skillMD, files)
	if entrypoint != "" {
		found := false
		for _, f := range files {
			if f.Path == entrypoint {
				found = true
				break
			}
		}
		if !found {
			return "", nil, fmt.Errorf("builtin skill %s: entrypoint %q not present in package", spec.Slug, entrypoint)
		}
	}
	return skillMD, files, nil
}

// skillFrontmatterValue returns the trimmed value of key from a SKILL.md YAML
// frontmatter block, or "" when absent.
func skillFrontmatterValue(md, key string) string {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, "---") {
		return ""
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return ""
	}
	for _, line := range strings.Split(rest[:idx], "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
