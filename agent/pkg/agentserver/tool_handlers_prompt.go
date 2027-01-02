package agentserver

import (
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/user/doops/protocol/api"
)

// Tool handler for prompt-driven Agent work (doagent session and SSE relay).

func (gw *Gateway) HandleToolAgentPrompt(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress := call.Ctx, call.ReqID, call.Args, call.WriteJSON, call.SessionID, call.PushProgress
	var args api.AgentPromptParams
	json.Unmarshal(argBytes, &args)
	displayInstruction := args.Instruction
	operation := strings.ToLower(strings.TrimSpace(args.Operation))
	if operation == "apply" {
		if strings.TrimSpace(args.Instruction) == "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "apply requires a non-empty instruction"))
			return
		}
	}
	if args.Skill != "" {
		cleanSkill := strings.TrimSpace(args.Skill)
		if cleanSkill != args.Skill || !SkillSlugPattern.MatchString(cleanSkill) {
			writeJSON(BuildErrorResponse(reqID, -32602, "invalid_skill_slug: skill must match ^[a-z0-9][a-z0-9-]{0,62}$"))
			return
		}
		skillsRoot := gw.skillsRootDir()
		if info, statErr := os.Stat(skillsRoot); statErr == nil && info.IsDir() {
			if !agentHasSkillInstalled(skillsRoot, cleanSkill) {
				writeJSON(BuildErrorResponse(reqID, -32602, "skill_not_found_on_target: skill "+cleanSkill+" is not installed on target Agent"))
				return
			}
		}
	}
	if len(args.CredentialRefs) != 0 {
		writeJSON(BuildErrorResponse(reqID, -32602, "credential_refs must be resolved by the gateway"))
		return
	}
	if len(args.CredentialBindings) != 0 {
		if operation != "" && operation != "ask" && operation != "apply" {
			writeJSON(BuildErrorResponse(reqID, -32602, "credential bindings require an ask or apply operation"))
			return
		}
		if err := ValidatePromptCredentialAccess(operation, true); err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
			return
		}
		bindingContext, err := CredentialBindingContext(args.CredentialBindings)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
			return
		}
		args.Instruction += "\n\nGateway-managed credential bindings (metadata only; never read Secret values). Use name or credential_id as credential_ref; grant_id and version_id are audit metadata:\n" + bindingContext
		if hasHelmCredentialBinding(args.CredentialBindings) {
			if operation != "apply" {
				writeJSON(BuildErrorResponse(reqID, -32602, "Helm credential bindings require apply"))
				return
			}
			cleanup, err := BindHelmCredentialsForPrompt(sessionID, args.CredentialBindings)
			if err != nil {
				writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
				return
			}
			defer cleanup()
		}
	}
	nativeMode, err := DoagentModeForPrompt(operation, "")
	if err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	if args.ResponseFormat != "" && args.ResponseFormat != "json" {
		writeJSON(BuildErrorResponse(reqID, -32602, `response_format must be "json" when specified`))
		return
	}
	if args.EventFormat != "" && args.EventFormat != "acp" {
		writeJSON(BuildErrorResponse(reqID, -32602, `event_format must be "acp" when specified`))
		return
	}
	if operation == "apply" && len(args.Attachments) > 0 {
		writeJSON(BuildErrorResponse(reqID, -32602, "deployment form does not accept conversation attachments"))
		return
	}
	if err := validateAgentPromptAttachments(args.Attachments); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	switch mode := strings.ToLower(strings.TrimSpace(args.Mode)); mode {
	case "metadata":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		result, err := gw.handleAgentMetadataWSForModel(ctx, sessionID, args.Model)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		} else {
			writeJSON(BuildSuccessResponse(reqID, result))
		}
		return
	case "history":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		result, err := gw.HandleAgentHistoryWS(ctx, sessionID)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		} else {
			writeJSON(BuildSuccessResponse(reqID, result))
		}
		return
	case "sessions":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		result, err := gw.handleAgentSessionsWS(ctx, sessionID)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		} else {
			writeJSON(BuildSuccessResponse(reqID, result))
		}
		return
	case "status":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		statusView := gw.PromptTurnHub().Status(sessionID)
		encoded, err := json.Marshal(statusView)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
		} else {
			writeJSON(BuildSuccessResponse(reqID, string(encoded)))
		}
		return
	case "attach":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		gw.PromptTurnHub().Attach(ctx, reqID, sessionID, args.TurnID, args.AfterSeq, args.SkipReplay, pushProgress, writeJSON)
		return
	case "cancel":
		if args.ResponseFormat != "" {
			writeJSON(BuildErrorResponse(reqID, -32602, "response_format is only supported for agent prompts"))
			return
		}
		canceled, activeTurnID := gw.PromptTurnHub().Cancel(sessionID, args.TurnID)
		encoded, _ := json.Marshal(map[string]interface{}{
			"canceled":   canceled,
			"turn_id":    activeTurnID,
			"not_active": !canceled,
		})
		writeJSON(BuildSuccessResponse(reqID, string(encoded)))
		return
	case "":
	default:
		writeJSON(BuildErrorResponse(reqID, -32602, "unsupported agent prompt mode: "+mode))
		return
	}
	gw.HandleAgentPromptWS(
		ctx,
		reqID,
		sessionID,
		args.Instruction,
		args.Attachments,
		args.Model,
		args.ResponseFormat,
		AgentPromptExecutionContext{
			NativeMode:          nativeMode,
			RequireToolEvidence: operation == "apply",
			StructuredEvents:    args.EventFormat == "acp",
			Skill:               args.Skill,
			DisplayInstruction:  displayInstruction,
		},
		pushProgress,
		writeJSON,
	)
}

func ValidatePromptCredentialAccess(operation string, hasCredentials bool) error {
	if !hasCredentials {
		return nil
	}
	operation = strings.ToLower(strings.TrimSpace(operation))
	if operation == "apply" {
		return nil
	}
	return errors.New("credential bindings require an apply operation")
}
