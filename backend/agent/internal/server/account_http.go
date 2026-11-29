package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type accountPasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	ConfirmPassword string `json:"confirm_password,omitempty"`
}

func (h *GatewayHub) HandleAccountPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	auditID, auditErr := h.store.StartAudit(AuditEvent{
		UserID: auth.UserID, TokenID: auth.TokenID, Action: ActionAccount,
		Session: "account-password", CommandSummary: `{"route":"/v1/account/password","method":"POST"}`,
	})
	if auditErr != nil {
		http.Error(w, "audit_unavailable", http.StatusServiceUnavailable)
		return
	}
	var req accountPasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if !h.finishAccountAudit(w, auditID, "error", "invalid request") {
			return
		}
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if req.ConfirmPassword != "" && req.ConfirmPassword != req.NewPassword {
		if !h.finishAccountAudit(w, auditID, "error", "password confirmation rejected") {
			return
		}
		http.Error(w, "new passwords do not match", http.StatusBadRequest)
		return
	}
	err = h.store.ChangeUserPassword(auth.UserID, req.CurrentPassword, req.NewPassword)
	switch {
	case err == nil:
		if !h.finishAccountAudit(w, auditID, "success", "") {
			return
		}
		writeJSONHTTP(w, map[string]any{"updated": true})
	case errors.Is(err, ErrUnauthorized):
		if !h.finishAccountAudit(w, auditID, "error", "current password rejected") {
			return
		}
		http.Error(w, "current password is incorrect", http.StatusUnauthorized)
	case errors.Is(err, ErrPasswordPolicy):
		if !h.finishAccountAudit(w, auditID, "error", "password policy rejected") {
			return
		}
		http.Error(w, "new password does not meet policy", http.StatusBadRequest)
	default:
		if !h.finishAccountAudit(w, auditID, "error", "password update failed") {
			return
		}
		http.Error(w, "failed to change password", http.StatusInternalServerError)
	}
}

func (h *GatewayHub) HandleAccountDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	auditID, auditErr := h.store.StartAudit(AuditEvent{
		UserID: auth.UserID, TokenID: auth.TokenID, Action: ActionAccount,
		Session: "account-disable", CommandSummary: `{"route":"/v1/account/disable","method":"POST"}`,
	})
	if auditErr != nil {
		http.Error(w, "audit_unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := h.store.DisableUserSelf(auth.UserID); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if !h.finishAccountAudit(w, auditID, "error", "user not found") {
				return
			}
			http.Error(w, "user not found", http.StatusNotFound)
		case errors.Is(err, ErrCannotDisableLastAdmin):
			if !h.finishAccountAudit(w, auditID, "error", ErrCannotDisableLastAdmin.Error()) {
				return
			}
			http.Error(w, ErrCannotDisableLastAdmin.Error(), http.StatusConflict)
		default:
			if !h.finishAccountAudit(w, auditID, "error", "account disable failed") {
				return
			}
			http.Error(w, "failed to disable account", http.StatusInternalServerError)
		}
		return
	}
	if !h.finishAccountAudit(w, auditID, "success", "") {
		return
	}
	writeJSONHTTP(w, map[string]any{"disabled": true})
}

func (h *GatewayHub) HandleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	auditID, auditErr := h.store.StartAudit(AuditEvent{
		UserID: auth.UserID, TokenID: auth.TokenID, Action: ActionAccount,
		Session: "account-delete", CommandSummary: `{"route":"/v1/account","method":"DELETE"}`,
	})
	if auditErr != nil {
		http.Error(w, "audit_unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := h.store.DeleteUser(auth.UserID); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if !h.finishAccountAudit(w, auditID, "error", "user not found") {
				return
			}
			http.Error(w, "user not found", http.StatusNotFound)
		case errors.Is(err, ErrCannotDeleteLastAdmin), errors.Is(err, ErrUserHasActiveCredentials), errors.Is(err, ErrUserHasReferencedResources):
			if !h.finishAccountAudit(w, auditID, "error", err.Error()) {
				return
			}
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			if !h.finishAccountAudit(w, auditID, "error", "account delete failed") {
				return
			}
			http.Error(w, "failed to delete account", http.StatusInternalServerError)
		}
		return
	}
	if !h.finishAccountAudit(w, auditID, "success", "") {
		return
	}
	writeJSONHTTP(w, map[string]any{"deleted": true})
}

func (h *GatewayHub) finishAccountAudit(w http.ResponseWriter, id int64, status, auditError string) bool {
	if err := h.store.FinishAudit(id, AuditFinish{Status: status, Error: auditError, EndedAt: time.Now().UTC()}); err != nil {
		http.Error(w, "audit_completion_failed; mutation outcome requires verification", http.StatusServiceUnavailable)
		return false
	}
	return true
}
