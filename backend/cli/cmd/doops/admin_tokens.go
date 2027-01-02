package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

func runAdminTokensList(args []string, servers []Server, configErr error) {
	fs := flag.NewFlagSet("admin token list", flag.ContinueOnError)
	target := fs.String("target", "", "Configured gateway target whose token/gateway should be used")
	jsonOut := fs.Bool("json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(*target) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target is required")
		fs.SetOutput(os.Stderr)
		fs.Usage()
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, *target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, *target))
		os.Exit(1)
	}
	tokens, err := GatewayAdminTokensList(server.Gateway, mustResolveToken(*server), "user")
	if err != nil {
		os.Exit(writeCLIError(err))
	}
	if tokens == nil {
		tokens = []gatewayAdminTokenInfo{}
	}
	if *jsonOut {
		exitOnErr(writeJSONOutput(os.Stdout, map[string]any{"tokens": tokens}))
		return
	}
	for _, token := range tokens {
		fmt.Printf("token_id=%s kind=%s user=%s name=%s prefix=%s revoked=%t expires_at=%s created_at=%s\n",
			token.ID, token.Kind, token.UserName, token.Name, token.Prefix,
			token.Revoked, token.ExpiresAt, token.CreatedAt)
	}
}

func runAdminTokenRevoke(args []string, servers []Server, configErr error) {
	var target, id string
	fs := flag.NewFlagSet("admin token revoke", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
	fs.StringVar(&id, "id", "", "Token id to revoke")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --id are required")
		fs.SetOutput(os.Stderr)
		fs.Usage()
		os.Exit(2)
	}
	requireConfig(configErr)
	server := findServer(servers, target)
	if server == nil || strings.TrimSpace(server.Gateway) == "" {
		fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
		os.Exit(1)
	}
	if err := GatewayAdminTokenRevoke(server.Gateway, mustResolveToken(*server), id); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("token_id=%s revoked=true\n", strings.TrimSpace(id))
}
