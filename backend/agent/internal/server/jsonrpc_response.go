package server

import (
	"github.com/user/doops/agent/api"
	"github.com/user/doops/agent/pkg/protocol"
)

const commandResultStructuredKind = protocol.CommandResultStructuredKind

func buildSuccessResponse(reqID interface{}, text string) api.JSONRPCResponse {
	return protocol.BuildSuccessResponse(reqID, text)
}

func buildStructuredSuccessResponse(reqID interface{}, text string, structuredContent map[string]interface{}) api.JSONRPCResponse {
	return protocol.BuildStructuredSuccessResponse(reqID, text, structuredContent)
}

func buildStreamedCommandSuccessResponse(reqID interface{}) api.JSONRPCResponse {
	return protocol.BuildStreamedCommandSuccessResponse(reqID)
}

func resultHasStreamedCommandContent(result map[string]interface{}) bool {
	return protocol.ResultHasStreamedCommandContent(result)
}

func buildErrorResponse(reqID interface{}, code int, message string) api.JSONRPCResponse {
	return protocol.BuildErrorResponse(reqID, code, message)
}

func buildToolErrorResponse(reqID interface{}, text string) api.JSONRPCResponse {
	return protocol.BuildToolErrorResponse(reqID, text)
}

func buildStructuredToolErrorResponse(reqID interface{}, text string, fields map[string]interface{}) api.JSONRPCResponse {
	return protocol.BuildStructuredToolErrorResponse(reqID, text, fields)
}
