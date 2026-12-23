package server

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

type agentModelChannelStatus struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type agentModelRuntimeStatus struct {
	status          string
	source          string
	provider        string
	model           string
	models          []string
	settingsFound   bool
	channels        []agentModelChannelStatus
	providerBaseURL string
	providerAPIKey  string
	providerKind    string
}

func stripPersonalProviderPrefix(id string) string {
	// Format: u_<10-hex>_<originalProvider>
	id = strings.TrimSpace(id)
	if !strings.HasPrefix(id, "u_") {
		return id
	}
	rest := strings.TrimPrefix(id, "u_")
	if idx := strings.IndexByte(rest, '_'); idx > 0 && idx+1 < len(rest) {
		return rest[idx+1:]
	}
	return id
}

func inspectDoagentModelChannels() agentModelRuntimeStatus {
	return inspectDoagentModelChannelsForModel("")
}

func inspectDoagentModelChannelsForModel(requestedModel string) agentModelRuntimeStatus {
	path := doagentSettingsPath()
	status := agentModelRuntimeStatus{
		status: "unconfigured",
		source: "doagent-settings",
		channels: []agentModelChannelStatus{
			{Name: "settings", Status: "error", Message: "settings.json not found"},
			{Name: "api_key", Status: "error", Message: "API key is missing"},
			{Name: "acp", Status: "unknown", Message: "not checked yet"},
		},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return status
	}
	status.settingsFound = true
	status.channels[0] = agentModelChannelStatus{Name: "settings", Status: "ok", Message: path}

	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		status.channels[0] = agentModelChannelStatus{Name: "settings", Status: "error", Message: "settings.json is not valid JSON"}
		return status
	}

	rawProviders, _ := settings["provider"].(map[string]interface{})
	requestedModel = strings.TrimSpace(requestedModel)
	if isPersonalModelRef(requestedModel) {
		reqProvider, reqModelName, _ := strings.Cut(requestedModel, "/")
		providers := map[string]interface{}{}
		if rawProviders != nil {
			if entry, ok := rawProviders[reqProvider]; ok {
				providers[reqProvider] = entry
			}
		}
		if len(providers) == 0 {
			status.status = "awaiting_model_provider"
			status.channels[1] = agentModelChannelStatus{
				Name: "api_key", Status: "pending",
				Message: "waiting for the Gateway to deliver the caller's personal modelProvider credential",
			}
			return status
		}
		apiKey, baseURL := providerCredentials(providers, reqProvider)
		displayBaseURL := strings.TrimSpace(baseURL)
		if isModelVaultProxyURL(baseURL) {
			upstream, live := defaultModelVaultProxy.upstreamBaseURLForProxy(baseURL)
			if !live || !defaultModelVaultProxy.isLiveProxyEntry(reqProvider, baseURL, apiKey) {
				status.status = "awaiting_model_provider"
				status.channels[1] = agentModelChannelStatus{
					Name: "api_key", Status: "pending",
					Message: "waiting for the Gateway to deliver the caller's personal modelProvider credential",
				}
				return status
			}
			displayBaseURL = upstream
		}
		displayProvider := stripPersonalProviderPrefix(reqProvider)
		displayModel := displayProvider + "/" + strings.TrimSpace(reqModelName)
		status.provider = displayProvider
		status.model = displayModel
		status.models = []string{displayModel}
		switch {
		case strings.TrimSpace(apiKey) == "":
			status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is empty"}
		case isPlaceholderAPIKey(apiKey):
			status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is still a placeholder"}
		default:
			msg := "personal API key configured"
			if displayBaseURL != "" {
				msg = "personal API key configured; baseURL=" + displayBaseURL
			}
			status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "ok", Message: msg}
			status.status = "configured"
		}
		return status
	}

	status.model, _ = settings["model"].(string)
	// Exclude isolated per-user BYOK provider entries (u_<hash>_*) when inspecting
	// the target-wide default model so one user's personal key never appears as
	// the target's shared model for other users.
	providers := make(map[string]interface{}, len(rawProviders))
	for k, v := range rawProviders {
		if !isPersonalModelProviderKey(k) {
			providers[k] = v
		}
	}
	if len(providers) > 0 {
		status.provider = providerForSettingsModel(providers, status.model)
		if status.provider == "" {
			status.provider = firstSettingsProvider(providers)
		}
		status.models = mergeProviderModels(status.model, modelsForSettingsProvider(providers, status.provider))
	}
	if len(status.models) == 0 && strings.TrimSpace(status.model) != "" {
		status.models = []string{status.model}
	}
	if strings.TrimSpace(status.model) == "" && len(providers) == 0 {
		// A fresh Agent has no model until the Gateway delivers its
		// modelProvider credential; that is a pending state, not a fault.
		status.status = "awaiting_model_provider"
		status.channels[1] = agentModelChannelStatus{
			Name: "api_key", Status: "pending",
			Message: "waiting for the Gateway to deliver a modelProvider credential bound to this target",
		}
		return status
	}
	if strings.TrimSpace(status.model) == "" || strings.TrimSpace(status.provider) == "" {
		status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "model or provider is missing"}
		return status
	}

	apiKey, baseURL := providerCredentials(providers, status.provider)
	displayBaseURL := strings.TrimSpace(baseURL)
	if isModelVaultProxyURL(baseURL) {
		upstream, live := defaultModelVaultProxy.upstreamBaseURLForProxy(baseURL)
		if !live || !defaultModelVaultProxy.isLiveProxyEntry(status.provider, baseURL, apiKey) {
			status.status = "awaiting_model_provider"
			status.channels[1] = agentModelChannelStatus{
				Name: "api_key", Status: "pending",
				Message: "waiting for the Gateway to deliver a modelProvider credential bound to this target",
			}
			return status
		}
		displayBaseURL = upstream
	}
	status.providerAPIKey = strings.TrimSpace(apiKey)
	status.providerBaseURL = strings.TrimSpace(baseURL)
	status.providerKind = providerKind(providers, status.provider)
	switch {
	case strings.TrimSpace(apiKey) == "":
		status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is empty"}
	case isPlaceholderAPIKey(apiKey):
		status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is still a placeholder"}
	default:
		msg := "API key configured"
		if displayBaseURL != "" {
			msg = "API key configured; baseURL=" + displayBaseURL
		}
		status.channels[1] = agentModelChannelStatus{Name: "api_key", Status: "ok", Message: msg}
		status.status = "configured"
	}
	return status
}

func marshalDoagentMetadataStatus(status agentModelRuntimeStatus) (string, error) {
	data, err := json.Marshal(map[string]interface{}{
		"source":         status.source,
		"event_formats":  []string{"acp"},
		"event_schema":   "doops.sh/acp-events/v1",
		"history_schema": doagentHistorySchema,
		"status":         status.status,
		"provider":       status.provider,
		"model":          status.model,
		"models":         status.models,
		"channels":       status.channels,
		"channel_status": modelChannelsByName(status.channels),
		"metadata": map[string]interface{}{
			"model":    status.model,
			"provider": status.provider,
			"models":   status.models,
		},
	})
	if err != nil {
		return "", fmt.Errorf("marshal doagent metadata status: %w", err)
	}
	return string(data), nil
}

func modelChannelsByName(channels []agentModelChannelStatus) map[string]agentModelChannelStatus {
	out := make(map[string]agentModelChannelStatus, len(channels))
	for _, ch := range channels {
		if ch.Name != "" {
			out[ch.Name] = ch
		}
	}
	return out
}

func upsertModelChannel(channels []agentModelChannelStatus, next agentModelChannelStatus) []agentModelChannelStatus {
	for i := range channels {
		if channels[i].Name == next.Name {
			channels[i] = next
			return channels
		}
	}
	return append(channels, next)
}

func providerForSettingsModel(providers map[string]interface{}, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	for name, raw := range providers {
		cfg, _ := raw.(map[string]interface{})
		models, _ := cfg["models"].(map[string]interface{})
		if _, ok := models[model]; ok {
			return name
		}
		if _, ok := models[providerModelKey(name, model)]; ok {
			return name
		}
	}
	if strings.Contains(model, "/") {
		name := strings.SplitN(model, "/", 2)[0]
		if _, ok := providers[name]; ok {
			return name
		}
	}
	return ""
}

func firstSettingsProvider(providers map[string]interface{}) string {
	for name := range providers {
		return name
	}
	return ""
}

func modelsForSettingsProvider(providers map[string]interface{}, provider string) []string {
	cfg, _ := providers[provider].(map[string]interface{})
	modelsMap, _ := cfg["models"].(map[string]interface{})
	models := make([]string, 0, len(modelsMap))
	seen := make(map[string]struct{}, len(modelsMap))
	for model := range modelsMap {
		qualified := qualifyProviderModel(provider, model)
		if qualified == "" {
			continue
		}
		if _, dup := seen[qualified]; dup {
			continue
		}
		seen[qualified] = struct{}{}
		models = append(models, qualified)
	}
	sort.Strings(models)
	return models
}

func qualifyProviderModel(provider, model string) string {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if model == "" || provider == "" {
		return model
	}
	if strings.HasPrefix(model, provider+"/") {
		return model
	}
	return provider + "/" + model
}

func mergeProviderModels(primary string, lists ...[]string) []string {
	const maxModels = 64
	out := make([]string, 0, 16)
	seen := make(map[string]struct{}, 16)
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || len(out) >= maxModels {
			return
		}
		if _, ok := seen[m]; ok {
			return
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	add(primary)
	for _, list := range lists {
		for _, m := range list {
			add(m)
		}
	}
	return out
}

func providerCredentials(providers map[string]interface{}, provider string) (string, string) {
	cfg, _ := providers[provider].(map[string]interface{})
	options, _ := cfg["options"].(map[string]interface{})
	apiKey, _ := options["apiKey"].(string)
	baseURL, _ := options["baseURL"].(string)
	if apiKey == "" {
		apiKey, _ = options["api_key"].(string)
	}
	return apiKey, baseURL
}

func providerKind(providers map[string]interface{}, provider string) string {
	cfg, _ := providers[provider].(map[string]interface{})
	options, _ := cfg["options"].(map[string]interface{})
	kind, _ := options["kind"].(string)
	return strings.ToLower(strings.TrimSpace(kind))
}

func providerModelKey(provider, model string) string {
	if strings.HasPrefix(model, provider+"/") {
		return strings.TrimPrefix(model, provider+"/")
	}
	return provider + "/" + model
}

func normalizeProviderModel(provider, model string) string {
	model = strings.TrimSpace(model)
	if model == "" || strings.Contains(model, "/") || strings.TrimSpace(provider) == "" {
		return model
	}
	return strings.TrimSpace(provider) + "/" + model
}

func isPlaceholderAPIKey(apiKey string) bool {
	apiKey = strings.TrimSpace(strings.ToLower(apiKey))
	return apiKey == "" || strings.Contains(apiKey, "your_") || strings.Contains(apiKey, "replace") || strings.Contains(apiKey, "placeholder")
}
