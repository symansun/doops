package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func gatewayLifecycleMongoEnv(t *testing.T) (uri, dbName, dataDir string, env []string) {
	t.Helper()
	uri = strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_MONGODB_TEST_URI"))
	if uri == "" {
		t.Fatalf("DOOPS_GATEWAY_MONGODB_TEST_URI is not set; start the disposable TLS replica set with: eval \"$(bash backend/scripts/start-test-mongodb-rs.sh start)\"")
	}
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	dbName = "doops_gw_life_" + hex.EncodeToString(buf[:])
	dataDir = t.TempDir()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if client, err := mongo.Connect(options.Client().ApplyURI(uri).SetRetryWrites(true)); err == nil {
			_ = client.Database(dbName).Drop(ctx)
			_ = client.Disconnect(ctx)
		}
	})

	env = append(os.Environ(),
		"DOOPS_GATEWAY_STORE=mongodb",
		"DOOPS_GATEWAY_MONGODB_URI="+uri,
		"DOOPS_GATEWAY_MONGODB_DATABASE="+dbName,
		"DOOPS_GATEWAY_DATA_DIR="+dataDir,
	)
	return uri, dbName, dataDir, env
}

func TestGatewayBinaryInstallUpgradeHealthAndEdgeDefaultOff(t *testing.T) {
	bin := buildGatewayBinary(t)
	help, err := exec.Command(bin, "serve", "-h").CombinedOutput()
	if err != nil {
		t.Fatalf("gateway serve -h: %v\n%s", err, help)
	}
	helpText := string(help)
	if !strings.Contains(helpText, "-edge-listen") {
		t.Fatalf("gateway help must document -edge-listen\n%s", helpText)
	}
	if !strings.Contains(helpText, "empty disables") {
		t.Fatalf("gateway help must say empty -edge-listen disables Edge\n%s", helpText)
	}
	if !strings.Contains(helpText, "-shutdown-drain-timeout") {
		t.Fatalf("gateway help must document -shutdown-drain-timeout\n%s", helpText)
	}

	uri, dbName, _, env := gatewayLifecycleMongoEnv(t)
	port := freeTCPPort(t)

	first := startGatewayServe(t, bin, env, port)
	waitGatewayHealth(t, port)
	assertUnauthenticatedTargets(t, port)
	assertMongoCollectionsExist(t, uri, dbName)
	if err := first.Process.Kill(); err != nil {
		t.Fatalf("stop installed gateway: %v", err)
	}
	_, _ = first.Process.Wait()

	_ = startGatewayServe(t, bin, env, port)
	waitGatewayHealth(t, port)
	assertUnauthenticatedTargets(t, port)
	assertMongoCollectionsExist(t, uri, dbName)
}

func buildGatewayBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "doops-gateway")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build doops-gateway: %v\n%s", err, out)
	}
	return bin
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func startGatewayServe(t *testing.T, bin string, env []string, port int) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, "serve", "-port", strconv.Itoa(port))
	cmd.Env = env
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start gateway: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd
}

func waitGatewayHealth(t *testing.T, port int) {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	deadline := time.Now().Add(10 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			last = fmt.Errorf("health status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("gateway health did not become ready: %v", last)
}

func assertUnauthenticatedTargets(t *testing.T, port int) {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/targets", port))
	if err != nil {
		t.Fatalf("GET /v1/targets: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/v1/targets status = %d, want 401", resp.StatusCode)
	}
}

func assertMongoCollectionsExist(t *testing.T, uri, dbName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetRetryWrites(true))
	if err != nil {
		t.Fatalf("connect mongodb: %v", err)
	}
	defer client.Disconnect(context.Background())
	names, err := client.Database(dbName).ListCollectionNames(ctx, bson.D{})
	if err != nil {
		t.Fatalf("list collections: %v", err)
	}
	got := map[string]bool{}
	for _, n := range names {
		got[n] = true
	}
	for _, want := range []string{"users", "targets", "credentials", "audit_events", "system_state"} {
		if !got[want] {
			t.Fatalf("missing collection %s after gateway start (have %v)", want, names)
		}
	}
}

func TestGatewayGracefulShutdownOnSIGTERM(t *testing.T) {
	bin := buildGatewayBinary(t)
	_, _, _, env := gatewayLifecycleMongoEnv(t)
	port := freeTCPPort(t)

	cmd := exec.Command(bin, "serve", "-port", strconv.Itoa(port), "-shutdown-drain-timeout", "5s")
	cmd.Env = env
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start gateway: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	waitGatewayHealth(t, port)

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("gateway did not exit cleanly on SIGTERM: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gateway did not shut down within 3s on idle SIGTERM")
	}
}
