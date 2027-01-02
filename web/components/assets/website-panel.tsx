"use client"

import { ExternalLink, Globe2, Plug, RefreshCw, Send, Square } from "lucide-react"
import { useCallback, useRef, useState } from "react"
import { callTool, extractText, type Session, type Target, type ToolCancel } from "@/lib/core/client"
import { TOOLS } from "@/lib/core/gateway"
import { addAgentRunNote, addAgentRunOutput, addAgentRunResult, startAgentRun, type AgentRun, type AgentRunNote } from "@/lib/agent/agent-output"
import { getTunnelStatus, isSafePreviewUrl, issueTunnelPreviewGrant } from "@/lib/deploy/tunnels"
import { matchDomain, type WebsiteLaunch } from "@/lib/deploy/doapp"
import { DoAppPanel, useDoApp } from "./doapp-panel"
import { useLoader } from "@/lib/hooks/use-loader"
import { AgentRunOutput } from "@/components/agent/agent-run-output"
import { Badge, Button, ConsolePage, Input, Select, SegmentedControl, StatusBanner, Textarea } from "../ui"

type WebsiteMode = "check" | "plan" | "apply"
type SiteKind = "auto" | "static" | "proxy"
type HttpsMode = "keep" | "auto" | "existing"

const QUICK_REQUESTS = [
  {
    label: "部署静态站 / SPA",
    mode: "apply" as const,
    kind: "static" as const,
    request: "将静态构建产物（dist 目录或压缩包）以原子软链方式部署到目标 Nginx，配置 SPA 路由、gzip 与缓存头，完成 nginx -t、平滑 reload 与回源验证。",
  },
  {
    label: "部署反向代理站点",
    mode: "apply" as const,
    kind: "proxy" as const,
    request: "为指定域名配置 Nginx 反向代理到后端服务，透传 Host/X-Forwarded-* 头并兼容 WebSocket/SSE，完成备份、nginx -t、平滑 reload 与回源验证。",
  },
  {
    label: "扫描全部现有站点",
    mode: "check" as const,
    kind: "auto" as const,
    request: "只读探测目标环境的宿主机 Nginx / OpenResty / Docker Nginx / K8s Ingress，列出所有生效站点域名、监听端口、TLS 证书剩余天数与配置语法状态。",
  },
  {
    label: "502 / 504 与证书排障",
    mode: "check" as const,
    kind: "auto" as const,
    request: "用 curl --resolve 隔离 DNS、Nginx 与后端，检查 error.log、上游端口存活与 TLS 证书有效性，给出根因与修复建议（只读）。",
  },
  {
    label: "站点安全回滚",
    mode: "apply" as const,
    kind: "auto" as const,
    request: "检查目标站点最近一次发布目录与配置备份，执行可逆回滚并完成 nginx -t、平滑 reload 与健康验证。",
  },
]

export function WebsitePanel({
  session,
  target,
  sessionId,
  onRunningChange,
  initialLaunch,
  blueGreenEnabled,
}: {
  initialLaunch?: WebsiteLaunch
  blueGreenEnabled: boolean
  session: Session
  target: Target
  sessionId: string
  onRunningChange: (running: boolean) => void
}) {
  const initialDomain = initialLaunch?.cluster === target.cluster && initialLaunch.instance === target.instance
    ? initialLaunch.domain : undefined
  const [chosenMode, setMode] = useState<WebsiteMode>(initialDomain ? "check" : "apply")
  const [siteKind, setSiteKind] = useState<SiteKind>("auto")
  const [httpsMode, setHttpsMode] = useState<HttpsMode>("keep")
  const [domainInput, setDomain] = useState(initialDomain ?? "")
  const [sourceOrUpstream, setSourceOrUpstream] = useState("")
  const [request, setRequest] = useState(() =>
    initialDomain
      ? `巡检域名 ${initialDomain} 的 Nginx 配置、可用性、TLS 证书与近期异常（只读）。`
      : "",
  )
  const [credentials, setCredentials] = useState("")
  const [agentRun, setAgentRun] = useState<AgentRun | null>(null)
  const [running, setRunning] = useState(false)
  const [stopPending, setStopPending] = useState(false)
  const [error, setError] = useState("")
  const cancelRef = useRef<ToolCancel | null>(null)

  // Tunnel port mapping & online preview state
  const [tunnelRevision, setTunnelRevision] = useState(0)
  const [manualPort, setManualPort] = useState("")
  const [manualPath, setManualPath] = useState("/")
  const [openingPort, setOpeningPort] = useState<number | null>(null)
  const [tunnelError, setTunnelError] = useState("")
  const [lastPreviewUrl, setLastPreviewUrl] = useState("")

  const { cluster, instance } = target
  const bridge = useDoApp(session, target, domainInput, blueGreenEnabled, initialLaunch)
  const domain = domainInput || bridge.selected?.domain || ""
  const managed = bridge.managed
  const independent = !managed && !bridge.pending
  const mode = bridge.pending ? "check" : chosenMode

  function changeDomain(value: string, originId = "") {
    bridge.select(originId || matchDomain(bridge.origins, value)?.originId || "")
    setDomain(value)
    if (originId || bridge.selected || matchDomain(bridge.origins, value)) {
      setMode("check")
      setSiteKind("auto")
      setHttpsMode("keep")
      setSourceOrUpstream("")
      setRequest("")
      setCredentials("")
    }
  }

  const { data: tunnelStatus, error: tunnelLoadError, loading: tunnelLoading } = useLoader(
    (signal) => getTunnelStatus(session, cluster, instance, signal),
    [session, cluster, instance, tunnelRevision],
    { initialData: null },
  )

  const openPortOnline = useCallback(async (port: number, path = "/") => {
    if (!Number.isInteger(port) || port <= 0 || port > 65535) {
      setTunnelError("请输入 1–65535 之间的有效端口号")
      return
    }
    setTunnelError("")
    setOpeningPort(port)
    try {
      const grant = await issueTunnelPreviewGrant(session, {
        cluster,
        instance,
        port,
        path: path.trim() || "/",
        mountKind: "app-live",
      })
      if (!isSafePreviewUrl(grant.previewUrl)) {
        throw new Error("隧道网关返回了无效的预览地址")
      }
      setLastPreviewUrl(grant.previewUrl)
      window.open(grant.previewUrl, "_blank", "noopener,noreferrer")
    } catch (err) {
      setTunnelError((err as Error).message)
    } finally {
      setOpeningPort(null)
    }
  }, [session, cluster, instance])

  function bindPortToNginx(port: number) {
    setMode("apply")
    setSiteKind("proxy")
    setSourceOrUpstream(`http://127.0.0.1:${port}`)
    setRequest(`将本机端口 ${port} 通过统一 Nginx 反向代理发布到指定域名，透传 Host/X-Forwarded-* 头并支持 WebSocket/SSE，完成备份、nginx -t、平滑 reload 与回源验证。`)
    setError("")
  }

  function push(note: AgentRunNote) {
    setAgentRun((current) => current && addAgentRunNote(current, note))
  }

  async function run() {
    const text = request.trim()
    if (!text || running || stopPending) return
    if (mode !== "check" && managed && (siteKind === "proxy" || httpsMode !== "keep")) {
      setError("请核对站点归属，已接管入口在 DoApp 配置。")
      return
    }
    const credentialRefs = mode === "apply" ? credentials.split(/[\s,]+/).filter(Boolean) : []
    if (credentialRefs.some((value) => !/^[a-z0-9][a-z0-9.-]*$/.test(value))) {
      setError("受管凭据只能填写资源名")
      return
    }
    setError("")
    setRunning(true)
    setStopPending(false)
    onRunningChange(true)
    cancelRef.current = null

    const params = [
      domain.trim() ? `domain=${domain.trim()}` : "",
      siteKind === "static" ? "site_type=static_spa" : siteKind === "proxy" ? "site_type=reverse_proxy" : "",
      sourceOrUpstream.trim()
        ? (siteKind === "proxy" ? `upstream=${sourceOrUpstream.trim()}` : `source=${sourceOrUpstream.trim()}`)
        : "",
      httpsMode === "auto" ? "https=auto_acme" : httpsMode === "existing" ? "https=existing_cert" : "",
    ].filter(Boolean)

    const instruction = [
      `使用 nginx-ops Skill 处理目标 ${target.cluster}/${target.instance}。`,
      managed ? "该站点由 DoApp 管理访问入口。仅维护内网源站，禁止新增对外监听、变更入口域名或对外反代和证书。" : "",
      mode === "check" ? "保持只读，不修改 Nginx 配置或站点文件。" : "",
      mode === "plan" ? "只生成部署或变更计划（配置草案、验证步骤与回滚方案），不执行写入。" : "",
      mode === "apply"
        ? "通过目标原生 Nginx/OpenResty/Docker/K8s 工具执行部署或变更；必须完成时间戳备份、nginx -t 校验、nginx -s reload 平滑重载与 curl --resolve 回源验收，失败立即回滚并保留证据。"
        : "",
      params.length > 0 ? `已知参数：${params.join("; ")}` : "",
      `用户需求：${text}`,
    ].filter(Boolean).join("\n")

    setAgentRun(startAgentRun(`目标 ${target.cluster}/${target.instance} · ${modeLabel(mode)}`))
    try {
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.prompt,
          arguments: {
            session_id: sessionId,
            operation: mode === "apply" ? "apply" : "ask",
            skill: "nginx-ops",
            instruction,
            ...(credentialRefs.length ? { credential_refs: credentialRefs } : {}),
          },
          onCancelReady: (cancel) => { cancelRef.current = cancel },
        },
        (event) => {
          if (event.type === "output") setAgentRun((current) => current && addAgentRunOutput(current, event.kind, event.data))
          if (event.type === "result") {
            const result = extractText(event.result)
            setAgentRun((current) => current && addAgentRunResult(current, result))
          }
        },
      )
      if (mode === "apply") setTunnelRevision((n) => n + 1)
    } catch (err) {
      if ((err as Error).name !== "AbortError") {
        const message = (err as Error).message
        setError(message)
        push({ kind: "err", text: message })
      }
    } finally {
      setRunning(false)
      setStopPending(false)
      onRunningChange(false)
      cancelRef.current = null
    }
  }

  function stop() {
    if (!cancelRef.current || stopPending) return
    setStopPending(true)
    push({ kind: "info", text: "已请求停止，等待远端终态；请勿立即重试" })
    void cancelRef.current().catch((err) => {
      setStopPending(false)
      push({ kind: "err", text: `停止请求失败：${(err as Error).message}` })
    })
  }

  const sourcePlaceholder = siteKind === "proxy"
    ? "后端服务地址，例如 http://127.0.0.1:8080"
    : siteKind === "static"
      ? "静态产物路径，例如 dist 或 /var/www/app"
      : "静态目录或后端地址（选填）"

  const tunnelConnected = Boolean(tunnelStatus?.configured && tunnelStatus?.connected)

  return (
    <ConsolePage className="h-full" contentClassName="space-y-4">
      <DoAppPanel bridge={bridge} target={target} disabled={running} onSelect={(origin) => changeDomain(origin?.domain ?? "", origin?.originId)} />
      <section aria-label="在线端口与内部站点直达" className="card-surface space-y-3 p-4">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <Plug aria-hidden="true" className="size-5 shrink-0 text-primary" />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold">在线端口与内部站点直达</h2>
                {tunnelStatus?.configured ? (
                  <Badge variant={tunnelStatus.connected ? "success" : "warning"}>
                    {tunnelStatus.connected ? "隧道在线" : "等待隧道接入"}
                  </Badge>
                ) : (
                  <Badge variant="outline">未接入预览隧道</Badge>
                )}
              </div>
              <p className="break-all text-xs text-muted-foreground">
                {tunnelStatus?.publicOrigin
                  ? `统一预览出口 ${tunnelStatus.publicOrigin}（${tunnelStatus.routingMode ?? "path"}）· Tunnel ${tunnelStatus.tunnelId}`
                  : `通过 DoOps 授权隧道直接在线打开目标机内部网站与端口 · ${cluster}/${instance}`}
              </p>
            </div>
          </div>
          <Button
            type="button"
            size="sm"
            disabled={tunnelLoading}
            onClick={() => setTunnelRevision((n) => n + 1)}
          >
            <RefreshCw aria-hidden="true" className={`size-3.5 ${tunnelLoading ? "motion-safe:animate-spin" : ""}`} />
            刷新端口
          </Button>
        </header>

        {tunnelLoadError && <StatusBanner tone="warning">读取隧道端口失败：{tunnelLoadError}</StatusBanner>}
        {tunnelError && <StatusBanner tone="error">{tunnelError}</StatusBanner>}

        {tunnelStatus && !tunnelStatus.configured ? (
          <p className="rounded-md bg-muted/30 px-3 py-2 text-xs leading-5 text-muted-foreground">
            DoOps 端口预览尚未配置。在 Gateway 配置 <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_URL</code> 与{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_SECRET</code>，并为目标 Agent 启用{" "}
            <code className="font-mono text-foreground">tunnel-agent</code> 后，即可自动发现监听端口并一键在线访问内部站点。
          </p>
        ) : tunnelConnected ? (
          <div className="space-y-3">
            {tunnelStatus!.ports.length > 0 ? (
              <ul className="divide-y divide-border/50">
                {tunnelStatus!.ports.map((item) => (
                  <li
                    key={item.port}
                    className="flex flex-wrap items-center justify-between gap-2 py-2 text-xs"
                  >
                    <div className="flex items-center gap-2">
                      <span className="font-mono font-medium text-foreground">:{item.port}</span>
                      {item.process && <span className="text-muted-foreground">{item.process}</span>}
                    </div>
                    <div className="flex items-center gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant="primary"
                        disabled={openingPort === item.port}
                        onClick={() => void openPortOnline(item.port, "/")}
                      >
                        <ExternalLink aria-hidden="true" className="size-3" />
                        {openingPort === item.port ? "签发中…" : "在线访问"}
                      </Button>
                      {(managed || independent) && <Button
                        type="button"
                        size="sm"
                        disabled={running || bridge.pending}
                        onClick={() => managed ? bridge.setDelivery({ port: item.port }) : bindPortToNginx(item.port)}
                      >
                        {managed ? "交给 DoApp" : "挂到域名"}
                      </Button>}
                    </div>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-xs text-muted-foreground">
                当前未自动扫描到监听端口，可在下方直接输入目标端口号在线打开。
              </p>
            )}

            <div className="flex flex-wrap items-center gap-2">
              <Input
                aria-label="指定端口号"
                scale="sm"
                className="w-32 font-mono"
                value={manualPort}
                onChange={(event) => setManualPort(event.target.value)}
                placeholder="端口如 8080"
              />
              <Input
                aria-label="访问路径"
                scale="sm"
                className="w-40 font-mono"
                value={manualPath}
                onChange={(event) => setManualPath(event.target.value)}
                placeholder="路径如 /"
              />
              <Button
                type="button"
                size="sm"
                variant="primary"
                disabled={openingPort !== null || !manualPort.trim()}
                onClick={() => void openPortOnline(Number(manualPort.trim()), manualPath)}
              >
                <ExternalLink aria-hidden="true" className="size-3.5" />
                直接打开
              </Button>
              {lastPreviewUrl && (
                <a
                  href={lastPreviewUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-xs text-primary underline-offset-4 hover:underline"
                >
                  重新打开最近链接
                </a>
              )}
            </div>
          </div>
        ) : tunnelStatus?.configured ? (
          <p className="rounded-md bg-muted/30 px-3 py-2 text-xs leading-5 text-muted-foreground">
            隧道网关已就绪，等待目标 <code className="font-mono text-foreground">{tunnelStatus.tunnelId}</code> 的{" "}
            <code className="font-mono text-foreground">tunnel-agent</code> 上线连接（配置{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_GATEWAY_URL</code> 与{" "}
            <code className="font-mono text-foreground">DOOPS_TUNNEL_AGENT_TOKEN</code>）。
          </p>
        ) : null}
      </section>

      <div className="card-surface space-y-4 p-4">
        <header className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <Globe2 aria-hidden="true" className="size-5 shrink-0 text-primary" />
            <div className="min-w-0">
              <h2 className="text-base font-semibold">{independent ? "动态建站与 Nginx 多站网关" : "Nginx 源站运维"}</h2>
              <p className="break-all text-xs text-muted-foreground">
                {managed ? "对外域名和访问策略由 DoApp 管理" : independent ? "统一 80/443 入口动态共存（静态/SPA/反代/容器/子路径）" : "站点归属待核实，仅可只读巡检"} · {target.cluster}/{target.instance}
              </p>
            </div>
          </div>
          <SegmentedControl
            value={mode}
            disabled={running || bridge.pending}
            ariaLabel="网站操作模式"
            onChange={setMode}
            options={(["check", "plan", "apply"] as const).map((value) => ({ value, label: modeLabel(value) }))}
          />
        </header>

        <div className="flex flex-col items-stretch gap-3">
          <div className="flex flex-wrap gap-2">
            {QUICK_REQUESTS.filter((item) => independent || item.kind !== "proxy").map((item) => (
              <Button
                key={item.label}
                type="button"
                size="sm"
                disabled={running || (bridge.pending && item.mode === "apply")}
                onClick={() => {
                  setMode(item.mode)
                  setSiteKind(item.kind)
                  setRequest(item.request)
                  setError("")
                }}
                className="text-xs text-muted-foreground hover:border-primary/50 hover:text-foreground"
              >
                {item.label}
              </Button>
            ))}
          </div>

          <div className={independent ? "grid gap-2 sm:grid-cols-2 lg:grid-cols-4" : "grid gap-2 lg:grid-cols-3"}>
            <Input
              aria-label="域名"
              value={domain}
              onChange={(event) => changeDomain(event.target.value)}
              disabled={running}
              placeholder="域名，例如 app.example.com"
            />
            <Select
              scale="sm"
              aria-label="站点类型"
              value={siteKind}
              disabled={running}
              onChange={(event) => setSiteKind(event.target.value as SiteKind)}
            >
              <option value="auto">自动识别 / 存量站点</option>
              <option value="static">静态网站 / SPA</option>
              {independent && <option value="proxy">反向代理站点</option>}
            </Select>
            <Input
              aria-label="静态路径或后端地址"
              value={sourceOrUpstream}
              onChange={(event) => setSourceOrUpstream(event.target.value)}
              disabled={running}
              placeholder={sourcePlaceholder}
            />
            {independent && <Select
              scale="sm"
              aria-label="HTTPS 策略"
              value={httpsMode}
              disabled={running}
              onChange={(event) => setHttpsMode(event.target.value as HttpsMode)}
            >
              <option value="keep">HTTPS：保持现有 / 仅 HTTP</option>
              <option value="auto">HTTPS：自动申请证书 (ACME)</option>
              <option value="existing">HTTPS：使用已有证书路径</option>
            </Select>}
          </div>

          <label className="flex min-h-28 grow shrink-0 flex-col gap-1.5">
            <span className="text-xs font-medium text-foreground">部署或维护需求</span>
            <Textarea
              aria-label="部署或维护需求"
              value={request}
              onChange={(event) => setRequest(event.target.value)}
              disabled={running}
              placeholder={!independent ? "例如，核对内网源站版本和健康检查记录。" : "例如，把工作区 dist 发布到 app.example.com，/api 反代到 127.0.0.1:8080，并开启 HTTPS。"}
              className="min-h-28 flex-1 resize-y text-sm leading-6 focus:ring-2 focus:ring-ring/20"
            />
          </label>

          {mode === "apply" && (
            <Input
              aria-label="受管凭据"
              value={credentials}
              onChange={(event) => setCredentials(event.target.value)}
              disabled={running}
              placeholder="可选：受管凭据资源名，多个用空格分隔"
            />
          )}

          {error && <StatusBanner tone="error">{error}</StatusBanner>}

          <div className="flex items-center justify-end gap-2">
            {running || stopPending ? (
              <Button type="button" onClick={stop} disabled={stopPending} variant="danger-outline">
                <Square aria-hidden="true" className="size-3.5" /> {stopPending ? "停止中…" : "停止"}
              </Button>
            ) : (
              <Button type="button" onClick={() => void run()} disabled={!request.trim() || (mode !== "check" && bridge.pending)} variant="primary">
                <Send aria-hidden="true" className="size-3.5" /> {mode === "apply" ? "执行部署 / 变更" : "开始执行"}
              </Button>
            )}
          </div>

          <section className="min-h-40 rounded-md bg-muted/20 p-3" aria-live="polite">
            <AgentRunOutput
              run={agentRun}
              running={running}
              empty="选择上方快捷场景或输入需求；所有变更均自动执行配置备份、nginx -t、平滑 reload 与回源验证。"
            />
          </section>
        </div>
      </div>
    </ConsolePage>
  )
}

function modeLabel(mode: WebsiteMode): string {
  if (mode === "check") return "只读巡检"
  if (mode === "plan") return "变更计划"
  return "部署 / 变更"
}
