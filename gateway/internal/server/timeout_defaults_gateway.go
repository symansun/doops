package server

import (
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
)

type CredentialType = agentserver.CredentialType
type CredentialUse = agentserver.CredentialUse

const (
	CredentialTypeRegistry       = agentserver.CredentialTypeRegistry
	CredentialTypeTLS            = agentserver.CredentialTypeTLS
	CredentialTypeOpaque         = agentserver.CredentialTypeOpaque
	CredentialTypeHelmRepository = agentserver.CredentialTypeHelmRepository
	CredentialTypeGitToken       = agentserver.CredentialTypeGitToken
	CredentialTypeModelProvider  = agentserver.CredentialTypeModelProvider

	CredentialUseImagePull     = agentserver.CredentialUseImagePull
	CredentialUseGitCheckout   = agentserver.CredentialUseGitCheckout
	CredentialUseHelmPull      = agentserver.CredentialUseHelmPull
	CredentialUseTLS           = agentserver.CredentialUseTLS
	CredentialUseOpaqueSecret  = agentserver.CredentialUseOpaqueSecret
	CredentialUseDatabase      = agentserver.CredentialUseDatabase
	CredentialUseModelProvider = agentserver.CredentialUseModelProvider
)

func OperationTimeout() time.Duration          { return agentserver.OperationTimeout() }
func DetachedTaskTimeout() time.Duration       { return agentserver.DetachedTaskTimeout() }
func TargetQueueTimeout() time.Duration        { return agentserver.TargetQueueTimeout() }
func TargetReconnectGrace() time.Duration      { return agentserver.TargetReconnectGrace() }
func ShutdownDrainTimeout() time.Duration      { return agentserver.ShutdownDrainTimeout() }
func MonitorTick() time.Duration               { return agentserver.MonitorTick() }
func HTTPShutdownTimeout() time.Duration       { return agentserver.HTTPShutdownTimeout() }
func HTTPReadHeaderTimeout() time.Duration     { return agentserver.HTTPReadHeaderTimeout() }
func HTTPIdleTimeout() time.Duration           { return agentserver.HTTPIdleTimeout() }
func AgentHeartbeatFlush() time.Duration       { return agentserver.AgentHeartbeatFlush() }
func OfflineReaperInterval() time.Duration     { return agentserver.OfflineReaperInterval() }
func AuditRetentionInterval() time.Duration    { return agentserver.AuditRetentionInterval() }
func ExpiredTokenSweepInterval() time.Duration { return agentserver.ExpiredTokenSweepInterval() }
