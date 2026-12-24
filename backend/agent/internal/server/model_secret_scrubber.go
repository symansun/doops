package server

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/user/doops/agent/internal/dispatcher"
	"github.com/user/doops/agent/pkg/protocol"
)

const (
	modelSecretRedactionReplacement = protocol.ModelSecretRedactionReplacement
	minScrubbedModelSecretLen       = protocol.MinScrubbedModelSecretLen
)

func syncModelSecretScrubberFromSettings(settings map[string]any) {
	vaultKeys := defaultModelVaultProxy.activeSecrets()
	diskKeys := extractModelSettingsAPIKeys(settings)
	if len(vaultKeys) == 0 {
		setActiveModelSecrets(diskKeys)
		return
	}
	seen := make(map[string]struct{}, len(vaultKeys)+len(diskKeys))
	merged := make([]string, 0, len(vaultKeys)+len(diskKeys))
	for _, list := range [][]string{vaultKeys, diskKeys} {
		for _, k := range list {
			k = strings.TrimSpace(k)
			if len(k) < minScrubbedModelSecretLen {
				continue
			}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			merged = append(merged, k)
		}
	}
	setActiveModelSecrets(merged)
}

func syncModelSecretScrubberFromDisk() {
	data, err := os.ReadFile(doagentSettingsPath())
	if err != nil {
		return
	}
	var parsed map[string]any
	if json.Unmarshal(data, &parsed) != nil {
		return
	}
	syncModelSecretScrubberFromSettings(parsed)
}

func extractModelSettingsAPIKeys(settings map[string]any) []string {
	return protocol.ExtractModelSettingsAPIKeys(settings)
}
func setActiveModelSecrets(keys []string)          { protocol.SetActiveModelSecrets(keys) }
func scrubActiveModelSecrets(s string) string      { return protocol.ScrubActiveModelSecrets(s) }
func scrubActiveModelSecretsBytes(b []byte) []byte { return protocol.ScrubActiveModelSecretsBytes(b) }

func utf8Head(s string, max int) string { return protocol.UTF8Head(s, max) }
func utf8Tail(s string, max int) string { return protocol.UTF8Tail(s, max) }

func init() {
	dispatcher.Redactor = protocol.RedactSecretText
	dispatcher.MatchedCap = protocol.UTF8Head
}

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
