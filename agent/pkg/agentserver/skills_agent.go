package agentserver

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	SkillsInspectTool = "doops_skills_inspect"
	SkillMetaFileName = ".doops-skill-meta.json"
)

type AgentSkillScriptInfo struct {
	Path      string `json:"path"`
	ApplyOnly bool   `json:"apply_only"`
}

type agentSkillMetaFile struct {
	Source string `json:"source"`
}

type AgentLoadedSkillInfo struct {
	Slug         string                 `json:"slug"`
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	Kind         string                 `json:"kind"` // dir | file
	FileCount    int                    `json:"file_count"`
	SizeBytes    int64                  `json:"size_bytes"`
	UpdatedAtMs  int64                  `json:"updated_at_ms"`
	Source       string                 `json:"source,omitempty"` // synced | image
	Scripts      []AgentSkillScriptInfo `json:"scripts,omitempty"`
	ScriptsReady bool                   `json:"scripts_ready,omitempty"`
}

type SkillSyncParams struct {
	SessionID    string              `json:"session_id"`
	Slug         string              `json:"slug"`
	SkillMD      string              `json:"skill_md"`
	Files        []PlatformSkillFile `json:"files,omitempty"`
	ApplyScripts []string            `json:"apply_scripts,omitempty"`
	Remove       bool                `json:"remove,omitempty"`
}

func agentSkillsRoot() string {
	if custom := strings.TrimSpace(os.Getenv("DOOPS_AGENT_SKILLS_ROOT")); custom != "" {
		return custom
	}
	return "/root/.agent/skills"
}

func (gw *Gateway) skillsRootDir() string {
	if gw != nil && strings.TrimSpace(gw.SkillsRoot) != "" {
		return strings.TrimSpace(gw.SkillsRoot)
	}
	return agentSkillsRoot()
}

func (gw *Gateway) HandleToolSkillSync(call ToolInvocation) {
	reqID, writeJSON := call.ReqID, call.WriteJSON
	var params SkillSyncParams
	if err := json.Unmarshal(call.Args, &params); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill sync params"))
		return
	}
	slug := strings.ToLower(strings.TrimSpace(params.Slug))
	if !SkillSlugPattern.MatchString(slug) {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill slug"))
		return
	}

	root := gw.skillsRootDir()
	if err := os.MkdirAll(root, 0755); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skills_root_unavailable: "+err.Error()))
		return
	}
	skillDir := filepath.Join(root, slug)
	relCheck, err := filepath.Rel(root, skillDir)
	if err != nil || relCheck != slug {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill path"))
		return
	}

	if params.Remove {
		if err := os.RemoveAll(skillDir); err != nil {
			writeJSON(buildToolErrorResponse(reqID, "skill_remove_failed: "+err.Error()))
			return
		}
		out, _ := json.Marshal(map[string]any{"slug": slug, "removed": true, "dir": skillDir})
		writeJSON(BuildSuccessResponse(reqID, string(out)))
		return
	}

	if len(strings.TrimSpace(params.SkillMD)) == 0 || len(params.SkillMD) > MaxSkillMarkdownBytes {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill_md length"))
		return
	}
	cleanFiles, filesBytes, err := SanitizeSkillFiles(params.Files)
	if err != nil || len(params.SkillMD)+filesBytes > MaxSkillTotalBytes {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill attachments"))
		return
	}

	tmpDir, err := os.MkdirTemp(root, ".skill-sync-"+slug+"-*")
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skill_stage_failed: "+err.Error()))
		return
	}
	defer os.RemoveAll(tmpDir)

	if err := os.WriteFile(filepath.Join(tmpDir, "SKILL.md"), []byte(params.SkillMD), 0644); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skill_write_failed: "+err.Error()))
		return
	}

	written := 1
	for _, f := range cleanFiles {
		dst := filepath.Join(tmpDir, filepath.FromSlash(f.Path))
		rel, err := filepath.Rel(tmpDir, dst)
		if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			writeJSON(BuildErrorResponse(reqID, -32602, "invalid skill file path"))
			return
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			writeJSON(buildToolErrorResponse(reqID, "skill_mkdir_failed: "+err.Error()))
			return
		}
		mode := os.FileMode(0644)
		if strings.HasPrefix(f.Path, "scripts/") || strings.HasSuffix(f.Path, ".sh") || strings.HasSuffix(f.Path, ".py") {
			mode = 0755
		}
		if err := os.WriteFile(dst, []byte(f.Content), mode); err != nil {
			writeJSON(buildToolErrorResponse(reqID, "skill_file_write_failed: "+err.Error()))
			return
		}
		written++
	}
	if len(params.ApplyScripts) > 0 {
		policyBytes, err := json.Marshal(skillExecPolicyFile{ApplyScripts: params.ApplyScripts})
		if err != nil {
			writeJSON(buildToolErrorResponse(reqID, "skill_policy_marshal_failed: "+err.Error()))
			return
		}
		if err := os.WriteFile(filepath.Join(tmpDir, SkillExecPolicyFileName), append(policyBytes, '\n'), 0644); err != nil {
			writeJSON(buildToolErrorResponse(reqID, "skill_file_write_failed: "+err.Error()))
			return
		}
	}
	if metaBytes, err := json.Marshal(agentSkillMetaFile{Source: "synced"}); err == nil {
		_ = os.WriteFile(filepath.Join(tmpDir, SkillMetaFileName), append(metaBytes, '\n'), 0644)
	}

	if err := os.RemoveAll(skillDir); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skill_replace_failed: "+err.Error()))
		return
	}
	if err := os.Rename(tmpDir, skillDir); err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skill_commit_failed: "+err.Error()))
		return
	}

	out, _ := json.Marshal(map[string]any{
		"slug":          slug,
		"dir":           skillDir,
		"files_written": written,
		"detail":        fmt.Sprintf("synced %d files to %s", written, skillDir),
	})
	writeJSON(BuildSuccessResponse(reqID, string(out)))
}

func ListAgentSkills(root string) ([]AgentLoadedSkillInfo, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []AgentLoadedSkillInfo{}, nil
		}
		return nil, err
	}

	skills := make([]AgentLoadedSkillInfo, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || name == "system_prompt.md" {
			continue
		}
		fullPath := filepath.Join(root, name)
		if ent.IsDir() {
			mdBytes, _ := os.ReadFile(filepath.Join(fullPath, "SKILL.md"))
			fmName, fmDesc := ParseSkillFrontmatter(string(mdBytes))
			if fmName == "" {
				fmName = name
			}
			var totalSize int64
			fileCount := 0
			var latestMod int64
			_ = filepath.WalkDir(fullPath, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() {
					return nil
				}
				if d.Name() == SkillMetaFileName {
					return nil
				}
				fileCount++
				if info, err := d.Info(); err == nil {
					totalSize += info.Size()
					if ms := info.ModTime().UnixMilli(); ms > latestMod {
						latestMod = ms
					}
				}
				return nil
			})
			source := detectAgentSkillSource(fullPath)
			scripts := discoverAgentSkillScripts(root, name)
			skills = append(skills, AgentLoadedSkillInfo{
				Slug:         name,
				Name:         fmName,
				Description:  fmDesc,
				Kind:         "dir",
				FileCount:    fileCount,
				SizeBytes:    totalSize,
				UpdatedAtMs:  latestMod,
				Source:       source,
				Scripts:      scripts,
				ScriptsReady: true,
			})
		} else if strings.HasSuffix(name, ".md") {
			slug := strings.TrimSuffix(name, ".md")
			mdBytes, _ := os.ReadFile(fullPath)
			fmName, fmDesc := ParseSkillFrontmatter(string(mdBytes))
			if fmName == "" {
				fmName = slug
			}
			var sz, mod int64
			if info, err := ent.Info(); err == nil {
				sz = info.Size()
				mod = info.ModTime().UnixMilli()
			}
			skills = append(skills, AgentLoadedSkillInfo{
				Slug:         slug,
				Name:         fmName,
				Description:  fmDesc,
				Kind:         "file",
				FileCount:    1,
				SizeBytes:    sz,
				UpdatedAtMs:  mod,
				Source:       "image",
				ScriptsReady: true,
			})
		}
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Slug < skills[j].Slug })
	return skills, nil
}

// formatDynamicSkillCatalog builds a concise 1-line-per-skill index of skills
// actually installed under skillsRoot (including synced external plugins),
// filtered to omit K8s-only skills on non-Kubernetes targets and internal helpers.
func FormatDynamicSkillCatalog(skillsRoot string, kubernetes bool) string {
	skills, err := ListAgentSkills(skillsRoot)
	if err != nil || len(skills) == 0 {
		return ""
	}
	var lines []string
	for _, sk := range skills {
		slug := strings.TrimSpace(sk.Slug)
		if slug == "" || slug == "distill" {
			continue
		}
		if !kubernetes && (slug == "k8s" || slug == "inspect-k8s-cluster") {
			continue
		}
		desc := strings.Join(strings.Fields(strings.TrimSpace(sk.Description)), " ")
		if len([]rune(desc)) > 96 {
			desc = string([]rune(desc)[:96]) + "…"
		}
		if desc != "" {
			lines = append(lines, fmt.Sprintf("- `%s`：%s", slug, desc))
		} else {
			lines = append(lines, fmt.Sprintf("- `%s`", slug))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "# 当前目标已装载专项能力索引（按需加载）\n" + strings.Join(lines, "\n")
}

func detectAgentSkillSource(skillDir string) string {
	raw, err := os.ReadFile(filepath.Join(skillDir, SkillMetaFileName))
	if err == nil {
		var meta agentSkillMetaFile
		if json.Unmarshal(raw, &meta) == nil && strings.TrimSpace(meta.Source) == "synced" {
			return "synced"
		}
	}
	return "image"
}

func isRunnableSkillScriptFile(name string, mode fs.FileMode) bool {
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return false
	}
	low := strings.ToLower(name)
	if strings.HasPrefix(low, "test_") || strings.Contains(low, "_test.") || strings.Contains(low, ".test.") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".sh", ".py", ".js", ".mjs":
		return true
	case "":
		return mode&0111 != 0
	default:
		return false
	}
}

func discoverAgentSkillScripts(skillsRoot, slug string) []AgentSkillScriptInfo {
	skillDir := filepath.Join(strings.TrimSpace(skillsRoot), strings.TrimSpace(slug))
	scriptsDir := filepath.Join(skillDir, "scripts")
	realScriptsDir, err := filepath.EvalSymlinks(scriptsDir)
	if err != nil {
		return nil
	}
	var out []AgentSkillScriptInfo
	_ = filepath.WalkDir(realScriptsDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		info, statErr := os.Stat(p)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		if !isRunnableSkillScriptFile(d.Name(), info.Mode()) {
			return nil
		}
		relFromScripts, err := filepath.Rel(realScriptsDir, p)
		if err != nil || strings.HasPrefix(relFromScripts, "..") {
			return nil
		}
		rel := "scripts/" + filepath.ToSlash(relFromScripts)
		out = append(out, AgentSkillScriptInfo{
			Path:      rel,
			ApplyOnly: isApplyOnlySkillScript(skillsRoot, slug, rel),
		})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func agentHasSkillInstalled(skillsRoot, slug string) bool {
	slug = strings.TrimSpace(slug)
	if slug == "" || !SkillSlugPattern.MatchString(slug) {
		return false
	}
	if _, ok := BuiltinCapabilityToolSpecs[slug]; ok {
		return true
	}
	if slug == "doweb" {
		return true
	}
	root := strings.TrimSpace(skillsRoot)
	if root == "" {
		return false
	}
	if info, err := os.Stat(filepath.Join(root, slug)); err == nil && info.IsDir() {
		return true
	}
	if info, err := os.Stat(filepath.Join(root, slug+".md")); err == nil && info.Mode().IsRegular() {
		return true
	}
	for _, entry := range readCustomMCPServers() {
		if strings.EqualFold(strings.TrimSpace(entry.Name), slug) {
			return true
		}
	}
	return false
}

func (gw *Gateway) HandleToolSkillsInspect(call ToolInvocation) {
	reqID, writeJSON := call.ReqID, call.WriteJSON
	root := gw.skillsRootDir()
	skills, err := ListAgentSkills(root)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, "skills_inspect_failed: "+err.Error()))
		return
	}
	out, _ := json.Marshal(map[string]any{
		"root":               root,
		"skills":             skills,
		"readonly_ask_guard": true,
	})
	writeJSON(BuildSuccessResponse(reqID, string(out)))
}
