import test from "node:test"
import assert from "node:assert/strict"
import {
  canJumpToTargetResources,
  describeCapabilityAccess,
  extractPluginCredentialRequirements,
  matchesGrantFilter,
  parseTargetKey,
  resolveBindableTargets,
  resolveCredentialFocusTypeForUse,
} from "./authorization-links.ts"

test("describeCapabilityAccess maps platform_admin, security fallback, and custom skills accurately", () => {
  const explicitAdmin = describeCapabilityAccess({ access: "platform_admin", category: "ops", scope: "system" })
  assert.equal(explicitAdmin.access, "platform_admin")
  assert.equal(explicitAdmin.label, "仅管理员")
  assert.equal(explicitAdmin.variant, "warning")

  const securityFallback = describeCapabilityAccess({ category: "security", scope: "system" })
  assert.equal(securityFallback.access, "platform_admin")
  assert.equal(securityFallback.label, "仅管理员")

  const customOverride = describeCapabilityAccess({ access: "platform_admin", category: "security", scope: "custom" })
  assert.equal(customOverride.access, "target_member")
  assert.equal(customOverride.label, "目标成员")
  assert.equal(customOverride.variant, "outline")
})

test("extractPluginCredentialRequirements parses manifest JSON and deduplicates input + action uses", () => {
  const raw = JSON.stringify({
    api_version: "doops.sh/v1",
    kind: "SkillPlugin",
    plugin: { id: "skill.fw", name: "FW", category: "security", icon: "shield", scenarios: [] },
    ui: {
      slots: {},
      inputs: [
        { key: "api_cred", label: "设备凭据", type: "credential_ref", required: true, credential_use: "opaqueSecret" },
        { key: "timeout", label: "超时", type: "number" },
      ],
      actions: [
        { id: "act-1", label: "查询", mode: "check", credential_use: "opaqueSecret", prompt_template: "x" },
        { id: "act-2", label: "拉库", mode: "check", credential_use: "database", prompt_template: "y" },
      ],
    },
  })
  const reqs = extractPluginCredentialRequirements(raw)
  assert.deepEqual(reqs, [
    { key: "api_cred", label: "设备凭据", use: "opaqueSecret", required: true },
    { key: "act-2", label: "拉库", use: "database", required: false },
  ])
  assert.deepEqual(extractPluginCredentialRequirements("{bad json"), [])
})

test("resolveCredentialFocusTypeForUse maps credential uses to CredentialType filter values", () => {
  assert.equal(resolveCredentialFocusTypeForUse("database"), "opaque")
  assert.equal(resolveCredentialFocusTypeForUse("opaqueSecret"), "opaque")
  assert.equal(resolveCredentialFocusTypeForUse("imagePull"), "registry")
  assert.equal(resolveCredentialFocusTypeForUse("gitCheckout"), "gitToken")
  assert.equal(resolveCredentialFocusTypeForUse("helmPull"), "helmRepository")
  assert.equal(resolveCredentialFocusTypeForUse("tls"), "tls")
  assert.equal(resolveCredentialFocusTypeForUse("modelProvider"), "modelProvider")
  assert.equal(resolveCredentialFocusTypeForUse("unknown"), undefined)
})

test("parseTargetKey and resolveBindableTargets deduplicate and sort online targets first", () => {
  assert.deepEqual(parseTargetKey("prod-east/app-node"), { cluster: "prod-east", instance: "app-node" })
  assert.equal(parseTargetKey("prod-east/*"), null)
  assert.equal(parseTargetKey("invalid"), null)

  const list = resolveBindableTargets(
    [
      { key: "b/offline-1", cluster: "b", instance: "offline-1", status: "offline" },
      { key: "z/online-2", cluster: "z", instance: "online-2", status: "online" },
      { key: "a/online-1", cluster: "a", instance: "online-1", status: "online" },
    ],
    { key: "a/online-1", cluster: "a", instance: "online-1", status: "online" },
  )
  assert.deepEqual(list.map((t) => t.key), ["a/online-1", "z/online-2", "b/offline-1"])

  const withExtraCurrent = resolveBindableTargets(
    [{ key: "a/online-1", cluster: "a", instance: "online-1", status: "online" }],
    { key: "c/extra", cluster: "c", instance: "extra", status: "online" },
  )
  assert.deepEqual(withExtraCurrent.map((t) => t.key), ["a/online-1", "c/extra"])
})

test("matchesGrantFilter handles exact cluster+instance and wildcard coverage", () => {
  const exact = { user_id: "u1", cluster: "prod-east", instance: "app-node" }
  const clusterWildcard = { user_id: "u2", cluster: "prod-east", instance: "*" }
  const globalWildcard = { user_id: "u3", cluster: "*", instance: "*" }
  const otherInstance = { user_id: "u4", cluster: "prod-east", instance: "admin" }

  assert.equal(matchesGrantFilter(exact, { cluster: "prod-east", instance: "app-node" }), true)
  assert.equal(matchesGrantFilter(clusterWildcard, { cluster: "prod-east", instance: "app-node" }), true)
  assert.equal(matchesGrantFilter(globalWildcard, { cluster: "prod-east", instance: "app-node" }), true)
  assert.equal(matchesGrantFilter(otherInstance, { cluster: "prod-east", instance: "app-node" }), false)
  assert.equal(matchesGrantFilter(exact, { userId: "u2", cluster: "prod-east", instance: "app-node" }), false)

  assert.equal(canJumpToTargetResources(exact), true)
  assert.equal(canJumpToTargetResources(clusterWildcard), false)
  assert.equal(canJumpToTargetResources(globalWildcard), false)
})
