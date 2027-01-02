package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/protocol"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	readonlyAskGuardProtocol   = "readonlyAskGuard"
	readonlyAskGuardSchema     = "doops.sh/readonly-ask-guard/v1"
	envRequireReadOnlyAskGuard = "DOOPS_REQUIRE_READONLY_ASK_GUARD"
)

func readonlyAskGuardCapability() map[string]interface{} {
	return map[string]interface{}{
		"schemaVersion":    readonlyAskGuardSchema,
		"readonlyAskGuard": true,
		"tool":             agentserver.CoreMCPRuntimeToolName(agentserver.McpDomainDoops, agentserver.ReadonlyExecMCPToolName),
	}
}

func readonlyAskGuardCapabilityCompatible(value interface{}) bool {
	return protocol.CapabilityMatches(value, readonlyAskGuardCapability())
}

func requireReadOnlyAskGuard() bool {
	return strings.TrimSpace(os.Getenv(envRequireReadOnlyAskGuard)) == "1"
}

var readonlyAskGuardRegistry = struct {
	sync.RWMutex
	supported map[string]bool
}{supported: make(map[string]bool)}

func readonlyAskGuardAgentKey(agent *GatewayAgent) string {
	if agent == nil {
		return ""
	}
	return agent.Key + "\x00" + agent.BootID + "\x00" + fmt.Sprintf("%d", agent.Generation)
}

func setAgentReadOnlyAskGuard(agent *GatewayAgent, supported bool) {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return
	}
	readonlyAskGuardRegistry.Lock()
	readonlyAskGuardRegistry.supported[key] = supported
	readonlyAskGuardRegistry.Unlock()
}

func agentSupportsReadOnlyAskGuard(agent *GatewayAgent) bool {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return false
	}
	readonlyAskGuardRegistry.RLock()
	supported := readonlyAskGuardRegistry.supported[key]
	readonlyAskGuardRegistry.RUnlock()
	return supported
}

func probeAgentReadOnlyAskGuard(ctx context.Context, hub *GatewayHub, agent *GatewayAgent) bool {
	key := readonlyAskGuardAgentKey(agent)
	if key == "" {
		return false
	}
	readonlyAskGuardRegistry.RLock()
	supported, known := readonlyAskGuardRegistry.supported[key]
	readonlyAskGuardRegistry.RUnlock()
	if known {
		return supported
	}
	if hub == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rawOut, err := hub.RunInternalToolCall(probeCtx, agent.Cluster, agent.Instance, agentserver.SkillsInspectTool, map[string]any{
		"session_id": "ro-guard-probe-" + agentserver.RandomHex(4),
	})
	if err != nil {
		return false
	}
	var parsed struct {
		ReadOnlyAskGuard bool `json:"readonly_ask_guard,omitempty"`
	}
	supported = json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &parsed) == nil && parsed.ReadOnlyAskGuard
	setAgentReadOnlyAskGuard(agent, supported)
	return supported
}

func enrichClientCapabilitiesWithReadOnlyAskGuard(agent *GatewayAgent, caps map[string]interface{}) map[string]interface{} {
	if caps == nil || !agentSupportsReadOnlyAskGuard(agent) {
		return caps
	}
	protocols, _ := caps["protocols"].(map[string]interface{})
	if protocols == nil {
		protocols = map[string]interface{}{}
		caps["protocols"] = protocols
	}
	protocols[readonlyAskGuardProtocol] = readonlyAskGuardCapability()
	return caps
}
