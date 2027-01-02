package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	k8sRBACManagedByLabel = "doops-rbac-governance"
	k8sRBACJSONStartMark  = "__DOOPS_K8S_RBAC_JSON_START__"
	k8sRBACJSONEndMark    = "__DOOPS_K8S_RBAC_JSON_END__"
	k8sRBACNodeStatsRole  = "doops-agent-node-stats-readonly"
	k8sRBACExecTimeout    = 35 * time.Second
	k8sRBACProbeTimeout   = 50 * time.Second
)

var k8sRBACDefaultBusyBackoffs = []time.Duration{
	800 * time.Millisecond,
	1500 * time.Millisecond,
	2500 * time.Millisecond,
	3500 * time.Millisecond,
}

var (
	k8sRBACDNSLabelRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	k8sRBACObjNameRe  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.:]{0,251}[a-z0-9])?$`)
)

type k8sRBACResourceGroup struct {
	ID          string
	Label       string
	Description string
	ReadRules   []k8sRBACPolicyRule
	WriteRules  []k8sRBACPolicyRule
}

type k8sRBACPolicyRule struct {
	APIGroups []string `json:"api_groups"`
	Resources []string `json:"resources"`
	Verbs     []string `json:"verbs"`
}

var k8sRBACResourceGroups = []k8sRBACResourceGroup{
	{
		ID:          "workloads",
		Label:       "工作负载",
		Description: "Deployment / StatefulSet / DaemonSet / ReplicaSet 与扩缩容",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets", "daemonsets", "replicasets"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets", "daemonsets", "replicasets", "deployments/scale", "statefulsets/scale"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
	{
		ID:          "pods_logs",
		Label:       "Pod 与日志",
		Description: "Pod 状态、容器日志与命名空间事件",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods", "pods/log", "pods/status", "events"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods", "pods/status"}, Verbs: []string{"get", "list", "watch", "delete"}},
			{APIGroups: []string{""}, Resources: []string{"pods/log", "events"}, Verbs: []string{"get", "list", "watch"}},
		},
	},
	{
		ID:          "pod_exec",
		Label:       "容器终端 (Exec)",
		Description: "进入容器执行命令或端口转发（高敏）",
		ReadRules:   nil,
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"pods/exec", "pods/attach", "pods/portforward"}, Verbs: []string{"create", "get"}},
		},
	},
	{
		ID:          "network",
		Label:       "服务与路由",
		Description: "Service / Endpoints / Ingress / NetworkPolicy",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"services", "endpoints"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{"networking.k8s.io"}, Resources: []string{"ingresses", "networkpolicies"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"services", "endpoints"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			{APIGroups: []string{"networking.k8s.io"}, Resources: []string{"ingresses", "networkpolicies"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
	{
		ID:          "configmaps",
		Label:       "配置字典 (ConfigMap)",
		Description: "非敏感应用配置文件",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
	{
		ID:          "secrets",
		Label:       "密钥 (Secret)",
		Description: "Kubernetes Secret 敏感凭据（默认关闭）",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
	{
		ID:          "storage",
		Label:       "持久化存储 (PVC)",
		Description: "PersistentVolumeClaim 存储卷声明",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"persistentvolumeclaims"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{""}, Resources: []string{"persistentvolumeclaims"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
	{
		ID:          "jobs",
		Label:       "任务 (Job / CronJob)",
		Description: "批处理任务与定时任务",
		ReadRules: []k8sRBACPolicyRule{
			{APIGroups: []string{"batch"}, Resources: []string{"jobs", "cronjobs"}, Verbs: []string{"get", "list", "watch"}},
		},
		WriteRules: []k8sRBACPolicyRule{
			{APIGroups: []string{"batch"}, Resources: []string{"jobs", "cronjobs"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
		},
	},
}

var k8sRBACGroupIndex = func() map[string]k8sRBACResourceGroup {
	m := make(map[string]k8sRBACResourceGroup, len(k8sRBACResourceGroups))
	for _, g := range k8sRBACResourceGroups {
		m[g.ID] = g
	}
	return m
}()

type k8sRBACBindingRef struct {
	Kind           string `json:"kind"` // ClusterRoleBinding | RoleBinding
	Namespace      string `json:"namespace,omitempty"`
	Name           string `json:"name"`
	RoleKind       string `json:"role_kind,omitempty"`
	RoleName       string `json:"role_name,omitempty"`
	ManagedByDoops bool   `json:"managed_by_doops"`
}

type k8sRBACAuthorizedUser struct {
	UserID     string `json:"user_id"`
	Username   string `json:"username"`
	IsAdmin    bool   `json:"is_admin"`
	GrantScope string `json:"grant_scope"`
}

type k8sRBACRiskItem struct {
	Severity string `json:"severity"` // high | medium | info
	Code     string `json:"code"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

type k8sRBACTargetInfo struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
	Online   bool   `json:"online"`
	Mode     string `json:"mode,omitempty"`
}

type k8sRBACControllerInfo struct {
	Cluster       string `json:"cluster"`
	Instance      string `json:"instance"`
	Self          bool   `json:"self"`
	CanManageRBAC bool   `json:"can_manage_rbac"`
	ProbeError    string `json:"probe_error,omitempty"`
}

type k8sRBACIdentity struct {
	ServiceAccount string `json:"service_account"`
	Namespace      string `json:"namespace"`
	PodName        string `json:"pod_name,omitempty"`
	WhoAmI         string `json:"whoami,omitempty"`
}

type k8sRBACScopeSummary struct {
	Level             string   `json:"level"` // cluster_admin | cluster_scoped | namespace_scoped | restricted
	IsClusterAdmin    bool     `json:"is_cluster_admin"`
	Namespaces        []string `json:"namespaces"`
	CanReadSecrets    bool     `json:"can_read_secrets"`
	CanExecPods       bool     `json:"can_exec_pods"`
	CanWriteWorkloads bool     `json:"can_write_workloads"`
	CanManageRBAC     bool     `json:"can_manage_rbac"`
	CanReadNodes      bool     `json:"can_read_nodes"`
}

type k8sRBACInspectResponse struct {
	Target              k8sRBACTargetInfo       `json:"target"`
	Controller          *k8sRBACControllerInfo  `json:"controller,omitempty"`
	Identity            k8sRBACIdentity         `json:"identity"`
	ScopeSummary        k8sRBACScopeSummary     `json:"scope_summary"`
	ClusterRoleBindings []k8sRBACBindingRef     `json:"cluster_role_bindings"`
	RoleBindings        []k8sRBACBindingRef     `json:"role_bindings"`
	AvailableNamespaces []string                `json:"available_namespaces"`
	AuthorizedUsers     []k8sRBACAuthorizedUser `json:"authorized_users"`
	Risks               []k8sRBACRiskItem       `json:"risks"`
	ControllerOptions   []k8sRBACTargetInfo     `json:"controller_options"`
	Warnings            []string                `json:"warnings,omitempty"`
}

type k8sRBACCustomRule struct {
	ResourceGroup string `json:"resource_group"`
	Access        string `json:"access"` // none | read | write
}

type k8sRBACSpec struct {
	Preset              string              `json:"preset"` // readonly | app_ops | namespace_admin | custom
	Namespaces          []string            `json:"namespaces"`
	CustomRules         []k8sRBACCustomRule `json:"custom_rules,omitempty"`
	AllowSecrets        *bool               `json:"allow_secrets,omitempty"`
	AllowPodExec        *bool               `json:"allow_pod_exec,omitempty"`
	AllowNodeMetrics    bool                `json:"allow_node_metrics"`
	PruneManagedBinding bool                `json:"prune_managed_bindings"`
	RemoveBindings      []k8sRBACBindingRef `json:"remove_bindings,omitempty"`
}

type k8sRBACPlanRequest struct {
	Mode               string       `json:"mode"` // structured | natural_language
	Cluster            string       `json:"cluster"`
	Instance           string       `json:"instance"`
	ControllerCluster  string       `json:"controller_cluster,omitempty"`
	ControllerInstance string       `json:"controller_instance,omitempty"`
	Message            string       `json:"message,omitempty"`
	Spec               *k8sRBACSpec `json:"spec,omitempty"`
}

type k8sRBACDiffSummary struct {
	AddedNamespaces    []string            `json:"added_namespaces"`
	RemovedNamespaces  []string            `json:"removed_namespaces"`
	KeptNamespaces     []string            `json:"kept_namespaces"`
	RuleMatrix         []k8sRBACCustomRule `json:"rule_matrix"`
	ManagedObjects     []string            `json:"managed_objects"`
	BindingsToRemove   []k8sRBACBindingRef `json:"bindings_to_remove"`
	BroadLegacyWarning []k8sRBACBindingRef `json:"broad_legacy_bindings"`
	AffectedUsers      []string            `json:"affected_users"`
}

type k8sRBACPlanResponse struct {
	OK            bool                   `json:"ok"`
	Intent        string                 `json:"intent"` // mutate | audit_only
	Planner       string                 `json:"planner"`
	Model         string                 `json:"model,omitempty"`
	Explanation   string                 `json:"explanation"`
	Target        k8sRBACTargetInfo      `json:"target"`
	Controller    k8sRBACControllerInfo  `json:"controller"`
	Identity      k8sRBACIdentity        `json:"identity"`
	Spec          *k8sRBACSpec           `json:"spec,omitempty"`
	Diff          *k8sRBACDiffSummary    `json:"diff,omitempty"`
	ManifestYAML  string                 `json:"manifest_yaml,omitempty"`
	PlanDigest    string                 `json:"plan_digest,omitempty"`
	DryRunOK      bool                   `json:"dry_run_ok"`
	DryRunOutput  string                 `json:"dry_run_output,omitempty"`
	Warnings      []string               `json:"warnings,omitempty"`
	InspectBefore k8sRBACInspectResponse `json:"inspect_before"`
}

type k8sRBACApplyRequest struct {
	Cluster            string      `json:"cluster"`
	Instance           string      `json:"instance"`
	ControllerCluster  string      `json:"controller_cluster"`
	ControllerInstance string      `json:"controller_instance"`
	Spec               k8sRBACSpec `json:"spec"`
	PlanDigest         string      `json:"plan_digest"`
	Confirm            bool        `json:"confirm"`
}

type k8sRBACVerifyCheck struct {
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Verb      string `json:"verb"`
	Expected  bool   `json:"expected"`
	Actual    bool   `json:"actual"`
	Passed    bool   `json:"passed"`
}

type k8sRBACApplyResponse struct {
	OK               bool                    `json:"ok"`
	Applied          bool                    `json:"applied"`
	Verified         bool                    `json:"verified"`
	ApplyOutput      string                  `json:"apply_output"`
	DeletedBindings  []string                `json:"deleted_bindings,omitempty"`
	Verification     []k8sRBACVerifyCheck    `json:"verification"`
	RefreshedInspect *k8sRBACInspectResponse `json:"refreshed_inspect,omitempty"`
}

// k8sRBACHandler serves /v1/admin/k8s-rbac/{inspect,plan,apply} as a standalone
// controller so GatewayHub and MongoGatewayStore stay within their frozen method ceilings.
type k8sRBACHandler struct {
	hub               *GatewayHub
	runShell          func(ctx context.Context, cluster, instance, sessionID, command string) (string, error)
	runShellWithStdin func(ctx context.Context, cluster, instance, sessionID, command, stdin string) (string, error)
	busyBackoffs      []time.Duration
	planNLModelFn     func(ctx context.Context, auth TokenAuth, message string, inspected k8sRBACInspectResponse) (string, k8sRBACSpec, string, string, error)
}

func agentSupportsShellStdin(h *GatewayHub, cluster, instance string) bool {
	if h == nil {
		return false
	}
	ag := h.getAgent(cluster, instance)
	return ag != nil && ag.ShellStdin
}

func newK8sRBACHandler(h *GatewayHub) *k8sRBACHandler {
	return &k8sRBACHandler{
		hub:          h,
		busyBackoffs: k8sRBACDefaultBusyBackoffs,
		runShell: func(ctx context.Context, cluster, instance, sessionID, command string) (string, error) {
			return h.RunInternalToolCall(ctx, cluster, instance, "doops_shell", map[string]interface{}{
				"session_id": sessionID,
				"command":    command,
			})
		},
		runShellWithStdin: func(ctx context.Context, cluster, instance, sessionID, command, stdin string) (string, error) {
			return h.RunInternalToolCall(ctx, cluster, instance, "doops_shell", map[string]interface{}{
				"session_id": sessionID,
				"command":    command,
				"stdin":      stdin,
			})
		},
	}
}

func isK8sRBACTargetBusyMessage(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "target busy")
}

func isK8sRBACTargetBusyErr(err error) bool {
	return err != nil && isK8sRBACTargetBusyMessage(err.Error())
}

func (h *k8sRBACHandler) runWithBusyRetry(ctx context.Context, fn func() (string, error)) (string, error) {
	backoffs := h.busyBackoffs
	if len(backoffs) == 0 {
		backoffs = k8sRBACDefaultBusyBackoffs
	}
	var lastOut string
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(backoffs[attempt-1])
			select {
			case <-ctx.Done():
				timer.Stop()
				if lastErr != nil {
					return lastOut, lastErr
				}
				return "", ctx.Err()
			case <-timer.C:
			}
		}
		out, err := fn()
		if err == nil || !isK8sRBACTargetBusyErr(err) {
			return out, err
		}
		lastOut, lastErr = out, err
	}
	return lastOut, lastErr
}

func (h *k8sRBACHandler) runShellWithBusyRetry(ctx context.Context, cluster, instance, sessionID, command string) (string, error) {
	return h.runWithBusyRetry(ctx, func() (string, error) {
		return h.runShell(ctx, cluster, instance, sessionID, command)
	})
}

func (h *k8sRBACHandler) Handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	auth, ok := h.hub.requireAdminAuth(w, r)
	if !ok {
		return
	}

	sub := strings.TrimPrefix(r.URL.Path, "/v1/admin/k8s-rbac/")
	sub = strings.Trim(sub, "/")
	switch sub {
	case "inspect":
		h.handleInspect(w, r, auth)
	case "plan":
		h.handlePlan(w, r, auth)
	case "apply":
		h.handleApply(w, r, auth)
	default:
		agentserver.WriteDoopsError(w, http.StatusNotFound, "", agentserver.DoopsErrorResponse{
			Error:   "k8s_rbac_route_not_found",
			Code:    "k8s_rbac_route_not_found",
			Message: "不支持的 K8s RBAC 管理路径",
		})
	}
}

func (h *k8sRBACHandler) handleInspect(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	cluster := strings.TrimSpace(q.Get("cluster"))
	instance := strings.TrimSpace(q.Get("instance"))
	ctrlCluster := strings.TrimSpace(q.Get("controller_cluster"))
	ctrlInstance := strings.TrimSpace(q.Get("controller_instance"))
	if cluster == "" || instance == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_target",
			Code:    "invalid_target",
			Message: "请提供 cluster 与 instance 参数",
		})
		return
	}
	ctx := contextWithInternalAuditAuth(r.Context(), auth)
	resp, status, code, msg := h.inspectTarget(ctx, cluster, instance, ctrlCluster, ctrlInstance)
	if status != http.StatusOK {
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{Error: code, Code: code, Message: msg})
		return
	}
	agentserver.WriteJSONHTTP(w, resp)
}

func (h *k8sRBACHandler) handlePlan(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req k8sRBACPlanRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 256*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "K8s RBAC 规划请求体格式无效",
		})
		return
	}
	req.Mode = strings.TrimSpace(req.Mode)
	if req.Mode == "" {
		if strings.TrimSpace(req.Message) != "" {
			req.Mode = "natural_language"
		} else {
			req.Mode = "structured"
		}
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	req.ControllerCluster = strings.TrimSpace(req.ControllerCluster)
	req.ControllerInstance = strings.TrimSpace(req.ControllerInstance)
	req.Message = strings.TrimSpace(req.Message)

	if req.Cluster == "" || req.Instance == "" {
		if req.Mode == "natural_language" && req.Message != "" {
			if c, i := h.resolveTargetFromNL(req.Message); c != "" && i != "" {
				req.Cluster, req.Instance = c, i
			}
		}
	}
	if req.Cluster == "" || req.Instance == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_target",
			Code:    "invalid_target",
			Message: "请先选择需要配置 K8s 权限的目标 Agent，或在自然语言中明确指出目标实例名",
		})
		return
	}

	ctx := contextWithInternalAuditAuth(r.Context(), auth)
	inspected, status, code, msg := h.inspectTarget(ctx, req.Cluster, req.Instance, req.ControllerCluster, req.ControllerInstance)
	if status != http.StatusOK {
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{Error: code, Code: code, Message: msg})
		return
	}

	var (
		spec        k8sRBACSpec
		explanation string
		planner     = "structured"
		modelName   string
		intent      = "mutate"
	)

	if req.Mode == "natural_language" {
		if req.Message == "" {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
				Error:   "empty_message",
				Code:    "empty_message",
				Message: "请输入需要分析或调整的 K8s 权限诉求",
			})
			return
		}
		nlIntent, nlSpec, nlExplanation, nlPlanner, nlModel, nlErr := h.planFromNaturalLanguage(r.Context(), auth, req.Message, inspected)
		if nlErr != nil {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
				Error:   "k8s_rbac_nl_plan_failed",
				Code:    "k8s_rbac_nl_plan_failed",
				Message: nlErr.Error(),
			})
			return
		}
		intent = nlIntent
		spec = nlSpec
		explanation = nlExplanation
		planner = nlPlanner
		modelName = nlModel
	} else {
		if req.Spec == nil {
			agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
				Error:   "missing_spec",
				Code:    "missing_spec",
				Message: "请提供 K8s RBAC 配置参数 spec",
			})
			return
		}
		spec = *req.Spec
		explanation = "已根据所选命名空间与资源矩阵生成 Kubernetes RBAC 变更方案。"
	}

	ctrl := k8sRBACControllerInfo{Cluster: req.Cluster, Instance: req.Instance, Self: true}
	if inspected.Controller != nil {
		ctrl = *inspected.Controller
	}

	if intent == "audit_only" {
		agentserver.WriteJSONHTTP(w, k8sRBACPlanResponse{
			OK:            true,
			Intent:        "audit_only",
			Planner:       planner,
			Model:         modelName,
			Explanation:   explanation,
			Target:        inspected.Target,
			Controller:    ctrl,
			Identity:      inspected.Identity,
			DryRunOK:      true,
			Warnings:      inspected.Warnings,
			InspectBefore: inspected,
		})
		return
	}

	normalizedSpec, rules, err := normalizeAndValidateK8sRBACSpec(spec)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_rbac_spec",
			Code:    "invalid_rbac_spec",
			Message: err.Error(),
		})
		return
	}

	if ctrl.ProbeError != "" {
		if isK8sRBACTargetBusyMessage(ctrl.ProbeError) {
			agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
				Error:   "controller_target_busy",
				Code:    "controller_target_busy",
				Message: fmt.Sprintf("控制节点 %s/%s 当前正忙（存在并发任务执行中），请稍后重试", ctrl.Cluster, ctrl.Instance),
			})
			return
		}
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
			Error:   "controller_probe_failed",
			Code:    "controller_probe_failed",
			Message: fmt.Sprintf("控制节点 %s/%s 探测失败：%s", ctrl.Cluster, ctrl.Instance, ctrl.ProbeError),
		})
		return
	}

	if err := checkK8sRBACSelfMutationGuard(inspected.Target, ctrl, inspected.Identity, normalizedSpec); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "rbac_self_mutation_blocked",
			Code:    "rbac_self_mutation_blocked",
			Message: err.Error(),
		})
		return
	}

	if !ctrl.CanManageRBAC {
		agentserver.WriteDoopsError(w, http.StatusPreconditionFailed, "", agentserver.DoopsErrorResponse{
			Error:   "controller_rbac_insufficient",
			Code:    "controller_rbac_insufficient",
			Message: fmt.Sprintf("控制节点 %s/%s 不具备修改 ClusterRole/RoleBinding 的 K8s RBAC 管理权限，请选择同集群高权限控制 Agent（如 cluster-admin）", ctrl.Cluster, ctrl.Instance),
		})
		return
	}

	manifestYAML, managedObjects, err := renderK8sRBACManifests(inspected.Identity, normalizedSpec, rules)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "rbac_manifest_render_failed",
			Code:    "rbac_manifest_render_failed",
			Message: err.Error(),
		})
		return
	}

	diff, bindingsToDelete, warnings := buildK8sRBACDiff(inspected, normalizedSpec, rules, managedObjects)
	planDigest := computeK8sRBACPlanDigest(inspected.Target, ctrl, inspected.Identity, normalizedSpec, manifestYAML, bindingsToDelete)

	dryOut, dryErr := h.runKubectlApplyYAML(ctx, ctrl.Cluster, ctrl.Instance, manifestYAML, true)
	if dryErr != nil && isK8sRBACTargetBusyErr(dryErr) {
		agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
			Error:   "controller_target_busy",
			Code:    "controller_target_busy",
			Message: fmt.Sprintf("控制节点 %s/%s 当前正忙，K8s Server-Side Dry-Run 暂未完成，请稍后重试", ctrl.Cluster, ctrl.Instance),
		})
		return
	}
	dryOK := dryErr == nil
	if dryErr != nil {
		warnings = append(warnings, fmt.Sprintf("K8s Server-Side Dry-Run 校验未通过：%v", dryErr))
		if dryOut == "" {
			dryOut = dryErr.Error()
		}
	}

	agentserver.WriteJSONHTTP(w, k8sRBACPlanResponse{
		OK:            true,
		Intent:        "mutate",
		Planner:       planner,
		Model:         modelName,
		Explanation:   explanation,
		Target:        inspected.Target,
		Controller:    ctrl,
		Identity:      inspected.Identity,
		Spec:          &normalizedSpec,
		Diff:          &diff,
		ManifestYAML:  manifestYAML,
		PlanDigest:    planDigest,
		DryRunOK:      dryOK,
		DryRunOutput:  dryOut,
		Warnings:      warnings,
		InspectBefore: inspected,
	})
}

func (h *k8sRBACHandler) handleApply(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req k8sRBACApplyRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 256*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "K8s RBAC 执行请求体格式无效",
		})
		return
	}
	if !req.Confirm {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "confirm_required",
			Code:    "confirm_required",
			Message: "必须显式确认（confirm=true）才可执行 K8s RBAC 变更",
		})
		return
	}
	req.Cluster = strings.TrimSpace(req.Cluster)
	req.Instance = strings.TrimSpace(req.Instance)
	req.ControllerCluster = strings.TrimSpace(req.ControllerCluster)
	req.ControllerInstance = strings.TrimSpace(req.ControllerInstance)
	req.PlanDigest = strings.TrimSpace(req.PlanDigest)
	if req.Cluster == "" || req.Instance == "" || req.ControllerCluster == "" || req.ControllerInstance == "" || req.PlanDigest == "" {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_request",
			Code:    "invalid_request",
			Message: "缺少目标节点、控制节点或 plan_digest",
		})
		return
	}

	ctx := contextWithInternalAuditAuth(r.Context(), auth)
	inspected, status, code, msg := h.inspectTarget(ctx, req.Cluster, req.Instance, req.ControllerCluster, req.ControllerInstance)
	if status != http.StatusOK {
		agentserver.WriteDoopsError(w, status, "", agentserver.DoopsErrorResponse{Error: code, Code: code, Message: msg})
		return
	}
	if inspected.Controller != nil && inspected.Controller.ProbeError != "" {
		if isK8sRBACTargetBusyMessage(inspected.Controller.ProbeError) {
			agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
				Error:   "controller_target_busy",
				Code:    "controller_target_busy",
				Message: fmt.Sprintf("控制节点 %s/%s 当前正忙（存在并发任务执行中），请稍后重试", inspected.Controller.Cluster, inspected.Controller.Instance),
			})
			return
		}
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
			Error:   "controller_probe_failed",
			Code:    "controller_probe_failed",
			Message: fmt.Sprintf("控制节点 %s/%s 探测失败：%s", inspected.Controller.Cluster, inspected.Controller.Instance, inspected.Controller.ProbeError),
		})
		return
	}
	if inspected.Controller == nil || !inspected.Controller.CanManageRBAC {
		agentserver.WriteDoopsError(w, http.StatusPreconditionFailed, "", agentserver.DoopsErrorResponse{
			Error:   "controller_rbac_insufficient",
			Code:    "controller_rbac_insufficient",
			Message: "所选控制节点不具备 K8s RBAC 管理权限",
		})
		return
	}

	normalizedSpec, rules, err := normalizeAndValidateK8sRBACSpec(req.Spec)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "invalid_rbac_spec",
			Code:    "invalid_rbac_spec",
			Message: err.Error(),
		})
		return
	}
	if err := checkK8sRBACSelfMutationGuard(inspected.Target, *inspected.Controller, inspected.Identity, normalizedSpec); err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "rbac_self_mutation_blocked",
			Code:    "rbac_self_mutation_blocked",
			Message: err.Error(),
		})
		return
	}

	manifestYAML, managedObjects, err := renderK8sRBACManifests(inspected.Identity, normalizedSpec, rules)
	if err != nil {
		agentserver.WriteDoopsError(w, http.StatusBadRequest, "", agentserver.DoopsErrorResponse{
			Error:   "rbac_manifest_render_failed",
			Code:    "rbac_manifest_render_failed",
			Message: err.Error(),
		})
		return
	}
	_, bindingsToDelete, _ := buildK8sRBACDiff(inspected, normalizedSpec, rules, managedObjects)
	expectedDigest := computeK8sRBACPlanDigest(inspected.Target, *inspected.Controller, inspected.Identity, normalizedSpec, manifestYAML, bindingsToDelete)
	if req.PlanDigest != expectedDigest {
		agentserver.WriteDoopsError(w, http.StatusConflict, "", agentserver.DoopsErrorResponse{
			Error:   "plan_digest_mismatch",
			Code:    "plan_digest_mismatch",
			Message: "集群 RBAC 状态或变更参数已变化，请重新预演后再确认执行",
		})
		return
	}

	applyOut, err := h.runKubectlApplyYAML(ctx, inspected.Controller.Cluster, inspected.Controller.Instance, manifestYAML, false)
	if err != nil {
		if isK8sRBACTargetBusyErr(err) {
			agentserver.WriteDoopsError(w, http.StatusServiceUnavailable, "", agentserver.DoopsErrorResponse{
				Error:   "controller_target_busy",
				Code:    "controller_target_busy",
				Message: fmt.Sprintf("控制节点 %s/%s 当前正忙，执行 kubectl apply 失败，请稍后重试", inspected.Controller.Cluster, inspected.Controller.Instance),
			})
			return
		}
		agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
			Error:   "k8s_rbac_apply_failed",
			Code:    "k8s_rbac_apply_failed",
			Message: fmt.Sprintf("执行 kubectl apply 失败：%v", err),
		})
		return
	}

	deletedLabels := make([]string, 0, len(bindingsToDelete))
	for _, b := range bindingsToDelete {
		if delErr := h.deleteK8sBinding(ctx, inspected.Controller.Cluster, inspected.Controller.Instance, b); delErr != nil {
			agentserver.WriteDoopsError(w, http.StatusBadGateway, "", agentserver.DoopsErrorResponse{
				Error:   "k8s_rbac_prune_failed",
				Code:    "k8s_rbac_prune_failed",
				Message: fmt.Sprintf("应用新规则成功，但清理旧绑定 %s/%s 失败：%v", b.Kind, b.Name, delErr),
			})
			return
		}
		if b.Namespace != "" {
			deletedLabels = append(deletedLabels, fmt.Sprintf("%s %s/%s", b.Kind, b.Namespace, b.Name))
		} else {
			deletedLabels = append(deletedLabels, fmt.Sprintf("%s %s", b.Kind, b.Name))
		}
	}

	checks := h.verifyTargetK8sRBAC(ctx, inspected.Target.Cluster, inspected.Target.Instance, normalizedSpec, rules)
	allPassed := len(checks) > 0
	for _, c := range checks {
		if !c.Passed {
			allPassed = false
			break
		}
	}

	var refreshed *k8sRBACInspectResponse
	if after, st, _, _ := h.inspectTarget(ctx, req.Cluster, req.Instance, req.ControllerCluster, req.ControllerInstance); st == http.StatusOK {
		refreshed = &after
	}

	agentserver.WriteJSONHTTP(w, k8sRBACApplyResponse{
		OK:               true,
		Applied:          true,
		Verified:         allPassed,
		ApplyOutput:      applyOut,
		DeletedBindings:  deletedLabels,
		Verification:     checks,
		RefreshedInspect: refreshed,
	})
}

type targetProbeResult struct {
	ServiceAccount    string   `json:"service_account"`
	Namespace         string   `json:"namespace"`
	PodName           string   `json:"pod_name"`
	WhoAmI            string   `json:"whoami"`
	IsClusterAdmin    bool     `json:"is_cluster_admin"`
	CanReadSecrets    bool     `json:"can_read_secrets"`
	CanExecPods       bool     `json:"can_exec_pods"`
	CanWriteWorkloads bool     `json:"can_write_workloads"`
	CanManageRBAC     bool     `json:"can_manage_rbac"`
	CanReadNodes      bool     `json:"can_read_nodes"`
	Namespaces        []string `json:"namespaces"`
	Error             string   `json:"error"`
}

type controllerProbeResult struct {
	ServiceAccount      string              `json:"service_account"`
	Namespace           string              `json:"namespace"`
	CanManageRBAC       bool                `json:"can_manage_rbac"`
	AvailableNamespaces []string            `json:"available_namespaces"`
	ClusterRoleBindings []k8sRBACBindingRef `json:"cluster_role_bindings"`
	RoleBindings        []k8sRBACBindingRef `json:"role_bindings"`
	Error               string              `json:"error"`
}

func (h *k8sRBACHandler) inspectTarget(ctx context.Context, cluster, instance, ctrlCluster, ctrlInstance string) (k8sRBACInspectResponse, int, string, string) {
	online := h.hub.registry.List()
	var targetInfo *k8sRBACTargetInfo
	controllerOpts := make([]k8sRBACTargetInfo, 0)
	for _, t := range online {
		isK8s := t.Mode == "kubernetes" || (t.KubernetesAvailable != nil && *t.KubernetesAvailable)
		info := k8sRBACTargetInfo{Cluster: t.Cluster, Instance: t.Instance, Online: true, Mode: t.Mode}
		if t.Cluster == cluster && t.Instance == instance {
			copied := info
			targetInfo = &copied
		}
		if t.Cluster == cluster && isK8s {
			controllerOpts = append(controllerOpts, info)
		}
	}
	if targetInfo == nil {
		return k8sRBACInspectResponse{}, http.StatusConflict, "target_offline", fmt.Sprintf("目标 Agent %s/%s 当前离线，无法实时探测 K8s RBAC 权限", cluster, instance)
	}

	probeCtx, cancel := context.WithTimeout(ctx, k8sRBACProbeTimeout)
	defer cancel()

	rawTarget, err := h.runShellWithBusyRetry(probeCtx, cluster, instance, "k8s-rbac-inspect", k8sRBACTargetProbeScript())
	if err != nil {
		if isK8sRBACTargetBusyErr(err) {
			return k8sRBACInspectResponse{}, http.StatusServiceUnavailable, "target_busy", fmt.Sprintf("目标 Agent %s/%s 当前正忙（存在并发任务执行中），请稍后重试", cluster, instance)
		}
		return k8sRBACInspectResponse{}, http.StatusBadGateway, "k8s_rbac_probe_failed", fmt.Sprintf("探测目标 Agent K8s 权限失败：%v", err)
	}
	tProbe, err := parseMarkedJSON[targetProbeResult](rawTarget)
	if err != nil {
		return k8sRBACInspectResponse{}, http.StatusBadGateway, "k8s_rbac_probe_parse_failed", fmt.Sprintf("解析目标 Agent K8s 权限探测结果失败：%v", err)
	}
	if tProbe.Error != "" {
		return k8sRBACInspectResponse{}, http.StatusPreconditionFailed, "k8s_unavailable", fmt.Sprintf("目标 Agent 未接入 Kubernetes 集群或 kubectl 不可用：%s", tProbe.Error)
	}

	// Pick controller Agent: explicit request > same-cluster "admin" instance > first other K8s Agent in cluster > target itself.
	selectedCtrl := pickK8sRBACController(cluster, instance, ctrlCluster, ctrlInstance, controllerOpts)
	var ctrlInfo *k8sRBACControllerInfo
	var cProbe controllerProbeResult
	var warnings []string

	if selectedCtrl != nil {
		isSelf := selectedCtrl.Cluster == cluster && selectedCtrl.Instance == instance
		cRaw, cErr := h.runShellWithBusyRetry(probeCtx, selectedCtrl.Cluster, selectedCtrl.Instance, "k8s-rbac-ctrl", k8sRBACControllerProbeScript(tProbe.Namespace, tProbe.ServiceAccount))
		if cErr == nil {
			if parsed, pErr := parseMarkedJSON[controllerProbeResult](cRaw); pErr == nil && parsed.Error == "" {
				cProbe = parsed
				ctrlInfo = &k8sRBACControllerInfo{
					Cluster:       selectedCtrl.Cluster,
					Instance:      selectedCtrl.Instance,
					Self:          isSelf,
					CanManageRBAC: parsed.CanManageRBAC,
				}
			} else if pErr != nil {
				warnings = append(warnings, fmt.Sprintf("控制节点 %s/%s 权限矩阵读取异常：%v", selectedCtrl.Cluster, selectedCtrl.Instance, pErr))
				ctrlInfo = &k8sRBACControllerInfo{
					Cluster:       selectedCtrl.Cluster,
					Instance:      selectedCtrl.Instance,
					Self:          isSelf,
					CanManageRBAC: false,
					ProbeError:    pErr.Error(),
				}
			} else {
				warnings = append(warnings, fmt.Sprintf("控制节点 %s/%s 未能列出集群 RBAC 绑定：%s", selectedCtrl.Cluster, selectedCtrl.Instance, parsed.Error))
				ctrlInfo = &k8sRBACControllerInfo{
					Cluster:       selectedCtrl.Cluster,
					Instance:      selectedCtrl.Instance,
					Self:          isSelf,
					CanManageRBAC: false,
					ProbeError:    parsed.Error,
				}
			}
		} else {
			if isK8sRBACTargetBusyErr(cErr) {
				warnings = append(warnings, fmt.Sprintf("控制节点 %s/%s 当前正忙（存在并发任务执行中），未能读取集群级 RBAC 绑定列表，请稍后重试", selectedCtrl.Cluster, selectedCtrl.Instance))
			} else {
				warnings = append(warnings, fmt.Sprintf("控制节点 %s/%s 调用失败：%v", selectedCtrl.Cluster, selectedCtrl.Instance, cErr))
			}
			ctrlInfo = &k8sRBACControllerInfo{
				Cluster:       selectedCtrl.Cluster,
				Instance:      selectedCtrl.Instance,
				Self:          isSelf,
				CanManageRBAC: false,
				ProbeError:    cErr.Error(),
			}
		}
	}
	if ctrlInfo == nil {
		ctrlInfo = &k8sRBACControllerInfo{
			Cluster:       cluster,
			Instance:      instance,
			Self:          true,
			CanManageRBAC: tProbe.CanManageRBAC,
		}
	}

	// Derive effective namespaces covered by bindings or SA namespace.
	nsSet := map[string]struct{}{}
	for _, rb := range cProbe.RoleBindings {
		if rb.Namespace != "" {
			nsSet[rb.Namespace] = struct{}{}
		}
	}
	if len(nsSet) == 0 && tProbe.Namespace != "" && !tProbe.IsClusterAdmin {
		nsSet[tProbe.Namespace] = struct{}{}
	}
	effectiveNamespaces := sortedKeys(nsSet)

	level := "namespace_scoped"
	if tProbe.IsClusterAdmin {
		level = "cluster_admin"
	} else if len(cProbe.ClusterRoleBindings) > 0 {
		hasBroadCluster := false
		for _, crb := range cProbe.ClusterRoleBindings {
			if crb.RoleName != k8sRBACNodeStatsRole {
				hasBroadCluster = true
				break
			}
		}
		if hasBroadCluster {
			level = "cluster_scoped"
		}
	}
	if !tProbe.CanWriteWorkloads && !tProbe.IsClusterAdmin && len(effectiveNamespaces) == 0 {
		level = "restricted"
	}

	authorizedUsers := h.resolveTargetAuthorizedUsers(cluster, instance)
	summary := k8sRBACScopeSummary{
		Level:             level,
		IsClusterAdmin:    tProbe.IsClusterAdmin,
		Namespaces:        effectiveNamespaces,
		CanReadSecrets:    tProbe.CanReadSecrets,
		CanExecPods:       tProbe.CanExecPods,
		CanWriteWorkloads: tProbe.CanWriteWorkloads,
		CanManageRBAC:     tProbe.CanManageRBAC,
		CanReadNodes:      tProbe.CanReadNodes,
	}

	risks := evaluateK8sRBACRisks(summary, authorizedUsers)
	availNS := cProbe.AvailableNamespaces
	if len(availNS) == 0 {
		availNS = tProbe.Namespaces
	}
	if len(availNS) == 0 && tProbe.Namespace != "" {
		availNS = []string{tProbe.Namespace}
	}
	sort.Strings(availNS)

	if cProbe.ClusterRoleBindings == nil {
		cProbe.ClusterRoleBindings = []k8sRBACBindingRef{}
	}
	if cProbe.RoleBindings == nil {
		cProbe.RoleBindings = []k8sRBACBindingRef{}
	}

	return k8sRBACInspectResponse{
		Target:              *targetInfo,
		Controller:          ctrlInfo,
		Identity:            k8sRBACIdentity{ServiceAccount: tProbe.ServiceAccount, Namespace: tProbe.Namespace, PodName: tProbe.PodName, WhoAmI: tProbe.WhoAmI},
		ScopeSummary:        summary,
		ClusterRoleBindings: cProbe.ClusterRoleBindings,
		RoleBindings:        cProbe.RoleBindings,
		AvailableNamespaces: availNS,
		AuthorizedUsers:     authorizedUsers,
		Risks:               risks,
		ControllerOptions:   controllerOpts,
		Warnings:            warnings,
	}, http.StatusOK, "", ""
}

func pickK8sRBACController(cluster, instance, explicitCluster, explicitInstance string, opts []k8sRBACTargetInfo) *k8sRBACTargetInfo {
	if explicitCluster != "" && explicitInstance != "" {
		return &k8sRBACTargetInfo{Cluster: explicitCluster, Instance: explicitInstance, Online: true, Mode: "kubernetes"}
	}
	for _, opt := range opts {
		if opt.Cluster == cluster && opt.Instance == "admin" && opt.Instance != instance {
			c := opt
			return &c
		}
	}
	for _, opt := range opts {
		if opt.Cluster == cluster && (strings.Contains(strings.ToLower(opt.Instance), "admin") || strings.Contains(strings.ToLower(opt.Instance), "ctrl")) && opt.Instance != instance {
			c := opt
			return &c
		}
	}
	for _, opt := range opts {
		if opt.Cluster == cluster && opt.Instance != instance {
			c := opt
			return &c
		}
	}
	for _, opt := range opts {
		if opt.Cluster == cluster && opt.Instance == instance {
			c := opt
			return &c
		}
	}
	return nil
}

func (h *k8sRBACHandler) resolveTargetAuthorizedUsers(cluster, instance string) []k8sRBACAuthorizedUser {
	if h.hub == nil || h.hub.adminStore == nil {
		return []k8sRBACAuthorizedUser{}
	}
	users, uErr := h.hub.adminStore.ListUsers()
	grants, gErr := h.hub.adminStore.ListGrants("")
	if uErr != nil || gErr != nil {
		return []k8sRBACAuthorizedUser{}
	}
	userByID := make(map[string]UserSummary, len(users))
	for _, u := range users {
		userByID[u.ID] = u
	}
	seen := map[string]k8sRBACAuthorizedUser{}
	for _, g := range grants {
		if (g.Cluster == "*" || g.Cluster == cluster) && (g.Instance == "*" || g.Instance == instance) {
			u, ok := userByID[g.UserID]
			if !ok || u.Disabled {
				continue
			}
			scope := fmt.Sprintf("%s/%s", g.Cluster, g.Instance)
			if existing, exists := seen[u.ID]; !exists || existing.GrantScope == "*/*" {
				seen[u.ID] = k8sRBACAuthorizedUser{
					UserID:     u.ID,
					Username:   u.Name,
					IsAdmin:    u.IsAdmin,
					GrantScope: scope,
				}
			}
		}
	}
	out := make([]k8sRBACAuthorizedUser, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsAdmin != out[j].IsAdmin {
			return !out[i].IsAdmin
		}
		return out[i].Username < out[j].Username
	})
	return out
}

func evaluateK8sRBACRisks(summary k8sRBACScopeSummary, users []k8sRBACAuthorizedUser) []k8sRBACRiskItem {
	nonAdmins := make([]string, 0)
	for _, u := range users {
		if !u.IsAdmin {
			nonAdmins = append(nonAdmins, u.Username)
		}
	}
	risks := make([]k8sRBACRiskItem, 0)
	if summary.IsClusterAdmin && len(nonAdmins) > 0 {
		risks = append(risks, k8sRBACRiskItem{
			Severity: "high",
			Code:     "cluster_admin_exposed_to_non_admin",
			Title:    "高危：全集群 cluster-admin 权限已开放给普通用户",
			Detail:   fmt.Sprintf("普通用户（%s）通过该目标 Agent 拥有整个集群的最高控制权（含全集群 Secret 与任意命名空间写入）。建议立即将业务用户迁往受限命名空间 Agent 或收窄该 Agent RBAC。", strings.Join(nonAdmins, "、")),
		})
	} else if summary.IsClusterAdmin {
		risks = append(risks, k8sRBACRiskItem{
			Severity: "info",
			Code:     "cluster_admin_control_agent",
			Title:    "集群管理节点（cluster-admin）",
			Detail:   "当前仅管理员可访问，适合作为控制节点去编排同集群其他受限业务 Agent 的 K8s RBAC。",
		})
	}
	if !summary.IsClusterAdmin && summary.CanReadSecrets && len(nonAdmins) > 0 {
		risks = append(risks, k8sRBACRiskItem{
			Severity: "medium",
			Code:     "secrets_readable_to_non_admin",
			Title:    "注意：普通用户可读取所属命名空间内的 Kubernetes Secret",
			Detail:   fmt.Sprintf("普通用户（%s）可通过该 Agent 读取命名空间内 Secret；若无需直接读取密钥，建议使用「应用运维（无 Secret）」预设收窄。", strings.Join(nonAdmins, "、")),
		})
	}
	if !summary.IsClusterAdmin && len(summary.Namespaces) > 0 {
		risks = append(risks, k8sRBACRiskItem{
			Severity: "info",
			Code:     "namespace_scoped_isolated",
			Title:    "已实现 Kubernetes 原生命名空间隔离",
			Detail:   fmt.Sprintf("由 K8s API Server 在内核层将权限限制在命名空间：%s（终端、kubectl、AI 助手均无法跨命名空间越权）。", strings.Join(summary.Namespaces, "、")),
		})
	}
	return risks
}

func normalizeAndValidateK8sRBACSpec(raw k8sRBACSpec) (k8sRBACSpec, []k8sRBACCustomRule, error) {
	spec := raw
	spec.Preset = strings.TrimSpace(strings.ToLower(spec.Preset))
	if spec.Preset == "" {
		spec.Preset = "app_ops"
	}
	switch spec.Preset {
	case "readonly", "app_ops", "namespace_admin", "custom":
	default:
		return spec, nil, fmt.Errorf("不支持的权限预设 %q（仅支持 readonly / app_ops / namespace_admin / custom）", spec.Preset)
	}

	nsSet := map[string]struct{}{}
	cleanNS := make([]string, 0, len(spec.Namespaces))
	for _, ns := range spec.Namespaces {
		trimmed := strings.TrimSpace(ns)
		if trimmed == "" {
			continue
		}
		if !k8sRBACDNSLabelRe.MatchString(trimmed) {
			return spec, nil, fmt.Errorf("命名空间名称 %q 不符合 Kubernetes DNS-1123 规范", trimmed)
		}
		if _, dup := nsSet[trimmed]; !dup {
			nsSet[trimmed] = struct{}{}
			cleanNS = append(cleanNS, trimmed)
		}
	}
	if len(cleanNS) == 0 {
		return spec, nil, fmt.Errorf("至少需要指定 1 个 Kubernetes 命名空间")
	}
	sort.Strings(cleanNS)
	spec.Namespaces = cleanNS

	// Validate optional explicit remove_bindings
	cleanRemovals := make([]k8sRBACBindingRef, 0, len(spec.RemoveBindings))
	seenRemovals := map[string]struct{}{}
	for _, b := range spec.RemoveBindings {
		b.Kind = strings.TrimSpace(b.Kind)
		b.Namespace = strings.TrimSpace(b.Namespace)
		b.Name = strings.TrimSpace(b.Name)
		if b.Kind != "RoleBinding" && b.Kind != "ClusterRoleBinding" {
			return spec, nil, fmt.Errorf("移除绑定类型 %q 非法（仅支持 RoleBinding / ClusterRoleBinding）", b.Kind)
		}
		if !k8sRBACObjNameRe.MatchString(b.Name) {
			return spec, nil, fmt.Errorf("移除绑定名称 %q 非法", b.Name)
		}
		if b.Kind == "RoleBinding" && !k8sRBACDNSLabelRe.MatchString(b.Namespace) {
			return spec, nil, fmt.Errorf("RoleBinding %q 缺少合法命名空间", b.Name)
		}
		if b.Kind == "ClusterRoleBinding" {
			b.Namespace = ""
		}
		k := b.Kind + ":" + b.Namespace + ":" + b.Name
		if _, dup := seenRemovals[k]; !dup {
			seenRemovals[k] = struct{}{}
			cleanRemovals = append(cleanRemovals, b)
		}
	}
	spec.RemoveBindings = cleanRemovals

	// Resolve final canonical rule matrix across all resource groups
	ruleMap := map[string]string{}
	switch spec.Preset {
	case "readonly":
		for _, g := range k8sRBACResourceGroups {
			switch g.ID {
			case "secrets", "pod_exec":
				ruleMap[g.ID] = "none"
			default:
				ruleMap[g.ID] = "read"
			}
		}
	case "app_ops":
		for _, g := range k8sRBACResourceGroups {
			switch g.ID {
			case "workloads", "pods_logs", "network", "configmaps", "jobs":
				ruleMap[g.ID] = "write"
			case "storage":
				ruleMap[g.ID] = "read"
			case "secrets", "pod_exec":
				ruleMap[g.ID] = "none"
			}
		}
	case "namespace_admin":
		for _, g := range k8sRBACResourceGroups {
			ruleMap[g.ID] = "write"
		}
	case "custom":
		for _, g := range k8sRBACResourceGroups {
			ruleMap[g.ID] = "none"
		}
		for _, r := range spec.CustomRules {
			gid := strings.TrimSpace(r.ResourceGroup)
			acc := strings.TrimSpace(strings.ToLower(r.Access))
			if _, ok := k8sRBACGroupIndex[gid]; !ok {
				return spec, nil, fmt.Errorf("未知的资源分组 %q", gid)
			}
			if acc != "none" && acc != "read" && acc != "write" {
				return spec, nil, fmt.Errorf("资源分组 %q 的访问级别 %q 非法（仅支持 none / read / write）", gid, acc)
			}
			if gid == "pod_exec" && acc == "read" {
				acc = "none"
			}
			ruleMap[gid] = acc
		}
	}

	if spec.AllowSecrets != nil {
		if *spec.AllowSecrets {
			if ruleMap["secrets"] == "none" {
				if spec.Preset == "namespace_admin" {
					ruleMap["secrets"] = "write"
				} else {
					ruleMap["secrets"] = "read"
				}
			}
		} else {
			ruleMap["secrets"] = "none"
		}
	}
	if spec.AllowPodExec != nil {
		if *spec.AllowPodExec {
			ruleMap["pod_exec"] = "write"
		} else {
			ruleMap["pod_exec"] = "none"
		}
	}

	matrix := make([]k8sRBACCustomRule, 0, len(k8sRBACResourceGroups))
	anyRule := false
	for _, g := range k8sRBACResourceGroups {
		acc := ruleMap[g.ID]
		if acc != "none" {
			anyRule = true
		}
		matrix = append(matrix, k8sRBACCustomRule{ResourceGroup: g.ID, Access: acc})
	}
	if !anyRule {
		return spec, nil, fmt.Errorf("至少需要为 1 个资源分组开启只读或读写权限")
	}
	if spec.Preset == "custom" {
		spec.CustomRules = matrix
	}
	return spec, matrix, nil
}

func checkK8sRBACSelfMutationGuard(target k8sRBACTargetInfo, ctrl k8sRBACControllerInfo, id k8sRBACIdentity, spec k8sRBACSpec) error {
	if ctrl.Self || (target.Cluster == ctrl.Cluster && target.Instance == ctrl.Instance) {
		if len(spec.RemoveBindings) > 0 || spec.PruneManagedBinding {
			return fmt.Errorf("禁止控制节点 %s/%s 移除或收窄自身 ServiceAccount（%s/%s）的 RBAC 权限，防止集群失联；请选择同集群另一个高权限控制 Agent 执行", ctrl.Cluster, ctrl.Instance, id.Namespace, id.ServiceAccount)
		}
	}
	return nil
}

func managedRBACResourceName(saNamespace, saName string) string {
	raw := fmt.Sprintf("doops-rbac-%s-%s", saNamespace, saName)
	if len(raw) <= 63 && k8sRBACDNSLabelRe.MatchString(raw) {
		return raw
	}
	sum := sha256.Sum256([]byte(saNamespace + "/" + saName))
	prefix := raw
	if len(prefix) > 52 {
		prefix = strings.TrimRight(prefix[:52], "-")
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(sum[:4]))
}

func renderK8sRBACManifests(id k8sRBACIdentity, spec k8sRBACSpec, matrix []k8sRBACCustomRule) (string, []string, error) {
	if !k8sRBACDNSLabelRe.MatchString(id.Namespace) || !k8sRBACDNSLabelRe.MatchString(id.ServiceAccount) {
		return "", nil, fmt.Errorf("无法识别目标 Agent 合法的 ServiceAccount 身份（%s/%s）", id.Namespace, id.ServiceAccount)
	}
	policyRules := make([]k8sRBACPolicyRule, 0)
	for _, entry := range matrix {
		grp, ok := k8sRBACGroupIndex[entry.ResourceGroup]
		if !ok {
			continue
		}
		switch entry.Access {
		case "read":
			policyRules = append(policyRules, grp.ReadRules...)
		case "write":
			policyRules = append(policyRules, grp.WriteRules...)
		}
	}
	if len(policyRules) == 0 {
		return "", nil, fmt.Errorf("当前规则矩阵未生成任何有效 K8s RBAC PolicyRule")
	}

	resName := managedRBACResourceName(id.Namespace, id.ServiceAccount)
	var docs []string
	var objects []string

	for _, ns := range spec.Namespaces {
		var sb strings.Builder
		sb.WriteString("apiVersion: rbac.authorization.k8s.io/v1\n")
		sb.WriteString("kind: Role\n")
		sb.WriteString("metadata:\n")
		sb.WriteString(fmt.Sprintf("  name: %s\n", resName))
		sb.WriteString(fmt.Sprintf("  namespace: %s\n", ns))
		sb.WriteString("  labels:\n")
		sb.WriteString(fmt.Sprintf("    app.kubernetes.io/managed-by: %s\n", k8sRBACManagedByLabel))
		sb.WriteString(fmt.Sprintf("    doops.sh/target-sa-namespace: %s\n", id.Namespace))
		sb.WriteString(fmt.Sprintf("    doops.sh/target-sa-name: %s\n", id.ServiceAccount))
		sb.WriteString("rules:\n")
		for _, rule := range policyRules {
			sb.WriteString("  - apiGroups: [")
			for i, g := range rule.APIGroups {
				if i > 0 {
					sb.WriteString(", ")
				}
				sb.WriteString(fmt.Sprintf("%q", g))
			}
			sb.WriteString("]\n")
			sb.WriteString("    resources: [")
			for i, r := range rule.Resources {
				if i > 0 {
					sb.WriteString(", ")
				}
				sb.WriteString(fmt.Sprintf("%q", r))
			}
			sb.WriteString("]\n")
			sb.WriteString("    verbs: [")
			for i, v := range rule.Verbs {
				if i > 0 {
					sb.WriteString(", ")
				}
				sb.WriteString(fmt.Sprintf("%q", v))
			}
			sb.WriteString("]\n")
		}
		docs = append(docs, strings.TrimSpace(sb.String()))
		objects = append(objects, fmt.Sprintf("Role %s/%s", ns, resName))

		var rb strings.Builder
		rb.WriteString("apiVersion: rbac.authorization.k8s.io/v1\n")
		rb.WriteString("kind: RoleBinding\n")
		rb.WriteString("metadata:\n")
		rb.WriteString(fmt.Sprintf("  name: %s\n", resName))
		rb.WriteString(fmt.Sprintf("  namespace: %s\n", ns))
		rb.WriteString("  labels:\n")
		rb.WriteString(fmt.Sprintf("    app.kubernetes.io/managed-by: %s\n", k8sRBACManagedByLabel))
		rb.WriteString(fmt.Sprintf("    doops.sh/target-sa-namespace: %s\n", id.Namespace))
		rb.WriteString(fmt.Sprintf("    doops.sh/target-sa-name: %s\n", id.ServiceAccount))
		rb.WriteString("roleRef:\n")
		rb.WriteString("  apiGroup: rbac.authorization.k8s.io\n")
		rb.WriteString("  kind: Role\n")
		rb.WriteString(fmt.Sprintf("  name: %s\n", resName))
		rb.WriteString("subjects:\n")
		rb.WriteString("  - kind: ServiceAccount\n")
		rb.WriteString(fmt.Sprintf("    name: %s\n", id.ServiceAccount))
		rb.WriteString(fmt.Sprintf("    namespace: %s\n", id.Namespace))
		docs = append(docs, strings.TrimSpace(rb.String()))
		objects = append(objects, fmt.Sprintf("RoleBinding %s/%s", ns, resName))
	}

	if spec.AllowNodeMetrics {
		crbName := managedRBACResourceName("nodes", id.Namespace+"-"+id.ServiceAccount)
		crDoc := strings.Join([]string{
			"apiVersion: rbac.authorization.k8s.io/v1",
			"kind: ClusterRole",
			"metadata:",
			fmt.Sprintf("  name: %s", k8sRBACNodeStatsRole),
			"  labels:",
			fmt.Sprintf("    app.kubernetes.io/managed-by: %s", k8sRBACManagedByLabel),
			"rules:",
			`  - apiGroups: [""]`,
			`    resources: ["nodes", "nodes/stats", "nodes/proxy"]`,
			`    verbs: ["get", "list", "watch"]`,
		}, "\n")
		crbDoc := strings.Join([]string{
			"apiVersion: rbac.authorization.k8s.io/v1",
			"kind: ClusterRoleBinding",
			"metadata:",
			fmt.Sprintf("  name: %s", crbName),
			"  labels:",
			fmt.Sprintf("    app.kubernetes.io/managed-by: %s", k8sRBACManagedByLabel),
			fmt.Sprintf("    doops.sh/target-sa-namespace: %s", id.Namespace),
			fmt.Sprintf("    doops.sh/target-sa-name: %s", id.ServiceAccount),
			"roleRef:",
			"  apiGroup: rbac.authorization.k8s.io",
			"  kind: ClusterRole",
			fmt.Sprintf("  name: %s", k8sRBACNodeStatsRole),
			"subjects:",
			"  - kind: ServiceAccount",
			fmt.Sprintf("    name: %s", id.ServiceAccount),
			fmt.Sprintf("    namespace: %s", id.Namespace),
		}, "\n")
		docs = append(docs, crDoc, crbDoc)
		objects = append(objects, fmt.Sprintf("ClusterRole %s", k8sRBACNodeStatsRole), fmt.Sprintf("ClusterRoleBinding %s", crbName))
	}

	return strings.Join(docs, "\n---\n") + "\n", objects, nil
}

func buildK8sRBACDiff(inspected k8sRBACInspectResponse, spec k8sRBACSpec, matrix []k8sRBACCustomRule, managedObjects []string) (k8sRBACDiffSummary, []k8sRBACBindingRef, []string) {
	beforeNS := map[string]struct{}{}
	for _, ns := range inspected.ScopeSummary.Namespaces {
		beforeNS[ns] = struct{}{}
	}
	afterNS := map[string]struct{}{}
	for _, ns := range spec.Namespaces {
		afterNS[ns] = struct{}{}
	}

	added := make([]string, 0)
	kept := make([]string, 0)
	removed := make([]string, 0)
	for ns := range afterNS {
		if _, ok := beforeNS[ns]; ok {
			kept = append(kept, ns)
		} else {
			added = append(added, ns)
		}
	}
	for ns := range beforeNS {
		if _, ok := afterNS[ns]; !ok {
			removed = append(removed, ns)
		}
	}
	sort.Strings(added)
	sort.Strings(kept)
	sort.Strings(removed)

	explicitDelete := map[string]k8sRBACBindingRef{}
	for _, b := range spec.RemoveBindings {
		explicitDelete[b.Kind+":"+b.Namespace+":"+b.Name] = b
	}

	toDelete := make([]k8sRBACBindingRef, 0)
	seenDelete := map[string]struct{}{}
	addDelete := func(b k8sRBACBindingRef) {
		k := b.Kind + ":" + b.Namespace + ":" + b.Name
		if _, exists := seenDelete[k]; !exists {
			seenDelete[k] = struct{}{}
			toDelete = append(toDelete, b)
		}
	}

	// Prune DoOps-managed RoleBindings in removed namespaces (and managed node-stats CRB if AllowNodeMetrics turned off)
	if spec.PruneManagedBinding {
		for _, rb := range inspected.RoleBindings {
			if rb.ManagedByDoops {
				if _, stillWanted := afterNS[rb.Namespace]; !stillWanted {
					addDelete(rb)
				}
			}
		}
		if !spec.AllowNodeMetrics {
			for _, crb := range inspected.ClusterRoleBindings {
				if crb.ManagedByDoops && crb.RoleName == k8sRBACNodeStatsRole {
					addDelete(crb)
				}
			}
		}
	}

	broadLegacy := make([]k8sRBACBindingRef, 0)
	allExisting := make([]k8sRBACBindingRef, 0, len(inspected.ClusterRoleBindings)+len(inspected.RoleBindings))
	allExisting = append(allExisting, inspected.ClusterRoleBindings...)
	allExisting = append(allExisting, inspected.RoleBindings...)

	for _, existing := range allExisting {
		k := existing.Kind + ":" + existing.Namespace + ":" + existing.Name
		if _, requested := explicitDelete[k]; requested {
			addDelete(existing)
			continue
		}
		if existing.ManagedByDoops {
			continue
		}
		if existing.Kind == "ClusterRoleBinding" && existing.RoleName != k8sRBACNodeStatsRole {
			broadLegacy = append(broadLegacy, existing)
		} else if existing.Kind == "RoleBinding" {
			broadLegacy = append(broadLegacy, existing)
		}
	}

	var warnings []string
	if len(broadLegacy) > 0 {
		names := make([]string, 0, len(broadLegacy))
		for _, b := range broadLegacy {
			if b.Namespace != "" {
				names = append(names, fmt.Sprintf("%s/%s (%s)", b.Namespace, b.Name, b.RoleName))
			} else {
				names = append(names, fmt.Sprintf("%s (%s)", b.Name, b.RoleName))
			}
		}
		warnings = append(warnings, fmt.Sprintf("检测到历史/外部绑定（%s）未勾选移除。Kubernetes RBAC 采用权限并集生效，若目标是收窄权限，请在方案中勾选移除对应旧绑定。", strings.Join(names, "、")))
	}

	affectedUsers := make([]string, 0, len(inspected.AuthorizedUsers))
	for _, u := range inspected.AuthorizedUsers {
		if u.IsAdmin {
			affectedUsers = append(affectedUsers, u.Username+" (管理员)")
		} else {
			affectedUsers = append(affectedUsers, u.Username)
		}
	}

	return k8sRBACDiffSummary{
		AddedNamespaces:    added,
		RemovedNamespaces:  removed,
		KeptNamespaces:     kept,
		RuleMatrix:         matrix,
		ManagedObjects:     managedObjects,
		BindingsToRemove:   toDelete,
		BroadLegacyWarning: broadLegacy,
		AffectedUsers:      affectedUsers,
	}, toDelete, warnings
}

func computeK8sRBACPlanDigest(target k8sRBACTargetInfo, ctrl k8sRBACControllerInfo, id k8sRBACIdentity, spec k8sRBACSpec, manifestYAML string, deletions []k8sRBACBindingRef) string {
	canonical, _ := json.Marshal(struct {
		Target       string              `json:"target"`
		Controller   string              `json:"controller"`
		SA           string              `json:"sa"`
		Spec         k8sRBACSpec         `json:"spec"`
		ManifestYAML string              `json:"manifest_yaml"`
		Deletions    []k8sRBACBindingRef `json:"deletions"`
	}{
		Target:       target.Cluster + "/" + target.Instance,
		Controller:   ctrl.Cluster + "/" + ctrl.Instance,
		SA:           id.Namespace + "/" + id.ServiceAccount,
		Spec:         spec,
		ManifestYAML: manifestYAML,
		Deletions:    deletions,
	})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func (h *k8sRBACHandler) resolveTargetFromNL(message string) (string, string) {
	lower := strings.ToLower(message)
	online := h.hub.registry.List()
	for _, t := range online {
		full := strings.ToLower(t.Cluster + "/" + t.Instance)
		if strings.Contains(lower, full) {
			return t.Cluster, t.Instance
		}
	}
	var matches []GatewayTarget
	for _, t := range online {
		if t.Instance != "" && strings.Contains(lower, strings.ToLower(t.Instance)) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 1 {
		return matches[0].Cluster, matches[0].Instance
	}
	return "", ""
}

func (h *k8sRBACHandler) planFromNaturalLanguage(
	ctx context.Context,
	auth TokenAuth,
	message string,
	inspected k8sRBACInspectResponse,
) (intent string, spec k8sRBACSpec, explanation string, planner string, model string, err error) {
	tryAcceptLLM := func(llmIntent string, llmSpec k8sRBACSpec, llmExp, llmModel string, llmErr error) (bool, string, k8sRBACSpec, string, string) {
		if llmErr != nil {
			return false, "", k8sRBACSpec{}, "", ""
		}
		if llmIntent == "audit_only" {
			return true, llmIntent, llmSpec, llmExp, llmModel
		}
		if llmIntent == "mutate" {
			if _, _, valErr := normalizeAndValidateK8sRBACSpec(llmSpec); valErr == nil {
				return true, llmIntent, llmSpec, llmExp, llmModel
			}
		}
		return false, "", k8sRBACSpec{}, "", ""
	}

	// Try configured LLM first when available; fall back to deterministic parser if unavailable or malformed.
	if h.planNLModelFn != nil {
		llmIntent, llmSpec, llmExp, llmModel, llmErr := h.planNLModelFn(ctx, auth, message, inspected)
		if ok, i, s, e, m := tryAcceptLLM(llmIntent, llmSpec, llmExp, llmModel, llmErr); ok {
			return i, s, e, "llm", m, nil
		}
	} else if h.hub != nil && h.hub.runtimeStore != nil {
		resolved, _ := h.hub.runtimeStore.ResolveEffectiveModelProvider(auth.UserID, inspected.Target.Cluster, inspected.Target.Instance)
		if resolved == nil {
			resolved, _ = h.hub.runtimeStore.ResolveEffectiveModelProvider(auth.UserID, "", "")
		}
		if resolved != nil {
			llmIntent, llmSpec, llmExp, llmModel, llmErr := h.planNLWithModel(ctx, auth, message, inspected, resolved)
			if ok, i, s, e, m := tryAcceptLLM(llmIntent, llmSpec, llmExp, llmModel, llmErr); ok {
				return i, s, e, "llm", m, nil
			}
		}
	}
	// Deterministic fallback works offline and guarantees reliable parsing in tests & airgapped clusters.
	detIntent, detSpec, detExp := deterministicK8sRBACPlan(message, inspected)
	return detIntent, detSpec, detExp, "deterministic", "", nil
}

type nlK8sRBACModelOutput struct {
	Intent         string              `json:"intent"` // mutate | audit_only
	Explanation    string              `json:"explanation"`
	Preset         string              `json:"preset"`
	Namespaces     []string            `json:"namespaces"`
	CustomRules    []k8sRBACCustomRule `json:"custom_rules,omitempty"`
	AllowSecrets   *bool               `json:"allow_secrets,omitempty"`
	AllowPodExec   *bool               `json:"allow_pod_exec,omitempty"`
	AllowNodeStats bool                `json:"allow_node_metrics,omitempty"`
	ShrinkLegacy   bool                `json:"shrink_legacy_bindings,omitempty"`
}

func (h *k8sRBACHandler) planNLWithModel(
	ctx context.Context,
	auth TokenAuth,
	message string,
	inspected k8sRBACInspectResponse,
	resolved *ResolvedModelProvider,
) (string, k8sRBACSpec, string, string, error) {
	auditID, err := h.hub.runtimeStore.StartAudit(AuditEvent{
		Cluster:        inspected.Target.Cluster,
		Instance:       inspected.Target.Instance,
		CredentialID:   resolved.Resource.ID,
		VersionID:      resolved.Version.ID,
		GrantID:        resolved.Grant.ID,
		Action:         GatewayAction("admin:k8s_rbac:plan"),
		Session:        "k8s-rbac-planner",
		CommandSummary: summarizeTerminalAIQuestion("k8s-rbac", message),
	}.withAuth(auth))
	if err != nil {
		return "", k8sRBACSpec{}, "", "", fmt.Errorf("审计不可用，无法调用模型规划")
	}

	rawPayload, err := h.hub.runtimeStore.ResolveCredentialPayload(resolved.Resource.ID, resolved.Version.ID)
	if err != nil {
		_ = h.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "credential_decrypt_failed"})
		return "", k8sRBACSpec{}, "", "", err
	}
	defer clear(rawPayload)

	endpoint, err := resolveTerminalAIProviderEndpoint(rawPayload)
	if err != nil {
		_ = h.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: "model_provider_invalid"})
		return "", k8sRBACSpec{}, "", "", err
	}
	defer func() { endpoint.APIKey = "" }()

	systemPrompt := strings.Join([]string{
		"你是 DoOps 的 Kubernetes 原生 RBAC 权限治理规划器（只输出结构化 JSON，不输出 Markdown 代码块或任何额外解释）。",
		"根据管理员的自然语言诉求和当前目标 Agent 的真实 K8s RBAC 状态，输出合法 JSON：",
		`{"intent":"mutate|audit_only","explanation":"1-2句中文总结","preset":"readonly|app_ops|namespace_admin|custom","namespaces":["ns1"],"custom_rules":[{"resource_group":"workloads|pods_logs|pod_exec|network|configmaps|secrets|storage|jobs","access":"none|read|write"}],"allow_secrets":false,"allow_pod_exec":false,"allow_node_metrics":false,"shrink_legacy_bindings":true}`,
		"规则：",
		"1. 如果管理员只是询问“当前有哪些权限/能访问什么/有没有越权风险”，返回 intent=audit_only，并在 explanation 中准确回答。",
		"2. 否则返回 intent=mutate；namespaces 必须是合法 Kubernetes 命名空间名（优先选用集群现有命名空间，如未指定则沿用目标当前命名空间）。",
		"3. preset=readonly 表示只读排障；app_ops 表示应用运维（Deployment/Pod/日志/Service/Ingress/ConfigMap 可写，默认禁止 Secret 和 pods/exec）；namespace_admin 表示命名空间管理员；custom 需给出 custom_rules。",
		"4. 当管理员表达“收窄/限制/仅允许/禁止查看 Secret/取消高危权限”等收缩意图时，设 shrink_legacy_bindings=true。",
	}, "\n")

	ctxJSON, _ := json.Marshal(map[string]any{
		"target":                inspected.Target.Cluster + "/" + inspected.Target.Instance,
		"service_account":       inspected.Identity.Namespace + "/" + inspected.Identity.ServiceAccount,
		"current_summary":       inspected.ScopeSummary,
		"available_namespaces":  inspected.AvailableNamespaces,
		"cluster_role_bindings": inspected.ClusterRoleBindings,
		"role_bindings":         inspected.RoleBindings,
		"authorized_users":      inspected.AuthorizedUsers,
		"risks":                 inspected.Risks,
	})
	userPrompt := fmt.Sprintf("当前目标实时 K8s RBAC 状态：\n%s\n\n管理员诉求：\n%s", string(ctxJSON), message)

	callCtx, cancel := context.WithTimeout(ctx, terminalAIRequestTimeout)
	defer cancel()
	rawText, usage, _, errCode, errMsg := invokeGatewayModelPrompt(callCtx, endpoint, systemPrompt, userPrompt)
	if errCode != "" {
		_ = h.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Model: endpoint.FullModel, Error: errCode})
		return "", k8sRBACSpec{}, "", "", fmt.Errorf("%s: %s", errCode, errMsg)
	}

	cleaned := strings.TrimSpace(rawText)
	if idx := strings.Index(cleaned, "{"); idx >= 0 {
		if end := strings.LastIndex(cleaned, "}"); end > idx {
			cleaned = cleaned[idx : end+1]
		}
	}
	var parsed nlK8sRBACModelOutput
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		_ = h.hub.runtimeStore.FinishAudit(auditID, AuditFinish{Status: "error", Model: endpoint.FullModel, Error: "nl_json_parse_failed"})
		return "", k8sRBACSpec{}, "", "", err
	}
	_ = h.hub.runtimeStore.FinishAudit(auditID, AuditFinish{
		Status:       "success",
		Model:        endpoint.FullModel,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		TotalTokens:  usage.TotalTokens,
	})

	if parsed.Intent == "audit_only" {
		exp := strings.TrimSpace(parsed.Explanation)
		if exp == "" {
			exp = summarizeInspectAnswer(inspected)
		}
		return "audit_only", k8sRBACSpec{}, exp, endpoint.FullModel, nil
	}

	spec := k8sRBACSpec{
		Preset:              parsed.Preset,
		Namespaces:          parsed.Namespaces,
		CustomRules:         parsed.CustomRules,
		AllowSecrets:        parsed.AllowSecrets,
		AllowPodExec:        parsed.AllowPodExec,
		AllowNodeMetrics:    parsed.AllowNodeStats,
		PruneManagedBinding: true,
	}
	if len(spec.Namespaces) == 0 {
		if len(inspected.ScopeSummary.Namespaces) > 0 {
			spec.Namespaces = append([]string{}, inspected.ScopeSummary.Namespaces...)
		} else if inspected.Identity.Namespace != "" {
			spec.Namespaces = []string{inspected.Identity.Namespace}
		}
	}
	if parsed.ShrinkLegacy {
		spec.RemoveBindings = collectLegacyBindingsToShrink(inspected)
	}
	exp := strings.TrimSpace(parsed.Explanation)
	if exp == "" {
		exp = fmt.Sprintf("已按自然语言诉求生成目标 %s/%s 的 Kubernetes RBAC 变更方案，请核对命名空间与规则 Diff 后确认应用。", inspected.Target.Cluster, inspected.Target.Instance)
	}
	return "mutate", spec, exp, endpoint.FullModel, nil
}

func deterministicK8sRBACPlan(message string, inspected k8sRBACInspectResponse) (string, k8sRBACSpec, string) {
	lower := strings.ToLower(message)

	// Detect pure read-only audit/question intent (no mutation verbs).
	hasMutateVerb := containsAny(lower, "改为", "改成", "收窄", "限制", "缩小", "只允许", "仅允许", "禁止", "取消", "开通", "新增", "增加", "授权", "放开", "设置", "配置", "调整", "修改", "切换", "set", "restrict", "limit", "grant", "allow", "deny")
	hasAuditVerb := containsAny(lower, "查一下", "查询", "看看", "有哪些", "能访问", "什么权限", "越权", "评估", "审计", "check", "inspect", "what can")
	if hasAuditVerb && !hasMutateVerb {
		return "audit_only", k8sRBACSpec{}, summarizeInspectAnswer(inspected)
	}

	preset := "app_ops"
	if containsAny(lower, "只读", "readonly", "read-only", "仅查看", "只看", "view") && !containsAny(lower, "重启", "部署", "发布", "读写", "修改", "编辑", "edit", "write") {
		preset = "readonly"
	} else if containsAny(lower, "命名空间管理员", "namespace admin", "namespace_admin", "全权限") {
		preset = "namespace_admin"
	}

	var allowSecrets *bool
	if containsAny(lower, "禁止 secret", "禁 secret", "不要 secret", "不能看 secret", "禁止查看 secret", "不看 secret", "不含 secret", "无 secret", "禁止密钥", "不能看密钥", "no secret", "deny secret") {
		f := false
		allowSecrets = &f
	} else if containsAny(lower, "允许 secret", "可读 secret", "查看 secret", "读取 secret", "包含 secret", "allow secret") {
		t := true
		allowSecrets = &t
	}

	var allowExec *bool
	if containsAny(lower, "禁止 exec", "不能 exec", "禁止进容器", "禁止终端", "no exec") {
		f := false
		allowExec = &f
	} else if containsAny(lower, "允许 exec", "可 exec", "进入容器", "pods/exec", "allow exec") {
		t := true
		allowExec = &t
	}

	allowNodes := containsAny(lower, "节点", "nodes", "node stats", "水位")

	// Extract mentioned namespaces from available_namespaces first, then keep existing if none matched.
	matchedNS := make([]string, 0)
	seenNS := map[string]struct{}{}
	for _, ns := range inspected.AvailableNamespaces {
		if ns != "" && strings.Contains(lower, strings.ToLower(ns)) {
			if _, ok := seenNS[ns]; !ok {
				seenNS[ns] = struct{}{}
				matchedNS = append(matchedNS, ns)
			}
		}
	}
	if len(matchedNS) == 0 {
		if len(inspected.ScopeSummary.Namespaces) > 0 {
			matchedNS = append(matchedNS, inspected.ScopeSummary.Namespaces...)
		} else if inspected.Identity.Namespace != "" {
			matchedNS = append(matchedNS, inspected.Identity.Namespace)
		}
	}

	shrinkLegacy := containsAny(lower, "收窄", "限制", "缩小", "仅允许", "只允许", "禁止", "取消", "移除旧", "降权", "restrict", "shrink", "limit")
	var removeBindings []k8sRBACBindingRef
	if shrinkLegacy {
		removeBindings = collectLegacyBindingsToShrink(inspected)
	}

	spec := k8sRBACSpec{
		Preset:              preset,
		Namespaces:          matchedNS,
		AllowSecrets:        allowSecrets,
		AllowPodExec:        allowExec,
		AllowNodeMetrics:    allowNodes,
		PruneManagedBinding: true,
		RemoveBindings:      removeBindings,
	}
	presetLabels := map[string]string{
		"readonly":        "只读排障",
		"app_ops":         "应用运维（默认禁 Secret）",
		"namespace_admin": "命名空间管理",
	}
	exp := fmt.Sprintf("已按自然语言解析为「%s」策略，作用命名空间：%s%s。请核对预演结果与 YAML 清单后确认应用。",
		presetLabels[preset],
		strings.Join(matchedNS, "、"),
		func() string {
			if len(removeBindings) > 0 {
				return fmt.Sprintf("（同时移除 %d 条旧/宽泛绑定以完成真实收窄）", len(removeBindings))
			}
			return ""
		}(),
	)
	return "mutate", spec, exp
}

func collectLegacyBindingsToShrink(inspected k8sRBACInspectResponse) []k8sRBACBindingRef {
	out := make([]k8sRBACBindingRef, 0)
	for _, crb := range inspected.ClusterRoleBindings {
		if !crb.ManagedByDoops && crb.RoleName != k8sRBACNodeStatsRole {
			out = append(out, crb)
		}
	}
	for _, rb := range inspected.RoleBindings {
		if !rb.ManagedByDoops {
			out = append(out, rb)
		}
	}
	return out
}

func summarizeInspectAnswer(inspected k8sRBACInspectResponse) string {
	nsText := "无显式命名空间绑定"
	if inspected.ScopeSummary.IsClusterAdmin {
		nsText = "全部命名空间（cluster-admin）"
	} else if len(inspected.ScopeSummary.Namespaces) > 0 {
		nsText = strings.Join(inspected.ScopeSummary.Namespaces, "、")
	}
	users := make([]string, 0, len(inspected.AuthorizedUsers))
	for _, u := range inspected.AuthorizedUsers {
		users = append(users, u.Username)
	}
	userText := "暂无显式用户授权"
	if len(users) > 0 {
		userText = strings.Join(users, "、")
	}
	return fmt.Sprintf(
		"目标 %s/%s（SA: %s/%s）当前 K8s 权限范围为：%s；工作负载可写=%v，可读 Secret=%v，可 Pod Exec=%v；已授权用户：%s。",
		inspected.Target.Cluster, inspected.Target.Instance,
		inspected.Identity.Namespace, inspected.Identity.ServiceAccount,
		nsText, inspected.ScopeSummary.CanWriteWorkloads, inspected.ScopeSummary.CanReadSecrets, inspected.ScopeSummary.CanExecPods,
		userText,
	)
}

func (h *k8sRBACHandler) runKubectlApplyYAML(ctx context.Context, cluster, instance, manifestYAML string, dryRun bool) (string, error) {
	dryFlag := ""
	if dryRun {
		dryFlag = "--dry-run=server "
	}
	callCtx, cancel := context.WithTimeout(ctx, k8sRBACProbeTimeout)
	defer cancel()

	var (
		raw string
		err error
	)
	if h.runShellWithStdin != nil && (h.hub == nil || agentSupportsShellStdin(h.hub, cluster, instance)) {
		cmd := fmt.Sprintf("kubectl apply %s-f -", dryFlag)
		raw, err = h.runWithBusyRetry(callCtx, func() (string, error) {
			return h.runShellWithStdin(callCtx, cluster, instance, "k8s-rbac-apply", cmd, manifestYAML)
		})
	} else {
		b64 := base64.StdEncoding.EncodeToString([]byte(manifestYAML))
		cmd := fmt.Sprintf("printf '%%s' '%s' | base64 -d | kubectl apply %s-f -", b64, dryFlag)
		raw, err = h.runShellWithBusyRetry(callCtx, cluster, instance, "k8s-rbac-apply", cmd)
	}
	cleaned := strings.TrimSpace(stripShellCompletionSuffix(raw))
	if err != nil {
		return cleaned, err
	}
	return cleaned, nil
}

func (h *k8sRBACHandler) deleteK8sBinding(ctx context.Context, cluster, instance string, b k8sRBACBindingRef) error {
	var cmd string
	switch b.Kind {
	case "RoleBinding":
		cmd = fmt.Sprintf("kubectl -n %s delete rolebinding %s --ignore-not-found=true", b.Namespace, b.Name)
	case "ClusterRoleBinding":
		cmd = fmt.Sprintf("kubectl delete clusterrolebinding %s --ignore-not-found=true", b.Name)
	default:
		return fmt.Errorf("unsupported binding kind %q", b.Kind)
	}
	callCtx, cancel := context.WithTimeout(ctx, k8sRBACProbeTimeout)
	defer cancel()
	_, err := h.runShellWithBusyRetry(callCtx, cluster, instance, "k8s-rbac-prune", cmd)
	return err
}

func (h *k8sRBACHandler) verifyTargetK8sRBAC(ctx context.Context, cluster, instance string, spec k8sRBACSpec, matrix []k8sRBACCustomRule) []k8sRBACVerifyCheck {
	ruleByGroup := map[string]string{}
	for _, r := range matrix {
		ruleByGroup[r.ResourceGroup] = r.Access
	}
	type probeSpec struct {
		NS       string
		Resource string
		Verb     string
		Expected bool
	}
	probes := make([]probeSpec, 0)
	for _, ns := range spec.Namespaces {
		if len(probes) >= 12 {
			break
		}
		if acc := ruleByGroup["pods_logs"]; acc != "none" {
			probes = append(probes, probeSpec{NS: ns, Resource: "pods", Verb: "list", Expected: true})
		}
		if acc := ruleByGroup["workloads"]; acc == "write" {
			probes = append(probes, probeSpec{NS: ns, Resource: "deployments.apps", Verb: "patch", Expected: true})
		} else if acc == "read" {
			probes = append(probes, probeSpec{NS: ns, Resource: "deployments.apps", Verb: "get", Expected: true})
		}
		probes = append(probes, probeSpec{NS: ns, Resource: "secrets", Verb: "get", Expected: ruleByGroup["secrets"] != "none"})
		probes = append(probes, probeSpec{NS: ns, Resource: "pods/exec", Verb: "create", Expected: ruleByGroup["pod_exec"] == "write"})
	}
	if len(probes) == 0 {
		return nil
	}

	var lines []string
	lines = append(lines, "python3 - <<'PY'")
	lines = append(lines, "import json, subprocess")
	lines = append(lines, "probes = [")
	for _, p := range probes {
		lines = append(lines, fmt.Sprintf("  (%q, %q, %q, %v),", p.NS, p.Resource, p.Verb, pythonBool(p.Expected)))
	}
	lines = append(lines, "]")
	lines = append(lines, "out = []")
	lines = append(lines, "for ns, res, verb, exp in probes:")
	lines = append(lines, "  r = subprocess.run(['kubectl', 'auth', 'can-i', verb, res, '-n', ns], capture_output=True, text=True)")
	lines = append(lines, "  ans = (r.stdout or '').strip().lower() == 'yes'")
	lines = append(lines, "  out.append({'namespace': ns, 'resource': res, 'verb': verb, 'expected': exp, 'actual': ans, 'passed': ans == exp})")
	lines = append(lines, fmt.Sprintf("print(%q + json.dumps(out) + %q)", k8sRBACJSONStartMark, k8sRBACJSONEndMark))
	lines = append(lines, "PY")

	callCtx, cancel := context.WithTimeout(ctx, k8sRBACProbeTimeout)
	defer cancel()
	raw, err := h.runShellWithBusyRetry(callCtx, cluster, instance, "k8s-rbac-verify", strings.Join(lines, "\n"))
	if err != nil {
		return nil
	}
	checks, err := parseMarkedJSON[[]k8sRBACVerifyCheck](raw)
	if err != nil {
		return nil
	}
	return checks
}

func k8sRBACTargetProbeScript() string {
	return fmt.Sprintf(`python3 - <<'PY'
import json, os, subprocess

def run(args):
  try:
    r = subprocess.run(args, capture_output=True, text=True, timeout=10)
    return r.returncode, (r.stdout or "").strip(), (r.stderr or "").strip()
  except Exception as e:
    return 1, "", str(e)

def can_i(verb, res, ns=None):
  cmd = ["kubectl", "auth", "can-i", verb, res]
  if ns:
    cmd += ["-n", ns]
  _, out, _ = run(cmd)
  return out.strip().lower() == "yes"

rc, _, err = run(["kubectl", "version", "--client=true"])
if rc != 0:
  print(%q + json.dumps({"error": "kubectl 不可用: " + err}) + %q)
  raise SystemExit(0)

ns_file = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
ns = ""
if os.path.exists(ns_file):
  try:
    ns = open(ns_file).read().strip()
  except Exception:
    pass

whoami = ""
sa = ""
rc, out, _ = run(["kubectl", "auth", "whoami", "-o", "json"])
if rc == 0 and out:
  try:
    doc = json.loads(out)
    u = ((doc.get("status") or {}).get("userInfo") or {}).get("username") or ""
    whoami = u
    if u.startswith("system:serviceaccount:"):
      parts = u.split(":")
      if len(parts) >= 4:
        ns = ns or parts[2]
        sa = parts[3]
  except Exception:
    pass

pod_name = os.environ.get("HOSTNAME", "")
if not sa and ns and pod_name:
  rc, out, _ = run(["kubectl", "-n", ns, "get", "pod", pod_name, "-o", "jsonpath={.spec.serviceAccountName}"])
  if rc == 0 and out:
    sa = out.strip()
if not sa:
  sa = "default"

is_ca = can_i("*", "*")
can_rbac = is_ca or (can_i("create", "rolebindings.rbac.authorization.k8s.io", ns or None) and can_i("create", "roles.rbac.authorization.k8s.io", ns or None))
can_secrets = is_ca or can_i("get", "secrets", ns or None)
can_exec = is_ca or can_i("create", "pods/exec", ns or None)
can_write_wl = is_ca or can_i("patch", "deployments.apps", ns or None)
can_nodes = is_ca or can_i("list", "nodes")

namespaces = []
rc, out, _ = run(["kubectl", "get", "namespaces", "-o", "jsonpath={range .items[*]}{.metadata.name}{\"\\n\"}{end}"])
if rc == 0 and out:
  namespaces = sorted({line.strip() for line in out.splitlines() if line.strip()})
elif ns:
  namespaces = [ns]

res = {
  "service_account": sa,
  "namespace": ns,
  "pod_name": pod_name,
  "whoami": whoami,
  "is_cluster_admin": is_ca,
  "can_read_secrets": can_secrets,
  "can_exec_pods": can_exec,
  "can_write_workloads": can_write_wl,
  "can_manage_rbac": can_rbac,
  "can_read_nodes": can_nodes,
  "namespaces": namespaces,
  "error": ""
}
print(%q + json.dumps(res) + %q)
PY`, k8sRBACJSONStartMark, k8sRBACJSONEndMark, k8sRBACJSONStartMark, k8sRBACJSONEndMark)
}

func k8sRBACControllerProbeScript(saNS, saName string) string {
	return fmt.Sprintf(`python3 - <<'PY'
import json, os, subprocess

target_ns = %q
target_sa = %q
managed_label = %q

def run(args):
  try:
    r = subprocess.run(args, capture_output=True, text=True, timeout=15)
    return r.returncode, (r.stdout or "").strip(), (r.stderr or "").strip()
  except Exception as e:
    return 1, "", str(e)

def can_i(verb, res):
  _, out, _ = run(["kubectl", "auth", "can-i", verb, res])
  return out.strip().lower() == "yes"

can_manage = can_i("*", "*") or (can_i("create", "rolebindings.rbac.authorization.k8s.io") and can_i("create", "roles.rbac.authorization.k8s.io"))

avail_ns = []
rc, out, _ = run(["kubectl", "get", "namespaces", "-o", "jsonpath={range .items[*]}{.metadata.name}{\"\\n\"}{end}"])
if rc == 0 and out:
  avail_ns = sorted({line.strip() for line in out.splitlines() if line.strip()})

def subject_matches(subjects, default_ns):
  for s in (subjects or []):
    if s.get("kind") == "ServiceAccount" and s.get("name") == target_sa:
      sns = s.get("namespace") or default_ns
      if not target_ns or sns == target_ns:
        return True
  return False

crbs = []
rc, out, err1 = run(["kubectl", "get", "clusterrolebindings.rbac.authorization.k8s.io", "-o", "json"])
if rc == 0 and out:
  try:
    for item in (json.loads(out).get("items") or []):
      meta = item.get("metadata") or {}
      if subject_matches(item.get("subjects"), ""):
        labels = meta.get("labels") or {}
        rr = item.get("roleRef") or {}
        crbs.append({
          "kind": "ClusterRoleBinding",
          "name": meta.get("name", ""),
          "role_kind": rr.get("kind", ""),
          "role_name": rr.get("name", ""),
          "managed_by_doops": labels.get("app.kubernetes.io/managed-by") == managed_label
        })
  except Exception:
    pass

rbs = []
rc, out, err2 = run(["kubectl", "get", "rolebindings.rbac.authorization.k8s.io", "-A", "-o", "json"])
if rc == 0 and out:
  try:
    for item in (json.loads(out).get("items") or []):
      meta = item.get("metadata") or {}
      bns = meta.get("namespace", "")
      if subject_matches(item.get("subjects"), bns):
        labels = meta.get("labels") or {}
        rr = item.get("roleRef") or {}
        rbs.append({
          "kind": "RoleBinding",
          "namespace": bns,
          "name": meta.get("name", ""),
          "role_kind": rr.get("kind", ""),
          "role_name": rr.get("name", ""),
          "managed_by_doops": labels.get("app.kubernetes.io/managed-by") == managed_label
        })
  except Exception:
    pass

res = {
  "can_manage_rbac": can_manage,
  "available_namespaces": avail_ns,
  "cluster_role_bindings": crbs,
  "role_bindings": rbs,
  "error": ""
}
print(%q + json.dumps(res) + %q)
PY`, saNS, saName, k8sRBACManagedByLabel, k8sRBACJSONStartMark, k8sRBACJSONEndMark)
}

func parseMarkedJSON[T any](raw string) (T, error) {
	var zero T
	start := strings.Index(raw, k8sRBACJSONStartMark)
	if start < 0 {
		return zero, fmt.Errorf("未找到结构化输出标记")
	}
	rest := raw[start+len(k8sRBACJSONStartMark):]
	end := strings.Index(rest, k8sRBACJSONEndMark)
	if end < 0 {
		return zero, fmt.Errorf("结构化输出不完整")
	}
	payload := strings.TrimSpace(rest[:end])
	var out T
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		return zero, err
	}
	return out, nil
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func pythonBool(v bool) string {
	if v {
		return "True"
	}
	return "False"
}
