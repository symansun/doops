package server

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/protocol"
)

// scrubURLCredentials rewrites every URL in text so that only the scheme, host
// (with port) and path survive. Userinfo, query and fragment are removed: an
// upstream transport error stringifies its full target, so a token that a
// client put in the query, or credentials a legacy upstream URL carried in
// userinfo, would otherwise reach audit_events.error verbatim.
//
// A URL is any "scheme://" token whose scheme matches RFC 3986
// ([A-Za-z][A-Za-z0-9+.-]*), not only http(s): historical audit rows also hold
// postgres://, redis:// and mysql:// targets with userinfo. Query is dropped
// for every scheme, without trying to judge which keys are harmless: a
// postgres URL's sslmode=require is not a secret, but the same position can
// carry a credential under a harmless-looking key, so the rule treats every
// query as credentials and prefers losing information over keeping a secret.
//
// The text outside the URLs is returned byte for byte unchanged, and every URL
// that cannot be parsed is replaced as a whole by "<unparsable-url>": losing the
// URL is preferable to persisting credentials in a shape we failed to identify.
func scrubURLCredentials(text string) string {
	return protocol.ScrubURLCredentials(text)
}

// scrubAuditError is the audit boundary for FinishAudit.Error text the Gateway
// did not author itself: an Agent or upstream error envelope can quote the URL
// its tool tried to reach, including userinfo and query values.
//
// The URL scrub runs first and the existing secret sanitizer second, on purpose.
// sanitizeSecretText trims the text to its 1200-byte tail; rewriting URLs before
// that trim means a URL is never cut in half (a truncated URL fails closed to
// "<unparsable-url>" and takes the host and path the audit row needs with it),
// and the sanitizer still redacts Authorization-style values the URL scrub does
// not know about.
func scrubAuditError(text string) string {
	return agentserver.SanitizeSecretText(scrubURLCredentials(text))
}

// recordProxyFinish attaches a scrubbed terminal AuditFinish to the active
// proxy operation so finishActiveOperation persists audit_events, File-First
// audit logs, and any execution.finished webhook event in one atomic commit
// instead of double-writing audit_events.
func (c *ClientService) recordProxyFinish(opID string, finish AuditFinish) {
	finish.Error = scrubURLCredentials(finish.Error)
	if finish.EndedAt.IsZero() {
		finish.EndedAt = time.Now().UTC()
	}
	c.activeOpsMu.Lock()
	if op := c.activeOps[opID]; op != nil {
		copied := finish
		op.finish = &copied
	}
	c.activeOpsMu.Unlock()
}

type auditTailBuffer struct {
	max int
	buf []byte
}

func newAuditTailBuffer(max int) *auditTailBuffer {
	if max < 0 {
		max = 0
	}
	return &auditTailBuffer{max: max}
}

func (b *auditTailBuffer) WriteString(s string) {
	if b.max == 0 || s == "" {
		return
	}
	if len(s) >= b.max {
		b.buf = append(b.buf[:0], s[len(s)-b.max:]...)
		return
	}
	b.buf = append(b.buf, s...)
	if overflow := len(b.buf) - b.max; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:b.max]
	}
}

func (b *auditTailBuffer) Len() int {
	return len(b.buf)
}

// String drops a rune the byte bound split at the start of the tail and
// normalizes any remaining invalid UTF-8 bytes to U+FFFD so BSON/JSON
// persistence never fails on binary or non-UTF-8 command output.
func (b *auditTailBuffer) String() string {
	start := 0
	for start < len(b.buf) && start < utf8.UTFMax && !utf8.RuneStart(b.buf[start]) {
		start++
	}
	return strings.ToValidUTF8(string(b.buf[start:]), "\uFFFD")
}

// auditHeadTailBuffer keeps both the initial head bytes (e.g. startup errors
// and first failure lines) and the trailing tail bytes (final exit status)
// within a fixed memory budget without losing either end on long outputs.
type auditHeadTailBuffer struct {
	headMax  int
	tailMax  int
	head     []byte
	tail     []byte
	overflow bool
	omitted  int64
}

func newAuditHeadTailBuffer(headMax, tailMax int) *auditHeadTailBuffer {
	if headMax < 0 {
		headMax = 0
	}
	if tailMax < 0 {
		tailMax = 0
	}
	return &auditHeadTailBuffer{
		headMax: headMax,
		tailMax: tailMax,
	}
}

func (b *auditHeadTailBuffer) WriteString(s string) {
	if s == "" || (b.headMax == 0 && b.tailMax == 0) {
		return
	}
	rem := s
	if len(b.head) < b.headMax {
		need := b.headMax - len(b.head)
		if len(rem) <= need {
			b.head = append(b.head, rem...)
			return
		}
		b.head = append(b.head, rem[:need]...)
		rem = rem[need:]
	}
	if b.tailMax == 0 {
		b.overflow = true
		b.omitted += int64(len(rem))
		return
	}
	if len(rem) >= b.tailMax {
		b.overflow = true
		b.omitted += int64(len(b.tail) + len(rem) - b.tailMax)
		b.tail = append(b.tail[:0], rem[len(rem)-b.tailMax:]...)
		return
	}
	b.tail = append(b.tail, rem...)
	if excess := len(b.tail) - b.tailMax; excess > 0 {
		b.overflow = true
		b.omitted += int64(excess)
		copy(b.tail, b.tail[excess:])
		b.tail = b.tail[:b.tailMax]
	}
}

func (b *auditHeadTailBuffer) Len() int {
	return len(b.head) + len(b.tail)
}

func (b *auditHeadTailBuffer) String() string {
	if !b.overflow {
		combined := make([]byte, 0, len(b.head)+len(b.tail))
		combined = append(combined, b.head...)
		combined = append(combined, b.tail...)
		return strings.ToValidUTF8(string(combined), "\uFFFD")
	}
	headEnd := len(b.head)
	for headEnd > 0 && !utf8.Valid(b.head[:headEnd]) {
		headEnd--
	}
	tailStart := 0
	for tailStart < len(b.tail) && tailStart < utf8.UTFMax && !utf8.RuneStart(b.tail[tailStart]) {
		tailStart++
	}
	headStr := strings.ToValidUTF8(string(b.head[:headEnd]), "\uFFFD")
	tailStr := strings.ToValidUTF8(string(b.tail[tailStart:]), "\uFFFD")
	sep := fmt.Sprintf("\n... [omitted %d bytes] ...\n", b.omitted)
	return headStr + sep + tailStr
}
