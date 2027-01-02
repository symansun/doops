package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	TokenTypeAgent            = "tunnel_agent"
	TokenTypePreviewBootstrap = "preview_bootstrap"
	TokenTypePreviewSession   = "preview_session"
)

var (
	ErrInvalidToken = errors.New("invalid tunnel token")
)

type AgentClaims struct {
	TokenType string `json:"typ"`
	TunnelID  string `json:"tid"`
	TenantID  string `json:"ten,omitempty"`
	OwnerID   string `json:"own,omitempty"`
	Mode      string `json:"mode,omitempty"` // "preview" | "edge" | "both"
	jwt.RegisteredClaims
}

type PreviewClaims struct {
	TokenType  string `json:"typ"`
	SessionID  string `json:"sid,omitempty"`
	TunnelID   string `json:"tid"`
	TargetPort int    `json:"port"`
	BasePath   string `json:"bp,omitempty"`
	UserID     string `json:"uid,omitempty"`
	TenantID   string `json:"ten,omitempty"`
	Origin     string `json:"orig,omitempty"`
	jwt.RegisteredClaims
}

type TokenManager struct {
	secret []byte
	issuer string
}

func NewTokenManager(secret, issuer string) *TokenManager {
	if strings.TrimSpace(issuer) == "" {
		issuer = "agentcloud-tunnel"
	}
	return &TokenManager{
		secret: []byte(secret),
		issuer: issuer,
	}
}

func (m *TokenManager) IssueAgentToken(tunnelID, tenantID, ownerID, mode string, ttl time.Duration) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	claims := AgentClaims{
		TokenType: TokenTypeAgent,
		TunnelID:  strings.TrimSpace(tunnelID),
		TenantID:  strings.TrimSpace(tenantID),
		OwnerID:   strings.TrimSpace(ownerID),
		Mode:      strings.TrimSpace(mode),
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			Issuer:    m.issuer,
			Subject:   strings.TrimSpace(tunnelID),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, exp, nil
}

func (m *TokenManager) VerifyAgentToken(tokenStr string) (*AgentClaims, error) {
	claims := &AgentClaims{}
	parsed, err := jwt.ParseWithClaims(
		strings.TrimSpace(tokenStr),
		claims,
		func(t *jwt.Token) (any, error) { return m.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(m.issuer),
	)
	if err != nil || !parsed.Valid || claims.TokenType != TokenTypeAgent || strings.TrimSpace(claims.TunnelID) == "" {
		return nil, fmt.Errorf("%w: agent token validation failed", ErrInvalidToken)
	}
	return claims, nil
}

func (m *TokenManager) IssuePreviewBootstrap(c PreviewClaims, ttl time.Duration) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	c.TokenType = TokenTypePreviewBootstrap
	c.SessionID = ""
	c.RegisteredClaims = jwt.RegisteredClaims{
		ID:        uuid.NewString(),
		Issuer:    m.issuer,
		Subject:   c.TunnelID,
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(exp),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, c)
	signed, err := tok.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, exp, nil
}

func (m *TokenManager) IssuePreviewSession(bootstrap *PreviewClaims, sessionID string, ttl time.Duration) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	claims := PreviewClaims{
		TokenType:  TokenTypePreviewSession,
		SessionID:  sessionID,
		TunnelID:   bootstrap.TunnelID,
		TargetPort: bootstrap.TargetPort,
		BasePath:   bootstrap.BasePath,
		UserID:     bootstrap.UserID,
		TenantID:   bootstrap.TenantID,
		Origin:     bootstrap.Origin,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        sessionID,
			Issuer:    m.issuer,
			Subject:   bootstrap.TunnelID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, exp, nil
}

func (m *TokenManager) VerifyPreviewToken(tokenStr, expectedType string) (*PreviewClaims, error) {
	claims := &PreviewClaims{}
	parsed, err := jwt.ParseWithClaims(
		strings.TrimSpace(tokenStr),
		claims,
		func(t *jwt.Token) (any, error) { return m.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(m.issuer),
	)
	if err != nil || !parsed.Valid || claims.TokenType != expectedType || strings.TrimSpace(claims.TunnelID) == "" || claims.TargetPort <= 0 {
		return nil, fmt.Errorf("%w: preview token validation failed", ErrInvalidToken)
	}
	return claims, nil
}
