package agentserver

import (
	"github.com/user/doops/protocol/protocol"
)

const (
	NativeSSHProtocol             = protocol.NativeSSHProtocol
	ManagedSudoProtocol           = protocol.ManagedSudoProtocol
	SshStdinProtocol              = protocol.SSHStdinProtocol
	ShellStdinProtocol            = protocol.ShellStdinProtocol
	SshSFTPExecProtocol           = protocol.SSHSFTPExecProtocol
	RegistryAuthfileProtocol      = protocol.RegistryAuthfileProtocol
	CosSnapshotExecutableProtocol = protocol.COSSnapshotExecutableProtocol
	ToolDeadlineProtocol          = protocol.ToolDeadlineProtocol
	DelegateUpgradeProtocol       = protocol.DelegateUpgradeProtocol
)

func DelegateUpgradeCapability() map[string]interface{} { return protocol.DelegateUpgradeCapability() }

func ToolDeadlineCapability() map[string]interface{} { return protocol.ToolDeadlineCapability() }

func CosSnapshotExecutableCapability() map[string]interface{} {
	return protocol.COSSnapshotExecutableCapability()
}

func RegistryAuthfileCapability() map[string]interface{} {
	return protocol.RegistryAuthfileCapability()
}

func StructuredSSHCapability() map[string]interface{} { return protocol.StructuredSSHCapability() }

func NativeSSHCapability() map[string]interface{} { return protocol.NativeSSHCapability() }

func ManagedSudoCapability() map[string]interface{} { return protocol.ManagedSudoCapability() }

func SshStdinCapability() map[string]interface{} { return protocol.SSHStdinCapability() }

func ShellStdinCapability() map[string]interface{} { return protocol.ShellStdinCapability() }

func SshSFTPExecCapability() map[string]interface{} { return protocol.SSHSFTPExecCapability() }

func ExecutionLifecycleCapability() map[string]interface{} {
	return protocol.ExecutionLifecycleCapability()
}

func CredentialPlanCapability() map[string]interface{} { return protocol.CredentialPlanCapability() }
