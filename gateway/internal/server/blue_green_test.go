package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func candidateInstall() agentserver.BlueGreenInstall {
	name := agentserver.BlueGreenName("req-1")
	return agentserver.BlueGreenInstall{
		Operation: "blue-green-install", Kind: "deployment", Namespace: "teaching", RequestID: "req-1",
		SessionID: name, Name: name, Image: "repo.example/courses:v2", ActiveImage: "repo.example/courses:v1",
		ActiveWorkload: "courses", ActiveRelease: "courses", ActiveSpec: "2|500m|512Mi|1|1Gi;",
	}
}

func TestBlueGreenInstallOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RECORD", filepath.Join(root, "helm-actions"))
	t.Setenv("SERVICES", blueGreenServices)
	t.Setenv("WORKLOAD", "courses|teaching|2|2|2|5|5|doops-http|courses|app|repo.example/courses:v1|http:8080:TCP;|http|/ready|500m|512Mi|1|1Gi")
	for name, script := range map[string]string{
		"kubectl": `#!/bin/sh
set -eu
case "$2" in
  deployment/courses) printf %s "$WORKLOAD";;
  services) printf %s "$SERVICES";;
  *) exit 1;;
esac`,
		"helm": `#!/bin/sh
set -eu
echo "$*" >> "$RECORD"
case "$1" in
 install)
   if [ -e "$RECORD.id" ]; then echo "already exists" >&2; exit 1; fi
   while [ "$1" != "--description" ]; do shift; done
   printf %s "$2" > "$RECORD.id";;
 status) ;;
 *) exit 1;;
esac
printf '{"version":1,"info":{"description":"%s","status":"%s","notes":"private-canary"}}' "$(cat "$RECORD.id")" "${STATUS:-deployed}"`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	p := candidateInstall()
	call := func(q agentserver.BlueGreenInstall) (string, error) {
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		return agentserver.HandleK8STool(t.Context(), raw, nil)
	}
	for _, modify := range []func(*agentserver.BlueGreenInstall){
		func(q *agentserver.BlueGreenInstall) { q.Name = q.ActiveWorkload },
		func(q *agentserver.BlueGreenInstall) { q.RequestID = "other" },
		func(q *agentserver.BlueGreenInstall) { q.Image = "repo.example/other:v2" },
		func(q *agentserver.BlueGreenInstall) { q.Image = "repo.example/courses:latest" },
		func(q *agentserver.BlueGreenInstall) { q.ActiveSpec = "1|500m|512Mi|1|1Gi;" },
		func(q *agentserver.BlueGreenInstall) { q.ActiveImage = "repo.example/courses:v0" },
	} {
		q := p
		modify(&q)
		if _, err := call(q); err == nil {
			t.Fatalf("accepted drift: %+v", q)
		}
	}
	t.Setenv("SERVICES", strings.Replace(blueGreenServices, "[", `[{"metadata":{"name":"public"},"spec":{"selector":{"app.kubernetes.io/name":"doops-http"}}},`, 1))
	if _, err := call(p); err == nil || !strings.Contains(err.Error(), "traffic selector") {
		t.Fatalf("live traffic overlap: %v", err)
	}
	t.Setenv("SERVICES", blueGreenServices)
	if _, err := os.Stat(os.Getenv("RECORD")); !os.IsNotExist(err) {
		t.Fatal("Helm ran before all checks passed")
	}
	if got, err := call(p); err != nil || got != "Kubernetes operation complete." {
		t.Fatalf("candidate result: %q, %v", got, err)
	}
	if _, err := call(p); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("candidate reused: %v", err)
	}
	log, err := os.ReadFile(os.Getenv("RECORD"))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(rows) != 3 || !strings.HasPrefix(rows[0], "install "+p.Name+" "+agentserver.BlueGreenChart+" --namespace teaching --atomic --wait") ||
		!strings.Contains(rows[0], "--set-string image="+p.Image+" --set-string readinessPath=/ready --set replicas=2") ||
		rows[1] != "status "+p.Name+" --namespace teaching --output json" || !strings.HasPrefix(rows[2], "install "+p.Name+" ") {
		t.Fatalf("wrong mutation, implicit retry or missing readback: %s", log)
	}
	if err := os.Remove(os.Getenv("RECORD") + ".id"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATUS", "pending-install")
	if _, err := call(p); !errors.Is(err, agentserver.ErrExecutionOutcomeUnknown) {
		t.Fatalf("unverified status: %v", err)
	}
}

const blueGreenServices = `{"apiVersion":"v1","kind":"ServiceList","items":[{"apiVersion":"v1","kind":"Service","metadata":{"name":"courses","namespace":"teaching"},"spec":{"selector":{"app.kubernetes.io/name":"doops-http","app.kubernetes.io/instance":"courses"}}}]}`

// Use real kubectl discovery, projection and the shipped Helm chart against
// loopback only. Helm renders the exact values from the observed Deployment.
func TestBlueGreenCLI(t *testing.T) {
	for _, name := range []string{"kubectl", "helm"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s required for native template test", name)
		}
	}
	data := map[string]string{
		"/api":                                 `{"kind":"APIVersions","apiVersion":"v1","versions":["v1"]}`,
		"/apis":                                `{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}}]}`,
		"/api/v1":                              `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1","resources":[{"name":"services","namespaced":true,"kind":"Service","verbs":["get","list"]}]}`,
		"/apis/apps/v1":                        `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"apps/v1","resources":[{"name":"deployments","singularName":"deployment","namespaced":true,"kind":"Deployment","verbs":["get","list"]}]}`,
		"/api/v1/namespaces/teaching/services": blueGreenServices,
		"/apis/apps/v1/namespaces/teaching/deployments/courses": `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"courses","namespace":"teaching","generation":5,"annotations":{"meta.helm.sh/release-name":"courses","meta.helm.sh/release-namespace":"teaching"}},"status":{"observedGeneration":5,"updatedReplicas":2,"readyReplicas":2},"spec":{"replicas":2,"template":{"metadata":{"labels":{"app.kubernetes.io/name":"doops-http","app.kubernetes.io/instance":"courses"}},"spec":{"automountServiceAccountToken":false,"containers":[{"name":"app","image":"repo.example/courses:v1","readinessProbe":{"httpGet":{"path":"/ready","port":"http"}},"ports":[{"name":"http","containerPort":8080,"protocol":"TCP"}],"resources":{"requests":{"cpu":"500m","memory":"512Mi"},"limits":{"cpu":"1","memory":"1Gi"}}}]}}}}`,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if data[r.URL.Path] == "" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, data[r.URL.Path])
	}))
	defer s.Close()
	root := t.TempDir()
	config := fmt.Sprintf(`{"kind":"Config","apiVersion":"v1","clusters":[{"name":"local","cluster":{"server":%q}}],"contexts":[{"name":"local","context":{"cluster":"local","user":"local"}}],"current-context":"local","users":[{"name":"local","user":{}}]}`, s.URL)
	t.Setenv("KUBECONFIG", filepath.Join(root, "config"))
	t.Setenv("HOME", root)
	if err := os.WriteFile(os.Getenv("KUBECONFIG"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	p := candidateInstall()
	cmd, err := p.Command(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"template", p.Name, "../../../skill/agent/image-build/templates/runtime/chart", "--namespace", p.Namespace}
	for i, value := range cmd.Args {
		if value == "--set" || value == "--set-string" {
			args = append(args, value, cmd.Args[i+1])
		}
	}
	out, err := exec.CommandContext(t.Context(), "helm", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %s %v", out, err)
	}
	for _, expected := range []string{"kind: Deployment", "kind: Service", `image: "repo.example/courses:v2"`, `path: "/ready"`, "replicas: 2", `cpu: "500m"`, `memory: "1Gi"`, "targetPort: http"} {
		if !strings.Contains(string(out), expected) {
			t.Fatalf("render missing %s: %s", expected, out)
		}
	}
	if strings.Count(string(out), `name: "`+p.Name+`"`) != 2 || strings.Contains(string(out), "kind: Ingress") {
		t.Fatalf("unexpected ownership: %s", out)
	}
}

func TestBlueGreenActiveReceipt(t *testing.T) {
	q := doAppOperation{Action: "status"}
	o := doAppOrigin{OriginID: "courses"}
	site := doAppSite{Slug: "courses", State: "verified", Revision: 1, GatewaysApplied: 2, GatewaysTotal: 2,
		ActiveNamespace: "teaching", ActiveService: "courses", ActiveUID: "svc-1", ActiveVersion: "v1"}
	check := func(s doAppSite) *doAppProblem {
		raw, err := json.Marshal(doAppReceipt{OriginID: o.OriginID, Revision: 2, State: "ready", Sites: []doAppSite{s}, UpdatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		_, issue := q.receipt(o, raw)
		return issue
	}
	if issue := check(site); issue != nil {
		t.Fatalf("valid active site denied: %v", issue)
	}
	site.ActiveExpiresAt = "2020-01-01T00:00:00.123Z"
	if issue := check(site); issue != nil {
		t.Fatal("expired evidence must remain visible for operator renewal")
	}
	site.ActiveExpiresAt = "not-a-date"
	if check(site) == nil {
		t.Fatal("invalid active expiry accepted")
	}
	site.ActiveExpiresAt = ""
	site.ActiveUID = ""
	if check(site) == nil {
		t.Fatal("partial active site accepted")
	}
	site.ActiveUID = "svc-1"
	site.ActiveNamespace = "../../other"
	if check(site) == nil {
		t.Fatal("invalid namespace accepted")
	}
}

func TestBlueGreenEvidenceBoundToInstall(t *testing.T) {
	p := candidateInstall()
	op := doAppOperation{RequestID: p.RequestID, Version: "v2", Source: &doAppSource{
		Type: "kubernetes", Scheme: "http", Port: 8080, Namespace: p.Namespace, Service: p.Name,
	}}
	args := map[string]any{}
	b, _ := json.Marshal(p)
	if err := json.Unmarshal(b, &args); err != nil {
		t.Fatal(err)
	}
	event := AuditEvent{Session: p.SessionID, CommandSummary: k8sCommandSummary(args, b)}
	if !op.matchesBlueGreenAudit(event) || op.matchesBlueGreenAudit(AuditEvent{Session: p.SessionID, CommandSummary: "doops_k8s get"}) {
		t.Fatal("wrong installation evidence")
	}
	op.Version = "v3"
	if op.matchesBlueGreenAudit(event) {
		t.Fatal("wrong version accepted")
	}
	op.Version = "v2"
	op.RequestID = "req-other"
	if op.matchesBlueGreenAudit(event) {
		t.Fatal("other request accepted")
	}
	op.RequestID = p.RequestID
	op.Source.Namespace = "other"
	if op.matchesBlueGreenAudit(event) {
		t.Fatal("other namespace accepted")
	}
}

func TestBlueGreenRollbackReceipt(t *testing.T) {
	op := doAppOperation{Action: "status"}
	o := doAppOrigin{OriginID: "courses"}
	r := doAppReceipt{OriginID: o.OriginID, Revision: 2, State: "ready", RolledBack: true, UpdatedAt: time.Now(),
		Sites: []doAppSite{{Slug: "courses", Revision: 1, State: "verified", GatewaysTotal: 2, GatewaysApplied: 2,
			ActiveNamespace: "teaching", ActiveService: "courses", ActiveUID: "uid-1", ActiveVersion: "v1"}}}
	read := func() bool {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		body, problem := op.receipt(o, data)
		return problem == nil && body.(doAppReceipt).RolledBack
	}
	if !read() {
		t.Fatal("completed rollback not recognized")
	}
	r.State = "expired"
	if !read() {
		t.Fatal("expired rejected candidate lost the verified rollback")
	}
	r.Sites[0].GatewaysApplied = 1
	if read() {
		t.Fatal("partial sync accepted")
	}
	r.Sites[0].GatewaysApplied = 2
	r.Sites[0].Revision = 2
	if read() {
		t.Fatal("candidate itself accepted as rollback")
	}
}
