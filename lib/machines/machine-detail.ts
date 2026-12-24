import type { AuditEvent } from "../core/client.ts"
import type { MonitorResourceSnapshot } from "../monitor/monitor-engine.ts"
import { extractTopProcesses } from "./machine-resource-summary.ts"
import { formatDateTime } from "../core/format.ts"

export interface ParsedMachineTags {
  sysKeys: string[]
  tier?: string
  tierLabel?: string
  zone?: string
  os?: string
  owner?: string
  dept?: string
  isCore: boolean
  otherTags: string[]
}

const TIER_LABELS: Record<string, string> = {
  core: "核心级",
  important: "重要级",
  normal: "一般级",
  dev: "研发测试",
  test: "测试",
}

export function parseMachineTags(tags?: readonly string[]): ParsedMachineTags {
  const sysKeys: string[] = []
  const otherTags: string[] = []
  let tier: string | undefined
  let zone: string | undefined
  let os: string | undefined
  let owner: string | undefined
  let dept: string | undefined
  let isCore = false

  for (const raw of tags ?? []) {
    const tag = raw.trim()
    if (!tag) continue
    if (tag === "重点资产") {
      isCore = true
      continue
    }
    if (tag === "active" || tag === "inactive") continue
    const eq = tag.indexOf("=")
    if (eq > 0) {
      const k = tag.slice(0, eq).trim().toLowerCase()
      const v = tag.slice(eq + 1).trim()
      if (!v) continue
      if (k === "sys" || k === "system") {
        sysKeys.push(v.toLowerCase())
      } else if (k === "tier" || k === "level") {
        tier = v.toLowerCase()
        if (tier === "core") isCore = true
      } else if (k === "zone" || k === "dc" || k === "机房") {
        zone = v
      } else if (k === "os") {
        os = v
      } else if (k === "owner" || k === "负责人") {
        owner = v
      } else if (k === "dept" || k === "院系" || k === "部门") {
        dept = v
      } else {
        otherTags.push(tag)
      }
    } else {
      otherTags.push(tag)
    }
  }

  return {
    sysKeys,
    tier,
    tierLabel: tier ? (TIER_LABELS[tier] ?? tier) : undefined,
    zone,
    os,
    owner,
    dept,
    isCore,
    otherTags,
  }
}

export interface MachineOsRisk {
  label: string
  detail: string
}

export function detectMachineOsRisk(name: string, osInfo?: string, tags?: readonly string[]): MachineOsRisk | null {
  const haystack = [name, osInfo ?? "", ...(tags ?? [])].join(" ").toLowerCase()
  if (/centos\s*[-_]?7(?:\.\d+)?\b/.test(haystack)) {
    return {
      label: "CentOS 7 已停服 (EOL)",
      detail: "CentOS 7 官方已于 2024-06 停止安全更新，建议纳入系统替代或安全加固计划。",
    }
  }
  if (/centos\s*[-_]?6(?:\.\d+)?\b/.test(haystack)) {
    return {
      label: "CentOS 6 已停服 (EOL)",
      detail: "CentOS 6 已长期停止安全更新，存在较高合规与漏洞风险。",
    }
  }
  if (/ubuntu\s*[-_]?18\.04\b/.test(haystack)) {
    return {
      label: "Ubuntu 18.04 标准支持已结束",
      detail: "建议评估升级至受支持的 LTS 版本。",
    }
  }
  if (/windows\s*server\s*2012\b/.test(haystack)) {
    return {
      label: "Windows Server 2012 已停服 (EOL)",
      detail: "微软已停止标准安全补丁支持，建议评估迁移或隔离防护。",
    }
  }
  return null
}

export interface BusinessSystemSummary {
  asset_id: string
  name: string
  owner?: string
  active?: boolean
  websites?: readonly {
    name?: string
    scheme?: string
    domain?: string
    path?: string
  }[]
}

export function matchRelatedBusinessSystems(
  machine: { asset_id: string; name: string; tags?: readonly string[] },
  systems: readonly BusinessSystemSummary[],
): BusinessSystemSummary[] {
  const parsed = parseMachineTags(machine.tags)
  const sysSet = new Set(parsed.sysKeys)
  const lowerName = machine.name.toLowerCase()
  const lowerId = machine.asset_id.toLowerCase()

  return systems.filter((sys) => {
    const sysId = (sys.asset_id || "").trim().toLowerCase()
    const sysName = (sys.name || "").trim().toLowerCase()
    if (sysId && sysSet.has(sysId)) return true
    if (sysId && sysId.length >= 3 && (lowerName.includes(sysId) || lowerId.includes(sysId))) return true
    if (sysName && sysName.length >= 2 && lowerName.includes(sysName)) return true
    return false
  })
}

export interface TopProcessEntry {
  name: string
  percent?: number
  raw: string
}

export function parseTopProcessEntries(snapshot?: MonitorResourceSnapshot | null, limit = 6): TopProcessEntry[] {
  const list = extractTopProcesses(snapshot, limit)
  return list.map((raw) => {
    const match = raw.match(/^(.+?)\s*\((\d+(?:\.\d+)?)%\)$/)
    if (match) {
      return {
        name: match[1].trim(),
        percent: Number(match[2]),
        raw,
      }
    }
    return { name: raw, raw }
  })
}

export function formatUptime(seconds?: number | null): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds <= 0) return ""
  const totalMinutes = Math.floor(seconds / 60)
  const days = Math.floor(totalMinutes / 1440)
  const hours = Math.floor((totalMinutes % 1440) / 60)
  const mins = totalMinutes % 60
  if (days > 0) return `${days} 天 ${hours} 小时`
  if (hours > 0) return `${hours} 小时 ${mins} 分钟`
  return `${Math.max(1, mins)} 分钟`
}

export function formatMachineTimestamp(raw?: string | number | null): string {
  if (raw == null || raw === "") return "—"
  const ms = typeof raw === "number" ? raw : Date.parse(raw)
  if (!Number.isFinite(ms) || ms <= 0) return String(raw)
  return new Date(ms).toLocaleString("zh-CN", { hour12: false })
}

export function formatMachineRelativeTime(raw?: string | number | null, nowMs = Date.now()): string {
  if (raw == null || raw === "") return ""
  const ms = typeof raw === "number" ? raw : Date.parse(raw)
  if (!Number.isFinite(ms) || ms <= 0) return ""
  const diffSec = Math.max(0, Math.floor((nowMs - ms) / 1000))
  if (diffSec < 60) return "刚刚"
  const mins = Math.floor(diffSec / 60)
  if (mins < 60) return `${mins} 分钟前`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours} 小时前`
  return `${Math.floor(hours / 24)} 天前`
}

export function filterMachineAuditEvents(
  events: readonly AuditEvent[],
  machine: { asset_id: string; address?: string; name?: string },
): AuditEvent[] {
  const needles = [machine.asset_id, machine.address]
    .map((s) => (s || "").trim().toLowerCase())
    .filter((s) => s.length >= 4)
  if (needles.length === 0) return []
  return events.filter((ev) => {
    const summary = (ev.command_summary || "").toLowerCase()
    const action = (ev.action || "").toLowerCase()
    return needles.some((needle) => summary.includes(needle) || action.includes(needle))
  })
}

const DATE_ONLY_UTC_PATTERN = /^(\d{4}-\d{2}-\d{2})(?:T00:00:00(?:\.0+)?Z)?$/

function pad2(n: number): string {
  return String(n).padStart(2, "0")
}

function localYMD(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

/** 列表列用：把机器录入时间格式化为紧凑的 YYYY-MM-DD（UTC 零点日期值不受时区偏移影响）。 */
export function formatMachineCreatedDate(value?: string | null, fallback = "未登记"): string {
  const raw = typeof value === "string" ? value.trim() : ""
  if (!raw) return fallback
  const exact = DATE_ONLY_UTC_PATTERN.exec(raw)
  if (exact) return exact[1]
  const parsed = new Date(raw)
  if (Number.isNaN(parsed.getTime())) return raw
  return localYMD(parsed)
}

/** 详情与悬浮提示用：日期型值保持 YYYY-MM-DD，带具体时分秒的 RFC3339 按中文 24 小时制展示。 */
export function formatMachineCreatedDetail(value?: string | null, fallback = "未登记"): string {
  const raw = typeof value === "string" ? value.trim() : ""
  if (!raw) return fallback
  const exact = DATE_ONLY_UTC_PATTERN.exec(raw)
  if (exact) return exact[1]
  return formatDateTime(raw, { fallback })
}

/** 将已保存的 created_at 转为 <input type="date"> 可消费的 YYYY-MM-DD。 */
export function toMachineDateInput(value?: string | null): string {
  const raw = typeof value === "string" ? value.trim() : ""
  if (!raw) return ""
  const exact = DATE_ONLY_UTC_PATTERN.exec(raw)
  if (exact) return exact[1]
  const parsed = new Date(raw)
  if (Number.isNaN(parsed.getTime())) return ""
  return localYMD(parsed)
}

/**
 * 计算提交给 Gateway 的 created_at 字段：
 * - 留空：省略字段（新建由服务端填当前时间，编辑保留原录入时间）。
 * - 编辑时日期未改动：省略字段，避免用日期覆盖原有精确时分秒。
 * - 用户显式填写或修改日期：提交 YYYY-MM-DD，由服务端校验并归一化。
 */
export function resolveMachineCreatedAtPayload(submittedDate: string, original?: string | null): string | undefined {
  const trimmed = submittedDate.trim()
  if (!trimmed) return undefined
  if (original && trimmed === toMachineDateInput(original)) return undefined
  return trimmed
}
