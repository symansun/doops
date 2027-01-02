package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"runtime"
	"strings"
	"testing"
)

func TestSelfUpgradeJobManifestNodePinningAndTTL(t *testing.T) {
	plan := agentserver.SelfUpgradePlan{
		Image:      "docker.cnb.cool/l8ai/ai/doops.sh@sha256:" + strings.Repeat("a", 64),
		Repository: "docker.cnb.cool/l8ai/ai/doops.sh",
		Digest:     "sha256:" + strings.Repeat("a", 64),
		Release:    "doops-agent",
		Workload:   "doops-agent",
		Script:     agentserver.SelfUpgradePreflightScript,
		Preflight:  true,
		Phase:      "preflight",
	}

	t.Run("serviceAccount mode does not pin nodeName and sets 24h TTL", func(t *testing.T) {
		raw, err := agentserver.SelfUpgradeJobManifest("doops-self-upgrade-000000000000000000000001-preflight", "doops", agentserver.SelfUpgradePod{
			Image:              plan.Image,
			ServiceAccountName: "doops-agent",
			NodeName:           "node-disk-pressure",
		}, plan)
		if err != nil {
			t.Fatal(err)
		}
		var job struct {
			Spec struct {
				TTLSecondsAfterFinished int `json:"ttlSecondsAfterFinished"`
				Template                struct {
					Spec struct {
						NodeName     string            `json:"nodeName"`
						NodeSelector map[string]string `json:"nodeSelector"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			t.Fatal(err)
		}
		if job.Spec.Template.Spec.NodeName != "" {
			t.Fatalf("expected unpinned nodeName in serviceAccount mode, got %q", job.Spec.Template.Spec.NodeName)
		}
		if got := job.Spec.Template.Spec.NodeSelector["kubernetes.io/arch"]; got != runtime.GOARCH {
			t.Fatalf("expected default kubernetes.io/arch=%q in serviceAccount mode, got %v", runtime.GOARCH, job.Spec.Template.Spec.NodeSelector)
		}
		if job.Spec.TTLSecondsAfterFinished != 24*60*60 {
			t.Fatalf("expected ttlSecondsAfterFinished=86400, got %d", job.Spec.TTLSecondsAfterFinished)
		}
	})

	t.Run("serviceAccount mode preserves explicit nodeSelector and tolerations", func(t *testing.T) {
		raw, err := agentserver.SelfUpgradeJobManifest("doops-self-upgrade-000000000000000000000003-preflight", "doops", agentserver.SelfUpgradePod{
			Image:              plan.Image,
			ServiceAccountName: "doops-agent",
			NodeName:           "node-a",
			NodeSelector:       map[string]string{"kubernetes.io/arch": "amd64", "pool": "ops"},
			Tolerations:        []json.RawMessage{json.RawMessage(`{"operator":"Exists"}`)},
		}, plan)
		if err != nil {
			t.Fatal(err)
		}
		var job struct {
			Spec struct {
				Template struct {
					Spec struct {
						NodeName     string            `json:"nodeName"`
						NodeSelector map[string]string `json:"nodeSelector"`
						Tolerations  []json.RawMessage `json:"tolerations"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			t.Fatal(err)
		}
		if job.Spec.Template.Spec.NodeName != "" {
			t.Fatalf("expected unpinned nodeName, got %q", job.Spec.Template.Spec.NodeName)
		}
		if job.Spec.Template.Spec.NodeSelector["kubernetes.io/arch"] != "amd64" || job.Spec.Template.Spec.NodeSelector["pool"] != "ops" {
			t.Fatalf("unexpected nodeSelector: %v", job.Spec.Template.Spec.NodeSelector)
		}
		if len(job.Spec.Template.Spec.Tolerations) != 1 {
			t.Fatalf("expected 1 toleration preserved, got %d", len(job.Spec.Template.Spec.Tolerations))
		}
	})

	t.Run("mounted hostPath mode pins nodeName", func(t *testing.T) {
		raw, err := agentserver.SelfUpgradeJobManifest("doops-self-upgrade-000000000000000000000002-preflight", "doops", agentserver.SelfUpgradePod{
			Image:    plan.Image,
			NodeName: "node-a",
			Mount:    agentserver.JobVolumeMount{Name: "kube-admin", MountPath: "/root/.kube/config", ReadOnly: true},
			Volume:   json.RawMessage(`{"name":"kube-admin","hostPath":{"path":"/etc/kubernetes/admin.conf","type":"File"}}`),
		}, plan)
		if err != nil {
			t.Fatal(err)
		}
		var job struct {
			Spec struct {
				Template struct {
					Spec struct {
						NodeName string `json:"nodeName"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			t.Fatal(err)
		}
		if job.Spec.Template.Spec.NodeName != "node-a" {
			t.Fatalf("expected pinned nodeName=node-a in mounted mode, got %q", job.Spec.Template.Spec.NodeName)
		}
	})
}

func TestCheckDiskPressureBeforeUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, result, want string
		err                error
	}{
		{"healthy", selfUpgradeReadyNodeFixture, "", nil},
		{"pressure", strings.Replace(selfUpgradeReadyNodeFixture, "False", "True", 1), "node_disk_pressure", nil},
		{"query failed", "", "check node disk pressure", errors.New("forbidden")},
		{"invalid", "{", "parse nodes", nil},
		{"empty", `{"items":[]}`, "no schedulable Ready nodes", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := agentserver.UpgradeProcess{Run: func(_ context.Context, stdin, command string, args ...string) ([]byte, error) {
				if stdin != "" || command != "kubectl" || strings.Join(args, " ") != "get nodes -o json" {
					t.Fatalf("unexpected node query %q %q %v", stdin, command, args)
				}
				return []byte(tc.result), tc.err
			}}
			err := p.CheckDiskPressureBeforeUpgrade(context.Background(), agentserver.SelfUpgradePod{})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckNodesDiskPressure(t *testing.T) {
	nodesJSON := []byte(`{
		"items": [
			{
				"metadata": {"name": "node-full"},
				"spec": {"unschedulable": false},
				"status": {"conditions": [
					{"type": "Ready", "status": "True"},
					{"type": "DiskPressure", "status": "True"}
				]}
			},
			{
				"metadata": {"name": "node-healthy"},
				"spec": {"unschedulable": false},
				"status": {"conditions": [
					{"type": "Ready", "status": "True"},
					{"type": "DiskPressure", "status": "False"}
				]}
			}
		]
	}`)

	if err := agentserver.CheckNodesDiskPressure(nodesJSON, "node-full"); err == nil || !strings.Contains(err.Error(), "node_disk_pressure") {
		t.Fatalf("expected node_disk_pressure for pinned full node, got %v", err)
	}
	if err := agentserver.CheckNodesDiskPressure(nodesJSON, "node-healthy"); err != nil {
		t.Fatalf("expected pinned healthy node to pass, got %v", err)
	}
	if err := agentserver.CheckNodesDiskPressure(nodesJSON, ""); err != nil {
		t.Fatalf("expected unpinned check with one healthy node to pass, got %v", err)
	}

	allFullJSON := []byte(`{
		"items": [
			{
				"metadata": {"name": "node-a"},
				"spec": {"unschedulable": false},
				"status": {"conditions": [
					{"type": "Ready", "status": "True"},
					{"type": "DiskPressure", "status": "True"}
				]}
			},
			{
				"metadata": {"name": "node-cordoned"},
				"spec": {"unschedulable": true},
				"status": {"conditions": [
					{"type": "Ready", "status": "True"},
					{"type": "DiskPressure", "status": "False"}
				]}
			}
		]
	}`)
	if err := agentserver.CheckNodesDiskPressure(allFullJSON, ""); err == nil || !strings.Contains(err.Error(), "node_disk_pressure") {
		t.Fatalf("expected node_disk_pressure when all schedulable Ready nodes are full, got %v", err)
	}
}
