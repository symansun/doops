package server

import (
	"time"

	"github.com/user/doops/agent/pkg/protocol"
	"github.com/user/doops/agent/pkg/release"
)

const (
	structuredSSHProtocol         = protocol.StructuredSSHProtocol
	structuredSSHSchema           = protocol.StructuredSSHSchema
	nativeSSHProtocol             = protocol.NativeSSHProtocol
	nativeSSHSchema               = protocol.NativeSSHSchema
	managedSudoProtocol           = protocol.ManagedSudoProtocol
	managedSudoSchema             = protocol.ManagedSudoSchema
	executionLifecycleProtocol    = protocol.ExecutionLifecycleProtocol
	executionLifecycleSchema      = protocol.ExecutionLifecycleSchema
	registryAuthfileProtocol      = protocol.RegistryAuthfileProtocol
	registryAuthfileSchema        = protocol.RegistryAuthfileSchema
	cosSnapshotExecutableProtocol = protocol.COSSnapshotExecutableProtocol
	cosSnapshotExecutableSchema   = protocol.COSSnapshotExecutableSchema
	toolDeadlineProtocol          = protocol.ToolDeadlineProtocol
	toolDeadlineSchema            = protocol.ToolDeadlineSchema
	delegateUpgradeProtocol       = protocol.DelegateUpgradeProtocol
	delegateUpgradeSchema         = protocol.DelegateUpgradeSchema
	credentialPlanProtocolV2      = protocol.CredentialPlanProtocolV2
	credentialPlanDeclarationV3   = protocol.CredentialPlanDeclarationV3
)

func delegateUpgradeCapability() map[string]interface{} { return protocol.DelegateUpgradeCapability() }
func delegateUpgradeCapabilityCompatible(value interface{}) bool {
	return protocol.DelegateUpgradeCapabilityCompatible(value)
}
func toolDeadlineCapability() map[string]interface{} { return protocol.ToolDeadlineCapability() }
func toolDeadlineCapabilityCompatible(value interface{}) bool {
	return protocol.ToolDeadlineCapabilityCompatible(value)
}
func cosSnapshotExecutableCapability() map[string]interface{} {
	return protocol.COSSnapshotExecutableCapability()
}
func cosSnapshotExecutableCapabilityCompatible(value interface{}) bool {
	return protocol.COSSnapshotExecutableCapabilityCompatible(value)
}
func registryAuthfileCapability() map[string]interface{} {
	return protocol.RegistryAuthfileCapability()
}
func registryAuthfileCapabilityCompatible(value interface{}) bool {
	return protocol.RegistryAuthfileCapabilityCompatible(value)
}
func structuredSSHCapability() map[string]interface{} { return protocol.StructuredSSHCapability() }
func structuredSSHCapabilityCompatible(value interface{}) bool {
	return protocol.StructuredSSHCapabilityCompatible(value)
}
func nativeSSHCapability() map[string]interface{} { return protocol.NativeSSHCapability() }
func nativeSSHCapabilityCompatible(value interface{}) bool {
	return protocol.NativeSSHCapabilityCompatible(value)
}
func managedSudoCapability() map[string]interface{} { return protocol.ManagedSudoCapability() }
func managedSudoCapabilityCompatible(value interface{}) bool {
	return protocol.ManagedSudoCapabilityCompatible(value)
}
func executionLifecycleCapability() map[string]interface{} {
	return protocol.ExecutionLifecycleCapability()
}
func executionLifecycleCapabilityCompatible(value interface{}) bool {
	return protocol.ExecutionLifecycleCapabilityCompatible(value)
}
func capabilityMatches(value interface{}, expected map[string]interface{}) bool {
	return protocol.CapabilityMatches(value, expected)
}
func credentialPlanCapability() map[string]interface{} { return protocol.CredentialPlanCapability() }
func credentialPlanCapabilityCompatible(value interface{}) bool {
	return protocol.CredentialPlanCapabilityCompatible(value)
}

func clientCapabilitiesFor(agent *GatewayAgent, detachedTimeout time.Duration) map[string]interface{} {
	protocols := map[string]interface{}{}
	if agent != nil && agent.StructuredSSH {
		protocols[structuredSSHProtocol] = structuredSSHCapability()
	}
	if agent != nil && agent.NativeSSH {
		protocols[nativeSSHProtocol] = nativeSSHCapability()
	}
	if agent != nil && agent.ManagedSudo {
		protocols[managedSudoProtocol] = managedSudoCapability()
	}
	if agent != nil && agent.ExecutionLifecycle {
		protocols[executionLifecycleProtocol] = executionLifecycleCapability()
	}
	if agent != nil && agent.ToolDeadline {
		protocols[toolDeadlineProtocol] = toolDeadlineCapability()
	}
	if agent != nil && agent.UpgradeAudit {
		protocols[upgradeAuditProtocol] = upgradeAuditCapability()
	}
	if agent != nil && agent.DelegateUpgrade {
		protocols[delegateUpgradeProtocol] = delegateUpgradeCapability()
	}
	capabilities := map[string]interface{}{
		"tools": map[string]interface{}{},
		"gatewayProtocols": map[string]interface{}{
			cosSnapshotExecutableProtocol: cosSnapshotExecutableCapability(),
			detachedBackgroundProtocol:    detachedBackgroundCapability(detachedTimeout),
		},
	}
	if agent != nil && release.ValidCommit(agent.ReleaseCommit) {
		capabilities["releaseCommit"] = agent.ReleaseCommit
	}
	if agent != nil && agent.ReleaseVersion != "" {
		capabilities["releaseVersion"] = agent.ReleaseVersion
	}
	if len(protocols) != 0 {
		capabilities["protocols"] = protocols
	}
	return capabilities
}
