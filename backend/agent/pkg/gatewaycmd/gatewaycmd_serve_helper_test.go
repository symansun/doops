package gatewaycmd

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

const gatewayLockHelperEnv = "DOOPS_TEST_GATEWAY_LOCK_HELPER"

func TestGatewayServeLockHelperProcess(t *testing.T) {
	if os.Getenv(gatewayLockHelperEnv) != "1" {
		return
	}
	args := []string{}
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) {
			args = os.Args[i+1:]
			break
		}
	}
	Run(args)
	os.Exit(0)
}

type gatewayLockTestProcess struct {
	cmd    *exec.Cmd
	output bytes.Buffer
	done   chan struct{}
	err    error
}

func startGatewayLockHelper(t *testing.T, env gatewayCmdMongoEnv, args ...string) *gatewayLockTestProcess {
	t.Helper()
	child := &gatewayLockTestProcess{done: make(chan struct{})}
	child.cmd = exec.Command(os.Args[0], append([]string{"-test.run=^TestGatewayServeLockHelperProcess$", "--"}, args...)...)
	child.cmd.Env = env.envSlice(os.Environ(), gatewayLockHelperEnv+"=1")
	child.cmd.Stdout, child.cmd.Stderr = &child.output, &child.output
	if err := child.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		child.err = child.cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() { child.stop(t) })
	return child
}

func (child *gatewayLockTestProcess) stop(t *testing.T) {
	t.Helper()
	select {
	case <-child.done:
		return
	default:
	}
	_ = child.cmd.Process.Kill()
	select {
	case <-child.done:
	case <-time.After(5 * time.Second):
		t.Error("gateway test process did not stop")
	}
}

func gatewayServeTestArgs(port int) []string {
	return []string{"serve", "-port", strconv.Itoa(port)}
}

func freeGatewayLockTestPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitGatewayLockTestHealth(t *testing.T, child *gatewayLockTestProcess, port int) {
	t.Helper()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-child.done:
			t.Fatalf("gateway exited before health: %v\n%s", child.err, child.output.String())
		default:
		}
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("gateway health did not become ready\n%s", child.output.String())
}
