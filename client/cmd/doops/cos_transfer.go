package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	cosGatewayPutMaxBytes       = int64(16 << 20)
	cosSnapshotExecutableSchema = "doops.sh/cos-snapshot-executable/v1"
)

// cosIOStall bounds a half-open COS transfer. Progress resets the deadline,
// so a large snapshot can finish while a stalled socket cannot wait forever.
var cosIOStall = 60 * time.Second

// cosDo uses the process transport, including a test CA installed on
// http.DefaultTransport, and adds a stall deadline on the socket.
func cosDo(req *http.Request) (*http.Response, error) {
	return (&http.Client{Transport: cosRoundTripper()}).Do(req)
}

func cosRoundTripper() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		return http.DefaultTransport
	}
	tr := base.Clone()
	next := tr.DialContext
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if next != nil {
			conn, err = next(ctx, network, addr)
		} else {
			conn, err = dialer.DialContext(ctx, network, addr)
		}
		if err != nil {
			return nil, err
		}
		return &stallConn{Conn: conn}, nil
	}
	if tr.TLSHandshakeTimeout == 0 {
		tr.TLSHandshakeTimeout = 10 * time.Second
	}
	if tr.ResponseHeaderTimeout == 0 {
		tr.ResponseHeaderTimeout = 60 * time.Second
	}
	return tr
}

type stallConn struct{ net.Conn }

func (c *stallConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(cosIOStall))
	return c.Conn.Read(p)
}

func (c *stallConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(cosIOStall))
	return c.Conn.Write(p)
}

type cosObjectResult struct {
	Storage         string            `json:"storage"`
	Bucket          string            `json:"bucket"`
	Key             string            `json:"key"`
	URL             string            `json:"url"`
	Method          string            `json:"method"`
	Headers         map[string]string `json:"headers"`
	Size            int64             `json:"size"`
	Commit          string            `json:"commit"`
	ContentB64      string            `json:"content_b64"`
	WorkspaceStatus string            `json:"workspace_status"`
}

type cosTransfer interface {
	Probe() error
	ProbeSnapshot() error
	Put(kind, rel string, body []byte) (cosObjectResult, error)
	PutFile(kind, rel, filePath string, size int64) (cosObjectResult, error)
	Get(kind, rel string) ([]byte, error)
	PresignGet(kind, rel string) (cosObjectResult, error)
	Sync(commit string) (string, error)
}

func normalizeStorageMode(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "cos":
		return "cos", nil
	case "gateway":
		return "gateway", nil
	default:
		return "", fmt.Errorf("storage must be cos or gateway")
	}
}

func cosCategories() []string {
	return []string{
		"cos_not_configured",
		"cos_credential_missing",
		"cos_credential_invalid",
		"cos_bucket_mismatch",
		"cos_bucket_unavailable",
		"cos_key_rejected",
		"cos_gateway_put_limit",
		"cos_size_mismatch",
		"cos_put_failed",
		"cos_object_missing",
		"cos_manifest_invalid",
		"cos_snapshot_permissions_missing",
		"cos_snapshot_executable_unsupported",
		"cos_agent_snapshot_executable_unsupported",
		"cos_workspace_not_synced",
		"cos_workspace_not_updated",
		"audit_unavailable",
		"forbidden",
	}
}

func cosError(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, category := range cosCategories() {
		if strings.Contains(message, category) {
			switch category {
			case "cos_snapshot_permissions_missing":
				return fmt.Errorf("cos_snapshot_permissions_missing: push again from the original source to record executable files")
			case "cos_snapshot_executable_unsupported":
				return fmt.Errorf("cos_snapshot_executable_unsupported: upgrade the Gateway before uploading snapshots")
			case "cos_agent_snapshot_executable_unsupported":
				return fmt.Errorf("cos_agent_snapshot_executable_unsupported: upgrade the Agent before syncing snapshots")
			case "cos_not_configured", "cos_credential_missing", "cos_bucket_unavailable":
				return fmt.Errorf("%s", withNext(category, "rerun with --storage gateway (local relay, for environments without COS)"))
			}
			return fmt.Errorf("%s", category)
		}
	}
	return err
}

type gatewayCOS struct {
	client *MCPClient
}

func newGatewayCOS(server Server, token, session string) (*gatewayCOS, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("gateway_auth_missing")
	}
	client := NewMCPClient(server, NewSessionStore(), session, false)
	client.Token = token
	return &gatewayCOS{client: client}, nil
}

func (g *gatewayCOS) call(operation, kind, rel string, extra map[string]interface{}) (cosObjectResult, error) {
	if kind == "snapshots" && (operation == "put" || operation == "presign_put" || operation == "confirm" || operation == "sync") {
		g.client.mu.Lock()
		g.client.requireCOSSnapshotExecutable = true
		g.client.mu.Unlock()
	}
	args := map[string]interface{}{
		"operation": operation,
		"kind":      kind,
		"path":      rel,
	}
	for key, value := range extra {
		args[key] = value
	}
	var result cosObjectResult
	if err := g.client.CallStructured("doops_cos", args, &result); err != nil {
		return cosObjectResult{}, cosError(err)
	}
	if result.Storage != "" && result.Storage != "cos" {
		return cosObjectResult{}, fmt.Errorf("cos_credential_invalid")
	}
	return result, nil
}

func (g *gatewayCOS) Probe() error {
	_, err := g.call("probe", "", "latest.json", nil)
	return err
}

func (g *gatewayCOS) ProbeSnapshot() error {
	g.client.mu.Lock()
	g.client.requireCOSSnapshotExecutable = true
	g.client.mu.Unlock()
	return g.Probe()
}

// Called with the client lock held, against the capabilities of its current
// connection. Agent protocols cannot establish what the Gateway understands.
func (c *MCPClient) cosSnapshotGatewayErrorLocked() error {
	if !c.requireCOSSnapshotExecutable {
		return nil
	}
	protocols, _ := c.capabilities["gatewayProtocols"].(map[string]interface{})
	protocol, _ := protocols["cosSnapshotExecutable"].(map[string]interface{})
	if protocol["schemaVersion"] != cosSnapshotExecutableSchema || protocol["executable"] != true {
		return fmt.Errorf("cos_snapshot_executable_unsupported: upgrade the Gateway before uploading snapshots")
	}
	return nil
}

func (g *gatewayCOS) Put(kind, rel string, body []byte) (cosObjectResult, error) {
	if int64(len(body)) > cosGatewayPutMaxBytes {
		return cosObjectResult{}, fmt.Errorf("cos_gateway_put_limit")
	}
	return g.call("put", kind, rel, map[string]interface{}{
		"content_b64": base64.StdEncoding.EncodeToString(body),
		"size":        int64(len(body)),
	})
}

func (g *gatewayCOS) PutFile(kind, rel, filePath string, size int64) (cosObjectResult, error) {
	if size <= cosGatewayPutMaxBytes {
		body, err := os.ReadFile(filePath)
		if err != nil {
			return cosObjectResult{}, err
		}
		return g.Put(kind, rel, body)
	}
	presign, err := g.call("presign_put", kind, rel, map[string]interface{}{"size": size})
	if err != nil {
		return cosObjectResult{}, err
	}
	file, err := os.Open(filePath)
	if err != nil {
		return cosObjectResult{}, err
	}
	defer file.Close()
	if err := putPresigned(presign, file, size); err != nil {
		return cosObjectResult{}, err
	}
	return g.call("confirm", kind, rel, map[string]interface{}{"size": size})
}

func (g *gatewayCOS) Get(kind, rel string) ([]byte, error) {
	result, err := g.call("get", kind, rel, nil)
	if err != nil {
		return nil, err
	}
	if result.ContentB64 == "" {
		return []byte{}, nil
	}
	return base64.StdEncoding.DecodeString(result.ContentB64)
}

func (g *gatewayCOS) PresignGet(kind, rel string) (cosObjectResult, error) {
	return g.call("presign_get", kind, rel, nil)
}

func (g *gatewayCOS) Sync(commit string) (string, error) {
	result, err := g.call("sync", "snapshots", commit, nil)
	if err != nil {
		return "", err
	}
	return result.WorkspaceStatus, nil
}

func (g *gatewayCOS) Close() {
	if g != nil && g.client != nil {
		g.client.Close()
	}
}

func putPresigned(presign cosObjectResult, body io.Reader, size int64) error {
	method := presign.Method
	if method == "" {
		method = http.MethodPut
	}
	req, err := http.NewRequest(method, presign.URL, body)
	if err != nil {
		return fmt.Errorf("cos_put_failed")
	}
	req.ContentLength = size
	for key, value := range presign.Headers {
		if strings.EqualFold(key, "Host") {
			continue
		}
		req.Header.Set(key, value)
	}
	resp, err := cosDo(req)
	if err != nil {
		return fmt.Errorf("cos_put_failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("cos_put_failed")
	}
	return nil
}

func downloadPresigned(rawURL, dest string, size int64, executable bool) error {
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	resp, err := cosDo(req)
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cos_object_missing")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	output, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer output.Close()
	limit := size
	if limit < 0 {
		limit = 0
	}
	written, err := io.Copy(output, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	if written != size {
		return fmt.Errorf("cos_size_mismatch")
	}
	return output.Chmod(mode)
}

func localRelPath(root, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("cos_key_rejected")
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("cos_key_rejected")
	}
	dest := filepath.Join(root, filepath.FromSlash(clean))
	relative, err := filepath.Rel(root, dest)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("cos_key_rejected")
	}
	return dest, nil
}

type cosManifestFile struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Executable *bool  `json:"executable"`
}

type cosSnapshotManifest struct {
	Commit string            `json:"commit"`
	Files  []cosManifestFile `json:"files"`
}

func uploadCOSSnapshot(root string, files []string, commit string, transfer cosTransfer) (string, error) {
	manifest := cosSnapshotManifest{Commit: commit}
	tree, err := gitCommandOutput(root, "ls-tree", "-r", "-z", commit)
	if err != nil {
		return "", err
	}
	executables := make(map[string]bool)
	for _, entry := range strings.Split(tree, "\x00") {
		if entry == "" {
			continue
		}
		header, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 {
			return "", fmt.Errorf("invalid snapshot tree")
		}
		if fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			return "", fmt.Errorf("cos_snapshot_file_type_unsupported: %s", name)
		}
		executables[name] = fields[0] == "100755"
	}
	for _, rel := range files {
		if rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			continue
		}
		executable, ok := executables[rel]
		if !ok {
			return "", fmt.Errorf("snapshot file is missing from commit: %s", rel)
		}
		manifest.Files = append(manifest.Files, cosManifestFile{Path: rel, Size: info.Size(), Executable: &executable})
	}
	for _, file := range manifest.Files {
		full := filepath.Join(root, filepath.FromSlash(file.Path))
		if _, err := transfer.PutFile("snapshots", commit+"/"+file.Path, full, file.Size); err != nil {
			return "", err
		}
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	if _, err := transfer.Put("snapshots", commit+"/.doops/manifest.json", body); err != nil {
		return "", err
	}
	pointer, err := json.Marshal(map[string]string{"commit": commit})
	if err != nil {
		return "", err
	}
	if _, err := transfer.Put("snapshots", "latest.json", pointer); err != nil {
		return "", err
	}
	return transfer.Sync(commit)
}

func runCOSWrite(server Server, session, credential, token, relPath string, body []byte, transfer cosTransfer) (cosObjectResult, error) {
	modeTransfer, closeTransfer, err := ensureCOSTransfer(server, session, token, transfer)
	if err != nil {
		return cosObjectResult{}, err
	}
	defer closeTransfer()
	if err := modeTransfer.Probe(); err != nil {
		return cosObjectResult{}, err
	}
	if int64(len(body)) <= cosGatewayPutMaxBytes {
		return modeTransfer.Put("files", relPath, body)
	}
	file, err := os.CreateTemp("", "doops-cos-write-")
	if err != nil {
		return cosObjectResult{}, err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err := file.Write(body); err != nil {
		file.Close()
		return cosObjectResult{}, err
	}
	if err := file.Close(); err != nil {
		return cosObjectResult{}, err
	}
	return modeTransfer.PutFile("files", relPath, name, int64(len(body)))
}

func runCOSRead(server Server, session, credential, token, relPath string, transfer cosTransfer) (cosObjectResult, error) {
	modeTransfer, closeTransfer, err := ensureCOSTransfer(server, session, token, transfer)
	if err != nil {
		return cosObjectResult{}, err
	}
	defer closeTransfer()
	if err := modeTransfer.Probe(); err != nil {
		return cosObjectResult{}, err
	}
	return modeTransfer.PresignGet("files", relPath)
}

func downloadPresignedIntoRoot(root *os.Root, rawURL, rel string, size int64, executable bool) error {
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	cleanRel := filepath.FromSlash(path.Clean(strings.TrimSpace(rel)))
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("cos_key_rejected")
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	resp, err := cosDo(req)
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cos_object_missing")
	}
	parent := filepath.Dir(cleanRel)
	if parent != "." && parent != "" {
		current := ""
		for _, component := range strings.Split(parent, string(os.PathSeparator)) {
			if component == "" || component == "." {
				continue
			}
			current = filepath.Join(current, component)
			if err := root.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return err
			}
		}
	}
	if info, err := root.Lstat(cleanRel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("cos_key_rejected: refusing to write through symlink %s", cleanRel)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	output, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer output.Close()
	limit := size
	if limit < 0 {
		limit = 0
	}
	written, err := io.Copy(output, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("cos_object_missing")
	}
	if written != size {
		return fmt.Errorf("cos_size_mismatch")
	}
	return output.Chmod(mode)
}

func pullCOS(server Server, dest, session, credential, token, commit string, transfer cosTransfer) error {
	return pullCOSWithForce(server, dest, session, credential, token, commit, false, transfer)
}

func pullCOSWithForce(server Server, dest, session, credential, token, commit string, force bool, transfer cosTransfer) error {
	if strings.TrimSpace(session) == "" {
		return fmt.Errorf("session ID 必传：请通过 -session 指定要拉取的远端工作区")
	}
	if strings.TrimSpace(dest) == "" {
		dest = session
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("解析目标路径失败: %v", err)
	}
	if err := checkPullDestinationSafe(absDest, force); err != nil {
		return err
	}
	modeTransfer, closeTransfer, err := ensureCOSTransfer(server, session, token, transfer)
	if err != nil {
		return err
	}
	defer closeTransfer()
	if err := modeTransfer.Probe(); err != nil {
		return err
	}
	if strings.TrimSpace(commit) == "" {
		pointer, err := modeTransfer.Get("snapshots", "latest.json")
		if err != nil {
			return err
		}
		var latest struct {
			Commit string `json:"commit"`
		}
		if err := json.Unmarshal(pointer, &latest); err != nil || strings.TrimSpace(latest.Commit) == "" {
			return fmt.Errorf("cos_manifest_invalid")
		}
		commit = latest.Commit
	}
	raw, err := modeTransfer.Get("snapshots", commit+"/.doops/manifest.json")
	if err != nil {
		return err
	}
	var manifest cosSnapshotManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Commit != commit {
		return fmt.Errorf("cos_manifest_invalid")
	}
	for _, file := range manifest.Files {
		if file.Executable == nil {
			return fmt.Errorf("cos_snapshot_permissions_missing: push again from the original source to record executable files")
		}
		if file.Size < 0 {
			return fmt.Errorf("cos_manifest_invalid")
		}
		if _, err := localRelPath(absDest, file.Path); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(absDest)
	if err != nil {
		return fmt.Errorf("open pull destination root: %w", err)
	}
	defer root.Close()
	for _, file := range manifest.Files {
		presign, err := modeTransfer.PresignGet("snapshots", commit+"/"+file.Path)
		if err != nil {
			return err
		}
		if err := downloadPresignedIntoRoot(root, presign.URL, file.Path, file.Size, *file.Executable); err != nil {
			return err
		}
	}
	fmt.Printf("✅ 已从 COS 拉取快照 %s 到本地: %s\n", commit, absDest)
	return nil
}

func ensureCOSTransfer(server Server, session, token string, transfer cosTransfer) (cosTransfer, func(), error) {
	if strings.TrimSpace(token) == "" {
		return nil, func() {}, fmt.Errorf("gateway_auth_missing")
	}
	if transfer != nil {
		return transfer, func() {}, nil
	}
	client, err := newGatewayCOS(server, token, session)
	if err != nil {
		return nil, func() {}, err
	}
	return client, client.Close, nil
}

func pushCOS(server Server, src, dest string, dryRun bool, session, credential, token string, transfer cosTransfer) (string, error) {
	return pushSnapshot(server, src, dest, dryRun, nil, session, nil, "cos", credential, token, transfer)
}
