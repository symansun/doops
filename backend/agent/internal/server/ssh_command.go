package server

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"unicode"

	"github.com/user/doops/agent/api"
)

// executeStructuredSSHCommand keeps local SSH argv structured and quotes only
// the remote argv at the OpenSSH protocol boundary.
func executeStructuredSSHCommand(ctx context.Context, params api.SSHParams) (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	args, err := buildSSHInvocation(params)
	if err != nil {
		return nil, nil, nil, err
	}
	return startRawCommand(ctx, exec.Command("ssh", args...))
}

func buildSSHInvocation(params api.SSHParams) ([]string, error) {
	host := strings.TrimSpace(params.Host)
	if host == "" {
		return nil, fmt.Errorf("SSH host must not be empty")
	}
	if strings.HasPrefix(host, "-") || strings.IndexByte(host, 0) >= 0 {
		return nil, fmt.Errorf("invalid SSH host")
	}

	if strings.ContainsFunc(host, isSSHControlOrSpace) {
		return nil, fmt.Errorf("invalid SSH host")
	}
	args, err := validatedSSHOptions(params.Options)
	if err != nil {
		return nil, err
	}
	args = append(args, host)
	if len(params.Command) == 0 {
		return args, nil
	}

	remote := make([]string, len(params.Command))
	for index, value := range params.Command {
		if strings.IndexByte(value, 0) >= 0 {
			return nil, fmt.Errorf("SSH command argument %d contains NUL", index)
		}
		remote[index] = shellQuote(value)
	}
	args = append(args, strings.Join(remote, " "))
	return args, nil
}

func validatedSSHOptions(options []string) ([]string, error) {
	args := make([]string, 0, len(options))
	for index := 0; index < len(options); index++ {
		option := strings.TrimSpace(options[index])
		if option == "" || strings.ContainsRune(option, 0) || strings.ContainsFunc(option, isSSHLineBreak) {
			return nil, fmt.Errorf("SSH options must not be empty or contain control breaks")
		}
		if !strings.HasPrefix(option, "-") || option == "-" || option == "--" {
			return nil, fmt.Errorf("SSH option must be a flag")
		}
		switch {
		case option == "-p" || strings.HasPrefix(option, "-p"):
			port, next, err := sshOptionValue("-p", option, options, index)
			if err != nil {
				return nil, err
			}
			if err := validateSSHPort(port); err != nil {
				return nil, err
			}
			args = appendSSHOption(args, "-p", option, port)
			index = next
		case option == "-o" || strings.HasPrefix(option, "-o"):
			assignment, next, err := sshOptionValue("-o", option, options, index)
			if err != nil {
				return nil, err
			}
			if err := validateSSHConfigAssignment(assignment); err != nil {
				return nil, err
			}
			args = appendSSHOption(args, "-o", option, strings.TrimSpace(assignment))
			index = next
		case len(option) == 2 && sshFlagTakesValue(option[1]):
			value, next, err := sshOptionValue(option, option, options, index)
			if err != nil {
				return nil, err
			}
			args = appendSSHOption(args, option, option, value)
			index = next
		case len(option) > 2 && sshFlagTakesValue(option[1]):
			if strings.TrimSpace(option[2:]) == "" {
				return nil, fmt.Errorf("SSH option -%c requires a value", option[1])
			}
			args = append(args, option)
		case sshBooleanFlagsValid(option[1:]):
			args = append(args, option)
		default:
			return nil, fmt.Errorf("SSH option %q is invalid", option)
		}
	}
	return args, nil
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

func appendSSHOption(args []string, flag, option, value string) []string {
	if option == flag {
		return append(args, flag, value)
	}
	return append(args, option)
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

func validateSSHConfigAssignment(assignment string) error {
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
	case "connecttimeout":
		return validateSSHTimeout(value)
	case "port":
		return validateSSHPort(value)
	}
	return nil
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

func validateSSHPort(value string) error {
	port, err := strconv.Atoi(value)
	if err != nil || strconv.Itoa(port) != value || port < 1 || port > 65535 {
		return fmt.Errorf("SSH port is invalid")
	}
	return nil
}

func validateSSHTimeout(value string) error {
	timeout, err := strconv.Atoi(value)
	if err != nil || strconv.Itoa(timeout) != value || timeout < 0 || timeout > 86400 {
		return fmt.Errorf("SSH connect timeout is invalid")
	}
	return nil
}

func isSSHLineBreak(r rune) bool {
	return r == '\n' || r == '\r'
}

func isSSHControlOrSpace(r rune) bool {
	return r <= 0x20 || r == 0x7f || r == '\n' || r == '\r'
}

// isDeterministicSSHPreExecFailure identifies OpenSSH client errors emitted
// before the remote command is ever started (e.g. authentication rejection,
// refused/unreachable connection, DNS failure, host key failure, bad config).
func isDeterministicSSHPreExecFailure(stderr string) bool {
	if strings.TrimSpace(stderr) == "" {
		return false
	}
	for _, line := range strings.Split(stderr, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "permission denied (") && strings.Contains(lower, ": permission denied ("):
			return true
		case strings.HasPrefix(lower, "ssh: connect to host "):
			return true
		case strings.HasPrefix(lower, "ssh: could not resolve hostname "):
			return true
		case strings.Contains(lower, "host key verification failed"):
			return true
		case strings.Contains(lower, "too many authentication failures"):
			return true
		case strings.Contains(lower, "bad configuration option"):
			return true
		case strings.HasPrefix(lower, "can't open user config file"):
			return true
		case strings.Contains(lower, "no matching host key type found"),
			strings.Contains(lower, "no matching key exchange method found"),
			strings.Contains(lower, "no matching cipher found"):
			return true
		}
	}
	return false
}

// shellQuote returns one POSIX shell word. OpenSSH sends the final argument
// as a remote command string, so each original argv must be quoted here.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func sshAuditSummary(params api.SSHParams) string {
	return fmt.Sprintf("ssh host=%s options=%d remote_args=%d",
		strings.TrimSpace(params.Host), len(params.Options), len(params.Command))
}
