package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Standardized CLI process exit codes for deterministic automation & AI agents.
const (
	exitCodeOK             = 0
	exitCodeRemoteFailure  = 1
	exitCodeInvalidArgs    = 2
	exitCodeAuthRequired   = 3
	exitCodeForbidden      = 4
	exitCodeTargetOffline  = 5
	exitCodeSignalDetached = 130
)

// authRequiredError marks a local missing/expired Gateway login (exit 3).
type authRequiredError struct {
	gateway string
	message string
}

func (e *authRequiredError) Error() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.message)
	if msg == "" {
		msg = "Gateway login is required"
	}
	if strings.Contains(msg, "next:") {
		return msg
	}
	gw := strings.TrimSpace(e.gateway)
	if gw == "" {
		gw = "<gateway-url>"
	}
	return withNext(msg, "doops login --gateway "+gw)
}

// targetOfflineError marks an unavailable or offline target Agent (exit 5).
type targetOfflineError struct {
	message string
}

func (e *targetOfflineError) Error() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.message)
	if msg == "" {
		msg = "target is offline or unavailable"
	}
	if strings.Contains(msg, "next:") {
		return msg
	}
	return withNext(msg, "doops list --status")
}

// classifyCLIError maps any CLI/Gateway/RPC error into the standardized exit
// code and enriches auth/offline errors with actionable next-step guidance.
func classifyCLIError(err error) (int, string) {
	if err == nil {
		return exitCodeOK, ""
	}
	var silent *silentExitError
	if errors.As(err, &silent) {
		if silent.code == 0 {
			return exitCodeRemoteFailure, ""
		}
		return silent.code, ""
	}
	var detached *detachedExitError
	if errors.As(err, &detached) {
		return detached.code, ""
	}
	var coded *exitCodeError
	if errors.As(err, &coded) && coded.code != 0 {
		return coded.code, strings.TrimSpace(coded.Error())
	}

	var authErr *authRequiredError
	if errors.As(err, &authErr) {
		return exitCodeAuthRequired, strings.TrimSpace(err.Error())
	}

	var offlineErr *targetOfflineError
	if errors.As(err, &offlineErr) {
		return exitCodeTargetOffline, strings.TrimSpace(err.Error())
	}

	var httpErr *gatewayHTTPError
	if errors.As(err, &httpErr) {
		msg := strings.TrimSpace(err.Error())
		switch httpErr.StatusCode {
		case http.StatusUnauthorized:
			return exitCodeAuthRequired, ensureAuthNextHint(msg, httpErr.Gateway)
		case http.StatusForbidden:
			return exitCodeForbidden, msg
		case http.StatusServiceUnavailable:
			return exitCodeTargetOffline, ensureOfflineNextHint(msg)
		}
		// Fallback on status string when StatusCode was not explicitly populated.
		lowerStatus := strings.ToLower(strings.TrimSpace(httpErr.Status))
		switch {
		case strings.HasPrefix(lowerStatus, "401"):
			return exitCodeAuthRequired, ensureAuthNextHint(msg, httpErr.Gateway)
		case strings.HasPrefix(lowerStatus, "403"):
			return exitCodeForbidden, msg
		case strings.HasPrefix(lowerStatus, "503"):
			return exitCodeTargetOffline, ensureOfflineNextHint(msg)
		}
		return exitCodeRemoteFailure, msg
	}

	var rpcErr *gatewayRPCError
	if errors.As(err, &rpcErr) {
		msg := strings.TrimSpace(err.Error())
		lowerMsg := strings.ToLower(rpcErr.Message)
		switch {
		case rpcErr.Code == -32004 || strings.Contains(lowerMsg, "target offline") || strings.Contains(lowerMsg, "target_offline"):
			return exitCodeTargetOffline, ensureOfflineNextHint(msg)
		case rpcErr.Code == -32003 || strings.Contains(lowerMsg, "forbidden") || strings.Contains(lowerMsg, "denied") ||
			strings.Contains(lowerMsg, "admin_required") || strings.Contains(lowerMsg, "apply_required") ||
			strings.Contains(lowerMsg, "readonly_ask"):
			return exitCodeForbidden, msg
		case rpcErr.Code == -32001 || strings.Contains(lowerMsg, "unauthorized") || strings.Contains(lowerMsg, "invalid token"):
			return exitCodeAuthRequired, ensureAuthNextHint(msg, "")
		}
		return exitCodeRemoteFailure, msg
	}

	msg := strings.TrimSpace(err.Error())
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "http 401") || strings.Contains(lower, "401 unauthorized") || strings.Contains(lower, "no login for gateway"):
		return exitCodeAuthRequired, ensureAuthNextHint(msg, "")
	case strings.Contains(lower, "http 403") || strings.Contains(lower, "403 forbidden"):
		return exitCodeForbidden, msg
	case strings.Contains(lower, "http 503") || strings.Contains(lower, "target offline"):
		return exitCodeTargetOffline, ensureOfflineNextHint(msg)
	}
	return exitCodeRemoteFailure, msg
}

func ensureAuthNextHint(msg, gateway string) string {
	if strings.Contains(msg, "next: doops login") {
		return msg
	}
	gw := strings.TrimSpace(gateway)
	if gw == "" {
		gw = "<gateway-url>"
	}
	return withNext(msg, fmt.Sprintf("doops login --gateway %s", gw))
}

func ensureOfflineNextHint(msg string) string {
	if strings.Contains(msg, "next: doops list --status") {
		return msg
	}
	return withNext(msg, "doops list --status")
}
