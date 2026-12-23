package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const kbCLIUsage = `Usage:
  doops kb list --target <t> [--scope all|global|cluster|target] [--category <c>] [--tag <tag>] [--q <query>] [--status active|trashed|all] [--limit <n>]
  doops kb get --target <t> --id <doc-id> [--raw]
  doops kb write --target <t> --path <path.md> [--scope target|cluster|global] [--category <c>] [--title <title>] [--tag <tag> ...] (--file <local.md> | --stdin) [--upsert]
  doops kb delete --target <t> --id <doc-id> [--permanent]
  doops kb restore --target <t> --id <doc-id> [--path <new-path.md>]

Control-plane Knowledge Base commands (persistent in Gateway MongoDB; works even when the target Agent is offline).
Categories: runbook, postmortem, architecture, baseline, general.
`

func runKBCommand(args []string, servers []Server, configErr error, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		_, err := fmt.Fprint(out, kbCLIUsage)
		return err
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "help", "-h", "--help":
		_, err := fmt.Fprint(out, kbCLIUsage)
		return err
	case "list":
		return runKBList(args[1:], servers, configErr, out)
	case "get":
		return runKBGet(args[1:], servers, configErr, out)
	case "write":
		return runKBWrite(args[1:], servers, configErr, stdin, out)
	case "delete":
		return runKBDelete(args[1:], servers, configErr, out)
	case "restore":
		return runKBRestore(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown kb subcommand %q (use list, get, write, delete, or restore)", args[0])
	}
}

func resolveKBTargetContext(targetName string, servers []Server) (cluster, instance string) {
	if srv := findServer(servers, strings.TrimSpace(targetName)); srv != nil {
		return strings.TrimSpace(srv.Cluster), strings.TrimSpace(srv.Instance)
	}
	return "", ""
}

func runKBList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("kb list", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, kbCLIUsage) }
	target := f.String("target", "", "Configured route selecting Gateway and optional target scope")
	scope := f.String("scope", "all", "Scope filter: all, global, cluster, target")
	category := f.String("category", "", "Category filter: runbook, postmortem, architecture, baseline, general")
	tag := f.String("tag", "", "Tag filter")
	query := f.String("q", "", "Full-text search keywords")
	status := f.String("status", "active", "Status filter: active, trashed, all")
	limit := f.Int("limit", 100, "Max results (1-500)")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	cluster, instance := resolveKBTargetContext(*target, servers)
	q := url.Values{}
	if s := strings.TrimSpace(*scope); s != "" && s != "all" {
		q.Set("scope", s)
	}
	if strings.TrimSpace(*scope) != "global" {
		if cluster != "" {
			q.Set("cluster", cluster)
		}
		if instance != "" && strings.TrimSpace(*scope) != "cluster" {
			q.Set("instance", instance)
		}
	}
	if c := strings.TrimSpace(*category); c != "" {
		q.Set("category", c)
	}
	if t := strings.TrimSpace(*tag); t != "" {
		q.Set("tag", t)
	}
	if kw := strings.TrimSpace(*query); kw != "" {
		q.Set("q", kw)
	}
	if st := strings.TrimSpace(*status); st != "" {
		q.Set("status", st)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, "/v1/kb", q, nil)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func runKBGet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("kb get", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, kbCLIUsage) }
	target := f.String("target", "", "Configured route selecting Gateway")
	id := f.String("id", "", "Knowledge base document ID")
	rawOut := f.Bool("raw", false, "Print Markdown content only")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	docID := strings.TrimSpace(*id)
	if docID == "" {
		return fmt.Errorf("--id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, "/v1/kb/"+url.PathEscape(docID), nil, nil)
	if err != nil {
		return err
	}
	if *rawOut {
		var doc struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		_, err = io.WriteString(out, doc.Content)
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func runKBWrite(args []string, servers []Server, configErr error, stdin io.Reader, out io.Writer) error {
	f := flag.NewFlagSet("kb write", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, kbCLIUsage) }
	target := f.String("target", "", "Configured route selecting Gateway and target/cluster scope")
	docPath := f.String("path", "", "Document path ending in .md (e.g. runbooks/nginx-reload.md)")
	scope := f.String("scope", "target", "Scope: target, cluster, global (global requires platform admin)")
	category := f.String("category", "", "Optional category: runbook, postmortem, architecture, baseline, general")
	title := f.String("title", "", "Optional document title")
	filePath := f.String("file", "", "Read Markdown content from local file")
	fromStdin := f.Bool("stdin", false, "Read Markdown content from stdin")
	upsert := f.Bool("upsert", false, "Overwrite existing active document at the same scope and path")
	var tags stringListFlag
	f.Var(&tags, "tag", "Document tag (repeatable)")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if strings.TrimSpace(*docPath) == "" {
		return fmt.Errorf("--path is required")
	}
	if (*filePath == "" && !*fromStdin) || (*filePath != "" && *fromStdin) {
		return fmt.Errorf("specify exactly one of --file or --stdin")
	}
	var contentBytes []byte
	var err error
	if *fromStdin {
		if stdin == nil {
			stdin = os.Stdin
		}
		contentBytes, err = io.ReadAll(io.LimitReader(stdin, (1<<20)+1))
	} else {
		contentBytes, err = os.ReadFile(strings.TrimSpace(*filePath))
	}
	if err != nil {
		return fmt.Errorf("read document content: %w", err)
	}
	if len(contentBytes) > 1<<20 {
		return fmt.Errorf("document content exceeds 1 MiB limit")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	cluster, instance := resolveKBTargetContext(*target, servers)
	normScope := strings.ToLower(strings.TrimSpace(*scope))
	if normScope == "" {
		normScope = "target"
	}
	body := map[string]any{
		"scope":   normScope,
		"path":    strings.TrimSpace(*docPath),
		"content": string(contentBytes),
		"upsert":  *upsert,
	}
	if normScope == "cluster" || normScope == "target" {
		body["cluster"] = cluster
	}
	if normScope == "target" {
		body["instance"] = instance
	}
	if c := strings.TrimSpace(*category); c != "" {
		body["category"] = c
	}
	if t := strings.TrimSpace(*title); t != "" {
		body["title"] = t
	}
	if len(tags) > 0 {
		body["tags"] = []string(tags)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, "/v1/kb", nil, payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func runKBDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("kb delete", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, kbCLIUsage) }
	target := f.String("target", "", "Configured route selecting Gateway")
	id := f.String("id", "", "Knowledge base document ID")
	permanent := f.Bool("permanent", false, "Permanently delete instead of moving to trash")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	docID := strings.TrimSpace(*id)
	if docID == "" {
		return fmt.Errorf("--id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *permanent {
		q.Set("permanent", "true")
	}
	raw, err := gatewayCredentialRequest(http.MethodDelete, gateway, token, "/v1/kb/"+url.PathEscape(docID), q, nil)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}

func runKBRestore(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("kb restore", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, kbCLIUsage) }
	target := f.String("target", "", "Configured route selecting Gateway")
	id := f.String("id", "", "Knowledge base document ID")
	newPath := f.String("path", "", "Optional new path if the original path is occupied")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	docID := strings.TrimSpace(*id)
	if docID == "" {
		return fmt.Errorf("--id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	body := map[string]any{}
	if p := strings.TrimSpace(*newPath); p != "" {
		body["path"] = p
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, "/v1/kb/"+url.PathEscape(docID)+"/restore", nil, payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(string(raw)))
	return err
}
