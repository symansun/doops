package agentserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// targetRuntime is what the Agent can observe about the target it runs on.
// A target is not always Kubernetes: it may be a standalone container or a
// plain Linux host, and a mounted kubeconfig does not prove a reachable API.
type targetRuntime struct {
	Kubernetes   bool   // the Kubernetes API answered with the Agent's own identity
	InCluster    bool   // the Agent runs in a Pod
	Container    bool   // the Agent runs in a container
	ContainerCLI string // nerdctl, docker or podman when one is installed
}

const targetRuntimeProbeTTL = 30 * time.Second

var (
	TargetRuntimeMu      sync.Mutex
	targetRuntimeCached  targetRuntime
	TargetRuntimeExpires time.Time
	targetRuntimeProbing chan struct{}

	ProbeKubernetesAPI    = AuthenticatedKubernetesAPI
	RunKubernetesProbeCmd = runAgentResourceProbeWithStderr
)

func CurrentTargetRuntime(ctx context.Context) targetRuntime {
	for {
		TargetRuntimeMu.Lock()
		if time.Now().Before(TargetRuntimeExpires) {
			runtime := targetRuntimeCached
			TargetRuntimeMu.Unlock()
			return runtime
		}
		if ctx.Err() != nil {
			TargetRuntimeMu.Unlock()
			return localTargetRuntime()
		}
		if done := targetRuntimeProbing; done != nil {
			TargetRuntimeMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return localTargetRuntime()
			}
		}
		targetRuntimeProbing = make(chan struct{})
		TargetRuntimeMu.Unlock()

		runtime := localTargetRuntime()
		runtime.Kubernetes = ProbeKubernetesAPI(ctx)

		TargetRuntimeMu.Lock()
		if ctx.Err() == nil {
			targetRuntimeCached, TargetRuntimeExpires = runtime, time.Now().Add(targetRuntimeProbeTTL)
		}
		close(targetRuntimeProbing)
		targetRuntimeProbing = nil
		TargetRuntimeMu.Unlock()
		return runtime
	}
}

func localTargetRuntime() targetRuntime {
	runtime := targetRuntime{InCluster: os.Getenv("KUBERNETES_SERVICE_HOST") != ""}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			runtime.Container = true
		}
	}
	runtime.Container = runtime.Container || runtime.InCluster
	for _, cli := range []string{"nerdctl", "docker", "podman"} {
		if _, err := exec.LookPath(cli); err == nil {
			runtime.ContainerCLI = cli
			break
		}
	}
	return runtime
}

func AuthenticatedKubernetesAPI(ctx context.Context) bool {
	data, stderr, err := RunKubernetesProbeCmd(ctx, 16<<10, "kubectl", "--request-timeout=4s", "auth", "whoami", "--output=json")
	if err == nil {
		var review struct {
			Status struct {
				UserInfo struct {
					Username string
					Groups   []string
				}
			}
		}
		if json.Unmarshal(data, &review) != nil {
			return false
		}
		user := review.Status.UserInfo
		if user.Username == "" || user.Username == "system:anonymous" {
			return false
		}
		for _, group := range user.Groups {
			if group == "system:unauthenticated" {
				return false
			}
		}
		return true
	}
	if !isWhoamiUnsupportedError(stderr, err) {
		return false
	}
	// Fallback A: Kubernetes < 1.27 clusters without SelfSubjectReview still
	// expose SelfSubjectAccessReview to authenticated users (system:basic-user).
	if out, _, canIErr := RunKubernetesProbeCmd(ctx, 1024, "kubectl", "--request-timeout=4s", "auth", "can-i", "create", "selfsubjectaccessreviews.authorization.k8s.io"); canIErr == nil && strings.TrimSpace(string(out)) == "yes" {
		return true
	}
	// Fallback B: custom RBAC clusters without system:basic-user that grant namespace read.
	if out, _, nsErr := RunKubernetesProbeCmd(ctx, 256, "kubectl", "--request-timeout=4s", "get", "namespace", "kube-system", "--output=jsonpath={.metadata.uid}"); nsErr == nil && ValidObservationToken(strings.TrimSpace(string(out))) {
		return true
	}
	return false
}

func isWhoamiUnsupportedError(stderr []byte, err error) bool {
	msg := strings.ToLower(string(stderr))
	if err != nil {
		msg += "\n" + strings.ToLower(err.Error())
	}
	for _, blocked := range []string{
		"unauthorized",
		"system:anonymous",
		"system:unauthenticated",
		"connection refused",
		"no such host",
		"i/o timeout",
		"context deadline exceeded",
		"executable file not found",
		"invalid configuration",
	} {
		if strings.Contains(msg, blocked) {
			return false
		}
	}
	for _, unsupported := range []string{
		"selfsubjectreview",
		"forbidden",
		"unknown command",
		"the server could not find the requested resource",
		"the server doesn't have a resource type",
		"404 page not found",
		"not implemented",
		"method not allowed",
	} {
		if strings.Contains(msg, unsupported) {
			return true
		}
	}
	return false
}

func (r targetRuntime) Mode() string {
	switch {
	case r.InCluster:
		return "kubernetes"
	case r.Container:
		return "docker"
	default:
		return "linux"
	}
}

// promptFacts is appended to the session system prompt so the model starts
// from the target's real shape instead of assuming a cluster.
func (r targetRuntime) PromptFacts() string {
	process := "Linux 主机原生进程"
	switch {
	case r.InCluster:
		process = "Kubernetes Pod 内"
	case r.Container:
		process = "独立容器内（非 Kubernetes 编排）"
	}
	kubernetes := "不可用（未配置或当前不可达），本会话不提供 Kubernetes MCP 或 Helm 发布工具"
	if r.Kubernetes {
		kubernetes = "可用"
	}
	cli := "无"
	if r.ContainerCLI != "" {
		cli = r.ContainerCLI
	}
	return strings.Join([]string{
		"", "# 当前 target 运行时", "",
		"- Agent 进程：" + process,
		"- Kubernetes API：" + kubernetes,
		"- 容器运行时 CLI：" + cli, "",
	}, "\n")
}
