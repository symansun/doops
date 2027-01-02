package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	localSkillForbiddenTokens = []string{
		"/app/skills",
		"/root/.agent/skills",
		"mcp_doops_",
		"mcp_k8s_",
	}
	fencedBlockRegex       = regexp.MustCompile("(?s)```([^\\n`]*)\\n(.*?)```")
	cloudBashDoopsCmdRegex = regexp.MustCompile(`(?m)^\s*doops\s+`)
)

func repoRootFromServerPackage(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "doops", "SKILL.md")); err != nil {
		t.Fatalf("repo root %s missing skills/doops/SKILL.md: %v", root, err)
	}
	return root
}

func findLocalSkillLeaks(content string) []string {
	var hits []string
	for _, token := range localSkillForbiddenTokens {
		if strings.Contains(content, token) {
			hits = append(hits, token)
		}
	}
	return hits
}

func findCloudSkillFencedDoopsCLI(content string) []string {
	var hits []string
	matches := fencedBlockRegex.FindAllStringSubmatch(content, -1)
	for _, m := range matches {
		lang := strings.ToLower(strings.TrimSpace(m[1]))
		if lang != "" && lang != "bash" && lang != "sh" && lang != "shell" && lang != "zsh" {
			continue
		}
		for _, line := range strings.Split(m[2], "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if cloudBashDoopsCmdRegex.MatchString(trimmed) {
				hits = append(hits, trimmed)
			}
		}
	}
	return hits
}

// TestArchitectureSkillLayerIsolation enforces the strict two-layer Skill
// boundary: local Operator Skill files (skills/doops/) must never leak cloud
// container paths or internal MCP tool names, and cloud Agent/Builtin/Plugin
// Skill fenced shell blocks must never invoke the local `doops` CLI binary.
func TestArchitectureSkillLayerIsolation(t *testing.T) {
	// Falsifiability self-checks so the detectors cannot silently pass vacuously.
	if leaks := findLocalSkillLeaks("call mcp_doops_helm under /app/skills/k8s"); len(leaks) != 2 {
		t.Fatalf("findLocalSkillLeaks self-check failed: got %v", leaks)
	}
	if cmds := findCloudSkillFencedDoopsCLI("```bash\n# ok\ndoops sql --target demo\n```"); len(cmds) != 1 {
		t.Fatalf("findCloudSkillFencedDoopsCLI self-check failed: got %v", cmds)
	}

	root := repoRootFromServerPackage(t)

	// 1. Local Operator Skill surface: skills/doops/SKILL.md + skills/doops/references/*.md.
	localFiles := []string{filepath.Join(root, "skills", "doops", "SKILL.md")}
	refMatches, err := filepath.Glob(filepath.Join(root, "skills", "doops", "references", "*.md"))
	if err != nil {
		t.Fatalf("glob local references: %v", err)
	}
	if len(refMatches) == 0 {
		t.Fatal("expected at least one file under skills/doops/references/*.md")
	}
	localFiles = append(localFiles, refMatches...)
	for _, path := range localFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if leaks := findLocalSkillLeaks(string(raw)); len(leaks) > 0 {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s leaks cloud-side internal literal(s): %v", rel, leaks)
		}
	}

	// 2. Cloud Agent, Builtin, and Plugin Skill surfaces.
	scanCloudFiles := func(matches []string) int {
		for _, path := range matches {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if cmds := findCloudSkillFencedDoopsCLI(string(raw)); len(cmds) > 0 {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s contains local `doops` CLI command(s) inside fenced shell block: %v", rel, cmds)
			}
		}
		return len(matches)
	}

	requiredCloudGlobs := []string{
		filepath.Join(root, "skills", "agent", "*", "SKILL.md"),
		filepath.Join(root, "plugins", "*", "SKILL.md"),
	}
	cloudCount := 0
	for _, pattern := range requiredCloudGlobs {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		if len(matches) == 0 {
			t.Fatalf("cloud skill glob %s matched 0 files", pattern)
		}
		cloudCount += scanCloudFiles(matches)
	}

	// Support both main's current server/skills_builtin layout and the future
	// builtinskills/skills_builtin layout without failing on whichever does not exist.
	builtinCandidateGlobs := []string{
		filepath.Join(root, "backend", "agent", "internal", "server", "skills_builtin", "*", "SKILL.md"),
		filepath.Join(root, "backend", "agent", "internal", "builtinskills", "skills_builtin", "*", "SKILL.md"),
	}
	builtinCount := 0
	for _, pattern := range builtinCandidateGlobs {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		builtinCount += scanCloudFiles(matches)
	}
	if builtinCount == 0 {
		t.Fatalf("builtin cloud skill globs %v matched 0 files", builtinCandidateGlobs)
	}
	cloudCount += builtinCount
	if cloudCount < 20 {
		t.Fatalf("unexpectedly few cloud SKILL.md files scanned: %d", cloudCount)
	}
}
