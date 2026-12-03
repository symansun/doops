//go:build !linux && !darwin

package server

import "os"

func enablePTYUTF8(_ *os.File) {}
