package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	tunnelGatewayURLEnv   = "DOOPS_TUNNEL_GATEWAY_URL"
	tunnelAgentTokenEnv   = "DOOPS_TUNNEL_AGENT_TOKEN"
	tunnelAgentBinEnv     = "DOOPS_TUNNEL_AGENT_BIN"
	tunnelBackendAllowEnv = "DOOPS_TUNNEL_BACKEND_ALLOW"
	tunnelStaticPortsEnv  = "DOOPS_TUNNEL_STATIC_PORTS"
	tunnelReservePortsEnv = "DOOPS_TUNNEL_RESERVE_PORTS"
)

type tunnelPreviewConfig struct {
	Bin          string
	GatewayURL   string
	Token        string
	BackendAllow string
	StaticPorts  string
	ReservePorts string
}

// consumeTunnelPreviewConfig reads tunnel-gateway agent settings and removes
// DOOPS_TUNNEL_AGENT_TOKEN from the parent process environment so child tools
// (such as doagent or shell exec) never inherit the tunnel JWT.
func consumeTunnelPreviewConfig() (tunnelPreviewConfig, bool) {
	cfg := tunnelPreviewConfig{
		Bin:          strings.TrimSpace(os.Getenv(tunnelAgentBinEnv)),
		GatewayURL:   strings.TrimSpace(os.Getenv(tunnelGatewayURLEnv)),
		Token:        strings.TrimSpace(os.Getenv(tunnelAgentTokenEnv)),
		BackendAllow: strings.TrimSpace(os.Getenv(tunnelBackendAllowEnv)),
		StaticPorts:  strings.TrimSpace(os.Getenv(tunnelStaticPortsEnv)),
		ReservePorts: strings.TrimSpace(os.Getenv(tunnelReservePortsEnv)),
	}
	_ = os.Unsetenv(tunnelAgentTokenEnv)
	if cfg.GatewayURL == "" || cfg.Token == "" {
		return tunnelPreviewConfig{}, false
	}
	if cfg.Bin == "" {
		cfg.Bin = "/usr/local/bin/tunnel-agent"
	}
	return cfg, true
}

func startTunnelPreviewSupervisor(ctx context.Context) {
	cfg, ok := consumeTunnelPreviewConfig()
	if !ok {
		return
	}
	if _, err := exec.LookPath(cfg.Bin); err != nil {
		log.Printf("⚠️ tunnel-agent binary %q not found; L7/L4 tunnel preview disabled (%v)", cfg.Bin, err)
		return
	}
	go func() {
		backoff := 2 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			args := []string{"-gateway", cfg.GatewayURL, "-token-env", "TUNNEL_AGENT_TOKEN"}
			if cfg.BackendAllow != "" {
				args = append(args, "-mode", "allowlist", "-backend-allow", cfg.BackendAllow)
			}
			if cfg.StaticPorts != "" {
				args = append(args, "-ports", cfg.StaticPorts)
			}
			reserved := "42222"
			if cfg.ReservePorts != "" {
				reserved = reserved + "," + cfg.ReservePorts
			}
			args = append(args, "-reserve-ports", reserved)

			cmd := exec.CommandContext(ctx, cfg.Bin, args...)
			cmd.Env = append(os.Environ(), "TUNNEL_AGENT_TOKEN="+cfg.Token)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			log.Printf("🔌 starting tunnel-agent against %s", cfg.GatewayURL)
			started := time.Now()
			err := cmd.Run()
			if ctx.Err() != nil {
				return
			}
			if time.Since(started) > 30*time.Second {
				backoff = 2 * time.Second
			}
			log.Printf("⚠️ tunnel-agent exited (%v); restarting in %s", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}()
}
