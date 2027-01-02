package main

import (
	"fmt"
	"os"
	"strings"
	"time"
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
	gwKey := gatewayAuthKey(server.Gateway)
	record := auth.GetGatewayRecord(server.Gateway)
	if strings.TrimSpace(record.Token) == "" {
		return "", &authRequiredError{
			gateway: gwKey,
			message: fmt.Sprintf("no login for Gateway %s; run `doops login --gateway %s`", gwKey, gwKey),
		}
	}
	if exp := strings.TrimSpace(record.ExpiresAt); exp != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, exp); parseErr == nil && !parsed.IsZero() && time.Now().After(parsed) {
			return "", &authRequiredError{
				gateway: gwKey,
				message: fmt.Sprintf("local login token for Gateway %s expired at %s", gwKey, exp),
			}
		}
	}
	return record.Token, nil
}

func mustResolveToken(server Server) string {
	token, err := ResolveToken(server)
	if err != nil {
		os.Exit(writeCLIError(err))
	}
	return token
}
