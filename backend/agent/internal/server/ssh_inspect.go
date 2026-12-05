package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type sshInspectOptions struct {
	CommandTimeout time.Duration
	MaxOutput      int
}
type SSHInspectReport struct {
	Status        string                   `json:"status"`
	Transport     string                   `json:"transport"`
	Metrics       []map[string]interface{} `json:"metrics"`
	Checks        []map[string]interface{} `json:"checks"`
	Charts        []map[string]interface{} `json:"charts"`
	ErrorCategory string                   `json:"error_category,omitempty"`
	Diagnostic    map[string]interface{}   `json:"diagnostic,omitempty"`
}

var sshInspectCommands = map[string]string{
	"cpu":      "cat /proc/stat; cat /proc/loadavg; uptime; cat /proc/sys/kernel/random/boot_id; uname -r",
	"memory":   "cat /proc/meminfo",
	"disk":     "df -Pk -l",
	"io":       "cat /proc/diskstats; sleep 0.25; cat /proc/diskstats",
	"net":      "cat /proc/net/dev; sleep 0.25; cat /proc/net/dev",
	"ports":    "(ss -H -lntup 2>/dev/null || netstat -lntu 2>/dev/null) | head -64",
	"who":      "who | head -32",
	"process":  "(ps -eo pid,comm,%cpu,rss,state --sort=-%cpu 2>/dev/null || ps -eo pid,comm) | head -11; cat /proc/sys/kernel/random/boot_id",
	"security": "for pair in kptr_restrict:/proc/sys/kernel/kptr_restrict dmesg_restrict:/proc/sys/kernel/dmesg_restrict randomize_va_space:/proc/sys/kernel/randomize_va_space protected_hardlinks:/proc/sys/fs/protected_hardlinks protected_symlinks:/proc/sys/fs/protected_symlinks tcp_syncookies:/proc/sys/net/ipv4/tcp_syncookies; do k=${pair%%:*}; p=${pair#*:}; printf '%s=' \"$k\"; cat \"$p\" 2>/dev/null; printf '\n'; done; sha256sum /etc/passwd /etc/group 2>/dev/null",
}

var errSSHInspectNewSession = errors.New("ssh inspect new session failed")

func runSSHHostInspect(ctx context.Context, spec sshDialSpec, opts sshInspectOptions) (*SSHInspectReport, error) {
	if opts.CommandTimeout <= 0 {
		opts.CommandTimeout = 5 * time.Second
	}
	if opts.MaxOutput <= 0 {
		opts.MaxOutput = 64 << 10
	}
	pool := resolveSSHPool(spec)
	conn, fromPool, release, err := pool.AcquireConn(ctx, spec)
	if err != nil {
		return nil, classifySSHInspectError(err)
	}
	healthy := true
	defer func() {
		release(healthy)
	}()
	report := &SSHInspectReport{Status: "pass", Transport: "managed_ssh", Metrics: []map[string]interface{}{}, Checks: []map[string]interface{}{}, Charts: []map[string]interface{}{}, Diagnostic: map[string]interface{}{"source": "ssh-procfs"}}
	redialed := false
	for name, command := range sshInspectCommands {
		out, runErr := runSSHInspectCommand(ctx, conn, command, opts)
		if runErr != nil && fromPool && !redialed && errors.Is(runErr, errSSHInspectNewSession) {
			redialed = true
			freshConn, freshRelease, redialErr := pool.RedialConn(ctx, spec, conn)
			if redialErr != nil {
				healthy = false
				return nil, classifySSHInspectError(redialErr)
			}
			conn = freshConn
			release = freshRelease
			fromPool = false
			out, runErr = runSSHInspectCommand(ctx, conn, command, opts)
		}
		if runErr != nil {
			if errors.Is(runErr, errSSHInspectNewSession) || ctx.Err() != nil {
				healthy = false
			}
			report.Status = "warning"
			report.Checks = append(report.Checks, map[string]interface{}{"name": name, "status": "warning", "detail": classifySSHInspectError(runErr).Error()})
			continue
		}
		parseSSHInspectOutput(name, out, report)
	}
	return report, nil
}
func classifySSHInspectError(err error) error {
	if err == nil {
		return nil
	}
	s := strings.ToLower(err.Error())
	category := "unreachable"
	if strings.Contains(s, "auth") || strings.Contains(s, "permission") {
		category = "auth_failed"
	} else if strings.Contains(s, "timeout") || strings.Contains(s, "deadline") || errors.Is(err, context.DeadlineExceeded) {
		category = "timeout"
	} else if strings.Contains(s, "known_hosts") || strings.Contains(s, "host key") {
		category = "host_key_blocked"
	} else if strings.Contains(s, "not found") {
		category = "command_missing"
	}
	return fmt.Errorf("%s: %w", category, err)
}
func runSSHInspectCommand(ctx context.Context, conn *sshConnection, command string, opts sshInspectOptions) ([]byte, error) {
	if conn == nil || conn.client == nil {
		return nil, errors.New("unreachable: nil ssh connection")
	}
	cctx, cancel := context.WithTimeout(ctx, opts.CommandTimeout)
	defer cancel()
	sess, err := conn.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSSHInspectNewSession, err)
	}
	defer sess.Close()
	ch := make(chan struct {
		out []byte
		err error
	}, 1)
	go func() {
		b, e := sess.CombinedOutput(command)
		if len(b) > opts.MaxOutput {
			b = b[:opts.MaxOutput]
		}
		ch <- struct {
			out []byte
			err error
		}{b, e}
	}()
	select {
	case r := <-ch:
		return r.out, r.err
	case <-cctx.Done():
		_ = sess.Close()
		return nil, cctx.Err()
	}
}
func parseSSHInspectOutput(name string, out []byte, r *SSHInspectReport) {
	text := strings.TrimSpace(string(out))
	if text == "" {
		return
	}
	switch name {
	case "memory":
		for _, line := range strings.Split(text, "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				if n, e := strconv.ParseInt(f[1], 10, 64); e == nil {
					r.Metrics = append(r.Metrics, map[string]interface{}{"metric": "memory_" + strings.TrimSuffix(f[0], ":"), "value": n * 1024, "unit": "bytes"})
				}
			}
		}
	case "disk":
		for _, line := range strings.Split(text, "\n") {
			f := strings.Fields(line)
			if len(f) >= 6 && f[0] != "Filesystem" {
				if n, e := strconv.ParseInt(f[1], 10, 64); e == nil {
					r.Metrics = append(r.Metrics, map[string]interface{}{"metric": "disk_total", "device": f[0], "value": n * 1024, "unit": "bytes"})
				}
			}
		}
	case "security":
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "=") {
				f := strings.SplitN(line, "=", 2)
				r.Checks = append(r.Checks, map[string]interface{}{"name": f[0], "status": "pass", "value": strings.TrimSpace(f[1])})
			} else {
				f := strings.Fields(line)
				if len(f) == 2 && len(f[0]) == 64 {
					r.Checks = append(r.Checks, map[string]interface{}{"name": f[1] + "_fingerprint", "status": "pass", "value": f[0]})
				}
			}
		}
	case "ports":
		for _, line := range strings.Split(text, "\n") {
			r.Checks = append(r.Checks, map[string]interface{}{"name": "listener", "status": "pass", "detail": redactSSHInspect(line)})
		}
	case "who":
		for _, line := range strings.Split(text, "\n") {
			r.Checks = append(r.Checks, map[string]interface{}{"name": "login_session", "status": "pass", "detail": redactSSHInspect(line)})
		}
	case "process":
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "PID") || strings.HasPrefix(line, "Linux") {
				continue
			}
			r.Checks = append(r.Checks, map[string]interface{}{"name": "process", "status": "pass", "detail": redactSSHInspect(line)})
		}
	default:
		r.Checks = append(r.Checks, map[string]interface{}{"name": name, "status": "pass"})
	}
}
func redactSSHInspect(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 {
			return ' '
		}
		return r
	}, s)
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}
func sshInspectFingerprint(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}
func marshalSSHInspectReport(r *SSHInspectReport) (string, error) {
	b, e := json.Marshal(r)
	return string(b), e
}
