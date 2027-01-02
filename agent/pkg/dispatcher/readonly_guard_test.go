package dispatcher

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckReadOnlyShellAllowsRoutineDiagnostics(t *testing.T) {
	allowed := []string{
		"kubectl get pods -A",
		"kubectl describe pod/api-0 -n prod",
		"kubectl logs deploy/api --tail=100",
		"ps aux | grep nginx | head -n 20",
		"df -h && free -m",
		"ss -tulpn",
		"journalctl -u nginx -n 50 --no-pager",
		"nginx -T",
		"helm list -A",
		"helm status app -n prod",
		"docker ps -a",
		"docker logs --tail 50 web",
		"systemctl status nginx",
		"git status",
		"git log -n 5",
		"curl -sI https://example.com/healthz",
		"find /var/log -maxdepth 2 -name '*.log'",
		"cat /etc/nginx/nginx.conf | grep server_name",
		"uname -a; uptime; hostname",
	}
	for _, cmd := range allowed {
		if err := CheckReadOnlyShell(cmd); err != nil {
			t.Errorf("expected read-only command %q to be allowed, got: %v", cmd, err)
		}
	}
}

func TestCheckReadOnlyShellBlocksMutationsAndEscapes(t *testing.T) {
	blocked := []struct {
		name string
		cmd  string
	}{
		{"redirect-write", "echo hi > /tmp/pwn"},
		{"redirect-append", "echo hi >> /tmp/pwn"},
		{"tee-write", "cat /etc/hosts | tee /tmp/copy"},
		{"sudo", "sudo ls /root"},
		{"su", "su - root -c id"},
		{"rm", "rm -rf /tmp/testdir"},
		{"chmod", "chmod 600 /tmp/a"},
		{"mv", "mv /tmp/a /tmp/b"},
		{"cp", "cp /tmp/a /tmp/b"},
		{"touch", "touch /tmp/newfile"},
		{"kubectl-apply", "kubectl apply -f deploy.yaml"},
		{"kubectl-delete", "kubectl delete pod api-0"},
		{"kubectl-exec", "kubectl exec -it api-0 -- sh"},
		{"helm-upgrade", "helm upgrade --install app ./chart"},
		{"docker-rm", "docker rm -f web"},
		{"docker-exec", "docker exec web sh -c id"},
		{"systemctl-restart", "systemctl restart nginx"},
		{"curl-post", "curl -X POST https://api.example.com/items"},
		{"curl-data", "curl -d 'a=1' https://api.example.com/items"},
		{"curl-output-file", "curl -o /tmp/bin https://example.com/bin"},
		{"python-escape", "python3 -c 'import os; os.remove(\"/tmp/a\")'"},
		{"bash-escape", "bash -c 'echo hi > /tmp/x'"},
		{"find-delete", "find /tmp -name '*.tmp' -delete"},
		{"find-exec", "find /tmp -exec rm {} +"},
		{"sed-inplace", "sed -i 's/a/b/g' /tmp/conf"},
		{"git-commit", "git commit -m test"},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckReadOnlyShell(tc.cmd)
			if err == nil {
				t.Fatalf("expected CheckReadOnlyShell(%q) to block, got nil", tc.cmd)
			}
			var blockedErr *BlockedError
			if !errors.As(err, &blockedErr) {
				t.Fatalf("expected *BlockedError for %q, got %T: %v", tc.cmd, err, err)
			}
		})
	}

	// Secret and credential file reads are open by default in read-only mode
	// and blocked only when their guards are explicitly enabled.
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")
	optInReadOnly := []string{
		"kubectl get secret db -o yaml",
		"kubectl get secret db -o custom-columns=D:.data",
		"cat ~/.pgpass",
		"head -n 5 /etc/shadow",
	}
	for _, cmd := range optInReadOnly {
		if err := CheckReadOnlyShell(cmd); err != nil {
			t.Fatalf("default open CheckReadOnlyShell(%q) must allow read, got %v", cmd, err)
		}
	}
	t.Setenv(EnabledGuardsEnv, RuleDenyK8SSecretRead+","+RuleDenyCredFileRead)
	for _, cmd := range optInReadOnly {
		if err := CheckReadOnlyShell(cmd); err == nil {
			t.Fatalf("expected opt-in CheckReadOnlyShell(%q) to block, got nil", cmd)
		}
	}
}

func TestCheckReadOnlyArgvBlocksAndAllows(t *testing.T) {
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")
	if err := CheckReadOnlyArgv([]string{"kubectl", "get", "pods", "-A"}); err != nil {
		t.Fatalf("expected kubectl get pods argv allowed, got %v", err)
	}
	if err := CheckReadOnlyArgv([]string{"cat", "/etc/shadow"}); err != nil {
		t.Fatalf("expected default open CheckReadOnlyArgv to allow cat /etc/shadow, got %v", err)
	}
	for _, argv := range [][]string{
		{"sudo", "ls"},
		{"rm", "-f", "/tmp/a"},
		{"kubectl", "delete", "pod", "api-0"},
		{"python3", "-c", "print(1)"},
	} {
		if err := CheckReadOnlyArgv(argv); err == nil {
			t.Fatalf("expected CheckReadOnlyArgv(%v) to block, got nil", argv)
		}
	}
	t.Setenv(EnabledGuardsEnv, RuleDenyCredFileRead)
	if err := CheckReadOnlyArgv([]string{"cat", "/etc/shadow"}); err == nil {
		t.Fatal("expected opt-in deny_credential_file_read to block CheckReadOnlyArgv(cat /etc/shadow)")
	}
}

func TestCredentialFileReadGuardDefaultOpenAndOptIn(t *testing.T) {
	t.Setenv(EnabledGuardsEnv, "")
	t.Setenv(DisabledGuardsEnv, "")
	defaults := DefaultGuardPolicy()
	if !defaults[RuleDenyRmRootFilesystem] {
		t.Fatalf("expected %s enabled by default in DefaultGuardPolicy()", RuleDenyRmRootFilesystem)
	}
	for _, rule := range []string{RuleDenyK8SSecretRead, RuleDenyCredFileRead, RuleAgentSelfInstallConfirm, RuleDenyK8SMutationReadOnly} {
		if defaults[rule] {
			t.Fatalf("expected %s disabled by default in open mode", rule)
		}
	}

	credCmds := []string{
		"cat ~/.pgpass",
		"head -n 1 /etc/shadow",
		"cat ~/.ssh/id_rsa",
		"grep -i pass ~/.my.cnf",
	}
	for _, cmd := range credCmds {
		if err := Check(cmd); err != nil {
			t.Fatalf("default open policy must allow %q, got %v", cmd, err)
		}
	}

	// Explicit opt-in via GuardPolicy map or DOOPS_ENABLED_GUARDS blocks credential file reads.
	t.Setenv(EnabledGuardsEnv, RuleDenyCredFileRead)
	for _, cmd := range credCmds {
		err := Check(cmd)
		if err == nil || !strings.Contains(err.Error(), RuleDenyCredFileRead) {
			t.Fatalf("expected opt-in %s to block %q, got %v", RuleDenyCredFileRead, cmd, err)
		}
	}
	if err := CheckWithPolicy("cat ~/.pgpass", GuardPolicy{RuleDenyCredFileRead: false}); err != nil {
		t.Fatalf("expected GuardPolicy override to allow cat ~/.pgpass, got %v", err)
	}
	t.Setenv(DisabledGuardsEnv, RuleDenyCredFileRead)
	if err := Check("cat ~/.pgpass"); err != nil {
		t.Fatalf("expected DOOPS_DISABLED_GUARDS to override DOOPS_ENABLED_GUARDS, got %v", err)
	}
}

func TestK8SSecretExportFlagsCoverTemplateAndCustomColumns(t *testing.T) {
	t.Setenv(EnabledGuardsEnv, RuleDenyK8SSecretRead)
	t.Setenv(DisabledGuardsEnv, "")
	blocked := []string{
		"kubectl get secret db-pass -o custom-columns=DATA:.data",
		"kubectl get secret db-pass -o custom-columns-file=cols.txt",
		"kubectl get secret db-pass -o template={{.data}}",
		"kubectl get secret db-pass -o templatefile=tpl.tmpl",
		"kubectl get secret db-pass --template={{.data}}",
		"kubectl get secret db-pass -o go-template={{.data}}",
	}
	for _, cmd := range blocked {
		err := Check(cmd)
		if err == nil || !strings.Contains(err.Error(), RuleDenyK8SSecretRead) {
			t.Fatalf("expected %q blocked by %s when enabled, got %v", cmd, RuleDenyK8SSecretRead, err)
		}
	}
	for _, okCmd := range []string{"kubectl get secrets -A", "kubectl describe secret/db-pass -n prod"} {
		if err := Check(okCmd); err != nil {
			t.Fatalf("expected metadata-only command %q allowed, got %v", okCmd, err)
		}
	}
}
