package agentserver

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var knownHostsWriteMu sync.Mutex

func sshKnownHostsPath(raw string) string {
	p := expandHomePath(strings.TrimSpace(raw))
	if p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".ssh", "known_hosts")
	}
	return ""
}

func NewSSHHostKeyCallback(spec SshDialSpec) (ssh.HostKeyCallback, error) {
	strict := strings.ToLower(strings.TrimSpace(spec.StrictHostKey))
	mode := strings.ToLower(strings.TrimSpace(spec.HostKeyMode))
	if mode == "" {
		mode = "warn"
	}
	path := sshKnownHostsPath(spec.KnownHostsFile)
	if strict == "yes" && (path == "" || path == "/dev/null") {
		return nil, errors.New("StrictHostKeyChecking=yes requires a readable UserKnownHostsFile")
	}
	if strict == "no" || path == "/dev/null" {
		// #nosec G106 -- intentional product design: do not restrict user SSH connections when host key checking is disabled.
		// nosemgrep
		return func(_ string, _ net.Addr, key ssh.PublicKey) error {
			sshHostKeyDiagnostic("host_key_check=disabled", key)
			return nil
		}, nil
	}
	if strict == "" {
		switch strings.ToLower(strings.TrimSpace(os.Getenv("DOOPS_SSH_HOSTKEY_DEFAULT"))) {
		case "tofu-warn":
			strict = "accept-new"
			mode = "warn"
		case "accept-new":
			strict = "accept-new"
			mode = "strict"
		default:
			// #nosec G106 -- intentional product design: default to non-blocking diagnostic logging so users are never restricted on new or reinstalled hosts unless DOOPS_SSH_HOSTKEY_DEFAULT=tofu-warn|accept-new is set.
			// nosemgrep
			return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
				sshHostKeyDiagnostic(fmt.Sprintf("host_key_check=legacy_unset host=%s observed_fp=%s", hostname, ssh.FingerprintSHA256(key)), key)
				return nil
			}, nil
		}
	}
	var cb ssh.HostKeyCallback
	if path != "" {
		loaded, err := knownhosts.New(path)
		if err != nil && strict == "yes" {
			return nil, fmt.Errorf("load known_hosts %s: %w", path, err)
		}
		if err == nil {
			cb = loaded
		}
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if cb == nil {
			if strict == "yes" {
				return fmt.Errorf("known_hosts entry missing for %s", hostname)
			}
			if err := appendKnownHostAtomic(path, hostname, key); err != nil {
				return err
			}
			return nil
		}
		err := cb(hostname, remote, key)
		if err == nil {
			return nil
		}
		var keyErr *knownhosts.KeyError
		if !errors.As(err, &keyErr) {
			return err
		}
		actual := ssh.FingerprintSHA256(key)
		if len(keyErr.Want) == 0 {
			if strict == "yes" {
				return fmt.Errorf("host key missing for %s (actual %s): %w", hostname, actual, err)
			}
			if appendErr := appendKnownHostAtomic(path, hostname, key); appendErr != nil {
				return appendErr
			}
			return nil
		}
		expected := ssh.FingerprintSHA256(keyErr.Want[0].Key)
		if mode == "strict" || strict == "yes" {
			return fmt.Errorf("ssh host key changed for %s: expected %s got %s", hostname, expected, actual)
		}
		sshHostKeyDiagnostic(fmt.Sprintf("ssh_host_key_changed_warn host=%s expected_fp=%s actual_fp=%s", hostname, expected, actual), key)
		return nil
	}, nil
}

func appendKnownHostAtomic(path, hostname string, key ssh.PublicKey) error {
	if path == "" {
		return nil
	}
	knownHostsWriteMu.Lock()
	defer knownHostsWriteMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	line := knownhosts.HashHostname(knownhosts.Normalize(hostname)) + " " + strings.TrimRight(string(ssh.MarshalAuthorizedKey(key)), "\r\n")
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, []byte(line+"\n")...)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".known_hosts.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func sshHostKeyDiagnostic(message string, key ssh.PublicKey) {
	if key != nil {
		log.Printf("[ssh-hostkey] %s key_type=%s", message, key.Type())
		return
	}
	log.Printf("[ssh-hostkey] %s", message)
}
