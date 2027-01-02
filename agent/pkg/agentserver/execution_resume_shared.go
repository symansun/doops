package agentserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	executionResumeIDMaxLength = 128
)

// executionIDFromToolCall reads the optional execution_id that a client puts
// beside the tools/call arguments. api.ToolCallParams intentionally does not
// carry the field: it is a Gateway-side resume key, not tool input.
func ExecutionIDFromToolCall(rawParams json.RawMessage) (string, error) {
	if len(rawParams) == 0 {
		return "", nil
	}
	var envelope struct {
		ExecutionID string `json:"execution_id"`
	}
	if err := json.Unmarshal(rawParams, &envelope); err != nil {
		return "", nil
	}
	id := strings.TrimSpace(envelope.ExecutionID)
	if id == "" {
		return "", nil
	}
	if len(id) > executionResumeIDMaxLength {
		return "", fmt.Errorf("execution_id is longer than %d characters", executionResumeIDMaxLength)
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':':
		default:
			return "", errors.New("execution_id may only contain letters, digits, '-', '_', '.' and ':'")
		}
	}
	return id, nil
}
