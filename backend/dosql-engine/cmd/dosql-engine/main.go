package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/user/doops/dosql-engine/internal/ops"
)

var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "--version", "-version", "version":
			fmt.Printf("dosql-engine %s (%s)\n", version, commit)
			return ops.ExitOK
		case "self-check":
			return emit(ops.Run(context.Background(), ops.Request{Mode: "self-check"}))
		}
	}

	// Support leading --readonly (injected by scripts/dosql-read) followed by
	// either subcommand style (`dosql-engine --readonly query --sql ...`) or
	// flag style (`dosql-engine --readonly --mode query --sql ...`).
	forcedReadOnly := false
	parseArgs := args
	for len(parseArgs) > 0 && (parseArgs[0] == "--readonly" || parseArgs[0] == "-readonly") {
		forcedReadOnly = true
		parseArgs = parseArgs[1:]
	}
	subMode := ""
	if len(parseArgs) > 0 && !strings.HasPrefix(parseArgs[0], "-") {
		subMode = parseArgs[0]
		parseArgs = parseArgs[1:]
	}

	fs := flag.NewFlagSet("dosql-engine", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", subMode, "Operation mode: inspect|explore|query|execute|schema_diff|migrate|self-check")
	hardReadOnly := fs.Bool("readonly", forcedReadOnly, "Hard read-only lock (rejects execute and non-dry-run migrate)")
	engine := fs.String("engine", envOrDefault("DOOPS_INPUT_ENGINE", "auto"), "Engine override: auto|mysql|postgres|mongodb")
	database := fs.String("database", "", "Optional target database override")
	credKey := fs.String("cred-key", "", "Optional DOOPS_CRED_FILE_<KEY> selector")
	sqlText := fs.String("sql", "", "Inline SQL or structured MongoDB JSON command")
	filePath := fs.String("file", "", "Workspace-confined .sql file path")
	dirPath := fs.String("dir", "", "Workspace-confined migrations directory path")
	keywords := fs.String("keywords", "", "Comma-separated keywords for explore filtering")
	dryRun := fs.Bool("dry-run", false, "Plan/validate only without mutating")
	allowDestructive := fs.Bool("allow-destructive", false, "Allow DROP/TRUNCATE in write mode")
	allowUnsafeDML := fs.Bool("allow-unsafe-dml", false, "Allow DELETE/UPDATE without WHERE in write mode")
	maxRows := fs.Int("max-rows", envIntOrDefault("DOOPS_INPUT_MAX_ROWS", 200), "Max rows/items returned (1..2000)")
	warnMs := fs.Int("warn-ms", envIntOrDefault("DOOPS_INPUT_LATENCY_WARN_MS", 500), "Latency warning threshold in ms")
	timeoutSec := fs.Int("timeout", 60, "Timeout in seconds (5..180)")

	if err := fs.Parse(parseArgs); err != nil {
		if err == flag.ErrHelp {
			return ops.ExitOK
		}
		return emit(ops.Outcome{
			ExitCode: ops.ExitPolicyOrArg,
			Payload:  map[string]any{"ok": false, "error": "invalid_arguments: " + err.Error()},
		})
	}

	var kwList []string
	if strings.TrimSpace(*keywords) != "" {
		for _, part := range strings.FieldsFunc(*keywords, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			if s := strings.TrimSpace(part); s != "" {
				kwList = append(kwList, s)
			}
		}
	}

	req := ops.Request{
		Mode:             *mode,
		HardReadOnly:     forcedReadOnly || *hardReadOnly,
		EngineOverride:   *engine,
		DatabaseOverride: *database,
		CredEnvKey:       *credKey,
		SQL:              *sqlText,
		FilePath:         *filePath,
		DirPath:          *dirPath,
		Keywords:         kwList,
		DryRun:           *dryRun,
		AllowDestructive: *allowDestructive,
		AllowUnsafeDML:   *allowUnsafeDML,
		MaxRows:          *maxRows,
		WarnMs:           *warnMs,
		TimeoutSec:       *timeoutSec,
	}
	return emit(ops.Run(context.Background(), req))
}

func emit(out ops.Outcome) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out.Payload)
	return out.ExitCode
}

func envOrDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envIntOrDefault(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
