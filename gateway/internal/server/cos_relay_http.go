package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/user/doops/agent/pkg/agentserver"
)

const cosRelayObjectPath = "/v1/cos/object"

type cosRelayBaseURLContextKey struct{}

func contextWithCOSRelayBaseURL(ctx context.Context, baseURL string) context.Context {
	baseURL = normalizeCOSRelayBaseURL(baseURL)
	if baseURL == "" {
		return ctx
	}
	return context.WithValue(ctx, cosRelayBaseURLContextKey{}, baseURL)
}

func cosRelayBaseURLFromContext(ctx context.Context) string {
	if override := normalizeCOSRelayBaseURL(os.Getenv("DOOPS_COS_RELAY_BASE_URL")); override != "" {
		return override
	}
	if ctx != nil {
		if value, ok := ctx.Value(cosRelayBaseURLContextKey{}).(string); ok && value != "" {
			return value
		}
	}
	return normalizeCOSRelayBaseURL(os.Getenv("DOOPS_PUBLIC_URL"))
}

func normalizeCOSRelayBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return scheme + "://" + parsed.Host + strings.TrimRight(parsed.Path, "/")
}

func gatewayRequestBaseURL(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := firstForwardedValue(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return ""
	}
	scheme := strings.ToLower(firstForwardedValue(r.Header.Get("X-Forwarded-Proto")))
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return normalizeCOSRelayBaseURL(scheme + "://" + host)
}

func firstForwardedValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if head, _, ok := strings.Cut(raw, ","); ok {
		raw = head
	}
	return strings.TrimSpace(raw)
}

func shouldUseCOSRelay(secret cosSecret, relayBaseURL string) bool {
	if normalizeCOSRelayBaseURL(relayBaseURL) == "" {
		return false
	}
	if parseCOSBoolEnv("DOOPS_COS_RELAY_ALWAYS") {
		return true
	}
	// Cluster-internal / private plain-HTTP S3 endpoints (e.g. self-hosted MinIO
	// via *.svc.cluster.local) are not directly reachable by external CLIs or
	// allowed by Agent HTTPS-only cos_sync validation; relay signed GET/PUT
	// through Gateway's existing /v1/cos/object endpoint automatically.
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(secret.Endpoint)), "http://")
}

func wrapCOSBucketForRelay(inner cosBucket, secret cosSecret, relayBaseURL string) cosBucket {
	if inner == nil || !shouldUseCOSRelay(secret, relayBaseURL) {
		return inner
	}
	return &relayCOSBucket{
		cosBucket: inner,
		baseURL:   normalizeCOSRelayBaseURL(relayBaseURL),
	}
}

type relayCOSBucket struct {
	cosBucket
	baseURL string
}

func (b *relayCOSBucket) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	if !validCOSRelayKey(key) {
		return "", agentserver.CosFail(cosErrKeyRejected)
	}
	if ttl <= 0 {
		ttl = cosPresignGetTTL
	}
	return signCOSRelayURL(b.baseURL, http.MethodGet, key, 0, time.Now().UTC().Add(ttl).Unix()), nil
}

func (b *relayCOSBucket) PresignPut(_ context.Context, key, contentType string, size int64, ttl time.Duration) (cosPresign, error) {
	if !validCOSRelayKey(key) || size <= 0 {
		return cosPresign{}, agentserver.CosFail(cosErrKeyRejected)
	}
	if ttl <= 0 {
		ttl = cosPresignPutTTL
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	return cosPresign{
		URL:     signCOSRelayURL(b.baseURL, http.MethodPut, key, size, time.Now().UTC().Add(ttl).Unix()),
		Method:  http.MethodPut,
		Headers: map[string]string{"Content-Type": contentType},
	}, nil
}

var (
	cosRelayFallbackKeyOnce sync.Once
	cosRelayFallbackKey     []byte
)

func cosRelaySigningKey() []byte {
	if secret := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_SECRET_KEY")); secret != "" {
		sum := sha256.Sum256([]byte("doops-cos-relay-v1:" + secret))
		return sum[:]
	}
	cosRelayFallbackKeyOnce.Do(func() {
		buf := make([]byte, 32)
		_, _ = rand.Read(buf)
		cosRelayFallbackKey = buf
	})
	return cosRelayFallbackKey
}

func computeCOSRelaySignature(method, key string, size, exp int64) string {
	mac := hmac.New(sha256.New, cosRelaySigningKey())
	_, _ = mac.Write([]byte(method))
	_, _ = mac.Write([]byte{'\n'})
	_, _ = mac.Write([]byte(key))
	_, _ = mac.Write([]byte{'\n'})
	_, _ = mac.Write([]byte(strconv.FormatInt(size, 10)))
	_, _ = mac.Write([]byte{'\n'})
	_, _ = mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func signCOSRelayURL(baseURL, method, key string, size, exp int64) string {
	q := url.Values{}
	q.Set("key", key)
	if method == http.MethodPut {
		q.Set("size", strconv.FormatInt(size, 10))
	}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sig", computeCOSRelaySignature(method, key, size, exp))
	return strings.TrimRight(baseURL, "/") + cosRelayObjectPath + "?" + q.Encode()
}

func validCOSRelayKey(key string) bool {
	if key == "" || !strings.HasPrefix(key, "sessions/") || strings.Contains(key, "\x00") || strings.Contains(key, "\\") {
		return false
	}
	cleaned := path.Clean(key)
	if cleaned != key || !strings.HasPrefix(cleaned, "sessions/") || strings.Contains(cleaned, "/../") {
		return false
	}
	return true
}

func verifyCOSRelayQuery(method string, q url.Values, now time.Time) (string, int64, bool) {
	if method != http.MethodGet && method != http.MethodPut {
		return "", 0, false
	}
	key := q.Get("key")
	if !validCOSRelayKey(key) {
		return "", 0, false
	}
	exp, err := strconv.ParseInt(strings.TrimSpace(q.Get("exp")), 10, 64)
	if err != nil || exp <= 0 || now.UTC().Unix() > exp {
		return "", 0, false
	}
	var size int64
	if method == http.MethodPut {
		size, err = strconv.ParseInt(strings.TrimSpace(q.Get("size")), 10, 64)
		if err != nil || size <= 0 {
			return "", 0, false
		}
	}
	sig := strings.TrimSpace(q.Get("sig"))
	if sig == "" {
		return "", 0, false
	}
	expected := computeCOSRelaySignature(method, key, size, exp)
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return "", 0, false
	}
	return key, size, true
}

type cosRelayHTTPHandler struct {
	loadSecret func() (cosSecret, error)
	now        func() time.Time
}

func newCOSRelayHTTPHandler() *cosRelayHTTPHandler {
	return &cosRelayHTTPHandler{
		loadSecret: loadGatewayCOSConfig,
		now:        time.Now,
	}
}

func (h *cosRelayHTTPHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nowFn := h.now
	if nowFn == nil {
		nowFn = time.Now
	}
	key, expectedSize, ok := verifyCOSRelayQuery(r.Method, r.URL.Query(), nowFn())
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	loadFn := h.loadSecret
	if loadFn == nil {
		loadFn = loadGatewayCOSConfig
	}
	secret, err := loadFn()
	if err != nil {
		http.Error(w, cosCategory(err), http.StatusServiceUnavailable)
		return
	}
	client, err := newCOSClient(r.Context(), cosClientParams{
		Endpoint:        secret.Endpoint,
		Region:          secret.Region,
		AccessKeyID:     secret.AccessKeyID,
		SecretAccessKey: secret.SecretAccessKey,
		ForcePathStyle:  secret.ForcePathStyle,
	})
	if err != nil {
		http.Error(w, cosErrBucketUnavailable, http.StatusBadGateway)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	switch r.Method {
	case http.MethodGet:
		out, err := client.GetObject(r.Context(), &s3.GetObjectInput{
			Bucket: aws.String(secret.Bucket),
			Key:    aws.String(key),
		})
		if err != nil {
			http.Error(w, cosErrObjectMissing, http.StatusNotFound)
			return
		}
		defer out.Body.Close()
		ct := strings.TrimSpace(aws.ToString(out.ContentType))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		if out.ContentLength != nil && *out.ContentLength >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(*out.ContentLength, 10))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, out.Body)

	case http.MethodPut:
		if r.ContentLength != expectedSize {
			http.Error(w, cosErrSizeMismatch, http.StatusBadRequest)
			return
		}
		ct := strings.TrimSpace(r.Header.Get("Content-Type"))
		if ct == "" {
			ct = "application/octet-stream"
		}
		_, err := client.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket:        aws.String(secret.Bucket),
			Key:           aws.String(key),
			Body:          io.LimitReader(r.Body, expectedSize),
			ContentLength: aws.Int64(expectedSize),
			ContentType:   aws.String(ct),
		})
		if err != nil {
			http.Error(w, cosErrPutFailed, http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
