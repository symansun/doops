package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Package tests model a Kubernetes target unless a test says otherwise; the
// real probe would depend on the developer machine's kubectl.
func init() {
	probeKubernetesAPI = func(context.Context) bool { return true }
}

func stubKubernetesProbe(t *testing.T, available bool) {
	t.Helper()
	previous := probeKubernetesAPI
	reset := func() {
		targetRuntimeMu.Lock()
		targetRuntimeExpires = time.Time{}
		targetRuntimeMu.Unlock()
	}
	probeKubernetesAPI = func(context.Context) bool { return available }
	reset()
	t.Cleanup(func() { probeKubernetesAPI = previous; reset() })
}

func TestTargetWithoutKubernetesIsNotOfferedKubernetesReads(t *testing.T) {
	for _, available := range []bool{true, false} {
		stubKubernetesProbe(t, available)
		runtime := currentTargetRuntime(context.Background())
		if runtime.Kubernetes != available {
			t.Fatalf("probe result %v was not reported: %#v", available, runtime)
		}
		for _, skill := range []string{"", "nginx-ops"} {
			tools := doagentAllowedTools(false, skill, runtime.Kubernetes, runtime.mode())
			if sliceContainsString(tools, "mcp_doops_k8s_read") {
				t.Fatalf("retired mcp_doops_k8s_read exposed: kubernetes=%v skill=%q tools=%#v", available, skill, tools)
			}
			if sliceContainsString(tools, "Bash") {
				t.Fatalf("non-apply ask must not expose raw Bash: %#v", tools)
			}
			if !sliceContainsString(tools, "mcp_doops_readonly_exec") || !sliceContainsString(tools, "mcp_doops_kb_read") || !sliceContainsString(tools, "mcp_doops_inventory_search") {
				t.Fatalf("host diagnostics or inventory search were lost: %#v", tools)
			}
		}
		if sliceContainsString(doagentAllowedTools(true, "", runtime.Kubernetes, runtime.mode()), "mcp_doops_helm") != available {
			t.Fatalf("kubernetes=%v apply tools=%#v", available, doagentAllowedTools(true, "", runtime.Kubernetes, runtime.mode()))
		}
		facts := runtime.promptFacts()
		if strings.Contains(facts, "Kubernetes API：可用") != available ||
			strings.Contains(facts, "不提供 Kubernetes MCP 或 Helm 发布工具") == available {
			t.Fatalf("prompt facts disagree with the probe: %s", facts)
		}
	}
}

func TestTargetRuntimeProbeIsCached(t *testing.T) {
	stubKubernetesProbe(t, true)
	calls := 0
	probeKubernetesAPI = func(context.Context) bool { calls++; return true }
	currentTargetRuntime(context.Background())
	currentTargetRuntime(context.Background())
	if calls != 1 {
		t.Fatalf("probe ran %d times within its TTL", calls)
	}
}

func TestAuthenticatedKubernetesAPI(t *testing.T) {
	type probeReply struct {
		stdout string
		stderr string
		err    error
	}
	cases := []struct {
		name      string
		replies   map[string]probeReply
		want      bool
		wantCalls []string
	}{
		{
			name: "whoami succeeds with authenticated user",
			replies: map[string]probeReply{
				"auth whoami": {stdout: `{"status":{"userInfo":{"username":"system:serviceaccount:doops:agent","groups":["system:authenticated"]}}}`},
			},
			want:      true,
			wantCalls: []string{"auth whoami"},
		},
		{
			name: "whoami returns anonymous fails closed without fallback",
			replies: map[string]probeReply{
				"auth whoami": {stdout: `{"status":{"userInfo":{"username":"system:anonymous","groups":["system:unauthenticated"]}}}`},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      false,
			wantCalls: []string{"auth whoami"},
		},
		{
			name: "whoami returns unauthenticated group fails closed without fallback",
			replies: map[string]probeReply{
				"auth whoami": {stdout: `{"status":{"userInfo":{"username":"someone","groups":["system:unauthenticated"]}}}`},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      false,
			wantCalls: []string{"auth whoami"},
		},
		{
			name: "whoami unsupported SelfSubjectReview falls back to auth can-i",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `error: no matches for kind "SelfSubjectReview" in version "authentication.k8s.io/v1"`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      true,
			wantCalls: []string{"auth whoami", "auth can-i"},
		},
		{
			name: "whoami unknown command falls back to auth can-i",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `Error: unknown command "whoami" for "kubectl auth"`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      true,
			wantCalls: []string{"auth whoami", "auth can-i"},
		},
		{
			name: "whoami missing resource and can-i denied falls back to kube-system uid",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `Error from server (NotFound): the server could not find the requested resource`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "no\n", err: errors.New("exit status 1")},
				"get ns":      {stdout: "8d2b6d9f-3a45-4c21-9e08-1234567890ab"},
			},
			want:      true,
			wantCalls: []string{"auth whoami", "auth can-i", "get ns"},
		},
		{
			name: "whoami unsupported and both fallbacks fail returns false",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `no matches for kind "SelfSubjectReview"`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "no\n", err: errors.New("exit status 1")},
				"get ns":      {stderr: `Error from server (Forbidden)`, err: errors.New("exit status 1")},
			},
			want:      false,
			wantCalls: []string{"auth whoami", "auth can-i", "get ns"},
		},
		{
			name: "whoami unauthorized fails closed without fallback",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `error: You must be logged in to the server (Unauthorized)`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      false,
			wantCalls: []string{"auth whoami"},
		},
		{
			name: "whoami connection refused fails closed without fallback",
			replies: map[string]probeReply{
				"auth whoami": {stderr: `The connection to the server localhost:8080 was refused - did you specify the right host or port? (connection refused)`, err: errors.New("exit status 1")},
				"auth can-i":  {stdout: "yes\n"},
			},
			want:      false,
			wantCalls: []string{"auth whoami"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous := runKubernetesProbeCmd
			t.Cleanup(func() { runKubernetesProbeCmd = previous })

			var calls []string
			runKubernetesProbeCmd = func(_ context.Context, _ int, name string, args ...string) ([]byte, []byte, error) {
				if name != "kubectl" {
					t.Fatalf("unexpected probe binary %q", name)
				}
				joined := strings.Join(args, " ")
				key := joined
				switch {
				case strings.Contains(joined, "auth whoami"):
					key = "auth whoami"
				case strings.Contains(joined, "auth can-i"):
					key = "auth can-i"
				case strings.Contains(joined, "get namespace kube-system"):
					key = "get ns"
				}
				calls = append(calls, key)
				reply := tc.replies[key]
				return []byte(reply.stdout), []byte(reply.stderr), reply.err
			}

			got := authenticatedKubernetesAPI(context.Background())
			if got != tc.want {
				t.Fatalf("authenticatedKubernetesAPI() = %v, want %v", got, tc.want)
			}
			if strings.Join(calls, ",") != strings.Join(tc.wantCalls, ",") {
				t.Fatalf("probe calls = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}
