package protocol

import "unicode/utf8"

// UTF8Head keeps at most max bytes from the start of s without splitting a rune.
func UTF8Head(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	end := max
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// UTF8Tail keeps at most max bytes from the end of s without splitting a rune.
// A byte cut used to start Chinese text with U+FFFD.
func UTF8Tail(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// UTF8HeadTail preserves both the beginning and end of s when len(s) exceeds
// maxBytes, inserting sep between the two UTF-8-safe slices. Callers must
// redact secrets BEFORE calling UTF8HeadTail so truncation never splits a
// credential pattern across the omitted middle.
func UTF8HeadTail(s string, maxBytes, headBytes, tailBytes int, sep string) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if sep == "" {
		sep = " ... [truncated] ... "
	}
	avail := maxBytes - len(sep)
	if avail <= 0 {
		return UTF8Head(s, maxBytes)
	}
	if headBytes <= 0 && tailBytes <= 0 {
		headBytes = (avail * 2) / 3
		tailBytes = avail - headBytes
	} else if headBytes+tailBytes > avail {
		headBytes = (avail * headBytes) / (headBytes + tailBytes)
		tailBytes = avail - headBytes
	}
	head := UTF8Head(s, headBytes)
	tail := UTF8Tail(s, tailBytes)
	if len(head)+len(tail) >= len(s) {
		return s
	}
	return head + sep + tail
}
