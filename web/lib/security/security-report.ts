// DoSecurity v2 Multi-Slice Dual-Track Formal Security Report Renderer & QA Redaction Gate.
// Produces self-contained, print-ready A4 HTML/PDF reports in two tracks:
//   - "technical": Internal technical verification dossier (full asset/evidence detail, zero plaintext secrets)
//   - "notice":    Sanitized external / cross-department remediation notice (strips internal IPs, CVEs, code lines, secrets)

import { escapeHtml } from "../monitor/formal-inspection-report.ts"
import type { FindingSeverity } from "../monitor/inspection-scoring.ts"
import {
  SECURITY_PILLAR_META,
  SEVERITY_LABELS,
  type SecurityPostureSummary,
} from "./security-center.ts"

export type SecurityReportTrack = "technical" | "notice"

export interface SecurityReportOptions {
  track: SecurityReportTrack
  title?: string
  organization?: string
  scopeLabel?: string
  scopeSlug?: string
  generatedAt?: string
}

export type SecurityReportEvaluationState =
  | "valid"
  | "unconfigured"
  | "unrun"
  | "failed"
  | "incomplete"

export interface SecurityReportQaResult {
  status: "pass" | "warning" | "blocked"
  redactionCount: number
  checks: string[]
  warnings: string[]
  leakedPatterns: string[]
  evaluationValid: boolean
  evaluationState: SecurityReportEvaluationState
  evaluationLabel: string
}

export interface RenderedSecurityReport {
  html: string
  filename: string
  qa: SecurityReportQaResult
  findingCount: number
  gapCount: number
}

const PRIVATE_IP_RE =
  /\b(?:10(?:\.\d{1,3}){3}|172\.(?:1[6-9]|2\d|3[01])(?:\.\d{1,3}){2}|192\.168(?:\.\d{1,3}){2}|127(?:\.\d{1,3}){3})\b/g
const CVE_ID_RE = /\bCVE-\d{4}-\d{4,7}\b/gi
const SOURCE_LOC_RE = /\b[A-Za-z0-9_.-]+\/(?:[A-Za-z0-9_.-]+\/)*[A-Za-z0-9_.-]+\.(?:go|ts|tsx|js|jsx|py|java|php|rb|sh|yaml|yml|json|conf):\d+\b/g
const SECRET_PATTERNS: Array<{ label: string; re: RegExp }> = [
  { label: "private_key_block", re: /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/g },
  { label: "cloud_access_key", re: /\b(?:AKIA|ASIA)[0-9A-Z]{16}\b/g },
  { label: "github_token", re: /\bgh[pousr]_[A-Za-z0-9]{20,255}\b/g },
  { label: "bearer_token", re: /\bBearer\s+[A-Za-z0-9._~+/=-]{16,}/gi },
  { label: "inline_secret_kv", re: /\b(?:password|passwd|secret|api_key|apikey|access_key_secret|db_password|jwt_secret)\s*[:=]\s*['"]?[A-Za-z0-9._+/=-]{8,}/gi },
]

export function sanitizeTextForTrack(
  raw: string,
  track: SecurityReportTrack,
): { text: string; replacements: number } {
  let text = String(raw ?? "")
  let replacements = 0

  for (const pat of SECRET_PATTERNS) {
    text = text.replace(pat.re, () => {
      replacements += 1
      return "[凭据已脱敏]"
    })
  }

  if (track === "notice") {
    text = text.replace(PRIVATE_IP_RE, () => {
      replacements += 1
      return "[内部地址已脱敏]"
    })
    text = text.replace(CVE_ID_RE, () => {
      replacements += 1
      return "[漏洞编号内部留档]"
    })
    text = text.replace(SOURCE_LOC_RE, () => {
      replacements += 1
      return "[代码位置内部留档]"
    })
  }
  return { text, replacements }
}

function summarizeNoticeEvidence(rootCause: string, severity: FindingSeverity, rawEvidence: string): {
  text: string
  replacements: number
} {
  const sanitized = sanitizeTextForTrack(rawEvidence, "notice")
  const baseSummary = `检出 ${SEVERITY_LABELS[severity]}级风险（归因分类：${rootCause}），已由平台完成只读复核验证；技术取证细节见内部复核档案。`
  if (sanitized.replacements > 0) {
    return { text: baseSummary, replacements: sanitized.replacements }
  }
  return { text: baseSummary, replacements: 0 }
}

export function auditSecurityReportOutput(
  html: string,
  track: SecurityReportTrack,
  redactionCount: number,
  gapCount: number,
  evaluation: {
    valid: boolean
    state: SecurityReportEvaluationState
    label: string
    warning?: string
  } = { valid: gapCount === 0, state: gapCount > 0 ? "incomplete" : "valid", label: gapCount > 0 ? "评估不完整" : "有效评估" },
): SecurityReportQaResult {
  const bodyOnly = html.replace(/<style[\s\S]*?<\/style>/gi, "")
  const checks = [
    "root_cause_capped_scoring",
    "coverage_gaps_explicit",
    "multi_dim_asset_coverage",
    track === "notice" ? "external_notice_sanitized" : "internal_technical_dossier",
  ]
  const warnings: string[] = []
  const leakedPatterns: string[] = []

  for (const pat of SECRET_PATTERNS) {
    pat.re.lastIndex = 0
    if (pat.re.test(bodyOnly)) {
      leakedPatterns.push(pat.label)
    }
  }

  if (track === "notice") {
    PRIVATE_IP_RE.lastIndex = 0
    if (PRIVATE_IP_RE.test(bodyOnly)) {
      leakedPatterns.push("private_ip_in_notice")
    }
    CVE_ID_RE.lastIndex = 0
    if (CVE_ID_RE.test(bodyOnly)) {
      leakedPatterns.push("cve_id_in_notice")
    }
  }

  if (leakedPatterns.length > 0) {
    warnings.push(`质检拦截：检测到敏感模式（${leakedPatterns.join(", ")}），请人工复核后再外发`)
  } else {
    checks.push("zero_plaintext_secret_leak")
    if (track === "notice") {
      checks.push("zero_private_ip_or_cve_in_notice")
    }
  }

  if (!evaluation.valid && evaluation.warning) {
    warnings.push(evaluation.warning)
  } else if (gapCount > 0) {
    warnings.push(`存在 ${gapCount} 项覆盖盲区，高分仅代表已覆盖模块现状，不代表未覆盖项无风险`)
  }

  const status: SecurityReportQaResult["status"] =
    leakedPatterns.length > 0 ? "blocked" : warnings.length > 0 ? "warning" : "pass"

  return {
    status,
    redactionCount,
    checks,
    warnings,
    leakedPatterns,
    evaluationValid: evaluation.valid,
    evaluationState: evaluation.state,
    evaluationLabel: evaluation.label,
  }
}

function pillClassForSeverity(sev: FindingSeverity | string): string {
  const s = String(sev).toLowerCase()
  if (s === "critical" || s === "high" || s === "failed" || s === "error") return "pill-crit"
  if (s === "medium" || s === "low" || s === "warning") return "pill-warn"
  if (s === "pass" || s === "success" || s === "ok" || s === "healthy") return "pill-ok"
  return "pill-muted"
}

function renderSeveritySvgBar(counts: Record<FindingSeverity, number>): string {
  const items: Array<{ key: FindingSeverity; label: string; color: string; count: number }> = [
    { key: "critical", label: "严重", color: "#dc2626", count: counts.critical },
    { key: "high", label: "高危", color: "#ea580c", count: counts.high },
    { key: "medium", label: "中危", color: "#d97706", count: counts.medium },
    { key: "low", label: "低危", color: "#2563eb", count: counts.low },
    { key: "info", label: "信息", color: "#64748b", count: counts.info },
  ]
  const total = items.reduce((acc, it) => acc + it.count, 0)
  if (total === 0) {
    return `<div class="empty-bar">当前纳入范围未检出风险发现（0 项）</div>`
  }
  const width = 640
  let offset = 0
  const rects = items
    .filter((it) => it.count > 0)
    .map((it) => {
      const w = Math.max(4, Math.round((it.count / total) * width))
      const seg = `<rect x="${offset}" y="0" width="${Math.min(w, width - offset)}" height="14" rx="3" fill="${it.color}" />`
      offset += w
      return seg
    })
    .join("")
  const legend = items
    .map(
      (it) =>
        `<span class="legend-item"><span class="dot" style="background:${it.color}"></span>${escapeHtml(it.label)} <strong>${it.count}</strong></span>`,
    )
    .join("")
  return `
    <div class="svg-bar-wrap">
      <svg viewBox="0 0 ${width} 14" width="100%" height="14" role="img" aria-label="安全风险级别分布">${rects}</svg>
      <div class="legend-row">${legend}</div>
    </div>`
}

function formatReportTimestamp(isoOrMs: string | number): string {
  const date = typeof isoOrMs === "number" ? new Date(isoOrMs) : new Date(isoOrMs)
  if (!Number.isFinite(date.getTime())) return String(isoOrMs)
  const pad = (n: number) => String(n).padStart(2, "0")
  const tzMinutes = -date.getTimezoneOffset()
  const sign = tzMinutes >= 0 ? "+" : "-"
  const absMin = Math.abs(tzMinutes)
  const tzLabel = `UTC${sign}${pad(Math.floor(absMin / 60))}:${pad(absMin % 60)}`
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())} (${tzLabel})`
}

function formatReportDayStamp(isoOrMs: string | number): string {
  const date = typeof isoOrMs === "number" ? new Date(isoOrMs) : new Date(isoOrMs)
  if (!Number.isFinite(date.getTime())) return String(isoOrMs).slice(0, 10).replace(/-/g, "")
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}`
}

export function renderSecurityReport(
  posture: SecurityPostureSummary,
  options: SecurityReportOptions,
): RenderedSecurityReport {
  const track = options.track
  const generatedAt = options.generatedAt || new Date().toISOString()
  const generatedAtDisplay = formatReportTimestamp(generatedAt)
  const cutoffDisplay = posture.lastCollectedAtMs > 0 ? formatReportTimestamp(posture.lastCollectedAtMs) : "暂无有效采集"
  const dayStamp = formatReportDayStamp(generatedAt)
  const trackBadge = track === "notice" ? "对外脱敏通报版" : "内部技术复核版"
  const rawTitle = options.title?.trim() || (track === "notice" ? "信息系统网络安全风险整改通报" : "DoSecurity 多维安全态势与暴露面技术复核报告")
  const rawOrg = options.organization?.trim() || "平台运维 / 安全团队"
  const rawScope = options.scopeLabel?.trim() || "全量已授权资产与四大安全支柱"

  let redactionCount = 0
  const clean = (value: string): string => {
    const res = sanitizeTextForTrack(value, track)
    redactionCount += res.replacements
    return res.text
  }

  const title = clean(rawTitle)
  const organization = clean(rawOrg)
  const scopeLabel = clean(rawScope)

  const score = posture.scoreSummary
  const cov = posture.surfaces.coverage
  const enabledSkills = posture.skills.filter((s) => s.enabled)
  const evaluatedSkills = enabledSkills.filter((s) => Boolean(s.latestRun))
  const failedSkills = evaluatedSkills.filter((s) => {
    const st = String(s.latestRun?.status || "").toLowerCase()
    return st === "failed" || st === "error" || st === "timeout"
  })
  const failedOnly = evaluatedSkills.length > 0 && failedSkills.length === evaluatedSkills.length
  const includesRuntime = enabledSkills.some((s) => s.pillar === "runtime")
  const hostCoveragePct =
    includesRuntime && cov.totalHostsInCmdb > 0
      ? Math.round((cov.scannedHosts / cov.totalHostsInCmdb) * 1000) / 10
      : null
  const hostCoverageLow = hostCoveragePct !== null && hostCoveragePct < 50
  let evaluationState: SecurityReportEvaluationState = "valid"
  let evaluationLabel = `安全评级 ${score.grade} 级`
  let scoreDisplay = String(score.score)
  let evaluationWarning = ""
  let gradeTone: "score-ok" | "score-warn" | "score-crit" =
    score.grade === "A" || score.grade === "B"
      ? "score-ok"
      : score.grade === "C"
        ? "score-warn"
        : "score-crit"
  if (enabledSkills.length === 0) {
    evaluationState = "unconfigured"
    evaluationLabel = "未接入，无法评估"
    scoreDisplay = "—"
    gradeTone = "score-warn"
    evaluationWarning = "当前范围暂无已启用的安全能力，暂无法给出安全评分或等级"
  } else if (evaluatedSkills.length === 0) {
    evaluationState = "unrun"
    evaluationLabel = "待首次检查"
    scoreDisplay = "—"
    gradeTone = "score-warn"
    evaluationWarning = "当前范围已接入安全能力但尚未完成首次检查，暂无法给出安全评分或等级"
  } else if (failedOnly) {
    evaluationState = "failed"
    evaluationLabel = "检查失败，结果不可用"
    scoreDisplay = "—"
    gradeTone = "score-crit"
    evaluationWarning = "当前范围最近检查执行失败，结果不可用于安全评级"
  } else if (failedSkills.length > 0 || hostCoverageLow || posture.coverageGaps.length > 0) {
    evaluationState = "incomplete"
    evaluationLabel = "评估不完整，暂无法评级"
    scoreDisplay = "—"
    gradeTone = "score-warn"
    const reasons: string[] = []
    if (failedSkills.length > 0) reasons.push(`${failedSkills.length} 项安全能力检查失败`)
    if (hostCoverageLow) reasons.push(`主机安全覆盖仅 ${cov.scannedHosts}/${cov.totalHostsInCmdb}（${hostCoveragePct}%）`)
    if (posture.coverageGaps.length > 0) reasons.push(`存在 ${posture.coverageGaps.length} 项覆盖盲区`)
    evaluationWarning = `当前范围${reasons.join("、")}，暂不给出安全 A 级或满分结论`
  }
  const evaluationValid = evaluationState === "valid"

  const pillarRowsHtml = posture.pillars
    .map((p) => {
      const statusLabel =
        p.status === "critical"
          ? "存在严重/高危"
          : p.status === "warning"
            ? "存在待整改项"
            : p.status === "pass"
              ? "状态正常"
              : "待首次采集"
      return `<tr>
        <td><strong>${escapeHtml(p.label)}</strong><div class="muted">${escapeHtml(p.description)}</div></td>
        <td><span class="pill ${pillClassForSeverity(p.status)}">${escapeHtml(statusLabel)}</span></td>
        <td class="mono">${p.enabledSkillCount} / ${p.skillCount}</td>
        <td class="mono">${p.findingCount}（高危+ ${p.criticalHighCount}）</td>
        <td class="mono">${p.gapCount}</td>
      </tr>`
    })
    .join("")

  const skillStatusLabel = (st: string) => {
    switch (st.toLowerCase()) {
      case "ready":
        return "待巡检"
      case "disabled":
        return "已停用"
      case "pass":
      case "ok":
      case "healthy":
        return "正常"
      case "warning":
        return "告警"
      case "critical":
        return "严重"
      case "error":
      case "failed":
        return "执行失败"
      case "offline":
        return "离线"
      case "skipped":
        return "已跳过"
      default:
        return st
    }
  }
  const skillsRowsHtml = posture.skills
    .map((sk) => {
      const st = sk.latestRun?.status || (sk.enabled ? "ready" : "disabled")
      return `<tr>
        <td><strong>${escapeHtml(clean(sk.name))}</strong><div class="mono muted">${escapeHtml(SECURITY_PILLAR_META[sk.pillar].shortLabel)} · ${escapeHtml(sk.origin === "builtin" ? "内置核心" : sk.origin === "external" ? "外部插件" : "自定义")}</div></td>
        <td><span class="pill ${pillClassForSeverity(st)}">${escapeHtml(skillStatusLabel(st))}</span></td>
        <td class="mono">${sk.activeScheduleCount} / ${sk.scheduleCount}</td>
        <td class="mono">${sk.findingCount}（高危+ ${sk.criticalHighCount}）</td>
        <td class="mono">${sk.gapCount}</td>
      </tr>`
    })
    .join("")

  const deductionsHtml =
    score.deductions.length > 0
      ? `<section class="card">
          <h2>根因归并扣分明细（封顶模型 · 防止单因放大）</h2>
          <table>
            <thead><tr><th>根因分类</th><th>最高级别</th><th>命中次数</th><th>扣分</th><th>封顶保护</th></tr></thead>
            <tbody>${score.deductions
              .map(
                (d) => `<tr>
                  <td><strong>${escapeHtml(clean(d.label))}</strong>${track === "technical" ? `<div class="mono muted">${escapeHtml(d.root_cause)}</div>` : ""}</td>
                  <td><span class="pill ${pillClassForSeverity(d.severity)}">${escapeHtml(SEVERITY_LABELS[d.severity])}</span></td>
                  <td class="mono">${d.count}</td>
                  <td class="mono">-${d.penalty}</td>
                  <td>${d.capped ? "已封顶" : "未触发"}</td>
                </tr>`,
              )
              .join("")}</tbody>
          </table>
        </section>`
      : ""

  const findingsRowsHtml = posture.findings
    .map((f, idx) => {
      const displayTitle = clean(f.title)
      const displayAsset = clean(f.asset)
      const displayRec = clean(f.recommendation)
      const badges = [
        f.isKeyAsset ? "重点资产" : "",
        f.externalExposed ? "外网可见" : "",
        f.businessSystem ? clean(f.businessSystem) : "",
      ]
        .filter(Boolean)
        .join(" · ")
      const ev =
        track === "notice"
          ? summarizeNoticeEvidence(f.root_cause, f.severity, f.evidence)
          : sanitizeTextForTrack(f.evidence, "technical")
      redactionCount += ev.replacements
      return `<tr>
        <td class="mono">${escapeHtml(track === "notice" ? `SEC-${String(idx + 1).padStart(3, "0")}` : f.id)}</td>
        <td class="mono">${escapeHtml(f.priority)}</td>
        <td><span class="pill ${pillClassForSeverity(f.severity)}">${escapeHtml(SEVERITY_LABELS[f.severity])}</span></td>
        <td><strong>${escapeHtml(displayTitle)}</strong><div class="mono muted">${escapeHtml(displayAsset)}${badges ? ` · ${escapeHtml(badges)}` : ""}</div></td>
        <td>${escapeHtml(SECURITY_PILLAR_META[f.pillar].shortLabel)}<div class="muted">${escapeHtml(clean(f.skillName))}</div></td>
        <td class="small ${track === "technical" ? "mono" : ""}">${escapeHtml(ev.text)}</td>
        <td class="small">${escapeHtml(displayRec)}</td>
      </tr>`
    })
    .join("")

  const findingsHtml =
    posture.findings.length > 0
      ? `<section class="card">
          <h2>${track === "notice" ? "待整改安全风险清单（已脱敏）" : "跨支柱安全风险发现与取证清单"}（共 ${posture.findings.length} 项）</h2>
          <table>
            <thead><tr><th>编号</th><th>优先级</th><th>级别</th><th>风险问题与影响对象</th><th>支柱 / 能力</th><th>${track === "notice" ? "合规摘要" : "脱敏取证"}</th><th>整改要求</th></tr></thead>
            <tbody>${findingsRowsHtml}</tbody>
          </table>
        </section>`
      : evaluationValid
        ? `<section class="card"><h2>安全风险发现</h2><p class="muted">本次有效检查范围内未发现安全风险。</p></section>`
        : `<section class="card"><h2>安全风险发现</h2><p class="muted">当前范围评估依据不足（${escapeHtml(evaluationLabel)}），暂无法得出“无风险”结论。</p></section>`

  const gapsHtml =
    posture.coverageGaps.length > 0
      ? `<section class="card gap-card">
          <h2>检测覆盖盲区与证据边界（共 ${posture.coverageGaps.length} 项 · 盲区不代表无风险）</h2>
          <ul>${posture.coverageGaps
            .map(
              (g) =>
                `<li><strong>${escapeHtml(clean(g.skillName))} / ${escapeHtml(clean(g.module))}</strong>：${escapeHtml(clean(g.reason))} — <span class="muted">${escapeHtml(clean(g.impact))}</span></li>`,
            )
            .join("")}</ul>
        </section>`
      : ""

  const draftHtml = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>${escapeHtml(title)} — ${escapeHtml(trackBadge)}</title>
<style>
  :root { --bg:#f8fafc; --card:#ffffff; --fg:#0f172a; --muted:#475569; --line:#e2e8f0; --ok:#15803d; --warn:#b45309; --crit:#b91c1c; }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", "Microsoft YaHei", sans-serif; background: var(--bg); color: var(--fg); line-height: 1.55; }
  .wrap { max-width: 1080px; margin: 0 auto; padding: 28px 24px 48px; }
  .cover { background: linear-gradient(135deg, #0f172a 0%, #1e3a8a 100%); color: #fff; border-radius: 14px; padding: 28px 32px; display: flex; justify-content: space-between; align-items: center; gap: 24px; margin-bottom: 18px; }
  .cover-badge { display: inline-block; padding: 3px 10px; border-radius: 999px; font-size: 11px; font-weight: 600; background: rgba(255,255,255,0.16); color: #f8fafc; margin-bottom: 10px; }
  .cover h1 { margin: 0 0 8px; font-size: 22px; }
  .cover p { margin: 0 0 12px; color: #cbd5e1; font-size: 13px; }
  .meta-row { display: flex; flex-wrap: wrap; gap: 14px; font-size: 12px; color: #e2e8f0; }
  .score-box { min-width: 168px; flex-shrink: 0; text-align: center; background: rgba(255,255,255,0.12); border: 1px solid rgba(255,255,255,0.22); border-radius: 12px; padding: 14px 18px; }
  .score-num { font-size: 38px; font-weight: 700; line-height: 1.1; }
  .score-grade { font-size: 12px; line-height: 1.4; margin-top: 6px; opacity: 0.94; white-space: nowrap; }
  .score-ok .score-num { color: #86efac; }
  .score-warn .score-num { color: #fde68a; }
  .score-crit .score-num { color: #fca5a5; }
  .card { background: var(--card); border: 1px solid var(--line); border-radius: 12px; padding: 18px 20px; margin-bottom: 16px; break-inside: avoid; }
  .gap-card { border-left: 4px solid var(--warn); background: #fffbeb; }
  h2 { margin: 0 0 12px; font-size: 15px; color: var(--fg); }
  .kpi-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(160px, 1fr)); gap: 10px; margin-bottom: 12px; }
  .kpi-box { border: 1px solid var(--line); border-radius: 8px; padding: 10px 12px; background: #f8fafc; }
  .kpi-label { font-size: 11px; color: var(--muted); }
  .kpi-value { font-size: 20px; font-weight: 700; margin-top: 4px; font-variant-numeric: tabular-nums; }
  .svg-bar-wrap { margin-top: 8px; }
  .legend-row { display: flex; flex-wrap: wrap; gap: 14px; margin-top: 8px; font-size: 12px; color: var(--muted); }
  .legend-item { display: inline-flex; align-items: center; gap: 6px; }
  .dot { width: 8px; height: 8px; border-radius: 999px; display: inline-block; }
  .empty-bar { font-size: 12px; color: var(--ok); background: #f0fdf4; border: 1px solid #bbf7d0; border-radius: 8px; padding: 8px 12px; }
  table { width: 100%; border-collapse: collapse; font-size: 12px; }
  th, td { text-align: left; padding: 8px 10px; border-bottom: 1px solid var(--line); vertical-align: top; }
  th { background: #f1f5f9; font-weight: 600; color: var(--muted); }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
  .small { font-size: 11px; word-break: break-word; }
  .muted { color: var(--muted); font-size: 11px; }
  .pill { display: inline-block; padding: 2px 8px; border-radius: 999px; font-size: 11px; font-weight: 600; }
  .pill-ok { background: #dcfce7; color: var(--ok); }
  .pill-warn { background: #fef3c7; color: var(--warn); }
  .pill-crit { background: #fee2e2; color: var(--crit); }
  .pill-muted { background: #e2e8f0; color: var(--muted); }
  .audit-pass { background: #f0fdf4; border: 1px solid #bbf7d0; color: var(--ok); border-radius: 8px; padding: 10px 14px; font-size: 12px; margin-bottom: 16px; }
  .audit-warn { background: #fffbeb; border: 1px solid #fde68a; color: var(--warn); border-radius: 8px; padding: 10px 14px; font-size: 12px; margin-bottom: 16px; }
  .audit-block { background: #fef2f2; border: 1px solid #fecaca; color: var(--crit); border-radius: 8px; padding: 10px 14px; font-size: 12px; margin-bottom: 16px; }
  footer { text-align: center; font-size: 11px; color: var(--muted); margin-top: 24px; }
  @page { size: A4; margin: 12mm; }
  @media print {
    body { background: #fff; }
    .wrap { max-width: none; padding: 0; }
    .cover { -webkit-print-color-adjust: exact; print-color-adjust: exact; }
    .card { break-inside: avoid; }
  }
</style>
</head>
<body>
<main class="wrap">
  <header class="cover">
    <div>
      <div class="cover-badge">DoSecurity 安全中心 · ${escapeHtml(trackBadge)}</div>
      <h1>${escapeHtml(title)}</h1>
      <p>出具单位：${escapeHtml(organization)} · 评估范围：${escapeHtml(scopeLabel)}</p>
      <div class="meta-row">
        <span>安全能力：${posture.skills.length} 项</span>
        <span>涉及目标：${posture.scannedTargetCount} 个</span>
        <span>涉险站点/主机：${cov.atRiskWebsites} / ${cov.atRiskHosts}</span>
        <span>风险发现：${posture.findings.length} 项</span>
        <span>数据截止：${escapeHtml(cutoffDisplay)}</span>
        <span>生成时间：${escapeHtml(generatedAtDisplay)}</span>
      </div>
    </div>
    <div class="score-box ${gradeTone}">
      <div class="score-num">${escapeHtml(scoreDisplay)}</div>
      <div class="score-grade">${escapeHtml(evaluationLabel)}</div>
    </div>
  </header>
  __DOSECURITY_QA_BANNER__
  <section class="card">
    <h2>安全态势摘要与多维资产覆盖</h2>
    <div class="kpi-grid">
      <div class="kpi-box"><div class="kpi-label">严重风险 (P1)</div><div class="kpi-value">${score.severity_counts.critical}</div></div>
      <div class="kpi-box"><div class="kpi-label">高危风险 (P1)</div><div class="kpi-value">${score.severity_counts.high}</div></div>
      <div class="kpi-box"><div class="kpi-label">中危风险 (P2)</div><div class="kpi-value">${score.severity_counts.medium}</div></div>
      <div class="kpi-box"><div class="kpi-label">低危 / 提示</div><div class="kpi-value">${score.severity_counts.low + score.severity_counts.info}</div></div>
      <div class="kpi-box"><div class="kpi-label">涉险站点（外网暴露 ${cov.externalExposedWebsites}）</div><div class="kpi-value">${cov.atRiskWebsites} / ${cov.totalWebsitesInCmdb}</div></div>
      <div class="kpi-box"><div class="kpi-label">涉险主机（已扫 ${cov.scannedHosts}/${cov.totalHostsInCmdb}）</div><div class="kpi-value">${cov.atRiskHosts}</div></div>
      <div class="kpi-box"><div class="kpi-label">安全防线在线接入</div><div class="kpi-value">${cov.activeDefenses} / ${cov.totalDefenses}</div></div>
      <div class="kpi-box"><div class="kpi-label">覆盖盲区（不视作健康）</div><div class="kpi-value">${posture.coverageGaps.length}</div></div>
    </div>
    ${renderSeveritySvgBar(score.severity_counts)}
  </section>
  <section class="card">
    <h2>四大安全能力支柱态势矩阵</h2>
    <table>
      <thead><tr><th>安全支柱</th><th>综合态</th><th>启用能力</th><th>发现风险</th><th>覆盖盲区</th></tr></thead>
      <tbody>${pillarRowsHtml}</tbody>
    </table>
  </section>
  <section class="card">
    <h2>DoSecurity 安全能力明细（共 ${posture.skills.length} 项）</h2>
    <table>
      <thead><tr><th>安全能力 / 支柱</th><th>最近状态</th><th>生效定时计划</th><th>发现风险</th><th>覆盖盲区</th></tr></thead>
      <tbody>${skillsRowsHtml || '<tr><td colspan="5" class="muted">暂无已启用的安全能力记录。</td></tr>'}</tbody>
    </table>
  </section>
  ${deductionsHtml}
  ${findingsHtml}
  ${gapsHtml}
  <footer>由 DoOps · DoSecurity 安全中心自动生成（轨道：${escapeHtml(trackBadge)} · 脱敏替换 ${redactionCount} 处 · 仅供授权安全治理使用）</footer>
</main>
</body>
</html>`

  const qa = auditSecurityReportOutput(draftHtml, track, redactionCount, posture.coverageGaps.length, {
    valid: evaluationValid,
    state: evaluationState,
    label: evaluationLabel,
    warning: evaluationWarning,
  })
  const qaClass = qa.status === "blocked" ? "audit-block" : qa.status === "warning" ? "audit-warn" : "audit-pass"
  const redactionLabel = qa.leakedPatterns.length > 0 ? "已拦截" : "通过"
  const qaBanner = `<div class="${qaClass}"><strong>脱敏检查：${redactionLabel}（替换 ${qa.redactionCount} 处）</strong> · <strong>评估结论：${escapeHtml(qa.evaluationLabel)}</strong>${qa.warnings.length > 0 ? ` — ${escapeHtml(qa.warnings.join("；"))}` : " — 符合零明文凭据与双轨发布规范。"}</div>`
  const html = draftHtml.replace("__DOSECURITY_QA_BANNER__", qaBanner)

  const rawSlug = (options.scopeSlug || "global")
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9\u4e00-\u9fa5._-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48) || "global"

  return {
    html,
    filename: `dosecurity-${track}-${rawSlug}-${dayStamp}.html`,
    qa,
    findingCount: posture.findings.length,
    gapCount: posture.coverageGaps.length,
  }
}

export function downloadSecurityReportHtml(report: RenderedSecurityReport): void {
  if (typeof window === "undefined") return
  const blob = new Blob([report.html], { type: "text/html;charset=utf-8" })
  const url = URL.createObjectURL(blob)
  const a = document.createElement("a")
  a.href = url
  a.download = report.filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function printSecurityReportPdf(report: RenderedSecurityReport): boolean {
  if (typeof window === "undefined") return false
  const win = window.open("", "_blank")
  if (!win) return false
  win.document.open()
  win.document.write(report.html)
  win.document.close()
  win.focus()
  window.setTimeout(() => {
    try {
      win.print()
    } catch {
      // User canceled print dialog.
    }
  }, 250)
  return true
}
