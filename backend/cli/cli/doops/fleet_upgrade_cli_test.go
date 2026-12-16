package main

import (
	"testing"
)

func TestParseCLITargetOverrides(t *testing.T) {
	ov, err := parseCLITargetOverrides([]string{
		"zlm=zlm:doops-agent:repo.zjcm.edu.cn/zlm/doops.sh:delegate",
		"agentcloud=zydn-apps::repo.zjcm.edu.cn:5000/oilan-system/doops.sh:delegate",
		"admin=doops:doops-agent-admin::self",
	})
	if err != nil {
		t.Fatalf("parseCLITargetOverrides: %v", err)
	}
	if ov["zlm"].Namespace != "zlm" || ov["zlm"].Workload != "doops-agent" || ov["zlm"].ImageMirrorRepository != "repo.zjcm.edu.cn/zlm/doops.sh" || ov["zlm"].Strategy != "delegate" {
		t.Fatalf("unexpected zlm override: %+v", ov["zlm"])
	}
	if ov["agentcloud"].ImageMirrorRepository != "repo.zjcm.edu.cn:5000/oilan-system/doops.sh" || ov["agentcloud"].Strategy != "delegate" {
		t.Fatalf("unexpected agentcloud override (port preservation): %+v", ov["agentcloud"])
	}
	if ov["admin"].Strategy != "self" || ov["admin"].ImageMirrorRepository != "" {
		t.Fatalf("unexpected admin override: %+v", ov["admin"])
	}
	if _, err := parseCLITargetOverrides([]string{"badformat"}); err == nil {
		t.Fatal("expected error for malformed override")
	}
}

func TestParseCLIRolloutTargetsAndSubcommands(t *testing.T) {
	refs, err := parseCLIRolloutTargets("zheyin/xct, zheyin/zlm")
	if err != nil {
		t.Fatalf("parseCLIRolloutTargets: %v", err)
	}
	if len(refs) != 2 || refs[0]["cluster"] != "zheyin" || refs[0]["instance"] != "xct" || refs[1]["instance"] != "zlm" {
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
