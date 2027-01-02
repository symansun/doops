package server

import (
	"context"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"time"
)

func repositoryBranches(w http.ResponseWriter, req *http.Request, hub *GatewayHub, auth TokenAuth, target monitorTargetRef, id, branch string) (agentserver.RepositoryBranchResult, bool) {
	var result agentserver.RepositoryBranchResult
	row := authorizeRepository(w, req.Context(), hub, auth, target, id)
	if row == nil {
		return result, false
	}
	path, _ := row.Attributes["repo_path"].(string)
	repoID, _ := row.Attributes["repo_id"].(string)
	if row.Details["provider"] != "CNB" || !agentserver.RepositoryPathPattern.MatchString(path) || repoID == "" ||
		row.Attributes["external_id"] != "cnb:"+agentserver.CnbRepositoryHost+":"+repoID || row.Details["url"] != "https://"+agentserver.CnbRepositoryHost+"/"+path {
		writeMonitorHTTPError(w, 409, "repository_identity", "缺少可核对的 CNB 仓库身份或路径，请检查受管来源")
		return result, false
	}
	source := agentserver.RepositoryBranchRequest{Path: path, RepoID: repoID, Branch: branch}
	if ref := row.Details["credential_ref"]; ref != "" {
		if hub.credentialStore == nil {
			writeMonitorHTTPError(w, 503, "credential_unavailable", "仓库凭据服务不可用")
			return result, false
		}
		binding, err := hub.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{ActorID: auth.UserID, Credential: ref,
			Scope: agentserver.CredentialGrantScope{Cluster: target.Cluster, Instance: target.Instance, Use: agentserver.CredentialUseGitCheckout}})
		if err != nil || binding.Resource.Type != agentserver.CredentialTypeGitToken || binding.Grant.Scope.Use != agentserver.CredentialUseGitCheckout {
			writeMonitorHTTPError(w, 403, "repository_grant", "当前目标没有可用的仓库 Git 读取授权，请联系管理员检查绑定")
			return result, false
		}
		source.Namespace, source.CredentialID = binding.Grant.Scope.Namespace, binding.Resource.ID
		source.GrantID, source.VersionID = binding.Grant.ID, binding.Version.ID
	} else if row.Attributes["visibility"] == "public" {
		source.Public = true
	} else {
		writeMonitorHTTPError(w, 403, "repository_credential_missing", "仓库未绑定分支读取凭据，请联系管理员在仓库资产中绑定已授权的 Git 凭据")
		return result, false
	}
	ctx, cancel := context.WithTimeout(contextWithInternalAuditAuth(req.Context(), auth), 20*time.Second)
	defer cancel()
	text, err := hub.RunInternalToolCall(ctx, target.Cluster, target.Instance, "doops_repository_branches", map[string]any{"session_id": "repository-branches", "source": source})
	if err != nil || json.Unmarshal([]byte(text), &result) != nil {
		writeMonitorHTTPError(w, 503, "branch_agent_unavailable", "目标 Agent 未能查询仓库分支，请检查连接和宿主版本")
		return result, false
	}
	switch result.Error {
	case "denied":
		writeMonitorHTTPError(w, 403, "branch_forbidden", "无权读取仓库分支，请检查该仓库的 Git 凭据、地址和 CNB 只读权限")
	case "identity":
		writeMonitorHTTPError(w, 409, "repository_changed", "仓库身份已变化，请重新同步后再选择")
	case "deleted":
		writeMonitorHTTPError(w, 409, "branch_deleted", "所选分支已删除或没有提交，请刷新分支后重新选择")
	case "":
		if branch != "" && agentserver.RepositoryCommitPattern.MatchString(result.Commit) || branch == "" && result.Branches != nil && result.Commit == "" {
			return result, true
		}
		fallthrough
	default:
		writeMonitorHTTPError(w, 502, "branches_unavailable", "分支或默认分支读取失败，请检查仓库来源后刷新")
	}
	return result, false
}
