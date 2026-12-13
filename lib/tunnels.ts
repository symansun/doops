import type { Session } from "./client"

export type DetectedTunnelPort = {
  port: number
  process?: string
  protocol?: string
  label?: string
}

export type TunnelStatus = {
  configured: boolean
  tunnelId: string
  connected: boolean
  sessionCount?: number
  activeStreams?: number
  connectedAt?: string
  ports: DetectedTunnelPort[]
  publicOrigin?: string
  routingMode?: string
  reason?: string
}

export type TunnelPreviewGrant = {
  tunnelId: string
  port: number
  path: string
  routingMode: string
  previewUrl: string
  expiresAt: string
}

export type TunnelAgentTokenResult = {
  tunnelId: string
  token: string
  connectUrl: string
  expiresAt: string
}

function authHeaders(session: Session): HeadersInit {
  return session.token ? { Authorization: `Bearer ${session.token}` } : {}
}

async function readErrorMessage(res: Response, fallback: string): Promise<string> {
  try {
    const data = await res.json()
    if (typeof data?.message === "string" && data.message.trim()) return data.message.trim()
    if (typeof data?.error === "string" && data.error.trim()) return data.error.trim()
  } catch {
    // ignore JSON parse errors
  }
  return `${fallback} (HTTP ${res.status})`
}

export async function getTunnelStatus(
  session: Session,
  cluster: string,
  instance: string,
  signal?: AbortSignal,
): Promise<TunnelStatus> {
  const qs = new URLSearchParams({ cluster, instance })
  const res = await fetch(`/api/tunnels/status?${qs.toString()}`, {
    method: "GET",
    headers: authHeaders(session),
    signal,
    cache: "no-store",
  })
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "读取在线端口状态失败"))
  }
  const data = (await res.json()) as Partial<TunnelStatus>
  return {
    configured: Boolean(data.configured),
    tunnelId: typeof data.tunnelId === "string" ? data.tunnelId : "",
    connected: Boolean(data.connected),
    sessionCount: typeof data.sessionCount === "number" ? data.sessionCount : undefined,
    activeStreams: typeof data.activeStreams === "number" ? data.activeStreams : undefined,
    connectedAt: typeof data.connectedAt === "string" ? data.connectedAt : undefined,
    ports: Array.isArray(data.ports)
      ? data.ports.filter((item): item is DetectedTunnelPort => Boolean(item) && typeof item.port === "number" && item.port > 0)
      : [],
    publicOrigin: typeof data.publicOrigin === "string" ? data.publicOrigin : undefined,
    routingMode: typeof data.routingMode === "string" ? data.routingMode : undefined,
    reason: typeof data.reason === "string" ? data.reason : undefined,
  }
}

export async function issueTunnelPreviewGrant(
  session: Session,
  params: {
    cluster: string
    instance: string
    port: number
    path?: string
    mountKind?: "app-live" | "sandbox"
  },
): Promise<TunnelPreviewGrant> {
  const res = await fetch("/api/tunnels/preview-grant", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...authHeaders(session),
    },
    body: JSON.stringify({
      cluster: params.cluster,
      instance: params.instance,
      port: params.port,
      path: params.path?.trim() || "/",
      mountKind: params.mountKind || "app-live",
    }),
  })
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "签发在线访问地址失败"))
  }
  return (await res.json()) as TunnelPreviewGrant
}

export async function issueTunnelAgentToken(
  session: Session,
  cluster: string,
  instance: string,
): Promise<TunnelAgentTokenResult> {
  const res = await fetch("/api/tunnels/agent-token", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...authHeaders(session),
    },
    body: JSON.stringify({ cluster, instance }),
  })
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "生成隧道接入令牌失败"))
  }
  return (await res.json()) as TunnelAgentTokenResult
}

export function isSafePreviewUrl(raw: string): boolean {
  try {
    const u = new URL(raw)
    return u.protocol === "http:" || u.protocol === "https:"
  } catch {
    return false
  }
}
