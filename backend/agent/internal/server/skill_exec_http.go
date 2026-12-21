package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type skillExecHTTPHandler struct {
	hub *GatewayHub
}

func newSkillExecHTTPHandler(h *GatewayHub) *skillExecHTTPHandler {
	return &skillExecHTTPHandler{hub: h}
}

type targetSkillRunHTTPRequest struct {
	SessionID      string            `json:"session_id"`
	Script         string            `json:"script"`
	Args           []string          `json:"args,omitempty"`
	Credentials    map[string]string `json:"credentials,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// Handle serves POST /v1/targets/{cluster}/{instance}/skills/{slug}/run.
func (s *skillExecHTTPHandler) Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := s.hub.authenticateUser(r)
	if err != nil {
		s.hub.writeUserAuthError(w, r, err)
		return
	}

	cluster, instance, slug, ok := parseTargetSkillRunPath(r.URL.Path)
	if !ok {
		writeDoopsError(w, http.StatusNotFound, "", doopsErrorResponse{
			Error:   "not_found",
			Code:    "not_found",
			Message: "expected POST /v1/targets/{cluster}/{instance}/skills/{slug}/run",
		})
		return
	}
	if s.hub.targetStore == nil || !s.hub.targetStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		writeDoopsError(w, http.StatusForbidden, "", doopsErrorResponse{
			Error:   "target_forbidden",
			Code:    "target_forbidden",
			Message: "当前账号无权操作该目标。",
		})
		return
	}
	if s.hub.skillsStore != nil {
		isAdmin := s.hub.skillsStore.UserIsPlatformAdmin(auth.UserID)
		if !isAdmin {
			if sk, skErr := s.hub.skillsStore.GetPlatformSkill(r.Context(), TokenAuth{UserID: "system"}, strings.ToLower(strings.TrimSpace(slug))); skErr == nil {
				if !userCanAccessSkill(false, auth, sk) {
					recordAuthForbidden(s.hub.lifecycleStore, s.hub.securityAudit, r, auth, cluster, instance, capabilityAdminRequiredCode)
					writeDoopsError(w, http.StatusForbidden, "", doopsErrorResponse{
						Error:   capabilityAdminRequiredCode,
						Code:    capabilityAdminRequiredCode,
						Message: capabilityAdminRequiredMessage,
					})
					return
				}
			}
		}
	}

	var body targetSkillRunHTTPRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "invalid JSON body",
		})
		return
	}
	sessionID := strings.TrimSpace(body.SessionID)
	if sessionID == "" {
		writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
			Error:   "session_required",
			Code:    "session_required",
			Message: "session_id is required",
		})
		return
	}

	normalized, err := normalizeSkillExecRequest(skillExecRequest{
		Skill:          slug,
		Script:         body.Script,
		Args:           body.Args,
		Credentials:    body.Credentials,
		Env:            body.Env,
		TimeoutSeconds: body.TimeoutSeconds,
	})
	if err != nil {
		writeDoopsError(w, http.StatusBadRequest, "", doopsErrorResponse{
			Error:   "invalid_skill_exec_request",
			Code:    "invalid_skill_exec_request",
			Message: err.Error(),
		})
		return
	}

	if s.hub.registry == nil || s.hub.registry.Get(cluster, instance) == nil {
		writeDoopsError(w, http.StatusServiceUnavailable, "", doopsErrorResponse{
			Error:   "target_offline",
			Code:    "target_offline",
			Message: fmt.Sprintf("目标 %s/%s 当前离线。", cluster, instance),
		})
		return
	}

	callTimeout := time.Duration(normalized.TimeoutSeconds)*time.Second + 30*time.Second
	callCtx, cancel := context.WithTimeout(contextWithInternalAuditAuth(r.Context(), auth), callTimeout)
	defer cancel()

	summary := fmt.Sprintf("skill_run %s/%s", normalized.Skill, normalized.Script)
	descriptors, entries, credErr := acquireOpaqueCredentialLeases(
		callCtx, s.hub, auth, cluster, instance, sessionID, summary, normalized.Credentials,
	)
	if credErr != nil {
		status := http.StatusForbidden
		if errors.Is(credErr, ErrCredentialAuditUnavailable) {
			status = http.StatusServiceUnavailable
		} else if strings.HasPrefix(credErr.Error(), "invalid_") {
			status = http.StatusBadRequest
		}
		writeDoopsError(w, status, "", doopsErrorResponse{
			Error:   credentialOperationErrorCategory(credErr),
			Code:    credentialOperationErrorCategory(credErr),
			Message: sanitizeSecretText(credErr.Error()),
		})
		return
	}

	execStatus := "success"
	execErrText := ""
	defer func() {
		if len(entries) > 0 {
			releaseOpaqueCredentialEntries(s.hub, entries, execStatus, execErrText)
		}
	}()

	credFiles := make(map[string]string, len(descriptors))
	usedCreds := make([]skillExecCredentialRefUsed, 0, len(descriptors))
	for _, d := range descriptors {
		credFiles[d.EnvKey] = d.FilePath
		usedCreds = append(usedCreds, skillExecCredentialRefUsed{
			EnvKey:     d.EnvKey,
			Credential: d.CredentialName,
		})
	}
	sort.Slice(usedCreds, func(i, j int) bool { return usedCreds[i].EnvKey < usedCreds[j].EnvKey })

	toolArgs := map[string]any{
		"session_id":      sessionID,
		"skill":           normalized.Skill,
		"script":          normalized.Script,
		"args":            normalized.Args,
		"env":             normalized.Env,
		"timeout_seconds": normalized.TimeoutSeconds,
		"cred_files":      credFiles,
		"used_creds":      usedCreds,
	}
	rawResult, runErr := s.hub.RunInternalToolCall(callCtx, cluster, instance, skillExecInternalTool, toolArgs)
	if runErr != nil {
		execStatus = "error"
		execErrText = sanitizeSecretText(runErr.Error())
		writeDoopsError(w, http.StatusBadGateway, "", doopsErrorResponse{
			Error:   "skill_exec_failed",
			Code:    "skill_exec_failed",
			Message: execErrText,
		})
		return
	}

	var resp skillExecResponse
	if err := json.Unmarshal([]byte(rawResult), &resp); err != nil {
		execStatus = "error"
		execErrText = "invalid_skill_exec_response"
		writeDoopsError(w, http.StatusBadGateway, "", doopsErrorResponse{
			Error:   "skill_exec_failed",
			Code:    "skill_exec_failed",
			Message: "Agent 返回了无效的执行结果。",
		})
		return
	}
	if !resp.OK {
		execStatus = "error"
		execErrText = fmt.Sprintf("exit_code=%d", resp.ExitCode)
	}
	writeJSONHTTP(w, resp)
}

func parseTargetSkillRunPath(rawPath string) (cluster, instance, slug string, ok bool) {
	trimmed := strings.TrimPrefix(rawPath, "/v1/targets/")
	if trimmed == rawPath {
		return "", "", "", false
	}
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 5 || parts[2] != "skills" || parts[4] != "run" {
		return "", "", "", false
	}
	c, err1 := url.PathUnescape(parts[0])
	i, err2 := url.PathUnescape(parts[1])
	s, err3 := url.PathUnescape(parts[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return "", "", "", false
	}
	c, i, s = strings.TrimSpace(c), strings.TrimSpace(i), strings.ToLower(strings.TrimSpace(s))
	if !monitorID(c) || !monitorID(i) || !skillSlugPattern.MatchString(s) {
		return "", "", "", false
	}
	return c, i, s, true
}
