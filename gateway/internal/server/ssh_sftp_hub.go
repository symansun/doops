package server

import (
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"strings"
)

const (
	sshFXPStat      = 17
	sshFXFailure    = 4
	sshFXBadMessage = 5
)

// parseSSHSFTPParamsFromToolArgs validates client-submitted doops_ssh_sftp
// arguments at Gateway admission before credential materialization or relay.
func parseSSHSFTPParamsFromToolArgs(raw json.RawMessage) (api.SSHSFTPParams, error) {
	var p api.SSHSFTPParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return api.SSHSFTPParams{}, errors.New("invalid SSH SFTP arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return api.SSHSFTPParams{}, errors.New("ssh_auth_handle is gateway-managed")
	}
	if strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return api.SSHSFTPParams{}, errors.New("choose either machine_id or credential_ref, not both")
	}
	if err := validateClientSSHJumpHops(p.JumpHops); err != nil {
		return api.SSHSFTPParams{}, err
	}
	if _, err := agentserver.ValidateSSHSFTPRequest(p); err != nil {
		return api.SSHSFTPParams{}, err
	}
	return p, nil
}
