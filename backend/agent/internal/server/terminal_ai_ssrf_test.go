package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestTerminalAISSRFDialContextDefaultBlockingAndPublicAllow(t *testing.T) {
	t.Setenv(envModelAllowedCIDRs, "")
	t.Setenv(envModelAllowedHosts, "")

	prevAllowLoopback := terminalAIAllowLoopbackForTest
	terminalAIAllowLoopbackForTest = false
	t.Cleanup(func() { terminalAIAllowLoopbackForTest = prevAllowLoopback })

	blockedIPs := []struct {
		name string
		ip   string
	}{
		{"loopback-v4", "127.0.0.1"},
		{"loopback-v4-alt", "127.10.20.30"},
		{"loopback-v6", "::1"},
		{"unspecified-v4", "0.0.0.0"},
		{"this-network-v4", "0.1.2.3"},
		{"unspecified-v6", "::"},
		{"rfc1918-10", "10.0.0.1"},
		{"rfc1918-172", "172.16.5.4"},
		{"rfc1918-192", "192.168.1.10"},
		{"link-local-v4", "169.254.1.2"},
		{"aws-imds", "169.254.169.254"},
		{"aws-ecs-meta", "169.254.170.2"},
		{"cgnat", "100.64.0.1"},
		{"aliyun-meta", "100.100.100.200"},
		{"link-local-v6", "fe80::1"},
		{"ula-v6-fc", "fc00::1"},
		{"ula-v6-fd", "fd12:3456:789a::1"},
		{"aws-imds-v6", "fd00:ec2::254"},
		{"v4-mapped-loopback", "::ffff:127.0.0.1"},
		{"v4-mapped-rfc1918", "::ffff:10.0.0.5"},
		{"v4-mapped-imds", "::ffff:169.254.169.254"},
		{"v4-mapped-aliyun-meta", "::ffff:100.100.100.200"},
	}

	var dialed []string
	prevResolve, prevDial := terminalAIResolveHost, terminalAIDialRaw
	t.Cleanup(func() {
		terminalAIResolveHost = prevResolve
		terminalAIDialRaw = prevDial
	})
	terminalAIDialRaw = func(_ context.Context, _ string, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}

	for _, tc := range blockedIPs {
		t.Run("block/"+tc.name, func(t *testing.T) {
			dialed = nil
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("invalid test IP %q", tc.ip)
			}
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{ip}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", "model.example.test:443")
			if conn != nil {
				_ = conn.Close()
			}
			if !errors.Is(err, errTerminalAIBlockedDestination) {
				t.Fatalf("ip %s: err = %v, want errTerminalAIBlockedDestination", tc.ip, err)
			}
			if len(dialed) != 0 {
				t.Fatalf("ip %s should never dial, dialed=%v", tc.ip, dialed)
			}
		})
	}

	// Mixed public + private DNS answer must be rejected completely.
	t.Run("block/mixed-public-and-private-dns", func(t *testing.T) {
		dialed = nil
		terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.8")}, nil
		}
		conn, err := terminalAIDialContext(context.Background(), "tcp", "dual.example.test:443")
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, errTerminalAIBlockedDestination) || len(dialed) != 0 {
			t.Fatalf("mixed DNS answer must be blocked before dial: err=%v dialed=%v", err, dialed)
		}
	})

	// Public IPv4 and IPv6 are allowed and dialed by concrete resolved IP (anti-DNS-rebinding).
	for _, pub := range []struct {
		ip   string
		want string
	}{
		{"93.184.216.34", "93.184.216.34:443"},
		{"2606:4700:4700::1111", "[2606:4700:4700::1111]:443"},
	} {
		t.Run("allow-public/"+pub.ip, func(t *testing.T) {
			dialed = nil
			resolveCount := 0
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				resolveCount++
				return []net.IP{net.ParseIP(pub.ip)}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", "api.openai.com:443")
			if err != nil {
				t.Fatalf("public ip %s failed: %v", pub.ip, err)
			}
			_ = conn.Close()
			if resolveCount != 1 {
				t.Fatalf("expected single DNS resolve, got %d", resolveCount)
			}
			if len(dialed) != 1 || dialed[0] != pub.want {
				t.Fatalf("dialed = %v, want [%s] (must pin resolved IP)", dialed, pub.want)
			}
		})
	}
}

func TestTerminalAISSRFAllowlistCIDRsAndHosts(t *testing.T) {
	prevAllowLoopback := terminalAIAllowLoopbackForTest
	terminalAIAllowLoopbackForTest = false
	t.Cleanup(func() { terminalAIAllowLoopbackForTest = prevAllowLoopback })

	var dialed []string
	prevResolve, prevDial := terminalAIResolveHost, terminalAIDialRaw
	t.Cleanup(func() {
		terminalAIResolveHost = prevResolve
		terminalAIDialRaw = prevDial
	})
	terminalAIDialRaw = func(_ context.Context, _ string, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}

	// 1. DOOPS_MODEL_ALLOWED_CIDRS allows matching internal subnets, blocks others and cloud metadata.
	t.Run("allowed-cidrs", func(t *testing.T) {
		t.Setenv(envModelAllowedCIDRs, "10.10.0.0/16, 192.168.1.0/24, 169.254.0.0/16, 100.64.0.0/10")
		t.Setenv(envModelAllowedHosts, "")

		allowed := []string{"10.10.5.9", "192.168.1.42", "::ffff:10.10.5.9"}
		for _, raw := range allowed {
			dialed = nil
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{net.ParseIP(raw)}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", "internal-llm.test:443")
			if err != nil {
				t.Fatalf("expected CIDR-allowed IP %s to pass, got %v", raw, err)
			}
			_ = conn.Close()
		}

		// Cloud metadata IPs must STILL be blocked even when broad 169.254.0.0/16 or 100.64.0.0/10 is configured!
		blocked := []string{"10.20.0.1", "127.0.0.1", "169.254.169.254", "169.254.170.2", "100.100.100.200", "::ffff:169.254.169.254"}
		for _, raw := range blocked {
			dialed = nil
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{net.ParseIP(raw)}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", "internal-llm.test:443")
			if conn != nil {
				_ = conn.Close()
			}
			if !errors.Is(err, errTerminalAIBlockedDestination) || len(dialed) != 0 {
				t.Fatalf("expected IP %s to stay blocked, err=%v dialed=%v", raw, err, dialed)
			}
		}
	})

	// 2. Explicit exact /32 CIDR permits metadata IP only when explicitly named.
	t.Run("explicit-exact-cidr-for-metadata", func(t *testing.T) {
		t.Setenv(envModelAllowedCIDRs, "169.254.169.254/32")
		t.Setenv(envModelAllowedHosts, "")
		terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		}
		conn, err := terminalAIDialContext(context.Background(), "tcp", "meta.test:443")
		if err != nil {
			t.Fatalf("exact /32 CIDR should allow explicitly pinned IP, got %v", err)
		}
		_ = conn.Close()
	})

	// 3. DOOPS_MODEL_ALLOWED_HOSTS allows exact and *.suffix domains for private/ULA/loopback,
	//    rejects bare wildcard "*", non-matching hosts, link-local, and cloud metadata IPs.
	t.Run("allowed-hosts", func(t *testing.T) {
		t.Setenv(envModelAllowedCIDRs, "")
		t.Setenv(envModelAllowedHosts, "llm.internal, *.corp.local, *")

		passCases := []struct {
			host string
			ip   string
		}{
			{"llm.internal", "10.0.0.5"},
			{"LLM.INTERNAL.", "172.16.0.10"},
			{"vllm.corp.local", "192.168.10.20"},
			{"deep.sub.corp.local", "fc00::1234"},
			{"ollama.corp.local", "127.0.0.1"},
		}
		for _, tc := range passCases {
			dialed = nil
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{net.ParseIP(tc.ip)}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", tc.host+":443")
			if err != nil {
				t.Fatalf("expected host %s (%s) to pass, got %v", tc.host, tc.ip, err)
			}
			_ = conn.Close()
		}

		blockCases := []struct {
			host string
			ip   string
		}{
			{"other.internal", "10.0.0.5"},         // bare "*" must be ignored
			{"corp.local", "10.0.0.5"},             // "*.corp.local" requires subdomain
			{"evilcorp.local", "10.0.0.5"},         // suffix boundary check
			{"llm.internal", "169.254.169.254"},    // metadata never bypassed by host allowlist
			{"vllm.corp.local", "100.100.100.200"}, // Alibaba metadata never bypassed
			{"vllm.corp.local", "169.254.10.1"},    // link-local never bypassed by host allowlist
			{"vllm.corp.local", "fe80::1"},         // IPv6 link-local blocked
			{"vllm.corp.local", "0.0.0.0"},         // unspecified blocked
		}
		for _, tc := range blockCases {
			dialed = nil
			terminalAIResolveHost = func(_ context.Context, _ string) ([]net.IP, error) {
				return []net.IP{net.ParseIP(tc.ip)}, nil
			}
			conn, err := terminalAIDialContext(context.Background(), "tcp", tc.host+":443")
			if conn != nil {
				_ = conn.Close()
			}
			if !errors.Is(err, errTerminalAIBlockedDestination) || len(dialed) != 0 {
				t.Fatalf("expected host %s (%s) to be blocked, err=%v dialed=%v", tc.host, tc.ip, err, dialed)
			}
		}
	})
}

func TestHandleTerminalAI_BlocksSSRFDestinationEndToEnd(t *testing.T) {
	t.Setenv(envModelAllowedCIDRs, "")
	t.Setenv(envModelAllowedHosts, "")

	prevTransport := terminalAIHTTPTransport
	terminalAIHTTPTransport = nil
	t.Cleanup(func() { terminalAIHTTPTransport = prevTransport })

	prevAllowLoopback := terminalAIAllowLoopbackForTest
	terminalAIAllowLoopbackForTest = false
	t.Cleanup(func() { terminalAIAllowLoopbackForTest = prevAllowLoopback })

	dialed := 0
	prevResolve, prevDial := terminalAIResolveHost, terminalAIDialRaw
	t.Cleanup(func() {
		terminalAIResolveHost = prevResolve
		terminalAIDialRaw = prevDial
	})
	terminalAIResolveHost = func(_ context.Context, host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		return []net.IP{net.ParseIP("169.254.169.254")}, nil
	}
	terminalAIDialRaw = func(_ context.Context, _ string, _ string) (net.Conn, error) {
		dialed++
		return nil, errors.New("should not dial blocked destination")
	}

	store, _, mux, aliceTok, _ := setupTerminalAIFixture(t)
	bindActiveModelProvider(t, store, "ssrf-model", "prod", "node-1",
		`{"model":"openai/gpt-test","provider":{"openai":{"options":{"apiKey":"sk-synth-ssrf","baseURL":"https://evil-rebind.example.test/v1"}}}}`)

	rr := postTerminalAI(mux, aliceTok, map[string]any{
		"cluster":    "prod",
		"instance":   "node-1",
		"session_id": "ssrf-s1",
		"question":   "查看端口",
	})
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "terminal_ai_blocked_destination") {
		t.Fatalf("expected 403 terminal_ai_blocked_destination, got status=%d body=%s", rr.Code, rr.Body.String())
	}
	if dialed != 0 {
		t.Fatalf("blocked SSRF destination was dialed %d times", dialed)
	}
}
