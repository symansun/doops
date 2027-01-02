package server

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestModelVaultProxyAuthSwapStreamingAndIsolation(t *testing.T) {
	realOpenAI := "vault-openai-" + "secret-canary-1001"
	realAnthropic := "vault-anthropic-" + "secret-canary-2002"
	realGemini := "vault-gemini-" + "secret-canary-3003"

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		// Proxy token must never leak to upstream.
		for _, values := range r.Header {
			for _, v := range values {
				if strings.Contains(v, agentserver.ModelVaultTokenPrefix) {
					http.Error(w, "proxy token leaked in header", http.StatusBadRequest)
					return
				}
			}
		}
		if strings.Contains(r.URL.RawQuery, agentserver.ModelVaultTokenPrefix) {
			http.Error(w, "proxy token leaked in query", http.StatusBadRequest)
			return
		}

		switch r.URL.Path {
		case "/v1/chat/completions":
			if got := r.Header.Get("Authorization"); got != "Bearer "+realOpenAI {
				http.Error(w, "bad bearer auth: "+got, http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		case "/anthropic/v1/messages":
			if got := r.Header.Get("X-Api-Key"); got != realAnthropic {
				http.Error(w, "bad x-api-key", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"provider":"anthropic"}`)
		case "/v1beta/models/gemini-2.5-pro:streamGenerateContent":
			if r.Header.Get("X-Goog-Api-Key") != realGemini && r.URL.Query().Get("key") != realGemini {
				http.Error(w, "bad gemini auth", http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("alt") != "sse" {
				http.Error(w, "missing alt=sse query param", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"provider":"gemini"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	vault := agentserver.NewModelVaultProxy()
	t.Cleanup(func() {
		if vault.Srv != nil {
			_ = vault.Srv.Close()
		}
	})

	openaiReg, err := vault.RegisterSlot(agentserver.ModelVaultSlotSpec{
		SlotID: "openai", UpstreamBaseURL: upstream.URL + "/v1", RealAPIKey: realOpenAI, ProviderKind: "openai",
	})
	if err != nil {
		t.Fatalf("register openai: %v", err)
	}
	anthropicReg, err := vault.RegisterSlot(agentserver.ModelVaultSlotSpec{
		SlotID: "u_aaaa111122_anthropic", UpstreamBaseURL: upstream.URL + "/anthropic", RealAPIKey: realAnthropic, ProviderKind: "anthropic",
	})
	if err != nil {
		t.Fatalf("register anthropic: %v", err)
	}
	geminiReg, err := vault.RegisterSlot(agentserver.ModelVaultSlotSpec{
		SlotID: "gemini", UpstreamBaseURL: upstream.URL, RealAPIKey: realGemini, ProviderKind: "google",
	})
	if err != nil {
		t.Fatalf("register gemini: %v", err)
	}

	// 1. OpenAI SSE streaming through loopback proxy injects real Bearer key.
	req, _ := http.NewRequest(http.MethodPost, openaiReg.ProxyBaseURL+"/chat/completions", strings.NewReader(`{"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+openaiReg.ProxyToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("openai proxy request: %v", err)
	}
	scanner := bufio.NewScanner(resp.Body)
	var lines []string
	for scanner.Scan() {
		if line := scanner.Text(); line != "" {
			lines = append(lines, line)
		}
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(lines) != 2 || lines[0] != `data: {"chunk":1}` || lines[1] != "data: [DONE]" {
		t.Fatalf("openai SSE response = %d, lines=%v", resp.StatusCode, lines)
	}

	// 2. Anthropic x-api-key swap works on personal namespaced slot.
	req, _ = http.NewRequest(http.MethodPost, anthropicReg.ProxyBaseURL+"/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", anthropicReg.ProxyToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("anthropic proxy request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"anthropic"`) {
		t.Fatalf("anthropic response = %d %s", resp.StatusCode, string(body))
	}

	// 3. Gemini works with both x-goog-api-key header and ?key= query param, preserving colon path & extra params.
	for _, tc := range []struct {
		name      string
		url       string
		headerKey string
	}{
		{"header", geminiReg.ProxyBaseURL + "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", geminiReg.ProxyToken},
		{"query", geminiReg.ProxyBaseURL + "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse&key=" + geminiReg.ProxyToken, ""},
	} {
		req, _ = http.NewRequest(http.MethodPost, tc.url, strings.NewReader(`{}`))
		if tc.headerKey != "" {
			req.Header.Set("x-goog-api-key", tc.headerKey)
		}
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("gemini %s request: %v", tc.name, err)
		}
		body, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"gemini"`) {
			t.Fatalf("gemini %s response = %d %s", tc.name, resp.StatusCode, string(body))
		}
	}

	// 4. Missing/wrong/cross-slot tokens are rejected with 401 and never reach upstream.
	hitsBeforeReject := upstreamHits.Load()
	for _, tc := range []struct {
		name  string
		url   string
		token string
	}{
		{"missing token", openaiReg.ProxyBaseURL + "/chat/completions", ""},
		{"wrong token", openaiReg.ProxyBaseURL + "/chat/completions", "dvp_wrongtoken00000000000000000000"},
		{"cross-slot token", openaiReg.ProxyBaseURL + "/chat/completions", anthropicReg.ProxyToken},
		{"real upstream key rejected directly", openaiReg.ProxyBaseURL + "/chat/completions", realOpenAI},
	} {
		req, _ = http.NewRequest(http.MethodPost, tc.url, strings.NewReader(`{}`))
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", tc.name, resp.StatusCode)
		}
	}
	if upstreamHits.Load() != hitsBeforeReject {
		t.Fatalf("rejected requests reached upstream: before=%d after=%d", hitsBeforeReject, upstreamHits.Load())
	}

	// 5. Revoking a slot immediately disables it with 404.
	vault.RemoveByPrefix("u_aaaa111122_")
	req, _ = http.NewRequest(http.MethodPost, anthropicReg.ProxyBaseURL+"/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", anthropicReg.ProxyToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("revoked slot request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked slot status = %d, want 404", resp.StatusCode)
	}
}

func TestModelVaultProxyMaterializeZeroOnDiskRestartAndLegacyMigration(t *testing.T) {
	settingsPath := useModelProviderTestSettings(t, nil)

	realTargetKey := "synth-real-target-" + "vault-key-7788"
	realUserAKey := "synth-real-usera-" + "vault-key-9900"

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+realTargetKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data":   []map[string]string{{"id": "gpt-vault-discovered"}},
		})
	}))
	defer upstream.Close()

	prevTransport := agentserver.DefaultModelVaultProxy.Transport
	agentserver.DefaultModelVaultProxy.Mu.Lock()
	agentserver.DefaultModelVaultProxy.Transport = upstream.Client().Transport
	agentserver.DefaultModelVaultProxy.Mu.Unlock()
	t.Cleanup(func() {
		agentserver.DefaultModelVaultProxy.Mu.Lock()
		agentserver.DefaultModelVaultProxy.Transport = prevTransport
		agentserver.DefaultModelVaultProxy.Mu.Unlock()
	})

	// Materialize target platform model pointing at our TLS upstream.
	targetReq := modelProviderTestRequest(
		"credver_"+strings.Repeat("c", 24),
		json.RawMessage(`{"model":"openai/gpt-x","provider":{"openai":{"options":{"apiKey":"`+realTargetKey+`","baseURL":"`+upstream.URL+`/v1","kind":"openai"}}}}`),
	)
	if _, err := agentserver.MaterializeCredential(context.Background(), targetReq); err != nil {
		t.Fatalf("materialize target: %v", err)
	}

	// Materialize personal BYOK model for user-a (default baseURL omitted -> resolved to https://api.openai.com/v1).
	userAReq := modelProviderTestRequest(
		"credver_"+strings.Repeat("d", 24),
		json.RawMessage(`{"model":"openai/gpt-byok","provider":{"openai":{"options":{"apiKey":"`+realUserAKey+`"}}}}`),
	)
	userAReq.CredentialID = "cred_" + strings.Repeat("e", 24)
	userAReq.GrantID = "credgrant_" + strings.Repeat("f", 24)
	userAReq.ModelOwnerID = "usr_vault_a"
	if _, err := agentserver.MaterializeCredential(context.Background(), userAReq); err != nil {
		t.Fatalf("materialize user-a: %v", err)
	}

	// Assert ZERO real API keys exist anywhere on disk inside the .agent directory.
	agentDir := filepath.Dir(settingsPath)
	entries, err := os.ReadDir(agentDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", agentDir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(agentDir, entry.Name()))
		if readErr != nil {
			t.Fatalf("read %s: %v", entry.Name(), readErr)
		}
		if strings.Contains(string(raw), realTargetKey) || strings.Contains(string(raw), realUserAKey) {
			t.Fatalf("real upstream API key leaked to disk file %s", entry.Name())
		}
	}

	// Verify settings.json holds loopback proxy URLs and opaque dvp_ tokens.
	settings := readTestSettings(t, settingsPath)
	providers, _ := settings["provider"].(map[string]any)
	targetToken, targetProxyURL := agentserver.ProviderCredentials(providers, "openai")
	if !strings.HasPrefix(targetToken, agentserver.ModelVaultTokenPrefix) || !agentserver.IsModelVaultProxyURL(targetProxyURL) {
		t.Fatalf("expected loopback vault proxy in settings.json, got token=%q url=%q", targetToken, targetProxyURL)
	}

	// Verify runtime scrubber redacts BOTH the real in-memory key AND the opaque proxy token.
	scrubbed := agentserver.RedactSecretText("leaked real=" + realTargetKey + " token=" + targetToken)
	if strings.Contains(scrubbed, realTargetKey) || strings.Contains(scrubbed, targetToken) {
		t.Fatalf("scrubber failed to redact real key or proxy token: %q", scrubbed)
	}

	// Verify inspectDoagentModelChannels displays the real upstream baseURL (not 127.0.0.1)
	// and discovers models transparently through the loopback vault proxy.
	status := agentserver.InspectDoagentModelChannels()
	if status.Status != "configured" {
		t.Fatalf("expected configured status, got %+v", status)
	}
	if !strings.Contains(status.Channels[1].Message, upstream.URL+"/v1") {
		t.Fatalf("expected channel message to show real upstream baseURL, got %q", status.Channels[1].Message)
	}
	discovered := agentserver.DiscoverUpstreamProviderModels(context.Background(), status.Provider, status.ProviderBaseURL, status.ProviderAPIKey)
	if len(discovered) != 1 || discovered[0] != "openai/gpt-vault-discovered" {
		t.Fatalf("expected upstream model discovery via vault proxy, got %v", discovered)
	}

	// Verify personal slot displays resolved default https://api.openai.com/v1.
	prefixA := agentserver.PersonalModelProviderPrefix("usr_vault_a")
	userStatus := agentserver.InspectDoagentModelChannelsForModel(prefixA + "openai/gpt-byok")
	if userStatus.Status != "configured" || !strings.Contains(userStatus.Channels[1].Message, "https://api.openai.com/v1") {
		t.Fatalf("expected personal model resolved to https://api.openai.com/v1, got %+v", userStatus)
	}

	// Simulate pod restart: in-memory vault is wiped while settings.json still has dead loopback URLs.
	agentserver.DefaultModelVaultProxy.ClearAll()
	if deadStatus := agentserver.InspectDoagentModelChannels(); deadStatus.Status != "awaiting_model_provider" {
		t.Fatalf("expected awaiting_model_provider after vault restart, got %+v", deadStatus)
	}
	if err := agentserver.EnsureDoagentBaseSettings(); err != nil {
		t.Fatalf("EnsureDoagentBaseSettings after restart: %v", err)
	}
	afterRestart := readTestSettings(t, settingsPath)
	if _, hasModel := afterRestart["model"]; hasModel {
		t.Fatalf("dead-port target model survived restart EnsureDoagentBaseSettings: %+v", afterRestart)
	}
	if _, hasProvider := afterRestart["provider"]; hasProvider {
		t.Fatalf("dead-port providers survived restart EnsureDoagentBaseSettings: %+v", afterRestart)
	}

	// Simulate upgrade from legacy pre-vault settings.json (raw key on disk + valid delivery record):
	// EnsureDoagentBaseSettings must immediately migrate the raw key into RAM and purge it from disk.
	legacyKey := "legacy-on-disk-" + "secret-canary-4455"
	legacySettings := `{"model":"openai/legacy","provider":{"openai":{"options":{"apiKey":"` + legacyKey + `","baseURL":"https://models.example.com/v1","kind":"openai"}}}}`
	if err := agentserver.WriteFileAtomic0600(settingsPath, []byte(legacySettings)); err != nil {
		t.Fatalf("write legacy settings: %v", err)
	}
	if err := agentserver.WriteModelProviderRegistry(agentserver.ModelProviderRegistryRecord{
		Target: &agentserver.ModelProviderRecord{
			CredentialID: "cred_" + strings.Repeat("1", 24),
			GrantID:      "credgrant_" + strings.Repeat("2", 24),
			VersionID:    "credver_" + strings.Repeat("3", 24),
			Model:        "openai/legacy",
		},
	}); err != nil {
		t.Fatalf("write legacy registry: %v", err)
	}
	if err := agentserver.EnsureDoagentBaseSettings(); err != nil {
		t.Fatalf("migrate legacy settings: %v", err)
	}
	migratedBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read migrated settings: %v", err)
	}
	if strings.Contains(string(migratedBytes), legacyKey) {
		t.Fatalf("legacy raw API key was not purged from settings.json on startup migration")
	}
	if migratedStatus := agentserver.InspectDoagentModelChannels(); migratedStatus.Status != "configured" || migratedStatus.Model != "openai/legacy" {
		t.Fatalf("migrated legacy settings should remain configured via vault, got %+v", migratedStatus)
	}
}

func TestReplayableModelVaultTransportSetsNilIdempotencyKeyForPost(t *testing.T) {
	var seenHasKey bool
	var seenValues []string
	var seenMethod string
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenMethod = req.Method
		seenValues, seenHasKey = req.Header["X-Idempotency-Key"]
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	rt := &agentserver.ReplayableModelVaultTransport{Base: base}

	postReq, err := http.NewRequest(http.MethodPost, "https://models.example.com/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(postReq); err != nil {
		t.Fatal(err)
	}
	if seenMethod != http.MethodPost || !seenHasKey || seenValues != nil {
		t.Fatalf("expected nil X-Idempotency-Key map entry for POST replayability, got method=%s has=%v vals=%#v", seenMethod, seenHasKey, seenValues)
	}
	if _, mutatedOrig := postReq.Header["X-Idempotency-Key"]; mutatedOrig {
		t.Fatalf("replayable transport must not mutate caller request headers")
	}
}
