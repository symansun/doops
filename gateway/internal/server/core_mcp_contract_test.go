package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"testing"
)

func TestCoreMCPContractsMatchRuntimeToolLists(t *testing.T) {
	if err := agentserver.ValidateCoreMCPContracts(); err != nil {
		t.Fatalf("core MCP contract validation failed: %v", err)
	}

	for _, contract := range agentserver.CoreMCPContracts {
		for _, kubernetes := range []bool{false, true} {
			tools, err := agentserver.CoreMCPToolsForTarget(contract.Domain, kubernetes)
			if err != nil {
				t.Fatalf("build %s tools for kubernetes=%t: %v", contract.Domain, kubernetes, err)
			}
			got := make([]string, 0, len(tools))
			for _, raw := range tools {
				definition, ok := raw.(map[string]interface{})
				if !ok {
					t.Fatalf("%s returned non-object tool definition %T", contract.Domain, raw)
				}
				name, _ := definition["name"].(string)
				got = append(got, name)
			}
			want := agentserver.CoreMCPToolNames(contract.Domain)
			if !kubernetes {
				want = agentserver.CoreMCPToolsForTargetNames(contract, false)
			}
			if !agentserver.SameStringSet(got, want) {
				t.Fatalf("%s tools for kubernetes=%t = %v, want %v", contract.Domain, kubernetes, got, want)
			}
		}
	}
}

func TestBuiltinSkillIndexContainsOnlySlugs(t *testing.T) {
	for _, spec := range builtinSystemSkills {
		if spec.Slug == "" {
			t.Fatal("builtin Skill index contains an empty slug")
		}
		if _, _, err := loadBuiltinSkillPackage(spec); err != nil {
			t.Fatalf("load builtin Skill package %s: %v", spec.Slug, err)
		}
	}
}
