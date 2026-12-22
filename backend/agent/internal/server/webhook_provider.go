package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// webhookChannelAdapter encapsulates channel-specific HTTP payload formatting,
// request authentication/signing, and response classification without modifying
// the immutable canonical PlatformEvent stored in the outbox.
type webhookChannelAdapter interface {
	BuildRequest(ctx context.Context, job *webhookDeliveryJob, now time.Time) (*http.Request, error)
	ClassifyResponse(statusCode int, headers http.Header, body []byte) (category string, retryable bool, retryAfter time.Duration)
}

func webhookAdapterFor(provider string) webhookChannelAdapter {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case WebhookProviderDingTalk:
		return dingtalkWebhookAdapter{}
	default:
		return genericWebhookAdapter{}
	}
}

type genericWebhookAdapter struct{}

func (genericWebhookAdapter) BuildRequest(ctx context.Context, job *webhookDeliveryJob, now time.Time) (*http.Request, error) {
	timestamp := strconv.FormatInt(now.Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(job.Body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "DoOps-Webhook/1")
	req.Header.Set("X-DoOps-Event", job.EventType)
	req.Header.Set("X-DoOps-Event-Id", job.EventID)
	req.Header.Set("X-DoOps-Delivery-Id", job.DeliveryID)
	req.Header.Set("X-DoOps-Endpoint-Id", job.EndpointID)
	req.Header.Set("X-DoOps-Attempt", strconv.Itoa(job.Attempt))
	req.Header.Set("X-DoOps-Timestamp", timestamp)
	signatures := []string{webhookSign(job.Secret, timestamp, job.Body)}
	if job.PreviousSecret != "" && job.PreviousSecretExpires > now.UnixMilli() {
		signatures = append(signatures, webhookSign(job.PreviousSecret, timestamp, job.Body))
	}
	req.Header.Set("X-DoOps-Signature", "v1="+strings.Join(signatures, ",v1="))
	return req, nil
}

func (genericWebhookAdapter) ClassifyResponse(statusCode int, headers http.Header, _ []byte) (string, bool, time.Duration) {
	if statusCode >= 200 && statusCode < 300 {
		return "", false, 0
	}
	retryAfter := webhookRetryAfter(headers.Get("Retry-After"))
	if statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooEarly || statusCode == http.StatusTooManyRequests || statusCode >= 500 {
		return fmt.Sprintf("http_%d", statusCode), true, retryAfter
	}
	return fmt.Sprintf("http_%d", statusCode), false, 0
}

// webhookRateLimiter enforces a lazy sliding-window per-endpoint rate limit
// (without background goroutines or timers) to stay below DingTalk's 20 msg/min
// custom-robot quota.
type webhookRateLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	limit   int
	history map[string][]time.Time
}

func newWebhookRateLimiter(window time.Duration, limit int) *webhookRateLimiter {
	if window <= 0 {
		window = time.Minute
	}
	if limit <= 0 {
		limit = 18
	}
	return &webhookRateLimiter{
		window:  window,
		limit:   limit,
		history: make(map[string][]time.Time),
	}
}

// Reserve attempts to consume one send slot for endpointID at now.
// When allowed is false, retryAt indicates the earliest instant the window has room.
func (l *webhookRateLimiter) Reserve(endpointID string, now time.Time) (allowed bool, retryAt time.Time) {
	if l == nil || strings.TrimSpace(endpointID) == "" {
		return true, time.Time{}
	}
	cutoff := now.Add(-l.window)
	l.mu.Lock()
	defer l.mu.Unlock()

	stamps := l.history[endpointID]
	kept := stamps[:0]
	for _, ts := range stamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= l.limit {
		l.history[endpointID] = kept
		waitUntil := kept[0].Add(l.window).Add(250 * time.Millisecond)
		if !waitUntil.After(now) {
			waitUntil = now.Add(time.Second)
		}
		return false, waitUntil
	}
	l.history[endpointID] = append(kept, now)
	return true, time.Time{}
}
