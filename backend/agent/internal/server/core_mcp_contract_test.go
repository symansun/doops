package server

import "testing"

func TestCoreMCPContractsMatchRuntimeToolLists(t *testing.T) {
	if err := validateCoreMCPContracts(); err != nil {
		t.Fatalf("core MCP contract validation failed: %v", err)
	}

	for _, contract := range coreMCPContracts {
		for _, kubernetes := range []bool{false, true} {
			tools, err := coreMCPToolsForTarget(contract.Domain, kubernetes)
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
			want := coreMCPToolNames(contract.Domain)
			if !kubernetes {
				want = coreMCPToolsForTargetNames(contract, false)
			}
			if !sameStringSet(got, want) {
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
