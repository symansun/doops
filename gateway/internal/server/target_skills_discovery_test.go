package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListAgentSkillsReportsSourceScriptsAndApplyOnly(t *testing.T) {
	root := t.TempDir()

	// Synced skill with .doops-skill-meta.json + .doops-exec-policy.json.
	syncedDir := filepath.Join(root, "reverse-proxy")
	if err := os.MkdirAll(filepath.Join(syncedDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(syncedDir, "SKILL.md"), []byte("---\nname: reverse-proxy\ndescription: Reverse proxy ops\n---\n"), 0o644)
	_ = os.WriteFile(filepath.Join(syncedDir, agentserver.SkillMetaFileName), []byte(`{"source":"synced"}`), 0o644)
	_ = os.WriteFile(filepath.Join(syncedDir, agentserver.SkillExecPolicyFileName), []byte(`{"apply_scripts":["scripts/apply.sh"]}`), 0o644)
	_ = os.WriteFile(filepath.Join(syncedDir, "scripts", "inspect.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	_ = os.WriteFile(filepath.Join(syncedDir, "scripts", "apply.sh"), []byte("#!/bin/sh\necho apply\n"), 0o755)

	// Image-builtin skill (no .doops-skill-meta.json) with dosql-apply heuristic.
	imageDir := filepath.Join(root, "dosql")
	if err := os.MkdirAll(filepath.Join(imageDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(imageDir, "SKILL.md"), []byte("---\nname: dosql\ndescription: Database ops\n---\n"), 0o644)
	_ = os.WriteFile(filepath.Join(imageDir, "scripts", "dosql-query.sh"), []byte("#!/bin/sh\necho q\n"), 0o755)
	_ = os.WriteFile(filepath.Join(imageDir, "scripts", "dosql-apply.sh"), []byte("#!/bin/sh\necho a\n"), 0o755)

	skills, err := agentserver.ListAgentSkills(root)
	if err != nil {
		t.Fatalf("listAgentSkills: %v", err)
	}
	bySlug := map[string]agentserver.AgentLoadedSkillInfo{}
	for _, s := range skills {
		bySlug[s.Slug] = s
	}

	rp, ok := bySlug["reverse-proxy"]
	if !ok {
		t.Fatalf("missing reverse-proxy in %#v", skills)
	}
	if rp.Source != "synced" || !rp.ScriptsReady {
		t.Fatalf("reverse-proxy source/scripts_ready unexpected: %#v", rp)
	}
	// FileCount excludes .doops-skill-meta.json (SKILL.md + .doops-exec-policy.json + 2 scripts = 4).
	if rp.FileCount != 4 {
		t.Fatalf("reverse-proxy file_count = %d, want 4", rp.FileCount)
	}
	rpScripts := map[string]bool{}
	for _, sc := range rp.Scripts {
		rpScripts[sc.Path] = sc.ApplyOnly
	}
	if rpScripts["scripts/apply.sh"] != true || rpScripts["scripts/inspect.sh"] != false {
		t.Fatalf("unexpected reverse-proxy scripts: %#v", rp.Scripts)
	}

	ds, ok := bySlug["dosql"]
	if !ok {
		t.Fatalf("missing dosql in %#v", skills)
	}
	if ds.Source != "image" || !ds.ScriptsReady {
		t.Fatalf("dosql source/scripts_ready unexpected: %#v", ds)
	}
	dsScripts := map[string]bool{}
	for _, sc := range ds.Scripts {
		dsScripts[sc.Path] = sc.ApplyOnly
	}
	if dsScripts["scripts/dosql-apply.sh"] != true || dsScripts["scripts/dosql-query.sh"] != false {
		t.Fatalf("unexpected dosql scripts: %#v", ds.Scripts)
	}

	// handleToolSkillsInspect returns readonly_ask_guard=true alongside skills.
	gw := agentserver.NewGateway()
	gw.SkillsRoot = root
	var inspectResp map[string]any
	gw.HandleToolSkillsInspect(agentserver.ToolInvocation{
		Ctx:   context.Background(),
		ReqID: 1,
		WriteJSON: func(v interface{}) {
			b, _ := json.Marshal(v)
			_ = json.Unmarshal(b, &inspectResp)
		},
	})
	rawJSON, _ := json.Marshal(inspectResp)
	if !strings.Contains(string(rawJSON), `\"readonly_ask_guard\":true`) && !strings.Contains(string(rawJSON), `"readonly_ask_guard":true`) {
		t.Fatalf("expected readonly_ask_guard=true in handleToolSkillsInspect response: %s", string(rawJSON))
	}
}

func TestBuildTargetSkillsViewMergesAndFiltersByAccess(t *testing.T) {
	allPlatform := []platformSkillRecord{
		{
			Slug:       "host-security",
			Name:       "Host Security",
			Scope:      "system",
			Category:   "security",
			Access:     CapabilityAccessPlatformAdmin,
			Enabled:    true,
			TargetMode: skillTargetModeAll,
		},
		{
			Slug:       "inspect-host",
			Name:       "Inspect Host",
			Scope:      "system",
			Category:   "inspection",
			Access:     CapabilityAccessTargetMember,
			Enabled:    true,
			TargetMode: skillTargetModeAll,
		},
		{
			Slug:       "team-custom",
			Name:       "Team Custom",
			Scope:      "custom",
			Category:   "ops",
			OwnerID:    "user-a",
			Enabled:    true,
			TargetMode: skillTargetModeTargets,
			TargetBindings: []monitorTargetRef{
				{Cluster: "c1", Instance: "i1"},
			},
		},
		{
			Slug:       "other-target-only",
			Name:       "Other Target",
			Scope:      "custom",
			Category:   "ops",
			OwnerID:    "user-a",
			Enabled:    true,
			TargetMode: skillTargetModeTargets,
			TargetBindings: []monitorTargetRef{
				{Cluster: "c2", Instance: "i2"},
			},
		},
	}
	agentSkills := []agentserver.AgentLoadedSkillInfo{
		{
			Slug:         "host-security",
			Name:         "Host Security",
			Source:       "synced",
			ScriptsReady: true,
			Scripts:      []agentserver.AgentSkillScriptInfo{{Path: "scripts/inspect.sh"}},
		},
		{
			Slug:         "nginx-ops",
			Name:         "Nginx Ops",
			Source:       "image",
			ScriptsReady: true,
			Scripts:      []agentserver.AgentSkillScriptInfo{{Path: "scripts/check.sh"}},
		},
	}

	// Non-admin user-a must NOT see platform_admin host-security even though it is on Agent,
	// MUST see image-builtin nginx-ops, bound team-custom, and inspect-host, and NOT other-target-only.
	authMember := TokenAuth{UserID: "user-a"}
	visibleMember := filterVisibleSkillsForCaller(false, authMember, allPlatform)
	memberView := buildTargetSkillsView(false, authMember, allPlatform, visibleMember, agentSkills, "c1", "i1")
	memberSlugs := map[string]targetSkillView{}
	for _, item := range memberView {
		memberSlugs[item.Slug] = item
	}
	if _, leaked := memberSlugs["host-security"]; leaked {
		t.Fatalf("non-admin target_skills leaked platform_admin skill host-security: %#v", memberView)
	}
	if _, leaked := memberSlugs["other-target-only"]; leaked {
		t.Fatalf("unbound skill other-target-only appeared in target_skills: %#v", memberView)
	}
	for _, required := range []string{"nginx-ops", "inspect-host", "team-custom"} {
		if _, ok := memberSlugs[required]; !ok {
			t.Fatalf("expected %s in member target_skills, got %#v", required, memberView)
		}
	}
	if memberSlugs["nginx-ops"].Source != "image" || !memberSlugs["nginx-ops"].SyncedOnAgent || !memberSlugs["nginx-ops"].ScriptsProbed {
		t.Fatalf("unexpected nginx-ops targetSkillView: %#v", memberSlugs["nginx-ops"])
	}

	// Admin caller DOES see host-security.
	authAdmin := TokenAuth{UserID: "admin-1"}
	visibleAdmin := filterVisibleSkillsForCaller(true, authAdmin, allPlatform)
	adminView := buildTargetSkillsView(true, authAdmin, allPlatform, visibleAdmin, agentSkills, "c1", "i1")
	foundSec := false
	for _, item := range adminView {
		if item.Slug == "host-security" {
			foundSec = true
		}
	}
	if !foundSec {
		t.Fatalf("expected admin target_skills to include host-security, got %#v", adminView)
	}
}

func TestHandleToolAgentPromptValidatesSkillSlugAndPresence(t *testing.T) {
	skillsRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(skillsRoot, "my-skill"), 0o755)
	_ = os.WriteFile(filepath.Join(skillsRoot, "my-skill", "SKILL.md"), []byte("# ok\n"), 0o644)

	gw := agentserver.NewGateway()
	gw.SkillsRoot = skillsRoot

	invoke := func(skill string) map[string]any {
		raw, _ := json.Marshal(map[string]any{
			"session_id":  "s-skill-check",
			"instruction": "inspect",
			"skill":       skill,
		})
		var resp map[string]any
		gw.HandleToolAgentPrompt(agentserver.ToolInvocation{
			Ctx:   context.Background(),
			ReqID: 1,
			Args:  raw,
			WriteJSON: func(v interface{}) {
				b, _ := json.Marshal(v)
				_ = json.Unmarshal(b, &resp)
			},
		})
		return resp
	}

	badSlug := invoke("../escape")
	errObj, _ := badSlug["error"].(map[string]any)
	if errObj == nil || int(errObj["code"].(float64)) != -32602 || !strings.Contains(errObj["message"].(string), "invalid_skill_slug") {
		t.Fatalf("expected -32602 invalid_skill_slug, got %#v", badSlug)
	}

	missing := invoke("nonexistent-skill")
	errObj2, _ := missing["error"].(map[string]any)
	if errObj2 == nil || int(errObj2["code"].(float64)) != -32602 || !strings.Contains(errObj2["message"].(string), "skill_not_found_on_target") {
		t.Fatalf("expected -32602 skill_not_found_on_target, got %#v", missing)
	}
}
