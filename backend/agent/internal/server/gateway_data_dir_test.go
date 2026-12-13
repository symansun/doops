package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayDataDirValidation(t *testing.T) {
	got, err := gatewayDataDirPath("")
	if err != nil || got != defaultGatewayDataDir {
		t.Fatalf("empty default = %q, %v; want %q, nil", got, err, defaultGatewayDataDir)
	}
	if _, err := gatewayDataDirPath("relative/dir"); err == nil || !strings.Contains(err.Error(), "gateway_data_dir_invalid") {
		t.Fatalf("relative path err = %v, want gateway_data_dir_invalid", err)
	}
	dir := t.TempDir()
	t.Setenv("DOOPS_GATEWAY_DATA_DIR", dir)
	resolved, err := gatewayDataDir()
	if err != nil || resolved != filepath.Clean(dir) {
		t.Fatalf("gatewayDataDir() = %q, %v; want %q, nil", resolved, err, filepath.Clean(dir))
	}
	for _, sub := range []string{"skills", "artifacts"} {
		if info, err := os.Stat(filepath.Join(dir, sub)); err != nil || !info.IsDir() {
			t.Fatalf("expected subdir %s to exist: %v", sub, err)
		}
	}
}

func TestGatewayStoreRejectsMySQLBackend(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_STORE", "mysql")
	if _, err := OpenGatewayStore(filepath.Join(t.TempDir(), "gateway.db")); err == nil || !strings.Contains(err.Error(), "gateway_store_invalid") {
		t.Fatalf("OpenGatewayStore with DOOPS_GATEWAY_STORE=mysql err = %v, want gateway_store_invalid", err)
	}
	if _, err := OpenGatewayRuntimeStore(context.Background(), filepath.Join(t.TempDir(), "gateway.db")); err == nil || !strings.Contains(err.Error(), "gateway_store_invalid") {
		t.Fatalf("OpenGatewayRuntimeStore with DOOPS_GATEWAY_STORE=mysql err = %v, want gateway_store_invalid", err)
	}
}
