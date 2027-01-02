package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// loginIPLimitMultiplier gives one client address room for several accounts
// (for example many users behind one NAT) before the address itself is limited.
const loginIPLimitMultiplier = 5

// loginLimiterMaxKeys caps the failure table. Credential checks are slow
// (bcrypt) and run concurrently, so a flood of simultaneous failures from one
// address can evict the account keys recorded just before it. Expired entries are swept first;
// if the table is still full, arbitrary entries are evicted so memory stays
// bounded no matter how many distinct usernames or addresses are tried.
const loginLimiterMaxKeys = 8192

// loginFailureMaxAge bounds how long a successful login suppresses the
// failures recorded for the same pair before it: no login window exceeds it.
const loginFailureMaxAge = time.Hour

// loginFailureLimiter counts failed password logins per client address and per
// (client address, username). It never limits a username on its own, so a
// client cannot lock another user out from a different address.
type loginFailureLimiter struct {
	mu sync.Mutex
	// verifiedAt holds the last successful login per (address, username). A
	// failure recorded before it belongs to an earlier, successful attempt
	// sequence and is not counted; that lets a user clear their own history
	// from this address with the right password without letting anyone else
	// clear it, because the reset is tied to an address the caller's bucket
	// does not cover (behind the console every user shares the console host).
	verifiedAt map[string]time.Time
	byIP       map[string][]time.Time
	byIPKey    map[string][]time.Time
	maxKeys    int
}

func newLoginFailureLimiter() *loginFailureLimiter {
	return &loginFailureLimiter{
		verifiedAt: map[string]time.Time{},
		byIP:       map[string][]time.Time{},
		byIPKey:    map[string][]time.Time{},
		maxKeys:    loginLimiterMaxKeys,
	}
}

func loginAccountKey(ip, username string) string {
	return ip + "\x00" + normalizeLoginName(username)
}

func (l *loginFailureLimiter) retryAfter(ip, username string, now time.Time, limit int, window time.Duration) time.Duration {
	if l == nil || limit <= 0 || window <= 0 {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	addressFailures := pruneLoginTimes(l.byIP, ip, now, window)
	key := loginAccountKey(ip, username)
	accountFailures := pruneLoginTimes(l.byIPKey, key, now, window)
	// A successful login clears only this account's history, never the IP budget.
	if verifiedAt, ok := l.verifiedAt[key]; ok {
		accountFailures = failuresAfter(accountFailures, verifiedAt)
		l.byIPKey[key] = accountFailures
	}
	wait := func(failures []time.Time, budget int) time.Duration {
		if len(failures) < budget {
			return 0
		}
		// Concurrent checks can finish out of order and exceed the budget.
		slices.SortFunc(failures, time.Time.Compare)
		return failures[len(failures)-budget].Add(window).Sub(now)
	}
	return max(wait(accountFailures, limit), wait(addressFailures, limit*loginIPLimitMultiplier))
}

// failuresAfter drops the failures recorded before since.
func failuresAfter(failures []time.Time, since time.Time) []time.Time {
	kept := failures[:0]
	for _, failure := range failures {
		if !failure.Before(since) {
			kept = append(kept, failure)
		}
	}
	return kept
}

func (l *loginFailureLimiter) record(ip, username string, now time.Time, window time.Duration) {
	if l == nil || window <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := loginAccountKey(ip, username)
	l.byIP[ip] = append(pruneLoginTimes(l.byIP, ip, now, window), now)
	l.byIPKey[key] = append(pruneLoginTimes(l.byIPKey, key, now, window), now)
	l.enforceCap(now, window)
}

// reset forgets the failures recorded for one (address, username) pair. A
// successful login therefore leaves the account exactly one typo from its
// limit instead of one earlier typo away from a lock, and every window the
// pair is seen through stays bounded by one limit. The per-address budget is
// deliberately left alone: it counts failures, not addresses, and forgetting
// it after every success would let a spray of unknown users reset the
// spraying address indefinitely.
func (l *loginFailureLimiter) reset(ip, username string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := loginAccountKey(ip, username)
	l.verifiedAt[key] = now
	delete(l.byIPKey, key)
	if len(l.verifiedAt) > l.maxKeys {
		// Attempt sequences older than any window no longer matter; drop them
		// first, then the least recently successful pairs if still over.
		cutoff := now.Add(-loginFailureMaxAge)
		for k, t := range l.verifiedAt {
			if t.Before(cutoff) {
				delete(l.verifiedAt, k)
			}
		}
		for len(l.verifiedAt) > l.maxKeys {
			oldestKey, oldest := "", now
			for k, t := range l.verifiedAt {
				if !t.After(oldest) {
					oldestKey, oldest = k, t
				}
			}
			delete(l.verifiedAt, oldestKey)
		}
	}
}

func (l *loginFailureLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byIP) + len(l.byIPKey)
}

func (l *loginFailureLimiter) enforceCap(now time.Time, window time.Duration) {
	maxKeys := l.maxKeys
	if maxKeys <= 0 {
		maxKeys = loginLimiterMaxKeys
	}
	if len(l.byIP)+len(l.byIPKey) <= maxKeys {
		return
	}
	for key := range l.byIP {
		pruneLoginTimes(l.byIP, key, now, window)
	}
	for key := range l.byIPKey {
		pruneLoginTimes(l.byIPKey, key, now, window)
	}
	// The per-address table is the hard budget with at most one small entry
	// per distinct address; evicting it would blind the limiter at the moment
	// it is under attack. Account keys go first.
	for key := range l.byIPKey {
		if len(l.byIP)+len(l.byIPKey) <= maxKeys {
			return
		}
		delete(l.byIPKey, key)
	}
	for key := range l.byIP {
		if len(l.byIP)+len(l.byIPKey) <= maxKeys {
			return
		}
		delete(l.byIP, key)
	}
}

func pruneLoginTimes(bucket map[string][]time.Time, key string, now time.Time, window time.Duration) []time.Time {
	current, ok := bucket[key]
	if !ok {
		return nil
	}
	cutoff := now.Add(-window)
	fresh := current[:0]
	for _, ts := range current {
		if ts.After(cutoff) {
			fresh = append(fresh, ts)
		}
	}
	if len(fresh) == 0 {
		delete(bucket, key)
		return nil
	}
	bucket[key] = fresh
	return fresh
}

func normalizeLoginName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// loginClientIP returns the address used for login failure buckets. The
// Gateway normally runs behind a local reverse proxy or an in-cluster ingress
// (see backend/gateway/nginx/doops-proxy.conf), so every request arrives from
// a loopback or private peer. Keying on that peer would put all clients in one
// bucket. The proxy-supplied client address (X-Real-IP, then the last
// X-Forwarded-For hop) is therefore used only when the direct peer is loopback
// or private; a direct public peer can never choose its own bucket.
func canonicalIPString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = host
	}
	trimmed = strings.TrimPrefix(strings.TrimSuffix(trimmed, "]"), "[")
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return netip.AddrFrom4(addr.As4()).String()
	}
	return netip.AddrFrom16(addr.As16()).String()
}

const (
	// GatewayTrustedProxyCIDRsEnv lists comma-separated proxy CIDRs or IPs
	// allowed to supply X-Forwarded-For / X-Real-IP headers. When unset,
	// loopback and RFC1918/ULA private peers remain trusted for backward
	// compatibility; setting explicit CIDRs blocks spoofing from untrusted LAN pods.
	GatewayTrustedProxyCIDRsEnv = "DOOPS_GATEWAY_TRUSTED_PROXY_CIDRS"
	// GatewayTrustedProxyHopsEnv configures how many trusted proxy hops sit in
	// front of the Gateway (0 = ignore proxy headers, 1..16 = peel N hops from
	// the right of X-Forwarded-For; empty defaults to 1 when peer is trusted).
	GatewayTrustedProxyHopsEnv = "DOOPS_GATEWAY_TRUSTED_PROXY_HOPS"
)

func isPrivateOrLoopbackIP(raw string) bool {
	canon := canonicalIPString(raw)
	if canon == "" {
		return false
	}
	addr, err := netip.ParseAddr(canon)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}

func gatewayTrustedProxyHops() (int, bool) {
	raw, ok := os.LookupEnv(GatewayTrustedProxyHopsEnv)
	raw = strings.TrimSpace(raw)
	if !ok || raw == "" {
		return 1, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, true
	}
	if n > 16 {
		return 16, true
	}
	return n, true
}

func isTrustedProxyPeer(host string) bool {
	canon := canonicalIPString(host)
	if canon == "" {
		return false
	}
	addr, err := netip.ParseAddr(canon)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	rawCIDRs := strings.TrimSpace(os.Getenv(GatewayTrustedProxyCIDRsEnv))
	if rawCIDRs == "" {
		return addr.IsLoopback() || addr.IsPrivate()
	}
	for _, entry := range strings.Split(rawCIDRs, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if prefix, err := netip.ParsePrefix(entry); err == nil && prefix.Contains(addr) {
				return true
			}
			continue
		}
		if exact, err := netip.ParseAddr(entry); err == nil && exact.Unmap() == addr {
			return true
		}
	}
	return false
}

func loginClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil || host == "" {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	peerCanon := canonicalIPString(host)
	hops, explicitHops := gatewayTrustedProxyHops()
	if hops == 0 || !isTrustedProxyPeer(host) {
		return peerCanon
	}
	// Default single-proxy mode (DOOPS_GATEWAY_TRUSTED_PROXY_HOPS unset) keeps
	// backward compatibility with reverse proxies (such as Nginx doops-proxy.conf)
	// that set X-Real-IP from $remote_addr alongside X-Forwarded-For. When hops
	// is explicitly configured, peel right-to-left from X-Forwarded-For first.
	if !explicitHops {
		if real := canonicalIPString(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		cleaned := make([]string, 0, len(parts))
		for _, p := range parts {
			if c := canonicalIPString(p); c != "" {
				cleaned = append(cleaned, c)
			}
		}
		if len(cleaned) >= hops {
			return cleaned[len(cleaned)-hops]
		}
		if len(cleaned) > 0 {
			return cleaned[0]
		}
	}
	if explicitHops && hops == 1 {
		if real := canonicalIPString(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}
	return peerCanon
}

// Headers the Web console sends with a signed browser address on
// /v1/auth/login. The console forwards every login from the console host, so
// without them all console users share one address bucket.
const (
	consoleClientIPHeader    = "X-DoOps-Client-IP"
	consoleClientIPSigHeader = "X-DoOps-Client-IP-Signature"
	// consoleForwardMaxSkew bounds the timestamp the console signs.
	consoleForwardMaxSkew = 2 * time.Minute
)

// consoleForwardedIP returns the browser address the console signed with
// secret, or "" when the request carries no valid signature. The signature is
// `t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "\n" + ip)>`; the
// timestamp must be within consoleForwardMaxSkew of now. No secret, a missing
// or duplicated header, or any malformed value yields "" and the caller keeps
// its usual address. Header values and the secret are never logged.
func consoleForwardedIP(r *http.Request, secret []byte, now time.Time) string {
	if len(secret) == 0 || r == nil {
		return ""
	}
	ips := r.Header.Values(consoleClientIPHeader)
	sigs := r.Header.Values(consoleClientIPSigHeader)
	if len(ips) != 1 || len(sigs) != 1 {
		return ""
	}
	ip := strings.TrimSpace(ips[0])
	canonIP := canonicalIPString(ip)
	if canonIP == "" || canonIP != ip {
		return ""
	}
	fields := strings.Split(strings.TrimSpace(sigs[0]), ",")
	if len(fields) != 2 {
		return ""
	}
	timestamp, ok := strings.CutPrefix(strings.TrimSpace(fields[0]), "t=")
	if !ok {
		return ""
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ""
	}
	signedAt := time.Unix(ts, 0)
	if signedAt.Before(now.Add(-consoleForwardMaxSkew)) || signedAt.After(now.Add(consoleForwardMaxSkew)) {
		return ""
	}
	v1, ok := strings.CutPrefix(strings.TrimSpace(fields[1]), "v1=")
	if !ok {
		return ""
	}
	got, err := hex.DecodeString(v1)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + "\n" + canonIP))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ""
	}
	return canonIP
}

// requestClientIP resolves the caller's real IP address for audit logging,
// token last-used tracking, and login rate limiting. A valid HMAC-signed
// X-DoOps-Client-IP header from the Web Console takes precedence; otherwise
// loginClientIP trusts X-Real-IP / rightmost X-Forwarded-For only from
// loopback or private proxy peers and falls back to RemoteAddr for direct peers.
func requestClientIP(r *http.Request, consoleForwardSecret []byte, now time.Time) string {
	if r == nil {
		return ""
	}
	if forwarded := consoleForwardedIP(r, consoleForwardSecret, now); forwarded != "" {
		return forwarded
	}
	return sanitizeAuditClientIP(loginClientIP(r))
}

func sanitizeAuditText(raw string, maxBytes int) string {
	if raw == "" || maxBytes <= 0 {
		return ""
	}
	raw = normalizeUTF8ForStore(raw)
	var b strings.Builder
	b.Grow(min(len(raw), maxBytes))
	for _, r := range raw {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return truncateUTF8Bytes(strings.TrimSpace(b.String()), maxBytes)
}

func sanitizeAuditUsername(raw string) string {
	return sanitizeAuditText(raw, 128)
}

func sanitizeAuditTokenName(raw string) string {
	return sanitizeAuditText(raw, 128)
}

func sanitizeAuditClientIP(raw string) string {
	return canonicalIPString(raw)
}

func sanitizeAuditUserAgent(raw string) string {
	return sanitizeAuditText(raw, 256)
}
