package server

import (
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
	"github.com/user/doops/protocol/release"
	"time"
)

const (
	structuredSSHProtocol       = protocol.StructuredSSHProtocol
	structuredSSHSchema         = protocol.StructuredSSHSchema
	nativeSSHSchema             = protocol.NativeSSHSchema
	managedSudoSchema           = protocol.ManagedSudoSchema
	sshStdinSchema              = protocol.SSHStdinSchema
	shellStdinSchema            = protocol.ShellStdinSchema
	sshSFTPExecSchema           = protocol.SSHSFTPExecSchema
	executionLifecycleProtocol  = protocol.ExecutionLifecycleProtocol
	executionLifecycleSchema    = protocol.ExecutionLifecycleSchema
	registryAuthfileSchema      = protocol.RegistryAuthfileSchema
	cosSnapshotExecutableSchema = protocol.COSSnapshotExecutableSchema
	toolDeadlineSchema          = protocol.ToolDeadlineSchema
	delegateUpgradeSchema       = protocol.DelegateUpgradeSchema
	credentialPlanProtocolV2    = protocol.CredentialPlanProtocolV2
	credentialPlanDeclarationV3 = protocol.CredentialPlanDeclarationV3
)

func delegateUpgradeCapabilityCompatible(value interface{}) bool {
	return protocol.DelegateUpgradeCapabilityCompatible(value)
}

func toolDeadlineCapabilityCompatible(value interface{}) bool {
	return protocol.ToolDeadlineCapabilityCompatible(value)
}

func cosSnapshotExecutableCapabilityCompatible(value interface{}) bool {
	return protocol.COSSnapshotExecutableCapabilityCompatible(value)
}

func registryAuthfileCapabilityCompatible(value interface{}) bool {
	return protocol.RegistryAuthfileCapabilityCompatible(value)
}

func structuredSSHCapabilityCompatible(value interface{}) bool {
	return protocol.StructuredSSHCapabilityCompatible(value)
}

func nativeSSHCapabilityCompatible(value interface{}) bool {
	return protocol.NativeSSHCapabilityCompatible(value)
}

func managedSudoCapabilityCompatible(value interface{}) bool {
	return protocol.ManagedSudoCapabilityCompatible(value)
}

func sshStdinCapabilityCompatible(value interface{}) bool {
	return protocol.SSHStdinCapabilityCompatible(value)
}

func shellStdinCapabilityCompatible(value interface{}) bool {
	return protocol.ShellStdinCapabilityCompatible(value)
}

func sshSFTPExecCapabilityCompatible(value interface{}) bool {
	return protocol.SSHSFTPExecCapabilityCompatible(value)
}

// checkToolPayloadProtocolSupport centralizes Gateway-side capability gating for
// optional Stdin / SFTP-staging payloads so callers only hit one converged check.
func checkToolPayloadProtocolSupport(agent *GatewayAgent, toolName string, sshArgs api.SSHParams, shellArgs api.ShellParams) string {
	if agent == nil {
		return ""
	}
	switch toolName {
	case "doops_ssh":
		if sshArgs.Stdin != "" && !agent.SSHStdin {
			return fmt.Sprintf("ssh_stdin_unsupported: target Agent does not advertise protocol %q; upgrade the Agent before passing SSH stdin", agentserver.SshStdinProtocol)
		}
		if len(sshArgs.StageFiles) > 0 && !agent.SSHSFTPExec {
			return fmt.Sprintf("ssh_sftp_exec_unsupported: target Agent does not advertise protocol %q; upgrade the Agent before using SFTP staged execution", agentserver.SshSFTPExecProtocol)
		}
	case "doops_shell":
		if shellArgs.Stdin != "" && !agent.ShellStdin {
			return fmt.Sprintf("shell_stdin_unsupported: target Agent does not advertise protocol %q; upgrade the Agent before passing shell stdin", agentserver.ShellStdinProtocol)
		}
	}
	return ""
}

func executionLifecycleCapabilityCompatible(value interface{}) bool {
	return protocol.ExecutionLifecycleCapabilityCompatible(value)
}

func capabilityMatches(value interface{}, expected map[string]interface{}) bool {
	return protocol.CapabilityMatches(value, expected)
}

func credentialPlanCapabilityCompatible(value interface{}) bool {
	return protocol.CredentialPlanCapabilityCompatible(value)
}

func clientCapabilitiesFor(agent *GatewayAgent, detachedTimeout time.Duration) map[string]interface{} {
	protocols := map[string]interface{}{}
	if agent != nil && agent.StructuredSSH {
		protocols[structuredSSHProtocol] = agentserver.StructuredSSHCapability()
	}
	if agent != nil && agent.NativeSSH {
		protocols[agentserver.NativeSSHProtocol] = agentserver.NativeSSHCapability()
	}
	if agent != nil && agent.ManagedSudo {
		protocols[agentserver.ManagedSudoProtocol] = agentserver.ManagedSudoCapability()
	}
	if agent != nil && agent.SSHStdin {
		protocols[agentserver.SshStdinProtocol] = agentserver.SshStdinCapability()
	}
	if agent != nil && agent.ShellStdin {
		protocols[agentserver.ShellStdinProtocol] = agentserver.ShellStdinCapability()
	}
	if agent != nil && agent.SSHSFTPExec {
		protocols[agentserver.SshSFTPExecProtocol] = agentserver.SshSFTPExecCapability()
	}
	if agent != nil && agent.ExecutionLifecycle {
		protocols[executionLifecycleProtocol] = agentserver.ExecutionLifecycleCapability()
	}
	if agent != nil && agent.ToolDeadline {
		protocols[agentserver.ToolDeadlineProtocol] = agentserver.ToolDeadlineCapability()
	}
	if agent != nil && agent.UpgradeAudit {
		protocols[agentserver.UpgradeAuditProtocol] = agentserver.UpgradeAuditCapability()
	}
	if agent != nil && agent.DelegateUpgrade {
		protocols[agentserver.DelegateUpgradeProtocol] = agentserver.DelegateUpgradeCapability()
	}
	capabilities := map[string]interface{}{
		"tools": map[string]interface{}{},
		"gatewayProtocols": map[string]interface{}{
			agentserver.CosSnapshotExecutableProtocol: agentserver.CosSnapshotExecutableCapability(),
			detachedBackgroundProtocol:                detachedBackgroundCapability(detachedTimeout),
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
