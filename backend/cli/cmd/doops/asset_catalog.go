package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const assetCatalogUsage = `Usage:
  doops asset catalog list   --target <t> --kind <kind> [--bound-target <c/i>] [--q <keyword>]
  doops asset catalog create --target <t> --kind <kind> --name <name> [--env <env>] [--bound-target <c/i>] --detail k=v [--detail ...] [--dry-run]
  doops asset catalog update --target <t> --kind <kind> --id <id> [--revision <n>] [--name <name>] [--env <env>] [--detail k=v ...] [--dry-run]
  doops asset catalog delete --target <t> --kind <kind> --id <id> [--revision <n>] [--dry-run]

Supported kinds:
  database | image | repository | plugin:<skill-slug>:<schema-key>

Note: Website probe targets have converged into business systems; use
"doops asset system" instead of "--kind website".
`

type cliCatalogRow struct {
	ID               string            `json:"id"`
	Kind             string            `json:"kind"`
	Name             string            `json:"name"`
	Environment      string            `json:"environment"`
	Cluster          string            `json:"cluster"`
	Instance         string            `json:"instance"`
	Details          map[string]string `json:"details"`
	Attributes       map[string]any    `json:"attributes,omitempty"`
	Revision         int64             `json:"revision"`
	CredentialStatus string            `json:"credential_status,omitempty"`
	CredentialName   string            `json:"credential_name,omitempty"`
}

type cliCatalogMutation struct {
	cliCatalogRow
	Op string `json:"op"`
}

func runAssetCatalogCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, assetCatalogUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runAssetCatalogList(args[1:], servers, configErr, out)
	case "create":
		return runAssetCatalogCreate(args[1:], servers, configErr, out)
	case "update":
		return runAssetCatalogUpdate(args[1:], servers, configErr, out)
	case "delete":
		return runAssetCatalogDelete(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown asset catalog subcommand %q", args[0])
	}
}

func validateCatalogKindArg(raw string) (string, error) {
	kind := strings.TrimSpace(raw)
	if kind == "" {
		return "", fmt.Errorf("--kind is required (database, image, repository, or plugin:<slug>:<key>)")
	}
	if kind == "website" {
		return "", fmt.Errorf("catalog_website_retired: website assets have converged into business systems; use 'doops asset system' instead")
	}
	return kind, nil
}

func fetchCatalogRecords(gateway, token, kind string) ([]cliCatalogRow, error) {
	q := url.Values{"kind": []string{kind}}
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/assets/catalog", q, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Records []cliCatalogRow `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode /v1/assets/catalog response: %w", err)
	}
	if resp.Records == nil {
		resp.Records = []cliCatalogRow{}
	}
	return resp.Records, nil
}

func findCatalogRecord(records []cliCatalogRow, id string) (cliCatalogRow, bool) {
	for _, r := range records {
		if r.ID == id {
			return r, true
		}
	}
	return cliCatalogRow{}, false
}

func runAssetCatalogList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset catalog list", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	kindArg := f.String("kind", "", "Catalog kind (database, image, repository, or plugin:<slug>:<key>)")
	boundTarget := f.String("bound-target", "", "Filter by bound agent target (<cluster>/<instance>)")
	query := f.String("q", "", "Case-insensitive substring filter on id, name, environment, or details")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	kind, err := validateCatalogKindArg(*kindArg)
	if err != nil {
		return err
	}
	wantCluster, wantInstance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	wantQ := strings.ToLower(strings.TrimSpace(*query))

	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	records, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return err
	}
	filtered := make([]cliCatalogRow, 0, len(records))
	for _, r := range records {
		if wantCluster != "" && (r.Cluster != wantCluster || r.Instance != wantInstance) {
			continue
		}
		if wantQ != "" {
			var b strings.Builder
			b.WriteString(r.ID)
			b.WriteByte(' ')
			b.WriteString(r.Name)
			b.WriteByte(' ')
			b.WriteString(r.Environment)
			for k, v := range r.Details {
				b.WriteByte(' ')
				b.WriteString(k)
				b.WriteByte('=')
				b.WriteString(v)
			}
			if !strings.Contains(strings.ToLower(b.String()), wantQ) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	return writeJSONOutput(out, map[string]any{
		"kind":    kind,
		"records": filtered,
		"count":   len(filtered),
	})
}

func runAssetCatalogCreate(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset catalog create", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	kindArg := f.String("kind", "", "Catalog kind (database, image, repository, or plugin:<slug>:<key>)")
	name := f.String("name", "", "Asset display name")
	env := f.String("env", "", "Optional environment label")
	boundTarget := f.String("bound-target", "", "Optional bound agent target (<cluster>/<instance>)")
	var detailsFlag stringListFlag
	f.Var(&detailsFlag, "detail", "Repeatable key=value detail field required by the catalog kind")
	dryRun := f.Bool("dry-run", false, "Preview creation without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	kind, err := validateCatalogKindArg(*kindArg)
	if err != nil {
		return err
	}
	rowName := strings.TrimSpace(*name)
	if rowName == "" {
		return fmt.Errorf("--name is required")
	}
	details, err := parseKeyValuePairs(detailsFlag)
	if err != nil {
		return err
	}
	if len(details) == 0 {
		return fmt.Errorf("at least one --detail k=v is required")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	mutation := cliCatalogMutation{
		Op: "create",
		cliCatalogRow: cliCatalogRow{
			Kind:        kind,
			Name:        rowName,
			Environment: strings.TrimSpace(*env),
			Cluster:     cluster,
			Instance:    instance,
			Details:     details,
		},
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "asset.catalog.create",
			"dry_run": true,
			"record":  mutation.cliCatalogRow,
		})
	}
	rawReq, err := json.Marshal(mutation)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/catalog", nil, rawReq)
	if err != nil {
		return err
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return err
	}
	after, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return fmt.Errorf("created catalog record %q, but read-after-write verification failed: %w", resp.ID, err)
	}
	created, ok := findCatalogRecord(after, resp.ID)
	if !ok {
		return fmt.Errorf("created catalog record %q not found on read-after-write verification", resp.ID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "asset.catalog.create",
		"dry_run":  false,
		"id":       created.ID,
		"kind":     created.Kind,
		"revision": created.Revision,
		"verified": true,
		"record":   created,
	})
}

func runAssetCatalogUpdate(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset catalog update", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	kindArg := f.String("kind", "", "Catalog kind")
	id := f.String("id", "", "Catalog record ID")
	revFlag := f.Int64("revision", 0, "Expected revision (auto-read when 0)")
	name := f.String("name", "", "Updated display name (preserves existing when omitted)")
	env := f.String("env", "", "Updated environment label")
	clearEnv := f.Bool("clear-env", false, "Clear environment label")
	var detailsFlag stringListFlag
	f.Var(&detailsFlag, "detail", "Repeatable key=value detail field override")
	dryRun := f.Bool("dry-run", false, "Preview update without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	kind, err := validateCatalogKindArg(*kindArg)
	if err != nil {
		return err
	}
	recordID := strings.TrimSpace(*id)
	if recordID == "" {
		return fmt.Errorf("--id is required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	patchDetails, err := parseKeyValuePairs(detailsFlag)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	records, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return err
	}
	existing, ok := findCatalogRecord(records, recordID)
	if !ok {
		return fmt.Errorf("catalog_record_not_found: %s record %q not found or not visible", kind, recordID)
	}
	next := existing
	if strings.TrimSpace(*name) != "" {
		next.Name = strings.TrimSpace(*name)
	}
	if *clearEnv {
		next.Environment = ""
	} else if strings.TrimSpace(*env) != "" {
		next.Environment = strings.TrimSpace(*env)
	}
	mergedDetails := make(map[string]string, len(existing.Details)+len(patchDetails))
	for k, v := range existing.Details {
		mergedDetails[k] = v
	}
	for k, v := range patchDetails {
		mergedDetails[k] = v
	}
	next.Details = mergedDetails
	if *revFlag > 0 {
		next.Revision = *revFlag
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":            "asset.catalog.update",
			"dry_run":           true,
			"id":                next.ID,
			"kind":              next.Kind,
			"expected_revision": next.Revision,
			"before":            existing,
			"after":             next,
		})
	}
	rawReq, err := json.Marshal(cliCatalogMutation{Op: "update", cliCatalogRow: next})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/catalog", nil, rawReq); err != nil {
		return err
	}
	after, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return fmt.Errorf("updated catalog record %q, but read-after-write verification failed: %w", recordID, err)
	}
	updated, ok := findCatalogRecord(after, recordID)
	if !ok {
		return fmt.Errorf("updated catalog record %q missing on read-after-write verification", recordID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":            "asset.catalog.update",
		"dry_run":           false,
		"id":                updated.ID,
		"kind":              updated.Kind,
		"previous_revision": next.Revision,
		"revision":          updated.Revision,
		"verified":          true,
		"record":            updated,
	})
}

func runAssetCatalogDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset catalog delete", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	kindArg := f.String("kind", "", "Catalog kind")
	id := f.String("id", "", "Catalog record ID to delete")
	revFlag := f.Int64("revision", 0, "Expected revision (auto-read when 0)")
	dryRun := f.Bool("dry-run", false, "Preview deletion without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	kind, err := validateCatalogKindArg(*kindArg)
	if err != nil {
		return err
	}
	recordID := strings.TrimSpace(*id)
	if recordID == "" {
		return fmt.Errorf("--id is required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	records, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return err
	}
	existing, ok := findCatalogRecord(records, recordID)
	if !ok {
		return fmt.Errorf("catalog_record_not_found: %s record %q not found or not visible", kind, recordID)
	}
	expectedRev := existing.Revision
	if *revFlag > 0 {
		expectedRev = *revFlag
	}
	impact := []string{
		fmt.Sprintf("将删除 %s 目录资产「%s」（id=%s）", kind, existing.Name, existing.ID),
	}
	if existing.Cluster != "" {
		impact = append(impact, fmt.Sprintf("目标 %s/%s 的巡检注入与 target.json 将不再包含该资产", existing.Cluster, existing.Instance))
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":            "asset.catalog.delete",
			"dry_run":           true,
			"id":                existing.ID,
			"kind":              existing.Kind,
			"expected_revision": expectedRev,
			"record":            existing,
			"impact":            impact,
		})
	}
	rawReq, err := json.Marshal(cliCatalogMutation{
		Op: "delete",
		cliCatalogRow: cliCatalogRow{
			ID:       existing.ID,
			Kind:     existing.Kind,
			Revision: expectedRev,
		},
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/catalog", nil, rawReq); err != nil {
		return err
	}
	after, err := fetchCatalogRecords(gateway, token, kind)
	if err != nil {
		return fmt.Errorf("deleted catalog record %q, but read-after-write verification failed: %w", recordID, err)
	}
	if _, stillExists := findCatalogRecord(after, recordID); stillExists {
		return fmt.Errorf("catalog record %q still present after delete verification", recordID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":            "asset.catalog.delete",
		"dry_run":           false,
		"id":                existing.ID,
		"kind":              existing.Kind,
		"previous_revision": expectedRev,
		"deleted":           true,
		"verified":          true,
		"impact":            impact,
	})
}
