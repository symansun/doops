package server

import (
	"errors"

	"time"
)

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
