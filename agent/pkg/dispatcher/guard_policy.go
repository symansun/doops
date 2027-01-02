package dispatcher

import (
	"os"
	"sort"
	"strings"
)

// EnabledGuardsEnv optionally enables built-in guard rules on the Agent side
// (comma-separated rule IDs). DisabledGuardsEnv opts out of default-on built-in
// guard rules (comma-separated rule IDs).
const (
	EnabledGuardsEnv  = "DOOPS_ENABLED_GUARDS"
	DisabledGuardsEnv = "DOOPS_DISABLED_GUARDS"
)

const (
	// RuleDenyRmRootFilesystem guards against destructive root filesystem deletion (`rm -rf /`).
	RuleDenyRmRootFilesystem = "deny_rm_root_filesystem"
	// RuleDenyK8SSecretRead guards against exporting raw K8s Secret/token payloads via kubectl.
	RuleDenyK8SSecretRead = "deny_k8s_secret_read"
	// RuleDenyCredFileRead guards against reading well-known plaintext credential files (.pgpass, id_rsa, /etc/shadow, etc.).
	RuleDenyCredFileRead = "deny_credential_file_read"
	// RuleAgentSelfInstallConfirm guards against unconfirmed package installs inside the Agent container.
	RuleAgentSelfInstallConfirm = "agent_self_install_confirm"
	// RuleDenyK8SMutationReadOnly restricts kubectl/helm to read-only verbs (same as DOOPS_K8S_READONLY=1).
	RuleDenyK8SMutationReadOnly = "deny_k8s_mutation_in_readonly"
)

// GuardRuleMeta describes one administrator-toggleable built-in guard rule.
type GuardRuleMeta struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Description    string `json:"description"`
	Recommendation string `json:"recommendation"` // strongly_recommended | recommended | optional
	DefaultEnabled bool   `json:"default_enabled"`
	RiskNote       string `json:"risk_note,omitempty"`
}

var builtinGuardCatalog = []GuardRuleMeta{
	{
		ID:             RuleDenyRmRootFilesystem,
		Label:          "拦截删除根目录（rm -rf /）",
		Description:    "匹配并拦截针对根目录 `/` 或 `/*` 的递归强制删除命令（同时覆盖 argv 结构化解析与正则兜底）。",
		Recommendation: "strongly_recommended",
		DefaultEnabled: true,
		RiskNote:       "关闭后若执行 `rm -rf /` 将直接作用于目标节点文件系统，请仅在受控测试环境或确认有替代防护时关闭。",
	},
	{
		ID:             RuleDenyK8SSecretRead,
		Label:          "拦截导出 K8s Secret 明文与 Token",
		Description:    "拦截 `kubectl get secret -o yaml/json/jsonpath/go-template/template/custom-columns`、`kubectl --raw` 访问 `/secrets`/`/token`/`config`、`kubectl create token` 以及 `doops k8s` 读取 Secret；不影响 `get secrets`、`describe secret` 等元数据查看。",
		Recommendation: "recommended",
		DefaultEnabled: false,
		RiskNote:       "开启后将阻止通过 Shell 或 `doops k8s` 导出 K8s Secret 明文；跨服务复用凭据推荐走「凭据中心 → 导入 Secret」私有控制通道。",
	},
	{
		ID:             RuleDenyCredFileRead,
		Label:          "拦截读取本地明文凭据文件",
		Description:    "通过 POSIX Shell AST 拦截 Shell/SSH 读取 `.pgpass`/`.kbpass`/`.my.cnf`/`id_rsa`/`/etc/shadow`/`/.docker/config.json`/`/.kube/config` 等常见明文凭据文件及编码转储管道。",
		Recommendation: "recommended",
		DefaultEnabled: false,
		RiskNote:       "开启后将阻止通过 Shell/SSH 直接读取常见本地凭据文件；跨主机凭据管理推荐统一使用 DoOps 托管凭据中心。",
	},
	{
		ID:             RuleAgentSelfInstallConfirm,
		Label:          "拦截 Agent 容器内未确认软件安装",
		Description:    "拦截未获临时测试确认的 `apt`/`apk`/`yum`/`dnf`/`pip`/`npm`/`go install` 等容器本地安装命令。",
		Recommendation: "recommended",
		DefaultEnabled: false,
		RiskNote:       "关闭后允许直接在 Agent 容器内安装工具；请注意 Agent 升级重建时会清理容器本地写入的数据与软件包。",
	},
	{
		ID:             RuleDenyK8SMutationReadOnly,
		Label:          "全局 K8s / Helm 只读模式",
		Description:    "仅放行 `kubectl` 与 `helm` 的只读动词（等价于 `DOOPS_K8S_READONLY=1`），拦截 `apply`、`delete`、`scale`、`upgrade` 等变更操作。",
		Recommendation: "optional",
		DefaultEnabled: false,
		RiskNote:       "开启后将阻止所有日常 K8s/Helm 运维变更，仅建议在纯巡检或值班只读窗口按需开启。",
	},
}

var knownGuardIDs = func() map[string]bool {
	m := make(map[string]bool, len(builtinGuardCatalog))
	for _, item := range builtinGuardCatalog {
		m[item.ID] = true
	}
	return m
}()

// GuardCatalog returns a copy of all administrator-toggleable built-in guards.
func GuardCatalog() []GuardRuleMeta {
	out := make([]GuardRuleMeta, len(builtinGuardCatalog))
	copy(out, builtinGuardCatalog)
	return out
}

// IsKnownGuardID reports whether id is a valid built-in guard rule ID.
func IsKnownGuardID(id string) bool {
	return knownGuardIDs[strings.TrimSpace(id)]
}

// GuardPolicy maps built-in guard rule IDs to whether blocking is enabled.
// Missing entries default to false when queried directly on an empty policy;
// use DefaultGuardPolicy() or NormalizedGuardPolicy(...) to apply opt-out defaults.
type GuardPolicy map[string]bool

// Enabled reports whether a specific built-in guard rule is enabled.
func (p GuardPolicy) Enabled(id string) bool {
	if len(p) == 0 {
		return false
	}
	return p[id]
}

// DefaultGuardPolicy returns the default open baseline policy: only root
// filesystem deletion (`rm -rf /`) is enabled by default; all other built-in
// guards are opt-in via deployment env or console system switches.
func DefaultGuardPolicy() GuardPolicy {
	out := make(GuardPolicy, len(builtinGuardCatalog))
	for _, item := range builtinGuardCatalog {
		out[item.ID] = item.DefaultEnabled
	}
	return out
}

// NormalizedGuardPolicy returns a copy containing every known guard ID with
// explicit bool values. Missing keys inherit each rule's DefaultEnabled baseline
// so administrators can explicitly opt out via false.
func NormalizedGuardPolicy(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(builtinGuardCatalog))
	for _, item := range builtinGuardCatalog {
		if val, exists := in[item.ID]; exists {
			out[item.ID] = val
		} else {
			out[item.ID] = item.DefaultEnabled
		}
	}
	return out
}

// GuardPolicyFromEnv builds the Agent-local policy starting from the default
// opt-out baseline, applying DOOPS_ENABLED_GUARDS / DOOPS_K8S_READONLY /
// DOOPS_AGENT_SELF_INSTALL_GUARD opt-ins and DOOPS_DISABLED_GUARDS opt-outs.
func GuardPolicyFromEnv() GuardPolicy {
	p := DefaultGuardPolicy()
	if raw := strings.TrimSpace(os.Getenv(EnabledGuardsEnv)); raw != "" {
		for _, tok := range strings.Split(raw, ",") {
			id := strings.TrimSpace(tok)
			if knownGuardIDs[id] {
				p[id] = true
			}
		}
	}
	if isK8SReadOnlyMode() {
		p[RuleDenyK8SMutationReadOnly] = true
	}
	if isAgentSelfInstallGuardEnabled() {
		p[RuleAgentSelfInstallConfirm] = true
	}
	if raw := strings.TrimSpace(os.Getenv(DisabledGuardsEnv)); raw != "" {
		for _, tok := range strings.Split(raw, ",") {
			id := strings.TrimSpace(tok)
			if id == "all" || id == "*" {
				for known := range knownGuardIDs {
					p[known] = false
				}
				break
			}
			if knownGuardIDs[id] {
				p[id] = false
			}
		}
	}
	return p
}

// EnabledGuardIDs returns the sorted list of enabled guard rule IDs.
func (p GuardPolicy) EnabledIDs() []string {
	ids := make([]string, 0, len(p))
	for id, on := range p {
		if on && knownGuardIDs[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}
