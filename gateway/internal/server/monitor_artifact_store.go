package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Inspection artifact path utilities shared with legacy file-backed artifact
// cleanup. Active MongoDB runs persist artifacts natively in MongoDB (inline in
// runs for normal payloads, sharded across run_item_artifacts for >16 MiB).
const monitorArtifactMarkdownName = "artifact.md"

// errMonitorArtifactStorageDisabled indicates no filesystem artifacts root is configured.
var errMonitorArtifactStorageDisabled = errors.New("monitor artifact storage disabled")

var monitorArtifactRunIDPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

func monitorArtifactDate(atMs int64) string {
	if atMs <= 0 {
		atMs = time.Now().UnixMilli()
	}
	return time.UnixMilli(atMs).UTC().Format("2006-01-02")
}

// cleanMonitorArtifactRelativeDir accepts only a normalized relative directory
// below the artifacts root, rejecting absolute paths and traversals.
func cleanMonitorArtifactRelativeDir(relDir string) (string, bool) {
	rel := filepath.ToSlash(strings.TrimSpace(relDir))
	if rel == "" || strings.HasPrefix(rel, "/") || filepath.IsAbs(relDir) {
		return "", false
	}
	for _, segment := range strings.Split(rel, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", false
		}
	}
	return rel, true
}

func monitorArtifactRelativeDir(runID string, itemID int64, atMs int64) (string, error) {
	if itemID <= 0 {
		return "", errors.New("invalid monitor artifact item id")
	}
	runID = strings.TrimSpace(runID)
	if !monitorArtifactRunIDPattern.MatchString(runID) || strings.Contains(runID, "..") {
		return "", errors.New("invalid monitor artifact run id")
	}
	return monitorArtifactDate(atMs) + "/" + runID + "/" + fmt.Sprintf("item_%d", itemID), nil
}

func removeMonitorArtifactDirAtRootErr(root, relDir string) error {
	if root == "" {
		return errMonitorArtifactStorageDisabled
	}
	clean, ok := cleanMonitorArtifactRelativeDir(relDir)
	if !ok {
		return errors.New("invalid monitor artifact directory")
	}
	dir := filepath.Join(root, filepath.FromSlash(clean))
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	// os.Remove only succeeds for empty directories, so shared run/date dirs
	// are kept while any sibling item still exists.
	_ = os.Remove(filepath.Dir(dir))
	_ = os.Remove(filepath.Dir(filepath.Dir(dir)))
	return nil
}
