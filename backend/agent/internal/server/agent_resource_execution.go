package server

import (
	"context"

	"encoding/json"

	"slices"
	"strings"
	"time"

	"github.com/user/doops/protocol/api"
)

type agentResourceAuditWriter interface {
	RecordAgentResourceAudit(ctx context.Context, auditID int64, cluster, instance string, generation uint64, connectedAt time.Time, manifestRevision uint64, refs []string) (bool, error)
}

func resolveAgentResourceAuditWriter(h *GatewayHub) agentResourceAuditWriter {
	rt := hubRuntimeStore(h)
	if writer, ok := rt.(agentResourceAuditWriter); ok {
		return writer
	}

	return nil
}

const missingExecutionManifest = "当前目标尚无已确认的资源清单，本次执行继续，请核对现场资源。"

type executionManifestAudit struct {
	revision uint64
	refs     []string
	warning  string
}

func usesExecutionManifest(tool string) bool {
	switch tool {
	case "doops_agent_prompt", "doops_shell", "doops_skill_exec", "doops_k8s", "doops_helm", "doops_bg", "doops_database_inventory":
		return true
	}
	return false
}

func (h *GatewayHub) pinExecutionManifest(ctx context.Context, a *GatewayAgent, auditID int64, p *api.ToolCallParams, skillSource string) (executionManifestAudit, error) {
	var use executionManifestAudit
	writer := resolveAgentResourceAuditWriter(h)
	if writer == nil {
		return use, nil
	}
	if !usesExecutionManifest(p.Name) {
		return use, nil
	}
	// The sync worker publishes only a manifest acknowledged on this connection.
	a.stateMu.RLock()
	execution := executionTargetManifest{Manifest: a.resourceSync.manifest, LastObservedAt: a.resourceSync.lastObservedAt}
	a.stateMu.RUnlock()
	if !a.AgentResourceSync || execution.Manifest.Revision == 0 {
		use.warning = missingExecutionManifest
		return use, nil
	}
	if session := extractSession(p.Arguments); session != "" {
		if err := validateSession(session); err != nil {
			return use, err
		}
	}
	raw, err := json.Marshal(execution)
	if err != nil {
		return use, err
	}
	refs, err := executionResourceRefs(execution.Manifest, p.Arguments, p.Name, skillSource)
	if err != nil {
		return use, err
	}
	recorded, err := writer.RecordAgentResourceAudit(ctx, auditID, a.Cluster, a.Instance, a.Generation, a.ConnectedAt, execution.Manifest.Revision, refs)
	if err != nil {
		return use, err
	}
	if !recorded {
		return use, errResourceSyncDisconnected
	}
	p.TargetManifest = raw
	use.revision, use.refs = execution.Manifest.Revision, refs
	return use, nil
}

func executionResourceRefs(m targetManifest, raw json.RawMessage, tool, skillSource string) ([]string, error) {
	var args struct {
		Instruction        string                       `json:"instruction"`
		CredentialRefs     []string                     `json:"credential_refs"`
		CredentialBindings []api.AgentCredentialBinding `json:"credential_bindings"`
		SQLCredential      string                       `json:"sql_credential"`
		Namespace          string                       `json:"namespace"`
		Asset              string                       `json:"asset_id"`
		Command            json.RawMessage              `json:"command"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	var text string
	if len(args.Command) > 0 && json.Unmarshal(args.Command, &text) != nil {
		var argv []string
		if err := json.Unmarshal(args.Command, &argv); err != nil {
			return nil, err
		}
		text = strings.Join(argv, " ")
	}
	words := strings.FieldsFunc(text+" "+args.Instruction+" "+skillSource, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._:%-", r))
	})
	explicit := make(map[string]bool, len(words))
	for _, word := range words {
		explicit[word] = true
	}
	credentialNames := args.CredentialRefs
	for _, binding := range args.CredentialBindings {
		credentialNames = append(credentialNames, binding.Name)
		if binding.DatabaseAssetID != "" {
			explicit["database/"+binding.DatabaseAssetID] = true
		}
	}
	if args.Namespace != "" {
		explicit[observedManifestRef("namespace", args.Namespace, m.Target.Cluster)] = true
	}
	if args.SQLCredential != "" {
		credentialNames = append(credentialNames, args.SQLCredential)
	}
	refs := []string{}
	for _, r := range m.Resources {
		credential := r.Kind == "credential" && slices.Contains(credentialNames, r.Name)
		asset := args.Asset != "" && r.Ref == r.Kind+"/"+args.Asset
		cluster := tool == "doops_k8s" && r.Kind == "cluster" && (r.State == "verified" || r.State == "discovered")
		repoURL := false
		if r.Kind == "repository" {
			if url, ok := r.Attributes["url"].(string); ok {
				repoURL = url != "" && explicit[url]
			}
		}
		if explicit[r.Ref] || credential || asset || cluster || repoURL {
			refs = append(refs, r.Ref)
		}
	}
	return refs, nil
}
