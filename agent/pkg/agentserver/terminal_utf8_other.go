//go:build !linux && !darwin

package agentserver

import "os"

func enablePTYUTF8(_ *os.File) {}
