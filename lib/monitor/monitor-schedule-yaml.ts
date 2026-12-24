import type { MonitorScheduleRecord } from "./monitor-engine.ts"

export const MONITOR_SCHEDULE_API_VERSION = "doops.sh/v1alpha1"
export const MONITOR_SCHEDULE_KIND = "MonitorSchedule"
const SCHEDULE_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/
const FORBIDDEN_SECRET_KEY_PATTERN = /(^|_|-)(password|passwd|secret|token|api_?key|private_?key|access_?key)$/i

export interface NormalizedMonitorScheduleDoc {
  docIndex: number
  id?: string
  name: string
  description?: string
  enabled: boolean
  interval_seconds: number
  scope_mode: "all_online" | "targets" | "tags" | "ssh_machines"
  targets?: { cluster: string; instance: string }[]
  tags?: string[]
  machine_ids?: string[]
  skills?: string[]
  prompt?: string
  command?: string
  inputs?: Record<string, unknown>
  thresholds?: Record<string, unknown>
}

export interface ScheduleImportIssue {
  docIndex: number
  name?: string
  message: string
}

export interface ScheduleImportPlanItem {
  docIndex: number
  op: "create" | "update"
  existingId?: string
  name: string
  spec: NormalizedMonitorScheduleDoc
}

export function formatIntervalShort(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "5m"
  if (seconds % 86400 === 0) return `${seconds / 86400}d`
  if (seconds % 3600 === 0) return `${seconds / 3600}h`
  if (seconds % 60 === 0) return `${seconds / 60}m`
  return `${seconds}s`
}

export function parseIntervalSeconds(raw: string): number | null {
  const s = raw.trim()
  if (!s) return null
  const dayMatch = /^(\d+)d$/.exec(s)
  if (dayMatch) {
    const d = Number(dayMatch[1])
    return d > 0 ? d * 86400 : null
  }
  const partPattern = /(\d+)(h|m|s)/g
  let total = 0
  let consumed = 0
  let m: RegExpExecArray | null
  while ((m = partPattern.exec(s)) !== null) {
    if (m.index !== consumed) return null
    consumed += m[0].length
    const val = Number(m[1])
    if (!Number.isFinite(val) || val < 0) return null
    if (m[2] === "h") total += val * 3600
    else if (m[2] === "m") total += val * 60
    else total += val
  }
  if (consumed !== s.length || total <= 0) return null
  return total
}

function yamlScalar(v: unknown): string {
  if (v === null || v === undefined) return "null"
  if (typeof v === "boolean" || typeof v === "number") return String(v)
  const s = String(v)
  if (s === "") return '""'
  if (/^[A-Za-z0-9._/:@=-]+$/.test(s) && !["true", "false", "null", "yes", "no"].includes(s.toLowerCase())) {
    return s
  }
  return JSON.stringify(s)
}

function renderYamlValue(val: unknown, indent: string): string[] {
  if (Array.isArray(val)) {
    if (val.length === 0) return []
    const lines: string[] = []
    for (const item of val) {
      if (item && typeof item === "object" && !Array.isArray(item)) {
        const entries = Object.entries(item as Record<string, unknown>)
        entries.forEach(([k, v], idx) => {
          lines.push(`${indent}${idx === 0 ? "- " : "  "}${k}: ${yamlScalar(v)}`)
        })
      } else {
        lines.push(`${indent}- ${yamlScalar(item)}`)
      }
    }
    return lines
  }
  if (val && typeof val === "object") {
    const entries = Object.entries(val as Record<string, unknown>).filter(([, v]) => v !== undefined)
    const lines: string[] = []
    for (const [k, v] of entries) {
      if (v && typeof v === "object") {
        const nested = renderYamlValue(v, `${indent}  `)
        if (nested.length > 0) {
          lines.push(`${indent}${k}:`)
          lines.push(...nested)
        }
      } else {
        lines.push(`${indent}${k}: ${yamlScalar(v)}`)
      }
    }
    return lines
  }
  return [`${indent}${yamlScalar(val)}`]
}

export function formatMonitorSchedulesYaml(schedules: readonly MonitorScheduleRecord[]): string {
  const docs = schedules.map((s) => {
    const lines: string[] = [
      `apiVersion: ${MONITOR_SCHEDULE_API_VERSION}`,
      `kind: ${MONITOR_SCHEDULE_KIND}`,
      "metadata:",
    ]
    if (s.id) lines.push(`  id: ${yamlScalar(s.id)}`)
    lines.push(`  name: ${yamlScalar(s.name)}`)
    if (s.description) lines.push(`  description: ${yamlScalar(s.description)}`)
    lines.push("spec:")
    lines.push(`  enabled: ${s.enabled ? "true" : "false"}`)
    lines.push(`  interval: ${formatIntervalShort(s.interval_seconds)}`)
    const scopeMode = s.scope_mode || "all_online"
    const hasScope =
      scopeMode !== "all_online" ||
      (s.targets && s.targets.length > 0) ||
      (s.tags && s.tags.length > 0) ||
      (s.machine_ids && s.machine_ids.length > 0)
    if (hasScope) {
      lines.push("  scope:")
      lines.push(`    mode: ${yamlScalar(scopeMode)}`)
      if (s.targets?.length) {
        lines.push("    targets:")
        for (const t of s.targets) lines.push(`      - ${yamlScalar(`${t.cluster}/${t.instance}`)}`)
      }
      if (s.tags?.length) {
        lines.push("    tags:")
        for (const tg of s.tags) lines.push(`      - ${yamlScalar(tg)}`)
      }
      if (s.machine_ids?.length) {
        lines.push("    machine_ids:")
        for (const m of s.machine_ids) lines.push(`      - ${yamlScalar(m)}`)
      }
    }
    if (s.skills?.length) {
      lines.push("  skills:")
      for (const sk of s.skills) lines.push(`    - ${yamlScalar(sk)}`)
    }
    if (s.prompt) lines.push(`  prompt: ${yamlScalar(s.prompt)}`)
    if (s.command) lines.push(`  command: ${yamlScalar(s.command)}`)
    if (s.inputs && Object.keys(s.inputs).length > 0) {
      lines.push("  inputs:")
      lines.push(...renderYamlValue(s.inputs, "    "))
    }
    if (s.thresholds && Object.keys(s.thresholds).length > 0) {
      lines.push("  thresholds:")
      lines.push(...renderYamlValue(s.thresholds, "    "))
    }
    return lines.join("\n")
  })
  return docs.join("\n---\n") + (docs.length ? "\n" : "")
}

/* ---- Minimal strict YAML parser for MonitorSchedule documents (no external deps) ---- */

function parseScalar(raw: string): unknown {
  const s = raw.trim()
  if (s === "" || s === "null" || s === "~") return null
  if (s === "true") return true
  if (s === "false") return false
  if (s.startsWith('"') && s.endsWith('"')) {
    try {
      return JSON.parse(s)
    } catch {
      return s.slice(1, -1)
    }
  }
  if (s.startsWith("'") && s.endsWith("'")) {
    return s.slice(1, -1).replace(/''/g, "'")
  }
  if (s.startsWith("[") && s.endsWith("]")) {
    const inner = s.slice(1, -1).trim()
    if (!inner) return []
    return inner.split(",").map((part) => parseScalar(part))
  }
  if (/^-?\d+(\.\d+)?$/.test(s)) return Number(s)
  return s
}

function stripInlineComment(line: string): string {
  let inSingle = false
  let inDouble = false
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (ch === "\\" && inDouble) {
      i++
      continue
    }
    if (ch === "'" && !inDouble) inSingle = !inSingle
    else if (ch === '"' && !inSingle) inDouble = !inDouble
    else if (ch === "#" && !inSingle && !inDouble && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i)
    }
  }
  return line
}

function parseSimpleYaml(text: string): Record<string, unknown> {
  const lines = text
    .split(/\r?\n/)
    .map((raw) => stripInlineComment(raw))
    .filter((line) => line.trim().length > 0 && !line.trim().startsWith("#"))

  type Frame = { indent: number; container: Record<string, unknown> | unknown[]; lastKey?: string }
  const root: Record<string, unknown> = {}
  const stack: Frame[] = [{ indent: -1, container: root }]

  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i]
    if (raw.includes("\t")) throw new Error(`第 ${i + 1} 行包含制表符缩进，请改用空格`)
    const indent = raw.match(/^ */)?.[0].length ?? 0
    const trimmed = raw.trim()

    while (stack.length > 1 && indent <= stack[stack.length - 1].indent) {
      stack.pop()
    }
    const parent = stack[stack.length - 1]

    if (trimmed.startsWith("- ")) {
      const rest = trimmed.slice(2).trim()
      if (!Array.isArray(parent.container)) {
        throw new Error(`缩进异常：列表项「${trimmed}」缺少父级数组键`)
      }
      const kv = /^([A-Za-z0-9_.-]+):\s*(.*)$/.exec(rest)
      if (kv) {
        const obj: Record<string, unknown> = {}
        obj[kv[1]] = kv[2] === "" ? {} : parseScalar(kv[2])
        parent.container.push(obj)
        stack.push({ indent: indent + 1, container: obj, lastKey: kv[1] })
      } else {
        parent.container.push(parseScalar(rest))
      }
      continue
    }

    const kv = /^([A-Za-z0-9_.-]+):\s*(.*)$/.exec(trimmed)
    if (!kv) throw new Error(`无法解析 YAML 行：「${trimmed}」`)
    const [, key, rawVal] = kv
    if (Array.isArray(parent.container)) {
      throw new Error(`映射键「${key}」不能直接出现在数组中`)
    }
    if (rawVal === "") {
      const nextRaw = lines[i + 1]
      const nextTrim = nextRaw?.trim() ?? ""
      const nextIndent = nextRaw?.match(/^ */)?.[0].length ?? -1
      const container: Record<string, unknown> | unknown[] =
        nextIndent > indent && nextTrim.startsWith("- ") ? [] : {}
      parent.container[key] = container
      stack.push({ indent, container, lastKey: key })
    } else {
      parent.container[key] = parseScalar(rawVal)
    }
  }
  return root
}

function scanForSecrets(obj: Record<string, unknown> | undefined, path: string): string | null {
  if (!obj) return null
  for (const [k, v] of Object.entries(obj)) {
    if (typeof v === "string" && /-----BEGIN [A-Z ]*PRIVATE KEY-----/.test(v)) {
      return `${path}.${k} 检测到疑似私钥明文，请改用 DoOps 托管凭据名`
    }
    if (FORBIDDEN_SECRET_KEY_PATTERN.test(k) && typeof v === "string" && v.trim().length > 0) {
      return `${path}.${k} 疑似包含明文口令/令牌字段，请仅填写受管凭据名`
    }
    if (v && typeof v === "object" && !Array.isArray(v)) {
      const nested = scanForSecrets(v as Record<string, unknown>, `${path}.${k}`)
      if (nested) return nested
    }
  }
  return null
}

export function parseAndPlanScheduleYaml(
  yamlText: string,
  existingSchedules: readonly MonitorScheduleRecord[],
): { items: ScheduleImportPlanItem[]; issues: ScheduleImportIssue[] } {
  const docs = yamlText
    .split(/^\s*---\s*$/m)
    .map((d) => d.trim())
    .filter(Boolean)

  const items: ScheduleImportPlanItem[] = []
  const issues: ScheduleImportIssue[] = []
  const seenIds = new Set<string>()

  docs.forEach((docText, idx) => {
    const docIndex = idx + 1
    let parsed: Record<string, unknown>
    try {
      parsed = parseSimpleYaml(docText)
    } catch (e) {
      issues.push({ docIndex, message: e instanceof Error ? e.message : "YAML 语法错误" })
      return
    }
    const apiVersion = String(parsed.apiVersion ?? "").trim()
    const kind = String(parsed.kind ?? "").trim()
    const meta = (parsed.metadata && typeof parsed.metadata === "object" && !Array.isArray(parsed.metadata)
      ? parsed.metadata
      : {}) as Record<string, unknown>
    const spec = (parsed.spec && typeof parsed.spec === "object" && !Array.isArray(parsed.spec)
      ? parsed.spec
      : {}) as Record<string, unknown>
    const name = String(meta.name ?? "").trim()

    if (apiVersion !== MONITOR_SCHEDULE_API_VERSION) {
      issues.push({ docIndex, name, message: `不支持的 apiVersion「${apiVersion || "(空)"}」，应为 ${MONITOR_SCHEDULE_API_VERSION}` })
      return
    }
    if (kind !== MONITOR_SCHEDULE_KIND) {
      issues.push({ docIndex, name, message: `不支持的 kind「${kind || "(空)"}」，应为 ${MONITOR_SCHEDULE_KIND}` })
      return
    }
    if (!name) {
      issues.push({ docIndex, message: "metadata.name 不能为空" })
      return
    }
    const id = meta.id != null ? String(meta.id).trim() : ""
    if (id && !SCHEDULE_ID_PATTERN.test(id)) {
      issues.push({ docIndex, name, message: `metadata.id「${id}」格式无效` })
      return
    }
    if (id) {
      if (seenIds.has(id)) {
        issues.push({ docIndex, name, message: `重复的 metadata.id「${id}」` })
        return
      }
      seenIds.add(id)
    }

    if ("strategies" in spec) {
      issues.push({ docIndex, name, message: "spec.strategies 已废弃，请改用 spec.skills" })
      return
    }

    const intervalStr = spec.interval != null ? String(spec.interval).trim() : ""
    const intervalSecField = typeof spec.interval_seconds === "number" ? spec.interval_seconds : 0
    const parsedFromStr = intervalStr ? parseIntervalSeconds(intervalStr) : 0
    if (intervalStr && !parsedFromStr) {
      issues.push({ docIndex, name, message: `spec.interval「${intervalStr}」格式无效（示例：15m、1h、1d）` })
      return
    }
    if (parsedFromStr && intervalSecField && parsedFromStr !== intervalSecField) {
      issues.push({ docIndex, name, message: "spec.interval 与 spec.interval_seconds 冲突" })
      return
    }
    const interval_seconds = parsedFromStr || intervalSecField || 300
    if (interval_seconds < 60 || interval_seconds > 7 * 86400) {
      issues.push({ docIndex, name, message: `执行周期 ${interval_seconds}s 超出范围（60s..7d）` })
      return
    }

    const scopeObj = (spec.scope && typeof spec.scope === "object" && !Array.isArray(spec.scope)
      ? spec.scope
      : {}) as Record<string, unknown>
    const rawMode = String(scopeObj.mode ?? "all_online").trim() || "all_online"
    if (!["all_online", "targets", "tags", "ssh_machines"].includes(rawMode)) {
      issues.push({ docIndex, name, message: `不支持的 scope.mode「${rawMode}」` })
      return
    }
    const scope_mode = rawMode as NormalizedMonitorScheduleDoc["scope_mode"]

    const targets: { cluster: string; instance: string }[] = []
    if (Array.isArray(scopeObj.targets)) {
      for (const item of scopeObj.targets) {
        if (typeof item === "string") {
          const [c, inst, extra] = item.split("/")
          if (!c?.trim() || !inst?.trim() || extra !== undefined) {
            issues.push({ docIndex, name, message: `无效的目标格式「${item}」，应为 cluster/instance` })
            return
          }
          targets.push({ cluster: c.trim(), instance: inst.trim() })
        } else if (item && typeof item === "object") {
          const obj = item as Record<string, unknown>
          const c = String(obj.cluster ?? "").trim()
          const inst = String(obj.instance ?? "").trim()
          if (!c || !inst) {
            issues.push({ docIndex, name, message: "目标对象必须包含 cluster 和 instance" })
            return
          }
          targets.push({ cluster: c, instance: inst })
        }
      }
    }
    if (scope_mode === "targets" && targets.length === 0) {
      issues.push({ docIndex, name, message: "scope.mode 为 targets 时必须至少指定一个目标" })
      return
    }

    const inputs = spec.inputs && typeof spec.inputs === "object" && !Array.isArray(spec.inputs)
      ? (spec.inputs as Record<string, unknown>)
      : undefined
    const secretErr = scanForSecrets(inputs, "spec.inputs")
    if (secretErr) {
      issues.push({ docIndex, name, message: secretErr })
      return
    }

    const normalized: NormalizedMonitorScheduleDoc = {
      docIndex,
      ...(id ? { id } : {}),
      name,
      ...(meta.description ? { description: String(meta.description) } : {}),
      enabled: typeof spec.enabled === "boolean" ? spec.enabled : true,
      interval_seconds,
      scope_mode,
      ...(targets.length ? { targets } : {}),
      ...(Array.isArray(scopeObj.tags) ? { tags: scopeObj.tags.map(String).filter(Boolean) } : {}),
      ...(Array.isArray(scopeObj.machine_ids) ? { machine_ids: scopeObj.machine_ids.map(String).filter(Boolean) } : {}),
      ...(Array.isArray(spec.skills) ? { skills: spec.skills.map(String).filter(Boolean) } : {}),
      ...(spec.prompt ? { prompt: String(spec.prompt) } : {}),
      ...(spec.command ? { command: String(spec.command) } : {}),
      ...(inputs ? { inputs } : {}),
      ...(spec.thresholds && typeof spec.thresholds === "object" && !Array.isArray(spec.thresholds)
        ? { thresholds: spec.thresholds as Record<string, unknown> }
        : {}),
    }

    const existing = id
      ? existingSchedules.find((s) => s.id === id)
      : existingSchedules.find((s) => s.name === name)
    items.push({
      docIndex,
      op: existing ? "update" : "create",
      existingId: existing?.id,
      name,
      spec: normalized,
    })
  })

  return { items, issues }
}
