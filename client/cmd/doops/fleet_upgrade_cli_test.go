package main

import (
	"testing"
)

func TestParseCLITargetOverrides(t *testing.T) {
	ov, err := parseCLITargetOverrides([]string{
		"worker-a=worker-a:doops-agent:registry.internal.example/worker-a/doops.sh:delegate",
		"app-agent=apps-ns::registry.internal.example:5000/apps/doops.sh:delegate",
		"admin=doops:doops-agent-admin::self",
	})
	if err != nil {
		t.Fatalf("parseCLITargetOverrides: %v", err)
	}
	if ov["worker-a"].Namespace != "worker-a" || ov["worker-a"].Workload != "doops-agent" || ov["worker-a"].ImageMirrorRepository != "registry.internal.example/worker-a/doops.sh" || ov["worker-a"].Strategy != "delegate" {
		t.Fatalf("unexpected worker-a override: %+v", ov["worker-a"])
	}
	if ov["app-agent"].ImageMirrorRepository != "registry.internal.example:5000/apps/doops.sh" || ov["app-agent"].Strategy != "delegate" {
		t.Fatalf("unexpected app-agent override (port preservation): %+v", ov["app-agent"])
	}
	if ov["admin"].Strategy != "self" || ov["admin"].ImageMirrorRepository != "" {
		t.Fatalf("unexpected admin override: %+v", ov["admin"])
	}
	if _, err := parseCLITargetOverrides([]string{"badformat"}); err == nil {
		t.Fatal("expected error for malformed override")
	}
}

func TestParseCLIRolloutTargetsAndSubcommands(t *testing.T) {
	refs, err := parseCLIRolloutTargets("prod-cluster/worker-b, prod-cluster/worker-a")
	if err != nil {
		t.Fatalf("parseCLIRolloutTargets: %v", err)
	}
	if len(refs) != 2 || refs[0]["cluster"] != "prod-cluster" || refs[0]["instance"] != "worker-b" || refs[1]["instance"] != "worker-a" {
		t.Fatalf("unexpected refs: %+v", refs)
	}
	if _, err := parseCLIRolloutTargets("missing-slash"); err == nil {
		t.Fatal("expected error for target without slash")
	}
	for _, sub := range []string{"status", "release", "policy", "rollout", "discover"} {
		if !isFleetUpgradeSubcommand(sub) {
			t.Fatalf("expected %q to be fleet upgrade subcommand", sub)
		}
	}
	if isFleetUpgradeSubcommand("--target") {
		t.Fatal("flag --target must not match fleet upgrade subcommand")
	}
}
