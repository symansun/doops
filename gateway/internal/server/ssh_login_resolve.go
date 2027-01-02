package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const maxSSHJumpHops = 4

var (
	errMachineSSHCredentialNotBound = errors.New("machine_login_not_found")
	errMachineTargetAddressMissing  = errors.New("machine_address_missing")
	errMachineTargetNotFound        = errors.New("machine_not_found")
)

type sshLoginResolveRequest struct {
	Host          string
	Port          int
	Username      string
	CredentialID  string
	CredentialRef string
	MachineID     string
}

type preparedSSHAuth struct {
	Host       string
	Port       int
	Username   string
	AuthHandle string
	cleanup    func()
}

func (p *preparedSSHAuth) Cleanup() {
	if p != nil && p.cleanup != nil {
		fn := p.cleanup
		p.cleanup = nil
		fn()
	}
}

func sshLoginErrorCategory(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errMachineTargetNotFound):
		return "machine_not_found"
	case errors.Is(err, errMachineTargetAddressMissing):
		return "machine_address_missing"
	case errors.Is(err, errMachineSSHCredentialNotBound):
		return "machine_login_not_found"
	case errors.Is(err, ErrSecretKeyUnavailable):
		return "credential_key_unavailable"
	case errors.Is(err, ErrCredentialTargetUnenrolled):
		return "credential_target_unenrolled"
	default:
		cat := credentialErrorCategory(err)
		if cat != "" {
			return cat
		}
		return "ssh_auth_unavailable"
	}
}

// prepareSSHRuntimeAuth unifies machine inventory login accounts and managed
// opaque credentials into a single Gateway->Agent private RuntimeEnvOnly
// materialization for both doops_ssh and doops_terminal(op=open).
func (h *GatewayHub) prepareSSHRuntimeAuth(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID string,
	req sshLoginResolveRequest,
) (*preparedSSHAuth, error) {
	if h == nil || h.runtimeStore == nil {
		return nil, errors.New("ssh_auth_unavailable")
	}
	credID := strings.TrimSpace(req.CredentialID)
	credRef := strings.TrimSpace(req.CredentialRef)
	machineID := strings.TrimSpace(req.MachineID)
	if (credID != "" || credRef != "") && machineID != "" {
		return nil, errors.New("ssh_auth_source_conflict: choose either machine_id or credential_ref, not both")
	}
	if credID == "" && credRef == "" && machineID == "" {
		return &preparedSSHAuth{
			Host:     strings.TrimSpace(req.Host),
			Port:     req.Port,
			Username: strings.TrimSpace(req.Username),
			cleanup:  func() {},
		}, nil
	}

	if machineID != "" {
		return h.prepareMachineSSHAuth(ctx, auth, cluster, instance, sessionID, req)
	}
	return h.prepareManagedCredentialSSHAuth(ctx, auth, cluster, instance, sessionID, req)
}

func (h *GatewayHub) prepareManagedCredentialSSHAuth(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID string,
	req sshLoginResolveRequest,
) (*preparedSSHAuth, error) {
	credID := strings.TrimSpace(req.CredentialID)
	credRef := strings.TrimSpace(req.CredentialRef)
	if credID == "" && strings.HasPrefix(credRef, "cred_") {
		credID = credRef
		credRef = ""
	}
	if credID != "" {
		if !agentserver.ValidCredentialMetadataToken(credID, 128) {
			return nil, errors.New("credential_reference_invalid")
		}
	} else if !agentserver.ValidCredentialMetadataToken(credRef, 128) {
		return nil, errors.New("credential_reference_invalid")
	}
	resolved, err := h.runtimeStore.AuthorizeCredentialUse(CredentialUseRequest{
		ActorID:      auth.UserID,
		CredentialID: credID,
		Credential:   credRef,
		Scope: agentserver.CredentialGrantScope{
			Cluster:  cluster,
			Instance: instance,
			Use:      agentserver.CredentialUseOpaqueSecret,
		},
	})
	if err != nil {
		return nil, err
	}
	if resolved.Resource.Type != agentserver.CredentialTypeOpaque {
		return nil, errors.New("credential_type_unsupported")
	}
	scope := agentserver.NormalizeCredentialGrantScope(resolved.Grant.Scope)
	scope.Use = agentserver.CredentialUseOpaqueSecret
	ref := agentserver.CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
	mat, matReq, err := h.materializeCredentialVersion(
		ctx, cluster, instance, sessionID,
		resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
		materializeRuntimeEnvOnly,
	)
	if err != nil {
		return nil, err
	}
	if mat.ContextKind != agentserver.RuntimeOpaqueContextKind || !agentserver.ValidRuntimeOpaqueEnvPath(mat.ContextSocket) {
		_ = h.cleanupRuntimeOpaqueVersion(withoutReconnectWait(context.WithoutCancel(ctx)), matReq)
		return nil, errors.New("runtime_opaque_materialization_invalid")
	}
	cleanup := func() {
		cleanCtx, cancel := context.WithTimeout(withoutReconnectWait(context.WithoutCancel(ctx)), 10*time.Second)
		defer cancel()
		if h.cleanupRuntimeOpaqueVersion(cleanCtx, matReq) == nil {
			_ = h.runtimeStore.MarkCredentialMaterializationCleaned(matReq)
		}
	}
	return &preparedSSHAuth{
		Host:       strings.TrimSpace(req.Host),
		Port:       req.Port,
		Username:   strings.TrimSpace(req.Username),
		AuthHandle: mat.ContextSocket,
		cleanup:    cleanup,
	}, nil
}

func (h *GatewayHub) prepareMachineSSHAuth(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID string,
	req sshLoginResolveRequest,
) (*preparedSSHAuth, error) {
	managed, err := h.runtimeStore.resolveMachineManagedSSHCredential(auth, req.MachineID)
	if err != nil {
		return nil, err
	}
	if managed == nil {
		return nil, errMachineSSHCredentialNotBound
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = managed.Address
	}
	port := req.Port
	if port <= 0 {
		port = managed.SSHPort
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = managed.Username
	}
	return h.prepareManagedCredentialSSHAuth(ctx, auth, cluster, instance, sessionID, sshLoginResolveRequest{
		Host:         host,
		Port:         port,
		Username:     username,
		CredentialID: managed.CredentialID,
	})
}

func validateClientSSHJumpHops(hops []api.SSHJumpHop) error {
	if len(hops) > maxSSHJumpHops {
		return fmt.Errorf("ssh_jump_hops exceeds maximum of %d hops", maxSSHJumpHops)
	}
	for i, hop := range hops {
		if strings.TrimSpace(hop.AuthHandle) != "" {
			return fmt.Errorf("ssh_jump_hops[%d].auth_handle is gateway-managed", i)
		}
		if hop.Password != "" || hop.PrivateKeyPEM != "" || hop.Passphrase != "" {
			return fmt.Errorf("ssh_jump_hops[%d] plaintext credentials are not allowed; use machine_id or credential_ref", i)
		}
		if strings.TrimSpace(hop.CredentialRef) != "" && strings.TrimSpace(hop.MachineID) != "" {
			return fmt.Errorf("ssh_jump_hops[%d]: choose either machine_id or credential_ref, not both", i)
		}
	}
	return nil
}

func sshJumpHopsNeedManagedAuth(hops []api.SSHJumpHop) bool {
	for _, hop := range hops {
		if strings.TrimSpace(hop.CredentialRef) != "" || strings.TrimSpace(hop.MachineID) != "" {
			return true
		}
	}
	return false
}

// prepareSSHJumpHopsAuth resolves and materializes independent per-hop managed
// credentials or inventory machine logins for each entry in hops, using distinct
// per-hop session suffixes so multiple hops and the target host never collide
// even when they share the same managed credential.
func (h *GatewayHub) prepareSSHJumpHopsAuth(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID string,
	hops []api.SSHJumpHop,
) ([]api.SSHJumpHop, func(), error) {
	if len(hops) == 0 {
		return hops, func() {}, nil
	}
	baseSession := strings.TrimSpace(sessionID)
	if baseSession == "" {
		baseSession = "ssh"
	}
	resolved := make([]api.SSHJumpHop, len(hops))
	cleanups := make([]func(), 0, len(hops))
	cleaned := false
	runCleanups := func() {
		if cleaned {
			return
		}
		cleaned = true
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	for i, hop := range hops {
		out := hop
		out.Password = ""
		out.PrivateKeyPEM = ""
		out.Passphrase = ""
		out.AuthHandle = ""
		if strings.TrimSpace(hop.CredentialRef) == "" && strings.TrimSpace(hop.MachineID) == "" {
			resolved[i] = out
			continue
		}
		hopSessionID := fmt.Sprintf("%s-hop%d", baseSession, i)
		prepared, err := h.prepareSSHRuntimeAuth(ctx, auth, cluster, instance, hopSessionID, sshLoginResolveRequest{
			Host:          hop.Host,
			Port:          hop.Port,
			Username:      hop.Username,
			CredentialRef: hop.CredentialRef,
			MachineID:     hop.MachineID,
		})
		if err != nil {
			runCleanups()
			return nil, func() {}, err
		}
		cleanups = append(cleanups, prepared.Cleanup)
		out.Host = prepared.Host
		out.Port = prepared.Port
		out.Username = prepared.Username
		out.AuthHandle = prepared.AuthHandle
		out.CredentialRef = ""
		out.MachineID = ""
		resolved[i] = out
	}
	return resolved, runCleanups, nil
}

func parseSSHParamsFromToolArgs(raw json.RawMessage) (api.SSHParams, error) {
	var p api.SSHParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return api.SSHParams{}, fmt.Errorf("invalid SSH arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return api.SSHParams{}, fmt.Errorf("ssh_auth_handle is gateway-managed")
	}
	if strings.TrimSpace(p.SudoAuthHandle) != "" {
		return api.SSHParams{}, fmt.Errorf("sudo_auth_handle is gateway-managed")
	}
	sudoUser := strings.TrimSpace(p.SudoUser)
	if sudoUser != "" && !agentserver.ValidSudoUsername(sudoUser) {
		return api.SSHParams{}, fmt.Errorf("invalid sudo_user")
	}
	if (sudoUser != "" || strings.TrimSpace(p.SudoCredentialRef) != "") && !p.Sudo {
		return api.SSHParams{}, fmt.Errorf("sudo_user and sudo_credential_ref require sudo=true")
	}
	if p.Sudo && len(p.Command) == 0 {
		return api.SSHParams{}, fmt.Errorf("sudo requires a remote command")
	}
	if strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return api.SSHParams{}, fmt.Errorf("choose either machine_id or credential_ref, not both")
	}
	if err := validateClientSSHJumpHops(p.SSHJumpHops); err != nil {
		return api.SSHParams{}, err
	}
	return p, nil
}

func parseShellParamsFromToolArgs(raw json.RawMessage) (api.ShellParams, error) {
	var p api.ShellParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return api.ShellParams{}, fmt.Errorf("invalid shell arguments")
	}
	if strings.TrimSpace(p.SudoAuthHandle) != "" {
		return api.ShellParams{}, fmt.Errorf("sudo_auth_handle is gateway-managed")
	}
	sudoUser := strings.TrimSpace(p.SudoUser)
	if sudoUser != "" && !agentserver.ValidSudoUsername(sudoUser) {
		return api.ShellParams{}, fmt.Errorf("invalid sudo_user")
	}
	if (sudoUser != "" || strings.TrimSpace(p.SudoCredentialRef) != "") && !p.Sudo {
		return api.ShellParams{}, fmt.Errorf("sudo_user and sudo_credential_ref require sudo=true")
	}
	if p.Sudo && strings.TrimSpace(p.Command) == "" {
		return api.ShellParams{}, fmt.Errorf("sudo requires a command")
	}
	return p, nil
}

func parseTerminalSSHRequest(raw json.RawMessage) (agentserver.TerminalToolParams, bool, error) {
	var p agentserver.TerminalToolParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return agentserver.TerminalToolParams{}, false, fmt.Errorf("invalid terminal arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return agentserver.TerminalToolParams{}, false, fmt.Errorf("ssh_auth_handle is gateway-managed")
	}
	if err := validateClientSSHJumpHops(p.SSHJumpHops); err != nil {
		return agentserver.TerminalToolParams{}, false, err
	}
	isOpen := strings.EqualFold(strings.TrimSpace(p.Op), "open")
	hasTarget := strings.TrimSpace(p.SSHHost) != "" || strings.TrimSpace(p.MachineID) != "" || strings.TrimSpace(p.CredentialRef) != ""
	hasSSH := hasTarget || len(p.SSHJumpHops) > 0
	if !isOpen && hasSSH {
		return agentserver.TerminalToolParams{}, false, fmt.Errorf("SSH target parameters are only valid for terminal op=open")
	}
	if len(p.SSHJumpHops) > 0 && !hasTarget {
		return agentserver.TerminalToolParams{}, false, fmt.Errorf("ssh_jump_hops requires an SSH target (ssh_host, machine_id, or credential_ref)")
	}
	if hasSSH && strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return agentserver.TerminalToolParams{}, false, fmt.Errorf("choose either machine_id or credential_ref, not both")
	}
	return p, isOpen && hasSSH, nil
}
