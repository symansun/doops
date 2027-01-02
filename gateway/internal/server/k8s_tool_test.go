package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
)

func TestBuildK8SCommandsBuildsReadOnlyGet(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "read-only",
		Operation: "get",
		Kind:      "pods",
		Namespace: "kz-ops",
		Output:    "wide",
	})
	if err != nil {
		t.Fatalf("build get: %v", err)
	}
	if len(commands) != 1 || strings.Join(commands[0].Args, " ") != "get pods --namespace kz-ops --output wide" {
		t.Fatalf("unexpected command: %#v", commands)
	}
}

func TestBuildK8SCommandsBuildsNamedReadOnlyGet(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "read-one",
		Operation: "get",
		Kind:      "deployment",
		Name:      "doops-agent",
		Namespace: "kz-ops",
		Output:    "yaml",
	})
	if err != nil {
		t.Fatalf("build named get: %v", err)
	}
	if len(commands) != 1 ||
		strings.Join(commands[0].Args, " ") != "get deployment --namespace kz-ops doops-agent --output yaml" {
		t.Fatalf("unexpected command: %#v", commands)
	}
}

func TestBuildK8SCommandsNormalizesModelCasing(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "case-normalization",
		Operation: "GET",
		Kind:      "Deployment",
		Namespace: "oilan",
		Output:    "yaml",
	})
	if err != nil {
		t.Fatalf("build uppercase k8s request: %v", err)
	}
	if got := strings.Join(commands[0].Args, " "); got != "get deployment --namespace oilan --output yaml" {
		t.Fatalf("normalized command = %q", got)
	}

	commands, err = agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "resource-case-normalization",
		Operation: "rollout-status",
		Resource:  "Deployment/zhiyong",
		Namespace: "oilan",
	})
	if err != nil {
		t.Fatalf("build mixed-case resource request: %v", err)
	}
	if got := strings.Join(commands[0].Args, " "); got != "rollout status deployment/zhiyong --namespace oilan" {
		t.Fatalf("normalized resource command = %q", got)
	}
}

func TestHandleK8SToolDefaultOpenAndOptInSecretGuard(t *testing.T) {
	dispatcher.ClearSyncedPolicy()
	t.Setenv("DOOPS_K8S_READONLY", "")
	t.Setenv("DOOPS_ENABLED_GUARDS", "")
	t.Setenv("DOOPS_DISABLED_GUARDS", "")

	binDir := t.TempDir()
	fakeKubectl := filepath.Join(binDir, "kubectl")
	script := "#!/bin/sh\nprintf 'apiVersion: v1\\nkind: Secret\\ndata:\\n  key: c3ludGhldGljLWRhdGE=\\n'\n"
	if err := os.WriteFile(fakeKubectl, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake kubectl: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	raw, err := json.Marshal(api.K8SParams{
		SessionID: "secret-open", Operation: "get", Kind: "secrets", Name: "app-secret", Namespace: "apps", Output: "yaml",
	})
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	if _, err := agentserver.HandleK8STool(context.Background(), raw, func(ev agentserver.NotificationEvent) {
		streamed.WriteString(ev.Data)
	}); err != nil {
		t.Fatalf("default open HandleK8STool get secret -o yaml failed: %v", err)
	}
	if !strings.Contains(streamed.String(), "key: c3ludGhldGljLWRhdGE=") {
		t.Fatalf("secret yaml output missing payload: %q", streamed.String())
	}

	// Enabling deny_k8s_secret_read rejects Secret reads before dispatch.
	t.Setenv("DOOPS_ENABLED_GUARDS", "deny_k8s_secret_read")
	_, err = agentserver.HandleK8STool(context.Background(), raw, func(agentserver.NotificationEvent) {
		t.Error("blocked request emitted output")
	})
	if err == nil || !strings.Contains(err.Error(), "carries credentials") {
		t.Fatalf("expected opt-in credential-bearing kind rejection before dispatch, got %v", err)
	}
}

func TestBuildK8SCommandsRejectsCredentialBearingKindsWhenGuardEnabled(t *testing.T) {
	dispatcher.ClearSyncedPolicy()
	t.Setenv("DOOPS_ENABLED_GUARDS", "deny_k8s_secret_read")
	t.Setenv("DOOPS_DISABLED_GUARDS", "")
	for _, params := range []api.K8SParams{
		{SessionID: "read-only", Operation: "get", Kind: "secrets", Output: "yaml"},
		{SessionID: "read-only", Operation: "get", Kind: "serviceaccounts", Output: "json"},
		{SessionID: "read-only", Operation: "describe", Kind: "secret", Name: "registry-auth"},
	} {
		if _, err := agentserver.BuildK8SCommands(params); err == nil ||
			!strings.Contains(err.Error(), "not available through the read tool") {
			t.Fatalf("credential-bearing read accepted with guard enabled for %#v: %v", params, err)
		}
	}
	for _, params := range []api.K8SParams{
		{SessionID: "read-only", Operation: "logs", Resource: "secret/registry-auth"},
		{SessionID: "read-only", Operation: "events", Resource: "serviceaccount/builder"},
		{SessionID: "read-only", Operation: "rollout-status", Resource: "secret/registry-auth"},
	} {
		if _, err := agentserver.BuildK8SCommands(params); err == nil {
			t.Fatalf("credential-bearing resource accepted with guard enabled for %#v", params)
		}
	}
}

func TestBuildK8SCommandsAcceptsMutationWithoutConfirm(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "mutation",
		Operation: "rollout-restart",
		Resource:  "deployment/example",
		Namespace: "kz-ops",
	})
	if err != nil {
		t.Fatalf("explicit mutation rejected: %v", err)
	}
	if len(commands) != 1 || strings.Join(commands[0].Args, " ") != "rollout restart deployment/example --namespace kz-ops" {
		t.Fatalf("unexpected mutation command: %#v", commands)
	}
}

func TestBuildK8SCommandsRejectsUnsupportedMutationResourceKinds(t *testing.T) {
	replicas := 2
	for _, params := range []api.K8SParams{
		{SessionID: "mutation", Operation: "rollout-restart", Resource: "service/api"},
		{SessionID: "mutation", Operation: "scale", Resource: "secret/api", Replicas: &replicas},
	} {
		if _, err := agentserver.BuildK8SCommands(params); err == nil {
			t.Fatalf("unsupported mutation resource accepted for %#v", params)
		}
	}
}

func TestBuildK8SGetIgnoresRedundantResourceField(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "read-session",
		Operation: "get",
		Kind:      "deployment",
		Name:      "app",
		Resource:  "deployment",
		Namespace: "apps",
	})
	if err != nil {
		t.Fatalf("redundant resource rejected for get: %v", err)
	}
	if got := strings.Join(commands[0].Args, " "); !strings.Contains(got, "get deployment") {
		t.Fatalf("unexpected get command: %s", got)
	}
}

func TestBuildK8SCommandsBuildsNamespaceWideEventsWithoutResource(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "events-session",
		Operation: "events",
		Namespace: "kube-system",
	})
	if err != nil {
		t.Fatalf("build namespace-wide events: %v", err)
	}
	if got := strings.Join(commands[0].Args, " "); got != "events --namespace kube-system" {
		t.Fatalf("events command = %q", got)
	}
}

func TestBuildK8SCommandsExplainsEventsResourceContract(t *testing.T) {
	_, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "events-session",
		Operation: "events",
		Namespace: "kube-system",
		Resource:  "kube-system",
	})
	if err == nil || !strings.Contains(err.Error(), "omit resource") || !strings.Contains(err.Error(), "kind/name") {
		t.Fatalf("events contract error = %v", err)
	}
}

func TestBuildK8SCommandsBuildsObjectFilteredEvents(t *testing.T) {
	commands, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "events-session",
		Operation: "events",
		Namespace: "kube-system",
		Resource:  "pod/node-debugger",
	})
	if err != nil {
		t.Fatalf("build object-filtered events: %v", err)
	}
	if got := strings.Join(commands[0].Args, " "); got != "events --namespace kube-system --for pod/node-debugger" {
		t.Fatalf("events command = %q", got)
	}
}

func TestBuildK8SCommandsRejectsRemovedSetImageOperation(t *testing.T) {
	_, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "set-image",
		Operation: "set-image",
		Resource:  "deployment/example",
	})
	if err == nil || !strings.Contains(err.Error(), `unsupported k8s operation "set-image"`) {
		t.Fatalf("removed set-image operation accepted: %v", err)
	}
}

func TestBuildK8SCommandsRejectsArgumentInjection(t *testing.T) {
	_, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "injection",
		Operation: "logs",
		Resource:  "deployment/app;touch-pwned",
	})
	if err == nil || !strings.Contains(err.Error(), "invalid kubernetes resource") {
		t.Fatalf("expected resource rejection, got %v", err)
	}
}

func TestBuildK8SCommandsRequiresReplicasAndSession(t *testing.T) {
	_, err := agentserver.BuildK8SCommands(api.K8SParams{
		SessionID: "scale",
		Operation: "scale",
		Resource:  "deployment/api",
	})
	if err == nil || !strings.Contains(err.Error(), "replicas is required") {
		t.Fatalf("expected replicas error, got %v", err)
	}

	_, err = agentserver.BuildK8SCommands(api.K8SParams{
		Operation: "get",
		Kind:      "pods",
	})
	if err == nil {
		t.Fatal("expected session validation error")
	}
}

func TestBuildK8SCommandsExtendedReadSurface(t *testing.T) {
	cases := []struct {
		name     string
		params   api.K8SParams
		wantArgs string
		helm     bool
		keysOnly bool
	}{
		{"configmap get", api.K8SParams{Operation: "get", Kind: "configmaps", Namespace: "apps"}, "get configmaps --namespace apps", false, false},
		{"networkpolicy yaml", api.K8SParams{Operation: "get", Kind: "networkpolicy", Name: "worker", Namespace: "apps", Output: "yaml"}, "get networkpolicy --namespace apps worker --output yaml", false, false},
		{"label selector", api.K8SParams{Operation: "get", Kind: "pods", Namespace: "apps", Selector: "app in (api,web)"}, "get pods --namespace apps --selector app in (api,web)", false, false},
		{"all namespaces", api.K8SParams{Operation: "get", Kind: "pods", AllNamespaces: true}, "get pods --all-namespaces", false, false},
		{"jsonpath output", api.K8SParams{Operation: "get", Kind: "deploy", Namespace: "apps", Output: "jsonpath={.items[*].metadata.name}"}, "get deploy --namespace apps --output jsonpath={.items[*].metadata.name}", false, false},
		{"previous logs since", api.K8SParams{Operation: "logs", Resource: "pod/api-0", Namespace: "apps", Previous: true, Since: "10m", Tail: 50}, "logs pod/api-0 --namespace apps --tail 50 --previous --since 10m", false, false},
		{"top with selector", api.K8SParams{Operation: "top", Kind: "pods", Namespace: "apps", Selector: "app=api"}, "top pods --namespace apps --selector app=api", false, false},
		{"crd get", api.K8SParams{Operation: "get", Kind: "crd"}, "get crd", false, false},
		{"helm list all", api.K8SParams{Operation: "helm-list", AllNamespaces: true}, "list --output json --all-namespaces", true, false},
		{"helm history", api.K8SParams{Operation: "helm-history", Name: "zhiyong", Namespace: "zyj"}, "history zhiyong --namespace zyj --max 20 --output json", true, false},
		{"helm status", api.K8SParams{Operation: "helm-status", Name: "zhiyong", Namespace: "zyj"}, "status zhiyong --namespace zyj --output json", true, false},
		{"helm values keys only", api.K8SParams{Operation: "helm-values", Name: "zhiyong", Namespace: "zyj"}, "get values zhiyong --namespace zyj --all --output json", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.params.SessionID = "read-surface"
			commands, err := agentserver.BuildK8SCommands(tc.params)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if len(commands) != 1 {
				t.Fatalf("commands = %#v", commands)
			}
			got := commands[0]
			if args := strings.Join(got.Args, " "); args != tc.wantArgs {
				t.Fatalf("args = %q, want %q", args, tc.wantArgs)
			}
			if got.Helm != tc.helm || got.ValueKeysOnly != tc.keysOnly {
				t.Fatalf("helm=%t keysOnly=%t, want %t/%t", got.Helm, got.ValueKeysOnly, tc.helm, tc.keysOnly)
			}
			if !agentserver.GatewayK8SReadOnly(tc.params.Operation) {
				t.Fatalf("%s must be classified read-only so it never takes a mutation lease", tc.params.Operation)
			}
		})
	}
}

func TestBuildK8SCommandsRejectsUnsafeReads(t *testing.T) {
	t.Setenv("DOOPS_ENABLED_GUARDS", "")
	t.Setenv("DOOPS_DISABLED_GUARDS", "")
	cases := []struct {
		name   string
		params api.K8SParams
		want   string
	}{
		{"non-loggable kind", api.K8SParams{Operation: "logs", Resource: "secret/db"}, "not available for logs"},
		{"selector injection", api.K8SParams{Operation: "get", Kind: "pods", Selector: "app=x;rm -rf /"}, "invalid kubernetes label selector"},
		{"bad since", api.K8SParams{Operation: "logs", Resource: "pod/a", Since: "yesterday"}, "invalid logs since"},
		{"namespace with all", api.K8SParams{Operation: "get", Kind: "pods", Namespace: "a", AllNamespaces: true}, "mutually exclusive"},
		{"output newline", api.K8SParams{Operation: "get", Kind: "pods", Output: "jsonpath={.a}\n--kubeconfig=/x"}, "unsupported kubernetes output"},
		{"go-template output", api.K8SParams{Operation: "get", Kind: "pods", Output: "go-template={{.}}"}, "unsupported kubernetes output"},
		{"helm history needs release", api.K8SParams{Operation: "helm-history", Namespace: "zyj"}, "name (the Helm release) is required"},
		{"helm status needs namespace", api.K8SParams{Operation: "helm-status", Name: "zhiyong"}, "namespace is required"},
		{"helm release injection", api.K8SParams{Operation: "helm-values", Name: "x --kubeconfig=/y", Namespace: "zyj"}, "invalid kubernetes name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.params.SessionID = "read-surface"
			if _, err := agentserver.BuildK8SCommands(tc.params); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHelmValueKeyPathsHideValues(t *testing.T) {
	values := map[string]interface{}{
		"image":    map[string]interface{}{"tag": "release-1", "repository": "repo/app"},
		"database": map[string]interface{}{"password": "synthetic-canary-value"},
		"replicas": float64(2),
		"empty":    map[string]interface{}{},
	}
	keys := agentserver.HelmValueKeyPaths("", values)
	sort.Strings(keys)
	want := []string{"database.password", "empty", "image.repository", "image.tag", "replicas"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	if strings.Contains(strings.Join(keys, ","), "synthetic-canary-value") {
		t.Fatal("value leaked into key paths")
	}
}

func TestStreamRedactorK8SToolRawOutputMode(t *testing.T) {
	syntheticSKToken := strings.Join([]string{"sk", "1234567890abcdefghijklmnop"}, "-")
	payload := "{\"password\":\"benign-json-field\",\"api_key\":\"" + syntheticSKToken + "\"}\n"
	fakeConfigMapKubectl(t, payload, "", 0)

	run := func(rawOutput bool) string {
		t.Helper()
		req, err := json.Marshal(map[string]any{
			"session_id": "k8s-raw-mode",
			"operation":  "get",
			"kind":       "pods",
			"namespace":  "apps",
			"output":     "json",
			"raw_output": rawOutput,
		})
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		var out strings.Builder
		if _, err := agentserver.HandleK8STool(context.Background(), req, func(ev agentserver.NotificationEvent) {
			if ev.Kind == "raw" {
				out.WriteString(ev.Data)
			}
		}); err != nil {
			t.Fatalf("handleK8STool(raw_output=%t) failed: %v", rawOutput, err)
		}
		return out.String()
	}

	rawOut := run(true)
	if !strings.Contains(rawOut, `"password":"benign-json-field"`) {
		t.Fatalf("raw_output=true unexpectedly redacted benign JSON field: %q", rawOut)
	}
	if strings.Contains(rawOut, syntheticSKToken) {
		t.Fatalf("raw_output=true leaked high-confidence token: %q", rawOut)
	}

	fullOut := run(false)
	if strings.Contains(fullOut, "benign-json-field") {
		t.Fatalf("raw_output=false should redact generic password field under full mode: %q", fullOut)
	}
	if strings.Contains(fullOut, syntheticSKToken) {
		t.Fatalf("raw_output=false leaked high-confidence token: %q", fullOut)
	}
}
