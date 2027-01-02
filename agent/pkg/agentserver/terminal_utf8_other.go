//go:build !linux && !darwin

package agentserver

import "os"

func enablePTYUTF8(_ *os.File) {}

func ptyKernelCanonicalNoEcho(_ *os.File) bool { return false }

func ptyForegroundInHostNamespace(_ *os.File) bool { return false }
