package server

import "github.com/user/doops/agent/pkg/protocol"

const (
	envPromptRedaction     = protocol.EnvPromptRedaction
	envTerminalAIRedaction = protocol.EnvTerminalAIRedaction
)

func promptRedactionMode() string                  { return protocol.PromptRedactionMode() }
func shouldRedactPromptInput() bool                { return protocol.ShouldRedactPromptInput() }
func redactPromptInput(text string) (string, bool) { return protocol.RedactPromptInput(text) }
func sanitizeSecretText(s string) string           { return protocol.SanitizeSecretText(s) }
func redactSecretText(s string) string             { return protocol.RedactSecretText(s) }
func redactDoagentValue(value interface{}) interface{} {
	return protocol.RedactDoagentValue(value)
}
func mapDoagentValue(value interface{}, text func(string) string) interface{} {
	return protocol.MapDoagentValue(value, text)
}
