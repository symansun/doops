package server

import (
	"log"
	"time"
)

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
