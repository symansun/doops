package guard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrTargetForbidden = errors.New("guard: target address forbidden")
	ErrPortReserved    = errors.New("guard: target port reserved for internal service")
)

type cidrPortRule struct {
	prefix netip.Prefix
	port   uint16
}

// Policy enforces agent-side destination filtering so a compromised gateway can
// never turn an agent into an arbitrary internal network pivot.
//
// Two mutually clean modes:
//   - LoopbackOnly (AgentCloud Worker default): permits only 127.0.0.1 / ::1 / localhost,
//     always rejecting ReservedPorts (Workbench 8900, MCP 19000, localModelProxy port, etc.).
//   - Allowlist (DoOps Edge mode): permits only explicit host:port or CIDR:port entries
//     (e.g. "192.168.150.228:443,192.168.150.0/24:443"), fail-closed when empty.
type Policy struct {
	mu           sync.RWMutex
	loopbackOnly bool
	exact        map[string]struct{}
	cidrs        []cidrPortRule
	reserved     map[uint16]struct{}
	reserveFile  string
	dialTimeout  time.Duration
}

// NewLoopbackPolicy permits only loopback destinations excluding reserved internal ports.
func NewLoopbackPolicy(reservedPorts ...int) *Policy {
	p := &Policy{
		loopbackOnly: true,
		reserved:     make(map[uint16]struct{}),
		dialTimeout:  5 * time.Second,
	}
	for _, port := range reservedPorts {
		if port > 0 && port <= 65535 {
			p.reserved[uint16(port)] = struct{}{}
		}
	}
	return p
}

// ParseAllowlistPolicy parses comma-separated "host:port" or "cidr:port" rules (DoOps Edge compatible).
func ParseAllowlistPolicy(raw string, reservedPorts ...int) (*Policy, error) {
	p := &Policy{
		exact:       make(map[string]struct{}),
		reserved:    make(map[uint16]struct{}),
		dialTimeout: 5 * time.Second,
	}
	for _, port := range reservedPorts {
		if port > 0 && port <= 65535 {
			p.reserved[uint16(port)] = struct{}{}
		}
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host, portStr, err := splitAllowHostPort(entry)
		if err != nil {
			return nil, err
		}
		portNum, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || portNum == 0 {
			return nil, fmt.Errorf("guard: invalid port in %q", entry)
		}
		if prefix, cidrErr := netip.ParsePrefix(host); cidrErr == nil {
			p.cidrs = append(p.cidrs, cidrPortRule{prefix: prefix, port: uint16(portNum)})
			continue
		}
		normalized, err := normalizeHostPort(net.JoinHostPort(host, portStr))
		if err != nil {
			return nil, fmt.Errorf("guard: invalid allowlist entry %q: %w", entry, err)
		}
		p.exact[normalized] = struct{}{}
	}
	if len(p.exact) == 0 && len(p.cidrs) == 0 {
		return nil, errors.New("guard: backend allowlist is empty")
	}
	return p, nil
}

func (p *Policy) ReservePort(port int) {
	if p == nil || port <= 0 || port > 65535 {
		return
	}
	p.mu.Lock()
	if p.reserved == nil {
		p.reserved = make(map[uint16]struct{})
	}
	p.reserved[uint16(port)] = struct{}{}
	p.mu.Unlock()
}

// SetReservePortsFile configures a dynamically reloaded file of internal ports
// (comma/newline-separated) to merge with static reserved ports on every check.
// Daemon-backed agents (e.g. openclaw, hermes, deeptutor) write their ephemeral
// local control ports here before starting so tunnel-agent never exposes them.
func (p *Policy) SetReservePortsFile(path string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.reserveFile = strings.TrimSpace(path)
	p.mu.Unlock()
}

func readReservedPortsFile(path string) map[uint16]struct{} {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return nil
	}
	var out map[uint16]struct{}
	for _, field := range strings.FieldsFunc(string(raw), func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t' || r == ';'
	}) {
		n, parseErr := strconv.Atoi(field)
		if parseErr != nil || n <= 0 || n > 65535 {
			continue
		}
		if out == nil {
			out = make(map[uint16]struct{})
		}
		out[uint16(n)] = struct{}{}
	}
	return out
}

func (p *Policy) IsReserved(port int) bool {
	if p == nil || port <= 0 || port > 65535 {
		return false
	}
	p.mu.RLock()
	_, ok := p.reserved[uint16(port)]
	reserveFile := p.reserveFile
	p.mu.RUnlock()
	if ok {
		return true
	}
	if dyn := readReservedPortsFile(reserveFile); dyn != nil {
		_, blocked := dyn[uint16(port)]
		return blocked
	}
	return false
}

func (p *Policy) ReservedPorts() map[uint16]struct{} {
	out := make(map[uint16]struct{})
	if p == nil {
		return out
	}
	p.mu.RLock()
	for k := range p.reserved {
		out[k] = struct{}{}
	}
	reserveFile := p.reserveFile
	p.mu.RUnlock()
	for k := range readReservedPortsFile(reserveFile) {
		out[k] = struct{}{}
	}
	return out
}

func (p *Policy) Validate(target string) error {
	if p == nil {
		return ErrTargetForbidden
	}
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTargetForbidden, err)
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return fmt.Errorf("%w: invalid port %q", ErrTargetForbidden, portStr)
	}

	p.mu.RLock()
	_, blocked := p.reserved[uint16(portNum)]
	reserveFile := p.reserveFile
	loopbackOnly := p.loopbackOnly
	p.mu.RUnlock()

	if blocked {
		return fmt.Errorf("%w: port %d", ErrPortReserved, portNum)
	}
	if dyn := readReservedPortsFile(reserveFile); dyn != nil {
		if _, dynBlocked := dyn[uint16(portNum)]; dynBlocked {
			return fmt.Errorf("%w: port %d", ErrPortReserved, portNum)
		}
	}
	if loopbackOnly {
		if strings.EqualFold(host, "localhost") {
			return nil
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("%w: host %q is not loopback", ErrTargetForbidden, host)
		}
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	normalized, err := normalizeHostPort(net.JoinHostPort(host, portStr))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTargetForbidden, err)
	}
	if _, ok := p.exact[normalized]; ok {
		return nil
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		for _, rule := range p.cidrs {
			if rule.port == uint16(portNum) && rule.prefix.Contains(addr) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %q not in allowlist", ErrTargetForbidden, target)
}

// Dial validates target and establishes a TCP connection with keepalive enabled.
// In loopback-only mode it re-verifies resolved IPs to block DNS rebinding.
func (p *Policy) Dial(ctx context.Context, target string) (net.Conn, error) {
	if err := p.Validate(target); err != nil {
		return nil, err
	}
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return nil, err
	}
	dialAddr := net.JoinHostPort(host, portStr)
	if p.loopbackOnly {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("resolve loopback host %q: %w", host, err)
		}
		var chosen net.IP
		for _, cand := range ips {
			if cand.IP.IsLoopback() {
				chosen = cand.IP
				break
			}
		}
		if chosen == nil {
			return nil, fmt.Errorf("%w: %q did not resolve to loopback", ErrTargetForbidden, host)
		}
		dialAddr = net.JoinHostPort(chosen.String(), portStr)
	}

	dialer := &net.Dialer{
		Timeout:   p.dialTimeout,
		KeepAlive: 30 * time.Second,
	}
	return dialer.DialContext(ctx, "tcp", dialAddr)
}

func splitAllowHostPort(entry string) (string, string, error) {
	if host, port, err := net.SplitHostPort(entry); err == nil {
		return host, port, nil
	}
	idx := strings.LastIndex(entry, ":")
	if idx <= 0 || idx == len(entry)-1 {
		return "", "", fmt.Errorf("guard: allow entry %q must be host:port or cidr:port", entry)
	}
	return entry[:idx], entry[idx+1:], nil
}

func normalizeHostPort(raw string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		host = addr.Unmap().String()
	} else {
		host = strings.ToLower(strings.TrimSpace(host))
	}
	return net.JoinHostPort(host, port), nil
}
