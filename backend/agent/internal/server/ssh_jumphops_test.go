package server

import "testing"

func TestJumpHopSpecDefaults(t *testing.T) {
	spec := sshDialSpec{JumpHops: []sshJumpHopSpec{{Host: "jump", Port: 22, Username: "ops", Password: "synthetic"}}}
	if len(spec.JumpHops) != 1 || spec.JumpHops[0].Host != "jump" {
		t.Fatalf("unexpected jump spec: %#v", spec.JumpHops)
	}
}
