"use client"

import { copyToClipboard } from "@/lib/core/clipboard"
import { useCallback, useEffect, useMemo, useState } from "react"
import { Check, Copy, ExternalLink, Eye, Globe, KeyRound, RefreshCw, X } from "lucide-react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import {
  getTunnelStatus,
  isSafePreviewUrl,
  issueTunnelAgentToken,
  issueTunnelPreviewGrant,
  type TunnelAgentTokenResult,
  type TunnelPreviewGrant,
  type TunnelStatus,
} from "@/lib/deploy/tunnels"
import {
  mergePreviewPorts,
  normalizePreviewPath,
  type PreviewCandidate,
} from "@/lib/deploy/service-preview"
import { Badge, Button, Input, Modal, StatusBanner } from "../ui"

function formatExpiry(iso?: string): string {
  if (!iso) return ""
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) return ""
  return new Date(ts).toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" })
}

export function ServicePreviewDialog({
  open,
  onClose,
  session,
  target,
  detectedPorts = [],
}: {
  open: boolean
  onClose: () => void
  session: Session
  target: Target
  detectedPorts?: readonly PreviewCandidate[]
}) {
  const { cluster, instance } = target
  const [status, setStatus] = useState<TunnelStatus | null>(null)
  const [loading, setLoading] = useState(false)
  const [loadError, setLoadError] = useState("")
  const [actionError, setActionError] = useState("")
  const [openingPort, setOpeningPort] = useState<number | null>(null)
  const [manualPort, setManualPort] = useState("")
  const [manualPath, setManualPath] = useState("/")
  const [activePreview, setActivePreview] = useState<TunnelPreviewGrant | null>(null)
  const [previewPathInput, setPreviewPathInput] = useState("/")
  const [iframeRevision, setIframeRevision] = useState(0)
  const [tokenLoading, setTokenLoading] = useState(false)
  const [agentToken, setAgentToken] = useState<TunnelAgentTokenResult | null>(null)
  const [copiedKey, setCopiedKey] = useState<string | null>(null)

  const refreshStatus = useCallback(async (signal?: AbortSignal) => {
    setLoading(true)
    setLoadError("")
    try {
      const next = await getTunnelStatus(session, cluster, instance, signal)
      setStatus(next)
    } catch (err) {
      if ((err as Error).name === "AbortError") return
      setLoadError((err as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session, cluster, instance])

  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    void refreshStatus(controller.signal)
    return () => controller.abort()
  }, [open, refreshStatus])

  useEffect(() => {
    setActivePreview(null)
    setAgentToken(null)
    setActionError("")
  }, [cluster, instance])

  const mergedPorts = useMemo(
    () => mergePreviewPorts(status?.ports ?? [], detectedPorts),
    [status?.ports, detectedPorts],
  )

  const openPort = useCallback(
    async (port: number, rawPath = "/", mode: "inline" | "tab" = "inline") => {
      if (!Number.isInteger(port) || port <= 0 || port > 65535) {
        setActionError("请输入 1–65535 之间的有效端口号")
        return
      }
      const path = normalizePreviewPath(rawPath)
      setActionError("")
      setOpeningPort(port)
      try {
        const grant = await issueTunnelPreviewGrant(session, {
          cluster,
          instance,
          port,
          path,
          mountKind: "app-live",
        })
        if (!isSafePreviewUrl(grant.previewUrl)) {
          throw new Error("隧道网关返回了无效的预览地址")
        }
        if (mode === "tab") {
          window.open(grant.previewUrl, "_blank", "noopener,noreferrer")
        } else {
          setActivePreview(grant)
          setPreviewPathInput(grant.path || path)
          setIframeRevision((n) => n + 1)
        }
      } catch (err) {
        setActionError((err as Error).message)
      } finally {
        setOpeningPort(null)
      }
    },
    [session, cluster, instance],
  )

  const generateAgentToken = useCallback(async () => {
    setActionError("")
    setTokenLoading(true)
    try {
      const result = await issueTunnelAgentToken(session, cluster, instance)
      setAgentToken(result)
    } catch (err) {
      setActionError((err as Error).message)
    } finally {
      setTokenLoading(false)
    }
  }, [session, cluster, instance])

  const copyValue = useCallback(async (key: string, text: string) => {
    if (await copyToClipboard(text)) {
      setCopiedKey(key)
      setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 2000)
    } else {
      setActionError("复制失败，请手动选中复制")
    }
  }, [])

  const tunnelConnected = Boolean(status?.configured && status?.connected)

  return (
    <Modal
      open={open}
      onClose={onClose}
      size="xl"
      data-testid="service-preview-dialog"
      title={
        <span className="flex flex-wrap items-center gap-2">
          <Globe aria-hidden="true" className="size-4 text-primary" />
          <span>在线预览 · {cluster}/{instance}</span>
          {status?.configured ? (
            <Badge variant={status.connected ? "success" : "warning"}>
              {status.connected ? "隧道在线" : "等待 Agent 接入"}
            </Badge>
          ) : status ? (
            <Badge variant="outline">未配置隧道网关</Badge>
          ) : null}
        </span>
      }
      description={
        status?.publicOrigin
          ? `统一预览出口 ${status.publicOrigin}（${status.routingMode ?? "path"}）· Tunnel ${status.tunnelId}`
          : "通过 DoOps 授权隧道直接在线预览当前目标 Agent 上的本地 Web / API 服务"
      }
      headerExtra={
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={loading}
          onClick={() => void refreshStatus()}
        >
          <RefreshCw aria-hidden="true" className={`size-3.5 ${loading ? "motion-safe:animate-spin" : ""}`} />
          <span>刷新端口</span>
        </Button>
      }
      contentClassName={activePreview ? "max-w-5xl" : undefined}
    >
      <div className="space-y-4">
        {loadError && <StatusBanner tone="warning">读取隧道状态失败：{loadError}</StatusBanner>}
        {actionError && <StatusBanner tone="error">{actionError}</StatusBanner>}

        {status && !status.configured && (
          <div className="rounded-lg bg-muted/30 p-3 text-xs leading-5 text-muted-foreground">
            当前 Gateway 尚未启用隧道预览网关。请联系平台管理员在 Gateway 配置{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_URL</code> 与{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_SECRET</code>，并在目标 Agent 注入{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_AGENT_TOKEN</code> 后即可在线预览服务。
          </div>
        )}

        {status && status.configured && !status.connected && (
          <div className="space-y-3 rounded-lg bg-muted/30 p-3 text-xs leading-5 text-muted-foreground">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                隧道网关已就绪，等待目标 <code className="font-mono text-foreground">{status.tunnelId}</code> 的{" "}
                <code className="font-mono text-foreground">tunnel-agent</code> 建立连接。
              </div>
              {sessionIsAdmin(session) ? (
                <Button
                  type="button"
                  size="sm"
                  variant="primary"
                  disabled={tokenLoading}
                  onClick={() => void generateAgentToken()}
                >
                  <KeyRound aria-hidden="true" className="size-3.5" />
                  <span>{tokenLoading ? "签发中…" : "签发 Agent 接入令牌"}</span>
                </Button>
              ) : (
                <span className="text-2xs text-muted-foreground">需平台管理员签发隧道接入令牌</span>
              )}
            </div>
            <p>
              在目标 Agent 部署配置（Secret / 环境变量）中设置{" "}
              <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_URL</code> 与{" "}
              <code className="font-mono text-foreground">DOOPS_TUNNEL_AGENT_TOKEN</code> 并重启 Agent；
              请勿将令牌明文写入命令行或 AI 对话记录。
            </p>
            {agentToken && (
              <div className="space-y-2 rounded-md bg-background p-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2 text-2xs">
                  <span className="font-medium text-foreground">
                    已签发隧道接入令牌（单次展示{agentToken.expiresAt ? `，有效期至 ${formatExpiry(agentToken.expiresAt)}` : ""}）
                  </span>
                  <div className="flex items-center gap-1.5">
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      onClick={() => void copyValue("url", agentToken.connectUrl)}
                    >
                      {copiedKey === "url" ? <Check aria-hidden="true" className="size-3" /> : <Copy aria-hidden="true" className="size-3" />}
                      <span>复制网关地址</span>
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="primary"
                      onClick={() => void copyValue("token", agentToken.token)}
                    >
                      {copiedKey === "token" ? <Check aria-hidden="true" className="size-3" /> : <Copy aria-hidden="true" className="size-3" />}
                      <span>复制令牌</span>
                    </Button>
                  </div>
                </div>
                <div className="grid gap-1 font-mono text-2xs text-muted-foreground">
                  <div className="truncate">DOOPS_TUNNEL_GATEWAY_URL={agentToken.connectUrl}</div>
                  <div className="truncate">DOOPS_TUNNEL_AGENT_TOKEN=••••••••••••••••</div>
                </div>
              </div>
            )}
          </div>
        )}

        <section aria-label="发现与候选端口" className="space-y-2">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-xs font-medium text-foreground">已发现的服务端口</h3>
            <span className="text-2xs text-muted-foreground">
              {mergedPorts.length > 0 ? `共 ${mergedPorts.length} 个端口` : "暂无自动发现端口"}
            </span>
          </div>
          {mergedPorts.length > 0 ? (
            <ul className="divide-y divide-border/60 rounded-lg bg-muted/20">
              {mergedPorts.map((item) => (
                <li
                  key={item.port}
                  className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs"
                >
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="font-mono font-semibold text-foreground">
                      :{item.port}
                      {item.path !== "/" ? item.path : ""}
                    </span>
                    {item.process && <span className="text-muted-foreground">{item.process}</span>}
                    {item.live && <Badge variant="success">监听中</Badge>}
                    {item.detectedFrom === "ai" && <Badge variant="outline">来自 AI 输出</Badge>}
                    {item.detectedFrom === "terminal" && <Badge variant="outline">来自终端输出</Badge>}
                  </div>
                  <div className="flex shrink-0 items-center gap-1.5">
                    <Button
                      type="button"
                      size="sm"
                      variant="primary"
                      disabled={!tunnelConnected || openingPort === item.port}
                      onClick={() => void openPort(item.port, item.path, "inline")}
                    >
                      <Eye aria-hidden="true" className="size-3.5" />
                      <span>{openingPort === item.port ? "签发中…" : "内嵌预览"}</span>
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      disabled={!tunnelConnected || openingPort === item.port}
                      onClick={() => void openPort(item.port, item.path, "tab")}
                    >
                      <ExternalLink aria-hidden="true" className="size-3.5" />
                      <span>新窗口</span>
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          ) : (
            <p className="rounded-lg border border-dashed border-border px-3 py-3 text-xs text-muted-foreground">
              在 AI 助手或终端中启动 Web / API 服务后，点击右上角「刷新端口」即可自动发现监听端口，或在下方手动输入端口号预览。
            </p>
          )}
        </section>

        <section aria-label="手动指定端口预览" className="flex flex-wrap items-center gap-2">
          <Input
            aria-label="服务端口号"
            scale="sm"
            className="w-32 font-mono"
            value={manualPort}
            onChange={(event) => setManualPort(event.target.value)}
            placeholder="端口如 3000"
            disabled={!tunnelConnected}
          />
          <Input
            aria-label="预览路径"
            scale="sm"
            className="w-44 font-mono"
            value={manualPath}
            onChange={(event) => setManualPath(event.target.value)}
            placeholder="路径如 /"
            disabled={!tunnelConnected}
          />
          <Button
            type="button"
            size="sm"
            variant="primary"
            disabled={!tunnelConnected || openingPort !== null || !manualPort.trim()}
            onClick={() => void openPort(Number(manualPort.trim()), manualPath, "inline")}
          >
            <Eye aria-hidden="true" className="size-3.5" />
            <span>内嵌预览</span>
          </Button>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            disabled={!tunnelConnected || openingPort !== null || !manualPort.trim()}
            onClick={() => void openPort(Number(manualPort.trim()), manualPath, "tab")}
          >
            <ExternalLink aria-hidden="true" className="size-3.5" />
            <span>新窗口打开</span>
          </Button>
        </section>

        {activePreview && (
          <section aria-label="内嵌在线预览窗口" className="space-y-2 border-t border-border pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2 px-1 text-xs">
              <form
                className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5"
                onSubmit={(event) => {
                  event.preventDefault()
                  void openPort(activePreview.port, previewPathInput, "inline")
                }}
              >
                <Badge variant="primary">:{activePreview.port}</Badge>
                <Input
                  aria-label="当前预览路径"
                  scale="sm"
                  className="w-48 font-mono"
                  value={previewPathInput}
                  onChange={(event) => setPreviewPathInput(event.target.value)}
                  placeholder="/path"
                />
                <Button
                  type="submit"
                  size="sm"
                  variant="ghost"
                  disabled={openingPort === activePreview.port}
                >
                  前往
                </Button>
                {activePreview.expiresAt && (
                  <span className="text-2xs text-muted-foreground">
                    有效至 {formatExpiry(activePreview.expiresAt)}
                  </span>
                )}
              </form>
              <div className="flex shrink-0 items-center gap-1.5">
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() => setIframeRevision((n) => n + 1)}
                >
                  <RefreshCw aria-hidden="true" className="size-3.5" />
                  <span>刷新页面</span>
                </Button>
                <a
                  href={activePreview.previewUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-primary hover:bg-muted"
                >
                  <ExternalLink aria-hidden="true" className="size-3.5" />
                  <span>新窗口打开</span>
                </a>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  aria-label="关闭内嵌预览"
                  onClick={() => setActivePreview(null)}
                >
                  <X aria-hidden="true" className="size-3.5" />
                </Button>
              </div>
            </div>
            <iframe
              key={`${activePreview.previewUrl}#${iframeRevision}`}
              title={`在线预览 ${cluster}/${instance}:${activePreview.port}`}
              src={activePreview.previewUrl}
              className="h-96 w-full rounded-md bg-background"
            />
            <p className="px-1 text-2xs text-muted-foreground">
              若目标服务设置了禁止内嵌（X-Frame-Options / CSP）导致空白，请点击右上角「新窗口打开」。
            </p>
          </section>
        )}
      </div>
    </Modal>
  )
}
