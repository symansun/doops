package dispatcher

import (
	"context"
	"errors"
	"testing"
)

func TestK8SGuardAllowsSecretAndNormalOpsByDefault(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")

	// Openness is the default for an authorized target: neither normal SRE
	// operations nor Secret/kubeconfig/token kubectl commands may be blocked.
	allowed := []string{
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
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"echo ok && kubectl get secrets -A -o yaml | cat",
		"echo $(kubectl get secret db-pass -o yaml)",
		"(kubectl get secrets -n prod -o json)",
		"command kubectl get secret db -o yaml",
		"env FOO=1 kubectl get secrets -o=json",
	}
	for _, cmd := range allowed {
		if err := Check(cmd); err != nil {
			t.Fatalf("authorized command %q must not be blocked by default, got %v", cmd, err)
		}
	}
	if _, err := CommandContext(context.Background(), "kubectl", "get", "secret", "db-pass", "-o", "yaml"); err != nil {
		t.Fatalf("CommandContext for kubectl get secret -o yaml must not be blocked by default, got %v", err)
	}
}

func TestK8SGuardDefaultsOpenAndBlocksWhenEnabled(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	t.Setenv(EnabledGuardsEnv, "")

	// By default ALL built-in guard rules are OFF (allow) until the administrator enables them.
	for _, cmd := range []string{
		"kubectl get secret db-pass -o yaml",
		"kubectl get secrets -A -o json",
		"kubectl get secret/h3-api-key -o jsonpath={.data.key}",
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"rm -rf /",
		"apt-get install -y jq",
	} {
		if err := Check(cmd); err != nil {
			t.Fatalf("default open policy must allow %q, got %v", cmd, err)
		}
	}

	t.Setenv(EnabledGuardsEnv, RuleDenyK8SSecretRead)

	// Normal daily SRE operations MUST NOT be blocked even when deny_k8s_secret_read is enabled!
	allowed := []string{
		"kubectl get secrets -n oilan",
		"kubectl describe secret/oilan-ai-wildcard-tls -n oilan",
		"kubectl get sa -n oilan -o yaml",
		"kubectl rollout restart deploy/h3-image -n oilan",
		"kubectl scale deploy/api --replicas=3 -n prod",
		"kubectl delete pod stuck-pod -n oilan",
		"kubectl exec -it h3-image-abc -n oilan -- nvidia-smi",
		"helm get values zhiyong-h3-image -n oilan",
		"helm list -A",
	}
	for _, cmd := range allowed {
		if err := Check(cmd); err != nil {
			t.Fatalf("normal SRE command %q must not be blocked, got %v", cmd, err)
		}
	}

	// Only raw Secret data export / raw kubeconfig key dump / SA token minting are blocked.
	blocked := []string{
		"kubectl get secret db-pass -o yaml",
		"kubectl get secrets -A -o json",
		"kubectl get pods,secrets -n prod -o=yaml",
		"kubectl get secret/h3-api-key -o jsonpath={.data.key}",
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"echo ok && kubectl get secrets -A -o yaml | cat",
		// Nested AST shapes caught via mvdan.cc/sh/v3/syntax (inspired by gke-labs/kubectl-ai):
		"echo $(kubectl get secret db-pass -o yaml)",
		"(kubectl get secrets -n prod -o json)",
		"command kubectl get secret db -o yaml",
		"env FOO=1 kubectl get secrets -o=json",
	}
	for _, cmd := range blocked {
		err := Check(cmd)
		var be *BlockedError
		if !errors.As(err, &be) || be.Rule != ruleDenyK8SSecretRead {
			t.Fatalf("Check(%q) = %v, want rule %q", cmd, err, ruleDenyK8SSecretRead)
		}
		if rep := ReportedDenial(err.Error()); rep == nil || rep.Rule != ruleDenyK8SSecretRead {
			t.Fatalf("ReportedDenial(%q) = %#v, want %q", err.Error(), rep, ruleDenyK8SSecretRead)
		}
	}
}

func TestK8SGuardOptInReadOnlyModeBlocksMutations(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "1")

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
