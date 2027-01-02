package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	defaultHistoryLimit = 50
	maxHistoryAllLimit  = 5000
	maxHistoryLineBytes = 1 << 20 // 1 MiB per JSONL line
)

const historyUsage = `Usage:
  doops history [--limit <n>] [--target <t>] [--session <s>] [--json] [--all]

Inspect local CLI operation history (excludes ask/exec plaintext bodies).
Reads from the tail with a bounded window so large history files never flood stdout.

Flags:
  --limit <n>     Maximum recent entries to return (default: 50)
  --target <t>    Filter by target name
  --session <s>   Filter by session ID
  --json          Output structured JSON {"entries": [...], "total_returned": N, "truncated": bool}
  --all           Return up to 5000 matching entries (ignores --limit)
`

func runHistoryCommand(args []string, out io.Writer) error {
	return runHistoryCommandFromPath(args, historyLogPath(), out)
}

func runHistoryCommandFromPath(args []string, historyPath string, out io.Writer) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, historyUsage)
		return err
	}
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.Usage = func() { _, _ = fmt.Fprint(fs.Output(), historyUsage) }
	limit := fs.Int("limit", defaultHistoryLimit, "Maximum recent entries to return")
	target := fs.String("target", "", "Filter by target name")
	session := fs.String("session", "", "Filter by session ID")
	jsonOut := fs.Bool("json", false, "Output structured JSON")
	showAll := fs.Bool("all", false, "Return all matching entries (capped at 5000)")
	if helpShown, err := parseFlagSetWithHelp(fs, args, out); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if fs.NArg() != 0 {
		return &exitCodeError{code: 2, err: fmt.Errorf("history accepts no positional arguments")}
	}
	if !*showAll && *limit < 1 {
		return &exitCodeError{code: 2, err: fmt.Errorf("--limit must be >= 1")}
	}
	capLimit := *limit
	if *showAll {
		capLimit = maxHistoryAllLimit
	}

	f, err := os.Open(historyPath)
	if err != nil {
		if os.IsNotExist(err) {
			if *jsonOut {
				return writeJSONOutput(out, map[string]any{
					"entries":        []HistoryEntry{},
					"total_returned": 0,
					"truncated":      false,
				})
			}
			_, err = fmt.Fprintln(out, "No history found.")
			return err
		}
		return err
	}
	defer f.Close()

	wantTarget := strings.TrimSpace(*target)
	wantSession := strings.TrimSpace(*session)
	ring := make([]HistoryEntry, 0, min(capLimit, 256))
	totalMatched := 0

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxHistoryLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry HistoryEntry
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if wantTarget != "" && !strings.EqualFold(entry.Target, wantTarget) {
			continue
		}
		if wantSession != "" && entry.Session != wantSession {
			continue
		}
		totalMatched++
		if len(ring) < capLimit {
			ring = append(ring, entry)
		} else {
			copy(ring, ring[1:])
			ring[len(ring)-1] = entry
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read history: %w", err)
	}
	truncated := totalMatched > len(ring)

	if *jsonOut {
		return writeJSONOutput(out, map[string]any{
			"entries":        ring,
			"total_returned": len(ring),
			"truncated":      truncated,
		})
	}
	if len(ring) == 0 {
		_, err = fmt.Fprintln(out, "No matching history entries.")
		return err
	}
	for _, entry := range ring {
		line := fmt.Sprintf("%s\t%s\t%s\t%s", entry.Timestamp, entry.Target, entry.Session, entry.Command)
		if entry.HistoryResult != nil && entry.HistoryResult.Status != "" {
			line += "\tstatus=" + entry.HistoryResult.Status
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if truncated {
		_, _ = fmt.Fprintf(os.Stderr, "[history] showing last %d of %d matching entries (use --limit <n> or --all to view more)\n", len(ring), totalMatched)
	}
	return nil
}

type HistoryEntry struct {
	Timestamp string `json:"timestamp"`
	Target    string `json:"target"`
	Session   string `json:"session"`
	Command   string `json:"command"`
	Source    string `json:"source"`
	*HistoryResult
}

type HistoryResult struct {
	UpgradeOperationID string `json:"upgrade_operation_id"`
	Status             string `json:"status"`
	Output             string `json:"output"`
	Error              string `json:"error,omitempty"`
}

func RecordHistory(target, session, command string, result ...HistoryResult) error {
	entry := HistoryEntry{
		Timestamp: time.Now().Format(time.RFC3339),
		Target:    target,
		Session:   session,
		Command:   command,
		Source:    "cli",
	}
	if len(result) > 0 {
		entry.HistoryResult = &result[0]
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}

	historyPath := historyLogPath()

	f, err := os.OpenFile(historyPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}

	return nil
}

func historyLogPath() string {
	dir := ensureDoopsStateDir()
	legacy := filepath.Join(dir, "history.jsonl")
	if info, err := os.Lstat(legacy); err == nil && info.Mode().IsRegular() {
		// Keep the operator's historical file but stop displaying its raw input.
		_ = os.Chmod(legacy, 0600)
	}
	return filepath.Join(dir, "history-v2.jsonl")
}

var upgradeSecretKey = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|private[_-]?key|authorization|cookie|payload)$`)

var upgradeTextRedactions = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), "[REDACTED PRIVATE KEY]"},
	{regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`), "${1}[REDACTED]@"},
	{regexp.MustCompile(`(?i)((?:Bearer|Basic)\s+)[A-Za-z0-9._~+/=-]+`), "${1}[REDACTED]"},
	{regexp.MustCompile(`(?i)((?:[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|private[_-]?key|signature|credential)|sig|auth|authorization|cookie)["']?\s*[=:]\s*)(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\s,;}&"']+)`), "${1}[REDACTED]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]+`), "[REDACTED]"},
}

// Sanitize values before JSON encoding; rewriting an encoded receipt can corrupt
// its quotes. Keep operation/job/commit evidence and full non-sensitive log text.
func redactUpgradeText(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	for _, rule := range upgradeTextRedactions {
		text = rule.pattern.ReplaceAllString(text, rule.replace)
	}
	return text
}

func redactUpgradeValue(value interface{}, token string) interface{} {
	switch value := value.(type) {
	case string:
		return redactUpgradeText(value, token)
	case map[string]interface{}:
		if value == nil {
			return nil
		}
		clean := make(map[string]interface{}, len(value))
		for key, item := range value {
			if upgradeSecretKey.MatchString(key) {
				clean[key] = "[REDACTED]"
			} else {
				clean[key] = redactUpgradeValue(item, token)
			}
		}
		return clean
	case []interface{}:
		if value == nil {
			return nil
		}
		clean := make([]interface{}, len(value))
		for i, item := range value {
			clean[i] = redactUpgradeValue(item, token)
		}
		return clean
	default:
		return value
	}
}
