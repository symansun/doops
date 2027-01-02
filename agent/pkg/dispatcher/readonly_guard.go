package dispatcher

import (
	"fmt"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	RuleDenyReadOnlyAskMutation = "deny_readonly_ask_mutation"
	hintDenyReadOnlyAskMutation = "当前为只读诊断会话（未启用 --apply），禁止执行变更、提权、写文件或非白名单命令；如需执行变更请显式传入 --apply"
)

var readOnlyAskReportedRules = []struct{ name, hint string }{
	{RuleDenyReadOnlyAskMutation, hintDenyReadOnlyAskMutation},
}

// readOnlySimpleCommands are diagnostic/inspection utilities that do not mutate
// host state when invoked without write redirections (special flags like sed -i
// or find -delete/-exec are checked separately).
var readOnlySimpleCommands = map[string]bool{
	"ls": true, "ll": true, "dir": true, "stat": true, "file": true, "tree": true,
	"cat": true, "tac": true, "nl": true, "head": true, "tail": true, "less": true, "more": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true,
	"awk": true, "gawk": true, "mawk": true, "sed": true,
	"cut": true, "sort": true, "uniq": true, "wc": true, "tr": true, "paste": true,
	"column": true, "fmt": true, "fold": true, "rev": true, "jq": true, "yq": true,
	"find": true, "locate": true,
	"ps": true, "pgrep": true, "pidof": true, "top": true, "free": true,
	"vmstat": true, "iostat": true, "mpstat": true, "sar": true, "uptime": true,
	"uname": true, "hostname": true, "id": true, "whoami": true, "who": true, "w": true, "last": true,
	"df": true, "du": true, "lsblk": true, "blkid": true, "findmnt": true, "mount": true,
	"lsof": true, "ss": true, "netstat": true, "ip": true, "ifconfig": true, "route": true, "arp": true,
	"dig": true, "nslookup": true, "host": true, "ping": true, "traceroute": true, "tracepath": true, "mtr": true,
	"journalctl": true, "dmesg": true,
	"date": true, "cal": true, "env": true, "printenv": true,
	"echo": true, "printf": true, "true": true, "false": true,
	"test": true, "[": true, "[[": true, "pwd": true, "dirname": true, "basename": true,
	"realpath": true, "readlink": true, "which": true, "type": true,
	"nproc": true, "lscpu": true, "lspci": true, "lsusb": true, "lsmod": true,
	"md5sum": true, "sha256sum": true, "sha1sum": true, "cksum": true, "diff": true, "cmp": true,
	"nginx": true, "openresty": true, "apachectl": true, "httpd": true,
	"openssl": true, "sysctl": true, "hostnamectl": true, "timedatectl": true,
	"service": true, "supervisorctl": true, "crontab": true, "nc": true,
	"kubectl": true, "helm": true, "docker": true, "nerdctl": true, "podman": true, "crictl": true,
	"systemctl": true, "git": true, "curl": true,
	"sh": true, "bash": true, "dash": true, "ash": true, "zsh": true,
	"timeout": true, "nice": true, "command": true, "xargs": true,
}

var readOnlyDockerSubcommands = map[string]bool{
	"ps": true, "logs": true, "inspect": true, "stats": true, "images": true,
	"info": true, "version": true, "top": true, "port": true, "events": true,
	"pods": true, "containers": true,
}

var readOnlySystemctlSubcommands = map[string]bool{
	"status": true, "is-active": true, "is-enabled": true, "is-failed": true,
	"list-units": true, "list-unit-files": true, "list-timers": true,
	"list-sockets": true, "show": true, "cat": true, "list-dependencies": true,
}

var readOnlyGitSubcommands = map[string]bool{
	"status": true, "log": true, "diff": true, "show": true, "branch": true,
	"rev-parse": true, "ls-files": true, "ls-tree": true, "tag": true,
	"describe": true, "remote": true,
}

// CheckReadOnlyShell enforces a strict AST-level read-only gate for non-apply
// diagnostic sessions (mcp_doops_readonly_exec and non-apply ssh_exec).
func CheckReadOnlyShell(command string) error {
	return checkReadOnlyShellDepth(command, 0)
}

// CheckReadOnlyArgv validates an explicit argv vector under the same read-only gate.
func CheckReadOnlyArgv(argv []string) error {
	if len(argv) == 0 {
		return readOnlyBlocked("empty command", "")
	}
	if EffectiveGuardPolicy().Enabled(RuleDenyCredFileRead) {
		if blockedFile, blocked := InspectShellCredentialFileRead("", argv); blocked {
			return &BlockedError{Rule: RuleDenyCredFileRead, Hint: hintDenyCredFileRead, Matched: blockedFile}
		}
	}
	return checkReadOnlyArgvDepth(argv, strings.Join(argv, " "), 0)
}

func checkReadOnlyShellDepth(command string, depth int) error {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return readOnlyBlocked("empty command", "")
	}
	if depth > 4 {
		return readOnlyBlocked("nested shell depth exceeded", trimmed)
	}
	policy := EffectiveGuardPolicy()
	if policy.Enabled(RuleDenyCredFileRead) {
		if denied := checkCredentialFileReadGuard(trimmed); denied != nil {
			return denied
		}
	}
	if denied := checkK8SShellASTWithPolicy(trimmed, GuardPolicy{
		RuleDenyK8SMutationReadOnly: true,
		RuleDenyK8SSecretRead:       policy.Enabled(RuleDenyK8SSecretRead),
	}); denied != nil {
		return denied
	}
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	prog, err := parser.Parse(strings.NewReader(trimmed), "")
	if err != nil {
		return readOnlyBlocked("unparseable shell syntax", trimmed)
	}

	var denied *BlockedError
	syntax.Walk(prog, func(node syntax.Node) bool {
		if denied != nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.Redirect:
			if isWriteRedirectOp(n.Op) {
				target := strings.TrimSpace(credWordLiteralText(n.Word))
				if target != "/dev/null" {
					denied = readOnlyBlocked("output redirection to "+target, trimmed)
					return false
				}
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			argv := make([]string, 0, len(n.Args))
			for _, w := range n.Args {
				lit := credWordLiteralText(w)
				if lit != "" {
					argv = append(argv, lit)
				}
			}
			if len(argv) == 0 {
				return true
			}
			if err := checkReadOnlyArgvDepth(argv, trimmed, depth); err != nil {
				if be, ok := err.(*BlockedError); ok {
					denied = be
				} else {
					denied = readOnlyBlocked(err.Error(), trimmed)
				}
				return false
			}
		}
		return true
	})
	if denied != nil {
		return denied
	}
	if risk := Assess(trimmed); riskRank(risk.Level) >= riskRank(RiskMedium) {
		return readOnlyBlocked("risk="+string(risk.Level), trimmed)
	}
	return nil
}

func isWriteRedirectOp(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return true
	default:
		return false
	}
}

func checkReadOnlyArgvDepth(argv []string, rawCommand string, depth int) error {
	if len(argv) == 0 {
		return nil
	}
	idx := 0
	for idx < len(argv) {
		first := strings.ToLower(filepath.Base(argv[idx]))
		if first == "sudo" || first == "su" || first == "doas" {
			return readOnlyBlocked("privilege escalation ("+first+")", rawCommand)
		}
		if first == "env" {
			idx++
			for idx < len(argv) && (strings.HasPrefix(argv[idx], "-") || strings.Contains(argv[idx], "=")) {
				idx++
			}
			if idx >= len(argv) {
				// Bare `env` with no command is read-only.
				return nil
			}
			continue
		}
		if first == "timeout" {
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				idx++
			}
			if idx < len(argv) {
				idx++ // duration
			}
			continue
		}
		if first == "nice" {
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				flag := argv[idx]
				idx++
				if flag == "-n" && idx < len(argv) {
					idx++
				}
			}
			continue
		}
		if first == "command" {
			if idx+1 < len(argv) && (argv[idx+1] == "-v" || argv[idx+1] == "-V") {
				return nil
			}
			idx++
			for idx < len(argv) && strings.HasPrefix(argv[idx], "-") {
				idx++
			}
			continue
		}
		if strings.Contains(argv[idx], "=") && !strings.HasPrefix(argv[idx], "-") {
			idx++
			continue
		}
		break
	}
	if idx >= len(argv) {
		return nil
	}

	tool := strings.ToLower(filepath.Base(argv[idx]))
	rest := argv[idx+1:]
	if !readOnlySimpleCommands[tool] {
		return readOnlyBlocked(fmt.Sprintf("command %q is not allowed in read-only mode", tool), rawCommand)
	}

	switch tool {
	case "sh", "bash", "dash", "ash", "zsh":
		for i := 0; i < len(rest); i++ {
			if (rest[i] == "-c" || rest[i] == "-lc" || rest[i] == "-ec") && i+1 < len(rest) {
				return checkReadOnlyShellDepth(rest[i+1], depth+1)
			}
		}
		return readOnlyBlocked("shell invocation without -c script", rawCommand)
	case "kubectl", "helm":
		words := commandWords(argv[idx:])
		if denied := checkK8SCommandGuardWithPolicy(rawCommand, words, GuardPolicy{
			RuleDenyK8SMutationReadOnly: true,
			RuleDenyK8SSecretRead:       EffectiveGuardPolicy().Enabled(RuleDenyK8SSecretRead),
		}); denied != nil {
			return denied
		}
		return nil
	case "docker", "nerdctl", "podman", "crictl":
		return checkReadOnlyContainerCLI(tool, rest, rawCommand)
	case "systemctl":
		return checkReadOnlySystemctl(rest, rawCommand)
	case "service":
		if len(rest) >= 2 && strings.ToLower(rest[1]) == "status" {
			return nil
		}
		if len(rest) == 1 && rest[0] == "--status-all" {
			return nil
		}
		return readOnlyBlocked("service mutation", rawCommand)
	case "supervisorctl":
		if len(rest) >= 1 && strings.ToLower(rest[0]) == "status" {
			return nil
		}
		return readOnlyBlocked("supervisorctl mutation", rawCommand)
	case "git":
		return checkReadOnlyGit(rest, rawCommand)
	case "curl":
		return checkReadOnlyCurl(rest, rawCommand)
	case "sed":
		for _, a := range rest {
			if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
				return readOnlyBlocked("sed in-place edit", rawCommand)
			}
		}
	case "find":
		for _, a := range rest {
			low := strings.ToLower(a)
			switch low {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				return readOnlyBlocked("find "+low, rawCommand)
			}
		}
	case "mount":
		if len(rest) > 0 {
			for _, a := range rest {
				if !strings.HasPrefix(a, "-") {
					return readOnlyBlocked("mount mutation", rawCommand)
				}
			}
		}
	case "ip":
		return checkReadOnlyIP(rest, rawCommand)
	case "ifconfig":
		if len(rest) > 1 {
			return readOnlyBlocked("ifconfig mutation", rawCommand)
		}
	case "sysctl":
		for _, a := range rest {
			if a == "-w" || a == "--write" || a == "-p" || a == "--load" || strings.Contains(a, "=") {
				return readOnlyBlocked("sysctl write", rawCommand)
			}
		}
	case "crontab":
		if len(rest) == 0 || rest[0] != "-l" {
			return readOnlyBlocked("crontab mutation", rawCommand)
		}
	case "nginx", "openresty":
		for _, a := range rest {
			if a == "-s" || a == "reload" || a == "stop" || a == "quit" {
				return readOnlyBlocked(tool+" signal/mutation", rawCommand)
			}
		}
	case "apachectl", "httpd":
		for _, a := range rest {
			low := strings.ToLower(a)
			if low == "start" || low == "stop" || low == "restart" || low == "graceful" || low == "reload" || low == "-k" {
				return readOnlyBlocked(tool+" mutation", rawCommand)
			}
		}
	case "openssl":
		if len(rest) == 0 {
			return readOnlyBlocked("openssl without subcommand", rawCommand)
		}
		sub := strings.ToLower(rest[0])
		if sub != "x509" && sub != "s_client" && sub != "version" && sub != "crl" && sub != "verify" {
			return readOnlyBlocked("openssl "+sub, rawCommand)
		}
	case "hostnamectl", "timedatectl":
		if len(rest) > 0 && strings.ToLower(rest[0]) != "status" {
			return readOnlyBlocked(tool+" mutation", rawCommand)
		}
	case "nc":
		hasZero := false
		for _, a := range rest {
			if a == "-z" || (strings.HasPrefix(a, "-") && strings.Contains(a, "z")) {
				hasZero = true
			}
			if a == "-e" || a == "-c" || a == "-l" {
				return readOnlyBlocked("nc "+a, rawCommand)
			}
		}
		if !hasZero {
			return readOnlyBlocked("nc without -z probe", rawCommand)
		}
	case "xargs":
		i := 0
		for i < len(rest) && strings.HasPrefix(rest[i], "-") {
			f := rest[i]
			i++
			if (f == "-n" || f == "-I" || f == "-L" || f == "-P" || f == "-d" || f == "-s") && i < len(rest) {
				i++
			}
		}
		if i < len(rest) {
			return checkReadOnlyArgvDepth(rest[i:], rawCommand, depth+1)
		}
	}
	return nil
}

func checkReadOnlyContainerCLI(tool string, rest []string, raw string) error {
	var ops []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if strings.HasPrefix(a, "-") {
			if (a == "-H" || a == "--host" || a == "--context" || a == "-n" || a == "--namespace") && i+1 < len(rest) {
				i++
			}
			continue
		}
		ops = append(ops, strings.ToLower(a))
	}
	if len(ops) == 0 {
		return nil
	}
	sub := ops[0]
	if readOnlyDockerSubcommands[sub] {
		return nil
	}
	if (sub == "network" || sub == "volume" || sub == "image" || sub == "container") && len(ops) >= 2 {
		if ops[1] == "ls" || ops[1] == "list" || ops[1] == "inspect" {
			return nil
		}
	}
	if sub == "compose" && len(ops) >= 2 {
		if ops[1] == "ps" || ops[1] == "logs" || ops[1] == "config" || ops[1] == "images" || ops[1] == "ls" {
			return nil
		}
	}
	return readOnlyBlocked(tool+" "+sub, raw)
}

func checkReadOnlySystemctl(rest []string, raw string) error {
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			continue
		}
		sub := strings.ToLower(a)
		if readOnlySystemctlSubcommands[sub] {
			return nil
		}
		return readOnlyBlocked("systemctl "+sub, raw)
	}
	return nil
}

func checkReadOnlyGit(rest []string, raw string) error {
	sub := ""
	subIdx := -1
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if strings.HasPrefix(a, "-") {
			if (a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree") && i+1 < len(rest) {
				i++
			}
			continue
		}
		sub = strings.ToLower(a)
		subIdx = i
		break
	}
	if sub == "" {
		return nil
	}
	if !readOnlyGitSubcommands[sub] {
		return readOnlyBlocked("git "+sub, raw)
	}
	tail := rest[subIdx+1:]
	if sub == "branch" || sub == "tag" {
		for _, a := range tail {
			if a == "-d" || a == "-D" || a == "-m" || a == "-M" || a == "-c" || a == "-f" || a == "--delete" || a == "--move" {
				return readOnlyBlocked("git "+sub+" "+a, raw)
			}
		}
	}
	if sub == "remote" {
		for _, a := range tail {
			if !strings.HasPrefix(a, "-") {
				low := strings.ToLower(a)
				if low != "show" && low != "get-url" {
					return readOnlyBlocked("git remote "+low, raw)
				}
			}
		}
	}
	return nil
}

func checkReadOnlyCurl(rest []string, raw string) error {
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		low := strings.ToLower(a)
		switch {
		case a == "-X" || a == "--request":
			if i+1 < len(rest) {
				method := strings.ToUpper(strings.TrimSpace(rest[i+1]))
				if method != "GET" && method != "HEAD" && method != "OPTIONS" {
					return readOnlyBlocked("curl -X "+method, raw)
				}
				i++
			}
		case strings.HasPrefix(a, "-X") && len(a) > 2:
			method := strings.ToUpper(strings.TrimSpace(a[2:]))
			if method != "GET" && method != "HEAD" && method != "OPTIONS" {
				return readOnlyBlocked("curl "+a, raw)
			}
		case a == "-d" || a == "-F" || a == "-T" || a == "-o" || a == "-O" ||
			strings.HasPrefix(low, "--data") || low == "--form" || low == "--upload-file" ||
			low == "--output" || low == "--remote-name" || low == "--json" ||
			strings.HasPrefix(a, "-o") && len(a) > 2:
			return readOnlyBlocked("curl "+a, raw)
		}
	}
	return nil
}

func checkReadOnlyIP(rest []string, raw string) error {
	var ops []string
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			continue
		}
		ops = append(ops, strings.ToLower(a))
	}
	if len(ops) == 0 {
		return nil
	}
	obj := ops[0]
	switch obj {
	case "a", "addr", "address", "r", "route", "l", "link", "n", "neigh", "neighbour", "rule":
		if len(ops) == 1 || ops[1] == "show" || ops[1] == "list" || ops[1] == "ls" || ops[1] == "get" {
			return nil
		}
	}
	return readOnlyBlocked("ip "+strings.Join(ops, " "), raw)
}

func readOnlyBlocked(detail, command string) *BlockedError {
	matched := detail
	if len(matched) > MatchedLimit {
		matched = matched[:MatchedLimit]
	}
	if matched == "" && command != "" {
		matched = matchedExcerpt(command, [2]int{0, min(len(command), 32)})
	}
	return &BlockedError{
		Rule:    RuleDenyReadOnlyAskMutation,
		Hint:    hintDenyReadOnlyAskMutation,
		Matched: matched,
	}
}
