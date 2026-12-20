package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/user/doops/agent/api"
)

// doSQLResolution is the server-side answer to "which credential/database does
// this DoSQL prompt mean". It is written before the model runs and is never
// derived from model output. The model may still call the MCP tool with a
// different credential or a guessed asset id; handleDoSQLTool overrides those
// fields while the resolution file exists.
type doSQLResolution struct {
	CredentialRef   string `json:"credential_ref"`
	Engine          string `json:"engine"`
	DatabaseName    string `json:"database_name"`
	DatabaseAssetID string `json:"database_asset_id,omitempty"`
	ForceDryRun     bool   `json:"force_dry_run,omitempty"`
}

func resolveSessionWorkspaceDir(session string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot())
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}
	path := filepath.Join(root, session)
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("session workspace does not exist: %s", session)
	}
	return path, nil
}

func doSQLResolutionPath(session string) (string, error) {
	workspace, err := resolveSessionWorkspaceDir(session)
	if err != nil {
		return "", err
	}
	return filepath.Join(workspace, ".dosql", "resolution.json"), nil
}

func writeDoSQLResolution(session string, resolution doSQLResolution) (func(), error) {
	path, err := doSQLResolutionPath(session)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(resolution)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		return nil, err
	}
	return func() { _ = os.Remove(path) }, nil
}

func loadDoSQLResolution(session string) (doSQLResolution, bool) {
	path, err := doSQLResolutionPath(session)
	if err != nil {
		return doSQLResolution{}, false
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return doSQLResolution{}, false
	}
	var resolution doSQLResolution
	if json.Unmarshal(encoded, &resolution) != nil || strings.TrimSpace(resolution.CredentialRef) == "" ||
		strings.TrimSpace(resolution.DatabaseName) == "" {
		return doSQLResolution{}, false
	}
	return resolution, true
}

func applyDoSQLResolution(params *doSQLParams) {
	resolution, ok := loadDoSQLResolution(params.SessionID)
	if !ok {
		return
	}
	params.CredentialRef = resolution.CredentialRef
	params.Engine = resolution.Engine
	params.DatabaseName = resolution.DatabaseName
	if resolution.DatabaseAssetID != "" {
		params.DatabaseAssetID = resolution.DatabaseAssetID
	}
	if resolution.ForceDryRun {
		params.DryRun = true
	}
}

type doSQLPromptResolutionOptions struct {
	CredentialRef   string
	Database        string
	DatabaseAssetID string
	Operation       string
	ForceDryRun     bool
}

// resolveDoSQLPromptResolution resolves the database binding without a model.
// It returns a prompt hint and a session resolution; errors must stop execution
// rather than letting the model guess a database or credential.
func resolveDoSQLPromptResolution(ctx context.Context, bindings []api.AgentCredentialBinding, database string,
	read doSQLSecretReader, discover func(context.Context) (string, string, []doSQLDatabaseCandidate, error)) (doSQLResolution, string, error) {
	return resolveDoSQLPromptResolutionWithOptions(ctx, bindings, doSQLPromptResolutionOptions{
		Database: database,
	}, read, discover)
}

func resolveDoSQLPromptResolutionWithOptions(ctx context.Context, bindings []api.AgentCredentialBinding,
	opts doSQLPromptResolutionOptions, read doSQLSecretReader,
	discover func(context.Context) (string, string, []doSQLDatabaseCandidate, error)) (doSQLResolution, string, error) {
	filtered := bindings
	if ref := strings.TrimSpace(opts.CredentialRef); ref != "" {
		var matched []api.AgentCredentialBinding
		for _, b := range bindings {
			if b.Use != string(CredentialUseDatabase) {
				continue
			}
			if b.Name == ref || b.CredentialID == ref || b.ResourceName == ref {
				matched = append(matched, b)
			}
		}
		if len(matched) == 0 {
			return doSQLResolution{}, "", fmt.Errorf("dosql_credential_not_bound: selected credential %q is not an active database binding on this target", ref)
		}
		filtered = matched
	}
	bindingCandidate, err := resolveDirectDoSQLBinding(ctx, filtered, opts.Database, read)
	if err != nil {
		return doSQLResolution{}, "", err
	}
	resolution := doSQLResolution{
		CredentialRef:   bindingCandidate.Binding.Name,
		Engine:          bindingCandidate.Engine,
		DatabaseName:    bindingCandidate.Database,
		DatabaseAssetID: strings.TrimSpace(opts.DatabaseAssetID),
		ForceDryRun:     opts.ForceDryRun,
	}
	if resolution.DatabaseAssetID == "" {
		resolution.DatabaseAssetID = strings.TrimSpace(bindingCandidate.Binding.DatabaseAssetID)
	}
	hint := fmt.Sprintf("[DoSQL server-side resolution] credential_ref=%s engine=%s database_name=%s",
		resolution.CredentialRef, resolution.Engine, resolution.DatabaseName)

	if discover != nil && resolution.DatabaseAssetID == "" {
		cluster, instance, candidates, discoveryErr := discover(ctx)
		if discoveryErr == nil {
			var exact, unnamed []doSQLDatabaseCandidate
			for _, candidate := range candidates {
				if candidate.Cluster != cluster || candidate.Instance != instance || candidate.Engine != resolution.Engine ||
					(candidate.Namespace != "" && candidate.Namespace != bindingCandidate.Binding.Namespace) {
					continue
				}
				if candidate.DatabaseName == resolution.DatabaseName {
					exact = append(exact, candidate)
				} else if candidate.DatabaseName == "" {
					unnamed = append(unnamed, candidate)
				}
			}
			switch {
			case len(exact) == 1:
				resolution.DatabaseAssetID = exact[0].DatabaseAssetID
			case len(unnamed) == 1:
				resolution.DatabaseAssetID = unnamed[0].DatabaseAssetID
			}
		}
	}
	if resolution.DatabaseAssetID != "" {
		hint += " database_asset_id=" + resolution.DatabaseAssetID
	}
	if resolution.ForceDryRun {
		hint += " dry_run=true"
	}
	op := strings.ToLower(strings.TrimSpace(opts.Operation))
	switch {
	case op == "apply" && resolution.ForceDryRun:
		hint += "。当前为预演回滚模式（服务端强制 dry_run=true，不会提交写入）；只能使用这些值调用 mcp_dosql_read 或 mcp_dosql_exec（必须带 dry_run=true）；不要选择其它 credential/engine/database/asset。"
	case op == "apply":
		hint += "。只能使用这些值调用 mcp_dosql_read 或 mcp_dosql_exec；不要选择其它 credential/engine/database/asset。"
	default:
		hint += "。只能使用这些值调用 mcp_dosql_read query；不要选择其它 credential/engine/database/asset。"
	}
	return resolution, hint, nil
}
