/**
 * Pure detection and sanitization helpers for the runtime `DOOPS_HIDE_TIME_FIELDS`
 * toggle. Kept framework-free so all patterns are unit-tested under Node.
 */

const PURE_TIME_HEADERS = new Set([
  // Chinese
  "时间",
  "日期",
  "时刻",
  "创建时间",
  "更新时间",
  "修改时间",
  "开始时间",
  "结束时间",
  "执行时间",
  "启动时间",
  "核验时间",
  "验证时间",
  "过期时间",
  "到期时间",
  "失效时间",
  "推送时间",
  "发布时间",
  "采集时间",
  "扫描时间",
  "巡检时间",
  "同步时间",
  "发生时间",
  "记录时间",
  "操作时间",
  "生成时间",
  "基准执行时间",
  "宿主采集时间",
  "最后心跳",
  "最近心跳",
  "最后联系",
  "最近联系",
  "最后在线",
  "最近在线",
  "最后活跃",
  "最近活跃",
  "最近使用",
  "最后使用",
  "最近执行",
  "上次执行",
  "下次执行",
  "最近运行",
  "上次运行",
  "下次运行",
  "最近扫描",
  "上次扫描",
  "最近巡检",
  "上次巡检",
  "最近采集",
  "最近同步",
  "最近更新",
  "最近发布",
  "最近触发",
  "最近投递",
  "最近探测",
  "最近观测",
  "最后观测",
  "首次发现",
  "最后发现",
  "运行时长",
  "在线时长",
  "连接时长",
  // English
  "time",
  "timestamp",
  "date",
  "created",
  "updated",
  "modified",
  "created at",
  "updated at",
  "modified at",
  "last seen",
  "last run",
  "next run",
  "started at",
  "finished at",
  "expires at",
  "verified at",
  "observed at",
  "pushed at",
  "published at",
])

const EXTRA_TIME_LABELS = new Set([
  "创建于",
  "更新于",
  "核验于",
  "采集于",
  "发布于",
  "扫描于",
  "开始",
  "结束",
  "上次",
  "下次",
])

function normalizeLabel(raw: string): string {
  return raw
    .trim()
    .replace(/[：:]+$/, "")
    .replace(/\s+/g, " ")
    .trim()
}

export function isPureTimeColumnHeader(raw: string): boolean {
  const norm = normalizeLabel(raw)
  if (!norm) return false
  if (PURE_TIME_HEADERS.has(norm) || PURE_TIME_HEADERS.has(norm.toLowerCase())) {
    return true
  }
  return /^(?:[\u4e00-\u9fa5]{1,6})(?:时间|日期)$/.test(norm)
}

export function isTimeFieldLabel(raw: string): boolean {
  const norm = normalizeLabel(raw)
  if (!norm) return false
  return isPureTimeColumnHeader(norm) || EXTRA_TIME_LABELS.has(norm)
}

/**
 * Strips pure time segments from composite table headers such as
 * `操作 ID / 时间` -> `操作 ID`, `执行时间 / 耗时` -> `耗时`, `状态 / 最近扫描` -> `状态`.
 * Returns `null` when the header does not need rewriting.
 */
export function stripTimeHeaderPart(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed || !/[\/·|]/.test(trimmed)) return null
  const sepMatch = trimmed.match(/\s*([\/·|])\s*/)
  if (!sepMatch) return null
  const sep = sepMatch[1]
  const parts = trimmed.split(/\s*[\/·|]\s*/).map((p) => p.trim()).filter(Boolean)
  if (parts.length < 2) return null
  const kept = parts.filter((part) => !isPureTimeColumnHeader(part))
  if (kept.length === parts.length || kept.length === 0) return null
  return kept.join(` ${sep} `)
}

// ISO / YYYY-MM-DD / YYYY/MM/DD / YYYY年MM月DD日 with optional time & timezone
const FULL_DATE_TIME_SOURCE =
  "(?:(?:19|20)\\d{2}[-/]\\d{1,2}[-/]\\d{1,2}(?:[T\\s]+(?:[01]?\\d|2[0-3]):[0-5]\\d(?::[0-5]\\d)?(?:\\.\\d{1,6})?(?:Z|[+-]\\d{2}:?\\d{2})?)?|(?:19|20)\\d{2}年\\d{1,2}月\\d{1,2}日(?:\\s*(?:[01]?\\d|2[0-3]):[0-5]\\d(?::[0-5]\\d)?)?)"

// Standalone HH:MM:SS (24h)
const FULL_CLOCK_SOURCE = "(?:[01]\\d|2[0-3]):[0-5]\\d:[0-5]\\d"

// Standalone HH:MM (24h), only for pure values / chart ticks
const SHORT_CLOCK_SOURCE = "(?:[01]\\d|2[0-3]):[0-5]\\d"

// Relative time phrases
const RELATIVE_TIME_SOURCE =
  "(?:刚刚|\\d+\\s*(?:秒|分钟|小时|天|周|个月|年)前|\\d+\\s*(?:s|m|h|d)\\s+ago|just\\s+now)"

// Connected / uptime duration phrases with explicit label (e.g. "已连接 不足 1 小时", "已连接 3 小时", "运行时长 120h")
const LABELED_DURATION_SOURCE =
  "(?:已连接|运行时长|在线时长|连接时长|已运行)\\s*[：:]?\\s*(?:不足\\s*\\d+\\s*(?:秒|分钟|小时|天)|(?:\\d+\\s*(?:天|小时|分钟|秒|d|h|m|s)\\s*){1,3})"

// Optional label prefix immediately preceding a timestamp
const LABEL_PREFIX_SOURCE =
  "(?:(?:最近|最后|上次|下次|首次)?(?:更新|创建|修改|开始|结束|核验|验证|过期|到期|推送|发布|采集|扫描|巡检|同步|探测|观测|执行|运行|触发|投递|心跳|联系|在线|活跃|使用|成功快照)(?:时间|于)?|生成时间|时间|日期|心跳|触发于|开始|结束)\\s*[：:]?\\s*"

// Optional trailing suffix right after a timestamp (e.g. "2026/12/14 00:36:49 更新")
const LABEL_SUFFIX_SOURCE = "\\s*(?:更新|采集|核验|扫描|巡检|同步|发布|推送|创建|执行)"

const PURE_TIME_VALUE_RE = new RegExp(
  `^(?:[·•|—\\-/]\\s*)?(?:${LABELED_DURATION_SOURCE}|(?:${LABEL_PREFIX_SOURCE})?(?:${FULL_DATE_TIME_SOURCE}|${FULL_CLOCK_SOURCE}|${SHORT_CLOCK_SOURCE}|${RELATIVE_TIME_SOURCE})(?:${LABEL_SUFFIX_SOURCE})?)(?:\\s*[·•|—\\-/])?$`,
  "i",
)

const CHART_TICK_RE = new RegExp(
  `^(?:${FULL_DATE_TIME_SOURCE}|${FULL_CLOCK_SOURCE}|${SHORT_CLOCK_SOURCE}|(?:0?[1-9]|1[0-2])[-/](?:0?[1-9]|[12]\\d|3[01]))$`,
)

const INLINE_TIME_RE = new RegExp(
  `${LABELED_DURATION_SOURCE}|(?:${LABEL_PREFIX_SOURCE})?(?:${FULL_DATE_TIME_SOURCE}|${FULL_CLOCK_SOURCE}|${RELATIVE_TIME_SOURCE})(?:${LABEL_SUFFIX_SOURCE})?`,
  "gi",
)

export function isPureTimeValueText(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed) return false
  return PURE_TIME_VALUE_RE.test(trimmed)
}

export function isChartTimeTickText(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed) return false
  return CHART_TICK_RE.test(trimmed)
}

/**
 * Removes inline date/time/relative-time fragments from mixed UI text and tidies up
 * orphaned separators (`·`, `|`, `—`, `•`). Preserves non-time content intact.
 */
export function stripInlineTimeText(raw: string): string {
  if (!raw) return raw
  const replaced = raw.replace(INLINE_TIME_RE, "")
  if (replaced === raw) return raw
  const cleaned = replaced
    .replace(/\s*[·•|—]\s*(?=[·•|—]|$)/g, "")
    .replace(/^\s*[·•|—]\s*/, "")
    .replace(/\s*[·•|—]\s*$/, "")
    .replace(/\(\s*\)/g, "")
    .replace(/（\s*）/g, "")
    .replace(/\s{2,}/g, " ")
    .trim()
  return cleaned
}
