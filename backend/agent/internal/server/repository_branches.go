package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const cnbRepositoryHost = "cnb.cool"
const cnbRepositoryAPI = "https://api.cnb.cool/"

var repositoryPathPattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)+$`)
var repositoryCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

type repositoryBranchRequest struct {
	Path         string `json:"path"`
	RepoID       string `json:"repo_id"`
	Branch       string `json:"branch"`
	Public       bool   `json:"public"`
	Namespace    string `json:"namespace"`
	CredentialID string `json:"credential_id"`
	GrantID      string `json:"grant_id"`
	VersionID    string `json:"version_id"`
}

type repositoryBranchResult struct {
	Branches []string `json:"branches"`
	Default  string   `json:"default_branch"`
	Commit   string   `json:"commit,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func validRepositoryBranch(name string) bool {
	if !catalogGitBranch(name) || credentialScalarContainsInlineMaterial(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func repositoryBranches(w http.ResponseWriter, req *http.Request, hub *GatewayHub, auth TokenAuth, target monitorTargetRef, id, branch string) (repositoryBranchResult, bool) {
	var result repositoryBranchResult
	row := authorizeRepository(w, req.Context(), hub, auth, target, id)
	if row == nil {
		return result, false
	}
	path, _ := row.Attributes["repo_path"].(string)
	repoID, _ := row.Attributes["repo_id"].(string)
	if row.Details["provider"] != "CNB" || !repositoryPathPattern.MatchString(path) || repoID == "" ||
		row.Attributes["external_id"] != "cnb:"+cnbRepositoryHost+":"+repoID || row.Details["url"] != "https://"+cnbRepositoryHost+"/"+path {
		writeMonitorHTTPError(w, 409, "repository_identity", "缺少可核对的 CNB 仓库身份或路径，请检查受管来源")
		return result, false
	}
	source := repositoryBranchRequest{Path: path, RepoID: repoID, Branch: branch}
	if ref := row.Details["credential_ref"]; ref != "" {
		if hub.credentialStore == nil {
			writeMonitorHTTPError(w, 503, "credential_unavailable", "仓库凭据服务不可用")
			return result, false
		}
		binding, err := hub.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{ActorID: auth.UserID, Credential: ref,
			Scope: CredentialGrantScope{Cluster: target.Cluster, Instance: target.Instance, Use: CredentialUseGitCheckout}})
		if err != nil || binding.Resource.Type != CredentialTypeGitToken || binding.Grant.Scope.Use != CredentialUseGitCheckout {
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
		if branch != "" && repositoryCommitPattern.MatchString(result.Commit) || branch == "" && result.Branches != nil && result.Commit == "" {
			return result, true
		}
		fallthrough
	default:
		writeMonitorHTTPError(w, 502, "branches_unavailable", "分支或默认分支读取失败，请检查仓库来源后刷新")
	}
	return result, false
}

func handleRepositoryBranches(_ *Gateway, call toolInvocation) {
	var args struct {
		Source repositoryBranchRequest `json:"source"`
	}
	if json.Unmarshal(call.args, &args) != nil {
		call.writeJSON(buildToolErrorResponse(call.reqID, "invalid_repository_request"))
		return
	}
	result, _ := json.Marshal(readRepositoryBranches(call.ctx, args.Source))
	call.writeJSON(buildSuccessResponse(call.reqID, string(result)))
}

func readRepositoryBranches(ctx context.Context, source repositoryBranchRequest) repositoryBranchResult {
	failed := repositoryBranchResult{Error: "unavailable"}
	denied := repositoryBranchResult{Error: "denied"}
	if !repositoryPathPattern.MatchString(source.Path) || source.RepoID == "" || source.Branch != "" && !validRepositoryBranch(source.Branch) {
		return failed
	}
	var token string
	if !source.Public {
		if !validKubernetesCredentialName(source.Namespace) || source.CredentialID == "" || source.VersionID == "" || source.GrantID == "" {
			return denied
		}
		secret, err := inspectCredentialSecret(ctx, source.Namespace, credentialSecretName(source.CredentialID, source.GrantID))
		defer clear(secret.Data)
		remote, valid := normalizeRepositoryURL(secret.Data["url"])
		if err != nil || !valid || remote != "https://"+cnbRepositoryHost+"/"+source.Path || secret.SecretType != "Opaque" ||
			secret.CredentialID != source.CredentialID || secret.GrantID != source.GrantID || secret.VersionID != source.VersionID || secret.Data["password"] == "" {
			return denied
		}
		token = secret.Data["password"]
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(suffix string, dest any) (http.Header, string) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, cnbRepositoryAPI+source.Path+suffix, nil)
		if err != nil {
			return nil, "unavailable"
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Cache-Control", "no-cache")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, "unavailable"
		}
		defer response.Body.Close()
		if response.StatusCode == 401 || response.StatusCode == 403 {
			return nil, "denied"
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if response.StatusCode != 200 || err != nil || len(body) == 1<<20 || json.Unmarshal(body, dest) != nil {
			return nil, "unavailable"
		}
		return response.Header, ""
	}
	var repo struct{ ID, Path string }
	if _, code := get("", &repo); code != "" {
		return repositoryBranchResult{Error: code}
	}
	if repo.ID != source.RepoID || repo.Path != source.Path {
		return repositoryBranchResult{Error: "identity"}
	}
	result := repositoryBranchResult{Branches: []string{}}
	seen := map[string]bool{}
	for page := 1; ; page++ {
		params := url.Values{"page": {strconv.Itoa(page)}, "page_size": {"50"}}
		if source.Branch != "" {
			params.Set("query", source.Branch)
		}
		var rows []struct {
			Name   string
			Commit struct{ SHA string }
		}
		headers, code := get("/-/git/branches?"+params.Encode(), &rows)
		if code != "" {
			return repositoryBranchResult{Error: code}
		}
		if rows == nil {
			return failed
		}
		for _, row := range rows {
			if !validRepositoryBranch(row.Name) || seen[row.Name] || !repositoryCommitPattern.MatchString(row.Commit.SHA) {
				return failed
			}
			if row.Name == source.Branch {
				return repositoryBranchResult{Commit: row.Commit.SHA}
			}
			seen[row.Name] = true
			result.Branches = append(result.Branches, row.Name)
		}
		if total := headers.Get("X-Cnb-Total"); total != "" {
			count, err := strconv.Atoi(total)
			if err != nil || count < len(seen) || count > len(seen) && len(rows) == 0 {
				return failed
			}
			if count > len(seen) {
				continue
			}
		} else if len(rows) == 50 {
			continue
		}
		if source.Branch != "" {
			return repositoryBranchResult{Error: "deleted"}
		}
		if len(seen) > 0 {
			var head struct{ Name string }
			if _, code := get("/-/git/head", &head); code != "" {
				return repositoryBranchResult{Error: code}
			}
			if !seen[head.Name] {
				return failed
			}
			result.Default = head.Name
		}
		return result
	}
}
