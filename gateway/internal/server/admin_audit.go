package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Only identifiers and typed control metadata may enter the admin audit.
// Request/response bodies, names, URLs, configuration and error text must not.
type adminAuditMetadata struct {
	Route      string `json:"route"`
	Method     string `json:"method"`
	ResourceID string `json:"resource_id,omitempty"`
	UserID     string `json:"subject_user_id,omitempty"`
	Action     string `json:"action,omitempty"`
	PluginID   string `json:"plugin_id,omitempty"`
	ScenarioID string `json:"scenario_id,omitempty"`
	Disabled   *bool  `json:"disabled,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type adminAuditInput struct {
	ID         string `json:"id"`
	UserID     string `json:"user_id"`
	User       string `json:"user"`
	Cluster    string `json:"cluster"`
	Instance   string `json:"instance"`
	SessionID  string `json:"session_id"`
	Action     string `json:"action"`
	PluginID   string `json:"plugin_id"`
	ScenarioID string `json:"scenario_id"`
	Disabled   *bool  `json:"disabled"`
	Enabled    *bool  `json:"enabled"`
}

var adminAuditIDPattern = regexp.MustCompile(`^(usr_[a-f0-9]{24}|tok_[a-f0-9]{24}|repo_[a-f0-9]{24}|route_[a-f0-9]{24}|job_[a-f0-9]{20}|sw_[a-f0-9]{20}|wh_[a-f0-9]{24}|dlv_[a-f0-9]{24}|op-[a-f0-9]{24}|audit-[1-9][0-9]*|[0-9]+)$`)
var adminAuditLabelPattern = regexp.MustCompile(`^[a-zA-Z0-9_.*-]{1,128}$`)
var adminAuditActionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
var adminAuditPluginIDPattern = regexp.MustCompile(`^(doops\.[a-z][a-z0-9-]{1,30}|skill\.[a-z0-9][a-z0-9-]{0,62})$`)
var adminAuditScenarioIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,40}$`)

func adminAuditID(value string) string {
	if adminAuditIDPattern.MatchString(value) {
		return value
	}
	return ""
}

func adminAuditLabel(value string) string {
	if adminAuditLabelPattern.MatchString(value) {
		return value
	}
	return ""
}

func adminAuditMatch(pattern *regexp.Regexp, value string) string {
	value = strings.TrimSpace(value)
	if pattern.MatchString(value) {
		return value
	}
	return ""
}

func (m adminAuditMetadata) summary() string {
	data, _ := json.Marshal(m)
	return string(data)
}

// Probe the same completion write before dispatch, without publishing a false
// success. The pending event remains durable if execution or completion fails.

type adminAuditResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *adminAuditResponse) Header() http.Header { return w.header }

func (w *adminAuditResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *adminAuditResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.body.Write(data)
}

func (h *GatewayHub) auditAdminMutation(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth, err := h.authenticateUser(r)
		if err != nil {
			h.writeUserAuthError(w, r, err)
			return
		}
		isAdmin := h.adminStore.UserIsPlatformAdmin(auth.UserID)
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			if !isAdmin {
				logAuthForbidden(h.securityAudit, r, auth, "admin_required")
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			if r.Method == http.MethodGet && (route == "/v1/admin/users" || route == "/v1/admin/tokens" || route == "/v1/admin/grants") {
				now := time.Now().UTC()
				key := "adminread\x00" + auth.UserID + "\x00" + auth.ClientIP + "\x00" + route
				if h.securityAudit == nil || h.securityAudit.allow(key, now) {
					log.Printf("[gateway] admin read: user_id=%s username=%s token_id=%s remote=%s route=%s",
						auth.UserID, sanitizeAuditUsername(auth.UserName), auth.TokenID, sanitizeAuditClientIP(auth.ClientIP), route)
				}
			}
			next(w, r)
			return
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		var input adminAuditInput
		payload, bodyErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		r.Body = io.NopCloser(bytes.NewReader(payload))
		if json.Unmarshal(payload, &input) != nil {
			input = adminAuditInput{}
		}
		resourceID := adminAuditID(strings.TrimSpace(r.URL.Query().Get("id")))
		if resourceID == "" {
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			for i := len(parts) - 1; i >= 0; i-- {
				if candidate := adminAuditID(parts[i]); candidate != "" {
					resourceID = candidate
					break
				}
			}
		}
		metadata := adminAuditMetadata{Route: route, Method: r.Method,
			ResourceID: resourceID,
			UserID:     adminAuditID(input.UserID),
			Action:     adminAuditMatch(adminAuditActionPattern, input.Action),
			PluginID:   adminAuditMatch(adminAuditPluginIDPattern, input.PluginID),
			ScenarioID: adminAuditMatch(adminAuditScenarioIDPattern, input.ScenarioID),
			Disabled:   input.Disabled, Enabled: input.Enabled}
		if metadata.ResourceID == "" {
			metadata.ResourceID = adminAuditID(input.ID)
		}
		if isAdmin && metadata.UserID == "" && input.User != "" {
			if user, err := h.adminStore.FindUserByNameAny(input.User); err == nil {
				metadata.UserID = user.ID
			}
		}
		if metadata.UserID == "" && route == "/v1/admin/users" && r.Method == http.MethodDelete && strings.HasPrefix(metadata.ResourceID, "usr_") {
			metadata.UserID = metadata.ResourceID
		}
		if enabled := r.URL.Query().Get("enabled"); enabled == "true" || enabled == "false" {
			value := enabled == "true"
			metadata.Enabled = &value
		}
		startedAt := time.Now().UTC()
		cluster, instance := input.Cluster, input.Instance
		session := "admin-" + strings.ReplaceAll(strings.TrimPrefix(route, "/v1/admin/"), "/", "-")
		if route == "/v1/admin/tokens" && r.Method == http.MethodPost {
			session = "admin-token-create"
		}
		id, err := h.adminStore.startMutationAudit(AuditEvent{
			Action:  ActionAdmin,
			Cluster: adminAuditLabel(cluster), Instance: adminAuditLabel(instance),
			Session: session, CommandSummary: metadata.summary(),
		}.withAuth(auth))
		if err != nil {
			http.Error(w, "audit_unavailable", http.StatusServiceUnavailable)
			return
		}
		response := &adminAuditResponse{header: make(http.Header)}
		completed := false
		defer func() {
			if !completed {
				_ = h.adminStore.FinishAudit(id, AuditFinish{Status: "error", Error: "handler_interrupted"})
			}
		}()
		if bodyErr != nil {
			http.Error(response, "invalid request body", http.StatusBadRequest)
		} else if !isAdmin {
			http.Error(response, "Forbidden", http.StatusForbidden)
		} else {
			r = r.WithContext(contextWithInternalAuditAuth(r.Context(), auth))
			next(response, r)
		}
		if response.status == 0 {
			response.status = http.StatusOK
		}
		var result struct {
			ID      json.RawMessage `json:"id"`
			UserID  string          `json:"user_id"`
			TokenID string          `json:"token_id"`
			OK      *bool           `json:"ok"`
			IsError bool            `json:"isError"`
			Error   json.RawMessage `json:"error"`
		}
		if response.status < 400 && json.Unmarshal(response.body.Bytes(), &result) == nil {
			if result.OK != nil && !*result.OK || result.IsError ||
				len(result.Error) != 0 && string(result.Error) != "null" && string(result.Error) != `""` {
				response.status = http.StatusBadGateway
			} else {
				var resourceID string
				if json.Unmarshal(result.ID, &resourceID) != nil {
					resourceID = string(result.ID)
				}
				if value := adminAuditID(resourceID); value != "" {
					metadata.ResourceID = value
				}
				if value := adminAuditID(result.TokenID); value != "" {
					metadata.ResourceID = value
				}
				if value := adminAuditID(result.UserID); value != "" {
					metadata.UserID = value
				}
			}
		}
		metadata.HTTPStatus = response.status
		status, category := "success", ""
		if response.status >= 300 {
			status, category = "error", fmt.Sprintf("http_%d", response.status)
			if response.status == http.StatusForbidden {
				status = "forbidden"
			}
		}
		completed = true
		if err := h.adminStore.FinishAudit(id, AuditFinish{
			Status: status, Error: category, CommandSummary: metadata.summary(),
			BytesIn: int64(len(payload)), BytesOut: int64(response.body.Len()), EndedAt: time.Now().UTC(),
		}); err != nil {
			http.Error(w, "audit_completion_failed; mutation outcome requires verification", http.StatusServiceUnavailable)
			return
		}
		emitAdminMutationWebhookEvent(h, auth, r, route, id, metadata, adminAuditLabel(cluster), adminAuditLabel(instance), status, category, startedAt)
		for key, values := range response.header {
			w.Header()[key] = values
		}
		w.WriteHeader(response.status)
		_, _ = w.Write(response.body.Bytes())
	}
}

// ScopeGrant identifies one authorized (cluster, instance) target scope.
// "*" is the only wildcard.
type ScopeGrant struct {
	Cluster  string
	Instance string
}

type GatewayAction string

const (
	ActionAll                  GatewayAction = "*"
	ActionTargetUse            GatewayAction = "target:use"
	ActionExec                 GatewayAction = "exec"
	ActionAsk                  GatewayAction = "ask"
	ActionRead                 GatewayAction = "read"
	ActionWrite                GatewayAction = "write"
	ActionPush                 GatewayAction = "push"
	ActionPull                 GatewayAction = "pull"
	ActionInfo                 GatewayAction = "info"
	ActionCheck                GatewayAction = "check"
	ActionClean                GatewayAction = "clean"
	ActionProxy                GatewayAction = "proxy"
	ActionAgentUpgrade         GatewayAction = "agent:upgrade"
	ActionTargetsList          GatewayAction = "targets:list"
	ActionCredentialCreate     GatewayAction = "credential:create"
	ActionCredentialMetadata   GatewayAction = "credential:metadata"
	ActionCredentialGrant      GatewayAction = "credential:grant"
	ActionCredentialUse        GatewayAction = "credential:use"
	ActionCredentialVerify     GatewayAction = "credential:verify"
	ActionCredentialRotate     GatewayAction = "credential:rotate"
	ActionCredentialRevoke     GatewayAction = "credential:revoke"
	ActionCredentialAudit      GatewayAction = "credential:audit"
	ActionAdmin                GatewayAction = "admin"
	ActionAccount              GatewayAction = "account"
	ActionAuthLogin            GatewayAction = "auth:login"
	ActionAuthLogout           GatewayAction = "auth:logout"
	ActionAuthLoginFailed      GatewayAction = "auth:login_failed"
	ActionAuthLoginRateLimited GatewayAction = "auth:login_rate_limited"
	ActionAuthTokenRejected    GatewayAction = "auth:token_rejected"
	ActionAuthForbidden        GatewayAction = "auth:forbidden"
	ActionAgentConnectRejected GatewayAction = "agent:connect_rejected"
	ActionBackgroundCancel     GatewayAction = "background:cancel"
	ActionEdgeAdmin            GatewayAction = "edge:admin"
	ActionEdgeView             GatewayAction = "edge:view"
)

var defaultGatewayUserActions = []GatewayAction{
	ActionTargetUse,
}

// adminPersistence is the persistence boundary used by admin, account,
// token, audit, webhook-management, and agent-orchestration handlers so HTTP
// handlers do not depend on SQL handles or the concrete GatewayStore type.
type adminPersistence interface {
	auditPersistence

	startMutationAudit(AuditEvent) (int64, error)
	ListAuditFiltered(AuditFilter) ([]AuditEvent, error)
	LoadManifestAudit(context.Context, []AuditEvent) error

	UserIsPlatformAdmin(string) bool
	SetUserAdmin(string, bool) error
	CreateUserWithPassword(CreateUserRequest) (GatewayUser, error)
	ListUsers() ([]UserSummary, error)
	FindUserByID(string) (GatewayUser, error)
	FindUserByName(string) (GatewayUser, error)
	FindUserByNameAny(string) (GatewayUser, error)
	SetUserDisabledByAdmin(string, string, bool) error
	DisableUserSelf(string) error
	DeleteUser(string) error
	DeleteUserByAdmin(string, string) error
	SetUserPassword(string, string) error
	ChangeUserPassword(string, string, string) error

	CreateToken(CreateTokenRequest) (CreatedToken, error)
	ListTokens(TokenKind) ([]TokenInfo, error)
	RevokeToken(string) error
	GrantUser(string, ScopeGrant) error
	ListGrants(string) ([]StoredGrant, error)
	DeleteGrant(int64) error

	ListAgentStatus() ([]AgentStatus, error)
	ArchiveAgentStatus(string, string, string, time.Time) (AgentStatus, error)
	UnarchiveAgentStatus(string, string) (AgentStatus, error)
	DeleteOfflineAgentStatus(string, string) (AgentDecommissionResult, error)

	CreateAgentInstance(context.Context, AgentInstanceCreateRequest) (AgentInstance, error)
	GetAgentInstance(context.Context, string) (AgentInstance, error)
	ListAgentInstances(context.Context) ([]AgentInstance, error)
	ListAgentAssignments(context.Context, string) ([]AgentInstanceAssignment, error)
	AssignAgentInstanceWithGrant(context.Context, string, string, string, string) (AgentInstanceAssignment, error)
	RevokeAgentInstanceAssignment(context.Context, string, string) error
	RequestDeleteAgentInstance(context.Context, string, string) (AgentInstance, error)

	CreateWebhookEndpoint(context.Context, WebhookCreateInput) (*WebhookEndpoint, string, error)
	GetWebhookEndpoint(context.Context, string) (*WebhookEndpoint, error)
	ListWebhookEndpoints(context.Context) ([]*WebhookEndpoint, error)
	UpdateWebhookEndpoint(context.Context, string, WebhookUpdateInput) (*WebhookEndpoint, error)
	DeleteWebhookEndpoint(context.Context, string) error
	RotateWebhookSecret(context.Context, string) (string, error)
	EnqueueWebhookTestEvent(context.Context, string, string) (string, error)
	ListWebhookDeliveries(context.Context, string, int) ([]WebhookDelivery, error)
}

var (
	ErrCannotDisableSelf          = errors.New("cannot disable current user")
	ErrCannotDisableLastAdmin     = errors.New("cannot disable the last active admin")
	ErrCannotDeleteSelf           = errors.New("cannot delete current user")
	ErrCannotDeleteLastAdmin      = errors.New("cannot delete the last active admin")
	ErrUserHasActiveCredentials   = errors.New("user owns active credentials")
	ErrUserHasReferencedResources = errors.New("user is referenced by existing credentials or platform resources")
)

// UserSummary 用于管理后台列出用户，附带授权数量统计。
type UserSummary struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Disabled   bool      `json:"disabled"`
	HasPasswrd bool      `json:"has_password"`
	GrantCount int       `json:"grant_count"`
	IsAdmin    bool      `json:"is_admin"`
	CreatedAt  time.Time `json:"created_at"`
}

// StoredGrant 表示一条已落库的授权规则。
type StoredGrant struct {
	ID        int64     `json:"id"`
	UserID    string    `json:"user_id"`
	UserName  string    `json:"user_name,omitempty"`
	Cluster   string    `json:"cluster"`
	Instance  string    `json:"instance"`
	CreatedAt time.Time `json:"created_at"`
}

// TokenInfo 表示一条令牌的元信息（不含明文，明文仅创建时返回一次）。
type TokenInfo struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	UserID     string     `json:"user_id,omitempty"`
	UserName   string     `json:"user_name,omitempty"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Cluster    string     `json:"cluster,omitempty"`
	Instance   string     `json:"instance,omitempty"`
	IssuedVia  string     `json:"issued_via,omitempty"`
	Revoked    bool       `json:"revoked"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	LastUsedIP string     `json:"last_used_ip,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}
