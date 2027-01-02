package agentserver

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

func TrimTail(s string, max int) string {
	if max <= 0 {
		return s
	}
	return Utf8Tail(s, max)
}

func ParseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

func RandomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}
