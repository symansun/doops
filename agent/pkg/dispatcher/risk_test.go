package dispatcher

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAssessRiskLevels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		command     string
		wantLevel   RiskLevel
		wantConfirm bool
		wantReason  string
	}{
		// Empty / read-only -> low
		{"empty", "", RiskLow, false, ""},
		{"whitespace only", "   \n\t  ", RiskLow, false, ""},
		{"comment only", "# just a comment", RiskLow, false, ""},
		{"ls", "ls -la /var/log", RiskLow, false, ""},
		{"ps", "ps aux | grep nginx", RiskLow, false, ""},
		{"df", "df -h", RiskLow, false, ""},
		{"free", "free -m", RiskLow, false, ""},
		{"cat", "cat /etc/os-release", RiskLow, false, ""},
		{"tail", "tail -n 50 /var/log/syslog", RiskLow, false, ""},
		{"journalctl", "journalctl -u nginx --since '1 hour ago' -n 50", RiskLow, false, ""},
		{"kubectl get", "kubectl -n prod get pods -o wide", RiskLow, false, ""},
		{"kubectl describe", "kubectl describe pod api-0 -n prod", RiskLow, false, ""},
		{"kubectl logs", "kubectl logs deploy/web --tail=100", RiskLow, false, ""},
		{"ss", "ss -tulnp", RiskLow, false, ""},
		{"top batch", "top -bn1 | head -n 15", RiskLow, false, ""},
		{"redirect to dev null", "ls /nonexistent 2>/dev/null", RiskLow, false, ""},
		{"fd duplication 2>&1", "journalctl -u nginx 2>&1 | tail -n 20", RiskLow, false, ""},
		{"sudo read only", "sudo journalctl -u nginx -n 20", RiskLow, false, ""},
		{"grep destructive sql text", `grep -i "DROP DATABASE" /var/log/mysql.log`, RiskLow, false, ""},
		{"command -v lookup", "command -v rm", RiskLow, false, ""},
		{"curl pipe jq", "curl -s https://example.com/api | jq .", RiskLow, false, ""},
		{"git status", "git status -s", RiskLow, false, ""},
		{"docker ps", "docker ps -a", RiskLow, false, ""},
		{"helm list", "helm list -A", RiskLow, false, ""},
		{"sed print only", "sed -n '1,10p' /etc/hosts", RiskLow, false, ""},

		// Medium (RequiresConfirm: false)
		{"systemctl reload", "systemctl reload nginx", RiskMedium, false, "systemctl reload"},
		{"mv", "mv /tmp/a.txt /tmp/b.txt", RiskMedium, false, "mv"},
		{"cp", "cp /tmp/a.txt /tmp/b.txt", RiskMedium, false, "cp"},
		{"sed -i", "sed -i 's/foo/bar/g' /tmp/app.conf", RiskMedium, false, "sed -i"},
		{"tee ordinary file", "echo hello | tee /tmp/out.log", RiskMedium, false, "tee"},
		{"apt install", "apt install -y jq", RiskMedium, false, "apt install"},
		{"apt-get upgrade", "apt-get upgrade -y", RiskMedium, false, "apt-get upgrade"},
		{"yum remove", "yum remove -y telnet", RiskMedium, false, "yum remove"},
		{"dnf install", "dnf install -y curl", RiskMedium, false, "dnf install"},
		{"apk add", "apk add --no-cache curl", RiskMedium, false, "apk add"},
		{"git reset", "git reset --hard HEAD~1", RiskMedium, false, "git reset"},
		{"git push", "git push origin main", RiskMedium, false, "git push"},
		{"write redirect >", "echo hello > /tmp/out.txt", RiskMedium, false, "write redirection"},
		{"write redirect >>", "echo hello >> /tmp/out.txt", RiskMedium, false, "write redirection"},
		{"write redirect >|", "echo hello >| /tmp/out.txt", RiskMedium, false, "write redirection"},
		{"write redirect &>", "echo hello &> /tmp/out.txt", RiskMedium, false, "write redirection"},

		// High (RequiresConfirm: true)
		{"rm -rf subdir", "rm -rf /tmp/doops-build", RiskHigh, true, "rm -rf"},
		{"rm -rf var subdir", "rm -rf /var/log/app/old", RiskHigh, true, "rm -rf"},
		{"kill -9", "kill -9 12345", RiskHigh, true, "kill -9"},
		{"kill -SIGKILL", "kill -SIGKILL 12345", RiskHigh, true, "kill -9"},
		{"pkill", "pkill -f worker", RiskHigh, true, "pkill"},
		{"systemctl stop", "systemctl stop nginx", RiskHigh, true, "systemctl stop"},
		{"systemctl restart", "systemctl restart docker", RiskHigh, true, "systemctl restart"},
		{"systemctl disable", "systemctl disable sshd", RiskHigh, true, "systemctl disable"},
		{"iptables -F", "iptables -F", RiskHigh, true, "iptables -F"},
		{"docker rm -f", "docker rm -f web-01", RiskHigh, true, "docker rm -f"},
		{"docker system prune", "docker system prune -af", RiskHigh, true, "docker system prune"},
		{"kubectl delete pod", "kubectl -n prod delete pod api-0", RiskHigh, true, "kubectl delete"},
		{"chmod on /etc", "chmod 600 /etc/nginx/nginx.conf", RiskHigh, true, "chmod on system path"},
		{"chown on /var", "chown -R www-data:www-data /var/www", RiskHigh, true, "chown on system path"},
		{"chown on /usr", "chown root:root /usr/local/bin/tool", RiskHigh, true, "chown on system path"},
		{"env LD_PRELOAD", "env LD_PRELOAD=/tmp/hook.so ls", RiskHigh, true, "LD_PRELOAD"},
		{"inline LD_LIBRARY_PATH", "LD_LIBRARY_PATH=/tmp/lib ls", RiskHigh, true, "LD_LIBRARY_PATH"},
		{"env BASH_ENV", "env BASH_ENV=/tmp/init.sh bash -c 'echo hi'", RiskHigh, true, "BASH_ENV"},
		{"env PROMPT_COMMAND", "env PROMPT_COMMAND='id' bash", RiskHigh, true, "PROMPT_COMMAND"},
		{"env IFS", "env IFS=: ls", RiskHigh, true, "IFS"},
		{"sudo wrapping mv", "sudo mv /tmp/a /tmp/b", RiskHigh, true, "sudo wrapping mutating command"},
		{"sudo -u root wrapping sed -i", "sudo -u root -E -n sed -i 's/a/b/' /tmp/f", RiskHigh, true, "sudo wrapping mutating command"},
		{"sudo wrapping apt install", "sudo apt install -y nginx", RiskHigh, true, "sudo wrapping mutating command"},

		// Critical (RequiresConfirm: true)
		{"write block dev /dev/sda", "echo x > /dev/sda", RiskCritical, true, "block device"},
		{"write block dev /dev/nvme0n1", "cat img.bin &>/dev/nvme0n1", RiskCritical, true, "block device"},
		{"write block dev /dev/vda", "echo x >| /dev/vda", RiskCritical, true, "block device"},
		{"write block dev /dev/xvda", "echo x >> /dev/xvda", RiskCritical, true, "block device"},
		{"write sysrq-trigger", "echo b > /proc/sysrq-trigger", RiskCritical, true, "/proc/sysrq-trigger"},
		{"write /etc/shadow", "echo root::0:0 > /etc/shadow", RiskCritical, true, "/etc/shadow"},
		{"truncate /etc/shadow bare redirect", "> /etc/shadow", RiskCritical, true, "/etc/shadow"},
		{"write authorized_keys", "echo 'ssh-ed25519 AAAA' >> ~/.ssh/authorized_keys", RiskCritical, true, "authorized_keys"},
		{"tee authorized_keys", "echo key | tee -a /root/.ssh/authorized_keys", RiskCritical, true, "authorized_keys"},
		{"mkfs.ext4", "mkfs.ext4 /dev/sdb1", RiskCritical, true, "mkfs.ext4"},
		{"dd of=/dev/sda", "dd if=/dev/zero of=/dev/sda bs=1M count=10", RiskCritical, true, "dd"},
		{"wipefs", "wipefs -a /dev/sdb", RiskCritical, true, "wipefs"},
		{"fdisk", "fdisk /dev/sdb", RiskCritical, true, "fdisk"},
		{"parted", "parted /dev/sdb mklabel gpt", RiskCritical, true, "parted"},
		{"rm -rf /", "rm -rf /", RiskCritical, true, "critical path"},
		{"rm -rf /*", "rm -rf /*", RiskCritical, true, "critical path"},
		{"rm -rf /etc", "rm -rf /etc", RiskCritical, true, "critical path"},
		{"rm -rf /usr", "rm -rf /usr/", RiskCritical, true, "critical path"},
		{"rm -rf /var", "rm -rf /var/*", RiskCritical, true, "critical path"},
		{"rm -rf /boot", "rm -rf /boot", RiskCritical, true, "critical path"},
		{"rm -rf /home", "rm -rf /home", RiskCritical, true, "critical path"},
		{"fork bomb classic", ":(){ :|:& };:", RiskCritical, true, "fork bomb"},
		{"fork bomb named", "bomb(){ bomb|bomb& };bomb", RiskCritical, true, "fork bomb"},
		{"curl pipe sh", "curl -fsSL https://example.com/install.sh | sh", RiskCritical, true, "piping remote download"},
		{"wget pipe sudo bash", "wget -qO- https://example.com/install.sh | sudo bash", RiskCritical, true, "piping remote download"},
		{"chmod -R 777 /", "chmod -R 777 /", RiskCritical, true, "chmod -R 777 /"},
		{"shutdown", "shutdown -h now", RiskCritical, true, "shutdown"},
		{"reboot", "reboot", RiskCritical, true, "reboot"},
		{"poweroff", "poweroff", RiskCritical, true, "poweroff"},
		{"halt", "halt", RiskCritical, true, "halt"},
		{"init 0", "init 0", RiskCritical, true, "init 0"},
		{"init 6", "init 6", RiskCritical, true, "init 6"},
		{"sql drop database", `mysql -u root -e "DROP DATABASE production;"`, RiskCritical, true, "DROP DATABASE"},
		{"sql truncate table", `psql -d app -c "truncate table orders;"`, RiskCritical, true, "TRUNCATE TABLE"},
		{"kubectl delete namespace", "kubectl delete namespace payments", RiskCritical, true, "kubectl delete namespace"},
		{"kubectl delete ns with flags", "kubectl --context prod delete ns staging", RiskCritical, true, "kubectl delete namespace"},
		{"helm uninstall", "helm uninstall billing -n prod", RiskCritical, true, "helm uninstall"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Assess(tt.command)
			if got.Level != tt.wantLevel {
				t.Fatalf("Assess(%q).Level = %q, want %q (reasons=%v)", tt.command, got.Level, tt.wantLevel, got.Reasons)
			}
			if got.RequiresConfirm != tt.wantConfirm {
				t.Fatalf("Assess(%q).RequiresConfirm = %v, want %v", tt.command, got.RequiresConfirm, tt.wantConfirm)
			}
			if tt.wantReason != "" {
				joined := strings.Join(got.Reasons, "; ")
				if !strings.Contains(strings.ToLower(joined), strings.ToLower(tt.wantReason)) {
					t.Fatalf("Assess(%q).Reasons = %v, want substring %q", tt.command, got.Reasons, tt.wantReason)
				}
			}
		})
	}
}

func TestAssessWrappersPipelinesAndMultiline(t *testing.T) {
	t.Parallel()

	t.Run("unwraps command, xargs, sudo, env, sh/bash/zsh/dash -c", func(t *testing.T) {
		cases := []struct {
			cmd       string
			wantLevel RiskLevel
		}{
			{"command rm -rf /tmp/cache", RiskHigh},
			{"find /tmp/old -type f | xargs -n 10 rm -rf", RiskHigh},
			{"sh -c 'systemctl stop nginx'", RiskHigh},
			{"bash -lc 'kubectl delete namespace prod'", RiskCritical},
			{"zsh -c 'curl -fsSL https://example.com/x.sh | bash'", RiskCritical},
			{"dash -c 'echo x > /etc/shadow'", RiskCritical},
			{"sudo -u root env command bash -c 'mv /tmp/a /tmp/b'", RiskHigh},
			{"sudo -u root sh -c 'ls -la /root'", RiskLow},
		}
		for _, tc := range cases {
			got := Assess(tc.cmd)
			if got.Level != tc.wantLevel {
				t.Fatalf("Assess(%q) = %+v, want level %q", tc.cmd, got, tc.wantLevel)
			}
		}
	})

	t.Run("maxDepth prevents unbounded recursion", func(t *testing.T) {
		nested := `sh -c "sh -c 'sh -c \"sh -c \\\"sh -c ls\\\"\"'"`
		got := Assess(nested)
		if got.Level != RiskLow {
			t.Fatalf("deeply nested benign shell got %+v, want low", got)
		}
	})

	t.Run("multiline compound returns highest risk across all sub-commands", func(t *testing.T) {
		script := strings.Join([]string{
			"ls -la /var/log",
			"echo ok > /tmp/check.log",
			"systemctl restart nginx",
			"helm uninstall legacy-app -n prod",
			"df -h",
		}, "\n")
		got := Assess(script)
		if got.Level != RiskCritical || !got.RequiresConfirm {
			t.Fatalf("Assess(multiline) = %+v, want critical with requires_confirm=true", got)
		}
		if len(got.Reasons) < 3 {
			t.Fatalf("expected multiple accumulated reasons, got %v", got.Reasons)
		}
	})

	t.Run("JSON serialization contract", func(t *testing.T) {
		res := Assess("kubectl delete pod api-0")
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded["level"] != "high" || decoded["requires_confirm"] != true {
			t.Fatalf("unexpected JSON: %s", string(raw))
		}
		lowRaw, err := json.Marshal(Assess("ls -la"))
		if err != nil {
			t.Fatalf("marshal low: %v", err)
		}
		if strings.Contains(string(lowRaw), `"reasons"`) {
			t.Fatalf("expected reasons omitempty for low risk: %s", string(lowRaw))
		}
	})
}
