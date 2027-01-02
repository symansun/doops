package agentserver

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const agentResourceProbeMaxRows = 2048

func CollectAgentResourceSnapshot(ctx context.Context) AgentResourceSnapshot {
	runtime := CurrentTargetRuntime(ctx)
	snapshot := AgentResourceSnapshot{
		Mode: runtime.Mode(), KubernetesAvailable: runtime.Kubernetes,
		Complete: []string{}, Resources: []AgentResourceObservation{},
	}
	if ctx.Err() != nil {
		return snapshot
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	collect := func(kind string, probe func(context.Context) ([]AgentResourceObservation, bool)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, complete := probe(ctx)
			mu.Lock()
			defer mu.Unlock()
			snapshot.Resources = append(snapshot.Resources, rows...)
			if complete {
				snapshot.Complete = append(snapshot.Complete, kind)
			}
		}()
	}
	collect("machine", func(ctx context.Context) ([]AgentResourceObservation, bool) {
		return probeAgentMachine(ctx, runtime)
	})
	if !runtime.InCluster {
		collect("container", probeAgentDocker)
	}
	if runtime.Kubernetes {
		collect("cluster", probeAgentCluster)
		collect("namespace", probeAgentNamespaces)
		collect("database", ProbeAgentDatabases)
	}
	wg.Wait()
	snapshot.Canonicalize()
	return snapshot
}

func probeAgentCluster(ctx context.Context) ([]AgentResourceObservation, bool) {
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, false
		}
		data, err := runAgentResourceProbe(ctx, 256, "kubectl", "--request-timeout=4s", "get", "namespace", "kube-system", "--output=jsonpath={.metadata.uid}")
		uid := strings.TrimSpace(string(data))
		if err == nil && ValidObservationToken(uid) {
			return []AgentResourceObservation{{Kind: "cluster", Key: "current", Name: "current", Identity: uid}}, true
		}
		if attempt == 0 {
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, false
			case <-timer.C:
			}
		}
	}
	return nil, false
}

func probeAgentNamespaces(ctx context.Context) ([]AgentResourceObservation, bool) {
	const fields = `jsonpath={range .items[*]}{.metadata.name}{"\t"}{.metadata.uid}{"\n"}{end}`
	data, err := runAgentResourceProbe(ctx, 512<<10, "kubectl", "--request-timeout=4s", "get", "namespaces", "--output="+fields)
	if err != nil {
		return nil, false
	}
	if len(data) == 0 {
		return nil, true
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) > agentResourceProbeMaxRows {
		return nil, false
	}
	rows := make([]AgentResourceObservation, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		name, uid, ok := strings.Cut(line, "\t")
		if !ok || !InventoryNamespacePattern.MatchString(name) || !ValidObservationToken(uid) || seen[name] {
			return nil, false
		}
		seen[name] = true
		rows = append(rows, AgentResourceObservation{Kind: "namespace", Key: name, Name: name, Identity: uid})
	}
	return rows, true
}

var agentDockerContainerID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func probeAgentDocker(ctx context.Context) ([]AgentResourceObservation, bool) {
	// This is the daemon socket mounted by the standalone Agent deployment.
	const socket = "/var/run/docker.sock"
	info, err := os.Stat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil, false
	}
	data, err := agentResourceProbeOutput(ctx, 2<<20, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "docker", "--host=unix://"+socket, "ps", "--all", "--quiet", "--no-trunc")
		cmd.Env = append(os.Environ(), "DOCKER_HOST=", "DOCKER_CONTEXT=", "DOCKER_TLS=", "DOCKER_TLS_VERIFY=")
		return cmd
	})
	if err != nil {
		return nil, false
	}
	count, ok := countAgentDockerContainers(string(data))
	if !ok {
		return nil, false
	}
	return []AgentResourceObservation{{Kind: "container", Key: "docker", Name: "docker", Count: count}}, true
}

func countAgentDockerContainers(data string) (int, bool) {
	if data == "" {
		return 0, true
	}
	seen := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if !agentDockerContainerID.MatchString(line) || seen[line] {
			return 0, false
		}
		seen[line] = true
	}
	return len(seen), true
}

func runAgentResourceProbe(ctx context.Context, limit int, name string, args ...string) ([]byte, error) {
	return agentResourceProbeOutput(ctx, limit, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, name, args...)
	})
}

func runAgentResourceProbeWithStderr(ctx context.Context, limit int, name string, args ...string) ([]byte, []byte, error) {
	return runBoundedProbeCommand(ctx, limit, true, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, name, args...)
	})
}

func agentResourceProbeOutput(ctx context.Context, limit int, command func(context.Context) *exec.Cmd) ([]byte, error) {
	stdout, _, err := runBoundedProbeCommand(ctx, limit, false, command)
	if err != nil {
		return nil, err
	}
	return stdout, nil
}

func runBoundedProbeCommand(ctx context.Context, limit int, captureStderr bool, command func(context.Context) *exec.Cmd) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := command(ctx)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 250 * time.Millisecond
	output := agentProbeBuffer{limit: limit}
	cmd.Stdout = &output
	var stderr agentProbeBuffer
	if captureStderr {
		stderrLimit := limit
		if stderrLimit < 16<<10 {
			stderrLimit = 16 << 10
		}
		stderr = agentProbeBuffer{limit: stderrLimit}
		cmd.Stderr = &stderr
	}
	if err := cmd.Run(); err != nil {
		return output.data.Bytes(), stderr.data.Bytes(), err
	}
	if err := ctx.Err(); err != nil {
		return output.data.Bytes(), stderr.data.Bytes(), err
	}
	return output.data.Bytes(), stderr.data.Bytes(), nil
}

type agentProbeBuffer struct {
	data  bytes.Buffer
	limit int
}

func (b *agentProbeBuffer) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.data.Len() {
		return 0, errors.New("agent_resource_probe_output_too_large")
	}
	return b.data.Write(data)
}
