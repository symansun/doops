package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

type adminWebhookProviderOptions struct {
	Keyword     string   `json:"keyword,omitempty"`
	AtMobiles   []string `json:"at_mobiles,omitempty"`
	AtAllOnRisk bool     `json:"at_all_on_risk,omitempty"`
	ConsoleURL  string   `json:"console_url,omitempty"`
}

type adminWebhookEndpoint struct {
	ID                string                       `json:"id"`
	Name              string                       `json:"name"`
	Description       string                       `json:"description"`
	Provider          string                       `json:"provider"`
	HasSignSecret     bool                         `json:"has_sign_secret"`
	URLHost           string                       `json:"url_host"`
	URLSHA256         string                       `json:"url_sha256"`
	Enabled           bool                         `json:"enabled"`
	ScopeCluster      string                       `json:"scope_cluster"`
	ScopeInstance     string                       `json:"scope_instance"`
	EventTypes        []string                     `json:"event_types"`
	Scenarios         []string                     `json:"scenarios"`
	MutationOnly      bool                         `json:"mutation_only"`
	ExcludeInternal   bool                         `json:"exclude_internal"`
	ActorUsernames    []string                     `json:"actor_usernames"`
	ProviderOptions   *adminWebhookProviderOptions `json:"provider_options"`
	CreatedBy         string                       `json:"created_by"`
	CreatedAt         string                       `json:"created_at"`
	UpdatedAt         string                       `json:"updated_at"`
	LastSuccessAtMs   int64                        `json:"last_success_at_ms"`
	LastFailureAtMs   int64                        `json:"last_failure_at_ms"`
	LastErrorCategory string                       `json:"last_error_category"`
	Secret            string                       `json:"secret"`
}

func runAdminWebhooks(args []string, servers []Server, configErr error) {
	if len(args) < 1 {
		adminWebhookUsage(os.Stderr)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		adminWebhookUsage(os.Stdout)
		return
	}
	switch args[0] {
	case "list":
		runAdminWebhookList(args[1:], servers, configErr)
	case "create":
		runAdminWebhookCreate(args[1:], servers, configErr)
	case "show":
		runAdminWebhookShow(args[1:], servers, configErr)
	case "update":
		runAdminWebhookUpdate(args[1:], servers, configErr)
	case "delete":
		runAdminWebhookDelete(args[1:], servers, configErr)
	case "rotate-secret":
		runAdminWebhookRotate(args[1:], servers, configErr)
	case "test":
		runAdminWebhookTest(args[1:], servers, configErr)
	case "deliveries":
		runAdminWebhookDeliveries(args[1:], servers, configErr)
	default:
		adminWebhookUsage(os.Stderr)
		os.Exit(2)
	}
}

func adminWebhookUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: doops admin webhook <list|create|show|update|delete|rotate-secret|test|deliveries> ...")
	fmt.Fprintln(w, "       doops admin webhook list --target <gateway-target>")
	fmt.Fprintln(w, "       doops admin webhook create --target <gateway-target> --name <name> --url-file <path|-> --event <type>[,<type>...] [--provider generic|dingtalk] [--sign-secret-file <path|->] [--out-file <path>] [--allow-stdout-secret] [--scenario <s1,s2>] [--mutation-only] [--exclude-internal] [--actor <u1,u2>] [--keyword <text>] [--at-mobile <m1,m2>] [--at-all-on-risk] [--console-url <url>] [--description <text>] [--cluster <cluster>] [--instance <instance>] [--disabled]")
	fmt.Fprintln(w, "       doops admin webhook show --target <gateway-target> --id <webhook-id>")
	fmt.Fprintln(w, "       doops admin webhook update --target <gateway-target> --id <webhook-id> [--name <name>] [--provider generic|dingtalk] [--url-file <path|->] [--sign-secret-file <path|->] [--clear-sign-secret] [--event <type>[,<type>...]] [--scenario <s1,s2>] [--mutation-only|--all-operations] [--exclude-internal|--include-internal] [--actor <u1,u2>] [--keyword <text>] [--at-mobile <m1,m2>] [--at-all-on-risk] [--console-url <url>] [--cluster <cluster>] [--instance <instance>] [--enable|--disable]")
	fmt.Fprintln(w, "       doops admin webhook delete --target <gateway-target> --id <webhook-id>")
	fmt.Fprintln(w, "       doops admin webhook rotate-secret --target <gateway-target> --id <webhook-id> [--out-file <path>] [--allow-stdout-secret]")
	fmt.Fprintln(w, "       doops admin webhook test --target <gateway-target> --id <webhook-id>")
	fmt.Fprintln(w, "       doops admin webhook deliveries --target <gateway-target> --id <webhook-id> [--limit <n>]")
}

func runAdminWebhookList(args []string, servers []Server, configErr error) {
	fs := flag.NewFlagSet("admin webhook list", flag.ContinueOnError)
	target := fs.String("target", "", "Configured gateway target whose token/gateway should be used")
	jsonOut := fs.Bool("json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(*target) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target is required")
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, *target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, *target))
		os.Exit(1)
	}
	body, err := GatewayAdminWebhooksList(server.Gateway, mustResolveToken(*server))
	exitOnErr(err)
	var out struct {
		Endpoints []adminWebhookEndpoint `json:"endpoints"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	if out.Endpoints == nil {
		out.Endpoints = []adminWebhookEndpoint{}
	}
	if *jsonOut {
		exitOnErr(writeJSONOutput(os.Stdout, out))
		return
	}
	for _, ep := range out.Endpoints {
		provider := ep.Provider
		if provider == "" {
			provider = "generic"
		}
		fmt.Printf("id=%s name=%s provider=%s enabled=%t url_host=%s events=%s scope=%s/%s created_at=%s\n",
			ep.ID, ep.Name, provider, ep.Enabled, ep.URLHost, strings.Join(ep.EventTypes, ","), ep.ScopeCluster, ep.ScopeInstance, ep.CreatedAt)
	}
}

func runAdminWebhookCreate(args []string, servers []Server, configErr error) {
	var target, name, provider, urlFile, signSecretFile, events, scenarios, actors, description, cluster, instance string
	var keyword, atMobiles, consoleURL, outFile string
	var disabled, mutationOnly, excludeInternal, atAllOnRisk, allowStdoutSecret bool
	fs := flag.NewFlagSet("admin webhook create", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&name, "name", "", "Webhook endpoint name")
	fs.StringVar(&provider, "provider", "generic", "Webhook channel provider (generic|dingtalk)")
	fs.StringVar(&urlFile, "url-file", "", "File containing the webhook URL, or - for stdin")
	fs.StringVar(&signSecretFile, "sign-secret-file", "", "File containing the DingTalk sign secret (SEC...), or - for stdin")
	fs.StringVar(&events, "event", "", "Comma-separated event types")
	fs.StringVar(&scenarios, "scenario", "", "Optional comma-separated scenario filter (k8s,ai_ops,database,website,host_shell,terminal,workspace,credential,platform_admin,auth_security,observability)")
	fs.BoolVar(&mutationOnly, "mutation-only", false, "Only deliver mutating/high-risk/security/abnormal events")
	fs.BoolVar(&excludeInternal, "exclude-internal", false, "Exclude system-triggered internal executions")
	fs.StringVar(&actors, "actor", "", "Optional comma-separated actor usernames filter")
	fs.StringVar(&keyword, "keyword", "", "Optional DingTalk custom keyword prefix")
	fs.StringVar(&atMobiles, "at-mobile", "", "Optional comma-separated mobile numbers to @mention on risk/failure")
	fs.BoolVar(&atAllOnRisk, "at-all-on-risk", false, "Mention @all on high-risk or failed events (DingTalk)")
	fs.StringVar(&consoleURL, "console-url", "", "Optional DoOps Web console base URL for audit deep links")
	fs.StringVar(&description, "description", "", "Optional description")
	fs.StringVar(&cluster, "cluster", "", "Optional cluster scope")
	fs.StringVar(&instance, "instance", "", "Optional instance scope")
	fs.BoolVar(&disabled, "disabled", false, "Create the endpoint disabled")
	fs.StringVar(&outFile, "out-file", "", "Atomically write signing secret to this 0600 file instead of printing to stdout")
	fs.BoolVar(&allowStdoutSecret, "allow-stdout-secret", false, "Allow printing signing secret to non-TTY stdout without warning")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(name) == "" || strings.TrimSpace(urlFile) == "" || strings.TrimSpace(events) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target, --name, --url-file and --event are required")
		adminWebhookUsage(os.Stderr)
		os.Exit(2)
	}
	if strings.TrimSpace(urlFile) == "-" && strings.TrimSpace(signSecretFile) == "-" {
		fmt.Fprintln(os.Stderr, "Error: --url-file - and --sign-secret-file - cannot both read stdin; pass at least one as a file path")
		os.Exit(2)
	}
	if cluster == "" && instance != "" {
		fmt.Fprintln(os.Stderr, "Error: --instance requires --cluster")
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	rawURL := readAdminWebhookSecretFile("--url-file", urlFile)
	payload := map[string]any{
		"name":             name,
		"description":      description,
		"provider":         strings.ToLower(strings.TrimSpace(provider)),
		"url":              rawURL,
		"event_types":      splitWebhookEvents(events),
		"scope_cluster":    cluster,
		"scope_instance":   instance,
		"enabled":          !disabled,
		"mutation_only":    mutationOnly,
		"exclude_internal": excludeInternal,
	}
	if strings.TrimSpace(signSecretFile) != "" {
		payload["sign_secret"] = readAdminWebhookSecretFile("--sign-secret-file", signSecretFile)
	}
	if list := splitWebhookEvents(scenarios); len(list) > 0 {
		payload["scenarios"] = list
	}
	if list := splitWebhookEvents(actors); len(list) > 0 {
		payload["actor_usernames"] = list
	}
	if opts := buildCLIWebhookProviderOptions(keyword, atMobiles, atAllOnRisk, consoleURL); opts != nil {
		payload["provider_options"] = opts
	}
	body, err := GatewayAdminWebhookCreate(server.Gateway, mustResolveToken(*server), payload)
	exitOnErr(err)
	var out struct {
		Endpoint adminWebhookEndpoint `json:"endpoint"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	ep := out.Endpoint
	epProvider := ep.Provider
	if epProvider == "" {
		epProvider = "generic"
	}
	fmt.Printf("id=%s name=%s provider=%s enabled=%t url_host=%s events=%s\n", ep.ID, ep.Name, epProvider, ep.Enabled, ep.URLHost, strings.Join(ep.EventTypes, ","))
	if ep.Secret != "" {
		exitOnErr(emitAdminSecrets(os.Stdout, os.Stderr, outFile, allowStdoutSecret,
			[]string{"secret=" + ep.Secret},
			[]string{"Store the secret now: it is returned only once and is required to verify X-DoOps-Signature."},
		))
	} else if epProvider == "dingtalk" {
		fmt.Printf("has_sign_secret=%t\n", ep.HasSignSecret)
	}
}

func runAdminWebhookShow(args []string, servers []Server, configErr error) {
	target, id, ok := adminWebhookTargetID("admin webhook show", args)
	if !ok {
		return
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	body, err := GatewayAdminWebhookGet(server.Gateway, mustResolveToken(*server), id)
	exitOnErr(err)
	var out struct {
		Endpoint adminWebhookEndpoint `json:"endpoint"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	printAdminWebhook(out.Endpoint)
}

func runAdminWebhookUpdate(args []string, servers []Server, configErr error) {
	var target, id, name, provider, urlFile, signSecretFile, events, scenarios, actors, description, cluster, instance string
	var keyword, atMobiles, consoleURL string
	var enable, disable, clearSignSecret, mutationOnly, allOperations, excludeInternal, includeInternal, atAllOnRisk bool
	fs := flag.NewFlagSet("admin webhook update", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&id, "id", "", "Webhook endpoint id")
	fs.StringVar(&name, "name", "", "New name")
	fs.StringVar(&provider, "provider", "", "New channel provider (generic|dingtalk)")
	fs.StringVar(&urlFile, "url-file", "", "File containing a new webhook URL, or - for stdin")
	fs.StringVar(&signSecretFile, "sign-secret-file", "", "File containing a new DingTalk sign secret, or - for stdin")
	fs.BoolVar(&clearSignSecret, "clear-sign-secret", false, "Clear the stored DingTalk sign secret")
	fs.StringVar(&events, "event", "", "New comma-separated event types")
	fs.StringVar(&scenarios, "scenario", "", "New comma-separated scenario filter")
	fs.BoolVar(&mutationOnly, "mutation-only", false, "Enable mutation/abnormal-only filtering")
	fs.BoolVar(&allOperations, "all-operations", false, "Disable mutation-only filtering")
	fs.BoolVar(&excludeInternal, "exclude-internal", false, "Exclude system internal executions")
	fs.BoolVar(&includeInternal, "include-internal", false, "Include system internal executions")
	fs.StringVar(&actors, "actor", "", "New comma-separated actor usernames filter")
	fs.StringVar(&keyword, "keyword", "", "New DingTalk custom keyword prefix")
	fs.StringVar(&atMobiles, "at-mobile", "", "New comma-separated mobile numbers to @mention")
	fs.BoolVar(&atAllOnRisk, "at-all-on-risk", false, "Mention @all on high-risk or failed events")
	fs.StringVar(&consoleURL, "console-url", "", "New DoOps Web console base URL")
	fs.StringVar(&description, "description", "", "New description")
	fs.StringVar(&cluster, "cluster", "", "New cluster scope")
	fs.StringVar(&instance, "instance", "", "New instance scope")
	fs.BoolVar(&enable, "enable", false, "Enable the endpoint")
	fs.BoolVar(&disable, "disable", false, "Disable the endpoint")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --id are required")
		os.Exit(2)
	}
	if strings.TrimSpace(urlFile) == "-" && strings.TrimSpace(signSecretFile) == "-" {
		fmt.Fprintln(os.Stderr, "Error: --url-file - and --sign-secret-file - cannot both read stdin; pass at least one as a file path")
		os.Exit(2)
	}
	if enable && disable {
		fmt.Fprintln(os.Stderr, "Error: --enable and --disable are mutually exclusive")
		os.Exit(2)
	}
	if mutationOnly && allOperations {
		fmt.Fprintln(os.Stderr, "Error: --mutation-only and --all-operations are mutually exclusive")
		os.Exit(2)
	}
	if excludeInternal && includeInternal {
		fmt.Fprintln(os.Stderr, "Error: --exclude-internal and --include-internal are mutually exclusive")
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	payload := map[string]any{}
	if name != "" {
		payload["name"] = name
	}
	if provider != "" {
		payload["provider"] = strings.ToLower(strings.TrimSpace(provider))
	}
	if urlFile != "" {
		payload["url"] = readAdminWebhookSecretFile("--url-file", urlFile)
	}
	if clearSignSecret {
		payload["clear_sign_secret"] = true
	} else if signSecretFile != "" {
		payload["sign_secret"] = readAdminWebhookSecretFile("--sign-secret-file", signSecretFile)
	}
	if events != "" {
		payload["event_types"] = splitWebhookEvents(events)
	}
	if scenarios != "" {
		payload["scenarios"] = splitWebhookEvents(scenarios)
	}
	if actors != "" {
		payload["actor_usernames"] = splitWebhookEvents(actors)
	}
	if mutationOnly {
		payload["mutation_only"] = true
	}
	if allOperations {
		payload["mutation_only"] = false
	}
	if excludeInternal {
		payload["exclude_internal"] = true
	}
	if includeInternal {
		payload["exclude_internal"] = false
	}
	if opts := buildCLIWebhookProviderOptions(keyword, atMobiles, atAllOnRisk, consoleURL); opts != nil {
		payload["provider_options"] = opts
	}
	if description != "" {
		payload["description"] = description
	}
	if cluster != "" {
		payload["scope_cluster"] = cluster
	}
	if instance != "" {
		payload["scope_instance"] = instance
	}
	if enable {
		payload["enabled"] = true
	}
	if disable {
		payload["enabled"] = false
	}
	if len(payload) == 0 {
		fmt.Fprintln(os.Stderr, "Error: nothing to update")
		os.Exit(2)
	}
	body, err := GatewayAdminWebhookUpdate(server.Gateway, mustResolveToken(*server), id, payload)
	exitOnErr(err)
	var out struct {
		Endpoint adminWebhookEndpoint `json:"endpoint"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	printAdminWebhook(out.Endpoint)
}

func runAdminWebhookDelete(args []string, servers []Server, configErr error) {
	target, id, ok := adminWebhookTargetID("admin webhook delete", args)
	if !ok {
		return
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	_, err := GatewayAdminWebhookDelete(server.Gateway, mustResolveToken(*server), id)
	exitOnErr(err)
	fmt.Printf("id=%s deleted=true\n", id)
}

func runAdminWebhookRotate(args []string, servers []Server, configErr error) {
	var target, id, outFile string
	var allowStdoutSecret bool
	fs := flag.NewFlagSet("admin webhook rotate-secret", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&id, "id", "", "Webhook endpoint id")
	fs.StringVar(&outFile, "out-file", "", "Atomically write rotated secret to this 0600 file instead of printing to stdout")
	fs.BoolVar(&allowStdoutSecret, "allow-stdout-secret", false, "Allow printing rotated secret to non-TTY stdout without warning")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --id are required")
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	body, err := GatewayAdminWebhookRotateSecret(server.Gateway, mustResolveToken(*server), id)
	exitOnErr(err)
	var out struct {
		Secret string `json:"secret"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	fmt.Printf("id=%s\n", id)
	exitOnErr(emitAdminSecrets(os.Stdout, os.Stderr, outFile, allowStdoutSecret,
		[]string{"secret=" + out.Secret},
		[]string{"Store the secret now: the previous secret remains valid for 24h."},
	))
}

func runAdminWebhookTest(args []string, servers []Server, configErr error) {
	target, id, ok := adminWebhookTargetID("admin webhook test", args)
	if !ok {
		return
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	body, err := GatewayAdminWebhookTest(server.Gateway, mustResolveToken(*server), id)
	exitOnErr(err)
	var out struct {
		EventID string `json:"event_id"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	fmt.Printf("id=%s test_event_id=%s queued=true\n", id, out.EventID)
}

func runAdminWebhookDeliveries(args []string, servers []Server, configErr error) {
	var target, id string
	var limit int
	fs := flag.NewFlagSet("admin webhook deliveries", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&id, "id", "", "Webhook endpoint id")
	fs.IntVar(&limit, "limit", 20, "Maximum deliveries to show")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --id are required")
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	body, err := GatewayAdminWebhookDeliveries(server.Gateway, mustResolveToken(*server), id, limit)
	exitOnErr(err)
	var out struct {
		Deliveries []map[string]any `json:"deliveries"`
	}
	exitOnErr(json.Unmarshal(body, &out))
	encoded, _ := json.MarshalIndent(out.Deliveries, "", "  ")
	fmt.Println(string(encoded))
}

func adminWebhookTargetID(name string, args []string) (string, string, bool) {
	var target, id string
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&id, "id", "", "Webhook endpoint id")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return "", "", false
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --id are required")
		os.Exit(2)
	}
	return target, id, true
}

func readAdminWebhookSecretFile(flagName, path string) string {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, 8192))
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: read %s: %v\n", flagName, err)
		os.Exit(1)
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		fmt.Fprintf(os.Stderr, "Error: %s is empty\n", flagName)
		os.Exit(1)
	}
	return value
}

func buildCLIWebhookProviderOptions(keyword, atMobiles string, atAllOnRisk bool, consoleURL string) *adminWebhookProviderOptions {
	kw := strings.TrimSpace(keyword)
	mobiles := splitWebhookEvents(atMobiles)
	cu := strings.TrimSpace(consoleURL)
	if kw == "" && len(mobiles) == 0 && !atAllOnRisk && cu == "" {
		return nil
	}
	return &adminWebhookProviderOptions{
		Keyword:     kw,
		AtMobiles:   mobiles,
		AtAllOnRisk: atAllOnRisk,
		ConsoleURL:  cu,
	}
}

func splitWebhookEvents(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func printAdminWebhook(ep adminWebhookEndpoint) {
	provider := ep.Provider
	if provider == "" {
		provider = "generic"
	}
	fmt.Printf("id=%s name=%s provider=%s enabled=%t url_host=%s url_sha256=%s events=%s scope=%s/%s\n",
		ep.ID, ep.Name, provider, ep.Enabled, ep.URLHost, ep.URLSHA256, strings.Join(ep.EventTypes, ","), ep.ScopeCluster, ep.ScopeInstance)
	if ep.HasSignSecret || ep.MutationOnly || ep.ExcludeInternal || len(ep.Scenarios) > 0 || len(ep.ActorUsernames) > 0 {
		fmt.Printf("has_sign_secret=%t mutation_only=%t exclude_internal=%t scenarios=%s actors=%s\n",
			ep.HasSignSecret, ep.MutationOnly, ep.ExcludeInternal, strings.Join(ep.Scenarios, ","), strings.Join(ep.ActorUsernames, ","))
	}
	if ep.Description != "" {
		fmt.Printf("description=%s\n", ep.Description)
	}
	fmt.Printf("created_at=%s updated_at=%s", ep.CreatedAt, ep.UpdatedAt)
	if ep.LastSuccessAtMs > 0 {
		fmt.Printf(" last_success_at_ms=%d", ep.LastSuccessAtMs)
	}
	if ep.LastFailureAtMs > 0 {
		fmt.Printf(" last_failure_at_ms=%d last_error_category=%s", ep.LastFailureAtMs, ep.LastErrorCategory)
	}
	fmt.Println()
}
