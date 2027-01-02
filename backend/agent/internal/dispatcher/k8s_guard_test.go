package dispatcher

import (
	"context"
	"errors"
	"testing"
)

func TestK8SGuardAllowsNormalOpsAndBlocksSecretsByDefault(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")

	// Normal daily SRE operations remain allowed under the default opt-out baseline.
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
			t.Fatalf("normal SRE command %q must not be blocked by default, got %v", cmd, err)
		}
	}

	// Secret payload export (including custom-columns / template), root rm, and
	// credential file reads are blocked by default unless explicitly opted out.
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
		t.Fatal("CommandContext for kubectl get secret -o yaml must be blocked by default")
	}
}

func TestK8SGuardSupportsExplicitOptOut(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "")
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, RuleDenyK8SSecretRead+","+RuleDenyRmRootFilesystem+","+RuleDenyCredFileRead)

	// Explicit opt-out restores open execution for opted-out rules.
	for _, cmd := range []string{
		"kubectl get secret db-pass -o yaml",
		"kubectl get secret db-pass -o custom-columns=DATA:.data",
		"kubectl get secrets -A -o json",
		"kubectl get secret/h3-api-key -o jsonpath={.data.key}",
		"kubectl get --raw /api/v1/namespaces/default/secrets",
		"kubectl config view --raw",
		"kubectl create token default -n default",
		"rm -rf /",
		"cat ~/.pgpass",
		"apt-get install -y jq",
	} {
		if err := Check(cmd); err != nil {
			t.Fatalf("opted-out policy must allow %q, got %v", cmd, err)
		}
	}
}

func TestK8SGuardOptInReadOnlyModeBlocksMutations(t *testing.T) {
	t.Setenv(K8SReadOnlyEnv, "1")
	t.Setenv(DisabledGuardsEnv, RuleDenyK8SSecretRead)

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
