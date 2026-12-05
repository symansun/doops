package server

import (
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type sshKeepAliveMode string

const (
	sshKeepAliveOff sshKeepAliveMode = "off"
	sshKeepAliveTCP sshKeepAliveMode = "tcp"
	sshKeepAliveSSH sshKeepAliveMode = "ssh"
)

const (
	defaultSSHTCPKeepAliveIdle     = 20 * time.Second
	defaultSSHTCPKeepAliveInterval = 10 * time.Second
	defaultSSHTCPKeepAliveCount    = 3

	defaultSSHKeepAliveInterval   = 20 * time.Second
	defaultSSHKeepAliveTimeout    = 10 * time.Second
	defaultSSHKeepAliveSettle     = 2 * time.Second
	defaultSSHKeepAliveMaxFailure = 3
)

// resolveSSHKeepAliveMode resolves DOOPS_SSH_KEEPALIVE=off|tcp|ssh (default tcp).
func resolveSSHKeepAliveMode(getenv func(string) string) sshKeepAliveMode {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.ToLower(strings.TrimSpace(getenv("DOOPS_SSH_KEEPALIVE")))
	switch raw {
	case "off", "0", "false", "none":
		return sshKeepAliveOff
	case "ssh":
		return sshKeepAliveSSH
	case "", "tcp":
		return sshKeepAliveTCP
	default:
		return sshKeepAliveTCP
	}
}

func sshTCPKeepAliveConfig() net.KeepAliveConfig {
	return net.KeepAliveConfig{
		Enable:   true,
		Idle:     defaultSSHTCPKeepAliveIdle,
		Interval: defaultSSHTCPKeepAliveInterval,
		Count:    defaultSSHTCPKeepAliveCount,
	}
}

// newSSHNetDialer builds a net.Dialer configured for the resolved keepalive mode.
func newSSHNetDialer(timeout time.Duration, mode sshKeepAliveMode) *net.Dialer {
	if mode == sshKeepAliveOff {
		return &net.Dialer{
			Timeout:   timeout,
			KeepAlive: -1,
			KeepAliveConfig: net.KeepAliveConfig{
				Enable: false,
			},
		}
	}
	return &net.Dialer{
		Timeout:         timeout,
		KeepAlive:       defaultSSHTCPKeepAliveIdle,
		KeepAliveConfig: sshTCPKeepAliveConfig(),
	}
}

// applySSHTCPKeepAlive applies OS-level TCP KeepAlive settings directly on a
// dialed *net.TCPConn according to the active mode.
func applySSHTCPKeepAlive(conn net.Conn, mode sshKeepAliveMode) error {
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok || tcpConn == nil {
		return nil
	}
	if mode == sshKeepAliveOff {
		return tcpConn.SetKeepAlive(false)
	}
	if err := tcpConn.SetKeepAliveConfig(sshTCPKeepAliveConfig()); err != nil {
		// Fallback for platforms that do not expose full KeepAliveConfig tuning.
		if kaErr := tcpConn.SetKeepAlive(true); kaErr != nil {
			return kaErr
		}
		return tcpConn.SetKeepAlivePeriod(defaultSSHTCPKeepAliveIdle)
	}
	return nil
}

type sshKeepAliveRequester interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error)
	Wait() error
}

type sshKeepAliveOptions struct {
	Interval               time.Duration
	Timeout                time.Duration
	SettleDelay            time.Duration
	SkipInitialProbe       bool
	MaxConsecutiveFailures int
	OnDegraded             func(reason string)
	OnPingResult           func(ok bool, err error)
}

type sshKeepAliveHandle struct {
	stopCh      chan struct{}
	doneCh      chan struct{}
	stopOnce    sync.Once
	pingPending atomic.Int32
	degraded    atomic.Bool
	pingCount   atomic.Int64
	skipCount   atomic.Int64
}

func (h *sshKeepAliveHandle) Stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		close(h.stopCh)
	})
}

func (h *sshKeepAliveHandle) Done() <-chan struct{} {
	if h == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return h.doneCh
}

func (h *sshKeepAliveHandle) Degraded() bool {
	if h == nil {
		return false
	}
	return h.degraded.Load()
}

func (h *sshKeepAliveHandle) PingCount() int64 {
	if h == nil {
		return 0
	}
	return h.pingCount.Load()
}

func (h *sshKeepAliveHandle) SkipCount() int64 {
	if h == nil {
		return 0
	}
	return h.skipCount.Load()
}

type sshKeepAlivePingResult struct {
	ok      bool
	err     error
	initial bool
}

// startSSHKeepAlive runs a single-flight keepalive@openssh.com probe loop for
// DOOPS_SSH_KEEPALIVE=ssh. It uses an atomic.Int32 CAS guard (pingPending) so
// slow responses never stack overlapping SendRequest calls, and degrades
// cleanly (stopping SSH-level pings without dropping the live session) if the
// peer rejects or repeatedly fails keepalive@openssh.com.
func startSSHKeepAlive(client sshKeepAliveRequester, opts sshKeepAliveOptions) *sshKeepAliveHandle {
	h := &sshKeepAliveHandle{
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	if client == nil {
		close(h.doneCh)
		return h
	}
	if opts.Interval <= 0 {
		opts.Interval = defaultSSHKeepAliveInterval
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultSSHKeepAliveTimeout
	}
	if opts.SettleDelay <= 0 && !opts.SkipInitialProbe {
		opts.SettleDelay = defaultSSHKeepAliveSettle
	}
	if opts.MaxConsecutiveFailures <= 0 {
		opts.MaxConsecutiveFailures = defaultSSHKeepAliveMaxFailure
	}

	// Terminate the keepalive loop promptly if the SSH transport closes from
	// either side.
	go func() {
		_ = client.Wait()
		h.Stop()
	}()

	go func() {
		defer close(h.doneCh)

		resCh := make(chan sshKeepAlivePingResult, 1)
		var (
			pingTimer       *time.Timer
			pingTimerC      <-chan time.Time
			activeIsInitial bool
			consecutiveFail int
		)
		stopPingTimer := func() {
			if pingTimer != nil {
				if !pingTimer.Stop() {
					select {
					case <-pingTimer.C:
					default:
					}
				}
				pingTimer = nil
				pingTimerC = nil
			}
		}
		defer stopPingTimer()

		armPingTimer := func() {
			stopPingTimer()
			pingTimer = time.NewTimer(opts.Timeout)
			pingTimerC = pingTimer.C
		}

		degrade := func(reason string) {
			h.degraded.Store(true)
			if opts.OnDegraded != nil {
				opts.OnDegraded(reason)
			}
		}

		launchPing := func(isInitial bool) {
			if !h.pingPending.CompareAndSwap(0, 1) {
				h.skipCount.Add(1)
				return
			}
			h.pingCount.Add(1)
			activeIsInitial = isInitial
			armPingTimer()
			go func() {
				defer h.pingPending.Store(0)
				ok, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				select {
				case resCh <- sshKeepAlivePingResult{ok: ok, err: err, initial: isInitial}:
				default:
				}
			}()
		}

		var settleTimer *time.Timer
		var settleC <-chan time.Time
		if !opts.SkipInitialProbe {
			settleTimer = time.NewTimer(opts.SettleDelay)
			settleC = settleTimer.C
			defer func() {
				if settleTimer != nil {
					settleTimer.Stop()
				}
			}()
		}

		ticker := time.NewTicker(opts.Interval)
		defer ticker.Stop()

		for {
			select {
			case <-h.stopCh:
				return

			case <-settleC:
				settleC = nil
				launchPing(true)

			case <-ticker.C:
				launchPing(false)

			case res := <-resCh:
				stopPingTimer()
				if opts.OnPingResult != nil {
					opts.OnPingResult(res.ok, res.err)
				}
				if res.err == nil && res.ok {
					consecutiveFail = 0
					continue
				}
				if res.initial {
					degrade("initial_keepalive_rejected_or_failed")
					return
				}
				consecutiveFail++
				if consecutiveFail >= opts.MaxConsecutiveFailures {
					degrade("consecutive_keepalive_failures")
					return
				}

			case <-pingTimerC:
				pingTimer = nil
				pingTimerC = nil
				if activeIsInitial {
					degrade("initial_keepalive_timeout")
					return
				}
				consecutiveFail++
				if consecutiveFail >= opts.MaxConsecutiveFailures {
					degrade("consecutive_keepalive_timeouts")
					return
				}
				if h.pingPending.Load() == 1 {
					armPingTimer()
				}
			}
		}
	}()

	return h
}
