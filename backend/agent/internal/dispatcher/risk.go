package dispatcher

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// RiskLevel classifies the operational impact of a shell command without
// changing Check's hard-deny contract.
type RiskLevel string

const (
	RiskLow      RiskLevel = "low"
	RiskMedium   RiskLevel = "medium"
	RiskHigh     RiskLevel = "high"
	RiskCritical RiskLevel = "critical"
)

// RiskAssessment is the structured output of Assess.
type RiskAssessment struct {
	Level           RiskLevel `json:"level"`
	Reasons         []string  `json:"reasons,omitempty"`
	RequiresConfirm bool      `json:"requires_confirm"`
}

const maxRiskUnwrapDepth = 4

var (
	dangerousEnvVars = map[string]bool{
		"LD_PRELOAD":      true,
		"LD_LIBRARY_PATH": true,
		"BASH_ENV":        true,
		"PROMPT_COMMAND":  true,
		"IFS":             true,
	}

	sqlDestructivePattern = regexp.MustCompile(`(?i)\b(drop\s+database|truncate\s+table)\b`)
	envAssignmentPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

func riskRank(level RiskLevel) int {
	switch level {
	case RiskCritical:
		return 3
	case RiskHigh:
		return 2
	case RiskMedium:
		return 1
	default:
		return 0
	}
}

type riskAccumulator struct {
	level   RiskLevel
	reasons []string
	seen    map[string]struct{}
}

func newRiskAccumulator() *riskAccumulator {
	return &riskAccumulator{
		level: RiskLow,
		seen:  make(map[string]struct{}),
	}
}

func (a *riskAccumulator) add(level RiskLevel, reason string) {
	if riskRank(level) > riskRank(a.level) {
		a.level = level
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	if _, ok := a.seen[reason]; ok {
		return
	}
	a.seen[reason] = struct{}{}
	a.reasons = append(a.reasons, reason)
}

func (a *riskAccumulator) merge(other *riskAccumulator) {
	if other == nil {
		return
	}
	if riskRank(other.level) > riskRank(a.level) {
		a.level = other.level
	}
	for _, r := range other.reasons {
		if _, ok := a.seen[r]; ok {
			continue
		}
		a.seen[r] = struct{}{}
		a.reasons = append(a.reasons, r)
	}
}

func (a *riskAccumulator) build() RiskAssessment {
	level := a.level
	if level == "" {
		level = RiskLow
	}
	return RiskAssessment{
		Level:           level,
		Reasons:         a.reasons,
		RequiresConfirm: level == RiskHigh || level == RiskCritical,
	}
}

// Assess performs incremental, deterministic risk classification on a shell
// command string. It never blocks execution and never alters Check behavior.
func Assess(command string) RiskAssessment {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return RiskAssessment{Level: RiskLow, RequiresConfirm: false}
	}
	acc := newRiskAccumulator()
	assessText(trimmed, 0, false, acc)
	return acc.build()
}

func assessText(text string, depth int, wrappedBySudo bool, acc *riskAccumulator) {
	if looksLikeForkBomb(text) {
		acc.add(RiskCritical, "fork bomb pattern detected")
	}

	cmds := splitRiskCommands(text)
	if len(cmds) == 0 {
		return
	}

	pipelineHasDownloader := false
	for _, cmd := range cmds {
		sub := newRiskAccumulator()

		for _, target := range cmd.writeTargets {
			assessWriteTarget(target, sub)
		}

		tool, remaining, sudoHere := unwrapCommandWords(cmd.words, depth, sub)
		effectiveSudo := wrappedBySudo || sudoHere

		if tool != "" {
			if isShellBinary(tool) {
				if pipelineHasDownloader {
					sub.add(RiskCritical, fmt.Sprintf("piping remote download into %s", tool))
				}
				if script, ok := extractShellDashCScript(remaining); ok && depth < maxRiskUnwrapDepth {
					assessText(script, depth+1, effectiveSudo, sub)
				}
			}
			assessSimpleTool(tool, remaining, sub)
		}

		if effectiveSudo && sub.level == RiskMedium {
			sub.add(RiskHigh, "sudo wrapping mutating command")
		}

		acc.merge(sub)

		if cmd.pipedToNext {
			if tool == "curl" || tool == "wget" {
				pipelineHasDownloader = true
			}
		} else {
			pipelineHasDownloader = false
		}
	}
}

// unwrapCommandWords strips leading env assignments and transparent command
// wrappers (sudo, env, command, xargs) up to maxRiskUnwrapDepth, recording
// dangerous environment overrides along the way.
func unwrapCommandWords(words []word, depth int, acc *riskAccumulator) (tool string, args []word, sawSudo bool) {
	cur := words
	for step := depth; step <= maxRiskUnwrapDepth && len(cur) > 0; {
		// Consume inline shell environment assignments (e.g., LD_PRELOAD=/x.so cmd).
		for len(cur) > 0 && isEnvAssignment(cur[0].value) {
			checkDangerousEnvAssignment(cur[0].value, acc)
			cur = cur[1:]
		}
		if len(cur) == 0 {
			return "", nil, sawSudo
		}

		base := baseToolName(cur[0].value)
		if step == maxRiskUnwrapDepth {
			return base, cur[1:], sawSudo
		}

		switch base {
		case "sudo":
			sawSudo = true
			next, ok := unwrapSudo(cur[1:], acc)
			if !ok || len(next) == 0 {
				return base, cur[1:], sawSudo
			}
			cur = next
			step++
		case "env":
			next, ok := unwrapEnv(cur[1:], acc)
			if !ok || len(next) == 0 {
				return base, cur[1:], sawSudo
			}
			cur = next
			step++
		case "command":
			next, lookupOnly := unwrapCommandBuiltin(cur[1:])
			if lookupOnly || len(next) == 0 {
				return base, cur[1:], sawSudo
			}
			cur = next
			step++
		case "xargs":
			next := unwrapXargs(cur[1:])
			if len(next) == 0 {
				return base, cur[1:], sawSudo
			}
			cur = next
			step++
		default:
			return base, cur[1:], sawSudo
		}
	}
	if len(cur) == 0 {
		return "", nil, sawSudo
	}
	return baseToolName(cur[0].value), cur[1:], sawSudo
}

func unwrapSudo(args []word, acc *riskAccumulator) ([]word, bool) {
	valueFlags := map[string]bool{
		"-u": true, "-g": true, "-C": true, "-D": true, "-R": true,
		"-T": true, "-U": true, "-h": true, "-p": true, "-r": true, "-t": true,
		"--user": true, "--group": true, "--close-from": true, "--chdir": true,
		"--chroot": true, "--command-timeout": true, "--other-user": true,
		"--host": true, "--prompt": true, "--role": true, "--type": true,
	}
	i := 0
	for i < len(args) {
		val := args[i].value
		if val == "--" {
			i++
			break
		}
		if isEnvAssignment(val) {
			checkDangerousEnvAssignment(val, acc)
			i++
			continue
		}
		if !isOption(val) {
			break
		}
		if strings.HasPrefix(val, "--") {
			if strings.Contains(val, "=") {
				i++
				continue
			}
			if valueFlags[val] && i+1 < len(args) {
				i += 2
				continue
			}
			i++
			continue
		}
		if valueFlags[val] && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	for i < len(args) && isEnvAssignment(args[i].value) {
		checkDangerousEnvAssignment(args[i].value, acc)
		i++
	}
	if i >= len(args) {
		return nil, false
	}
	return args[i:], true
}

func unwrapEnv(args []word, acc *riskAccumulator) ([]word, bool) {
	valueFlags := map[string]bool{
		"-u": true, "--unset": true,
		"-C": true, "--chdir": true,
		"-S": true, "--split-string": true,
	}
	i := 0
	for i < len(args) {
		val := args[i].value
		if val == "--" || val == "-" {
			i++
			continue
		}
		if isEnvAssignment(val) {
			checkDangerousEnvAssignment(val, acc)
			i++
			continue
		}
		if !isOption(val) {
			break
		}
		if strings.HasPrefix(val, "--") {
			if strings.Contains(val, "=") {
				i++
				continue
			}
			if valueFlags[val] && i+1 < len(args) {
				i += 2
				continue
			}
			i++
			continue
		}
		if valueFlags[val] && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	for i < len(args) && isEnvAssignment(args[i].value) {
		checkDangerousEnvAssignment(args[i].value, acc)
		i++
	}
	if i >= len(args) {
		return nil, false
	}
	return args[i:], true
}

func unwrapCommandBuiltin(args []word) ([]word, bool) {
	i := 0
	for i < len(args) {
		val := args[i].value
		if val == "--" {
			i++
			break
		}
		if !isOption(val) {
			break
		}
		if strings.ContainsAny(val[1:], "vV") {
			return nil, true
		}
		i++
	}
	if i >= len(args) {
		return nil, false
	}
	return args[i:], false
}

func unwrapXargs(args []word) []word {
	valueFlags := map[string]bool{
		"-I": true, "-L": true, "-n": true, "-P": true, "-s": true,
		"-d": true, "-E": true, "-a": true, "-J": true,
		"--replace": true, "--max-lines": true, "--max-args": true,
		"--max-procs": true, "--max-chars": true, "--delimiter": true,
		"--eof": true, "--arg-file": true,
	}
	i := 0
	for i < len(args) {
		val := args[i].value
		if val == "--" {
			i++
			break
		}
		if !isOption(val) {
			break
		}
		if strings.HasPrefix(val, "--") {
			if strings.Contains(val, "=") {
				i++
				continue
			}
			if valueFlags[val] && i+1 < len(args) {
				i += 2
				continue
			}
			i++
			continue
		}
		if valueFlags[val] && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

func extractShellDashCScript(args []word) (string, bool) {
	for i := 0; i < len(args); i++ {
		val := args[i].value
		if val == "--" {
			return "", false
		}
		if val == "-o" || val == "+o" {
			i++
			continue
		}
		if val == "-c" {
			if i+1 < len(args) {
				return args[i+1].value, true
			}
			return "", false
		}
		if len(val) > 1 && val[0] == '-' && val[1] != '-' && strings.ContainsRune(val[1:], 'c') {
			if i+1 < len(args) {
				return args[i+1].value, true
			}
			return "", false
		}
		if !isOption(val) && !strings.HasPrefix(val, "+") {
			return "", false
		}
	}
	return "", false
}

func isEnvAssignment(val string) bool {
	return envAssignmentPattern.MatchString(val)
}

func checkDangerousEnvAssignment(val string, acc *riskAccumulator) {
	key, _, ok := strings.Cut(val, "=")
	if !ok {
		return
	}
	if dangerousEnvVars[key] {
		acc.add(RiskHigh, fmt.Sprintf("dangerous environment override (%s)", key))
	}
}

func baseToolName(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	base := filepath.Base(cleaned)
	if base == "." || base == "/" {
		return ""
	}
	return strings.ToLower(base)
}

func isShellBinary(tool string) bool {
	switch tool {
	case "sh", "bash", "zsh", "dash", "ash", "ksh":
		return true
	default:
		return false
	}
}

func assessWriteTarget(target string, acc *riskAccumulator) {
	cleaned := strings.TrimSpace(target)
	if cleaned == "" {
		return
	}
	norm := normalizePath(cleaned)
	if isHarmlessDeviceSink(norm) {
		return
	}
	if reason, critical := criticalWriteTargetReason(cleaned, norm); critical {
		acc.add(RiskCritical, reason)
		return
	}
	acc.add(RiskMedium, fmt.Sprintf("write redirection to %s", cleaned))
}

func isHarmlessDeviceSink(norm string) bool {
	switch norm {
	case "/dev/null", "/dev/stdout", "/dev/stderr":
		return true
	}
	return strings.HasPrefix(norm, "/dev/fd/")
}

func isBlockDevicePath(norm string) bool {
	prefixes := []string{
		"/dev/sd",
		"/dev/nvme",
		"/dev/vd",
		"/dev/xvd",
		"/dev/hd",
		"/dev/mmcblk",
		"/dev/mapper/",
		"/dev/disk/",
		"/dev/md",
		"/dev/loop",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(norm, prefix) {
			return true
		}
	}
	return false
}

func criticalWriteTargetReason(raw, norm string) (string, bool) {
	if isBlockDevicePath(norm) {
		return fmt.Sprintf("writing to block device (%s)", raw), true
	}
	if norm == "/proc/sysrq-trigger" {
		return "writing to /proc/sysrq-trigger", true
	}
	if norm == "/etc/shadow" {
		return "writing to /etc/shadow", true
	}
	if filepath.Base(norm) == "authorized_keys" || strings.HasSuffix(raw, "/authorized_keys") || raw == "authorized_keys" {
		return fmt.Sprintf("writing to SSH authorized_keys (%s)", raw), true
	}
	return "", false
}

func assessSimpleTool(tool string, args []word, acc *riskAccumulator) {
	// Check for destructive SQL clauses in non-search CLI invocations.
	if !isReadOnlyTextSearchTool(tool) {
		for _, w := range args {
			if m := sqlDestructivePattern.FindString(w.value); m != "" {
				acc.add(RiskCritical, fmt.Sprintf("destructive SQL statement (%s)", strings.ToUpper(strings.Join(strings.Fields(m), " "))))
				break
			}
		}
	}

	switch {
	case tool == "mkfs" || strings.HasPrefix(tool, "mkfs.") || tool == "mke2fs":
		acc.add(RiskCritical, fmt.Sprintf("destructive filesystem format (%s)", tool))
		return
	case tool == "wipefs" || tool == "fdisk" || tool == "parted" || tool == "sfdisk" || tool == "gdisk" || tool == "sgdisk" || tool == "mkswap":
		acc.add(RiskCritical, fmt.Sprintf("destructive disk partitioning/wipe (%s)", tool))
		return
	case tool == "shutdown" || tool == "reboot" || tool == "poweroff" || tool == "halt":
		acc.add(RiskCritical, fmt.Sprintf("system power state change (%s)", tool))
		return
	case tool == "init" || tool == "telinit":
		for _, op := range nonOptionOperands(args) {
			if op == "0" || op == "6" {
				acc.add(RiskCritical, fmt.Sprintf("system power state change (%s %s)", tool, op))
				return
			}
		}
	case tool == "dd":
		assessDD(args, acc)
		return
	case tool == "rm":
		assessRM(args, acc)
		return
	case tool == "chmod":
		assessChmod(args, acc)
		return
	case tool == "chown":
		assessChown(args, acc)
		return
	case tool == "kill":
		assessKill(args, acc)
		return
	case tool == "pkill" || tool == "killall":
		acc.add(RiskHigh, fmt.Sprintf("process termination (%s)", tool))
		return
	case tool == "systemctl":
		assessSystemctl(args, acc)
		return
	case tool == "service":
		assessService(args, acc)
		return
	case tool == "iptables" || tool == "ip6tables":
		assessIPTables(tool, args, acc)
		return
	case tool == "nft":
		for _, op := range nonOptionOperands(args) {
			if strings.EqualFold(op, "flush") {
				acc.add(RiskHigh, "firewall rules flush (nft flush)")
				return
			}
		}
	case tool == "docker" || tool == "podman" || tool == "nerdctl":
		assessContainerCLI(tool, args, acc)
		return
	case tool == "kubectl":
		assessKubectl(args, acc)
		return
	case tool == "helm":
		assessHelm(args, acc)
		return
	case tool == "sed":
		if hasSedInPlaceFlag(args) {
			acc.add(RiskMedium, "in-place file edit (sed -i)")
		}
		return
	case tool == "tee":
		assessTee(args, acc)
		return
	case tool == "mv" || tool == "cp":
		assessMoveOrCopy(tool, args, acc)
		return
	case tool == "apt" || tool == "apt-get" || tool == "yum" || tool == "dnf" || tool == "apk":
		assessPackageManager(tool, args, acc)
		return
	case tool == "git":
		assessGit(args, acc)
		return
	case tool == "find":
		for _, w := range args {
			if w.value == "-delete" {
				acc.add(RiskHigh, "recursive file deletion (find -delete)")
				return
			}
		}
		return
	}
}

func isReadOnlyTextSearchTool(tool string) bool {
	switch tool {
	case "grep", "egrep", "fgrep", "rg", "ag", "ack":
		return true
	default:
		return false
	}
}

func nonOptionOperands(args []word) []string {
	var ops []string
	terminated := false
	for _, w := range args {
		if !terminated && w.value == "--" {
			terminated = true
			continue
		}
		if !terminated && isOption(w.value) {
			continue
		}
		ops = append(ops, w.value)
	}
	return ops
}

func assessDD(args []word, acc *riskAccumulator) {
	for _, w := range args {
		if !strings.HasPrefix(w.value, "of=") {
			continue
		}
		target := strings.TrimPrefix(w.value, "of=")
		norm := normalizePath(target)
		if isHarmlessDeviceSink(norm) {
			continue
		}
		if reason, critical := criticalWriteTargetReason(target, norm); critical {
			acc.add(RiskCritical, fmt.Sprintf("dd %s", reason))
			return
		}
		if strings.HasPrefix(norm, "/dev/") {
			acc.add(RiskCritical, fmt.Sprintf("dd writing to device (%s)", target))
			return
		}
		acc.add(RiskMedium, fmt.Sprintf("dd writing to file (%s)", target))
		return
	}
}

func assessRM(args []word, acc *riskAccumulator) {
	recursive := false
	force := false
	terminated := false
	var operands []string

	for _, w := range args {
		if !terminated && w.value == "--" {
			terminated = true
			continue
		}
		if !terminated && isOption(w.value) {
			switch w.value {
			case "--recursive":
				recursive = true
			case "--force":
				force = true
			default:
				if !strings.HasPrefix(w.value, "--") {
					if strings.ContainsAny(w.value[1:], "rR") {
						recursive = true
					}
					if strings.ContainsRune(w.value[1:], 'f') {
						force = true
					}
				}
			}
			continue
		}
		operands = append(operands, w.value)
	}

	for _, op := range operands {
		norm := normalizePath(op)
		if isCriticalRMTarget(norm) {
			acc.add(RiskCritical, fmt.Sprintf("destructive deletion of critical path (%s)", op))
			return
		}
		if reason, critical := criticalWriteTargetReason(op, norm); critical {
			acc.add(RiskCritical, reason)
			return
		}
	}

	if recursive && force {
		acc.add(RiskHigh, "recursive forced removal (rm -rf)")
		return
	}
	if recursive {
		acc.add(RiskHigh, "recursive removal (rm -r)")
		return
	}
	if len(operands) > 0 {
		acc.add(RiskMedium, "file removal (rm)")
	}
}

func isCriticalRMTarget(norm string) bool {
	switch norm {
	case "/", "/*",
		"/etc", "/etc/*",
		"/usr", "/usr/*",
		"/var", "/var/*",
		"/boot", "/boot/*",
		"/home", "/home/*",
		"/bin", "/bin/*",
		"/sbin", "/sbin/*",
		"/lib", "/lib/*",
		"/lib64", "/lib64/*",
		"/root", "/root/*":
		return true
	default:
		return false
	}
}

func assessChmod(args []word, acc *riskAccumulator) {
	recursive := false
	terminated := false
	var operands []string

	for _, w := range args {
		if !terminated && w.value == "--" {
			terminated = true
			continue
		}
		if !terminated && isOption(w.value) {
			if w.value == "--recursive" || (!strings.HasPrefix(w.value, "--") && strings.ContainsRune(w.value[1:], 'R')) {
				recursive = true
			}
			continue
		}
		operands = append(operands, w.value)
	}
	if len(operands) < 2 {
		return
	}
	mode := operands[0]
	paths := operands[1:]

	isWorldWritable := mode == "777" || mode == "0777" || mode == "a+rwx" || mode == "ugo+rwx" || mode == "a=rwx"
	for _, p := range paths {
		norm := normalizePath(p)
		if recursive && isWorldWritable && (norm == "/" || norm == "/*") {
			acc.add(RiskCritical, "recursive world-writable permissions on / (chmod -R 777 /)")
			return
		}
	}
	for _, p := range paths {
		norm := normalizePath(p)
		if isSensitiveSystemPath(norm) {
			acc.add(RiskHigh, fmt.Sprintf("chmod on system path (%s)", p))
			return
		}
	}
	acc.add(RiskMedium, "permission modification (chmod)")
}

func assessChown(args []word, acc *riskAccumulator) {
	operands := nonOptionOperands(args)
	if len(operands) < 2 {
		return
	}
	for _, p := range operands[1:] {
		norm := normalizePath(p)
		if isSensitiveSystemPath(norm) {
			acc.add(RiskHigh, fmt.Sprintf("chown on system path (%s)", p))
			return
		}
	}
	acc.add(RiskMedium, "ownership modification (chown)")
}

func isSensitiveSystemPath(norm string) bool {
	if norm == "/" || norm == "/*" {
		return true
	}
	for _, prefix := range []string{"/etc", "/usr", "/var", "/boot", "/bin", "/sbin", "/lib", "/lib64"} {
		if pathUnder(norm, prefix) {
			return true
		}
	}
	return false
}

func assessKill(args []word, acc *riskAccumulator) {
	sigKill := false
	for i := 0; i < len(args); i++ {
		val := strings.ToUpper(args[i].value)
		switch val {
		case "-9", "-KILL", "-SIGKILL":
			sigKill = true
		case "-S", "--SIGNAL":
			if i+1 < len(args) {
				sig := strings.ToUpper(args[i+1].value)
				if sig == "9" || sig == "KILL" || sig == "SIGKILL" {
					sigKill = true
				}
				i++
			}
		default:
			if strings.HasPrefix(val, "--SIGNAL=") {
				sig := strings.TrimPrefix(val, "--SIGNAL=")
				if sig == "9" || sig == "KILL" || sig == "SIGKILL" {
					sigKill = true
				}
			}
		}
	}
	if sigKill {
		acc.add(RiskHigh, "forced process termination (kill -9)")
		return
	}
	if len(nonOptionOperands(args)) > 0 {
		acc.add(RiskMedium, "process signal (kill)")
	}
}

func assessSystemctl(args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-H": true, "--host": true, "-M": true, "--machine": true,
		"-p": true, "--property": true, "-t": true, "--type": true,
		"--root": true, "--state": true,
	}
	sub := firstSubcommand(args, valueFlags)
	switch strings.ToLower(sub) {
	case "poweroff", "reboot", "halt":
		acc.add(RiskCritical, fmt.Sprintf("system power state change (systemctl %s)", sub))
	case "stop", "restart", "disable", "mask", "daemon-reexec":
		acc.add(RiskHigh, fmt.Sprintf("service disruption (systemctl %s)", sub))
	case "reload", "reload-or-restart", "start", "enable", "unmask", "daemon-reload":
		acc.add(RiskMedium, fmt.Sprintf("service state change (systemctl %s)", sub))
	}
}

func assessService(args []word, acc *riskAccumulator) {
	ops := nonOptionOperands(args)
	if len(ops) < 2 {
		return
	}
	switch strings.ToLower(ops[1]) {
	case "stop", "restart", "force-reload":
		acc.add(RiskHigh, fmt.Sprintf("service disruption (service %s %s)", ops[0], ops[1]))
	case "reload", "start":
		acc.add(RiskMedium, fmt.Sprintf("service state change (service %s %s)", ops[0], ops[1]))
	}
}

func assessIPTables(tool string, args []word, acc *riskAccumulator) {
	for _, w := range args {
		if w.value == "-F" || w.value == "--flush" || w.value == "-X" || w.value == "--delete-chain" {
			acc.add(RiskHigh, fmt.Sprintf("firewall rules flush (%s %s)", tool, w.value))
			return
		}
		if w.value == "-A" || w.value == "-I" || w.value == "-D" || w.value == "-R" || w.value == "-P" {
			acc.add(RiskMedium, fmt.Sprintf("firewall rule modification (%s %s)", tool, w.value))
		}
	}
}

func assessContainerCLI(tool string, args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-H": true, "--host": true, "-c": true, "--context": true,
		"--config": true, "-l": true, "--log-level": true,
		"-n": true, "--namespace": true,
	}
	sub, rest := firstSubcommandWithRest(args, valueFlags)
	switch strings.ToLower(sub) {
	case "rm":
		if hasForceFlag(rest) {
			acc.add(RiskHigh, fmt.Sprintf("forced container removal (%s rm -f)", tool))
		} else {
			acc.add(RiskMedium, fmt.Sprintf("container removal (%s rm)", tool))
		}
	case "container":
		sub2, rest2 := firstSubcommandWithRest(rest, nil)
		if strings.EqualFold(sub2, "rm") {
			if hasForceFlag(rest2) {
				acc.add(RiskHigh, fmt.Sprintf("forced container removal (%s container rm -f)", tool))
			} else {
				acc.add(RiskMedium, fmt.Sprintf("container removal (%s container rm)", tool))
			}
		} else if strings.EqualFold(sub2, "prune") {
			acc.add(RiskHigh, fmt.Sprintf("container prune (%s container prune)", tool))
		}
	case "system":
		sub2 := firstSubcommand(rest, nil)
		if strings.EqualFold(sub2, "prune") {
			acc.add(RiskHigh, fmt.Sprintf("system resource prune (%s system prune)", tool))
		}
	case "volume":
		sub2 := firstSubcommand(rest, nil)
		if strings.EqualFold(sub2, "prune") || strings.EqualFold(sub2, "rm") {
			acc.add(RiskHigh, fmt.Sprintf("volume removal (%s volume %s)", tool, sub2))
		}
	case "stop", "restart", "kill":
		acc.add(RiskMedium, fmt.Sprintf("container lifecycle change (%s %s)", tool, sub))
	}
}

func hasForceFlag(args []word) bool {
	for _, w := range args {
		if w.value == "--" {
			break
		}
		if w.value == "--force" || w.value == "-f" {
			return true
		}
		if len(w.value) > 1 && w.value[0] == '-' && w.value[1] != '-' && strings.ContainsRune(w.value[1:], 'f') {
			return true
		}
	}
	return false
}

func assessKubectl(args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-n": true, "--namespace": true,
		"--context": true, "--cluster": true, "--user": true,
		"--kubeconfig": true, "--as": true, "--as-group": true,
		"-s": true, "--server": true, "--request-timeout": true,
		"-o": true, "--output": true, "-l": true, "--selector": true,
		"-f": true, "--filename": true,
	}
	sub, rest := firstSubcommandWithRest(args, valueFlags)
	switch strings.ToLower(sub) {
	case "delete":
		ops := operandsSkippingValueFlags(rest, valueFlags)
		if len(ops) > 0 {
			res := strings.ToLower(ops[0])
			if res == "namespace" || res == "namespaces" || res == "ns" ||
				strings.HasPrefix(res, "namespace/") || strings.HasPrefix(res, "ns/") {
				acc.add(RiskCritical, "cluster namespace deletion (kubectl delete namespace)")
				return
			}
		}
		acc.add(RiskHigh, "Kubernetes resource deletion (kubectl delete)")
	case "drain":
		acc.add(RiskHigh, "Kubernetes node drain (kubectl drain)")
	case "apply", "patch", "edit", "replace", "set", "scale", "rollout", "cordon", "taint":
		acc.add(RiskMedium, fmt.Sprintf("Kubernetes resource mutation (kubectl %s)", sub))
	}
}

func assessHelm(args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-n": true, "--namespace": true,
		"--kube-context": true, "--kubeconfig": true,
		"--kube-apiserver": true, "--kube-as-user": true,
	}
	sub := firstSubcommand(args, valueFlags)
	switch strings.ToLower(sub) {
	case "uninstall", "delete", "del":
		acc.add(RiskCritical, fmt.Sprintf("Helm release uninstall (helm %s)", sub))
	case "upgrade", "install", "rollback":
		acc.add(RiskMedium, fmt.Sprintf("Helm release mutation (helm %s)", sub))
	}
}

func hasSedInPlaceFlag(args []word) bool {
	for _, w := range args {
		if w.value == "--" {
			break
		}
		if !isOption(w.value) {
			continue
		}
		if w.value == "-i" || strings.HasPrefix(w.value, "-i") || w.value == "--in-place" || strings.HasPrefix(w.value, "--in-place=") {
			return true
		}
	}
	return false
}

func assessTee(args []word, acc *riskAccumulator) {
	ops := nonOptionOperands(args)
	if len(ops) == 0 {
		return
	}
	for _, target := range ops {
		norm := normalizePath(target)
		if isHarmlessDeviceSink(norm) {
			continue
		}
		if reason, critical := criticalWriteTargetReason(target, norm); critical {
			acc.add(RiskCritical, fmt.Sprintf("tee %s", reason))
			return
		}
		acc.add(RiskMedium, fmt.Sprintf("file write via tee (%s)", target))
	}
}

func assessMoveOrCopy(tool string, args []word, acc *riskAccumulator) {
	ops := nonOptionOperands(args)
	if len(ops) > 0 {
		dest := ops[len(ops)-1]
		norm := normalizePath(dest)
		if reason, critical := criticalWriteTargetReason(dest, norm); critical {
			acc.add(RiskCritical, fmt.Sprintf("%s %s", tool, reason))
			return
		}
	}
	acc.add(RiskMedium, fmt.Sprintf("file mutation (%s)", tool))
}

func assessPackageManager(tool string, args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-o": true, "-t": true, "--target-release": true,
		"-c": true, "--config": true, "--enablerepo": true, "--disablerepo": true,
	}
	sub := strings.ToLower(firstSubcommand(args, valueFlags))
	switch sub {
	case "install", "upgrade", "remove", "purge", "autoremove", "dist-upgrade", "full-upgrade", "reinstall", "downgrade", "add", "del", "erase":
		acc.add(RiskMedium, fmt.Sprintf("package mutation (%s %s)", tool, sub))
	}
}

func assessGit(args []word, acc *riskAccumulator) {
	valueFlags := map[string]bool{
		"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	}
	sub := strings.ToLower(firstSubcommand(args, valueFlags))
	switch sub {
	case "reset", "push", "clean", "rebase", "revert":
		acc.add(RiskMedium, fmt.Sprintf("git repository mutation (git %s)", sub))
	}
}

func firstSubcommand(args []word, valueFlags map[string]bool) string {
	sub, _ := firstSubcommandWithRest(args, valueFlags)
	return sub
}

func firstSubcommandWithRest(args []word, valueFlags map[string]bool) (string, []word) {
	for i := 0; i < len(args); i++ {
		val := args[i].value
		if val == "--" {
			if i+1 < len(args) {
				return args[i+1].value, args[i+2:]
			}
			return "", nil
		}
		if isOption(val) {
			if strings.Contains(val, "=") {
				continue
			}
			if valueFlags != nil && valueFlags[val] && i+1 < len(args) {
				i++
			}
			continue
		}
		return val, args[i+1:]
	}
	return "", nil
}

func operandsSkippingValueFlags(args []word, valueFlags map[string]bool) []string {
	var ops []string
	terminated := false
	for i := 0; i < len(args); i++ {
		val := args[i].value
		if !terminated && val == "--" {
			terminated = true
			continue
		}
		if !terminated && isOption(val) {
			if strings.Contains(val, "=") {
				continue
			}
			if valueFlags != nil && valueFlags[val] && i+1 < len(args) {
				i++
			}
			continue
		}
		ops = append(ops, val)
	}
	return ops
}

// looksLikeForkBomb detects classic POSIX shell fork bombs such as
// `:(){ :|:& };:` and named variants like `bomb(){ bomb|bomb& };bomb`.
func looksLikeForkBomb(text string) bool {
	compact := strings.Join(strings.Fields(text), "")
	if strings.Contains(compact, ":(){:|:&};") {
		return true
	}
	idx := 0
	for {
		pos := strings.Index(compact[idx:], "(){")
		if pos < 0 {
			return false
		}
		openPos := idx + pos
		start := openPos
		for start > 0 && isShellFuncNameChar(compact[start-1]) {
			start--
		}
		name := compact[start:openPos]
		if name != "" {
			needle := "(){" + name + "|" + name + "&}"
			if strings.HasPrefix(compact[openPos:], needle) {
				return true
			}
		}
		idx = openPos + 3
	}
}

func isShellFuncNameChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == ':'
}
