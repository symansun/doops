package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
)

const skillUsage = `Usage:
  doops skill list --target <t> [--runnable] [--source all|synced|image] [--scope system|user|all] [--category <cat>] [--json]
  doops -session <s> skill run --target <t> --skill <slug> --script <scripts/...> \
    [--session <s>] [--apply] [--credential KEY=credName]... [--env KEY=VAL]... [--timeout <sec>] [--json] [-- <args...>]

Subcommands:
  list  Discover synced and image-builtin Skills available on the target Agent,
        including runnable scripts (* denotes apply-only), MCP tools, and triggers.
  run   Execute a synced Skill script on the target Agent with optional managed
        opaqueSecret/database credentials injected as 0600 DOOPS_CRED_FILE_<KEY> files
        for that single invocation only (no shell interpolation, shredded on exit).
        Pass --apply when invoking mutating/apply-only skill scripts.
        -session is optional; one is generated and printed to stderr when omitted.
`

type kvFlagList struct {
	items []string
}

func (k *kvFlagList) String() string {
	return strings.Join(k.items, ",")
}

func (k *kvFlagList) Set(v string) error {
	if !strings.Contains(v, "=") {
		return fmt.Errorf("expected KEY=VALUE, got %q", v)
	}
	k.items = append(k.items, v)
	return nil
}

type cliSkillRunResponse struct {
	OK                 bool   `json:"ok"`
	Skill              string `json:"skill"`
	Script             string `json:"script"`
	ExitCode           int    `json:"exit_code"`
	DurationMs         int64  `json:"duration_ms"`
	RedactedSecretHits int    `json:"redacted_secret_hits,omitempty"`
	Truncated          bool   `json:"truncated,omitempty"`
	Stdout             string `json:"stdout"`
	Stderr             string `json:"stderr,omitempty"`
}

func runSkillCommand(args []string, sessionID string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, skillUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runSkillListCommand(args[1:], servers, configErr, out)
	case "run":
		return runSkillRunCommand(args[1:], sessionID, servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown skill subcommand %q (expected list or run)", args[0])}
	}
}

type cliSkillScriptInfo struct {
	Path      string `json:"path"`
	ApplyOnly bool   `json:"apply_only,omitempty"`
}

type cliTargetSkillView struct {
	Slug          string               `json:"slug"`
	Name          string               `json:"name"`
	Description   string               `json:"description,omitempty"`
	Source        string               `json:"source"`
	Scope         string               `json:"scope,omitempty"`
	Category      string               `json:"category,omitempty"`
	Access        string               `json:"access,omitempty"`
	SyncedOnAgent bool                 `json:"synced_on_agent"`
	ScriptsProbed bool                 `json:"scripts_probed"`
	Scripts       []cliSkillScriptInfo `json:"scripts"`
	MCPTools      []string             `json:"mcp_tools,omitempty"`
	Triggers      []string             `json:"triggers"`
}

type cliSkillsListAPIResponse struct {
	TargetSkills *[]cliTargetSkillView `json:"target_skills"`
	Skills       []struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Scope       string `json:"scope"`
		Category    string `json:"category"`
		Entrypoint  string `json:"entrypoint"`
		Enabled     bool   `json:"enabled"`
	} `json:"skills"`
	AgentSkills []struct {
		Slug        string               `json:"slug"`
		Name        string               `json:"name"`
		Description string               `json:"description"`
		Source      string               `json:"source"`
		Scripts     []cliSkillScriptInfo `json:"scripts"`
	} `json:"agent_skills"`
	AgentError string `json:"agent_error,omitempty"`
}

func runSkillListCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("skill list", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
	runnable := f.Bool("runnable", false, "Only show Skills with runnable scripts")
	sourceFilter := f.String("source", "all", "Filter by source: all, synced, or image")
	scopeFilter := f.String("scope", "all", "Filter by scope: system, user, or all")
	categoryFilter := f.String("category", "", "Optional category filter")
	jsonOut := f.Bool("json", false, "Print structured JSON output")

	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if f.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unexpected positional arguments")}
	}
	if strings.TrimSpace(*target) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--target is required")}
	}
	src := strings.ToLower(strings.TrimSpace(*sourceFilter))
	if src != "all" && src != "synced" && src != "image" && src != "platform" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--source must be all, synced, or image")}
	}
	scp := strings.ToLower(strings.TrimSpace(*scopeFilter))
	if scp != "all" && scp != "system" && scp != "user" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--scope must be system, user, or all")}
	}
	cat := strings.TrimSpace(*categoryFilter)

	gateway, token, cluster, instance, err := resolveCredentialListTarget(*target, servers, configErr)
	if err != nil {
		return err
	}
	targetKey := cluster + "/" + instance
	q := url.Values{"target": []string{targetKey}}
	if scp != "all" {
		q.Set("scope", scp)
	}
	if cat != "" {
		q.Set("category", cat)
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/skills", q, nil)
	if err != nil {
		return err
	}
	var parsed cliSkillsListAPIResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("failed to parse /v1/skills response: %w", err)
	}

	var items []cliTargetSkillView
	usedFallback := false
	if parsed.TargetSkills != nil {
		items = *parsed.TargetSkills
	} else {
		usedFallback = true
		fmt.Fprintln(os.Stderr, "warning: Gateway did not return target_skills[]; falling back to legacy skills + agent_skills (upgrade Gateway for full script/MCP metadata)")
		bySlug := make(map[string]cliTargetSkillView)
		for _, s := range parsed.Skills {
			slug := strings.ToLower(strings.TrimSpace(s.Slug))
			if slug == "" {
				continue
			}
			v := cliTargetSkillView{
				Slug:        slug,
				Name:        s.Name,
				Description: s.Description,
				Source:      "platform",
				Scope:       s.Scope,
				Category:    s.Category,
				Scripts:     []cliSkillScriptInfo{},
				Triggers:    []string{"ask"},
			}
			if ep := strings.TrimSpace(s.Entrypoint); ep != "" {
				v.Scripts = []cliSkillScriptInfo{{Path: ep}}
				v.Triggers = []string{"skill_run", "ask"}
			}
			bySlug[slug] = v
		}
		for _, ag := range parsed.AgentSkills {
			slug := strings.ToLower(strings.TrimSpace(ag.Slug))
			if slug == "" {
				continue
			}
			v, exists := bySlug[slug]
			v.Slug = slug
			v.SyncedOnAgent = true
			if v.Name == "" {
				v.Name = ag.Name
			}
			if v.Description == "" {
				v.Description = ag.Description
			}
			if strings.TrimSpace(ag.Source) != "" {
				v.Source = strings.TrimSpace(ag.Source)
			} else if exists {
				v.Source = "synced"
			} else {
				v.Source = "image"
			}
			if len(ag.Scripts) > 0 {
				v.Scripts = ag.Scripts
				v.Triggers = []string{"skill_run", "ask"}
			}
			if len(v.Triggers) == 0 {
				v.Triggers = []string{"ask"}
			}
			bySlug[slug] = v
		}
		slugs := make([]string, 0, len(bySlug))
		for slug := range bySlug {
			slugs = append(slugs, slug)
		}
		sort.Strings(slugs)
		items = make([]cliTargetSkillView, 0, len(slugs))
		for _, slug := range slugs {
			items = append(items, bySlug[slug])
		}
	}

	filtered := make([]cliTargetSkillView, 0, len(items))
	for _, item := range items {
		if *runnable && len(item.Scripts) == 0 {
			continue
		}
		if src != "all" && !strings.EqualFold(strings.TrimSpace(item.Source), src) {
			continue
		}
		if scp != "all" && !strings.EqualFold(strings.TrimSpace(item.Scope), scp) {
			continue
		}
		if cat != "" && !strings.EqualFold(strings.TrimSpace(item.Category), cat) {
			continue
		}
		if item.Scripts == nil {
			item.Scripts = []cliSkillScriptInfo{}
		}
		if item.Triggers == nil {
			item.Triggers = []string{}
		}
		filtered = append(filtered, item)
	}

	if *jsonOut {
		payload := map[string]any{
			"target":        targetKey,
			"target_skills": filtered,
		}
		if usedFallback {
			payload["fallback"] = true
		}
		if strings.TrimSpace(parsed.AgentError) != "" {
			payload["agent_error"] = parsed.AgentError
		}
		return writeJSONOutput(out, payload)
	}

	if strings.TrimSpace(parsed.AgentError) != "" {
		fmt.Fprintf(os.Stderr, "warning: agent skill probe returned error: %s\n", parsed.AgentError)
	}
	if len(filtered) == 0 {
		_, err := fmt.Fprintln(out, "No matching skills found on target.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SLUG\tSOURCE\tSCRIPTS (*apply)\tMCP_APPLY\tTRIGGERS")
	for _, item := range filtered {
		scriptNames := make([]string, 0, len(item.Scripts))
		for _, sc := range item.Scripts {
			label := sc.Path
			if sc.ApplyOnly {
				label += "*"
			}
			scriptNames = append(scriptNames, label)
		}
		scriptsCol := "-"
		if len(scriptNames) > 0 {
			scriptsCol = strings.Join(scriptNames, ",")
		}
		mcpCol := "-"
		if len(item.MCPTools) > 0 {
			mcpCol = strings.Join(item.MCPTools, ",")
		}
		triggersCol := "-"
		if len(item.Triggers) > 0 {
			triggersCol = strings.Join(item.Triggers, ",")
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			item.Slug, item.Source, scriptsCol, mcpCol, triggersCol)
	}
	return tw.Flush()
}

func runSkillRunCommand(args []string, sessionID string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("skill run", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
	subSession := f.String("session", "", "Session ID (can also be set before subcommand; generated when omitted)")
	skill := f.String("skill", "", "Synced Skill slug (required)")
	script := f.String("script", "", "Relative script path under scripts/ (required)")
	applyFlag := f.Bool("apply", false, "Explicitly authorize mutating/apply-only skill scripts")
	timeoutSec := f.Int("timeout", 60, "Execution timeout in seconds (5..180)")
	jsonOut := f.Bool("json", false, "Print full structured JSON response")
	var creds kvFlagList
	var envs kvFlagList
	f.Var(&creds, "credential", "Repeatable KEY=credentialName binding (injects DOOPS_CRED_FILE_<KEY>)")
	f.Var(&envs, "env", "Repeatable KEY=VALUE non-sensitive environment variable")

	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if strings.TrimSpace(*subSession) != "" && strings.TrimSpace(sessionID) == "" {
		sessionID = strings.TrimSpace(*subSession)
	}
	if strings.TrimSpace(*target) == "" {
		return errors.New("--target is required")
	}
	if strings.TrimSpace(*skill) == "" {
		return errors.New("--skill is required")
	}
	if strings.TrimSpace(*script) == "" {
		return errors.New("--script is required")
	}

	credMap := make(map[string]string, len(creds.items))
	for _, item := range creds.items {
		k, v, _ := strings.Cut(item, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || v == "" {
			return fmt.Errorf("invalid --credential %q: expected KEY=credentialName", item)
		}
		credMap[k] = v
	}
	envMap := make(map[string]string, len(envs.items))
	for _, item := range envs.items {
		k, v, _ := strings.Cut(item, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			return fmt.Errorf("invalid --env %q: expected KEY=VALUE", item)
		}
		envMap[k] = v
	}

	if configErr != nil {
		return configErr
	}
	server := findServer(servers, *target)
	if server == nil {
		return errors.New(targetNotFound(servers, *target))
	}
	if strings.TrimSpace(server.Gateway) == "" || strings.TrimSpace(server.Cluster) == "" || strings.TrimSpace(server.Instance) == "" {
		return fmt.Errorf("target %q does not have a valid Gateway cluster/instance route", *target)
	}
	token, err := ResolveToken(*server)
	if err != nil {
		return err
	}
	sessionID = resolveSession(sessionID)

	payload := map[string]any{
		"session_id":      sessionID,
		"script":          strings.TrimSpace(*script),
		"args":            f.Args(),
		"credentials":     credMap,
		"env":             envMap,
		"timeout_seconds": *timeoutSec,
	}
	if *applyFlag {
		payload["apply"] = true
	}
	path := fmt.Sprintf("/v1/targets/%s/%s/skills/%s/run",
		url.PathEscape(server.Cluster),
		url.PathEscape(server.Instance),
		url.PathEscape(strings.ToLower(strings.TrimSpace(*skill))),
	)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := gatewayControlPlaneRequest(http.MethodPost, server.Gateway, token, path, nil, payloadBytes)
	if err != nil {
		return err
	}
	var resp cliSkillRunResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("failed to parse skill run response: %w", err)
	}
	if *jsonOut {
		if err := writeJSONOutput(out, resp); err != nil {
			return err
		}
		if !resp.OK {
			return &silentExitError{code: 1}
		}
		return nil
	}
	if resp.Stdout != "" {
		_, _ = io.WriteString(out, resp.Stdout)
		if !strings.HasSuffix(resp.Stdout, "\n") {
			_, _ = io.WriteString(out, "\n")
		}
	}
	if resp.Stderr != "" {
		_, _ = io.WriteString(os.Stderr, resp.Stderr)
		if !strings.HasSuffix(resp.Stderr, "\n") {
			_, _ = io.WriteString(os.Stderr, "\n")
		}
	}
	if !resp.OK {
		return fmt.Errorf("skill script %s/%s failed with exit code %d", resp.Skill, resp.Script, resp.ExitCode)
	}
	return nil
}
