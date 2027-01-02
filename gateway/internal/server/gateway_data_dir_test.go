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

func TestGatewayStoreRejectsRetiredBackends(t *testing.T) {
	for _, valid := range []string{"", "mongodb"} {
		t.Setenv("DOOPS_GATEWAY_STORE", valid)
		got, err := GatewayStoreBackend()
		if err != nil || got != "mongodb" {
			t.Fatalf("GatewayStoreBackend(%q) = (%q, %v), want (mongodb, nil)", valid, got, err)
		}
	}
	for _, retired := range []string{"sqlite", "mysql", "postgres"} {
		t.Setenv("DOOPS_GATEWAY_STORE", retired)
		if _, err := GatewayStoreBackend(); err == nil || !strings.Contains(err.Error(), "gateway_store_invalid") {
			t.Fatalf("GatewayStoreBackend(%q) err = %v, want gateway_store_invalid", retired, err)
		}
		if _, err := OpenGatewayRuntimeStore(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "gateway_store_invalid") {
			t.Fatalf("OpenGatewayRuntimeStore(%q) err = %v, want gateway_store_invalid", retired, err)
		}
	}
}

func TestValidateGatewayMongoPreflightOptions(t *testing.T) {
	base := GatewayMongoPreflightOptions{
		URI:             "mongodb://user:synthetic@mongo.example/doops_gateway?tls=true",
		Database:        "doops_gateway",
		ConfirmDatabase: "doops_gateway",
	}
	if err := ValidateGatewayMongoPreflightOptions(base); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	for name, mutate := range map[string]func(*GatewayMongoPreflightOptions){
		"missing URI":           func(o *GatewayMongoPreflightOptions) { o.URI = "" },
		"missing database":      func(o *GatewayMongoPreflightOptions) { o.Database = ""; o.ConfirmDatabase = "" },
		"confirmation mismatch": func(o *GatewayMongoPreflightOptions) { o.ConfirmDatabase = "other" },
		"TLS missing":           func(o *GatewayMongoPreflightOptions) { o.URI = "mongodb://user:synthetic@mongo.example/doops_gateway" },
		"invalid scheme":        func(o *GatewayMongoPreflightOptions) { o.URI = "mysql://user:synthetic@db/doops_gateway" },
	} {
		t.Run(name, func(t *testing.T) {
			opts := base
			mutate(&opts)
			if err := ValidateGatewayMongoPreflightOptions(opts); err == nil {
				t.Fatal("expected validation failure")
			}
		})
	}
}

func TestRunGatewayMongoPreflightFailsClosedWithoutEndpoint(t *testing.T) {
	_, err := RunGatewayMongoPreflight(context.Background(), GatewayMongoPreflightOptions{
		URI:             "",
		Database:        "doops_gateway",
		ConfirmDatabase: "doops_gateway",
	})
	if err == nil || !strings.Contains(err.Error(), "gateway_mongodb_uri_missing") {
		t.Fatalf("error = %v, want missing URI", err)
	}
}
