package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSelfUpgradeJobManifestNodePinningAndTTL(t *testing.T) {
	plan := selfUpgradePlan{
		image:      "docker.cnb.cool/l8ai/ai/doops.sh@sha256:" + strings.Repeat("a", 64),
		repository: "docker.cnb.cool/l8ai/ai/doops.sh",
		digest:     "sha256:" + strings.Repeat("a", 64),
		release:    "doops-agent",
		workload:   "doops-agent",
		script:     selfUpgradePreflightScript,
		preflight:  true,
		phase:      "preflight",
	}

	t.Run("serviceAccount mode does not pin nodeName and sets 24h TTL", func(t *testing.T) {
		raw, err := selfUpgradeJobManifest("doops-self-upgrade-000000000000000000000001-preflight", "doops", selfUpgradePod{
			image:              plan.image,
			serviceAccountName: "doops-agent",
			nodeName:           "node-disk-pressure",
		}, plan)
		if err != nil {
			t.Fatal(err)
		}
		var job struct {
			Spec struct {
				TTLSecondsAfterFinished int `json:"ttlSecondsAfterFinished"`
				Template                struct {
					Spec struct {
						NodeName string `json:"nodeName"`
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
		if job.Spec.TTLSecondsAfterFinished != 24*60*60 {
			t.Fatalf("expected ttlSecondsAfterFinished=86400, got %d", job.Spec.TTLSecondsAfterFinished)
		}
	})

	t.Run("mounted hostPath mode pins nodeName", func(t *testing.T) {
		raw, err := selfUpgradeJobManifest("doops-self-upgrade-000000000000000000000002-preflight", "doops", selfUpgradePod{
			image:    plan.image,
			nodeName: "node-a",
			mount:    jobVolumeMount{Name: "kube-admin", MountPath: "/root/.kube/config", ReadOnly: true},
			volume:   json.RawMessage(`{"name":"kube-admin","hostPath":{"path":"/etc/kubernetes/admin.conf","type":"File"}}`),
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

	if err := checkNodesDiskPressure(nodesJSON, "node-full"); err == nil || !strings.Contains(err.Error(), "node_disk_pressure") {
		t.Fatalf("expected node_disk_pressure for pinned full node, got %v", err)
	}
	if err := checkNodesDiskPressure(nodesJSON, "node-healthy"); err != nil {
		t.Fatalf("expected pinned healthy node to pass, got %v", err)
	}
	if err := checkNodesDiskPressure(nodesJSON, ""); err != nil {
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
	if err := checkNodesDiskPressure(allFullJSON, ""); err == nil || !strings.Contains(err.Error(), "node_disk_pressure") {
		t.Fatalf("expected node_disk_pressure when all schedulable Ready nodes are full, got %v", err)
	}
}
