"use client"

import { Download, Send, Square } from "lucide-react"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { callTool, extractText, type Session, type Target, type ToolCancel } from "@/lib/client"
import { TOOLS } from "@/lib/gateway"
import { addAgentRunNote, addAgentRunOutput, addAgentRunResult, startAgentRun, type AgentRun, type AgentRunNote } from "@/lib/agent-output"
import { downloadTableCsv, downloadXlsx, extractTablesFromAgentText, unwrapAssistantText } from "@/lib/database-export"
import { AgentRunOutput } from "@/components/agent-run-output"
import { Badge, Button, Input, SegmentedControl, Select, StatusBanner, Switch, Textarea } from "./ui"
import { DatabaseInventory, type DatabaseCandidate } from "./database-inventory"
import { DatabaseExplorer, type DatabaseActiveContext } from "./database-explorer"

type DatabaseMode = "query" | "discover" | "plan" | "dry_run" | "apply"

const DRY_RUN_INTENT_RE = /只预演|仅预演|不要提交|不提交|仅回滚|先预演|dry[- ]?run|preview\s+only/i

const QUICK_REQUESTS: Array<{ label: string; mode: DatabaseMode; request: string }> = [
  { label: "扫描数据库实例", mode: "discover", request: "扫描当前目标集群中的数据库实例和可识别数据库，返回 database_asset_id、引擎、命名空间、服务、端口、数据库名和需要补充的凭据，不读取 Secret 值。" },
  { label: "结构漂移与版本核查", mode: "query", request: "只读调用 DoSql inspect、versions 与 diff，核查当前目标数据库的表结构哈希、变更版本快照与最新结构漂移情况，不修改任何数据。" },
  { label: "数据库巡检", mode: "query", request: "检查当前目标上的数据库健康、连接可用性、慢查询和明显结构风险，只读执行并返回证据。" },
  { label: "生成变更计划", mode: "plan", request: "根据我的需求解析数据库资产，生成可读的变更计划、影响范围、风险和验证步骤，不执行变更。" },
  { label: "预演回滚验证", mode: "dry_run", request: "在当前选定数据库上按我的需求执行预演回滚（dry_run=true，不提交写入），验证语句可执行性与影响行数。" },
  { label: "执行数据库变更", mode: "apply", request: "根据我的自然语言需求调用 DoSql mcp_dosql_exec 执行数据库操作，并返回影响行数、验证状态与审计证据。" },
  { label: "回放执行证据", mode: "query", request: "检查最近一次 DoSql 操作的 journal 和 evidence，说明执行结果、验证状态和是否存在未知结果。" },
]

function formatContextHint(asset: DatabaseCandidate | null, database: string): string {
  if (!asset) return database
  return [asset.database_asset_id, asset.engine, `${asset.namespace}/${asset.service}`, database || asset.database_name]
    .filter(Boolean)
    .join(" · ")
}

export function DatabasePanel({
  session,
  target,
  sessionId,
  onRunningChange,
  onOpenCompare,
  initialHint,
}: {
  initialHint?: string
  session: Session
  target: Target
  targets?: Target[]
  sessionId: string
  onRunningChange: (running: boolean) => void
  onOpenCompare?: () => void
}) {
  const [mode, setMode] = useState<DatabaseMode>("query")
  const [request, setRequest] = useState("")
  const [databaseHint, setDatabaseHint] = useState(initialHint ?? "")
  const [activeContext, setActiveContext] = useState<{
    asset: DatabaseCandidate | null
    database: string
    credential: { id: string; name: string; boundAssetId?: string } | null
  }>({ asset: null, database: "", credential: null })
  const [applyConfirmed, setApplyConfirmed] = useState(false)
  const [selectedTableIndex, setSelectedTableIndex] = useState(0)
  const [agentRun, setAgentRun] = useState<AgentRun | null>(null)
  const [running, setRunning] = useState(false)
  const [selectedAsset, setSelectedAsset] = useState<DatabaseCandidate | null>(null)
  const [sqlRunning, setSqlRunning] = useState(false)
  const [stopPending, setStopPending] = useState(false)
  const [error, setError] = useState("")
  const [contextNotice, setContextNotice] = useState("")
  const cancelRef = useRef<ToolCancel | null>(null)
  const operationsRef = useRef<HTMLDetailsElement>(null)
  const requestRef = useRef<HTMLTextAreaElement>(null)
  const prevTargetKeyRef = useRef(`${target.cluster}/${target.instance}`)

  // Reset all target-scoped database context whenever the user switches target nodes.
  useEffect(() => {
    const nextKey = `${target.cluster}/${target.instance}`
    if (prevTargetKeyRef.current === nextKey) return
    prevTargetKeyRef.current = nextKey
    setSelectedAsset(null)
    setActiveContext({ asset: null, database: "", credential: null })
    setDatabaseHint("")
    setMode("query")
    setApplyConfirmed(false)
    setAgentRun(null)
    setError("")
    setContextNotice("")
  }, [target.cluster, target.instance])

  const exportTables = useMemo(
    () => (agentRun?.answer ? extractTablesFromAgentText(agentRun.answer) : []),
    [agentRun?.answer],
  )
  const totalExportRows = exportTables.reduce((sum, t) => sum + t.rows.length, 0)
  const effectiveTableIndex = exportTables.length > 0 ? Math.min(selectedTableIndex, exportTables.length - 1) : 0
  const selectedExportTable = exportTables[effectiveTableIndex] ?? null
  const cleanAgentRun = useMemo(
    () => (agentRun ? { ...agentRun, answer: unwrapAssistantText(agentRun.answer) } : null),
    [agentRun],
  )

  useEffect(() => {
    setSelectedTableIndex(0)
  }, [agentRun?.answer])

  const handleExplorerContextChange = useCallback((next: DatabaseActiveContext) => {
    setActiveContext((prev) => {
      const assetChanged = prev.asset?.database_asset_id !== next.asset.database_asset_id
      const dbChanged = prev.database !== next.database
      const credChanged = prev.credential?.id !== next.credential?.id
      if (!assetChanged && !dbChanged && !credChanged) return prev
      const resolvedDb = next.database || next.asset.database_name || ""
      setDatabaseHint(formatContextHint(next.asset, resolvedDb))
      // Switching database/asset/credential invalidates stale plans, write mode and confirmation.
      setApplyConfirmed(false)
      setError("")
      if (assetChanged || dbChanged || credChanged) {
        setAgentRun(null)
        setMode((currentMode) => {
          if (currentMode === "apply" || currentMode === "dry_run") {
            setContextNotice(`已切换至 ${resolvedDb || next.asset.service}${next.credential ? `（凭据 ${next.credential.name}）` : ""}，原变更模式与计划已自动失效并切回只读查询。`)
            return "query"
          }
          setContextNotice("")
          return currentMode
        })
      }
      return { asset: next.asset, database: resolvedDb, credential: next.credential }
    })
  }, [])

  function openQuery(
    database: DatabaseCandidate,
    context?: { database?: string; credential?: { id: string; name: string; boundAssetId?: string } | null },
  ) {
    const resolvedDb = context?.database || database.database_name || ""
    setMode("query")
    setApplyConfirmed(false)
    setActiveContext({
      asset: database,
      database: resolvedDb,
      credential: context?.credential ?? activeContext.credential,
    })
    setDatabaseHint(formatContextHint(database, resolvedDb))
    setRequest("")
    setError("")
    setContextNotice("")
    setAgentRun(null)
    if (operationsRef.current) operationsRef.current.open = true
    requestRef.current?.focus()
  }

  function push(note: AgentRunNote) {
    setAgentRun((current) => current && addAgentRunNote(current, note))
  }

  const effectiveDatabase = activeContext.database.trim() || (!activeContext.asset ? databaseHint.trim() : "")
  const effectiveCredential = activeContext.credential
  const effectiveAssetId = activeContext.credential?.boundAssetId || activeContext.asset?.database_asset_id || ""
  const applyDryRunConflict = mode === "apply" && DRY_RUN_INTENT_RE.test(request)

  async function run() {
    const text = request.trim()
    if (!text || running || stopPending) return
    if (mode === "apply" && DRY_RUN_INTENT_RE.test(text)) {
      setError("检测到需求中包含「预演 / 不提交 / dry-run」意图，已拦截正式执行请求。请点击下方按钮切换至「预演回滚」模式后重试。")
      return
    }
    if (mode === "apply" && !applyConfirmed) {
      setError("正式执行数据库变更前，请先确认上方锁定目标、逻辑库与凭据无误并勾选确认开关。")
      return
    }
    setError("")
    setContextNotice("")
    setRunning(true)
    setStopPending(false)
    onRunningChange(true)
    cancelRef.current = null
    const instruction = [
      `使用 DoSql skill 处理目标 ${target.cluster}/${target.instance}。`,
      mode === "discover"
        ? "只扫描当前目标集群的非 Secret Kubernetes 元数据，返回数据库实例候选，不读取凭据或 Secret 值。"
        : mode === "query"
          ? "保持只读，不执行数据库变更。"
          : mode === "dry_run"
            ? "当前为预演回滚模式（服务端强制 dry_run=true，绝不提交写入），请调用 DoSql mcp_dosql_exec 并传 dry_run=true，返回影响行数与回滚证据。"
            : mode === "apply"
              ? "按用户自然语言需求调用 DoSql mcp_dosql_exec 执行数据库操作，并返回影响行数、验证状态与审计证据。"
              : "先输出结构化、可读的结果。",
      mode === "plan" ? "只生成变更计划，不执行 SQL 或 MongoDB 变更。" : "",
      effectiveDatabase ? `选定逻辑库：${effectiveDatabase}` : "",
      effectiveCredential ? `选定凭据：${effectiveCredential.name}` : "",
      databaseHint.trim() ? `数据库提示：${databaseHint.trim()}` : "",
      `用户需求：${text}`,
    ].filter(Boolean).join("\n")

    const needsAutoCred = mode === "query" || mode === "dry_run" || mode === "apply"
    const rpcArgs: Record<string, unknown> = {
      session_id: sessionId,
      operation: mode === "apply" || mode === "dry_run" ? "apply" : "ask",
      skill: "dosql",
      instruction,
    }
    if (needsAutoCred) {
      rpcArgs.credential_mode = "auto"
      if (effectiveCredential?.id) rpcArgs.sql_credential = effectiveCredential.id
      if (effectiveAssetId) rpcArgs.sql_database_asset_id = effectiveAssetId
    }
    if (effectiveDatabase && mode !== "discover") {
      rpcArgs.sql_database = effectiveDatabase
    }
    if (mode === "dry_run") {
      rpcArgs.sql_dry_run = true
    }

    setAgentRun(startAgentRun(`目标 ${target.cluster}/${target.instance} · ${modeLabel(mode)}${effectiveDatabase ? ` · ${effectiveDatabase}` : ""}`))
    try {
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.prompt,
          arguments: rpcArgs,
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
    } catch (err) {
      if ((err as Error).name !== "AbortError") {
        const message = formatDatabaseError((err as Error).message)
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

  return (
    <div className="h-full w-full min-w-0 overflow-y-auto overflow-x-hidden p-4">
      {onOpenCompare && !selectedAsset && (
        <div className="mb-3 flex flex-wrap items-center justify-end gap-2">
          <Button size="sm" variant="outline" disabled={running || sqlRunning} onClick={onOpenCompare}>
            跨环境数据库差异检查 →
          </Button>
        </div>
      )}
      <div hidden={!!selectedAsset}>
        <DatabaseInventory session={session} target={target} sessionId={sessionId} running={running || sqlRunning} onOpen={setSelectedAsset} />
      </div>
      {selectedAsset && <DatabaseExplorer key={selectedAsset.database_asset_id} session={session} target={target} sessionId={sessionId} asset={selectedAsset}
        busy={running || sqlRunning} onRunningChange={(value) => { setSqlRunning(value); onRunningChange(value) }}
        onBack={() => {
          setSelectedAsset(null)
          setActiveContext({ asset: null, database: "", credential: null })
          setDatabaseHint("")
          setApplyConfirmed(false)
          setMode((currentMode) => (currentMode === "apply" || currentMode === "dry_run" ? "query" : currentMode))
          setAgentRun(null)
        }}
        onQuery={openQuery}
        onContextChange={handleExplorerContextChange} />}
      <details className="card-surface mt-4 min-w-0 p-4" ref={operationsRef}>
        <summary className="cursor-pointer text-sm font-semibold">数据库操作</summary>
        <fieldset disabled={sqlRunning} className="mt-4 flex min-w-0 flex-col gap-3">
          <div className="flex flex-wrap items-center gap-2 border-b border-border/50 pb-2 text-xs">
            <span className="font-medium text-foreground">当前执行上下文</span>
            <Badge variant="outline">节点：{target.cluster}/{target.instance}</Badge>
            <Badge variant={effectiveDatabase ? "primary" : "outline"}>
              逻辑库：{effectiveDatabase || "未锁定（自动匹配）"}
            </Badge>
            <Badge variant={effectiveCredential ? "primary" : "outline"}>
              凭据：{effectiveCredential ? effectiveCredential.name : "自动匹配"}
            </Badge>
          </div>
          {contextNotice && <StatusBanner tone="info" compact>{contextNotice}</StatusBanner>}
          <SegmentedControl
            value={mode}
            disabled={running}
            ariaLabel="数据库操作模式"
            onChange={(nextMode) => {
              setMode(nextMode)
              setApplyConfirmed(false)
              setError("")
            }}
            className="w-fit flex-wrap"
            options={(["query", "discover", "plan", "dry_run", "apply"] as const).map((value) => ({
              value,
              label: modeLabel(value),
            }))}
          />
          {mode === "dry_run" && (
            <StatusBanner tone="info" compact>
              当前为「预演回滚」模式，请求携带结构化 <code className="font-mono">sql_dry_run=true</code>，服务端强制回滚且不提交任何写入。
            </StatusBanner>
          )}
          {mode === "apply" && (
            <StatusBanner tone="warning">
              <div className="space-y-2">
                <p>
                  当前为「执行变更」模式，将向 Agent 开放受审计的 <code className="font-mono">mcp_dosql_exec</code> 正式写操作权限。如需先预演回滚，请切换至「预演回滚」模式。
                </p>
                <div className="flex flex-wrap items-center gap-2">
                  <Switch
                    checked={applyConfirmed}
                    disabled={running}
                    onCheckedChange={setApplyConfirmed}
                    aria-label="确认正式执行数据库变更"
                  />
                  <span className="text-xs font-medium text-foreground">
                    我已核对目标节点（{target.cluster}/{target.instance}）、逻辑库（{effectiveDatabase || "待解析"}）与凭据（{effectiveCredential?.name || "自动匹配"}），确认执行正式变更
                  </span>
                </div>
              </div>
            </StatusBanner>
          )}
          {applyDryRunConflict && (
            <StatusBanner tone="warning" compact>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>检测到需求要求「预演 / 不提交」，与正式「执行变更」模式冲突。</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    setMode("dry_run")
                    setApplyConfirmed(false)
                    setError("")
                  }}
                >
                  切换至「预演回滚」模式
                </Button>
              </div>
            </StatusBanner>
          )}
          <div className="flex flex-wrap gap-2">
            {QUICK_REQUESTS.map((item) => (
              <Button
                key={item.label}
                type="button"
                size="sm"
                disabled={running}
                onClick={() => {
                  setMode(item.mode)
                  setApplyConfirmed(false)
                  setRequest(item.request)
                  setError("")
                }}
                className="text-muted-foreground hover:border-primary/50 hover:text-foreground"
              >
                {item.label}
              </Button>
            ))}
          </div>

          <div className="grid gap-2">
            <label className="flex min-w-0 flex-col gap-1.5">
              <span className="text-xs font-medium text-foreground">数据库提示</span>
              <Input
                value={databaseHint}
                onChange={(event) => {
                  setDatabaseHint(event.target.value)
                  setApplyConfirmed(false)
                }}
                disabled={running}
                placeholder="数据库名称或资产提示（可选；在上方浏览器选库后会自动同步）"
              />
            </label>
          </div>

          <label className="flex min-h-32 grow shrink-0 flex-col gap-1.5">
            <span className="text-xs font-medium text-foreground">操作需求</span>
            <Textarea
              ref={requestRef}
              value={request}
              onChange={(event) => {
                setRequest(event.target.value)
                setApplyConfirmed(false)
              }}
              disabled={running}
              placeholder="描述数据库、环境和要查询或计划的业务目标，不要粘贴密码或连接串。"
              className="min-h-32 flex-1 resize-y leading-6"
            />
          </label>

          {error && <StatusBanner tone="error">{error}</StatusBanner>}

          <div className="flex items-center justify-end gap-2">
            {running || stopPending ? (
              <Button type="button" variant="danger-outline" onClick={stop} disabled={stopPending}>
                <Square aria-hidden="true" className="size-3.5" /> {stopPending ? "停止中…" : "停止"}
              </Button>
            ) : (
              <Button
                type="button"
                variant={mode === "apply" ? "danger-outline" : "primary"}
                onClick={() => void run()}
                disabled={!request.trim() || applyDryRunConflict || (mode === "apply" && !applyConfirmed)}
              >
                <Send aria-hidden="true" className="size-3.5" />
                {mode === "apply" ? "执行数据库变更" : mode === "dry_run" ? "执行预演回滚" : "运行 DoSql"}
              </Button>
            )}
          </div>

          <section className="min-h-40 rounded-md bg-muted/20 p-3" aria-live="polite">
            {exportTables.length > 0 && !running && (
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2 border-b border-border/50 pb-2">
                <span className="text-xs text-muted-foreground">
                  已识别 {exportTables.length} 个结果表 · 共 {totalExportRows} 行
                  {exportTables.every((t) => t.source === "structured") ? "（结构化原始数据）" : ""}
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  {exportTables.length > 1 && (
                    <Select
                      scale="sm"
                      aria-label="选择要导出 CSV 的结果表"
                      value={String(effectiveTableIndex)}
                      onChange={(event) => setSelectedTableIndex(Number(event.target.value) || 0)}
                    >
                      {exportTables.map((t, idx) => (
                        <option key={`${t.name}-${idx}`} value={String(idx)}>
                          {t.name}（{t.rows.length} 行）
                        </option>
                      ))}
                    </Select>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    onClick={() => void downloadXlsx(`dosql-${target.instance}-${sessionId.slice(0, 8)}.xlsx`, exportTables)}
                  >
                    <Download aria-hidden="true" className="size-3.5" />
                    {exportTables.length > 1
                      ? `导出全部 Excel（${exportTables.length} 表 · ${totalExportRows} 行）`
                      : `导出 Excel（${totalExportRows} 行）`}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      if (!selectedExportTable) return
                      const suffix = exportTables.length > 1 ? `-table${effectiveTableIndex + 1}` : ""
                      downloadTableCsv(`dosql-${target.instance}-${sessionId.slice(0, 8)}${suffix}.csv`, selectedExportTable)
                    }}
                  >
                    {selectedExportTable && exportTables.length > 1
                      ? `导出 CSV（${selectedExportTable.name} · ${selectedExportTable.rows.length} 行）`
                      : `导出 CSV（${selectedExportTable?.rows.length ?? 0} 行）`}
                  </Button>
                </div>
              </div>
            )}
            <AgentRunOutput run={cleanAgentRun} running={running} empty="结果、journal 和 evidence 会由目标 Agent 返回，并进入统一 Gateway 审计。" />
          </section>
        </fieldset>
      </details>
    </div>
  )
}

function modeLabel(mode: DatabaseMode): string {
  if (mode === "query") return "只读查询"
  if (mode === "discover") return "扫描发现"
  if (mode === "dry_run") return "预演回滚"
  if (mode === "apply") return "执行变更"
  return "变更计划"
}

function formatDatabaseError(raw: string): string {
  const message = raw.trim()
  if (message.includes("dosql_database_binding_missing")) {
    return "目标节点尚未绑定已发布的数据库凭据，请先在左侧「凭据」中创建并绑定用途为「数据库」的凭据后再操作。"
  }
  if (message.includes("dosql_connection_uri_invalid")) {
    return "数据库凭据缺少可用的 connection_uri，请使用 --connection-uri（如 mysql://user@host:3306/db）重新配置凭据。"
  }
  if (message.includes("dosql_database_not_bound")) {
    return `当前目标的数据库凭据未绑定所选库名，请在「凭据」中为该库补充对应 connection_uri 凭据。`
  }
  if (message.includes("dosql_credential_not_bound")) {
    return "当前所选凭据未绑定到目标节点或已被撤销，请重新选择有效的数据库凭据。"
  }
  return message
}
