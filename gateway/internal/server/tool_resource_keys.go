package server

import (
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
	"strings"
)

func resourceKeyForTool(action GatewayAction, tool string, args json.RawMessage, cluster, instance string) string {
	targetMutation := "target-mutation:" + cluster + "/" + instance
	if tool == "doops_credential_import" {
		return "query:credential:" + cluster + "/" + instance + "/" +
			agentserver.ExtractStringArg(args, "namespace") + "/" + agentserver.ExtractStringArg(args, "secret_name")
	}
	if tool == "doops_agent_prompt" {
		var prompt api.AgentPromptParams
		if json.Unmarshal(args, &prompt) == nil &&
			(len(prompt.CredentialRefs) != 0 || len(prompt.CredentialBindings) != 0) {
			return targetMutation
		}
	}
	if tool == "doops_agent_prompt" && agentserver.ExtractStringArg(args, "skill") == "nginx-ops" && action == ActionExec {
		// Nginx activation and reload are shared across website sessions.
		return "nginx:" + cluster + "/" + instance
	}
	switch action {
	case ActionExec:
		if tool == "doops_agent_prompt" && agentserver.ExtractStringArg(args, "operation") == "apply" {
			return targetMutation
		}
		if tool == "doops_shell" || tool == "doops_bg" || tool == "doops_ssh" {
			// A session selects a workspace, not an OS or remote-resource sandbox.
			return targetMutation
		}
		if tool == "doops_task_status" {
			return "query:task:" + agentserver.ExtractStringArg(args, "task_id")
		}
		if tool == "doops_k8s" {
			if !agentserver.GatewayK8SReadOnly(agentserver.ExtractStringArg(args, "operation")) {
				return targetMutation
			}
			if resource := agentserver.ExtractStringArg(args, "resource"); resource != "" {
				return "query:k8s:" + agentserver.ExtractStringArg(args, "namespace") + "/" + canonicalK8SResource(resource)
			}
			if name := agentserver.ExtractStringArg(args, "name"); name != "" {
				return "query:k8s:" + agentserver.ExtractStringArg(args, "namespace") + "/" + agentserver.ExtractStringArg(args, "kind") + "/" + name
			}
			return "query:k8s:" + cluster + "/" + instance
		}
		return targetMutation
	case ActionAsk:
		if sessionID := agentserver.ExtractSession(args); sessionID != "" {
			return "workspace:" + sessionID
		}
	case ActionClean:
		workspace := strings.TrimSpace(agentserver.ExtractStringArg(args, "workspace"))
		if agentserver.ValidateSession(workspace) == nil {
			return "workspace:" + workspace
		}
		return targetMutation
	case ActionPush, ActionWrite:
		if sessionID := agentserver.ExtractSession(args); sessionID != "" {
			return "workspace:" + sessionID
		}
		return targetMutation
	case ActionPull, ActionRead:
		if sessionID := agentserver.ExtractSession(args); sessionID != "" {
			return "workspace:" + sessionID
		}
	case ActionCredentialUse, ActionCredentialRevoke:
		if (tool == "doops_credential_materialize" || tool == "doops_credential_cleanup") && agentserver.ExtractBoolArg(args, "runtime_env_only") {
			return "query:runtime-opaque:" + cluster + "/" + instance + "/" + agentserver.ExtractSession(args)
		}
		return targetMutation
	case ActionAgentUpgrade:
		if tool == agentserver.DelegateUpgradeTool {
			sub := strings.TrimSpace(agentserver.ExtractStringArg(args, "action"))
			tCluster := agentserver.FirstNonEmptyString(strings.TrimSpace(agentserver.ExtractStringArg(args, "target_cluster")), cluster)
			tInstance := agentserver.FirstNonEmptyString(strings.TrimSpace(agentserver.ExtractStringArg(args, "target_instance")), instance)
			if sub == "discover" || sub == "observe" {
				return "query:delegate-upgrade:" + tCluster + "/" + tInstance
			}
			return "delegate-upgrade:" + tCluster + "/" + tInstance
		}
		return "target:" + cluster + "/" + instance
	case ActionCredentialMetadata:
		if sessionID := agentserver.ExtractSession(args); sessionID != "" {
			return "workspace:" + sessionID
		}
	}
	return ""
}

func canonicalK8SResource(resource string) string {
	parts := strings.SplitN(strings.TrimSpace(resource), "/", 2)
	if len(parts) != 2 {
		return strings.TrimSpace(resource)
	}
	aliases := map[string]string{
		"deploy": "deployment", "deployments": "deployment",
		"ds": "daemonset", "daemonsets": "daemonset",
		"sts": "statefulset", "statefulsets": "statefulset",
		"po": "pod", "pods": "pod",
	}
	kind := parts[0]
	if canonical := aliases[kind]; canonical != "" {
		kind = canonical
	}
	return kind + "/" + parts[1]
}
