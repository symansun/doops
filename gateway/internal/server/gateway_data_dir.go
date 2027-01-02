package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// GatewayStoreExitOK / Runtime / Usage are standard exit codes shared by
	// `doops-gateway store ...` and `doops-gateway audit export` subcommands.
	GatewayStoreExitOK      = 0
	GatewayStoreExitRuntime = 1
	GatewayStoreExitUsage   = 2
)

// defaultGatewayDataDir is the fixed root for files owned by a non-SQLite
// Gateway store (MongoDB): unpacked Skill bundles and File-First artifacts.
const defaultGatewayDataDir = "/var/lib/doops-gateway"

// gatewayDataDir resolves and validates DOOPS_GATEWAY_DATA_DIR for MongoDB
// deployments. A relative or unwritable directory fails startup closed instead
// of silently degrading to inline database storage.
func gatewayDataDir() (string, error) {
	dir, err := gatewayDataDirPath(os.Getenv("DOOPS_GATEWAY_DATA_DIR"))
	if err != nil {
		return "", err
	}
	if err := gatewayDataDirEnsureWritable(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func gatewayDataDirPath(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" {
		dir = defaultGatewayDataDir
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("gateway_data_dir_invalid: DOOPS_GATEWAY_DATA_DIR=%q must be an absolute path", dir)
	}
	return filepath.Clean(dir), nil
}

func gatewayDataDirEnsureWritable(dir string) error {
	for _, name := range []string{"skills", "artifacts"} {
		sub := filepath.Join(dir, name)
		if err := os.MkdirAll(sub, 0700); err != nil {
			return fmt.Errorf("gateway_data_dir_unwritable: %s: %w", sub, err)
		}
		probe, err := os.CreateTemp(sub, ".doops-gateway-write-probe-")
		if err != nil {
			return fmt.Errorf("gateway_data_dir_unwritable: %s: %w", sub, err)
		}
		probeName := probe.Name()
		closeErr := probe.Close()
		removeErr := os.Remove(probeName)
		if closeErr != nil {
			return fmt.Errorf("gateway_data_dir_unwritable: %s: %w", sub, closeErr)
		}
		if removeErr != nil {
			return fmt.Errorf("gateway_data_dir_unwritable: %s: %w", probeName, removeErr)
		}
	}
	return nil
}
