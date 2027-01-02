package agentserver

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	modelVaultProxyPathPrefix = "/_doops_model_vault/s/"
	ModelVaultTokenPrefix     = "dvp_"
)

type modelVaultSlot struct {
	slotID          string
	upstreamBaseURL string
	upstreamURL     *url.URL
	realAPIKey      string
	proxyToken      string
	providerKind    string
}

type ModelVaultSlotSpec struct {
	SlotID          string
	UpstreamBaseURL string
	RealAPIKey      string
	ProviderKind    string
}

type modelVaultRegistration struct {
	ProxyBaseURL string
	ProxyToken   string
}

// modelVaultProxy keeps real LLM provider API keys exclusively inside the
// doops-agent process memory. doagent's /root/.agent/settings.json receives
// only an ephemeral loopback URL (http://127.0.0.1:<port>/_doops_model_vault/s/<slot>)
// and a per-slot opaque proxy token (dvp_<32-hex>). When doagent calls a model,
// the loopback proxy authenticates the opaque token in constant time, injects
// the real upstream API key in RAM, and streams the request to the real HTTPS
// provider without ever writing real API keys to disk.
type modelVaultProxy struct {
	Mu        sync.RWMutex `json:"-" yaml:"-"`
	listener  net.Listener
	Srv       *http.Server `json:"-" yaml:"-"`
	baseAddr  string
	slots     map[string]modelVaultSlot
	Transport http.RoundTripper `json:"-" yaml:"-"`
}

var DefaultModelVaultProxy = NewModelVaultProxy()

func NewModelVaultProxy() *modelVaultProxy {
	return &modelVaultProxy{
		slots: make(map[string]modelVaultSlot),
	}
}

// replayableModelVaultTransport marks outbound POSTs with a zero-value
// `X-Idempotency-Key` map entry (checked internally by Go's net/http without
// transmitting the header on the wire) so stale NAT/upstream-closed keepalive
// pooled connections retry transparently on a fresh socket instead of returning
// spurious 502s mid-investigation.
type ReplayableModelVaultTransport struct {
	Base http.RoundTripper `json:"-" yaml:"-"`
}

func (r *ReplayableModelVaultTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.Method == http.MethodPost {
		if _, exists := req.Header["X-Idempotency-Key"]; !exists {
			clone := req.Clone(req.Context())
			if clone.Header == nil {
				clone.Header = make(http.Header)
			}
			clone.Header["X-Idempotency-Key"] = nil
			req = clone
		}
	}
	return r.Base.RoundTrip(req)
}

func defaultModelVaultTransport() http.RoundTripper {
	base := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// Reasoning / streaming LLM endpoints can legitimately pause before
		// sending the first response header; let the caller context govern it.
		ResponseHeaderTimeout: 0,
		HTTP2: &http.HTTP2Config{
			PingTimeout: 15 * time.Second,
		},
	}
	return &ReplayableModelVaultTransport{Base: base}
}

func (p *modelVaultProxy) ensureStartedLocked() error {
	if p.listener != nil && p.baseAddr != "" {
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen model vault loopback proxy: %w", err)
	}
	if p.Transport == nil {
		p.Transport = defaultModelVaultTransport()
	}
	p.listener = ln
	p.baseAddr = "http://" + ln.Addr().String()
	p.Srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func(srv *http.Server, l net.Listener) {
		_ = srv.Serve(l)
	}(p.Srv, ln)
	return nil
}

func generateModelVaultToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return ModelVaultTokenPrefix + hex.EncodeToString(raw[:]), nil
}

func defaultUpstreamBaseURL(providerID, kind string) string {
	candidates := []string{
		strings.ToLower(strings.TrimSpace(kind)),
		strings.ToLower(stripPersonalProviderPrefix(providerID)),
	}
	for _, key := range candidates {
		switch key {
		case "openai":
			return "https://api.openai.com/v1"
		case "anthropic":
			return "https://api.anthropic.com"
		case "google", "gemini", "google-generative-ai":
			return "https://generativelanguage.googleapis.com"
		case "deepseek":
			return "https://api.deepseek.com/v1"
		case "openrouter":
			return "https://openrouter.ai/api/v1"
		case "groq":
			return "https://api.groq.com/openai/v1"
		case "xai":
			return "https://api.x.ai/v1"
		case "mistral":
			return "https://api.mistral.ai/v1"
		case "together", "togetherai":
			return "https://api.together.xyz/v1"
		case "fireworks", "fireworks-ai":
			return "https://api.fireworks.ai/inference/v1"
		case "moonshot", "kimi":
			return "https://api.moonshot.cn/v1"
		case "zhipu", "glm":
			return "https://open.bigmodel.cn/api/paas/v4"
		case "dashscope", "qwen", "bailian":
			return "https://dashscope.aliyuncs.com/compatible-mode/v1"
		case "minimax":
			return "https://api.minimax.chat/v1"
		case "ark", "volcengine", "doubao":
			return "https://ark.cn-beijing.volces.com/api/v3"
		case "siliconflow":
			return "https://api.siliconflow.cn/v1"
		}
	}
	return ""
}

func parseModelVaultUpstreamURL(slotID, rawBaseURL, kind string) (string, *url.URL, error) {
	base := strings.TrimSpace(rawBaseURL)
	if base == "" {
		base = defaultUpstreamBaseURL(slotID, kind)
	}
	if base == "" {
		return "", nil, errors.New("model_provider_base_url_required")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" {
		return "", nil, ErrCredentialPayloadInvalid
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "https" && scheme != "http" {
		return "", nil, ErrCredentialPayloadInvalid
	}
	return strings.TrimRight(base, "/"), parsed, nil
}

func (p *modelVaultProxy) buildSlot(spec ModelVaultSlotSpec) (modelVaultSlot, error) {
	slotID := strings.TrimSpace(spec.SlotID)
	realKey := strings.TrimSpace(spec.RealAPIKey)
	if slotID == "" || strings.Contains(slotID, "/") || realKey == "" {
		return modelVaultSlot{}, ErrCredentialPayloadInvalid
	}
	normalizedBase, parsed, err := parseModelVaultUpstreamURL(slotID, spec.UpstreamBaseURL, spec.ProviderKind)
	if err != nil {
		return modelVaultSlot{}, err
	}
	token, err := generateModelVaultToken()
	if err != nil {
		return modelVaultSlot{}, fmt.Errorf("generate model vault token: %w", err)
	}
	return modelVaultSlot{
		slotID:          slotID,
		upstreamBaseURL: normalizedBase,
		upstreamURL:     parsed,
		realAPIKey:      realKey,
		proxyToken:      token,
		providerKind:    strings.ToLower(strings.TrimSpace(spec.ProviderKind)),
	}, nil
}

func (p *modelVaultProxy) RegisterSlot(spec ModelVaultSlotSpec) (modelVaultRegistration, error) {
	slot, err := p.buildSlot(spec)
	if err != nil {
		return modelVaultRegistration{}, err
	}
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if err := p.ensureStartedLocked(); err != nil {
		return modelVaultRegistration{}, err
	}
	p.slots[slot.slotID] = slot
	return modelVaultRegistration{
		ProxyBaseURL: p.baseAddr + modelVaultProxyPathPrefix + url.PathEscape(slot.slotID),
		ProxyToken:   slot.proxyToken,
	}, nil
}

// snapshotSlots returns a shallow copy of current slots so callers can roll
// back in-memory vault state if a subsequent settings.json write fails.
func (p *modelVaultProxy) snapshotSlots() map[string]modelVaultSlot {
	p.Mu.RLock()
	defer p.Mu.RUnlock()
	cp := make(map[string]modelVaultSlot, len(p.slots))
	for k, v := range p.slots {
		cp[k] = v
	}
	return cp
}

func (p *modelVaultProxy) restoreSlots(snapshot map[string]modelVaultSlot) {
	p.Mu.Lock()
	p.slots = make(map[string]modelVaultSlot, len(snapshot))
	for k, v := range snapshot {
		p.slots[k] = v
	}
	p.Mu.Unlock()
}

// replaceGroup validates and atomically replaces either the non-personal target
// slots (prefix == "") or one personal user's u_<hash>_* slots (prefix != "").
func (p *modelVaultProxy) replaceGroup(prefix string, specs []ModelVaultSlotSpec) (map[string]modelVaultRegistration, error) {
	built := make([]modelVaultSlot, 0, len(specs))
	for _, spec := range specs {
		slot, err := p.buildSlot(spec)
		if err != nil {
			return nil, err
		}
		built = append(built, slot)
	}
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if err := p.ensureStartedLocked(); err != nil {
		return nil, err
	}
	for k := range p.slots {
		if prefix == "" {
			if !isPersonalModelProviderKey(k) {
				delete(p.slots, k)
			}
		} else if strings.HasPrefix(k, prefix) {
			delete(p.slots, k)
		}
	}
	regs := make(map[string]modelVaultRegistration, len(built))
	for _, slot := range built {
		p.slots[slot.slotID] = slot
		regs[slot.slotID] = modelVaultRegistration{
			ProxyBaseURL: p.baseAddr + modelVaultProxyPathPrefix + url.PathEscape(slot.slotID),
			ProxyToken:   slot.proxyToken,
		}
	}
	return regs, nil
}

func (p *modelVaultProxy) removeNonPersonal() {
	p.Mu.Lock()
	for k := range p.slots {
		if !isPersonalModelProviderKey(k) {
			delete(p.slots, k)
		}
	}
	p.Mu.Unlock()
}

func (p *modelVaultProxy) RemoveByPrefix(prefix string) {
	if strings.TrimSpace(prefix) == "" {
		return
	}
	p.Mu.Lock()
	for k := range p.slots {
		if strings.HasPrefix(k, prefix) {
			delete(p.slots, k)
		}
	}
	p.Mu.Unlock()
}

func (p *modelVaultProxy) ClearAll() {
	p.Mu.Lock()
	clear(p.slots)
	p.Mu.Unlock()
}

func (p *modelVaultProxy) activeSecrets() []string {
	p.Mu.RLock()
	defer p.Mu.RUnlock()
	if len(p.slots) == 0 {
		return nil
	}
	out := make([]string, 0, len(p.slots)*2)
	for _, slot := range p.slots {
		if slot.realAPIKey != "" {
			out = append(out, slot.realAPIKey)
		}
		if slot.proxyToken != "" {
			out = append(out, slot.proxyToken)
		}
	}
	return out
}

func IsModelVaultProxyURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return false
	}
	return strings.HasPrefix(u.Path, modelVaultProxyPathPrefix)
}

func extractModelVaultSlotFromURL(rawURL string) (string, bool) {
	if !IsModelVaultProxyURL(rawURL) {
		return "", false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false
	}
	rest := strings.TrimPrefix(u.Path, modelVaultProxyPathPrefix)
	rest = strings.Trim(rest, "/")
	if rest == "" || strings.Contains(rest, "/") {
		return "", false
	}
	decoded, err := url.PathUnescape(rest)
	if err != nil || strings.TrimSpace(decoded) == "" {
		return "", false
	}
	return decoded, true
}

func (p *modelVaultProxy) isLiveProxyEntry(slotID, rawBaseURL, proxyToken string) bool {
	p.Mu.RLock()
	defer p.Mu.RUnlock()
	if p.baseAddr == "" {
		return false
	}
	slot, ok := p.slots[slotID]
	if !ok {
		return false
	}
	wantBase := p.baseAddr + modelVaultProxyPathPrefix + url.PathEscape(slotID)
	if strings.TrimRight(strings.TrimSpace(rawBaseURL), "/") != wantBase {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(proxyToken)), []byte(slot.proxyToken)) == 1
}

func (p *modelVaultProxy) upstreamBaseURLForProxy(rawBaseURL string) (string, bool) {
	slotID, ok := extractModelVaultSlotFromURL(rawBaseURL)
	if !ok {
		return "", false
	}
	p.Mu.RLock()
	defer p.Mu.RUnlock()
	if p.baseAddr == "" {
		return "", false
	}
	slot, exists := p.slots[slotID]
	if !exists {
		return "", false
	}
	wantBase := p.baseAddr + modelVaultProxyPathPrefix + url.PathEscape(slotID)
	if strings.TrimRight(strings.TrimSpace(rawBaseURL), "/") != wantBase {
		return "", false
	}
	return slot.upstreamBaseURL, true
}

func (p *modelVaultProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, modelVaultProxyPathPrefix) {
		writeModelVaultError(w, http.StatusNotFound, "not_found", "unknown model vault route")
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, modelVaultProxyPathPrefix)
	rawSlot, restPath, hasSlash := strings.Cut(trimmed, "/")
	slotID, err := url.PathUnescape(rawSlot)
	if err != nil || strings.TrimSpace(slotID) == "" {
		writeModelVaultError(w, http.StatusNotFound, "not_found", "invalid model vault slot")
		return
	}

	p.Mu.RLock()
	slot, ok := p.slots[slotID]
	transport := p.Transport
	p.Mu.RUnlock()
	if !ok {
		writeModelVaultError(w, http.StatusNotFound, "not_found", "model vault slot is not active")
		return
	}

	outHeader := r.Header.Clone()
	outQuery := r.URL.Query()
	authenticated := authenticateAndSwapModelVaultCreds(outHeader, outQuery, slot.proxyToken, slot.realAPIKey)
	if !authenticated {
		writeModelVaultError(w, http.StatusUnauthorized, "authentication_error", "invalid model vault proxy credentials")
		return
	}

	suffix := ""
	if hasSlash {
		suffix = "/" + restPath
	}
	targetPath := strings.TrimRight(slot.upstreamURL.Path, "/") + suffix
	if targetPath == "" {
		targetPath = "/"
	}
	encodedQuery := outQuery.Encode()

	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Director: func(req *http.Request) {
			req.URL.Scheme = slot.upstreamURL.Scheme
			req.URL.Host = slot.upstreamURL.Host
			req.URL.Path = targetPath
			req.URL.RawPath = ""
			req.URL.RawQuery = encodedQuery
			req.Host = slot.upstreamURL.Host
			req.Header = outHeader
			// Remove hop-by-hop / loopback forwarding headers so upstream sees clean requests.
			req.Header.Del("X-Forwarded-For")
			req.Header.Del("X-Forwarded-Host")
			req.Header.Del("X-Forwarded-Proto")
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, proxyErr error) {
			msg := "upstream model request failed"
			if proxyErr != nil {
				msg = RedactSecretText(proxyErr.Error())
			}
			writeModelVaultError(rw, http.StatusBadGateway, "upstream_error", msg)
		},
	}
	proxy.ServeHTTP(w, r)
}

func authenticateAndSwapModelVaultCreds(headers http.Header, query url.Values, expectedToken, realAPIKey string) bool {
	matched := false
	tokenEqual := func(got string) bool {
		got = strings.TrimSpace(got)
		if len(got) != len(expectedToken) {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1
	}

	if auth := headers.Get("Authorization"); auth != "" {
		trimmed := strings.TrimSpace(auth)
		if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "Bearer ") {
			if tokenEqual(trimmed[7:]) {
				headers.Set("Authorization", "Bearer "+realAPIKey)
				matched = true
			}
		} else if tokenEqual(trimmed) {
			headers.Set("Authorization", realAPIKey)
			matched = true
		}
	}

	for _, hdr := range []string{"X-Api-Key", "Api-Key", "X-Goog-Api-Key"} {
		if val := headers.Get(hdr); val != "" && tokenEqual(val) {
			headers.Set(hdr, realAPIKey)
			matched = true
		}
	}

	if qKey := query.Get("key"); qKey != "" && tokenEqual(qKey) {
		query.Set("key", realAPIKey)
		matched = true
	}

	return matched
}

func writeModelVaultError(w http.ResponseWriter, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"type":    errType,
			"message": message,
		},
	})
}

func extractProviderSlotSpec(slotID string, raw any) (ModelVaultSlotSpec, map[string]any, error) {
	var obj map[string]any
	switch typed := raw.(type) {
	case json.RawMessage:
		if err := json.Unmarshal(typed, &obj); err != nil {
			return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
		}
	case map[string]any:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
		}
		defer clear(encoded)
		if err := json.Unmarshal(encoded, &obj); err != nil {
			return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
		}
	default:
		encoded, err := json.Marshal(raw)
		if err != nil {
			return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
		}
		defer clear(encoded)
		if err := json.Unmarshal(encoded, &obj); err != nil {
			return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
		}
	}
	opts, _ := obj["options"].(map[string]any)
	if opts == nil {
		return ModelVaultSlotSpec{}, nil, ErrCredentialPayloadInvalid
	}
	apiKey, _ := opts["apiKey"].(string)
	if strings.TrimSpace(apiKey) == "" {
		apiKey, _ = opts["api_key"].(string)
	}
	baseURL, _ := opts["baseURL"].(string)
	kind, _ := opts["kind"].(string)
	return ModelVaultSlotSpec{
		SlotID:          slotID,
		UpstreamBaseURL: strings.TrimSpace(baseURL),
		RealAPIKey:      strings.TrimSpace(apiKey),
		ProviderKind:    strings.TrimSpace(kind),
	}, obj, nil
}

func applyModelVaultRegistrationToProvider(obj map[string]any, reg modelVaultRegistration) map[string]any {
	opts, _ := obj["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	delete(opts, "api_key")
	opts["apiKey"] = reg.ProxyToken
	opts["baseURL"] = reg.ProxyBaseURL
	obj["options"] = opts
	return obj
}
