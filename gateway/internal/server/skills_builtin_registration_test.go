package server

import "testing"

// Regression: builtin packages are registered from init(), after package-level
// vars are built. Every builtin slug must still reach the orchestration
// allowlist and the system-admin profile, and seeding must fail closed when
// nothing is registered.
func TestBuiltinSkillRegistrationReachesOrchestrationAllowlist(t *testing.T) {
	if len(builtinSystemSkills) == 0 {
		t.Fatal("builtin skills not registered")
	}
	for _, spec := range builtinSystemSkills {
		if _, ok := agentOrchestrationKnownSkills[spec.Slug]; !ok {
			t.Errorf("builtin skill %q missing from agentOrchestrationKnownSkills", spec.Slug)
		}
		if _, ok := agentOrchestrationProfileSkills["system-admin"][spec.Slug]; !ok {
			t.Errorf("builtin skill %q missing from system-admin profile", spec.Slug)
		}
	}

	savedFS, savedSkills := builtinSkillPackagesFS, builtinSystemSkills
	t.Cleanup(func() { builtinSkillPackagesFS, builtinSystemSkills = savedFS, savedSkills })
	builtinSkillPackagesFS, builtinSystemSkills = nil, nil
	if err := requireBuiltinSkillPackages(); err == nil {
		t.Fatal("requireBuiltinSkillPackages must fail closed when nothing is registered")
	}
}
