package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/protocol/api"
)

func TestRepositoryReportsHistory(t *testing.T) {
	fixture := monitorEngineFixture(t)
	inventoryTestAgent(t, fixture, "local")
	reader := fixture.user(t, "reader", ScopeGrant{Cluster: "dev", Instance: "local"})
	denied := fixture.user(t, "other", ScopeGrant{Cluster: "dev", Instance: "elsewhere"})
	created := fixture.http(t, fixture.admin, "POST", "/v1/assets/catalog", `{"op":"create","kind":"repository","name":"example","cluster":"dev","instance":"local","details":{"provider":"CNB","url":"https://cnb.invalid/lab/example","default_branch":"main","credential_ref":""}}`, 200)
	var repo struct{ ID string }
	if err := json.Unmarshal(created, &repo); err != nil || repo.ID == "" {
		t.Fatalf("create repository: %s", created)
	}
	started := time.Now().UnixMilli()
	commit := strings.Repeat("a", 40)
	for index := 0; index < 53; index++ {
		id, repository, branch, instance := fmt.Sprintf("run_history_%02d", index), repo.ID, "main", "local"
		switch index {
		case 0:
			branch = "release/previous"
		case 51:
			repository = "other"
		case 52:
			instance = "elsewhere"
		}
		version := repository + "@" + commit
		body, err := json.Marshal(map[string]any{
			"run_id": id, "repository_version": version, "repository_branch": branch, "commit": commit,
			"target": monitorTargetRef{Cluster: "dev", Instance: instance}, "delivery_complete": true,
			"source_run_id": "batch_" + id, "generated_at": "2026-12-13T00:00:00Z",
			"scope": map[string]string{"repo": repository, "branch": branch, "cluster": "dev", "instance": instance},
		})
		if err != nil {
			t.Fatal(err)
		}
		item := monitorRunItemRecord{RunID: id, Cluster: "dev", Instance: instance, Status: "pass", Evidence: map[string]any{},
			Checks: []api.MonitorInspectCheck{{ID: "report", Status: "pass"}}, ArtifactMarkdown: "report", ArtifactJSON: body}
		bindVersionArtifact(&item, version, branch)
		persistMonitorArtifactRun(t, fixture.store, id, started, item)
	}
	path := "/v1/monitor/runs/reports?cluster=dev&instance=local&repository_id=" + repo.ID
	fixture.http(t, denied, "GET", path, "", 403)
	for _, actor := range []CreatedToken{reader, fixture.admin} {
		var result struct{ Reports []struct{ ID, Branch string } }
		raw := fixture.http(t, actor, "GET", path, "", 200)
		if err := json.Unmarshal(raw, &result); err != nil || len(result.Reports) != 51 {
			t.Fatalf("expected 51 reports, got %d, err=%v", len(result.Reports), err)
		}
		for index, report := range result.Reports {
			if report.ID != fmt.Sprintf("run_history_%02d", 50-index) || (index == 50 && report.Branch != "release/previous") {
				t.Fatalf("unexpected report at %d: %+v", index, report)
			}
		}
	}
}
