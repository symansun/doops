package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	buildrelease "github.com/user/doops/protocol/release"
)

const (
	delegateUpgradeLabelKey      = "app.kubernetes.io/name"
	delegateUpgradeLabelValue    = "doops-delegate-upgrade"
	delegateUpgradeReceiptPrefix = "doops-delegate-receipt-"
	delegateUpgradeBackupPrefix  = "doops-delegate-backup-"
)

var (
	upgradeVersionLineRe = regexp.MustCompile(`(?m)^release=(\S+)\s+commit=([0-9a-f]{40})$`)
	upgradeDigestRe      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// upgradeControllerOptions configures one invocation of `doops-agent upgrade-run`.
type upgradeControllerOptions struct {
	Action           string
	Cluster          string
	Instance         string
	TargetNamespace  string
	TargetWorkload   string
	ReceiptNamespace string
	Image            string
	ExpectedCommit   string
	OperationID      string
	JobName          string
	RolloutTimeout   time.Duration
}

// upgradeControllerBackup is stored in ConfigMap doops-delegate-backup-<workload>
// inside the target namespace before any Deployment mutation occurs.
type upgradeControllerBackup struct {
	SchemaVersion int    `json:"schema_version"`
	Cluster       string `json:"cluster"`
	Instance      string `json:"instance"`
	Namespace     string `json:"namespace"`
	Workload      string `json:"workload"`
	PreviousImage string `json:"previous_image"`
	PreviousPod   string `json:"previous_pod,omitempty"`
	PreviousNode  string `json:"previous_node,omitempty"`
	OperationID   string `json:"operation_id"`
	BackedUpAt    string `json:"backed_up_at"`
}

// upgradeControllerReceipt is persisted to ConfigMap doops-delegate-receipt-<hash>
// so Gateway/Delegate can observe terminal outcomes independently of Job logs.
type upgradeControllerReceipt struct {
	SchemaVersion   int    `json:"schema_version"`
	OperationID     string `json:"operation_id"`
	Job             string `json:"job"`
	Action          string `json:"action"`
	Cluster         string `json:"cluster"`
	Instance        string `json:"instance"`
	Namespace       string `json:"namespace"`
	Workload        string `json:"workload"`
	Image           string `json:"image,omitempty"`
	PreviousImage   string `json:"previous_image,omitempty"`
	ExpectedCommit  string `json:"expected_commit,omitempty"`
	VerifiedCommit  string `json:"verified_commit,omitempty"`
	VerifiedVersion string `json:"verified_version,omitempty"`
	VerifiedPodUID  string `json:"verified_pod_uid,omitempty"`
	VerifiedNode    string `json:"verified_node,omitempty"`
	VerifiedDigest  string `json:"verified_digest,omitempty"`
	Outcome         string `json:"outcome"`
	Category        string `json:"category,omitempty"`
	Message         string `json:"message,omitempty"`
	RollbackOutcome string `json:"rollback_outcome,omitempty"`
	FinishedAt      string `json:"finished_at"`
}

type upgradeControllerRunner struct {
	run  upgradeExec
	now  func() time.Time
	wait func(ctx context.Context, d time.Duration) error
}

func defaultUpgradeControllerRunner() upgradeControllerRunner {
	return upgradeControllerRunner{
		run: defaultUpgradeExec,
		now: func() time.Time { return time.Now().UTC() },
		wait: func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
}

// RunUpgradeController executes `doops-agent upgrade-run` inside an isolated
// candidate-image Job container. It never runs inside the target Agent's own
// live serving process.
func RunUpgradeController(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("upgrade-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts upgradeControllerOptions
	fs.StringVar(&opts.Action, "action", "apply", "Upgrade action: preflight, apply, or rollback")
	fs.StringVar(&opts.Cluster, "cluster", "", "Target agent cluster")
	fs.StringVar(&opts.Instance, "instance", "", "Target agent instance")
	fs.StringVar(&opts.TargetNamespace, "namespace", "", "Target deployment namespace (optional; auto-discovered if empty)")
	fs.StringVar(&opts.TargetWorkload, "workload", "", "Target deployment name (optional; auto-discovered if empty)")
	fs.StringVar(&opts.ReceiptNamespace, "receipt-namespace", "", "Namespace where operation receipt ConfigMap is written")
	fs.StringVar(&opts.Image, "image", "", "Target container image (repository@sha256:... or repository:tag)")
	fs.StringVar(&opts.ExpectedCommit, "expected-commit", "", "Expected 40-char git release commit")
	fs.StringVar(&opts.OperationID, "operation-id", "", "Upgrade operation identifier")
	fs.StringVar(&opts.JobName, "job", "", "Controller Job name")
	fs.DurationVar(&opts.RolloutTimeout, "rollout-timeout", 240*time.Second, "Timeout waiting for Deployment rollout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}
	if err := prepareUpgradeControllerKubeconfig(ctx); err != nil {
		return fmt.Errorf("category=kubeconfig_unavailable %w", err)
	}
	receipt, err := executeUpgradeController(ctx, opts, defaultUpgradeControllerRunner())
	if encoded, encErr := json.Marshal(receipt); encErr == nil {
		_, _ = fmt.Fprintln(stdout, string(encoded))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "category=%s %v\n", FirstNonEmptyString(receipt.Category, "upgrade_controller_failed"), err)
		return err
	}
	return nil
}

func prepareUpgradeControllerKubeconfig(ctx context.Context) error {
	sourceMode := strings.TrimSpace(os.Getenv("DOOPS_UPGRADE_KUBECONFIG_SOURCE"))
	targetPath := "/tmp/doops-upgrade-kubeconfig"
	if sourceMode == "serviceAccount" {
		if _, err := os.Stat("/app/configure_kubeconfig.py"); err == nil && strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != "" {
			port := FirstNonEmptyString(strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")), "443")
			out, err := exec.CommandContext(ctx, "python3", "/app/configure_kubeconfig.py", "--service-account", targetPath, os.Getenv("KUBERNETES_SERVICE_HOST"), port).CombinedOutput()
			if err != nil {
				return commandError("configure service account kubeconfig", out, err)
			}
			return os.Setenv("KUBECONFIG", targetPath)
		}
		// Standard in-cluster kubectl auth works automatically when KUBECONFIG is unset.
		return os.Unsetenv("KUBECONFIG")
	}
	mounted := FirstNonEmptyString(strings.TrimSpace(os.Getenv("KUBECONFIG")), "/root/.kube/config")
	if _, err := os.Stat(mounted); err != nil {
		if _, saErr := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token"); saErr == nil {
			return os.Unsetenv("KUBECONFIG")
		}
		return fmt.Errorf("mounted kubeconfig %s is missing: %w", mounted, err)
	}
	if _, err := os.Stat("/app/configure_kubeconfig.py"); err == nil && strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != "" {
		port := FirstNonEmptyString(strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")), "443")
		out, err := exec.CommandContext(ctx, "python3", "/app/configure_kubeconfig.py", mounted, targetPath, os.Getenv("KUBERNETES_SERVICE_HOST"), port).CombinedOutput()
		if err != nil {
			return commandError("configure mounted kubeconfig", out, err)
		}
		return os.Setenv("KUBECONFIG", targetPath)
	}
	raw, err := os.ReadFile(mounted)
	if err != nil {
		return err
	}
	if err := os.WriteFile(targetPath, raw, 0600); err != nil {
		return err
	}
	return os.Setenv("KUBECONFIG", targetPath)
}

func delegateUpgradeReceiptConfigMapName(operationID, action string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(operationID) + ":" + strings.TrimSpace(action)))
	return delegateUpgradeReceiptPrefix + hex.EncodeToString(sum[:])[:24]
}

func delegateUpgradeBackupConfigMapName(workload string) string {
	clean := strings.ToLower(strings.TrimSpace(workload))
	name := delegateUpgradeBackupPrefix + clean
	if len(name) > 63 {
		sum := sha256.Sum256([]byte(clean))
		name = delegateUpgradeBackupPrefix + hex.EncodeToString(sum[:])[:20]
	}
	return name
}

type discoveredAgentDeployment struct {
	Namespace        string
	Workload         string
	CurrentImage     string
	Selector         map[string]string
	ImagePullSecrets []string
	HelmRelease      string
	Replicas         int
	Generation       int64
}

func validateUpgradeControllerOptions(opts upgradeControllerOptions) error {
	switch opts.Action {
	case "preflight", "apply", "rollback":
	default:
		return fmt.Errorf("unsupported action %q", opts.Action)
	}
	if strings.TrimSpace(opts.Cluster) == "" || strings.TrimSpace(opts.Instance) == "" {
		return fmt.Errorf("cluster and instance are required")
	}
	if !upgradeOperationPattern.MatchString(strings.TrimSpace(opts.OperationID)) {
		return fmt.Errorf("operation-id is required")
	}
	if opts.TargetNamespace != "" {
		if err := ValidateK8sName("namespace", opts.TargetNamespace, 63); err != nil {
			return err
		}
	}
	if opts.TargetWorkload != "" {
		if err := ValidateK8sName("workload", strings.TrimPrefix(opts.TargetWorkload, "deployment/"), 63); err != nil {
			return err
		}
	}
	if opts.Action == "preflight" || opts.Action == "apply" {
		if _, _, _, err := ParseUpgradeImage(opts.Image); err != nil {
			return err
		}
		if !buildrelease.ValidCommit(opts.ExpectedCommit) {
			return fmt.Errorf("expected-commit must be a 40-char lowercase commit SHA")
		}
	}
	return nil
}

func executeUpgradeController(ctx context.Context, opts upgradeControllerOptions, runner upgradeControllerRunner) (upgradeControllerReceipt, error) {
	if runner.run == nil {
		runner.run = defaultUpgradeExec
	}
	if runner.now == nil {
		runner.now = func() time.Time { return time.Now().UTC() }
	}
	if runner.wait == nil {
		runner.wait = defaultUpgradeControllerRunner().wait
	}
	if opts.RolloutTimeout <= 0 {
		opts.RolloutTimeout = 240 * time.Second
	}
	opts.TargetWorkload = strings.TrimPrefix(strings.TrimSpace(opts.TargetWorkload), "deployment/")
	opts.TargetNamespace = strings.TrimSpace(opts.TargetNamespace)
	opts.ReceiptNamespace = strings.TrimSpace(opts.ReceiptNamespace)
	opts.Image = strings.TrimSpace(opts.Image)
	opts.ExpectedCommit = strings.TrimSpace(opts.ExpectedCommit)

	receipt := upgradeControllerReceipt{
		SchemaVersion:  1,
		OperationID:    opts.OperationID,
		Job:            opts.JobName,
		Action:         opts.Action,
		Cluster:        opts.Cluster,
		Instance:       opts.Instance,
		Namespace:      opts.TargetNamespace,
		Workload:       opts.TargetWorkload,
		Image:          opts.Image,
		ExpectedCommit: opts.ExpectedCommit,
		Outcome:        "failed",
	}

	writeReceipt := func(r *upgradeControllerReceipt) {
		r.FinishedAt = runner.now().Format(time.RFC3339Nano)
		receiptNS := FirstNonEmptyString(opts.ReceiptNamespace, r.Namespace)
		if receiptNS == "" || r.OperationID == "" {
			return
		}
		if writeErr := writeControllerConfigMapJSON(ctx, runner, receiptNS, delegateUpgradeReceiptConfigMapName(r.OperationID, r.Action), map[string]string{
			delegateUpgradeLabelKey: delegateUpgradeLabelValue,
		}, r); writeErr != nil {
			fmt.Fprintf(os.Stderr, "warning: persist delegate upgrade receipt failed: %v\n", writeErr)
		}
	}

	fail := func(category string, err error) (upgradeControllerReceipt, error) {
		receipt.Outcome = "failed"
		receipt.Category = category
		receipt.Message = RedactSecretText(err.Error())
		writeReceipt(&receipt)
		return receipt, err
	}

	if err := validateUpgradeControllerOptions(opts); err != nil {
		return fail("invalid_upgrade_request", err)
	}

	discovered, err := discoverTargetAgentDeployment(ctx, runner, opts.Cluster, opts.Instance, opts.TargetNamespace, opts.TargetWorkload)
	if err != nil {
		return fail("target_deployment_not_found", err)
	}
	receipt.Namespace = discovered.Namespace
	receipt.Workload = discovered.Workload
	receipt.PreviousImage = discovered.CurrentImage

	switch opts.Action {
	case "preflight":
		if err := checkDeploymentPatchPermission(ctx, runner, discovered.Namespace); err != nil {
			return fail("upgrade_rbac_denied", err)
		}
		receipt.Outcome = "succeeded"
		receipt.Message = fmt.Sprintf("preflight passed for %s/%s (%s/%s)", opts.Cluster, opts.Instance, discovered.Namespace, discovered.Workload)
		writeReceipt(&receipt)
		return receipt, nil

	case "rollback":
		backup, err := readControllerBackupConfigMap(ctx, runner, discovered.Namespace, discovered.Workload)
		if err != nil {
			return fail("rollback_backup_missing", err)
		}
		if backup.Cluster != opts.Cluster || backup.Instance != opts.Instance || backup.PreviousImage == "" {
			return fail("rollback_backup_invalid", fmt.Errorf("backup identity mismatch for %s/%s", opts.Cluster, opts.Instance))
		}
		receipt.Image = backup.PreviousImage
		if err := patchDeploymentImageAndStrategy(ctx, runner, discovered.Namespace, discovered.Workload, backup.PreviousImage); err != nil {
			return fail("rollback_patch_failed", err)
		}
		if err := waitForRolloutStatus(ctx, runner, discovered.Namespace, discovered.Workload, opts.RolloutTimeout); err != nil {
			return fail("rollback_rollout_failed", err)
		}
		verified, err := verifyRolledOutAgentDeployment(ctx, runner, discovered.Namespace, discovered.Workload, backup.PreviousImage, "", opts.RolloutTimeout)
		if err != nil {
			return fail("rollback_verification_failed", err)
		}
		receipt.Outcome = "succeeded"
		receipt.VerifiedPodUID = verified.PodUID
		receipt.VerifiedNode = verified.Node
		receipt.VerifiedDigest = verified.RuntimeDigest
		receipt.VerifiedCommit = verified.ReleaseCommit
		receipt.VerifiedVersion = verified.ReleaseVersion
		receipt.Message = fmt.Sprintf("rolled back %s/%s to %s", discovered.Namespace, discovered.Workload, backup.PreviousImage)
		writeReceipt(&receipt)
		return receipt, nil

	case "apply":
		if err := checkDeploymentPatchPermission(ctx, runner, discovered.Namespace); err != nil {
			return fail("upgrade_rbac_denied", err)
		}
		// Rule 1: Back up current running Deployment image before mutating.
		backup := upgradeControllerBackup{
			SchemaVersion: 1,
			Cluster:       opts.Cluster,
			Instance:      opts.Instance,
			Namespace:     discovered.Namespace,
			Workload:      discovered.Workload,
			PreviousImage: discovered.CurrentImage,
			OperationID:   opts.OperationID,
			BackedUpAt:    runner.now().Format(time.RFC3339Nano),
		}
		if err := writeControllerConfigMapJSON(ctx, runner, discovered.Namespace, delegateUpgradeBackupConfigMapName(discovered.Workload), map[string]string{
			delegateUpgradeLabelKey: delegateUpgradeLabelValue,
		}, backup); err != nil {
			return fail("backup_write_failed", err)
		}

		// Rule 2: Mutate Deployment image with RollingUpdate maxUnavailable=0, maxSurge=1.
		if err := patchDeploymentImageAndStrategy(ctx, runner, discovered.Namespace, discovered.Workload, opts.Image); err != nil {
			return fail("deployment_patch_failed", err)
		}

		// Rule 2b: Wait for native rollout + verify live non-evicted Ready Pod digest & release_commit.
		verifyErr := waitForRolloutStatus(ctx, runner, discovered.Namespace, discovered.Workload, opts.RolloutTimeout)
		var verified verifiedAgentPodEvidence
		if verifyErr == nil {
			verified, verifyErr = verifyRolledOutAgentDeployment(ctx, runner, discovered.Namespace, discovered.Workload, opts.Image, opts.ExpectedCommit, opts.RolloutTimeout)
		}
		if verifyErr != nil {
			// Rule 3: Automatic rollback on any verification failure.
			rbErr := rollbackDeploymentToPrevious(ctx, runner, discovered.Namespace, discovered.Workload, discovered.CurrentImage, opts.RolloutTimeout)
			if rbErr != nil {
				receipt.RollbackOutcome = "failed"
				return fail("automatic_rollback_failed", fmt.Errorf("verify failed (%v); automatic rollback also failed (%v)", verifyErr, rbErr))
			}
			receipt.RollbackOutcome = "succeeded"
			return fail(FirstNonEmptyString(SelfUpgradeFailureCategory(verifyErr.Error()), "release_verification_failed"), verifyErr)
		}

		receipt.Outcome = "succeeded"
		receipt.VerifiedPodUID = verified.PodUID
		receipt.VerifiedNode = verified.Node
		receipt.VerifiedDigest = verified.RuntimeDigest
		receipt.VerifiedCommit = verified.ReleaseCommit
		receipt.VerifiedVersion = verified.ReleaseVersion
		receipt.Message = fmt.Sprintf("upgraded %s/%s (%s/%s) to %s", opts.Cluster, opts.Instance, discovered.Namespace, discovered.Workload, opts.Image)
		writeReceipt(&receipt)
		return receipt, nil
	}
	return fail("invalid_upgrade_request", fmt.Errorf("unhandled action %q", opts.Action))
}

func checkDeploymentPatchPermission(ctx context.Context, runner upgradeControllerRunner, namespace string) error {
	out, err := runner.run(ctx, "", "kubectl", "auth", "can-i", "patch", "deployments.apps", "-n", namespace)
	text := strings.TrimSpace(strings.ToLower(string(out)))
	if err != nil || (text != "yes" && !strings.HasPrefix(text, "yes")) {
		return fmt.Errorf("kubectl lacks patch deployments permission in namespace %s: %s", namespace, strings.TrimSpace(string(out)))
	}
	return nil
}

type k8sDeploymentObject struct {
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Generation  int64             `json:"generation"`
		Annotations map[string]string `json:"annotations"`
		Labels      map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Selector struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Template struct {
			Spec struct {
				ImagePullSecrets []struct {
					Name string `json:"name"`
				} `json:"imagePullSecrets"`
				Containers []struct {
					Name  string `json:"name"`
					Image string `json:"image"`
					Env   []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration  int64 `json:"observedGeneration"`
		Replicas            int   `json:"replicas"`
		UpdatedReplicas     int   `json:"updatedReplicas"`
		ReadyReplicas       int   `json:"readyReplicas"`
		AvailableReplicas   int   `json:"availableReplicas"`
		UnavailableReplicas int   `json:"unavailableReplicas"`
	} `json:"status"`
}

func discoverTargetAgentDeployment(ctx context.Context, runner upgradeControllerRunner, cluster, instance, namespace, workload string) (discoveredAgentDeployment, error) {
	var candidates []k8sDeploymentObject
	switch {
	case namespace != "" && workload != "":
		out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "deployment", workload, "-o", "json")
		if err != nil {
			return discoveredAgentDeployment{}, commandError("get target deployment", out, err)
		}
		var doc k8sDeploymentObject
		if err := json.Unmarshal(out, &doc); err != nil {
			return discoveredAgentDeployment{}, fmt.Errorf("parse target deployment: %w", err)
		}
		candidates = append(candidates, doc)
	case namespace != "":
		out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "deployments", "-o", "json")
		if err != nil {
			return discoveredAgentDeployment{}, commandError("list namespace deployments", out, err)
		}
		var list struct {
			Items []k8sDeploymentObject `json:"items"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return discoveredAgentDeployment{}, fmt.Errorf("parse namespace deployments: %w", err)
		}
		candidates = list.Items
	default:
		out, err := runner.run(ctx, "", "kubectl", "get", "deployments", "-A", "-o", "json")
		if err != nil {
			return discoveredAgentDeployment{}, commandError("list cluster deployments", out, err)
		}
		var list struct {
			Items []k8sDeploymentObject `json:"items"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return discoveredAgentDeployment{}, fmt.Errorf("parse cluster deployments: %w", err)
		}
		candidates = list.Items
	}

	var matched []discoveredAgentDeployment
	for _, doc := range candidates {
		if workload != "" && doc.Metadata.Name != workload {
			continue
		}
		for _, c := range doc.Spec.Template.Spec.Containers {
			if c.Name != selfUpgradeContainer {
				continue
			}
			var envCluster, envInstance string
			for _, e := range c.Env {
				switch e.Name {
				case "DOOPS_GATEWAY_CLUSTER":
					envCluster = strings.TrimSpace(e.Value)
				case "DOOPS_GATEWAY_INSTANCE":
					envInstance = strings.TrimSpace(e.Value)
				}
			}
			if envCluster != cluster || envInstance != instance {
				continue
			}
			pullSecrets := make([]string, 0, len(doc.Spec.Template.Spec.ImagePullSecrets))
			for _, ps := range doc.Spec.Template.Spec.ImagePullSecrets {
				if name := strings.TrimSpace(ps.Name); name != "" {
					pullSecrets = append(pullSecrets, name)
				}
			}
			replicas := 1
			if doc.Spec.Replicas != nil {
				replicas = *doc.Spec.Replicas
			}
			helmRelease := strings.TrimSpace(doc.Metadata.Annotations["meta.helm.sh/release-name"])
			if helmRelease == "" {
				helmRelease = strings.TrimSpace(doc.Metadata.Labels["app.kubernetes.io/instance"])
			}
			ns := FirstNonEmptyString(doc.Metadata.Namespace, namespace)
			matched = append(matched, discoveredAgentDeployment{
				Namespace:        ns,
				Workload:         doc.Metadata.Name,
				CurrentImage:     strings.TrimSpace(c.Image),
				Selector:         doc.Spec.Selector.MatchLabels,
				ImagePullSecrets: pullSecrets,
				HelmRelease:      helmRelease,
				Replicas:         replicas,
				Generation:       doc.Metadata.Generation,
			})
		}
	}
	if len(matched) == 0 {
		return discoveredAgentDeployment{}, fmt.Errorf("no Deployment found with container %s for %s/%s", selfUpgradeContainer, cluster, instance)
	}
	if len(matched) > 1 {
		names := make([]string, 0, len(matched))
		for _, m := range matched {
			names = append(names, m.Namespace+"/"+m.Workload)
		}
		sort.Strings(names)
		return discoveredAgentDeployment{}, fmt.Errorf("multiple Deployments match %s/%s (%s); specify namespace/workload explicitly", cluster, instance, strings.Join(names, ", "))
	}
	return matched[0], nil
}

func patchDeploymentImageAndStrategy(ctx context.Context, runner upgradeControllerRunner, namespace, workload, image string) error {
	patchDoc := map[string]interface{}{
		"spec": map[string]interface{}{
			"strategy": map[string]interface{}{
				"type": "RollingUpdate",
				"rollingUpdate": map[string]interface{}{
					"maxUnavailable": 0,
					"maxSurge":       1,
				},
			},
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"containers": []map[string]interface{}{
						{
							"name":  selfUpgradeContainer,
							"image": image,
						},
					},
				},
			},
		},
	}
	payload, err := json.Marshal(patchDoc)
	if err != nil {
		return err
	}
	out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "patch", "deployment", workload, "--type=strategic", "-p", string(payload))
	if err != nil {
		return commandError("patch target deployment", out, err)
	}
	return nil
}

func waitForRolloutStatus(ctx context.Context, runner upgradeControllerRunner, namespace, workload string, timeout time.Duration) error {
	secs := int(timeout.Seconds())
	if secs < 30 {
		secs = 30
	}
	out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "rollout", "status", "deployment/"+workload, fmt.Sprintf("--timeout=%ds", secs))
	if err != nil {
		return fmt.Errorf("category=rollout_timeout %w", commandError("wait deployment rollout", out, err))
	}
	return nil
}

func rollbackDeploymentToPrevious(ctx context.Context, runner upgradeControllerRunner, namespace, workload, previousImage string, timeout time.Duration) error {
	if err := patchDeploymentImageAndStrategy(ctx, runner, namespace, workload, previousImage); err != nil {
		return err
	}
	if err := waitForRolloutStatus(ctx, runner, namespace, workload, timeout); err != nil {
		return err
	}
	_, err := verifyRolledOutAgentDeployment(ctx, runner, namespace, workload, previousImage, "", timeout)
	return err
}

type verifiedAgentPodEvidence struct {
	PodName        string
	PodUID         string
	Node           string
	RuntimeDigest  string
	ReleaseVersion string
	ReleaseCommit  string
}

type k8sPodObject struct {
	Metadata struct {
		Name              string `json:"name"`
		UID               string `json:"uid"`
		DeletionTimestamp string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		NodeName   string `json:"nodeName"`
		Containers []struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Reason     string `json:"reason"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		ContainerStatuses []struct {
			Name    string `json:"name"`
			Ready   bool   `json:"ready"`
			ImageID string `json:"imageID"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func verifyRolledOutAgentDeployment(ctx context.Context, runner upgradeControllerRunner, namespace, workload, expectedImage, expectedCommit string, timeout time.Duration) (verifiedAgentPodEvidence, error) {
	deadline := runner.now().Add(timeout)
	var lastErr error
	for attempt := 0; ; attempt++ {
		ev, err := verifyRolledOutAgentDeploymentOnce(ctx, runner, namespace, workload, expectedImage, expectedCommit)
		if err == nil {
			return ev, nil
		}
		lastErr = err
		if runner.now().After(deadline) || attempt >= 12 {
			return verifiedAgentPodEvidence{}, lastErr
		}
		if waitErr := runner.wait(ctx, 3*time.Second); waitErr != nil {
			return verifiedAgentPodEvidence{}, lastErr
		}
	}
}

func verifyRolledOutAgentDeploymentOnce(ctx context.Context, runner upgradeControllerRunner, namespace, workload, expectedImage, expectedCommit string) (verifiedAgentPodEvidence, error) {
	depOut, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "deployment", workload, "-o", "json")
	if err != nil {
		return verifiedAgentPodEvidence{}, commandError("read deployment for verify", depOut, err)
	}
	var dep k8sDeploymentObject
	if err := json.Unmarshal(depOut, &dep); err != nil {
		return verifiedAgentPodEvidence{}, fmt.Errorf("parse deployment for verify: %w", err)
	}
	desired := 1
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	if desired <= 0 {
		return verifiedAgentPodEvidence{}, fmt.Errorf("deployment replicas=%d must be positive", desired)
	}
	if dep.Metadata.Generation <= 0 || dep.Status.ObservedGeneration != dep.Metadata.Generation {
		return verifiedAgentPodEvidence{}, fmt.Errorf("deployment controller has not observed generation %d", dep.Metadata.Generation)
	}
	if dep.Status.UpdatedReplicas < desired || dep.Status.ReadyReplicas < desired || dep.Status.AvailableReplicas < desired || dep.Status.UnavailableReplicas != 0 {
		return verifiedAgentPodEvidence{}, fmt.Errorf("deployment not converged (desired=%d updated=%d ready=%d available=%d unavailable=%d)",
			desired, dep.Status.UpdatedReplicas, dep.Status.ReadyReplicas, dep.Status.AvailableReplicas, dep.Status.UnavailableReplicas)
	}
	actualSpecImage := ""
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name == selfUpgradeContainer {
			actualSpecImage = strings.TrimSpace(c.Image)
			break
		}
	}
	if actualSpecImage != expectedImage {
		return verifiedAgentPodEvidence{}, fmt.Errorf("deployment container image %q != expected %q", actualSpecImage, expectedImage)
	}
	if len(dep.Spec.Selector.MatchLabels) == 0 {
		return verifiedAgentPodEvidence{}, fmt.Errorf("deployment selector.matchLabels is empty")
	}
	selectorParts := make([]string, 0, len(dep.Spec.Selector.MatchLabels))
	for k, v := range dep.Spec.Selector.MatchLabels {
		selectorParts = append(selectorParts, k+"="+v)
	}
	sort.Strings(selectorParts)
	podsOut, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "pods", "-l", strings.Join(selectorParts, ","), "-o", "json")
	if err != nil {
		return verifiedAgentPodEvidence{}, commandError("list deployment pods", podsOut, err)
	}
	var podList struct {
		Items []k8sPodObject `json:"items"`
	}
	if err := json.Unmarshal(podsOut, &podList); err != nil {
		return verifiedAgentPodEvidence{}, fmt.Errorf("parse deployment pods: %w", err)
	}

	pinnedDigest := ""
	if _, _, d, parseErr := ParseUpgradeImage(expectedImage); parseErr == nil && d != "" {
		pinnedDigest = d
	}

	var matched []k8sPodObject
	for _, pod := range podList.Items {
		// Ignore terminating, Evicted, Failed, or Succeeded corpse Pods.
		if strings.TrimSpace(pod.Metadata.DeletionTimestamp) != "" {
			continue
		}
		if pod.Status.Phase == "Failed" || pod.Status.Phase == "Succeeded" || pod.Status.Reason == "Evicted" {
			continue
		}
		podImage := ""
		for _, c := range pod.Spec.Containers {
			if c.Name == selfUpgradeContainer {
				podImage = strings.TrimSpace(c.Image)
				break
			}
		}
		if podImage != expectedImage {
			if podReady(pod) {
				return verifiedAgentPodEvidence{}, fmt.Errorf("active ready pod %s still uses image %q", pod.Metadata.Name, podImage)
			}
			continue
		}
		matched = append(matched, pod)
	}
	if len(matched) < desired {
		return verifiedAgentPodEvidence{}, fmt.Errorf("active pods matching %s = %d, want %d", expectedImage, len(matched), desired)
	}

	var firstEvidence verifiedAgentPodEvidence
	for i, pod := range matched {
		if pod.Status.Phase != "Running" || !podReady(pod) {
			return verifiedAgentPodEvidence{}, fmt.Errorf("pod %s is not Running and Ready (phase=%s)", pod.Metadata.Name, pod.Status.Phase)
		}
		var digest string
		var containerReady bool
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == selfUpgradeContainer {
				containerReady = cs.Ready
				digest = extractDigestFromImageID(cs.ImageID)
				break
			}
		}
		if !containerReady {
			return verifiedAgentPodEvidence{}, fmt.Errorf("container %s in pod %s is not ready", selfUpgradeContainer, pod.Metadata.Name)
		}
		if pinnedDigest != "" && digest != "" && digest != pinnedDigest {
			// On multi-arch manifests containerd may report the platform manifest digest
			// rather than the manifest-list digest; accept valid sha256 when spec image is pinned.
			if !upgradeDigestRe.MatchString(digest) {
				return verifiedAgentPodEvidence{}, fmt.Errorf("pod %s reported invalid imageID digest %q", pod.Metadata.Name, digest)
			}
		}
		verOut, err := runner.run(ctx, "", "kubectl", "-n", namespace, "exec", pod.Metadata.Name, "-c", selfUpgradeContainer, "--", "/app/doops-agent", "-version")
		if err != nil {
			return verifiedAgentPodEvidence{}, fmt.Errorf("category=release_probe_failed %w", commandError("probe agent version", verOut, err))
		}
		verLine := strings.TrimSpace(strings.ReplaceAll(string(verOut), "\r\n", "\n"))
		matches := upgradeVersionLineRe.FindStringSubmatch(verLine)
		if len(matches) != 3 {
			return verifiedAgentPodEvidence{}, fmt.Errorf("category=release_commit_unknown unexpected agent version output %q", verLine)
		}
		actualVersion, actualCommit := matches[1], matches[2]
		if expectedCommit != "" && actualCommit != expectedCommit {
			return verifiedAgentPodEvidence{}, fmt.Errorf("category=release_commit_mismatch pod %s reports commit %s, want %s", pod.Metadata.Name, actualCommit, expectedCommit)
		}
		if readyOut, err := runner.run(ctx, "", "kubectl", "-n", namespace, "exec", pod.Metadata.Name, "-c", selfUpgradeContainer, "--", "curl", "-fsS", "--max-time", "5", "http://127.0.0.1:42222/health/ready"); err != nil {
			return verifiedAgentPodEvidence{}, fmt.Errorf("category=release_probe_failed %w", commandError("probe agent readiness", readyOut, err))
		}
		if i == 0 {
			firstEvidence = verifiedAgentPodEvidence{
				PodName:        pod.Metadata.Name,
				PodUID:         pod.Metadata.UID,
				Node:           pod.Spec.NodeName,
				RuntimeDigest:  FirstNonEmptyString(digest, pinnedDigest),
				ReleaseVersion: actualVersion,
				ReleaseCommit:  actualCommit,
			}
		}
	}
	return firstEvidence, nil
}

func podReady(pod k8sPodObject) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == "Ready" && cond.Status == "True" {
			return true
		}
	}
	return false
}

func extractDigestFromImageID(imageID string) string {
	trimmed := strings.TrimSpace(imageID)
	if idx := strings.LastIndex(trimmed, "@"); idx >= 0 {
		candidate := trimmed[idx+1:]
		if upgradeDigestRe.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}

func writeControllerConfigMapJSON(ctx context.Context, runner upgradeControllerRunner, namespace, name string, labels map[string]string, value interface{}) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	cm := map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": namespace,
			"labels":    labels,
		},
		"data": map[string]string{
			"evidence.json": string(encoded),
		},
	}
	manifest, err := json.Marshal(cm)
	if err != nil {
		return err
	}
	out, err := runner.run(ctx, string(manifest), "kubectl", "-n", namespace, "apply", "-f", "-")
	if err != nil {
		return commandError("write configmap "+name, out, err)
	}
	return nil
}

func readControllerBackupConfigMap(ctx context.Context, runner upgradeControllerRunner, namespace, workload string) (upgradeControllerBackup, error) {
	name := delegateUpgradeBackupConfigMapName(workload)
	out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "configmap", name, "-o", "json")
	if err != nil {
		return upgradeControllerBackup{}, commandError("read backup configmap "+name, out, err)
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(out, &cm); err != nil {
		return upgradeControllerBackup{}, fmt.Errorf("parse backup configmap: %w", err)
	}
	var backup upgradeControllerBackup
	if err := json.Unmarshal([]byte(cm.Data["evidence.json"]), &backup); err != nil {
		return upgradeControllerBackup{}, fmt.Errorf("parse backup evidence: %w", err)
	}
	if backup.SchemaVersion != 1 || backup.PreviousImage == "" {
		return upgradeControllerBackup{}, errors.New("backup configmap schema is invalid")
	}
	return backup, nil
}
