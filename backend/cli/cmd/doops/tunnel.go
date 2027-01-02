package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
)

const tunnelUsage = `Usage:
  doops tunnel status        --target <t> [--json]
  doops tunnel preview-grant --target <t> --port <p> [--path /] [--ttl 600] [--mount-kind app-live] [--json]
  doops tunnel routes list   --target <t> [--json]
  doops tunnel routes set    --target <t> --hostname <host> --backend <host:port> [--tunnel-id <id>] [--mode tls-passthrough] [--enabled true|false] [--max-conns <n>] [--note <text>] [--json]
  doops tunnel routes delete --target <t> --hostname <host> [--json]

Manage Gateway edge/preview tunnels (/v1/tunnels/*).
Control-plane HTTP calls reuse your Gateway login and do not consume -session.
`

const tunnelRoutesUsage = `Usage:
  doops tunnel routes list   --target <t> [--json]
  doops tunnel routes set    --target <t> --hostname <host> --backend <host:port> [--tunnel-id <id>] [--mode tls-passthrough] [--enabled true|false] [--max-conns <n>] [--note <text>] [--json]
  doops tunnel routes delete --target <t> --hostname <host> [--json]
`

func runTunnelCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, tunnelUsage)
		return err
	}
	switch args[0] {
	case "status":
		return runTunnelStatus(args[1:], servers, configErr, out)
	case "preview-grant":
		return runTunnelPreviewGrant(args[1:], servers, configErr, out)
	case "routes", "route":
		return runTunnelRoutesCommand(args[1:], servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown tunnel subcommand %q (expected status, preview-grant, or routes)", args[0])}
	}
}

func runTunnelStatus(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("tunnel status", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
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
	gateway, token, cluster, instance, err := resolveCredentialListTarget(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{
		"cluster":  []string{cluster},
		"instance": []string{instance},
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/tunnels/status", q, nil)
	if err != nil {
		return err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode /v1/tunnels/status response: %w", err)
	}
	if *jsonOut {
		return writeJSONOutput(out, parsed)
	}
	configured, _ := parsed["configured"].(bool)
	connected, _ := parsed["connected"].(bool)
	tunnelID, _ := parsed["tunnelId"].(string)
	reason, _ := parsed["reason"].(string)
	origin, _ := parsed["publicOrigin"].(string)
	mode, _ := parsed["routingMode"].(string)
	_, _ = fmt.Fprintf(out, "tunnel_id=%s configured=%t connected=%t", tunnelID, configured, connected)
	if origin != "" {
		_, _ = fmt.Fprintf(out, " public_origin=%s", origin)
	}
	if mode != "" {
		_, _ = fmt.Fprintf(out, " routing_mode=%s", mode)
	}
	if reason != "" {
		_, _ = fmt.Fprintf(out, " reason=%s", reason)
	}
	_, _ = fmt.Fprintln(out)
	return nil
}

func runTunnelPreviewGrant(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("tunnel preview-grant", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
	port := f.Int("port", 0, "Target container/host port (1..65535, required)")
	reqPath := f.String("path", "/", "Initial preview URL path (default: /)")
	ttl := f.Int("ttl", 600, "Grant TTL in seconds (default: 600)")
	mountKind := f.String("mount-kind", "app-live", "Mount kind (default: app-live)")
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
	if *port <= 0 || *port > 65535 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--port must be between 1 and 65535")}
	}
	if *ttl <= 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--ttl must be positive")}
	}
	p := strings.TrimSpace(*reqPath)
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--path must start with /")}
	}
	gateway, token, cluster, instance, err := resolveCredentialListTarget(*target, servers, configErr)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"cluster":    cluster,
		"instance":   instance,
		"port":       *port,
		"path":       p,
		"mountKind":  strings.TrimSpace(*mountKind),
		"ttlSeconds": *ttl,
	})
	if err != nil {
		return err
	}
	raw, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/tunnels/preview-grant", nil, body)
	if err != nil {
		return err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode /v1/tunnels/preview-grant response: %w", err)
	}
	if *jsonOut {
		return writeJSONOutput(out, parsed)
	}
	previewURL, _ := parsed["url"].(string)
	if previewURL == "" {
		previewURL, _ = parsed["previewUrl"].(string)
	}
	expiresAt, _ := parsed["expiresAt"].(string)
	if previewURL != "" {
		_, _ = fmt.Fprintf(out, "preview_url=%s", previewURL)
		if expiresAt != "" {
			_, _ = fmt.Fprintf(out, " expires_at=%s", expiresAt)
		}
		_, _ = fmt.Fprintln(out)
		return nil
	}
	return writeJSONOutput(out, parsed)
}

func runTunnelRoutesCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, tunnelRoutesUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runTunnelRoutesList(args[1:], servers, configErr, out)
	case "set":
		return runTunnelRoutesSet(args[1:], servers, configErr, out)
	case "delete", "rm":
		return runTunnelRoutesDelete(args[1:], servers, configErr, out)
	default:
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("unknown tunnel routes subcommand %q (expected list, set, or delete)", args[0])}
	}
}

type cliEdgeRoute struct {
	ID        string `json:"id,omitempty"`
	Hostname  string `json:"hostname"`
	TunnelID  string `json:"tunnelId"`
	Backend   string `json:"backend"`
	Mode      string `json:"mode,omitempty"`
	Enabled   bool   `json:"enabled"`
	MaxConns  int    `json:"maxConns,omitempty"`
	Note      string `json:"note,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

func runTunnelRoutesList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("tunnel routes list", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway (required)")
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
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/tunnels/edge-routes", nil, nil)
	if err != nil {
		return err
	}
	var resp struct {
		Routes []cliEdgeRoute `json:"routes"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode /v1/tunnels/edge-routes response: %w", err)
	}
	if resp.Routes == nil {
		resp.Routes = []cliEdgeRoute{}
	}
	if *jsonOut {
		return writeJSONOutput(out, resp)
	}
	if len(resp.Routes) == 0 {
		_, err := fmt.Fprintln(out, "No edge tunnel routes configured.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "HOSTNAME\tTUNNEL_ID\tBACKEND\tMODE\tENABLED\tNOTE")
	for _, r := range resp.Routes {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%s\n",
			r.Hostname, r.TunnelID, r.Backend, r.Mode, r.Enabled, r.Note)
	}
	return tw.Flush()
}

func runTunnelRoutesSet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("tunnel routes set", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
	hostname := f.String("hostname", "", "SNI hostname (exact or *.example.com, required)")
	hostAlias := f.String("host", "", "Alias for --hostname")
	tunnelID := f.String("tunnel-id", "", "Tunnel ID (defaults to deterministic tunnel ID of --target when omitted)")
	backend := f.String("backend", "", "Backend host:port (required when enabled)")
	mode := f.String("mode", "tls-passthrough", "Route mode (default: tls-passthrough)")
	enabled := f.Bool("enabled", true, "Whether the route is enabled (false acts as deny rule)")
	maxConns := f.Int("max-conns", 0, "Optional maximum concurrent connections")
	note := f.String("note", "", "Optional operator note")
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
	host := strings.TrimSpace(*hostname)
	if host == "" {
		host = strings.TrimSpace(*hostAlias)
	}
	if host == "" || strings.Contains(host, "/") {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--hostname is required and must not contain '/'")}
	}
	if *enabled && strings.TrimSpace(*backend) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--backend is required when --enabled=true")}
	}
	gateway, token, cluster, instance, err := resolveCredentialListTarget(*target, servers, configErr)
	if err != nil {
		return err
	}
	tid := strings.TrimSpace(*tunnelID)
	if tid == "" && *enabled {
		tid = cliDoopsTunnelID(cluster, instance)
	}
	payload := map[string]any{
		"hostname": host,
		"tunnelId": tid,
		"backend":  strings.TrimSpace(*backend),
		"mode":     strings.TrimSpace(*mode),
		"enabled":  *enabled,
	}
	if *maxConns > 0 {
		payload["maxConns"] = *maxConns
	}
	if strings.TrimSpace(*note) != "" {
		payload["note"] = strings.TrimSpace(*note)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/tunnels/edge-routes", nil, body)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode /v1/tunnels/edge-routes response: %w", err)
	}
	if *jsonOut {
		return writeJSONOutput(out, parsed)
	}
	_, err = fmt.Fprintf(out, "hostname=%s tunnel_id=%s backend=%s enabled=%t\n",
		host, tid, strings.TrimSpace(*backend), *enabled)
	return err
}

func runTunnelRoutesDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("tunnel routes delete", flag.ContinueOnError)
	target := f.String("target", "", "Configured route selecting the Gateway (required)")
	hostname := f.String("hostname", "", "SNI hostname to delete (required)")
	hostAlias := f.String("host", "", "Alias for --hostname")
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
	host := strings.TrimSpace(*hostname)
	if host == "" {
		host = strings.TrimSpace(*hostAlias)
	}
	if host == "" || strings.Contains(host, "/") {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--hostname is required and must not contain '/'")}
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint := "/v1/tunnels/edge-routes/" + url.PathEscape(host)
	raw, err := gatewayControlPlaneRequest(http.MethodDelete, gateway, token, endpoint, nil, nil)
	if err != nil {
		return err
	}
	if *jsonOut {
		var parsed any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return fmt.Errorf("decode /v1/tunnels/edge-routes delete response: %w", err)
		}
		return writeJSONOutput(out, parsed)
	}
	_, err = fmt.Fprintf(out, "hostname=%s deleted=true\n", host)
	return err
}

// cliDoopsTunnelID matches Gateway's deterministic DNS-label-safe tunnel ID.
func cliDoopsTunnelID(cluster, instance string) string {
	sanitize := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		var out strings.Builder
		prevDash := false
		for i := 0; i < len(s); i++ {
			c := s[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
				out.WriteByte(c)
				prevDash = false
			} else if !prevDash && out.Len() > 0 {
				out.WriteByte('-')
				prevDash = true
			}
		}
		return strings.Trim(out.String(), "-")
	}
	id := "doops-" + sanitize(cluster) + "-" + sanitize(instance)
	if len(id) > 55 {
		id = strings.TrimRight(id[:55], "-")
	}
	return id
}
