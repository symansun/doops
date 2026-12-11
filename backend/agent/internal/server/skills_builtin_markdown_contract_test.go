package server

import (
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// requiredSkillMarkdownHeadings is the fixed section list of
// backend/docs/design/SKILL_FIRST_INSPECTION_SPEC.md §6.2. Order is not
// asserted; presence is, so an AI editing a SKILL.md cannot silently drop the
// output contract or the failure behaviour.
var requiredSkillMarkdownHeadings = []string{
	"## 目的与边界",
	"## 执行方式与输入",
	"## 检查项",
	"## 指标",
	"## 输出契约",
	"## 失败与降级",
	"## 页面呈现",
}

// staticCheckIDPatterns matches the three ways builtin scripts spell a check id:
// a JSON literal ("id": "x.y"), a shell printf with escaped quotes, and the
// add_check("x.y", ...) helper. Dynamic ids (f-strings) contain "{" and are
// documented by their prefix instead.
var staticCheckIDPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\\?"id\\?"\s*:\s*\\?"([a-z0-9_]+\.[a-z0-9_.]+)\\?"`),
	regexp.MustCompile(`add_check\(\s*"([a-z0-9_]+\.[a-z0-9_.]+)"`),
}

func builtinSkillStaticCheckIDs(script string) []string {
	seen := map[string]bool{}
	for _, re := range staticCheckIDPatterns {
		for _, m := range re.FindAllStringSubmatch(script, -1) {
			seen[m[1]] = true
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// TestBuiltinSkillMarkdownDocumentsContract keeps every builtin SKILL.md in
// step with its script and plugin.yaml. The SKILL.md is what an AI reads to
// understand, analyse or modify a skill; a check id or metric key that exists
// only in code makes the next AI edit rename it and silently breaks trend
// lines and cross-run diffs.
func TestBuiltinSkillMarkdownDocumentsContract(t *testing.T) {
	entries, err := fs.ReadDir(builtinSkillPackagesFS, "skills_builtin")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		slug := entry.Name()
		rawMD, err := fs.ReadFile(builtinSkillPackagesFS, path.Join("skills_builtin", slug, "SKILL.md"))
		if err != nil {
			t.Errorf("%s: SKILL.md missing: %v", slug, err)
			continue
		}
		md := string(rawMD)
		checked++
		for _, heading := range requiredSkillMarkdownHeadings {
			if !strings.Contains(md, heading) {
				t.Errorf("%s: SKILL.md lacks required section %q (SKILL_FIRST_INSPECTION_SPEC §6.2)", slug, heading)
			}
		}
		for _, id := range builtinSkillStaticCheckIDs(builtinSkillScriptText(t, slug)) {
			if !strings.Contains(md, id) {
				t.Errorf("%s: SKILL.md does not document check id %q emitted by scripts/", slug, id)
			}
		}
		rawYAML, err := fs.ReadFile(builtinSkillPackagesFS, path.Join("skills_builtin", slug, "plugin.yaml"))
		if err != nil {
			continue
		}
		declared := builtinPluginDeclaredMetricKeys(t, rawYAML)
		for kind, keys := range declared {
			for _, key := range keys {
				if !strings.Contains(md, key) {
					t.Errorf("%s: SKILL.md does not document metric key %q declared by plugin.yaml %s", slug, key, kind)
				}
			}
		}
	}
	if checked < 14 {
		t.Fatalf("only %d builtin SKILL.md files were checked; the contract test is not exercising the packages", checked)
	}
}
