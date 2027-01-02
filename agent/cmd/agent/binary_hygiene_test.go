package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestAgentBinaryExcludesGatewayBuiltinSkills verifies that doops-agent never
// imports Gateway control-plane packages, builtinskills, MongoDB drivers, or
// AWS S3/COS SDKs, and that the compiled doops-agent binary does not embed
// Gateway-only inspection scripts or security detection signatures (such as
// cryptominer or reverse-shell patterns) that trigger host AV/EDR false
// positives when containerd unpacks the agent image.
func TestAgentBinaryExcludesGatewayBuiltinSkills(t *testing.T) {
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	// 1. Dependency graph & go.mod boundary: agent must have zero control-plane,
	// builtinskills, MongoDB, or AWS SDK dependencies.
	cmd := exec.Command("go", "list", "-f", `{{range .Deps}}{{.}}{{"\n"}}{{end}}`, "./cmd/agent")
	cmd.Dir = moduleRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list ./cmd/agent failed: %v\n%s", err, out)
	}
	agentDeps := string(out)
	for _, banned := range []string{
		"builtinskills",
		"github.com/user/doops/gateway",
		"go.mongodb.org/mongo-driver",
		"github.com/aws/aws-sdk-go-v2",
	} {
		if strings.Contains(agentDeps, banned) {
			t.Fatalf("./cmd/agent must not depend on %s", banned)
		}
	}

	goModBytes, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		t.Fatalf("read agent/go.mod: %v", err)
	}
	goMod := string(goModBytes)
	for _, banned := range []string{
		"go.mongodb.org/mongo-driver",
		"github.com/aws/aws-sdk-go-v2",
		"github.com/user/doops/gateway",
	} {
		if strings.Contains(goMod, banned) {
			t.Fatalf("agent/go.mod must not depend on %s", banned)
		}
	}

	// 2. Compiled binary hygiene: build the real doops-agent binary and assert
	// zero embedded security-rule / malware-signature strings leak into it.
	binPath := filepath.Join(t.TempDir(), "doops-agent")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/agent")
	build.Dir = moduleRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/agent failed: %v\n%s", err, out)
	}

	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read compiled binary: %v", err)
	}

	forbidden := []string{
		"skills_builtin/_embedcheck",
		"xmrig",
		"xmr-stak",
		"minerd",
		"cpuminer",
		"ethminer",
		"kdevtmpfsi",
		"kinsing",
		"watchbog",
		"c3pool",
		"moneroocean",
		"cryptonight",
		"stratum+tcp://",
		"/dev/tcp/",
		"bash -i",
		"nc -e",
		"ncat -e",
		"mkfifo /tmp/",
		"ld.so.preload",
		"f0VMRg",
		"frpc",
		"chisel",
		"mimikatz",
		"meterpreter",
	}
	for _, needle := range forbidden {
		if bytes.Contains(binBytes, []byte(needle)) {
			t.Errorf("compiled doops-agent binary unexpectedly contains forbidden signature %q", needle)
		}
	}
}
