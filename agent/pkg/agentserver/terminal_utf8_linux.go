//go:build linux

package agentserver

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// enablePTYUTF8 开启 PTY 线路规程的 IUTF8 标志，确保规范模式下 Backspace 按完整 UTF-8 字符删除而非按单字节截断中文。
func enablePTYUTF8(ptmx *os.File) {
	if ptmx == nil {
		return
	}
	termios, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TCGETS)
	if err != nil {
		return
	}
	if termios.Iflag&unix.IUTF8 != 0 {
		return
	}
	termios.Iflag |= unix.IUTF8
	_ = unix.IoctlSetTermios(int(ptmx.Fd()), unix.TCSETS, termios)
}

// ptyKernelCanonicalNoEcho reports true when the kernel PTY line discipline is
// in canonical mode with ECHO disabled (e.g. sudo, passwd, mysql -p, stty -echo).
// Note: interactive GNU Readline disables both ICANON and ECHO while echoing in
// userspace, so non-canonical mode relies on stdout echo verification instead.
func ptyKernelCanonicalNoEcho(ptmx *os.File) bool {
	if ptmx == nil {
		return false
	}
	termios, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TCGETS)
	if err != nil {
		return false
	}
	return (termios.Lflag&unix.ICANON) != 0 && (termios.Lflag&unix.ECHO) == 0
}

// ptyForegroundInHostNamespace detects when the foreground process group on a
// local PTY has entered a different mount namespace from doops-agent (for
// example after an operator runs `nsenter -t 1 -m -u -i -n -p bash`).
func ptyForegroundInHostNamespace(ptmx *os.File) bool {
	if ptmx == nil {
		return false
	}
	pgrp, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPGRP)
	if err != nil || pgrp <= 0 {
		return false
	}
	selfNS, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil || selfNS == "" {
		return false
	}
	fgNS, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", pgrp))
	if err != nil || fgNS == "" {
		return false
	}
	return fgNS != selfNS
}
