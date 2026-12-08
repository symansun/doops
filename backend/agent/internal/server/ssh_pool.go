package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	defaultSSHPoolIdleTTL       = 90 * time.Second
	defaultSSHPoolMaxTotal      = 16
	defaultSSHPoolMaxPerSession = 4
	defaultSSHPoolReapInterval  = 15 * time.Second
	maxSSHPoolEvictHistory      = 256
)

// sshPoolEnabled reports whether DOOPS_SSH_POOL is explicitly opted in.
// Default is off so existing dial-per-call semantics are completely preserved.
func sshPoolEnabled(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(getenv("DOOPS_SSH_POOL"))) {
	case "on", "1", "true", "yes":
		return true
	default:
		return false
	}
}

type sshPoolKeyInput struct {
	SessionID       string
	Cluster         string
	Instance        string
	Host            string
	Port            int
	Username        string
	CredentialID    string
	VersionID       string
	JumpChainDigest string
	HostKeyPolicy   string
}

// computeSSHPoolKey computes the strict SHA-256 key scoped to
// (sessionID | cluster | instance | host | port | username | credentialID | versionID | jumpChainDigest | hostKeyPolicy).
func computeSSHPoolKey(in sshPoolKeyInput) string {
	port := in.Port
	if port <= 0 {
		port = 22
	}
	parts := []string{
		strings.TrimSpace(in.SessionID),
		strings.TrimSpace(in.Cluster),
		strings.TrimSpace(in.Instance),
		strings.ToLower(strings.TrimSpace(in.Host)),
		strconv.Itoa(port),
		strings.TrimSpace(in.Username),
		strings.TrimSpace(in.CredentialID),
		strings.TrimSpace(in.VersionID),
		strings.TrimSpace(in.JumpChainDigest),
		strings.TrimSpace(in.HostKeyPolicy),
	}
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sshHostKeyPolicyString(spec sshDialSpec) string {
	strict := strings.ToLower(strings.TrimSpace(spec.StrictHostKey))
	mode := strings.ToLower(strings.TrimSpace(spec.HostKeyMode))
	if mode == "" {
		mode = "warn"
	}
	return fmt.Sprintf("strict=%s|mode=%s|known_hosts=%s", strict, mode, sshKnownHostsPath(spec.KnownHostsFile))
}

func sshJumpChainDigest(spec sshDialSpec) string {
	if len(spec.JumpHops) == 0 && strings.TrimSpace(spec.ProxyJump) == "" {
		return ""
	}
	h := sha256.New()
	writePart := func(s string) {
		fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	if len(spec.JumpHops) > 0 {
		writePart("hops")
		for _, hop := range spec.JumpHops {
			port := hop.Port
			if port <= 0 {
				port = 22
			}
			writePart(strings.ToLower(strings.TrimSpace(hop.Host)))
			writePart(strconv.Itoa(port))
			writePart(strings.TrimSpace(hop.Username))
			writePart(strings.ToLower(strings.TrimSpace(hop.StrictHostKey)))
			writePart(strings.ToLower(strings.TrimSpace(hop.HostKeyMode)))
			writePart(sshKnownHostsPath(hop.KnownHostsFile))
			writePart(strings.TrimSpace(hop.CredentialID))
			writePart(strings.TrimSpace(hop.VersionID))
		}
	} else {
		writePart("proxyjump")
		writePart(strings.TrimSpace(spec.ProxyJump))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func buildSSHPoolKeyInput(spec sshDialSpec) sshPoolKeyInput {
	port := spec.Port
	if port <= 0 {
		port = 22
	}
	username := strings.TrimSpace(spec.Username)
	if username == "" {
		if cur, err := user.Current(); err == nil && cur.Username != "" {
			username = cur.Username
		} else {
			username = "root"
		}
	}
	cluster := strings.TrimSpace(spec.Cluster)
	if cluster == "" {
		cluster = strings.TrimSpace(os.Getenv("DOOPS_CLUSTER"))
	}
	instance := strings.TrimSpace(spec.Instance)
	if instance == "" {
		instance = strings.TrimSpace(os.Getenv("DOOPS_INSTANCE"))
	}
	return sshPoolKeyInput{
		SessionID:       strings.TrimSpace(spec.SessionID),
		Cluster:         cluster,
		Instance:        instance,
		Host:            strings.ToLower(strings.TrimSpace(spec.Host)),
		Port:            port,
		Username:        username,
		CredentialID:    strings.TrimSpace(spec.CredentialID),
		VersionID:       strings.TrimSpace(spec.VersionID),
		JumpChainDigest: sshJumpChainDigest(spec),
		HostKeyPolicy:   sshHostKeyPolicyString(spec),
	}
}

// sshPoolEntry holds only non-secret connection routing metadata and the live
// *sshConnection. Plaintext passwords, private keys, passphrases, and raw
// auth handles are NEVER stored in the pool.
type sshPoolEntry struct {
	key          string
	sessionID    string
	credentialID string
	versionID    string
	host         string
	port         int
	conn         *sshConnection
	createdAt    time.Time
	lastUsed     time.Time
}

type sshPoolEvictFilter struct {
	SessionID    string
	CredentialID string
	Host         string
	All          bool
}

func (f sshPoolEvictFilter) empty() bool {
	return !f.All &&
		strings.TrimSpace(f.SessionID) == "" &&
		strings.TrimSpace(f.CredentialID) == "" &&
		strings.TrimSpace(f.Host) == ""
}

func (f sshPoolEvictFilter) matches(sessionID, credentialID, host string) bool {
	if f.All {
		return true
	}
	if f.empty() {
		return false
	}
	if sid := strings.TrimSpace(f.SessionID); sid != "" && sid != strings.TrimSpace(sessionID) {
		return false
	}
	if cid := strings.TrimSpace(f.CredentialID); cid != "" && cid != strings.TrimSpace(credentialID) {
		return false
	}
	if h := strings.TrimSpace(f.Host); h != "" && !strings.EqualFold(h, strings.TrimSpace(host)) {
		return false
	}
	return true
}

type sshPoolEvictEvent struct {
	gen    uint64
	filter sshPoolEvictFilter
}

type sshPoolConfig struct {
	IdleTTL       time.Duration
	MaxTotal      int
	MaxPerSession int
	ReapInterval  time.Duration
	Enabled       func() bool
	Dial          func(ctx context.Context, spec sshDialSpec) (*sshConnection, error)
	Now           func() time.Time
}

type sshConnPool struct {
	idleTTL       time.Duration
	maxTotal      int
	maxPerSession int
	reapInterval  time.Duration
	enabledFn     func() bool
	dialFn        func(ctx context.Context, spec sshDialSpec) (*sshConnection, error)
	nowFn         func() time.Time

	mu            sync.Mutex
	entries       []*sshPoolEntry
	closed        bool
	reaperRunning bool
	stopCh        chan struct{}
	reaperDone    chan struct{}

	evictGen     uint64
	evictHistory []sshPoolEvictEvent

	dialCount       atomic.Int64
	reuseCount      atomic.Int64
	brokenEvictions atomic.Int64
}

var defaultSSHPool = newSSHConnPool(sshPoolConfig{})

func newSSHConnPool(cfg sshPoolConfig) *sshConnPool {
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = defaultSSHPoolIdleTTL
	}
	if cfg.MaxTotal <= 0 {
		cfg.MaxTotal = defaultSSHPoolMaxTotal
	}
	if cfg.MaxPerSession <= 0 {
		cfg.MaxPerSession = defaultSSHPoolMaxPerSession
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = defaultSSHPoolReapInterval
	}
	if cfg.Enabled == nil {
		cfg.Enabled = func() bool { return sshPoolEnabled(os.Getenv) }
	}
	if cfg.Dial == nil {
		cfg.Dial = dialSSH
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &sshConnPool{
		idleTTL:       cfg.IdleTTL,
		maxTotal:      cfg.MaxTotal,
		maxPerSession: cfg.MaxPerSession,
		reapInterval:  cfg.ReapInterval,
		enabledFn:     cfg.Enabled,
		dialFn:        cfg.Dial,
		nowFn:         cfg.Now,
		stopCh:        make(chan struct{}),
	}
}

func resolveSSHPool(spec sshDialSpec) *sshConnPool {
	if spec.Pool != nil {
		return spec.Pool
	}
	return defaultSSHPool
}

func (p *sshConnPool) isEnabled() bool {
	if p == nil || p.enabledFn == nil {
		return false
	}
	return p.enabledFn()
}

func (p *sshConnPool) dial(ctx context.Context, spec sshDialSpec) (*sshConnection, error) {
	p.dialCount.Add(1)
	return p.dialFn(ctx, spec)
}

func (p *sshConnPool) currentGen() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.evictGen
}

func (p *sshConnPool) acquire(ctx context.Context, spec sshDialSpec) (*sshConnection, bool, uint64, error) {
	if !p.isEnabled() || strings.TrimSpace(spec.SessionID) == "" {
		conn, err := p.dial(ctx, spec)
		return conn, false, 0, err
	}
	keyInput := buildSSHPoolKeyInput(spec)
	key := computeSSHPoolKey(keyInput)
	now := p.nowFn()

	var expired []*sshConnection
	var hit *sshPoolEntry

	p.mu.Lock()
	gen := p.evictGen
	if !p.closed {
		// Search from newest to oldest so the freshest idle connection is reused.
		kept := p.entries[:0]
		for i := len(p.entries) - 1; i >= 0; i-- {
			e := p.entries[i]
			if now.Sub(e.lastUsed) >= p.idleTTL {
				expired = append(expired, e.conn)
				p.entries[i] = nil
				continue
			}
			if hit == nil && e.key == key {
				hit = e
				p.entries[i] = nil
				continue
			}
		}
		for _, e := range p.entries {
			if e != nil {
				kept = append(kept, e)
			}
		}
		p.entries = kept
	}
	p.mu.Unlock()

	for _, c := range expired {
		_ = c.Close()
	}

	if hit != nil {
		p.reuseCount.Add(1)
		return hit.conn, true, gen, nil
	}

	conn, err := p.dial(ctx, spec)
	if err != nil {
		return nil, false, gen, err
	}
	return conn, false, gen, nil
}

// OpenSession checks out an idle pooled SSH connection (when DOOPS_SSH_POOL=on)
// and opens a fresh ssh.Session. If a pooled connection fails NewSession, it is
// immediately evicted and replaced with a fresh dial.
func (p *sshConnPool) OpenSession(ctx context.Context, spec sshDialSpec) (*sshConnection, *ssh.Session, bool, func(healthy bool), error) {
	conn, fromPool, acquiredGen, err := p.acquire(ctx, spec)
	if err != nil {
		return nil, nil, false, nil, err
	}
	sess, sessErr := conn.client.NewSession()
	if sessErr != nil && fromPool {
		// Broken pooled connection: evict immediately and fall back to fresh dial.
		_ = conn.Close()
		p.brokenEvictions.Add(1)
		acquiredGen = p.currentGen()
		conn, err = p.dial(ctx, spec)
		if err != nil {
			return nil, nil, false, nil, err
		}
		fromPool = false
		sess, sessErr = conn.client.NewSession()
	}
	if sessErr != nil {
		_ = conn.Close()
		return nil, nil, false, nil, fmt.Errorf("ssh new session: %w", sessErr)
	}

	var releaseOnce sync.Once
	release := func(healthy bool) {
		releaseOnce.Do(func() {
			if !healthy {
				_ = conn.Close()
				return
			}
			p.release(spec, conn, acquiredGen)
		})
	}
	return conn, sess, fromPool, release, nil
}

// AcquireConn checks out a pooled or freshly dialed connection for multi-session
// non-interactive callers (such as doops_ssh_inspect). Callers must invoke
// release(healthy) when finished.
func (p *sshConnPool) AcquireConn(ctx context.Context, spec sshDialSpec) (*sshConnection, bool, func(healthy bool), error) {
	conn, fromPool, acquiredGen, err := p.acquire(ctx, spec)
	if err != nil {
		return nil, false, nil, err
	}
	var releaseOnce sync.Once
	release := func(healthy bool) {
		releaseOnce.Do(func() {
			if !healthy {
				_ = conn.Close()
				return
			}
			p.release(spec, conn, acquiredGen)
		})
	}
	return conn, fromPool, release, nil
}

// RedialConn closes a broken pooled connection and dials a fresh one.
func (p *sshConnPool) RedialConn(ctx context.Context, spec sshDialSpec, broken *sshConnection) (*sshConnection, func(healthy bool), error) {
	if broken != nil {
		_ = broken.Close()
	}
	p.brokenEvictions.Add(1)
	acquiredGen := p.currentGen()
	conn, err := p.dial(ctx, spec)
	if err != nil {
		return nil, nil, err
	}
	var releaseOnce sync.Once
	release := func(healthy bool) {
		releaseOnce.Do(func() {
			if !healthy {
				_ = conn.Close()
				return
			}
			p.release(spec, conn, acquiredGen)
		})
	}
	return conn, release, nil
}

func (p *sshConnPool) wasEvictedSinceLocked(keyInput sshPoolKeyInput, acquiredGen uint64) bool {
	if acquiredGen == p.evictGen {
		return false
	}
	if len(p.evictHistory) == 0 {
		return true
	}
	if acquiredGen < p.evictHistory[0].gen-1 {
		// Eviction history wrapped past acquiredGen; fail closed and close conn.
		return true
	}
	for _, ev := range p.evictHistory {
		if ev.gen > acquiredGen && ev.filter.matches(keyInput.SessionID, keyInput.CredentialID, keyInput.Host) {
			return true
		}
	}
	return false
}

func (p *sshConnPool) release(spec sshDialSpec, conn *sshConnection, acquiredGen uint64) {
	if conn == nil {
		return
	}
	if !p.isEnabled() || strings.TrimSpace(spec.SessionID) == "" {
		_ = conn.Close()
		return
	}
	keyInput := buildSSHPoolKeyInput(spec)
	key := computeSSHPoolKey(keyInput)
	now := p.nowFn()

	var toClose []*sshConnection

	p.mu.Lock()
	if p.closed || p.wasEvictedSinceLocked(keyInput, acquiredGen) {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}

	// Reap expired entries first.
	toClose = append(toClose, p.reapExpiredLocked(now)...)

	// Enforce per-session cap by evicting the oldest idle entry for this session.
	sessionCount := 0
	oldestSessionIdx := -1
	for i, e := range p.entries {
		if e.sessionID == keyInput.SessionID {
			sessionCount++
			if oldestSessionIdx < 0 || e.lastUsed.Before(p.entries[oldestSessionIdx].lastUsed) {
				oldestSessionIdx = i
			}
		}
	}
	if sessionCount >= p.maxPerSession && oldestSessionIdx >= 0 {
		toClose = append(toClose, p.entries[oldestSessionIdx].conn)
		p.entries = append(p.entries[:oldestSessionIdx], p.entries[oldestSessionIdx+1:]...)
	}

	// Enforce total pool cap by evicting the globally oldest idle entry.
	for len(p.entries) >= p.maxTotal {
		oldestIdx := 0
		for i := 1; i < len(p.entries); i++ {
			if p.entries[i].lastUsed.Before(p.entries[oldestIdx].lastUsed) {
				oldestIdx = i
			}
		}
		toClose = append(toClose, p.entries[oldestIdx].conn)
		p.entries = append(p.entries[:oldestIdx], p.entries[oldestIdx+1:]...)
	}

	p.entries = append(p.entries, &sshPoolEntry{
		key:          key,
		sessionID:    keyInput.SessionID,
		credentialID: keyInput.CredentialID,
		versionID:    keyInput.VersionID,
		host:         keyInput.Host,
		port:         keyInput.Port,
		conn:         conn,
		createdAt:    now,
		lastUsed:     now,
	})
	p.ensureReaperLocked()
	p.mu.Unlock()

	for _, c := range toClose {
		_ = c.Close()
	}
}

func (p *sshConnPool) reapExpiredLocked(now time.Time) []*sshConnection {
	var expired []*sshConnection
	kept := p.entries[:0]
	for _, e := range p.entries {
		if now.Sub(e.lastUsed) >= p.idleTTL {
			expired = append(expired, e.conn)
			continue
		}
		kept = append(kept, e)
	}
	p.entries = kept
	return expired
}

func (p *sshConnPool) ensureReaperLocked() {
	if p.reaperRunning || p.closed || p.reapInterval <= 0 {
		return
	}
	p.reaperRunning = true
	done := make(chan struct{})
	p.reaperDone = done
	stopCh := p.stopCh
	interval := p.reapInterval

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				var expired []*sshConnection
				shouldExit := false
				p.mu.Lock()
				expired = p.reapExpiredLocked(p.nowFn())
				if len(p.entries) == 0 || p.closed {
					p.reaperRunning = false
					shouldExit = true
				}
				p.mu.Unlock()
				for _, c := range expired {
					_ = c.Close()
				}
				if shouldExit {
					return
				}
			}
		}
	}()
}

// Evict immediately closes and removes all idle pooled SSH connections
// matching filter and records an eviction watermark so any matching in-flight
// checkout is closed upon completion instead of returning to the pool.
func (p *sshConnPool) Evict(filter sshPoolEvictFilter) int {
	if p == nil || filter.empty() {
		return 0
	}
	var evicted []*sshConnection

	p.mu.Lock()
	p.evictGen++
	p.evictHistory = append(p.evictHistory, sshPoolEvictEvent{
		gen:    p.evictGen,
		filter: filter,
	})
	if len(p.evictHistory) > maxSSHPoolEvictHistory {
		p.evictHistory = append([]sshPoolEvictEvent(nil), p.evictHistory[len(p.evictHistory)-maxSSHPoolEvictHistory:]...)
	}
	kept := p.entries[:0]
	for _, e := range p.entries {
		if filter.matches(e.sessionID, e.credentialID, e.host) {
			evicted = append(evicted, e.conn)
			continue
		}
		kept = append(kept, e)
	}
	p.entries = kept
	p.mu.Unlock()

	for _, c := range evicted {
		_ = c.Close()
	}
	return len(evicted)
}

func (p *sshConnPool) Size() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

func (p *sshConnPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.stopCh)
	conns := make([]*sshConnection, 0, len(p.entries))
	for _, e := range p.entries {
		conns = append(conns, e.conn)
	}
	p.entries = nil
	reaperDone := p.reaperDone
	p.mu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
	if reaperDone != nil {
		<-reaperDone
	}
}

type sshPoolTarget struct {
	Cluster  string
	Instance string
}

// evictSSHPoolForCredentialBestEffort notifies online NativeSSH agents that
// hold grants or materializations for credentialID to immediately evict
// matching idle pooled SSH connections. It is strictly best-effort and never
// fails or delays credential revocation or promotion if an agent is offline or
// does not support doops_ssh_pool_evict.
func (h *GatewayHub) evictSSHPoolForCredentialBestEffort(auth TokenAuth, credentialID string, extraTargets ...sshPoolTarget) {
	if h == nil || h.registry == nil || strings.TrimSpace(credentialID) == "" {
		return
	}
	seen := make(map[string]sshPoolTarget)
	addTarget := func(cluster, instance string) {
		cluster = strings.TrimSpace(cluster)
		instance = strings.TrimSpace(instance)
		if cluster == "" || instance == "" {
			return
		}
		key := cluster + "/" + instance
		if _, ok := seen[key]; !ok {
			seen[key] = sshPoolTarget{Cluster: cluster, Instance: instance}
		}
	}
	for _, t := range extraTargets {
		addTarget(t.Cluster, t.Instance)
	}
	if h.credentialStore != nil {
		if grants, err := h.credentialStore.CredentialGrants(credentialID); err == nil {
			for _, g := range grants {
				addTarget(g.Scope.Cluster, g.Scope.Instance)
			}
		}
	}
	var targets []sshPoolTarget
	for _, t := range seen {
		ag := h.registry.Get(t.Cluster, t.Instance)
		if ag != nil && ag.NativeSSH {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return
	}
	credID := strings.TrimSpace(credentialID)
	baseCtx := withoutReconnectWait(context.Background())
	if strings.TrimSpace(auth.UserID) != "" {
		baseCtx = contextWithInternalAuditAuth(baseCtx, auth)
	}
	ctx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
	defer cancel()
	args := map[string]any{"credential_id": credID}
	for _, t := range targets {
		_, _ = h.RunInternalToolCall(ctx, t.Cluster, t.Instance, "doops_ssh_pool_evict", args)
	}
}
