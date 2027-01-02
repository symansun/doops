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
	"text/tabwriter"
	"time"
)

const auditUsage = `Usage:
  doops audit list --target <t> [--bound-target <c/i>] [--session <s>] [--action <a>] \
    [--status <s>] [--user <u>] [--client-ip <ip>] [--q <keyword>] [--correlation-id <id>] \
    [--since <RFC3339>] [--until <RFC3339>] [--before-id <n>] [--limit 1..500] [--global] [--json]

Query Gateway audit events visible to the current login (platform admins may pass
--global for view=global). Control-plane HTTP calls reuse your Gateway login and
do not consume -session.
`

type cliAuditRecord struct {
	ID             int64  `json:"id"`
	UserID         string `json:"user_id"`
	Username       string `json:"username,omitempty"`
	TokenID        string `json:"token_id"`
	TokenName      string `json:"token_name,omitempty"`
	ClientIP       string `json:"client_ip,omitempty"`
	UserAgent      string `json:"user_agent,omitempty"`
	Cluster        string `json:"cluster"`
	Instance       string `json:"instance"`
	CredentialID   string `json:"credential_id,omitempty"`
	CorrelationID  string `json:"correlation_id,omitempty"`
	Action         string `json:"action"`
	Session        string `json:"session"`
	CommandSummary string `json:"command_summary"`
	Status         string `json:"status"`
	Error          string `json:"error,omitempty"`
	StartedAt      string `json:"started_at"`
	EndedAt        string `json:"ended_at,omitempty"`
}

type cliAuditResponse struct {
	Events []cliAuditRecord `json:"events"`
}

func runAuditCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, auditUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runAuditList(args[1:], servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown audit subcommand %q (expected list)", args[0])}
	}
}

func runAuditList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("audit list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway (required)")
	boundTarget := f.String("bound-target", "", "Filter by target (<cluster>/<instance>)")
	session := f.String("session", "", "Filter by session ID")
	action := f.String("action", "", "Filter by audit action")
	status := f.String("status", "", "Filter by status (success, error, running, ...)")
	user := f.String("user", "", "Filter by username (or 'self')")
	clientIP := f.String("client-ip", "", "Filter by originating client IP")
	query := f.String("q", "", "Filter by keyword in command summary")
	correlationID := f.String("correlation-id", "", "Filter by correlation ID")
	since := f.String("since", "", "Filter events at or after RFC3339 timestamp")
	until := f.String("until", "", "Filter events before RFC3339 timestamp")
	beforeID := f.Int64("before-id", 0, "Return events with id < before-id (pagination cursor)")
	limit := f.Int("limit", 50, "Maximum events to return (1..500)")
	globalView := f.Bool("global", false, "Platform admin only: query global audit stream (view=global)")
	jsonOut := f.Bool("json", false, "Emit structured JSON output")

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
	if *limit < 1 || *limit > 500 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--limit must be between 1 and 500")}
	}
	if *beforeID < 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--before-id must be a positive integer")}
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return &exitCodeError{code: exitCodeInvalidArgs, err: err}
	}

	var sinceTime, untilTime time.Time
	if s := strings.TrimSpace(*since); s != "" {
		parsed, parseErr := time.Parse(time.RFC3339, s)
		if parseErr != nil {
			return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--since must be RFC3339: %w", parseErr)}
		}
		sinceTime = parsed
	}
	if u := strings.TrimSpace(*until); u != "" {
		parsed, parseErr := time.Parse(time.RFC3339, u)
		if parseErr != nil {
			return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--until must be RFC3339: %w", parseErr)}
		}
		untilTime = parsed
	}
	if !sinceTime.IsZero() && !untilTime.IsZero() && !sinceTime.Before(untilTime) {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--since must be before --until")}
	}

	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}

	q := url.Values{}
	q.Set("limit", strconv.Itoa(*limit))
	if cluster != "" {
		q.Set("cluster", cluster)
		q.Set("instance", instance)
	}
	if v := strings.TrimSpace(*session); v != "" {
		q.Set("session", v)
	}
	if v := strings.TrimSpace(*action); v != "" {
		q.Set("action", v)
	}
	if v := strings.TrimSpace(*status); v != "" {
		q.Set("status", v)
	}
	if v := strings.TrimSpace(*user); v != "" {
		if v == "self" {
			q.Set("user_id", "self")
		} else {
			q.Set("username", v)
		}
	}
	if v := strings.TrimSpace(*clientIP); v != "" {
		q.Set("client_ip", v)
	}
	if v := strings.TrimSpace(*query); v != "" {
		q.Set("q", v)
	}
	if v := strings.TrimSpace(*correlationID); v != "" {
		q.Set("correlation_id", v)
	}
	if v := strings.TrimSpace(*since); v != "" {
		q.Set("since", v)
	}
	if v := strings.TrimSpace(*until); v != "" {
		q.Set("until", v)
	}
	if *beforeID > 0 {
		q.Set("before_id", strconv.FormatInt(*beforeID, 10))
	}
	if *globalView {
		q.Set("view", "global")
	}

	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/audit", q, nil)
	if err != nil {
		return err
	}
	var resp cliAuditResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode /v1/audit response: %w", err)
	}
	if resp.Events == nil {
		resp.Events = []cliAuditRecord{}
	}
	if *jsonOut {
		return writeJSONOutput(out, resp)
	}
	if len(resp.Events) == 0 {
		_, err := fmt.Fprintln(out, "No audit events matched.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTARTED_AT\tUSER\tCLIENT_IP\tTARGET\tACTION\tSTATUS\tSESSION\tSUMMARY")
	for _, ev := range resp.Events {
		actor := ev.Username
		if actor == "" {
			actor = ev.UserID
		}
		ip := strings.TrimSpace(ev.ClientIP)
		if ip == "" {
			ip = "-"
		}
		tgt := strings.Trim(ev.Cluster+"/"+ev.Instance, "/")
		if tgt == "" {
			tgt = "-"
		}
		summary := truncateAuditSummaryRunes(strings.ReplaceAll(strings.TrimSpace(ev.CommandSummary), "\n", " "), 80)
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			ev.ID, ev.StartedAt, actor, ip, tgt, ev.Action, ev.Status, ev.Session, summary)
	}
	return tw.Flush()
}

func truncateAuditSummaryRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes || maxRunes <= 10 {
		return s
	}
	head := (maxRunes * 2) / 3
	tail := maxRunes - head - 3
	if tail < 1 {
		return string(runes[:maxRunes-3]) + "..."
	}
	return string(runes[:head]) + "..." + string(runes[len(runes)-tail:])
}
