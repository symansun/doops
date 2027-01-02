package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"strings"
	"time"
)

func proxyResourceKey(routeID, method string) string {
	if agentserver.ProxyRequestIsReadOnly(method) {
		return "query:proxy:" + routeID
	}
	return "proxy:" + routeID
}

func (h *GatewayHub) HandlePublicProxy(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		http.NotFound(w, r)
		return
	}
	if h.IsDraining() {
		w.Header().Set("Retry-After", "5")
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	host, err := agentserver.NormalizeProxyHost(r.Host)
	if err != nil {
		http.Error(w, "proxy host is invalid", http.StatusBadRequest)
		return
	}
	route, err := h.runtimeStore.ProxyRouteByHost(host)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "proxy route lookup failed", http.StatusInternalServerError)
		return
	}
	if !route.Enabled {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") ||
		strings.TrimSpace(r.Header.Get("Upgrade")) != "" {
		http.Error(w, "websocket proxy is not enabled", http.StatusUpgradeRequired)
		return
	}
	agent := h.registry.Wait(r.Context(), route.Cluster, route.Instance, h.opts.TargetReconnectGrace)
	if agent == nil {
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	opCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	resourceKey := proxyResourceKey(route.ID, r.Method)
	auditID, err := h.adminStore.StartAudit(AuditEvent{
		UserID:         "proxy",
		Username:       "proxy",
		ClientIP:       requestClientIP(r, h.opts.ConsoleForwardSecret, time.Now().UTC()),
		UserAgent:      sanitizeAuditUserAgent(r.UserAgent()),
		Cluster:        route.Cluster,
		Instance:       route.Instance,
		Action:         ActionProxy,
		CommandSummary: "proxy " + route.ID,
		StartedAt:      time.Now().UTC(),
	})
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	opID, holderID := h.client.registerActiveOperationForAgent(GatewayActiveOperation{
		AuditID:          auditID,
		Resource:         resourceKey,
		UserID:           "proxy",
		Username:         "proxy",
		Cluster:          route.Cluster,
		Instance:         route.Instance,
		Action:           ActionProxy,
		ActivityScenario: "website",
		SuppressWebhook:  true,
		CommandSummary:   "proxy " + route.ID,
		Kind:             "proxy",
	}, cancel, agent)
	defer h.client.finishActiveOperation(opID)
	if holderID != "" {
		errMsg := "target busy: active operation " + holderID
		h.client.recordProxyFinish(opID, AuditFinish{
			Status: "blocked", Error: errMsg, EndedAt: time.Now().UTC(),
		})
		h.client.finishActiveOperation(opID)
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	}
	// Proxied requests are independent upstream calls: the Gateway imposes no
	// order between them, so they take no exclusive per-route slot. They are
	// admitted as target readers, which keeps the Agent-upgrade fence intact
	// (an upgrade still waits for in-flight proxied traffic to drain).
	lease, err := agent.acquireProxyLease()
	if err != nil {
		h.client.recordProxyFinish(opID, AuditFinish{
			Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
		})
		h.client.finishActiveOperation(opID)
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	h.client.attachOperationLease(opID, lease)
	h.client.markOperationRunning(opID)
	if !agentserver.ProxyRequestIsReadOnly(r.Method) {
		if err := h.client.beginExecution(agent, opID, auditID); err != nil {
			h.client.recordProxyFinish(opID, AuditFinish{
				Status: "blocked", Error: err.Error(), EndedAt: time.Now().UTC(),
			})
			h.client.finishActiveOperation(opID)
			http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
			return
		}
	}
	response := &tunnelResponseWriter{ResponseWriter: w}
	bytesOut, relayErr := agent.relayProxyHTTPRequest(opCtx, response, r, agentserver.ProxyHTTPRequestParams{
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		Header: cloneProxyHeader(r.Header), ContentLength: r.ContentLength, Upstream: route.Upstream,
	}, h.opts.OperationTimeout)
	status, errorText := "success", ""
	if relayErr != nil {
		status, errorText = "error", relayErr.Error()
		if errors.Is(relayErr, context.Canceled) {
			status, errorText = "canceled", "operation canceled"
		}
		if errors.Is(relayErr, agentserver.ErrExecutionOutcomeUnknown) {
			status, errorText = "outcome_unknown", agentserver.ErrExecutionOutcomeUnknown.Error()
		}
	}
	h.client.recordProxyFinish(opID, AuditFinish{
		Status: status, Error: errorText, BytesIn: r.ContentLength, BytesOut: bytesOut,
		EndedAt: time.Now().UTC(),
	})
	h.client.finishActiveOperation(opID)
	if relayErr != nil {
		if !response.committed {
			http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
			return
		}
		panic(http.ErrAbortHandler)
	}
}

// A failed HTTP stream can only change its status before the final header.
type tunnelResponseWriter struct {
	http.ResponseWriter
	committed bool
}

func (w *tunnelResponseWriter) WriteHeader(status int) {
	if status >= 200 || status == http.StatusSwitchingProtocols {
		w.committed = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *tunnelResponseWriter) Write(data []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(data)
}

func (w *tunnelResponseWriter) Flush() {
	w.committed = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (a *GatewayAgent) relayProxyHTTPRequest(ctx context.Context, w http.ResponseWriter, r *http.Request, params agentserver.ProxyHTTPRequestParams, timeout time.Duration) (bytesOut int64, finalErr error) {
	id := atomicAddGatewayRequestID(&a.reqID)
	ch := a.registerPending(id, "proxy/cancel")
	defer a.unregisterPending(id)
	uncertainIfInterrupted := !agentserver.ProxyRequestIsReadOnly(params.Method)
	if err := a.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "method": "proxy/http", "id": id, "params": params}); err != nil {
		if uncertainIfInterrupted {
			return 0, fmt.Errorf("%w: proxy dispatch failed: %v", agentserver.ErrExecutionOutcomeUnknown, err)
		}
		return 0, err
	}
	bodyErrCh := make(chan error, 1)
	go func() { bodyErrCh <- a.forwardProxyRequestBody(id, r.Body) }()
	completed := false
	defer func() {
		if !completed {
			// A downstream write failure does not establish the upstream outcome.
			if err := a.waitPendingCancel(ch); err != nil && uncertainIfInterrupted {
				finalErr = err
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var wroteHeader bool
	for {
		if msg, ok, queueErr := ch.dequeue(); queueErr != nil {
			if uncertainIfInterrupted {
				return bytesOut, agentserver.ErrExecutionOutcomeUnknown
			}
			return bytesOut, queueErr
		} else if ok {
			method, _ := msg.Parsed["method"].(string)
			params, _ := msg.Parsed["params"].(map[string]interface{})
			switch method {
			case "proxy/response":
				for key, values := range agentserver.HeadersFromJSON(params["headers"]) {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.WriteHeader(intFromJSON(params["status"], http.StatusOK))
				wroteHeader = true
			case "proxy/body":
				data, err := base64.StdEncoding.DecodeString(fmt.Sprint(params["data_b64"]))
				if err != nil {
					return bytesOut, err
				}
				if !wroteHeader {
					w.WriteHeader(http.StatusOK)
					wroteHeader = true
				}
				if len(data) > 0 {
					n, err := w.Write(data)
					bytesOut += int64(n)
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
					if err != nil {
						return bytesOut, err
					}
				}
			}
			if _, ok := msg.Parsed["result"]; ok {
				completed = true
				return bytesOut, nil
			}
			if errObj, ok := msg.Parsed["error"]; ok && errObj != nil {
				completed = true
				if uncertainIfInterrupted && executionResponseUnknown(msg.Parsed) {
					return bytesOut, agentserver.ErrExecutionOutcomeUnknown
				}
				return bytesOut, fmt.Errorf("%v", errObj)
			}
			continue
		}
		select {
		case err := <-bodyErrCh:
			bodyErrCh = nil
			if err != nil {
				if uncertainIfInterrupted {
					return bytesOut, agentserver.ErrExecutionOutcomeUnknown
				}
				return bytesOut, err
			}
		case <-ctx.Done():
			if uncertainIfInterrupted {
				return bytesOut, agentserver.ErrExecutionOutcomeUnknown
			}
			return bytesOut, ctx.Err()
		case <-a.closed:
			if uncertainIfInterrupted {
				return bytesOut, agentserver.ErrExecutionOutcomeUnknown
			}
			return bytesOut, errGatewayAgentDisconnected
		case <-ch.notify:
		case <-timer.C:
			if uncertainIfInterrupted {
				return bytesOut, agentserver.ErrExecutionOutcomeUnknown
			}
			return bytesOut, fmt.Errorf("proxy operation timed out")
		}
	}
}

func (a *GatewayAgent) forwardProxyRequestBody(id int64, body io.ReadCloser) error {
	defer body.Close()
	buf := make([]byte, agentserver.ProxyTunnelChunkBytes)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if writeErr := a.writeJSON(map[string]interface{}{
				"jsonrpc": "2.0", "method": "proxy/body",
				"params": map[string]interface{}{"id": id, "data_b64": base64.StdEncoding.EncodeToString(buf[:n])},
			}); writeErr != nil {
				return writeErr
			}
		}
		if err == io.EOF {
			return a.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "method": "proxy/body", "params": map[string]interface{}{"id": id, "eof": true}})
		}
		if err != nil {
			return err
		}
	}
}

func cloneProxyHeader(in http.Header) map[string][]string {
	out := make(map[string][]string, len(in))
	for key, values := range in {
		switch {
		case strings.EqualFold(key, "Authorization"),
			strings.EqualFold(key, "Connection"),
			strings.EqualFold(key, "Keep-Alive"),
			strings.EqualFold(key, "Proxy-Authenticate"),
			strings.EqualFold(key, "Proxy-Authorization"),
			strings.EqualFold(key, "TE"),
			strings.EqualFold(key, "Trailer"),
			strings.EqualFold(key, "Transfer-Encoding"),
			strings.EqualFold(key, "Upgrade"),
			strings.EqualFold(key, "Host"),
			strings.EqualFold(key, "Forwarded"),
			strings.EqualFold(key, "X-Forwarded-Host"):
			continue
		}
		out[key] = append([]string(nil), values...)
	}
	return out
}
