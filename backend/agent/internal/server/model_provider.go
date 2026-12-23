package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A modelProvider credential is the doagent model configuration for one
// target. The Gateway stores it encrypted and delivers it to the granted
// Agent, which merges it into doagent's fixed settings file. No mounted
// settings Secret is involved.

const modelProviderProbeTimeout = 90 * time.Second

// modelProviderPayload is the strict payload of a modelProvider credential.
// Provider entries use doagent's settings.json `provider` shape and are passed
// through unchanged.
type modelProviderPayload struct {
	Model         string                     `json:"model"`
	Provider      map[string]json.RawMessage `json:"provider"`
	ImageProvider string                     `json:"image_provider,omitempty"`
	ImageModel    string                     `json:"image_model,omitempty"`
	MaxTokens     int                        `json:"max_tokens,omitempty"`
}

func decodeModelProviderPayload(payload []byte) (modelProviderPayload, error) {
	var value modelProviderPayload
	if err := decodeStrictCredentialPayload(payload, &value); err != nil {
		return modelProviderPayload{}, ErrCredentialPayloadInvalid
	}
	value.Model = strings.TrimSpace(value.Model)
	providerID, modelName, ok := strings.Cut(value.Model, "/")
	if !ok || strings.TrimSpace(providerID) == "" || strings.TrimSpace(modelName) == "" ||
		len(value.Provider) == 0 || len(value.Provider) > 32 {
		return modelProviderPayload{}, ErrCredentialPayloadInvalid
	}
	if _, exists := value.Provider[providerID]; !exists {
		return modelProviderPayload{}, ErrCredentialPayloadInvalid
	}
	for id, raw := range value.Provider {
		if !validCredentialMetadataToken(id, 64) || strings.Contains(id, "/") {
			return modelProviderPayload{}, ErrCredentialPayloadInvalid
		}
		var entry struct {
			Options struct {
				APIKey  string `json:"apiKey"`
				BaseURL string `json:"baseURL"`
			} `json:"options"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			return modelProviderPayload{}, ErrCredentialPayloadInvalid
		}
		key := strings.TrimSpace(entry.Options.APIKey)
		// The Gateway is the only key source: file, env and keyring references
		// would make the Agent depend on host state the Gateway cannot verify.
		if key == "" || strings.HasPrefix(key, "{") {
			return modelProviderPayload{}, ErrCredentialPayloadInvalid
		}
		if entry.Options.BaseURL != "" && !validCredentialEndpoint(entry.Options.BaseURL, false) {
			return modelProviderPayload{}, ErrCredentialPayloadInvalid
		}
	}
	if value.MaxTokens < 0 || value.MaxTokens > 262144 {
		return modelProviderPayload{}, ErrCredentialPayloadInvalid
	}
	if value.ImageProvider != "" {
		if _, exists := value.Provider[strings.TrimSpace(value.ImageProvider)]; !exists {
			return modelProviderPayload{}, ErrCredentialPayloadInvalid
		}
	}
	return value, nil
}

// modelProviderRecord marks which credential version supplied the model in
// doagent's settings file. Only metadata is stored here.
type modelProviderRecord struct {
	CredentialID   string `json:"credential_id"`
	GrantID        string `json:"grant_id"`
	VersionID      string `json:"version_id"`
	Digest         string `json:"digest"`
	OwnerID        string `json:"owner_id,omitempty"`
	ProviderPrefix string `json:"provider_prefix,omitempty"`
	Model          string `json:"model,omitempty"`
}

// modelProviderRegistryRecord tracks the target default model slot plus any
// per-user personal modelProvider slots materialized into settings.json.
// Only non-secret metadata is stored here.
type modelProviderRegistryRecord struct {
	Target *modelProviderRecord           `json:"target,omitempty"`
	Users  map[string]modelProviderRecord `json:"users,omitempty"`
}

func personalModelProviderPrefix(ownerID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ownerID)))
	return "u_" + hex.EncodeToString(sum[:5]) + "_"
}

func isPersonalModelProviderKey(providerID string) bool {
	return strings.HasPrefix(strings.TrimSpace(providerID), "u_")
}

func isPersonalModelRef(model string) bool {
	providerID, _, ok := strings.Cut(strings.TrimSpace(model), "/")
	return ok && isPersonalModelProviderKey(providerID)
}

func namespacePersonalModelPayload(ownerID string, payload modelProviderPayload) (string, map[string]json.RawMessage, error) {
	prefix := personalModelProviderPrefix(ownerID)
	out := make(map[string]json.RawMessage, len(payload.Provider))
	for id, raw := range payload.Provider {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", nil, ErrCredentialPayloadInvalid
		}
		opts, _ := obj["options"].(map[string]any)
		if opts == nil {
			opts = map[string]any{}
		}
		if kind, _ := opts["kind"].(string); strings.TrimSpace(kind) == "" {
			opts["kind"] = id
		}
		obj["options"] = opts
		encoded, err := json.Marshal(obj)
		if err != nil {
			return "", nil, ErrCredentialPayloadInvalid
		}
		out[prefix+id] = encoded
	}
	providerID, modelName, _ := strings.Cut(strings.TrimSpace(payload.Model), "/")
	return prefix + strings.TrimSpace(providerID) + "/" + strings.TrimSpace(modelName), out, nil
}

func modelProviderRecordPath() string {
	return filepath.Join(filepath.Dir(doagentSettingsPath()), "doops-model-provider.json")
}

func modelProviderRegistryPath() string {
	return filepath.Join(filepath.Dir(doagentSettingsPath()), "doops-model-providers.json")
}

var modelProviderSettingsMu sync.Mutex

func modelProviderPendingPath() string { return modelProviderRecordPath() + ".pending" }

// An interrupted write cannot establish ownership of the settings. Remove the
// model fields before accepting further deliveries, then let the Gateway redeliver.
func recoverPendingModelSettings() error {
	if _, err := os.Lstat(modelProviderPendingPath()); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defaultModelVaultProxy.clearAll()
	if err := writeDoagentSettings(nil); err != nil {
		return err
	}
	if err := os.Remove(modelProviderRecordPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(modelProviderRegistryPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(modelProviderPendingPath())
}

func readModelProviderRecord() (modelProviderRecord, bool) {
	data, err := os.ReadFile(modelProviderRecordPath())
	if err != nil {
		return modelProviderRecord{}, false
	}
	var record modelProviderRecord
	if json.Unmarshal(data, &record) != nil || record.CredentialID == "" || record.GrantID == "" {
		return modelProviderRecord{}, false
	}
	return record, true
}

func readModelProviderRegistry() modelProviderRegistryRecord {
	var reg modelProviderRegistryRecord
	if data, err := os.ReadFile(modelProviderRegistryPath()); err == nil {
		_ = json.Unmarshal(data, &reg)
	}
	if reg.Target == nil {
		if legacy, ok := readModelProviderRecord(); ok {
			reg.Target = &legacy
		}
	}
	if reg.Users == nil {
		reg.Users = map[string]modelProviderRecord{}
	}
	return reg
}

func writeModelProviderRegistry(reg modelProviderRegistryRecord) error {
	if reg.Target != nil {
		legacyData, _ := json.Marshal(reg.Target)
		if err := writeFileAtomic0600(modelProviderRecordPath(), legacyData); err != nil {
			return err
		}
	} else {
		if err := os.Remove(modelProviderRecordPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if reg.Target == nil && len(reg.Users) == 0 {
		if err := os.Remove(modelProviderRegistryPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	encoded, err := json.Marshal(reg)
	if err != nil {
		return err
	}
	return writeFileAtomic0600(modelProviderRegistryPath(), encoded)
}

// Runtime MCP servers and permissions every DoOps doagent session needs. They
// are owned by the Agent image, not by any credential.
var doagentRuntimeMCPServers = []map[string]any{
	doagentRuntimeMCPServer("doops"),
	doagentRuntimeMCPServer("dosql"),
}

func doagentRuntimeMCPServer(domain string) map[string]any {
	return map[string]any{
		"name": domain, "command": "/app/doops-agent",
		"args": []string{"mcp-stdio", "--domain", domain},
		"env":  map[string]string{}, "cwd": nil, "status": "Unknown",
		"capabilities": []string{"tools"}, "auto_start": true,
		"tool_timeout_secs": mcpToolTimeoutSeconds(), "required": true, "trusted_result_attestation": true,
	}
}

var doagentRuntimePermissions = map[string]any{
	"default_mode": "restricted",
	"presets": map[string]any{
		"always_allow": []string{"mcp_doops_inventory_search", "mcp_doops_monitor_read", "mcp_doops_kb_read", "mcp_dosql_read"},
		"always_deny":  []string{},
	},
	"timeout_seconds": 30,
}

// modelSettingsKeys are the settings fields a modelProvider credential owns.
var modelSettingsKeys = []string{"model", "provider", "api", "model_tiers", "default_models", "image_provider", "image_model"}

// EnsureDoagentBaseSettings writes doagent's fixed settings file with the
// runtime MCP servers and permissions. Model fields survive only when a
// Gateway-delivered credential recorded them; anything else (for example a
// key copied from a previously mounted Secret) is dropped, so a stale provider
// is never used. The Gateway delivers the model after the Agent connects.
func EnsureDoagentBaseSettings() error {
	modelProviderSettingsMu.Lock()
	defer modelProviderSettingsMu.Unlock()
	if err := recoverPendingModelSettings(); err != nil {
		return errors.New("credential_target_outcome_unknown")
	}
	reg := readModelProviderRegistry()
	settings := map[string]any{}
	regChanged := false
	if reg.Target != nil || len(reg.Users) > 0 {
		if data, err := os.ReadFile(doagentSettingsPath()); err == nil {
			var existing map[string]any
			if json.Unmarshal(data, &existing) == nil {
				if reg.Target != nil {
					for _, key := range modelSettingsKeys {
						if key == "provider" {
							continue
						}
						if value, ok := existing[key]; ok {
							settings[key] = value
						}
					}
				}
				hasTargetProvider := false
				survivingPrefixes := map[string]bool{}
				if existingProviders, ok := existing["provider"].(map[string]any); ok {
					kept := map[string]any{}
					allowedPrefixes := make([]string, 0, len(reg.Users))
					for ownerID := range reg.Users {
						allowedPrefixes = append(allowedPrefixes, personalModelProviderPrefix(ownerID))
					}
					keepProvider := func(pid string, val any, matchedPrefix string) {
						apiKey, baseURL := providerCredentials(existingProviders, pid)
						if isModelVaultProxyURL(baseURL) {
							if !defaultModelVaultProxy.isLiveProxyEntry(pid, baseURL, apiKey) {
								return
							}
							kept[pid] = val
						} else {
							spec, obj, specErr := extractProviderSlotSpec(pid, val)
							if specErr != nil {
								return
							}
							vaultReg, regErr := defaultModelVaultProxy.registerSlot(spec)
							if regErr != nil {
								return
							}
							kept[pid] = applyModelVaultRegistrationToProvider(obj, vaultReg)
						}
						if matchedPrefix == "" {
							hasTargetProvider = true
						} else {
							survivingPrefixes[matchedPrefix] = true
						}
					}
					for pid, val := range existingProviders {
						if !isPersonalModelProviderKey(pid) {
							if reg.Target != nil {
								keepProvider(pid, val, "")
							}
							continue
						}
						for _, prefix := range allowedPrefixes {
							if strings.HasPrefix(pid, prefix) {
								keepProvider(pid, val, prefix)
								break
							}
						}
					}
					if len(kept) > 0 {
						settings["provider"] = kept
					}
				}
				if reg.Target != nil && !hasTargetProvider {
					for _, key := range modelSettingsKeys {
						if key != "provider" {
							delete(settings, key)
						}
					}
					reg.Target = nil
					regChanged = true
				}
				for ownerID := range reg.Users {
					if !survivingPrefixes[personalModelProviderPrefix(ownerID)] {
						delete(reg.Users, ownerID)
						regChanged = true
					}
				}
			}
		}
		if regChanged {
			_ = writeModelProviderRegistry(reg)
		}
	} else {
		defaultModelVaultProxy.clearAll()
		_ = os.Remove(modelProviderRecordPath())
		_ = os.Remove(modelProviderRegistryPath())
	}
	return writeDoagentSettings(settings)
}

func readExistingDoagentModelFields() map[string]any {
	out := map[string]any{}
	data, err := os.ReadFile(doagentSettingsPath())
	if err != nil {
		return out
	}
	var existing map[string]any
	if json.Unmarshal(data, &existing) != nil {
		return out
	}
	for _, key := range modelSettingsKeys {
		if value, ok := existing[key]; ok {
			out[key] = value
		}
	}
	return out
}

func writeDoagentSettings(model map[string]any) error {
	settings := map[string]any{}
	for key, value := range model {
		settings[key] = value
	}
	settings["mcp_servers"] = effectiveDoagentMCPServers()
	settings["permissions"] = effectiveDoagentPermissions()
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	defer clear(encoded)
	if err := writeFileAtomic0600(doagentSettingsPath(), append(encoded, '\n')); err != nil {
		return err
	}
	syncModelSecretScrubberFromSettings(settings)
	return nil
}

func writeFileAtomic0600(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// probeModelProvider calls the model once through doagent. The payload goes
// on stdin; doagent prints only status and a stable error category.
var probeModelProvider = func(ctx context.Context, payload modelProviderPayload) error {
	input, err := json.Marshal(map[string]any{"model": payload.Model, "provider": payload.Provider})
	if err != nil {
		return ErrCredentialPayloadInvalid
	}
	defer clear(input)
	ctx, cancel := context.WithTimeout(ctx, modelProviderProbeTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "do-agent", "model", "probe", "--timeout-secs", "60")
	command.Stdin = bytes.NewReader(input)
	output, runErr := command.Output()
	var report struct {
		Status        string `json:"status"`
		ErrorCategory string `json:"errorCategory"`
	}
	if json.Unmarshal(bytes.TrimSpace(output), &report) != nil {
		if runErr != nil {
			return errors.New("model_probe_unavailable")
		}
		return errors.New("model_probe_result_invalid")
	}
	if report.Status == "verified" && runErr == nil {
		return nil
	}
	if validCredentialErrorCategory(report.ErrorCategory) && strings.HasPrefix(report.ErrorCategory, "model_") {
		return errors.New(report.ErrorCategory)
	}
	return errors.New("model_probe_failed")
}

func materializeModelProviderCredential(ctx context.Context, req CredentialMaterializeRequest) (CredentialMaterialization, error) {
	if req.Scope.Use != CredentialUseModelProvider {
		return CredentialMaterialization{}, errors.New("credential_use_mismatch")
	}
	payload, err := decodeModelProviderPayload(req.Payload)
	if err != nil {
		return CredentialMaterialization{}, err
	}
	if err := probeModelProvider(ctx, payload); err != nil {
		return CredentialMaterialization{}, err
	}
	sum := sha256.Sum256(req.Payload)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	ownerID := strings.TrimSpace(req.ModelOwnerID)

	modelProviderSettingsMu.Lock()
	defer modelProviderSettingsMu.Unlock()
	if err := recoverPendingModelSettings(); err != nil {
		return CredentialMaterialization{}, errors.New("credential_target_outcome_unknown")
	}
	reg := readModelProviderRegistry()
	model := readExistingDoagentModelFields()
	providers, _ := model["provider"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}

	prevVault := defaultModelVaultProxy.snapshotSlots()
	rollbackVault := func() {
		defaultModelVaultProxy.restoreSlots(prevVault)
		syncModelSecretScrubberFromSettings(nil)
	}

	var rec modelProviderRecord
	if ownerID == "" {
		// Target/platform slot: keep real API keys exclusively inside the
		// in-process loopback vault proxy; write only loopback URL + opaque
		// proxy token into settings.json while preserving personal u_* slots.
		specs := make([]modelVaultSlotSpec, 0, len(payload.Provider))
		providerObjs := make(map[string]map[string]any, len(payload.Provider))
		for k, v := range payload.Provider {
			spec, obj, specErr := extractProviderSlotSpec(k, v)
			if specErr != nil {
				return CredentialMaterialization{}, specErr
			}
			specs = append(specs, spec)
			providerObjs[k] = obj
		}
		regs, vaultErr := defaultModelVaultProxy.replaceGroup("", specs)
		if vaultErr != nil {
			return CredentialMaterialization{}, vaultErr
		}
		for k := range providers {
			if !isPersonalModelProviderKey(k) {
				delete(providers, k)
			}
		}
		for k, obj := range providerObjs {
			providers[k] = applyModelVaultRegistrationToProvider(obj, regs[k])
		}
		model["model"] = payload.Model
		model["provider"] = providers
		if payload.ImageProvider != "" {
			model["image_provider"] = payload.ImageProvider
		} else {
			delete(model, "image_provider")
		}
		if payload.ImageModel != "" {
			model["image_model"] = payload.ImageModel
		} else {
			delete(model, "image_model")
		}
		if payload.MaxTokens > 0 {
			apiCfg, _ := model["api"].(map[string]any)
			if apiCfg == nil {
				apiCfg = map[string]any{}
			}
			apiCfg["max_tokens"] = payload.MaxTokens
			model["api"] = apiCfg
		} else {
			delete(model, "api")
		}
		rec = modelProviderRecord{
			CredentialID: req.CredentialID, GrantID: req.GrantID, VersionID: req.VersionID,
			Digest: digest, Model: payload.Model,
		}
		reg.Target = &rec
	} else {
		// Personal BYOK slot: replace only this user's namespaced u_<hash>_* providers.
		// Real API keys remain strictly inside defaultModelVaultProxy memory; never
		// touch top-level model or any other user's/target's providers.
		prefix := personalModelProviderPrefix(ownerID)
		namespacedModel, namespacedProviders, nsErr := namespacePersonalModelPayload(ownerID, payload)
		if nsErr != nil {
			return CredentialMaterialization{}, nsErr
		}
		specs := make([]modelVaultSlotSpec, 0, len(namespacedProviders))
		providerObjs := make(map[string]map[string]any, len(namespacedProviders))
		for k, v := range namespacedProviders {
			spec, obj, specErr := extractProviderSlotSpec(k, v)
			if specErr != nil {
				return CredentialMaterialization{}, specErr
			}
			specs = append(specs, spec)
			providerObjs[k] = obj
		}
		regs, vaultErr := defaultModelVaultProxy.replaceGroup(prefix, specs)
		if vaultErr != nil {
			return CredentialMaterialization{}, vaultErr
		}
		for k := range providers {
			if strings.HasPrefix(k, prefix) {
				delete(providers, k)
			}
		}
		for k, obj := range providerObjs {
			providers[k] = applyModelVaultRegistrationToProvider(obj, regs[k])
		}
		model["provider"] = providers
		rec = modelProviderRecord{
			CredentialID: req.CredentialID, GrantID: req.GrantID, VersionID: req.VersionID,
			Digest: digest, OwnerID: ownerID, ProviderPrefix: prefix, Model: namespacedModel,
		}
		reg.Users[ownerID] = rec
	}

	pendingBytes, _ := json.Marshal(rec)
	if err := writeFileAtomic0600(modelProviderPendingPath(), pendingBytes); err != nil {
		rollbackVault()
		return CredentialMaterialization{}, errors.New("model_settings_write_failed")
	}
	if err := writeDoagentSettings(model); err != nil {
		rollbackVault()
		if removeErr := os.Remove(modelProviderPendingPath()); removeErr != nil {
			return CredentialMaterialization{}, errors.New("credential_target_outcome_unknown")
		}
		return CredentialMaterialization{}, errors.New("model_settings_write_failed")
	}
	if err := writeModelProviderRegistry(reg); err != nil {
		return CredentialMaterialization{}, errors.New("credential_target_outcome_unknown")
	}
	if err := os.Remove(modelProviderPendingPath()); err != nil {
		return CredentialMaterialization{}, errors.New("credential_target_outcome_unknown")
	}
	result := CredentialMaterialization{
		CredentialID: req.CredentialID, GrantID: req.GrantID, VersionID: req.VersionID,
		ResourceName: credentialSecretName(req.CredentialID, req.GrantID),
		Namespace:    req.Scope.Namespace, Status: "verified", Digest: digest,
		ResourceVersion: "settings-" + strings.TrimPrefix(digest, "sha256:")[:16],
	}
	return result, nil
}

// cleanupModelProviderCredential removes the delivered model slot when the
// settings file still carries this credential grant (and version, unless any
// version is requested). Personal slots remove only that owner's u_<hash>_*
// providers; target slots remove only top-level target model fields.
func cleanupModelProviderCredential(req CredentialCleanupRequest) (bool, error) {
	if req.CredentialType != "" && req.CredentialType != CredentialTypeModelProvider {
		return false, nil
	}
	modelProviderSettingsMu.Lock()
	defer modelProviderSettingsMu.Unlock()
	if req.CredentialType == "" {
		if _, err := os.Lstat(modelProviderPendingPath()); errors.Is(err, os.ErrPermission) {
			return false, nil
		}
	}
	if err := recoverPendingModelSettings(); err != nil {
		return false, errors.New("credential_target_outcome_unknown")
	}
	reg := readModelProviderRegistry()
	ownerID := strings.TrimSpace(req.ModelOwnerID)

	// If ownerID was omitted by an older caller, also check personal user slots by credential+grant.
	if ownerID == "" {
		for uid, urec := range reg.Users {
			if urec.CredentialID == req.CredentialID && urec.GrantID == req.GrantID {
				ownerID = uid
				break
			}
		}
	}

	if ownerID != "" {
		urec, ok := reg.Users[ownerID]
		if !ok || urec.CredentialID != req.CredentialID || urec.GrantID != req.GrantID {
			return false, nil
		}
		if !req.AnyVersion && urec.VersionID != req.VersionID {
			return true, nil
		}
		prefix := urec.ProviderPrefix
		if prefix == "" {
			prefix = personalModelProviderPrefix(ownerID)
		}
		model := readExistingDoagentModelFields()
		if providers, ok := model["provider"].(map[string]any); ok {
			for k := range providers {
				if strings.HasPrefix(k, prefix) {
					delete(providers, k)
				}
			}
			if len(providers) == 0 {
				delete(model, "provider")
			} else {
				model["provider"] = providers
			}
		}
		delete(reg.Users, ownerID)
		defaultModelVaultProxy.removeByPrefix(prefix)
		if err := writeDoagentSettings(model); err != nil {
			return false, errors.New("credential_target_outcome_unknown")
		}
		if err := writeModelProviderRegistry(reg); err != nil {
			return false, errors.New("credential_target_outcome_unknown")
		}
		return true, nil
	}

	if reg.Target == nil || reg.Target.CredentialID != req.CredentialID || reg.Target.GrantID != req.GrantID {
		return false, nil
	}
	if !req.AnyVersion && reg.Target.VersionID != req.VersionID {
		return true, nil
	}
	model := readExistingDoagentModelFields()
	delete(model, "model")
	delete(model, "image_provider")
	delete(model, "image_model")
	delete(model, "model_tiers")
	delete(model, "default_models")
	if providers, ok := model["provider"].(map[string]any); ok {
		for k := range providers {
			if !isPersonalModelProviderKey(k) {
				delete(providers, k)
			}
		}
		if len(providers) == 0 {
			delete(model, "provider")
		} else {
			model["provider"] = providers
		}
	}
	reg.Target = nil
	defaultModelVaultProxy.removeNonPersonal()
	if err := writeDoagentSettings(model); err != nil {
		return false, errors.New("credential_target_outcome_unknown")
	}
	if err := writeModelProviderRegistry(reg); err != nil {
		return false, errors.New("credential_target_outcome_unknown")
	}
	return true, nil
}

// modelProviderPayloadFromSettings turns a doagent settings.json (for example a
// previously mounted model Secret) into a modelProvider payload. Only the model
// fields are kept; runtime MCP servers, permissions and other host settings are
// owned by the Agent image and are dropped.
func modelProviderPayloadFromSettings(settings []byte) ([]byte, error) {
	var source struct {
		Model         string                     `json:"model"`
		Provider      map[string]json.RawMessage `json:"provider"`
		ImageProvider string                     `json:"image_provider"`
		ImageModel    string                     `json:"image_model"`
	}
	if err := json.Unmarshal(settings, &source); err != nil {
		return nil, ErrCredentialPayloadInvalid
	}
	value := map[string]any{"model": strings.TrimSpace(source.Model), "provider": source.Provider}
	if source.ImageProvider != "" {
		value["image_provider"] = source.ImageProvider
	}
	if source.ImageModel != "" {
		value["image_model"] = source.ImageModel
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, ErrCredentialPayloadInvalid
	}
	if _, err := decodeModelProviderPayload(payload); err != nil {
		clear(payload)
		return nil, ErrCredentialPayloadInvalid
	}
	return payload, nil
}

// credentialImportFormatMatchesType pairs each Secret import format with the
// credential type it produces.
func credentialImportFormatMatchesType(format string, credentialType CredentialType) bool {
	switch format {
	case "":
		return credentialType == CredentialTypeOpaque
	case credentialImportFormatDoagentSettings:
		return credentialType == CredentialTypeModelProvider
	default:
		return false
	}
}

// doagentSettingsFile is the only settings file doagent reads. It is a variable
// solely so tests can point it at a fixture.
var doagentSettingsFile = "/root/.agent/settings.json"

func doagentSettingsPath() string {
	return doagentSettingsFile
}
