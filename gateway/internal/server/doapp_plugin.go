package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/netip"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DoApp is an optional connector on doops.website. The browser selects a
// pre-paired origin, never a destination, tenant, tunnel or service identity.
type doAppPlugin struct {
	hub       *GatewayHub
	config    doAppConfig
	enabled   bool
	configErr error
}

func newDoAppPlugin(h *GatewayHub) doAppPlugin {
	cfg, enabled, err := loadDoAppConfig()
	return doAppPlugin{hub: h, config: cfg, enabled: enabled, configErr: err}
}

type doAppOrigin struct {
	Cluster           string `json:"cluster"`
	Instance          string `json:"instance"`
	TargetRef         string `json:"targetRef"`
	BusinessSystemRef string `json:"businessSystemRef"`
	OriginID          string `json:"originId"`
	Domain            string `json:"domain"`
}

type doAppSource struct {
	Type       string `json:"type"`
	Namespace  string `json:"namespace,omitempty"`
	Service    string `json:"service,omitempty"`
	UID        string `json:"uid,omitempty"`
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port"`
	Scheme     string `json:"scheme"`
	HostHeader string `json:"hostHeader,omitempty"`
	EntryPath  string `json:"entryPath,omitempty"`
}

type doAppOperation struct {
	Cluster         string       `json:"cluster"`
	Instance        string       `json:"instance"`
	OriginID        string       `json:"originId"`
	Action          string       `json:"action"`
	Reviewed        bool         `json:"reviewed"`
	Revision        int64        `json:"revision"`
	Source          *doAppSource `json:"source"`
	EvidenceRef     string       `json:"evidenceRef"`
	Version         string       `json:"version"`
	RollbackVersion string       `json:"rollbackVersion"`
	RequestID       string       `json:"requestId"`
}

var doAppEntry = regexp.MustCompile(`^/[a-zA-Z0-9_./~-]{0,511}$`)

func doAppHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsPrivate() && !ip.Is4In6() && ip.Zone() == ""
	}
	return agentserver.CatalogHost(host) && agentserver.InventoryMetadata(host) && host == strings.ToLower(host) &&
		host != "localhost" && host != "localhost.localdomain" && !strings.HasSuffix(host, ".localhost")
}

func (s doAppSource) valid() bool {
	if (s.Scheme != "https" && s.Scheme != "http") || s.Port < 1 || s.Port > 65535 {
		return false
	}
	switch s.Type {
	case "kubernetes":
		return agentserver.InventoryNamespacePattern.MatchString(s.Namespace) && agentserver.InventoryNamespacePattern.MatchString(s.Service) && agentserver.SafeMachineID(s.UID) && s.Host == "" && s.HostHeader == "" && s.EntryPath == ""
	case "host", "static":
		if s.Namespace != "" || s.Service != "" || s.UID != "" {
			return false
		}
		if !doAppHost(s.Host) || s.HostHeader != "" && !doAppHost(s.HostHeader) {
			return false
		}
		return s.EntryPath == "" || agentserver.InventoryMetadata(s.EntryPath) && doAppEntry.MatchString(s.EntryPath) && (path.Clean(s.EntryPath) == s.EntryPath || path.Clean(s.EntryPath)+"/" == s.EntryPath) && !strings.HasPrefix(s.EntryPath, "//")
	}
	return false
}

func (q doAppOperation) valid() bool {
	if !agentserver.SafeMachineID(q.OriginID) || q.Revision > 1<<53-1 {
		return false
	}
	if q.Action == "deliver" {
		return q.Reviewed && q.Source != nil && q.Source.valid() && q.Revision > 0 && q.EvidenceRef != "" &&
			(q.Source.Type != "static" || q.Version != "" && q.RollbackVersion != "") &&
			(q.Version == "" || agentserver.SafeMachineID(q.Version)) && (q.RollbackVersion == "" || agentserver.SafeMachineID(q.RollbackVersion)) &&
			(q.RequestID == "" || agentserver.SafeMachineID(q.RequestID) && q.Version != "" && q.RollbackVersion != "")
	}
	if q.Reviewed || q.Source != nil || q.EvidenceRef != "" || q.Version != "" || q.RollbackVersion != "" {
		return false
	}
	switch q.Action {
	case "withdraw":
		return q.Revision > 0 && q.RequestID == ""
	case "status", "requests":
		return q.Revision == 0 && q.RequestID == ""
	case "claim", "reject":
		return q.Revision == 0 && agentserver.SafeMachineID(q.RequestID)
	}
	return false
}

type doAppProblem struct {
	status  int
	code    string
	message string
}

var (
	doAppUnavailable = &doAppProblem{503, "doapp_unavailable", "DoApp 对接配置或依赖不可用，请检查配对与目标台账"}
	doAppDenied      = &doAppProblem{403, "doapp_forbidden", "无权使用该目标或业务系统未配对"}
	doAppBadRequest  = &doAppProblem{400, "doapp_invalid_request", "请核对操作、源站、版本与申请编号"}
	doAppAuditError  = &doAppProblem{503, "doapp_audit_unavailable", "审计不可用，请先核对 DoApp 回执，勿重复操作"}
	doAppUnknown     = &doAppProblem{502, "doapp_outcome_unknown", "未取得可信回执，结果待核实，请先刷新状态或申请列表"}
)

func (p *doAppProblem) write(w http.ResponseWriter) {
	writePluginHTTPError(w, p.status, p.code, p.message, nil)
}

func (p doAppPlugin) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := p.hub.authenticateUser(r)
	if err != nil {
		p.hub.writeUserAuthError(w, r, err)
		return
	}
	var op doAppOperation
	switch r.Method {
	case http.MethodGet:
		op.Cluster, op.Instance = r.URL.Query().Get("cluster"), r.URL.Query().Get("instance")
	case http.MethodPost:
		if !agentserver.DoAppDecode(http.MaxBytesReader(w, r.Body, 8192), &op) || !op.valid() {
			doAppBadRequest.write(w)
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		writePluginHTTPError(w, 405, "method_not_allowed", "仅支持 GET 和 POST", nil)
		return
	}
	if !monitorID(op.Cluster) || !monitorID(op.Instance) {
		doAppBadRequest.write(w)
		return
	}
	h := p.hub
	if h.targetStore == nil || h.adminStore == nil {
		doAppUnavailable.write(w)
		return
	}
	if !h.targetStore.UserCanUseTarget(auth.UserID, op.Cluster, op.Instance) {
		doAppDenied.write(w)
		return
	}
	if p.configErr != nil {
		doAppUnavailable.write(w)
		return
	}
	type option struct {
		doAppOrigin
		Name string `json:"name"`
	}
	options := []option{}
	if p.enabled {
		store := resolveBusinessInventoryStore(h)
		if store == nil {
			doAppUnavailable.write(w)
			return
		}
		systems, err := store.ListBusinessInventory(r.Context(), auth)
		if err != nil {
			doAppUnavailable.write(w)
			return
		}
		for _, o := range p.config.Origins {
			if o.Cluster != op.Cluster || o.Instance != op.Instance {
				continue
			}
			for _, sys := range systems {
				if o.matches(sys, op.Source) {
					options = append(options, option{o, sys.Name})
					break
				}
			}
		}
	}
	if r.Method == http.MethodGet {
		agentserver.WriteJSONHTTP(w, map[string]any{"enabled": p.enabled, "origins": options})
		return
	}
	for _, opt := range options {
		if opt.OriginID == op.OriginID {
			result, problem := p.execute(r.Context(), auth, opt.doAppOrigin, op)
			if problem != nil {
				problem.write(w)
				return
			}
			agentserver.WriteJSONHTTP(w, result)
			return
		}
	}
	doAppDenied.write(w)
}

func loadDoAppConfig() (doAppConfig, bool, error) {
	var cfg doAppConfig
	file := os.Getenv("DOOPS_DOAPP_CONFIG")
	if file == "" {
		return cfg, false, nil
	}
	f, err := os.Open(file)
	if err != nil {
		return cfg, false, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() > 1<<20 || !agentserver.DoAppDecode(f, &cfg) || !cfg.valid() {
		return cfg, false, errors.New("invalid DoApp configuration")
	}
	cfg.client, err = cfg.newHTTPClient()
	return cfg, true, err
}

func (o doAppOrigin) matches(sys inventoryBusinessSystem, src *doAppSource) bool {
	if !sys.Active || sys.AssetID != o.BusinessSystemRef {
		return false
	}
	website := false
	for _, site := range sys.Websites {
		if site.Cluster == o.Cluster && site.Instance == o.Instance && (o.Domain == "" || site.Domain == o.Domain) {
			website = true
			break
		}
	}
	if o.Domain != "" && !website {
		return false
	}
	k8s := src != nil && src.Type == "kubernetes"
	for _, d := range sys.Deployments {
		if d.Cluster == o.Cluster && d.Instance == o.Instance && d.VerifiedAt != "" && (!k8s || d.Namespace == src.Namespace) {
			return true
		}
	}
	return !k8s && website
}

// An operator attests to the selected origin and release. A successful audit
// event proves actor, target and time only; it is not a site health receipt.
func (p doAppPlugin) evidence(auth TokenAuth, op doAppOperation) (time.Time, *doAppProblem) {
	invalid := &doAppProblem{409, "doapp_evidence_required", "请提供本人在该目标最近 15 分钟内成功的执行审计编号"}
	id, err := strconv.ParseInt(op.EvidenceRef, 10, 63)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != op.EvidenceRef {
		return time.Time{}, invalid
	}
	rows, err := p.hub.adminStore.ListAuditFiltered(AuditFilter{UserID: auth.UserID, Cluster: op.Cluster, Instance: op.Instance, Action: ActionExec, Status: "success", BeforeID: id + 1, Limit: 1})
	if err != nil {
		return time.Time{}, doAppAuditError
	}
	if len(rows) != 1 || rows[0].ID != id || rows[0].Error != "" || !op.matchesBlueGreenAudit(rows[0]) {
		return time.Time{}, invalid
	}
	checked := rows[0].EndedAt.UTC()
	if age := time.Since(checked); age < 0 || age >= 15*time.Minute {
		return time.Time{}, invalid
	}
	return checked, nil
}

func (p doAppPlugin) execute(ctx context.Context, auth TokenAuth, o doAppOrigin, op doAppOperation) (any, *doAppProblem) {
	store := p.hub.adminStore
	summary := fmt.Sprintf("doapp %s origin=%s revision=%d request=%s", op.Action, o.OriginID, op.Revision, op.RequestID)
	audit, err := store.StartAudit(AuditEvent{Action: GatewayAction("doapp:" + op.Action), Cluster: o.Cluster, Instance: o.Instance, CommandSummary: summary}.withAuth(auth))
	if err != nil || audit <= 0 {
		return nil, doAppAuditError
	}
	var checked time.Time
	var issue *doAppProblem
	var result any
	if op.Action == "deliver" {
		checked, issue = p.evidence(auth, op)
		if issue == nil {
			summary += " reviewed=true evidence=" + op.EvidenceRef
		}
	}
	if issue == nil {
		result, issue = p.config.exchange(ctx, auth.UserID, strconv.FormatInt(audit, 10), o, op, checked)
	}
	finish := AuditFinish{Status: "success", CommandSummary: summary}
	if issue != nil {
		finish.Status = "error"
		finish.Error = issue.code
	}
	if err := store.FinishAudit(audit, finish); err != nil {
		return nil, doAppAuditError
	}
	return result, issue
}
