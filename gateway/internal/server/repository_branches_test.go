package server

import (
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestRepositoryBranches(t *testing.T) {
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	const commit = "1111111111111111111111111111111111111111"
	source := agentserver.RepositoryBranchRequest{Path: "lab/group/project", RepoID: "42", Public: true}
	pages := 0
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || !strings.HasPrefix(req.URL.String(), agentserver.CnbRepositoryAPI+source.Path) || req.Header.Get("Authorization") != "" {
			t.Fatal("unexpected branch metadata request")
		}
		headers := make(http.Header)
		var body string
		switch req.URL.Path {
		case "/lab/group/project":
			body = `{"id":"42","path":"lab/group/project"}`
		case "/lab/group/project/-/git/branches":
			query := req.URL.Query()
			if query.Get("page_size") != "50" || query.Get("query") != source.Branch {
				t.Fatal("wrong branch query")
			}
			page, err := strconv.Atoi(query.Get("page"))
			if err != nil || page != pages+1 || page > 101 {
				t.Fatal("wrong branch page")
			}
			pages++
			headers.Set("X-Cnb-Total", "101")
			body = fmt.Sprintf(`[{"name":"release/%d","commit":{"sha":"%s"}}]`, page, commit)
		case "/lab/group/project/-/git/head":
			body = `{"name":"release/101"}`
		default:
			t.Fatal("unexpected metadata path")
		}
		return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	result := agentserver.ReadRepositoryBranches(t.Context(), source)
	if len(result.Branches) != 101 || result.Default != "release/101" || result.Commit != "" || result.Error != "" {
		t.Fatalf("incomplete branches: %+v", result)
	}
	pages = 0
	source.Branch = "release/101"
	if result := agentserver.ReadRepositoryBranches(t.Context(), source); result.Commit != commit || result.Error != "" {
		t.Fatalf("wrong head: %+v", result)
	}
	pages = 0
	source.Branch = "release/"
	if result := agentserver.ReadRepositoryBranches(t.Context(), source); result.Error != "unavailable" || pages != 0 {
		t.Fatalf("invalid branch accepted: %+v", result)
	}
	source.Branch = "release/0"
	if result := agentserver.ReadRepositoryBranches(t.Context(), source); result.Error != "deleted" || result.Commit != "" {
		t.Fatalf("similar branch accepted: %+v", result)
	}
	source.RepoID = "different"
	if result := agentserver.ReadRepositoryBranches(t.Context(), source); result.Error != "identity" {
		t.Fatalf("wrong repository accepted: %+v", result)
	}
	source.Public = false
	if result := agentserver.ReadRepositoryBranches(t.Context(), source); result.Error != "denied" {
		t.Fatalf("missing credential accepted: %+v", result)
	}
}

func TestRepositoryNoTarget(t *testing.T) {
	fixture := monitorEngineFixture(t)
	created := fixture.http(t, fixture.admin, "POST", "/v1/assets/catalog", `{"op":"create","kind":"repository","name":"unbound","details":{"url":"https://example.invalid/owner/project","provider":"CNB","default_branch":"stable","credential_ref":""}}`, 200)
	var row struct{ ID string }
	if err := json.Unmarshal(created, &row); err != nil || row.ID == "" {
		t.Fatalf("create repository: %s", created)
	}
	for _, route := range []string{"branches", "reports"} {
		fixture.http(t, fixture.admin, "GET", "/v1/monitor/runs/"+route+"?repository_id="+row.ID, "", http.StatusForbidden)
	}
}
