package agentserver

import (
	"context"
	"encoding/base64"
	"fmt"
	"github.com/user/doops/protocol/api"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
)

const ProxyTunnelChunkBytes = 256 << 10

type ProxyHTTPRequestParams struct {
	Method        string              `json:"method"`
	Path          string              `json:"path"`
	RawQuery      string              `json:"raw_query"`
	Header        map[string][]string `json:"header,omitempty"`
	ContentLength int64               `json:"content_length"`
	Upstream      string              `json:"upstream"`
}

func ProxyRequestIsReadOnly(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func proxyUpstreamURL(raw, requestPath, rawQuery string) (*url.URL, error) {
	base, err := normalizeProxyUpstream(raw)
	if err != nil {
		return nil, err
	}
	parsed, _ := url.Parse(base)
	if requestPath == "" {
		requestPath = "/"
	}
	if !strings.HasPrefix(requestPath, "/") {
		return nil, fmt.Errorf("proxy path must start with /")
	}
	parsed.Path = path.Join(parsed.Path, requestPath)
	if strings.HasSuffix(requestPath, "/") {
		parsed.Path += "/"
	}
	parsed.RawQuery = rawQuery
	return parsed, nil
}

type wsProxyResponseWriter struct {
	id        interface{}
	writeJSON func(interface{})
	header    http.Header
	wrote     bool
	mu        sync.Mutex
}

func (w *wsProxyResponseWriter) Header() http.Header { return w.header }

func (w *wsProxyResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote {
		return
	}
	w.wrote = true
	w.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": w.id, "method": "proxy/response",
		"params": map[string]interface{}{"status": status, "headers": map[string][]string(w.header.Clone())}})
}

func (w *wsProxyResponseWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := len(data)
	if !w.wrote {
		w.wrote = true
		w.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": w.id, "method": "proxy/response",
			"params": map[string]interface{}{"status": http.StatusOK, "headers": map[string][]string(w.header.Clone())}})
	}
	for len(data) > 0 {
		n := len(data)
		if n > ProxyTunnelChunkBytes {
			n = ProxyTunnelChunkBytes
		}
		w.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": w.id, "method": "proxy/body",
			"params": map[string]interface{}{"data_b64": base64.StdEncoding.EncodeToString(data[:n])}})
		data = data[n:]
	}
	return written, nil
}

func (w *wsProxyResponseWriter) Flush() {}

func (gw *Gateway) handleHTTPProxyOverWS(ctx context.Context, reqID interface{}, params ProxyHTTPRequestParams, body io.Reader, writeJSON func(interface{})) {
	target, err := proxyUpstreamURL(params.Upstream, params.Path, params.RawQuery)
	if err != nil {
		writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: reqID, Error: &api.RPCError{Code: -32602, Message: err.Error()}})
		return
	}
	if !gw.proxyHostAllowed(target.Hostname()) {
		writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: reqID, Error: &api.RPCError{Code: -32003, Message: "proxy upstream host is not allowlisted"}})
		return
	}
	req, err := http.NewRequestWithContext(ctx, params.Method, target.String(), io.NopCloser(body))
	if err != nil {
		writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: reqID, Error: &api.RPCError{Code: -32602, Message: err.Error()}})
		return
	}
	req.Header = HeadersFromJSON(params.Header)
	req.Header.Del("Authorization")
	req.Host = target.Host
	req.Header.Set("X-Forwarded-Host", target.Host)
	req.ContentLength = params.ContentLength
	writeUpstreamError := func(err error) {
		// A transport failure after Do cannot prove the upstream mutation stopped.
		if !ProxyRequestIsReadOnly(params.Method) {
			err = fmt.Errorf("%w: %v", ErrExecutionOutcomeUnknown, err)
		}
		writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: reqID, Error: &api.RPCError{Code: -32004, Message: err.Error()}})
	}
	response, err := (&http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}).Do(req)
	if err != nil {
		writeUpstreamError(err)
		return
	}
	defer response.Body.Close()
	rw := &wsProxyResponseWriter{id: reqID, writeJSON: writeJSON, header: response.Header.Clone()}
	rw.WriteHeader(response.StatusCode)
	buf := make([]byte, ProxyTunnelChunkBytes)
	if _, err := io.CopyBuffer(rw, response.Body, buf); err != nil {
		writeUpstreamError(err)
		return
	}
	writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": reqID, "result": map[string]interface{}{"ok": true}})
}
