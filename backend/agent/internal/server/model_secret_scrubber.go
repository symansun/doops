package server

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync/atomic"
)

const (
	modelSecretRedactionReplacement = "...REDACTED"
	minScrubbedModelSecretLen       = 8
)

var activeModelSecretReplacer atomic.Pointer[strings.Replacer]

// syncModelSecretScrubberFromSettings extracts all materialized provider API
// keys (platform target slots and per-user BYOK u_<hash>_* slots) from the
// in-memory doagent settings map and updates the lock-free runtime scrubber.
// Raw values, hex encodings, and all 3 base64 byte-offset alignments are
// registered so even `cat`, `base64`, or `xxd` on settings.json cannot leak
// raw provider API keys across shell, terminal, or audit outputs.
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

// syncModelSecretScrubberFromDisk seeds the runtime scrubber from the current
// doagent settings file when the Agent starts with pre-materialized settings.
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
	if len(settings) == 0 {
		return nil
	}
	rawProviders, ok := settings["provider"]
	if !ok || rawProviders == nil {
		return nil
	}
	var providers map[string]json.RawMessage
	switch typed := rawProviders.(type) {
	case map[string]json.RawMessage:
		providers = typed
	default:
		encoded, err := json.Marshal(rawProviders)
		if err != nil {
			return nil
		}
		defer clear(encoded)
		if json.Unmarshal(encoded, &providers) != nil {
			return nil
		}
	}
	seen := make(map[string]struct{}, len(providers))
	keys := make([]string, 0, len(providers))
	for _, raw := range providers {
		var entry struct {
			APIKey  string `json:"apiKey"`
			Options struct {
				APIKey string `json:"apiKey"`
			} `json:"options"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		for _, candidate := range []string{strings.TrimSpace(entry.Options.APIKey), strings.TrimSpace(entry.APIKey)} {
			if len(candidate) < minScrubbedModelSecretLen || strings.HasPrefix(candidate, "{") {
				continue
			}
			if _, exists := seen[candidate]; exists {
				continue
			}
			seen[candidate] = struct{}{}
			keys = append(keys, candidate)
		}
	}
	return keys
}

func setActiveModelSecrets(keys []string) {
	if len(keys) == 0 {
		activeModelSecretReplacer.Store(nil)
		return
	}
	variants := make(map[string]struct{}, len(keys)*5)
	addVariant := func(v string) {
		if len(v) >= minScrubbedModelSecretLen {
			variants[v] = struct{}{}
		}
	}
	for _, k := range keys {
		raw := []byte(k)
		addVariant(k)
		// Register hex encoding (both lower and upper) to block xxd/hexdump leaks.
		hexLower := hex.EncodeToString(raw)
		addVariant(hexLower)
		addVariant(strings.ToUpper(hexLower))
		// Register standard base64 and all 3 alignment slices so base64-encoding
		// the enclosing settings.json file still matches at least one full quantum.
		addVariant(base64.StdEncoding.EncodeToString(raw))
		for offset := 0; offset < 3; offset++ {
			if len(raw) <= offset {
				continue
			}
			tail := raw[offset:]
			aligned := len(tail) - (len(tail) % 3)
			if aligned >= 9 {
				addVariant(base64.RawStdEncoding.EncodeToString(tail[:aligned]))
			}
		}
	}
	if len(variants) == 0 {
		activeModelSecretReplacer.Store(nil)
		return
	}
	ordered := make([]string, 0, len(variants))
	for v := range variants {
		ordered = append(ordered, v)
	}
	// Replace longest matches first to avoid partial substring remnants.
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	pairs := make([]string, 0, len(ordered)*2)
	for _, v := range ordered {
		pairs = append(pairs, v, modelSecretRedactionReplacement)
	}
	activeModelSecretReplacer.Store(strings.NewReplacer(pairs...))
}

func scrubActiveModelSecrets(s string) string {
	if s == "" {
		return s
	}
	replacer := activeModelSecretReplacer.Load()
	if replacer == nil {
		return s
	}
	return replacer.Replace(s)
}

func scrubActiveModelSecretsBytes(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	replacer := activeModelSecretReplacer.Load()
	if replacer == nil {
		return b
	}
	orig := string(b)
	scrubbed := replacer.Replace(orig)
	if scrubbed == orig {
		return b
	}
	return []byte(scrubbed)
}
