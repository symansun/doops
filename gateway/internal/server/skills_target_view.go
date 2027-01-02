package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"sort"
	"strings"
)

// targetSkillView is the unified per-target Skill capability projection
// returned under GET /v1/skills?target=<cluster>/<instance> as target_skills[].
// It merges platform-managed Skills, Agent image-builtin Skills, discovered
// scripts, and plugin-declared MCP tools into one caller-filtered view.
type targetSkillView struct {
	Slug          string                             `json:"slug"`
	Name          string                             `json:"name"`
	Description   string                             `json:"description,omitempty"`
	Source        string                             `json:"source"` // synced | image | platform
	Scope         string                             `json:"scope,omitempty"`
	Category      string                             `json:"category,omitempty"`
	Access        string                             `json:"access,omitempty"`
	SyncedOnAgent bool                               `json:"synced_on_agent"`
	ScriptsProbed bool                               `json:"scripts_probed"`
	Scripts       []agentserver.AgentSkillScriptInfo `json:"scripts"`
	MCPTools      []string                           `json:"mcp_tools,omitempty"`
	Triggers      []string                           `json:"triggers"`
}

func skillRecordMatchesTarget(rec platformSkillRecord, cluster, instance string) bool {
	mode := strings.TrimSpace(rec.TargetMode)
	if mode == "" {
		mode = defaultSkillTargetMode(rec.Scope)
	}
	if mode == skillTargetModeAll {
		return true
	}
	for _, b := range rec.TargetBindings {
		if strings.TrimSpace(b.Cluster) == cluster && strings.TrimSpace(b.Instance) == instance {
			return true
		}
	}
	return false
}

func collectSkillMCPTools(slug string, rec *platformSkillRecord) []string {
	seen := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		seen[name] = struct{}{}
	}
	if rec != nil && strings.TrimSpace(rec.UIManifestJSON) != "" {
		if manifest := decodeStoredSkillUIManifest(rec.UIManifestJSON); manifest != nil && manifest.MCPServer != nil {
			prefix := "mcp_" + strings.TrimSpace(manifest.MCPServer.Slug) + "_"
			for _, t := range manifest.MCPServer.ReadTools {
				t = strings.TrimSpace(t)
				if t != "" {
					if strings.HasPrefix(t, "mcp_") {
						add(t)
					} else {
						add(prefix + t)
					}
				}
			}
			for _, t := range manifest.MCPServer.ApplyTools {
				t = strings.TrimSpace(t)
				if t != "" {
					if strings.HasPrefix(t, "mcp_") {
						add(t)
					} else {
						add(prefix + t)
					}
				}
			}
		}
	}
	if spec, ok := agentserver.BuiltinCapabilityToolSpecs[slug]; ok {
		for _, t := range spec.ReadTools {
			add(t)
		}
		for _, t := range spec.MutationTools {
			add(t)
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func buildTargetSkillTriggers(slug string, scripts []agentserver.AgentSkillScriptInfo, mcpTools []string) []string {
	triggers := make([]string, 0, 3)
	hasApplyScript := false
	for _, s := range scripts {
		if s.ApplyOnly {
			hasApplyScript = true
			break
		}
	}
	if len(scripts) > 0 {
		triggers = append(triggers, "skill_run")
	}
	triggers = append(triggers, "ask")
	_, hasBuiltinSpec := agentserver.BuiltinCapabilityToolSpecs[slug]
	if hasApplyScript || len(mcpTools) > 0 || hasBuiltinSpec {
		triggers = append(triggers, "ask_apply")
	}
	return triggers
}

// buildTargetSkillsView merges platform-visible Skills and Agent-reported loaded
// Skills into a deterministic, access-checked target_skills[] slice.
func buildTargetSkillsView(
	isAdmin bool,
	auth TokenAuth,
	allPlatform []platformSkillRecord,
	visiblePlatform []platformSkillRecord,
	agentSkills []agentserver.AgentLoadedSkillInfo,
	cluster, instance string,
) []targetSkillView {
	forbiddenSlugs := make(map[string]bool)
	allBySlug := make(map[string]platformSkillRecord, len(allPlatform))
	for _, rec := range allPlatform {
		slug := strings.ToLower(strings.TrimSpace(rec.Slug))
		if slug == "" {
			continue
		}
		allBySlug[slug] = rec
		if !userCanAccessSkill(isAdmin, auth, rec) {
			forbiddenSlugs[slug] = true
		}
	}

	visibleBySlug := make(map[string]platformSkillRecord, len(visiblePlatform))
	for _, rec := range visiblePlatform {
		slug := strings.ToLower(strings.TrimSpace(rec.Slug))
		if slug == "" || forbiddenSlugs[slug] {
			continue
		}
		visibleBySlug[slug] = rec
	}

	agentBySlug := make(map[string]agentserver.AgentLoadedSkillInfo, len(agentSkills))
	for _, ag := range agentSkills {
		slug := strings.ToLower(strings.TrimSpace(ag.Slug))
		if slug == "" || forbiddenSlugs[slug] {
			continue
		}
		agentBySlug[slug] = ag
	}

	mergedSlugs := make(map[string]struct{})
	for slug := range agentBySlug {
		mergedSlugs[slug] = struct{}{}
	}
	for slug, rec := range visibleBySlug {
		if !rec.Enabled {
			continue
		}
		if skillRecordMatchesTarget(rec, cluster, instance) {
			mergedSlugs[slug] = struct{}{}
		}
	}

	slugs := make([]string, 0, len(mergedSlugs))
	for slug := range mergedSlugs {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	out := make([]targetSkillView, 0, len(slugs))
	for _, slug := range slugs {
		ag, onAgent := agentBySlug[slug]
		rec, hasPlatform := visibleBySlug[slug]
		if !hasPlatform {
			if rawRec, ok := allBySlug[slug]; ok && !forbiddenSlugs[slug] {
				rec = rawRec
				hasPlatform = true
			}
		}

		var recPtr *platformSkillRecord
		if hasPlatform {
			recPtr = &rec
		}

		view := targetSkillView{
			Slug:          slug,
			SyncedOnAgent: onAgent,
			Scripts:       []agentserver.AgentSkillScriptInfo{},
		}

		if hasPlatform {
			view.Name = strings.TrimSpace(rec.Name)
			view.Description = strings.TrimSpace(rec.Description)
			view.Scope = strings.TrimSpace(rec.Scope)
			view.Category = strings.TrimSpace(rec.Category)
			view.Access = resolveSkillAccess(rec)
		}
		if onAgent {
			if view.Name == "" {
				view.Name = strings.TrimSpace(ag.Name)
			}
			if view.Description == "" {
				view.Description = strings.TrimSpace(ag.Description)
			}
			if strings.TrimSpace(ag.Source) != "" {
				view.Source = strings.TrimSpace(ag.Source)
			} else if hasPlatform {
				view.Source = "synced"
			} else {
				view.Source = "image"
			}
			view.ScriptsProbed = ag.ScriptsReady
			if len(ag.Scripts) > 0 {
				view.Scripts = append([]agentserver.AgentSkillScriptInfo(nil), ag.Scripts...)
			}
		} else {
			view.Source = "platform"
			if hasPlatform && strings.TrimSpace(rec.Entrypoint) != "" {
				view.Scripts = []agentserver.AgentSkillScriptInfo{{Path: strings.TrimSpace(rec.Entrypoint)}}
			}
		}
		if view.Name == "" {
			view.Name = slug
		}
		if view.Scope == "" {
			view.Scope = "agent"
		}
		if view.Access == "" {
			view.Access = CapabilityAccessTargetMember
		}

		view.MCPTools = collectSkillMCPTools(slug, recPtr)
		view.Triggers = buildTargetSkillTriggers(slug, view.Scripts, view.MCPTools)
		out = append(out, view)
	}
	return out
}
