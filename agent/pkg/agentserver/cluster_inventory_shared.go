package agentserver

import (
	"regexp"
)

var InventoryNamespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
