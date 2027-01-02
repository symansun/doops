package agentserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func (p UpgradeProcess) agentNamespace(requested string) (string, error) {
	namespace := strings.TrimSpace(p.Namespace)
	if namespace == "" {
		return "", fmt.Errorf("self-upgrade requires the agent pod namespace")
	}
	if err := ValidateK8sName("namespace", namespace, 63); err != nil {
		return "", err
	}
	requested = strings.TrimSpace(requested)
	if requested != "" && requested != namespace {
		return "", fmt.Errorf("self-upgrade namespace must be the agent namespace %s", namespace)
	}
	return namespace, nil
}

func (p UpgradeProcess) managedRelease(ctx context.Context, namespace, requested, workload string) (string, string, error) {
	if strings.TrimSpace(p.Cluster) == "" || strings.TrimSpace(p.Instance) == "" {
		return "", "", fmt.Errorf("self-upgrade requires DOOPS_GATEWAY_CLUSTER and DOOPS_GATEWAY_INSTANCE")
	}
	requested = strings.TrimSpace(requested)
	if requested != "" {
		if err := ValidateK8sName("release", requested, 53); err != nil {
			return "", "", err
		}
	}
	out, err := p.command(ctx, "", "helm", "list", "-n", namespace, "-o", "json")
	if err != nil {
		return "", "", commandError("list helm releases", out, err)
	}
	var listed []struct {
		Name  string `json:"name"`
		Chart string `json:"chart"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return "", "", fmt.Errorf("parse helm releases: %w", err)
	}
	matches := make([]string, 0, 1)
	for _, release := range listed {
		chart := strings.TrimSpace(release.Chart)
		if chart != selfUpgradeChartPrefix && !strings.HasPrefix(chart, selfUpgradeChartPrefix+"-") {
			continue
		}
		if requested != "" && release.Name != requested {
			continue
		}
		matches = append(matches, release.Name)
	}
	if len(matches) == 0 {
		return "", "", errNoManagedRelease
	}
	if len(matches) != 1 {
		return "", "", fmt.Errorf("expected exactly one managed doops-agent Helm release in %s, found %d", namespace, len(matches))
	}
	release := matches[0]
	if err := ValidateK8sName("release", release, 53); err != nil {
		return "", "", err
	}
	valuesOut, err := p.command(ctx, "", "helm", "get", "values", release, "-n", namespace, "-o", "json")
	if err != nil {
		return "", "", commandError("read helm values", valuesOut, err)
	}
	var values struct {
		Gateway struct {
			Cluster  string `json:"cluster"`
			Instance string `json:"instance"`
		} `json:"gateway"`
		Workload struct {
			Name string `json:"name"`
		} `json:"workload"`
	}
	if err := json.Unmarshal(valuesOut, &values); err != nil {
		return "", "", fmt.Errorf("parse helm values: %w", err)
	}
	if values.Gateway.Cluster != p.Cluster || values.Gateway.Instance != p.Instance {
		return "", "", fmt.Errorf("helm release %s identity does not match this agent", release)
	}
	liveWorkload := strings.TrimSpace(values.Workload.Name)
	if err := ValidateK8sName("workload", liveWorkload, 63); err != nil {
		return "", "", err
	}
	if err := workloadMatches(workload, liveWorkload); err != nil {
		return "", "", err
	}
	return release, liveWorkload, nil
}

func workloadMatches(requested, live string) error {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return nil
	}
	requested = strings.TrimPrefix(requested, "deployment/")
	if strings.Contains(requested, "/") {
		return fmt.Errorf("self-upgrade supports the managed Helm Deployment only")
	}
	if requested != live {
		return fmt.Errorf("workload %s does not match the Helm release workload %s", requested, live)
	}
	return nil
}

type SelfUpgradePod struct {
	Image              string            `json:"-" yaml:"-"`
	ServiceAccountName string            `json:"-" yaml:"-"`
	RuntimeClassName   string            `json:"-" yaml:"-"`
	NodeName           string            `json:"-" yaml:"-"`
	NodeSelector       map[string]string `json:"-" yaml:"-"`
	Tolerations        []json.RawMessage `json:"-" yaml:"-"`
	Affinity           json.RawMessage   `json:"-" yaml:"-"`
	ImagePullSecrets   []string          `json:"-" yaml:"-"`
	Mount              JobVolumeMount    `json:"-" yaml:"-"`
	Volume             json.RawMessage   `json:"-" yaml:"-"`
}

func (p UpgradeProcess) PodSpec(ctx context.Context, namespace string) (SelfUpgradePod, error) {
	if strings.TrimSpace(p.Hostname) == "" {
		return SelfUpgradePod{}, fmt.Errorf("self-upgrade requires the agent pod name")
	}
	if err := ValidateK8sName("pod", p.Hostname, 253); err != nil {
		return SelfUpgradePod{}, err
	}
	out, err := p.command(ctx, "", "kubectl", "-n", namespace, "get", "pod", p.Hostname, "-o", "json")
	if err != nil {
		return SelfUpgradePod{}, commandError("read agent pod", out, err)
	}
	var pod struct {
		Spec struct {
			NodeName           string            `json:"nodeName"`
			NodeSelector       map[string]string `json:"nodeSelector"`
			Tolerations        []json.RawMessage `json:"tolerations"`
			Affinity           json.RawMessage   `json:"affinity"`
			ServiceAccountName string            `json:"serviceAccountName"`
			RuntimeClassName   string            `json:"runtimeClassName"`
			ImagePullSecrets   []struct {
				Name string `json:"name"`
			} `json:"imagePullSecrets"`
			Containers []struct {
				Name         string `json:"name"`
				Image        string `json:"image"`
				VolumeMounts []struct {
					Name      string `json:"name"`
					MountPath string `json:"mountPath"`
					SubPath   string `json:"subPath"`
					ReadOnly  bool   `json:"readOnly"`
				} `json:"volumeMounts"`
			} `json:"containers"`
			Volumes []json.RawMessage `json:"volumes"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &pod); err != nil {
		return SelfUpgradePod{}, fmt.Errorf("parse agent pod: %w", err)
	}
	var containerImage string
	var selectedMount JobVolumeMount
	foundMount := false
	for _, container := range pod.Spec.Containers {
		if container.Name != selfUpgradeContainer {
			continue
		}
		containerImage = container.Image
		for _, mount := range container.VolumeMounts {
			if mount.MountPath != "/root/.kube" && mount.MountPath != "/root/.kube/config" {
				continue
			}
			selectedMount = JobVolumeMount{
				Name:      mount.Name,
				MountPath: mount.MountPath,
				SubPath:   mount.SubPath,
				ReadOnly:  mount.ReadOnly,
			}
			foundMount = true
			if mount.MountPath == "/root/.kube/config" {
				break
			}
		}
	}
	if containerImage == "" {
		return SelfUpgradePod{}, fmt.Errorf("agent pod has no %s container", selfUpgradeContainer)
	}
	var volume json.RawMessage
	if foundMount {
		volume, err = volumeByName(pod.Spec.Volumes, selectedMount.Name)
		if err != nil {
			return SelfUpgradePod{}, err
		}
		if _, err = NodeNameForVolume(volume, pod.Spec.NodeName); err != nil {
			return SelfUpgradePod{}, err
		}
	} else if sa := strings.TrimSpace(pod.Spec.ServiceAccountName); sa == "" || sa == "default" {
		// Without a kubeconfig volume the Job authenticates as the Agent's own
		// ServiceAccount; the namespace default account carries no Agent authority.
		return SelfUpgradePod{}, fmt.Errorf("agent pod has no /root/.kube volume and no dedicated ServiceAccount")
	}
	if strings.TrimSpace(pod.Spec.NodeName) == "" {
		return SelfUpgradePod{}, fmt.Errorf("self-upgrade requires the agent pod node name")
	}
	secrets := make([]string, 0, len(pod.Spec.ImagePullSecrets))
	for _, secret := range pod.Spec.ImagePullSecrets {
		if strings.TrimSpace(secret.Name) != "" {
			secrets = append(secrets, secret.Name)
		}
	}
	return SelfUpgradePod{
		Image:              containerImage,
		ServiceAccountName: pod.Spec.ServiceAccountName,
		RuntimeClassName:   pod.Spec.RuntimeClassName,
		NodeName:           pod.Spec.NodeName,
		NodeSelector:       pod.Spec.NodeSelector,
		Tolerations:        pod.Spec.Tolerations,
		Affinity:           pod.Spec.Affinity,
		ImagePullSecrets:   secrets,
		Mount:              selectedMount,
		Volume:             volume,
	}, nil
}

func volumeByName(volumes []json.RawMessage, name string) (json.RawMessage, error) {
	for _, raw := range volumes {
		var meta struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, fmt.Errorf("parse pod volume: %w", err)
		}
		if meta.Name == name {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("pod volume %s was not found", name)
}

func NodeNameForVolume(volume json.RawMessage, nodeName string) (string, error) {
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(volume, &kinds); err != nil {
		return "", fmt.Errorf("parse kubeconfig volume: %w", err)
	}
	if _, ok := kinds["emptyDir"]; ok {
		return "", fmt.Errorf("kubeconfig volume cannot be shared with the upgrade Job")
	}
	if _, ok := kinds["hostPath"]; ok {
		if strings.TrimSpace(nodeName) == "" {
			return "", fmt.Errorf("hostPath kubeconfig requires the agent pod node name")
		}
		return nodeName, nil
	}
	return "", nil
}

func (p UpgradeProcess) CheckDiskPressureBeforeUpgrade(ctx context.Context, pod SelfUpgradePod) error {
	out, err := p.command(ctx, "", "kubectl", "get", "nodes", "-o", "json")
	if err != nil {
		return commandError("check node disk pressure", out, err)
	}
	pinnedNode := ""
	if pod.Volume != nil {
		pinnedNode = strings.TrimSpace(pod.NodeName)
	}
	return CheckNodesDiskPressure(out, pinnedNode)
}

func CheckNodesDiskPressure(raw []byte, pinnedNode string) error {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("parse nodes for disk pressure check: %w", err)
	}
	readySchedulable := 0
	diskPressured := 0
	for _, node := range list.Items {
		name := strings.TrimSpace(node.Metadata.Name)
		isReady := false
		hasDiskPressure := false
		for _, cond := range node.Status.Conditions {
			if cond.Type == "Ready" && cond.Status == "True" {
				isReady = true
			}
			if cond.Type == "DiskPressure" && cond.Status == "True" {
				hasDiskPressure = true
			}
		}
		if pinnedNode != "" {
			if name != pinnedNode {
				continue
			}
			if hasDiskPressure {
				return fmt.Errorf("node_disk_pressure: pinned node %s has DiskPressure=True; free disk space before upgrading", name)
			}
			return nil
		}
		if node.Spec.Unschedulable || !isReady {
			continue
		}
		readySchedulable++
		if hasDiskPressure {
			diskPressured++
		}
	}
	if pinnedNode != "" {
		return fmt.Errorf("disk pressure check: pinned node %s not found", pinnedNode)
	}
	if readySchedulable == 0 {
		return fmt.Errorf("disk pressure check: no schedulable Ready nodes")
	}
	if diskPressured == readySchedulable {
		return fmt.Errorf("node_disk_pressure: all %d schedulable Ready nodes have DiskPressure=True; free disk space before upgrading", readySchedulable)
	}
	return nil
}

func detectAgentUpgradeMode() string {
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		return "k8s"
	}
	for _, path := range []string{
		"/.dockerenv",
		"/var/run/docker.sock",
		"/host/var/run/docker.sock",
		"/host/run/docker.sock",
	} {
		if _, err := os.Stat(path); err == nil {
			return DockerUpgradeNamespace
		}
	}
	if _, err := exec.LookPath("docker"); err == nil {
		return DockerUpgradeNamespace
	}
	if _, err := exec.LookPath("nerdctl"); err == nil {
		return DockerUpgradeNamespace
	}
	return "unsupported"
}

func readNamespaceFile() string {
	data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
