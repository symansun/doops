package server

import (
	"strings"
	"unicode/utf8"
)

// normalizeUTF8ForStore replaces any malformed UTF-8 byte sequences with U+FFFD
// so strict MySQL utf8mb4 writes never fail with Error 1366 (Incorrect string
// value) when inputs or command outputs contain arbitrary bytes.
func normalizeUTF8ForStore(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// truncateUTF8Bytes bounds s to at most maxBytes bytes without splitting a
// multi-byte UTF-8 rune, and normalizes any malformed UTF-8 bytes so the result
// is always valid UTF-8 safe for MySQL utf8mb4 columns and JSON payloads.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	s = normalizeUTF8ForStore(s)
	if len(s) <= maxBytes {
		return s
	}
	// Walk back at most utf8.UTFMax-1 bytes to land on a rune boundary.
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// splitUTF8Chunks returns consecutive, order-preserving chunks of s, each at
// most chunkBytes long and never splitting a UTF-8 rune. The concatenation of
// the result is exactly s, which is what storage sharding relies on.
func splitUTF8Chunks(s string, chunkBytes int) []string {
	s = normalizeUTF8ForStore(s)
	if s == "" {
		return nil
	}
	if chunkBytes <= 0 || len(s) <= chunkBytes {
		return []string{s}
	}
	chunks := make([]string, 0, len(s)/chunkBytes+1)
	for len(s) > 0 {
		if len(s) <= chunkBytes {
			chunks = append(chunks, s)
			break
		}
		cut := chunkBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if cut == 0 {
			// chunkBytes is smaller than one rune; grow to the rune boundary.
			_, size := utf8.DecodeRuneInString(s)
			cut = size
		}
		chunks = append(chunks, s[:cut])
		s = s[cut:]
	}
	return chunks
}
