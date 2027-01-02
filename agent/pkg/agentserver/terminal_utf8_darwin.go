//go:build darwin

package agentserver

import (
	"os"

	"golang.org/x/sys/unix"
)

// enablePTYUTF8 开启 PTY 线路规程的 IUTF8 标志，确保规范模式下 Backspace 按完整 UTF-8 字符删除而非按单字节截断中文。
func enablePTYUTF8(ptmx *os.File) {
	if ptmx == nil {
		return
	}
	termios, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TIOCGETA)
	if err != nil {
		return
	}
	if termios.Iflag&unix.IUTF8 != 0 {
		return
	}
	termios.Iflag |= unix.IUTF8
	_ = unix.IoctlSetTermios(int(ptmx.Fd()), unix.TIOCSETA, termios)
}

func ptyKernelCanonicalNoEcho(ptmx *os.File) bool {
	if ptmx == nil {
		return false
	}
	termios, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TIOCGETA)
	if err != nil {
		return false
	}
	return (termios.Lflag&unix.ICANON) != 0 && (termios.Lflag&unix.ECHO) == 0
}

func ptyForegroundInHostNamespace(_ *os.File) bool { return false }
