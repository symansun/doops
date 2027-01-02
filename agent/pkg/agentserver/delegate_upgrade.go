package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/user/doops/protocol/api"
	buildrelease "github.com/user/doops/protocol/release"
)

const DelegateUpgradeTool = "doops_agent_delegate_upgrade"

var delegateUpgradeJobPattern = regexp.MustCompile(`^doops-delegate-upg-[a-f0-9]{20}-(preflight|apply|rollback)$`)

type delegateUpgradeParams struct {
	Action          string `json:"action"` // discover | mirror_sync | start | observe
	TargetCluster   string `json:"target_cluster"`
	TargetInstance  string `json:"target_instance"`
	TargetNamespace string `json:"target_namespace,omitempty"`
	TargetWorkload  string `json:"target_workload,omitempty"`
	TargetVersion   string `json:"target_version,omitempty"`
	Phase           string `json:"phase,omitempty"` // preflight | apply | rollback
	Image           string `json:"image,omitempty"`
	SourceImage     string `json:"source_image,omitempty"`
	DestImage       string `json:"dest_image,omitempty"`
	ExpectedCommit  string `json:"expected_commit,omitempty"`
	OperationID     string `json:"operation_id,omitempty"`
	JobName         string `json:"job,omitempty"`
	JobNamespace    string `json:"job_namespace,omitempty"`
	RolloutTimeout  int    `json:"rollout_timeout_sec,omitempty"`
}

type DelegateUpgradeResult struct {
	Action           string                    `json:"action"`
	Outcome          string                    `json:"outcome"`
	Found            bool                      `json:"found,omitempty"`
	Namespace        string                    `json:"namespace,omitempty"`
	Workload         string                    `json:"workload,omitempty"`
	CurrentImage     string                    `json:"current_image,omitempty"`
	HelmRelease      string                    `json:"helm_release,omitempty"`
	ImagePullSecrets []string                  `json:"image_pull_secrets,omitempty"`
	Job              string                    `json:"job,omitempty"`
	JobNamespace     string                    `json:"job_namespace,omitempty"`
	Phase            string                    `json:"phase,omitempty"`
	SourceImage      string                    `json:"source_image,omitempty"`
	DestImage        string                    `json:"dest_image,omitempty"`
	Receipt          *upgradeControllerReceipt `json:"receipt,omitempty"`
	LogsTail         string                    `json:"logs_tail,omitempty"`
	Message          string                    `json:"message,omitempty"`
}

// handleToolDelegateUpgrade executes Gateway-initiated cluster-delegate upgrade
// primitives (discover, mirror_sync, start candidate-image Job, observe).
// Kept as a standalone function so *Gateway stays below its method ceiling.
func handleToolDelegateUpgrade(_ *Gateway, inv ToolInvocation) {
	var args delegateUpgradeParams
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		inv.WriteJSON(BuildErrorResponse(inv.ReqID, -32602, "invalid delegate upgrade params"))
		return
	}
	res, err := runDelegateUpgrade(inv.Ctx, args, currentUpgradeProcess())
	fields := delegateUpgradeResultMap(res)
	if err != nil {
		inv.WriteJSON(buildStructuredToolError(inv.ReqID, RedactSecretText(err.Error()), fields))
		return
	}
	encoded, _ := json.Marshal(res)
	inv.WriteJSON(BuildStructuredSuccessResponse(inv.ReqID, string(encoded), fields))
}

func delegateUpgradeResultMap(res DelegateUpgradeResult) map[string]interface{} {
	raw, err := json.Marshal(res)
	if err != nil {
		return map[string]interface{}{"action": res.Action, "outcome": res.Outcome}
	}
	var out map[string]interface{}
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]interface{}{"action": res.Action, "outcome": res.Outcome}
	}
	return out
}

func buildStructuredToolError(reqID interface{}, message string, data map[string]interface{}) api.JSONRPCResponse {
	resp := BuildStructuredSuccessResponse(reqID, message, data)
	if resultMap, ok := resp.Result.(map[string]interface{}); ok {
		resultMap["isError"] = true
	}
	return resp
}

func runDelegateUpgrade(ctx context.Context, args delegateUpgradeParams, proc UpgradeProcess) (DelegateUpgradeResult, error) {
	action := strings.TrimSpace(args.Action)
	runner := upgradeControllerRunner{
		run: func(rctx context.Context, stdin, name string, a ...string) ([]byte, error) {
			return proc.command(rctx, stdin, name, a...)
		},
	}
	res := DelegateUpgradeResult{Action: action, Outcome: "failed"}

	switch action {
	case "discover":
		if strings.TrimSpace(args.TargetCluster) == "" || strings.TrimSpace(args.TargetInstance) == "" {
			return res, fmt.Errorf("target_cluster and target_instance are required")
		}
		found, err := discoverTargetAgentDeployment(ctx, runner, strings.TrimSpace(args.TargetCluster), strings.TrimSpace(args.TargetInstance), strings.TrimSpace(args.TargetNamespace), strings.TrimSpace(args.TargetWorkload))
		if err != nil {
			res.Found = false
			res.Outcome = "not_found"
			res.Message = err.Error()
			return res, nil
		}
		res.Outcome = "succeeded"
		res.Found = true
		res.Namespace = found.Namespace
		res.Workload = found.Workload
		res.CurrentImage = found.CurrentImage
		res.HelmRelease = found.HelmRelease
		res.ImagePullSecrets = found.ImagePullSecrets
		return res, nil

	case "mirror_sync":
		return runDelegateMirrorSync(ctx, args, proc, runner)

	case "start":
		return runDelegateUpgradeStart(ctx, args, proc, runner)

	case "observe":
		return runDelegateUpgradeObserve(ctx, args, proc, runner)

	default:
		return res, fmt.Errorf("unsupported delegate upgrade action %q", action)
	}
}

func runDelegateMirrorSync(ctx context.Context, args delegateUpgradeParams, proc UpgradeProcess, runner upgradeControllerRunner) (DelegateUpgradeResult, error) {
	res := DelegateUpgradeResult{
		Action:      "mirror_sync",
		Outcome:     "failed",
		SourceImage: strings.TrimSpace(args.SourceImage),
		DestImage:   strings.TrimSpace(args.DestImage),
	}
	_, _, srcDigest, err := ParseUpgradeImage(res.SourceImage)
	if err != nil || srcDigest == "" {
		return res, fmt.Errorf("source_image must be an immutable digest-pinned image")
	}
	destRepo, _, dstDigest, err := ParseUpgradeImage(res.DestImage)
	if err != nil || dstDigest == "" || destRepo == "" {
		return res, fmt.Errorf("dest_image must be an immutable digest-pinned image")
	}
	if srcDigest != dstDigest {
		return res, fmt.Errorf("mirror_sync digest mismatch: source %s != dest %s", srcDigest, dstDigest)
	}
	if res.SourceImage == res.DestImage {
		res.Outcome = "already_synced"
		res.Message = "source and destination image are identical"
		return res, nil
	}

	delegateNS := FirstNonEmptyString(strings.TrimSpace(args.JobNamespace), strings.TrimSpace(proc.Namespace), readNamespaceFile())
	authfile, cleanup, err := resolveDelegateMirrorAuthfile(ctx, proc, runner, delegateNS, strings.TrimSpace(args.TargetNamespace), strings.TrimSpace(args.TargetWorkload))
	if err != nil {
		return res, err
	}
	defer cleanup()

	inspectArgs := []string{"inspect", "--raw", "--retry-times", "2"}
	if authfile != "" {
		inspectArgs = append(inspectArgs, "--authfile", authfile)
	}
	inspectArgs = append(inspectArgs, "docker://"+res.DestImage)
	if _, inspectErr := runner.run(ctx, "", "skopeo", inspectArgs...); inspectErr == nil {
		res.Outcome = "already_synced"
		res.Message = "destination mirror already holds digest " + dstDigest
		return res, nil
	}

	// OCI registries and skopeo reject digest-only destination references; push to an
	// immutable tag with --all --preserve-digests and then verify the digest is pullable.
	destTag := mirrorSyncDestinationTag(args.TargetVersion, dstDigest)
	destTaggedRef := destRepo + ":" + destTag

	copyCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	copyArgs := []string{"copy", "--all", "--preserve-digests", "--retry-times", "2"}
	if authfile != "" {
		copyArgs = append(copyArgs, "--authfile", authfile)
	}
	copyArgs = append(copyArgs, "docker://"+res.SourceImage, "docker://"+destTaggedRef)
	runFn := proc.Run
	if runFn == nil {
		runFn = defaultUpgradeExec
	}
	if out, copyErr := runFn(copyCtx, "", "skopeo", copyArgs...); copyErr != nil {
		return res, fmt.Errorf("category=mirror_sync_failed %s", RedactSecretText(commandError("skopeo copy", out, copyErr).Error()))
	}
	if out, verifyErr := runner.run(ctx, "", "skopeo", inspectArgs...); verifyErr != nil {
		return res, fmt.Errorf("category=mirror_sync_verify_failed %s", RedactSecretText(commandError("skopeo inspect mirrored digest", out, verifyErr).Error()))
	}
	res.Outcome = "synced"
	res.Message = fmt.Sprintf("mirrored immutable digest %s to %s (tag %s)", dstDigest, res.DestImage, destTag)
	return res, nil
}

var ociMirrorTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

func mirrorSyncDestinationTag(version, digest string) string {
	v := strings.TrimSpace(version)
	if v != "" && ociMirrorTagPattern.MatchString(v) {
		return v
	}
	hexPart := strings.TrimPrefix(strings.TrimSpace(digest), "sha256:")
	if len(hexPart) > 12 {
		hexPart = hexPart[:12]
	}
	if hexPart == "" {
		hexPart = "pinned"
	}
	return "doops-" + hexPart
}

func resolveDelegateMirrorAuthfile(ctx context.Context, proc UpgradeProcess, runner upgradeControllerRunner, delegateNS, targetNS, targetWorkload string) (string, func(), error) {
	noop := func() {}
	merged := map[string]interface{}{}
	readDockerConfigFile := func(path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var doc struct {
			Auths map[string]interface{} `json:"auths"`
		}
		if json.Unmarshal(raw, &doc) == nil {
			for k, v := range doc.Auths {
				merged[k] = v
			}
		}
	}
	mergePullSecretsFromNS := func(ns string, names []string) {
		if ns == "" || ValidateK8sName("namespace", ns, 63) != nil {
			return
		}
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				continue
			}
			out, err := runner.run(ctx, "", "kubectl", "-n", ns, "get", "secret", name, "-o", "json")
			if err != nil {
				continue
			}
			var sec struct {
				Data map[string]string `json:"data"`
			}
			if json.Unmarshal(out, &sec) != nil {
				continue
			}
			if rawB64 := sec.Data[".dockerconfigjson"]; rawB64 != "" {
				if decoded, decErr := base64.StdEncoding.DecodeString(rawB64); decErr == nil {
					var cfg struct {
						Auths map[string]interface{} `json:"auths"`
					}
					if json.Unmarshal(decoded, &cfg) == nil {
						for k, v := range cfg.Auths {
							merged[k] = v
						}
					}
				}
			}
		}
	}
	for _, candidate := range []string{
		strings.TrimSpace(os.Getenv("REGISTRY_AUTH_FILE")),
		"/root/.config/containers/auth.json",
		"/root/.docker/config.json",
	} {
		if candidate != "" {
			readDockerConfigFile(candidate)
		}
	}
	// Merge delegate pod's imagePullSecrets first (source registry auth), then
	// target deployment's imagePullSecrets (destination registry auth).
	if delegateNS != "" && ValidateK8sName("namespace", delegateNS, 63) == nil && strings.TrimSpace(proc.Hostname) != "" {
		if pod, err := proc.PodSpec(ctx, delegateNS); err == nil && len(pod.ImagePullSecrets) > 0 {
			mergePullSecretsFromNS(delegateNS, pod.ImagePullSecrets)
		}
	}
	if targetNS != "" && ValidateK8sName("namespace", targetNS, 63) == nil {
		var secretNames []string
		if targetWorkload != "" && ValidateK8sName("workload", targetWorkload, 63) == nil {
			if out, err := runner.run(ctx, "", "kubectl", "-n", targetNS, "get", "deployment", targetWorkload, "-o", "json"); err == nil {
				var dep k8sDeploymentObject
				if json.Unmarshal(out, &dep) == nil {
					for _, ps := range dep.Spec.Template.Spec.ImagePullSecrets {
						if ps.Name != "" {
							secretNames = append(secretNames, ps.Name)
						}
					}
				}
			}
		}
		mergePullSecretsFromNS(targetNS, secretNames)
	}
	if len(merged) == 0 {
		return "", noop, nil
	}
	f, err := os.CreateTemp("", "doops-mirror-auth-*.json")
	if err != nil {
		return "", noop, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := os.Chmod(path, 0600); err != nil {
		_ = f.Close()
		cleanup()
		return "", noop, err
	}
	encoded, err := json.Marshal(map[string]interface{}{"auths": merged})
	if err != nil {
		_ = f.Close()
		cleanup()
		return "", noop, err
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		cleanup()
		return "", noop, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", noop, err
	}
	return path, cleanup, nil
}

func DelegateUpgradeJobName(operationID, phase string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(operationID)))
	return "doops-delegate-upg-" + hex.EncodeToString(sum[:])[:20] + "-" + strings.TrimSpace(phase)
}

func runDelegateUpgradeStart(ctx context.Context, args delegateUpgradeParams, proc UpgradeProcess, runner upgradeControllerRunner) (DelegateUpgradeResult, error) {
	phase := FirstNonEmptyString(strings.TrimSpace(args.Phase), "apply")
	res := DelegateUpgradeResult{Action: "start", Phase: phase, Outcome: "failed"}
	if phase != "preflight" && phase != "apply" && phase != "rollback" {
		return res, fmt.Errorf("invalid delegate upgrade phase %q", phase)
	}
	if strings.TrimSpace(args.TargetCluster) == "" || strings.TrimSpace(args.TargetInstance) == "" {
		return res, fmt.Errorf("target_cluster and target_instance are required")
	}
	if !upgradeOperationPattern.MatchString(strings.TrimSpace(args.OperationID)) {
		return res, fmt.Errorf("operation_id is required")
	}
	if phase != "rollback" {
		if _, _, _, err := ParseUpgradeImage(args.Image); err != nil {
			return res, err
		}
		if !buildrelease.ValidCommit(args.ExpectedCommit) {
			return res, fmt.Errorf("expected_commit must be a 40-char lowercase commit SHA")
		}
	}

	jobNS := FirstNonEmptyString(strings.TrimSpace(args.JobNamespace), strings.TrimSpace(proc.Namespace), readNamespaceFile())
	if err := ValidateK8sName("namespace", jobNS, 63); err != nil {
		return res, fmt.Errorf("delegate agent namespace is unavailable: %w", err)
	}
	if err := proc.RequireNoActiveUpgrade(ctx, jobNS); err != nil {
		return res, err
	}
	pod, err := proc.PodSpec(ctx, jobNS)
	if err != nil {
		return res, err
	}

	discovered, err := discoverTargetAgentDeployment(ctx, runner, strings.TrimSpace(args.TargetCluster), strings.TrimSpace(args.TargetInstance), strings.TrimSpace(args.TargetNamespace), strings.TrimSpace(args.TargetWorkload))
	if err != nil {
		return res, fmt.Errorf("category=target_deployment_not_found %w", err)
	}

	jobName := DelegateUpgradeJobName(args.OperationID, phase)
	// The delegate Job runs in the delegate Agent's namespace, so prefer source_image
	// (pullable by the delegate namespace) as the controller binary image while still
	// passing args.Image (e.g. target's intranet mirror) to `--image`.
	controllerImage := FirstNonEmptyString(strings.TrimSpace(args.SourceImage), strings.TrimSpace(args.Image))
	if phase == "rollback" || controllerImage == "" {
		controllerImage = pod.Image
	}
	timeoutSec := args.RolloutTimeout
	if timeoutSec <= 0 {
		timeoutSec = 240
	}
	cmd := []string{
		"/app/doops-agent", "upgrade-run",
		"--action", phase,
		"--cluster", strings.TrimSpace(args.TargetCluster),
		"--instance", strings.TrimSpace(args.TargetInstance),
		"--namespace", discovered.Namespace,
		"--workload", discovered.Workload,
		"--receipt-namespace", jobNS,
		"--operation-id", strings.TrimSpace(args.OperationID),
		"--job", jobName,
		"--rollout-timeout", fmt.Sprintf("%ds", timeoutSec),
	}
	if phase != "rollback" {
		cmd = append(cmd, "--image", strings.TrimSpace(args.Image), "--expected-commit", strings.TrimSpace(args.ExpectedCommit))
	}

	manifest, err := buildDelegateUpgradeJobManifest(jobName, jobNS, pod, controllerImage, cmd, args, discovered)
	if err != nil {
		return res, err
	}
	if err := proc.applyJob(ctx, jobNS, manifest); err != nil {
		return res, err
	}
	res.Outcome = "accepted"
	res.Job = jobName
	res.JobNamespace = jobNS
	res.Namespace = discovered.Namespace
	res.Workload = discovered.Workload
	res.CurrentImage = discovered.CurrentImage
	res.Message = fmt.Sprintf("delegate upgrade job %s created in %s targeting %s/%s", jobName, jobNS, discovered.Namespace, discovered.Workload)
	return res, nil
}

func buildDelegateUpgradeJobManifest(jobName, jobNS string, pod SelfUpgradePod, controllerImage string, cmd []string, args delegateUpgradeParams, target discoveredAgentDeployment) ([]byte, error) {
	pullPolicy := "Always"
	if strings.Contains(controllerImage, "@sha256:") {
		pullPolicy = "IfNotPresent"
	}
	pullSecrets := make([]map[string]string, 0, len(pod.ImagePullSecrets))
	for _, name := range pod.ImagePullSecrets {
		pullSecrets = append(pullSecrets, map[string]string{"name": name})
	}
	env := []map[string]string{
		{"name": "DOOPS_UPGRADE_OPERATION_ID", "value": strings.TrimSpace(args.OperationID)},
		{"name": "DOOPS_UPGRADE_TARGET_CLUSTER", "value": strings.TrimSpace(args.TargetCluster)},
		{"name": "DOOPS_UPGRADE_TARGET_INSTANCE", "value": strings.TrimSpace(args.TargetInstance)},
	}
	container := map[string]interface{}{
		"name":            "controller",
		"image":           controllerImage,
		"imagePullPolicy": pullPolicy,
		"command":         cmd,
		"securityContext": map[string]bool{"privileged": false},
	}
	podSpec := map[string]interface{}{
		"restartPolicy": "Never",
		"containers":    []map[string]interface{}{container},
	}
	if pod.Volume != nil {
		container["volumeMounts"] = []JobVolumeMount{pod.Mount}
		podSpec["volumes"] = []json.RawMessage{pod.Volume}
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_KUBECONFIG_SOURCE", "value": "mounted"})
	} else {
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_KUBECONFIG_SOURCE", "value": "serviceAccount"})
	}
	container["env"] = env
	if pod.ServiceAccountName != "" {
		podSpec["serviceAccountName"] = pod.ServiceAccountName
	}
	if pod.RuntimeClassName != "" {
		podSpec["runtimeClassName"] = pod.RuntimeClassName
	}
	if len(pullSecrets) > 0 {
		podSpec["imagePullSecrets"] = pullSecrets
	}
	if len(pod.NodeSelector) > 0 {
		podSpec["nodeSelector"] = pod.NodeSelector
	}
	if len(pod.Tolerations) > 0 {
		podSpec["tolerations"] = pod.Tolerations
	}
	if len(pod.Affinity) > 0 && strings.TrimSpace(string(pod.Affinity)) != "null" {
		podSpec["affinity"] = pod.Affinity
	}
	if pod.Volume != nil {
		if pinnedNode, err := NodeNameForVolume(pod.Volume, pod.NodeName); err == nil && pinnedNode != "" {
			podSpec["nodeName"] = pinnedNode
		}
	}
	annotations := map[string]string{
		"doops.sh/upgrade-operation-id": strings.TrimSpace(args.OperationID),
		"doops.sh/phase":                FirstNonEmptyString(strings.TrimSpace(args.Phase), "apply"),
		"doops.sh/target-cluster":       strings.TrimSpace(args.TargetCluster),
		"doops.sh/target-instance":      strings.TrimSpace(args.TargetInstance),
		"doops.sh/target-namespace":     target.Namespace,
		"doops.sh/target-workload":      target.Workload,
		"doops.sh/image":                strings.TrimSpace(args.Image),
	}
	deadline := int64(900)
	if args.Phase == "preflight" {
		deadline = 300
	}
	manifest := map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]interface{}{
			"name":        jobName,
			"namespace":   jobNS,
			"labels":      map[string]string{delegateUpgradeLabelKey: delegateUpgradeLabelValue},
			"annotations": annotations,
		},
		"spec": map[string]interface{}{
			"backoffLimit":            0,
			"ttlSecondsAfterFinished": 3600,
			"activeDeadlineSeconds":   deadline,
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"labels":      map[string]string{delegateUpgradeLabelKey: delegateUpgradeLabelValue},
					"annotations": annotations,
				},
				"spec": podSpec,
			},
		},
	}
	return json.Marshal(manifest)
}

func detectUpgradeJobImagePullError(ctx context.Context, runner upgradeControllerRunner, namespace, jobName string) (string, string) {
	out, err := runner.run(ctx, "", "kubectl", "-n", namespace, "get", "pods", "-l", "job-name="+jobName, "-o", "json")
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return "", ""
	}
	var listed struct {
		Items []struct {
			Status struct {
				ContainerStatuses []struct {
					State struct {
						Waiting *struct {
							Reason  string `json:"reason"`
							Message string `json:"message"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal(out, &listed) != nil {
		return "", ""
	}
	for _, pod := range listed.Items {
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.State.Waiting == nil {
				continue
			}
			switch cs.State.Waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
				return cs.State.Waiting.Reason, cs.State.Waiting.Message
			}
		}
	}
	return "", ""
}

func runDelegateUpgradeObserve(ctx context.Context, args delegateUpgradeParams, proc UpgradeProcess, runner upgradeControllerRunner) (DelegateUpgradeResult, error) {
	phase := FirstNonEmptyString(strings.TrimSpace(args.Phase), "apply")
	res := DelegateUpgradeResult{
		Action:       "observe",
		Phase:        phase,
		Job:          strings.TrimSpace(args.JobName),
		JobNamespace: FirstNonEmptyString(strings.TrimSpace(args.JobNamespace), strings.TrimSpace(proc.Namespace), readNamespaceFile()),
		Outcome:      "failed",
	}
	if !delegateUpgradeJobPattern.MatchString(res.Job) {
		return res, fmt.Errorf("invalid delegate upgrade job name %q", res.Job)
	}
	if err := ValidateK8sName("namespace", res.JobNamespace, 63); err != nil {
		return res, err
	}
	job, found, err := proc.readUpgradeJob(ctx, res.JobNamespace, res.Job)
	if err != nil {
		return res, err
	}
	if found && job.phase() == "running" {
		if reason, msg := detectUpgradeJobImagePullError(ctx, runner, res.JobNamespace, res.Job); reason != "" {
			res.Outcome = "failed"
			res.Message = fmt.Sprintf("category=upgrade_image_pull_failed %s: %s", reason, msg)
			return res, nil
		}
		res.Outcome = "running"
		return res, nil
	}
	if strings.TrimSpace(args.OperationID) != "" {
		cmName := delegateUpgradeReceiptConfigMapName(args.OperationID, phase)
		out, cmErr := runner.run(ctx, "", "kubectl", "-n", res.JobNamespace, "get", "configmap", cmName, "--ignore-not-found", "-o", "json")
		if cmErr == nil && strings.TrimSpace(string(out)) != "" {
			var cm struct {
				Data map[string]string `json:"data"`
			}
			var receipt upgradeControllerReceipt
			if json.Unmarshal(out, &cm) == nil && json.Unmarshal([]byte(cm.Data["evidence.json"]), &receipt) == nil && receipt.SchemaVersion == 1 {
				res.Receipt = &receipt
				res.Outcome = receipt.Outcome
				res.Namespace = receipt.Namespace
				res.Workload = receipt.Workload
				res.Message = receipt.Message
				return res, nil
			}
		}
	}
	if !found {
		return res, fmt.Errorf("category=upgrade_job_not_found job %s not found in %s", res.Job, res.JobNamespace)
	}
	res.LogsTail = proc.jobLogs(ctx, res.JobNamespace, res.Job)
	if job.phase() == "succeeded" {
		res.Outcome = "succeeded"
		return res, nil
	}
	res.Outcome = "failed"
	detail := SelfUpgradeFailureCategory(res.LogsTail)
	if detail == "" {
		detail = job.failureReason()
	}
	res.Message = FirstNonEmptyString(detail, "delegate_upgrade_job_failed")
	return res, nil
}
