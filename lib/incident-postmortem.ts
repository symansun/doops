export interface PostmortemTimelineItem {
  id?: string
  kind?: string
  role?: string
  type?: string
  text?: string
  content?: string
  title?: string
  command?: string
  status?: string
  input?: unknown
  output?: unknown
  createdAt?: number
}

export interface IncidentPostmortemDraft {
  name: string
  title: string
  content: string
}

const SECRET_PATTERNS: RegExp[] = [
  /-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]+PRIVATE KEY-----/g,
  /\b(Bearer\s+)[A-Za-z0-9._~+/=-]{12,}/gi,
  /\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key)\s*([:=])\s*([^\s"'`,;]{4,})/gi,
  /\bsk-[A-Za-z0-9_-]{16,}\b/g,
]

export function sanitizePostmortemText(input: string): string {
  let out = input || ""
  out = out.replace(SECRET_PATTERNS[0], "[REDACTED_PRIVATE_KEY]")
  out = out.replace(SECRET_PATTERNS[1], "$1[REDACTED]")
  out = out.replace(SECRET_PATTERNS[2], "$1$2[REDACTED]")
  out = out.replace(SECRET_PATTERNS[3], "[REDACTED_KEY]")
  return out
}

function extractText(item: PostmortemTimelineItem): string {
  if (typeof item.text === "string" && item.text.trim()) return item.text.trim()
  if (typeof item.content === "string" && item.content.trim()) return item.content.trim()
  return ""
}

function extractCommand(item: PostmortemTimelineItem): string {
  if (typeof item.command === "string" && item.command.trim()) return item.command.trim()
  if (item.input && typeof item.input === "object") {
    const rec = item.input as Record<string, unknown>
    for (const k of ["command", "cmd", "script"]) {
      if (typeof rec[k] === "string" && (rec[k] as string).trim()) {
        return (rec[k] as string).trim()
      }
    }
  }
  return ""
}

function formatDateYMD(date: Date): string {
  const y = date.getFullYear()
  const m = String(date.getMonth() + 1).padStart(2, "0")
  const d = String(date.getDate()).padStart(2, "0")
  return `${y}-${m}-${d}`
}

function buildSlug(seed: string): string {
  const cleaned = seed
    .toLowerCase()
    .replace(/[^a-z0-9\u4e00-\u9fa5]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 32)
  return cleaned || "incident"
}

function truncateTitle(raw: string, maxLen: number): string {
  const clean = raw.replace(/^\[引用资产:[^\]]*\]\s*/, "").trim()
  if (clean.length <= maxLen) return clean
  let cut = maxLen
  // Avoid splitting an ASCII word/identifier (e.g. kube-system -> kube-sy)
  if (/[A-Za-z0-9_-]/.test(clean[cut - 1] ?? "") && /[A-Za-z0-9_-]/.test(clean[cut] ?? "")) {
    const boundary = clean.slice(0, cut).search(/[\s,，。；;、：:（）()【】[\]/|][^\s,，。；;、：:（）()【】[\]/|]*$/)
    if (boundary >= Math.floor(maxLen * 0.45)) {
      cut = boundary
    }
  }
  return `${clean.slice(0, cut).trimEnd()}…`
}

export function buildIncidentPostmortemDraft(params: {
  cluster: string
  instance: string
  sessionId: string
  items: readonly PostmortemTimelineItem[]
  now?: Date
}): IncidentPostmortemDraft {
  const now = params.now ?? new Date()
  const ymd = formatDateYMD(now)
  const userMessages: string[] = []
  const assistantMessages: string[] = []
  const commands: string[] = []

  for (const item of params.items) {
    const kind = (item.kind || item.type || item.role || "").toLowerCase()
    const text = sanitizePostmortemText(extractText(item))
    const cmd = sanitizePostmortemText(extractCommand(item))
    if (kind === "user" || item.role === "user") {
      if (text) userMessages.push(text)
    } else if (kind === "assistant" || kind === "message" || item.role === "assistant") {
      if (text) assistantMessages.push(text)
    } else if (kind.includes("tool") || cmd) {
      if (cmd && !commands.includes(cmd)) commands.push(cmd)
    }
  }

  const firstQuestion = userMessages[0] || `${params.cluster}/${params.instance} 运维排查`
  const titleLine = truncateTitle(firstQuestion.split(/\r?\n/)[0].trim(), 48)
  const slug = buildSlug(`${params.cluster}-${params.instance}-${params.sessionId.slice(-6)}`)
  const name = `postmortems/${ymd}-${slug}.md`

  const latestConclusion = assistantMessages[assistantMessages.length - 1] || "（待补充最终结论与恢复验证）"
  const commandLines =
    commands.length > 0
      ? commands.slice(0, 12).map((c) => `- \`${c.replace(/`/g, "'").slice(0, 180)}\``).join("\n")
      : "- （本次排查未记录命令执行或均为只读问答）"

  const questionLines =
    userMessages.length > 0
      ? userMessages.slice(0, 6).map((q, idx) => `${idx + 1}. ${q.slice(0, 240)}`).join("\n")
      : "1. （待补充故障现象）"

  const content = [
    `# 故障复盘：${titleLine}`,
    "",
    `- **日期**：${ymd}`,
    `- **目标环境**：\`${params.cluster}/${params.instance}\``,
    `- **关联会话**：\`${params.sessionId}\``,
    `- **状态**：已归档（可继续在知识库中修订）`,
    "",
    "## 1. 现象与排查诉求",
    "",
    questionLines,
    "",
    "## 2. 关键排查命令与证据（已脱敏）",
    "",
    commandLines,
    "",
    "## 3. 根因分析与处置结论",
    "",
    latestConclusion.slice(0, 4000),
    "",
    "## 4. 后续改进与预防项（Action Items）",
    "",
    "- [ ] 核对是否需要补充定时巡检项或调整告警阈值",
    "- [ ] 确认相关运行手册 / 应急预案已同步更新",
    "",
  ].join("\n")

  return { name, title: titleLine, content }
}
