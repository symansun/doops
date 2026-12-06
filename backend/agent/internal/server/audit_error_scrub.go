package server

import (
	"time"

	"github.com/user/doops/agent/internal/kernel"
)

// unparsableURLPlaceholder replaces a URL that cannot be parsed. The original
// text is never kept: a URL the parser rejects is exactly the one whose
// credential boundaries are unknown, so keeping it would persist a secret.
const unparsableURLPlaceholder = "<unparsable-url>"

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
	return kernel.ScrubURLCredentials(text)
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
	return sanitizeSecretText(scrubURLCredentials(text))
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

// finishProxyAudit is the proxy tunnel's audit write boundary: the tunnel relays
// the Agent's http.Client.Do error text, which stringifies the whole upstream
// target, so the terminal error is de-credentialed before it can reach
// audit_events.error. Status, byte counts and every other field pass through
// untouched, as does the part of the error text that is not a URL.
func (c *ClientService) finishProxyAudit(id int64, finish AuditFinish) error {
	finish.Error = scrubURLCredentials(finish.Error)
	return c.finishExecutionAudit(id, finish)
}
