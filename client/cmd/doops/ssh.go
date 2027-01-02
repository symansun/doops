package main

import (
	"fmt"
	"strings"
)

func normalizeSSHOptions(options []string) ([]string, error) {
	normalized := make([]string, 0, len(options))
	expectValueFor := ""
	for index, option := range options {
		option = strings.TrimSpace(option)
		if option == "" || strings.ContainsAny(option, "\x00\r\n") {
			return nil, fmt.Errorf("SSH option %d must not be empty", index+1)
		}
		if expectValueFor != "" {
			normalized = append(normalized, option)
			expectValueFor = ""
			continue
		}
		if strings.HasPrefix(option, "-") {
			normalized = append(normalized, option)
			if len(option) == 2 && cliSSHFlagTakesValue(option[1]) {
				expectValueFor = option
			}
			continue
		}
		if !strings.Contains(option, "=") {
			return nil, fmt.Errorf(
				"SSH option %q must be an OpenSSH flag or key=value; for example --option=ConnectTimeout=5",
				option,
			)
		}
		normalized = append(normalized, "-o"+option)
	}
	if err := validateSSHOptionArgv(normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

// validateSSHOptionArgv preserves the structured argv boundary before <host>:
// options must be OpenSSH flags (never positional arguments or bare `--`),
// and flag values must not be empty or contain NUL/newlines.
func validateSSHOptionArgv(options []string) error {
	for index := 0; index < len(options); index++ {
		option := options[index]
		if option == "" || strings.ContainsAny(option, "\x00\r\n") {
			return fmt.Errorf("SSH option must not be empty or contain control breaks")
		}
		if !strings.HasPrefix(option, "-") || option == "-" || option == "--" {
			return fmt.Errorf("SSH option must be a flag")
		}
		if option == "-o" || strings.HasPrefix(option, "-o") {
			value, next, err := cliSSHOptionValue("-o", option, options, index)
			if err != nil {
				return err
			}
			if err := cliValidateSSHAssignment(value); err != nil {
				return err
			}
			index = next
			continue
		}
		if option == "-p" || strings.HasPrefix(option, "-p") {
			value, next, err := cliSSHOptionValue("-p", option, options, index)
			if err != nil {
				return err
			}
			if err := cliValidatePort(value); err != nil {
				return err
			}
			index = next
			continue
		}
		if len(option) == 2 && cliSSHFlagTakesValue(option[1]) {
			if _, next, err := cliSSHOptionValue(option, option, options, index); err != nil {
				return err
			} else {
				index = next
			}
			continue
		}
		if len(option) > 2 && cliSSHFlagTakesValue(option[1]) {
			if strings.TrimSpace(option[2:]) == "" {
				return fmt.Errorf("SSH option -%c requires a value", option[1])
			}
			continue
		}
		if !cliSSHBooleanFlagsValid(option[1:]) {
			return fmt.Errorf("SSH option %q is invalid", option)
		}
	}
	return nil
}

func cliSSHFlagTakesValue(flag byte) bool {
	switch flag {
	case 'B', 'b', 'c', 'D', 'E', 'e', 'F', 'I', 'i', 'J', 'L', 'l', 'm', 'O', 'o', 'P', 'p', 'Q', 'R', 'S', 'W', 'w':
		return true
	default:
		return false
	}
}

func cliSSHBooleanFlagsValid(flags string) bool {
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

func cliSSHOptionValue(flag, option string, options []string, index int) (string, int, error) {
	if option == flag {
		if index+1 >= len(options) {
			return "", index, fmt.Errorf("SSH option %s requires a value", flag)
		}
		value := strings.TrimSpace(options[index+1])
		if value == "" || strings.ContainsAny(value, "\x00\r\n") {
			return "", index, fmt.Errorf("SSH option %s requires a value", flag)
		}
		return value, index + 1, nil
	}
	value := strings.TrimSpace(option[len(flag):])
	if value == "" || strings.ContainsAny(value, "\x00\r\n") {
		return "", index, fmt.Errorf("SSH option %s has an invalid value", flag)
	}
	return value, index, nil
}

func cliValidateSSHAssignment(assignment string) error {
	key, value, ok := strings.Cut(strings.TrimSpace(assignment), "=")
	if !ok {
		return fmt.Errorf("SSH -o value must be key=value")
	}
	key = strings.ToLower(strings.TrimSpace(key))
	value = strings.TrimSpace(value)
	if key == "" || value == "" || strings.ContainsAny(value, "\x00\r\n") || !cliSSHKeyword(key) {
		return fmt.Errorf("SSH config option is invalid")
	}
	switch key {
	case "port":
		return cliValidatePort(value)
	case "connecttimeout":
		return cliValidateTimeout(value)
	}
	return nil
}

func cliSSHKeyword(key string) bool {
	if key == "" || len(key) > 64 {
		return false
	}
	for _, r := range key {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return key[0] >= 'a' && key[0] <= 'z'
}

func cliValidatePort(value string) error {
	for _, r := range value {
		if r < '0' || r > '9' {
			return fmt.Errorf("SSH port is invalid")
		}
	}
	if value == "" || (len(value) > 1 && value[0] == '0') {
		return fmt.Errorf("SSH port is invalid")
	}
	port := 0
	for _, r := range value {
		port = port*10 + int(r-'0')
		if port > 65535 {
			return fmt.Errorf("SSH port is invalid")
		}
	}
	if port < 1 {
		return fmt.Errorf("SSH port is invalid")
	}
	return nil
}

func cliValidateTimeout(value string) error {
	if value == "0" {
		return nil
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return fmt.Errorf("SSH connect timeout is invalid")
		}
	}
	if value == "" || (len(value) > 1 && value[0] == '0') {
		return fmt.Errorf("SSH connect timeout is invalid")
	}
	timeout := 0
	for _, r := range value {
		timeout = timeout*10 + int(r-'0')
		if timeout > 86400 {
			return fmt.Errorf("SSH connect timeout is invalid")
		}
	}
	return nil
}

func sshOptionsContainBatchMode(options []string) bool {
	for i := 0; i < len(options); i++ {
		opt := strings.TrimSpace(options[i])
		var assignment string
		if opt == "-o" && i+1 < len(options) {
			assignment = strings.TrimSpace(options[i+1])
			i++
		} else if strings.HasPrefix(opt, "-o") {
			assignment = strings.TrimSpace(opt[2:])
		}
		if assignment == "" {
			continue
		}
		k, v, ok := strings.Cut(assignment, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "batchmode") {
			val := strings.ToLower(strings.TrimSpace(v))
			if val == "yes" || val == "true" {
				return true
			}
		}
	}
	return false
}

func validateCLISudoUser(username string) error {
	trimmed := strings.TrimSpace(username)
	if trimmed == "" {
		return nil
	}
	if len(trimmed) > 64 {
		return fmt.Errorf("invalid --sudo-user: exceeds 64 characters")
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return fmt.Errorf("invalid --sudo-user %q", trimmed)
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return fmt.Errorf("invalid --sudo-user %q", trimmed)
		}
	}
	return nil
}
