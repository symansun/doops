import type { AuditEvent } from "./client.ts"
import type { MonitorResourceIssue } from "../monitor/monitor-engine.ts"

export interface HumanizedMonitorIssue {
  categoryLabel: string
  title: string
  headline: string
  badgeLabel: string
  technicalDetail: string
  /** True when the warning comes purely from container mount deduplication uncertainty while disk usage is normal. */
  isAdvisoryDedupOnly?: boolean
}

export interface FormattedMonitorIssues {
  summary: string
  tooltip: string
  primary: HumanizedMonitorIssue
  effectiveCount: number
}

const ISSUE_CATEGORY_LABELS: Record<string, string> = {
  compliance: "安全加固建议",
  security: "安全提醒",
  resource: "资源告警",
  availability: "可用性提醒",
  runtime: "运行环境提示",
  config: "配置异常",
  service: "服务异常",
  network: "网络提醒",
  k8s: "集群异常",
}

const SYSCTL_PLAIN_DESCRIPTIONS: Record<string, string> = {
  "kernel.dmesg_restrict": "普通用户可查看系统内核日志，建议开启日志访问限制",
  "kernel.kptr_restrict": "普通用户可查看内核内存地址，建议开启内核指针隐藏",
  "kernel.randomize_va_space": "内存地址随机化防护未完全开启，建议调整为完整防护",
  "fs.protected_hardlinks": "文件硬链接防提权保护未开启，建议开启",
  "fs.protected_symlinks": "文件软链接防提权保护未开启，建议开启",
  "net.ipv4.tcp_syncookies": "TCP 抗 SYN 洪水攻击保护未开启，建议开启",
  "net.ipv4.conf.all.rp_filter": "网络反向路径防伪造校验未开启，建议开启",
  "net.ipv4.conf.default.rp_filter": "默认网卡反向路径校验未开启，建议开启",
  "net.ipv4.ip_forward": "系统开启了 IP 转发，非网关节点建议关闭",
  "fs.suid_dumpable": "特权进程崩溃内存转储未关闭，建议关闭",
  "net.ipv4.conf.all.accept_redirects": "系统允许接收 ICMP 路由重定向，建议关闭",
  "net.ipv4.conf.all.send_redirects": "系统允许发送 ICMP 路由重定向，建议关闭",
}

export const THRESHOLD_METRIC_LABELS: Record<string, string> = {
  cpu_percent: "CPU 使用率",
  memory_percent: "内存使用率",
  disk_percent: "磁盘使用率",
  load_1m: "1 分钟系统负载",
  disk_latency_ms: "磁盘读写延迟",
  disk_io_latency_ms: "磁盘读写延迟",
  response_time_ms: "服务响应耗时",
  error_rate: "请求错误率",
  gpu_percent: "GPU 利用率",
  gpu_memory_percent: "GPU 显存使用率",
  gpu_temp_max_c: "GPU 温度",
  net_bytes_per_sec: "网卡吞吐",
}

export function formatThresholdMetricLabel(metric: string): string {
  const key = (metric || "").trim()
  return THRESHOLD_METRIC_LABELS[key] || key || "监控指标"
}

export function formatThresholdValue(metric: string, threshold: number): string {
  const key = (metric || "").trim().toLowerCase()
  if (key.endsWith("_percent") || key === "error_rate" || key.endsWith("_pct")) {
    return `${threshold}%`
  }
  if (key.endsWith("_ms")) {
    return `${threshold} ms`
  }
  if (key.endsWith("_c")) {
    return `${threshold}°C`
  }
  return String(threshold)
}

export function issueCategoryDisplayLabel(category?: string): string {
  const key = (category || "").trim().toLowerCase()
  return ISSUE_CATEGORY_LABELS[key] || "巡检提醒"
}

/**
 * Strips internal rubric tags like "(M4)" and implementation notes like "（按卷去重）"
 * so check titles read naturally to everyday console users.
 */
export function cleanCheckDisplayName(rawName?: string, fallbackId?: string): string {
  const raw = (rawName || "").trim()
  if (raw) {
    const cleaned = raw
      .replace(/\s*[（(]M\d+[)）]/gi, "")
      .replace(/\s*[（(]按卷去重[)）]/g, "")
      .trim()
    if (cleaned) return cleaned
  }
  return (fallbackId || "").trim() || "巡检项"
}

function buildTechnicalDetail(issue: MonitorResourceIssue): string {
  const parts: string[] = []
  const name = (issue.name || issue.id || "").trim()
  const value = (issue.value || "").trim()
  const detail = (issue.detail || "").trim()
  if (name) parts.push(name)
  if (value && !detail.includes(value)) parts.push(`当前值：${value}`)
  if (detail) parts.push(detail)
  return parts.join(" · ")
}

function parseSysctlDeviations(detail: string): Array<{ param: string; value: string; expected?: string }> {
  const results: Array<{ param: string; value: string; expected?: string }> = []
  const re = /([a-z0-9_]+(?:\.[a-z0-9_]+)+)\s*=\s*([^\s,，(（]+)(?:\s*[（(]期望\s*([^)）]+)[)）])?/gi
  for (const match of detail.matchAll(re)) {
    results.push({
      param: match[1].toLowerCase(),
      value: match[2],
      expected: match[3]?.trim(),
    })
  }
  return results
}

function extractDedupPairPaths(text: string): string {
  const match = text.match(/(\/[^\s(（≈，,]+)\s*\([^)]*\)\s*≈\s*(\/[^\s(（≈，,]+)/)
  if (!match) return ""
  return `${match[1]} 与 ${match[2]}`
}

function parseMountUsage(value: string): { mount: string; percent: number | null } {
  const trimmed = value.trim()
  const m = trimmed.match(/^(.+?)\s+(\d+(?:\.\d+)?)%$/)
  if (m) {
    const pct = Number(m[2])
    return { mount: m[1].trim(), percent: Number.isFinite(pct) ? pct : null }
  }
  const pctOnly = trimmed.match(/(\d+(?:\.\d+)?)%/)
  if (pctOnly) {
    const pct = Number(pctOnly[1])
    return { mount: "", percent: Number.isFinite(pct) ? pct : null }
  }
  return { mount: trimmed, percent: null }
}

function formatUptimeHuman(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return ""
  if (seconds < 60) return `${Math.max(0, Math.round(seconds))} 秒`
  const mins = Math.floor(seconds / 60)
  if (mins < 60) return `${mins} 分钟`
  const hours = Math.floor(mins / 60)
  return `${hours} 小时`
}

function isDiskDedupDetail(detail: string): boolean {
  return detail.includes("近似去重") || detail.includes("无法证明为同一底层设备")
}

/**
 * Translates raw Skill inspection check output into plain, user-friendly Chinese
 * while retaining the exact technical details for hover tooltips and drill-down reports.
 */
export function humanizeMonitorIssue(
  issue: MonitorResourceIssue,
  context?: { diskPercent?: number | null },
): HumanizedMonitorIssue {
  const id = (issue.id || "").trim().toLowerCase()
  const title = cleanCheckDisplayName(issue.name, issue.id)
  const value = (issue.value || "").trim()
  const detail = (issue.detail || "").trim()
  const technicalDetail = buildTechnicalDetail(issue)

  if (id === "host.sysctl" || detail.includes("kernel.") || detail.includes("fs.protected_") || detail.includes("net.ipv4.")) {
    const deviations = parseSysctlDeviations(detail)
    if (deviations.length === 1) {
      const first = deviations[0]
      const desc =
        SYSCTL_PLAIN_DESCRIPTIONS[first.param] ||
        `系统内核安全参数 ${first.param} 未达到基线要求，建议加固`
      return {
        categoryLabel: "安全加固建议",
        title: "系统安全基线",
        headline: desc,
        badgeLabel: "安全建议",
        technicalDetail,
      }
    }
    if (deviations.length > 1) {
      const first = deviations[0]
      const firstDesc = SYSCTL_PLAIN_DESCRIPTIONS[first.param]
      const headline = firstDesc
        ? `${firstDesc.replace(/，建议.*$/, "")}等 ${deviations.length} 项安全配置建议加固`
        : `${deviations.length} 项系统内核安全参数建议加固`
      return {
        categoryLabel: "安全加固建议",
        title: "系统安全基线",
        headline,
        badgeLabel: "安全建议",
        technicalDetail,
      }
    }
    return {
      categoryLabel: "安全加固建议",
      title: "系统安全基线",
      headline: detail || "存在待加固的系统安全配置项，请查看报告确认",
      badgeLabel: "安全建议",
      technicalDetail,
    }
  }

  if (id === "host.disk_dedup") {
    const pair = extractDedupPairPaths(detail)
    return {
      categoryLabel: "磁盘统计提示",
      title: "容器磁盘挂载统计",
      headline: pair
        ? `容器内 ${pair} 容量相近，系统已自动去重避免重复统计（非磁盘满）`
        : "检测到容器内存在容量相近的挂载路径，已自动去重避免重复统计（非磁盘满）",
      badgeLabel: "挂载提示",
      technicalDetail,
      isAdvisoryDedupOnly: true,
    }
  }

  if (id === "k8s.node_disk") {
    if (value.includes("盲区") || value === "未采集" || detail.includes("盲区") || detail.includes("未能读取 kubelet")) {
      return {
        categoryLabel: "监控盲区",
        title: "K8s 节点本地磁盘",
        headline: detail || "未能采集全部 K8s 节点本地磁盘，请授予只读 nodes/proxy 权限或将宿主纳入主机巡检",
        badgeLabel: value.includes("盲区") ? "节点磁盘盲区" : "节点盘未采集",
        technicalDetail,
      }
    }
    const parsed = parseMountUsage(value)
    const pct = parsed.percent ?? context?.diskPercent ?? null
    if (pct != null && pct >= 90) {
      return {
        categoryLabel: "节点磁盘告急",
        title: "K8s 节点本地磁盘",
        headline: `${value}，已逼近 DiskPressure 驱逐线，请尽快清理节点空间`,
        badgeLabel: `节点盘 ${Math.round(pct)}%`,
        technicalDetail,
      }
    }
    if (pct != null && pct >= 80) {
      return {
        categoryLabel: "节点磁盘紧张",
        title: "K8s 节点本地磁盘",
        headline: `${value}，建议提前清理镜像或本地日志`,
        badgeLabel: `节点盘 ${Math.round(pct)}%`,
        technicalDetail,
      }
    }
    return {
      categoryLabel: "节点磁盘提醒",
      title: "K8s 节点本地磁盘",
      headline: value ? `${value}（部分节点未采集或需关注）` : detail || "节点本地磁盘状态需关注",
      badgeLabel: pct != null ? `节点盘 ${Math.round(pct)}%` : "节点盘提醒",
      technicalDetail,
    }
  }

  if (id === "k8s.scope") {
    return {
      categoryLabel: "覆盖范围提醒",
      title: "K8s 节点可见性",
      headline: detail || value || "当前命名空间跨多台宿主运行，但无只读节点权限，无法监测各节点磁盘与压力",
      badgeLabel: "多节点盲区",
      technicalDetail,
    }
  }

  if (id === "host.k8s_single_node_scope") {
    return {
      categoryLabel: "覆盖范围提醒",
      title: "单 Pod 宿主视角",
      headline: detail || "当前仅采集 Agent 所在单台宿主节点，同命名空间其余节点未覆盖",
      badgeLabel: "单 Pod 视角",
      technicalDetail,
    }
  }

  if (id === "host.disk") {
    if (value === "未采集" || detail.includes("df 不可用") || detail.includes("磁盘容量未知")) {
      return {
        categoryLabel: "采集受限",
        title: "磁盘空间",
        headline: "未能读取磁盘空间数据，请检查节点挂载或执行权限",
        badgeLabel: "磁盘未采集",
        technicalDetail,
      }
    }
    const parsed = parseMountUsage(value)
    const pct = parsed.percent ?? context?.diskPercent ?? null
    const mountPrefix = parsed.mount ? `${parsed.mount} ` : ""
    if (pct != null && pct < 80 && isDiskDedupDetail(detail)) {
      return {
        categoryLabel: "磁盘统计提示",
        title: "容器磁盘挂载统计",
        headline: `${mountPrefix}空间充足（已用 ${pct.toFixed(1)}%），仅提示容器存在容量相近的挂载路径（已自动去重）`,
        badgeLabel: "挂载提示",
        technicalDetail,
        isAdvisoryDedupOnly: true,
      }
    }
    if (pct != null && pct >= 90) {
      return {
        categoryLabel: "磁盘空间告急",
        title: "磁盘空间",
        headline: `${mountPrefix}使用率已达 ${pct.toFixed(1)}%，空间即将耗尽，请尽快清理`,
        badgeLabel: `磁盘 ${Math.round(pct)}%`,
        technicalDetail,
      }
    }
    if (pct != null && pct >= 80) {
      return {
        categoryLabel: "磁盘空间紧张",
        title: "磁盘空间",
        headline: `${mountPrefix}使用率已达 ${pct.toFixed(1)}%，建议及时清理空间`,
        badgeLabel: `磁盘 ${Math.round(pct)}%`,
        technicalDetail,
      }
    }
    return {
      categoryLabel: "磁盘提醒",
      title: "磁盘空间",
      headline: value ? `${value} 需要关注` : detail || "磁盘状态需要关注",
      badgeLabel: pct != null ? `磁盘 ${Math.round(pct)}%` : "磁盘提醒",
      technicalDetail,
    }
  }

  if (id === "host.cpu_memory") {
    if (detail.includes("不可得")) {
      return {
        categoryLabel: "采集受限",
        title: "CPU 与内存",
        headline: "未能完整采集该节点的 CPU 或内存使用率",
        badgeLabel: "指标缺失",
        technicalDetail,
      }
    }
    return {
      categoryLabel: "资源负载偏高",
      title: "CPU 与内存",
      headline: value ? `${value}，负载偏高，建议排查高占用进程` : "CPU 或内存负载偏高，建议排查高占用进程",
      badgeLabel: "负载偏高",
      technicalDetail,
    }
  }

  if (id === "host.disk_io") {
    if (value === "未采集" || detail.includes("物理块设备")) {
      return {
        categoryLabel: "采集受限",
        title: "磁盘读写性能",
        headline: "当前节点运行在容器环境中，无法读取宿主机物理磁盘读写延迟",
        badgeLabel: "I/O 未采集",
        technicalDetail,
      }
    }
    return {
      categoryLabel: "磁盘读写偏慢",
      title: "磁盘读写性能",
      headline: value ? `磁盘读写延迟偏高（${value}），可能影响服务响应` : "磁盘读写延迟偏高，可能影响服务响应",
      badgeLabel: "磁盘慢",
      technicalDetail,
    }
  }

  if (id === "host.network") {
    if (detail.includes("错/丢包") || detail.includes("丢包")) {
      return {
        categoryLabel: "网络异常",
        title: "物理网卡",
        headline: "网卡检测到错包或丢包，建议排查网络链路与交换机状态",
        badgeLabel: "网卡丢包",
        technicalDetail,
      }
    }
    if (value === "未采集") {
      return {
        categoryLabel: "采集受限",
        title: "物理网卡",
        headline: "未能读取物理网卡流量信息",
        badgeLabel: "网卡未采集",
        technicalDetail,
      }
    }
  }

  if (id === "host.gpu") {
    return {
      categoryLabel: "GPU 告警",
      title: "GPU 算力与显存",
      headline: value ? `GPU 显存或温度偏高（${value}），建议检查算力任务` : "GPU 显存或温度偏高，建议检查算力任务",
      badgeLabel: "GPU 告警",
      technicalDetail,
    }
  }

  if (id === "host.processes") {
    if (value === "unknown" || detail.includes("未能采集") || detail.includes("未知")) {
      return {
        categoryLabel: "采集受限",
        title: "进程健康",
        headline: "当前环境未能读取完整的进程状态信息",
        badgeLabel: "进程未采集",
        technicalDetail,
      }
    }
    return {
      categoryLabel: "进程提醒",
      title: "进程健康",
      headline: value ? `检测到异常僵尸进程（${value}），建议排查异常退出的程序` : "检测到异常僵尸进程，建议排查",
      badgeLabel: "僵尸进程",
      technicalDetail,
    }
  }

  if (id === "host.uptime") {
    const secMatch = value.match(/^(\d+)s$/i)
    const dur = secMatch ? formatUptimeHuman(Number(secMatch[1])) : ""
    return {
      categoryLabel: "节点刚重启",
      title: "运行状态",
      headline: dur
        ? `节点近期发生过重启（已运行 ${dur}），请确认是否为计划内操作`
        : "节点近期发生过重启，请确认是否为计划内操作",
      badgeLabel: "刚重启",
      technicalDetail,
    }
  }

  if (id.endsWith(".python3")) {
    return {
      categoryLabel: "采集依赖缺失",
      title: "巡检运行环境",
      headline: "节点缺少 Python3 运行环境，部分巡检指标未能自动采集",
      badgeLabel: "缺少依赖",
      technicalDetail,
    }
  }

  if (id === "app.nginx_config") {
    return {
      categoryLabel: "配置异常",
      title: "Nginx 配置",
      headline: "Nginx 配置文件存在语法错误，可能影响服务重载或重启",
      badgeLabel: "Nginx 异常",
      technicalDetail,
    }
  }

  if (id.startsWith("app.http")) {
    return {
      categoryLabel: "网站探测异常",
      title,
      headline: value ? `${title}（${value}），请检查服务是否正常响应` : `${title}探测失败，请检查服务是否正常响应`,
      badgeLabel: "网站异常",
      technicalDetail,
    }
  }

  if (id === "app.listeners") {
    return {
      categoryLabel: "端口监听提醒",
      title: "本机监听端口",
      headline: detail || value || "本机服务监听端口存在异常，请查看详情",
      badgeLabel: "端口提醒",
      technicalDetail,
    }
  }

  if (id.startsWith("proxy.")) {
    return {
      categoryLabel: "代理风险提示",
      title,
      headline: detail ? `${title}：${detail}` : `${title}需要核查是否符合安全规范`,
      badgeLabel: "代理提醒",
      technicalDetail,
    }
  }

  const categoryLabel = issueCategoryDisplayLabel(issue.category)
  let headline = ""
  if (title && detail) {
    headline = `${title}：${detail}`
  } else if (title && value) {
    headline = `${title}（${value}）`
  } else {
    headline = detail || value || title
  }
  return {
    categoryLabel,
    title,
    headline,
    badgeLabel: categoryLabel,
    technicalDetail,
  }
}

/**
 * Deduplicates paired advisory disk-dedup checks (host.disk < 80% + host.disk_dedup)
 * and formats a clear user-facing summary plus a full tooltip with raw technical context.
 */
export function formatMonitorIssuesForDisplay(
  issues: readonly MonitorResourceIssue[],
  context?: { diskPercent?: number | null },
): FormattedMonitorIssues | null {
  const valid = issues.filter((it) => it && (it.name || it.detail || it.value || it.id))
  if (valid.length === 0) return null

  const humanized = valid.map((it) => ({
    raw: it,
    view: humanizeMonitorIssue(it, context),
  }))

  // When host.disk (<80% with dedup note) and host.disk_dedup appear together,
  // they describe the exact same container mount-deduplication observation.
  const deduped: typeof humanized = []
  let seenAdvisoryDedup = false
  for (const item of humanized) {
    if (item.view.isAdvisoryDedupOnly) {
      if (seenAdvisoryDedup) continue
      seenAdvisoryDedup = true
    }
    deduped.push(item)
  }

  // Prefer real resource/security/compliance alerts ahead of purely advisory dedup notes.
  deduped.sort((a, b) => Number(Boolean(a.view.isAdvisoryDedupOnly)) - Number(Boolean(b.view.isAdvisoryDedupOnly)))

  const primary = deduped[0].view
  const extra = deduped.length > 1 ? `（另有 ${deduped.length - 1} 项提醒）` : ""
  const summary = `${primary.categoryLabel} · ${primary.headline}${extra}`
  const techLines = deduped
    .map((entry) => entry.view.technicalDetail)
    .filter(Boolean)
  const tooltip =
    techLines.length > 0 && techLines[0] !== primary.headline
      ? `${summary}\n原始巡检明细：${techLines.join("；")}`
      : summary

  return {
    summary,
    tooltip,
    primary,
    effectiveCount: deduped.length,
  }
}

/* ============================ 审计记录与内部任务文案 ============================ */

const AUDIT_ACTION_LABELS: Record<string, { full: string; compact: string }> = {
  "auth:login": { full: "密码登录", compact: "登录" },
  "auth:login_failed": { full: "登录失败", compact: "失败" },
  "auth:login_rate_limited": { full: "登录限流", compact: "限流" },
  "auth:token_rejected": { full: "令牌认证拒绝", compact: "鉴权拒绝" },
  "auth:forbidden": { full: "越权访问拦截", compact: "越权拦截" },
  "agent:connect_rejected": { full: "节点接入拒绝", compact: "接入拒绝" },
  exec: { full: "命令执行", compact: "命令" },
  shell: { full: "命令执行", compact: "命令" },
  ask: { full: "AI 助手", compact: "AI" },
  "ai:exec": { full: "AI 执行命令", compact: "AI命令" },
  "skill:exec": { full: "技能执行", compact: "技能" },
  "guard:blocked": { full: "安全拦截", compact: "拦截" },
  agent_prompt: { full: "AI 助手", compact: "AI" },
  "terminal:open": { full: "打开终端", compact: "开终端" },
  "terminal:exec": { full: "终端命令", compact: "终端" },
  "terminal:close": { full: "关闭终端", compact: "关终端" },
  "terminal:ai": { full: "终端 AI", compact: "AI" },
  read: { full: "读取文件", compact: "读取" },
  file_read: { full: "读取文件", compact: "读取" },
  write: { full: "写入文件", compact: "写入" },
  file_write: { full: "写入文件", compact: "写入" },
  push: { full: "上传文件", compact: "上传" },
  pull: { full: "下载文件", compact: "下载" },
  info: { full: "节点信息", compact: "信息" },
  node_info: { full: "节点信息", compact: "信息" },
  check: { full: "部署检查", compact: "检查" },
  check_deployment: { full: "部署检查", compact: "检查" },
  clean: { full: "清理工作区", compact: "清理" },
  clean_workspace: { full: "清理工作区", compact: "清理" },
  proxy: { full: "代理转发", compact: "代理" },
  "agent:upgrade": { full: "Agent 升级", compact: "升级" },
  "background:cancel": { full: "停止后台任务", compact: "停止" },
  "audit:purge": { full: "审计清理", compact: "清理" },
  "targets:list": { full: "节点列表", compact: "列表" },
  "credential:create": { full: "新建凭据", compact: "凭据" },
  "credential:metadata": { full: "查看凭据", compact: "凭据" },
  "credential:grant": { full: "凭据授权", compact: "授权" },
  "credential:use": { full: "使用凭据", compact: "凭据" },
  "credential:verify": { full: "凭据校验", compact: "校验" },
  "credential:rotate": { full: "凭据轮换", compact: "轮换" },
  "credential:revoke": { full: "凭据吊销", compact: "吊销" },
  "credential:audit": { full: "凭据审计", compact: "审计" },
  account: { full: "账号管理", compact: "账号" },
  admin: { full: "平台管理", compact: "管理" },
  "edge:admin": { full: "边缘通道管理", compact: "通道" },
  "edge:view": { full: "查看边缘通道", compact: "通道" },
  "monitor:run": { full: "定时巡检", compact: "巡检" },
  "asset_monitor:collect": { full: "资源指标采集", compact: "采集" },
}

const AUDIT_STATUS_LABELS: Record<string, string> = {
  success: "成功",
  ok: "成功",
  completed: "成功",
  running: "执行中",
  executing: "执行中",
  accepted: "已受理",
  observing: "观测中",
  outcome_unknown: "结果未知",
  error: "失败",
  failed: "失败",
  forbidden: "无权限",
  blocked: "已拦截",
  canceled: "已取消",
  offline: "节点离线",
  busy: "节点忙碌",
  rate_limited: "触发限流",
  unknown: "未知",
}

const INTERNAL_TOOL_DESCRIPTIONS: Record<string, { label: string; compactAction: string }> = {
  doops_shell: { label: "系统自动巡检采集", compactAction: "巡检" },
  doops_skill_sync: { label: "同步巡检工具包到节点", compactAction: "同步" },
  doops_skill_exec: { label: "运行受管凭据 Skill 脚本", compactAction: "Skill" },
  mcp_doops_skill_exec: { label: "运行受管凭据 Skill 脚本", compactAction: "Skill" },
  mcp_doops_ssh_exec: { label: "受管 SSH 远程执行", compactAction: "SSH" },
  doops_node_info: { label: "自动探测节点基础信息", compactAction: "探测" },
  doops_credential_materialize: { label: "下发托管凭据到节点", compactAction: "凭据" },
  doops_credential_cleanup: { label: "清理节点托管凭据", compactAction: "凭据" },
  doops_credential_import: { label: "从集群导入托管凭据", compactAction: "凭据" },
  doops_agent_upgrade: { label: "执行 Agent 版本升级", compactAction: "升级" },
  doops_k8s: { label: "自动采集 Kubernetes 集群状态", compactAction: "集群" },
  doops_database_inventory: { label: "自动采集数据库实例信息", compactAction: "数据库" },
  doops_cos_sync: { label: "同步对象存储快照", compactAction: "同步" },
  doops_file_read: { label: "系统读取节点配置文件", compactAction: "读取" },
  doops_file_write: { label: "系统写入节点配置文件", compactAction: "写入" },
  doops_agent_prompt: { label: "系统自动 AI 巡检分析", compactAction: "AI" },
  doops_check_deployment: { label: "自动校验部署状态", compactAction: "检查" },
}

export function humanizeAuditActor(userId?: string, username?: string): string {
  const cleanName = (username || "").trim()
  if (cleanName && cleanName !== "internal" && cleanName !== "system") return cleanName
  const trimmed = (userId || "").trim()
  if (!trimmed || trimmed === "internal" || trimmed === "system") return "系统自动"
  return trimmed
}

export function humanizeAuditStatus(status?: string): string {
  const key = (status || "").trim().toLowerCase()
  if (!key) return "未知"
  return AUDIT_STATUS_LABELS[key] || status || "未知"
}

export function humanizeAuditAction(
  action?: string,
  opts?: { compact?: boolean; commandSummary?: string },
): string {
  const summary = (opts?.commandSummary || "").trim()
  const internalMatch = summary.match(/^internal\s+([a-z0-9_:-]+)$/i)
  if (internalMatch) {
    const known = INTERNAL_TOOL_DESCRIPTIONS[internalMatch[1].toLowerCase()]
    if (known) {
      return opts?.compact ? known.compactAction : known.label
    }
  }
  const key = (action || "").trim().replace(/^doops_/, "")
  const entry = AUDIT_ACTION_LABELS[key]
  if (entry) return opts?.compact ? entry.compact : entry.full
  return key || "操作"
}

export function humanizeAuditCommand(
  event: Pick<AuditEvent, "command_summary" | "action" | "user_id">,
): { label: string; raw: string; isInternal: boolean } {
  const raw = (event.command_summary || "").trim()
  if (raw) {
    const internalMatch = raw.match(/^internal\s+([a-z0-9_:-]+)$/i)
    if (internalMatch) {
      const toolName = internalMatch[1].toLowerCase()
      const known = INTERNAL_TOOL_DESCRIPTIONS[toolName]
      if (known) {
        return { label: known.label, raw, isInternal: true }
      }
      return { label: `系统内部任务（${internalMatch[1]}）`, raw, isInternal: true }
    }
    return { label: raw, raw, isInternal: false }
  }
  const fallback = humanizeAuditAction(event.action)
  return { label: fallback, raw: event.action || "", isInternal: false }
}

/* ============================ 巡检报告与产物可视化标签 ============================ */

const INSPECTION_STATUS_LABELS: Record<string, string> = {
  pass: "正常",
  passed: "正常",
  ok: "正常",
  healthy: "正常",
  success: "成功",
  normal: "正常",
  active: "活跃",
  running: "运行中",
  ready: "就绪",
  up: "在线",
  bound: "已绑定",
  warning: "告警",
  warn: "告警",
  degraded: "降级",
  partial: "部分完成",
  pending: "等待中",
  critical: "严重",
  error: "错误",
  fail: "失败",
  failed: "失败",
  unhealthy: "异常",
  down: "离线",
  offline: "离线",
  alert: "告警",
  skipped: "已跳过",
  skip: "已跳过",
  unknown: "未知",
  inactive: "未启用",
  stopped: "已停止",
  disabled: "已停用",
}

const INSPECTION_FIELD_LABELS: Record<string, string> = {
  id: "编号",
  name: "检查项",
  title: "标题",
  category: "分类",
  status: "状态",
  health: "健康状态",
  result: "结果",
  level: "级别",
  severity: "严重程度",
  value: "当前值",
  threshold: "阈值",
  detail: "说明",
  message: "说明",
  summary: "摘要",
  reason: "原因",
  key: "指标键",
  label: "指标名称",
  unit: "单位",
  mount: "挂载点",
  device: "设备",
  device_id: "设备",
  interface: "网卡",
  param: "参数",
  expected: "期望值",
  hostname: "主机名",
  os: "操作系统",
  os_info: "操作系统",
  kernel: "内核版本",
  kernel_info: "内核版本",
  cluster: "分组 / 集群",
  instance: "实例",
  uptime_seconds: "运行时长（秒）",
  used_pct: "使用率",
  used_bytes: "已用空间",
  total_bytes: "总空间",
  avail_bytes: "可用空间",
  shared_volume: "共享卷",
  checks: "巡检检查项",
  metrics: "采集指标",
  mounts: "磁盘挂载点",
  host: "主机信息",
  target: "目标节点",
  gpus: "GPU 设备",
  sysctl: "内核安全参数",
  top_cpu: "CPU 占用排行",
  top_memory: "内存占用排行",
  networks: "网络接口",
  disk_io: "磁盘读写性能",
  containers: "运行中容器",
  abnormal_pods: "异常 Pod",
  nodes: "集群节点",
  listeners: "本机监听端口",
  endpoints: "接口探测",
  charts: "可视化图表",
  evidence: "采集证据",
  warnings: "提醒项",
  errors: "错误项",
  latency_ms: "延迟（ms）",
  reads: "读次数",
  writes: "写次数",
  read_bytes: "读字节",
  write_bytes: "写字节",
  rx_bytes_per_sec: "入流量（B/s）",
  tx_bytes_per_sec: "出流量（B/s）",
  errors_delta: "错/丢包增量",
  pid: "进程号",
  command: "命令",
  cpu_pct: "CPU%",
  mem_pct: "内存%",
  namespace: "命名空间",
  restarts: "重启次数",
  phase: "阶段",
  port: "端口",
  process: "进程",
  addr: "监听地址",
  url: "站点地址",
  internal_url: "内网地址",
  internal_source: "内网地址来源",
  backend_url: "后端地址",
  upstream_url: "回源地址",
  resolved_ip: "解析 IP",
  access_scope: "访问范围",
  status_code: "状态码",
  cert_days_left: "证书剩余（天）",
  today_pv: "今日 PV",
  today_uv: "今日 UV",
  week_pv: "本周 PV",
  month_pv: "本月 PV",
  dns_status: "DNS 状态",
  dns_internal: "内网 DNS",
  dns_public: "公网 DNS",
  dns_cname: "CNAME",
  dns_note: "DNS 说明",
  abnormal_sites: "异常与告警站点",
  traffic_top: "热门访问站点",
  traffic_summary: "流量总览",
}

export function humanizeInspectionStatusLabel(status?: string): string {
  const key = (status || "").trim().toLowerCase()
  if (!key) return "—"
  return INSPECTION_STATUS_LABELS[key] || status || "—"
}

export function humanizeInspectionFieldLabel(key: string): string {
  const trimmed = (key || "").trim()
  if (!trimmed) return ""
  return INSPECTION_FIELD_LABELS[trimmed.toLowerCase()] || trimmed
}

/**
 * Formats a row from a Skill artifact's `checks` array so everyday operators can
 * read plain-Chinese titles and explanations while engineers still see raw parameters.
 */
export function humanizeInspectionCheckRow(row: Record<string, unknown>): Record<string, unknown> {
  const id = typeof row.id === "string" ? row.id : ""
  const name = typeof row.name === "string" ? row.name : ""
  const category = typeof row.category === "string" ? row.category : ""
  const status = typeof row.status === "string" ? row.status : ""
  const value = typeof row.value === "string" ? row.value : undefined
  const detail = typeof row.detail === "string" ? row.detail : undefined

  const isAbnormal = ["warning", "warn", "critical", "error", "fail", "failed"].includes(status.trim().toLowerCase())
  const next: Record<string, unknown> = { ...row }
  if (name) {
    next.name = cleanCheckDisplayName(name, id)
  }
  if (category) {
    next.category = issueCategoryDisplayLabel(category)
  }
  if (isAbnormal && (id || name || detail)) {
    const h = humanizeMonitorIssue({ id, name, category, status, value, detail })
    if (h.headline) {
      next.detail =
        detail && h.headline !== detail && !h.headline.includes(detail)
          ? `${h.headline}（原始明细：${detail}）`
          : h.headline
    }
  }
  return next
}
