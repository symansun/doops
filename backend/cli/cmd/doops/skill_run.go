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
	"strings"
)

const skillUsage = `Usage:
  doops -session <s> skill run --target <t> --skill <slug> --script <scripts/...> \
    [--session <s>] [--apply] [--credential KEY=credName]... [--env KEY=VAL]... [--timeout <sec>] [--json] [-- <args...>]

Subcommands:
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
	case "run":
		return runSkillRunCommand(args[1:], sessionID, servers, configErr, out)
	default:
		return fmt.Errorf("unknown skill subcommand %q (expected run)", args[0])
	}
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
