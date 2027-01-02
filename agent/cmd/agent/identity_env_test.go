package main

import (
	"os"
	"testing"
)

func TestPropagateAgentIdentityEnv(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_CLUSTER", "")
	t.Setenv("DOOPS_GATEWAY_INSTANCE", "")

	propagateAgentIdentityEnv(" demo-cluster ", " demo-instance ")
	if got := os.Getenv("DOOPS_GATEWAY_CLUSTER"); got != "demo-cluster" {
		t.Fatalf("DOOPS_GATEWAY_CLUSTER = %q, want demo-cluster", got)
	}
	if got := os.Getenv("DOOPS_GATEWAY_INSTANCE"); got != "demo-instance" {
		t.Fatalf("DOOPS_GATEWAY_INSTANCE = %q, want demo-instance", got)
	}

	// Existing environment variables take precedence over flag propagation.
	propagateAgentIdentityEnv("other-cluster", "other-instance")
	if got := os.Getenv("DOOPS_GATEWAY_CLUSTER"); got != "demo-cluster" {
		t.Fatalf("existing DOOPS_GATEWAY_CLUSTER overwritten: %q", got)
	}
	if got := os.Getenv("DOOPS_GATEWAY_INSTANCE"); got != "demo-instance" {
		t.Fatalf("existing DOOPS_GATEWAY_INSTANCE overwritten: %q", got)
	}
}
