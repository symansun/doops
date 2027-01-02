package agentserver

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

var CoreMCPContracts = []coreMCPContract{
	{
		ServerSlug: "doops",
		Domain:     McpDomainDoops,
		Tools: []coreMCPToolContract{
			{Name: inventorySearchMCPToolName, ReadOnly: true},
			{Name: MonitorReadMCPToolName, ReadOnly: true},
			{Name: HelmMCPToolName, KubernetesOnly: true},
			{Name: kbReadMCPToolName, ReadOnly: true},
			{Name: ReadonlyExecMCPToolName, ReadOnly: true},
			{Name: skillExecMCPToolName},
			{Name: SshExecMCPToolName},
		},
	},
}

func CoreMCPContractForDomain(domain string) (coreMCPContract, bool) {
	for _, contract := range CoreMCPContracts {
		if contract.Domain == domain {
			return contract, true
		}
	}
	return coreMCPContract{}, false
}

func CoreMCPToolNames(domain string) []string {
	contract, ok := CoreMCPContractForDomain(domain)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(contract.Tools))
	for _, tool := range contract.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func CoreMCPRuntimeToolName(domain, tool string) string {
	return "mcp_" + domain + "_" + tool
}

func CoreMCPReadToolsForTarget(domain string, kubernetes bool) []string {
	contract, ok := CoreMCPContractForDomain(domain)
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

func CoreMCPApplyToolsForTarget(domain string, kubernetes bool) []string {
	contract, ok := CoreMCPContractForDomain(domain)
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

func CoreMCPToolsForTarget(domain string, kubernetes bool) ([]interface{}, error) {
	contract, ok := CoreMCPContractForDomain(domain)
	if !ok {
		return nil, fmt.Errorf("unsupported MCP domain %q", domain)
	}
	tools := make([]interface{}, 0, len(CoreMCPToolNames(domain)))
	for _, name := range CoreMCPToolNames(domain) {
		toolContract, ok := coreMCPToolContractForName(contract, name)
		if !ok || (toolContract.KubernetesOnly && !kubernetes) {
			continue
		}
		switch name {
		case inventorySearchMCPToolName:
			tools = append(tools, inventorySearchMCPToolDefinition())
		case MonitorReadMCPToolName:
			tools = append(tools, monitorReadMCPToolDefinition())
		case HelmMCPToolName:
			tools = append(tools, helmMCPToolDefinition())
		case kbReadMCPToolName:
			tools = append(tools, kbReadMCPToolDefinition())
		case ReadonlyExecMCPToolName:
			tools = append(tools, readonlyExecMCPToolDefinition())
		case skillExecMCPToolName:
			tools = append(tools, skillExecMCPToolDefinition())
		case SshExecMCPToolName:
			tools = append(tools, sshExecMCPToolDefinition())
		default:
			return nil, fmt.Errorf("core MCP contract %s declares unknown tool %q", domain, name)
		}
	}
	return tools, nil
}

func ValidateCoreMCPContracts() error {
	seenDomains := make(map[string]bool, len(CoreMCPContracts))
	seenServers := make(map[string]bool, len(CoreMCPContracts))
	for _, contract := range CoreMCPContracts {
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
		declared := CoreMCPToolNames(contract.Domain)
		for _, kubernetes := range []bool{false, true} {
			tools, err := CoreMCPToolsForTarget(contract.Domain, kubernetes)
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
				want = CoreMCPToolsForTargetNames(contract, false)
			}
			if !SameStringSet(actual, want) {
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

func CoreMCPToolsForTargetNames(contract coreMCPContract, kubernetes bool) []string {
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

func SameStringSet(left, right []string) bool {
	return strings.Join(sortedUniqueStrings(left), "\x00") == strings.Join(sortedUniqueStrings(right), "\x00")
}
