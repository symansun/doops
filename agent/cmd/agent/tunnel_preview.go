package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	tunnelGatewayURLEnv         = "DOOPS_TUNNEL_GATEWAY_URL"
	tunnelAgentTokenEnv         = "DOOPS_TUNNEL_AGENT_TOKEN"
	tunnelAgentTokenFileEnv     = "DOOPS_TUNNEL_AGENT_TOKEN_FILE"
	defaultTunnelAgentTokenFile = "/run/secrets/doops-tunnel/token"
	tunnelAgentBinEnv           = "DOOPS_TUNNEL_AGENT_BIN"
	tunnelBackendAllowEnv       = "DOOPS_TUNNEL_BACKEND_ALLOW"
	tunnelStaticPortsEnv        = "DOOPS_TUNNEL_STATIC_PORTS"
	tunnelReservePortsEnv       = "DOOPS_TUNNEL_RESERVE_PORTS"
)

type tunnelPreviewConfig struct {
	Bin          string
	GatewayURL   string
	Token        string
	BackendAllow string
	StaticPorts  string
	ReservePorts string
}

func consumeTunnelPreviewConfigFrom(defaultPath string) (tunnelPreviewConfig, error) {
	token, err := consumeAgentToken(tunnelAgentTokenEnv, "", "", tunnelAgentTokenFileEnv, defaultPath)
	if err != nil {
		return tunnelPreviewConfig{}, err
	}
	cfg := tunnelPreviewConfig{
		Bin:          strings.TrimSpace(os.Getenv(tunnelAgentBinEnv)),
		GatewayURL:   strings.TrimSpace(os.Getenv(tunnelGatewayURLEnv)),
		Token:        token,
		BackendAllow: strings.TrimSpace(os.Getenv(tunnelBackendAllowEnv)),
		StaticPorts:  strings.TrimSpace(os.Getenv(tunnelStaticPortsEnv)),
		ReservePorts: strings.TrimSpace(os.Getenv(tunnelReservePortsEnv)),
	}
	if (cfg.GatewayURL == "") != (cfg.Token == "") {
		return tunnelPreviewConfig{}, fmt.Errorf("%s and a tunnel token must be configured together", tunnelGatewayURLEnv)
	}
	if cfg.Bin == "" {
		cfg.Bin = "/usr/local/bin/tunnel-agent"
	}
	return cfg, nil
}

func startTunnelPreviewSupervisor(ctx context.Context, cfg tunnelPreviewConfig) {
	if cfg.GatewayURL == "" {
		return
	}
	if _, err := exec.LookPath(cfg.Bin); err != nil {
		log.Fatalf("configured tunnel-agent binary: %v", err)
	}
	go func() {
		backoff := 2 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			args := []string{"-gateway", cfg.GatewayURL, "-token-stdin"}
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
			cmd.Stdin = strings.NewReader(cfg.Token)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			log.Printf("🔌 starting tunnel-agent against %s", cfg.GatewayURL)
			started := time.Now()
			err := cmd.Run()
			if ctx.Err() != nil {
				return
			}
			// The bundled tunnel-agent exits 2 for invalid flags or configuration.
			if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 2 {
				log.Fatal("tunnel-agent rejected its configuration; check -token-stdin support and preview settings")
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
