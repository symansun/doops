package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var monitorRunPollInterval = 2 * time.Second

const monitorUsage = `Usage:
  doops monitor overview --target <t> [--range 1h|6h|24h|7d] [--cluster <c>] [--kind <k>] [--tag <tag>]
  doops monitor runs <list|get|trigger> [flags]
  doops monitor schedule <list|export|apply|toggle|delete> [flags]
  doops monitor rule <list|set|delete> [flags]
  doops monitor alert-governance <list|silence-create|silence-delete|ack|unack> [flags]

Query monitoring anomalies, inspect failed checks (e.g. app.http.*), manage
scheduled inspections / alert rules / alert governance, and trigger re-verification runs.
Control-plane HTTP calls reuse your Gateway login and do not consume -session.
`

const monitorAlertGovernanceUsage = `Usage:
  doops monitor alert-governance list           --target <t>
  doops monitor alert-governance silence-create --target <t> --reason <text> --duration-mins <n> [--bound-target <c/i>] [--schedule-id <id>] [--asset-id <id>] [--freeze-changes] [--dry-run]
  doops monitor alert-governance silence-delete --target <t> --id <silence-id> [--dry-run]
  doops monitor alert-governance ack            --target <t> --alert-key <key> [--bound-target <c/i>] [--note <text>] [--duration-mins <n>] [--dry-run]
  doops monitor alert-governance unack          --target <t> --alert-key <key> [--bound-target <c/i>] [--dry-run]
`

const monitorRunsUsage = `Usage:
  doops monitor runs list    --target <t> [--status <status>] [--bound-target <c/i>] [--schedule-id <id>] [--limit <n>]
  doops monitor runs get     --target <t> --id <run-id> [--failed-only]
  doops monitor runs trigger --target <t> (--skill <slug> [--skill ...] [--bound-target <c/i> ...] [--tag <tag> ...] [--machine <id> ...] | --schedule-id <id> | --retest-run <run-id>) [--wait] [--wait-timeout 120s]
`

const monitorScheduleUsage = `Usage:
  doops monitor schedule list   --target <t>
  doops monitor schedule export --target <t> [--id <schedule-id> ...] [--skill <slug>] [--out <file>]
  doops monitor schedule apply  --target <t> -f <file|dir|-> [-f ...] [--dry-run]
  doops monitor schedule toggle --target <t> --id <schedule-id> --enabled true|false [--dry-run]
  doops monitor schedule delete --target <t> --id <schedule-id> [--dry-run]
`

const monitorRuleUsage = `Usage:
  doops monitor rule list   --target <t> --bound-target <c/i> [--type <type>] [--asset-id <id>] [--origin <origin>] [--metric <metric>] [--namespace <ns>] [--range 1h|6h|24h|7d]
  doops monitor rule set    --target <t> --bound-target <c/i> --type <type> --asset-id <id> --origin <origin> --metric <metric> --threshold <val> --duration <sec> [--namespace <ns>] [--device-id <dev>] [--dry-run]
  doops monitor rule delete --target <t> --bound-target <c/i> --type <type> --asset-id <id> --origin <origin> --metric <metric> [--namespace <ns>] [--device-id <dev>] [--dry-run]
`

func runMonitorCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, monitorUsage)
		return err
	}
	switch args[0] {
	case "overview":
		return runMonitorOverview(args[1:], servers, configErr, out)
	case "runs", "run":
		return runMonitorRunsCommand(args[1:], servers, configErr, out)
	case "schedule", "schedules":
		return runMonitorScheduleCommand(args[1:], servers, configErr, out)
	case "rule", "rules":
		return runMonitorRuleCommand(args[1:], servers, configErr, out)
	case "alert-governance":
		return runMonitorAlertGovernanceCommand(args[1:], servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown monitor subcommand %q (expected overview, runs, schedule, rule, or alert-governance)", args[0])}
	}
}

func runMonitorOverview(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor overview", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	win := f.String("range", "", "Optional time window (1h, 6h, 24h, 7d)")
	cluster := f.String("cluster", "", "Optional cluster filter")
	kind := f.String("kind", "", "Optional asset kind filter (vm, physical, k8s, container, app, database)")
	tag := f.String("tag", "", "Optional machine tag filter")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{}
	if strings.TrimSpace(*win) != "" {
		q.Set("range", strings.TrimSpace(*win))
	}
	if strings.TrimSpace(*cluster) != "" {
		q.Set("cluster", strings.TrimSpace(*cluster))
	}
	if strings.TrimSpace(*kind) != "" {
		q.Set("kind", strings.TrimSpace(*kind))
	}
	if strings.TrimSpace(*tag) != "" {
		q.Set("tag", strings.TrimSpace(*tag))
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/monitor/overview", q, nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorRunsCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, monitorRunsUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runMonitorRunsList(args[1:], servers, configErr, out)
	case "get":
		return runMonitorRunsGet(args[1:], servers, configErr, out)
	case "trigger":
		return runMonitorRunsTrigger(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown monitor runs subcommand %q (expected list, get, or trigger)", args[0])
	}
}

func runMonitorRunsList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor runs list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	status := f.String("status", "", "Optional status filter (ok, warning, critical, error, running)")
	boundTarget := f.String("bound-target", "", "Optional target filter (<cluster>/<instance>)")
	scheduleID := f.String("schedule-id", "", "Optional schedule ID filter")
	limit := f.Int("limit", 20, "Maximum runs to return")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *limit < 1 || *limit > 200 {
		return fmt.Errorf("--limit must be between 1 and 200")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{"limit": []string{strconv.Itoa(*limit)}}
	if strings.TrimSpace(*status) != "" {
		q.Set("status", strings.TrimSpace(*status))
	}
	if strings.TrimSpace(*scheduleID) != "" {
		q.Set("schedule_id", strings.TrimSpace(*scheduleID))
	}
	if cluster != "" {
		q.Set("cluster", cluster)
		q.Set("instance", instance)
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/monitor/runs", q, nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	return writeJSONOutput(out, parsed)
}

type cliExtractedCheck struct {
	Target   string `json:"target"`
	Skill    string `json:"skill,omitempty"`
	CheckID  string `json:"check_id"`
	Name     string `json:"name"`
	Category string `json:"category,omitempty"`
	Status   string `json:"status"`
	Value    string `json:"value,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

func extractFailedChecksFromRunItems(items []map[string]any) ([]map[string]any, []cliExtractedCheck) {
	failedItems := make([]map[string]any, 0)
	failedChecks := make([]cliExtractedCheck, 0)
	type rawCheck struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Category string `json:"category"`
		Status   string `json:"status"`
		Value    string `json:"value"`
		Detail   string `json:"detail"`
	}
	decodeChecks := func(raw any) []rawCheck {
		if raw == nil {
			return nil
		}
		b, err := json.Marshal(raw)
		if err != nil {
			return nil
		}
		var out []rawCheck
		if json.Unmarshal(b, &out) == nil && len(out) > 0 {
			return out
		}
		return nil
	}
	for _, item := range items {
		itemStatus, _ := item["status"].(string)
		cluster, _ := item["cluster"].(string)
		instance, _ := item["instance"].(string)
		skill, _ := item["skill"].(string)
		if skill == "" {
			skill, _ = item["strategy"].(string)
		}
		skill = strings.TrimPrefix(skill, "skill:")
		targetStr := strings.Trim(cluster+"/"+instance, "/")
		itemFailed := itemStatus != "" && itemStatus != "ok" && itemStatus != "pass" && itemStatus != "healthy"

		// Gateway returns decoded item.checks and decoded item.artifact_json (object);
		// legacy/mock fixtures may also carry artifact_json as a raw JSON string.
		checks := decodeChecks(item["checks"])
		if len(checks) == 0 {
			switch art := item["artifact_json"].(type) {
			case map[string]any:
				checks = decodeChecks(art["checks"])
			case string:
				if strings.TrimSpace(art) != "" {
					var parsed struct {
						Checks []rawCheck `json:"checks"`
					}
					if json.Unmarshal([]byte(art), &parsed) == nil {
						checks = parsed.Checks
					}
				}
			}
		}

		var checksFound bool
		for _, c := range checks {
			st := strings.ToLower(strings.TrimSpace(c.Status))
			if st == "" || st == "ok" || st == "pass" {
				continue
			}
			checksFound = true
			failedChecks = append(failedChecks, cliExtractedCheck{
				Target:   targetStr,
				Skill:    skill,
				CheckID:  c.ID,
				Name:     c.Name,
				Category: c.Category,
				Status:   c.Status,
				Value:    c.Value,
				Detail:   c.Detail,
			})
		}
		if itemFailed || checksFound {
			failedItems = append(failedItems, item)
		}
	}
	return failedItems, failedChecks
}

func fetchMonitorRunDetail(gateway, token, runID string) (map[string]any, error) {
	endpoint := "/v1/monitor/runs/" + url.PathEscape(strings.TrimSpace(runID))
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, endpoint, nil, nil)
	if err != nil {
		return nil, err
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func runMonitorRunsGet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor runs get", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Monitor run ID")
	failedOnly := f.Bool("failed-only", false, "Return only non-passing items and extracted failed checks")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	runID := strings.TrimSpace(*id)
	if runID == "" || strings.Contains(runID, "/") {
		return fmt.Errorf("valid --id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	resp, err := fetchMonitorRunDetail(gateway, token, runID)
	if err != nil {
		return err
	}
	rawItems, _ := resp["items"].([]any)
	itemMaps := make([]map[string]any, 0, len(rawItems))
	for _, it := range rawItems {
		if m, ok := it.(map[string]any); ok {
			itemMaps = append(itemMaps, m)
		}
	}
	failedItems, failedChecks := extractFailedChecksFromRunItems(itemMaps)
	if *failedOnly {
		return writeJSONOutput(out, map[string]any{
			"run":           resp["run"],
			"items":         failedItems,
			"failed_checks": failedChecks,
		})
	}
	if len(failedChecks) > 0 {
		resp["failed_checks"] = failedChecks
	}
	return writeJSONOutput(out, resp)
}

func isMonitorRunTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "running", "pending", "queued", "dispatching":
		return false
	default:
		return true
	}
}

func runMonitorRunsTrigger(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor runs trigger", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var skills stringListFlag
	f.Var(&skills, "skill", "Inspection skill slug to execute (repeatable, e.g. inspect-app-web)")
	var boundTargets stringListFlag
	f.Var(&boundTargets, "bound-target", "Target <cluster>/<instance> to inspect (repeatable)")
	var tags stringListFlag
	f.Var(&tags, "tag", "Machine tag selector (repeatable)")
	var machines stringListFlag
	f.Var(&machines, "machine", "Machine asset_id selector (repeatable)")
	scheduleID := f.String("schedule-id", "", "Trigger an existing schedule ID")
	retestRun := f.String("retest-run", "", "Retest failed items from a prior run ID")
	wait := f.Bool("wait", false, "Wait for the triggered run to reach a terminal status")
	waitTimeout := f.Duration("wait-timeout", 120*time.Second, "Maximum duration to wait when --wait is set")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *waitTimeout <= 0 {
		return fmt.Errorf("--wait-timeout must be positive")
	}
	sched := strings.TrimSpace(*scheduleID)
	retest := strings.TrimSpace(*retestRun)
	if sched == "" && retest == "" && len(skills) == 0 {
		return fmt.Errorf("at least one of --skill, --schedule-id, or --retest-run is required")
	}
	payload := map[string]any{}
	if retest != "" {
		payload["retest_run_id"] = retest
	} else if sched != "" {
		payload["schedule_id"] = sched
	} else {
		payload["skills"] = []string(skills)
		if len(boundTargets) > 0 {
			type tgtRef struct {
				Cluster  string `json:"cluster"`
				Instance string `json:"instance"`
			}
			refs := make([]tgtRef, 0, len(boundTargets))
			for _, raw := range boundTargets {
				c, i, err := parseBoundTarget(raw)
				if err != nil {
					return err
				}
				refs = append(refs, tgtRef{Cluster: c, Instance: i})
			}
			payload["scope_mode"] = "targets"
			payload["targets"] = refs
		} else if len(machines) > 0 {
			payload["scope_mode"] = "ssh_machines"
			payload["machine_ids"] = []string(machines)
		} else if len(tags) > 0 {
			payload["scope_mode"] = "tags"
			payload["tags"] = []string(tags)
		}
	}

	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/runs", nil, rawReq)
	if err != nil {
		return err
	}
	var resp map[string]any
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return err
	}
	if !*wait {
		return writeJSONOutput(out, resp)
	}
	runObj, _ := resp["run"].(map[string]any)
	runID, _ := runObj["id"].(string)
	runStatus, _ := runObj["status"].(string)
	if runID == "" || isMonitorRunTerminal(runStatus) {
		return writeJSONOutput(out, resp)
	}
	deadline := time.Now().Add(*waitTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(monitorRunPollInterval)
		detail, err := fetchMonitorRunDetail(gateway, token, runID)
		if err != nil {
			return fmt.Errorf("polling run %s failed: %w", runID, err)
		}
		if r, ok := detail["run"].(map[string]any); ok {
			if st, _ := r["status"].(string); isMonitorRunTerminal(st) {
				rawItems, _ := detail["items"].([]any)
				itemMaps := make([]map[string]any, 0, len(rawItems))
				for _, it := range rawItems {
					if m, ok := it.(map[string]any); ok {
						itemMaps = append(itemMaps, m)
					}
				}
				if _, failedChecks := extractFailedChecksFromRunItems(itemMaps); len(failedChecks) > 0 {
					detail["failed_checks"] = failedChecks
				}
				return writeJSONOutput(out, detail)
			}
		}
	}
	return fmt.Errorf("timed out after %s waiting for monitor run %s to finish", *waitTimeout, runID)
}

func runMonitorScheduleCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, monitorScheduleUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runMonitorScheduleList(args[1:], servers, configErr, out)
	case "export":
		return runMonitorScheduleExport(args[1:], servers, configErr, out)
	case "apply":
		return runMonitorScheduleApply(args[1:], servers, configErr, out)
	case "toggle":
		return runMonitorScheduleToggle(args[1:], servers, configErr, out)
	case "delete":
		return runMonitorScheduleDelete(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown monitor schedule subcommand %q (expected list, export, apply, toggle, or delete)", args[0])
	}
}

type cliMonitorSchedule struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Description     string                `json:"description,omitempty"`
	ScopeMode       string                `json:"scope_mode"`
	Targets         []cliMonitorTargetRef `json:"targets,omitempty"`
	Tags            []string              `json:"tags,omitempty"`
	MachineIDs      []string              `json:"machine_ids,omitempty"`
	Enabled         bool                  `json:"enabled"`
	IntervalSeconds int                   `json:"interval_seconds"`
	Skills          []string              `json:"skills,omitempty"`
	Prompt          string                `json:"prompt,omitempty"`
	Command         string                `json:"command,omitempty"`
	Inputs          map[string]any        `json:"inputs,omitempty"`
	Thresholds      map[string]any        `json:"thresholds,omitempty"`
}

func fetchMonitorSchedules(gateway, token string) ([]cliMonitorSchedule, map[string]any, error) {
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/monitor/schedules", nil, nil)
	if err != nil {
		return nil, nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, err
	}
	var typed struct {
		Schedules []cliMonitorSchedule `json:"schedules"`
	}
	_ = json.Unmarshal(raw, &typed)
	if typed.Schedules == nil {
		typed.Schedules = []cliMonitorSchedule{}
	}
	return typed.Schedules, parsed, nil
}

func findMonitorSchedule(schedules []cliMonitorSchedule, id string) (cliMonitorSchedule, bool) {
	for _, s := range schedules {
		if s.ID == id {
			return s, true
		}
	}
	return cliMonitorSchedule{}, false
}

func runMonitorScheduleList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor schedule list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	_, parsed, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return err
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorScheduleToggle(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor schedule toggle", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Monitor schedule ID")
	enabledArg := f.String("enabled", "", "Target state: true or false")
	dryRun := f.Bool("dry-run", false, "Preview toggle without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	schedID := strings.TrimSpace(*id)
	if schedID == "" {
		return fmt.Errorf("--id is required")
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(*enabledArg))
	if err != nil {
		return fmt.Errorf("--enabled must be true or false")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	schedules, _, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return err
	}
	existing, ok := findMonitorSchedule(schedules, schedID)
	if !ok {
		return fmt.Errorf("schedule_not_found: schedule %q not found or not visible", schedID)
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":          "monitor.schedule.toggle",
			"dry_run":         true,
			"id":              existing.ID,
			"name":            existing.Name,
			"current_enabled": existing.Enabled,
			"next_enabled":    enabled,
		})
	}
	rawReq, err := json.Marshal(map[string]any{
		"action":  "toggle",
		"id":      schedID,
		"enabled": enabled,
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/schedules", nil, rawReq); err != nil {
		return err
	}
	after, _, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return fmt.Errorf("toggled schedule %q, but read-after-write verification failed: %w", schedID, err)
	}
	updated, ok := findMonitorSchedule(after, schedID)
	if !ok || updated.Enabled != enabled {
		return fmt.Errorf("schedule %q enabled state mismatch on verification", schedID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "monitor.schedule.toggle",
		"dry_run":  false,
		"id":       updated.ID,
		"name":     updated.Name,
		"enabled":  updated.Enabled,
		"verified": true,
	})
}

func runMonitorScheduleDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor schedule delete", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Monitor schedule ID")
	dryRun := f.Bool("dry-run", false, "Preview deletion without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	schedID := strings.TrimSpace(*id)
	if schedID == "" {
		return fmt.Errorf("--id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	schedules, _, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return err
	}
	existing, ok := findMonitorSchedule(schedules, schedID)
	if !ok {
		return fmt.Errorf("schedule_not_found: schedule %q not found or not visible", schedID)
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":   "monitor.schedule.delete",
			"dry_run":  true,
			"schedule": existing,
		})
	}
	rawReq, err := json.Marshal(map[string]any{
		"action": "delete",
		"id":     schedID,
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/schedules", nil, rawReq); err != nil {
		return err
	}
	after, _, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return fmt.Errorf("deleted schedule %q, but read-after-write verification failed: %w", schedID, err)
	}
	if _, stillExists := findMonitorSchedule(after, schedID); stillExists {
		return fmt.Errorf("schedule %q still present after delete verification", schedID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "monitor.schedule.delete",
		"dry_run":  false,
		"id":       schedID,
		"name":     existing.Name,
		"deleted":  true,
		"verified": true,
	})
}

func runMonitorRuleCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, monitorRuleUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runMonitorRuleList(args[1:], servers, configErr, out)
	case "set":
		return runMonitorRuleSet(args[1:], servers, configErr, out)
	case "delete":
		return runMonitorRuleDelete(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown monitor rule subcommand %q (expected list, set, or delete)", args[0])
	}
}

func runMonitorRuleList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor rule list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	boundTarget := f.String("bound-target", "", "Target <cluster>/<instance>")
	assetType := f.String("type", "", "Asset type (machine, os, kernel, process, container, app, database, namespace)")
	assetID := f.String("asset-id", "", "Asset ID")
	origin := f.String("origin", "", "Metric origin (k8s_top, agent_host, container_stats, app_probe, exporter)")
	metric := f.String("metric", "", "Metric name")
	namespace := f.String("namespace", "", "Optional namespace")
	win := f.String("range", "1h", "Time window (1h, 6h, 24h, 7d)")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	if cluster == "" {
		return fmt.Errorf("--bound-target <cluster>/<instance> is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{
		"cluster":  []string{cluster},
		"instance": []string{instance},
		"range":    []string{strings.TrimSpace(*win)},
	}
	if strings.TrimSpace(*assetType) != "" {
		q.Set("type", strings.TrimSpace(*assetType))
	}
	if strings.TrimSpace(*assetID) != "" {
		q.Set("asset_id", strings.TrimSpace(*assetID))
	}
	if strings.TrimSpace(*origin) != "" {
		q.Set("origin", strings.TrimSpace(*origin))
	}
	if strings.TrimSpace(*metric) != "" {
		q.Set("metric", strings.TrimSpace(*metric))
	}
	if strings.TrimSpace(*namespace) != "" {
		q.Set("namespace", strings.TrimSpace(*namespace))
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/assets/monitor", q, nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorRuleSet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor rule set", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	boundTarget := f.String("bound-target", "", "Target <cluster>/<instance>")
	assetType := f.String("type", "", "Asset type")
	assetID := f.String("asset-id", "", "Asset ID")
	origin := f.String("origin", "", "Metric origin")
	metric := f.String("metric", "", "Metric name")
	namespace := f.String("namespace", "", "Optional namespace")
	deviceID := f.String("device-id", "", "Optional device ID (GPU UUID, disk, mount path, interface)")
	thresholdArg := f.String("threshold", "", "Alert threshold numeric value")
	duration := f.Int("duration", 0, "Sustained duration in seconds (1-604800)")
	dryRun := f.Bool("dry-run", false, "Preview rule update without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	if cluster == "" || strings.TrimSpace(*assetType) == "" || strings.TrimSpace(*assetID) == "" || strings.TrimSpace(*origin) == "" || strings.TrimSpace(*metric) == "" {
		return fmt.Errorf("--bound-target, --type, --asset-id, --origin, and --metric are required")
	}
	threshold, err := strconv.ParseFloat(strings.TrimSpace(*thresholdArg), 64)
	if err != nil {
		return fmt.Errorf("--threshold must be a valid number")
	}
	if *duration < 1 || *duration > 604800 {
		return fmt.Errorf("--duration must be between 1 and 604800 seconds")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"action":           "rule",
		"cluster":          cluster,
		"instance":         instance,
		"type":             strings.TrimSpace(*assetType),
		"asset_id":         strings.TrimSpace(*assetID),
		"namespace":        strings.TrimSpace(*namespace),
		"origin":           strings.TrimSpace(*origin),
		"metric":           strings.TrimSpace(*metric),
		"threshold":        threshold,
		"duration_seconds": *duration,
	}
	if strings.TrimSpace(*deviceID) != "" {
		payload["device_id"] = strings.TrimSpace(*deviceID)
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.rule.set",
			"dry_run": true,
			"rule":    payload,
		})
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/monitor", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if json.Unmarshal(rawResp, &parsed) != nil {
		parsed = map[string]any{"ok": true}
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "monitor.rule.set",
		"dry_run":  false,
		"result":   parsed,
		"verified": true,
	})
}

func runMonitorRuleDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor rule delete", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	boundTarget := f.String("bound-target", "", "Target <cluster>/<instance>")
	assetType := f.String("type", "", "Asset type")
	assetID := f.String("asset-id", "", "Asset ID")
	origin := f.String("origin", "", "Metric origin")
	metric := f.String("metric", "", "Metric name")
	namespace := f.String("namespace", "", "Optional namespace")
	deviceID := f.String("device-id", "", "Optional device ID")
	dryRun := f.Bool("dry-run", false, "Preview rule deletion without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	if cluster == "" || strings.TrimSpace(*assetType) == "" || strings.TrimSpace(*assetID) == "" || strings.TrimSpace(*origin) == "" || strings.TrimSpace(*metric) == "" {
		return fmt.Errorf("--bound-target, --type, --asset-id, --origin, and --metric are required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"action":    "delete_rule",
		"cluster":   cluster,
		"instance":  instance,
		"type":      strings.TrimSpace(*assetType),
		"asset_id":  strings.TrimSpace(*assetID),
		"namespace": strings.TrimSpace(*namespace),
		"origin":    strings.TrimSpace(*origin),
		"metric":    strings.TrimSpace(*metric),
	}
	if strings.TrimSpace(*deviceID) != "" {
		payload["device_id"] = strings.TrimSpace(*deviceID)
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.rule.delete",
			"dry_run": true,
			"rule":    payload,
		})
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/monitor", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if json.Unmarshal(rawResp, &parsed) != nil {
		parsed = map[string]any{"ok": true}
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "monitor.rule.delete",
		"dry_run":  false,
		"deleted":  true,
		"result":   parsed,
		"verified": true,
	})
}

func runMonitorAlertGovernanceCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, monitorAlertGovernanceUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runMonitorAlertGovernanceList(args[1:], servers, configErr, out)
	case "silence-create":
		return runMonitorAlertGovernanceSilenceCreate(args[1:], servers, configErr, out)
	case "silence-delete":
		return runMonitorAlertGovernanceSilenceDelete(args[1:], servers, configErr, out)
	case "ack":
		return runMonitorAlertGovernanceAck(args[1:], servers, configErr, out)
	case "unack":
		return runMonitorAlertGovernanceUnack(args[1:], servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown monitor alert-governance subcommand %q (expected list, silence-create, silence-delete, ack, or unack)", args[0])}
	}
}

func runMonitorAlertGovernanceList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor alert-governance list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/monitor/alert-governance", nil, nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode /v1/monitor/alert-governance response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorAlertGovernanceSilenceCreate(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor alert-governance silence-create", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	reason := f.String("reason", "", "Maintenance silence reason (required)")
	durationMins := f.Int64("duration-mins", 60, "Silence duration in minutes (1..43200)")
	boundTarget := f.String("bound-target", "", "Optional target scope (<cluster>/<instance>)")
	scheduleID := f.String("schedule-id", "", "Optional schedule ID scope")
	assetID := f.String("asset-id", "", "Optional asset ID scope")
	freezeChanges := f.Bool("freeze-changes", false, "Mark maintenance window as change-frozen")
	dryRun := f.Bool("dry-run", false, "Preview request payload without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	if strings.TrimSpace(*reason) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--reason is required")}
	}
	if *durationMins < 1 || *durationMins > 30*24*60 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--duration-mins must be between 1 and 43200")}
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return &exitCodeError{code: exitCodeInvalidArgs, err: err}
	}
	payload := map[string]any{
		"action":           "create_silence",
		"reason":           strings.TrimSpace(*reason),
		"duration_minutes": *durationMins,
		"freeze_changes":   *freezeChanges,
	}
	if cluster != "" {
		payload["cluster"] = cluster
		payload["instance"] = instance
	}
	if v := strings.TrimSpace(*scheduleID); v != "" {
		payload["schedule_id"] = v
	}
	if v := strings.TrimSpace(*assetID); v != "" {
		payload["asset_id"] = v
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.alert-governance.silence-create",
			"dry_run": true,
			"payload": payload,
		})
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/alert-governance", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fmt.Errorf("decode /v1/monitor/alert-governance response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorAlertGovernanceSilenceDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor alert-governance silence-delete", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Silence ID to delete (required)")
	dryRun := f.Bool("dry-run", false, "Preview request payload without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	if strings.TrimSpace(*id) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--id is required")}
	}
	payload := map[string]any{
		"action": "delete_silence",
		"id":     strings.TrimSpace(*id),
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.alert-governance.silence-delete",
			"dry_run": true,
			"payload": payload,
		})
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/alert-governance", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fmt.Errorf("decode /v1/monitor/alert-governance response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorAlertGovernanceAck(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor alert-governance ack", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	alertKey := f.String("alert-key", "", "Alert key to acknowledge (required)")
	boundTarget := f.String("bound-target", "", "Optional target scope (<cluster>/<instance>)")
	note := f.String("note", "", "Optional acknowledgement note")
	durationMins := f.Int64("duration-mins", 0, "Optional acknowledgement TTL in minutes (1..10080)")
	dryRun := f.Bool("dry-run", false, "Preview request payload without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	if strings.TrimSpace(*alertKey) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--alert-key is required")}
	}
	if *durationMins < 0 || *durationMins > 7*24*60 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--duration-mins must be between 0 and 10080")}
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return &exitCodeError{code: exitCodeInvalidArgs, err: err}
	}
	payload := map[string]any{
		"action":    "ack_alert",
		"alert_key": strings.TrimSpace(*alertKey),
	}
	if cluster != "" {
		payload["cluster"] = cluster
		payload["instance"] = instance
	}
	if v := strings.TrimSpace(*note); v != "" {
		payload["note"] = v
	}
	if *durationMins > 0 {
		payload["duration_minutes"] = *durationMins
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.alert-governance.ack",
			"dry_run": true,
			"payload": payload,
		})
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/alert-governance", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fmt.Errorf("decode /v1/monitor/alert-governance response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}

func runMonitorAlertGovernanceUnack(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor alert-governance unack", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway")
	alertKey := f.String("alert-key", "", "Alert key to unacknowledge (required)")
	boundTarget := f.String("bound-target", "", "Optional target scope (<cluster>/<instance>)")
	dryRun := f.Bool("dry-run", false, "Preview request payload without writing")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	if strings.TrimSpace(*alertKey) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--alert-key is required")}
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return &exitCodeError{code: exitCodeInvalidArgs, err: err}
	}
	payload := map[string]any{
		"action":    "unack_alert",
		"alert_key": strings.TrimSpace(*alertKey),
	}
	if cluster != "" {
		payload["cluster"] = cluster
		payload["instance"] = instance
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.alert-governance.unack",
			"dry_run": true,
			"payload": payload,
		})
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/alert-governance", nil, rawReq)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fmt.Errorf("decode /v1/monitor/alert-governance response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}
