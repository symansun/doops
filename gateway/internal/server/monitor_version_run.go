package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/user/doops/agent/pkg/agentserver"
	"github.com/user/doops/protocol/api"
)

const repositoryVersionKey = "REPOSITORY_VERSION"
const repositoryBranchKey = "REPOSITORY_BRANCH"

var repositoryVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,47}@[a-f0-9]{40}$`)

type activeVersionRun struct {
	run     monitorRunRecord
	target  monitorTargetRef
	version string
	branch  string
}

func authorizeRepository(w http.ResponseWriter, ctx context.Context, hub *GatewayHub, auth TokenAuth, target monitorTargetRef, repo string) *catalogRow {
	store := resolveResourceCatalogStore(hub)
	if store == nil {
		writeMonitorHTTPError(w, 503, "catalog_unavailable", "仓库目录不可用")
		return nil
	}
	rows, err := store.ListCatalogRows(ctx, auth, "repository", nil)
	if err != nil {
		writeMonitorHTTPError(w, 503, "catalog_unavailable", "仓库目录读取失败")
		return nil
	}
	for _, row := range rows {
		if row.ID == repo && target.Cluster != "" && target.Instance != "" && row.Cluster == target.Cluster && row.Instance == target.Instance &&
			(hub.monitorStore.UserIsPlatformAdmin(auth.UserID) || hub.monitorStore.UserCanUseTarget(auth.UserID, row.Cluster, row.Instance)) {
			return &row
		}
	}
	writeMonitorHTTPError(w, 403, "repository_unavailable", "仓库不存在或不属于当前授权目标")
	return nil
}

func authorizeVersion(w http.ResponseWriter, ctx context.Context, hub *GatewayHub, auth TokenAuth, target monitorTargetRef, version string) bool {
	id, _, _ := strings.Cut(version, "@")
	return authorizeRepository(w, ctx, hub, auth, target, id) != nil
}

func resolveVersionInput(w http.ResponseWriter, req *http.Request, hub *GatewayHub, plan monitorRunPlan, inputs map[string]any, skill platformSkillRecord) (string, bool) {
	value, present := inputs[repositoryVersionKey]
	if !present {
		return "", true
	}
	manifest := decodeStoredSkillUIManifest(skill.UIManifestJSON)
	selection, _ := value.(map[string]any)
	id, _ := selection["repository_id"].(string)
	branch, _ := selection["branch"].(string)
	if manifest == nil || len(manifest.UI.Inputs) != 1 || manifest.UI.Inputs[0].Type != "repository_version" || len(inputs) != 1 ||
		len(selection) != 2 || id == "" || !agentserver.ValidRepositoryBranch(branch) || plan.ScopeMode != "targets" || len(plan.Targets) != 1 || plan.ScheduleID != "" {
		writeMonitorHTTPError(w, 400, "invalid_repository_selection", "请选择一个授权目标、仓库和分支")
		return "", false
	}
	resolved, ok := repositoryBranches(w, req, hub, plan.Auth, plan.Targets[0], id, branch)
	if !ok {
		return "", false
	}
	inputs[repositoryVersionKey] = id + "@" + resolved.Commit
	return branch, true
}

func startVersionRun(w http.ResponseWriter, req *http.Request, hub *GatewayHub, plan monitorRunPlan) bool {
	version := plan.Inputs[repositoryVersionKey]
	if version == "" {
		return false
	}
	if plan.ScopeMode != "targets" || len(plan.Targets) != 1 || plan.Prompt != "" || plan.Command != "" || plan.ScheduleID != "" || len(plan.Skills) != 1 {
		writeMonitorHTTPError(w, 400, "invalid_version_scope", "仓库版本任务仅支持指定单个目标的手动执行")
		return true
	}
	target := plan.Targets[0]
	if !authorizeVersion(w, req.Context(), hub, plan.Auth, target, version) {
		return true
	}
	branch := plan.Inputs[repositoryBranchKey]
	key := "repository:" + tunnelKey(target.Cluster, target.Instance) + "/" + plan.Skills[0] + "/" + version + "/" + branch
	if _, busy := hub.monitorRunning.LoadOrStore(key, true); busy {
		writeMonitorHTTPError(w, 409, "version_running", "该仓库版本正在执行，请勿重复提交")
		return true
	}
	accepted := make(chan monitorRunRecord, 1)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), monitorScheduleRunTimeout)
	go func() {
		defer cancel()
		defer close(accepted)
		defer hub.monitorRunning.Delete(key)
		plan.Accepted = func(run monitorRunRecord) {
			hub.monitorRunning.Store("version:"+run.ID, activeVersionRun{run, target, version, branch})
			accepted <- run
		}
		run, _, err := hub.ExecuteMonitorRun(ctx, plan)
		hub.monitorRunning.Delete("version:" + run.ID)
		if err != nil {
			log.Printf("[gateway] repository monitor failed: run=%s err=%v", run.ID, err)
		}
	}()
	run, ok := <-accepted
	if !ok {
		writeMonitorHTTPError(w, 503, "run_unavailable", "任务受理失败，请检查审计和任务存储")
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]any{"run": run, "repository_version": version, "repository_branch": branch, "items": []monitorRunItemRecord{}})
	return true
}

func activeVersionIDs(hub *GatewayHub, cluster, instance string) []string {
	ids := make([]string, 0)
	hub.monitorRunning.Range(func(_, value any) bool {
		active, ok := value.(activeVersionRun)
		if ok && active.target.Cluster == cluster && active.target.Instance == instance {
			ids = append(ids, active.run.ID)
		}
		return true
	})
	return ids
}

func serveActiveVersionRun(w http.ResponseWriter, req *http.Request, hub *GatewayHub, auth TokenAuth, active activeVersionRun) {
	if !authorizeVersion(w, req.Context(), hub, auth, active.target, active.version) {
		return
	}
	if req.URL.Query().Has("version") {
		writeMonitorHTTPError(w, 409, "artifact_pending", "执行中，尚无可交付报告")
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]any{"run": active.run, "items": []monitorRunItemRecord{},
		"target": active.target, "repository_version": active.version, "repository_branch": active.branch})
}

func versionArtifactDigest(item monitorRunItemRecord) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(item.ArtifactMarkdown+"\x00"+string(item.ArtifactJSON))))
}

func bindVersionArtifact(item *monitorRunItemRecord, version, branch string) {
	var report struct {
		RunID    string           `json:"run_id"`
		Version  string           `json:"repository_version"`
		Branch   string           `json:"repository_branch"`
		Target   monitorTargetRef `json:"target"`
		Complete bool             `json:"delivery_complete"`
	}
	item.Evidence["repository_version"] = version
	item.Evidence["repository_branch"] = branch
	bound := json.Unmarshal(item.ArtifactJSON, &report) == nil && report.RunID == item.RunID && report.Version == version &&
		report.Branch == branch && branch != "" && report.Target.Cluster == item.Cluster && report.Target.Instance == item.Instance
	if !bound || !report.Complete || item.ArtifactMarkdown == "" || len(item.Checks) == 0 {
		detail := "报告批次、仓库版本或目标不匹配，禁止交付"
		if bound {
			detail = "报告不完整，禁止交付"
			if !report.Complete && len(item.Checks) == 1 && item.Checks[0].Status == "critical" && item.Checks[0].Detail != "" {
				detail = item.Checks[0].Detail
			}
		}
		item.Status, item.Reason = "error", "artifact_binding_failed"
		item.ArtifactMarkdown, item.ArtifactJSON, item.RawOutput = "", nil, ""
		item.Checks = []api.MonitorInspectCheck{{ID: "artifact.binding", Name: "报告交付", Status: "critical", Detail: detail}}
		item.Metrics = api.MonitorInspectMetrics{}
		return
	}
	item.Evidence["delivery_sha256"] = versionArtifactDigest(*item)
	item.Evidence["repository_id"], _, _ = strings.Cut(version, "@")
}

func serveRepositoryReports(w http.ResponseWriter, req *http.Request, hub *GatewayHub, auth TokenAuth, target monitorTargetRef, repoID string) {
	ctx := req.Context()
	if authorizeRepository(w, ctx, hub, auth, target, repoID) == nil {
		return
	}
	filter := monitorRunListFilter{Cluster: target.Cluster, Instance: target.Instance, RepositoryID: repoID, Limit: 50}
	reports := []map[string]string{}
	for {
		runs, err := hub.monitorStore.ListMonitorRunsFiltered(ctx, auth, filter)
		if err != nil {
			writeMonitorHTTPError(w, 503, "reports_unavailable", "仓库报告列表读取失败")
			return
		}
		for _, entry := range runs {
			if entry.Status != "success" && entry.Status != "warning" && entry.Status != "critical" {
				continue
			}
			run, items, err := hub.monitorStore.GetMonitorRunDetail(ctx, auth, entry.ID)
			if err != nil || run.ID != entry.ID || len(items) != 1 {
				writeMonitorHTTPError(w, 503, "report_unavailable", "仓库报告不可用，请检查访问权限")
				return
			}
			report := repositoryReportSummary(items[0], target, repoID, run.ID)
			if report == nil {
				writeMonitorHTTPError(w, 409, "report_mismatch", "报告归属或完整性校验失败")
				return
			}
			reports = append(reports, report)
		}
		if len(runs) < filter.Limit {
			break
		}
		filter.Before = &runs[len(runs)-1]
	}
	agentserver.WriteJSONHTTP(w, map[string]any{"reports": reports})
}

func repositoryReportSummary(item monitorRunItemRecord, target monitorTargetRef, repoID, runID string) map[string]string {
	var proof struct {
		Version   string `json:"repository_version"`
		Branch    string `json:"repository_branch"`
		RunID     string `json:"run_id"`
		Batch     string `json:"source_run_id"`
		Generated string `json:"generated_at"`
		Commit    string `json:"commit"`
		Scope     struct{ Cluster, Instance, Repo, Branch string }
		Complete  bool `json:"delivery_complete"`
	}
	if item.Cluster != target.Cluster || item.Instance != target.Instance || item.RunID != runID || item.ArtifactTruncated ||
		item.Evidence["repository_id"] != repoID || item.Evidence["delivery_sha256"] != versionArtifactDigest(item) ||
		json.Unmarshal(item.ArtifactJSON, &proof) != nil || !proof.Complete || proof.RunID != runID ||
		proof.Version != item.Evidence["repository_version"] || proof.Branch != item.Evidence["repository_branch"] ||
		proof.Batch == "" || proof.Generated == "" || proof.Scope.Repo != repoID || proof.Scope.Branch != proof.Branch ||
		proof.Scope.Cluster != target.Cluster || proof.Scope.Instance != target.Instance || proof.Version != repoID+"@"+proof.Commit {
		return nil
	}
	return map[string]string{"id": runID, "version": proof.Version, "branch": proof.Branch, "generated_at": proof.Generated, "batch": proof.Batch}
}

func serveVersionRun(w http.ResponseWriter, req *http.Request, hub *GatewayHub, auth TokenAuth, run monitorRunRecord, items []monitorRunItemRecord) bool {
	query := req.URL.Query()
	var version string
	if len(items) == 1 {
		version, _ = items[0].Evidence["repository_version"].(string)
	}
	if version == "" {
		if !query.Has("version") {
			return false
		}
		writeMonitorHTTPError(w, 409, "delivery_unavailable", "此任务没有可交付的报告")
		return true
	}
	item := items[0]
	if !authorizeVersion(w, req.Context(), hub, auth, monitorTargetRef{Cluster: item.Cluster, Instance: item.Instance}, version) {
		return true
	}
	if (query.Has("version") && (query.Get("version") != version || query.Get("branch") != item.Evidence["repository_branch"])) || item.RunID != run.ID || item.ArtifactTruncated ||
		((run.Status == "success" || run.Status == "warning" || run.Status == "critical") && item.Evidence["delivery_sha256"] != versionArtifactDigest(item)) ||
		(query.Has("version") && run.Status != "success" && run.Status != "warning" && run.Status != "critical") {
		writeMonitorHTTPError(w, 409, "delivery_mismatch", "任务未成功、版本不匹配或产物不完整，禁止下载")
		return true
	}
	return false
}
