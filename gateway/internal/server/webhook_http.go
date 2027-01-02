package server

import (
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strconv"
	"strings"
)

type webhookEndpointJSON struct {
	ID                string                  `json:"id"`
	Name              string                  `json:"name"`
	Description       string                  `json:"description,omitempty"`
	Provider          string                  `json:"provider"`
	HasSignSecret     bool                    `json:"has_sign_secret,omitempty"`
	URLHost           string                  `json:"url_host"`
	URLSHA256         string                  `json:"url_sha256"`
	Enabled           bool                    `json:"enabled"`
	ScopeCluster      string                  `json:"scope_cluster,omitempty"`
	ScopeInstance     string                  `json:"scope_instance,omitempty"`
	EventTypes        []string                `json:"event_types"`
	Scenarios         []string                `json:"scenarios,omitempty"`
	MutationOnly      bool                    `json:"mutation_only,omitempty"`
	ExcludeInternal   bool                    `json:"exclude_internal,omitempty"`
	ActorUsernames    []string                `json:"actor_usernames,omitempty"`
	ProviderOptions   *WebhookProviderOptions `json:"provider_options,omitempty"`
	CreatedBy         string                  `json:"created_by,omitempty"`
	CreatedAt         string                  `json:"created_at"`
	UpdatedAt         string                  `json:"updated_at"`
	LastSuccessAtMs   int64                   `json:"last_success_at_ms,omitempty"`
	LastFailureAtMs   int64                   `json:"last_failure_at_ms,omitempty"`
	LastErrorCategory string                  `json:"last_error_category,omitempty"`
	Secret            string                  `json:"secret,omitempty"`
}

func webhookEndpointToJSON(ep *WebhookEndpoint) webhookEndpointJSON {
	provider := ep.Provider
	if provider == "" {
		provider = WebhookProviderGeneric
	}
	return webhookEndpointJSON{
		ID: ep.ID, Name: ep.Name, Description: ep.Description, Provider: provider, HasSignSecret: ep.HasSignSecret,
		URLHost: ep.URLHost, URLSHA256: ep.URLSHA256, Enabled: ep.Enabled,
		ScopeCluster: ep.ScopeCluster, ScopeInstance: ep.ScopeInstance, EventTypes: ep.EventTypes,
		Scenarios: ep.Scenarios, MutationOnly: ep.MutationOnly, ExcludeInternal: ep.ExcludeInternal,
		ActorUsernames: ep.ActorUsernames, ProviderOptions: ep.ProviderOptions,
		CreatedBy: ep.CreatedBy, CreatedAt: ep.CreatedAt, UpdatedAt: ep.UpdatedAt,
		LastSuccessAtMs: ep.LastSuccessAtMs, LastFailureAtMs: ep.LastFailureAtMs, LastErrorCategory: ep.LastErrorCategory,
	}
}

type webhookCreateRequest struct {
	Name            string                  `json:"name"`
	Description     string                  `json:"description"`
	Provider        string                  `json:"provider"`
	URL             string                  `json:"url"`
	SignSecret      string                  `json:"sign_secret"`
	EventTypes      []string                `json:"event_types"`
	Scenarios       []string                `json:"scenarios"`
	MutationOnly    bool                    `json:"mutation_only"`
	ExcludeInternal bool                    `json:"exclude_internal"`
	ActorUsernames  []string                `json:"actor_usernames"`
	ProviderOptions *WebhookProviderOptions `json:"provider_options"`
	ScopeCluster    string                  `json:"scope_cluster"`
	ScopeInstance   string                  `json:"scope_instance"`
	Enabled         *bool                   `json:"enabled"`
}

type webhookUpdateRequest struct {
	Name            *string         `json:"name"`
	Description     *string         `json:"description"`
	Provider        *string         `json:"provider"`
	URL             *string         `json:"url"`
	SignSecret      *string         `json:"sign_secret"`
	ClearSignSecret bool            `json:"clear_sign_secret"`
	EventTypes      []string        `json:"event_types"`
	Scenarios       []string        `json:"scenarios"`
	MutationOnly    *bool           `json:"mutation_only"`
	ExcludeInternal *bool           `json:"exclude_internal"`
	ActorUsernames  []string        `json:"actor_usernames"`
	ProviderOptions json.RawMessage `json:"provider_options"`
	ScopeCluster    *string         `json:"scope_cluster"`
	ScopeInstance   *string         `json:"scope_instance"`
	Enabled         *bool           `json:"enabled"`
}

func (h *GatewayHub) HandleAdminWebhooks(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/admin/webhooks"), "/")
	if path == "" {
		switch r.Method {
		case http.MethodGet:
			eps, err := h.adminStore.ListWebhookEndpoints(r.Context())
			if err != nil {
				writeWebhookError(w, err)
				return
			}
			out := make([]webhookEndpointJSON, 0, len(eps))
			for _, ep := range eps {
				out = append(out, webhookEndpointToJSON(ep))
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"endpoints": out})
		case http.MethodPost:
			h.createAdminWebhook(w, r)
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	parts := strings.Split(path, "/")
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = parts[0]
	}
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	switch action {
	case "":
		switch r.Method {
		case http.MethodGet:
			ep, err := h.adminStore.GetWebhookEndpoint(r.Context(), id)
			if err != nil {
				writeWebhookError(w, err)
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"endpoint": webhookEndpointToJSON(ep)})
		case http.MethodPatch, http.MethodPut:
			h.updateAdminWebhook(w, r, id)
		case http.MethodDelete:
			if err := h.adminStore.DeleteWebhookEndpoint(r.Context(), id); err != nil {
				writeWebhookError(w, err)
				return
			}
			agentserver.WriteJSONHTTP(w, map[string]any{"ok": true})
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
	case "rotate-secret":
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if existing, getErr := h.adminStore.GetWebhookEndpoint(r.Context(), id); getErr != nil {
			writeWebhookError(w, getErr)
			return
		} else if existing.Provider == WebhookProviderDingTalk {
			writeWebhookError(w, ErrWebhookProviderInvalid)
			return
		}
		secret, err := h.adminStore.RotateWebhookSecret(r.Context(), id)
		if err != nil {
			writeWebhookError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		agentserver.WriteJSONHTTP(w, map[string]any{"id": id, "secret": secret})
	case "test":
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		auth, err := h.authenticateUser(r)
		if err != nil {
			h.writeUserAuthError(w, r, err)
			return
		}
		eventID, err := h.adminStore.EnqueueWebhookTestEvent(r.Context(), id, auth.UserID)
		if err != nil {
			writeWebhookError(w, err)
			return
		}
		if h.webhook != nil {
			h.webhook.Wake()
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"ok": true, "event_id": eventID})
	case "deliveries":
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		deliveries, err := h.adminStore.ListWebhookDeliveries(r.Context(), id, limit)
		if err != nil {
			writeWebhookError(w, err)
			return
		}
		agentserver.WriteJSONHTTP(w, map[string]any{"deliveries": deliveries})
	default:
		http.NotFound(w, r)
	}
}

func (h *GatewayHub) createAdminWebhook(w http.ResponseWriter, r *http.Request) {
	var req webhookCreateRequest
	if err := decodeWebhookJSON(w, r, &req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	ep, secret, err := h.adminStore.CreateWebhookEndpoint(r.Context(), WebhookCreateInput{
		Name: req.Name, Description: req.Description, Provider: req.Provider, URL: req.URL, SignSecret: req.SignSecret,
		EventTypes: req.EventTypes, Scenarios: req.Scenarios, MutationOnly: req.MutationOnly, ExcludeInternal: req.ExcludeInternal,
		ActorUsernames: req.ActorUsernames, ProviderOptions: req.ProviderOptions,
		ScopeCluster: req.ScopeCluster, ScopeInstance: req.ScopeInstance, Enabled: req.Enabled, CreatedBy: auth.UserID,
	})
	if err != nil {
		writeWebhookError(w, err)
		return
	}
	resp := webhookEndpointToJSON(ep)
	if ep.Provider != WebhookProviderDingTalk {
		resp.Secret = secret
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	agentserver.WriteJSONHTTP(w, map[string]any{"id": ep.ID, "endpoint": resp})
}

func (h *GatewayHub) updateAdminWebhook(w http.ResponseWriter, r *http.Request, id string) {
	var req webhookUpdateRequest
	if err := decodeWebhookJSON(w, r, &req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	var providerOpts *WebhookProviderOptions
	providerOptsSet := len(req.ProviderOptions) > 0
	if providerOptsSet && strings.TrimSpace(string(req.ProviderOptions)) != "null" {
		var parsed WebhookProviderOptions
		if err := json.Unmarshal(req.ProviderOptions, &parsed); err != nil {
			writeWebhookError(w, ErrWebhookOptionsInvalid)
			return
		}
		providerOpts = &parsed
	}
	ep, err := h.adminStore.UpdateWebhookEndpoint(r.Context(), id, WebhookUpdateInput{
		Name: req.Name, Description: req.Description, Provider: req.Provider, URL: req.URL,
		SignSecret: req.SignSecret, ClearSignSecret: req.ClearSignSecret,
		EventTypes: req.EventTypes, EventTypesSet: req.EventTypes != nil,
		Scenarios: req.Scenarios, ScenariosSet: req.Scenarios != nil,
		MutationOnly: req.MutationOnly, ExcludeInternal: req.ExcludeInternal,
		ActorUsernames: req.ActorUsernames, ActorUsernamesSet: req.ActorUsernames != nil,
		ProviderOptions: providerOpts, ProviderOptionsSet: providerOptsSet,
		ScopeCluster: req.ScopeCluster, ScopeInstance: req.ScopeInstance, Enabled: req.Enabled,
	})
	if err != nil {
		writeWebhookError(w, err)
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]any{"endpoint": webhookEndpointToJSON(ep)})
}

func decodeWebhookJSON(w http.ResponseWriter, r *http.Request, out any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	return dec.Decode(out)
}

func writeWebhookError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrWebhookNotFound):
		http.Error(w, "webhook_not_found", http.StatusNotFound)
	case errors.Is(err, ErrSecretKeyUnavailable):
		http.Error(w, "webhook_secret_unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, ErrWebhookLimitExceeded):
		http.Error(w, "webhook_limit_exceeded", http.StatusConflict)
	case errors.Is(err, ErrWebhookEndpointDisabled):
		http.Error(w, "webhook_endpoint_disabled", http.StatusConflict)
	case errors.Is(err, ErrWebhookNameInvalid):
		http.Error(w, "webhook_name_invalid", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookEventUnknown):
		http.Error(w, "webhook_event_unknown", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookScopeInvalid):
		http.Error(w, "webhook_scope_invalid", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookURLTooLong):
		http.Error(w, "webhook_url_too_long", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookBlockedDestination):
		http.Error(w, "webhook_blocked_destination", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookInvalidURL):
		http.Error(w, "webhook_invalid_url", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookProviderInvalid):
		http.Error(w, "webhook_provider_invalid", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookScenarioUnknown):
		http.Error(w, "webhook_scenario_unknown", http.StatusBadRequest)
	case errors.Is(err, ErrWebhookOptionsInvalid):
		http.Error(w, "webhook_options_invalid", http.StatusBadRequest)
	default:
		http.Error(w, "webhook_internal_error", http.StatusInternalServerError)
	}
}
