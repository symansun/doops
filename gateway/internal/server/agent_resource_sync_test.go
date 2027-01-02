package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"testing"
	"time"
)

func TestMergeAgentResourcesStates(t *testing.T) {
	declared := []declaredAgentResource{
		{key: "web-1", identity: "vm-1", resource: agentserver.TargetManifestResource{Ref: "machine/web-1", Kind: "machine", Name: "web-1"}},
		{key: "web-2", identity: "vm-1", resource: agentserver.TargetManifestResource{Ref: "machine/web-2", Kind: "machine", Name: "web-2"}},
		{key: "web-3", identity: "vm-1", resource: agentserver.TargetManifestResource{Ref: "machine/web-3", Kind: "machine", Name: "web-3"}},
	}
	observed := []agentObservationRow{
		{AgentResourceObservation: agentserver.AgentResourceObservation{Kind: "machine", Key: "web-1", Name: "web-1", Identity: "vm-1"}, seen: "2026-11-24T01:00:00Z"},
		{AgentResourceObservation: agentserver.AgentResourceObservation{Kind: "machine", Key: "web-2", Name: "web-2", Identity: "vm-9"}, seen: "2026-11-24T01:00:00Z"},
		{AgentResourceObservation: agentserver.AgentResourceObservation{Kind: "machine", Key: "web-3", Name: "web-3"}, seen: "2026-11-24T01:00:00Z", misses: 3},
		{AgentResourceObservation: agentserver.AgentResourceObservation{Kind: "cluster", Key: "current", Name: "ops", Identity: "id-1"}, seen: "2026-11-24T01:00:00Z"},
		{AgentResourceObservation: agentserver.AgentResourceObservation{Kind: "namespace", Key: "team-a", Name: "team-a", Identity: "id-2"}, seen: "2026-11-24T01:00:00Z"},
	}
	out := mergeAgentResources("ops", declared, observed, 3)
	states := map[string]agentserver.TargetManifestResource{}
	for _, r := range out {
		states[r.Ref] = r
	}
	if got := states["machine/web-1"].State; got != "verified" {
		t.Fatalf("declared+observed machine state = %q, want verified", got)
	}
	if got := states["machine/web-2"].State; got != "conflict" {
		t.Fatalf("identity mismatch state = %q, want conflict", got)
	}
	if got := states["machine/web-3"].State; got != "lost" {
		t.Fatalf("missed observation state = %q, want lost", got)
	}
	if got := states["cluster/current"].State; got != "discovered" {
		t.Fatalf("undecleared cluster state = %q, want discovered", got)
	}
	if !states["cluster/current"].CanRegister {
		t.Fatal("observed cluster with identity must be registrable")
	}
	if out := states["namespace/ops/team-a"]; out.State != "discovered" || out.CanRegister {
		t.Fatalf("namespace without registered cluster must not be registrable: %+v", out)
	}
}

func TestMergeAgentResourcesPreservesDeclaredAttributesWithoutObservedAttributes(t *testing.T) {
	declared := []declaredAgentResource{{
		key:      "web-1",
		identity: "vm-1",
		resource: agentserver.TargetManifestResource{
			Ref:        "machine/web-1",
			Kind:       "machine",
			Name:       "web-1",
			Attributes: map[string]any{"address": "10.0.0.8", "environment": "prod"},
		},
	}}
	observed := []agentObservationRow{{
		AgentResourceObservation: agentserver.AgentResourceObservation{
			Kind:     "machine",
			Key:      "web-1",
			Name:     "web-1",
			Identity: "vm-1",
		},
		seen: "2026-11-24T01:00:00Z",
	}}

	out := mergeAgentResources("ops", declared, observed, 3)
	if len(out) != 1 {
		t.Fatalf("merged resources = %d, want 1", len(out))
	}
	if got := out[0].Attributes["address"]; got != "10.0.0.8" {
		t.Fatalf("declared address = %#v, want preserved value", got)
	}
	if got := out[0].Attributes["environment"]; got != "prod" {
		t.Fatalf("declared environment = %#v, want preserved value", got)
	}
}

func TestTargetManifestEffectiveKubernetesMatchesPromptFacts(t *testing.T) {
	k8sTrue := true
	k8sFalse := false
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339)

	// Namespace-scoped K8s target (no cluster resource observed/registered, KubernetesAvailable=true)
	nsManifest := agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 3,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "prod",
				Instance:            "ns-only",
				Mode:                "kubernetes",
				KubernetesAvailable: &k8sTrue,
			},
		},
		LastObservedAt: ts,
	}
	if !nsManifest.Manifest.EffectiveKubernetesAvailable(false) {
		t.Fatal("expected effectiveKubernetesAvailable=true for namespace-scoped K8s target")
	}
	if facts := nsManifest.PromptFacts(now); !strings.Contains(facts, "Kubernetes 可用集群：true") {
		t.Fatalf("promptFacts must reflect unified Kubernetes usability, got: %q", facts)
	}

	// Explicit conflicting cluster resource must still fail closed.
	conflictManifest := agentserver.ExecutionTargetManifest{
		Manifest: agentserver.TargetManifest{
			Revision: 4,
			Target: agentserver.TargetManifestTarget{
				Cluster:             "prod",
				Instance:            "conflict",
				Mode:                "kubernetes",
				KubernetesAvailable: &k8sTrue,
			},
			Resources: []agentserver.TargetManifestResource{
				{Ref: "cluster/c1", Kind: "cluster", State: "conflict"},
			},
		},
		LastObservedAt: ts,
	}
	if conflictManifest.Manifest.EffectiveKubernetesAvailable(true) {
		t.Fatal("expected effectiveKubernetesAvailable=false when cluster resource is in conflict")
	}
	if facts := conflictManifest.PromptFacts(now); !strings.Contains(facts, "Kubernetes 可用集群：false") {
		t.Fatalf("promptFacts must stay false for conflicting cluster, got: %q", facts)
	}

	// Cold-start in-cluster agent with KubernetesAvailable=false needs re-observe.
	coldAgent := &GatewayAgent{Mode: "kubernetes", KubernetesAvailable: &k8sFalse}
	if !agentNeedsColdStartReobserve(coldAgent) {
		t.Fatal("expected in-cluster kubernetes agent with KubernetesAvailable=false to schedule cold-start re-observe")
	}
	linuxAgent := &GatewayAgent{Mode: "linux", KubernetesAvailable: &k8sFalse}
	if agentNeedsColdStartReobserve(linuxAgent) {
		t.Fatal("non-kubernetes linux agent must not schedule cold-start K8s re-observe")
	}
}

func TestBoundTargetManifestTruncatesPerKind(t *testing.T) {
	manifest := agentserver.TargetManifest{Target: agentserver.TargetManifestTarget{Cluster: "ops", Instance: "left"}, Revision: 1}
	for i := 0; i < 3000; i++ {
		manifest.Resources = append(manifest.Resources,
			agentserver.TargetManifestResource{Ref: "machine/m-000000", Kind: "machine", Name: "m-000000-with-a-long-descriptive-name", State: "discovered", Source: []string{"observed"}},
			agentserver.TargetManifestResource{Ref: "site/s-000000", Kind: "site", Name: "s-000000-with-a-long-descriptive-name", State: "discovered", Source: []string{"observed"}},
		)
	}
	if err := boundTargetManifest(&manifest); err != nil {
		t.Fatal(err)
	}
	if !manifest.Truncated {
		t.Fatal("oversized manifest must be marked truncated")
	}
	counts := map[string]int{}
	for _, r := range manifest.Resources {
		counts[r.Kind]++
	}
	if counts["machine"] != 50 || counts["site"] != 50 {
		t.Fatalf("truncated counts = %v, want 50 per kind", counts)
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(data)+160 > agentserver.TargetManifestMaxBytes {
		t.Fatalf("truncated manifest still exceeds budget: %d bytes", len(data))
	}
}

func TestReconcileAgentResourcesPublishesManifest(t *testing.T) {
	f := newMachineFixture(t)
	connected := time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC)
	available := true
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: "left", Generation: 4, ConnectedAt: connected, Mode: "kubernetes", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	agent := &GatewayAgent{Cluster: "ops", Instance: "left", Generation: 4, ConnectedAt: connected}
	snapshot := &agentserver.AgentResourceSnapshot{
		Mode:                "kubernetes",
		KubernetesAvailable: true,
		Complete:            []string{"cluster", "namespace"},
		Resources: []agentserver.AgentResourceObservation{
			{Kind: "cluster", Key: "current", Name: "ops", Identity: "id-1"},
			{Kind: "namespace", Key: "team-a", Name: "team-a", Identity: "id-2"},
		},
	}
	snapshot.Canonicalize()
	ctx := context.Background()
	first, err := f.store.ReconcileAgentResources(ctx, agent, snapshot, agentserver.AgentResourceDigest(*snapshot))
	if err != nil {
		t.Fatal(err)
	}
	manifest := first.Manifest
	if manifest.Revision != 1 || manifest.Digest == "" || manifest.Digest != manifest.ContentDigest() {
		t.Fatalf("first manifest = revision %d digest %q", manifest.Revision, manifest.Digest)
	}
	if manifest.Target.Mode != "kubernetes" || manifest.Target.KubernetesAvailable == nil || !*manifest.Target.KubernetesAvailable {
		t.Fatalf("manifest target facts not published: %+v", manifest.Target)
	}
	if len(manifest.Resources) != 2 || manifest.Counts["cluster"] != 1 || manifest.Counts["namespace"] != 1 {
		t.Fatalf("manifest resources = %+v", manifest.Resources)
	}
	again, err := f.store.ReconcileAgentResources(ctx, agent, snapshot, agentserver.AgentResourceDigest(*snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if again.Manifest.Revision != manifest.Revision || again.Manifest.Digest != manifest.Digest {
		t.Fatalf("identical observation bumped revision %d -> %d", manifest.Revision, again.Manifest.Revision)
	}
	if _, err := f.store.ReconcileAgentResources(ctx, agent, snapshot, "sha256:deadbeef"); err == nil {
		t.Fatal("digest mismatch must be rejected")
	}
	reduced := *snapshot
	reduced.Resources = reduced.Resources[:1]
	reduced.Canonicalize()
	next, err := f.store.ReconcileAgentResources(ctx, agent, &reduced, agentserver.AgentResourceDigest(reduced))
	if err != nil {
		t.Fatal(err)
	}
	if next.Manifest.Revision != manifest.Revision+1 || next.Manifest.Counts["namespace"] != 0 {
		t.Fatalf("dropped namespace did not republish: revision %d counts %v", next.Manifest.Revision, next.Manifest.Counts)
	}
}

func TestSnapshotValidAcceptsHierarchicalObservationKeys(t *testing.T) {
	// Given a snapshot carrying the database probe's slash-delimited key
	snapshot := agentserver.AgentResourceSnapshot{
		Mode: "kubernetes",
		Resources: []agentserver.AgentResourceObservation{
			{Kind: "database", Key: "team-a/mysql-svc/mysql", Name: "mysql-svc", Identity: "id-3"},
		},
	}
	// When the observation is validated
	// Then the hierarchical key is accepted while malformed keys stay rejected
	if !snapshot.Valid() {
		t.Fatal("hierarchical database key must be valid")
	}
	for _, bad := range []string{"", "/leading", "trailing/", "double//slash", "-bad-segment/x", "x/" + strings.Repeat("a", 129)} {
		if (agentserver.AgentResourceSnapshot{Mode: "kubernetes", Resources: []agentserver.AgentResourceObservation{{Kind: "database", Key: bad, Name: "mysql-svc"}}}).Valid() {
			t.Fatalf("key %q must stay invalid", bad)
		}
	}
}

func TestReconcileAgentResourcesAcceptsDatabaseObservation(t *testing.T) {
	// Given a migrated store and a snapshot with a slash-delimited database key
	f := newMachineFixture(t)
	connected := time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC)
	available := true
	if err := f.store.MarkAgentOnline(AgentStatus{Cluster: "ops", Instance: "left", Generation: 5, ConnectedAt: connected, Mode: "kubernetes", KubernetesAvailable: &available}); err != nil {
		t.Fatal(err)
	}
	agent := &GatewayAgent{Cluster: "ops", Instance: "left", Generation: 5, ConnectedAt: connected}
	snapshot := &agentserver.AgentResourceSnapshot{
		Mode:                "kubernetes",
		KubernetesAvailable: true,
		Complete:            []string{"database"},
		Resources: []agentserver.AgentResourceObservation{
			{Kind: "database", Key: "team-a/mysql-svc/mysql", Name: "mysql-svc", Identity: "id-3"},
		},
	}
	snapshot.Canonicalize()
	// When the observation is reconciled
	status, err := f.store.ReconcileAgentResources(context.Background(), agent, snapshot, agentserver.AgentResourceDigest(*snapshot))
	// Then the manifest publishes without rejecting the hierarchical key
	if err != nil {
		t.Fatal(err)
	}
	manifest := status.Manifest
	if manifest.Revision != 1 || manifest.Counts["database"] != 1 {
		t.Fatalf("database observation not published: revision %d counts %v", manifest.Revision, manifest.Counts)
	}
}
