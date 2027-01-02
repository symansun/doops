package agentserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const CnbRepositoryHost = "cnb.cool"

const CnbRepositoryAPI = "https://api.cnb.cool/"

var RepositoryPathPattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)+$`)

var RepositoryCommitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

type RepositoryBranchRequest struct {
	Path         string `json:"path"`
	RepoID       string `json:"repo_id"`
	Branch       string `json:"branch"`
	Public       bool   `json:"public"`
	Namespace    string `json:"namespace"`
	CredentialID string `json:"credential_id"`
	GrantID      string `json:"grant_id"`
	VersionID    string `json:"version_id"`
}

type RepositoryBranchResult struct {
	Branches []string `json:"branches"`
	Default  string   `json:"default_branch"`
	Commit   string   `json:"commit,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func ValidRepositoryBranch(name string) bool {
	if !CatalogGitBranch(name) || CredentialScalarContainsInlineMaterial(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func handleRepositoryBranches(_ *Gateway, call ToolInvocation) {
	var args struct {
		Source RepositoryBranchRequest `json:"source"`
	}
	if json.Unmarshal(call.Args, &args) != nil {
		call.WriteJSON(buildToolErrorResponse(call.ReqID, "invalid_repository_request"))
		return
	}
	result, _ := json.Marshal(ReadRepositoryBranches(call.Ctx, args.Source))
	call.WriteJSON(BuildSuccessResponse(call.ReqID, string(result)))
}

func ReadRepositoryBranches(ctx context.Context, source RepositoryBranchRequest) RepositoryBranchResult {
	failed := RepositoryBranchResult{Error: "unavailable"}
	denied := RepositoryBranchResult{Error: "denied"}
	if !RepositoryPathPattern.MatchString(source.Path) || source.RepoID == "" || source.Branch != "" && !ValidRepositoryBranch(source.Branch) {
		return failed
	}
	var token string
	if !source.Public {
		if !ValidKubernetesCredentialName(source.Namespace) || source.CredentialID == "" || source.VersionID == "" || source.GrantID == "" {
			return denied
		}
		secret, err := inspectCredentialSecret(ctx, source.Namespace, CredentialSecretName(source.CredentialID, source.GrantID))
		defer clear(secret.Data)
		remote, valid := NormalizeRepositoryURL(secret.Data["url"])
		if err != nil || !valid || remote != "https://"+CnbRepositoryHost+"/"+source.Path || secret.SecretType != "Opaque" ||
			secret.CredentialID != source.CredentialID || secret.GrantID != source.GrantID || secret.VersionID != source.VersionID || secret.Data["password"] == "" {
			return denied
		}
		token = secret.Data["password"]
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(suffix string, dest any) (http.Header, string) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, CnbRepositoryAPI+source.Path+suffix, nil)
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
		return RepositoryBranchResult{Error: code}
	}
	if repo.ID != source.RepoID || repo.Path != source.Path {
		return RepositoryBranchResult{Error: "identity"}
	}
	result := RepositoryBranchResult{Branches: []string{}}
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
			return RepositoryBranchResult{Error: code}
		}
		if rows == nil {
			return failed
		}
		for _, row := range rows {
			if !ValidRepositoryBranch(row.Name) || seen[row.Name] || !RepositoryCommitPattern.MatchString(row.Commit.SHA) {
				return failed
			}
			if row.Name == source.Branch {
				return RepositoryBranchResult{Commit: row.Commit.SHA}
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
			return RepositoryBranchResult{Error: "deleted"}
		}
		if len(seen) > 0 {
			var head struct{ Name string }
			if _, code := get("/-/git/head", &head); code != "" {
				return RepositoryBranchResult{Error: code}
			}
			if !seen[head.Name] {
				return failed
			}
			result.Default = head.Name
		}
		return result
	}
}
