package server

import (
	"errors"
	"fmt"
	"golang.org/x/crypto/bcrypt"
	"strings"
	"time"
	"unicode"
)

type GatewayUser struct {
	ID           string
	Name         string
	PasswordHash string
	CreatedAt    time.Time
}

type CreateUserRequest struct {
	Name     string
	Password string
}

// FindUserByNameAny 按用户名查找用户（包含已停用账号），供管理员管理接口与审计元数据使用。

// lookupLoginAuditSubject looks up a user by exact username (including disabled
// users) strictly for server-side login failure audit classification. It is
// never used to alter the unauthenticated HTTP response.

// MySQL reports changed rows, not matched rows: a repeated identical hash
// yields 0 for an eligible row. Re-check inside the same transaction; a
// missing or still-disabled user keeps returning sql.ErrNoRows.

var ErrPasswordPolicy = errors.New("password does not meet policy")

func validateSelfServicePassword(password string) error {
	runes := []rune(password)
	if len(runes) < 12 {
		return ErrPasswordPolicy
	}
	var lower, upper, digit, special bool
	for _, r := range runes {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			special = true
		}
	}
	if !lower || !upper || !digit || !special {
		return ErrPasswordPolicy
	}
	return nil
}

// dummyPasswordHash keeps the missing-user path on the same bcrypt cost as a
// real password check. Both outcomes return ErrUnauthorized.
var dummyPasswordHash = func() []byte {
	hash, err := bcrypt.GenerateFromPassword([]byte("doops-login-timing-equalizer"), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	return hash
}()

// A stored hash that cannot be parsed is an authentication outage.
// Still spend a bcrypt comparison so this path is not faster than a rejection.

func hashPassword(password string) (string, error) {
	if strings.TrimSpace(password) == "" {
		return "", fmt.Errorf("password is required")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}
