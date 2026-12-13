package dispatcher

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	// K8SReadOnlyEnv enables the strict read-only kubectl/helm verb allowlist.
	K8SReadOnlyEnv = "DOOPS_K8S_READONLY"
	// K8SReadOnlyMarkerFile is written in the session workspace during non-apply
	// interactive ask turns so doops-shell enforces read-only kubectl/helm without
	// restarting the long-lived doagent sidecar.
	K8SReadOnlyMarkerFile = ".doops_readonly_turn"

	ruleDenyK8SSecretRead       = "deny_k8s_secret_read"
	hintDenyK8SSecretRead       = "禁止读取 Secret/ServiceAccount 明文；如需核对配置请检查工作负载 env/secretKeyRef 引用名，或使用受管凭据元数据"
	ruleDenyHelmSecretValues    = "deny_helm_secret_values"
	hintDenyHelmSecretValues    = "禁止读取集群 Helm release 明文 values/manifest；查看修订与状态请用 helm history / helm status，查看配置键名请用 mcp_doops_k8s_read(operation=helm-values)"
	ruleDenyK8SMutationReadOnly = "deny_k8s_mutation_in_readonly"
	hintDenyK8SMutationReadOnly = "当前为只读排查会话，禁止执行变更操作；如需变更请使用 ask --apply 或 doops k8s 受审计入口"
)

var k8sGuardReportedRules = []struct{ name, hint string }{
	{ruleDenyK8SSecretRead, hintDenyK8SSecretRead},
	{ruleDenyHelmSecretValues, hintDenyHelmSecretValues},
	{ruleDenyK8SMutationReadOnly, hintDenyK8SMutationReadOnly},
}

var k8sSensitiveResourceKinds = map[string]bool{
	"secret":                     true,
	"secrets":                    true,
	"serviceaccount":             true,
	"serviceaccounts":            true,
	"sa":                         true,
	"tokenrequest":               true,
	"tokenrequests":              true,
	"certificatesigningrequest":  true,
	"certificatesigningrequests": true,
	"csr":                        true,
}

var kubectlReadOnlyVerbs = map[string]bool{
	"get":           true,
	"describe":      true,
	"logs":          true,
	"top":           true,
	"events":        true,
	"api-resources": true,
	"api-versions":  true,
	"explain":       true,
	"version":       true,
	"cluster-info":  true,
	"diff":          true,
}

var helmReadOnlyVerbs = map[string]bool{
	"list":    true,
	"ls":      true,
	"history": true,
	"status":  true,
	"version": true,
	"show":    true,
	"search":  true,
}

var kubectlGuardValueFlags = map[string]bool{
	"-n": true, "--namespace": true,
	"--context": true, "--cluster": true, "--user": true,
	"--kubeconfig": true, "--as": true, "--as-group": true,
	"-s": true, "--server": true, "--request-timeout": true,
	"-o": true, "--output": true, "-l": true, "--selector": true,
	"-f": true, "--filename": true, "--field-selector": true,
	"-c": true, "--container": true, "--tail": true, "--since": true,
}

var helmGuardValueFlags = map[string]bool{
	"-n": true, "--namespace": true,
	"--kube-context": true, "--kubeconfig": true,
	"--kube-apiserver": true, "--kube-as-user": true,
	"--max": true, "--revision": true, "-o": true, "--output": true,
}

func isK8SReadOnlyMode() bool {
	if strings.TrimSpace(os.Getenv(K8SReadOnlyEnv)) == "1" {
		return true
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		if _, statErr := os.Stat(filepath.Join(cwd, K8SReadOnlyMarkerFile)); statErr == nil {
			return true
		}
	}
	return false
}

func checkK8SCommandGuard(command string, argv []word) *BlockedError {
	if len(argv) == 0 {
		return nil
	}
	tool := strings.ToLower(filepath.Base(argv[0].value))
	args := argv[1:]
	switch tool {
	case "kubectl":
		return checkKubectlGuard(command, args)
	case "helm":
		return checkHelmGuard(command, args)
	default:
		return nil
	}
}

func checkKubectlGuard(command string, args []word) *BlockedError {
	sub, rest := firstSubcommandWithRest(args, kubectlGuardValueFlags)
	subLow := strings.ToLower(sub)

	// Layer 1 (always on): block any Secret / ServiceAccount / Token / raw kubeconfig leak.
	for i := 0; i < len(args); i++ {
		v := strings.ToLower(args[i].value)
		if v == "--raw" || strings.HasPrefix(v, "--raw=") {
			rawTarget := ""
			if strings.HasPrefix(v, "--raw=") {
				rawTarget = strings.TrimPrefix(v, "--raw=")
			} else if i+1 < len(args) {
				rawTarget = strings.ToLower(args[i+1].value)
			}
			if subLow == "config" || containsSensitiveAPIPath(rawTarget) {
				return blockedK8S(ruleDenyK8SSecretRead, hintDenyK8SSecretRead, command, args[i])
			}
		}
	}

	if subLow == "create" {
		ops := operandsSkippingValueFlags(rest, kubectlGuardValueFlags)
		if len(ops) > 0 && strings.ToLower(ops[0]) == "token" {
			return blockedK8S(ruleDenyK8SSecretRead, hintDenyK8SSecretRead, command, rest[0])
		}
	}

	// Check resource operands for secret / serviceaccount kinds (including comma lists & kind/name).
	if subLow == "get" || subLow == "describe" || subLow == "edit" || subLow == "patch" || subLow == "delete" || subLow == "logs" {
		for _, w := range rest {
			if w.flag || strings.HasPrefix(w.value, "-") {
				continue
			}
			if mentionsSensitiveK8SKind(w.value) {
				return blockedK8S(ruleDenyK8SSecretRead, hintDenyK8SSecretRead, command, w)
			}
		}
	}

	// Layer 2 (read-only ask turns): strict verb allowlist.
	if !isK8SReadOnlyMode() {
		return nil
	}
	if subLow == "" || kubectlReadOnlyVerbs[subLow] {
		return nil
	}
	ops := operandsSkippingValueFlags(rest, kubectlGuardValueFlags)
	sub2 := ""
	if len(ops) > 0 {
		sub2 = strings.ToLower(ops[0])
	}
	if subLow == "rollout" && (sub2 == "status" || sub2 == "history") {
		return nil
	}
	if subLow == "auth" && (sub2 == "can-i" || sub2 == "whoami") {
		return nil
	}
	anchor := word{value: sub, raw: sub}
	if len(args) > 0 {
		anchor = args[0]
	}
	return blockedK8S(ruleDenyK8SMutationReadOnly, hintDenyK8SMutationReadOnly, command, anchor)
}

func checkHelmGuard(command string, args []word) *BlockedError {
	sub, rest := firstSubcommandWithRest(args, helmGuardValueFlags)
	subLow := strings.ToLower(sub)
	ops := operandsSkippingValueFlags(rest, helmGuardValueFlags)
	sub2 := ""
	if len(ops) > 0 {
		sub2 = strings.ToLower(ops[0])
	}

	// Layer 1 (always on): block helm get values/manifest/all/notes plaintext leaks.
	if subLow == "get" && (sub2 == "values" || sub2 == "manifest" || sub2 == "all" || sub2 == "notes" || sub2 == "") {
		anchor := word{value: sub, raw: sub}
		if len(args) > 0 {
			anchor = args[0]
		}
		return blockedK8S(ruleDenyHelmSecretValues, hintDenyHelmSecretValues, command, anchor)
	}

	// Layer 2 (read-only ask turns): strict verb allowlist.
	if !isK8SReadOnlyMode() {
		return nil
	}
	if subLow == "" || helmReadOnlyVerbs[subLow] {
		return nil
	}
	if subLow == "repo" && sub2 == "list" {
		return nil
	}
	anchor := word{value: sub, raw: sub}
	if len(args) > 0 {
		anchor = args[0]
	}
	return blockedK8S(ruleDenyK8SMutationReadOnly, hintDenyK8SMutationReadOnly, command, anchor)
}

func mentionsSensitiveK8SKind(operand string) bool {
	for _, part := range strings.Split(strings.ToLower(strings.TrimSpace(operand)), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			part = part[:idx]
		}
		if idx := strings.IndexByte(part, '.'); idx >= 0 {
			part = part[:idx]
		}
		if k8sSensitiveResourceKinds[part] {
			return true
		}
	}
	return false
}

func containsSensitiveAPIPath(path string) bool {
	p := strings.ToLower(strings.TrimSpace(path))
	return strings.Contains(p, "/secrets") ||
		strings.Contains(p, "/serviceaccounts") ||
		strings.Contains(p, "/token") ||
		strings.Contains(p, "/certificatesigningrequests")
}

func blockedK8S(ruleName, hint, command string, anchor word) *BlockedError {
	matched := ""
	if anchor.offset >= 0 && anchor.offset < len(command) {
		end := min(anchor.offset+max(len(anchor.raw), 1), len(command))
		matched = matchedExcerpt(command, [2]int{anchor.offset, end})
	}
	return &BlockedError{Rule: ruleName, Hint: hint, Matched: matched}
}
