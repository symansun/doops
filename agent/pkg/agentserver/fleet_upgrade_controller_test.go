package agentserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func fakeDeploymentListJSON(ns, name, cluster, instance, image string, generation int64) string {
	doc := map[string]interface{}{
		"items": []map[string]interface{}{
			fakeDeploymentObj(ns, name, cluster, instance, image, generation),
		},
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

func fakeDeploymentObj(ns, name, cluster, instance, image string, generation int64) map[string]interface{} {
	return map[string]interface{}{
		"metadata": map[string]interface{}{
			"name":       name,
			"namespace":  ns,
			"generation": generation,
		},
		"spec": map[string]interface{}{
			"replicas": 1,
			"selector": map[string]interface{}{
				"matchLabels": map[string]string{"app": name},
			},
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"containers": []map[string]interface{}{
						{
							"name":  "doops-agent",
							"image": image,
							"env": []map[string]string{
								{"name": "DOOPS_GATEWAY_CLUSTER", "value": cluster},
								{"name": "DOOPS_GATEWAY_INSTANCE", "value": instance},
							},
						},
					},
				},
			},
		},
		"status": map[string]interface{}{
			"observedGeneration":  generation,
			"replicas":            1,
			"updatedReplicas":     1,
			"readyReplicas":       1,
			"availableReplicas":   1,
			"unavailableReplicas": 0,
		},
	}
}

func fakePodsWithEvictedCorpseJSON(newImage, newDigest string) string {
	doc := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"metadata": map[string]interface{}{"name": "doops-agent-evicted-corpse", "uid": "uid-evicted"},
				"spec": map[string]interface{}{
					"nodeName": "node-low-disk",
					"containers": []map[string]interface{}{
						{"name": "doops-agent", "image": newImage},
					},
				},
				"status": map[string]interface{}{
					"phase":  "Failed",
					"reason": "Evicted",
				},
			},
			{
				"metadata": map[string]interface{}{"name": "doops-agent-healthy-1", "uid": "uid-healthy-1"},
				"spec": map[string]interface{}{
					"nodeName": "node-healthy",
					"containers": []map[string]interface{}{
						{"name": "doops-agent", "image": newImage},
					},
				},
				"status": map[string]interface{}{
					"phase": "Running",
					"conditions": []map[string]string{
						{"type": "Ready", "status": "True"},
					},
					"containerStatuses": []map[string]interface{}{
						{
							"name":    "doops-agent",
							"ready":   true,
							"imageID": "containerd://" + newImage + "@" + newDigest,
						},
					},
				},
			},
		},
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

func TestUpgradeControllerAutoDiscoverApplyAndVerifyIgnoresEvictedPods(t *testing.T) {
	oldImage := "registry.internal.example/worker-a/doops.sh@sha256:" + strings.Repeat("1", 64)
	newDigest := "sha256:" + strings.Repeat("2", 64)
	newImage := "registry.internal.example/worker-a/doops.sh@" + newDigest
	newCommit := strings.Repeat("a", 40)

	currentImage := oldImage
	var backupWritten, receiptWritten, patched bool
	var patchPayload string

	runner := upgradeControllerRunner{
		now:  func() time.Time { return time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC) },
		wait: func(context.Context, time.Duration) error { return nil },
		run: func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "get deployments -A"):
				return []byte(fakeDeploymentListJSON("worker-a", "doops-agent-worker-a", "prod-cluster", "worker-a", currentImage, 2)), nil
			case strings.Contains(joined, "auth can-i patch deployments.apps"):
				return []byte("yes\n"), nil
			case strings.Contains(joined, "apply -f -"):
				if strings.Contains(stdin, "doops-delegate-backup-doops-agent-worker-a") {
					if patched {
						t.Fatalf("backup must be written before deployment patch")
					}
					backupWritten = true
				}
				if strings.Contains(stdin, delegateUpgradeReceiptPrefix) {
					receiptWritten = true
				}
				return []byte("configmap/applied"), nil
			case strings.Contains(joined, "patch deployment doops-agent-worker-a"):
				patched = true
				patchPayload = args[len(args)-1]
				currentImage = newImage
				return []byte("deployment.apps/doops-agent-worker-a patched"), nil
			case strings.Contains(joined, "rollout status deployment/doops-agent-worker-a"):
				return []byte("successfully rolled out"), nil
			case strings.Contains(joined, "get deployment doops-agent-worker-a"):
				raw, _ := json.Marshal(fakeDeploymentObj("worker-a", "doops-agent-worker-a", "prod-cluster", "worker-a", currentImage, 3))
				return raw, nil
			case strings.Contains(joined, "get pods -l"):
				return []byte(fakePodsWithEvictedCorpseJSON(currentImage, newDigest)), nil
			case strings.Contains(joined, "/app/doops-agent -version"):
				return []byte("2026/12/16 02:50:02 memory soft limit applied: 1638 MiB (source=cgroup-v1)\nrelease=v0.3.222 commit=" + newCommit + "\n"), nil
			case strings.Contains(joined, "/health/ready"):
				return []byte("ready"), nil
			default:
				return nil, fmt.Errorf("unexpected command: %s", joined)
			}
		},
	}

	receipt, err := executeUpgradeController(context.Background(), upgradeControllerOptions{
		Action:           "apply",
		Cluster:          "prod-cluster",
		Instance:         "worker-a",
		ReceiptNamespace: "doops",
		Image:            newImage,
		ExpectedCommit:   newCommit,
		OperationID:      "op-test-1",
		JobName:          "doops-delegate-upg-1234567890abcdef1234-apply",
	}, runner)
	if err != nil {
		t.Fatalf("executeUpgradeController failed: %v", err)
	}
	if !backupWritten || !patched || !receiptWritten {
		t.Fatalf("expected backup=%v patched=%v receipt=%v all true", backupWritten, patched, receiptWritten)
	}
	if !strings.Contains(patchPayload, `"maxUnavailable":0`) || !strings.Contains(patchPayload, `"maxSurge":1`) {
		t.Fatalf("expected RollingUpdate maxUnavailable=0, maxSurge=1 in patch, got %s", patchPayload)
	}
	if receipt.Outcome != "succeeded" || receipt.VerifiedCommit != newCommit || receipt.VerifiedVersion != "v0.3.222" {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	if receipt.Namespace != "worker-a" || receipt.Workload != "doops-agent-worker-a" {
		t.Fatalf("auto-discovery mismatch: %+v", receipt)
	}
}

func TestUpgradeControllerAutoRollsBackOnCommitMismatch(t *testing.T) {
	oldDigest := "sha256:" + strings.Repeat("1", 64)
	oldImage := "repo.example/doops@" + oldDigest
	newDigest := "sha256:" + strings.Repeat("2", 64)
	newImage := "repo.example/doops@" + newDigest
	expectedCommit := strings.Repeat("a", 40)
	wrongCommit := strings.Repeat("b", 40)

	currentImage := oldImage
	patchImages := []string{}

	runner := upgradeControllerRunner{
		now:  func() time.Time { return time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC) },
		wait: func(context.Context, time.Duration) error { return nil },
		run: func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "get deployment doops-agent"):
				raw, _ := json.Marshal(fakeDeploymentObj("worker-b", "doops-agent", "prod-cluster", "worker-b", currentImage, 4))
				return raw, nil
			case strings.Contains(joined, "auth can-i patch deployments.apps"):
				return []byte("yes\n"), nil
			case strings.Contains(joined, "apply -f -"):
				return []byte("ok"), nil
			case strings.Contains(joined, "patch deployment doops-agent"):
				payload := args[len(args)-1]
				if strings.Contains(payload, newImage) {
					currentImage = newImage
					patchImages = append(patchImages, newImage)
				} else if strings.Contains(payload, oldImage) {
					currentImage = oldImage
					patchImages = append(patchImages, oldImage)
				}
				return []byte("patched"), nil
			case strings.Contains(joined, "rollout status deployment/doops-agent"):
				return []byte("ok"), nil
			case strings.Contains(joined, "get pods -l"):
				d := newDigest
				if currentImage == oldImage {
					d = oldDigest
				}
				return []byte(fakePodsWithEvictedCorpseJSON(currentImage, d)), nil
			case strings.Contains(joined, "/app/doops-agent -version"):
				return []byte("release=v0.3.218 commit=" + wrongCommit + "\n"), nil
			case strings.Contains(joined, "/health/ready"):
				return []byte("ready"), nil
			default:
				return nil, fmt.Errorf("unexpected command: %s", joined)
			}
		},
	}

	receipt, err := executeUpgradeController(context.Background(), upgradeControllerOptions{
		Action:           "apply",
		Cluster:          "prod-cluster",
		Instance:         "worker-b",
		TargetNamespace:  "worker-b",
		TargetWorkload:   "doops-agent",
		ReceiptNamespace: "doops",
		Image:            newImage,
		ExpectedCommit:   expectedCommit,
		OperationID:      "op-rb-1",
	}, runner)
	if err == nil {
		t.Fatalf("expected commit mismatch error, got nil")
	}
	if len(patchImages) != 2 || patchImages[0] != newImage || patchImages[1] != oldImage {
		t.Fatalf("expected apply then automatic rollback patch sequence, got %v", patchImages)
	}
	if receipt.Outcome != "failed" || receipt.RollbackOutcome != "succeeded" || receipt.Category != "release_commit_mismatch" {
		t.Fatalf("unexpected rollback receipt: %+v", receipt)
	}
}

func TestDelegateMirrorSyncAndCandidateJobManifest(t *testing.T) {
	digest := "sha256:" + strings.Repeat("c", 64)
	src := "docker.cnb.cool/l8ai/ai/doops.sh@" + digest
	dst := "registry.internal.example/worker-a/doops.sh@" + digest

	var copied bool
	inspectCalls := 0
	proc := UpgradeProcess{
		Namespace: "doops",
		Hostname:  "doops-agent-admin-pod",
		Run: func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
			joined := name + " " + strings.Join(args, " ")
			if strings.Contains(joined, "get pod doops-agent-admin-pod") {
				return nil, fmt.Errorf("not found")
			}
			if strings.HasPrefix(joined, "skopeo inspect") {
				inspectCalls++
				if inspectCalls == 1 {
					return nil, fmt.Errorf("manifest unknown")
				}
				return []byte(`{"schemaVersion":2}`), nil
			}
			if strings.HasPrefix(joined, "skopeo copy") {
				if !strings.Contains(joined, "--all") || !strings.Contains(joined, "--preserve-digests") {
					t.Fatalf("expected --all --preserve-digests in skopeo copy: %s", joined)
				}
				if !strings.Contains(joined, "docker://registry.internal.example/worker-a/doops.sh:v0.3.221") {
					t.Fatalf("expected tagged destination ref in skopeo copy: %s", joined)
				}
				copied = true
				return []byte("copied"), nil
			}
			return nil, fmt.Errorf("unexpected cmd: %s", joined)
		},
	}

	res, err := runDelegateUpgrade(context.Background(), delegateUpgradeParams{
		Action:        "mirror_sync",
		TargetVersion: "v0.3.221",
		SourceImage:   src,
		DestImage:     dst,
	}, proc)
	if err != nil {
		t.Fatalf("mirror_sync failed: %v", err)
	}
	if !copied || inspectCalls != 2 || res.Outcome != "synced" {
		t.Fatalf("expected synced with pre/post inspect, got copied=%v inspectCalls=%d res=%+v", copied, inspectCalls, res)
	}

	// Verify delegate Job manifest inherits nodeSelector/tolerations/affinity and runs
	// controller from source_image while passing mirrored --image to upgrade-run.
	manifest, err := buildDelegateUpgradeJobManifest(
		"doops-delegate-upg-1234567890abcdef1234-apply",
		"doops",
		SelfUpgradePod{
			Image:              "old/image@sha256:" + strings.Repeat("1", 64),
			ServiceAccountName: "doops-admin",
			nodeSelector:       map[string]string{"kubernetes.io/arch": "amd64"},
			tolerations:        []json.RawMessage{json.RawMessage(`{"key":"pool-taint","operator":"Equal","value":"p1","effect":"NoSchedule"}`)},
			affinity:           json.RawMessage(`{"nodeAffinity":{}}`),
		},
		src,
		[]string{"/app/doops-agent", "upgrade-run", "--action", "apply", "--image", dst},
		delegateUpgradeParams{OperationID: "op-1", Phase: "apply", TargetCluster: "prod-cluster", TargetInstance: "worker-a", Image: dst, SourceImage: src},
		discoveredAgentDeployment{Namespace: "worker-a", Workload: "doops-agent"},
	)
	if err != nil {
		t.Fatalf("buildDelegateUpgradeJobManifest: %v", err)
	}
	text := string(manifest)
	for _, want := range []string{src, dst, `"upgrade-run"`, `"privileged":false`, `"pool-taint"`, `"kubernetes.io/arch":"amd64"`, `"nodeAffinity"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("delegate job manifest missing %s: %s", want, text)
		}
	}
}

func TestSelfUpgradeScriptFiltersEvictedPods(t *testing.T) {
	for _, marker := range []string{
		`not in ("Failed", "Succeeded")`,
		`!= "Evicted"`,
	} {
		if !strings.Contains(selfUpgradeDeploymentVerifier, marker) {
			t.Fatalf("selfUpgradeDeploymentVerifier missing evicted/failed pod filter %s", marker)
		}
		if !strings.Contains(SelfUpgradeApplyChecks, marker) {
			t.Fatalf("selfUpgradeApplyChecks missing evicted/failed pod filter %s", marker)
		}
	}
}
