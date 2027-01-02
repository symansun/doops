package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCOSRelayPolicyAndRequestBaseURL(t *testing.T) {
	t.Setenv("DOOPS_COS_RELAY_ALWAYS", "")

	publicHTTPS := cosSecret{Endpoint: "https://cos.ap-guangzhou.myqcloud.com"}
	if shouldUseCOSRelay(publicHTTPS, "https://doops.example.edu.cn") {
		t.Fatalf("public HTTPS COS should keep direct presigned URLs by default")
	}

	internalHTTP := cosSecret{Endpoint: "http://minio.storage.svc.cluster.local:9000"}
	if !shouldUseCOSRelay(internalHTTP, "https://doops.example.edu.cn") {
		t.Fatalf("cluster-internal HTTP MinIO should automatically use Gateway relay")
	}
	if shouldUseCOSRelay(internalHTTP, "") {
		t.Fatalf("empty relay base URL must not enable relay")
	}

	t.Setenv("DOOPS_COS_RELAY_ALWAYS", "true")
	if !shouldUseCOSRelay(publicHTTPS, "https://doops.example.edu.cn") {
		t.Fatalf("DOOPS_COS_RELAY_ALWAYS=true should enable relay for HTTPS endpoints too")
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:42222/v1/rpc", nil)
	req.Header.Set("X-Forwarded-Proto", "https, http")
	req.Header.Set("X-Forwarded-Host", "doops.example.edu.cn, internal.local")
	if got := gatewayRequestBaseURL(req); got != "https://doops.example.edu.cn" {
		t.Fatalf("gatewayRequestBaseURL = %q, want https://doops.example.edu.cn", got)
	}
}

func TestCOSRelayHTTPStreamingPutAndGetAndSecurity(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "synthetic-relay-signing-key-for-unit-test")

	var mu sync.Mutex
	objects := map[string][]byte{}
	fakeMinIO := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Path-style: /doops-artifacts/<key>
		if !strings.HasPrefix(r.URL.Path, "/doops-artifacts/") {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/doops-artifacts/")
		switch r.Method {
		case http.MethodPut:
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read failed", http.StatusInternalServerError)
				return
			}
			mu.Lock()
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				http.Error(w, "NoSuchKey", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer fakeMinIO.Close()

	secret := cosSecret{
		AccessKeyID:     "AKIDRELAY",
		SecretAccessKey: "synthetic-secret-relay",
		Endpoint:        fakeMinIO.URL,
		Region:          "us-east-1",
		Bucket:          "doops-artifacts",
		ForcePathStyle:  true,
	}

	now := time.Now().UTC()
	handler := &cosRelayHTTPHandler{
		loadSecret: func() (cosSecret, error) { return secret, nil },
		now:        func() time.Time { return now },
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cosRelayObjectPath, handler.Handle)
	gw := httptest.NewServer(mux)
	defer gw.Close()

	bucket := wrapCOSBucketForRelay(&fakeCOSBucket{}, secret, gw.URL)
	key := "sessions/usr_test/sess1/snapshots/0123456789abcdef0123456789abcdef01234567/hello.txt"
	payload := []byte("streamed-through-gateway-to-private-minio")

	// 1. Signed PUT streams payload into private HTTP MinIO.
	putPresign, err := bucket.PresignPut(context.Background(), key, "text/plain", int64(len(payload)), 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignPut failed: %v", err)
	}
	if !strings.HasPrefix(putPresign.URL, gw.URL+cosRelayObjectPath+"?") {
		t.Fatalf("unexpected relay PUT URL: %s", putPresign.URL)
	}
	putReq, err := http.NewRequest(http.MethodPut, putPresign.URL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new PUT req: %v", err)
	}
	putReq.ContentLength = int64(len(payload))
	putReq.Header.Set("Content-Type", putPresign.Headers["Content-Type"])
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT relay request failed: %v", err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT relay status = %d, want 200", putResp.StatusCode)
	}

	// 2. PUT with wrong size must fail closed (400).
	badSizeReq, _ := http.NewRequest(http.MethodPut, putPresign.URL, bytes.NewReader([]byte("short")))
	badSizeReq.ContentLength = 5
	badSizeResp, err := http.DefaultClient.Do(badSizeReq)
	if err != nil {
		t.Fatalf("bad size PUT failed: %v", err)
	}
	badSizeResp.Body.Close()
	if badSizeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("size mismatch status = %d, want 400", badSizeResp.StatusCode)
	}

	// 3. Replaying PUT URL as GET must fail closed (403).
	replayGetResp, err := http.Get(putPresign.URL)
	if err != nil {
		t.Fatalf("replay GET failed: %v", err)
	}
	replayGetResp.Body.Close()
	if replayGetResp.StatusCode != http.StatusForbidden {
		t.Fatalf("PUT token replayed as GET status = %d, want 403", replayGetResp.StatusCode)
	}

	// 4. Signed GET streams exact bytes back from private HTTP MinIO.
	getURL, err := bucket.PresignGet(context.Background(), key, 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet failed: %v", err)
	}
	getResp, err := http.Get(getURL)
	if err != nil {
		t.Fatalf("GET relay request failed: %v", err)
	}
	gotBody, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET relay status = %d, want 200", getResp.StatusCode)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("GET relay body = %q, want %q", gotBody, payload)
	}

	// 5. Tampered signature must fail closed (403).
	parsed, _ := url.Parse(getURL)
	q := parsed.Query()
	q.Set("sig", strings.Repeat("0", 64))
	parsed.RawQuery = q.Encode()
	tamperedResp, _ := http.Get(parsed.String())
	tamperedResp.Body.Close()
	if tamperedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered sig status = %d, want 403", tamperedResp.StatusCode)
	}

	// 6. Expired URL must fail closed (403).
	expiredURL := signCOSRelayURL(gw.URL, http.MethodGet, key, 0, now.Add(-1*time.Minute).Unix())
	expiredResp, _ := http.Get(expiredURL)
	expiredResp.Body.Close()
	if expiredResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired URL status = %d, want 403", expiredResp.StatusCode)
	}

	// 7. Non-sessions key must be rejected.
	if _, err := bucket.PresignGet(context.Background(), "other-bucket-file.txt", 5*time.Minute); err == nil {
		t.Fatalf("non-sessions key should be rejected")
	}

	// 8. Unsupported HTTP method must return 405.
	delReq, _ := http.NewRequest(http.MethodDelete, getURL, nil)
	delResp, _ := http.DefaultClient.Do(delReq)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE relay status = %d, want 405", delResp.StatusCode)
	}
}
