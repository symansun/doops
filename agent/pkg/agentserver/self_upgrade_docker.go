package agentserver

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	buildrelease "github.com/user/doops/protocol/release"
)

const (
	DockerUpgradeNamespace       = "docker"
	dockerUpgradeStateRoot       = "/var/lib/doops-docker-upgrades"
	DockerUpgradeLabelKey        = "doops.sh/self-upgrade"
	DockerUpgradeTargetLabelKey  = "doops.sh/target-container"
	dockerUpgradeReceiptCopyPath = "/tmp/doops-upgrade-receipt.json"
)

var (
	dockerContainerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	dockerHostNamePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,252}$`)
	dockerContainerIDHexRe     = regexp.MustCompile(`[0-9a-f]{64}`)
	errDockerContainerExists   = errors.New("docker upgrade controller container already exists")
)

type dockerContainerSummary struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	ImageID string            `json:"ImageID"`
	State   string            `json:"State"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
}

type dockerContainerInspect struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	Image string `json:"Image"`
	State struct {
		Status   string `json:"Status"`
		Running  bool   `json:"Running"`
		ExitCode int    `json:"ExitCode"`
	} `json:"State"`
	Config struct {
		Hostname string            `json:"Hostname"`
		Image    string            `json:"Image"`
		Cmd      []string          `json:"Cmd"`
		Env      []string          `json:"Env"`
		Labels   map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		AutoRemove bool `json:"AutoRemove"`
	} `json:"HostConfig"`
	Mounts []struct {
		Destination string `json:"Destination"`
		Source      string `json:"Source"`
	} `json:"Mounts"`
}

func (c dockerContainerInspect) cleanName() string {
	return strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
}

func (c dockerContainerInspect) controllerPhase() string {
	status := strings.ToLower(strings.TrimSpace(c.State.Status))
	if c.State.Running || status == "running" || status == "created" || status == "restarting" {
		return "running"
	}
	if status == "exited" || status == "dead" {
		if c.State.ExitCode == 0 {
			return "succeeded"
		}
		return "failed"
	}
	return "running"
}

type dockerUpgradeClient interface {
	Ping(ctx context.Context) error
	ListContainers(ctx context.Context, all bool, labelFilters []string) ([]dockerContainerSummary, error)
	InspectContainer(ctx context.Context, idOrName string) (dockerContainerInspect, bool, error)
	InspectImage(ctx context.Context, ref string) (bool, error)
	CreateAndStartController(ctx context.Context, name string, payload map[string]interface{}) error
	ContainerLogs(ctx context.Context, name string, tail int) (string, error)
	ReadReceipt(ctx context.Context, container, jobName string) ([]byte, bool, error)
	ReadVerifiedStore(ctx context.Context, container, helperImage string) ([]byte, bool, error)
	HostDockerAuthPath() string
}

type UnixDockerUpgradeClient struct {
	socketPath string
	stateDirs  []string
	authPaths  []string
	httpClient *http.Client
}

func NewUnixDockerUpgradeClient(socketPath string, stateDirs, authPaths []string) *UnixDockerUpgradeClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &UnixDockerUpgradeClient{
		socketPath: socketPath,
		stateDirs:  stateDirs,
		authPaths:  authPaths,
		httpClient: &http.Client{Transport: transport, Timeout: 30 * time.Second},
	}
}

func defaultDockerUpgradeClient() dockerUpgradeClient {
	if envSock := strings.TrimSpace(os.Getenv("DOOPS_UPGRADE_DOCKER_SOCKET")); envSock != "" {
		stateDirs := []string{dockerUpgradeStateRoot, filepath.Join("/host", dockerUpgradeStateRoot)}
		if envState := strings.TrimSpace(os.Getenv("DOOPS_UPGRADE_STATE_ROOT")); envState != "" {
			stateDirs = []string{envState}
		}
		return NewUnixDockerUpgradeClient(envSock, stateDirs, []string{"/root/.docker/config.json", "/host/root/.docker/config.json"})
	}
	candidates := []struct {
		sock      string
		stateDirs []string
		authPaths []string
	}{
		{
			sock:      "/var/run/docker.sock",
			stateDirs: []string{dockerUpgradeStateRoot, filepath.Join("/host", dockerUpgradeStateRoot)},
			authPaths: []string{"/root/.docker/config.json", "/host/root/.docker/config.json"},
		},
		{
			sock:      "/host/var/run/docker.sock",
			stateDirs: []string{filepath.Join("/host", dockerUpgradeStateRoot), dockerUpgradeStateRoot},
			authPaths: []string{"/host/root/.docker/config.json"},
		},
		{
			sock:      "/host/run/docker.sock",
			stateDirs: []string{filepath.Join("/host", dockerUpgradeStateRoot), dockerUpgradeStateRoot},
			authPaths: []string{"/host/root/.docker/config.json"},
		},
		{
			sock:      "/proc/1/root/var/run/docker.sock",
			stateDirs: []string{filepath.Join("/proc/1/root", dockerUpgradeStateRoot), dockerUpgradeStateRoot},
			authPaths: []string{"/proc/1/root/root/.docker/config.json"},
		},
		{
			sock:      "/proc/1/root/run/docker.sock",
			stateDirs: []string{filepath.Join("/proc/1/root", dockerUpgradeStateRoot), dockerUpgradeStateRoot},
			authPaths: []string{"/proc/1/root/root/.docker/config.json"},
		},
	}
	for _, cand := range candidates {
		info, err := os.Stat(cand.sock)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return NewUnixDockerUpgradeClient(cand.sock, cand.stateDirs, cand.authPaths)
		}
	}
	return nil
}

func (c *UnixDockerUpgradeClient) do(ctx context.Context, method, path string, body interface{}) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func (c *UnixDockerUpgradeClient) Ping(ctx context.Context) error {
	status, _, err := c.do(ctx, http.MethodGet, "/_ping", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("docker ping HTTP %d", status)
	}
	return nil
}

func (c *UnixDockerUpgradeClient) ListContainers(ctx context.Context, all bool, labelFilters []string) ([]dockerContainerSummary, error) {
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	if len(labelFilters) > 0 {
		raw, _ := json.Marshal(map[string][]string{"label": labelFilters})
		q.Set("filters", string(raw))
	}
	path := "/containers/json"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	status, data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker list containers HTTP %d", status)
	}
	var out []dockerContainerSummary
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *UnixDockerUpgradeClient) InspectContainer(ctx context.Context, idOrName string) (dockerContainerInspect, bool, error) {
	var out dockerContainerInspect
	status, data, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/json", nil)
	if err != nil {
		return out, false, err
	}
	if status == http.StatusNotFound {
		return out, false, nil
	}
	if status >= 400 {
		return out, false, fmt.Errorf("docker inspect container HTTP %d", status)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, false, err
	}
	return out, true, nil
}

func (c *UnixDockerUpgradeClient) InspectImage(ctx context.Context, ref string) (bool, error) {
	status, _, err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status >= 400 {
		return false, fmt.Errorf("docker inspect image HTTP %d", status)
	}
	return true, nil
}

func (c *UnixDockerUpgradeClient) CreateAndStartController(ctx context.Context, name string, payload map[string]interface{}) error {
	status, data, err := c.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), payload)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		return errDockerContainerExists
	}
	if status >= 400 {
		return fmt.Errorf("docker create controller HTTP %d", status)
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(data, &created); err != nil || strings.TrimSpace(created.ID) == "" {
		return fmt.Errorf("docker create controller returned no container id")
	}
	status, _, err = c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/start", nil)
	if err != nil {
		return err
	}
	if status >= 400 && status != http.StatusNotModified {
		return fmt.Errorf("docker start controller HTTP %d", status)
	}
	return nil
}

func (c *UnixDockerUpgradeClient) ContainerLogs(ctx context.Context, name string, tail int) (string, error) {
	if tail <= 0 {
		tail = 80
	}
	path := fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=1&tail=%d", url.PathEscape(name), tail)
	status, data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", fmt.Errorf("docker container logs HTTP %d", status)
	}
	return strings.TrimSpace(demuxDockerStreamBytes(data)), nil
}

func (c *UnixDockerUpgradeClient) ReadReceipt(ctx context.Context, container, jobName string) ([]byte, bool, error) {
	rel := filepath.Join(container, "receipts", jobName+".json")
	for _, base := range c.stateDirs {
		data, err := os.ReadFile(filepath.Join(base, rel))
		if err == nil {
			return data, true, nil
		}
		if !os.IsNotExist(err) && !errors.Is(err, os.ErrPermission) {
			return nil, false, err
		}
	}
	// Fallback for socket-only containers without a host filesystem mount:
	// read the receipt copy embedded inside the finished controller container.
	path := fmt.Sprintf("/containers/%s/archive?path=%s", url.PathEscape(jobName), url.QueryEscape(dockerUpgradeReceiptCopyPath))
	status, archiveBytes, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, false, err
	}
	if status == http.StatusNotFound {
		return nil, false, nil
	}
	if status >= 400 {
		return nil, false, fmt.Errorf("docker read receipt archive HTTP %d", status)
	}
	content, ok, err := extractSingleTarFile(archiveBytes, 256*1024)
	return content, ok, err
}

func (c *UnixDockerUpgradeClient) ReadVerifiedStore(ctx context.Context, container, helperImage string) ([]byte, bool, error) {
	rel := filepath.Join(container, "verified.json")
	for _, base := range c.stateDirs {
		data, err := os.ReadFile(filepath.Join(base, rel))
		if err == nil {
			return data, true, nil
		}
		if !os.IsNotExist(err) && !errors.Is(err, os.ErrPermission) {
			return nil, false, err
		}
	}
	if strings.TrimSpace(helperImage) == "" {
		return nil, false, nil
	}
	// Socket-only fallback: read verified.json through a short-lived networkless
	// read-only helper container mounting the host upgrade state directory.
	helperName := "doops-upgrade-read-" + RandomHex(8)
	payload := map[string]interface{}{
		"Image":      helperImage,
		"Entrypoint": []string{"python3", "-c", "import pathlib, sys; p = pathlib.Path(sys.argv[1]); sys.stdout.write(p.read_text(encoding='utf-8')) if p.is_file() else sys.exit(44)"},
		"Cmd":        []string{"/state/" + container + "/verified.json"},
		"HostConfig": map[string]interface{}{
			"NetworkMode": "none",
			"AutoRemove":  false,
			"Binds":       []string{dockerUpgradeStateRoot + ":/state:ro"},
		},
	}
	status, data, err := c.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(helperName), payload)
	if err != nil || status >= 400 {
		return nil, false, fmt.Errorf("docker read verified store helper failed")
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" {
		return nil, false, fmt.Errorf("docker read verified store helper returned no id")
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _, _ = c.do(cleanCtx, http.MethodDelete, "/containers/"+url.PathEscape(created.ID)+"?force=1", nil)
	}()
	if status, _, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/start", nil); err != nil || status >= 400 {
		return nil, false, fmt.Errorf("docker start verified store helper failed")
	}
	status, waitData, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/wait", nil)
	if err != nil || status >= 400 {
		return nil, false, fmt.Errorf("docker wait verified store helper failed")
	}
	var waited struct {
		StatusCode int `json:"StatusCode"`
	}
	_ = json.Unmarshal(waitData, &waited)
	if waited.StatusCode == 44 {
		return nil, false, nil
	}
	if waited.StatusCode != 0 {
		return nil, false, fmt.Errorf("docker verified store helper exited %d", waited.StatusCode)
	}
	status, logsData, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(created.ID)+"/logs?stdout=1&stderr=0", nil)
	if err != nil || status >= 400 {
		return nil, false, fmt.Errorf("docker read verified store logs failed")
	}
	return []byte(demuxDockerStreamBytes(logsData)), true, nil
}

func (c *UnixDockerUpgradeClient) HostDockerAuthPath() string {
	for _, p := range c.authPaths {
		info, err := os.Stat(p)
		if err == nil && info.Mode().IsRegular() {
			return "/root/.docker/config.json"
		}
	}
	return ""
}

func extractSingleTarFile(archiveBytes []byte, maxSize int64) ([]byte, bool, error) {
	tr := tar.NewReader(bytes.NewReader(archiveBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if hdr.Size > maxSize {
			return nil, false, fmt.Errorf("archive entry exceeds size limit")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSize+1))
		if err != nil {
			return nil, false, err
		}
		if int64(len(data)) > maxSize {
			return nil, false, fmt.Errorf("archive entry exceeds size limit")
		}
		return data, true, nil
	}
}

func demuxDockerStreamBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var out bytes.Buffer
	pos := 0
	for pos+8 <= len(raw) {
		streamType := raw[pos]
		if (streamType != 0 && streamType != 1 && streamType != 2) || raw[pos+1] != 0 || raw[pos+2] != 0 || raw[pos+3] != 0 {
			return string(raw)
		}
		frameLen := int(binary.BigEndian.Uint32(raw[pos+4 : pos+8]))
		pos += 8
		if frameLen < 0 || pos+frameLen > len(raw) {
			return string(raw)
		}
		out.Write(raw[pos : pos+frameLen])
		pos += frameLen
	}
	if pos != len(raw) {
		return string(raw)
	}
	return out.String()
}

func (p UpgradeProcess) effectiveUpgradeMode(requestedMode, requestedNamespace string) string {
	mode := strings.TrimSpace(requestedMode)
	if mode == "" || mode == "auto" {
		ns := strings.TrimSpace(requestedNamespace)
		if ns == DockerUpgradeNamespace {
			return DockerUpgradeNamespace
		}
		if ns != "" {
			return "k8s"
		}
		if strings.TrimSpace(p.Namespace) != "" && strings.TrimSpace(p.Namespace) != DockerUpgradeNamespace {
			return "k8s"
		}
		if p.DetectMode != nil {
			return p.DetectMode()
		}
		return detectAgentUpgradeMode()
	}
	if mode == "container" {
		return DockerUpgradeNamespace
	}
	return mode
}

func (p UpgradeProcess) dockerClient() (dockerUpgradeClient, error) {
	if p.Docker != nil {
		return p.Docker, nil
	}
	client := defaultDockerUpgradeClient()
	if client == nil {
		return nil, fmt.Errorf("category=docker_host_access_unavailable Docker self-upgrade requires a reachable host Docker socket (/var/run/docker.sock or /host/var/run/docker.sock); for isolated hosts use backend/scripts/release-host-agent.sh")
	}
	return client, nil
}

func validateDockerContainerName(name string) error {
	if !dockerContainerNamePattern.MatchString(name) {
		return fmt.Errorf("category=invalid_upgrade_request invalid docker container name %q", name)
	}
	return nil
}

func dryRunDockerAgentUpgrade(args AgentUpgradeParams) (string, error) {
	image := strings.TrimSpace(args.Image)
	if image == "" {
		return "", fmt.Errorf("image is required")
	}
	if _, _, _, err := ParseUpgradeImage(image); err != nil {
		return "", err
	}
	if ns := strings.TrimSpace(args.Namespace); ns != "" && ns != DockerUpgradeNamespace {
		return "", fmt.Errorf("category=invalid_upgrade_request docker self-upgrade does not accept Kubernetes namespace %q", ns)
	}
	container := FirstNonEmptyString(args.Container, args.Workload, args.Release, selfUpgradeContainer)
	if err := validateDockerContainerName(container); err != nil {
		return "", err
	}
	return fmt.Sprintf(
		"dry-run: image=%s runtime=docker namespace=%s container=%s; a sibling Docker controller container will back up and replace that container and roll back automatically if verification fails",
		image, DockerUpgradeNamespace, container,
	), nil
}

func dockerContainerIdentity(c dockerContainerInspect) (string, string) {
	envMap := map[string]string{}
	for _, entry := range c.Config.Env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = strings.TrimSpace(v)
		}
	}
	cluster := envMap["DOOPS_GATEWAY_CLUSTER"]
	instance := envMap["DOOPS_GATEWAY_INSTANCE"]
	for i := 0; i < len(c.Config.Cmd); i++ {
		arg := c.Config.Cmd[i]
		switch {
		case (arg == "-cluster" || arg == "--cluster") && i+1 < len(c.Config.Cmd):
			cluster = strings.TrimSpace(c.Config.Cmd[i+1])
			i++
		case strings.HasPrefix(arg, "-cluster="):
			cluster = strings.TrimSpace(strings.TrimPrefix(arg, "-cluster="))
		case strings.HasPrefix(arg, "--cluster="):
			cluster = strings.TrimSpace(strings.TrimPrefix(arg, "--cluster="))
		case (arg == "-instance" || arg == "--instance") && i+1 < len(c.Config.Cmd):
			instance = strings.TrimSpace(c.Config.Cmd[i+1])
			i++
		case strings.HasPrefix(arg, "-instance="):
			instance = strings.TrimSpace(strings.TrimPrefix(arg, "-instance="))
		case strings.HasPrefix(arg, "--instance="):
			instance = strings.TrimSpace(strings.TrimPrefix(arg, "--instance="))
		}
	}
	return cluster, instance
}

func currentDockerContainerIDFromMountinfo() string {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, "/docker/containers/") {
			continue
		}
		if match := dockerContainerIDHexRe.FindString(line); match != "" {
			return match
		}
	}
	return ""
}

func (p UpgradeProcess) resolveDockerTargetContainer(ctx context.Context, client dockerUpgradeClient, args AgentUpgradeParams) (dockerContainerInspect, error) {
	if ns := strings.TrimSpace(args.Namespace); ns != "" && ns != DockerUpgradeNamespace {
		return dockerContainerInspect{}, fmt.Errorf("category=invalid_upgrade_request docker self-upgrade does not accept Kubernetes namespace %q", ns)
	}
	if strings.TrimSpace(p.Cluster) == "" || strings.TrimSpace(p.Instance) == "" {
		return dockerContainerInspect{}, fmt.Errorf("category=docker_identity_mismatch agent cluster and instance are required for docker self-upgrade")
	}

	explicit := FirstNonEmptyString(args.Container, args.Workload, args.Release)
	var target dockerContainerInspect
	var found bool
	var err error
	if explicit != "" {
		if err := validateDockerContainerName(explicit); err != nil {
			return dockerContainerInspect{}, err
		}
		target, found, err = client.InspectContainer(ctx, explicit)
		if err != nil {
			return dockerContainerInspect{}, fmt.Errorf("category=docker_api_failed inspect target container failed")
		}
		if !found {
			return dockerContainerInspect{}, fmt.Errorf("category=docker_container_unresolved target container %s was not found", explicit)
		}
	} else {
		// 1. Try explicit container ID from mountinfo or hostname.
		for _, hint := range []string{currentDockerContainerIDFromMountinfo(), strings.TrimSpace(p.Hostname)} {
			if hint == "" {
				continue
			}
			cand, ok, inspectErr := client.InspectContainer(ctx, hint)
			if inspectErr == nil && ok && cand.State.Running {
				cl, inst := dockerContainerIdentity(cand)
				if cl == p.Cluster && inst == p.Instance {
					target = cand
					found = true
					break
				}
			}
		}
		// 2. Fallback: scan running containers and require a unique identity match.
		if !found {
			list, listErr := client.ListContainers(ctx, false, nil)
			if listErr != nil {
				return dockerContainerInspect{}, fmt.Errorf("category=docker_api_failed list containers failed")
			}
			var matches []dockerContainerInspect
			for _, item := range list {
				if item.Labels[DockerUpgradeLabelKey] == "true" {
					continue
				}
				cand, ok, inspectErr := client.InspectContainer(ctx, item.ID)
				if inspectErr != nil || !ok || !cand.State.Running {
					continue
				}
				cl, inst := dockerContainerIdentity(cand)
				if cl == p.Cluster && inst == p.Instance {
					matches = append(matches, cand)
				}
			}
			if len(matches) != 1 {
				return dockerContainerInspect{}, fmt.Errorf("category=docker_container_unresolved expected exactly one running Docker container for %s/%s, found %d", p.Cluster, p.Instance, len(matches))
			}
			target = matches[0]
			found = true
		}
	}

	if !found || !target.State.Running || target.HostConfig.AutoRemove {
		return dockerContainerInspect{}, fmt.Errorf("category=docker_container_unrecoverable target container must be running and non-AutoRemove")
	}
	if target.Config.Labels["com.docker.compose.project"] != "" {
		return dockerContainerInspect{}, fmt.Errorf("category=docker_compose_unsupported compose-managed Docker Agents require their Compose controller")
	}
	cl, inst := dockerContainerIdentity(target)
	if cl != p.Cluster || inst != p.Instance {
		return dockerContainerInspect{}, fmt.Errorf("category=docker_identity_mismatch target container identity does not match %s/%s", p.Cluster, p.Instance)
	}
	for _, mount := range target.Mounts {
		dest := strings.TrimRight(strings.TrimSpace(mount.Destination), "/")
		if dest == "" || dest == "/app" || strings.HasPrefix(dest, "/app/") {
			return dockerContainerInspect{}, fmt.Errorf("category=docker_mount_masks_release_artifact container mount masks /app release artifact")
		}
	}
	if err := validateDockerContainerName(target.cleanName()); err != nil {
		return dockerContainerInspect{}, err
	}
	return target, nil
}

func (p UpgradeProcess) requireNoActiveDockerUpgrade(ctx context.Context, client dockerUpgradeClient, targetContainer string) error {
	items, err := client.ListContainers(ctx, true, []string{DockerUpgradeLabelKey + "=true"})
	if err != nil {
		return fmt.Errorf("category=docker_api_failed list active docker upgrade controllers failed")
	}
	for _, item := range items {
		if item.Labels[DockerUpgradeTargetLabelKey] != targetContainer {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(item.State))
		if state == "running" || state == "created" || state == "restarting" {
			name := ""
			if len(item.Names) > 0 {
				name = strings.TrimPrefix(item.Names[0], "/")
			}
			return fmt.Errorf("category=upgrade_busy docker self-upgrade controller %s is already running", name)
		}
	}
	return nil
}

func buildDockerControllerPayload(
	controllerImage string,
	jobName string,
	targetContainer string,
	cluster string,
	instance string,
	phase string,
	args AgentUpgradeParams,
	digest string,
	authHostPath string,
	rollbackSpec *dockerRollbackSpec,
) map[string]interface{} {
	labels := map[string]string{
		DockerUpgradeLabelKey:              "true",
		DockerUpgradeTargetLabelKey:        targetContainer,
		"doops.sh/release":                 targetContainer,
		"doops.sh/workload":                targetContainer,
		"doops.sh/image":                   strings.TrimSpace(args.Image),
		"doops.sh/digest":                  digest,
		"doops.sh/upgrade-operation-id":    args.UpgradeOperationID,
		"doops.sh/expected-release-commit": args.ExpectedReleaseCommit,
		"doops.sh/source-commit":           args.SourceCommit,
		"doops.sh/ci-url":                  args.CIURL,
		"doops.sh/requester-id":            args.RequesterID,
		"doops.sh/audit-id":                fmt.Sprint(args.AuditID),
		"doops.sh/session-id":              args.SessionID,
		"doops.sh/phase":                   phase,
		"doops.sh/created-at":              time.Now().UTC().Format(time.RFC3339Nano),
		"doops.sh/job":                     jobName,
	}
	env := []string{
		"DOOPS_UPGRADE_PHASE=" + phase,
		"DOOPS_UPGRADE_OPERATION_ID=" + args.UpgradeOperationID,
		"DOOPS_UPGRADE_JOB=" + jobName,
		"DOOPS_UPGRADE_CONTAINER=" + targetContainer,
		"DOOPS_UPGRADE_CLUSTER=" + cluster,
		"DOOPS_UPGRADE_INSTANCE=" + instance,
		"DOOPS_UPGRADE_IMAGE=" + strings.TrimSpace(args.Image),
		"DOOPS_UPGRADE_EXPECTED_RELEASE_COMMIT=" + args.ExpectedReleaseCommit,
		"DOOPS_UPGRADE_SOURCE_COMMIT=" + args.SourceCommit,
		"DOOPS_UPGRADE_CI_URL=" + args.CIURL,
		"DOOPS_UPGRADE_REQUESTER_ID=" + args.RequesterID,
		"DOOPS_UPGRADE_SESSION_ID=" + args.SessionID,
		"DOOPS_UPGRADE_AUDIT_ID=" + fmt.Sprint(args.AuditID),
	}
	if args.AllowMissingRollbackBaseline {
		env = append(env, "DOOPS_UPGRADE_ALLOW_MISSING_ROLLBACK_BASELINE=1")
	}
	if rollbackSpec != nil {
		env = append(env,
			"DOOPS_UPGRADE_REVISION="+strconv.Itoa(rollbackSpec.revision),
			"DOOPS_UPGRADE_ROLLBACK_IMAGE_ID="+rollbackSpec.imageID,
			"DOOPS_UPGRADE_ROLLBACK_CONTAINER="+rollbackSpec.backupName,
			"DOOPS_UPGRADE_ROLLBACK_CONTAINER_ID="+rollbackSpec.backupID,
		)
	}
	binds := []string{
		"/var/run/docker.sock:/var/run/docker.sock",
		dockerUpgradeStateRoot + ":" + dockerUpgradeStateRoot,
	}
	if authHostPath != "" {
		binds = append(binds, authHostPath+":/run/docker-auth/config.json:ro")
	}
	return map[string]interface{}{
		"Image":      controllerImage,
		"Entrypoint": []string{"python3", "-u", "-c", selfUpgradeDockerControllerScript},
		"Cmd":        []string{},
		"Env":        env,
		"Labels":     labels,
		"HostConfig": map[string]interface{}{
			"AutoRemove":    false,
			"Binds":         binds,
			"RestartPolicy": map[string]interface{}{"Name": "no"},
		},
	}
}

func (p UpgradeProcess) startDockerSelfUpgrade(ctx context.Context, args AgentUpgradeParams) (string, error) {
	_, _, digest, err := ParseUpgradeImage(args.Image)
	if err != nil {
		return "", err
	}
	client, err := p.dockerClient()
	if err != nil {
		return "", err
	}
	if err := client.Ping(ctx); err != nil {
		return "", fmt.Errorf("category=docker_host_access_unavailable host Docker Engine is unreachable")
	}
	target, err := p.resolveDockerTargetContainer(ctx, client, args)
	if err != nil {
		return "", err
	}
	containerName := target.cleanName()
	if err := p.requireNoActiveDockerUpgrade(ctx, client, containerName); err != nil {
		return "", err
	}

	phase := agentUpgradePhase(args)
	jobName := SelfUpgradeJobName(args.UpgradeOperationID, phase)
	controllerImage := FirstNonEmptyString(target.Image, target.Config.Image)
	if !args.Preflight {
		// In apply, prefer running the sibling controller from the candidate image
		// when preflight has already pulled it onto the host Docker daemon.
		if present, inspectErr := client.InspectImage(ctx, strings.TrimSpace(args.Image)); inspectErr == nil && present {
			controllerImage = strings.TrimSpace(args.Image)
		}
	}
	if controllerImage == "" {
		return "", fmt.Errorf("category=docker_container_unrecoverable current container image could not be resolved")
	}

	payload := buildDockerControllerPayload(
		controllerImage, jobName, containerName, p.Cluster, p.Instance, phase, args, digest, client.HostDockerAuthPath(), nil,
	)
	if err := client.CreateAndStartController(ctx, jobName, payload); err != nil {
		if errors.Is(err, errDockerContainerExists) {
			return "", fmt.Errorf("category=upgrade_job_exists this operation phase already has a controller container; observe the existing job")
		}
		return "", fmt.Errorf("category=upgrade_job_create_unknown start docker upgrade controller failed job=%s namespace=%s", jobName, DockerUpgradeNamespace)
	}
	return fmt.Sprintf(
		"self-upgrade-accepted job=%s namespace=%s release=%s workload=%s image=%s digest=%s expected_release_commit=%s upgrade_operation_id=%s phase=%s",
		jobName, DockerUpgradeNamespace, containerName, containerName, strings.TrimSpace(args.Image), digest, args.ExpectedReleaseCommit, args.UpgradeOperationID, phase,
	), nil
}

type dockerRollbackSpec struct {
	image      string
	digest     string
	imageID    string
	revision   int
	commit     string
	backupName string
	backupID   string
}

type dockerVerifiedStore struct {
	SchemaVersion int                                 `json:"schemaVersion"`
	Release       string                              `json:"release"`
	Workload      string                              `json:"workload"`
	Revisions     map[string]dockerVerifiedStoreEntry `json:"revisions"`
}

type dockerVerifiedStoreEntry struct {
	Image             string `json:"image"`
	ImageID           string `json:"image_id"`
	RuntimeDigest     string `json:"runtime_digest"`
	ReleaseCommit     string `json:"release_commit"`
	ContainerID       string `json:"container_id"`
	BackupContainer   string `json:"backup_container"`
	BackupContainerID string `json:"backup_container_id"`
	OperationID       string `json:"upgrade_operation_id"`
	Job               string `json:"job"`
	Phase             string `json:"phase"`
	Outcome           string `json:"outcome"`
	Stage             string `json:"verification_stage"`
}

func (p UpgradeProcess) dockerRollbackTarget(ctx context.Context, client dockerUpgradeClient, target dockerContainerInspect) (dockerRollbackSpec, error) {
	containerName := target.cleanName()
	helperImage := FirstNonEmptyString(target.Image, target.Config.Image)
	raw, found, err := client.ReadVerifiedStore(ctx, containerName, helperImage)
	if err != nil {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_evidence_invalid read verified docker rollback store failed")
	}
	if !found || len(bytes.TrimSpace(raw)) == 0 {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_evidence_invalid verified docker rollback evidence is missing; use the authorized external controller")
	}
	var store dockerVerifiedStore
	if json.Unmarshal(raw, &store) != nil || store.SchemaVersion != 1 || store.Release != containerName || store.Workload != containerName {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_evidence_invalid verified docker rollback evidence is invalid")
	}

	currentRev := 0
	for key, entry := range store.Revisions {
		rev, parseErr := strconv.Atoi(key)
		if parseErr != nil || rev <= 0 {
			continue
		}
		if entry.ContainerID == target.ID && rev > currentRev {
			currentRev = rev
		}
	}
	if currentRev == 0 {
		for key := range store.Revisions {
			rev, parseErr := strconv.Atoi(key)
			if parseErr == nil && rev > currentRev {
				currentRev = rev
			}
		}
	}

	previousRev := 0
	for key, entry := range store.Revisions {
		rev, parseErr := strconv.Atoi(key)
		if parseErr != nil || rev <= 0 || rev >= currentRev || rev <= previousRev {
			continue
		}
		if entry.Outcome != "succeeded" || entry.Image == "" {
			continue
		}
		if entry.Phase == "apply" && entry.Stage != "baseline" && entry.Stage != "rollback" {
			if entry.OperationID == "" || entry.Job != SelfUpgradeJobName(entry.OperationID, "apply") {
				continue
			}
			receipt, receiptErr := p.readDockerUpgradeReceipt(ctx, client, containerName, entry.Job, entry.OperationID)
			if receiptErr != nil || receipt["outcome"] != "succeeded" || receipt["release"] != containerName ||
				receipt["workload"] != containerName || receipt["revision"] != rev || receipt["release_commit"] != entry.ReleaseCommit {
				continue
			}
		}
		previousRev = rev
	}
	if previousRev == 0 {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_evidence_invalid no previously verified docker revision")
	}
	verified := store.Revisions[strconv.Itoa(previousRev)]
	if !buildrelease.ValidCommit(verified.ReleaseCommit) || verified.Outcome != "succeeded" {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_commit_unknown historical docker revision %d has no verified release_commit", previousRev)
	}
	_, digest, err := ParsePinnedImage(verified.Image)
	if err != nil {
		return dockerRollbackSpec{}, fmt.Errorf("category=rollback_evidence_invalid rollback requires an immutable historical image: %w", err)
	}
	return dockerRollbackSpec{
		image:      verified.Image,
		digest:     digest,
		imageID:    verified.ImageID,
		revision:   previousRev,
		commit:     verified.ReleaseCommit,
		backupName: verified.BackupContainer,
		backupID:   verified.BackupContainerID,
	}, nil
}

func (p UpgradeProcess) startDockerRollback(ctx context.Context, args AgentUpgradeParams) (string, error) {
	if strings.TrimSpace(args.Image) != "" {
		return "", fmt.Errorf("rollback does not take an image")
	}
	client, err := p.dockerClient()
	if err != nil {
		return "", err
	}
	if err := client.Ping(ctx); err != nil {
		return "", fmt.Errorf("category=docker_host_access_unavailable host Docker Engine is unreachable")
	}
	target, err := p.resolveDockerTargetContainer(ctx, client, args)
	if err != nil {
		return "", err
	}
	containerName := target.cleanName()
	if err := p.requireNoActiveDockerUpgrade(ctx, client, containerName); err != nil {
		return "", err
	}
	rb, err := p.dockerRollbackTarget(ctx, client, target)
	if err != nil {
		return "", err
	}
	jobName := SelfUpgradeJobName(args.UpgradeOperationID, "rollback")
	controllerImage := FirstNonEmptyString(target.Image, target.Config.Image)
	if controllerImage == "" {
		return "", fmt.Errorf("category=docker_container_unrecoverable current container image could not be resolved")
	}
	args.Image = rb.image
	args.ExpectedReleaseCommit = rb.commit
	payload := buildDockerControllerPayload(
		controllerImage, jobName, containerName, p.Cluster, p.Instance, "rollback", args, rb.digest, client.HostDockerAuthPath(), &rb,
	)
	if err := client.CreateAndStartController(ctx, jobName, payload); err != nil {
		if errors.Is(err, errDockerContainerExists) {
			return "", fmt.Errorf("category=upgrade_job_exists this rollback phase already has a controller container; observe the existing job")
		}
		return "", fmt.Errorf("category=upgrade_job_create_unknown start docker rollback controller failed job=%s namespace=%s", jobName, DockerUpgradeNamespace)
	}
	return fmt.Sprintf(
		"self-upgrade-accepted job=%s namespace=%s release=%s workload=%s image=%s digest=%s expected_release_commit=%s upgrade_operation_id=%s phase=rollback",
		jobName, DockerUpgradeNamespace, containerName, containerName, rb.image, rb.digest, rb.commit, args.UpgradeOperationID,
	), nil
}

func (p UpgradeProcess) readDockerUpgradeReceipt(ctx context.Context, client dockerUpgradeClient, container, jobName, operationID string) (map[string]interface{}, error) {
	raw, found, err := client.ReadReceipt(ctx, container, jobName)
	if err != nil {
		return nil, fmt.Errorf("category=upgrade_receipt_unavailable operation receipt could not be read")
	}
	if !found || len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("category=upgrade_receipt_missing operation receipt is missing")
	}
	if len(raw) > 256*1024 {
		return nil, fmt.Errorf("category=upgrade_receipt_invalid operation receipt exceeds size limit")
	}
	var receipt selfUpgradeReceipt
	if json.Unmarshal(raw, &receipt) != nil {
		return nil, fmt.Errorf("category=upgrade_receipt_invalid operation receipt JSON is invalid")
	}
	receiptName := strings.Replace(jobName, "doops-self-upgrade-", "doops-upgrade-receipt-", 1)
	return validateUpgradeReceipt(receipt, jobName, DockerUpgradeNamespace, operationID, receiptName)
}

func (p UpgradeProcess) observeDockerSelfUpgrade(ctx context.Context, args AgentUpgradeParams) (string, error) {
	jobName := strings.TrimSpace(args.ObserveJob)
	if !selfUpgradeJobPattern.MatchString(jobName) {
		return "", fmt.Errorf("category=invalid_upgrade_request observe_job must name a doops self-upgrade job")
	}
	client, err := p.dockerClient()
	if err != nil {
		return "", err
	}
	if err := client.Ping(ctx); err != nil {
		return "", fmt.Errorf("category=docker_host_access_unavailable host Docker Engine is unreachable")
	}
	ctrl, found, err := client.InspectContainer(ctx, jobName)
	if err != nil {
		return "", fmt.Errorf("category=docker_api_failed inspect docker upgrade controller failed")
	}
	if found && (ctrl.Config.Labels["doops.sh/upgrade-operation-id"] != args.UpgradeOperationID ||
		SelfUpgradeJobName(args.UpgradeOperationID, ctrl.Config.Labels["doops.sh/phase"]) != jobName) {
		return "", fmt.Errorf("category=upgrade_operation_mismatch controller container does not belong to upgrade_operation_id")
	}

	targetContainer := FirstNonEmptyString(
		ctrl.Config.Labels[DockerUpgradeTargetLabelKey],
		ctrl.Config.Labels["doops.sh/release"],
		args.Container,
		args.Release,
		args.Workload,
		selfUpgradeContainer,
	)

	header := fmt.Sprintf("job=%s namespace=%s phase=observe upgrade_operation_id=%s", jobName, DockerUpgradeNamespace, args.UpgradeOperationID)
	for _, field := range []string{"release", "image", "digest", "expected_release_commit", "phase"} {
		value := ctrl.Config.Labels["doops.sh/"+strings.ReplaceAll(field, "_", "-")]
		if field == "phase" {
			field = "job_phase"
		}
		if value != "" {
			header += " " + field + "=" + value
		}
	}
	if found && ctrl.controllerPhase() == "running" {
		return fmt.Sprintf("self-upgrade-running %s", header), nil
	}

	receipt, receiptErr := p.readDockerUpgradeReceipt(ctx, client, targetContainer, jobName, args.UpgradeOperationID)
	if receiptErr == nil {
		if found && receipt["outcome"] != ctrl.controllerPhase() {
			return "", fmt.Errorf("category=upgrade_receipt_conflict controller container and durable receipt disagree")
		}
		for _, key := range []string{"release", "workload", "image", "expected_release_commit"} {
			expected := ctrl.Config.Labels["doops.sh/"+strings.ReplaceAll(key, "_", "-")]
			if found && expected != "" && receipt[key] != expected {
				return "", fmt.Errorf("category=upgrade_receipt_conflict controller container and receipt identity disagree")
			}
		}
		evidence, _ := json.Marshal(receipt)
		return fmt.Sprintf("self-upgrade-%s %s\n%s", receipt["outcome"], header, evidence), nil
	}
	if !found || ctrl.controllerPhase() == "succeeded" {
		return "", receiptErr
	}
	logs, _ := client.ContainerLogs(ctx, jobName, 80)
	category := FirstNonEmptyString(SelfUpgradeFailureCategory(logs), "upgrade_job_failed")
	evidence, _ := json.Marshal(map[string]string{
		"category": category, "receipt_error": SelfUpgradeFailureCategory(receiptErr.Error()),
	})
	return fmt.Sprintf("self-upgrade-failed %s category=%s\n%s", header, category, evidence), nil
}
