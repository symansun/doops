package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	FileLibraryPullTool      = "doops_file_library_pull"
	fileLibraryETagCacheDir  = ".doops-etags"
	fileLibraryPullMaxBytes  = int64(5 << 30) // 5 GiB safety ceiling
	fileLibraryPullTimeout   = 20 * time.Minute
	fileLibraryPullCopyChunk = 64 * 1024
)

type FileLibraryPullParams struct {
	SessionID    string `json:"session_id"`
	URL          string `json:"url"`
	RelativePath string `json:"relative_path"`
	ExpectedSize int64  `json:"expected_size,omitempty"`
	ExpectedETag string `json:"expected_etag,omitempty"`
}

type FileLibraryPullResult struct {
	LocalPath string `json:"local_path"`
	Size      int64  `json:"size"`
	ETag      string `json:"etag,omitempty"`
	Cached    bool   `json:"cached"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

func handleToolFileLibraryPull(_ *Gateway, call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	result, err := HandleFileLibraryPull(context.Background(), argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, RedactSecretText(err.Error())))
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, RedactSecretText(err.Error())))
		return
	}
	writeJSON(BuildSuccessResponse(reqID, string(encoded)))
}

func HandleFileLibraryPull(ctx context.Context, argBytes json.RawMessage) (FileLibraryPullResult, error) {
	started := time.Now()
	var args FileLibraryPullParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		return FileLibraryPullResult{}, fmt.Errorf("invalid file library pull params: %w", err)
	}
	if err := ValidateSession(args.SessionID); err != nil {
		return FileLibraryPullResult{}, err
	}
	rawURL := strings.TrimSpace(args.URL)
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" || IsForbiddenMetadataOrLinkLocalHost(parsedURL.Hostname()) {
		return FileLibraryPullResult{}, errors.New("file_library_pull_url_invalid")
	}
	rel := strings.TrimSpace(args.RelativePath)
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "\x00") {
		return FileLibraryPullResult{}, fmt.Errorf("unsafe file library relative path: %q", args.RelativePath)
	}
	root, rootPath, err := openFileLibraryRoot(true)
	if err != nil {
		return FileLibraryPullResult{}, err
	}
	defer root.Close()

	absDest := filepath.Join(rootPath, filepath.FromSlash(rel))
	cleanRel, err := resolveFileLibraryRelativePath(rootPath, absDest)
	if err != nil {
		return FileLibraryPullResult{}, err
	}
	destFull := filepath.Join(rootPath, cleanRel)

	// Fast cache hit: matching ETag sidecar + matching file size avoids re-downloading 1 GiB packages.
	wantETag := strings.Trim(strings.TrimSpace(args.ExpectedETag), `"`)
	etagPath := fileLibraryETagFilePath(rootPath, cleanRel)
	if wantETag != "" {
		if info, statErr := root.Lstat(cleanRel); statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			sizeMatches := args.ExpectedSize <= 0 || info.Size() == args.ExpectedSize
			if sizeMatches {
				if cachedETag, rErr := os.ReadFile(etagPath); rErr == nil && strings.TrimSpace(string(cachedETag)) == wantETag {
					return FileLibraryPullResult{
						LocalPath: destFull,
						Size:      info.Size(),
						ETag:      wantETag,
						Cached:    true,
						ElapsedMs: time.Since(started).Milliseconds(),
					}, nil
				}
			}
		}
	}

	parent := filepath.Dir(cleanRel)
	if parent != "." {
		current := ""
		for _, component := range strings.Split(parent, string(os.PathSeparator)) {
			current = filepath.Join(current, component)
			if err := root.Mkdir(current, 0o755); err != nil && !os.IsExist(err) {
				return FileLibraryPullResult{}, err
			}
		}
	}
	if info, statErr := root.Lstat(cleanRel); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return FileLibraryPullResult{}, fmt.Errorf("unsafe file library target: %q", cleanRel)
		}
	} else if !os.IsNotExist(statErr) {
		return FileLibraryPullResult{}, statErr
	}

	pullCtx, cancel := context.WithTimeout(ctx, fileLibraryPullTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pullCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FileLibraryPullResult{}, errors.New("file_library_pull_request_failed")
	}
	client := &http.Client{
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if nextReq == nil || nextReq.URL == nil {
				return errors.New("invalid redirect target")
			}
			if nextReq.URL.Scheme != "http" && nextReq.URL.Scheme != "https" {
				return errors.New("redirect scheme not allowed")
			}
			if IsForbiddenMetadataOrLinkLocalHost(nextReq.URL.Hostname()) {
				return errors.New("redirect to metadata/link-local address blocked")
			}
			if !strings.EqualFold(nextReq.URL.Host, parsedURL.Host) {
				return errors.New("cross-host redirect not allowed")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		// Never include signed URL query parameters in returned errors.
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_failed: upstream %s unreachable", parsedURL.Host)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_failed: HTTP %d from %s", resp.StatusCode, parsedURL.Host)
	}
	if resp.ContentLength > fileLibraryPullMaxBytes {
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_too_large: %d exceeds %d", resp.ContentLength, fileLibraryPullMaxBytes)
	}

	tmpName := fmt.Sprintf(".doops-pull-%d-%d-%d.tmp", os.Getpid(), time.Now().UnixNano(), fileLibraryTempSeq.Add(1))
	tmpRel := tmpName
	if parent != "." {
		tmpRel = filepath.Join(parent, tmpName)
	}
	tmpFile, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return FileLibraryPullResult{}, err
	}

	buf := make([]byte, fileLibraryPullCopyChunk)
	written, copyErr := io.CopyBuffer(tmpFile, io.LimitReader(resp.Body, fileLibraryPullMaxBytes+1), buf)
	syncErr := tmpFile.Sync()
	closeErr := tmpFile.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		_ = root.Remove(tmpRel)
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_write_failed: %w", err)
	}
	if written > fileLibraryPullMaxBytes {
		_ = root.Remove(tmpRel)
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_too_large: exceeds %d bytes", fileLibraryPullMaxBytes)
	}
	if args.ExpectedSize > 0 && written != args.ExpectedSize {
		_ = root.Remove(tmpRel)
		return FileLibraryPullResult{}, fmt.Errorf("file_library_pull_size_mismatch: got %d want %d", written, args.ExpectedSize)
	}
	if err := os.Rename(filepath.Join(rootPath, tmpRel), destFull); err != nil {
		_ = root.Remove(tmpRel)
		return FileLibraryPullResult{}, err
	}

	finalETag := wantETag
	if finalETag == "" {
		finalETag = strings.Trim(strings.TrimSpace(resp.Header.Get("ETag")), `"`)
	}
	if finalETag != "" {
		_ = os.MkdirAll(filepath.Dir(etagPath), 0o755)
		_ = os.WriteFile(etagPath, []byte(finalETag), 0o644)
	}

	return FileLibraryPullResult{
		LocalPath: destFull,
		Size:      written,
		ETag:      finalETag,
		Cached:    false,
		ElapsedMs: time.Since(started).Milliseconds(),
	}, nil
}

func fileLibraryETagFilePath(rootPath, cleanRel string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(cleanRel)))
	return filepath.Join(rootPath, fileLibraryETagCacheDir, hex.EncodeToString(sum[:])+".etag")
}
