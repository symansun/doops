package server

import "strings"

// capabilityToolSpec declares the Core platform domain-scoped MCP tools and
// structured attestation policy for a Core built-in capability skill.
// External/installable plugins (such as dodns, doemail, or future user plugins)
// are NOT hardcoded here: they ship their own MCP server via platform_mcp_servers
// and receive scoped tool visibility dynamically from customSyncedMCPToolsForServer.
type capabilityToolSpec struct {
	ReadTools                     []string
	MutationTools                 []string
	RequiresKubernetes            bool
	RequiresStructuredMutationMCP bool
}

var builtinCapabilityToolSpecs = map[string]capabilityToolSpec{
	"": {
		ReadTools:                     []string{doSQLReadMCPToolName},
		MutationTools:                 []string{helmMCPToolName},
		RequiresKubernetes:            true,
		RequiresStructuredMutationMCP: true,
	},
	"k8s": {
		MutationTools:                 []string{helmMCPToolName},
		RequiresKubernetes:            true,
		RequiresStructuredMutationMCP: true,
	},
	"image-build": {
		MutationTools:                 []string{helmMCPToolName},
		RequiresKubernetes:            true,
		RequiresStructuredMutationMCP: true,
	},
	"dosql": {
		ReadTools:                     []string{doSQLReadMCPToolName},
		MutationTools:                 []string{doSQLExecMCPToolName},
		RequiresStructuredMutationMCP: true,
	},
}

// structuredDoopsMutationSpec declares a Core runtime-attested DoOps MCP
// mutation tool in the "doops" MCP domain.
type structuredDoopsMutationSpec struct {
	ModelTool         string
	RuntimeTool       string
	Server            string
	MCPTool           string
	AllowedOperations func() []string
}

var structuredDoopsMutationSpecs = []structuredDoopsMutationSpec{
	{
		ModelTool:         "doops_helm",
		RuntimeTool:       "mcp_doops_helm",
		Server:            mcpDomainDoops,
		MCPTool:           helmMCPToolName,
		AllowedOperations: func() []string { return helmMutationOperations },
	},
	{
		ModelTool:         "dosql_exec",
		RuntimeTool:       "mcp_dosql_exec",
		Server:            mcpDomainDoSQL,
		MCPTool:           doSQLExecMCPToolName,
		AllowedOperations: func() []string { return doSQLExecMutationOperations },
	},
}

func lookupStructuredDoopsMutationSpec(modelTool string) (structuredDoopsMutationSpec, bool) {
	for _, spec := range structuredDoopsMutationSpecs {
		if spec.ModelTool == modelTool {
			return spec, true
		}
	}
	return structuredDoopsMutationSpec{}, false
}

func isStructuredDoopsMutationTool(modelTool string) bool {
	_, ok := lookupStructuredDoopsMutationSpec(modelTool)
	return ok
}

// doagentAllowedTools describes the tools that DoOps makes visible to the
// embedded doagent session. The PermissionEngine remains the authority for
// whether a visible tool may run; this list selects the execution surface for
// the current task.
//
// Core capabilities (Helm/K8s, DoSql) resolve strictly from
// builtinCapabilityToolSpecs. Installed external plugins (exact skill slug
// matching a synced custom MCP server) expose only their own target-compatible
// declared MCP tools: read declarations in ordinary sessions, and read plus
// apply declarations in apply mode alongside audited Bash. They never leak
// Core mutation MCPs or another plugin's MCP tools. Untrimmed or unknown skills
// fail closed with zero structured mutation MCP tools.
func doagentAllowedTools(apply bool, skill string, kubernetes bool, targetMode string) []string {
	tools := []string{"Read", "glob", "grep", "Skill", "Bash"}
	if !apply {
		tools = append(tools, customSyncedMCPReadTools(targetMode)...)
	}
	for _, tool := range coreMCPReadToolsForTarget(mcpDomainDoops, kubernetes) {
		tools = append(tools, coreMCPRuntimeToolName(mcpDomainDoops, tool))
	}
	tools = append(tools, coreMCPRuntimeToolName(mcpDomainDoops, skillExecMCPToolName))
	tools = append(tools, coreMCPRuntimeToolName(mcpDomainDoops, sshExecMCPToolName))
	if kubernetes {
		tools = append(tools, k8sExternalMCPRuntimeToolNames()...)
	}
	// Exact-match lookup intentionally fails closed for untrimmed skill names.
	if spec, ok := builtinCapabilityToolSpecs[skill]; ok {
		if len(spec.ReadTools) > 0 {
			for _, tool := range spec.ReadTools {
				domain := coreMCPDomainForSkill(skill)
				if tool == doSQLReadMCPToolName {
					domain = mcpDomainDoSQL
				}
				tools = append(tools, coreMCPRuntimeToolName(domain, tool))
			}
		}
		if apply && len(spec.MutationTools) > 0 && (!spec.RequiresKubernetes || kubernetes) {
			for _, tool := range spec.MutationTools {
				tools = append(tools, coreMCPRuntimeToolName(coreMCPDomainForSkill(skill), tool))
			}
		}
		return tools
	}
	// External plugin skill: dynamically bind only the synced MCP server whose
	// slug matches this exact skill name (never leaking Core or sibling MCPs).
	if apply && skill != "" && skill == strings.TrimSpace(skill) && skillSlugPattern.MatchString(skill) {
		tools = append(tools, customSyncedMCPToolsForServer(skill, true, targetMode)...)
	}
	return tools
}

func coreMCPDomainForSkill(skill string) string {
	if skill == "dosql" {
		return mcpDomainDoSQL
	}
	return mcpDomainDoops
}

// skillRequiresStructuredMutationMCP reports whether an apply session for the
// given skill must present Core runtime-attested MCP receipts (mcp_doops_helm /
// mcp_dosql_exec) instead of plugin-scoped MCP or audited Bash
// execution evidence.
func skillRequiresStructuredMutationMCP(skill string) bool {
	if spec, ok := builtinCapabilityToolSpecs[strings.TrimSpace(skill)]; ok {
		return spec.RequiresStructuredMutationMCP
	}
	return false
}
