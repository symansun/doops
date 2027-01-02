package agentserver

import (
	"github.com/user/doops/protocol/protocol"
)

const UpgradeAuditProtocol = protocol.UpgradeAuditProtocol

func UpgradeAuditCapability() map[string]interface{} {
	return protocol.UpgradeAuditCapability()
}
