package server

import (
	"github.com/user/doops/agent/internal/dispatcher"
	"github.com/user/doops/agent/pkg/protocol"
)

func init() {
	dispatcher.Redactor = protocol.RedactSecretText
	dispatcher.MatchedCap = protocol.UTF8Head
}
