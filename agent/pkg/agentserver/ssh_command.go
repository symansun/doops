package agentserver

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/user/doops/protocol/api"
)

const MaxToolStdinBytes = 512 << 10 // 512 KiB

// buildSSHDialSpec validates api.SSHParams (including backward-compatible
// OpenSSH flags in Options) and produces a normalized sshDialSpec plus the
// shell-quoted remote command string for the converged pure-Go SSH engine.
func BuildSSHDialSpec(params api.SSHParams) (SshDialSpec, string, error) {
	hostRaw := strings.TrimSpace(params.Host)
	if hostRaw == "" {
		return SshDialSpec{}, "", fmt.Errorf("SSH host must not be empty")
	}
	if strings.HasPrefix(hostRaw, "-") || strings.IndexByte(hostRaw, 0) >= 0 || strings.ContainsFunc(hostRaw, isSSHControlOrSpace) {
		return SshDialSpec{}, "", fmt.Errorf("invalid SSH host")
	}

	userFromHost, hostOnly, portFromHost := splitSSHTarget(hostRaw, "", 0)
	if hostOnly == "" {
		return SshDialSpec{}, "", fmt.Errorf("invalid SSH host")
	}

	spec := SshDialSpec{
		Host:           hostOnly,
		Port:           22,
		Username:       userFromHost,
		Network:        "tcp",
		ConnectTimeout: defaultSSHConnectTimeout,
		SessionID:      strings.TrimSpace(params.SessionID),
	}
	if portFromHost > 0 {
		spec.Port = portFromHost
	}
	if params.Port != 0 {
		if params.Port < 1 || params.Port > 65535 {
			return SshDialSpec{}, "", fmt.Errorf("SSH port is invalid")
		}
		spec.Port = params.Port
	}
	if strings.TrimSpace(params.Username) != "" {
		spec.Username = strings.TrimSpace(params.Username)
	}
	if params.ConnectTimeoutSec < 0 || params.ConnectTimeoutSec > 86400 {
		return SshDialSpec{}, "", fmt.Errorf("SSH connect timeout is invalid")
	}
	if params.ConnectTimeoutSec > 0 {
		spec.ConnectTimeout = time.Duration(params.ConnectTimeoutSec) * time.Second
	}

	if err := applySSHOptions(&spec, params.Options); err != nil {
		return SshDialSpec{}, "", err
	}
	if strings.TrimSpace(params.SSHStrictHostKey) != "" {
		spec.StrictHostKey = strings.ToLower(strings.TrimSpace(params.SSHStrictHostKey))
	}
	if strings.TrimSpace(params.SSHKnownHostsFile) != "" {
		spec.KnownHostsFile = strings.TrimSpace(params.SSHKnownHostsFile)
	}
	if strings.TrimSpace(params.SSHProxyJump) != "" {
		spec.ProxyJump = strings.TrimSpace(params.SSHProxyJump)
	}
	if strings.TrimSpace(params.SSHHostKeyMode) != "" {
		spec.HostKeyMode = strings.ToLower(strings.TrimSpace(params.SSHHostKeyMode))
	}
	if len(params.SSHJumpHops) > 0 {
		spec.JumpHops = convertSSHJumpHops(params.SSHJumpHops)
	}
	spec.Sudo = params.Sudo
	spec.SudoUser = strings.TrimSpace(params.SudoUser)
	if spec.SudoUser != "" && !ValidSudoUsername(spec.SudoUser) {
		return SshDialSpec{}, "", fmt.Errorf("SSH sudo_user is invalid")
	}
	if (spec.SudoUser != "" || strings.TrimSpace(params.SudoCredentialRef) != "") && !spec.Sudo {
		return SshDialSpec{}, "", fmt.Errorf("SSH sudo_user and sudo_credential_ref require sudo=true")
	}
	if spec.Sudo && len(params.Command) == 0 {
		return SshDialSpec{}, "", fmt.Errorf("SSH sudo requires a remote command")
	}
	if params.Stdin != "" {
		if len(params.Stdin) > MaxToolStdinBytes {
			return SshDialSpec{}, "", fmt.Errorf("SSH stdin exceeds %d bytes limit", MaxToolStdinBytes)
		}
		if spec.Sudo {
			return SshDialSpec{}, "", fmt.Errorf("ssh_stdin_incompatible_with_sudo: SSH stdin cannot be combined with sudo")
		}
		if len(params.Command) == 0 {
			return SshDialSpec{}, "", fmt.Errorf("SSH stdin requires a remote command")
		}
		spec.Stdin = params.Stdin
	}
	stageFiles, stageDir, stageSubdir, stageEntry, stageCleanup, stageErr := validateAndNormalizeSSHStage(params)
	if stageErr != nil {
		return SshDialSpec{}, "", stageErr
	}
	spec.StageFiles = stageFiles
	spec.StageDir = stageDir
	spec.StageSubdir = stageSubdir
	spec.StageEntrypoint = stageEntry
	spec.StageCleanup = stageCleanup

	if len(params.Command) == 0 {
		return spec, "", nil
	}
	remote := make([]string, len(params.Command))
	for index, value := range params.Command {
		if strings.IndexByte(value, 0) >= 0 {
			return SshDialSpec{}, "", fmt.Errorf("SSH command argument %d contains NUL", index)
		}
		remote[index] = ShellQuote(value)
	}
	return spec, strings.Join(remote, " "), nil
}

func applySSHOptions(spec *SshDialSpec, options []string) error {
	for index := 0; index < len(options); index++ {
		option := strings.TrimSpace(options[index])
		if option == "" || strings.ContainsRune(option, 0) || strings.ContainsFunc(option, isSSHLineBreak) {
			return fmt.Errorf("SSH options must not be empty or contain control breaks")
		}
		if !strings.HasPrefix(option, "-") || option == "-" || option == "--" {
			return fmt.Errorf("SSH option must be a flag")
		}
		switch {
		case option == "-p" || strings.HasPrefix(option, "-p"):
			val, next, err := sshOptionValue("-p", option, options, index)
			if err != nil {
				return err
			}
			port, err := ParseSSHPort(val)
			if err != nil {
				return err
			}
			spec.Port = port
			index = next
		case option == "-l" || strings.HasPrefix(option, "-l"):
			val, next, err := sshOptionValue("-l", option, options, index)
			if err != nil {
				return err
			}
			spec.Username = val
			index = next
		case option == "-i" || strings.HasPrefix(option, "-i"):
			val, next, err := sshOptionValue("-i", option, options, index)
			if err != nil {
				return err
			}
			if strings.EqualFold(val, "none") {
				spec.IdentityNone = true
			} else {
				spec.IdentityFiles = append(spec.IdentityFiles, val)
			}
			index = next
		case option == "-J" || strings.HasPrefix(option, "-J"):
			val, next, err := sshOptionValue("-J", option, options, index)
			if err != nil {
				return err
			}
			spec.ProxyJump = val
			index = next
		case option == "-o" || strings.HasPrefix(option, "-o"):
			assignment, next, err := sshOptionValue("-o", option, options, index)
			if err != nil {
				return err
			}
			if err := applySSHConfigAssignment(spec, assignment); err != nil {
				return err
			}
			index = next
		case len(option) == 2 && sshFlagTakesValue(option[1]):
			_, next, err := sshOptionValue(option, option, options, index)
			if err != nil {
				return err
			}
			index = next
		case len(option) > 2 && sshFlagTakesValue(option[1]):
			if strings.TrimSpace(option[2:]) == "" {
				return fmt.Errorf("SSH option -%c requires a value", option[1])
			}
		case sshBooleanFlagsValid(option[1:]):
			if strings.ContainsRune(option[1:], '4') {
				spec.Network = "tcp4"
			} else if strings.ContainsRune(option[1:], '6') {
				spec.Network = "tcp6"
			}
		default:
			return fmt.Errorf("SSH option %q is invalid", option)
		}
	}
	return nil
}

func applySSHConfigAssignment(spec *SshDialSpec, assignment string) error {
	key, value, ok := strings.Cut(strings.TrimSpace(assignment), "=")
	if !ok {
		return fmt.Errorf("SSH -o value must be key=value")
	}
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	keyword, ok := sshKeyword(key)
	if !ok || value == "" || strings.ContainsFunc(value, isSSHLineBreak) || strings.ContainsRune(value, 0) {
		return fmt.Errorf("SSH config option is invalid")
	}
	switch keyword {
	case "port":
		port, err := ParseSSHPort(value)
		if err != nil {
			return err
		}
		spec.Port = port
	case "user":
		spec.Username = value
	case "connecttimeout":
		sec, err := parseSSHTimeout(value)
		if err != nil {
			return err
		}
		if sec > 0 {
			spec.ConnectTimeout = time.Duration(sec) * time.Second
		}
	case "batchmode":
		spec.BatchMode = strings.EqualFold(value, "yes") || strings.EqualFold(value, "true")
	case "stricthostkeychecking":
		spec.StrictHostKey = strings.ToLower(value)
	case "userknownhostsfile":
		spec.KnownHostsFile = value
	case "identityfile":
		if strings.EqualFold(value, "none") {
			spec.IdentityNone = true
		} else {
			spec.IdentityFiles = append(spec.IdentityFiles, value)
		}
	case "proxyjump":
		spec.ProxyJump = value
	}
	return nil
}

func sshFlagTakesValue(flag byte) bool {
	switch flag {
	case 'B', 'b', 'c', 'D', 'E', 'e', 'F', 'I', 'i', 'J', 'L', 'l', 'm', 'O', 'o', 'P', 'p', 'Q', 'R', 'S', 'W', 'w':
		return true
	default:
		return false
	}
}

func sshBooleanFlagsValid(flags string) bool {
	if flags == "" {
		return false
	}
	for i := 0; i < len(flags); i++ {
		switch flags[i] {
		case '4', '6', 'A', 'a', 'C', 'f', 'G', 'g', 'K', 'k', 'M', 'N', 'n', 'q', 's', 'T', 't', 'V', 'v', 'X', 'x', 'Y', 'y':
		default:
			return false
		}
	}
	return true
}

func sshOptionValue(flag, option string, options []string, index int) (string, int, error) {
	if option != flag {
		value := strings.TrimSpace(option[len(flag):])
		if value == "" || strings.ContainsRune(value, 0) || strings.ContainsFunc(value, isSSHLineBreak) {
			return "", index, fmt.Errorf("SSH option %s has an invalid value", flag)
		}
		return value, index, nil
	}
	if index+1 >= len(options) {
		return "", index, fmt.Errorf("SSH option %s requires a value", flag)
	}
	value := strings.TrimSpace(options[index+1])
	if value == "" || strings.ContainsRune(value, 0) || strings.ContainsFunc(value, isSSHLineBreak) {
		return "", index, fmt.Errorf("SSH option %s requires a value", flag)
	}
	return value, index + 1, nil
}

func sshKeyword(key string) (string, bool) {
	if key == "" || len(key) > 64 {
		return "", false
	}
	for i, r := range key {
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !(i > 0 && unicode.IsDigit(r))) {
			return "", false
		}
	}
	return strings.ToLower(key), true
}

func ParseSSHPort(value string) (int, error) {
	port, err := strconv.Atoi(value)
	if err != nil || strconv.Itoa(port) != value || port < 1 || port > 65535 {
		return 0, fmt.Errorf("SSH port is invalid")
	}
	return port, nil
}

func parseSSHTimeout(value string) (int, error) {
	timeout, err := strconv.Atoi(value)
	if err != nil || strconv.Itoa(timeout) != value || timeout < 0 || timeout > 86400 {
		return 0, fmt.Errorf("SSH connect timeout is invalid")
	}
	return timeout, nil
}

func isSSHLineBreak(r rune) bool {
	return r == '\n' || r == '\r'
}

func isSSHControlOrSpace(r rune) bool {
	return r <= 0x20 || r == 0x7f || r == '\n' || r == '\r'
}

// shellQuote returns one POSIX shell word. SSH exec sends the command as one
// remote shell string, so each original argv must be quoted here.
func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func convertSSHJumpHops(hops []api.SSHJumpHop) []SshJumpHopSpec {
	out := make([]SshJumpHopSpec, 0, len(hops))
	for _, hop := range hops {
		h := SshJumpHopSpec{
			Host:           strings.TrimSpace(hop.Host),
			Port:           hop.Port,
			Username:       strings.TrimSpace(hop.Username),
			Password:       hop.Password,
			AuthHandle:     strings.TrimSpace(hop.AuthHandle),
			StrictHostKey:  hop.StrictHostKey,
			KnownHostsFile: hop.KnownHostsFile,
			HostKeyMode:    hop.HostKeyMode,
		}
		if hop.PrivateKeyPEM != "" {
			h.PrivateKeyPEM = []byte(hop.PrivateKeyPEM)
		}
		if hop.Passphrase != "" {
			h.Passphrase = []byte(hop.Passphrase)
		}
		if hop.ConnectTimeoutSec > 0 {
			h.ConnectTimeout = time.Duration(hop.ConnectTimeoutSec) * time.Second
		}
		out = append(out, h)
	}
	return out
}

func SshAuditSummary(params api.SSHParams) string {
	summary := fmt.Sprintf("ssh host=%s port=%d options=%d remote_args=%d",
		strings.TrimSpace(params.Host), params.Port, len(params.Options), len(params.Command))
	if params.Sudo {
		summary += " sudo=true"
		if u := strings.TrimSpace(params.SudoUser); u != "" {
			summary += " sudo_user=" + u
		}
		if ref := strings.TrimSpace(params.SudoCredentialRef); ref != "" {
			summary += " sudo_credential_ref=" + ref
		}
	}
	if params.Stdin != "" {
		sum := sha256.Sum256([]byte(params.Stdin))
		summary += fmt.Sprintf(" stdin_bytes=%d stdin_sha256=%s", len(params.Stdin), hex.EncodeToString(sum[:8]))
	}
	if len(params.StageFiles) > 0 {
		staged, _, _, entry, _, err := validateAndNormalizeSSHStage(params)
		if err == nil {
			bytesTotal, digest := sshStagedFilesAuditDigest(staged)
			summary += fmt.Sprintf(" stage_files=%d stage_bytes=%d stage_sha256=%s stage_entry=%s", len(staged), bytesTotal, digest, entry)
		}
	}
	return summary
}
