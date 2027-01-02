package main

import (
	"fmt"
	"os"
	"strings"
)

func requireConfig(err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Error: no doops node config found: %v\n", err)
	fmt.Fprintln(os.Stderr, "First login (discovers visible targets): doops login --gateway <gateway-url>")
	fmt.Fprintln(os.Stderr, "To pin a route first: doops add --name <name> --gateway <gateway-url> --cluster <cluster> --instance <instance>")
	os.Exit(1)
}

func ResolveToken(server Server) (string, error) {
	if strings.TrimSpace(server.Gateway) == "" {
		return "", fmt.Errorf("target %q has no Gateway route", server.Name)
	}
	auth, err := LoadAuth()
	if err != nil {
		return "", err
	}
	if p := auth.GetGateway(server.Gateway); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("no login for Gateway %s; run `doops login --gateway %s`",
		gatewayAuthKey(server.Gateway), gatewayAuthKey(server.Gateway))
}

func mustResolveToken(server Server) string {
	token, err := ResolveToken(server)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return token
}
