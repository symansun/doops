package agentserver

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultDataDir         = "/data/doops"
	fileLibraryDataDirEnv  = "DOOPS_DATA_DIR"
	FileLibraryRootEnv     = "DOOPS_FILE_LIBRARY_ROOT"
	fileLibrarySubdirFiles = "files"
)

var fileLibraryStandardSubdirs = []string{
	"releases",
	"knowledge/runbooks",
	"knowledge/postmortems",
	"knowledge/baselines",
	"security-reports/host",
	"security-reports/code",
	"security-reports/web",
	"exports",
	"shared",
}

var fileLibraryTempSeq atomic.Uint64

// fileLibraryRoot resolves the Agent's persistent file library root directory.
// Priority: DOOPS_FILE_LIBRARY_ROOT > <DOOPS_DATA_DIR>/files > /data/doops/files.
// Relative paths and filesystem root "/" are rejected fail-closed.
func fileLibraryRoot() (string, error) {
	if raw := strings.TrimSpace(os.Getenv(FileLibraryRootEnv)); raw != "" {
		return validateAbsoluteDataRoot(raw, FileLibraryRootEnv)
	}
	if dataDir := strings.TrimSpace(os.Getenv(fileLibraryDataDirEnv)); dataDir != "" {
		cleanDataDir, err := validateAbsoluteDataRoot(dataDir, fileLibraryDataDirEnv)
		if err != nil {
			return "", err
		}
		return filepath.Join(cleanDataDir, fileLibrarySubdirFiles), nil
	}
	return filepath.Join(defaultDataDir, fileLibrarySubdirFiles), nil
}

func validateAbsoluteDataRoot(raw, envName string) (string, error) {
	if !filepath.IsAbs(raw) || strings.Contains(raw, "\x00") {
		return "", fmt.Errorf("%s must be an absolute path", envName)
	}
	cleaned := filepath.Clean(raw)
	if cleaned == string(filepath.Separator) || filepath.Dir(cleaned) == cleaned {
		return "", fmt.Errorf("%s is unsafe", envName)
	}
	return cleaned, nil
}

// ensureFileLibraryLayout initializes the standard file library subdirectories
// without touching or overwriting any existing files.
func ensureFileLibraryLayout() (string, error) {
	rootPath, err := fileLibraryRoot()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(rootPath, 0o755); err != nil {
		return "", err
	}
	for _, sub := range fileLibraryStandardSubdirs {
		if err := os.MkdirAll(filepath.Join(rootPath, sub), 0o755); err != nil {
			return "", err
		}
	}
	return rootPath, nil
}

func isPathInFileLibrary(rawPath string) bool {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || !filepath.IsAbs(rawPath) || strings.Contains(rawPath, "\x00") {
		return false
	}
	rootPath, err := fileLibraryRoot()
	if err != nil {
		return false
	}
	cleaned := filepath.Clean(rawPath)
	if cleaned == rootPath {
		return false
	}
	return pathWithinRoot(rootPath, cleaned)
}

func resolveFileLibraryRelativePath(rootPath, rawPath string) (string, error) {
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) || strings.Contains(rawPath, "\x00") || !filepath.IsAbs(rawPath) {
		return "", fmt.Errorf("unsafe file library path: %q", rawPath)
	}
	cleaned := filepath.Clean(rawPath)
	if cleaned == rootPath || !pathWithinRoot(rootPath, cleaned) {
		return "", fmt.Errorf("unsafe file library path: %q", rawPath)
	}
	rel, err := filepath.Rel(rootPath, cleaned)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("unsafe file library path: %q", rawPath)
	}
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("unsafe file library path: %q", rawPath)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return "", fmt.Errorf("unsafe file library path: %q", rawPath)
			}
		}
	}
	return rel, nil
}

func openFileLibraryRoot(create bool) (*os.Root, string, error) {
	rootPath, err := fileLibraryRoot()
	if err != nil {
		return nil, "", err
	}
	if create {
		if err := os.MkdirAll(rootPath, 0o755); err != nil {
			return nil, "", err
		}
	}
	info, err := os.Lstat(rootPath)
	if err != nil {
		return nil, "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("unsafe file library root")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, "", err
	}
	return root, rootPath, nil
}

func writeFileLibraryFile(sessionID, rawPath string, payload []byte) (string, error) {
	if err := ValidateSession(sessionID); err != nil {
		return "", err
	}
	root, rootPath, err := openFileLibraryRoot(true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel, err := resolveFileLibraryRelativePath(rootPath, rawPath)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(rel)
	if parent != "." {
		current := ""
		for _, component := range strings.Split(parent, string(os.PathSeparator)) {
			current = filepath.Join(current, component)
			if err := root.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return "", err
			}
		}
	}
	if info, err := root.Lstat(rel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("unsafe file library path: %q", rawPath)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}

	tmpName := fmt.Sprintf(".doops-fl-%d-%d-%d.tmp", os.Getpid(), time.Now().UnixNano(), fileLibraryTempSeq.Add(1))
	tmpRel := tmpName
	if parent != "." {
		tmpRel = filepath.Join(parent, tmpName)
	}
	tmp, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	_, writeErr := tmp.Write(payload)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = root.Remove(tmpRel)
		return "", err
	}
	if err := os.Rename(filepath.Join(rootPath, tmpRel), filepath.Join(rootPath, rel)); err != nil {
		_ = root.Remove(tmpRel)
		return "", err
	}
	return fmt.Sprintf("Wrote %d bytes to %s", len(payload), filepath.Join(rootPath, rel)), nil
}

func readFileLibraryFile(sessionID, rawPath string) (string, error) {
	if err := ValidateSession(sessionID); err != nil {
		return "", err
	}
	root, rootPath, err := openFileLibraryRoot(false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel, err := resolveFileLibraryRelativePath(rootPath, rawPath)
	if err != nil {
		return "", err
	}
	info, err := root.Lstat(rel)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("doops read is for small text files only: %s is not a regular file", rawPath)
	}
	if info.Size() > maxFileReadBytes() {
		return "", fmt.Errorf("doops read is for viewing small text files only; file size %d exceeds limit %d", info.Size(), maxFileReadBytes())
	}
	file, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileReadBytes()+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > maxFileReadBytes() {
		return "", fmt.Errorf("doops read is for viewing small text files only; file size %d exceeds limit %d", len(data), maxFileReadBytes())
	}
	if !LooksLikeText(data) {
		return "", fmt.Errorf("doops read is for viewing small text files only; %s looks like binary data", rawPath)
	}
	return string(data), nil
}

// fileLibraryMountStatus reports whether rootPath sits on a non-ephemeral volume
// along with filesystem type and free space.
type fileLibraryMountStatus struct {
	Root       string `json:"root"`
	Persistent bool   `json:"persistent"`
	FSType     string `json:"fstype,omitempty"`
	FreeBytes  uint64 `json:"disk_free_bytes,omitempty"`
	TotalBytes uint64 `json:"disk_total_bytes,omitempty"`
}

func inspectFileLibraryMount(rootPath string) fileLibraryMountStatus {
	status := fileLibraryMountStatus{Root: rootPath}
	if rootPath == "" {
		return status
	}
	if _, err := os.Stat(rootPath); err != nil {
		return status
	}
	var statfs syscall.Statfs_t
	if err := syscall.Statfs(rootPath, &statfs); err == nil {
		status.FreeBytes = statfs.Bavail * uint64(statfs.Bsize)
		status.TotalBytes = statfs.Blocks * uint64(statfs.Bsize)
	}
	if runtime.GOOS == "linux" {
		if mountFS, ok := detectLinuxMountFSType(rootPath); ok {
			status.FSType = mountFS
			status.Persistent = !isEphemeralFSType(mountFS)
			return status
		}
	}
	status.Persistent = fileLibraryOnVolume(rootPath)
	return status
}

func isEphemeralFSType(fstype string) bool {
	switch strings.ToLower(strings.TrimSpace(fstype)) {
	case "", "overlay", "overlayfs", "tmpfs", "ramfs", "rootfs", "devtmpfs", "proc", "sysfs":
		return true
	default:
		return false
	}
}

func detectLinuxMountFSType(targetPath string) (string, bool) {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		resolved = filepath.Clean(targetPath)
	}
	bestLen := -1
	bestFS := ""
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mountPoint := strings.ReplaceAll(fields[1], `\040`, " ")
		if mountPoint != "/" && !strings.HasSuffix(mountPoint, "/") {
			if resolved != mountPoint && !strings.HasPrefix(resolved, mountPoint+"/") {
				continue
			}
		} else if !strings.HasPrefix(resolved, mountPoint) {
			continue
		}
		if len(mountPoint) > bestLen {
			bestLen = len(mountPoint)
			bestFS = fields[2]
		}
	}
	if bestLen < 0 {
		return "", false
	}
	return bestFS, true
}

// listFileLibraryTextDocuments walks the persistent file library recursively
// for Markdown/text documents so AI tools (mcp_doops_kb_read) can read and
// search files stored across knowledge/, security-reports/, etc.
func listFileLibraryTextDocuments(rootPath string) ([]fileLibraryDocEntry, error) {
	if _, err := os.Stat(rootPath); err != nil {
		if os.IsNotExist(err) {
			return []fileLibraryDocEntry{}, nil
		}
		return nil, err
	}
	entries := make([]fileLibraryDocEntry, 0)
	err := filepath.WalkDir(rootPath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if path != rootPath && strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".md" && ext != ".markdown" && ext != ".txt" {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(rootPath, path)
		if err != nil {
			return nil
		}
		entries = append(entries, fileLibraryDocEntry{
			Name:     filepath.ToSlash(rel),
			Size:     info.Size(),
			Modified: info.ModTime().UTC().Format(time.RFC3339),
			Kind:     "document",
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Modified != entries[j].Modified {
			return entries[i].Modified > entries[j].Modified
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

type fileLibraryDocEntry struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	Kind     string `json:"kind"`
}

func fileLibraryOnVolume(rootPath string) bool {
	rootInfo, err := os.Stat(rootPath)
	if err != nil {
		return false
	}
	parentInfo, err := os.Stat(filepath.Dir(rootPath))
	if err != nil {
		return false
	}
	rootStat, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	parentStat, ok := parentInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return rootStat.Dev != parentStat.Dev
}
