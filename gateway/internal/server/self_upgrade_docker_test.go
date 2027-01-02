package server

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testDockerCanary      = "synthetic-docker-enroll-canary-998877"
	testDockerOldDigest   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testDockerOldImageID  = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testDockerNewImageID  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testDockerOldContID   = "1111111111111111111111111111111111111111111111111111111111111111"
	testDockerOldImageRef = "registry.example/doops@sha256:" + testDockerOldDigest
)

type fakeDockerContainer struct {
	ID              string
	Name            string
	ImageID         string
	Running         bool
	Status          string
	ExitCode        int
	StartedAt       string
	RestartCount    int
	Config          map[string]interface{}
	HostConfig      map[string]interface{}
	NetworkSettings map[string]interface{}
	Mounts          []map[string]interface{}
	Logs            string
	ReceiptCopy     []byte
}

type fakeDockerExec struct {
	ContainerID string
	Cmd         []string
	ExitCode    int
	Output      string
}

type mockDockerDaemon struct {
	t           *testing.T
	socketPath  string
	stateRoot   string
	listener    net.Listener
	server      *http.Server
	mu          sync.Mutex
	containers  map[string]*fakeDockerContainer
	images      map[string]map[string]interface{}
	execs       map[string]*fakeDockerExec
	nextSeq     int
	pullErr     string
	newCommit   string
	oldCommit   string
	newReadyRC  int
	oldReadyRC  int
	pullCount   int
	createdBody map[string]interface{}
}

func newMockDockerDaemon(t *testing.T) *mockDockerDaemon {
	t.Helper()
	// macOS caps Unix socket paths to ~104 chars, so keep the socket dir short.
	sockDir, err := os.MkdirTemp("", "doops-dkr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")
	stateRoot := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	d := &mockDockerDaemon{
		t:          t,
		socketPath: sockPath,
		stateRoot:  stateRoot,
		containers: map[string]*fakeDockerContainer{},
		images:     map[string]map[string]interface{}{},
		execs:      map[string]*fakeDockerExec{},
		newCommit:  testUpgradeCommit,
		oldCommit:  testBaselineCommit,
		newReadyRC: 0,
		oldReadyRC: 0,
	}

	// Pre-register baseline image and running agent container.
	d.images[testDockerOldImageID] = map[string]interface{}{
		"Id":          testDockerOldImageID,
		"RepoDigests": []string{testDockerOldImageRef},
		"RepoTags":    []string{"registry.example/doops:v0.3.119"},
		"Config": map[string]interface{}{
			"Labels": map[string]interface{}{
				"org.opencontainers.image.revision": testBaselineCommit,
				"org.opencontainers.image.version":  "v0.3.119",
			},
		},
	}
	d.images[testDockerOldImageRef] = d.images[testDockerOldImageID]

	d.containers[testDockerOldContID] = &fakeDockerContainer{
		ID:        testDockerOldContID,
		Name:      "/doops-agent",
		ImageID:   testDockerOldImageID,
		Running:   true,
		Status:    "running",
		StartedAt: "2026-12-08T08:00:00Z",
		Config: map[string]interface{}{
			"Hostname": testDockerOldContID[:12],
			"Image":    testDockerOldImageRef,
			"Cmd":      []string{"-listen", "0.0.0.0", "-gateway-url", "https://gateway.example", "-cluster", "hdu-exam", "-instance", "node-121"},
			"Env": []string{
				"DOOPS_GATEWAY_CLUSTER=hdu-exam",
				"DOOPS_GATEWAY_INSTANCE=node-121",
				"DOOPS_AGENT_ENROLL_TOKEN=" + testDockerCanary,
			},
			"Labels": map[string]interface{}{
				"operator.example/owner": "ops",
			},
		},
		HostConfig: map[string]interface{}{
			"Privileged":    true,
			"PidMode":       "host",
			"NetworkMode":   "exam-net",
			"AutoRemove":    false,
			"RestartPolicy": map[string]interface{}{"Name": "unless-stopped"},
			"Binds":         []string{"/srv/state:/root/.agent", "/:/host:ro"},
		},
		NetworkSettings: map[string]interface{}{
			"Networks": map[string]interface{}{
				"exam-net": map[string]interface{}{
					"Aliases":    []string{testDockerOldContID[:12], "agent-alias"},
					"EndpointID": "ep-stale",
					"NetworkID":  "net-stale",
				},
			},
		},
		Mounts: []map[string]interface{}{
			{"Destination": "/root/.agent", "Source": "/srv/state"},
			{"Destination": "/host", "Source": "/"},
		},
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	d.listener = ln
	d.server = &http.Server{Handler: http.HandlerFunc(d.serveHTTP)}
	go func() { _ = d.server.Serve(ln) }()
	t.Cleanup(func() {
		_ = d.server.Close()
		_ = ln.Close()
	})
	return d
}

func (d *mockDockerDaemon) client() *agentserver.UnixDockerUpgradeClient {
	return agentserver.NewUnixDockerUpgradeClient(d.socketPath, []string{d.stateRoot}, nil)
}

func (d *mockDockerDaemon) clientSocketOnly() *agentserver.UnixDockerUpgradeClient {
	// Point stateDirs to a non-existent path so ReadReceipt exercises Docker /archive fallback.
	return agentserver.NewUnixDockerUpgradeClient(d.socketPath, []string{filepath.Join(d.stateRoot, "unmounted")}, nil)
}

func dockerFrame(streamType byte, text string) []byte {
	payload := []byte(text)
	hdr := make([]byte, 8)
	hdr[0] = streamType
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
	return append(hdr, payload...)
}

func (d *mockDockerDaemon) findLocked(idOrName string) *fakeDockerContainer {
	if c, ok := d.containers[idOrName]; ok {
		return c
	}
	want := "/" + strings.TrimPrefix(idOrName, "/")
	for _, c := range d.containers {
		if c.Name == want || strings.HasPrefix(c.ID, idOrName) {
			return c
		}
	}
	return nil
}

func (d *mockDockerDaemon) inspectJSONLocked(c *fakeDockerContainer) map[string]interface{} {
	return map[string]interface{}{
		"Id":           c.ID,
		"Name":         c.Name,
		"Image":        c.ImageID,
		"RestartCount": c.RestartCount,
		"State": map[string]interface{}{
			"Status":    c.Status,
			"Running":   c.Running,
			"ExitCode":  c.ExitCode,
			"StartedAt": c.StartedAt,
		},
		"Config":          c.Config,
		"HostConfig":      c.HostConfig,
		"NetworkSettings": c.NetworkSettings,
		"Mounts":          c.Mounts,
	}
}

func (d *mockDockerDaemon) serveHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/_ping":
		_, _ = w.Write([]byte("OK"))
		return
	case r.Method == http.MethodGet && path == "/info":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"Architecture": "x86_64", "Name": "hdu-exam-121"})
		return
	case r.Method == http.MethodPost && path == "/images/create":
		d.pullCount++
		if d.pullErr != "" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": d.pullErr})
			return
		}
		fromImage := r.URL.Query().Get("fromImage")
		tag := r.URL.Query().Get("tag")
		ref := fromImage
		if strings.HasPrefix(tag, "sha256:") {
			ref = fromImage + "@" + tag
		} else if tag != "" {
			ref = fromImage + ":" + tag
		}
		imgObj := map[string]interface{}{
			"Id":          testDockerNewImageID,
			"RepoDigests": []string{fromImage + "@sha256:" + testPinnedDigest},
			"RepoTags":    []string{fromImage + ":v0.3.127"},
			"Config": map[string]interface{}{
				"Labels": map[string]interface{}{
					"org.opencontainers.image.revision": d.newCommit,
					"org.opencontainers.image.version":  "v0.3.127",
				},
			},
		}
		d.images[ref] = imgObj
		d.images[testDockerNewImageID] = imgObj
		d.images[fromImage+"@sha256:"+testPinnedDigest] = imgObj
		_, _ = w.Write([]byte(`{"status":"Pull complete"}` + "\n"))
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		ref, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json"))
		if img, ok := d.images[ref]; ok {
			_ = json.NewEncoder(w).Encode(img)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
		return
	case r.Method == http.MethodGet && path == "/containers/json":
		all := r.URL.Query().Get("all") == "1" || r.URL.Query().Get("all") == "true"
		var filterLabels []string
		if rawFilters := r.URL.Query().Get("filters"); rawFilters != "" {
			var parsed map[string][]string
			_ = json.Unmarshal([]byte(rawFilters), &parsed)
			filterLabels = parsed["label"]
		}
		out := []map[string]interface{}{}
		for _, c := range d.containers {
			if !all && !c.Running {
				continue
			}
			labels := map[string]string{}
			if raw, ok := c.Config["Labels"].(map[string]interface{}); ok {
				for k, v := range raw {
					labels[k] = fmt.Sprint(v)
				}
			} else if rawS, ok := c.Config["Labels"].(map[string]string); ok {
				for k, v := range rawS {
					labels[k] = v
				}
			}
			matched := true
			for _, lf := range filterLabels {
				k, v, hasEq := strings.Cut(lf, "=")
				if hasEq && labels[k] != v {
					matched = false
					break
				}
				if !hasEq {
					if _, ok := labels[k]; !ok {
						matched = false
						break
					}
				}
			}
			if !matched {
				continue
			}
			out = append(out, map[string]interface{}{
				"Id":      c.ID,
				"Names":   []string{c.Name},
				"Image":   fmt.Sprint(c.Config["Image"]),
				"ImageID": c.ImageID,
				"State":   c.Status,
				"Created": time.Now().Unix(),
				"Labels":  labels,
			})
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	case r.Method == http.MethodPost && path == "/containers/create":
		name := strings.TrimPrefix(r.URL.Query().Get("name"), "/")
		if name != "" && d.findLocked(name) != nil {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		d.nextSeq++
		cid := fmt.Sprintf("%064x", d.nextSeq+1000)
		imgRef := fmt.Sprint(body["Image"])
		imgID := testDockerNewImageID
		if img, ok := d.images[imgRef]; ok {
			imgID = fmt.Sprint(img["Id"])
		} else if imgRef == testDockerOldImageID {
			imgID = testDockerOldImageID
		}
		hostCfg, _ := body["HostConfig"].(map[string]interface{})
		if hostCfg == nil {
			hostCfg = map[string]interface{}{}
		}
		netSettings := map[string]interface{}{"Networks": map[string]interface{}{}}
		if nc, ok := body["NetworkingConfig"].(map[string]interface{}); ok {
			if eps, ok := nc["EndpointsConfig"].(map[string]interface{}); ok {
				netSettings["Networks"] = eps
			}
		}
		cfg := map[string]interface{}{}
		for k, v := range body {
			if k == "HostConfig" || k == "NetworkingConfig" {
				continue
			}
			cfg[k] = v
		}
		if _, hasHostname := cfg["Hostname"]; !hasHostname {
			cfg["Hostname"] = cid[:12]
		}
		c := &fakeDockerContainer{
			ID:              cid,
			Name:            "/" + name,
			ImageID:         imgID,
			Running:         false,
			Status:          "created",
			Config:          cfg,
			HostConfig:      hostCfg,
			NetworkSettings: netSettings,
			Mounts:          []map[string]interface{}{},
		}
		if strings.Contains(name, "replacement") || strings.Contains(name, "rollback-new") {
			d.createdBody = body
		}
		d.containers[cid] = c
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": cid})
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(d.inspectJSONLocked(c))
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		// Short-lived -version probe container exits immediately with the image's commit.
		if labels, _ := c.Config["Labels"].(map[string]interface{}); labels["doops.sh/self-upgrade-probe"] == "true" {
			commit := d.newCommit
			if c.ImageID == testDockerOldImageID {
				commit = d.oldCommit
			}
			c.Running = false
			c.Status = "exited"
			c.ExitCode = 0
			c.Logs = fmt.Sprintf("release=v0.3.127 commit=%s\n", commit)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		c.Running = true
		c.Status = "running"
		c.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stop"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/stop"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		c.Running = false
		c.Status = "exited"
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/rename"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/rename"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		newName := strings.TrimPrefix(r.URL.Query().Get("name"), "/")
		if other := d.findLocked(newName); other != nil && other.ID != c.ID {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		c.Name = "/" + newName
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
		idOrName, _ := url.PathUnescape(strings.TrimPrefix(path, "/containers/"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		delete(d.containers, c.ID)
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/wait"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/wait"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": c.ExitCode})
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/logs"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/logs"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write(dockerFrame(1, c.Logs))
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/archive"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/archive"))
		c := d.findLocked(idOrName)
		if c == nil || len(c.ReceiptCopy) == 0 {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{
			Name: "doops-upgrade-receipt.json",
			Mode: 0o600,
			Size: int64(len(c.ReceiptCopy)),
		})
		_, _ = tw.Write(c.ReceiptCopy)
		_ = tw.Close()
		_, _ = w.Write(buf.Bytes())
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/exec"):
		idOrName, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/exec"))
		c := d.findLocked(idOrName)
		if c == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var req struct {
			Cmd []string `json:"Cmd"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		d.nextSeq++
		eid := fmt.Sprintf("exec-%d", d.nextSeq)
		rc := 0
		out := ""
		if len(req.Cmd) >= 2 && req.Cmd[0] == "/app/doops-agent" && req.Cmd[1] == "-version" {
			if c.ImageID == testDockerOldImageID {
				out = fmt.Sprintf("release=v0.3.119 commit=%s\n", d.oldCommit)
			} else {
				out = fmt.Sprintf("release=v0.3.127 commit=%s\n", d.newCommit)
			}
		} else if len(req.Cmd) >= 1 && req.Cmd[0] == "curl" {
			if c.ImageID == testDockerOldImageID {
				rc = d.oldReadyRC
			} else {
				rc = d.newReadyRC
			}
			if rc == 0 {
				out = "ok"
			}
		}
		d.execs[eid] = &fakeDockerExec{ContainerID: c.ID, Cmd: req.Cmd, ExitCode: rc, Output: out}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": eid})
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start"):
		eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/start")
		ex := d.execs[eid]
		if ex == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write(dockerFrame(1, ex.Output))
		return
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
		eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/json")
		ex := d.execs[eid]
		if ex == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"ExitCode": ex.ExitCode})
		return
	default:
		http.Error(w, "unhandled "+r.Method+" "+path, http.StatusNotFound)
	}
}

// runControllerContainer executes the real embedded Python sibling controller
// script stored in the mock container's Entrypoint against this mock Unix socket.
func (d *mockDockerDaemon) runControllerContainer(t *testing.T, jobName string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for docker controller execution tests")
	}
	d.mu.Lock()
	ctrl := d.findLocked(jobName)
	if ctrl == nil {
		d.mu.Unlock()
		t.Fatalf("controller container %s not created", jobName)
	}
	rawEP, _ := ctrl.Config["Entrypoint"].([]interface{})
	rawEnv, _ := ctrl.Config["Env"].([]interface{})
	d.mu.Unlock()

	if len(rawEP) != 4 || fmt.Sprint(rawEP[0]) != "python3" {
		t.Fatalf("unexpected controller entrypoint: %#v", rawEP)
	}
	script := fmt.Sprint(rawEP[3])
	receiptCopyFile := filepath.Join(t.TempDir(), "receipt-copy.json")

	cmd := exec.Command("python3", "-u", "-c", script)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"DOOPS_UPGRADE_DOCKER_SOCKET=" + d.socketPath,
		"DOOPS_UPGRADE_STATE_ROOT=" + d.stateRoot,
		"DOOPS_UPGRADE_RECEIPT_COPY=" + receiptCopyFile,
		"DOOPS_UPGRADE_VERIFY_TIMEOUT_SEC=3",
		"DOOPS_UPGRADE_STABILITY_DELAY_SEC=0.05",
		"DOOPS_UPGRADE_POLL_INTERVAL_SEC=0.05",
		"DOOPS_UPGRADE_DEADLINE_SEC=30",
	}
	for _, entry := range rawEnv {
		env = append(env, fmt.Sprint(entry))
	}
	cmd.Env = env
	outBytes, runErr := cmd.CombinedOutput()
	exitCode := 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("exec python3 controller: %v", runErr)
		}
	}
	receiptCopy, _ := os.ReadFile(receiptCopyFile)

	d.mu.Lock()
	ctrl = d.findLocked(jobName)
	if ctrl != nil {
		ctrl.Running = false
		ctrl.Status = "exited"
		ctrl.ExitCode = exitCode
		ctrl.Logs = string(outBytes)
		ctrl.ReceiptCopy = receiptCopy
	}
	d.mu.Unlock()
	return string(outBytes), exitCode
}

func assertNoDockerCanaryLeak(t *testing.T, stateRoot string, texts ...string) {
	t.Helper()
	for i, text := range texts {
		if strings.Contains(text, testDockerCanary) {
			t.Fatalf("canary secret leaked in text[%d]", i)
		}
	}
	_ = filepath.Walk(stateRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("state file %s has overly broad permissions %o", path, info.Mode().Perm())
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil && strings.Contains(string(data), testDockerCanary) {
			t.Fatalf("canary secret leaked into %s", path)
		}
		return nil
	})
}

func testDockerUpgradeProcess(daemon *mockDockerDaemon) agentserver.UpgradeProcess {
	return agentserver.UpgradeProcess{
		Hostname:   testDockerOldContID[:12],
		Cluster:    "hdu-exam",
		Instance:   "node-121",
		Docker:     daemon.client(),
		DetectMode: func() string { return agentserver.DockerUpgradeNamespace },
	}
}

func TestDockerSelfUpgradeDryRun(t *testing.T) {
	proc := agentserver.UpgradeProcess{
		Cluster:    "hdu-exam",
		Instance:   "node-121",
		DetectMode: func() string { return agentserver.DockerUpgradeNamespace },
	}
	out, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		Mode:   "docker",
		Image:  testPinnedImage(),
		DryRun: true,
	}, proc)
	if err != nil {
		t.Fatalf("docker dry-run failed: %v", err)
	}
	if !strings.HasPrefix(out, "dry-run: ") || !strings.Contains(out, "runtime=docker") ||
		!strings.Contains(out, "container=doops-agent") || !strings.Contains(out, "sibling Docker controller") {
		t.Fatalf("unexpected docker dry-run output: %s", out)
	}
	if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		Mode:      "docker",
		Namespace: "kube-system",
		Image:     testPinnedImage(),
		DryRun:    true,
	}, proc); err == nil || !strings.Contains(err.Error(), "Kubernetes namespace") {
		t.Fatalf("expected K8s namespace rejection in docker mode, got %v", err)
	}
}

func TestDockerSelfUpgradePreflightApplyObserveAndRollbackEndToEnd(t *testing.T) {
	daemon := newMockDockerDaemon(t)
	proc := testDockerUpgradeProcess(daemon)
	opID := "upgrade_docker_e2e_01"

	// 1. Preflight acceptance starts sibling controller on current image.
	preOut, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID:    opID,
		ExpectedReleaseCommit: testUpgradeCommit,
		SourceCommit:          testUpgradeCommit,
		RequesterID:           "usr_admin",
		SessionID:             "docker-e2e",
		AuditID:               42,
		Image:                 testPinnedImage(),
		Mode:                  "auto",
		Preflight:             true,
	}, proc)
	if err != nil {
		t.Fatalf("docker preflight accept failed: %v", err)
	}
	preJob := agentserver.SelfUpgradeJobName(opID, "preflight")
	if !strings.HasPrefix(preOut, "self-upgrade-accepted ") ||
		!strings.Contains(preOut, "job="+preJob) ||
		!strings.Contains(preOut, "namespace=docker") ||
		!strings.Contains(preOut, "release=doops-agent") {
		t.Fatalf("unexpected preflight acceptance: %s", preOut)
	}

	// Observe while running.
	runObs, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID: opID,
		ObserveJob:         preJob,
		Namespace:          "docker",
	}, proc)
	if err != nil || !strings.HasPrefix(runObs, "self-upgrade-running ") {
		t.Fatalf("expected running observation, got err=%v out=%s", err, runObs)
	}

	// Execute real Python preflight controller.
	preLogs, preRC := daemon.runControllerContainer(t, preJob)
	if preRC != 0 {
		t.Fatalf("preflight controller exited %d:\n%s", preRC, preLogs)
	}
	// Preflight must not mutate the live container.
	daemon.mu.Lock()
	if !daemon.containers[testDockerOldContID].Running || daemon.containers[testDockerOldContID].Name != "/doops-agent" {
		daemon.mu.Unlock()
		t.Fatal("preflight mutated the running container")
	}
	daemon.mu.Unlock()

	// Observe preflight success (also test socket-only archive fallback!).
	procSocketOnly := proc
	procSocketOnly.Docker = daemon.clientSocketOnly()
	preObs, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID: opID,
		ObserveJob:         preJob,
		Namespace:          "docker",
	}, procSocketOnly)
	if err != nil || !strings.HasPrefix(preObs, "self-upgrade-succeeded ") {
		t.Fatalf("expected preflight success via archive fallback, got err=%v out=%s", err, preObs)
	}

	// 2. Apply acceptance & execution.
	applyOut, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID:    opID,
		ExpectedReleaseCommit: testUpgradeCommit,
		SourceCommit:          testUpgradeCommit,
		RequesterID:           "usr_admin",
		SessionID:             "docker-e2e",
		AuditID:               43,
		Image:                 testPinnedImage(),
		Mode:                  "docker",
	}, proc)
	if err != nil {
		t.Fatalf("docker apply accept failed: %v", err)
	}
	applyJob := agentserver.SelfUpgradeJobName(opID, "apply")
	if !strings.HasPrefix(applyOut, "self-upgrade-accepted ") || !strings.Contains(applyOut, "job="+applyJob) {
		t.Fatalf("unexpected apply acceptance: %s", applyOut)
	}
	// Candidate image was pulled during preflight, so apply controller runs on candidate image.
	daemon.mu.Lock()
	ctrlApply := daemon.findLocked(applyJob)
	if ctrlApply == nil || fmt.Sprint(ctrlApply.Config["Image"]) != testPinnedImage() {
		daemon.mu.Unlock()
		t.Fatalf("expected apply controller to use candidate image, got %#v", ctrlApply)
	}
	daemon.mu.Unlock()

	applyLogs, applyRC := daemon.runControllerContainer(t, applyJob)
	if applyRC != 0 {
		t.Fatalf("apply controller exited %d:\n%s", applyRC, applyLogs)
	}

	// Verify replacement container preserved env, mounts, custom network, and cleared stale ID hostname.
	daemon.mu.Lock()
	live := daemon.findLocked("doops-agent")
	if live == nil || !live.Running || live.ID == testDockerOldContID || live.ImageID != testDockerNewImageID {
		daemon.mu.Unlock()
		t.Fatalf("expected running replacement container, got %#v", live)
	}
	if fmt.Sprint(live.Config["Hostname"]) == testDockerOldContID[:12] {
		daemon.mu.Unlock()
		t.Fatalf("replacement container kept stale old container-ID hostname")
	}
	envJoined := fmt.Sprint(live.Config["Env"])
	if !strings.Contains(envJoined, "DOOPS_AGENT_ENROLL_TOKEN="+testDockerCanary) {
		daemon.mu.Unlock()
		t.Fatalf("replacement container lost preserved enrollment token env")
	}
	if _, hasCustomNet := live.NetworkSettings["Networks"].(map[string]interface{})["exam-net"]; !hasCustomNet {
		daemon.mu.Unlock()
		t.Fatalf("replacement container lost custom network exam-net: %#v", live.NetworkSettings)
	}
	oldBackup := daemon.containers[testDockerOldContID]
	if oldBackup == nil || oldBackup.Running || !strings.HasPrefix(oldBackup.Name, "/doops-agent-rollback-") {
		daemon.mu.Unlock()
		t.Fatalf("expected stopped renamed backup container, got %#v", oldBackup)
	}
	daemon.mu.Unlock()

	// Observe apply success and verify structured response fields.
	applyResp := agentserver.BuildAgentUpgradeResponseWithProcess(1, mustMarshalJSON(t, agentserver.AgentUpgradeParams{
		UpgradeOperationID: opID,
		ObserveJob:         applyJob,
		Namespace:          "docker",
	}), proc)
	resMap := applyResp.Result.(map[string]interface{})
	if resMap["isError"] != false {
		t.Fatalf("expected apply observe success, got %#v", resMap)
	}
	sc := resMap["structuredContent"].(map[string]interface{})
	revNum, revOK := agentserver.NumericID(sc["revision"])
	if sc["outcome"] != "succeeded" || sc["release_commit"] != testUpgradeCommit ||
		sc["runtime_digest"] != "sha256:"+testPinnedDigest || sc["node"] != "hdu-exam-121" || !revOK || revNum != 2 {
		t.Fatalf("unexpected apply verification evidence: %#v", sc)
	}

	// 3. Explicit rollback restores baseline revision 1 from retained backup container.
	rbOpID := "upgrade_docker_rb_01"
	rbOut, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID: rbOpID,
		RequesterID:        "usr_admin",
		SessionID:          "docker-e2e",
		AuditID:            44,
		Namespace:          "docker",
		Release:            "doops-agent",
		Rollback:           true,
	}, proc)
	if err != nil {
		t.Fatalf("docker rollback accept failed: %v", err)
	}
	rbJob := agentserver.SelfUpgradeJobName(rbOpID, "rollback")
	if !strings.Contains(rbOut, "expected_release_commit="+testBaselineCommit) || !strings.Contains(rbOut, "phase=rollback") {
		t.Fatalf("unexpected rollback acceptance: %s", rbOut)
	}
	rbLogs, rbRC := daemon.runControllerContainer(t, rbJob)
	if rbRC != 0 {
		t.Fatalf("rollback controller exited %d:\n%s", rbRC, rbLogs)
	}
	daemon.mu.Lock()
	restored := daemon.findLocked("doops-agent")
	if restored == nil || !restored.Running || restored.ID != testDockerOldContID {
		daemon.mu.Unlock()
		t.Fatalf("expected rollback to restore original backup container %s, got %#v", testDockerOldContID, restored)
	}
	daemon.mu.Unlock()

	rbObs, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID: rbOpID,
		ObserveJob:         rbJob,
		Namespace:          "docker",
	}, proc)
	if err != nil || !strings.HasPrefix(rbObs, "self-upgrade-succeeded ") {
		t.Fatalf("expected rollback observe success, got err=%v out=%s", err, rbObs)
	}
	assertNoDockerCanaryLeak(t, daemon.stateRoot, preOut, preLogs, preObs, applyOut, applyLogs, rbOut, rbLogs, rbObs)
}

func TestDockerSelfUpgradeAutoRollsBackOnReadinessFailure(t *testing.T) {
	daemon := newMockDockerDaemon(t)
	daemon.newReadyRC = 7 // Simulate replacement failing /health/ready
	proc := testDockerUpgradeProcess(daemon)
	opID := "upgrade_docker_fail_rb"

	applyOut, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID:    opID,
		ExpectedReleaseCommit: testUpgradeCommit,
		RequesterID:           "usr_admin",
		SessionID:             "docker-rb-auto",
		AuditID:               51,
		Image:                 testPinnedImage(),
		Mode:                  "docker",
	}, proc)
	if err != nil {
		t.Fatalf("apply accept failed: %v", err)
	}
	applyJob := agentserver.SelfUpgradeJobName(opID, "apply")
	logs, rc := daemon.runControllerContainer(t, applyJob)
	if rc == 0 {
		t.Fatalf("expected apply controller to fail when /health/ready fails:\n%s", logs)
	}
	daemon.mu.Lock()
	restored := daemon.findLocked("doops-agent")
	if restored == nil || !restored.Running || restored.ID != testDockerOldContID {
		daemon.mu.Unlock()
		t.Fatalf("expected automatic rollback to restore old container, got %#v", restored)
	}
	daemon.mu.Unlock()

	resp := agentserver.BuildAgentUpgradeResponseWithProcess(2, mustMarshalJSON(t, agentserver.AgentUpgradeParams{
		UpgradeOperationID: opID,
		ObserveJob:         applyJob,
		Namespace:          "docker",
	}), proc)
	resMap := resp.Result.(map[string]interface{})
	if resMap["isError"] != true {
		t.Fatalf("expected isError=true for failed apply, got %#v", resMap)
	}
	sc := resMap["structuredContent"].(map[string]interface{})
	if sc["outcome"] != "failed" || sc["rollback_outcome"] != "succeeded" || sc["release_commit"] != testBaselineCommit {
		t.Fatalf("expected rollback_outcome=succeeded with baseline commit, got %#v", sc)
	}
	assertNoDockerCanaryLeak(t, daemon.stateRoot, applyOut, logs, fmt.Sprint(sc))
}

func TestDockerSelfUpgradeExplicitRollbackRecreatesWhenBackupRemoved(t *testing.T) {
	daemon := newMockDockerDaemon(t)
	proc := testDockerUpgradeProcess(daemon)
	opID := "upgrade_docker_recreate"

	if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID:    opID,
		ExpectedReleaseCommit: testUpgradeCommit,
		RequesterID:           "usr_admin",
		SessionID:             "docker-recreate",
		AuditID:               61,
		Image:                 testPinnedImage(),
		Mode:                  "docker",
	}, proc); err != nil {
		t.Fatalf("apply accept failed: %v", err)
	}
	if logs, rc := daemon.runControllerContainer(t, agentserver.SelfUpgradeJobName(opID, "apply")); rc != 0 {
		t.Fatalf("apply failed (%d):\n%s", rc, logs)
	}
	// Delete the stopped backup container to force pinned-image recreation path.
	daemon.mu.Lock()
	delete(daemon.containers, testDockerOldContID)
	daemon.mu.Unlock()

	rbOpID := "upgrade_docker_recreate_rb"
	if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
		UpgradeOperationID: rbOpID,
		RequesterID:        "usr_admin",
		SessionID:          "docker-recreate",
		AuditID:            62,
		Namespace:          "docker",
		Release:            "doops-agent",
		Rollback:           true,
	}, proc); err != nil {
		t.Fatalf("rollback accept failed: %v", err)
	}
	rbJob := agentserver.SelfUpgradeJobName(rbOpID, "rollback")
	if logs, rc := daemon.runControllerContainer(t, rbJob); rc != 0 {
		t.Fatalf("recreate rollback failed (%d):\n%s", rc, logs)
	}
	daemon.mu.Lock()
	restored := daemon.findLocked("doops-agent")
	if restored == nil || !restored.Running || restored.ImageID != testDockerOldImageID {
		daemon.mu.Unlock()
		t.Fatalf("expected recreated container on baseline image, got %#v", restored)
	}
	daemon.mu.Unlock()
}

func TestDockerSelfUpgradeFailClosedGuards(t *testing.T) {
	t.Run("rejects compose managed container", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		daemon.containers[testDockerOldContID].Config["Labels"] = map[string]interface{}{"com.docker.compose.project": "doops"}
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-compose", ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, testDockerUpgradeProcess(daemon))
		if err == nil || !strings.Contains(err.Error(), "docker_compose_unsupported") {
			t.Fatalf("expected docker_compose_unsupported, got %v", err)
		}
	})

	t.Run("rejects auto-remove container", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		daemon.containers[testDockerOldContID].HostConfig["AutoRemove"] = true
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-autorm", ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, testDockerUpgradeProcess(daemon))
		if err == nil || !strings.Contains(err.Error(), "docker_container_unrecoverable") {
			t.Fatalf("expected docker_container_unrecoverable, got %v", err)
		}
	})

	t.Run("rejects mount masking /app", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		daemon.containers[testDockerOldContID].Mounts = append(daemon.containers[testDockerOldContID].Mounts, map[string]interface{}{"Destination": "/app/doops-agent", "Source": "/tmp/fake"})
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-mask", ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, testDockerUpgradeProcess(daemon))
		if err == nil || !strings.Contains(err.Error(), "docker_mount_masks_release_artifact") {
			t.Fatalf("expected docker_mount_masks_release_artifact, got %v", err)
		}
	})

	t.Run("rejects cluster/instance mismatch", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		proc := testDockerUpgradeProcess(daemon)
		proc.Instance = "other-node"
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-ident", ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Container: "doops-agent", Preflight: true,
		}, proc)
		if err == nil || !strings.Contains(err.Error(), "docker_identity_mismatch") {
			t.Fatalf("expected docker_identity_mismatch, got %v", err)
		}
	})

	t.Run("rejects concurrent active controller with upgrade_busy", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		daemon.containers["9999"] = &fakeDockerContainer{
			ID: "9999", Name: "/doops-self-upgrade-000000000000000000000000-apply",
			Running: true, Status: "running",
			Config: map[string]interface{}{
				"Image": testDockerOldImageRef,
				"Labels": map[string]interface{}{
					agentserver.DockerUpgradeLabelKey:       "true",
					agentserver.DockerUpgradeTargetLabelKey: "doops-agent",
				},
			},
		}
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-busy", ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, testDockerUpgradeProcess(daemon))
		if err == nil || !strings.Contains(err.Error(), "upgrade_busy") {
			t.Fatalf("expected upgrade_busy, got %v", err)
		}
	})

	t.Run("preflight fails closed on candidate commit mismatch", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		daemon.newCommit = strings.Repeat("c", 40)
		proc := testDockerUpgradeProcess(daemon)
		opID := "op-bad-commit"
		if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: opID, ExpectedReleaseCommit: testUpgradeCommit,
			RequesterID: "usr_admin", SessionID: "s1", AuditID: 71,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, proc); err != nil {
			t.Fatalf("preflight accept failed: %v", err)
		}
		job := agentserver.SelfUpgradeJobName(opID, "preflight")
		if _, rc := daemon.runControllerContainer(t, job); rc == 0 {
			t.Fatal("expected preflight controller to fail on commit mismatch")
		}
		obs, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: opID, ObserveJob: job, Namespace: "docker",
		}, proc)
		if err != nil || !strings.HasPrefix(obs, "self-upgrade-failed ") || !strings.Contains(obs, "upgrade_commit_mismatch") {
			t.Fatalf("expected upgrade_commit_mismatch failure, got err=%v out=%s", err, obs)
		}
	})

	t.Run("preflight fails closed on missing rollback baseline image", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		delete(daemon.images, testDockerOldImageID)
		proc := testDockerUpgradeProcess(daemon)
		opID := "op-no-baseline"
		if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: opID, ExpectedReleaseCommit: testUpgradeCommit,
			RequesterID: "usr_admin", SessionID: "s1", AuditID: 72,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, proc); err != nil {
			t.Fatalf("preflight accept failed: %v", err)
		}
		job := agentserver.SelfUpgradeJobName(opID, "preflight")
		if _, rc := daemon.runControllerContainer(t, job); rc == 0 {
			t.Fatal("expected preflight to fail when baseline image is missing")
		}
		obs, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: opID, ObserveJob: job, Namespace: "docker",
		}, proc)
		if err != nil || !strings.Contains(obs, "rollback_baseline_image_unavailable") {
			t.Fatalf("expected rollback_baseline_image_unavailable, got err=%v out=%s", err, obs)
		}
	})

	t.Run("observe rejects mismatched operation id", func(t *testing.T) {
		daemon := newMockDockerDaemon(t)
		proc := testDockerUpgradeProcess(daemon)
		opID := "op-owner-1"
		if _, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: opID, ExpectedReleaseCommit: testUpgradeCommit,
			Image: testPinnedImage(), Mode: "docker", Preflight: true,
		}, proc); err != nil {
			t.Fatalf("preflight accept failed: %v", err)
		}
		job := agentserver.SelfUpgradeJobName(opID, "preflight")
		_, err := agentserver.UpgradeAgent(context.Background(), agentserver.AgentUpgradeParams{
			UpgradeOperationID: "op-other-2", ObserveJob: job, Namespace: "docker",
		}, proc)
		if err == nil || !strings.Contains(err.Error(), "upgrade_operation_mismatch") {
			t.Fatalf("expected upgrade_operation_mismatch, got %v", err)
		}
	})

	t.Run("audit metadata preserves docker mode and container", func(t *testing.T) {
		raw := mustMarshalJSON(t, map[string]interface{}{
			"mode":      "docker",
			"container": "doops-agent",
			"image":     testPinnedImage(),
		})
		prepared, err := prepareUpgradeAuditArguments(raw, TokenAuth{UserID: "usr_1"}, 99)
		if err != nil {
			t.Fatalf("prepareUpgradeAuditArguments failed: %v", err)
		}
		summary := summarizeUpgradeAudit(prepared)
		if !strings.Contains(summary, "mode=docker") || !strings.Contains(summary, "container=doops-agent") {
			t.Fatalf("audit summary missing docker metadata: %s", summary)
		}
	})
}

func mustMarshalJSON(t *testing.T, v interface{}) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
