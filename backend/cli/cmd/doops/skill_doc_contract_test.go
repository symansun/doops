package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	fencedCodeBlockRe = regexp.MustCompile("(?s)```([A-Za-z0-9_-]*)\\n(.*?)```")
	inlineCodeSpanRe  = regexp.MustCompile("`([^`]+)`")
	guideTopicsSpanRe = regexp.MustCompile(`^doops\s+guide\s+<([^>]+)>$`)
	guideSingleRe     = regexp.MustCompile(`^doops\s+guide\s+([a-z][a-z0-9-]*)\b`)
	sqlModeValuesRe   = regexp.MustCompile(`--mode\s+([a-z0-9_|\\]+)`)
	validWordRe       = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

func extractFencedShellDoopsLines(markdown string) []string {
	matches := fencedCodeBlockRe.FindAllStringSubmatch(markdown, -1)
	var out []string
	for _, m := range matches {
		lang := strings.ToLower(strings.TrimSpace(m[1]))
		if lang != "" && lang != "bash" && lang != "sh" && lang != "shell" && lang != "zsh" {
			continue
		}
		lines := strings.Split(m[2], "\n")
		for i := 0; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if !docShellLine.MatchString(line) {
				continue
			}
			joined := line
			for strings.HasSuffix(joined, `\`) && i+1 < len(lines) {
				i++
				joined = strings.TrimSuffix(joined, `\`) + " " + strings.TrimSpace(lines[i])
			}
			if idx := strings.Index(joined, " #"); idx >= 0 {
				joined = strings.TrimSpace(joined[:idx])
			}
			out = append(out, joined)
		}
	}
	return out
}

func parseSkillDocInvocations(raw string) []docInvocation {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "doops")
	if !ok {
		return nil
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return nil
	}
	rest = docQuoted.ReplaceAllString(rest, "")
	for _, stop := range []string{" -- ", " | ", " && ", " ; ", "; ", " 2>", " >"} {
		if i := strings.Index(rest, stop); i >= 0 {
			rest = rest[:i]
		}
	}
	rest = strings.TrimSuffix(rest, " --")

	words := strings.Fields(rest)
	var wordChoices [][]string
	for i := 0; i < len(words); i++ {
		w := strings.Trim(words[i], "[]()`,.")
		if w == "-session" || w == "--session" {
			i++
			continue
		}
		if docGlobalFlags[w] {
			continue
		}
		if strings.HasPrefix(w, "-") || strings.HasPrefix(w, "<") {
			break
		}
		alts := strings.Split(strings.ReplaceAll(w, `\|`, "|"), "|")
		validAlts := make([]string, 0, len(alts))
		for _, a := range alts {
			a = strings.Trim(strings.TrimSpace(a), "[]()<>`,.")
			if validWordRe.MatchString(a) {
				validAlts = append(validAlts, a)
			}
		}
		if len(validAlts) == 0 {
			break
		}
		wordChoices = append(wordChoices, validAlts)
	}
	if len(wordChoices) == 0 {
		return nil
	}

	// Expand Cartesian product of subcommand alternatives (capped for safety).
	paths := [][]string{{}}
	for _, choices := range wordChoices {
		next := make([][]string, 0, len(paths)*len(choices))
		for _, prefix := range paths {
			for _, choice := range choices {
				cand := append(append([]string(nil), prefix...), choice)
				next = append(next, cand)
			}
		}
		paths = next
		if len(paths) > 32 {
			paths = paths[:32]
			break
		}
	}

	var flags []string
	for _, token := range docFlagToken.FindAllStringSubmatch(rest, -1) {
		flagName := strings.TrimLeft(token[1], "-")
		if docGlobalFlags["-"+flagName] {
			continue
		}
		flags = append(flags, token[1])
	}

	seen := map[string]bool{}
	var results []docInvocation
	for _, p := range paths {
		depth := skillDocSubcommandDepth(p)
		if len(p) > depth+1 {
			p = p[:depth+1]
		}
		key := strings.Join(p, " ")
		if seen[key] {
			continue
		}
		seen[key] = true
		results = append(results, docInvocation{path: p, flags: flags})
	}
	return results
}

func repoRootFromDoopsCLI(t *testing.T) string {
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

func extractInlineDoopsSpans(markdown string) []string {
	withoutFences := fencedCodeBlockRe.ReplaceAllString(markdown, "")
	matches := inlineCodeSpanRe.FindAllStringSubmatch(withoutFences, -1)
	var spans []string
	for _, m := range matches {
		s := m[1]
		if s == "doops" || strings.HasPrefix(s, "doops ") {
			spans = append(spans, s)
		}
	}
	return spans
}

func parseSkillDocInvocation(raw string) (docInvocation, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "doops")
	if !ok {
		return docInvocation{}, false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return docInvocation{}, false
	}
	rest = docQuoted.ReplaceAllString(rest, "")
	for _, stop := range []string{" -- ", " | ", " && ", " ; ", "; ", " 2>", " >"} {
		if i := strings.Index(rest, stop); i >= 0 {
			rest = rest[:i]
		}
	}
	rest = strings.TrimSuffix(rest, " --")

	words := strings.Fields(rest)
	var inv docInvocation
	var commandWords []string
	for i := 0; i < len(words); i++ {
		w := strings.Trim(words[i], "[]()`,.")
		if w == "-session" || w == "--session" {
			i++
			continue
		}
		if docGlobalFlags[w] {
			continue
		}
		if strings.HasPrefix(w, "-") || strings.HasPrefix(w, "<") {
			break
		}
		w = strings.Split(strings.ReplaceAll(w, `\|`, "|"), "|")[0]
		if !validWordRe.MatchString(w) {
			break
		}
		commandWords = append(commandWords, w)
	}
	if len(commandWords) == 0 {
		return docInvocation{}, false
	}

	depth := skillDocSubcommandDepth(commandWords)
	if len(commandWords) > depth+1 {
		commandWords = commandWords[:depth+1]
	}
	inv.path = commandWords

	for _, token := range docFlagToken.FindAllStringSubmatch(rest, -1) {
		flagName := strings.TrimLeft(token[1], "-")
		if docGlobalFlags["-"+flagName] {
			continue
		}
		inv.flags = append(inv.flags, token[1])
	}
	return inv, true
}

func skillDocSubcommandDepth(words []string) int {
	if len(words) == 0 {
		return 0
	}
	switch words[0] {
	case "admin", "asset":
		return 2
	case "monitor":
		if len(words) >= 2 && words[1] == "overview" {
			return 1
		}
		if len(words) >= 2 {
			return 2
		}
		return 0
	case "upgrade":
		if len(words) >= 2 {
			switch words[1] {
			case "release", "policy", "rollout":
				return 2
			case "status", "discover":
				return 1
			}
		}
		return 0
	case "credential", "image", "registry", "skill", "task", "audit":
		return 1
	case "tunnel":
		if len(words) >= 2 && (words[1] == "routes" || words[1] == "route") {
			return 2
		}
		if len(words) >= 2 {
			return 1
		}
		return 0
	case "machines":
		if len(words) >= 2 {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func runCompiledCLIHelp(t *testing.T, binary, home string, path []string) (string, error) {
	t.Helper()
	var args []string
	switch {
	case len(path) == 1 && path[0] == "version":
		args = []string{"version"}
	case len(path) == 1 && path[0] == "machines":
		args = []string{"machines", "help"}
	case len(path) == 2 && path[0] == "machines":
		args = []string{"machines", path[1], "-h"}
	case len(path) == 2 && path[0] == "task":
		// `doops task -h` exits 0 and enumerates every real subcommand and flag.
		args = []string{"task", "-h"}
	default:
		args = append(append([]string(nil), path...), "-h")
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), "HOME="+home, "DOOPS_CONFIG="+filepath.Join(home, "config.json"))
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err == nil && len(path) == 2 && path[0] == "task" && !strings.Contains(text, "doops task "+path[1]+" ") {
		t.Errorf("`doops task -h` does not advertise subcommand %q:\n%s", path[1], text)
	}
	return text, err
}

func TestSkillDocCommandsAndGuidesMatchCompiledCLI(t *testing.T) {
	root := repoRootFromDoopsCLI(t)
	skillPath := filepath.Join(root, "skills", "doops", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("stat SKILL.md: %v", err)
	}

	binary := buildDoopsCLIBinary(t)
	home := t.TempDir()
	helpCache := map[string]string{}
	getHelp := func(path []string) string {
		key := strings.Join(path, " ")
		if cached, ok := helpCache[key]; ok {
			return cached
		}
		text, err := runCompiledCLIHelp(t, binary, home, path)
		if err != nil {
			t.Errorf("compiled CLI help failed for `doops %s`: %v\noutput:\n%s", key, err, text)
		}
		helpCache[key] = text
		return text
	}

	docFiles := []string{skillPath}
	refsDir := filepath.Join(root, "skills", "doops", "references")
	if entries, err := os.ReadDir(refsDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
				docFiles = append(docFiles, filepath.Join(refsDir, entry.Name()))
			}
		}
	}

	seenPaths := map[string]bool{}
	var guideTopicsFromSkill []string

	checkInvocations := func(docLabel, span string) {
		invs := parseSkillDocInvocations(span)
		if len(invs) == 0 {
			t.Errorf("%s: failed to parse doops command template: %q", docLabel, span)
			return
		}
		for _, inv := range invs {
			pathKey := strings.Join(inv.path, " ")
			seenPaths[pathKey] = true

			text := getHelp(inv.path)
			lower := strings.ToLower(text)
			if strings.Contains(lower, "unknown command") || strings.Contains(lower, "unknown "+inv.path[0]+" subcommand") {
				t.Errorf("%s references unknown CLI command `doops %s` (from %q):\n%s", docLabel, pathKey, span, text)
				continue
			}
			for _, fl := range inv.flags {
				name := strings.TrimLeft(fl, "-")
				flagRe := regexp.MustCompile(`(?m)(^\s+-` + regexp.QuoteMeta(name) + `\b|--` + regexp.QuoteMeta(name) + `\b|[\s\[|]-` + regexp.QuoteMeta(name) + `\b)`)
				if !flagRe.MatchString(text) {
					t.Errorf("%s span %q uses flag %s not advertised by `doops %s -h`", docLabel, span, fl, pathKey)
				}
			}

			if inv.path[0] == "sql" {
				verifySQLModesInTemplate(t, span)
			}
		}
	}

	for _, docFile := range docFiles {
		docBytes, err := os.ReadFile(docFile)
		if err != nil {
			t.Fatalf("read %s: %v", docFile, err)
		}
		docContent := string(docBytes)
		relLabel, _ := filepath.Rel(root, docFile)

		spans := extractInlineDoopsSpans(docContent)
		if docFile == skillPath && len(spans) < 25 {
			t.Fatalf("expected >= 25 inline doops command spans in SKILL.md, got %d", len(spans))
		}

		for _, span := range spans {
			if strings.Contains(span, "\n") {
				t.Errorf("%s contains broken multiline doops backtick span: %q", relLabel, span)
				continue
			}
			if strings.Contains(span, " #") || strings.HasPrefix(span, "#") {
				t.Errorf("%s contains shell comment/prose inside doops backtick span: %q", relLabel, span)
				continue
			}

			if m := guideTopicsSpanRe.FindStringSubmatch(span); m != nil {
				for _, topic := range strings.Split(m[1], "|") {
					topic = strings.TrimSpace(topic)
					if topic == "" {
						continue
					}
					if docFile == skillPath {
						guideTopicsFromSkill = append(guideTopicsFromSkill, topic)
					}
					cmd := exec.Command(binary, "guide", topic)
					cmd.Env = append(os.Environ(), "HOME="+home, "DOOPS_CONFIG="+filepath.Join(home, "config.json"))
					out, err := cmd.CombinedOutput()
					if err != nil || strings.TrimSpace(string(out)) == "" {
						t.Errorf("%s lists phantom or broken guide topic %q: err=%v out=%q", relLabel, topic, err, string(out))
					}
				}
				continue
			}

			checkInvocations(relLabel, span)
		}

		for _, fencedLine := range extractFencedShellDoopsLines(docContent) {
			checkInvocations(relLabel+" (fenced)", fencedLine)
		}
	}

	// Ensure every guide scenario step and note command matches the compiled CLI.
	for scenarioName, scenario := range guideScenarios {
		for _, step := range scenario.steps {
			if idx := strings.Index(step, " #"); idx >= 0 {
				step = strings.TrimSpace(step[:idx])
			}
			if idx := strings.Index(step, "doops "); idx >= 0 {
				checkInvocations("guide:"+scenarioName, step[idx:])
			}
		}
	}

	// Ensure guide topics documented in SKILL.md match guideScenarios 1:1.
	if len(guideTopicsFromSkill) == 0 {
		t.Fatalf("SKILL.md missing `doops guide <...>` topic list")
	}
	sort.Strings(guideTopicsFromSkill)
	wantTopics := make([]string, 0, len(guideScenarios))
	for name := range guideScenarios {
		wantTopics = append(wantTopics, name)
	}
	sort.Strings(wantTopics)
	if strings.Join(guideTopicsFromSkill, ",") != strings.Join(wantTopics, ",") {
		t.Errorf("SKILL.md guide topics = %v, want %v", guideTopicsFromSkill, wantTopics)
	}

	// Ensure key commands added to the command table remain present.
	for _, required := range []string{"search", "sql", "skill run"} {
		if !seenPaths[required] {
			t.Errorf("SKILL.md missing required command template `doops %s`", required)
		}
	}
}

func verifySQLModesInTemplate(t *testing.T, raw string) {
	t.Helper()
	m := sqlModeValuesRe.FindStringSubmatch(raw)
	if m == nil {
		return
	}
	modes := strings.Split(strings.ReplaceAll(m[1], `\|`, "|"), "|")
	for _, mode := range modes {
		mode = strings.TrimSpace(mode)
		if mode == "" || strings.HasPrefix(mode, "<") {
			continue
		}
		var buf bytes.Buffer
		args := []string{"--target", "demo", "--credential", "db-ro", "--mode", mode}
		if _, _, err := buildDoSqlSkillRunArgs(args, &buf); err != nil {
			t.Errorf("template %q lists unsupported `doops sql --mode %s`: %v", raw, mode, err)
		}
	}
}

func TestUsageGuideSQLAndGuideTemplatesMatchCLI(t *testing.T) {
	root := repoRootFromDoopsCLI(t)
	guidePath := filepath.Join(root, "backend", "docs", "DOOPS_USAGE_GUIDE.md")
	rawBytes, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatalf("read DOOPS_USAGE_GUIDE.md: %v", err)
	}
	content := string(rawBytes)

	binary := buildDoopsCLIBinary(t)
	home := t.TempDir()
	sqlHelp, err := runCompiledCLIHelp(t, binary, home, []string{"sql"})
	if err != nil {
		t.Fatalf("`doops sql -h` failed: %v\n%s", err, sqlHelp)
	}

	// Collect both inline `doops ...` spans and shell-block `doops ...` commands.
	var candidates []string
	candidates = append(candidates, extractInlineDoopsSpans(content)...)
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !docShellLine.MatchString(line) {
			continue
		}
		joined := line
		for strings.HasSuffix(joined, `\`) && i+1 < len(lines) {
			i++
			joined = strings.TrimSuffix(joined, `\`) + " " + strings.TrimSpace(lines[i])
		}
		candidates = append(candidates, joined)
	}

	checkedSQL := 0
	for _, raw := range candidates {
		if m := guideSingleRe.FindStringSubmatch(raw); m != nil {
			topic := m[1]
			cmd := exec.Command(binary, "guide", topic)
			cmd.Env = append(os.Environ(), "HOME="+home, "DOOPS_CONFIG="+filepath.Join(home, "config.json"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("DOOPS_USAGE_GUIDE.md references invalid `doops guide %s`: %v (%q)", topic, err, string(out))
			}
		}

		inv, ok := parseSkillDocInvocation(raw)
		if !ok || len(inv.path) == 0 || inv.path[0] != "sql" {
			continue
		}
		checkedSQL++
		for _, fl := range inv.flags {
			name := strings.TrimLeft(fl, "-")
			flagRe := regexp.MustCompile(`(?m)(^\s+-` + regexp.QuoteMeta(name) + `\b|--` + regexp.QuoteMeta(name) + `\b)`)
			if !flagRe.MatchString(sqlHelp) {
				t.Errorf("DOOPS_USAGE_GUIDE.md uses retired/unknown `doops sql` flag %s in: %q", fl, raw)
			}
		}
		verifySQLModesInTemplate(t, raw)
	}
	if checkedSQL < 6 {
		t.Fatalf("expected >= 6 `doops sql` templates in DOOPS_USAGE_GUIDE.md, checked %d", checkedSQL)
	}
}

func TestOrphanedRunWorkflowRemovedAndSystemPromptHasNoPhantomKBCommand(t *testing.T) {
	root := repoRootFromDoopsCLI(t)
	if _, err := os.Stat(filepath.Join(root, "skills", "system", "run-workflow")); !os.IsNotExist(err) {
		t.Fatalf("orphaned foreign skill skills/system/run-workflow must not exist (stat err=%v)", err)
	}
	promptBytes, err := os.ReadFile(filepath.Join(root, "skills", "agent", "system_prompt.md"))
	if err != nil {
		t.Fatalf("read system_prompt.md: %v", err)
	}
	if strings.Contains(string(promptBytes), "doops kb") {
		t.Fatalf("system_prompt.md must not reference nonexistent `doops kb` command")
	}
}
