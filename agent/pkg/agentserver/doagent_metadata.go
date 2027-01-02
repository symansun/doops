package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

type cachedUpstreamModels struct {
	models    []string
	expiresAt time.Time
}

var (
	upstreamModelCacheMu       sync.Mutex
	upstreamModelCache         = map[string]cachedUpstreamModels{}
	upstreamModelDiscoveryTTL  = 5 * time.Minute
	upstreamModelDiscoveryFunc = fetchUpstreamOpenAIModels
)

func DiscoverUpstreamProviderModels(ctx context.Context, provider, baseURL, apiKey string) []string {
	provider = strings.TrimSpace(provider)
	baseURL = strings.TrimSpace(baseURL)
	apiKey = strings.TrimSpace(apiKey)
	if provider == "" || baseURL == "" || apiKey == "" || isPlaceholderAPIKey(apiKey) {
		return nil
	}
	fn := upstreamModelDiscoveryFunc
	if fn == nil {
		return nil
	}
	sum := sha256.Sum256([]byte(provider + "\x00" + baseURL + "\x00" + apiKey))
	cacheKey := hex.EncodeToString(sum[:])
	now := time.Now()
	upstreamModelCacheMu.Lock()
	if entry, ok := upstreamModelCache[cacheKey]; ok && now.Before(entry.expiresAt) {
		out := append([]string(nil), entry.models...)
		upstreamModelCacheMu.Unlock()
		return out
	}
	upstreamModelCacheMu.Unlock()

	discovered := fn(ctx, provider, baseURL, apiKey)
	if len(discovered) > 0 {
		upstreamModelCacheMu.Lock()
		upstreamModelCache[cacheKey] = cachedUpstreamModels{
			models:    append([]string(nil), discovered...),
			expiresAt: now.Add(upstreamModelDiscoveryTTL),
		}
		upstreamModelCacheMu.Unlock()
	}
	return discovered
}

func isReservedTestModelHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return true
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return true
	}
	for _, reserved := range []string{"example.com", "example.org", "example.net"} {
		if host == reserved || strings.HasSuffix(host, "."+reserved) {
			return true
		}
	}
	for _, suffix := range []string{".example", ".test", ".invalid"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func fetchUpstreamOpenAIModels(ctx context.Context, provider, baseURL, apiKey string) []string {
	if upstream, ok := DefaultModelVaultProxy.upstreamBaseURLForProxy(baseURL); ok {
		if isReservedTestModelHost(upstream) {
			return nil
		}
	} else if isReservedTestModelHost(baseURL) {
		return nil
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/models"
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	models := make([]string, 0, len(payload.Data))
	seen := make(map[string]struct{}, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || strings.ContainsAny(id, " \t\r\n") {
			continue
		}
		qualified := qualifyProviderModel(provider, id)
		if _, dup := seen[qualified]; dup {
			continue
		}
		seen[qualified] = struct{}{}
		models = append(models, qualified)
	}
	sort.Strings(models)
	return models
}

func (gw *Gateway) HandleAgentMetadataWS(ctx context.Context, doopsSessionID string) (string, error) {
	return gw.handleAgentMetadataWSForModel(ctx, doopsSessionID, "")
}

func (gw *Gateway) handleAgentMetadataWSForModel(ctx context.Context, doopsSessionID, requestedModel string) (string, error) {
	doagentURL := ConfiguredDoagentURL()
	status := InspectDoagentModelChannelsForModel(requestedModel)
	if (status.Status == "unconfigured" || status.Status == "awaiting_model_provider") && status.settingsFound {
		return marshalDoagentMetadataStatus(status)
	}
	if err := ensureDoagentAvailable(doagentURL); err != nil {
		status.Status = "unavailable"
		status.Channels = upsertModelChannel(status.Channels, agentModelChannelStatus{
			Name:    "acp",
			Status:  "error",
			Message: "doagent_unavailable",
		})
		return marshalDoagentMetadataStatus(status)
	}

	resp, err := doagentRPC(doagentURL, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      "metadata-" + doopsSessionID,
		"method":  "initialize",
		"params":  map[string]interface{}{},
	})
	if err != nil {
		status.Status = "unavailable"
		status.Channels = upsertModelChannel(status.Channels, agentModelChannelStatus{
			Name:    "acp",
			Status:  "error",
			Message: "doagent_initialize_failed",
		})
		return marshalDoagentMetadataStatus(status)
	}

	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		status.Status = "unavailable"
		status.Channels = upsertModelChannel(status.Channels, agentModelChannelStatus{
			Name:    "acp",
			Status:  "error",
			Message: "doagent initialize returned no result",
		})
		return marshalDoagentMetadataStatus(status)
	}
	meta, _ := result["_meta"].(map[string]interface{})
	model, _ := meta["model"].(string)
	tools, _ := meta["tools"].([]interface{})
	// New ACP sessions read the delivered settings. initialize reports the process's
	// startup model, which can predate delivery or rotation of the binding.
	if status.settingsFound {
		if meta != nil {
			meta["model"] = status.Model
		}
		if !IsPersonalModelRef(requestedModel) &&
			(status.providerKind == "" || status.providerKind == "openai" || status.providerKind == "openai-compatible") &&
			status.ProviderBaseURL != "" && status.ProviderAPIKey != "" {
			if discovered := DiscoverUpstreamProviderModels(ctx, status.Provider, status.ProviderBaseURL, status.ProviderAPIKey); len(discovered) > 0 {
				status.models = mergeProviderModels(status.Model, status.models, discovered)
			}
		}
	} else if model = strings.TrimSpace(model); model == "" || model == "unconfigured" {
		return marshalDoagentMetadataStatus(status)
	} else {
		status.Model = normalizeProviderModel(status.Provider, model)
	}
	status.Status = "connected"
	status.Channels = upsertModelChannel(status.Channels, agentModelChannelStatus{
		Name:    "acp",
		Status:  "ok",
		Message: "doagent ACP initialize ok",
	})
	data, err := json.Marshal(map[string]interface{}{
		"source":           "doagent",
		"event_formats":    []string{"acp"},
		"event_schema":     "doops.sh/acp-events/v1",
		"history_schema":   DoagentHistorySchema,
		"live_turn_schema": DoagentLiveTurnSchema,
		"status":           status.Status,
		"provider":         status.Provider,
		"model":            status.Model,
		"models":           status.models,
		"tools":            tools,
		"channels":         status.Channels,
		"channel_status":   modelChannelsByName(status.Channels),
		"metadata":         meta,
	})
	if err != nil {
		return "", fmt.Errorf("marshal doagent metadata: %w", err)
	}
	return string(data), nil
}
