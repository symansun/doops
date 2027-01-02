package server

import (
	"context"
	"strings"
	"time"
)

type sshPoolTarget struct {
	Cluster  string
	Instance string
}

// evictSSHPoolForCredentialBestEffort notifies online NativeSSH agents that
// hold grants or materializations for credentialID to immediately evict
// matching idle pooled SSH connections. It is strictly best-effort and never
// fails or delays credential revocation or promotion if an agent is offline or
// does not support doops_ssh_pool_evict.
func (h *GatewayHub) evictSSHPoolForCredentialBestEffort(auth TokenAuth, credentialID string, extraTargets ...sshPoolTarget) {
	if h == nil || h.registry == nil || strings.TrimSpace(credentialID) == "" {
		return
	}
	seen := make(map[string]sshPoolTarget)
	addTarget := func(cluster, instance string) {
		cluster = strings.TrimSpace(cluster)
		instance = strings.TrimSpace(instance)
		if cluster == "" || instance == "" {
			return
		}
		key := cluster + "/" + instance
		if _, ok := seen[key]; !ok {
			seen[key] = sshPoolTarget{Cluster: cluster, Instance: instance}
		}
	}
	for _, t := range extraTargets {
		addTarget(t.Cluster, t.Instance)
	}
	if h.credentialStore != nil {
		if grants, err := h.credentialStore.CredentialGrants(credentialID); err == nil {
			for _, g := range grants {
				addTarget(g.Scope.Cluster, g.Scope.Instance)
			}
		}
	}
	var targets []sshPoolTarget
	for _, t := range seen {
		ag := h.registry.Get(t.Cluster, t.Instance)
		if ag != nil && ag.NativeSSH {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return
	}
	credID := strings.TrimSpace(credentialID)
	baseCtx := withoutReconnectWait(context.Background())
	if strings.TrimSpace(auth.UserID) != "" {
		baseCtx = contextWithInternalAuditAuth(baseCtx, auth)
	}
	ctx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
	defer cancel()
	args := map[string]any{"credential_id": credID}
	for _, t := range targets {
		_, _ = h.RunInternalToolCall(ctx, t.Cluster, t.Instance, "doops_ssh_pool_evict", args)
	}
}
