package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const sqlPluginUsage = `Usage:
  doops -session <s> sql --target <t> --credential <credName> [options]

Thin wrapper that forwards to the DoSql plugin (scripts/dosql-read for read-only
modes, scripts/dosql-apply for write modes) backed by the standalone static
protocol engine dosql-engine via Gateway skill_exec with zero-plaintext 0600
DOOPS_CRED_FILE_DB credential injection.

Options:
  --target <t>            Configured target route (required)
  --session <s>           Session ID (can also be set before subcommand; generated when omitted)
  --credential <name>     Managed database or opaqueSecret credential bound to target
  --mode <mode>           inspect | explore | query | execute | migrate | schema_diff (default: query)
  --engine <engine>       auto | mysql | postgres | mongodb (default: auto)
  --database <name>       Optional target database override (for shared-instance credentials)
  --keywords <csv>        Optional comma-separated table/comment filter keywords (explore mode)
  --sql <text>            Inline SQL statement(s) or MongoDB structured JSON command
  --file <path>           Remote .sql file path on the target Agent
  --dir <path>            Remote migrations directory path on the target Agent
  --dry-run               Plan only without mutating the database
  --allow-destructive     Explicitly allow DROP/TRUNCATE in execute/migrate
  --allow-unsafe-dml      Explicitly allow DELETE/UPDATE without WHERE in execute/migrate
  --max-rows <n>          Maximum rows returned in query/explore (default: 200)
  --timeout <sec>         Execution timeout in seconds (5..180, default: 60)
  --json                  Print full structured JSON skill response
`

func buildDoSqlSkillRunArgs(args []string, out io.Writer) ([]string, bool, error) {
	if len(args) > 0 && isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, sqlPluginUsage)
		return nil, true, err
	}
	f := flag.NewFlagSet("sql", flag.ContinueOnError)
	target := f.String("target", "", "Configured target route (required)")
	subSession := f.String("session", "", "Session ID (can also be set before subcommand; generated when omitted)")
	credential := f.String("credential", "", "Managed database or opaqueSecret credential name")
	mode := f.String("mode", "query", "Execution mode: inspect|explore|query|execute|migrate|schema_diff")
	engine := f.String("engine", "auto", "Database engine: auto|mysql|postgres|mongodb")
	database := f.String("database", "", "Optional target database override")
	keywords := f.String("keywords", "", "Optional comma-separated explore keywords")
	sqlText := f.String("sql", "", "Inline SQL statement(s)")
	sqlFile := f.String("file", "", "Remote .sql file path")
	migDir := f.String("dir", "", "Remote migrations directory path")
	dryRun := f.Bool("dry-run", false, "Plan only without writing")
	allowDestructive := f.Bool("allow-destructive", false, "Allow DROP/TRUNCATE in execute/migrate")
	allowUnsafeDML := f.Bool("allow-unsafe-dml", false, "Allow DELETE/UPDATE without WHERE in execute/migrate")
	maxRows := f.Int("max-rows", 200, "Max rows returned")
	timeoutSec := f.Int("timeout", 60, "Execution timeout in seconds (5..180)")
	jsonOut := f.Bool("json", false, "Print full structured JSON response")

	if helpShown, err := parseFlagSetWithHelp(f, args, out); err != nil {
		return nil, false, err
	} else if helpShown {
		return nil, true, nil
	}
	if strings.TrimSpace(*target) == "" {
		return nil, false, errors.New("--target is required")
	}
	cleanMode := strings.ToLower(strings.TrimSpace(*mode))
	switch cleanMode {
	case "inspect", "explore", "query", "execute", "migrate", "schema_diff":
	default:
		return nil, false, fmt.Errorf("unsupported --mode %q (expected inspect|explore|query|execute|migrate|schema_diff)", *mode)
	}
	if cleanMode != "inspect" && !(cleanMode == "migrate" && *dryRun) && strings.TrimSpace(*credential) == "" {
		return nil, false, fmt.Errorf("--credential is required for --mode %s", cleanMode)
	}

	script := "scripts/dosql-read"
	isApply := cleanMode == "execute" || (cleanMode == "migrate" && !*dryRun)
	if isApply {
		script = "scripts/dosql-apply"
	}

	skillArgs := []string{
		"--target", strings.TrimSpace(*target),
		"--skill", "dosql",
		"--script", script,
		"--timeout", strconv.Itoa(*timeoutSec),
	}
	if isApply {
		skillArgs = append(skillArgs, "--apply")
	}
	if s := strings.TrimSpace(*subSession); s != "" {
		skillArgs = append(skillArgs, "--session", s)
	}
	if cred := strings.TrimSpace(*credential); cred != "" {
		skillArgs = append(skillArgs, "--credential", "DB="+cred)
	}
	if *jsonOut {
		skillArgs = append(skillArgs, "--json")
	}

	scriptArgs := []string{
		"--mode", cleanMode,
		"--engine", strings.TrimSpace(*engine),
		"--max-rows", strconv.Itoa(*maxRows),
		"--timeout", strconv.Itoa(*timeoutSec),
	}
	if strings.TrimSpace(*database) != "" {
		scriptArgs = append(scriptArgs, "--database", strings.TrimSpace(*database))
	}
	if strings.TrimSpace(*keywords) != "" {
		scriptArgs = append(scriptArgs, "--keywords", strings.TrimSpace(*keywords))
	}
	if strings.TrimSpace(*sqlText) != "" {
		scriptArgs = append(scriptArgs, "--sql", *sqlText)
	}
	if strings.TrimSpace(*sqlFile) != "" {
		scriptArgs = append(scriptArgs, "--file", strings.TrimSpace(*sqlFile))
	}
	if strings.TrimSpace(*migDir) != "" {
		scriptArgs = append(scriptArgs, "--dir", strings.TrimSpace(*migDir))
	}
	if *dryRun {
		scriptArgs = append(scriptArgs, "--dry-run")
	}
	if *allowDestructive {
		scriptArgs = append(scriptArgs, "--allow-destructive")
	}
	if *allowUnsafeDML {
		scriptArgs = append(scriptArgs, "--allow-unsafe-dml")
	}

	skillArgs = append(skillArgs, "--")
	skillArgs = append(skillArgs, scriptArgs...)
	return skillArgs, false, nil
}

func runSQLCommand(args []string, sessionID string, servers []Server, configErr error, out io.Writer) error {
	skillArgs, handled, err := buildDoSqlSkillRunArgs(args, out)
	if err != nil || handled {
		return err
	}
	err = runSkillRunCommand(skillArgs, sessionID, servers, configErr, out)
	if err != nil && strings.Contains(err.Error(), "skill_not_synced") {
		return fmt.Errorf("%w (hint: sync the dosql plugin to the target in Plugin Center or upgrade the target Agent image)", err)
	}
	return err
}
