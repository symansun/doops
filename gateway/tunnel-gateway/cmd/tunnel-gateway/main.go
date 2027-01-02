package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/user/doops/tunnel-gateway/internal/config"
	"github.com/user/doops/tunnel-gateway/internal/server"
)

func resolveLogLevel() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TUNNEL_LOG_LEVEL"))) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: resolveLogLevel()}))
	slog.SetDefault(logger)

	cfg, err := config.LoadFromEnv()
	if err != nil {
		logger.Error("invalid tunnel-gateway configuration", "error", err)
		os.Exit(1)
	}

	srv, err := server.New(cfg, nil, logger)
	if err != nil {
		logger.Error("failed to initialize tunnel-gateway", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Run(ctx); err != nil {
		logger.Error("tunnel-gateway stopped with error", "error", err)
		os.Exit(1)
	}
}
