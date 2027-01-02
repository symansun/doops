package server

import (
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/user/doops/protocol/api"
)

var (
	appLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	appProject  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	appService  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	appRevision = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	appPath     = regexp.MustCompile(`^[a-zA-Z0-9_./][a-zA-Z0-9_./-]*$`)
	appImage    = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*(:[0-9]+)?/)?([a-z0-9][a-z0-9_.-]*/)*[a-z0-9][a-z0-9_.-]*(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}|@sha256:[a-f0-9]{64})$`)
)

func appDNSName(s string) bool {
	if len(s) > 253 {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if len(part) > 63 || !appLabel.MatchString(part) {
			return false
		}
	}
	return true
}

func appAsset(s string) bool {
	u, err := url.Parse(s)
	return err == nil && strings.HasPrefix(s, "https://") && u.User == nil && appDNSName(u.Hostname()) &&
		!strings.ContainsAny(s, "?#%") && u.Path != "/" && !strings.Contains(u.Path, "..") &&
		appPath.MatchString(u.Path) && path.Clean(u.Path) == u.Path
}

// A plan supplies explicit facts to the existing apply path. Keep instructions,
// credential names, asset locations and proposed website domains out of audit summaries.
func prepareApplicationPlan(raw json.RawMessage) (json.RawMessage, string, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields["application_plan"] == nil {
		return raw, "", nil
	}
	invalid := errors.New("invalid application deployment plan")
	for key := range fields {
		switch key {
		case "session_id", "operation", "application_plan", "credential_refs":
		default:
			return nil, "", invalid
		}
	}
	var params api.AgentPromptParams
	data := fields["application_plan"]
	if len(data) > 64000 || json.Unmarshal(raw, &params) != nil || params.Operation != "apply" || validateSession(params.SessionID) != nil {
		return nil, "", invalid
	}
	p, ok := decodeApplicationFields(string(data))
	if !ok {
		return nil, "", invalid
	}
	for k := range p {
		switch k {
		case "runtime", "action", "namespace", "release", "chart", "values", "workload", "version", "revision", "directory", "domain":
		default:
			return nil, "", invalid
		}
	}
	rollback := p["action"] == "rollback"
	ns, workload, version := p["namespace"], p["workload"], p["version"]
	if (!rollback && p["action"] != "deploy") || (p["domain"] != "" && (!strings.Contains(p["domain"], ".") || !appDNSName(p["domain"]))) ||
		(version != "" && (!appImage.MatchString(version) || strings.HasSuffix(version, ":latest"))) {
		return nil, "", invalid
	}
	switch p["runtime"] {
	case "helm":
		if len(ns) > 63 || !appLabel.MatchString(ns) || len(p["release"]) > 53 || !appLabel.MatchString(p["release"]) || p["directory"] != "" ||
			(workload == "") != (version == "") || (workload != "" && !appDNSName(workload)) {
			return nil, "", invalid
		}
		if rollback {
			if !appRevision.MatchString(p["revision"]) || p["chart"] != "" || p["values"] != "" {
				return nil, "", invalid
			}
		} else if p["revision"] != "" || !appAsset(p["chart"]) || (p["values"] != "" && !appAsset(p["values"])) {
			return nil, "", invalid
		}
		params.Skill = "k8s"
		params.Instruction = "使用 k8s Skill，仅通过 mcp_doops_helm 对指定 release 执行一次 Helm 变更并等待就绪。deploy 使用 upgrade-install，values 是 value_files 中的单一远程地址，rollback 仅回滚到指定 revision。workload 是核验用的 Deployment，version 仅是期望镜像，不得猜测或覆盖 Chart 参数。"
	case "compose":
		dir := p["directory"]
		if !appProject.MatchString(ns) || !appService.MatchString(workload) || version == "" || !appPath.MatchString(dir) ||
			!path.IsAbs(dir) || dir == "/" || path.Clean(dir) != dir || strings.Contains(dir, "..") || p["release"] != "" || p["revision"] != "" || p["chart"] != "" || p["values"] != "" {
			return nil, "", invalid
		}
		params.Skill = "vm-deploy"
		params.Instruction = "使用 vm-deploy Skill。在当前目标核实已有 Compose 目录、项目 namespace 和服务 workload 一致。仅将该服务的镜像变更为 version（rollback 为指定旧镜像），保留原配置备份，校验配置，仅重建该服务，不更改依赖，检查运行状态。"
	default:
		return nil, "", invalid
	}
	delete(p, "domain")
	facts, _ := json.Marshal(p)
	params.Instruction += "仅限当前授权目标。事实不全或不符时停止并报告，不改网站、访问策略、DNS 或数据库。部署计划：" + string(facts)
	summary := "doops_agent_prompt operation=apply skill=" + params.Skill + " deployment=" + p["runtime"] + " action=" + p["action"] + " namespace=" + ns
	for _, key := range []string{"release", "workload", "version", "revision"} {
		if p[key] != "" {
			summary += " " + key + "=" + p[key]
		}
	}
	prepared, err := json.Marshal(params)
	return prepared, summary, err
}
