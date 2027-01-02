package agentserver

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
	Status          string `json:"-" yaml:"-"`
	source          string
	Provider        string `json:"-" yaml:"-"`
	Model           string `json:"-" yaml:"-"`
	models          []string
	settingsFound   bool
	Channels        []agentModelChannelStatus `json:"-" yaml:"-"`
	ProviderBaseURL string                    `json:"-" yaml:"-"`
	ProviderAPIKey  string                    `json:"-" yaml:"-"`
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

func InspectDoagentModelChannels() agentModelRuntimeStatus {
	return InspectDoagentModelChannelsForModel("")
}

func InspectDoagentModelChannelsForModel(requestedModel string) agentModelRuntimeStatus {
	path := doagentSettingsPath()
	status := agentModelRuntimeStatus{
		Status: "unconfigured",
		source: "doagent-settings",
		Channels: []agentModelChannelStatus{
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
	status.Channels[0] = agentModelChannelStatus{Name: "settings", Status: "ok", Message: path}

	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		status.Channels[0] = agentModelChannelStatus{Name: "settings", Status: "error", Message: "settings.json is not valid JSON"}
		return status
	}

	rawProviders, _ := settings["provider"].(map[string]interface{})
	requestedModel = strings.TrimSpace(requestedModel)
	if IsPersonalModelRef(requestedModel) {
		reqProvider, reqModelName, _ := strings.Cut(requestedModel, "/")
		providers := map[string]interface{}{}
		if rawProviders != nil {
			if entry, ok := rawProviders[reqProvider]; ok {
				providers[reqProvider] = entry
			}
		}
		if len(providers) == 0 {
			status.Status = "awaiting_model_provider"
			status.Channels[1] = agentModelChannelStatus{
				Name: "api_key", Status: "pending",
				Message: "waiting for the Gateway to deliver the caller's personal modelProvider credential",
			}
			return status
		}
		apiKey, baseURL := ProviderCredentials(providers, reqProvider)
		displayBaseURL := strings.TrimSpace(baseURL)
		if IsModelVaultProxyURL(baseURL) {
			upstream, live := DefaultModelVaultProxy.upstreamBaseURLForProxy(baseURL)
			if !live || !DefaultModelVaultProxy.isLiveProxyEntry(reqProvider, baseURL, apiKey) {
				status.Status = "awaiting_model_provider"
				status.Channels[1] = agentModelChannelStatus{
					Name: "api_key", Status: "pending",
					Message: "waiting for the Gateway to deliver the caller's personal modelProvider credential",
				}
				return status
			}
			displayBaseURL = upstream
		}
		displayProvider := stripPersonalProviderPrefix(reqProvider)
		displayModel := displayProvider + "/" + strings.TrimSpace(reqModelName)
		status.Provider = displayProvider
		status.Model = displayModel
		status.models = []string{displayModel}
		switch {
		case strings.TrimSpace(apiKey) == "":
			status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is empty"}
		case isPlaceholderAPIKey(apiKey):
			status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is still a placeholder"}
		default:
			msg := "personal API key configured"
			if displayBaseURL != "" {
				msg = "personal API key configured; baseURL=" + displayBaseURL
			}
			status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "ok", Message: msg}
			status.Status = "configured"
		}
		return status
	}

	status.Model, _ = settings["model"].(string)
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
		status.Provider = providerForSettingsModel(providers, status.Model)
		if status.Provider == "" {
			status.Provider = firstSettingsProvider(providers)
		}
		status.models = mergeProviderModels(status.Model, modelsForSettingsProvider(providers, status.Provider))
	}
	if len(status.models) == 0 && strings.TrimSpace(status.Model) != "" {
		status.models = []string{status.Model}
	}
	if strings.TrimSpace(status.Model) == "" && len(providers) == 0 {
		// A fresh Agent has no model until the Gateway delivers its
		// modelProvider credential; that is a pending state, not a fault.
		status.Status = "awaiting_model_provider"
		status.Channels[1] = agentModelChannelStatus{
			Name: "api_key", Status: "pending",
			Message: "waiting for the Gateway to deliver a modelProvider credential bound to this target",
		}
		return status
	}
	if strings.TrimSpace(status.Model) == "" || strings.TrimSpace(status.Provider) == "" {
		status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "model or provider is missing"}
		return status
	}

	apiKey, baseURL := ProviderCredentials(providers, status.Provider)
	displayBaseURL := strings.TrimSpace(baseURL)
	if IsModelVaultProxyURL(baseURL) {
		upstream, live := DefaultModelVaultProxy.upstreamBaseURLForProxy(baseURL)
		if !live || !DefaultModelVaultProxy.isLiveProxyEntry(status.Provider, baseURL, apiKey) {
			status.Status = "awaiting_model_provider"
			status.Channels[1] = agentModelChannelStatus{
				Name: "api_key", Status: "pending",
				Message: "waiting for the Gateway to deliver a modelProvider credential bound to this target",
			}
			return status
		}
		displayBaseURL = upstream
	}
	status.ProviderAPIKey = strings.TrimSpace(apiKey)
	status.ProviderBaseURL = strings.TrimSpace(baseURL)
	status.providerKind = providerKind(providers, status.Provider)
	switch {
	case strings.TrimSpace(apiKey) == "":
		status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is empty"}
	case isPlaceholderAPIKey(apiKey):
		status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "error", Message: "API key is still a placeholder"}
	default:
		msg := "API key configured"
		if displayBaseURL != "" {
			msg = "API key configured; baseURL=" + displayBaseURL
		}
		status.Channels[1] = agentModelChannelStatus{Name: "api_key", Status: "ok", Message: msg}
		status.Status = "configured"
	}
	return status
}

func marshalDoagentMetadataStatus(status agentModelRuntimeStatus) (string, error) {
	data, err := json.Marshal(map[string]interface{}{
		"source":         status.source,
		"event_formats":  []string{"acp"},
		"event_schema":   "doops.sh/acp-events/v1",
		"history_schema": DoagentHistorySchema,
		"status":         status.Status,
		"provider":       status.Provider,
		"model":          status.Model,
		"models":         status.models,
		"channels":       status.Channels,
		"channel_status": modelChannelsByName(status.Channels),
		"metadata": map[string]interface{}{
			"model":    status.Model,
			"provider": status.Provider,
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

func ProviderCredentials(providers map[string]interface{}, provider string) (string, string) {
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
