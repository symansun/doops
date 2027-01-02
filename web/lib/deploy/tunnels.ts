import { apiGet, apiPost } from "../core/api-client.ts"
import type { Session } from "../core/client.ts"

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

export async function getTunnelStatus(
  session: Session,
  cluster: string,
  instance: string,
  signal?: AbortSignal,
): Promise<TunnelStatus> {
  if (session.demo) {
    return (await import("../demo/demo.ts")).demoGetTunnelStatus(cluster, instance)
  }
  const qs = new URLSearchParams({ cluster, instance })
  const data = await apiGet<Partial<TunnelStatus>>(`/api/tunnels/status?${qs.toString()}`, {
    headers: authHeaders(session),
    signal,
    fallbackError: "读取在线端口状态失败",
  })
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
  if (session.demo) {
    return (await import("../demo/demo.ts")).demoIssueTunnelPreviewGrant(params)
  }
  return apiPost<TunnelPreviewGrant>(
    "/api/tunnels/preview-grant",
    {
      cluster: params.cluster,
      instance: params.instance,
      port: params.port,
      path: params.path?.trim() || "/",
      mountKind: params.mountKind || "app-live",
    },
    {
      headers: authHeaders(session),
      fallbackError: "签发在线访问地址失败",
    },
  )
}

export async function issueTunnelAgentToken(
  session: Session,
  cluster: string,
  instance: string,
): Promise<TunnelAgentTokenResult> {
  if (session.demo) {
    return (await import("../demo/demo.ts")).demoIssueTunnelAgentToken(cluster, instance)
  }
  return apiPost<TunnelAgentTokenResult>(
    "/api/tunnels/agent-token",
    { cluster, instance },
    {
      headers: authHeaders(session),
      fallbackError: "生成隧道接入令牌失败",
    },
  )
}

export function isSafePreviewUrl(raw: string): boolean {
  try {
    const u = new URL(raw)
    return u.protocol === "http:" || u.protocol === "https:"
  } catch {
    return false
  }
}
