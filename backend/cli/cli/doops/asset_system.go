package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const assetSystemUsage = `Usage:
  doops asset system list           --target <t> [--url <url>] [--domain <host>] [--bound-target <c/i>] [--q <keyword>]
  doops asset system get            --target <t> --id <asset-id>
  doops asset system create         --target <t> --id <asset-id> --name <name> --owner <owner> [--inactive] [--dry-run]
  doops asset system delete         --target <t> --id <asset-id> [--revision <n>] [--dry-run]
  doops asset system website-add    --target <t> --id <asset-id> --name <site-name> --url <url> [--env <env>] [--bound-target <c/i>] [--revision <n>] [--dry-run]
  doops asset system website-remove --target <t> [--id <asset-id>] --url <url> [--bound-target <c/i>] [--revision <n>] [--delete-empty-system] [--dry-run]

Note: Website probe targets (DOOPS_INSPECT_URLS for inspect-app-web / attack-surface-scan)
are stored under business systems (/v1/assets/systems). Write operations require a
platform admin Gateway login and enforce expected_revision optimistic locking.
`

type cliBusinessWebsite struct {
	Name        string   `json:"name"`
	Environment string   `json:"environment,omitempty"`
	Scheme      string   `json:"scheme"`
	Domain      string   `json:"domain"`
	Path        string   `json:"path"`
	Cluster     string   `json:"cluster,omitempty"`
	Instance    string   `json:"instance,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

type cliBusinessDeployment struct {
	Cluster     string `json:"cluster"`
	Instance    string `json:"instance"`
	Namespace   string `json:"namespace"`
	Application string `json:"application"`
	Database    string `json:"database"`
	VerifiedAt  string `json:"verified_at,omitempty"`
}

type cliBusinessSystem struct {
	AssetID     string                  `json:"asset_id"`
	Name        string                  `json:"name"`
	Owner       string                  `json:"owner"`
	Active      bool                    `json:"active"`
	Revision    int64                   `json:"revision"`
	Deployments []cliBusinessDeployment `json:"deployments"`
	Websites    []cliBusinessWebsite    `json:"websites"`
}

type cliBusinessSystemWriteInput struct {
	AssetID  string               `json:"asset_id"`
	Name     string               `json:"name"`
	Owner    string               `json:"owner"`
	Active   *bool                `json:"active"`
	Websites []cliBusinessWebsite `json:"websites"`
	// Deployments intentionally omitted (nil) on website updates so Gateway
	// preserves existing deployments and their server-recorded verified_at timestamps.
}

type cliBusinessInventoryPost struct {
	Action           string                       `json:"action"`
	AssetID          string                       `json:"asset_id,omitempty"`
	System           *cliBusinessSystemWriteInput `json:"system,omitempty"`
	ExpectedRevision *int64                       `json:"expected_revision,omitempty"`
}

func runAssetSystemCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, assetSystemUsage)
		return err
	}
	switch args[0] {
	case "list":
		return runAssetSystemList(args[1:], servers, configErr, out)
	case "get":
		return runAssetSystemGet(args[1:], servers, configErr, out)
	case "create":
		return runAssetSystemCreate(args[1:], servers, configErr, out)
	case "delete":
		return runAssetSystemDelete(args[1:], servers, configErr, out)
	case "website-add":
		return runAssetSystemWebsiteAdd(args[1:], servers, configErr, out)
	case "website-remove":
		return runAssetSystemWebsiteRemove(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown asset system subcommand %q", args[0])
	}
}

func fetchBusinessSystems(gateway, token string) ([]cliBusinessSystem, error) {
	raw, err := gatewayControlPlaneRequest(http.MethodGet, gateway, token, "/v1/assets/systems", nil, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Systems []cliBusinessSystem `json:"systems"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode /v1/assets/systems response: %w", err)
	}
	if resp.Systems == nil {
		resp.Systems = []cliBusinessSystem{}
	}
	return resp.Systems, nil
}

func findBusinessSystem(systems []cliBusinessSystem, assetID string) (cliBusinessSystem, bool) {
	for _, s := range systems {
		if s.AssetID == assetID {
			return s, true
		}
	}
	return cliBusinessSystem{}, false
}

func runAssetSystemList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system list", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	urlFilter := f.String("url", "", "Filter by exact canonical website URL (http(s)://host[/path])")
	domainFilter := f.String("domain", "", "Filter by website domain (case-insensitive)")
	boundTarget := f.String("bound-target", "", "Filter by bound agent target (<cluster>/<instance>)")
	query := f.String("q", "", "Case-insensitive substring match against asset_id, name, owner, or website URL/name")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	var wantURL string
	if strings.TrimSpace(*urlFilter) != "" {
		norm, err := normalizeWebsiteURL(*urlFilter)
		if err != nil {
			return err
		}
		wantURL = norm.Canonical
	}
	wantCluster, wantInstance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	wantDomain := strings.ToLower(strings.TrimSpace(*domainFilter))
	wantQ := strings.ToLower(strings.TrimSpace(*query))

	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	systems, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return err
	}

	type websiteMatch struct {
		AssetID     string             `json:"asset_id"`
		SystemName  string             `json:"system_name"`
		Revision    int64              `json:"revision"`
		Website     cliBusinessWebsite `json:"website"`
		Canonical   string             `json:"canonical_url"`
		SitesTotal  int                `json:"system_websites_count"`
		DeployTotal int                `json:"system_deployments_count"`
	}

	filtered := make([]cliBusinessSystem, 0, len(systems))
	matches := make([]websiteMatch, 0)
	for _, s := range systems {
		siteMatched := false
		for _, w := range s.Websites {
			canon := canonicalWebsiteIdentity(w.Scheme, w.Domain, w.Path)
			if wantURL != "" && canon != wantURL {
				continue
			}
			if wantDomain != "" && strings.ToLower(w.Domain) != wantDomain {
				continue
			}
			if wantCluster != "" && (w.Cluster != wantCluster || w.Instance != wantInstance) {
				continue
			}
			if wantQ != "" && !strings.Contains(strings.ToLower(canon+" "+w.Name+" "+s.AssetID+" "+s.Name+" "+s.Owner), wantQ) {
				continue
			}
			siteMatched = true
			if wantURL != "" || wantDomain != "" {
				matches = append(matches, websiteMatch{
					AssetID:     s.AssetID,
					SystemName:  s.Name,
					Revision:    s.Revision,
					Website:     w,
					Canonical:   canon,
					SitesTotal:  len(s.Websites),
					DeployTotal: len(s.Deployments),
				})
			}
		}
		if wantURL != "" || wantDomain != "" {
			if siteMatched {
				filtered = append(filtered, s)
			}
			continue
		}
		if wantCluster != "" {
			depMatched := false
			for _, d := range s.Deployments {
				if d.Cluster == wantCluster && d.Instance == wantInstance {
					depMatched = true
					break
				}
			}
			if !siteMatched && !depMatched {
				continue
			}
		}
		if wantQ != "" {
			haystack := strings.ToLower(s.AssetID + " " + s.Name + " " + s.Owner)
			if !siteMatched && !strings.Contains(haystack, wantQ) {
				continue
			}
		}
		filtered = append(filtered, s)
	}

	payload := map[string]any{
		"systems": filtered,
		"count":   len(filtered),
	}
	if wantURL != "" || wantDomain != "" {
		payload["matched_websites"] = matches
	}
	return writeJSONOutput(out, payload)
}

func runAssetSystemGet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system get", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Business system asset_id")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	assetID := strings.TrimSpace(*id)
	if assetID == "" {
		return fmt.Errorf("--id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	systems, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return err
	}
	sys, ok := findBusinessSystem(systems, assetID)
	if !ok {
		return fmt.Errorf("system_not_found: business system %q not found or not visible to current login", assetID)
	}
	return writeJSONOutput(out, map[string]any{"system": sys})
}

func runAssetSystemCreate(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system create", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Business system asset_id")
	name := f.String("name", "", "Business system display name")
	owner := f.String("owner", "", "Business system owner")
	inactive := f.Bool("inactive", false, "Create as inactive (default active=true)")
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
	assetID := strings.TrimSpace(*id)
	sysName := strings.TrimSpace(*name)
	sysOwner := strings.TrimSpace(*owner)
	if assetID == "" || sysName == "" || sysOwner == "" {
		return fmt.Errorf("--id, --name, and --owner are required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	active := !*inactive
	reqBody := cliBusinessInventoryPost{
		Action: "create",
		System: &cliBusinessSystemWriteInput{
			AssetID:  assetID,
			Name:     sysName,
			Owner:    sysOwner,
			Active:   &active,
			Websites: []cliBusinessWebsite{},
		},
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "asset.system.create",
			"dry_run": true,
			"system":  reqBody.System,
		})
	}
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, rawReq)
	if err != nil {
		return err
	}
	var resp struct {
		AssetID  string `json:"asset_id"`
		Revision int64  `json:"revision"`
	}
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		return err
	}
	after, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return fmt.Errorf("created system %q (revision %d), but read-after-write verification failed: %w", assetID, resp.Revision, err)
	}
	created, ok := findBusinessSystem(after, assetID)
	if !ok {
		return fmt.Errorf("created system %q was not returned on read-after-write verification", assetID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "asset.system.create",
		"dry_run":  false,
		"asset_id": created.AssetID,
		"revision": created.Revision,
		"verified": true,
		"system":   created,
	})
}

func runAssetSystemDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system delete", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Business system asset_id to delete")
	revFlag := f.Int64("revision", 0, "Expected revision for optimistic locking (auto-read when 0)")
	dryRun := f.Bool("dry-run", false, "Preview deletion and impact without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	assetID := strings.TrimSpace(*id)
	if assetID == "" {
		return fmt.Errorf("--id is required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	systems, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return err
	}
	sys, ok := findBusinessSystem(systems, assetID)
	if !ok {
		return fmt.Errorf("system_not_found: business system %q not found or not visible", assetID)
	}
	expectedRev := sys.Revision
	if *revFlag > 0 {
		expectedRev = *revFlag
	}
	impact := []string{
		fmt.Sprintf("将永久删除业务系统「%s」（%s）及其名下 %d 个网站入口、%d 条部署关联", sys.Name, sys.AssetID, len(sys.Websites), len(sys.Deployments)),
	}
	if len(sys.Websites) > 0 {
		impact = append(impact, "下次 inspect-app-web / attack-surface-scan 巡检将不再探活该系统下的任何站点")
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":            "asset.system.delete",
			"dry_run":           true,
			"asset_id":          sys.AssetID,
			"system_name":       sys.Name,
			"expected_revision": expectedRev,
			"websites_count":    len(sys.Websites),
			"deployments_count": len(sys.Deployments),
			"impact":            impact,
		})
	}
	rawReq, err := json.Marshal(cliBusinessInventoryPost{
		Action:           "delete",
		AssetID:          sys.AssetID,
		ExpectedRevision: &expectedRev,
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, rawReq); err != nil {
		return err
	}
	after, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return fmt.Errorf("deleted system %q, but read-after-write verification failed: %w", sys.AssetID, err)
	}
	if _, stillExists := findBusinessSystem(after, sys.AssetID); stillExists {
		return fmt.Errorf("system %q still present after delete verification", sys.AssetID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":            "asset.system.delete",
		"dry_run":           false,
		"asset_id":          sys.AssetID,
		"system_name":       sys.Name,
		"previous_revision": expectedRev,
		"deleted":           true,
		"verified":          true,
		"impact":            impact,
	})
}

func runAssetSystemWebsiteAdd(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system website-add", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Business system asset_id")
	siteName := f.String("name", "", "Website display name")
	rawURL := f.String("url", "", "Website URL (http(s)://host[/path])")
	env := f.String("env", "", "Optional environment label")
	boundTarget := f.String("bound-target", "", "Optional bound agent target (<cluster>/<instance>)")
	revFlag := f.Int64("revision", 0, "Expected revision for optimistic locking (auto-read when 0)")
	dryRun := f.Bool("dry-run", false, "Preview change without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	assetID := strings.TrimSpace(*id)
	name := strings.TrimSpace(*siteName)
	if assetID == "" || name == "" || strings.TrimSpace(*rawURL) == "" {
		return fmt.Errorf("--id, --name, and --url are required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	norm, err := normalizeWebsiteURL(*rawURL)
	if err != nil {
		return err
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	systems, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return err
	}
	sys, ok := findBusinessSystem(systems, assetID)
	if !ok {
		return fmt.Errorf("system_not_found: business system %q not found or not visible", assetID)
	}
	for _, existing := range sys.Websites {
		if canonicalWebsiteIdentity(existing.Scheme, existing.Domain, existing.Path) == norm.Canonical {
			return fmt.Errorf("duplicate_website: %s already exists in system %q", norm.Canonical, sys.AssetID)
		}
	}
	newSite := cliBusinessWebsite{
		Name:        name,
		Environment: strings.TrimSpace(*env),
		Scheme:      norm.Scheme,
		Domain:      norm.Domain,
		Path:        norm.Path,
		Cluster:     cluster,
		Instance:    instance,
	}
	nextSites := append(append([]cliBusinessWebsite(nil), sys.Websites...), newSite)
	expectedRev := sys.Revision
	if *revFlag > 0 {
		expectedRev = *revFlag
	}
	impact := []string{
		fmt.Sprintf("向业务系统「%s」（%s）新增网站入口 %s", sys.Name, sys.AssetID, norm.Canonical),
	}
	if cluster != "" {
		impact = append(impact, fmt.Sprintf("目标 %s/%s 的 inspect-app-web / attack-surface-scan 巡检及 target.json 将纳入该站点", cluster, instance))
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":            "asset.system.website_add",
			"dry_run":           true,
			"asset_id":          sys.AssetID,
			"system_name":       sys.Name,
			"expected_revision": expectedRev,
			"added_website":     newSite,
			"canonical_url":     norm.Canonical,
			"websites_count":    len(nextSites),
			"impact":            impact,
		})
	}
	active := sys.Active
	rawReq, err := json.Marshal(cliBusinessInventoryPost{
		Action:           "update",
		ExpectedRevision: &expectedRev,
		System: &cliBusinessSystemWriteInput{
			AssetID:  sys.AssetID,
			Name:     sys.Name,
			Owner:    sys.Owner,
			Active:   &active,
			Websites: nextSites,
		},
	})
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, rawReq)
	if err != nil {
		return err
	}
	var resp struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(rawResp, &resp)

	after, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return fmt.Errorf("added website %s, but read-after-write verification failed: %w", norm.Canonical, err)
	}
	updated, ok := findBusinessSystem(after, sys.AssetID)
	if !ok {
		return fmt.Errorf("system %q missing on read-after-write verification", sys.AssetID)
	}
	found := false
	for _, w := range updated.Websites {
		if canonicalWebsiteIdentity(w.Scheme, w.Domain, w.Path) == norm.Canonical {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("website %s not found on read-after-write verification", norm.Canonical)
	}
	return writeJSONOutput(out, map[string]any{
		"action":            "asset.system.website_add",
		"dry_run":           false,
		"asset_id":          updated.AssetID,
		"system_name":       updated.Name,
		"added_website":     newSite,
		"canonical_url":     norm.Canonical,
		"previous_revision": expectedRev,
		"revision":          updated.Revision,
		"websites_count":    len(updated.Websites),
		"verified":          true,
		"impact":            impact,
	})
}

func runAssetSystemWebsiteRemove(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("asset system website-remove", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Business system asset_id (optional when URL matches uniquely)")
	rawURL := f.String("url", "", "Website URL to remove (http(s)://host[/path])")
	boundTarget := f.String("bound-target", "", "Optional bound agent target (<cluster>/<instance>) to disambiguate")
	revFlag := f.Int64("revision", 0, "Expected revision for optimistic locking (auto-read when 0)")
	deleteEmpty := f.Bool("delete-empty-system", false, "Also delete the business system if removing this site leaves 0 websites and 0 deployments")
	dryRun := f.Bool("dry-run", false, "Preview removal and impact without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if strings.TrimSpace(*rawURL) == "" {
		return fmt.Errorf("--url is required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	norm, err := normalizeWebsiteURL(*rawURL)
	if err != nil {
		return err
	}
	wantCluster, wantInstance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	wantID := strings.TrimSpace(*id)

	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	systems, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return err
	}

	type candidate struct {
		system    cliBusinessSystem
		siteIndex int
		site      cliBusinessWebsite
	}
	var candidates []candidate
	for _, s := range systems {
		if wantID != "" && s.AssetID != wantID {
			continue
		}
		for idx, w := range s.Websites {
			if canonicalWebsiteIdentity(w.Scheme, w.Domain, w.Path) != norm.Canonical {
				continue
			}
			if wantCluster != "" && (w.Cluster != wantCluster || w.Instance != wantInstance) {
				continue
			}
			candidates = append(candidates, candidate{system: s, siteIndex: idx, site: w})
		}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("website_not_found: no registered website matching %s (check --id / --bound-target or permissions)", norm.Canonical)
	}
	if len(candidates) > 1 {
		parts := make([]string, 0, len(candidates))
		for _, c := range candidates {
			bound := "unbound"
			if c.site.Cluster != "" {
				bound = c.site.Cluster + "/" + c.site.Instance
			}
			parts = append(parts, fmt.Sprintf("asset_id=%s(name=%s,target=%s,revision=%d)", c.system.AssetID, c.system.Name, bound, c.system.Revision))
		}
		return fmt.Errorf("ambiguous_website_match: %s matched %d systems (%s); re-run with --id (and --bound-target if needed)", norm.Canonical, len(candidates), strings.Join(parts, "; "))
	}

	chosen := candidates[0]
	sys := chosen.system
	removed := chosen.site
	remaining := make([]cliBusinessWebsite, 0, len(sys.Websites)-1)
	for idx, w := range sys.Websites {
		if idx != chosen.siteIndex {
			remaining = append(remaining, w)
		}
	}
	expectedRev := sys.Revision
	if *revFlag > 0 {
		expectedRev = *revFlag
	}
	becomesEmpty := len(remaining) == 0 && len(sys.Deployments) == 0
	willDeleteSystem := becomesEmpty && *deleteEmpty

	impact := []string{
		fmt.Sprintf("下次 inspect-app-web / attack-surface-scan 巡检将不再探活 %s", norm.Canonical),
	}
	if removed.Cluster != "" {
		impact = append(impact, fmt.Sprintf("目标 %s/%s 的 target.json 将自动移除该站点条目", removed.Cluster, removed.Instance))
	}
	if willDeleteSystem {
		impact = append(impact, fmt.Sprintf("业务系统「%s」（%s）剩余 0 站点与 0 部署，将一并删除整套系统", sys.Name, sys.AssetID))
	} else {
		impact = append(impact, fmt.Sprintf("业务系统「%s」（%s）内其余 %d 个网站与 %d 条部署不受影响，历史巡检报告保留", sys.Name, sys.AssetID, len(remaining), len(sys.Deployments)))
	}

	nextCmd := ""
	if removed.Cluster != "" {
		nextCmd = fmt.Sprintf("doops monitor runs trigger --target %s --skill inspect-app-web --bound-target %s/%s --wait", strings.TrimSpace(*target), removed.Cluster, removed.Instance)
	}

	if *dryRun {
		resp := map[string]any{
			"action":                   "asset.system.website_remove",
			"dry_run":                  true,
			"asset_id":                 sys.AssetID,
			"system_name":              sys.Name,
			"expected_revision":        expectedRev,
			"removed_website":          removed,
			"canonical_url":            norm.Canonical,
			"remaining_websites_count": len(remaining),
			"deployments_count":        len(sys.Deployments),
			"will_delete_system":       willDeleteSystem,
			"impact":                   impact,
		}
		if becomesEmpty && !willDeleteSystem {
			resp["empty_system_warning"] = true
		}
		if nextCmd != "" {
			resp["next"] = nextCmd
		}
		return writeJSONOutput(out, resp)
	}

	var postBody cliBusinessInventoryPost
	if willDeleteSystem {
		postBody = cliBusinessInventoryPost{
			Action:           "delete",
			AssetID:          sys.AssetID,
			ExpectedRevision: &expectedRev,
		}
	} else {
		active := sys.Active
		postBody = cliBusinessInventoryPost{
			Action:           "update",
			ExpectedRevision: &expectedRev,
			System: &cliBusinessSystemWriteInput{
				AssetID:  sys.AssetID,
				Name:     sys.Name,
				Owner:    sys.Owner,
				Active:   &active,
				Websites: remaining,
			},
		}
	}
	rawReq, err := json.Marshal(postBody)
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/systems", nil, rawReq); err != nil {
		return err
	}

	after, err := fetchBusinessSystems(gateway, token)
	if err != nil {
		return fmt.Errorf("removed website %s, but read-after-write verification failed: %w", norm.Canonical, err)
	}
	updated, exists := findBusinessSystem(after, sys.AssetID)
	if willDeleteSystem {
		if exists {
			return fmt.Errorf("system %q still present after delete verification", sys.AssetID)
		}
	} else {
		if !exists {
			return fmt.Errorf("system %q missing on read-after-write verification", sys.AssetID)
		}
		for _, w := range updated.Websites {
			if canonicalWebsiteIdentity(w.Scheme, w.Domain, w.Path) == norm.Canonical {
				return fmt.Errorf("website %s still present on read-after-write verification", norm.Canonical)
			}
		}
	}

	resp := map[string]any{
		"action":                   "asset.system.website_remove",
		"dry_run":                  false,
		"asset_id":                 sys.AssetID,
		"system_name":              sys.Name,
		"removed_website":          removed,
		"canonical_url":            norm.Canonical,
		"remaining_websites_count": len(remaining),
		"deployments_count":        len(sys.Deployments),
		"previous_revision":        expectedRev,
		"system_deleted":           willDeleteSystem,
		"verified":                 true,
		"impact":                   impact,
	}
	if !willDeleteSystem {
		resp["revision"] = updated.Revision
	}
	if becomesEmpty && !willDeleteSystem {
		resp["empty_system_warning"] = true
	}
	if nextCmd != "" {
		resp["next"] = nextCmd
	}
	return writeJSONOutput(out, resp)
}
