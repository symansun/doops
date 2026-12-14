package server

import (
	"errors"
	"fmt"
)

type pluginConfigRecord struct {
	Configured  bool
	ScenarioID  string
	Revision    int64
	UpdatedBy   string
	UpdatedAtMs int64
}

type pluginRevisionConflictError struct {
	CurrentRevision int64
}

func (e *pluginRevisionConflictError) Error() string {
	return fmt.Sprintf("plugin_revision_conflict: current_revision=%d", e.CurrentRevision)
}

type pluginMutationParams struct {
	Action           string // apply_scenario | set_plugin | clear_override | reset
	ScenarioID       string
	PluginID         string
	Enabled          bool
	ExpectedRevision int64
	DryRun           bool
	Actor            string
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// MutatePluginConfig applies (or previews when DryRun is true) a scenario
// switch, single-plugin override, stale override cleanup, or reset.
// It uses optimistic concurrency control via ExpectedRevision and never touches
// platform_skills, platform_mcp_servers, or monitor_schedules.

func computePluginMutationTarget(
	beforeScenario string,
	beforeOverrides map[string]bool,
	params pluginMutationParams,
	systemL2 map[string]*SkillPluginManifest,
) (string, map[string]bool, error) {
	afterOverrides := cloneBoolMap(beforeOverrides)
	switch params.Action {
	case "apply_scenario":
		if _, ok := findPluginScenario(params.ScenarioID); !ok {
			return "", nil, errors.New("unknown_scenario")
		}
		return params.ScenarioID, map[string]bool{}, nil
	case "reset":
		return defaultPluginScenarioID, map[string]bool{}, nil
	case "set_plugin":
		if _, ok := findBuiltinPlugin(params.PluginID); ok {
			defaults := scenarioDefaultSet(beforeScenario)
			if params.Enabled == defaults[params.PluginID] {
				delete(afterOverrides, params.PluginID)
			} else {
				afterOverrides[params.PluginID] = params.Enabled
			}
			return beforeScenario, afterOverrides, nil
		}
		if m, ok := systemL2[params.PluginID]; ok && m != nil {
			def := skillPluginScenarioDefault(m, beforeScenario)
			if params.Enabled == def {
				delete(afterOverrides, params.PluginID)
			} else {
				afterOverrides[params.PluginID] = params.Enabled
			}
			return beforeScenario, afterOverrides, nil
		}
		return "", nil, errors.New("invalid_plugin_id")
	case "clear_override":
		if _, ok := beforeOverrides[params.PluginID]; !ok {
			return "", nil, errors.New("invalid_plugin_id")
		}
		delete(afterOverrides, params.PluginID)
		return beforeScenario, afterOverrides, nil
	default:
		return "", nil, errors.New("invalid_plugin_request")
	}
}

func countActivePluginOverrides(scenarioID string, overrides map[string]bool, systemL2 map[string]*SkillPluginManifest) int {
	defaults := scenarioDefaultSet(scenarioID)
	count := 0
	for _, p := range builtinPluginCatalog().Plugins {
		if v, ok := overrides[p.ID]; ok && v != defaults[p.ID] {
			count++
		}
	}
	for id, m := range systemL2 {
		if v, ok := overrides[id]; ok && v != skillPluginScenarioDefault(m, scenarioID) {
			count++
		}
	}
	return count
}

// cleanupSkillPluginOverride removes any orphaned skill.<slug> override when a
// Skill package is deleted. Kept inside plugin_store.go so platform_plugin_*
// table references stay strictly isolated in plugin files.
