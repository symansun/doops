package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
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

func (s *GatewayStore) DisableUserSelf(userID string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return sql.ErrNoRows
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var isAdmin, disabled int
	if err := tx.QueryRow(`SELECT is_admin, disabled FROM users WHERE id = ?`, userID).Scan(&isAdmin, &disabled); err != nil {
		return err
	}
	if disabled != 0 {
		return nil
	}
	if isAdmin != 0 {
		var otherActiveAdmins int
		if err := tx.QueryRow(`SELECT COUNT(1) FROM users WHERE is_admin = 1 AND disabled = 0 AND id <> ?`, userID).Scan(&otherActiveAdmins); err != nil {
			return err
		}
		if otherActiveAdmins == 0 {
			return ErrCannotDisableLastAdmin
		}
	}
	if _, err := tx.Exec(`UPDATE users SET disabled = 1 WHERE id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM tokens WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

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
func (s *GatewayStore) ListUsers() ([]UserSummary, error) {
	rows, err := s.db.Query(`SELECT id, name, password_hash, disabled, created_at FROM users ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []UserSummary
	for rows.Next() {
		var u UserSummary
		var passwordHash string
		var disabled int
		var created string
		if err := rows.Scan(&u.ID, &u.Name, &passwordHash, &disabled, &created); err != nil {
			return nil, err
		}
		u.Disabled = disabled != 0
		u.HasPasswrd = strings.TrimSpace(passwordHash) != ""
		u.CreatedAt, _ = parseTime(created)
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range users {
		users[i].GrantCount = s.countGrants(users[i].ID)
		users[i].IsAdmin = s.UserIsPlatformAdmin(users[i].ID)
	}
	return users, nil
}

func (s *GatewayStore) countGrants(userID string) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(1) FROM grants WHERE user_id = ?`, userID).Scan(&n)
	return n
}

// FindUserByID 按 ID 查找用户。
func (s *GatewayStore) FindUserByID(id string) (GatewayUser, error) {
	var user GatewayUser
	var created string
	err := s.db.QueryRow(`SELECT id, name, password_hash, created_at FROM users WHERE id = ?`,
		strings.TrimSpace(id)).Scan(&user.ID, &user.Name, &user.PasswordHash, &created)
	if err != nil {
		return GatewayUser{}, err
	}
	user.CreatedAt, _ = parseTime(created)
	return user, nil
}

// SetUserDisabled 启用/停用用户。
//
// MySQL counts changed rows, not matched rows, for UPDATE: disabling a user who
// is already disabled matches the row but changes nothing, so affected == 0
// alone cannot mean "user not found" (INT-61). A zero count is re-checked with an
// existence SELECT in the same transaction; an existing user still succeeds and
// only a missing one returns sql.ErrNoRows.
func (s *GatewayStore) SetUserDisabled(userID string, disabled bool) error {
	val := 0
	if disabled {
		val = 1
	}
	userID = strings.TrimSpace(userID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET disabled = ? WHERE id = ?`, val, userID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		var present int
		if err := tx.QueryRow(`SELECT COUNT(1) FROM users WHERE id = ?`, userID).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			return sql.ErrNoRows
		}
	}
	return tx.Commit()
}

// SetUserDisabledByAdmin 管理员启用/停用用户，内置自停用与最后一位活跃管理员保护。
// 普通用户始终允许停用；只有停用自己或停用最后一位未停用的平台管理员才会被 fail-closed 拒绝。
func (s *GatewayStore) SetUserDisabledByAdmin(actorUserID, targetUserID string, disabled bool) error {
	actorUserID = strings.TrimSpace(actorUserID)
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		return fmt.Errorf("user id is required")
	}
	val := 0
	if disabled {
		val = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var isAdmin, currentDisabled int
	if err := tx.QueryRow(`SELECT is_admin, disabled FROM users WHERE id = ?`, targetUserID).Scan(&isAdmin, &currentDisabled); err != nil {
		return err
	}
	if disabled {
		if actorUserID != "" && actorUserID == targetUserID {
			return ErrCannotDisableSelf
		}
		if isAdmin == 1 && currentDisabled == 0 {
			var otherActiveAdmins int
			if err := tx.QueryRow(`SELECT COUNT(1) FROM users WHERE is_admin = 1 AND disabled = 0 AND id <> ?`, targetUserID).Scan(&otherActiveAdmins); err != nil {
				return err
			}
			if otherActiveAdmins == 0 {
				return ErrCannotDisableLastAdmin
			}
		}
	}

	res, err := tx.Exec(`UPDATE users SET disabled = ? WHERE id = ?`, val, targetUserID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		var present int
		if err := tx.QueryRow(`SELECT COUNT(1) FROM users WHERE id = ?`, targetUserID).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			return sql.ErrNoRows
		}
	}
	return tx.Commit()
}

// DeleteUser 删除指定用户及其令牌与授权（不含调用方自删检查，供内部调用）。
func (s *GatewayStore) DeleteUser(userID string) error {
	return s.DeleteUserByAdmin("", userID)
}

// DeleteUserByAdmin 在单事务内原子删除用户、该用户的 tokens 与 grants，同时保留历史 audit_events。
// 管理员调用方自删、删除最后一位活跃管理员、持有未吊销凭据以及存在外键引用的历史凭据/平台资源时 fail-closed 拒绝。
func (s *GatewayStore) DeleteUserByAdmin(actorUserID, targetUserID string) error {
	actorUserID = strings.TrimSpace(actorUserID)
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		return fmt.Errorf("user id is required")
	}
	// 在开启事务前检查可选表是否存在，避免单连接 SQLite 在写事务中二次查元信息阻塞。
	ctx := context.Background()
	hasCredentialBundles := s.tableExists(ctx, "credential_bundles")
	hasAgentInstanceAssignments := s.tableExists(ctx, "agent_instance_assignments")

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var isAdmin, currentDisabled int
	if err := tx.QueryRow(`SELECT is_admin, disabled FROM users WHERE id = ?`, targetUserID).Scan(&isAdmin, &currentDisabled); err != nil {
		return err
	}
	if actorUserID != "" && actorUserID == targetUserID {
		return ErrCannotDeleteSelf
	}
	if isAdmin == 1 && currentDisabled == 0 {
		var otherActiveAdmins int
		if err := tx.QueryRow(`SELECT COUNT(1) FROM users WHERE is_admin = 1 AND disabled = 0 AND id <> ?`, targetUserID).Scan(&otherActiveAdmins); err != nil {
			return err
		}
		if otherActiveAdmins == 0 {
			return ErrCannotDeleteLastAdmin
		}
	}

	if err := checkUserDeleteBlockers(tx, targetUserID, hasCredentialBundles, hasAgentInstanceAssignments); err != nil {
		return err
	}

	if _, err := tx.Exec(`DELETE FROM tokens WHERE user_id = ?`, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM grants WHERE user_id = ?`, targetUserID); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM users WHERE id = ?`, targetUserID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func checkUserDeleteBlockers(tx *sql.Tx, userID string, hasCredentialBundles, hasAgentInstanceAssignments bool) error {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM credentials WHERE owner_id = ? AND state <> ?`,
		userID, string(CredentialStateRevoked)).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrUserHasActiveCredentials
	}
	if err := tx.QueryRow(`SELECT COUNT(1) FROM credential_grants WHERE grantee_id = ? AND state IN (?, ?)`,
		userID, string(CredentialStateActive), string(CredentialStateRevoking)).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrUserHasActiveCredentials
	}
	if hasCredentialBundles {
		if err := tx.QueryRow(`SELECT COUNT(1) FROM credential_bundles WHERE owner_id = ? AND state <> ?`,
			userID, string(CredentialStateRevoked)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrUserHasActiveCredentials
		}
	}

	// 检查其余指向 users(id) 的外键引用（MySQL InnoDB 严格执行外键约束），零 Schema 变更下 fail-closed 拒绝。
	refChecks := []struct {
		query string
		args  []any
	}{
		{`SELECT COUNT(1) FROM credentials WHERE owner_id = ? OR created_by = ?`, []any{userID, userID}},
		{`SELECT COUNT(1) FROM credential_versions WHERE created_by = ?`, []any{userID}},
		{`SELECT COUNT(1) FROM credential_grants WHERE grantee_id = ? OR created_by = ?`, []any{userID, userID}},
	}
	if hasCredentialBundles {
		refChecks = append(refChecks, struct {
			query string
			args  []any
		}{`SELECT COUNT(1) FROM credential_bundles WHERE owner_id = ? OR created_by = ?`, []any{userID, userID}})
	}
	if hasAgentInstanceAssignments {
		refChecks = append(refChecks, struct {
			query string
			args  []any
		}{`SELECT COUNT(1) FROM agent_instance_assignments WHERE user_id = ?`, []any{userID}})
	}
	for _, check := range refChecks {
		if err := tx.QueryRow(check.query, check.args...).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrUserHasReferencedResources
		}
	}
	return nil
}

// ListGrants 返回授权规则；userID 为空时返回全部并填充用户名。
func (s *GatewayStore) ListGrants(userID string) ([]StoredGrant, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(userID) != "" {
		rows, err = s.db.Query(`SELECT g.id, g.user_id, u.name, g.cluster, g.instance, g.created_at
			FROM grants g LEFT JOIN users u ON u.id = g.user_id WHERE g.user_id = ? ORDER BY g.id`, strings.TrimSpace(userID))
	} else {
		rows, err = s.db.Query(`SELECT g.id, g.user_id, u.name, g.cluster, g.instance, g.created_at
			FROM grants g LEFT JOIN users u ON u.id = g.user_id ORDER BY g.id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []StoredGrant
	for rows.Next() {
		var g StoredGrant
		var name sql.NullString
		var created string
		if err := rows.Scan(&g.ID, &g.UserID, &name, &g.Cluster, &g.Instance, &created); err != nil {
			return nil, err
		}
		if name.Valid {
			g.UserName = name.String
		}
		g.CreatedAt, _ = parseTime(created)
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// DeleteGrant 删除一条授权规则。
func (s *GatewayStore) DeleteGrant(id int64) error {
	res, err := s.db.Exec(`DELETE FROM grants WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListTokens 返回令牌元信息；kind 为空时返回全部。
func (s *GatewayStore) ListTokens(kind TokenKind) ([]TokenInfo, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(string(kind)) != "" {
		rows, err = s.db.Query(`SELECT t.id, t.kind, t.user_id, u.name, t.name, t.prefix, t.cluster, t.instance, t.expires_at, t.revoked_at, t.created_at, t.last_used_at, t.last_used_ip
			FROM tokens t LEFT JOIN users u ON u.id = t.user_id WHERE t.kind = ? ORDER BY t.created_at DESC`, string(kind))
	} else {
		rows, err = s.db.Query(`SELECT t.id, t.kind, t.user_id, u.name, t.name, t.prefix, t.cluster, t.instance, t.expires_at, t.revoked_at, t.created_at, t.last_used_at, t.last_used_ip
			FROM tokens t LEFT JOIN users u ON u.id = t.user_id ORDER BY t.created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []TokenInfo
	for rows.Next() {
		var t TokenInfo
		var userID, userName, expires, revoked, created, lastUsedAt, lastUsedIP sql.NullString
		if err := rows.Scan(&t.ID, &t.Kind, &userID, &userName, &t.Name, &t.Prefix,
			&t.Cluster, &t.Instance, &expires, &revoked, &created, &lastUsedAt, &lastUsedIP); err != nil {
			return nil, err
		}
		if userID.Valid {
			t.UserID = userID.String
		}
		if userName.Valid {
			t.UserName = userName.String
		}
		if expires.Valid && expires.String != "" {
			parsed, parseErr := parseTime(expires.String)
			if parseErr != nil {
				return nil, authFailure(AuthFailureInvalidExpiry)
			}
			t.ExpiresAt = &parsed
		}
		t.Revoked = revoked.Valid && revoked.String != ""
		if created.Valid {
			t.CreatedAt, _ = parseTime(created.String)
		}
		if lastUsedAt.Valid && lastUsedAt.String != "" {
			if parsed, parseErr := parseTime(lastUsedAt.String); parseErr == nil {
				t.LastUsedAt = &parsed
			}
		}
		if lastUsedIP.Valid && lastUsedIP.String != "" {
			t.LastUsedIP = lastUsedIP.String
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// CurrentUserTokenInfo returns only the authenticated token's metadata. Recheck
// the record so a revoke or account change during the request cannot publish a
// now-invalid credential as the current identity.
func (s *GatewayStore) CurrentUserTokenInfo(auth TokenAuth) (TokenInfo, bool, error) {
	if auth.Kind != TokenKindUser || auth.TokenID == "" || auth.UserID == "" {
		return TokenInfo{}, false, authFailure(AuthFailureInvalid)
	}
	var info TokenInfo
	var expires, revoked, created string
	var disabled, admin int
	err := s.db.QueryRow(`SELECT t.id, t.kind, t.user_id, u.name, t.name, t.expires_at, t.revoked_at, t.created_at, u.disabled, u.is_admin
		FROM tokens t JOIN users u ON u.id = t.user_id
		WHERE t.id = ? AND t.user_id = ? AND t.kind = ?`, auth.TokenID, auth.UserID, string(auth.Kind)).
		Scan(&info.ID, &info.Kind, &info.UserID, &info.UserName, &info.Name, &expires, &revoked, &created, &disabled, &admin)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenInfo{}, false, authFailure(AuthFailureInvalid)
	}
	if err != nil {
		return TokenInfo{}, false, err
	}
	if _, err := classifyTokenRecord(auth, expires, revoked, disabled, time.Now().UTC()); err != nil {
		return TokenInfo{}, false, err
	}
	if expires != "" {
		parsed, err := parseTime(expires)
		if err != nil {
			return TokenInfo{}, false, authFailure(AuthFailureInvalidExpiry)
		}
		info.ExpiresAt = &parsed
	}
	info.CreatedAt, err = parseTime(created)
	if err != nil {
		return TokenInfo{}, false, fmt.Errorf("invalid token issuance metadata")
	}
	return info, admin == 1, nil
}

// RevokeToken 撤销一个令牌（标记 revoked_at）。
func (s *GatewayStore) RevokeToken(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("token id is required")
	}
	res, err := s.db.Exec(`UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''`,
		formatTime(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}
