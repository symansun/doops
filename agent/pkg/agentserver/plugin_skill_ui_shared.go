package agentserver

import (
	"regexp"
)

var (
	PluginMCPToolNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)
)
