package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
)

const (
	ampAuthConfigEnv           = "DOOPS_AMP_AUTH_CONFIG"
	ampLocalLoginModeAdminOnly = "admin_only"
	ampLocalLoginModeAll       = "all"
	ampLocalLoginModeDisabled  = "disabled"

	ampTargetGrantModeLocal = "local"
	ampTargetGrantModeSync  = "amp_sync"

	ampUserProvisioningJIT          = "jit"
	ampUserProvisioningExistingOnly = "existing_only"

	tokenIssuedViaAMPLogin = "amp-login"
)

// ampAuthConfig defines the optional server-side AMP Web login connector
// loaded from DOOPS_AMP_AUTH_CONFIG. It stays isolated from console UI plugin
// tables and adds zero MongoDB collections.
type ampAuthConfig struct {
	BaseURL               string   `json:"base_url"`
	AppCode               string   `json:"app_code"`
	TenantID              string   `json:"tenant_id"`
	DisplayName           string   `json:"display_name,omitempty"`
	LocalLoginMode        string   `json:"local_login_mode,omitempty"`
	TargetGrantMode       string   `json:"target_grant_mode,omitempty"`
	UserProvisioningMode  string   `json:"user_provisioning_mode,omitempty"`
	AdminPermissions      []string `json:"admin_permissions,omitempty"`
	AccessPermissions     []string `json:"access_permissions,omitempty"`
	AdminRoles            []string `json:"admin_roles,omitempty"`
	AccessRoles           []string `json:"access_roles,omitempty"`
	TargetResourceField   string   `json:"target_resource_field,omitempty"`
	UsernamePrefix        string   `json:"username_prefix,omitempty"`
	MatchExistingUsername *bool    `json:"match_existing_username,omitempty"`
	TimeoutSeconds        int      `json:"timeout_seconds,omitempty"`
	AllowInsecureHTTP     bool     `json:"allow_insecure_http,omitempty"`

	client *http.Client `json:"-"`
}

type ampAuthPlugin struct {
	hub       *GatewayHub
	config    ampAuthConfig
	enabled   bool
	configErr error
}

func newAMPAuthPlugin(h *GatewayHub) *ampAuthPlugin {
	cfg, enabled, err := loadAMPAuthConfig()
	if err != nil {
		log.Printf("[gateway] AMP auth plugin configuration error: %v", err)
	}
	return &ampAuthPlugin{
		hub:       h,
		config:    cfg,
		enabled:   enabled,
		configErr: err,
	}
}

func loadAMPAuthConfig() (ampAuthConfig, bool, error) {
	file := strings.TrimSpace(os.Getenv(ampAuthConfigEnv))
	if file == "" {
		return ampAuthConfig{}, false, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return ampAuthConfig{}, true, fmt.Errorf("read %s: %w", ampAuthConfigEnv, err)
	}
	if len(raw) > 1<<20 {
		return ampAuthConfig{}, true, errors.New("AMP auth configuration exceeds 1 MiB limit")
	}
	var cfg ampAuthConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return ampAuthConfig{}, true, fmt.Errorf("parse AMP auth configuration: %w", err)
	}
	if err := cfg.normalizeAndValidate(); err != nil {
		return ampAuthConfig{}, true, err
	}
	cfg.client = &http.Client{
		Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return cfg, true, nil
}

func (c *ampAuthConfig) normalizeAndValidate() error {
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	c.AppCode = strings.TrimSpace(c.AppCode)
	c.TenantID = strings.TrimSpace(c.TenantID)
	c.DisplayName = strings.TrimSpace(c.DisplayName)
	c.LocalLoginMode = strings.ToLower(strings.TrimSpace(c.LocalLoginMode))
	c.TargetGrantMode = strings.ToLower(strings.TrimSpace(c.TargetGrantMode))
	c.UserProvisioningMode = strings.ToLower(strings.TrimSpace(c.UserProvisioningMode))
	c.TargetResourceField = strings.TrimSpace(c.TargetResourceField)
	c.UsernamePrefix = strings.TrimSpace(c.UsernamePrefix)

	if c.BaseURL == "" {
		return errors.New("base_url is required")
	}
	parsed, err := url.Parse(c.BaseURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("base_url must be a clean http(s) URL without credentials or query")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !c.AllowInsecureHTTP || !isLoopbackHost(parsed.Hostname()) {
			return errors.New("base_url must use https for non-loopback hosts")
		}
	default:
		return errors.New("base_url scheme must be https")
	}

	if c.AppCode == "" || strings.ContainsAny(c.AppCode, " \t\r\n/\\?#") {
		return errors.New("app_code is required and must not contain path/control characters")
	}
	if c.TenantID == "" || strings.ContainsAny(c.TenantID, " \t\r\n/\\?#") {
		return errors.New("tenant_id is required and must not contain path/control characters")
	}
	if c.DisplayName == "" {
		c.DisplayName = "AMP 统一登录"
	}
	if c.LocalLoginMode == "" {
		c.LocalLoginMode = ampLocalLoginModeAdminOnly
	}
	switch c.LocalLoginMode {
	case ampLocalLoginModeAdminOnly, ampLocalLoginModeAll, ampLocalLoginModeDisabled:
	default:
		return fmt.Errorf("invalid local_login_mode %q", c.LocalLoginMode)
	}
	if c.TargetGrantMode == "" {
		c.TargetGrantMode = ampTargetGrantModeLocal
	}
	switch c.TargetGrantMode {
	case ampTargetGrantModeLocal, ampTargetGrantModeSync:
	default:
		return fmt.Errorf("invalid target_grant_mode %q", c.TargetGrantMode)
	}
	if c.UserProvisioningMode == "" {
		c.UserProvisioningMode = ampUserProvisioningJIT
	}
	switch c.UserProvisioningMode {
	case ampUserProvisioningJIT, ampUserProvisioningExistingOnly:
	default:
		return fmt.Errorf("invalid user_provisioning_mode %q", c.UserProvisioningMode)
	}
	if c.UsernamePrefix == "" {
		c.UsernamePrefix = "amp:"
	}
	if len(c.AdminPermissions) == 0 && len(c.AdminRoles) == 0 {
		c.AdminPermissions = []string{"doops:platform:admin"}
	}
	if len(c.AccessPermissions) == 0 && len(c.AccessRoles) == 0 {
		c.AccessPermissions = []string{"doops:console:access"}
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 10
	}
	if c.TimeoutSeconds > 30 {
		c.TimeoutSeconds = 30
	}
	return nil
}

func (p *ampAuthPlugin) localLoginMode() string {
	if p == nil || !p.enabled || p.configErr != nil {
		return ampLocalLoginModeAll
	}
	return p.config.LocalLoginMode
}

type ampPublicConfigResponse struct {
	Enabled              bool     `json:"enabled"`
	DisplayName          string   `json:"display_name,omitempty"`
	AppCode              string   `json:"app_code,omitempty"`
	TenantID             string   `json:"tenant_id,omitempty"`
	LocalLoginMode       string   `json:"local_login_mode"`
	TargetGrantMode      string   `json:"target_grant_mode,omitempty"`
	UserProvisioningMode string   `json:"user_provisioning_mode,omitempty"`
	LoginMethods         []string `json:"login_methods,omitempty"`
	AMPReachable         *bool    `json:"amp_reachable,omitempty"`
}

func (p *ampAuthPlugin) handleConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if p == nil || !p.enabled {
		agentserver.WriteJSONHTTP(w, ampPublicConfigResponse{
			Enabled:        false,
			LocalLoginMode: ampLocalLoginModeAll,
		})
		return
	}
	if p.configErr != nil {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:      "unavailable",
			Code:       "amp_auth_unavailable",
			AuthDomain: "gateway",
			Message:    "AMP 认证插件配置异常，请联系管理员检查配置",
		})
		return
	}
	methods, reachable := p.fetchAMPLoginMethods(r.Context())
	agentserver.WriteJSONHTTP(w, ampPublicConfigResponse{
		Enabled:              true,
		DisplayName:          p.config.DisplayName,
		AppCode:              p.config.AppCode,
		TenantID:             p.config.TenantID,
		LocalLoginMode:       p.config.LocalLoginMode,
		TargetGrantMode:      p.config.TargetGrantMode,
		UserProvisioningMode: p.config.UserProvisioningMode,
		LoginMethods:         methods,
		AMPReachable:         &reachable,
	})
}

type ampLoginRequest struct {
	Username     string `json:"username,omitempty"`
	Password     string `json:"password,omitempty"`
	SessionToken string `json:"session_token,omitempty"`
	Name         string `json:"name,omitempty"`
}

type ampSessionInfo struct {
	UnionID   string
	Username  string
	TenantID  string
	ExpiresAt time.Time
}

type ampPermissionGrant struct {
	RoleKey         string   `json:"roleKey"`
	PermissionCodes []string `json:"permissionCodes"`
	Status          string   `json:"status"`
	Scope           struct {
		Type        string `json:"type"`
		TenantID    any    `json:"tenantId"`
		AppCode     string `json:"appCode"`
		Constraints []struct {
			Field    string   `json:"field"`
			Operator string   `json:"operator"`
			Values   []string `json:"values"`
		} `json:"constraints"`
	} `json:"scope"`
	Role struct {
		RoleKey         string   `json:"roleKey"`
		Name            string   `json:"name"`
		PermissionCodes []string `json:"permissionCodes"`
		Status          string   `json:"status"`
	} `json:"role"`
}

func (p *ampAuthPlugin) handleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if p == nil || !p.enabled {
		agentserver.WriteDoopsError(w, http.StatusNotFound, "", agentserver.DoopsErrorResponse{
			Error:      "not_found",
			Code:       "amp_auth_disabled",
			AuthDomain: "gateway",
			Message:    "AMP 登录插件未开启",
		})
		return
	}
	if p.configErr != nil || p.config.client == nil {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:      "unavailable",
			Code:       "amp_auth_unavailable",
			AuthDomain: "gateway",
			Message:    "AMP 认证插件配置异常，请联系管理员检查配置",
		})
		return
	}
	var req ampLoginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:      "bad_request",
			Code:       "amp_login_invalid_request",
			AuthDomain: "gateway",
			Message:    "AMP 登录请求格式无效",
		})
		return
	}

	h := p.hub
	now := time.Now().UTC()
	clientIP := requestClientIP(r, h.opts.ConsoleForwardSecret, now)
	userAgent := sanitizeAuditUserAgent(r.UserAgent())
	rateKey := strings.TrimSpace(req.Username)
	if rateKey == "" {
		rateKey = "amp-session-exchange"
	}
	attemptedUser := sanitizeAuditUsername(rateKey)
	if wait := h.loginFailures.retryAfter(clientIP, rateKey, now, h.opts.LoginFailureLimit, h.opts.LoginFailureWindow); wait > 0 {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       attemptedUser,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginRateLimited,
			Session:        "amp-login",
			CommandSummary: "auth:amp_login_rate_limited",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "gateway_login_rate_limited",
			EndedAt: time.Now().UTC(),
		})
		retryAfter := 1 + int((wait-1)/time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		agentserver.WriteDoopsError(w, http.StatusTooManyRequests, "", agentserver.DoopsErrorResponse{
			Error:      "rate_limited",
			Code:       "gateway_login_rate_limited",
			AuthDomain: "gateway",
			Message:    "登录尝试过于频繁，请稍后重试",
		})
		return
	}

	sessionToken := strings.TrimSpace(req.SessionToken)
	if sessionToken == "" {
		if strings.TrimSpace(req.Username) == "" || req.Password == "" {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
				Error:      "bad_request",
				Code:       "amp_login_missing_credentials",
				AuthDomain: "gateway",
				Message:    "请提供 AMP 用户名和密码，或有效的 AMP 会话令牌",
			})
			return
		}
		var err error
		sessionToken, err = p.createAMPSession(r.Context(), strings.TrimSpace(req.Username), req.Password)
		if err != nil {
			status, code, msg := classifyAMPError(err, true)
			if status == http.StatusUnauthorized {
				h.loginFailures.record(clientIP, rateKey, now, h.opts.LoginFailureWindow)
			}
			h.recordBestEffortAuthAudit(AuditEvent{
				Username:       attemptedUser,
				ClientIP:       clientIP,
				UserAgent:      userAgent,
				Action:         ActionAuthLoginFailed,
				Session:        "amp-login",
				CommandSummary: "auth:amp_login_failed " + code,
				StartedAt:      now,
			}, AuditFinish{
				Status:  "error",
				Error:   code,
				EndedAt: time.Now().UTC(),
			})
			agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
				Error:      "unauthorized",
				Code:       code,
				AuthDomain: "gateway",
				Message:    msg,
			})
			return
		}
	}

	sessionInfo, err := p.fetchAMPSession(r.Context(), sessionToken)
	if err != nil {
		status, code, msg := classifyAMPError(err, false)
		if status == http.StatusUnauthorized {
			h.loginFailures.record(clientIP, rateKey, now, h.opts.LoginFailureWindow)
		}
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       attemptedUser,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "amp-login",
			CommandSummary: "auth:amp_session_verify_failed " + code,
			StartedAt:      now,
		}, AuditFinish{
			Status:  "error",
			Error:   code,
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:      "unauthorized",
			Code:       code,
			AuthDomain: "gateway",
			Message:    msg,
		})
		return
	}
	if sessionInfo.TenantID != "" && sessionInfo.TenantID != p.config.TenantID {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       sanitizeAuditUsername(sessionInfo.UnionID),
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "amp-login",
			CommandSummary: "auth:amp_login_failed amp_tenant_mismatch",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "amp_tenant_mismatch",
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:      "forbidden",
			Code:       "amp_tenant_mismatch",
			AuthDomain: "gateway",
			Message:    "当前 AMP 会话所属租户与 DoOps 配置不匹配",
		})
		return
	}

	grants, err := p.fetchAMPPermissions(r.Context(), sessionToken)
	if err != nil {
		status, code, msg := classifyAMPError(err, false)
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       sanitizeAuditUsername(sessionInfo.UnionID),
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "amp-login",
			CommandSummary: "auth:amp_permissions_failed " + code,
			StartedAt:      now,
		}, AuditFinish{
			Status:  "error",
			Error:   code,
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:      "unavailable",
			Code:       code,
			AuthDomain: "gateway",
			Message:    msg,
		})
		return
	}

	hasAccess, isAdmin, desiredTargets := p.evaluateAMPGrants(grants)
	if !hasAccess {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       sanitizeAuditUsername(sessionInfo.UnionID),
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "amp-login",
			CommandSummary: "auth:amp_login_failed amp_access_denied",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "amp_access_denied",
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:      "forbidden",
			Code:       "amp_access_denied",
			AuthDomain: "gateway",
			Message:    "当前 AMP 账号未被授予 DoOps 控制台访问权限，请联系管理员在 AMP 中分配角色",
		})
		return
	}

	user, status, code, msg := p.resolveAndSyncUser(sessionInfo, isAdmin, desiredTargets)
	if code != "" {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       sanitizeAuditUsername(sessionInfo.UnionID),
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "amp-login",
			CommandSummary: "auth:amp_login_failed " + code,
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   code,
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{
			Error:      "forbidden",
			Code:       code,
			AuthDomain: "gateway",
			Message:    msg,
		})
		return
	}

	h.loginFailures.reset(clientIP, rateKey, now)

	store := h.authPersistence()
	tokenName := strings.TrimSpace(req.Name)
	if tokenName == "" {
		tokenName = "amp login"
	}
	expiresAt := time.Now().UTC().Add(h.opts.LoginTokenTTL)
	if !sessionInfo.ExpiresAt.IsZero() && sessionInfo.ExpiresAt.After(time.Now().UTC()) && sessionInfo.ExpiresAt.Before(expiresAt) {
		expiresAt = sessionInfo.ExpiresAt.UTC()
	}
	token, err := store.CreateToken(CreateTokenRequest{
		Kind:      TokenKindUser,
		UserID:    user.ID,
		Name:      tokenName,
		ExpiresAt: expiresAt,
		IssuedVia: tokenIssuedViaAMPLogin,
	})
	if err != nil {
		http.Error(w, "failed to create token", http.StatusInternalServerError)
		return
	}
	if err := h.recordStrictAuthAudit(AuditEvent{
		UserID:         user.ID,
		Username:       user.Name,
		TokenID:        token.ID,
		TokenName:      token.Name,
		ClientIP:       clientIP,
		UserAgent:      userAgent,
		Action:         ActionAuthLogin,
		Session:        "amp-login",
		CommandSummary: fmt.Sprintf("auth:amp_login admin=%t target_sync=%s", isAdmin, p.config.TargetGrantMode),
		StartedAt:      now,
	}, AuditFinish{
		Status:  "success",
		EndedAt: time.Now().UTC(),
	}); err != nil {
		_ = store.RevokeToken(token.ID)
		http.Error(w, "audit_unavailable", http.StatusServiceUnavailable)
		return
	}
	store.TouchTokenUsage(token.ID, clientIP, time.Now().UTC())
	emitAuthWebhookEvent(h, r, ActionAuthLogin, user.ID, user.Name, clientIP, "success", "", "/v1/auth/amp/login")

	agentserver.WriteJSONHTTP(w, gatewayLoginResponse{
		Token:     token.Plaintext,
		TokenID:   token.ID,
		TokenType: string(TokenKindUser),
		Username:  user.Name,
		Name:      token.Name,
		IssuedAt:  tokenTimePtr(token.CreatedAt),
		CreatedAt: tokenTimePtr(token.CreatedAt),
		ExpiresAt: tokenTimePtr(token.ExpiresAt),
	})
}

func (p *ampAuthPlugin) resolveAndSyncUser(info ampSessionInfo, isAdmin bool, desiredTargets []ScopeGrant) (GatewayUser, int, string, string) {
	adminStore := p.hub.adminStore
	if adminStore == nil {
		return GatewayUser{}, http.StatusServiceUnavailable, "gateway_auth_unavailable", "Gateway 用户存储不可用"
	}
	localName := p.config.UsernamePrefix + info.UnionID

	var (
		user  GatewayUser
		found bool
	)
	candidates := []string{localName}
	matchExisting := p.config.MatchExistingUsername == nil || *p.config.MatchExistingUsername
	if p.config.UserProvisioningMode == ampUserProvisioningExistingOnly || matchExisting {
		if info.UnionID != localName {
			candidates = append(candidates, info.UnionID)
		}
		if info.Username != "" && info.Username != localName && info.Username != info.UnionID {
			candidates = append(candidates, info.Username)
		}
	}
	for _, candidate := range candidates {
		u, err := adminStore.FindUserByNameAny(candidate)
		if err == nil {
			user = u
			found = true
			break
		}
		if !errors.Is(err, sql.ErrNoRows) && !strings.Contains(strings.ToLower(err.Error()), "no rows") && !strings.Contains(strings.ToLower(err.Error()), "not found") {
			return GatewayUser{}, http.StatusServiceUnavailable, "gateway_auth_unavailable", "Gateway 用户查询失败"
		}
	}

	if !found {
		if p.config.UserProvisioningMode == ampUserProvisioningExistingOnly {
			return GatewayUser{}, http.StatusForbidden, "amp_user_not_provisioned", "当前 AMP 账号尚未在 DoOps 中绑定本地用户，请联系管理员"
		}
		created, err := adminStore.CreateUserWithPassword(CreateUserRequest{Name: localName})
		if err != nil {
			return GatewayUser{}, http.StatusInternalServerError, "amp_user_provision_failed", "创建 AMP 映射用户失败"
		}
		user = created
	} else {
		// Verify user is not disabled (FindUserByName only returns active users).
		if _, err := adminStore.FindUserByName(user.Name); err != nil {
			return GatewayUser{}, http.StatusUnauthorized, "gateway_login_user_disabled", "该 DoOps 账号已被停用，请联系管理员"
		}
	}

	if adminStore.UserIsPlatformAdmin(user.ID) != isAdmin {
		if err := adminStore.SetUserAdmin(user.ID, isAdmin); err != nil {
			return GatewayUser{}, http.StatusInternalServerError, "amp_role_sync_failed", "同步 AMP 管理员角色失败"
		}
	}

	if p.config.TargetGrantMode == ampTargetGrantModeSync {
		if err := syncUserTargetGrants(adminStore, user.ID, desiredTargets); err != nil {
			return GatewayUser{}, http.StatusInternalServerError, "amp_target_grant_sync_failed", "同步 AMP 目标授权失败"
		}
	}

	return user, 0, "", ""
}

func syncUserTargetGrants(adminStore adminPersistence, userID string, desired []ScopeGrant) error {
	existing, err := adminStore.ListGrants(userID)
	if err != nil {
		return err
	}
	desiredMap := make(map[string]ScopeGrant, len(desired))
	for _, g := range desired {
		key := g.Cluster + "\x00" + g.Instance
		desiredMap[key] = g
	}
	existingMap := make(map[string]StoredGrant, len(existing))
	for _, g := range existing {
		key := g.Cluster + "\x00" + g.Instance
		existingMap[key] = g
		if _, keep := desiredMap[key]; !keep {
			if err := adminStore.DeleteGrant(g.ID); err != nil {
				return err
			}
		}
	}
	for key, g := range desiredMap {
		if _, ok := existingMap[key]; !ok {
			if err := adminStore.GrantUser(userID, g); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *ampAuthPlugin) evaluateAMPGrants(grants []ampPermissionGrant) (hasAccess bool, isAdmin bool, targets []ScopeGrant) {
	adminPerms := toStringSet(p.config.AdminPermissions)
	accessPerms := toStringSet(p.config.AccessPermissions)
	adminRoles := toStringSet(p.config.AdminRoles)
	accessRoles := toStringSet(p.config.AccessRoles)
	targetSet := map[string]ScopeGrant{}

	for _, g := range grants {
		status := strings.ToLower(strings.TrimSpace(g.Role.Status))
		if status == "" {
			status = strings.ToLower(strings.TrimSpace(g.Status))
		}
		if status != "" && status != "enabled" && status != "active" {
			continue
		}
		if !p.grantScopeMatches(g) {
			continue
		}

		roleKey := strings.TrimSpace(g.Role.RoleKey)
		if roleKey == "" {
			roleKey = strings.TrimSpace(g.RoleKey)
		}
		if adminRoles[roleKey] {
			isAdmin = true
			hasAccess = true
		}
		if accessRoles[roleKey] {
			hasAccess = true
		}
		perms := g.Role.PermissionCodes
		if len(perms) == 0 {
			perms = g.PermissionCodes
		}
		for _, perm := range perms {
			perm = strings.TrimSpace(perm)
			if adminPerms[perm] {
				isAdmin = true
				hasAccess = true
			}
			if accessPerms[perm] {
				hasAccess = true
			}
		}

		if strings.EqualFold(strings.TrimSpace(g.Scope.Type), "RESOURCE") {
			for _, c := range g.Scope.Constraints {
				if !strings.EqualFold(strings.TrimSpace(c.Operator), "IN") {
					continue
				}
				if p.config.TargetResourceField != "" && !strings.EqualFold(strings.TrimSpace(c.Field), p.config.TargetResourceField) {
					continue
				}
				for _, val := range c.Values {
					if sg, ok := parseAMPTargetResource(val); ok {
						targetSet[sg.Cluster+"\x00"+sg.Instance] = sg
					}
				}
			}
		}
	}

	if len(targetSet) > 0 {
		keys := make([]string, 0, len(targetSet))
		for k := range targetSet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		targets = make([]ScopeGrant, 0, len(keys))
		for _, k := range keys {
			targets = append(targets, targetSet[k])
		}
	}
	return hasAccess, isAdmin, targets
}

func (p *ampAuthPlugin) grantScopeMatches(g ampPermissionGrant) bool {
	scopeType := strings.ToUpper(strings.TrimSpace(g.Scope.Type))
	scopeTenant := ampScalarString(g.Scope.TenantID)
	scopeApp := strings.TrimSpace(g.Scope.AppCode)

	if scopeApp != "" && !strings.EqualFold(scopeApp, p.config.AppCode) {
		return false
	}
	if scopeTenant != "" && scopeTenant != p.config.TenantID {
		return false
	}
	switch scopeType {
	case "", "PLATFORM", "APP", "TENANT", "TENANT_APP", "RESOURCE":
		return true
	default:
		return false
	}
}

func parseAMPTargetResource(raw string) (ScopeGrant, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ScopeGrant{}, false
	}
	if raw == "*" || raw == "*/*" {
		return ScopeGrant{Cluster: "*", Instance: "*"}, true
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return ScopeGrant{}, false
	}
	cluster := strings.TrimSpace(parts[0])
	instance := strings.TrimSpace(parts[1])
	if cluster == "" || instance == "" {
		return ScopeGrant{}, false
	}
	if cluster != "*" && !monitorID(cluster) {
		return ScopeGrant{}, false
	}
	if instance != "*" && !monitorID(instance) {
		return ScopeGrant{}, false
	}
	return ScopeGrant{Cluster: cluster, Instance: instance}, true
}

type ampHTTPError struct {
	status int
	err    error
}

func (e *ampHTTPError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("AMP HTTP status %d", e.status)
}

func classifyAMPError(err error, isCredentialSubmit bool) (int, string, string) {
	var httpErr *ampHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.status {
		case http.StatusUnauthorized:
			if isCredentialSubmit {
				return http.StatusUnauthorized, "amp_invalid_credentials", "AMP 用户名或密码错误"
			}
			return http.StatusUnauthorized, "amp_session_invalid", "AMP 会话无效或已过期，请重新登录"
		case http.StatusForbidden:
			return http.StatusForbidden, "amp_access_denied", "AMP 拒绝访问当前应用"
		}
	}
	return http.StatusBadGateway, "amp_upstream_unavailable", "无法连接 AMP 认证服务，请稍后重试"
}

func (p *ampAuthPlugin) fetchAMPLoginMethods(ctx context.Context) ([]string, bool) {
	endpoint := fmt.Sprintf("%s/public/login/apps/%s?tenantId=%s&loginVariant=INNER",
		p.config.BaseURL, url.PathEscape(p.config.AppCode), url.QueryEscape(p.config.TenantID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return []string{"password"}, false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.config.client.Do(req)
	if err != nil {
		return []string{"password"}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return []string{"password"}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return []string{"password"}, false
	}
	obj := unwrapAMPObject(body)
	methods := extractStringSlice(obj, "loginMethods", "login_methods", "methods")
	if len(methods) == 0 {
		methods = []string{"password"}
	}
	return methods, true
}

func (p *ampAuthPlugin) createAMPSession(ctx context.Context, username, password string) (string, error) {
	endpoint := fmt.Sprintf("%s/public/login/apps/%s/sessions", p.config.BaseURL, url.PathEscape(p.config.AppCode))
	payload, err := json.Marshal(map[string]any{
		"loginMethod":  "EMAIL_PASSWORD",
		"tenantId":     p.config.TenantID,
		"account":      username,
		"password":     password,
		"loginVariant": "INNER",
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := p.config.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &ampHTTPError{status: resp.StatusCode}
	}
	obj := unwrapAMPObject(body)
	token := firstNonEmptyString(obj, "sessionToken", "session_token", "token", "accessToken")
	if token == "" {
		return "", errors.New("AMP login response missing sessionToken")
	}
	return token, nil
}

func (p *ampAuthPlugin) fetchAMPSession(ctx context.Context, sessionToken string) (ampSessionInfo, error) {
	endpoint := fmt.Sprintf("%s/public/session?appCode=%s", p.config.BaseURL, url.QueryEscape(p.config.AppCode))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ampSessionInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	req.Header.Set("Accept", "application/json")
	resp, err := p.config.client.Do(req)
	if err != nil {
		return ampSessionInfo{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return ampSessionInfo{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ampSessionInfo{}, &ampHTTPError{status: resp.StatusCode}
	}
	obj := unwrapAMPObject(body)
	unionID := firstNonEmptyString(obj, "unionId", "accountUnionId", "userUnionId", "subjectKey", "sub")
	if unionID == "" {
		if userObj, ok := obj["user"].(map[string]any); ok {
			unionID = firstNonEmptyString(userObj, "unionId", "accountUnionId", "sub", "id")
		}
	}
	if unionID == "" {
		return ampSessionInfo{}, errors.New("AMP session response missing unionId")
	}
	username := firstNonEmptyString(obj, "username", "account", "loginName", "name")
	if username == "" {
		if userObj, ok := obj["user"].(map[string]any); ok {
			username = firstNonEmptyString(userObj, "username", "account", "loginName", "name")
		}
	}
	tenantID := firstNonEmptyString(obj, "tenantId", "authzTenantId", "tenant_id")
	if tenantID == "" {
		if tenantObj, ok := obj["tenant"].(map[string]any); ok {
			tenantID = firstNonEmptyString(tenantObj, "authzTenantId", "id", "tenantId")
		}
	}
	expiresAt := parseAMPTime(obj["expiresAt"])
	if expiresAt.IsZero() {
		expiresAt = parseAMPTime(obj["expires_at"])
	}
	return ampSessionInfo{
		UnionID:   unionID,
		Username:  username,
		TenantID:  tenantID,
		ExpiresAt: expiresAt,
	}, nil
}

func (p *ampAuthPlugin) fetchAMPPermissions(ctx context.Context, sessionToken string) ([]ampPermissionGrant, error) {
	endpoint := fmt.Sprintf("%s/public/permissions?appCode=%s", p.config.BaseURL, url.QueryEscape(p.config.AppCode))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	req.Header.Set("Accept", "application/json")
	resp, err := p.config.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ampHTTPError{status: resp.StatusCode}
	}
	obj := unwrapAMPObject(body)
	rawGrants, ok := obj["grants"]
	if !ok || rawGrants == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(rawGrants)
	if err != nil {
		return nil, err
	}
	var grants []ampPermissionGrant
	if err := json.Unmarshal(encoded, &grants); err != nil {
		return nil, err
	}
	return grants, nil
}

func unwrapAMPObject(body []byte) map[string]any {
	var top map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&top); err != nil || top == nil {
		return map[string]any{}
	}
	if inner, ok := top["data"].(map[string]any); ok && inner != nil {
		return inner
	}
	return top
}

func ampScalarString(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case json.Number:
		return strings.TrimSpace(val.String())
	case float64:
		return strconv.FormatInt(int64(val), 10)
	case int64:
		return strconv.FormatInt(val, 10)
	case int:
		return strconv.Itoa(val)
	default:
		return ""
	}
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := ampScalarString(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func extractStringSlice(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		raw, ok := m[k].([]any)
		if !ok || len(raw) == 0 {
			continue
		}
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s := ampScalarString(item); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func parseAMPTime(v any) time.Time {
	switch val := v.(type) {
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return time.Time{}
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	case json.Number:
		if n, err := val.Int64(); err == nil && n > 0 {
			if n > 1e12 {
				return time.UnixMilli(n).UTC()
			}
			return time.Unix(n, 0).UTC()
		}
	}
	return time.Time{}
}

func toStringSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		if s := strings.TrimSpace(item); s != "" {
			out[s] = true
		}
	}
	return out
}

// handleUpstreamProxy safely proxies same-origin browser AMP SDK calls
// (/api/v1/* -> Gateway /v1/auth/amp/upstream/* -> AMP base_url/*) so the
// official AMP SDK runs against same-origin /api/v1 without leaking internal
// AMP addresses or relaxing CSP connect-src 'self'.
func (p *ampAuthPlugin) handleUpstreamProxy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if p == nil || !p.enabled {
		agentserver.WriteDoopsError(w, http.StatusNotFound, "", agentserver.DoopsErrorResponse{
			Error:      "not_found",
			Code:       "amp_auth_disabled",
			AuthDomain: "gateway",
			Message:    "AMP 登录插件未开启",
		})
		return
	}
	if p.configErr != nil || p.config.client == nil {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:      "unavailable",
			Code:       "amp_auth_unavailable",
			AuthDomain: "gateway",
			Message:    "AMP 认证插件配置异常",
		})
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		w.Header().Set("Allow", "GET, POST, PUT, PATCH, DELETE")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	subPath := strings.TrimPrefix(r.URL.Path, "/v1/auth/amp/upstream")
	if subPath == "" || !strings.HasPrefix(subPath, "/") || strings.Contains(subPath, "..") || strings.Contains(subPath, "\\") {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:      "bad_request",
			Code:       "amp_proxy_invalid_path",
			AuthDomain: "gateway",
			Message:    "非法 AMP 代理路径",
		})
		return
	}

	targetURL := p.config.BaseURL + subPath
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}

	var bodyReader io.Reader
	if r.Body != nil && r.Method != http.MethodGet {
		bodyReader = http.MaxBytesReader(w, r.Body, 2<<20)
	}
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bodyReader)
	if err != nil {
		http.Error(w, "invalid upstream request", http.StatusBadRequest)
		return
	}
	for _, hdr := range []string{"Authorization", "Content-Type", "Accept", "Accept-Language"} {
		if v := r.Header.Get(hdr); v != "" {
			upReq.Header.Set(hdr, v)
		}
	}
	for k, vals := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-amp-") || strings.HasPrefix(strings.ToLower(k), "x-authz-") {
			for _, v := range vals {
				upReq.Header.Add(k, v)
			}
		}
	}

	resp, err := p.config.client.Do(upReq)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
			Error:      "bad_gateway",
			Code:       "amp_upstream_unavailable",
			AuthDomain: "gateway",
			Message:    "无法连接 AMP 认证服务",
		})
		return
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 4<<20))
}
