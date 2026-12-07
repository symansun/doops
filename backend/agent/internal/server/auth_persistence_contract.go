package server

import "time"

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

var _ authPersistence = (*GatewayStore)(nil)
