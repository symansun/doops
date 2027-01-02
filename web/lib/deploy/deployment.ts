import type { Target } from "../core/gateway.ts"

export interface DeploymentInput {
  release: string
  namespace: string
  chart: string
  values: string
  message: string
  credentials: string
}

// Every field of the channel payload, in the order the console stores them and the server checks them.
export const DEPLOYMENT_FIELDS = ["release", "namespace", "chart", "values", "message", "credentials"] as const

// The session route refuses a larger `doops.operations/apply` form payload.
export const DEPLOYMENT_PAYLOAD_LIMIT = 64_000

// Mirrors the Gateway's inline credential check (credential_scope.go credentialScalarContainsInlineMaterial), so text
// it would refuse is stopped before the release starts and never reaches the prompt, a stored draft or the audit.
const credentialPatterns = [
  /\bgh[pousr]_[A-Za-z0-9]{20,255}\b/i, /\bgithub_pat_[A-Za-z0-9_]{20,255}\b/i, /\bglpat-[A-Za-z0-9_-]{20,255}\b/,
  /\b(?:AKIA|ASIA)[A-Z0-9]{16}\b/, /\bAIza[0-9A-Za-z_-]{35}\b/, /\bxox[baprs]-[A-Za-z0-9-]{10,255}\b/,
  /\b(?:sk|rk)_live_[A-Za-z0-9]{16,255}\b/, /\bnpm_[A-Za-z0-9]{36,255}\b/,
  /\bauthorization\s*:\s*(?:bearer|basic)\s+\S+/i, /\b(?:bearer|basic)\s+[A-Za-z0-9+/=_-]{8,}\b/i,
]
const secretKeys = new Set(["token", "password", "auth", "authorization", "cookie", "data", "stringdata", "secret", "sig", "clientsecret", "apikey", "privatekey", "registrypassword"])
const secretKeySuffixes = ["token", "password", "privatekey", "clientsecret", "apikey", "accesskey", "secretkey", "credential", "githubpat", "gitlabpat", "passphrase", "dockerconfigjson", "sshidentity", "signature"]

function secretLikeKey(key: string): boolean {
  const normalized = key.trim().toLowerCase().replace(/[_\-. ]/g, "")
  return secretKeys.has(normalized) || /(?:^|[^a-z0-9])pat$/i.test(key.trim()) ||
    /[a-z0-9](?:Pat|PAT)$/.test(key.trim()) || secretKeySuffixes.some((suffix) => normalized.endsWith(suffix))
}

function queryKeys(value: string): string[] {
  const query = value.split("#", 1)[0]
  const start = query.indexOf("?")
  if (start < 0) return []
  return query.slice(start + 1).split("&").flatMap((part) => {
    try { return [decodeURIComponent(part.split("=", 1)[0].replace(/\+/g, " "))] } catch { return [] }
  })
}

const urlUserInfo = /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]*@/i
const embeddedUrl = /\b[a-z][a-z0-9+.-]*:\/\/[^\s<>"'`，。；：、）」]+/gi

// The Gateway runs credentialScalarContainsInlineMaterial on the whole instruction (credential_runtime.go:202) when it
// resolves a credential for the release; it returns before that check when none is resolved (166, 190-192). The
// instruction has line breaks, so its url.Parse fails and only these checks take effect (credential_scope.go:182-192).
// The console applies them to every release, since such text must not reach the prompt or a stored draft either.
function containsInlineCredential(value: string): boolean {
  const lower = value.toLowerCase()
  if (lower.includes("-----begin ") && lower.includes("private key-----")) return true
  if (credentialPatterns.some((pattern) => pattern.test(value))) return true
  return false
}

export function containsCredentialMaterial(value: string): boolean {
  value = value.trim()
  if (!value) return false
  if (containsInlineCredential(value)) return true
  if (urlUserInfo.test(value)) return true
  return queryKeys(value).some(secretLikeKey)
}

function containsPromptCredentialMaterial(value: string): boolean {
  if (containsInlineCredential(value)) return true
  return [...value.matchAll(embeddedUrl)].some(([url]) =>
    urlUserInfo.test(url) || queryKeys(url).some(secretLikeKey))
}

export function deploymentRequest(target: Target, input: DeploymentInput) {
  for (const key of ["release", "namespace", "chart"] as const) {
    if (!input[key].trim()) throw new Error("请完整填写发布信息")
  }
  if (new TextEncoder().encode(JSON.stringify({ input })).length > DEPLOYMENT_PAYLOAD_LIMIT) {
    throw new Error("发布信息过长（超过 64 KB），请精简任务说明")
  }
  const name = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/
  if (!name.test(input.release) || !name.test(input.namespace)) throw new Error("Release 和 namespace 必须为有效 Kubernetes 名称")
  if (input.release.length > 53) throw new Error("Helm release 名称不能超过 53 个字符")
  if (input.namespace.length > 63) throw new Error("Namespace 不能超过 63 个字符")
  if (containsCredentialMaterial(input.chart) || containsCredentialMaterial(input.values)) {
    throw new Error("Chart 或 Values 不能携带凭据内容")
  }
  const credential_refs = input.credentials.split(/[\s,]+/).filter(Boolean)
  if (credential_refs.some((name) => !/^[a-z0-9][a-z0-9-]*$/.test(name))) throw new Error("凭据只能引用资源名")
  // The Gateway refuses a repeated name (gateway_hub.go validateExplicitCredentialNames).
  const repeated = credential_refs.find((name, index) => credential_refs.indexOf(name) !== index)
  if (repeated) throw new Error(`凭据资源名重复：${repeated}`)
  if (containsPromptCredentialMaterial(input.message)) throw new Error("发布说明不能携带凭据内容")
  const instruction = [
    input.message.trim(),
    `在 target ${target.cluster}/${target.instance} 处理 Helm release ${input.release}，namespace ${input.namespace}，Chart ${input.chart}.`,
    input.values.trim() ? `Values: ${input.values.trim()}.` : "",
  ].filter(Boolean).join("\n")
  return { instruction, operation: "apply", credential_refs }
}

export const DEPLOYMENT_EXTENSION = { namespace: "doops.operations", semanticType: "apply", schemaVersion: "1" } as const
