package dispatcher

import (
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	// K8SReadOnlyEnv enables an opt-in strict read-only kubectl/helm verb allowlist
	// (used by automated read-only inspection jobs; never forced on interactive ops).
	K8SReadOnlyEnv = "DOOPS_K8S_READONLY"

	ruleDenyK8SSecretRead       = "deny_k8s_secret_read"
	hintDenyK8SSecretRead       = "禁止导出 Secret 原始明文或签发/导出原始凭据；查看 Secret 名称/键名请用 kubectl get secrets 或 kubectl describe secret/<name>（不含 -o yaml/json）"
	ruleDenyK8SMutationReadOnly = "deny_k8s_mutation_in_readonly"
	hintDenyK8SMutationReadOnly = "当前任务显式启用了只读模式（DOOPS_K8S_READONLY=1），禁止执行变更操作"
)

var k8sGuardReportedRules = []struct{ name, hint string }{
	{ruleDenyK8SSecretRead, hintDenyK8SSecretRead},
	{ruleDenyK8SMutationReadOnly, hintDenyK8SMutationReadOnly},
}

var k8sSecretKinds = map[string]bool{
	"secret":  true,
	"secrets": true,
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
	"get":     true,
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
	return strings.TrimSpace(os.Getenv(K8SReadOnlyEnv)) == "1"
}

// checkK8SShellAST walks the POSIX shell AST using mvdan.cc/sh/v3/syntax
// (the same parser pattern used by Google gke-labs/kubectl-ai) so nested
// command substitutions $(...), subshells (...), and command/env wrappers are
// inspected with real shell syntax fidelity.
func checkK8SShellASTWithPolicy(command string, policy GuardPolicy) *BlockedError {
	parser := syntax.NewParser()
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return nil // fallback to splitSimpleCommands + regex layers in Check
	}
	var denied *BlockedError
	syntax.Walk(file, func(node syntax.Node) bool {
		if denied != nil {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		argv := extractCallExprWords(call)
		if len(argv) == 0 {
			return true
		}
		if err := checkK8SCommandGuardWithPolicy(command, argv, policy); err != nil {
			denied = err
			return false
		}
		return true
	})
	return denied
}

func extractCallExprWords(call *syntax.CallExpr) []word {
	rawWords := make([]word, 0, len(call.Args))
	for _, arg := range call.Args {
		lit := astWordLiteral(arg)
		if lit == "" {
			continue
		}
		off := int(arg.Pos().Offset())
		rawWords = append(rawWords, word{
			value:  lit,
			raw:    lit,
			offset: off,
			flag:   strings.HasPrefix(lit, "-") && lit != "-",
		})
	}
	// Strip transparent shell wrappers (command, env, sudo, exec, timeout) + VAR=val prefixes.
	for len(rawWords) > 0 {
		first := strings.ToLower(filepath.Base(rawWords[0].value))
		switch first {
		case "command", "sudo", "exec":
			rawWords = rawWords[1:]
			for len(rawWords) > 0 && strings.HasPrefix(rawWords[0].value, "-") {
				rawWords = rawWords[1:]
			}
		case "env":
			rawWords = rawWords[1:]
			for len(rawWords) > 0 && (strings.HasPrefix(rawWords[0].value, "-") || strings.Contains(rawWords[0].value, "=")) {
				rawWords = rawWords[1:]
			}
		default:
			if strings.Contains(rawWords[0].value, "=") && !strings.HasPrefix(rawWords[0].value, "-") {
				rawWords = rawWords[1:]
				continue
			}
			return rawWords
		}
	}
	return rawWords
}

func astWordLiteral(w *syntax.Word) string {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				if lit, ok := inner.(*syntax.Lit); ok {
					b.WriteString(lit.Value)
				}
			}
		}
	}
	return b.String()
}

func checkK8SCommandGuardWithPolicy(command string, argv []word, policy GuardPolicy) *BlockedError {
	if len(argv) == 0 {
		return nil
	}
	tool := strings.ToLower(filepath.Base(argv[0].value))
	args := argv[1:]
	switch tool {
	case "kubectl":
		return checkKubectlGuardWithPolicy(command, args, policy)
	case "helm":
		return checkHelmGuardWithPolicy(command, args, policy)
	default:
		return nil
	}
}

func checkKubectlGuardWithPolicy(command string, args []word, policy GuardPolicy) *BlockedError {
	sub, rest := firstSubcommandWithRest(args, kubectlGuardValueFlags)
	subLow := strings.ToLower(sub)

	if policy.Enabled(RuleDenyK8SSecretRead) {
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

		// Only block `kubectl get secret(s)` when explicitly exporting data payloads (-o yaml/json/jsonpath/go-template).
		if subLow == "get" && hasSecretDataExportFlag(rest) {
			for _, w := range rest {
				if w.flag || strings.HasPrefix(w.value, "-") {
					continue
				}
				if mentionsSecretKind(w.value) {
					return blockedK8S(ruleDenyK8SSecretRead, hintDenyK8SSecretRead, command, w)
				}
			}
		}
	}

	if !policy.Enabled(RuleDenyK8SMutationReadOnly) {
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

func checkHelmGuardWithPolicy(command string, args []word, policy GuardPolicy) *BlockedError {
	if !policy.Enabled(RuleDenyK8SMutationReadOnly) {
		return nil
	}
	sub, rest := firstSubcommandWithRest(args, helmGuardValueFlags)
	subLow := strings.ToLower(sub)
	if subLow == "" || helmReadOnlyVerbs[subLow] {
		return nil
	}
	ops := operandsSkippingValueFlags(rest, helmGuardValueFlags)
	sub2 := ""
	if len(ops) > 0 {
		sub2 = strings.ToLower(ops[0])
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

func hasSecretDataExportFlag(args []word) bool {
	for i := 0; i < len(args); i++ {
		v := strings.ToLower(args[i].value)
		var outFmt string
		switch {
		case v == "--template" || strings.HasPrefix(v, "--template="):
			return true
		case v == "-o" || v == "--output":
			if i+1 < len(args) {
				outFmt = strings.ToLower(args[i+1].value)
			}
		case strings.HasPrefix(v, "-o="):
			outFmt = strings.TrimPrefix(v, "-o=")
		case strings.HasPrefix(v, "--output="):
			outFmt = strings.TrimPrefix(v, "--output=")
		case strings.HasPrefix(v, "-o") && len(v) > 2:
			outFmt = v[2:]
		}
		if outFmt == "" {
			continue
		}
		if outFmt == "yaml" || outFmt == "json" || outFmt == "template" ||
			strings.HasPrefix(outFmt, "jsonpath") ||
			strings.HasPrefix(outFmt, "go-template") ||
			strings.HasPrefix(outFmt, "template=") ||
			strings.HasPrefix(outFmt, "templatefile=") ||
			strings.HasPrefix(outFmt, "custom-columns") {
			return true
		}
	}
	return false
}

func mentionsSecretKind(operand string) bool {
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
		if k8sSecretKinds[part] {
			return true
		}
	}
	return false
}

func containsSensitiveAPIPath(path string) bool {
	p := strings.ToLower(strings.TrimSpace(path))
	return strings.Contains(p, "/secrets") || strings.Contains(p, "/token")
}

func blockedK8S(ruleName, hint, command string, anchor word) *BlockedError {
	matched := ""
	if anchor.offset >= 0 && anchor.offset < len(command) {
		end := min(anchor.offset+max(len(anchor.raw), 1), len(command))
		matched = matchedExcerpt(command, [2]int{anchor.offset, end})
	}
	return &BlockedError{Rule: ruleName, Hint: hint, Matched: matched}
}
