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

Thin compatibility wrapper that forwards to the installed DoSql plugin
(skills/dosql/scripts/dosql_exec.py) via Gateway skill_exec with zero-plaintext
0600 DOOPS_CRED_FILE_DB credential injection.

Options:
  --target <t>            Configured target route (required)
  --session <s>           Session ID (can also be set before subcommand; generated when omitted)
  --credential <name>     Managed database or opaqueSecret credential bound to target
  --mode <mode>           inspect | explore | query | execute | migrate | schema_diff (default: query)
  --engine <engine>       auto | mysql | postgres | mongodb (default: auto)
  --sql <text>            Inline SQL statement(s)
  --file <path>           Remote .sql file path on the target Agent
  --dir <path>            Remote migrations directory path on the target Agent
  --dry-run               Plan only without mutating the database
  --allow-destructive     Explicitly allow DROP/TRUNCATE in execute/migrate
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
	f.SetOutput(out)
	target := f.String("target", "", "Configured target route (required)")
	subSession := f.String("session", "", "Session ID (can also be set before subcommand; generated when omitted)")
	credential := f.String("credential", "", "Managed database or opaqueSecret credential name")
	mode := f.String("mode", "query", "Execution mode: inspect|explore|query|execute|migrate|schema_diff")
	engine := f.String("engine", "auto", "Database engine: auto|mysql|postgres|mongodb")
	sqlText := f.String("sql", "", "Inline SQL statement(s)")
	sqlFile := f.String("file", "", "Remote .sql file path")
	migDir := f.String("dir", "", "Remote migrations directory path")
	dryRun := f.Bool("dry-run", false, "Plan only without writing")
	allowDestructive := f.Bool("allow-destructive", false, "Allow DROP/TRUNCATE in execute/migrate")
	maxRows := f.Int("max-rows", 200, "Max rows returned")
	timeoutSec := f.Int("timeout", 60, "Execution timeout in seconds (5..180)")
	jsonOut := f.Bool("json", false, "Print full structured JSON response")

	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, true, nil
		}
		return nil, false, err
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
	if cleanMode != "inspect" && strings.TrimSpace(*credential) == "" {
		return nil, false, fmt.Errorf("--credential is required for --mode %s", cleanMode)
	}

	skillArgs := []string{
		"--target", strings.TrimSpace(*target),
		"--skill", "dosql",
		"--script", "scripts/dosql_exec.py",
		"--timeout", strconv.Itoa(*timeoutSec),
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

	skillArgs = append(skillArgs, "--")
	skillArgs = append(skillArgs, scriptArgs...)
	return skillArgs, false, nil
}

func runSQLCommand(args []string, sessionID string, servers []Server, configErr error, out io.Writer) error {
	skillArgs, handled, err := buildDoSqlSkillRunArgs(args, out)
	if err != nil || handled {
		return err
	}
	return runSkillRunCommand(skillArgs, sessionID, servers, configErr, out)
}
