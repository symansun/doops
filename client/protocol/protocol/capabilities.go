package protocol

import (
	"encoding/json"
	"math"
	"time"
)

const (
	StructuredSSHProtocol         = "structuredSSH"
	StructuredSSHSchema           = "doops.sh/structured-ssh/v1"
	NativeSSHProtocol             = "nativeSSH"
	NativeSSHSchema               = "doops.sh/native-ssh/v1"
	ManagedSudoProtocol           = "managedSudo"
	ManagedSudoSchema             = "doops.sh/managed-sudo/v1"
	SSHStdinProtocol              = "sshStdin"
	SSHStdinSchema                = "doops.sh/ssh-stdin/v1"
	ShellStdinProtocol            = "shellStdin"
	ShellStdinSchema              = "doops.sh/shell-stdin/v1"
	SSHSFTPExecProtocol           = "sshSftpExec"
	SSHSFTPExecSchema             = "doops.sh/ssh-sftp-exec/v1"
	ExecutionLifecycleProtocol    = "executionLifecycle"
	ExecutionLifecycleSchema      = "doops.sh/execution-lifecycle/v1"
	RegistryAuthfileProtocol      = "registryAuthfile"
	RegistryAuthfileSchema        = "doops.sh/registry-authfile/v1"
	COSSnapshotExecutableProtocol = "cosSnapshotExecutable"
	COSSnapshotExecutableSchema   = "doops.sh/cos-snapshot-executable/v1"
	ToolDeadlineProtocol          = "toolDeadline"
	ToolDeadlineSchema            = "doops.sh/tool-deadline/v1"
	DelegateUpgradeProtocol       = "delegateUpgrade"
	DelegateUpgradeSchema         = "doops.sh/delegate-upgrade/v1"
	DetachedBackgroundProtocol    = "detachedBackground"
	DetachedBackgroundSchema      = "doops.sh/detached-background/v1"
	GuardPolicySyncProtocol       = "guardPolicySync"
	GuardPolicySyncSchema         = "doops.sh/guard-policy-sync/v1"
	UpgradeAuditProtocol          = "upgradeAudit"
	CredentialPlanProtocolV2      = "doops.sh/credential-plan/v2"
	CredentialPlanDeclarationV3   = "doops.sh/v3"
)

func CapabilityMatches(value interface{}, expected map[string]interface{}) bool {
	capability, ok := value.(map[string]interface{})
	if !ok || len(capability) != len(expected) {
		return false
	}
	for key, want := range expected {
		if capability[key] != want {
			return false
		}
	}
	return true
}

func DelegateUpgradeCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":  DelegateUpgradeSchema,
		"candidateJob":   true,
		"mirrorSync":     true,
		"autoDiscover":   true,
		"nativeRollback": true,
	}
}

func DelegateUpgradeCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, DelegateUpgradeCapability())
}

func ToolDeadlineCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":  ToolDeadlineSchema,
		"gatewayTimeout": true,
		"timeoutReply":   true,
	}
}

func ToolDeadlineCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, ToolDeadlineCapability())
}

func GuardPolicySyncCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":   GuardPolicySyncSchema,
		"livePush":        true,
		"subcommandAudit": true,
	}
}

func GuardPolicySyncCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, GuardPolicySyncCapability())
}

func COSSnapshotExecutableCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": COSSnapshotExecutableSchema,
		"executable":    true,
	}
}

func COSSnapshotExecutableCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, COSSnapshotExecutableCapability())
}

func RegistryAuthfileCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": RegistryAuthfileSchema,
		"authfileOnly":  true,
	}
}

func RegistryAuthfileCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, RegistryAuthfileCapability())
}

func StructuredSSHCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":  StructuredSSHSchema,
		"tool":           "doops_ssh",
		"structuredArgv": true,
	}
}

func StructuredSSHCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, StructuredSSHCapability())
}

func NativeSSHCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": NativeSSHSchema,
		"passwordAuth":  true,
		"terminalSSH":   true,
	}
}

func NativeSSHCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, NativeSSHCapability())
}

func ManagedSudoCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": ManagedSudoSchema,
		"sshSudo":       true,
		"shellSudo":     true,
	}
}

func ManagedSudoCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, ManagedSudoCapability())
}

func SSHStdinCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": SSHStdinSchema,
		"sshStdin":      true,
	}
}

func SSHStdinCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, SSHStdinCapability())
}

func ShellStdinCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": ShellStdinSchema,
		"shellStdin":    true,
	}
}

func ShellStdinCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, ShellStdinCapability())
}

func SSHSFTPExecCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": SSHSFTPExecSchema,
		"sftpStageExec": true,
	}
}

func SSHSFTPExecCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, SSHSFTPExecCapability())
}

func ExecutionLifecycleCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":      ExecutionLifecycleSchema,
		"terminalResponse":   true,
		"backgroundLifetime": true,
		"promptCancellation": true,
	}
}

func ExecutionLifecycleCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, ExecutionLifecycleCapability())
}

func CredentialPlanCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":            CredentialPlanProtocolV2,
		"declarationSchemaVersion": CredentialPlanDeclarationV3,
		"sourceRevision":           true,
		"targetBinding":            true,
		"sessionBinding":           true,
		"buildDefinition":          true,
	}
}

func CredentialPlanCapabilityCompatible(value interface{}) bool {
	return CapabilityMatches(value, CredentialPlanCapability())
}

func DetachedBackgroundCapability(maxDuration time.Duration) map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion": DetachedBackgroundSchema,
		"maxDuration":   maxDuration.String(),
	}
}

func UpgradeAuditCapability() map[string]interface{} {
	return map[string]interface{}{"version": 1, "structuredResult": true}
}

func UpgradeAuditCapabilityCompatible(value interface{}) bool {
	capability, ok := value.(map[string]interface{})
	if !ok {
		return false
	}
	version, valid := positiveNumericID(capability["version"])
	return valid && version == 1 && capability["structuredResult"] == true
}

func positiveNumericID(value interface{}) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), n > 0
	case int64:
		return n, n > 0
	case float64:
		if n <= 0 || math.Trunc(n) != n || n > float64(math.MaxInt64) {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil && i > 0
	default:
		return 0, false
	}
}
