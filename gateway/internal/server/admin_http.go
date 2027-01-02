package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type adminUserCreateRequest struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	Admin    bool   `json:"admin"`
}

type adminUserPasswordRequest struct {
	UserID   string `json:"user_id"`
	User     string `json:"user"`
	Password string `json:"password"`
}

type adminUserDisableRequest struct {
	UserID   string `json:"user_id"`
	User     string `json:"user"`
	Disabled bool   `json:"disabled"`
}

type adminUserDeleteRequest struct {
	UserID string `json:"user_id"`
	User   string `json:"user"`
}

type adminUserRoleRequest struct {
	UserID  string `json:"user_id"`
	User    string `json:"user"`
	IsAdmin bool   `json:"is_admin"`
}

type adminGrantRequest struct {
	UserID   string   `json:"user_id"`
	User     string   `json:"user"`
	Cluster  string   `json:"cluster"`
	Instance string   `json:"instance"`
	Actions  []string `json:"actions"`
}

type adminInstanceRequest struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}

type adminInstanceInfo struct {
	Cluster             string    `json:"cluster"`
	Instance            string    `json:"instance"`
	Status              string    `json:"status"`
	Remote              string    `json:"remote,omitempty"`
	ReleaseVersion      string    `json:"release_version,omitempty"`
	ReleaseCommit       string    `json:"release_commit,omitempty"`
	PodNamespace        string    `json:"pod_namespace,omitempty"`
	UpgradeAudit        bool      `json:"upgrade_audit,omitempty"`
	DelegateUpgrade     bool      `json:"delegate_upgrade,omitempty"`
	Busy                bool      `json:"busy"`
	ActiveOps           int       `json:"active_ops"`
	QueuedOps           int       `json:"queued_ops"`
	ConnectedAt         time.Time `json:"connected_at,omitempty"`
	LastSeen            time.Time `json:"last_seen,omitempty"`
	Mode                string    `json:"mode,omitempty"`
	KubernetesAvailable *bool     `json:"kubernetes_available,omitempty"`
	Archived            bool      `json:"archived"`
	ArchivedAt          time.Time `json:"archived_at,omitempty"`
	ArchivedBy          string    `json:"archived_by,omitempty"`
}

func adminInstanceStatus(st AgentStatus) adminInstanceInfo {
	return adminInstanceInfo{
		Cluster: st.Cluster, Instance: st.Instance, Status: "offline", Remote: st.Remote,
		ReleaseVersion: st.ReleaseVersion, ReleaseCommit: st.ReleaseCommit, PodNamespace: st.PodNamespace,
		ConnectedAt: st.ConnectedAt, LastSeen: st.LastSeen, Mode: st.Mode, KubernetesAvailable: st.KubernetesAvailable,
		Archived: !st.ArchivedAt.IsZero(), ArchivedAt: st.ArchivedAt, ArchivedBy: st.ArchivedBy,
	}
}

func (h *GatewayHub) readAdminInstanceRequest(w http.ResponseWriter, r *http.Request) (adminInstanceRequest, bool) {
	var req adminInstanceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return adminInstanceRequest{}, false
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	if req.Cluster == "" || req.Instance == "" {
		http.Error(w, "cluster and instance are required", http.StatusBadRequest)
		return adminInstanceRequest{}, false
	}
	return req, true
}

// HandleAdminUsers 处理 GET(列出)、POST(创建) 与 DELETE(删除) 用户。
func (h *GatewayHub) HandleAdminUsers(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.requireAdminAuth(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		users, err := h.adminStore.ListUsers()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"users": users})
	case http.MethodPost:
		var req adminUserCreateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}
		user, err := h.adminStore.CreateUserWithPassword(CreateUserRequest{Name: req.Name, Password: req.Password})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Admin {
			if err := h.adminStore.SetUserAdmin(user.ID, true); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{
			"id":       user.ID,
			"name":     user.Name,
			"is_admin": req.Admin,
		})
	case http.MethodDelete:
		h.deleteAdminUser(w, auth.UserID, strings.TrimSpace(r.URL.Query().Get("id")), "")
	case http.MethodPatch:
		var req adminUserRoleRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		rawUserID := strings.TrimSpace(req.UserID)
		rawUserName := strings.TrimSpace(req.User)
		if rawUserID == "" && rawUserName == "" {
			http.Error(w, "user id is required", http.StatusBadRequest)
			return
		}
		targetUserID, err := h.resolveUserIDAny(rawUserID, rawUserName)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "user not found", http.StatusNotFound)
				return
			}
			http.Error(w, "failed to update user role", http.StatusInternalServerError)
			return
		}
		if !req.IsAdmin {
			if targetUserID == auth.UserID {
				http.Error(w, "cannot demote current user", http.StatusConflict)
				return
			}
			users, err := h.adminStore.ListUsers()
			if err != nil {
				http.Error(w, "failed to update user role", http.StatusInternalServerError)
				return
			}
			activeAdmins := 0
			targetIsActiveAdmin := false
			for _, u := range users {
				if u.IsAdmin && !u.Disabled {
					activeAdmins++
					if u.ID == targetUserID {
						targetIsActiveAdmin = true
					}
				}
			}
			if targetIsActiveAdmin && activeAdmins <= 1 {
				http.Error(w, "cannot demote the last active admin", http.StatusConflict)
				return
			}
		}
		if err := h.adminStore.SetUserAdmin(targetUserID, req.IsAdmin); err != nil {
			http.Error(w, "failed to update user role", http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"user_id": targetUserID, "is_admin": req.IsAdmin})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// HandleAdminUserPassword 处理设置用户密码。
func (h *GatewayHub) HandleAdminUserPassword(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req adminUserPasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	userID, err := h.resolveUserID(req.UserID, req.User)
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	if err := h.adminStore.SetUserPassword(userID, req.Password); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]interface{}{"user_id": userID, "updated": true})
}

// HandleAdminUserDisable 启用/停用用户。
func (h *GatewayHub) HandleAdminUserDisable(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.requireAdminAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req adminUserDisableRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	req.UserID = strings.TrimSpace(req.UserID)
	req.User = strings.TrimSpace(req.User)
	if req.UserID == "" && req.User == "" {
		http.Error(w, "user id is required", http.StatusBadRequest)
		return
	}
	userID, err := h.resolveUserIDAny(req.UserID, req.User)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to update user status", http.StatusInternalServerError)
		return
	}
	if err := h.adminStore.SetUserDisabledByAdmin(auth.UserID, userID, req.Disabled); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "user not found", http.StatusNotFound)
		case errors.Is(err, ErrCannotDisableSelf):
			http.Error(w, ErrCannotDisableSelf.Error(), http.StatusConflict)
		case errors.Is(err, ErrCannotDisableLastAdmin):
			http.Error(w, ErrCannotDisableLastAdmin.Error(), http.StatusConflict)
		default:
			http.Error(w, "failed to update user status", http.StatusInternalServerError)
		}
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]interface{}{"user_id": userID, "disabled": req.Disabled})
}

// HandleAdminUserDelete 处理 POST /v1/admin/users/delete，永久删除用户及其令牌和目标授权。
func (h *GatewayHub) HandleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.requireAdminAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req adminUserDeleteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	h.deleteAdminUser(w, auth.UserID, req.UserID, req.User)
}

func (h *GatewayHub) deleteAdminUser(w http.ResponseWriter, actorUserID, rawUserID, rawUserName string) {
	rawUserID = strings.TrimSpace(rawUserID)
	rawUserName = strings.TrimSpace(rawUserName)
	if rawUserID == "" && rawUserName == "" {
		http.Error(w, "user id is required", http.StatusBadRequest)
		return
	}
	targetUserID, err := h.resolveUserIDAny(rawUserID, rawUserName)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to delete user", http.StatusInternalServerError)
		return
	}
	if err := h.adminStore.DeleteUserByAdmin(actorUserID, targetUserID); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "user not found", http.StatusNotFound)
		case errors.Is(err, ErrCannotDeleteSelf):
			http.Error(w, ErrCannotDeleteSelf.Error(), http.StatusConflict)
		case errors.Is(err, ErrCannotDeleteLastAdmin):
			http.Error(w, ErrCannotDeleteLastAdmin.Error(), http.StatusConflict)
		case errors.Is(err, ErrUserHasActiveCredentials):
			http.Error(w, ErrUserHasActiveCredentials.Error(), http.StatusConflict)
		case errors.Is(err, ErrUserHasReferencedResources):
			http.Error(w, ErrUserHasReferencedResources.Error(), http.StatusConflict)
		default:
			http.Error(w, "failed to delete user", http.StatusInternalServerError)
		}
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]interface{}{"user_id": targetUserID, "deleted": true})
}

// HandleAdminGrants 处理 GET(列出)、POST(新增)、DELETE(删除) 授权。
func (h *GatewayHub) HandleAdminGrants(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		query := r.URL.Query()
		if _, legacy := query["user"]; legacy {
			http.Error(w, "query parameter user was renamed to user_id", http.StatusBadRequest)
			return
		}
		grants, err := h.adminStore.ListGrants(strings.TrimSpace(query.Get("user_id")))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"grants": grants})
	case http.MethodPost:
		var req adminGrantRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		userID, err := h.resolveUserID(req.UserID, req.User)
		if err != nil {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		if err := rejectPerActionGrant(req.Actions); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		grant := ScopeGrant{Cluster: req.Cluster, Instance: req.Instance}
		if err := h.adminStore.GrantUser(userID, grant); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"user_id": userID, "granted": true})
	case http.MethodDelete:
		id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("id")), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		if err := h.adminStore.DeleteGrant(id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "grant not found", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]interface{}{"id": id, "deleted": true})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// HandleAdminInstances lists known instances and merges live connection state.
// The default result is the active window only. include=history also returns
// older offline records that are still inside the retention window, including
// archived records. Grants, tokens, credential bindings and audit history are
// not affected by either view.
func (h *GatewayHub) HandleAdminInstances(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	includeHistory, err := parseInstanceInclude(strings.TrimSpace(r.URL.Query().Get("include")))
	if err != nil {
		http.Error(w, "invalid include", http.StatusBadRequest)
		return
	}
	statuses, err := h.adminStore.ListAgentStatus()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	live := make(map[string]GatewayTarget)
	for _, t := range h.ListTargets() {
		live[tunnelKey(t.Cluster, t.Instance)] = t
	}
	now := time.Now().UTC()
	out := make([]adminInstanceInfo, 0, len(statuses))
	for _, st := range statuses {
		info := adminInstanceStatus(st)
		if t, ok := live[tunnelKey(st.Cluster, st.Instance)]; ok {
			info.Status = "online"
			info.Busy = t.Busy
			info.ActiveOps = t.ActiveOps
			info.QueuedOps = t.QueuedOps
			if t.ReleaseVersion != "" {
				info.ReleaseVersion = t.ReleaseVersion
			}
			if t.ReleaseCommit != "" {
				info.ReleaseCommit = t.ReleaseCommit
			}
			if t.PodNamespace != "" {
				info.PodNamespace = t.PodNamespace
			}
			if agent := h.registry.Get(st.Cluster, st.Instance); agent != nil {
				info.UpgradeAudit = agent.UpgradeAudit
				info.DelegateUpgrade = agent.DelegateUpgrade
			}
		}
		if !includeHistory && (info.Archived || !agentInstanceActive(info.Status, info.LastSeen, now)) {
			continue
		}
		out = append(out, info)
	}
	agentserver.WriteJSONHTTP(w, map[string]interface{}{"instances": out})
}

// HandleAdminInstanceArchive archives an offline instance record without
// deleting its grants, tokens, credential bindings, or audit history.
func (h *GatewayHub) HandleAdminInstanceArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	if !h.adminStore.UserIsPlatformAdmin(auth.UserID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	req, ok := h.readAdminInstanceRequest(w, r)
	if !ok {
		return
	}
	status, err := h.adminStore.ArchiveAgentStatus(req.Cluster, req.Instance, auth.UserID, time.Now().UTC())
	switch {
	case err == nil:
		agentserver.WriteJSONHTTP(w, adminInstanceStatus(status))
	case errors.Is(err, ErrAgentStatusNotFound):
		http.Error(w, "instance not found", http.StatusNotFound)
	case errors.Is(err, ErrAgentStatusOnline):
		http.Error(w, "instance is online", http.StatusConflict)
	default:
		http.Error(w, "failed to archive instance", http.StatusInternalServerError)
	}
}

// HandleAdminInstanceUnarchive restores an archived instance to the normal
// history view. It is intentionally idempotent for known records.
func (h *GatewayHub) HandleAdminInstanceUnarchive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.requireAdmin(w, r) {
		return
	}
	req, ok := h.readAdminInstanceRequest(w, r)
	if !ok {
		return
	}
	status, err := h.adminStore.UnarchiveAgentStatus(req.Cluster, req.Instance)
	if errors.Is(err, ErrAgentStatusNotFound) {
		http.Error(w, "instance not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "failed to unarchive instance", http.StatusInternalServerError)
		return
	}
	agentserver.WriteJSONHTTP(w, adminInstanceStatus(status))
}

// HandleAdminInstanceDelete explicitly removes an offline instance record from
// agent_status and reports counts of remaining credential bindings, proxy
// routes, and user grants pointing at that target.
func (h *GatewayHub) HandleAdminInstanceDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.requireAdmin(w, r) {
		return
	}
	req, ok := h.readAdminInstanceRequest(w, r)
	if !ok {
		return
	}
	if h.registry != nil && h.registry.Get(req.Cluster, req.Instance) != nil {
		http.Error(w, "instance is online", http.StatusConflict)
		return
	}
	result, err := h.adminStore.DeleteOfflineAgentStatus(req.Cluster, req.Instance)
	switch {
	case err == nil:
		agentserver.WriteJSONHTTP(w, result)
	case errors.Is(err, ErrAgentStatusNotFound):
		http.Error(w, "instance not found", http.StatusNotFound)
	case errors.Is(err, ErrAgentStatusOnline):
		http.Error(w, "instance is online", http.StatusConflict)
	default:
		http.Error(w, "failed to delete instance", http.StatusInternalServerError)
	}
}

func (h *GatewayHub) requireAdminAuth(w http.ResponseWriter, r *http.Request) (TokenAuth, bool) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return TokenAuth{}, false
	}
	if !h.adminStore.UserIsPlatformAdmin(auth.UserID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return TokenAuth{}, false
	}
	return auth, true
}

func (h *GatewayHub) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	_, ok := h.requireAdminAuth(w, r)
	return ok
}

// resolveUserID 优先用 user_id，否则按未停用用户名查找。
func (h *GatewayHub) resolveUserID(userID, userName string) (string, error) {
	if id := strings.TrimSpace(userID); id != "" {
		if _, err := h.adminStore.FindUserByID(id); err != nil {
			return "", err
		}
		return id, nil
	}
	user, err := h.adminStore.FindUserByName(userName)
	if err != nil {
		return "", err
	}
	return user.ID, nil
}

// resolveUserIDAny 优先用 user_id，否则按用户名查找（包含已停用账号）。
func (h *GatewayHub) resolveUserIDAny(userID, userName string) (string, error) {
	if id := strings.TrimSpace(userID); id != "" {
		if _, err := h.adminStore.FindUserByID(id); err != nil {
			return "", err
		}
		return id, nil
	}
	user, err := h.adminStore.FindUserByNameAny(userName)
	if err != nil {
		return "", err
	}
	return user.ID, nil
}

// A grant always covers the whole target. "target:use" is what older CLIs send
// by default and means exactly that; any narrower action list would silently
// widen into full access, so it is refused instead.
func rejectPerActionGrant(raw []string) error {
	for _, a := range raw {
		if strings.TrimSpace(strings.ToLower(a)) != "target:use" {
			return errors.New("per-action grants were removed; a grant covers the whole target")
		}
	}
	return nil
}
