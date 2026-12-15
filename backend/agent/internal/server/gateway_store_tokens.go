package server

import (
	"crypto/sha256"

	"encoding/hex"
	"errors"

	"strings"
	"time"
)

type TokenKind string

const (
	TokenKindUser TokenKind = "user"
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
)

type AuthFailureReason string

const (
	AuthFailureMissing       AuthFailureReason = "missing"
	AuthFailureInvalid       AuthFailureReason = "invalid"
	AuthFailureExpired       AuthFailureReason = "expired"
	AuthFailureRevoked       AuthFailureReason = "revoked"
	AuthFailureUserDisabled  AuthFailureReason = "user_disabled"
	AuthFailureInvalidExpiry AuthFailureReason = "invalid_expiry"
)

// TokenAuthError keeps the authentication failure category while preserving
// errors.Is(err, ErrUnauthorized) for callers that only need the auth boundary.
// Subject is populated only when the presented token secret verified against a
// stored hash before rejection (revoked, expired, or disabled user), so unknown
// tokens can never enumerate stored token IDs.
type TokenAuthError struct {
	Reason  AuthFailureReason
	Subject *TokenAuth
}

func (e *TokenAuthError) Error() string {
	return "gateway authentication failed: " + string(e.Reason)
}

func (e *TokenAuthError) Unwrap() error { return ErrUnauthorized }

func authFailure(reason AuthFailureReason) error { return &TokenAuthError{Reason: reason} }

func authFailureWithSubject(reason AuthFailureReason, subject TokenAuth) error {
	copySubject := subject
	return &TokenAuthError{Reason: reason, Subject: &copySubject}
}

type CreateTokenRequest struct {
	Kind      TokenKind
	UserID    string
	Name      string
	Cluster   string
	Instance  string
	ExpiresAt time.Time
	IssuedVia string
}

type CreatedToken struct {
	ID        string
	Prefix    string
	Plaintext string
	Name      string
	CreatedAt time.Time
	ExpiresAt time.Time
}

type TokenAuth struct {
	TokenID   string
	UserID    string
	UserName  string
	TokenName string
	ClientIP  string
	UserAgent string
	Kind      TokenKind
	Cluster   string
	Instance  string
}

const (
	defaultTokenUsageTouchInterval = 60 * time.Second
	tokenUsageCacheMaxEntries      = 8192
)

// TouchTokenUsage records a verified token's latest activity timestamp and
// client IP. Writes are throttled per token to avoid MySQL/SQLite write
// amplification on high-frequency RPC/polling endpoints, while an IP change
// flushes immediately so suspicious token reuse across addresses is visible.

// tokenFastHashPrefix marks the post-S-04 stored form of tokens.hash. The
// prefix keeps the two generations distinguishable forever, which is what makes
// the lazy upgrade possible without a migration script.
const tokenFastHashPrefix = "sha256:"

// tokenFastHashHexLength is the hex width of the digest tokenFastHash writes.
const tokenFastHashHexLength = 2 * sha256.Size

// tokenFastHashMaxLength is the longest stored form this generation can produce:
// prefix plus digest. Storage widths derive from it rather than from the literal
// 71, so changing the prefix or the digest size moves the schema guards with it.
const tokenFastHashMaxLength = len(tokenFastHashPrefix) + tokenFastHashHexLength

// tokenFastHash is the stored form for newly issued tokens: sha256 over the
// full plaintext, 128-bit random secret included. bcrypt bought nothing here -
// there is no dictionary to guess from a random 128-bit secret - and cost every
// request 50-100 ms.
func tokenFastHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return tokenFastHashPrefix + hex.EncodeToString(sum[:])
}

func isTokenFastHash(hash string) bool { return strings.HasPrefix(hash, tokenFastHashPrefix) }

// isLegacyTokenHash reports whether hash is one of the bcrypt forms issued
// before S-04.
func isLegacyTokenHash(hash string) bool {
	return strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$") || strings.HasPrefix(hash, "$2y$")
}

// verifyTokenHash checks token against the stored hash. A legacy bcrypt row is
// verified with bcrypt and then rewritten in the fast form in this same request;
// a failed comparison never rewrites anything. Revocation, expiry and
// disabled-user decisions stay in classifyTokenRecord and are still read from
// the database on every request.

// upgradeTokenHash rewrites one legacy hash in place and returns the rows it
// actually changed. The hash predicate makes it a compare-and-set: a concurrent
// request that already upgraded the row leaves this update at zero rows, so no
// writer can put a stale hash back. The error is deliberately not fatal - the
// request has already authenticated, the legacy hash stays verifiable, and the
// next request retries the upgrade.

// enrollmentHashTable names one of the two enrollment tables whose hash column
// can be lazily upgraded from bcrypt to the fast form. It is a closed set: each
// value maps to a literal statement in upgradeEnrollmentHash, so no table name
// ever reaches SQL from request input.
type enrollmentHashTable string

const (
	agentEnrollmentHashTable enrollmentHashTable = "agent_enrollments"
	edgeEnrollmentHashTable  enrollmentHashTable = "edge_enrollments"
)

// upgradeEnrollmentHash rewrites one legacy enrollment hash in place and returns
// the rows it actually changed, using the same compare-and-set shape as
// upgradeTokenHash: the hash predicate means a concurrent request that already
// upgraded the row leaves this update at zero rows, so no writer can put a
// stale hash back. A failed comparison never reaches this function. The error is
// deliberately not fatal - the request has already authenticated, the legacy
// hash stays verifiable, and the next request retries the upgrade.

func classifyTokenRecord(auth TokenAuth, expires, revoked string, disabled int, now time.Time) (TokenAuth, error) {
	if disabled != 0 {
		return TokenAuth{}, authFailureWithSubject(AuthFailureUserDisabled, auth)
	}
	if revoked != "" {
		return TokenAuth{}, authFailureWithSubject(AuthFailureRevoked, auth)
	}
	if expires != "" {
		exp, err := parseTime(expires)
		if err != nil {
			return TokenAuth{}, authFailureWithSubject(AuthFailureInvalidExpiry, auth)
		}
		if !now.Before(exp) {
			return TokenAuth{}, authFailureWithSubject(AuthFailureExpired, auth)
		}
	}
	return auth, nil
}

// Recheck the verified connection identity without retaining its plaintext token.

func tokenIDFromPlaintext(token string) string {
	parts := strings.Split(strings.TrimSpace(token), "_")
	if len(parts) < 6 || parts[0] != "dgw" || parts[3] != "tok" || parts[4] == "" {
		return ""
	}
	return "tok_" + parts[4]
}

// legacyTokenBcryptDigest pre-hashes a 128-bit random API token to a fixed
// 32-byte digest before legacy bcrypt comparison (bcrypt truncates inputs over
// 72 bytes). This helper is strictly for high-entropy API tokens, never user
// passwords.
func legacyTokenBcryptDigest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
