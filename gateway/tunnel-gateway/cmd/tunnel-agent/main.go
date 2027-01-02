package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/user/doops/tunnel-gateway/pkg/guard"
	"github.com/user/doops/tunnel-gateway/pkg/tunnelclient"
)

func main() {
	var (
		gatewayURL       = flag.String("gateway", strings.TrimSpace(os.Getenv("TUNNEL_GATEWAY_URL")), "tunnel-gateway base URL (http(s):// or ws(s)://)")
		tokenStdin       = flag.Bool("token-stdin", false, "read the agent JWT from stdin instead of the environment")
		tokenEnv         = flag.String("token-env", "TUNNEL_AGENT_TOKEN", "environment variable holding the agent JWT (keeps secrets out of argv)")
		mode             = flag.String("mode", strings.TrimSpace(os.Getenv("TUNNEL_AGENT_MODE")), "policy mode: loopback (default) or allowlist/edge")
		conns            = flag.Int("conns", 1, "number of parallel outbound tunnel WebSocket connections (1..8)")
		backendAllow     = flag.String("backend-allow", strings.TrimSpace(os.Getenv("TUNNEL_BACKEND_ALLOW")), "optional explicit CIDR/host:port allowlist (DoOps Edge mode); empty uses loopback-only mode")
		reservePorts     = flag.String("reserve-ports", strings.TrimSpace(os.Getenv("TUNNEL_RESERVE_PORTS")), "comma-separated internal loopback ports to block (e.g. 8900,19000,45678)")
		reservePortsFile = flag.String("reserve-ports-file", strings.TrimSpace(os.Getenv("TUNNEL_RESERVE_PORTS_FILE")), "optional file path dynamically listing extra reserved loopback ports")
		staticPorts      = flag.String("ports", strings.TrimSpace(os.Getenv("TUNNEL_STATIC_PORTS")), "optional comma-separated ports to always advertise alongside auto-detected ports")
		scanInterval     = flag.Duration("scan-interval", 3*time.Second, "loopback listening port scan interval")
	)
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var token string
	if *tokenStdin {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			logger.Error("read tunnel-agent token from stdin", "error", err)
			os.Exit(2)
		}
		token = strings.TrimSpace(string(data))
	} else {
		token = strings.TrimSpace(os.Getenv(*tokenEnv))
	}
	if *gatewayURL == "" || token == "" {
		logger.Error("tunnel-agent requires -gateway (or TUNNEL_GATEWAY_URL) and a non-empty token")
		os.Exit(2)
	}

	reserved := parseIntList(*reservePorts)
	// Always reserve default internal worker ports when running in loopback mode.
	var policy *guard.Policy
	var err error
	effectiveMode := strings.ToLower(strings.TrimSpace(*mode))
	if strings.TrimSpace(*backendAllow) != "" || effectiveMode == "allowlist" || effectiveMode == "edge" {
		if strings.TrimSpace(*backendAllow) == "" {
			logger.Error("tunnel-agent allowlist/edge mode requires -backend-allow (or TUNNEL_BACKEND_ALLOW)")
			os.Exit(2)
		}
		policy, err = guard.ParseAllowlistPolicy(*backendAllow, reserved...)
		if err != nil {
			logger.Error("invalid backend allowlist", "error", err)
			os.Exit(2)
		}
	} else {
		defaults := append([]int{8900, 19000}, reserved...)
		policy = guard.NewLoopbackPolicy(defaults...)
	}
	if strings.TrimSpace(*reservePortsFile) != "" {
		policy.SetReservePortsFile(*reservePortsFile)
	}

	client, err := tunnelclient.New(tunnelclient.Options{
		GatewayURL:       *gatewayURL,
		Token:            token,
		Conns:            *conns,
		Policy:           policy,
		PortScanInterval: *scanInterval,
		StaticPorts:      parseIntList(*staticPorts),
		Logger:           logger,
	})
	if err != nil {
		logger.Error("init tunnel-agent failed", "error", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("tunnel-agent starting", "gateway", *gatewayURL, "conns", *conns, "reserved_ports", reserved)
	_ = client.Run(ctx)
}

func parseIntList(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if n, err := strconv.Atoi(part); err == nil && n > 0 && n <= 65535 {
			out = append(out, n)
		}
	}
	return out
}
