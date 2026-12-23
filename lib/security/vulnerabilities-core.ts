import type { Target } from "../client"
import type { FindingSeverity } from "../inspection-scoring"

export type VulnerabilityStatus =
  | "open"
  | "triaged"
  | "in_progress"
  | "pending_verify"
  | "closed"
  | "waived"

export type VulnerabilityCategory = "host" | "code" | "web"

export type VulnerabilitySourceType = "external_report" | "internal_scan" | "manual"

export interface VulnerabilityTimelineEntry {
  at: string
  actor: string
  action: string
  note?: string
}

export interface VulnerabilityRecord {
  id: string
  revision: number
  title: string
  fingerprint: string
  severity: FindingSeverity
  status: VulnerabilityStatus
  asset_name: string
  asset_kind: string
  source_type: VulnerabilitySourceType
  cve_id: string
  owner: string
  due_date: string
  cluster: string
  instance: string
  business_system: string
  summary: string
  remediation: string
  source_report: string
  workspace_path: string
  import_session_id: string
  verified_run_id: string
  waive_reason: string
  first_seen_at: string
  updated_at: string
  timeline: VulnerabilityTimelineEntry[]
}

export interface VulnerabilityDraftInput {
  title: string
  severity?: string
  status?: string
  cve_id?: string
  asset_name?: string
  asset_kind?: string
  business_system?: string
  owner?: string
  due_date?: string
  summary?: string
  remediation?: string
  source_type?: VulnerabilitySourceType
  source_report?: string
  workspace_path?: string
  import_session_id?: string
  verified_run_id?: string
  waive_reason?: string
  cluster?: string
  instance?: string
}

export interface RawCatalogVulnerabilityRow {
  id: string
  kind: string
  name: string
  environment?: string
  cluster?: string
  instance?: string
  details?: Record<string, string>
  attributes?: Record<string, unknown>
  revision: number
}

export const VULN_STATUS_META: Record<
  VulnerabilityStatus,
  { label: string; variant: "danger" | "warning" | "primary" | "success" | "outline" }
> = {
  open: { label: "待确认", variant: "danger" },
  triaged: { label: "待修复", variant: "warning" },
  in_progress: { label: "修复中", variant: "primary" },
  pending_verify: { label: "待复测", variant: "primary" },
  closed: { label: "已关闭", variant: "success" },
  waived: { label: "已豁免", variant: "outline" },
}

export const VULN_CATEGORY_META: Record<
  VulnerabilityCategory,
  { label: string; assetKind: string; variant: "primary" | "warning" | "outline" }
> = {
  host: { label: "主机漏洞", assetKind: "machine", variant: "warning" },
  code: { label: "代码漏洞", assetKind: "repository", variant: "primary" },
  web: { label: "网站漏洞", assetKind: "website", variant: "outline" },
}

export function resolveVulnerabilityCategory(assetKind?: string): VulnerabilityCategory {
  const k = (assetKind || "").trim().toLowerCase()
  if (k === "repository" || k === "code" || k === "repo" || k === "source") return "code"
  if (k === "website" || k === "web" || k === "domain" || k === "url") return "web"
  return "host"
}

export function vulnCategoryToAssetKind(category: VulnerabilityCategory): string {
  return VULN_CATEGORY_META[category].assetKind
}

export const VULN_SOURCE_LABELS: Record<VulnerabilitySourceType, string> = {
  external_report: "外部报告（AI 导入）",
  internal_scan: "平台巡检转入",
  manual: "手工登记",
}

const VALID_SEVERITIES = new Set<FindingSeverity>(["critical", "high", "medium", "low", "info"])
const VALID_STATUSES = new Set<VulnerabilityStatus>([
  "open",
  "triaged",
  "in_progress",
  "pending_verify",
  "closed",
  "waived",
])

export function normalizeVulnSeverity(raw?: string): FindingSeverity {
  const v = (raw || "").trim().toLowerCase() as FindingSeverity
  return VALID_SEVERITIES.has(v) ? v : "medium"
}

export function normalizeVulnStatus(raw?: string): VulnerabilityStatus {
  const v = (raw || "").trim().toLowerCase() as VulnerabilityStatus
  return VALID_STATUSES.has(v) ? v : "open"
}

export function normalizeVulnSource(raw?: string): VulnerabilitySourceType {
  if (raw === "external_report" || raw === "internal_scan" || raw === "manual") return raw
  return "external_report"
}

export function buildVulnerabilityFingerprint(input: {
  title: string
  cve_id?: string
  asset_name?: string
}): string {
  const key = [
    (input.cve_id || "").trim().toLowerCase(),
    (input.asset_name || "").trim().toLowerCase(),
    input.title.trim().toLowerCase().replace(/\s+/g, " "),
  ]
    .filter(Boolean)
    .join("|")
  let h1 = 0x811c9dc5
  let h2 = 0x9e3779b9
  for (let i = 0; i < key.length; i++) {
    const ch = key.charCodeAt(i)
    h1 = Math.imul(h1 ^ ch, 0x01000193) >>> 0
    h2 = Math.imul(h2 ^ (ch + i), 0x85ebca6b) >>> 0
  }
  return `vfp_${h1.toString(16).padStart(8, "0")}${h2.toString(16).padStart(8, "0")}`
}

export function isVulnerabilityOverdue(v: Pick<VulnerabilityRecord, "status" | "due_date">, now = new Date()): boolean {
  if (!v.due_date || v.status === "closed" || v.status === "waived") return false
  const today = now.toISOString().slice(0, 10)
  return v.due_date < today
}

function str(v: unknown): string {
  return typeof v === "string" ? v : ""
}

export function parseCatalogVulnerabilityRow(row: RawCatalogVulnerabilityRow): VulnerabilityRecord {
  const d = row.details ?? {}
  const a = row.attributes ?? {}
  const rawTimeline = Array.isArray(a.timeline) ? a.timeline : []
  const timeline: VulnerabilityTimelineEntry[] = rawTimeline
    .filter((x): x is Record<string, unknown> => Boolean(x) && typeof x === "object")
    .map((x) => ({
      at: str(x.at),
      actor: str(x.actor),
      action: str(x.action),
      note: str(x.note) || undefined,
    }))
    .filter((x) => x.at || x.action)

  return {
    id: row.id,
    revision: row.revision,
    title: row.name,
    fingerprint: d.fingerprint || buildVulnerabilityFingerprint({ title: row.name, cve_id: d.cve_id, asset_name: d.asset_name }),
    severity: normalizeVulnSeverity(d.severity),
    status: normalizeVulnStatus(d.status),
    asset_name: d.asset_name || "",
    asset_kind: d.asset_kind || "other",
    source_type: normalizeVulnSource(d.source_type),
    cve_id: d.cve_id || "",
    owner: d.owner || "",
    due_date: d.due_date || "",
    cluster: row.cluster || "",
    instance: row.instance || "",
    business_system: str(a.business_system),
    summary: str(a.summary),
    remediation: str(a.remediation),
    source_report: str(a.source_report),
    workspace_path: str(a.workspace_path),
    import_session_id: str(a.import_session_id),
    verified_run_id: str(a.verified_run_id),
    waive_reason: str(a.waive_reason),
    first_seen_at: str(a.first_seen_at),
    updated_at: str(a.updated_at),
    timeline,
  }
}

export function extractVulnImportDraftsFromMarkdown(markdown: string): VulnerabilityDraftInput[] {
  const regex = /```doops-vuln-import\s*([\s\S]*?)```/g
  let lastBlock = ""
  let m: RegExpExecArray | null
  while ((m = regex.exec(markdown)) !== null) {
    lastBlock = m[1].trim()
  }
  if (!lastBlock) return []
  try {
    const parsed = JSON.parse(lastBlock) as unknown
    const arr = Array.isArray(parsed) ? parsed : [parsed]
    return arr
      .filter((x): x is Record<string, unknown> => Boolean(x) && typeof x === "object" && typeof (x as Record<string, unknown>).title === "string")
      .map((x) => ({
        title: String(x.title).trim(),
        severity: typeof x.severity === "string" ? x.severity : "medium",
        status: typeof x.status === "string" ? x.status : "open",
        cve_id: typeof x.cve_id === "string" ? x.cve_id : "",
        asset_name: typeof x.asset_name === "string" ? x.asset_name : "",
        asset_kind: typeof x.asset_kind === "string" ? x.asset_kind : "other",
        business_system: typeof x.business_system === "string" ? x.business_system : "",
        owner: typeof x.owner === "string" ? x.owner : "",
        due_date: typeof x.due_date === "string" ? x.due_date : "",
        summary: typeof x.summary === "string" ? x.summary : "",
        remediation: typeof x.remediation === "string" ? x.remediation : "",
        source_type: "external_report" as const,
        source_report: typeof x.source_report === "string" ? x.source_report : "",
        workspace_path: typeof x.workspace_path === "string" ? x.workspace_path : "",
        waive_reason: typeof x.waive_reason === "string" ? x.waive_reason : "",
      }))
      .filter((x) => x.title.length > 0)
  } catch {
    return []
  }
}

export function extractLatestVulnImportDraftsFromItems(items: readonly unknown[]): {
  drafts: VulnerabilityDraftInput[]
  signature: string
} {
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i]
    if (!item || typeof item !== "object") continue
    const rec = item as Record<string, unknown>
    const role = typeof rec.role === "string" ? rec.role : typeof rec.kind === "string" ? rec.kind : ""
    if (role === "user") continue
    const texts: string[] = []
    if (typeof rec.text === "string") texts.push(rec.text)
    if (typeof rec.content === "string") texts.push(rec.content)
    if (typeof rec.markdown === "string") texts.push(rec.markdown)
    if (Array.isArray(rec.parts)) {
      for (const p of rec.parts) {
        if (p && typeof p === "object" && typeof (p as Record<string, unknown>).text === "string") {
          texts.push(String((p as Record<string, unknown>).text))
        }
      }
    }
    const combined = texts.join("\n")
    if (!combined.includes("doops-vuln-import")) continue
    const drafts = extractVulnImportDraftsFromMarkdown(combined)
    if (drafts.length > 0) {
      const sig = `${i}:${drafts.map((d) => `${d.title}|${d.status || ""}|${d.owner || ""}|${d.due_date || ""}`).join(";")}`
      return { drafts, signature: sig }
    }
  }
  return { drafts: [], signature: "" }
}

export function buildVulnReportImportPrompt({
  filename,
  relativePath,
  workspacePath,
  userNote,
  target,
}: {
  filename: string
  relativePath: string
  workspacePath: string
  userNote?: string
  target: Target
}): string {
  const isFileLibrary = workspacePath.includes("/files/") || workspacePath.startsWith("/root/kb/")
  const locationLabel = isFileLibrary ? "持久化文件库路径" : "会话沙箱路径"
  const lines = [
    `我刚刚将漏洞报告《${filename}》上传到${locationLabel}：\`${workspacePath}\`（相对路径 \`${relativePath}\`，目标 ${target.cluster}/${target.instance}）。`,
    "",
    "请按 `vuln-tracker` 规范帮我完成分析、分类并准备归档至「安全中心 → 漏洞管理」（严禁执行变更或输出任何凭据明文）：",
    "1. 读取并完整解析该报告中的每一条漏洞（标题、严重等级、CVE/编号、影响资产/URL/仓库/主机、漏洞简述与整改建议）。",
    "2. 将每一条漏洞严格归入以下三大分类之一，并正确填写 `asset_kind`：",
    "   - **主机漏洞**：`asset_kind = \"machine\"`（操作系统、中间件端口、内网 IP、网络设备、SSH/DNS/TLS 等）",
    "   - **代码漏洞**：`asset_kind = \"repository\"`（源码审计、依赖漏洞、硬编码凭据、CI/部署脚本风险等）",
    "   - **网站漏洞**：`asset_kind = \"website\"`（Web 应用、域名、SQL 注入、XSS、越权、Swagger/Actuator 等）",
    "3. 调用 `mcp_doops_inventory_search` 对照 DoOps 现有资产台账补全归属资产与业务系统，并标出疑似误报或已下线资产。",
    "4. 用清晰表格列出待入库预览清单（含漏洞分类列）供我核对与微调。",
    "5. 在回复末尾输出标准 ` ```doops-vuln-import ` JSON 代码块（含 `title`, `severity`, `status`, `cve_id`, `asset_name`, `asset_kind`, `business_system`, `owner`, `due_date`, `summary`, `remediation`, `source_report`, `workspace_path`），方便我确认后一键写入系统漏洞管理库。",
  ]
  if (userNote?.trim()) {
    lines.push("", `补充说明：${userNote.trim()}`)
  }
  return lines.join("\n")
}

export function buildVulnerabilityCsv(rows: readonly VulnerabilityRecord[]): string {
  const esc = (v: string) => `"${(v || "").replace(/"/g, '""')}"`
  const header = ["编号", "分类", "标题", "等级", "状态", "CVE/通报号", "关联资产", "业务系统", "负责人", "截止日期", "来源", "来源报告", "文件库路径", "复测RunID", "更新时间"]
  const body = rows.map((r) => [
    r.id,
    VULN_CATEGORY_META[resolveVulnerabilityCategory(r.asset_kind)].label,
    r.title,
    r.severity,
    VULN_STATUS_META[r.status]?.label || r.status,
    r.cve_id,
    r.asset_name,
    r.business_system,
    r.owner,
    r.due_date,
    VULN_SOURCE_LABELS[r.source_type] || r.source_type,
    r.source_report,
    r.workspace_path,
    r.verified_run_id,
    r.updated_at,
  ].map(esc).join(","))
  return `\uFEFF${header.map(esc).join(",")}\n${body.join("\n")}`
}
