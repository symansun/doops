package agentserver

const MissingExecutionManifest = "当前目标尚无已确认的资源清单，本次执行继续，请核对现场资源。"

func UsesExecutionManifest(tool string) bool {
	switch tool {
	case "doops_agent_prompt", "doops_shell", "doops_skill_exec", "doops_k8s", "doops_helm", "doops_bg", "doops_database_inventory":
		return true
	}
	return false
}
