"use client"

import {
  AgentWorkspace,
  ToolRendererRegistry,
  type AgentArtifactItem,
  type AgentSessionRuntime,
  type AgentToolRendererRegistration,
  type AgentUiConfig,
  type CodeWorkspaceSource,
  type ComposerHostOptions,
  type ComposerPrefill,
} from "@agent-cloud/agent-ui"
import { BookOpen, Globe, History, KeyRound, ListTodo, Plus, RefreshCw, Rocket, Sparkles, Terminal as TerminalLucide, Wrench } from "lucide-react"
import { IncidentPostmortemDialog } from "../monitor/incident-postmortem-dialog"
import { ControlPlaneAssistantSheet } from "../console/control-plane-assistant-sheet"
import type { ControlPlaneAIPlanResponse } from "@/lib/console/control-plane-ai"
import type { PostmortemTimelineItem } from "@/lib/monitor/incident-postmortem"
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react"
import {
  CREDENTIAL_TYPE_LABELS,
  CREDENTIAL_USE_LABELS,
  createAgentResourceReferenceSource,
} from "@/lib/agent/agent-resource-mentions"
import { auditQueryParams, randomSession, targetClusterAvailable } from "@/lib/core/gateway"
import { isDoopsAgentSessionBusy } from "@/lib/agent/agent-ui-runtime"
import { extractAgentExecutionEntries, type AgentTimelineToolItemLike } from "@/lib/agent/agent-execution-stream"
import {
  shouldLoadWorkspaceArtifacts,
  shouldSuppressWorkspaceError,
  workspaceArtifactsFromChanges,
} from "@/lib/agent/agent-code-workspace"
import { installPdfWorkerUrlNormalizer } from "@/lib/files/pdf-worker-url"
import { agentErrorMessage, createErrorMaskedRuntime, createVisibilityScopedRuntime } from "@/lib/agent/agent-error"
import {
  AGENT_WORKSPACE_ALLOWED_MODES,
  classifyAgentModelError,
  sortTargetCredentialsForAssistant,
} from "@/lib/credentials/credential-workflow"
import {
  listCredentials,
  type CredentialResource,
  type CredentialType,
  type CredentialUse,
} from "@/lib/credentials/credentials"
import { startPromptGroupsForTarget } from "@/lib/agent/doops-start-prompts"
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  StatusBanner,
} from "../ui"
import { fetchAgentSessions, fetchAudit, sessionIsAdmin, type AuditEvent, type Session, type Target } from "@/lib/core/client"
import { AgentExecBar } from "./agent-exec-bar"
import { AgentTaskDispatchDialog } from "./agent-task-dispatch-dialog"
import { ApplicationDeployment } from "../deploy/application-deployment"
import type { DeliveryEvidence } from "@/lib/deploy/doapp"
import { ServicePreviewDialog } from "../deploy/service-preview-dialog"
import { extractPreviewCandidatesFromTimeline, type TimelinePreviewItemLike } from "@/lib/deploy/service-preview"

// Legacy fallback only: audit pages are 200 rows; read up to five before grouping sessions.
const HISTORY_EVENT_LIMIT = 1000

interface HistorySession {
  id: string
  title: string
  preview?: string
  latest: string
  count: number
  turnCount?: number
}

function relativeTime(iso: string): string {
  const time = Date.parse(iso)
  if (Number.isNaN(time)) return ""
  const minutes = Math.floor((Date.now() - time) / 60000)
  if (minutes < 1) return "刚刚"
  if (minutes < 60) return `${minutes} 分钟前`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时前`
  return `${Math.floor(hours / 24)} 天前`
}

export function AgentUiPanel({
  session,
  target,
  targets = [],
  onRunInTerminal,
  runtime: sourceRuntime,
  sessionId,
  codeWorkspace,
  active,
  composerPrefill,
  onComposerPrefillApplied,
  splitMode = false,
  terminalOpen = false,
  onToggleTerminal,
  onFocusToolInTerminal,
  onConfigureModel,
  onOpenCredentials,
  onDispatchToTargetChat,
  deploymentIntent,
  onOpenWebsite,
  onOpenAutomationRun,
  onOpenInFiles,
  reconnectNonce = 0,
  onSessionChange,
  controlPlanePlan,
  onControlPlanePlanConsumed,
  onForwardPromptToAgent,
}: {
  session: Session
  target: Target
  targets?: readonly Target[]
  onRunInTerminal?: (command: string, options?: { run?: boolean }) => void
  runtime: AgentSessionRuntime
  sessionId: string
  codeWorkspace: CodeWorkspaceSource
  active: boolean
  composerPrefill?: ComposerPrefill
  onComposerPrefillApplied?: (id: string) => void
  splitMode?: boolean
  terminalOpen?: boolean
  onToggleTerminal?: () => void
  onFocusToolInTerminal?: (toolId: string) => void
  onConfigureModel?: (options?: { focusType?: CredentialType }) => void
  onOpenCredentials?: () => void
  onDispatchToTargetChat?: (target: Target, prompt: string) => void
  deploymentIntent?: { current: ((text: string) => void) | null }
  onOpenWebsite?: (target: Target, domain: string, evidence?: DeliveryEvidence) => void
  onOpenAutomationRun?: (runId: string) => void
  onOpenInFiles?: (filePath: string) => void
  reconnectNonce?: number
  onSessionChange?: (id: string) => void
  controlPlanePlan?: { id: string; message: string; result: ControlPlaneAIPlanResponse } | null
  onControlPlanePlanConsumed?: () => void
  onForwardPromptToAgent?: (message: string) => void
}) {
  const [taskDialogOpen, setTaskDialogOpen] = useState(false)
  const [assetSheetOpen, setAssetSheetOpen] = useState(false)
  const [assetSheetMessage, setAssetSheetMessage] = useState<string | undefined>(undefined)
  const [assetSheetPlan, setAssetSheetPlan] = useState<ControlPlaneAIPlanResponse | null>(null)
  const assistantFinding = useMemo(
    () => ({ source: "ai_assistant" as const, cluster: target.cluster, instance: target.instance }),
    [target.cluster, target.instance],
  )
  const [previewOpen, setPreviewOpen] = useState(false)
  const lastConsumedPlanId = useRef<string | null>(null)
  useEffect(() => {
    if (!controlPlanePlan || controlPlanePlan.id === lastConsumedPlanId.current) return
    lastConsumedPlanId.current = controlPlanePlan.id
    setAssetSheetMessage(controlPlanePlan.message)
    setAssetSheetPlan(controlPlanePlan.result)
    setAssetSheetOpen(true)
    onControlPlanePlanConsumed?.()
  }, [controlPlanePlan, onControlPlanePlanConsumed])
  const resourceReferences = useMemo(
    () => createAgentResourceReferenceSource(session, target),
    [session, target],
  )
  // 面板在其他标签下保持挂载（hidden），此时不渲染智能体连接错误，避免出现在凭据等页面里。
  // 初始可见性只在创建时读取，之后由 effect 同步。
  const scoped = useMemo(() => createVisibilityScopedRuntime(sourceRuntime, active), [sourceRuntime])
  useEffect(() => scoped.setVisible(active), [scoped, active])
  const runtime = scoped.runtime
  const subscribe = useCallback(
    (listener: () => void) => runtime.subscribe(sessionId, listener),
    [runtime, sessionId],
  )
  const getSnapshot = useCallback(
    () => runtime.getSnapshot(sessionId),
    [runtime, sessionId],
  )
  const snapshot = useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
  const busy = isDoopsAgentSessionBusy(snapshot)
  const [deployment, setDeployment] = useState<string | null>(null)
  useEffect(() => {
    if (!active || !deploymentIntent) {
      setDeployment(null)
      return
    }
    deploymentIntent.current = setDeployment
    return () => { deploymentIntent.current = null }
  }, [active, deploymentIntent])
  const composerOptions = useMemo<ComposerHostOptions>(
    () => ({
      ...(composerPrefill ? { prefill: composerPrefill, onPrefillApplied: onComposerPrefillApplied } : {}),
      resolveCommands: deploymentIntent ? (commands) => [
        ...commands,
        { name: "deploy", label: "AI 部署", group: "plugins", requiresArgument: true },
      ] : undefined,
      references: resourceReferences,
      referenceButton: true,
    }),
    [composerPrefill, onComposerPrefillApplied, resourceReferences, deploymentIntent],
  )
  const [workspaceArtifacts, setWorkspaceArtifacts] = useState<AgentArtifactItem[]>([])
  const [workspaceError, setWorkspaceError] = useState("")
  const [workspaceReloadTick, setWorkspaceReloadTick] = useState(0)
  const [postmortemOpen, setPostmortemOpen] = useState(false)
  const workspaceSourceId = useMemo(() => `workspace:${codeWorkspace.workspaceKey}/${sessionId}`, [codeWorkspace.workspaceKey, sessionId])
  const hasConversation = snapshot.items.length > 0
  const executionEntries = useMemo(
    () => extractAgentExecutionEntries(snapshot.items as readonly AgentTimelineToolItemLike[]),
    [snapshot.items],
  )
  const hasRunningTool = useMemo(
    () => executionEntries.some((entry) => entry.status === "running" || entry.status === "pending"),
    [executionEntries],
  )
  const detectedPreviewPorts = useMemo(
    () => extractPreviewCandidatesFromTimeline(snapshot.items as readonly TimelinePreviewItemLike[]),
    [snapshot.items],
  )
  const toolRenderers = useMemo(() => {
    const registry = new ToolRendererRegistry<AgentToolRendererRegistration>()
    registry.register(
      { namespace: "doagent", semanticKey: "shell.execute", schemaVersion: "1" },
      {
        presentation: {
          label: "运行命令",
          icon: TerminalLucide,
          inputLabel: "命令",
          outputLabel: "输出",
        },
        ownsEvidence: () => true,
        detail: ({ item }) => {
          const entry = extractAgentExecutionEntries([item as unknown as AgentTimelineToolItemLike])[0]
          const cmd = entry?.command || ""
          const output = entry?.output || item.output || ""
          return (
            <div className="space-y-2 text-xs">
              {cmd && (
                <div className="flex items-start justify-between gap-2 rounded bg-background/70 px-2.5 py-1.5 font-mono">
                  <span className="min-w-0 flex-1 whitespace-pre-wrap break-all text-foreground">
                    <span className="select-none text-success">$ </span>
                    {cmd}
                  </span>
                  <div className="flex shrink-0 items-center gap-1 font-sans">
                    {onFocusToolInTerminal && (
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        onClick={() => onFocusToolInTerminal(item.id)}
                        className="h-5 px-1.5 text-2xs text-primary hover:bg-primary/10 hover:text-primary"
                      >
                        在终端查看
                      </Button>
                    )}
                    {onRunInTerminal && (
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        onClick={() => onRunInTerminal(cmd, { run: false })}
                        className="h-5 px-1.5 text-2xs text-muted-foreground"
                      >
                        → 终端
                      </Button>
                    )}
                  </div>
                </div>
              )}
              {output && (
                <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all font-mono text-2xs leading-5 text-muted-foreground">
                  {output}
                </pre>
              )}
            </div>
          )
        },
      },
      "doops.shell.execute",
    )
    return registry
  }, [onFocusToolInTerminal, onRunInTerminal])

  useEffect(() => {
    if (!active) return
    if (!hasConversation) {
      setWorkspaceArtifacts([])
      setWorkspaceError("")
      return
    }
    if (!shouldLoadWorkspaceArtifacts({ active, hasConversation, connection: snapshot.connection })) {
      return
    }
    const controller = new AbortController()
    setWorkspaceError("")
    void codeWorkspace.changes(sessionId, controller.signal)
      .then((changes) => {
        if (!controller.signal.aborted) {
          setWorkspaceArtifacts(workspaceArtifactsFromChanges(workspaceSourceId, changes))
          setWorkspaceError("")
        }
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return
        if (shouldSuppressWorkspaceError({ status: snapshot.status, error })) return
        setWorkspaceError(error instanceof Error ? error.message : String(error))
      })
    return () => controller.abort()
  }, [active, codeWorkspace, hasConversation, sessionId, snapshot.connection, snapshot.status, snapshot.latestUserCommandId, workspaceReloadTick, workspaceSourceId])

  const startNewSession = useCallback(() => {
    if (busy) return
    onSessionChange?.(randomSession("console"))
  }, [busy, onSessionChange])

  const reconnectSession = useCallback(() => {
    if (snapshot.connection !== "disconnected") runtime.close(sessionId)
    void runtime.open(sessionId).catch(() => {
      // The shared runtime publishes connection failures in its snapshot.
    })
    setWorkspaceReloadTick((tick) => tick + 1)
  }, [runtime, sessionId, snapshot.connection])

  // 从凭据页激活模型凭据返回 AI 助手时自动触发一次重新检查连接。
  const appliedReconnectNonce = useRef(reconnectNonce)
  useEffect(() => {
    if (!active || reconnectNonce === appliedReconnectNonce.current) return
    appliedReconnectNonce.current = reconnectNonce
    if (!busy) reconnectSession()
  }, [active, busy, reconnectNonce, reconnectSession])

  // 当前目标可用凭据摘要（仅元数据，懒加载）：让用户在 AI 助手内直观查看已就绪的模型与业务凭据。
  const [credLoading, setCredLoading] = useState(false)
  const [credError, setCredError] = useState("")
  const [targetCredentials, setTargetCredentials] = useState<CredentialResource[] | null>(null)

  const loadTargetCredentials = useCallback(async () => {
    setCredLoading(true)
    setCredError("")
    try {
      const list = await listCredentials(session, target, "target")
      setTargetCredentials(sortTargetCredentialsForAssistant(list))
    } catch (err) {
      setCredError((err as Error).message)
    } finally {
      setCredLoading(false)
    }
  }, [session, target])

  useEffect(() => {
    void installPdfWorkerUrlNormalizer()
  }, [])

  const modelError = useMemo(() => classifyAgentModelError(snapshot.error), [snapshot.error])
  const boundModelCredential = useMemo(
    () => targetCredentials?.find((item) => item.type === "modelProvider") ?? null,
    [targetCredentials],
  )
  // Avoid rendering both our actionable top model-config banner and AgentWorkspace's
  // internal raw error strip for the exact same missing/invalid modelProvider error.
  // Keep the Proxy identity strictly keyed on [runtime] (never on modelError/snapshot)
  // so AgentWorkspace's useEffect([runtime, sessionId]) does not re-open in a 503 loop.
  const workspaceRuntime = useMemo<AgentSessionRuntime>(
    () => createErrorMaskedRuntime(runtime, (error) => classifyAgentModelError(error).isModelConfigError),
    [runtime],
  )
  const workspaceConfig = useMemo<AgentUiConfig>(
    () => ({
      app: "doops",
      evidence: "full",
      messages: {
        activityTitle: (raw) => {
          const labels: Record<string, string> = {
            "Execution progress": "正在分析处理",
            "Sending task…": "正在提交请求…",
            "Starting agent…": "正在准备服务…",
            "Processing task…": "正在分析处理…",
            "Thinking…": "正在分析…",
            "Waiting for the model…": "正在分析…",
            "Using tools…": "正在核查数据…",
            "Writing response…": "正在整理结论…",
            "Waiting for your confirmation…": "等待您确认…",
            "Waiting for your confirmation in the terminal…": "等待您在终端确认…",
            "Reconnecting and syncing execution status…": "正在重新连接…",
            "Disconnected; execution status is unavailable": "连接已断开",
          }
          return labels[raw] ?? raw
        },
      },
    }),
    [],
  )

  // 历史会话：优先从目标 Agent 读取持久化的会话列表与摘要；旧版 Agent 自动回退至审计记录
  const [historyLoading, setHistoryLoading] = useState(false)
  const [historyError, setHistoryError] = useState("")
  const [history, setHistory] = useState<HistorySession[] | null>(null)
  const [historyMode, setHistoryMode] = useState<"agent" | "audit_fallback">("agent")
  const [historyTruncated, setHistoryTruncated] = useState(false)

  const loadHistory = useCallback(async () => {
    setHistoryLoading(true)
    setHistoryError("")
    try {
      const agentList = await fetchAgentSessions(session, target)
      if (agentList.supported) {
        setHistoryMode("agent")
        setHistoryTruncated(false)
        const sanitizeHistoryTitle = (raw: string) =>
          raw
            .replace(/<system-reminder>[\s\S]*?<\/system-reminder>/gi, "")
            .replace(/<system-reminder>[\s\S]*$/i, "")
            .replace(/\s+/g, " ")
            .trim()
        setHistory(
          agentList.sessions
            .filter((item) => !item.session_id.startsWith("run-ai-"))
            .map((item) => {
              const cleanedTitle = sanitizeHistoryTitle(item.title || "")
              const cleanedPreview = sanitizeHistoryTitle(item.last_message_preview || "")
              return {
                id: item.session_id,
                title: cleanedTitle || item.session_id,
                preview: cleanedPreview,
                latest: item.updated_at || item.created_at || "",
                count: item.message_count,
                turnCount: item.turn_count,
              }
            }),
        )
        return
      }

      setHistoryMode("audit_fallback")
      const events: AuditEvent[] = []
      let beforeId: number | undefined
      let truncated = false
      while (events.length < HISTORY_EVENT_LIMIT) {
        const plan = auditQueryParams({
          scope: "self",
          target: { cluster: "", instance: "" },
          sessionId: "",
          credentialId: "",
          action: "ask",
          status: "",
          limit: 200,
          beforeId,
        })
        if (!plan.ok) throw new Error(plan.message)
        plan.params.cluster = target.cluster
        plan.params.instance = target.instance
        const res = await fetchAudit(session, plan.params)
        if (res.error) throw new Error(res.error)
        const page = res.events || []
        events.push(...page)
        if (page.length < 200) break
        truncated = events.length >= HISTORY_EVENT_LIMIT
        beforeId = page[page.length - 1].id
      }
      setHistoryTruncated(truncated)
      const byId = new Map<string, HistorySession>()
      for (const event of events) {
        const sid = event.session || ""
        if (!sid.startsWith("console-")) continue
        if (event.cluster !== target.cluster || event.instance !== target.instance) continue
        if (event.command_summary && /mode=metadata\b/.test(event.command_summary)) continue
        const ts = event.started_at || ""
        const current = byId.get(sid)
        if (!current) byId.set(sid, { id: sid, title: sid, latest: ts, count: 1 })
        else {
          current.count += 1
          if (ts > current.latest) current.latest = ts
        }
      }
      setHistory(
        Array.from(byId.values())
          .sort((a, b) => b.latest.localeCompare(a.latest))
          .slice(0, 20),
      )
    } catch (err) {
      const rawMsg = err instanceof Error ? err.message : "加载历史会话失败"
      setHistoryError(agentErrorMessage(rawMsg) || rawMsg)
    } finally {
      setHistoryLoading(false)
    }
  }, [session, target])

  return (
    <div className="flex h-full min-h-0 flex-col">
      {modelError.isModelConfigError && (
        <StatusBanner tone="warning" compact className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-3 py-2">
        <span className="min-w-0 flex-1 text-xs">
          {modelError.missingModel
            ? "当前目标尚未绑定 AI 模型凭据，可配置个人模型或由管理员启用平台公共模型后开始对话。"
            : "当前目标的 AI 模型连接不可用，请核对该目标绑定的模型凭据。"}
        </span>
        <div className="flex shrink-0 items-center gap-1.5">
          {onConfigureModel && (
            <Button
              size="sm"
              variant="primary"
              disabled={busy}
              onClick={() => onConfigureModel({ focusType: "modelProvider" })}
              type="button"
            >
              配置模型凭据
            </Button>
          )}
          <Button
            size="sm"
            variant="ghost"
            disabled={snapshot.connection === "connecting" || snapshot.connection === "reconnecting"}
            onClick={reconnectSession}
            type="button"
          >
            重新检查连接
          </Button>
        </div>
        </StatusBanner>
      )}
    <AgentWorkspace
      className="agent-ui min-h-0 flex-1"
      clientLabel="doops-console"
      config={workspaceConfig}
      renderHeader={({ controls, identity }) => (
        <header className="flex h-14 shrink-0 items-center gap-2 overflow-x-auto border-b border-border/80 bg-background/95 px-3 backdrop-blur-sm sm:gap-3 sm:px-4">
          <div className="hidden size-8 shrink-0 items-center justify-center rounded-full bg-primary/10 text-primary sm:flex">
            <Sparkles aria-hidden="true" className="size-4" />
          </div>
          <div className="hidden min-w-0 flex-1 sm:block">
            <div className="truncate text-sm font-semibold tracking-tight text-foreground">AI 运维助手</div>
            <div className="flex min-w-0 items-center gap-1.5 overflow-hidden text-xs text-muted-foreground">
              <span className="truncate">{target.cluster}/{target.instance}</span>
            </div>
          </div>
          {identity}
          {controls}
        </header>
      )}
      headerActions={
        <div className="flex shrink-0 items-center sm:gap-1 max-sm:[&>button]:px-2">
          {workspaceError && (
            <Button
              type="button"
              role="alert"
              size="sm"
              variant="link"
              className="h-auto max-w-40 truncate p-0 text-xs text-destructive"
              title={`${workspaceError}（点击重试）`}
              onClick={() => setWorkspaceReloadTick((tick) => tick + 1)}
            >
              成果读取失败
            </Button>
          )}
          <Button
            aria-label="重新检查连接"
            variant="ghost"
            size="sm"
            icon
            disabled={snapshot.connection === "connecting" || snapshot.connection === "reconnecting" || (busy && snapshot.connection !== "disconnected")}
            onClick={reconnectSession}
            title="重新检查连接"
            type="button"
          ><RefreshCw aria-hidden="true" className="size-3.5" /></Button>
          <DropdownMenu
            onOpenChange={(open) => {
              if (open) void loadTargetCredentials()
            }}
          >
            <DropdownMenuTrigger asChild>
              <Button
                aria-label="凭据"
                variant="ghost"
                size="sm"
                icon={splitMode}
                disabled={busy}
                title="查看当前目标可用凭据与模型服务配置"
                type="button"
              >
                <KeyRound aria-hidden="true" className="size-3.5" />
                <span className={splitMode ? "sr-only" : "hidden sm:inline"}>凭据</span>
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent className="max-h-96 w-80 overflow-y-auto sm:w-96">
              <DropdownMenuLabel className="px-2 py-1.5 text-xs text-muted-foreground">
                {target.cluster}/{target.instance} 可用凭据
              </DropdownMenuLabel>
              <DropdownMenuSeparator />
              {credLoading && <div className="px-2 py-2 text-xs text-muted-foreground">正在读取目标凭据…</div>}
              {credError && <div className="px-2 py-2 text-xs text-destructive">{credError}</div>}
              {!credLoading && !credError && targetCredentials && (
                <>
                  <div className="flex items-center justify-between gap-2 px-2 py-1.5 text-xs">
                    <span className="text-muted-foreground">AI 模型服务</span>
                    {boundModelCredential ? (
                      <span className="flex min-w-0 items-center gap-1.5">
                        <Badge variant="success">已绑定</Badge>
                        <span className="truncate font-mono text-foreground">{boundModelCredential.name}</span>
                      </span>
                    ) : (
                      <Badge variant="warning">未配置</Badge>
                    )}
                  </div>
                  {targetCredentials.length === 0 ? (
                    <div className="px-2 py-2 text-xs text-muted-foreground">
                      当前目标尚无已激活凭据；任务需要模型、镜像或数据库凭据时请先绑定并激活。
                    </div>
                  ) : (
                    <div className="space-y-1 px-2 py-1">
                      {targetCredentials.map((item) => {
                        const binding = item.bindings?.[0]
                        return (
                          <div key={item.id} className="flex items-center justify-between gap-2 rounded-md bg-muted/40 px-2 py-1.5 text-xs">
                            <div className="min-w-0">
                              <div className="truncate font-medium text-foreground">{item.name}</div>
                              <div className="truncate text-2xs text-muted-foreground">
                                {CREDENTIAL_TYPE_LABELS[item.type]}
                                {binding?.scope.use ? ` · ${CREDENTIAL_USE_LABELS[binding.scope.use]}` : ""}
                                {binding?.scope.namespace && binding.scope.use !== "modelProvider" ? ` · ns:${binding.scope.namespace}` : ""}
                              </div>
                            </div>
                            <Badge variant={item.type === "modelProvider" ? "primary" : "default"}>
                              {item.scope === "platform" ? "平台" : "个人"}
                            </Badge>
                          </div>
                        )
                      })}
                    </div>
                  )}
                </>
              )}
              {(onConfigureModel || onOpenCredentials) && (
                <>
                  <DropdownMenuSeparator />
                  {onConfigureModel && (
                    <DropdownMenuItem
                      disabled={busy}
                      onSelect={() => onConfigureModel({ focusType: "modelProvider" })}
                    >
                      <KeyRound aria-hidden="true" className="size-3.5" />
                      <span>{boundModelCredential ? "更换或管理模型凭据" : "配置 AI 模型凭据"}</span>
                    </DropdownMenuItem>
                  )}
                  <DropdownMenuItem
                    disabled={busy}
                    onSelect={() => (onConfigureModel ? onConfigureModel({}) : onOpenCredentials?.())}
                  >
                    <span>打开凭据管理</span>
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
          {onSessionChange && (
            <DropdownMenu
              onOpenChange={(open) => {
                if (open) void loadHistory()
              }}
            >
              <DropdownMenuTrigger asChild>
                <Button
                  aria-label="历史会话"
                  variant="ghost"
                  size="sm"
                  icon={splitMode}
                  disabled={busy}
                  title="历史会话"
                  type="button"
                >
                  <History aria-hidden="true" className="size-3.5" />
                  <span className={splitMode ? "sr-only" : "hidden sm:inline"}>历史会话</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent className="max-h-96 w-80 overflow-y-auto sm:w-96">
                <DropdownMenuLabel className="px-2 py-1.5 text-xs text-muted-foreground">
                  {historyMode === "agent"
                    ? "当前目标历史会话（按最近对话排序）"
                    : "当前目标历史记录"}
                </DropdownMenuLabel>
                <DropdownMenuSeparator />
                {historyLoading && <div className="px-2 py-2 text-xs text-muted-foreground">正在加载…</div>}
                {historyError && <div className="px-2 py-2 text-xs text-destructive">{historyError}</div>}
                {!historyLoading && !historyError && historyMode === "audit_fallback" && (
                  <div className="px-2 py-1.5 text-xs text-muted-foreground">
                    当前展示近期审计摘要，更新节点版本后可查看完整多轮对话
                  </div>
                )}
                {!historyLoading && !historyError && history && history.length === 0 && (
                  <div className="px-2 py-2 text-xs text-muted-foreground">暂无历史会话</div>
                )}
                {!historyLoading &&
                  !historyError &&
                  history?.map((item) => (
                    <DropdownMenuItem
                      key={item.id}
                      disabled={busy || item.id === sessionId}
                      onSelect={() => onSessionChange(item.id)}
                      className="flex flex-col items-stretch gap-0.5 py-2"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="min-w-0 truncate text-xs font-medium text-foreground" title={item.title}>
                          {item.title}
                        </span>
                        <span className="flex shrink-0 items-center gap-1.5 text-2xs text-muted-foreground">
                          {item.id === sessionId && <Badge variant="primary">当前</Badge>}
                          <span>{relativeTime(item.latest)}</span>
                        </span>
                      </div>
                      <div className="flex items-center justify-between gap-2 text-2xs text-muted-foreground">
                        <span className="min-w-0 truncate font-mono">{item.id}</span>
                        <span className="shrink-0">
                          {item.turnCount && item.turnCount > 0 ? `${item.turnCount} 轮` : `${item.count} 条`}
                        </span>
                      </div>
                    </DropdownMenuItem>
                  ))}
                {!historyLoading && !historyError && historyTruncated && (
                  <div className="px-2 py-2 text-xs text-muted-foreground">只统计最近 {HISTORY_EVENT_LIMIT} 条审计记录，更早的会话请到审计记录查看</div>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
          {hasConversation && (
            <Button
              aria-label="沉淀复盘"
              variant="ghost"
              size="sm"
              icon={splitMode}
              disabled={busy}
              onClick={() => setPostmortemOpen(true)}
              title="将当前排障对话脱敏整理为复盘文档并写入文件库"
              type="button"
            >
              <BookOpen aria-hidden="true" className="size-3.5" />
              <span className={splitMode ? "sr-only" : "hidden sm:inline"}>沉淀复盘</span>
            </Button>
          )}
          {sessionIsAdmin(session) && (
            <Button
              aria-label="台账与规则"
              variant="ghost"
              size="sm"
              icon={splitMode}
              disabled={busy}
              onClick={() => {
                setAssetSheetMessage("")
                setAssetSheetPlan(null)
                setAssetSheetOpen(true)
              }}
              title="通过控制面 AI 助手查询台账、调整监控规则或生成受审计变更计划"
              type="button"
            >
              <Wrench aria-hidden="true" className="size-3.5" />
              <span className={splitMode ? "sr-only" : "hidden sm:inline"}>台账与规则</span>
            </Button>
          )}
          {deploymentIntent && (
            <Button
              aria-label="AI 部署"
              variant="ghost"
              size="sm"
              icon={splitMode}
              disabled={busy}
              onClick={() => setDeployment("")}
              title="描述部署或回滚需求，核对计划后再执行"
              type="button"
            >
              <Rocket aria-hidden="true" className={splitMode ? "size-3.5" : "hidden size-3.5 sm:block"} />
              <span className={splitMode ? "sr-only" : ""}>AI 部署</span>
            </Button>
          )}
          <Button
            aria-label="在线预览"
            data-testid="ask-preview-trigger"
            variant={detectedPreviewPorts.length > 0 ? "secondary" : "ghost"}
            size="sm"
            icon={splitMode && detectedPreviewPorts.length === 0}
            onClick={() => setPreviewOpen(true)}
            title={
              detectedPreviewPorts.length > 0
                ? `已识别端口 ${detectedPreviewPorts.map((p) => `:${p.port}`).join("、")}，点击在线预览`
                : "查看当前目标 Agent 监听端口并在线预览已部署服务"
            }
            type="button"
          >
            <Globe aria-hidden="true" className="size-3.5" />
            <span className={splitMode ? "sr-only" : "hidden sm:inline"}>在线预览</span>
            {detectedPreviewPorts.length > 0 && (
              <Badge variant="primary" className="px-1.5 py-0 text-2xs">
                {detectedPreviewPorts.length}
              </Badge>
            )}
          </Button>
          <Button
            aria-label="派任务"
            variant="ghost"
            size="sm"
            icon={splitMode}
            disabled={busy}
            onClick={() => setTaskDialogOpen(true)}
            title="输入运维需求，自动匹配相关资产并派发任务"
            type="button"
          >
            <ListTodo aria-hidden="true" className="size-3.5" />
            <span className={splitMode ? "sr-only" : "hidden sm:inline"}>派任务</span>
          </Button>
          <Button
            aria-label="新会话"
            variant="ghost"
            size="sm"
            icon={splitMode}
            disabled={busy || !onSessionChange}
            onClick={startNewSession}
            title="新会话"
            type="button"
          >
            <Plus aria-hidden="true" className="size-3.5" />
            <span className={splitMode ? "sr-only" : "hidden sm:inline"}>新会话</span>
          </Button>
          {!splitMode && onToggleTerminal && (
            <Button
              aria-label="打开执行终端"
              aria-pressed={terminalOpen}
              data-testid="ask-terminal-toggle"
              variant={terminalOpen ? "primary" : "ghost"}
              size="sm"
              onClick={onToggleTerminal}
              title={terminalOpen ? "收起右侧执行过程与交互终端" : "打开右侧执行过程与交互终端（人机协作）"}
              type="button"
            >
              <TerminalLucide aria-hidden="true" className="size-3.5" />
              <span className="hidden sm:inline">终端{executionEntries.length > 0 ? ` · ${executionEntries.length}` : ""}</span>
              {hasRunningTool && <span aria-label="命令执行中" className="size-1.5 rounded-full bg-accent animate-pulse" />}
            </Button>
          )}
        </div>
      }
      allowedModes={[...AGENT_WORKSPACE_ALLOWED_MODES]}
      defaultMode="work"
      startPromptGroups={startPromptGroupsForTarget(targetClusterAvailable(target))}
      locale="zh-CN"
      runtime={workspaceRuntime}
      sessionId={sessionId}
      workspaceArtifacts={terminalOpen ? undefined : workspaceArtifacts}
      toolRenderers={toolRenderers}
      composer={composerOptions}
      showFullscreen={false}
    />
    {active && deploymentIntent && deployment !== null && (
      <ApplicationDeployment session={session} target={target} initialIntent={deployment || undefined}
        onClose={() => setDeployment(null)} onOpenWebsite={onOpenWebsite} />
    )}
    <AgentExecBar
      target={target}
      items={snapshot.items}
      onRunInTerminal={onRunInTerminal}
    />
    <AgentTaskDispatchDialog
      open={taskDialogOpen}
      onClose={() => setTaskDialogOpen(false)}
      session={session}
      target={target}
      targets={targets.length > 0 ? targets : [target]}
      onDispatchToChat={onDispatchToTargetChat}
      onOpenRunDetail={onOpenAutomationRun}
    />
    <IncidentPostmortemDialog
      open={postmortemOpen}
      onClose={() => setPostmortemOpen(false)}
      session={session}
      target={target}
      sessionId={sessionId}
      items={snapshot.items as readonly PostmortemTimelineItem[]}
      onOpenInFiles={onOpenInFiles}
    />
    <ControlPlaneAssistantSheet
      open={assetSheetOpen}
      onOpenChange={setAssetSheetOpen}
      finding={assistantFinding}
      initialMessage={assetSheetMessage}
      initialPlanResult={assetSheetPlan}
      onSendToAgent={onForwardPromptToAgent}
    />
    <ServicePreviewDialog
      open={previewOpen}
      onClose={() => setPreviewOpen(false)}
      session={session}
      target={target}
      detectedPorts={detectedPreviewPorts}
    />
    </div>
  )
}
