package server

import (
	"context"
	"strings"
)

// Unified Capability Access Tier (PLUGIN_ARCHITECTURE_SPEC.md).
//
// DoOps intentionally maintains a minimal two-principal model:
//   - target_member: accessible to authenticated users on their granted
//     (user, cluster, instance) targets.
//   - platform_admin: restricted to platform administrators (is_admin=true)
//     across UI visibility, skill/plugin metadata, catalog schemas, manual/retest
//     execution, monitor history, metrics, and MCP read brokers.
//
// Access rules derive strictly from capability definitions (BuiltinPluginDefinition,
// plugin.yaml plugin.access, and platform_skills.category) and NEVER consult
// plugin UI scenario or override persistence tables.
const (
	CapabilityAccessTargetMember  = "target_member"
	CapabilityAccessPlatformAdmin = "platform_admin"

	capabilityAdminRequiredCode    = "capability_admin_required"
	capabilityAdminRequiredMessage = "该能力仅平台管理员可访问或执行"
)

type systemSkillLister interface {
	ListPlatformSkills(ctx context.Context, auth TokenAuth, scope, category string, includeBody bool) ([]platformSkillRecord, error)
}

func normalizeCapabilityAccess(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case CapabilityAccessTargetMember:
		return CapabilityAccessTargetMember, true
	case CapabilityAccessPlatformAdmin:
		return CapabilityAccessPlatformAdmin, true
	default:
		return "", false
	}
}

func defaultCapabilityAccessForCategory(category string) string {
	if strings.EqualFold(strings.TrimSpace(category), "security") {
		return CapabilityAccessPlatformAdmin
	}
	return CapabilityAccessTargetMember
}

func resolveBuiltinPluginAccess(p BuiltinPluginDefinition) string {
	if norm, ok := normalizeCapabilityAccess(p.Access); ok && norm != "" {
		return norm
	}
	return defaultCapabilityAccessForCategory(p.Category)
}

func resolveManifestAccess(manifest *SkillPluginManifest, fallbackCategory string) string {
	if manifest != nil {
		if norm, ok := normalizeCapabilityAccess(manifest.Plugin.Access); ok && norm != "" {
			return norm
		}
		if strings.TrimSpace(manifest.Plugin.Category) != "" {
			return defaultCapabilityAccessForCategory(manifest.Plugin.Category)
		}
	}
	return defaultCapabilityAccessForCategory(fallbackCategory)
}

func resolveSkillAccess(sk platformSkillRecord) string {
	// Custom skills are always member-scoped (isolated strictly by OwnerID).
	if sk.Scope != "system" {
		return CapabilityAccessTargetMember
	}
	manifest := decodeStoredSkillUIManifest(sk.UIManifestJSON)
	return resolveManifestAccess(manifest, sk.Category)
}

func userCanAccessSkill(isAdmin bool, auth TokenAuth, sk platformSkillRecord) bool {
	if sk.Scope == "system" {
		if resolveSkillAccess(sk) == CapabilityAccessPlatformAdmin && !isAdmin {
			return false
		}
		return true
	}
	return isAdmin || (auth.UserID != "" && sk.OwnerID == auth.UserID)
}

func filterVisibleSkillsForCaller(isAdmin bool, auth TokenAuth, items []platformSkillRecord) []platformSkillRecord {
	if len(items) == 0 {
		return items
	}
	out := make([]platformSkillRecord, 0, len(items))
	for _, sk := range items {
		sk.Access = resolveSkillAccess(sk)
		if !userCanAccessSkill(isAdmin, auth, sk) {
			continue
		}
		out = append(out, sk)
	}
	return out
}

func adminOnlySystemSkillSlugs(ctx context.Context, stores ...any) map[string]bool {
	var lister systemSkillLister
	for _, candidate := range stores {
		if candidate == nil {
			continue
		}
		if s, ok := candidate.(systemSkillLister); ok && s != nil {
			lister = s
			break
		}
	}
	if lister == nil {
		return nil
	}
	items, err := lister.ListPlatformSkills(ctx, TokenAuth{UserID: "system"}, "system", "", false)
	if err != nil || len(items) == 0 {
		return nil
	}
	out := make(map[string]bool)
	for _, sk := range items {
		if resolveSkillAccess(sk) == CapabilityAccessPlatformAdmin {
			slug := strings.ToLower(strings.TrimSpace(sk.Slug))
			if slug != "" {
				out[slug] = true
			}
		}
	}
	return out
}

func requestedSkillsContainAdminOnly(requested []string, adminSkills map[string]bool) bool {
	if len(requested) == 0 || len(adminSkills) == 0 {
		return false
	}
	for _, raw := range requested {
		slug := strings.ToLower(strings.TrimSpace(raw))
		if slug != "" && adminSkills[slug] {
			return true
		}
	}
	return false
}

func strategySkillSlug(strategy string) string {
	s := strings.ToLower(strings.TrimSpace(strategy))
	if after, ok := strings.CutPrefix(s, "skill:"); ok {
		return strings.TrimSpace(after)
	}
	return ""
}

func monitorRunRequiresPlatformAdmin(run monitorRunRecord, items []monitorRunItemRecord, adminSkills map[string]bool) bool {
	if len(adminSkills) == 0 {
		return false
	}
	if requestedSkillsContainAdminOnly(run.Skills, adminSkills) {
		return true
	}
	for _, it := range items {
		if slug := strategySkillSlug(it.Strategy); slug != "" && adminSkills[slug] {
			return true
		}
	}
	return false
}

func monitorScheduleRequiresPlatformAdmin(sched monitorScheduleRecord, adminSkills map[string]bool) bool {
	return requestedSkillsContainAdminOnly(sched.Skills, adminSkills)
}

func filterVisibleMonitorRunsForAccess(isAdmin bool, runs []monitorRunRecord, adminSkills map[string]bool) []monitorRunRecord {
	if isAdmin || len(runs) == 0 || len(adminSkills) == 0 {
		return runs
	}
	out := make([]monitorRunRecord, 0, len(runs))
	for _, run := range runs {
		if monitorRunRequiresPlatformAdmin(run, nil, adminSkills) {
			continue
		}
		out = append(out, run)
	}
	return out
}

func filterVisibleMonitorSchedulesForAccess(isAdmin bool, schedules []monitorScheduleRecord, adminSkills map[string]bool) []monitorScheduleRecord {
	if isAdmin || len(schedules) == 0 || len(adminSkills) == 0 {
		return schedules
	}
	out := make([]monitorScheduleRecord, 0, len(schedules))
	for _, sched := range schedules {
		if monitorScheduleRequiresPlatformAdmin(sched, adminSkills) {
			continue
		}
		out = append(out, sched)
	}
	return out
}
