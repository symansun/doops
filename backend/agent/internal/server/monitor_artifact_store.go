package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// File-first inspection artifacts (SKILL_FIRST_INSPECTION_SPEC.md 3.1/3.2).
//
// Each run item materializes its real payload on disk under
// <dbDir>/artifacts/<date>/<run_id>/item_<id>/ and SQLite keeps only a light
// index (relative directory, byte count, sha256, truncation flag). The text
// columns stay empty for file-backed rows so the database no longer carries
// the bulk payload; legacy rows without a directory still read their text
// columns, which keeps upgrades lossless.
const (
	monitorArtifactMarkdownName = "artifact.md"
	monitorArtifactJSONName     = "artifact.json"
	monitorArtifactRawName      = "raw.txt"
)

// errMonitorArtifactStorageDisabled means no <dbDir>/artifacts root exists, so
// the caller must keep the payload in the SQLite text columns instead.
var errMonitorArtifactStorageDisabled = errors.New("monitor artifact storage disabled")

var monitorArtifactRunIDPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

// monitorArtifactContent is the sanitized payload of one run item ready for disk.
type monitorArtifactContent struct {
	Markdown string
	JSON     json.RawMessage
	Raw      string
}

// monitorArtifactRoot returns <dbDir>/artifacts, or "" when filesystem storage
// is disabled for this store.
func (s *GatewayStore) monitorArtifactRoot() string {
	if s == nil || s.dbDir == "" || s.dbDir == "." {
		return ""
	}
	return filepath.Join(s.dbDir, "artifacts")
}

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

// prepareMonitorArtifactText redacts one text payload. Payloads are never
// capped: storage shards oversized content instead of dropping evidence.
func prepareMonitorArtifactText(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	return sanitizeArtifact(trimmed), false
}

// prepareMonitorArtifactJSON keeps the artifact JSON valid and complete.
// Oversized JSON is sharded by the storage backend, never replaced by a
// truncation envelope.
func prepareMonitorArtifactJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	compact, ok := compactValidJSON(redactSecretText(string(raw)))
	if !ok {
		compact, ok = compactValidJSON(string(raw))
	}
	if !ok {
		return nil, false
	}
	return compact, false
}

// prepareMonitorArtifactForItem sanitizes one item. No payload is truncated.
func prepareMonitorArtifactForItem(item monitorRunItemRecord) (monitorArtifactContent, bool) {
	markdown, _ := prepareMonitorArtifactText(item.ArtifactMarkdown)
	raw, _ := prepareMonitorArtifactText(item.RawOutput)
	artifactJSON, _ := prepareMonitorArtifactJSON(item.ArtifactJSON)
	return monitorArtifactContent{Markdown: markdown, JSON: artifactJSON, Raw: raw}, false
}

func monitorArtifactContentEmpty(content monitorArtifactContent) bool {
	return content.Markdown == "" && len(content.JSON) == 0 && content.Raw == ""
}

// writeMonitorArtifactFiles materializes one item directory atomically and
// returns its artifacts-relative path, total byte count and sha256.
func (s *GatewayStore) writeMonitorArtifactFiles(runID string, itemID int64, atMs int64, content monitorArtifactContent) (string, int64, string, error) {
	root := s.monitorArtifactRoot()
	if root == "" {
		return "", 0, "", errMonitorArtifactStorageDisabled
	}
	if monitorArtifactContentEmpty(content) {
		return "", 0, "", nil
	}
	relDir, err := monitorArtifactRelativeDir(runID, itemID, atMs)
	if err != nil {
		return "", 0, "", err
	}
	target := filepath.Join(root, filepath.FromSlash(relDir))
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", 0, "", err
	}
	tmpDir, err := os.MkdirTemp(parent, ".stage-item-*")
	if err != nil {
		return "", 0, "", err
	}
	defer os.RemoveAll(tmpDir)

	digest := sha256.New()
	var size int64
	write := func(name, body string) error {
		if body == "" {
			return nil
		}
		fmt.Fprintf(digest, "%s\x00%d\x00", name, len(body))
		digest.Write([]byte(body))
		size += int64(len(body))
		if len(body) <= monitorArtifactStorageChunkBytes {
			return os.WriteFile(filepath.Join(tmpDir, name), []byte(body), 0600)
		}
		// Split oversized payloads into ordered shards instead of truncating.
		for i, part := range splitUTF8Chunks(body, monitorArtifactStorageChunkBytes) {
			if err := os.WriteFile(filepath.Join(tmpDir, monitorArtifactShardName(name, i)), []byte(part), 0600); err != nil {
				return err
			}
		}
		return nil
	}
	if err := write(monitorArtifactMarkdownName, content.Markdown); err != nil {
		return "", 0, "", err
	}
	if err := write(monitorArtifactJSONName, string(content.JSON)); err != nil {
		return "", 0, "", err
	}
	if err := write(monitorArtifactRawName, content.Raw); err != nil {
		return "", 0, "", err
	}
	if err := os.RemoveAll(target); err != nil {
		return "", 0, "", err
	}
	if err := os.Rename(tmpDir, target); err != nil {
		return "", 0, "", err
	}
	return relDir, size, hex.EncodeToString(digest.Sum(nil)), nil
}

// readMonitorArtifactFiles loads a file-backed artifact, returning false when
// the directory has no readable payload (missing/deleted files).
func (s *GatewayStore) readMonitorArtifactFiles(relDir string) (monitorArtifactContent, bool) {
	var content monitorArtifactContent
	root := s.monitorArtifactRoot()
	if root == "" {
		return content, false
	}
	clean, ok := cleanMonitorArtifactRelativeDir(relDir)
	if !ok {
		return content, false
	}
	dir := filepath.Join(root, filepath.FromSlash(clean))
	found := false
	if body, ok := readMonitorArtifactPayload(dir, monitorArtifactMarkdownName); ok {
		content.Markdown = body
		found = true
	}
	if body, ok := readMonitorArtifactPayload(dir, monitorArtifactJSONName); ok {
		if compact, valid := compactValidJSON(body); valid {
			content.JSON = compact
			found = true
		}
	}
	if body, ok := readMonitorArtifactPayload(dir, monitorArtifactRawName); ok {
		content.Raw = body
		found = true
	}
	return content, found
}

// monitorArtifactShardName returns the ordered shard filename for one payload.
func monitorArtifactShardName(name string, index int) string {
	return fmt.Sprintf("%s.part%08d", name, index)
}

// readMonitorArtifactPayload reads a payload that was stored either as one file
// or as consecutive shards, reassembling shards in index order.
func readMonitorArtifactPayload(dir, name string) (string, bool) {
	if body, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
		return string(body), true
	}
	parts, err := filepath.Glob(filepath.Join(dir, name+".part*"))
	if err != nil || len(parts) == 0 {
		return "", false
	}
	sort.Strings(parts)
	var b strings.Builder
	for _, part := range parts {
		body, err := os.ReadFile(part)
		if err != nil {
			return "", false
		}
		b.Write(body)
	}
	return b.String(), true
}

// removeMonitorArtifactDir deletes one item directory plus its now-empty run
// and date parents.
func (s *GatewayStore) removeMonitorArtifactDir(relDir string) {
	_ = s.removeMonitorArtifactDirErr(relDir)
}

// removeMonitorArtifactDirErr is the retention path: it reports why a payload
// directory survived so the scan can log it instead of failing silently.
func (s *GatewayStore) removeMonitorArtifactDirErr(relDir string) error {
	return removeMonitorArtifactDirAtRootErr(s.monitorArtifactRoot(), relDir)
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
