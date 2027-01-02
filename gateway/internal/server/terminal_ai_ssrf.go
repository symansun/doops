package server

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	envModelAllowedCIDRs = "DOOPS_MODEL_ALLOWED_CIDRS"
	envModelAllowedHosts = "DOOPS_MODEL_ALLOWED_HOSTS"
)

var errTerminalAIBlockedDestination = errors.New("terminal_ai_blocked_destination")

var (
	// terminalAIResolveHost and terminalAIDialRaw may be overridden by unit tests
	// to verify SSRF checks and DNS-rebinding pinning without external network I/O.
	terminalAIResolveHost = resolveTerminalAIHost
	terminalAIDialRaw     = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	}
)

var cloudMetadataIPs = []net.IP{
	net.ParseIP("169.254.169.254").To4(), // AWS/GCP/Azure/OpenStack IMDS
	net.ParseIP("169.254.170.2").To4(),   // AWS ECS task metadata
	net.ParseIP("100.100.100.200").To4(), // Alibaba Cloud metadata
	net.ParseIP("fd00:ec2::254"),         // AWS IPv6 IMDS
}

var defaultTerminalAITransport = &http.Transport{
	Proxy:                 nil, // Never let HTTP(S)_PROXY bypass DialContext SSRF checks.
	MaxIdleConns:          32,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       30 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: terminalAIRequestTimeout,
	TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	DialContext:           terminalAIDialContext,
}

func terminalAITransport() http.RoundTripper {
	if terminalAIHTTPTransport != nil {
		return terminalAIHTTPTransport
	}
	return defaultTerminalAITransport
}

func resolveTerminalAIHost(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if addr.IP != nil {
			ips = append(ips, addr.IP)
		}
	}
	return ips, nil
}

func normalizeSSRFIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

func isCloudMetadataIP(ip net.IP) bool {
	ip = normalizeSSRFIP(ip)
	if ip == nil {
		return false
	}
	for _, meta := range cloudMetadataIPs {
		if meta != nil && ip.Equal(meta) {
			return true
		}
	}
	return false
}

func isLinkLocalOrUnspecifiedIP(ip net.IP) bool {
	ip = normalizeSSRFIP(ip)
	if ip == nil {
		return true
	}
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	// 0.0.0.0/8 ("this network") is not covered by net.IP.IsUnspecified() beyond 0.0.0.0.
	if v4 := ip.To4(); v4 != nil && v4[0] == 0 {
		return true
	}
	return false
}

func isTerminalAIAllowedCIDR(ip net.IP, exactHostOnly bool) bool {
	ip = normalizeSSRFIP(ip)
	if ip == nil {
		return false
	}
	raw := strings.TrimSpace(os.Getenv(envModelAllowedCIDRs))
	if raw == "" {
		return false
	}
	for _, part := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err != nil {
				continue
			}
			if v4 := network.IP.To4(); v4 != nil {
				network.IP = v4
				if len(network.Mask) == net.IPv6len {
					network.Mask = network.Mask[12:]
				}
			}
			if exactHostOnly {
				ones, bits := network.Mask.Size()
				if ones != bits || bits == 0 {
					continue
				}
			}
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if allowedIP := normalizeSSRFIP(net.ParseIP(entry)); allowedIP != nil && allowedIP.Equal(ip) {
			return true
		}
	}
	return false
}

func isTerminalAIAllowedHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	raw := strings.TrimSpace(os.Getenv(envModelAllowedHosts))
	if raw == "" {
		return false
	}
	for _, part := range strings.Split(raw, ",") {
		pattern := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(part)), ".")
		if pattern == "" || pattern == "*" || pattern == "*." {
			continue
		}
		if strings.HasPrefix(pattern, "*.") {
			suffix := pattern[1:] // ".example.local"
			if len(suffix) <= 1 || strings.Contains(suffix[1:], "*") {
				continue
			}
			if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				return true
			}
			continue
		}
		if strings.Contains(pattern, "*") {
			continue
		}
		if host == pattern {
			return true
		}
	}
	return false
}

func isTerminalAIDestinationAllowed(host string, ip net.IP) bool {
	ip = normalizeSSRFIP(ip)
	if ip == nil {
		return false
	}
	// Cloud metadata endpoints (169.254.169.254, 100.100.100.200, etc.) can never
	// be accidentally exposed by host wildcards or broad CIDRs; only an explicit
	// single-host CIDR (/32 or /128) or exact IP entry in DOOPS_MODEL_ALLOWED_CIDRS
	// permits them.
	if isCloudMetadataIP(ip) {
		return isTerminalAIAllowedCIDR(ip, true)
	}
	// Public routable IPs are permitted by default.
	if !webhookIPBlocked(ip) {
		return true
	}
	if terminalAIAllowLoopbackForTest && ip.IsLoopback() {
		return true
	}
	if isTerminalAIAllowedCIDR(ip, false) {
		return true
	}
	// Allowlisted enterprise self-hosted LLM domains may resolve to private/ULA/loopback
	// addresses, but never link-local, unspecified, or multicast addresses.
	if isTerminalAIAllowedHost(host) && !isLinkLocalOrUnspecifiedIP(ip) {
		return true
	}
	return false
}

// terminalAIDialContext resolves the target host once, verifies every resolved
// IP against SSRF rules (with optional enterprise allowlists), and dials only
// the verified concrete IP addresses to prevent DNS rebinding.
func terminalAIDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := terminalAIResolveHost(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errTerminalAIBlockedDestination
	}
	normalized := make([]net.IP, 0, len(ips))
	for _, rawIP := range ips {
		ip := normalizeSSRFIP(rawIP)
		if !isTerminalAIDestinationAllowed(host, ip) {
			return nil, errTerminalAIBlockedDestination
		}
		normalized = append(normalized, ip)
	}
	var lastErr error
	for _, ip := range normalized {
		conn, dialErr := terminalAIDialRaw(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = errTerminalAIBlockedDestination
	}
	return nil, lastErr
}
