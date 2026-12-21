package server

import (
	"fmt"
	"sort"
	"strings"
)

// coreMCPContract is the one declaration for platform-owned MCP domains. It
// describes the public tool boundary; the handlers and schemas remain in the
// runtime files because authorization and execution must stay deterministic.
// External plugins never enter this registry: their plugin.yaml owns their
// server and tool declarations, and the Gateway persists those declarations.
type coreMCPContract struct {
	ServerSlug string
	Domain     string
	Tools      []coreMCPToolContract
}

type coreMCPToolContract struct {
	Name           string
	ReadOnly       bool
	KubernetesOnly bool
}

var coreMCPContracts = []coreMCPContract{
	{
		ServerSlug: "doops",
		Domain:     mcpDomainDoops,
		Tools: []coreMCPToolContract{
			{Name: inventorySearchMCPToolName, ReadOnly: true},
			{Name: monitorReadMCPToolName, ReadOnly: true},
			{Name: helmMCPToolName, KubernetesOnly: true},
			{Name: kbReadMCPToolName, ReadOnly: true},
			{Name: skillExecMCPToolName},
			{Name: sshExecMCPToolName},
		},
	},
	{
		ServerSlug: "dosql",
		Domain:     mcpDomainDoSQL,
		Tools: []coreMCPToolContract{
			{Name: doSQLReadMCPToolName, ReadOnly: true},
			{Name: doSQLExecMCPToolName},
		},
	},
}

func coreMCPContractForDomain(domain string) (coreMCPContract, bool) {
	for _, contract := range coreMCPContracts {
		if contract.Domain == domain {
			return contract, true
		}
	}
	return coreMCPContract{}, false
}

func coreMCPToolNames(domain string) []string {
	contract, ok := coreMCPContractForDomain(domain)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(contract.Tools))
	for _, tool := range contract.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func coreMCPRuntimeToolName(domain, tool string) string {
	return "mcp_" + domain + "_" + tool
}

func coreMCPReadToolsForTarget(domain string, kubernetes bool) []string {
	contract, ok := coreMCPContractForDomain(domain)
	if !ok {
		return nil
	}
	allowed := make([]string, 0, len(contract.Tools))
	for _, tool := range contract.Tools {
		if !tool.ReadOnly || (tool.KubernetesOnly && !kubernetes) {
			continue
		}
		allowed = append(allowed, tool.Name)
	}
	return uniqueStringsInOrder(allowed)
}

func coreMCPApplyToolsForTarget(domain string, kubernetes bool) []string {
	contract, ok := coreMCPContractForDomain(domain)
	if !ok {
		return nil
	}
	allowed := make([]string, 0, len(contract.Tools))
	for _, tool := range contract.Tools {
		if tool.ReadOnly || (tool.KubernetesOnly && !kubernetes) {
			continue
		}
		allowed = append(allowed, tool.Name)
	}
	return uniqueStringsInOrder(allowed)
}

func coreMCPToolsForTarget(domain string, kubernetes bool) ([]interface{}, error) {
	contract, ok := coreMCPContractForDomain(domain)
	if !ok {
		return nil, fmt.Errorf("unsupported MCP domain %q", domain)
	}
	tools := make([]interface{}, 0, len(coreMCPToolNames(domain)))
	for _, name := range coreMCPToolNames(domain) {
		toolContract, ok := coreMCPToolContractForName(contract, name)
		if !ok || (toolContract.KubernetesOnly && !kubernetes) {
			continue
		}
		switch name {
		case inventorySearchMCPToolName:
			tools = append(tools, inventorySearchMCPToolDefinition())
		case monitorReadMCPToolName:
			tools = append(tools, monitorReadMCPToolDefinition())
		case helmMCPToolName:
			tools = append(tools, helmMCPToolDefinition())
		case kbReadMCPToolName:
			tools = append(tools, kbReadMCPToolDefinition())
		case skillExecMCPToolName:
			tools = append(tools, skillExecMCPToolDefinition())
		case sshExecMCPToolName:
			tools = append(tools, sshExecMCPToolDefinition())
		case doSQLReadMCPToolName:
			tools = append(tools, doSQLMCPToolDefinition(doSQLReadMCPToolName, doSQLReadOperations, "Run a Gateway-authorized, read-only DoSql operation (discover, query, inspect schema, versions, history, lint) through the unified Go database engine."))
		case doSQLExecMCPToolName:
			tools = append(tools, doSQLMCPToolDefinition(doSQLExecMCPToolName, doSQLExecOperations, "Execute a Gateway-authorized DoSql schema/data mutation (apply, lint) through the unified Go database engine with policy enforcement, auto-segmentation, timeouts, and automatic recording."))
		default:
			return nil, fmt.Errorf("core MCP contract %s declares unknown tool %q", domain, name)
		}
	}
	return tools, nil
}

func validateCoreMCPContracts() error {
	seenDomains := make(map[string]bool, len(coreMCPContracts))
	seenServers := make(map[string]bool, len(coreMCPContracts))
	for _, contract := range coreMCPContracts {
		if contract.Domain == "" || contract.ServerSlug == "" || seenDomains[contract.Domain] || seenServers[contract.ServerSlug] {
			return fmt.Errorf("invalid core MCP contract identity: domain=%q server=%q", contract.Domain, contract.ServerSlug)
		}
		seenDomains[contract.Domain] = true
		seenServers[contract.ServerSlug] = true
		seenTools := make(map[string]bool, len(contract.Tools))
		for _, tool := range contract.Tools {
			if strings.TrimSpace(tool.Name) == "" || seenTools[tool.Name] {
				return fmt.Errorf("invalid core MCP tool declaration in %s: %q", contract.Domain, tool.Name)
			}
			seenTools[tool.Name] = true
		}
		declared := coreMCPToolNames(contract.Domain)
		for _, kubernetes := range []bool{false, true} {
			tools, err := coreMCPToolsForTarget(contract.Domain, kubernetes)
			if err != nil {
				return err
			}
			actual := make([]string, 0, len(tools))
			for _, raw := range tools {
				definition, ok := raw.(map[string]interface{})
				if !ok {
					return fmt.Errorf("core MCP contract %s produced a non-object tool definition", contract.Domain)
				}
				name, _ := definition["name"].(string)
				actual = append(actual, name)
			}
			want := declared
			if !kubernetes {
				want = coreMCPToolsForTargetNames(contract, false)
			}
			if !sameStringSet(actual, want) {
				return fmt.Errorf("core MCP contract %s target kubernetes=%t mismatch: declared=%v actual=%v", contract.Domain, kubernetes, want, actual)
			}
		}
	}
	return nil
}

func coreMCPToolContractForName(contract coreMCPContract, name string) (coreMCPToolContract, bool) {
	for _, tool := range contract.Tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return coreMCPToolContract{}, false
}

func coreMCPToolsForTargetNames(contract coreMCPContract, kubernetes bool) []string {
	names := make([]string, 0, len(contract.Tools))
	for _, tool := range contract.Tools {
		if tool.KubernetesOnly && !kubernetes {
			continue
		}
		names = append(names, tool.Name)
	}
	return names
}

func sortedUniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func uniqueStringsInOrder(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func sameStringSet(left, right []string) bool {
	return strings.Join(sortedUniqueStrings(left), "\x00") == strings.Join(sortedUniqueStrings(right), "\x00")
}
