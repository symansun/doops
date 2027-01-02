package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

func handleCredentialMaterializeTool(ctx context.Context, argBytes json.RawMessage) (string, error) {
	var args CredentialMaterializeRequest
	decoder := json.NewDecoder(bytes.NewReader(argBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", fmt.Errorf("invalid credential materialize params")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "", fmt.Errorf("invalid credential materialize params")
	}
	if err := ValidateSession(strings.TrimSpace(args.SessionID)); err != nil {
		return "", fmt.Errorf("invalid credential materialize session: %w", err)
	}
	result, err := MaterializeCredential(ctx, args)
	clear(args.Payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("encode credential materialization: %w", err)
	}
	return string(encoded), nil
}

func handleCredentialCleanupTool(ctx context.Context, argBytes json.RawMessage) (string, error) {
	var args CredentialCleanupRequest
	decoder := json.NewDecoder(bytes.NewReader(argBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", fmt.Errorf("invalid credential cleanup params")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "", fmt.Errorf("invalid credential cleanup params")
	}
	if err := ValidateSession(strings.TrimSpace(args.SessionID)); err != nil {
		return "", fmt.Errorf("invalid credential cleanup session: %w", err)
	}
	if err := CleanupCredential(ctx, args); err != nil {
		return "", err
	}
	return `{"status":"removed"}`, nil
}

// Tool handlers for credential materialisation, import and cleanup.

func (gw *Gateway) handleToolCredentialImport(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON := call.Ctx, call.ReqID, call.Args, call.WriteJSON
	result, err := handleCredentialSecretImportTool(ctx, argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolCredentialMaterialize(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON := call.Ctx, call.ReqID, call.Args, call.WriteJSON
	result, err := handleCredentialMaterializeTool(ctx, argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}

func (gw *Gateway) handleToolCredentialCleanup(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON := call.Ctx, call.ReqID, call.Args, call.WriteJSON
	result, err := handleCredentialCleanupTool(ctx, argBytes)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}
