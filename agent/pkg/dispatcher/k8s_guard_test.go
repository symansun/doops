package dispatcher

import (
	"context"
	"errors"
	"testing"
)

func TestK8SGuardDefaultOpenAndOptInSecretBlock(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")

	// Openness is the default for an authorized target: daily SRE ops, Secret
	// exports, kubeconfig raw views, and token minting are allowed unless the
	// optional guard is explicitly enabled.
	secretAndOps := []string{
		"kubectl get secrets -n oilan",
		"kubectl describe secret/oilan-ai-wildcard-tls -n oilan",
		"kubectl get sa -n oilan -o yaml",
		"kubectl rollout restart deploy/h3-image -n oilan",
		"kubectl scale deploy/api --replicas=3 -n prod",
		"kubectl delete pod stuck-pod -n oilan",
		"kubectl exec -it h3-image-abc -n oilan -- nvidia-smi",
		"helm get values zhiyong-h3-image -n oilan",
		"helm list -A",
		"kubectl get secret db-pass -o yaml",
		"kubectl get secrets -A -o json",
		"kubectl get pods,secrets -n prod -o=yaml",
		"kubectl get secret/h3-api-key -o jsonpath={.data.key}",
		"kubectl get secret db-pass -o custom-columns=DATA:.data",
		"kubectl get secret db-pass -o template --template='{{.data}}'",
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"cat ~/.pgpass",
		"apt-get install -y jq",
	}
	for _, cmd := range secretAndOps {
		if err := Check(cmd); err != nil {
			t.Fatalf("default open policy must allow %q, got %v", cmd, err)
		}
	}
	if _, err := CommandContext(context.Background(), "kubectl", "get", "secret", "db-pass", "-o", "yaml"); err != nil {
		t.Fatalf("CommandContext for kubectl get secret -o yaml must be allowed by default, got %v", err)
	}
	// Root filesystem deletion remains the single default built-in protection.
	if err := Check("rm -rf /"); err == nil {
		t.Fatal("default policy must still block rm -rf /")
	}

	// Enabling deny_k8s_secret_read via DOOPS_ENABLED_GUARDS enforces Secret export blocking.
	t.Setenv(EnabledGuardsEnv, RuleDenyK8SSecretRead)
	blockedSecrets := []string{
		"kubectl get secret db-pass -o yaml",
		"kubectl get secrets -A -o json",
		"kubectl get pods,secrets -n prod -o=yaml",
		"kubectl get secret/h3-api-key -o jsonpath={.data.key}",
		"kubectl get secret db-pass -o custom-columns=DATA:.data",
		"kubectl get secret db-pass -o=custom-columns=DATA:.data",
		"kubectl get secret db-pass -ocustom-columns=DATA:.data",
		"kubectl get secret db-pass -o template --template='{{.data}}'",
		"kubectl get secret db-pass -o template='{{.data}}'",
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"echo ok && kubectl get secrets -A -o yaml | cat",
		"echo $(kubectl get secret db-pass -o yaml)",
		"(kubectl get secrets -n prod -o json)",
		"command kubectl get secret db -o yaml",
		"env FOO=1 kubectl get secrets -o=json",
	}
	for _, cmd := range blockedSecrets {
		err := Check(cmd)
		var be *BlockedError
		if !errors.As(err, &be) || be.Rule != ruleDenyK8SSecretRead {
			t.Fatalf("Check(%q) = %v, want rule %q", cmd, err, ruleDenyK8SSecretRead)
		}
		if rep := ReportedDenial(err.Error()); rep == nil || rep.Rule != ruleDenyK8SSecretRead {
			t.Fatalf("ReportedDenial(%q) = %#v, want %q", err.Error(), rep, ruleDenyK8SSecretRead)
		}
	}
	if _, err := CommandContext(context.Background(), "kubectl", "get", "secret", "db-pass", "-o", "yaml"); err == nil {
		t.Fatal("CommandContext for kubectl get secret -o yaml must be blocked when deny_k8s_secret_read is enabled")
	}
}

func TestK8SGuardSupportsExplicitOptOutOfRootDelete(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, RuleDenyRmRootFilesystem)

	if err := Check("rm -rf /"); err != nil {
		t.Fatalf("explicitly opted-out root delete guard must allow command, got %v", err)
	}
}

func TestK8SGuardOptInReadOnlyModeBlocksMutations(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "1")
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")

	for _, cmd := range []string{
		"kubectl get nodes -o wide",
		"kubectl get secrets -n oilan",
		"kubectl get secret db-pass -o yaml",
		"kubectl describe secret/tls -n oilan",
		"kubectl logs deploy/h3-image -n oilan --tail=100",
		"kubectl rollout status deploy/h3-image -n oilan",
		"helm list -A",
		"helm get values zhiyong-h3-image -n oilan",
	} {
		if err := Check(cmd); err != nil {
			t.Fatalf("Check(%q) in opt-in readonly mode failed: %v", cmd, err)
		}
	}

	for _, cmd := range []string{
		"kubectl delete pod foo -n default",
		"kubectl apply -f manifest.yaml",
		"kubectl scale deploy api --replicas=3",
		"kubectl rollout restart deploy/api -n prod",
		"kubectl create token default -n default",
		"helm upgrade --install app ./chart -n prod",
		"helm uninstall app -n prod",
	} {
		err := Check(cmd)
		var be *BlockedError
		if !errors.As(err, &be) || be.Rule != ruleDenyK8SMutationReadOnly {
			t.Fatalf("Check(%q) in opt-in readonly mode = %v, want %q", cmd, err, ruleDenyK8SMutationReadOnly)
		}
		if rep := ReportedDenial(err.Error()); rep == nil || rep.Rule != ruleDenyK8SMutationReadOnly {
			t.Fatalf("ReportedDenial(%q) = %#v, want %q", err.Error(), rep, ruleDenyK8SMutationReadOnly)
		}
	}
}
