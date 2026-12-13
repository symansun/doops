package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func (gw *Gateway) handleAgentMetadataWS(ctx context.Context, doopsSessionID string) (string, error) {
	return gw.handleAgentMetadataWSForModel(ctx, doopsSessionID, "")
}

func (gw *Gateway) handleAgentMetadataWSForModel(ctx context.Context, doopsSessionID, requestedModel string) (string, error) {
	doagentURL := configuredDoagentURL()
	status := inspectDoagentModelChannelsForModel(requestedModel)
	if (status.status == "unconfigured" || status.status == "awaiting_model_provider") && status.settingsFound {
		return marshalDoagentMetadataStatus(status)
	}
	if err := ensureDoagentAvailable(doagentURL); err != nil {
		status.status = "unavailable"
		status.channels = upsertModelChannel(status.channels, agentModelChannelStatus{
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
		status.status = "unavailable"
		status.channels = upsertModelChannel(status.channels, agentModelChannelStatus{
			Name:    "acp",
			Status:  "error",
			Message: "doagent_initialize_failed",
		})
		return marshalDoagentMetadataStatus(status)
	}

	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		status.status = "unavailable"
		status.channels = upsertModelChannel(status.channels, agentModelChannelStatus{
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
			meta["model"] = status.model
		}
	} else if model = strings.TrimSpace(model); model == "" || model == "unconfigured" {
		return marshalDoagentMetadataStatus(status)
	} else {
		status.model = normalizeProviderModel(status.provider, model)
	}
	status.status = "connected"
	status.channels = upsertModelChannel(status.channels, agentModelChannelStatus{
		Name:    "acp",
		Status:  "ok",
		Message: "doagent ACP initialize ok",
	})
	data, err := json.Marshal(map[string]interface{}{
		"source":           "doagent",
		"event_formats":    []string{"acp"},
		"event_schema":     "doops.sh/acp-events/v1",
		"history_schema":   doagentHistorySchema,
		"live_turn_schema": doagentLiveTurnSchema,
		"status":           status.status,
		"provider":         status.provider,
		"model":            status.model,
		"models":           status.models,
		"tools":            tools,
		"channels":         status.channels,
		"channel_status":   modelChannelsByName(status.channels),
		"metadata":         meta,
	})
	if err != nil {
		return "", fmt.Errorf("marshal doagent metadata: %w", err)
	}
	return string(data), nil
}
