import type { DetectedTunnelPort } from "./tunnels.ts"

export type PreviewCandidateSource = "ai" | "terminal"

export type PreviewCandidate = {
  port: number
  path: string
  source: PreviewCandidateSource
}

export type MergedPreviewPort = {
  port: number
  path: string
  process?: string
  protocol?: string
  label?: string
  live: boolean
  detectedFrom?: PreviewCandidateSource
}

const RESERVED_CONTROL_PORTS = new Set([42222])
const ANSI_ESCAPE_RE = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])/g
const LOCAL_URL_RE = /https?:\/\/(?:127\.0\.0\.1|localhost|0\.0\.0\.0|\[::1?\]):(\d{2,5})(\/[^\s"'`<>\])}]*)?/gi
const LISTEN_PORT_RE = /(?:listening\s+on|serving\s+http\s+on|running\s+on|started\s+on)[^\n\r]{0,32}?(?:\bport\s+|:)(\d{2,5})\b/gi

export function stripAnsi(raw: string): string {
  return raw.replace(ANSI_ESCAPE_RE, "")
}

export function normalizePreviewPath(raw?: string): string {
  const trimmed = (raw ?? "").trim()
  if (!trimmed) return "/"
  const cleaned = trimmed.replace(/[.,;:!?'"`)\]}]+$/g, "")
  if (!cleaned) return "/"
  return cleaned.startsWith("/") ? cleaned : `/${cleaned}`
}

function isPreviewablePort(port: number): boolean {
  return Number.isInteger(port) && port >= 1 && port <= 65535 && !RESERVED_CONTROL_PORTS.has(port)
}

export function extractPreviewCandidates(
  texts: readonly string[],
  source: PreviewCandidateSource,
): PreviewCandidate[] {
  const byPort = new Map<number, PreviewCandidate>()

  const record = (port: number, path: string) => {
    if (!isPreviewablePort(port)) return
    const normalizedPath = normalizePreviewPath(path)
    const prev = byPort.get(port)
    if (!prev || (prev.path === "/" && normalizedPath !== "/") || normalizedPath !== "/") {
      byPort.set(port, { port, path: normalizedPath, source })
    }
  }

  for (const raw of texts) {
    if (!raw) continue
    const clean = stripAnsi(raw)
    LOCAL_URL_RE.lastIndex = 0
    for (let match = LOCAL_URL_RE.exec(clean); match; match = LOCAL_URL_RE.exec(clean)) {
      record(Number(match[1]), match[2] ?? "/")
    }
    LISTEN_PORT_RE.lastIndex = 0
    for (let match = LISTEN_PORT_RE.exec(clean); match; match = LISTEN_PORT_RE.exec(clean)) {
      const port = Number(match[1])
      if (port === 22) continue
      record(port, "/")
    }
  }

  return Array.from(byPort.values())
}

export function mergePreviewCandidates(
  existing: readonly PreviewCandidate[],
  incoming: readonly PreviewCandidate[],
): readonly PreviewCandidate[] {
  if (incoming.length === 0) return existing
  let changed = false
  const byPort = new Map<number, PreviewCandidate>()
  for (const item of existing) {
    byPort.set(item.port, item)
  }
  for (const cand of incoming) {
    if (!isPreviewablePort(cand.port)) continue
    const prev = byPort.get(cand.port)
    if (!prev) {
      byPort.set(cand.port, cand)
      changed = true
    } else if (cand.path !== "/" && prev.path !== cand.path) {
      byPort.set(cand.port, { ...prev, path: cand.path })
      changed = true
    }
  }
  return changed ? Array.from(byPort.values()) : existing
}

export interface TimelinePreviewItemLike {
  kind?: string
  text?: string
  content?: string
  output?: string
  results?: readonly { kind?: string; text?: string }[]
  parts?: readonly { type?: string; text?: string }[]
}

export function extractPreviewCandidatesFromTimeline(
  items: readonly TimelinePreviewItemLike[],
): PreviewCandidate[] {
  const texts: string[] = []
  for (const item of items) {
    if (!item) continue
    if (typeof item.text === "string" && item.text) texts.push(item.text)
    if (typeof item.content === "string" && item.content) texts.push(item.content)
    if (typeof item.output === "string" && item.output) texts.push(item.output)
    if (Array.isArray(item.results)) {
      for (const res of item.results) {
        if (typeof res?.text === "string" && res.text) texts.push(res.text)
      }
    }
    if (Array.isArray(item.parts)) {
      for (const part of item.parts) {
        if (typeof part?.text === "string" && part.text) texts.push(part.text)
      }
    }
  }
  return extractPreviewCandidates(texts, "ai")
}

export function mergePreviewPorts(
  tunnelPorts: readonly DetectedTunnelPort[],
  detected: readonly PreviewCandidate[],
): MergedPreviewPort[] {
  const merged = new Map<number, MergedPreviewPort>()

  for (const item of tunnelPorts) {
    if (!isPreviewablePort(item.port)) continue
    merged.set(item.port, {
      port: item.port,
      path: "/",
      process: item.process,
      protocol: item.protocol,
      label: item.label,
      live: true,
    })
  }

  for (const cand of detected) {
    if (!isPreviewablePort(cand.port)) continue
    const existing = merged.get(cand.port)
    if (existing) {
      merged.set(cand.port, {
        ...existing,
        path: cand.path !== "/" ? cand.path : existing.path,
        detectedFrom: cand.source,
      })
    } else {
      merged.set(cand.port, {
        port: cand.port,
        path: cand.path,
        live: false,
        detectedFrom: cand.source,
      })
    }
  }

  return Array.from(merged.values()).sort((a, b) => {
    if (a.live !== b.live) return a.live ? -1 : 1
    return a.port - b.port
  })
}
