package config

import (
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type RoutingMode string

const (
	RoutingModePath              RoutingMode = "path"
	RoutingModeSubdomain         RoutingMode = "subdomain"
	RoutingModeBoth              RoutingMode = "both"
	RoutingModeSameOriginSandbox RoutingMode = "same-origin-sandbox"
)

type Config struct {
	ListenAddr          string        // Public preview + agent WS listen address (default ":8095")
	ControlListenAddr   string        // Optional separate internal-only Control API addr; empty mounts on ListenAddr
	PublicOrigin        string        // e.g. "https://preview-tiantian.zjcm.edu.cn"
	PublicHost          string        // parsed host from PublicOrigin
	PublicHTTPS         bool          // true when PublicOrigin uses https://
	RoutingMode         RoutingMode   // "path" | "subdomain" | "both" (default "path")
	InjectBaseTag       bool          // inject <base href="/p/{id}/{port}/"> in path mode HTML responses
	ControlSecret       string        // shared secret for Control API (Bearer or X-Tunnel-Secret)
	TokenSecret         string        // HS256 signing key for agent/bootstrap/session JWTs
	TokenIssuer         string        // JWT issuer (default "agentcloud-tunnel")
	DefaultAgentTTL     time.Duration // default agent token TTL (default 12h)
	DefaultGrantTTL     time.Duration // default bootstrap token TTL (default 5m)
	DefaultSessionTTL   time.Duration // default preview cookie TTL (default 30m)
	ReconnectGrace      time.Duration // wait duration for reconnecting tunnel (default 3s)
	MaxStreamsPerTunnel int           // concurrency limit per tunnel (default 64)
	AgentConnectBaseURL string        // base URL returned by /agent-token (e.g. "ws://tunnel-gateway:8095")

	// Optional Mode A (L4 TLS-Passthrough for DoOps Edge)
	L4ListenAddr    string        // e.g. "127.0.0.1:42443" (empty disables L4 listener)
	L4ProxyProtocol bool          // require PROXY protocol v1/v2 header on L4 listener
	L4HelloTimeout  time.Duration // ClientHello + PROXY header read deadline
	L4MaxConns      int           // global concurrent L4 connections
	L4MaxConnsPerIP int           // per-client-IP concurrent L4 connections
}

func LoadFromEnv() (Config, error) {
	get := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v
			}
		}
		return ""
	}

	cfg := Config{
		ListenAddr:          defaultStr(get("TUNNEL_LISTEN_ADDR", "SERVER_ADDR"), ":8095"),
		ControlListenAddr:   get("TUNNEL_CONTROL_LISTEN_ADDR"),
		PublicOrigin:        strings.TrimRight(get("TUNNEL_PUBLIC_ORIGIN", "PREVIEW_PUBLIC_ORIGIN"), "/"),
		RoutingMode:         RoutingMode(strings.ToLower(defaultStr(get("TUNNEL_ROUTING_MODE"), string(RoutingModePath)))),
		InjectBaseTag:       parseBoolDefault(get("TUNNEL_INJECT_BASE_TAG"), true),
		ControlSecret:       get("TUNNEL_CONTROL_SECRET", "INTERNAL_API_SECRET"),
		TokenSecret:         get("TUNNEL_TOKEN_SECRET", "JWT_SECRET"),
		TokenIssuer:         defaultStr(get("TUNNEL_TOKEN_ISSUER"), "agentcloud-tunnel"),
		DefaultAgentTTL:     parseDurationDefault(get("TUNNEL_AGENT_TTL"), 12*time.Hour),
		DefaultGrantTTL:     parseDurationDefault(get("TUNNEL_GRANT_TTL"), 5*time.Minute),
		DefaultSessionTTL:   parseDurationDefault(get("TUNNEL_SESSION_TTL"), 30*time.Minute),
		ReconnectGrace:      parseDurationDefault(get("TUNNEL_RECONNECT_GRACE"), 3*time.Second),
		MaxStreamsPerTunnel: parseIntDefault(get("TUNNEL_MAX_STREAMS_PER_TUNNEL"), 64),
		AgentConnectBaseURL: strings.TrimRight(get("TUNNEL_AGENT_CONNECT_URL"), "/"),
		L4ListenAddr:        get("TUNNEL_L4_LISTEN_ADDR"),
		L4ProxyProtocol:     parseBoolDefault(get("TUNNEL_L4_PROXY_PROTOCOL"), false),
		L4HelloTimeout:      parseDurationDefault(get("TUNNEL_L4_HELLO_TIMEOUT"), 5*time.Second),
		L4MaxConns:          parseIntDefault(get("TUNNEL_L4_MAX_CONNS"), 4096),
		L4MaxConnsPerIP:     parseIntDefault(get("TUNNEL_L4_MAX_CONNS_PER_IP"), 64),
	}
	if cfg.ControlSecret == "" {
		return cfg, errors.New("TUNNEL_CONTROL_SECRET is required")
	}
	if cfg.TokenSecret == "" {
		return cfg, errors.New("TUNNEL_TOKEN_SECRET is required")
	}
	if err := cfg.Normalize(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c *Config) Normalize() error {
	if c.ListenAddr == "" {
		c.ListenAddr = ":8095"
	}
	if c.TokenIssuer == "" {
		c.TokenIssuer = "agentcloud-tunnel"
	}
	if c.DefaultAgentTTL <= 0 {
		c.DefaultAgentTTL = 12 * time.Hour
	}
	if c.DefaultGrantTTL <= 0 {
		c.DefaultGrantTTL = 5 * time.Minute
	}
	if c.DefaultSessionTTL <= 0 {
		c.DefaultSessionTTL = 30 * time.Minute
	}
	if c.ReconnectGrace <= 0 {
		c.ReconnectGrace = 3 * time.Second
	}
	if c.MaxStreamsPerTunnel <= 0 {
		c.MaxStreamsPerTunnel = 64
	}
	if c.L4HelloTimeout <= 0 {
		c.L4HelloTimeout = 5 * time.Second
	}
	if c.L4MaxConns <= 0 {
		c.L4MaxConns = 4096
	}
	if c.L4MaxConnsPerIP <= 0 {
		c.L4MaxConnsPerIP = 64
	}
	switch c.RoutingMode {
	case "":
		c.RoutingMode = RoutingModePath
	case RoutingModePath, RoutingModeSubdomain, RoutingModeBoth, RoutingModeSameOriginSandbox:
	default:
		return errors.New("TUNNEL_ROUTING_MODE must be path, subdomain, both, or same-origin-sandbox")
	}
	if c.PublicOrigin != "" {
		u, err := url.Parse(c.PublicOrigin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("TUNNEL_PUBLIC_ORIGIN must be a valid http(s) origin")
		}
		c.PublicOrigin = u.Scheme + "://" + u.Host
		c.PublicHost = strings.ToLower(u.Host)
		c.PublicHTTPS = u.Scheme == "https"
	}
	return nil
}

func defaultStr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func parseIntDefault(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func parseDurationDefault(raw string, fallback time.Duration) time.Duration {
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func parseBoolDefault(raw string, fallback bool) bool {
	if raw == "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
