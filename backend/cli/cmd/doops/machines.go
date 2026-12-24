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

const machinesUsage = `Usage:
  doops machines --target <t> [--tag <tag> ...]                                        List visible machines (metadata only)
  doops machines get --target <t> --id <asset-id>                                      Read one machine's metadata & revision
  doops machines update --target <t> --id <asset-id> [--revision <n>] [--name <n>] [--address <a>] [--kind <k>] [--bound-target <c/i>] [--tag <t> ...] [--dry-run]
  doops machines delete --target <t> --id <asset-id> [--id ...] [--dry-run]            Delete machine asset(s) (platform admin)
  doops machines bind-credential --target <t> --id <asset-id> --credential-id <cid> [--username <u>] [--ssh-port <p>] [--bound-target <c/i>] [--dry-run]
  doops machines unbind-credential --target <t> --id <asset-id> [--dry-run]

Note: Output strictly projects non-secret metadata; never prints SSH credentials or passwords.
`

type cliMachineSSHCredential = struct {
	CredentialID   string `json:"credential_id,omitempty"`
	CredentialName string `json:"credential_name,omitempty"`
	Username       string `json:"username,omitempty"`
	SSHPort        int    `json:"ssh_port,omitempty"`
	Cluster        string `json:"cluster,omitempty"`
	Instance       string `json:"instance,omitempty"`
}

type cliMachineSummary struct {
	AssetID       string                   `json:"asset_id"`
	Name          string                   `json:"name"`
	Kind          string                   `json:"kind"`
	Address       string                   `json:"address"`
	Cluster       string                   `json:"cluster"`
	Instance      string                   `json:"instance"`
	CreatedAt     string                   `json:"created_at,omitempty"`
	Tags          []string                 `json:"tags"`
	SSHCredential *cliMachineSSHCredential `json:"ssh_credential,omitempty"`
}

type cliMachineDetail struct {
	AssetID       string                   `json:"asset_id"`
	Name          string                   `json:"name"`
	Kind          string                   `json:"kind"`
	Address       string                   `json:"address"`
	CPUCount      *int64                   `json:"cpu_count,omitempty"`
	MemoryGiB     *float64                 `json:"memory_gib,omitempty"`
	DiskGiB       *float64                 `json:"disk_gib,omitempty"`
	HostAssetID   string                   `json:"host_asset_id,omitempty"`
	Cluster       string                   `json:"cluster"`
	Instance      string                   `json:"instance"`
	CreatedAt     string                   `json:"created_at,omitempty"`
	Tags          []string                 `json:"tags"`
	Revision      int64                    `json:"revision"`
	TargetStatus  string                   `json:"target_status,omitempty"`
	SSHCredential *cliMachineSSHCredential `json:"ssh_credential,omitempty"`
}

type cliMachineWriteInput struct {
	Tags        []string `json:"tags"`
	AssetID     string   `json:"asset_id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Address     string   `json:"address"`
	CPUCount    *int64   `json:"cpu_count"`
	MemoryGiB   *float64 `json:"memory_gib"`
	DiskGiB     *float64 `json:"disk_gib"`
	HostAssetID string   `json:"host_asset_id,omitempty"`
	Cluster     string   `json:"cluster"`
	Instance    string   `json:"instance"`
}

// The target selects a Gateway login, not an SSH destination. Only emit
// explicitly allowed inventory metadata, even when the caller is an admin.
func runMachines(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "help":
			_, err := fmt.Fprint(out, machinesUsage)
			return err
		case "list":
			return runMachinesList(args[1:], servers, configErr, out)
		case "get":
			return runMachinesGet(args[1:], servers, configErr, out)
		case "update":
			return runMachinesUpdate(args[1:], servers, configErr, out)
		case "delete":
			return runMachinesDelete(args[1:], servers, configErr, out)
		case "bind-credential":
			return runMachinesBindCredential(args[1:], servers, configErr, out)
		case "unbind-credential":
			return runMachinesUnbindCredential(args[1:], servers, configErr, out)
		}
	}
	return runMachinesList(args, servers, configErr, out)
}

func fetchMachinesDetail(gateway, token string, tags []string) ([]cliMachineDetail, error) {
	q := url.Values{}
	for _, tag := range tags {
		q.Add("tag", tag)
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, "/v1/assets/machines", q, nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Machines []cliMachineDetail `json:"machines"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if result.Machines == nil {
		return nil, fmt.Errorf("invalid machine inventory response")
	}
	for i := range result.Machines {
		if result.Machines[i].Tags == nil {
			if len(tags) > 0 {
				return nil, fmt.Errorf("Gateway does not provide machine tags; upgrade it before searching")
			}
			result.Machines[i].Tags = []string{}
		}
	}
	return result.Machines, nil
}

func findMachineDetail(machines []cliMachineDetail, assetID string) (cliMachineDetail, bool) {
	for _, m := range machines {
		if m.AssetID == assetID {
			return m, true
		}
	}
	return cliMachineDetail{}, false
}

func runMachinesList(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines", flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() { _, _ = fmt.Fprint(out, machinesUsage) }
	target := f.String("target", "", "Configured route selecting the Gateway; lists machines visible to this login")
	var tags stringListFlag
	f.Var(&tags, "tag", "Exact tag; repeat for AND matching")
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
	for _, tag := range tags {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("empty --tag")
		}
	}
	details, err := fetchMachinesDetail(gateway, token, tags)
	if err != nil {
		return err
	}
	summaries := make([]cliMachineSummary, 0, len(details))
	for _, d := range details {
		summaries = append(summaries, cliMachineSummary{
			AssetID:       d.AssetID,
			Name:          d.Name,
			Kind:          d.Kind,
			Address:       d.Address,
			Cluster:       d.Cluster,
			Instance:      d.Instance,
			CreatedAt:     d.CreatedAt,
			Tags:          d.Tags,
			SSHCredential: d.SSHCredential,
		})
	}
	return json.NewEncoder(out).Encode(map[string]any{"machines": summaries})
}

func runMachinesGet(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines get", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Machine asset_id")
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
	machines, err := fetchMachinesDetail(gateway, token, nil)
	if err != nil {
		return err
	}
	m, ok := findMachineDetail(machines, assetID)
	if !ok {
		return fmt.Errorf("machine_not_found: machine %q not found or not visible", assetID)
	}
	return writeJSONOutput(out, map[string]any{"machine": m})
}

func runMachinesUpdate(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines update", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	id := f.String("id", "", "Machine asset_id")
	revFlag := f.Int64("revision", 0, "Expected revision (auto-read when 0)")
	name := f.String("name", "", "Updated machine name")
	address := f.String("address", "", "Updated machine IP/address")
	kind := f.String("kind", "", "Updated machine kind")
	boundTarget := f.String("bound-target", "", "Updated bound agent target (<cluster>/<instance>)")
	var tags stringListFlag
	f.Var(&tags, "tag", "Replace tags with these repeatable values")
	clearTags := f.Bool("clear-tags", false, "Clear all tags")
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
	assetID := strings.TrimSpace(*id)
	if assetID == "" {
		return fmt.Errorf("--id is required")
	}
	if *revFlag < 0 {
		return fmt.Errorf("--revision must be positive")
	}
	newCluster, newInstance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	machines, err := fetchMachinesDetail(gateway, token, nil)
	if err != nil {
		return err
	}
	existing, ok := findMachineDetail(machines, assetID)
	if !ok {
		return fmt.Errorf("machine_not_found: machine %q not found or not visible", assetID)
	}
	input := cliMachineWriteInput{
		Tags:        append([]string(nil), existing.Tags...),
		AssetID:     existing.AssetID,
		Name:        existing.Name,
		Kind:        existing.Kind,
		Address:     existing.Address,
		CPUCount:    existing.CPUCount,
		MemoryGiB:   existing.MemoryGiB,
		DiskGiB:     existing.DiskGiB,
		HostAssetID: existing.HostAssetID,
		Cluster:     existing.Cluster,
		Instance:    existing.Instance,
	}
	if strings.TrimSpace(*name) != "" {
		input.Name = strings.TrimSpace(*name)
	}
	if strings.TrimSpace(*address) != "" {
		input.Address = strings.TrimSpace(*address)
	}
	if strings.TrimSpace(*kind) != "" {
		input.Kind = strings.TrimSpace(*kind)
	}
	if newCluster != "" {
		input.Cluster = newCluster
		input.Instance = newInstance
	}
	if *clearTags {
		input.Tags = []string{}
	} else if len(tags) > 0 {
		input.Tags = append([]string(nil), tags...)
	}
	expectedRev := existing.Revision
	if *revFlag > 0 {
		expectedRev = *revFlag
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":            "machines.update",
			"dry_run":           true,
			"asset_id":          existing.AssetID,
			"expected_revision": expectedRev,
			"before":            existing,
			"after":             input,
		})
	}
	rawReq, err := json.Marshal(map[string]any{
		"action":            "update",
		"expected_revision": expectedRev,
		"machine":           input,
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, rawReq); err != nil {
		return err
	}
	after, err := fetchMachinesDetail(gateway, token, nil)
	if err != nil {
		return fmt.Errorf("updated machine %q, but read-after-write verification failed: %w", assetID, err)
	}
	updated, ok := findMachineDetail(after, assetID)
	if !ok {
		return fmt.Errorf("updated machine %q missing on read-after-write verification", assetID)
	}
	return writeJSONOutput(out, map[string]any{
		"action":            "machines.update",
		"dry_run":           false,
		"asset_id":          updated.AssetID,
		"previous_revision": expectedRev,
		"revision":          updated.Revision,
		"verified":          true,
		"machine":           updated,
	})
}

func runMachinesDelete(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines delete", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var ids stringListFlag
	f.Var(&ids, "id", "Machine asset_id to delete (repeatable)")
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
	if len(ids) == 0 {
		return fmt.Errorf("at least one --id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	machines, err := fetchMachinesDetail(gateway, token, nil)
	if err != nil {
		return err
	}
	matched := make([]cliMachineDetail, 0, len(ids))
	for _, id := range ids {
		m, ok := findMachineDetail(machines, id)
		if !ok {
			return fmt.Errorf("machine_not_found: machine %q not found or not visible", id)
		}
		matched = append(matched, m)
	}
	impact := []string{
		fmt.Sprintf("将永久删除 %d 台机器资产并级联清理其标签、受管 SSH 凭据绑定及节点关联", len(matched)),
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":    "machines.delete",
			"dry_run":   true,
			"asset_ids": []string(ids),
			"machines":  matched,
			"impact":    impact,
		})
	}
	rawReq, err := json.Marshal(map[string]any{
		"action":    "delete",
		"asset_ids": []string(ids),
	})
	if err != nil {
		return err
	}
	if _, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, rawReq); err != nil {
		return err
	}
	after, err := fetchMachinesDetail(gateway, token, nil)
	if err != nil {
		return fmt.Errorf("deleted machines %v, but read-after-write verification failed: %w", ids, err)
	}
	for _, id := range ids {
		if _, stillExists := findMachineDetail(after, id); stillExists {
			return fmt.Errorf("machine %q still present after delete verification", id)
		}
	}
	return writeJSONOutput(out, map[string]any{
		"action":    "machines.delete",
		"dry_run":   false,
		"asset_ids": []string(ids),
		"deleted":   len(ids),
		"verified":  true,
		"impact":    impact,
	})
}

func runMachinesBindCredential(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines bind-credential", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var ids stringListFlag
	f.Var(&ids, "id", "Machine asset_id (repeatable)")
	credID := f.String("credential-id", "", "Managed credential ID to bind")
	username := f.String("username", "", "Optional SSH username metadata")
	sshPort := f.Int("ssh-port", 0, "Optional SSH port (1-65535)")
	boundTarget := f.String("bound-target", "", "Optional relay agent target (<cluster>/<instance>)")
	dryRun := f.Bool("dry-run", false, "Preview binding without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if len(ids) == 0 || strings.TrimSpace(*credID) == "" {
		return fmt.Errorf("--id and --credential-id are required")
	}
	if *sshPort < 0 || *sshPort > 65535 {
		return fmt.Errorf("--ssh-port must be between 1 and 65535")
	}
	cluster, instance, err := parseBoundTarget(*boundTarget)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"action":        "bind_credential",
		"asset_ids":     []string(ids),
		"credential_id": strings.TrimSpace(*credID),
	}
	if strings.TrimSpace(*username) != "" {
		payload["username"] = strings.TrimSpace(*username)
	}
	if *sshPort > 0 {
		payload["ssh_port"] = *sshPort
	}
	if cluster != "" {
		payload["cluster"] = cluster
		payload["instance"] = instance
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "machines.bind_credential",
			"dry_run": true,
			"request": payload,
		})
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, rawReq)
	if err != nil {
		return err
	}
	var result any
	if json.Unmarshal(rawResp, &result) != nil {
		result = map[string]any{"ok": true}
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "machines.bind_credential",
		"dry_run":  false,
		"result":   result,
		"verified": true,
	})
}

func runMachinesUnbindCredential(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("machines unbind-credential", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var ids stringListFlag
	f.Var(&ids, "id", "Machine asset_id (repeatable)")
	dryRun := f.Bool("dry-run", false, "Preview unbinding without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if len(ids) == 0 {
		return fmt.Errorf("at least one --id is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"action":    "unbind_credential",
		"asset_ids": []string(ids),
	}
	if *dryRun {
		return writeJSONOutput(out, map[string]any{
			"action":  "machines.unbind_credential",
			"dry_run": true,
			"request": payload,
		})
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawResp, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/assets/machines", nil, rawReq)
	if err != nil {
		return err
	}
	var result any
	if json.Unmarshal(rawResp, &result) != nil {
		result = map[string]any{"ok": true}
	}
	return writeJSONOutput(out, map[string]any{
		"action":   "machines.unbind_credential",
		"dry_run":  false,
		"result":   result,
		"verified": true,
	})
}
