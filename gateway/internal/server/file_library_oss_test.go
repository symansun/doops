package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseFileLibraryOSSCredentialValidation(t *testing.T) {
	validPayload, _ := json.Marshal(map[string]any{
		"data": map[string]string{
			"endpoint":          "https://s3.example.com/",
			"internal_endpoint": "http://minio.storage.svc.cluster.local:9000/",
			"region":            "us-east-1",
			"access_key_id":     "synthetic-ak",
			"secret_access_key": "synthetic-sk",
			"path_style":        "true",
		},
	})
	cfg, err := parseFileLibraryOSSCredential(validPayload)
	if err != nil {
		t.Fatalf("parseFileLibraryOSSCredential valid: %v", err)
	}
	if cfg.Endpoint != "https://s3.example.com" || cfg.InternalEndpoint != "http://minio.storage.svc.cluster.local:9000" {
		t.Fatalf("unexpected endpoints: %+v", cfg)
	}
	if !cfg.PathStyle || cfg.AccessKeyID != "synthetic-ak" || cfg.SecretAccessKey != "synthetic-sk" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	// Reject non-HTTPS public endpoint (non-loopback)
	badHTTP, _ := json.Marshal(map[string]any{
		"data": map[string]string{
			"endpoint":          "http://s3.example.com",
			"access_key_id":     "ak",
			"secret_access_key": "sk",
		},
	})
	if _, err := parseFileLibraryOSSCredential(badHTTP); err == nil {
		t.Fatal("expected non-HTTPS public endpoint to be rejected")
	}

	// Reject missing secret key
	missingSK, _ := json.Marshal(map[string]any{
		"data": map[string]string{
			"endpoint":      "https://s3.example.com",
			"access_key_id": "ak",
		},
	})
	if _, err := parseFileLibraryOSSCredential(missingSK); err == nil {
		t.Fatal("expected missing secret_access_key to be rejected")
	}
}

func TestPlanFileLibraryMultipartFor1GiBAndPathValidation(t *testing.T) {
	parts, size, err := planFileLibraryMultipart(1<<30, fileLibraryPartSize)
	if err != nil {
		t.Fatalf("planFileLibraryMultipart 1 GiB: %v", err)
	}
	if parts != 64 || size != 16<<20 {
		t.Fatalf("got parts=%d size=%d, want 64 and 16MiB", parts, size)
	}

	if _, err := normalizeFileLibraryObjectPath("releases/../etc/passwd"); err == nil {
		t.Fatal("expected path traversal to be rejected")
	}
	norm, err := normalizeFileLibraryObjectPath("/releases/app-1.0.tar.gz/")
	if err != nil || norm != "releases/app-1.0.tar.gz" {
		t.Fatalf("got %q err=%v", norm, err)
	}
}

func TestHandleFileLibraryPullStreamingCacheHitAndTraversalRejection(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "files")
	t.Setenv(agentserver.FileLibraryRootEnv, libRoot)

	var hits atomic.Int32
	body := "synthetic-release-tarball-payload-bytes"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("ETag", `"etag-v1-abc"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	args, _ := json.Marshal(agentserver.FileLibraryPullParams{
		SessionID:    "pull-sess-1",
		URL:          ts.URL + "/doops-prod-node1/releases/app.tar.gz?X-Amz-Signature=synthetic",
		RelativePath: "releases/app.tar.gz",
		ExpectedSize: int64(len(body)),
		ExpectedETag: "etag-v1-abc",
	})
	res1, err := agentserver.HandleFileLibraryPull(context.Background(), args)
	if err != nil {
		t.Fatalf("first pull failed: %v", err)
	}
	if res1.Cached || res1.Size != int64(len(body)) || res1.ETag != "etag-v1-abc" {
		t.Fatalf("unexpected first pull result: %+v", res1)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream fetch, got %d", hits.Load())
	}
	gotBytes, err := os.ReadFile(res1.LocalPath)
	if err != nil || string(gotBytes) != body {
		t.Fatalf("pulled file mismatch: got=%q err=%v", string(gotBytes), err)
	}

	// Second pull with matching ETag + size must hit local cache with 0 network calls.
	res2, err := agentserver.HandleFileLibraryPull(context.Background(), args)
	if err != nil {
		t.Fatalf("second pull (cached) failed: %v", err)
	}
	if !res2.Cached || hits.Load() != 1 {
		t.Fatalf("expected cache hit with 0 extra fetches, got cached=%v hits=%d", res2.Cached, hits.Load())
	}

	// Traversal must fail closed.
	badArgs, _ := json.Marshal(agentserver.FileLibraryPullParams{
		SessionID:    "pull-sess-1",
		URL:          ts.URL + "/file",
		RelativePath: "../../etc/evil",
	})
	if _, err := agentserver.HandleFileLibraryPull(context.Background(), badArgs); err == nil {
		t.Fatal("expected traversal path in pull to be rejected")
	}

	// Upstream 403 must never leak presigned query signature in error string.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer errSrv.Close()
	failArgs, _ := json.Marshal(agentserver.FileLibraryPullParams{
		SessionID:    "pull-sess-1",
		URL:          errSrv.URL + "/secret?X-Amz-Signature=NEVER_LEAK_THIS_SIG",
		RelativePath: "releases/fail.bin",
	})
	if _, err := agentserver.HandleFileLibraryPull(context.Background(), failArgs); err == nil || strings.Contains(err.Error(), "NEVER_LEAK_THIS_SIG") {
		t.Fatalf("expected clean error without signature leak, got: %v", err)
	}
}

func TestFileLibraryOSSSecurityHardening(t *testing.T) {
	// 1. Cloud metadata & link-local endpoints must be rejected for both public and internal endpoints.
	for _, badEndpoint := range []string{
		"http://169.254.169.254/latest/meta-data",
		"https://metadata.google.internal",
		"http://100.100.100.200",
		"http://[fe80::1]:9000",
		"http://0.0.0.0:9000",
	} {
		payload, _ := json.Marshal(map[string]any{
			"data": map[string]string{
				"endpoint":          "https://s3.example.com",
				"internal_endpoint": badEndpoint,
				"access_key_id":     "synthetic-ak",
				"secret_access_key": "synthetic-sk",
			},
		})
		if _, err := parseFileLibraryOSSCredential(payload); err == nil {
			t.Fatalf("expected forbidden internal_endpoint %q to be rejected", badEndpoint)
		}
	}

	// 2. sanitizeS3Error must scrub presigned query strings and bearer/JSON secrets.
	awsCanary := "AKIA" + "1234567890ABCDEF"
	rawErr := errors.New(`Get "https://s3.example.com/b/k?X-Amz-Signature=CANARY_SIG_999&X-Amz-Credential=` + awsCanary + `": Authorization: Bearer CANARY_BEARER_888`)
	sanitized := sanitizeS3Error(rawErr)
	for _, leaked := range []string{"CANARY_SIG_999", awsCanary, "CANARY_BEARER_888"} {
		if strings.Contains(sanitized, leaked) {
			t.Fatalf("sanitizeS3Error leaked %q: %s", leaked, sanitized)
		}
	}

	// 3. handleFileLibraryPull must reject metadata URLs and cross-host redirects.
	t.Setenv(agentserver.FileLibraryRootEnv, filepath.Join(t.TempDir(), "files"))
	metaArgs, _ := json.Marshal(agentserver.FileLibraryPullParams{
		SessionID:    "pull-meta-1",
		URL:          "http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		RelativePath: "releases/meta.txt",
	})
	if _, err := agentserver.HandleFileLibraryPull(context.Background(), metaArgs); err == nil {
		t.Fatal("expected cloud metadata URL in pull to be rejected")
	}

	secretTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("internal-secret-body"))
	}))
	defer secretTarget.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secretTarget.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()
	redirArgs, _ := json.Marshal(agentserver.FileLibraryPullParams{
		SessionID:    "pull-redir-1",
		URL:          redirector.URL + "/releases/pkg.tar.gz",
		RelativePath: "releases/pkg.tar.gz",
	})
	if _, err := agentserver.HandleFileLibraryPull(context.Background(), redirArgs); err == nil {
		t.Fatal("expected cross-host redirect in file library pull to be blocked")
	}

	// 4. Inline XSS content types and filename header injection guards.
	for _, unsafeCT := range []string{"text/html; charset=utf-8", "image/svg+xml", "application/xhtml+xml"} {
		if !isUnsafeInlineContentType(unsafeCT) {
			t.Fatalf("expected %q to be classified unsafe for inline rendering", unsafeCT)
		}
	}
	if isUnsafeInlineContentType("application/pdf") || isUnsafeInlineContentType("image/png") {
		t.Fatal("safe preview types must remain inline-capable")
	}
	if got := sanitizeDownloadFilename("evil\"\r\nX-Injected: 1;a.txt"); strings.ContainsAny(got, "\r\n\";\\/") {
		t.Fatalf("unsafe filename characters survived: %q", got)
	}
}
