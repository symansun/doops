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

const machineLoginSyntheticGrantID = "cgr_machine_login"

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
		p.cleanup()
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
	if h == nil || h.store == nil {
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
	resolved, err := h.store.AuthorizeCredentialUse(CredentialUseRequest{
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
			_ = h.store.MarkCredentialMaterializationCleaned(matReq)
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
	if managed, mErr := h.store.resolveMachineManagedSSHCredential(auth, req.MachineID); mErr != nil {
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

	login, err := h.store.resolveMachineLogin(auth, req.MachineID, req.Username)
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
			_ = h.store.MarkCredentialMaterializationCleaned(matReq)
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

func parseSSHParamsFromToolArgs(raw json.RawMessage) (api.SSHParams, error) {
	var p api.SSHParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return api.SSHParams{}, fmt.Errorf("invalid SSH arguments")
	}
	if strings.TrimSpace(p.SSHAuthHandle) != "" {
		return api.SSHParams{}, fmt.Errorf("ssh_auth_handle is gateway-managed")
	}
	if strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return api.SSHParams{}, fmt.Errorf("choose either machine_id or credential_ref, not both")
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
	isOpen := strings.EqualFold(strings.TrimSpace(p.Op), "open")
	hasSSH := strings.TrimSpace(p.SSHHost) != "" || strings.TrimSpace(p.MachineID) != "" || strings.TrimSpace(p.CredentialRef) != ""
	if !isOpen && hasSSH {
		return terminalToolParams{}, false, fmt.Errorf("SSH target parameters are only valid for terminal op=open")
	}
	if hasSSH && strings.TrimSpace(p.CredentialRef) != "" && strings.TrimSpace(p.MachineID) != "" {
		return terminalToolParams{}, false, fmt.Errorf("choose either machine_id or credential_ref, not both")
	}
	return p, isOpen && hasSSH, nil
}
