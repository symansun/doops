package agentserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var (
	selfUpgradeJobPattern = regexp.MustCompile(`^doops-self-upgrade-[a-f0-9]{24}-(preflight|apply|rollback)$`)
)

func (p UpgradeProcess) RequireNoActiveUpgrade(ctx context.Context, namespace string) error {
	active, err := p.activeSelfUpgrade(ctx, namespace)
	if err != nil {
		return err
	}
	if active != "" {
		return fmt.Errorf("category=upgrade_busy self-upgrade job %s is already running", active)
	}
	return nil
}

func (p UpgradeProcess) activeSelfUpgrade(ctx context.Context, namespace string) (string, error) {
	for _, selector := range []string{
		selfUpgradeLabelKey + "=" + selfUpgradeLabelValue,
		delegateUpgradeLabelKey + "=" + delegateUpgradeLabelValue,
	} {
		out, err := p.command(ctx, "", "kubectl", "-n", namespace, "get", "jobs", "-l", selector, "-o", "json")
		if err != nil {
			return "", commandError("list upgrade jobs", out, err)
		}
		var listed struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Status selfUpgradeJobStatus `json:"status"`
			} `json:"items"`
		}
		if len(strings.TrimSpace(string(out))) == 0 {
			continue
		}
		if err := json.Unmarshal(out, &listed); err != nil {
			return "", fmt.Errorf("parse upgrade jobs: %w", err)
		}
		for _, item := range listed.Items {
			if (&selfUpgradeJob{Status: item.Status}).phase() == "running" {
				return item.Metadata.Name, nil
			}
		}
	}
	return "", nil
}

type selfUpgradeJobStatus struct {
	Active     int `json:"active"`
	Succeeded  int `json:"succeeded"`
	Failed     int `json:"failed"`
	Conditions []struct {
		Type    string `json:"type"`
		Status  string `json:"status"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"conditions"`
}

type selfUpgradeJob struct {
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Status selfUpgradeJobStatus `json:"status"`
}

func (job *selfUpgradeJob) failureReason() string {
	for _, condition := range job.Status.Conditions {
		if condition.Status == "True" && condition.Type == "Failed" {
			reason := strings.TrimSpace(condition.Reason)
			msg := strings.TrimSpace(condition.Message)
			switch {
			case reason != "" && msg != "":
				return reason + ": " + msg
			case reason != "":
				return reason
			case msg != "":
				return msg
			}
		}
	}
	return ""
}

func (job *selfUpgradeJob) phase() string {
	for _, condition := range job.Status.Conditions {
		if condition.Status == "True" {
			if condition.Type == "Failed" {
				return "failed"
			}
			if condition.Type == "Complete" {
				return "succeeded"
			}
		}
	}
	switch {
	case job.Status.Succeeded > 0:
		return "succeeded"
	case job.Status.Failed > 0:
		return "failed"
	default:
		return "running"
	}
}

func (p UpgradeProcess) readUpgradeJob(ctx context.Context, namespace, jobName string) (selfUpgradeJob, bool, error) {
	var job selfUpgradeJob
	out, err := p.command(ctx, "", "kubectl", "-n", namespace, "get", "job", jobName, "-o", "json")
	if err != nil {
		if isNotFound(out, err) {
			return job, false, nil
		}
		return job, false, commandError("read self-upgrade job", out, err)
	}
	if err := json.Unmarshal(out, &job); err != nil {
		return job, false, fmt.Errorf("category=upgrade_job_invalid parse self-upgrade job: %w", err)
	}
	return job, true, nil
}

func (p UpgradeProcess) jobLogs(ctx context.Context, namespace, jobName string) string {
	out, err := p.command(ctx, "", "kubectl", "-n", namespace, "logs", "job/"+jobName, "--tail=80")
	text := strings.TrimSpace(string(out))
	if err != nil && text == "" {
		text = strings.TrimSpace(err.Error())
	}
	return TailText(text, 4000)
}

func (p UpgradeProcess) applyJob(ctx context.Context, namespace string, manifest []byte) error {
	out, err := p.command(ctx, string(manifest), "kubectl", "-n", namespace, "create", "-f", "-")
	if err != nil {
		if strings.Contains(strings.ToLower(string(out)), "alreadyexists") || strings.Contains(strings.ToLower(string(out)), "already exists") {
			return fmt.Errorf("category=upgrade_job_exists this operation phase already has a Job; observe the existing Job")
		}
		return fmt.Errorf("category=upgrade_job_create_unknown %w", commandError("create self-upgrade job", out, err))
	}
	return nil
}

type SelfUpgradePlan struct {
	Image           string `json:"-" yaml:"-"`
	controllerImage string
	Repository      string `json:"-" yaml:"-"`
	Tag             string `json:"-" yaml:"-"`
	Digest          string `json:"-" yaml:"-"`
	Release         string `json:"-" yaml:"-"`
	Workload        string `json:"-" yaml:"-"`
	revision        int
	Script          string `json:"-" yaml:"-"`
	cluster         string
	instance        string
	Preflight       bool `json:"-" yaml:"-"`
	evidence        AgentUpgradeParams
	Phase           string `json:"-" yaml:"-"`
	// allowMissingRollbackBaseline lets the operator accept an upgrade whose
	// rollback baseline image can no longer be pulled.
	AllowMissingRollbackBaseline bool `json:"-" yaml:"-"`
}

type JobVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	SubPath   string `json:"subPath,omitempty"`
	ReadOnly  bool   `json:"readOnly"`
}

func SelfUpgradeJobManifest(jobName, namespace string, pod SelfUpgradePod, plan SelfUpgradePlan) ([]byte, error) {
	if strings.TrimSpace(pod.Image) == "" && plan.Image == "" {
		return nil, fmt.Errorf("self-upgrade job image is required")
	}
	image := FirstNonEmptyString(plan.controllerImage, plan.Image)
	if image == "" {
		image = pod.Image
	}
	env := []map[string]string{
		{"name": "DOOPS_UPGRADE_NAMESPACE", "value": namespace},
		{"name": "DOOPS_UPGRADE_RELEASE", "value": plan.Release},
		{"name": "DOOPS_UPGRADE_WORKLOAD", "value": plan.Workload},
	}
	annotations := map[string]string{
		"doops.sh/release":                         plan.Release,
		"doops.sh/workload":                        plan.Workload,
		"doops.sh/image":                           plan.Image,
		"doops.sh/digest":                          plan.Digest,
		"doops.sh/upgrade-operation-id":            plan.evidence.UpgradeOperationID,
		"doops.sh/expected-release-commit":         plan.evidence.ExpectedReleaseCommit,
		"doops.sh/source-commit":                   plan.evidence.SourceCommit,
		"doops.sh/ci-url":                          plan.evidence.CIURL,
		"doops.sh/requester-id":                    plan.evidence.RequesterID,
		"doops.sh/audit-id":                        fmt.Sprint(plan.evidence.AuditID),
		"doops.sh/session-id":                      plan.evidence.SessionID,
		"doops.sh/phase":                           plan.Phase,
		"doops.sh/created-at":                      time.Now().UTC().Format(time.RFC3339Nano),
		"doops.sh/job":                             jobName,
		"doops.sh/allow-missing-rollback-baseline": fmt.Sprint(plan.AllowMissingRollbackBaseline),
	}
	for _, key := range []string{"upgrade-operation-id", "expected-release-commit", "source-commit", "ci-url",
		"requester-id", "audit-id", "session-id", "phase", "created-at", "job"} {
		name := strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
		if key == "upgrade-operation-id" {
			name = "OPERATION_ID"
		}
		env = append(env, map[string]string{
			"name":  "DOOPS_UPGRADE_" + name,
			"value": annotations["doops.sh/"+key],
		})
	}
	if plan.AllowMissingRollbackBaseline {
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_ALLOW_MISSING_ROLLBACK_BASELINE", "value": "1"})
	}
	if plan.revision != 0 {
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_REVISION", "value": fmt.Sprint(plan.revision)})
	}
	if plan.cluster != "" {
		env = append(env, map[string]string{"name": "DOOPS_GATEWAY_CLUSTER", "value": plan.cluster},
			map[string]string{"name": "DOOPS_GATEWAY_INSTANCE", "value": plan.instance})
	}
	if plan.Repository != "" {
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_REPOSITORY", "value": plan.Repository})
		if plan.Tag != "" {
			env = append(env, map[string]string{"name": "DOOPS_UPGRADE_TAG", "value": plan.Tag})
		}
		if plan.Digest != "" {
			env = append(env, map[string]string{"name": "DOOPS_UPGRADE_DIGEST", "value": plan.Digest})
		}
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_IMAGE", "value": plan.Image})
	}
	pullPolicy := "Always"
	if strings.Contains(image, "@sha256:") {
		pullPolicy = "IfNotPresent"
	}
	pullSecrets := make([]map[string]string, 0, len(pod.ImagePullSecrets))
	for _, name := range pod.ImagePullSecrets {
		pullSecrets = append(pullSecrets, map[string]string{"name": name})
	}
	podSpec := map[string]interface{}{
		"restartPolicy": "Never",
		"containers": []map[string]interface{}{
			{
				"name":            "controller",
				"image":           image,
				"imagePullPolicy": pullPolicy,
				"command":         []string{"/bin/sh", "-c", plan.Script},
				"env":             env,
				"securityContext": map[string]bool{"privileged": false},
			},
		},
	}
	container := podSpec["containers"].([]map[string]interface{})[0]
	if pod.Volume != nil {
		container["volumeMounts"] = []JobVolumeMount{pod.Mount}
		podSpec["volumes"] = []json.RawMessage{pod.Volume}
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_KUBECONFIG_SOURCE", "value": "mounted"})
	} else {
		env = append(env, map[string]string{"name": "DOOPS_UPGRADE_KUBECONFIG_SOURCE", "value": "serviceAccount"})
		container["env"] = env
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
	if pod.Volume != nil && pod.NodeName != "" {
		podSpec["nodeName"] = pod.NodeName
	} else {
		// In serviceAccount mode the Job is intentionally unpinned from nodeName
		// so it can schedule away from a disk-pressured node; preserve the Agent
		// Pod's scheduling constraints and ensure architecture alignment on mixed
		// amd64/arm64 clusters so the candidate Job image always matches the node.
		nodeSelector := make(map[string]string, len(pod.NodeSelector)+1)
		for k, v := range pod.NodeSelector {
			if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
				nodeSelector[k] = v
			}
		}
		if _, hasArch := nodeSelector["kubernetes.io/arch"]; !hasArch && runtime.GOARCH != "" {
			nodeSelector["kubernetes.io/arch"] = runtime.GOARCH
		}
		if len(nodeSelector) > 0 {
			podSpec["nodeSelector"] = nodeSelector
		}
		if len(pod.Tolerations) > 0 {
			podSpec["tolerations"] = pod.Tolerations
		}
		if len(bytes.TrimSpace(pod.Affinity)) > 0 && string(bytes.TrimSpace(pod.Affinity)) != "null" {
			podSpec["affinity"] = pod.Affinity
		}
	}
	manifest := map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]interface{}{
			"name":      jobName,
			"namespace": namespace,
			"labels": map[string]string{
				selfUpgradeLabelKey: selfUpgradeLabelValue,
			},
			"annotations": annotations,
		},
		"spec": map[string]interface{}{
			"backoffLimit":            0,
			"ttlSecondsAfterFinished": 3600,
			"activeDeadlineSeconds":   1200,
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"annotations": annotations,
					"labels": map[string]string{
						selfUpgradeLabelKey: selfUpgradeLabelValue,
					},
				},
				"spec": podSpec,
			},
		},
	}
	if plan.Preflight {
		// An unpullable image never fails the pod, it just waits; bound that wait.
		manifest["spec"].(map[string]interface{})["activeDeadlineSeconds"] = 600
	}
	return json.Marshal(manifest)
}

func SelfUpgradeJobName(operationID, phase string) string {
	digest := sha256.Sum256([]byte(operationID))
	return "doops-self-upgrade-" + hex.EncodeToString(digest[:])[:24] + "-" + phase
}
