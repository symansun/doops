package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

func parseCOSBoolEnv(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func isPrivateOrClusterInternalCOSEndpoint(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local") || strings.HasSuffix(host, ".cluster.local") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.IsLoopback() || addr.IsPrivate()
}

// loadGatewayCOSConfig reads the object-store settings from the Gateway process.
// Callers cannot choose the bucket, endpoint, or keys; a credential name on the
// request is ignored.
func loadGatewayCOSConfig() (cosSecret, error) {
	secret := cosSecret{
		AccessKeyID:     strings.TrimSpace(os.Getenv("DOOPS_COS_ACCESS_KEY_ID")),
		SecretAccessKey: strings.TrimSpace(os.Getenv("DOOPS_COS_SECRET_ACCESS_KEY")),
		Endpoint:        strings.TrimSpace(os.Getenv("DOOPS_COS_ENDPOINT")),
		Region:          strings.TrimSpace(os.Getenv("DOOPS_COS_REGION")),
		Bucket:          strings.TrimSpace(os.Getenv("DOOPS_COS_BUCKET")),
		ForcePathStyle:  parseCOSBoolEnv("DOOPS_COS_FORCE_PATH_STYLE"),
	}
	if secret.Endpoint == "" {
		secret.Endpoint = cosDefaultEndpoint
	}
	if secret.Region == "" {
		secret.Region = cosDefaultRegion
	}
	if secret.AccessKeyID == "" || secret.SecretAccessKey == "" || secret.Bucket == "" {
		return cosSecret{}, agentserver.CosFail(cosErrNotConfigured)
	}
	lowerEndpoint := strings.ToLower(secret.Endpoint)
	if !strings.HasPrefix(lowerEndpoint, "https://") {
		if !(parseCOSBoolEnv("DOOPS_COS_ALLOW_INSECURE_HTTP") && isPrivateOrClusterInternalCOSEndpoint(secret.Endpoint)) {
			return cosSecret{}, agentserver.CosFail(cosErrCredentialInvalid)
		}
	}
	return secret, nil
}

func (h *ClientService) handleCOSToolCall(ctx context.Context, auth TokenAuth, cluster, instance string, req api.JSONRPCRequest, params api.ToolCallParams, writeJSON func(interface{}) error) error {
	if err := h.runtimeStore.validateUserTokenAuth(auth); err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return writeJSON(agentserver.BuildErrorResponse(req.ID, -32001, authFailureCode(err)))
		}
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "gateway_auth_unavailable"))
	}
	if !h.runtimeStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32003, "forbidden"))
	}
	var args struct {
		SessionID  string `json:"session_id"`
		Credential string `json:"credential"`
		Operation  string `json:"operation"`
		Kind       string `json:"kind"`
		Path       string `json:"path"`
		Size       int64  `json:"size"`
		ContentB64 string `json:"content_b64"`
	}
	if err := json.Unmarshal(params.Arguments, &args); err != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, cosErrCredentialInvalid))
	}
	body, err := decodeCOSBody(args.ContentB64)
	if err != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32602, formatCOSError(err)))
	}
	summary := "doops_cos operation=" + strings.TrimSpace(args.Operation)
	if path := strings.TrimSpace(args.Path); path != "" {
		summary += " path=" + path
	}
	auditID, auditErr := h.runtimeStore.StartAudit(AuditEvent{
		Cluster:        cluster,
		Instance:       instance,
		Action:         cosAuditAction(args.Operation),
		Session:        strings.TrimSpace(args.SessionID),
		CommandSummary: summary,
		StartedAt:      time.Now().UTC(),
	}.withAuth(auth))
	if auditErr != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "audit_unavailable"))
	}
	relayBaseURL := cosRelayBaseURLFromContext(ctx)
	service := cosService{
		load: func(string, string, string, string) (cosSecret, error) {
			return loadGatewayCOSConfig()
		},
		open: func(ctx context.Context, secret cosSecret) (cosBucket, error) {
			bucket, err := openCOSBucket(ctx, secret)
			if err != nil {
				return nil, err
			}
			return wrapCOSBucketForRelay(bucket, secret, relayBaseURL), nil
		},
		sync: func(ctx context.Context, cluster, instance, session string, files []agentserver.CosSyncFile) (string, error) {
			if h.registry.Get(cluster, instance) == nil {
				return "", agentserver.CosFail(cosErrWorkspaceNotSync)
			}
			_, err := h.RunInternalToolCall(ctx, cluster, instance, "doops_cos_sync", map[string]interface{}{
				"session_id": session,
				"files":      files,
			})
			return "synced", err
		},
	}
	result, callErr := service.Handle(ctx, cosCall{
		ActorID:    auth.UserID,
		Cluster:    cluster,
		Instance:   instance,
		SessionID:  args.SessionID,
		Credential: args.Credential,
		Operation:  args.Operation,
		Kind:       args.Kind,
		Path:       args.Path,
		Size:       args.Size,
		Body:       body,
	})
	status, errMsg := "success", ""
	if callErr != nil {
		status = "error"
		errMsg = formatCOSError(callErr)
	}
	if err := h.runtimeStore.FinishAudit(auditID, AuditFinish{
		Status:  status,
		Error:   errMsg,
		EndedAt: time.Now().UTC(),
	}); err != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, "audit_unavailable"))
	}
	if callErr != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, errMsg))
	}
	fields, err := cosResultFields(result)
	if err != nil {
		return writeJSON(agentserver.BuildErrorResponse(req.ID, -32603, cosErrPutFailed))
	}
	text := "cos " + strings.TrimSpace(args.Operation)
	if result.Key != "" {
		text += " " + result.Key
	}
	if result.WorkspaceStatus != "" {
		text += " workspace=" + result.WorkspaceStatus
	}
	return writeJSON(agentserver.BuildStructuredSuccessResponse(req.ID, text, fields))
}

func cosAuditAction(operation string) GatewayAction {
	switch strings.TrimSpace(operation) {
	case "presign_get", "get", "probe":
		return ActionRead
	case "sync":
		return ActionPush
	default:
		return ActionWrite
	}
}

func cosToolName(name string) bool {
	return name == "doops_cos"
}
