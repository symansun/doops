package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/api"
)

const (
	machineLoginSyntheticGrantID = "cgr_machine_login"
	maxSSHJumpHops               = 4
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
	case errors.Is(err, errMachineLoginTargetUnavailable):
		return "machine_not_found"
	case errors.Is(err, errMachineTargetAddressMissing):
		return "machine_address_missing"
	case errors.Is(err, errMachineLoginNotFound):
		return "machine_login_not_found"
	case errors.Is(err, errMachineLoginUsernameRequired):
		return err.Error()
	case errors.Is(err, ErrSecretKeyUnavailable):
		return "machine_login_key_unavailable"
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
		return h.prepareMachineVaultSSHAuth(ctx, auth, cluster, instance, sessionID, req)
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
		if !validCredentialMetadataToken(credID, 128) {
			return nil, errors.New("credential_reference_invalid")
		}
	} else if !validCredentialMetadataToken(credRef, 128) {
		return nil, errors.New("credential_reference_invalid")
	}
	resolved, err := h.runtimeStore.AuthorizeCredentialUse(CredentialUseRequest{
		ActorID:      auth.UserID,
		CredentialID: credID,
		Credential:   credRef,
		Scope: CredentialGrantScope{
			Cluster:  cluster,
			Instance: instance,
			Use:      CredentialUseOpaqueSecret,
		},
	})
	if err != nil {
		return nil, err
	}
	if resolved.Resource.Type != CredentialTypeOpaque {
		return nil, errors.New("credential_type_unsupported")
	}
	scope := normalizeCredentialGrantScope(resolved.Grant.Scope)
	scope.Use = CredentialUseOpaqueSecret
	ref := CredentialPlanReference{Name: resolved.Resource.Name, Scope: scope}
	mat, matReq, err := h.materializeCredentialVersion(
		ctx, cluster, instance, sessionID,
		resolved.Resource, resolved.Version, "", resolved.Grant.ID, ref,
		materializeRuntimeEnvOnly,
	)
	if err != nil {
		return nil, err
	}
	if mat.ContextKind != runtimeOpaqueContextKind || !validRuntimeOpaqueEnvPath(mat.ContextSocket) {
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

func (h *GatewayHub) prepareMachineVaultSSHAuth(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID string,
	req sshLoginResolveRequest,
) (*preparedSSHAuth, error) {
	// Prefer a managed opaque credential bound in inventory_machine_credentials
	// so 1-to-N credential reuse, rotation, and revocation flow through the
	// standard Credentials Center lifecycle.
	if managed, mErr := h.runtimeStore.resolveMachineManagedSSHCredential(auth, req.MachineID); mErr != nil {
		return nil, mErr
	} else if managed != nil {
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

	login, err := h.runtimeStore.resolveMachineLogin(auth, req.MachineID, req.Username)
	if err != nil {
		return nil, err
	}
	if agent := h.getAgent(cluster, instance); agent != nil && agent.TokenID == "" && !h.opts.AllowUnenrolledCredentialDelivery {
		return nil, fmt.Errorf("%w: target %s", ErrCredentialTargetUnenrolled, tunnelKey(cluster, instance))
	}

	data := map[string]string{
		"username": login.Username,
		"password": login.Password,
	}
	payloadBytes, err := json.Marshal(map[string]map[string]string{"data": data})
	if err != nil {
		return nil, err
	}
	defer clear(payloadBytes)

	requiredKeys := []string{"password", "username"}
	sort.Strings(requiredKeys)
	scope := CredentialGrantScope{
		Cluster:      cluster,
		Instance:     instance,
		Namespace:    "doops",
		Use:          CredentialUseOpaqueSecret,
		RequiredKeys: requiredKeys,
	}
	matReq := CredentialMaterializeRequest{
		SessionID:      sessionID,
		Cluster:        cluster,
		Instance:       instance,
		CredentialID:   login.CredentialID,
		GrantID:        machineLoginSyntheticGrantID,
		VersionID:      login.VersionID,
		CredentialType: CredentialTypeOpaque,
		Scope:          scope,
		RequiredKeys:   requiredKeys,
		Payload:        json.RawMessage(payloadBytes),
		RuntimeEnvOnly: true,
	}
	toolArgs, err := credentialToolArguments(matReq)
	if err != nil {
		return nil, errors.New("credential_request_encode_failed")
	}
	resultText, err := h.RunInternalToolCall(ctx, cluster, instance, "doops_credential_materialize", toolArgs)
	if err != nil {
		return nil, err
	}
	var mat CredentialMaterialization
	if err := json.Unmarshal([]byte(strings.TrimSpace(resultText)), &mat); err != nil {
		return nil, errors.New("credential_materialization_result_invalid")
	}
	if mat.CredentialID != login.CredentialID || mat.VersionID != login.VersionID ||
		mat.Status != "verified" || mat.ContextKind != runtimeOpaqueContextKind ||
		!validRuntimeOpaqueEnvPath(mat.ContextSocket) {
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

	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = login.Address
	}
	return &preparedSSHAuth{
		Host:       host,
		Port:       req.Port,
		Username:   login.Username,
		AuthHandle: mat.ContextSocket,
		cleanup:    cleanup,
	}, nil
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
	if sudoUser != "" && !validSudoUsername(sudoUser) {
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
	if sudoUser != "" && !validSudoUsername(sudoUser) {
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

func parseTerminalSSHRequest(raw json.RawMessage) (terminalToolParams, bool, error) {
	var p terminalToolParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return terminalToolParams{}, false, fmt.Errorf("invalid terminal arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return terminalToolParams{}, false, fmt.Errorf("ssh_auth_handle is gateway-managed")
	}
	if err := validateClientSSHJumpHops(p.SSHJumpHops); err != nil {
		return terminalToolParams{}, false, err
	}
	isOpen := strings.EqualFold(strings.TrimSpace(p.Op), "open")
	hasTarget := strings.TrimSpace(p.SSHHost) != "" || strings.TrimSpace(p.MachineID) != "" || strings.TrimSpace(p.CredentialRef) != ""
	hasSSH := hasTarget || len(p.SSHJumpHops) > 0
	if !isOpen && hasSSH {
		return terminalToolParams{}, false, fmt.Errorf("SSH target parameters are only valid for terminal op=open")
	}
	if len(p.SSHJumpHops) > 0 && !hasTarget {
		return terminalToolParams{}, false, fmt.Errorf("ssh_jump_hops requires an SSH target (ssh_host, machine_id, or credential_ref)")
	}
	if hasSSH && strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return terminalToolParams{}, false, fmt.Errorf("choose either machine_id or credential_ref, not both")
	}
	return p, isOpen && hasSSH, nil
}
