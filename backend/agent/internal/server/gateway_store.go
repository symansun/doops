package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

type tokenUsageStamp struct {
	at time.Time
	ip string
}

// gatewayStoreBackend reads DOOPS_GATEWAY_STORE. DoOps Gateway uses MongoDB
// exclusively as its control-plane storage engine; empty or "mongodb" selects
// mongodb, and any other value (including retired "sqlite" or "mysql") fails
// closed at startup rather than falling back silently.
func gatewayStoreBackend() (string, error) {
	switch backend := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_STORE")); backend {
	case "", "mongodb":
		return "mongodb", nil
	default:
		return "", fmt.Errorf("gateway_store_invalid: DOOPS_GATEWAY_STORE=%q is not a supported backend (allowed: mongodb)", backend)
	}
}

func chmodIfExists(path string, mode os.FileMode) error {
	if err := os.Chmod(path, mode); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func trimTail(s string, max int) string {
	if max <= 0 {
		return s
	}
	return utf8Tail(s, max)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}
