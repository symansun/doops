package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
)

type credentialBundleHTTPBody struct {
	Name  string                 `json:"name"`
	Scope CredentialScope        `json:"scope"`
	Items []CredentialBundleItem `json:"items"`
}

func (h *GatewayHub) HandleCredentialBundles(w http.ResponseWriter, r *http.Request) {
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" {
			http.Error(w, "credential bundle name is required", http.StatusBadRequest)
			return
		}
		bundle, err := h.credentialStore.ResolveCredentialBundle(auth.UserID, name)
		if err != nil {
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		if bundle.Scope == CredentialScopePlatform && !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, credentialErrorCategory(ErrCredentialBundleNotFound), http.StatusNotFound)
			return
		}
		agentserver.WriteJSONHTTP(w, bundle)
	case http.MethodPost:
		var body credentialBundleHTTPBody
		if err := decodeCredentialJSON(w, r, &body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.Scope == CredentialScopePlatform && !h.credentialStore.UserIsPlatformAdmin(auth.UserID) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		ownerID := ""
		if body.Scope == CredentialScopePersonal {
			ownerID = auth.UserID
		}
		auditID, ok := h.requireCredentialAudit(
			w, auth, ActionCredentialCreate, "", "credential bundle create "+strings.TrimSpace(body.Name),
		)
		if !ok {
			return
		}
		bundle, err := h.credentialStore.CreateCredentialBundleAudited(CredentialBundleCreateRequest{
			Name: body.Name, Scope: body.Scope, OwnerID: ownerID, CreatedBy: auth.UserID, Items: body.Items,
		}, auditID)
		if err != nil {
			_ = h.finishCredentialAudit(auditID, "error", credentialErrorCategory(err))
			http.Error(w, credentialErrorCategory(err), credentialHTTPStatus(err))
			return
		}
		agentserver.WriteJSONHTTP(w, bundle)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}
