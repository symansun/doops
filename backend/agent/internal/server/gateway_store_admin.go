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
	Revoked    bool       `json:"revoked"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	LastUsedIP string     `json:"last_used_ip,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// ListUsers 返回全部用户，并附带授权数量及是否具备 admin 权限。

// FindUserByID 按 ID 查找用户。

// SetUserDisabled 启用/停用用户。
//
// MySQL counts changed rows, not matched rows, for UPDATE: disabling a user who
// is already disabled matches the row but changes nothing, so affected == 0
// alone cannot mean "user not found" (INT-61). A zero count is re-checked with an
// existence SELECT in the same transaction; an existing user still succeeds and
// only a missing one returns sql.ErrNoRows.

// SetUserDisabledByAdmin 管理员启用/停用用户，内置自停用与最后一位活跃管理员保护。
// 普通用户始终允许停用；只有停用自己或停用最后一位未停用的平台管理员才会被 fail-closed 拒绝。

// DeleteUser 删除指定用户及其令牌与授权（不含调用方自删检查，供内部调用）。

// DeleteUserByAdmin 在单事务内原子删除用户、该用户的 tokens 与 grants，同时保留历史 audit_events。
// 管理员调用方自删、删除最后一位活跃管理员、持有未吊销凭据以及存在外键引用的历史凭据/平台资源时 fail-closed 拒绝。

// 在开启事务前检查可选表是否存在，避免单连接 SQLite 在写事务中二次查元信息阻塞。

// 检查其余指向 users(id) 的外键引用（MySQL InnoDB 严格执行外键约束），零 Schema 变更下 fail-closed 拒绝。

// ListGrants 返回授权规则；userID 为空时返回全部并填充用户名。

// DeleteGrant 删除一条授权规则。

// ListTokens 返回令牌元信息；kind 为空时返回全部。

// CurrentUserTokenInfo returns only the authenticated token's metadata. Recheck
// the record so a revoke or account change during the request cannot publish a
// now-invalid credential as the current identity.

// RevokeToken 撤销一个令牌（标记 revoked_at）。
