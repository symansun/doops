package server

import (
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type gatewayLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Name     string `json:"name,omitempty"`
}

type gatewayLoginResponse struct {
	Token     string     `json:"token"`
	TokenID   string     `json:"token_id"`
	TokenType string     `json:"token_type"`
	Username  string     `json:"username"`
	Name      string     `json:"name,omitempty"`
	IssuedAt  *time.Time `json:"issued_at,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type gatewayCurrentTokenResponse struct {
	TokenID   string     `json:"token_id"`
	UserID    string     `json:"user_id"`
	Username  string     `json:"username"`
	IsAdmin   bool       `json:"is_admin"`
	Name      string     `json:"name"`
	IssuedAt  time.Time  `json:"issued_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

func (h *GatewayHub) HandleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req gatewayLoginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid login request", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	clientIP := requestClientIP(r, h.opts.ConsoleForwardSecret, now)
	userAgent := sanitizeAuditUserAgent(r.UserAgent())
	attemptedUser := sanitizeAuditUsername(req.Username)
	localLoginMode := h.ampAuth.localLoginMode()
	if localLoginMode == ampLocalLoginModeDisabled {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       attemptedUser,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "auth-login",
			CommandSummary: "auth:login_failed local_login_disabled",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "gateway_local_login_disabled",
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:      "forbidden",
			Code:       "gateway_local_login_disabled",
			AuthDomain: "gateway",
			Message:    "已启用 AMP 统一登录，本地账号密码登录已关闭",
			NextAction: "请使用 AMP 统一登录或有效的 Gateway 访问令牌",
		})
		return
	}
	store := h.authPersistence()
	if wait := h.loginFailures.retryAfter(clientIP, req.Username, now, h.opts.LoginFailureLimit, h.opts.LoginFailureWindow); wait > 0 {
		h.recordBestEffortAuthAudit(AuditEvent{
			Username:       attemptedUser,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginRateLimited,
			Session:        "auth-login",
			CommandSummary: "auth:login_rate_limited",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "gateway_login_rate_limited",
			EndedAt: time.Now().UTC(),
		})
		emitAuthWebhookEvent(h, r, ActionAuthLoginRateLimited, "", attemptedUser, clientIP, "blocked", "gateway_login_rate_limited", "/v1/auth/login")
		retryAfter := 1 + int((wait-1)/time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		agentserver.WriteDoopsError(w, http.StatusTooManyRequests, "", agentserver.DoopsErrorResponse{
			Error:      "rate_limited",
			Code:       "gateway_login_rate_limited",
			AuthDomain: "gateway",
			Message:    "Gateway password login is temporarily unavailable for this client",
			NextAction: "Wait and retry, or use an existing Gateway user token",
		})
		return
	}
	user, err := store.VerifyUserPassword(req.Username, req.Password)
	if err != nil {
		if !errors.Is(err, ErrUnauthorized) {
			h.recordBestEffortAuthAudit(AuditEvent{
				Username:       attemptedUser,
				ClientIP:       clientIP,
				UserAgent:      userAgent,
				Action:         ActionAuthLoginFailed,
				Session:        "auth-login",
				CommandSummary: "auth:login_failed auth_unavailable",
				StartedAt:      now,
			}, AuditFinish{
				Status:  "error",
				Error:   "gateway_auth_unavailable",
				EndedAt: time.Now().UTC(),
			})
			writeGatewayAuthError(w, `Bearer realm="doops-gateway"`, err)
			return
		}
		h.loginFailures.record(clientIP, req.Username, now, h.opts.LoginFailureWindow)
		failedEvent := AuditEvent{
			Username:       attemptedUser,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "auth-login",
			CommandSummary: "auth:login_failed invalid_credentials",
			StartedAt:      now,
		}
		failedFinish := AuditFinish{
			Status:  "error",
			Error:   "gateway_login_invalid_credentials",
			EndedAt: time.Now().UTC(),
		}
		if subjectID, subjectName, disabled, found := store.lookupLoginAuditSubject(req.Username); found {
			failedEvent.UserID = subjectID
			if subjectName != "" {
				failedEvent.Username = sanitizeAuditUsername(subjectName)
			}
			if disabled {
				failedEvent.CommandSummary = "auth:login_failed user_disabled"
				failedFinish.Status = "blocked"
				failedFinish.Error = "gateway_login_user_disabled"
			}
		}
		h.recordBestEffortAuthAudit(failedEvent, failedFinish)
		emitAuthWebhookEvent(h, r, ActionAuthLoginFailed, failedEvent.UserID, failedEvent.Username, clientIP, failedFinish.Status, failedFinish.Error, "/v1/auth/login")
		agentserver.WriteDoopsError(w, http.StatusUnauthorized, "", agentserver.DoopsErrorResponse{
			Error:      "unauthorized",
			Code:       "gateway_login_invalid_credentials",
			AuthDomain: "gateway",
			Message:    "Gateway username or password was rejected",
			NextAction: "Verify the Gateway username/password or provide a valid Gateway user token",
		})
		return
	}
	// A successful password login clears this pair's failure streak so one
	// earlier typo does not leave the account one mistake from a lock.
	h.loginFailures.reset(clientIP, req.Username, now)
	if localLoginMode == ampLocalLoginModeAdminOnly && h.adminStore != nil && !h.adminStore.UserIsPlatformAdmin(user.ID) {
		h.recordBestEffortAuthAudit(AuditEvent{
			UserID:         user.ID,
			Username:       user.Name,
			ClientIP:       clientIP,
			UserAgent:      userAgent,
			Action:         ActionAuthLoginFailed,
			Session:        "auth-login",
			CommandSummary: "auth:login_failed local_login_admin_only",
			StartedAt:      now,
		}, AuditFinish{
			Status:  "blocked",
			Error:   "gateway_local_login_admin_only",
			EndedAt: time.Now().UTC(),
		})
		agentserver.WriteDoopsError(w, http.StatusForbidden, "", agentserver.DoopsErrorResponse{
			Error:      "forbidden",
			Code:       "gateway_local_login_admin_only",
			AuthDomain: "gateway",
			Message:    "已启用 AMP 统一登录，本地密码登录仅限应急平台管理员使用",
			NextAction: "请切换为 AMP 统一登录",
		})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "password login"
	}
	token, err := store.CreateToken(CreateTokenRequest{
		Kind:      TokenKindUser,
		UserID:    user.ID,
		Name:      name,
		ExpiresAt: time.Now().UTC().Add(h.opts.LoginTokenTTL),
		IssuedVia: tokenIssuedViaPasswordLogin,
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
		Session:        "auth-login",
		CommandSummary: "auth:login",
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
	emitAuthWebhookEvent(h, r, ActionAuthLogin, user.ID, user.Name, clientIP, "success", "", "/v1/auth/login")
	if revoked, err := store.RevokeExcessPasswordLoginTokens(user.ID, token.ID, passwordLoginTokenCap, time.Now().UTC()); err != nil {
		log.Printf("[gateway] failed to cap password-login tokens for user %s: %v", user.ID, err)
	} else if revoked > 0 {
		log.Printf("[gateway] revoked %d older password-login token(s) for user %s", revoked, user.ID)
	}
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

func (h *GatewayHub) recordStrictAuthAudit(event AuditEvent, finish AuditFinish) error {
	id, err := h.authPersistence().StartAudit(event)
	if err != nil {
		return err
	}
	return h.authPersistence().FinishAudit(id, finish)
}

func (h *GatewayHub) recordBestEffortAuthAudit(event AuditEvent, finish AuditFinish) {
	if err := h.recordStrictAuthAudit(event, finish); err != nil {
		log.Printf("[gateway] auth audit write failed: action=%s err=%v", event.Action, err)
	}
}

func (h *GatewayHub) HandleAuthMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	info, isAdmin, err := h.authPersistence().CurrentUserTokenInfo(auth)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	agentserver.WriteJSONHTTP(w, gatewayCurrentTokenResponse{
		TokenID: info.ID, UserID: info.UserID, Username: info.UserName, IsAdmin: isAdmin, Name: info.Name,
		IssuedAt: info.CreatedAt, ExpiresAt: info.ExpiresAt,
	})
}

type gatewayLogoutResponse struct {
	OK      bool   `json:"ok"`
	Revoked bool   `json:"revoked"`
	TokenID string `json:"token_id,omitempty"`
}

// handleGatewayAuthLogout revokes the caller's current token when it was
// issued by password login. Imported long-lived API/PAT tokens are never
// destroyed on browser logout so CLI/CI integrations stay intact.
func handleGatewayAuthLogout(h *GatewayHub, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := h.authPersistence()
	info, _, err := store.CurrentUserTokenInfo(auth)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	now := time.Now().UTC()
	clientIP := requestClientIP(r, h.opts.ConsoleForwardSecret, now)
	userAgent := sanitizeAuditUserAgent(r.UserAgent())
	revoked := false
	summary := "auth:logout (session_cleared_only)"
	if info.IssuedVia == tokenIssuedViaPasswordLogin || info.IssuedVia == tokenIssuedViaAMPLogin {
		if err := store.RevokeToken(auth.TokenID); err != nil {
			http.Error(w, "failed to revoke token", http.StatusInternalServerError)
			return
		}
		revoked = true
		summary = "auth:logout"
	}
	h.recordBestEffortAuthAudit(AuditEvent{
		UserID:         auth.UserID,
		Username:       auth.UserName,
		TokenID:        auth.TokenID,
		TokenName:      auth.TokenName,
		ClientIP:       clientIP,
		UserAgent:      userAgent,
		Action:         ActionAuthLogout,
		Session:        "auth-logout",
		CommandSummary: summary,
		StartedAt:      now,
	}, AuditFinish{
		Status:  "success",
		EndedAt: time.Now().UTC(),
	})
	agentserver.WriteJSONHTTP(w, gatewayLogoutResponse{
		OK:      true,
		Revoked: revoked,
		TokenID: auth.TokenID,
	})
}

func tokenTimePtr(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	utc := value.UTC()
	return &utc
}

func (h *GatewayHub) authenticateUser(r *http.Request) (TokenAuth, error) {
	return authenticateGatewayUser(h.authPersistence(), h.opts, r)
}

func (h *ClientService) authenticateUser(r *http.Request) (TokenAuth, error) {
	return authenticateGatewayUser(h.authPersistence(), h.opts, r)
}

func (h *GatewayHub) authPersistence() authPersistence {
	return hubRuntimeStore(h)
}

func (h *ClientService) authPersistence() authPersistence {
	if h.store != nil {
		return h.store
	}
	return nil
}

func authenticateGatewayUser(store authPersistence, opts GatewayHubOptions, r *http.Request) (TokenAuth, error) {
	token := bearerToken(r)
	if token == "" && strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return TokenAuth{}, authFailure(AuthFailureInvalid)
	}
	return verifyAndRenewUserTokenWithRequest(store, opts, token, r)
}

func verifyAndRenewUserTokenWithRequest(store authPersistence, opts GatewayHubOptions, token string, r *http.Request) (TokenAuth, error) {
	auth, err := verifyAndRenewUserToken(store, opts, token)
	if err != nil {
		return auth, err
	}
	now := time.Now().UTC()
	if r != nil {
		auth.ClientIP = requestClientIP(r, opts.ConsoleForwardSecret, now)
		auth.UserAgent = sanitizeAuditUserAgent(r.UserAgent())
	}
	store.TouchTokenUsage(auth.TokenID, auth.ClientIP, now)
	return auth, nil
}

func verifyAndRenewUserToken(store authPersistence, opts GatewayHubOptions, token string) (TokenAuth, error) {
	auth, err := store.VerifyUserToken(token)
	if err != nil {
		return auth, err
	}
	if err := store.MaybeRenewPasswordLoginToken(auth, opts.LoginTokenTTL, opts.LoginTokenMaxLifetime, time.Now().UTC()); err != nil {
		logPasswordLoginRenewalError(auth.TokenID, err)
	}
	return auth, nil
}

func (h *ClientService) writeUserAuthError(w http.ResponseWriter, r *http.Request, err error) {
	recordTokenAuthRejected(h.authPersistence(), h.opts, h.securityAudit, r, err)
	writeGatewayAuthError(w, `Bearer realm="doops-gateway"`, err)
}

func (h *GatewayHub) writeUserAuthError(w http.ResponseWriter, r *http.Request, err error) {
	recordTokenAuthRejected(h.authPersistence(), h.opts, h.securityAudit, r, err)
	writeGatewayAuthError(w, `Bearer realm="doops-gateway"`, err)
}

func bearerToken(r *http.Request) string {
	token := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(token), "bearer ") {
		return strings.TrimSpace(token[len("bearer "):])
	}
	return ""
}

func writeGatewayAuthError(w http.ResponseWriter, challenge string, authErr error) {
	response := gatewayAuthErrorResponse(authErr)
	status := http.StatusUnauthorized
	if response.Code == "gateway_auth_unavailable" {
		status = http.StatusServiceUnavailable
		response.Error = "service_unavailable"
		challenge = ""
	}
	agentserver.WriteDoopsError(w, status, challenge, response)
}

func authFailureCode(err error) string {
	var failure *TokenAuthError
	if errors.As(err, &failure) {
		switch failure.Reason {
		case AuthFailureMissing:
			return "gateway_auth_missing"
		case AuthFailureExpired:
			return "gateway_auth_expired"
		case AuthFailureRevoked:
			return "gateway_auth_revoked"
		case AuthFailureUserDisabled:
			return "gateway_auth_user_disabled"
		case AuthFailureInvalidExpiry:
			return "gateway_auth_invalid_expiry"
		case AuthFailureInvalid:
			return "gateway_auth_invalid"
		}
	}
	return "gateway_auth_unavailable"
}

func gatewayAuthErrorResponse(err error) agentserver.DoopsErrorResponse {
	code := authFailureCode(err)
	message := "Gateway authentication could not be verified"
	nextAction := "Retry the request; if the Gateway is unavailable, inspect Gateway health and logs"
	if code != "gateway_auth_unavailable" {
		nextAction = "Run doops login --gateway <gateway-url> for this Gateway; do not replace the Gateway token with a managed credential or business API key"
	}
	switch code {
	case "gateway_auth_missing":
		message = "Gateway user token is missing"
	case "gateway_auth_invalid":
		message = "Gateway user token is invalid"
	case "gateway_auth_expired":
		message = "Gateway user token has expired"
	case "gateway_auth_revoked":
		message = "Gateway user token was revoked"
	case "gateway_auth_user_disabled":
		message = "Gateway user account is disabled"
		nextAction = "Contact a Gateway administrator to enable this account"
	case "gateway_auth_invalid_expiry":
		message = "Gateway user token has invalid expiry metadata"
		nextAction = "Contact a Gateway administrator to repair the token expiry metadata and reissue the token"
	}
	return agentserver.DoopsErrorResponse{
		Error:      "unauthorized",
		Code:       code,
		AuthDomain: "gateway",
		Message:    message,
		NextAction: nextAction,
	}
}

// authPersistence is the Gateway authentication boundary. HTTP handlers and
// token verification depend on these domain operations rather than on the SQL
// store representation.
type authPersistence interface {
	auditPersistence

	VerifyUserPassword(name, password string) (GatewayUser, error)
	lookupLoginAuditSubject(name string) (userID, userName string, disabled bool, found bool)
	CreateToken(req CreateTokenRequest) (CreatedToken, error)
	RevokeToken(id string) error
	TouchTokenUsage(tokenID, clientIP string, now time.Time)
	RevokeExcessPasswordLoginTokens(userID, keepTokenID string, cap int, now time.Time) (int, error)
	CurrentUserTokenInfo(auth TokenAuth) (TokenInfo, bool, error)
	VerifyUserToken(token string) (TokenAuth, error)
	MaybeRenewPasswordLoginToken(auth TokenAuth, ttl, maxLifetime time.Duration, now time.Time) error
}

const (
	DefaultLoginTokenTTL         = 30 * 24 * time.Hour
	DefaultLoginTokenMaxLifetime = 90 * 24 * time.Hour
	passwordLoginTokenCap        = 10
	tokenIssuedViaPasswordLogin  = "password-login"
)

var identifiablePasswordLoginNames = []string{
	"password login",
	"doops-console",
	"doops login",
}

func loginTokenRenewLead(ttl time.Duration) time.Duration {
	lead := time.Hour
	if ttl < 2*lead {
		return ttl / 2
	}
	return lead
}

func normalizeLoginTokenLifetimes(ttl, maxLifetime time.Duration) (time.Duration, time.Duration) {
	if ttl <= 0 {
		ttl = DefaultLoginTokenTTL
	}
	if maxLifetime <= 0 {
		maxLifetime = DefaultLoginTokenMaxLifetime
	}
	if maxLifetime < ttl {
		maxLifetime = ttl
	}
	return ttl, maxLifetime
}

// Identifiable existing password-login rows (default console/CLI labels)
// become renewable. Custom labels stay unchanged until the user logs in again.

func logPasswordLoginRenewalError(tokenID string, err error) {
	if err != nil {
		log.Printf("[gateway] password-login token renewal failed: token_id=%s: %v", tokenID, err)
	}
}
