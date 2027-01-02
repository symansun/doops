package server

import (
	"context"
	"errors"
	"strings"
)

func prepareManagedCredentialSudoAuth(
	h *GatewayHub,
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID, credRef string,
) (*preparedSSHAuth, error) {
	if h == nil || h.runtimeStore == nil {
		return nil, errors.New("ssh_auth_unavailable")
	}
	return h.prepareManagedCredentialSSHAuth(ctx, auth, cluster, instance, sessionID, sshLoginResolveRequest{
		CredentialRef: strings.TrimSpace(credRef),
	})
}
