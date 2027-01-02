package agentserver

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/protocol"
)

const (
	ModelSecretRedactionReplacement = protocol.ModelSecretRedactionReplacement
	minScrubbedModelSecretLen       = protocol.MinScrubbedModelSecretLen
)

func SyncModelSecretScrubberFromSettings(settings map[string]any) {
	vaultKeys := DefaultModelVaultProxy.activeSecrets()
	diskKeys := extractModelSettingsAPIKeys(settings)
	if len(vaultKeys) == 0 {
		SetActiveModelSecrets(diskKeys)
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
	SetActiveModelSecrets(merged)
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
	SyncModelSecretScrubberFromSettings(parsed)
}

func extractModelSettingsAPIKeys(settings map[string]any) []string {
	return protocol.ExtractModelSettingsAPIKeys(settings)
}
func SetActiveModelSecrets(keys []string)          { protocol.SetActiveModelSecrets(keys) }
func ScrubActiveModelSecrets(s string) string      { return protocol.ScrubActiveModelSecrets(s) }
func ScrubActiveModelSecretsBytes(b []byte) []byte { return protocol.ScrubActiveModelSecretsBytes(b) }

func Utf8Head(s string, max int) string { return protocol.UTF8Head(s, max) }
func Utf8Tail(s string, max int) string { return protocol.UTF8Tail(s, max) }

func init() {
	dispatcher.Redactor = protocol.RedactSecretText
	dispatcher.MatchedCap = protocol.UTF8Head
}

const (
	EnvPromptRedaction     = protocol.EnvPromptRedaction
	EnvTerminalAIRedaction = protocol.EnvTerminalAIRedaction
)

func PromptRedactionMode() string                  { return protocol.PromptRedactionMode() }
func shouldRedactPromptInput() bool                { return protocol.ShouldRedactPromptInput() }
func RedactPromptInput(text string) (string, bool) { return protocol.RedactPromptInput(text) }
func SanitizeSecretText(s string) string           { return protocol.SanitizeSecretText(s) }
func RedactSecretText(s string) string             { return protocol.RedactSecretText(s) }
func RedactDoagentValue(value interface{}) interface{} {
	return protocol.RedactDoagentValue(value)
}
func mapDoagentValue(value interface{}, text func(string) string) interface{} {
	return protocol.MapDoagentValue(value, text)
}
