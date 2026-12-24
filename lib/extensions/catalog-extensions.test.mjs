import test from "node:test"
import assert from "node:assert/strict"
import {
  buildPluginCatalogPayload,
  createEmptyPluginCatalogRow,
  formatPluginCatalogAddress,
  pluginCatalogKind,
  validatePluginCatalogDraft,
} from "./catalog-extensions.ts"

const sampleZoneSchema = {
  key: "zone",
  label: "插件域名目录",
  description: "由插件 plugin.yaml 动态声明的资产目录",
  env_var: "DOOPS_PLUGIN_ZONES",
  primary_field: "zone",
  fields: [
    { key: "zone", label: "域名", placeholder: "example.org", type: "domain" },
    { key: "server", label: "服务地址", placeholder: "10.0.0.53", type: "host", default: "127.0.0.1" },
    { key: "port", label: "端口", type: "port", default: "53" },
    { key: "mode", label: "模式", type: "enum", options: ["authoritative", "recursive"], default: "authoritative" },
  ],
}

test("pluginCatalogKind and schema-driven draft validation enforce every field type generically", () => {
  assert.equal(pluginCatalogKind("ext-plugin", "zone"), "plugin:ext-plugin:zone")

  const row = createEmptyPluginCatalogRow("ext-plugin", sampleZoneSchema, { cluster: "prod", instance: "node-01" })
  assert.equal(row.kind, "plugin:ext-plugin:zone")
  assert.equal(row.details.server, "127.0.0.1")
  assert.equal(row.details.port, "53")
  assert.equal(row.details.mode, "authoritative")

  row.name = "内网主区"
  row.details.zone = "corp.example.org."
  row.details.server = "10.0.0.53"

  const ok = validatePluginCatalogDraft(sampleZoneSchema, row)
  assert.equal(ok.ok, true)
  if (ok.ok) {
    assert.equal(
      formatPluginCatalogAddress(sampleZoneSchema, ok.normalized),
      "corp.example.org. · 服务地址: 10.0.0.53 · 端口: 53 · 模式: authoritative",
    )
    const payload = buildPluginCatalogPayload(ok.normalized, "create")
    assert.equal(payload.op, "create")
    assert.equal(payload.kind, "plugin:ext-plugin:zone")
  }

  // Invalid domain rejected
  assert.equal(
    validatePluginCatalogDraft(sampleZoneSchema, {
      ...row,
      details: { ...row.details, zone: "not a valid domain!!" },
    }).ok,
    false,
  )
  // IP rejected for domain type
  assert.equal(
    validatePluginCatalogDraft(sampleZoneSchema, {
      ...row,
      details: { ...row.details, zone: "10.0.0.1" },
    }).ok,
    false,
  )
  // Out-of-range port rejected
  assert.equal(
    validatePluginCatalogDraft(sampleZoneSchema, {
      ...row,
      details: { ...row.details, port: "70000" },
    }).ok,
    false,
  )
  // Unlisted enum value rejected
  assert.equal(
    validatePluginCatalogDraft(sampleZoneSchema, {
      ...row,
      details: { ...row.details, mode: "evil" },
    }).ok,
    false,
  )
  // URL rejected for host type
  assert.equal(
    validatePluginCatalogDraft(sampleZoneSchema, {
      ...row,
      details: { ...row.details, server: "http://bad.example.org/x" },
    }).ok,
    false,
  )
})

test("validatePluginCatalogDraft strictly enforces path field type for custom security probe rules", () => {
  const ruleSchema = {
    key: "focus_rules",
    label: "关注 Web 漏洞规则",
    env_var: "DOOPS_PLUGIN_SURFACE_FOCUS_RULES",
    primary_field: "probe_path",
    fields: [
      { key: "probe_path", label: "探测路径", type: "path" },
      { key: "probe_method", label: "方法", type: "enum", options: ["GET", "HEAD"], default: "GET" },
      { key: "match_hint", label: "特征词", type: "label", default: "any-2xx" },
      { key: "severity", label: "级别", type: "enum", options: ["critical", "high", "medium", "low"], default: "high" },
    ],
  }
  const base = createEmptyPluginCatalogRow("sec-focus", ruleSchema)
  base.name = "自定义调试接口"
  base.details.probe_path = "/api/v1/debug-vars"
  assert.equal(validatePluginCatalogDraft(ruleSchema, base).ok, true)

  for (const badPath of ["api/no-slash", "/../etc/passwd", "//double/slash", "https://evil.test/x", "/with space"]) {
    assert.equal(
      validatePluginCatalogDraft(ruleSchema, {
        ...base,
        details: { ...base.details, probe_path: badPath },
      }).ok,
      false,
      `expected path ${badPath} to be rejected`,
    )
  }
})
