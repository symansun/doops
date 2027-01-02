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
// imports internal/builtinskills and that the compiled doops-agent binary does
// not embed Gateway-only inspection scripts or security detection signatures
// (such as cryptominer or reverse-shell patterns) that trigger host AV/EDR
// false positives when containerd unpacks the agent image.
func TestAgentBinaryExcludesGatewayBuiltinSkills(t *testing.T) {
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	const builtinPkg = "github.com/user/doops/agent/internal/builtinskills"

	// 1. Dependency graph boundary: cmd/agent must not import internal/builtinskills;
	// pkg/gatewaycmd must import it so doops-gateway still seeds builtin skills.
	checkDeps := func(pkg string) string {
		t.Helper()
		cmd := exec.Command("go", "list", "-f", `{{range .Deps}}{{.}}{{"\n"}}{{end}}`, pkg)
		cmd.Dir = moduleRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list %s failed: %v\n%s", pkg, err, out)
		}
		return string(out)
	}

	agentDeps := checkDeps("./cmd/agent")
	if strings.Contains(agentDeps, builtinPkg) {
		t.Fatalf("./cmd/agent must not depend on %s (leaks Gateway builtin skill scripts into doops-agent)", builtinPkg)
	}
	gatewayDeps := checkDeps("./pkg/gatewaycmd")
	if !strings.Contains(gatewayDeps, builtinPkg) {
		t.Fatalf("./pkg/gatewaycmd must depend on %s so Gateway seeds builtin skills", builtinPkg)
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
