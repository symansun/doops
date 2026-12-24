// 展示用格式化：时间、数量、字节。
//
// 每个面板过去各写一份 `new Date(x).toLocaleString(...)`，区域设置、12/24 小时制、
// 秒/毫秒单位各不相同，同一个时间在不同页面显示格式不一致。这里只保留一处实现，
// 单位由调用方用 TimeUnit 显式声明，避免 "v * 1000" 这种隐式换算散落在组件里。

export type TimeUnit = "iso" | "ms" | "s"

// 中文界面统一用 zh-CN、24 小时制；各页面保持一致，便于对照日志和审计记录。
const DATE_TIME: Intl.DateTimeFormatOptions = { hour12: false }

function parse(value: string | number | Date | null | undefined, unit: TimeUnit): Date | null {
  if (value === null || value === undefined || value === "") return null
  if (value instanceof Date) return Number.isNaN(value.getTime()) ? null : value
  // 秒级时间戳（后端 inspections/周报的 unix 秒）和毫秒时间戳分开声明，不做猜测。
  const numeric = typeof value === "number" ? (unit === "s" ? value * 1000 : value) : Number.NaN
  const date = typeof value === "number" ? new Date(numeric) : new Date(value)
  return Number.isNaN(date.getTime()) ? null : date
}

/**
 * 格式化为本地日期时间。无法解析时原样返回字符串，空值返回 fallback。
 *
 * unit 默认 "iso"（ISO 字符串或毫秒已能区分）；传 "s" 表示入参是 unix 秒。
 */
export function formatDateTime(
  value: string | number | Date | null | undefined,
  options: { unit?: TimeUnit; timeZone?: string; fallback?: string } = {},
): string {
  const { unit = "iso", timeZone, fallback = "—" } = options
  const date = parse(value, unit)
  if (!date) {
    if (value === null || value === undefined || value === "") return fallback
    return typeof value === "string" ? value : fallback
  }
  return date.toLocaleString("zh-CN", timeZone ? { ...DATE_TIME, timeZone } : DATE_TIME)
}

/** 只格式化日期部分，用于到期日这类不需要时分秒的展示。 */
export function formatDate(
  value: string | number | Date | null | undefined,
  options: { unit?: TimeUnit; fallback?: string } = {},
): string {
  const { unit = "iso", fallback = "—" } = options
  const date = parse(value, unit)
  if (!date) {
    if (value === null || value === undefined || value === "") return fallback
    return typeof value === "string" ? value : fallback
  }
  return date.toLocaleDateString("zh-CN")
}

/** 保留两位小数的数值四舍五入。 */
export function round2(value: number): number {
  return Math.round(value * 100) / 100
}

/** 千分位数字。可空时返回 fallback，而不是 "NaN"。 */
export function formatNumber(
  value: number | null | undefined,
  options: { digits?: number; fallback?: string } = {},
): string {
  const { digits, fallback = "—" } = options
  if (typeof value !== "number" || !Number.isFinite(value)) return fallback
  return value.toLocaleString("zh-CN", digits === undefined ? undefined : { maximumFractionDigits: digits })
}

/** 字节数按 MiB 展示，保留两位小数（诊断面板的既有约定）。 */
export function formatMiB(value: number | null | undefined, fallback = "—"): string {
  if (typeof value !== "number" || !Number.isFinite(value)) return fallback
  return (value / 1048576).toLocaleString("zh-CN", { maximumFractionDigits: 2 })
}

/** 毫秒耗时格式化（< 1s 显示 ms，>= 1s 显示 s）。 */
export function formatDuration(ms: number | null | undefined, fallback = "—"): string {
  if (typeof ms !== "number" || !Number.isFinite(ms) || ms <= 0) return fallback
  if (ms < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(1)} s`
}

/** 毫秒时长转为“刚刚 / X 秒前 / X 分钟前 / X 小时前 / X 天前”。 */
export function formatRelativeAge(
  ageMs: number | null | undefined,
  options: { fallback?: string; justNowMs?: number; allowNegative?: boolean } = {},
): string {
  const { fallback = "—", justNowMs = 60_000, allowNegative = false } = options
  if (typeof ageMs !== "number" || !Number.isFinite(ageMs)) return fallback
  if (!allowNegative && ageMs < 0) return fallback
  const diff = Math.max(0, ageMs)
  if (diff < justNowMs) return "刚刚"
  if (diff < 60_000) return `${Math.floor(diff / 1000)} 秒前`
  const min = Math.floor(diff / 60_000)
  if (min < 60) return `${min} 分钟前`
  const hr = Math.floor(min / 60)
  if (hr < 24) return `${hr} 小时前`
  return `${Math.floor(hr / 24)} 天前`
}

/** 时间戳或 ISO 字符串相对于当前时间的中文描述。 */
export function formatRelativeTime(
  value: string | number | Date | null | undefined,
  options: { unit?: TimeUnit; fallback?: string; justNowMs?: number } = {},
): string {
  const { unit = "iso", fallback = "—", justNowMs = 60_000 } = options
  const date = parse(value, unit)
  if (!date) return fallback
  return formatRelativeAge(Date.now() - date.getTime(), {
    fallback,
    justNowMs,
    allowNegative: true,
  })
}

function scaledCompact(value: number): string {
  if (value < 10) return String(Number(value.toFixed(1)))
  return String(Math.round(value))
}

/**
 * 字节数格式化（二进制单位 KiB / MiB / GiB / TiB）。
 *
 * - style="precision"（默认）：<= 0 返回 "0 B"，按量级保留 0/1/2 位小数，适合监控面板。
 * - style="compact"：小于 10 保留 1 位小数并去尾 .0，负数或非法值返回 "?"，适合文件错误提示。
 */
export function formatBytes(
  bytes: number,
  options: { style?: "precision" | "compact"; fallback?: string } = {},
): string {
  const { style = "precision", fallback } = options
  if (style === "compact") {
    if (!Number.isFinite(bytes) || bytes < 0) return fallback ?? "?"
    if (bytes < 1024) return `${bytes} B`
    const kib = bytes / 1024
    if (kib < 1024) return `${scaledCompact(kib)} KiB`
    const mib = kib / 1024
    if (mib < 1024) return `${scaledCompact(mib)} MiB`
    return `${scaledCompact(mib / 1024)} GiB`
  }
  if (!Number.isFinite(bytes) || bytes <= 0) return fallback ?? "0 B"
  const units = ["B", "KiB", "MiB", "GiB", "TiB"]
  let value = bytes
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  const digits = index === 0 ? 0 : value >= 100 ? 0 : value >= 10 ? 1 : 2
  return `${value.toFixed(digits)} ${units[index]}`
}

export interface CsvColumn<T> {
  header: string
  value: (row: T) => string | number | boolean | null | undefined
}

const FORMULA_PREFIX = /^[=+\-@\t\r]/

export function csvCell(raw: string | number | boolean | null | undefined): string {
  if (raw === null || raw === undefined) return ""
  let text = typeof raw === "boolean" ? (raw ? "true" : "false") : String(raw)
  text = text.replace(/\r\n/g, "\n").replace(/\r/g, "\n")
  if (FORMULA_PREFIX.test(text)) {
    text = `'${text}`
  }
  if (/[",\n]/.test(text)) {
    return `"${text.replace(/"/g, '""')}"`
  }
  return text
}

export function buildCsvContent<T>(rows: readonly T[], columns: readonly CsvColumn<T>[]): string {
  const lines: string[] = [columns.map((col) => csvCell(col.header)).join(",")]
  for (const row of rows) {
    lines.push(columns.map((col) => csvCell(col.value(row))).join(","))
  }
  return `\uFEFF${lines.join("\r\n")}\r\n`
}

export function downloadCsv<T>(filename: string, rows: readonly T[], columns: readonly CsvColumn<T>[]): void {
  const safeName = filename.trim().endsWith(".csv") ? filename.trim() : `${filename.trim() || "export"}.csv`
  const content = buildCsvContent(rows, columns)
  const blob = new Blob([content], { type: "text/csv;charset=utf-8;" })
  const url = URL.createObjectURL(blob)
  const link = document.createElement("a")
  link.href = url
  link.download = safeName
  link.style.display = "none"
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
