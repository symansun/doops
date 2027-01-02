package gatewaycmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/user/doops/gateway/internal/server"
)

// store dispatches store maintenance, backup and MongoDB preflight commands.
func store(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, storeBackupUsage)
		fmt.Fprint(os.Stderr, storeMongoPreflightUsage)
		os.Exit(server.GatewayStoreExitUsage)
	}
	switch args[0] {
	case "backup":
		storeBackup(args[1:])
	case "mongo-preflight":
		storeMongoPreflight(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown store command: %s\n\n", args[0])
		fmt.Fprint(os.Stderr, storeBackupUsage)
		fmt.Fprint(os.Stderr, storeMongoPreflightUsage)
		os.Exit(server.GatewayStoreExitUsage)
	}
}

const storeMongoPreflightUsage = `doops-gateway store mongo-preflight -confirm-database <name>

Read DOOPS_GATEWAY_MONGODB_URI and DOOPS_GATEWAY_MONGODB_DATABASE from the
environment and verify a TLS-enabled, replica-set MongoDB destination is
reachable and empty. The URI is never printed and the command performs no
writes.
`

func storeMongoPreflight(args []string) {
	fs := flag.NewFlagSet("store mongo-preflight", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	confirm := fs.String("confirm-database", "", "Database name that must match the URI/database environment")
	fs.Usage = func() { fmt.Fprint(fs.Output(), storeMongoPreflightUsage) }
	switch err := fs.Parse(args); {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		return
	default:
		os.Exit(server.GatewayStoreExitUsage)
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument: %s\n\n", fs.Arg(0))
		fmt.Fprint(os.Stderr, storeMongoPreflightUsage)
		os.Exit(server.GatewayStoreExitUsage)
	}
	database := os.Getenv(server.GatewayMongoDatabaseEnv)
	result, err := server.RunGatewayMongoPreflight(context.Background(), server.GatewayMongoPreflightOptions{
		URI:             os.Getenv(server.GatewayMongoURIEnv),
		Database:        database,
		ConfirmDatabase: *confirm,
	})
	_ = json.NewEncoder(os.Stdout).Encode(result)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(server.GatewayStoreExitRuntime)
	}
}
