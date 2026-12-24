package server

import "github.com/user/doops/agent/pkg/protocol"

func utf8Head(s string, max int) string { return protocol.UTF8Head(s, max) }
func utf8Tail(s string, max int) string { return protocol.UTF8Tail(s, max) }
