package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

type doAppConfig struct {
	client     *http.Client
	URL        string        `json:"url"`
	Connection string        `json:"connection"`
	CAFile     string        `json:"caFile"`
	CertFile   string        `json:"certFile"`
	KeyFile    string        `json:"keyFile"`
	Origins    []doAppOrigin `json:"origins"`
}

func (c doAppConfig) valid() bool {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || c.URL != "https://"+u.Host || !agentserver.SafeMachineID(c.Connection) || c.CAFile == "" || c.CertFile == "" || c.KeyFile == "" || len(c.Origins) == 0 {
		return false
	}
	used, domains := map[string]bool{}, map[string]bool{}
	targets := map[string][2]string{}
	for _, o := range c.Origins {
		if !monitorID(o.Cluster) || !monitorID(o.Instance) || !agentserver.SafeMachineID(o.OriginID) || !agentserver.SafeMachineID(o.TargetRef) || !agentserver.SafeMachineID(o.BusinessSystemRef) || used[o.OriginID] {
			return false
		}
		target := [2]string{o.Cluster, o.Instance}
		if other, ok := targets[o.TargetRef]; ok && other != target {
			return false
		}
		if o.Domain != "" && (domains[o.Domain] || strings.ToLower(o.Domain) != o.Domain || !agentserver.CatalogHost(o.Domain)) {
			return false
		}
		targets[o.TargetRef], used[o.OriginID], domains[o.Domain] = target, true, true
	}
	return true
}

type doAppSite struct {
	ActiveExpiresAt string `json:"activeExpiresAt,omitempty"`
	ActiveVersion   string `json:"activeVersion,omitempty"`
	ActiveService   string `json:"activeService,omitempty"`
	ActiveNamespace string `json:"activeNamespace,omitempty"`
	ActiveUID       string `json:"activeUID,omitempty"`
	GatewaysApplied int    `json:"gatewaysApplied,omitempty"`
	GatewaysTotal   int    `json:"gatewaysTotal,omitempty"`
	Slug            string `json:"slug"`
	Revision        int64  `json:"revision"`
	State           string `json:"state"`
}

type doAppReceipt struct {
	RolledBack bool        `json:"rolledBack,omitempty"`
	OriginID   string      `json:"originId"`
	Revision   int64       `json:"revision"`
	State      string      `json:"state"`
	Sites      []doAppSite `json:"sites"`
	UpdatedAt  time.Time   `json:"updatedAt,omitzero"`
}

type doAppRequest struct {
	ID                string    `json:"id"`
	TargetRef         string    `json:"targetRef"`
	BusinessSystemRef string    `json:"businessSystemRef"`
	Version           string    `json:"version"`
	RollbackVersion   string    `json:"rollbackVersion"`
	State             string    `json:"state"`
	OriginID          string    `json:"originId,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

func (d doAppRequest) valid(o doAppOrigin) bool {
	return d.TargetRef == o.TargetRef && d.BusinessSystemRef == o.BusinessSystemRef && agentserver.SafeMachineID(d.ID) && agentserver.SafeMachineID(d.Version) && agentserver.SafeMachineID(d.RollbackVersion) && (d.OriginID == "" || agentserver.SafeMachineID(d.OriginID)) && !d.UpdatedAt.IsZero() && slices.Contains([]string{"pending", "claimed", "delivered", "rejected"}, d.State)
}

func (c doAppConfig) newHTTPClient() (*http.Client, error) {
	roots := x509.NewCertPool()
	ca, err := os.ReadFile(c.CAFile)
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid DoApp TLS configuration")
	}
	cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, errors.New("invalid DoApp TLS configuration")
	}
	// Dedicated trust root. No HTTP proxy, pooled sessions, redirect or mutation retry.
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}}}}
	return &client, nil
}

// Pairing, operator and correlation are server-owned. Do not copy a browser's
// headers, cookies or bearer token into the private DoApp connection.
func (c doAppConfig) exchange(ctx context.Context, actor, audit string, o doAppOrigin, q doAppOperation, checked time.Time) (any, *doAppProblem) {
	method, route := http.MethodGet, "/origins/"+o.OriginID
	var body any
	switch q.Action {
	case "deliver":
		method = http.MethodPut
		type proof struct {
			CheckedAt       time.Time `json:"checkedAt"`
			ExpiresAt       time.Time `json:"expiresAt"`
			EvidenceRef     string    `json:"evidenceRef"`
			RollbackVersion string    `json:"rollbackVersion,omitempty"`
		}
		body = struct {
			Revision          int64        `json:"revision"`
			TargetRef         string       `json:"targetRef"`
			BusinessSystemRef string       `json:"businessSystemRef"`
			Source            *doAppSource `json:"source"`
			Version           string       `json:"version,omitempty"`
			RequestID         string       `json:"requestId,omitempty"`
			Verification      proof        `json:"verification"`
		}{q.Revision, o.TargetRef, o.BusinessSystemRef, q.Source, q.Version, q.RequestID, proof{checked, checked.Add(15 * time.Minute), q.EvidenceRef, q.RollbackVersion}}
	case "withdraw":
		method, route = http.MethodPost, route+"/withdraw"
		body = map[string]int64{"revision": q.Revision}
	case "status":
		route += "/status"
	case "requests":
		route = "/requests?" + url.Values{"targetRef": {o.TargetRef}, "businessSystemRef": {o.BusinessSystemRef}}.Encode()
	case "claim", "reject":
		method, route = http.MethodPost, "/requests/"+q.RequestID+"/decision"
		body = map[string]string{"action": q.Action, "targetRef": o.TargetRef, "businessSystemRef": o.BusinessSystemRef}
	default:
		return nil, doAppBadRequest
	}

	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, doAppBadRequest
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+"/integrations/doops/v1"+route, bytes.NewReader(data))
	if err != nil || !agentserver.SafeMachineID(actor) {
		return nil, doAppUnavailable
	}
	req.Header.Set("X-DoOps-Actor", actor)
	req.Header.Set("X-DoOps-Target", o.TargetRef)
	req.Header.Set("X-DoOps-System", o.BusinessSystemRef)
	req.Header.Set("X-DoOps-Connection", c.Connection)
	req.Header.Set("X-Request-ID", audit)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, doAppUnknown
	}
	defer resp.Body.Close()
	limit := int64(256 << 10)
	if q.Action == "requests" {
		// The paired Portal caps the entire registry at 4 MiB.
		limit = 4 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, doAppUnknown
	}
	if resp.StatusCode != http.StatusOK {
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &problem) != nil || problem.Error == "" {
			return nil, doAppUnknown
		}
		switch resp.StatusCode {
		case 400:
			return nil, doAppBadRequest
		case 403:
			return nil, doAppDenied
		case 404:
			if q.Action == "status" && problem.Error == "origin_not_found" {
				return doAppReceipt{OriginID: o.OriginID, State: "unregistered", Sites: []doAppSite{}}, nil
			}
			return nil, &doAppProblem{404, "doapp_not_found", "未找到指定的源站或申请"}
		case 409:
			return nil, &doAppProblem{409, "doapp_conflict", "版本、申请或交付状态冲突，请刷新后核对"}
		}
		return nil, doAppUnknown
	}
	return q.receipt(o, raw)
}

func (q doAppOperation) receipt(o doAppOrigin, raw []byte) (any, *doAppProblem) {
	switch q.Action {
	case "requests":
		var res struct {
			Requests []doAppRequest `json:"requests"`
		}
		if !agentserver.DoAppDecode(bytes.NewReader(raw), &res) || res.Requests == nil {
			return nil, doAppUnknown
		}
		for _, d := range res.Requests {
			if !d.valid(o) {
				return nil, doAppUnknown
			}
		}
		return res, nil
	case "claim", "reject":
		var d doAppRequest
		if !agentserver.DoAppDecode(bytes.NewReader(raw), &d) || !d.valid(o) || d.ID != q.RequestID || d.State != q.Action+"ed" {
			return nil, doAppUnknown
		}
		return d, nil
	}
	var res doAppReceipt
	if !agentserver.DoAppDecode(bytes.NewReader(raw), &res) || res.OriginID != o.OriginID || res.UpdatedAt.IsZero() ||
		res.Revision < 1 || res.Revision > 1<<53-1 || q.Action != "status" && res.Revision != q.Revision ||
		q.Action == "withdraw" && res.State != "withdrawn" || q.Action == "deliver" && res.State == "withdrawn" ||
		!slices.Contains([]string{"ready", "withdrawn", "expired", "published", "disabled", "verified", "pending_sync"}, res.State) {
		return nil, doAppUnknown
	}
	// Missing ownership evidence must not reopen the independent Nginx workflow.
	siteStates := []string{"published", "disabled", "verified", "pending_sync"}
	if res.Sites == nil || len(res.Sites) == 0 && slices.Contains(siteStates, res.State) {
		return nil, doAppUnknown
	}
	if res.RolledBack && (res.State != "ready" && res.State != "expired" || len(res.Sites) != 1) {
		return nil, doAppUnknown
	}
	for _, s := range res.Sites {
		if res.RolledBack && (s.State != "verified" || s.Revision >= res.Revision || s.GatewaysTotal == 0 || s.GatewaysApplied != s.GatewaysTotal) {
			return nil, doAppUnknown
		}
		if s.ActiveExpiresAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, s.ActiveExpiresAt); err != nil || !strings.HasSuffix(s.ActiveExpiresAt, "Z") || s.State != "verified" || s.ActiveVersion == "" {
				return nil, doAppUnknown
			}
		}
		if (s.ActiveVersion != "" || s.ActiveService != "" || s.ActiveNamespace != "" || s.ActiveUID != "") &&
			(!agentserver.SafeMachineID(s.ActiveVersion) || !agentserver.SafeMachineID(s.ActiveUID) ||
				!agentserver.InventoryNamespacePattern.MatchString(s.ActiveNamespace) || !agentserver.InventoryNamespacePattern.MatchString(s.ActiveService)) {
			return nil, doAppUnknown
		}
		if !agentserver.SafeMachineID(s.Slug) || !slices.Contains(siteStates, s.State) || s.Revision < 1 || s.Revision > res.Revision ||
			s.GatewaysApplied < 0 || s.GatewaysApplied > s.GatewaysTotal {
			return nil, doAppUnknown
		}
	}
	return res, nil
}
