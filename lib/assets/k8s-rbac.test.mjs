import test from "node:test"
import assert from "node:assert/strict"
import {
  buildDefaultRuleMatrix,
  buildRestrictedAgentHelmSnippet,
  describeK8sRBACScopeLevel,
  isValidK8sDNSLabel,
} from "./k8s-rbac.ts"

test("buildDefaultRuleMatrix enforces least-privilege defaults for readonly and app_ops", () => {
  const appOps = Object.fromEntries(buildDefaultRuleMatrix("app_ops").map((r) => [r.resource_group, r.access]))
  assert.equal(appOps.workloads, "write")
  assert.equal(appOps.pods_logs, "write")
  assert.equal(appOps.secrets, "none")
  assert.equal(appOps.pod_exec, "none")
  assert.equal(appOps.storage, "read")

  const readonly = Object.fromEntries(buildDefaultRuleMatrix("readonly").map((r) => [r.resource_group, r.access]))
  assert.equal(readonly.workloads, "read")
  assert.equal(readonly.secrets, "none")
  assert.equal(readonly.pod_exec, "none")

  const nsAdmin = Object.fromEntries(buildDefaultRuleMatrix("namespace_admin").map((r) => [r.resource_group, r.access]))
  assert.equal(nsAdmin.secrets, "write")
  assert.equal(nsAdmin.pod_exec, "write")
})

test("buildRestrictedAgentHelmSnippet renders valid namespace-scoped non-privileged Helm values", () => {
  const res = buildRestrictedAgentHelmSnippet({
    releaseNamespace: "app-a",
    cluster: "prod",
    instance: "app-a",
    gatewayUrl: "wss://doops.example.com/v1/agent/connect",
    serviceAccount: "doops-agent",
    scopeMode: "namespaces",
    namespaces: ["app-a", "app-a-test", "app-a"],
    clusterRole: "edit",
    disablePrivileged: true,
  })
  assert.equal(res.valid, true)
  assert.match(res.valuesYaml, /clusterRole: "edit"/)
  assert.match(res.valuesYaml, /namespaces:\n\s+- "app-a"\n\s+- "app-a-test"/)
  assert.match(res.valuesYaml, /privileged: false/)
  assert.match(res.valuesYaml, /enabled: false/)
  assert.match(res.helmCommand, /helm upgrade --install doops-agent-app-a/)

  const badSA = buildRestrictedAgentHelmSnippet({
    releaseNamespace: "app-a",
    cluster: "prod",
    instance: "app-a",
    gatewayUrl: "wss://doops.example.com/v1/agent/connect",
    serviceAccount: "default",
    scopeMode: "namespaces",
    namespaces: ["app-a"],
    clusterRole: "view",
    disablePrivileged: true,
  })
  assert.equal(badSA.valid, false)

  const badNS = buildRestrictedAgentHelmSnippet({
    releaseNamespace: "app-a",
    cluster: "prod",
    instance: "app-a",
    gatewayUrl: "wss://doops.example.com/v1/agent/connect",
    serviceAccount: "doops-agent",
    scopeMode: "namespaces",
    namespaces: ["INVALID_NS"],
    clusterRole: "view",
    disablePrivileged: true,
  })
  assert.equal(badNS.valid, false)
})

test("DNS-1123 validation and scope badge descriptors", () => {
  assert.equal(isValidK8sDNSLabel("xct-prod-01"), true)
  assert.equal(isValidK8sDNSLabel("Bad_NS"), false)
  assert.equal(isValidK8sDNSLabel("-leading"), false)

  assert.equal(describeK8sRBACScopeLevel("cluster_admin").variant, "danger")
  assert.equal(describeK8sRBACScopeLevel("namespace_scoped").variant, "success")
})
