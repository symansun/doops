package dispatcher

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestK8SGuardAlwaysBlocksSecretsAndHelmPlaintext(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	blocked := []struct {
		cmd  string
		rule string
	}{
		{"kubectl get secret db-pass -o yaml", ruleDenyK8SSecretRead},
		{"kubectl get secrets -A", ruleDenyK8SSecretRead},
		{"kubectl get pods,secrets -n prod", ruleDenyK8SSecretRead},
		{"kubectl -n oilan describe secret/h3-api-key", ruleDenyK8SSecretRead},
		{"kubectl get secrets.v1 -n default", ruleDenyK8SSecretRead},
		{"kubectl get sa default -o json", ruleDenyK8SSecretRead},
		{"kubectl create token default -n default", ruleDenyK8SSecretRead},
		{"kubectl get --raw /api/v1/namespaces/default/secrets", ruleDenyK8SSecretRead},
		{"kubectl get --raw=/api/v1/secrets", ruleDenyK8SSecretRead},
		{"kubectl config view --raw", ruleDenyK8SSecretRead},
		{"echo ok && kubectl get secrets -A | cat", ruleDenyK8SSecretRead},
		{"helm get values zhiyong -n oilan", ruleDenyHelmSecretValues},
		{"helm get manifest zhiyong -n oilan", ruleDenyHelmSecretValues},
		{"helm get all zhiyong -n oilan", ruleDenyHelmSecretValues},
		{"helm get notes zhiyong -n oilan", ruleDenyHelmSecretValues},
	}
	for _, tc := range blocked {
		err := Check(tc.cmd)
		var be *BlockedError
		if !errors.As(err, &be) || be.Rule != tc.rule {
			t.Fatalf("Check(%q) = %v, want rule %q", tc.cmd, err, tc.rule)
		}
		if rep := ReportedDenial(err.Error()); rep == nil || rep.Rule != tc.rule {
			t.Fatalf("ReportedDenial(%q) = %#v, want %q", err.Error(), rep, tc.rule)
		}
	}
}

func TestK8SGuardReadOnlyModeBlocksMutationsAndAllowsReadOps(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "1")

	allowed := []string{
		"kubectl get nodes -o wide",
		"kubectl get pods -A -o wide | grep -v Running",
		"kubectl describe node 192.168.0.26",
		"kubectl logs deploy/h3-image -n oilan --tail=100",
		"kubectl top pods -n oilan",
		"kubectl events -n oilan",
		"kubectl rollout status deploy/h3-image -n oilan",
		"kubectl rollout history deploy/h3-image -n oilan",
		"kubectl auth can-i get pods",
		"kubectl auth whoami -o json",
		"helm list -A -o json",
		"helm history zhiyong-h3-image -n oilan",
		"helm status zhiyong-h3-image -n oilan",
		"helm show chart ./chart",
		"helm repo list",
	}
	for _, cmd := range allowed {
		if err := Check(cmd); err != nil {
			t.Fatalf("Check(%q) in readonly mode unexpectedly failed: %v", cmd, err)
		}
	}

	blocked := []string{
		"kubectl delete pod foo -n default",
		"kubectl apply -f manifest.yaml",
		"kubectl patch deploy api -p '{}'",
		"kubectl scale deploy api --replicas=3",
		"kubectl exec -it pod-1 -- sh",
		"kubectl port-forward pod-1 8080:80",
		"kubectl rollout restart deploy/api -n prod",
		"kubectl drain node-1",
		"helm upgrade --install app ./chart -n prod",
		"helm uninstall app -n prod",
		"helm rollback app 1 -n prod",
	}
	for _, cmd := range blocked {
		err := Check(cmd)
		var be *BlockedError
		if !errors.As(err, &be) || be.Rule != ruleDenyK8SMutationReadOnly {
			t.Fatalf("Check(%q) in readonly mode = %v, want %q", cmd, err, ruleDenyK8SMutationReadOnly)
		}
	}
}

func TestK8SGuardWorkspaceMarkerActivatesReadOnlyMode(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	dir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	// Without marker: mutation allowed by dispatcher (apply mode).
	if err := Check("kubectl scale deploy api --replicas=2"); err != nil {
		t.Fatalf("without marker, expected scale allowed, got %v", err)
	}
	// With marker: mutation blocked.
	if err := os.WriteFile(filepath.Join(dir, K8SReadOnlyMarkerFile), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Check("kubectl scale deploy api --replicas=2")
	var be *BlockedError
	if !errors.As(err, &be) || be.Rule != ruleDenyK8SMutationReadOnly {
		t.Fatalf("with marker, expected %q, got %v", ruleDenyK8SMutationReadOnly, err)
	}
}
