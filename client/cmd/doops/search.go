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
)

const searchUsage = `Usage:
  doops search --target <t> [--q <query>] [--kinds <comma-list>] [--cluster <c>] [--instance <i>] [--limit <1..50>] [--include-revoked] [query...]

Examples:
  doops search --target prod-admin 198.51.100.169
  doops search --target prod-admin --q 门户 --kinds system,website,machine
  doops search --target prod-admin --kinds credential --q 反代

Note: Searches across the caller's authorized scope via GET /v1/search; credential items return non-secret metadata only.
`

func runSearchCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, searchUsage)
		return err
	}
	f := flag.NewFlagSet("search", flag.ContinueOnError)
	f.Usage = func() { _, _ = fmt.Fprint(f.Output(), searchUsage) }
	target := f.String("target", "", "Configured route selecting the Gateway")
	query := f.String("q", "", "Search query keyword (may also be passed as positional text)")
	kinds := f.String("kinds", "", "Comma-separated kinds: machine,cluster,system,website,database,image,repository,credential")
	cluster := f.String("cluster", "", "Optional cluster filter")
	instance := f.String("instance", "", "Optional instance filter")
	limit := f.Int("limit", 25, "Maximum items to return (1..50)")
	includeRevoked := f.Bool("include-revoked", false, "Include revoked credentials in metadata search")
	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if err := checkTrailingFlags("search", args, f, false, nil); err != nil {
		return err
	}
	qText := strings.TrimSpace(*query)
	if f.NArg() > 0 {
		pos := strings.TrimSpace(strings.Join(f.Args(), " "))
		if qText == "" {
			qText = pos
		} else if pos != "" {
			return fmt.Errorf("specify search query either via --q or positional arguments, not both")
		}
	}
	if *limit < 1 || *limit > 50 {
		return fmt.Errorf("--limit must be between 1 and 50")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{}
	if qText != "" {
		q.Set("q", qText)
	}
	if strings.TrimSpace(*kinds) != "" {
		q.Set("kinds", strings.TrimSpace(*kinds))
	}
	if strings.TrimSpace(*cluster) != "" {
		q.Set("cluster", strings.TrimSpace(*cluster))
	}
	if strings.TrimSpace(*instance) != "" {
		q.Set("instance", strings.TrimSpace(*instance))
	}
	q.Set("limit", strconv.Itoa(*limit))
	if *includeRevoked {
		q.Set("include_revoked", "true")
	}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/search", q, nil)
	if err != nil {
		return err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode /v1/search response: %w", err)
	}
	return writeJSONOutput(out, parsed)
}
