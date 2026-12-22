"use client"

import { useMemo, useState } from "react"
import {
  Check,
  Layers,
  LayoutGrid,
  Plug,
  Puzzle,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  Sparkles,
  Trash2,
} from "lucide-react"
import type { CredentialType } from "@/lib/credentials"
import {
  describeCapabilityAccess,
  extractPluginCredentialRequirements,
  resolveCredentialFocusTypeForUse,
  type AdminGrantFilterContext,
} from "@/lib/authorization-links"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { defaultPluginCenterSubTab, type PluginCenterSubTab } from "@/lib/console-views"
import { formatPluginOriginLabel } from "@/lib/plugin-workbench"
import { listAppCenterPlugins } from "@/lib/plugins/app-center"
import { mutatePluginState } from "@/lib/plugins/client"
import {
  activeOverrideCount,
  buildDefaultPluginState,
  formatPluginName,
  formatScenarioName,
} from "@/lib/plugins/resolver"
import {
  DEFAULT_PLUGIN_SCENARIO_ID,
  PLUGIN_CATEGORY_LABELS,
  type PluginMutationDiff,
  type PluginMutationRequest,
  type PluginStateResponse,
  type PluginView,
} from "@/lib/plugins/types"
import { SkillRegistryPanel } from "@/components/skill-registry-panel"
import { MCPRegistryPanel } from "@/components/mcp-registry-panel"
import { AppCenterPanel } from "./app-center-panel"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  EmptyState,
  PageHeader,
  PageSection,
  StatusBanner,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from "@/components/ui"

type PendingPreview = {
  title: string
  description: string
  request: PluginMutationRequest
  diff: PluginMutationDiff
}

function depBadgeVariant(state: "ready" | "disabled" | "missing"): "success" | "warning" | "outline" {
  if (state === "ready") return "success"
  if (state === "disabled") return "warning"
  return "outline"
}

function depStateLabel(state: "ready" | "disabled" | "missing"): string {
  if (state === "ready") return "已就绪"
  if (state === "disabled") return "已停用"
  return "未安装"
}

export function PluginCenterPanel({
  session,
  targets,
  subTab,
  initialSkillSlug,
  initialSkillTarget,
  pluginState,
  pluginStatus,
  onSubTabChange,
  onRefreshPlugins,
  onOpenPlugin,
  onOpenInspection,
  onOpenAdminGrants,
  onOpenAdminUsers,
  onOpenCredentials,
}: {
  session: Session
  targets: Target[]
  subTab: PluginCenterSubTab
  initialSkillSlug?: string
  initialSkillTarget?: string
  pluginState: PluginStateResponse | null
  pluginStatus: "loading" | "ready" | "unsupported" | "error"
  onSubTabChange: (next: PluginCenterSubTab) => void
  onRefreshPlugins: () => Promise<void>
  onOpenPlugin?: (pluginId: string) => void
  onOpenInspection?: (runId?: string) => void
  onOpenAdminGrants?: (ctx: AdminGrantFilterContext) => void
  onOpenAdminUsers?: () => void
  onOpenCredentials?: (ctx?: {
    targetKey?: string
    focusType?: CredentialType
    initialView?: "target" | "managed"
  }) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const state = pluginState ?? buildDefaultPluginState({ supported: pluginStatus !== "unsupported" })
  const canMutate = isAdmin && state.supported

  const [busyKey, setBusyKey] = useState("")
  const [actionError, setActionError] = useState("")
  const [conflictNotice, setConflictNotice] = useState(false)
  const [successNotice, setSuccessNotice] = useState("")
  const [preview, setPreview] = useState<PendingPreview | null>(null)
  const [appsRefreshTick, setAppsRefreshTick] = useState(0)
  const [requestedBindingSkill, setRequestedBindingSkill] = useState<{ slug: string; nonce: number } | null>(null)

  const overrideCount = useMemo(() => activeOverrideCount(state), [state])
  const appCount = useMemo(() => listAppCenterPlugins(state).length, [state])
  const enabledCount = useMemo(() => state.plugins.filter((p) => p.effective).length, [state.plugins])
  const builtinPlugins = useMemo(() => state.plugins.filter((p) => p.tier === "builtin"), [state.plugins])
  const declarativePlugins = useMemo(() => state.plugins.filter((p) => p.tier === "declarative"), [state.plugins])

  async function requestPreview(title: string, description: string, request: PluginMutationRequest) {
    if (!canMutate || busyKey) return
    setBusyKey(title)
    setActionError("")
    setConflictNotice(false)
    setSuccessNotice("")

    const dryReq = { ...request, dry_run: true } as PluginMutationRequest
    const res = await mutatePluginState(session, dryReq)
    setBusyKey("")
    if (!res.ok) {
      if (res.conflict) {
        setConflictNotice(true)
        setActionError(res.message)
      } else {
        setActionError(res.message)
      }
      return
    }
    setPreview({
      title,
      description,
      request: { ...request, dry_run: false } as PluginMutationRequest,
      diff: res.data.diff,
    })
  }

  async function commitMutation(request: PluginMutationRequest, successText: string) {
    if (!canMutate || busyKey) return
    setBusyKey("commit")
    setActionError("")
    setConflictNotice(false)
    setSuccessNotice("")

    const res = await mutatePluginState(session, request)
    setBusyKey("")
    if (!res.ok) {
      if (res.conflict) setConflictNotice(true)
      setActionError(res.message)
      return
    }
    setPreview(null)
    setSuccessNotice(successText)
    await onRefreshPlugins()
  }

  function handleScenarioClick(scenarioId: string, scenarioName: string) {
    if (!canMutate) return
    if (scenarioId === state.scenario_id && !state.customized) return
    void requestPreview(
      `切换至「${scenarioName}」场景`,
      "切换场景将按该预设重置所有内置插件开关；历史资产记录、巡检记录、凭据和定时计划均保留不删除。",
      {
        action: "apply_scenario",
        scenario_id: scenarioId,
        expected_revision: state.revision,
      },
    )
  }

  function handleTogglePlugin(plugin: PluginView) {
    if (!canMutate) return
    const nextEnabled = !plugin.effective
    if (!nextEnabled) {
      void requestPreview(
        `隐藏「${plugin.name}」插件`,
        "隐藏后侧栏与对应页面入口将收起，历史数据与 CLI 执行能力保持不受影响。",
        {
          action: "set_plugin",
          plugin_id: plugin.id,
          enabled: false,
          expected_revision: state.revision,
        },
      )
      return
    }
    void commitMutation(
      {
        action: "set_plugin",
        plugin_id: plugin.id,
        enabled: true,
        expected_revision: state.revision,
      },
      `已启用「${plugin.name}」插件`,
    )
  }

  function handleResetDefaults() {
    if (!canMutate) return
    void requestPreview(
      "恢复默认全功能模式",
      "将场景重置为「全功能模式」并清除全部自定义插件覆盖项。",
      {
        action: "reset",
        expected_revision: state.revision,
      },
    )
  }

  async function handleClearStale(staleId: string) {
    if (!canMutate || busyKey) return
    await commitMutation(
      {
        action: "clear_override",
        plugin_id: staleId,
        expected_revision: state.revision,
      },
      `已清理陈旧覆盖项 ${staleId}`,
    )
  }

  return (
    <div className="space-y-4">
      <PageHeader
        title="插件中心"
        badge={
          <>
            <Badge variant="primary">{formatScenarioName(state.scenario_id)}</Badge>
            {state.customized && <Badge variant="warning">已自定义 +{overrideCount}</Badge>}
            <Badge variant="outline">已启用 {enabledCount}/{state.plugins.length} 个插件</Badge>
            <Badge variant="outline" className="font-mono">可用看板 {appCount}</Badge>
          </>
        }
        description="统一使用与管理控制台应用看板、场景装配、技能包 (Skills) 与 MCP 工具服务。"
        actions={
          subTab === "apps" || subTab === "scenarios" ? (
            <>
              <Button
                size="sm"
                variant="default"
                disabled={pluginStatus === "loading" || Boolean(busyKey)}
                onClick={() => {
                  if (subTab === "apps") setAppsRefreshTick((tick) => tick + 1)
                  void onRefreshPlugins()
                }}
              >
                <RefreshCw className={`size-3.5 ${pluginStatus === "loading" ? "animate-spin" : ""}`} aria-hidden="true" />
                刷新
              </Button>
              {subTab === "scenarios" && canMutate && (state.scenario_id !== DEFAULT_PLUGIN_SCENARIO_ID || state.customized) && (
                <Button size="sm" variant="ghost" disabled={Boolean(busyKey)} onClick={handleResetDefaults}>
                  <RotateCcw className="size-3.5" aria-hidden="true" />
                  恢复全功能默认
                </Button>
              )}
            </>
          ) : undefined
        }
      />

      <Tabs value={subTab} onValueChange={(val) => onSubTabChange(val as PluginCenterSubTab)}>
        <TabsList aria-label="插件中心分区" className="h-auto flex-wrap">
          <TabsTrigger value="apps">
            <LayoutGrid className="mr-1.5 size-3.5" aria-hidden="true" />
            应用看板
          </TabsTrigger>
          <TabsTrigger value="scenarios">
            <Puzzle className="mr-1.5 size-3.5" aria-hidden="true" />
            场景装配
          </TabsTrigger>
          <TabsTrigger value="skills">
            <Sparkles className="mr-1.5 size-3.5" aria-hidden="true" />
            技能包 (Skills)
          </TabsTrigger>
          <TabsTrigger value="mcp">
            <Plug className="mr-1.5 size-3.5" aria-hidden="true" />
            MCP 工具服务
          </TabsTrigger>
        </TabsList>

        <TabsContent value="apps" className="mt-4">
          <AppCenterPanel
            embedded
            session={session}
            pluginState={pluginState}
            pluginStatus={pluginStatus}
            refreshTick={appsRefreshTick}
            onRefreshPlugins={onRefreshPlugins}
            onOpenPlugin={onOpenPlugin}
            onOpenPluginCenter={() => onSubTabChange(defaultPluginCenterSubTab(isAdmin))}
          />
        </TabsContent>

        <TabsContent value="scenarios" className="mt-4 space-y-5">
          {!isAdmin && (
            <StatusBanner tone="info">
              当前账号为普通成员，仅可只读查看平台场景装配与已启用插件；如需上传或管理本人自定义技能包，请切换至「技能包 (Skills)」页签。
            </StatusBanner>
          )}

          {session.demo && (
            <StatusBanner tone="info">
              演示模式：你可以在当前会话中切换场景和开关功能插件，刷新页面后将恢复默认。
            </StatusBanner>
          )}

          {!state.supported && (
            <StatusBanner tone="warning">
              当前连接的 Gateway 版本尚不支持插件管理接口，控制台已按「全功能模式」兼容展示。请升级 Gateway 后再调整场景与插件配置。
            </StatusBanner>
          )}

          {actionError && (
            <StatusBanner tone={conflictNotice ? "warning" : "error"}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>{actionError}</span>
                {conflictNotice && (
                  <Button
                    size="sm"
                    variant="default"
                    onClick={() => {
                      setConflictNotice(false)
                      setActionError("")
                      setPreview(null)
                      void onRefreshPlugins()
                    }}
                  >
                    拉取最新配置
                  </Button>
                )}
              </div>
            </StatusBanner>
          )}

          {successNotice && <StatusBanner tone="success">{successNotice}</StatusBanner>}

          {preview && (
            <Card className="border-primary/40 bg-card shadow-sm" role="region" aria-label="变更预览确认">
              <CardHeader className="pb-2">
                <CardTitle className="flex flex-wrap items-center justify-between gap-2 text-base">
                  <span>{preview.title}</span>
                  <Badge variant="outline">预览差异（尚未生效）</Badge>
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-3 text-sm">
                <p className="text-muted-foreground">{preview.description}</p>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="rounded-md bg-muted/30 p-3">
                    <div className="text-xs font-medium text-muted-foreground">将新增显示（{preview.diff.show.length}）</div>
                    {preview.diff.show.length === 0 ? (
                      <p className="mt-1 text-xs text-muted-foreground">无新增能力</p>
                    ) : (
                      <div className="mt-1.5 flex flex-wrap gap-1.5">
                        {preview.diff.show.map((id) => (
                          <Badge key={id} variant="success">+ {formatPluginName(id, state)}</Badge>
                        ))}
                      </div>
                    )}
                  </div>
                  <div className="rounded-md bg-muted/30 p-3">
                    <div className="text-xs font-medium text-muted-foreground">将隐藏入口（{preview.diff.hide.length}）</div>
                    {preview.diff.hide.length === 0 ? (
                      <p className="mt-1 text-xs text-muted-foreground">无隐藏能力</p>
                    ) : (
                      <div className="mt-1.5 flex flex-wrap gap-1.5">
                        {preview.diff.hide.map((id) => (
                          <Badge key={id} variant="outline">- {formatPluginName(id, state)}</Badge>
                        ))}
                      </div>
                    )}
                  </div>
                </div>

                {preview.diff.dropped_overrides.length > 0 && (
                  <p className="text-xs text-muted-foreground">
                    本次切换将重置之前手动覆盖的插件：{preview.diff.dropped_overrides.map((id) => formatPluginName(id, state)).join("、")}。
                  </p>
                )}

                {preview.diff.affected_schedules.length > 0 && (
                  <div className="rounded-md bg-warning/10 p-3 text-xs">
                    <div className="flex items-center gap-1.5 font-medium text-foreground">
                      <ShieldAlert className="size-3.5 text-warning" aria-hidden="true" />
                      关联的 {preview.diff.affected_schedules.length} 条定时巡检计划将继续运行（不会被自动停用）：
                    </div>
                    <ul className="mt-1.5 list-disc space-y-0.5 pl-4 text-muted-foreground">
                      {preview.diff.affected_schedules.map((s) => (
                        <li key={s.id}>{s.name}（{s.skills.join(", ") || "默认巡检"}）</li>
                      ))}
                    </ul>
                  </div>
                )}

                <div className="flex flex-wrap gap-2 pt-1">
                  <Button
                    size="sm"
                    disabled={Boolean(busyKey)}
                    onClick={() => void commitMutation(preview.request, `已完成：${preview.title}`)}
                  >
                    {busyKey === "commit" ? "正在保存…" : "确认生效"}
                  </Button>
                  <Button size="sm" variant="ghost" disabled={Boolean(busyKey)} onClick={() => setPreview(null)}>
                    取消
                  </Button>
                </div>
              </CardContent>
            </Card>
          )}

          {isAdmin && state.stale_overrides.length > 0 && (
            <StatusBanner tone="warning">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>检测到 {state.stale_overrides.length} 条陈旧插件覆盖记录（原插件或技能包已不存在）：{state.stale_overrides.join("、")}</span>
                <div className="flex flex-wrap gap-1.5">
                  {state.stale_overrides.map((id) => (
                    <Button key={id} size="sm" variant="default" disabled={!canMutate || Boolean(busyKey)} onClick={() => void handleClearStale(id)}>
                      <Trash2 className="mr-1 size-3" aria-hidden="true" />
                      清理 {id}
                    </Button>
                  ))}
                </div>
              </div>
            </StatusBanner>
          )}

          {/* Section 1: 5 Scenario Packs */}
          <PageSection
            aria-label="场景预设包"
            title={
              <span className="inline-flex items-center gap-1.5 text-sm">
                <Layers className="size-4 shrink-0 text-primary" aria-hidden="true" />
                场景预设包（一键装配界面能力）
              </span>
            }
            description="内核能力（首页 / AI 助手 / 终端 / 知识库 / 凭据 / 审计 / 升级）始终保留"
          >
            <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
              {state.scenarios.map((scenario) => {
                const isActive = scenario.id === state.scenario_id
                return (
                  <Card
                    key={scenario.id}
                    className={isActive ? "border-primary/60 bg-primary/5" : "bg-card"}
                  >
                    <CardContent className="flex h-full flex-col justify-between gap-3 p-4">
                      <div className="space-y-2">
                        <div className="flex items-start justify-between gap-2">
                          <div>
                            <div className="text-sm font-semibold text-foreground">{scenario.name}</div>
                            <div className="font-mono text-2xs text-muted-foreground">{scenario.id}</div>
                          </div>
                          {isActive && (
                            <Badge variant={state.customized ? "warning" : "primary"}>
                              {state.customized ? `当前 · 已微调 +${overrideCount}` : "当前场景"}
                            </Badge>
                          )}
                        </div>
                        <p className="text-xs leading-relaxed text-muted-foreground">{scenario.description}</p>
                        <div className="flex flex-wrap gap-1">
                          {scenario.defaults.length === 0 ? (
                            <Badge variant="outline">仅保留核心工作台</Badge>
                          ) : (
                            scenario.defaults.map((pluginId) => (
                              <Badge key={pluginId} variant="outline">{formatPluginName(pluginId)}</Badge>
                            ))
                          )}
                        </div>
                      </div>
                      <div className="flex items-center justify-between border-t pt-2.5">
                        <span className="text-xs text-muted-foreground">默认启用 {scenario.defaults.length} 个功能插件</span>
                        {canMutate && (
                          <Button
                            size="sm"
                            variant={isActive && !state.customized ? "ghost" : "default"}
                            disabled={(isActive && !state.customized) || Boolean(busyKey)}
                            onClick={() => handleScenarioClick(scenario.id, scenario.name)}
                          >
                            {isActive && !state.customized ? (
                              <>
                                <Check className="mr-1 size-3.5" aria-hidden="true" />
                                已使用
                              </>
                            ) : isActive ? (
                              "恢复此场景默认"
                            ) : (
                              "预览并切换"
                            )}
                          </Button>
                        )}
                      </div>
                    </CardContent>
                  </Card>
                )
              })}
            </div>
          </PageSection>

          {/* Section 2: Built-in L1 Plugins */}
          <PageSection
            aria-label="内置功能插件清单"
            title={
              <span className="inline-flex items-center gap-1.5 text-sm">
                <Puzzle className="size-4 shrink-0 text-primary" aria-hidden="true" />
                内置功能插件（按需单项微调）
              </span>
            }
            actions={<span className="text-xs text-muted-foreground">修订版本 r{state.revision}</span>}
          >
            <div className="grid gap-3 md:grid-cols-2">
              {builtinPlugins.map((plugin) => {
                const isOverridden = plugin.override !== null && plugin.override !== plugin.scenario_default
                const accessBadge = describeCapabilityAccess(plugin)
                return (
                  <Card key={plugin.id} className={plugin.effective ? "bg-card" : "bg-muted/20 opacity-85"}>
                    <CardContent className="space-y-3 p-4">
                      <div className="flex items-start justify-between gap-3">
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-sm font-semibold text-foreground">{plugin.name}</span>
                            <Badge variant="outline">{PLUGIN_CATEGORY_LABELS[plugin.category] ?? plugin.category}</Badge>
                            <Badge variant={accessBadge.variant} title={accessBadge.title}>
                              {accessBadge.label}
                            </Badge>
                            {isOverridden && <Badge variant="warning">已覆盖</Badge>}
                          </div>
                          <p className="text-xs leading-relaxed text-muted-foreground">{plugin.description}</p>
                        </div>
                        <div className="flex shrink-0 flex-col items-end gap-1.5">
                          <Badge variant={plugin.effective ? "success" : "outline"}>
                            {plugin.effective ? "已启用" : "已隐藏"}
                          </Badge>
                          {canMutate && (
                            <Switch
                              checked={plugin.effective}
                              disabled={Boolean(busyKey)}
                              aria-label={`${plugin.effective ? "隐藏" : "启用"} ${plugin.name}`}
                              onCheckedChange={() => handleTogglePlugin(plugin)}
                            />
                          )}
                        </div>
                      </div>

                      {(plugin.dependencies.skills.length > 0 || plugin.dependencies.mcp.length > 0 || (isAdmin && (onOpenAdminUsers || onOpenAdminGrants))) && (
                        <div className="flex flex-wrap items-center gap-1.5 border-t pt-2.5 text-2xs">
                          {(plugin.dependencies.skills.length > 0 || plugin.dependencies.mcp.length > 0) && (
                            <span className="text-muted-foreground">关联能力：</span>
                          )}
                          {plugin.dependencies.skills.map((dep) => (
                            <Button
                              key={`skill-${dep.slug}`}
                              type="button"
                              size="sm"
                              variant="outline"
                              onClick={() => onSubTabChange("skills")}
                              className="h-6 gap-1 px-1.5 text-2xs"
                              title={`查看技能包 ${dep.slug}（${depStateLabel(dep.state)}）`}
                            >
                              <span className="font-mono">技能包:{dep.slug}</span>
                              <Badge variant={depBadgeVariant(dep.state)} className="px-1 py-0 text-2xs">
                                {depStateLabel(dep.state)}
                              </Badge>
                            </Button>
                          ))}
                          {plugin.dependencies.mcp.map((dep) => (
                            <Button
                              key={`mcp-${dep.slug}`}
                              type="button"
                              size="sm"
                              variant="outline"
                              onClick={() => onSubTabChange("mcp")}
                              className="h-6 gap-1 px-1.5 text-2xs"
                              title={`查看 MCP 工具服务 ${dep.slug}（${depStateLabel(dep.state)}）`}
                            >
                              <span className="font-mono">MCP:{dep.slug}</span>
                              <Badge variant={depBadgeVariant(dep.state)} className="px-1 py-0 text-2xs">
                                {depStateLabel(dep.state)}
                              </Badge>
                            </Button>
                          ))}
                          {isAdmin && accessBadge.access === "platform_admin" && onOpenAdminUsers && (
                            <Button
                              type="button"
                              size="sm"
                              variant="link"
                              onClick={onOpenAdminUsers}
                              className="ml-auto h-auto p-0 text-2xs"
                            >
                              管理管理员角色 →
                            </Button>
                          )}
                          {isAdmin && accessBadge.access === "target_member" && onOpenAdminGrants && (
                            <Button
                              type="button"
                              size="sm"
                              variant="link"
                              onClick={() => onOpenAdminGrants({ nonce: Date.now() })}
                              className="ml-auto h-auto p-0 text-2xs"
                            >
                              管理用户目标权限 →
                            </Button>
                          )}
                        </div>
                      )}
                    </CardContent>
                  </Card>
                )
              })}
            </div>
          </PageSection>

          {/* Section 3: Declarative L2 Skill Plugins */}
          <PageSection
            aria-label="声明式场景插件清单"
            title={
              <span className="inline-flex items-center gap-1.5 text-sm">
                <Sparkles className="size-4 shrink-0 text-primary" aria-hidden="true" />
                扩展插件工作台显隐
              </span>
            }
            description="控制已安装的声明式插件界面显隐；启用后统一在「应用看板」页签进入对应工作台，安装与卸载在「技能包 (Skills)」页签管理"
            actions={
              <Button type="button" size="sm" variant="ghost" onClick={() => onSubTabChange("skills")}>
                前往技能包 (Skills) 管理安装/卸载 →
              </Button>
            }
          >
            {declarativePlugins.length === 0 ? (
              <EmptyState
                icon={<Sparkles className="size-6" aria-hidden="true" />}
                title="当前暂无可装配的扩展插件"
                description="在「技能包 (Skills)」页签上传含 plugin.yaml 的 .zip 插件包即可自动装配。"
                action={
                  <Button size="sm" onClick={() => onSubTabChange("skills")}>
                    前往技能包 (Skills)
                  </Button>
                }
              />
            ) : (
              <div className="grid gap-3 md:grid-cols-2">
                {declarativePlugins.map((plugin) => {
                  const isOverridden = plugin.override !== null && plugin.override !== plugin.scenario_default
                  const isSystem = plugin.scope === "system"
                  const canToggleL2 = canMutate && isSystem && !plugin.manifest_error && plugin.skill_enabled !== false
                  const accessBadge = describeCapabilityAccess(plugin)
                  const credReqs = extractPluginCredentialRequirements(plugin.manifest)
                  const skillSlug = plugin.skill_slug || (plugin.id.startsWith("skill.") ? plugin.id.slice("skill.".length) : "")
                  return (
                    <Card key={plugin.id} className={plugin.effective ? "bg-card" : "bg-muted/20 opacity-85"}>
                      <CardContent className="space-y-3 p-4">
                        <div className="flex items-start justify-between gap-3">
                          <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-sm font-semibold text-foreground">{plugin.name}</span>
                              <Badge variant={isSystem ? (plugin.builtin ? "primary" : "success") : "success"}>
                                {formatPluginOriginLabel(plugin)}
                              </Badge>
                              <Badge variant="outline">{PLUGIN_CATEGORY_LABELS[plugin.category] ?? plugin.category}</Badge>
                              <Badge variant={accessBadge.variant} title={accessBadge.title}>
                                {accessBadge.label}
                              </Badge>
                              {plugin.manifest?.plugin.opt_in && <Badge variant="outline">按需启用</Badge>}
                              {isOverridden && <Badge variant="warning">已覆盖</Badge>}
                            </div>
                            <div className="font-mono text-2xs text-muted-foreground">{plugin.id}</div>
                            <p className="text-xs leading-relaxed text-muted-foreground">{plugin.description}</p>
                          </div>
                          <div className="flex shrink-0 flex-col items-end gap-1.5">
                            <Badge variant={plugin.effective ? "success" : plugin.manifest_error ? "danger" : "outline"}>
                              {plugin.manifest_error
                                ? "清单异常"
                                : plugin.effective
                                  ? "已启用"
                                  : plugin.manifest?.plugin.opt_in
                                    ? "按需未启用"
                                    : "已隐藏"}
                            </Badge>
                            {canToggleL2 && (
                              <Switch
                                checked={plugin.effective}
                                disabled={Boolean(busyKey)}
                                aria-label={`${plugin.effective ? "隐藏" : "启用"} ${plugin.name}`}
                                onCheckedChange={() => handleTogglePlugin(plugin)}
                              />
                            )}
                          </div>
                        </div>

                        {plugin.manifest_error && (
                          <div className="rounded-md border-l-2 border-destructive bg-destructive/10 px-2.5 py-1.5 text-xs text-destructive">
                            plugin.yaml 解析失败：{plugin.manifest_error}
                          </div>
                        )}

                        {plugin.manifest && (
                          <div className="flex flex-wrap items-center gap-1.5 border-t pt-2.5 text-2xs text-muted-foreground">
                            <span>能力插槽：</span>
                            {plugin.manifest.ui.slots.sidebar?.enabled && <Badge variant="outline">侧栏</Badge>}
                            {plugin.manifest.ui.slots.target_tab?.enabled && <Badge variant="outline">目标页签</Badge>}
                            {plugin.manifest.ui.slots.home_widget?.enabled && <Badge variant="outline">首页指标卡</Badge>}
                            {(plugin.manifest.capabilities?.catalog_inputs?.length ?? 0) > 0 && <Badge variant="outline">资产目录联动</Badge>}
                            {(plugin.manifest.catalog_schemas?.length ?? 0) > 0 && (
                              <Badge variant="outline">插件资产目录 ({plugin.manifest.catalog_schemas?.length})</Badge>
                            )}
                            {plugin.manifest.mcp_server && (
                              <Badge variant="outline">自带工具服务: {plugin.manifest.mcp_server.slug}</Badge>
                            )}
                            {(plugin.manifest.ui.actions?.length ?? 0) > 0 && <Badge variant="outline">就地操作台</Badge>}
                            {plugin.manifest.capabilities?.companion_agent_skill && (
                              <Badge variant="outline">伴生技能包: {plugin.manifest.capabilities.companion_agent_skill}</Badge>
                            )}
                            {plugin.manifest.schedule_template && <Badge variant="outline">推荐定时计划</Badge>}
                            {credReqs.length > 0 && onOpenCredentials && (
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                onClick={() =>
                                  onOpenCredentials({
                                    initialView: "managed",
                                    focusType: resolveCredentialFocusTypeForUse(credReqs[0]?.use),
                                  })
                                }
                                className="h-6 px-2 text-2xs"
                              >
                                配置凭据 ({credReqs.length})
                              </Button>
                            )}
                            <div className="ml-auto flex flex-wrap items-center gap-2">
                              {skillSlug && (isAdmin || !isSystem) && (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="link"
                                  onClick={() => {
                                    setRequestedBindingSkill({ slug: skillSlug, nonce: Date.now() })
                                    onSubTabChange("skills")
                                  }}
                                  className="h-auto p-0 text-2xs"
                                >
                                  挂载 Agent →
                                </Button>
                              )}
                              {isAdmin && accessBadge.access === "platform_admin" && onOpenAdminUsers && (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="link"
                                  onClick={onOpenAdminUsers}
                                  className="h-auto p-0 text-2xs"
                                >
                                  管理员角色 →
                                </Button>
                              )}
                              {isAdmin && accessBadge.access === "target_member" && onOpenAdminGrants && (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="link"
                                  onClick={() => onOpenAdminGrants({ nonce: Date.now() })}
                                  className="h-auto p-0 text-2xs"
                                >
                                  用户目标权限 →
                                </Button>
                              )}
                            </div>
                          </div>
                        )}
                      </CardContent>
                    </Card>
                  )
                })}
              </div>
            )}
          </PageSection>
        </TabsContent>

        <TabsContent value="skills" className="mt-4">
          <SkillRegistryPanel
            session={session}
            targets={targets}
            initialSlug={initialSkillSlug}
            initialTarget={initialSkillTarget}
            initialBindingRequest={requestedBindingSkill}
            embedded
            onOpenInspection={onOpenInspection}
            onSkillsChanged={onRefreshPlugins}
            onOpenAdminGrants={onOpenAdminGrants}
            onOpenAdminUsers={onOpenAdminUsers}
            onOpenCredentials={onOpenCredentials}
          />
        </TabsContent>

        <TabsContent value="mcp" className="mt-4">
          <MCPRegistryPanel
            session={session}
            targets={targets}
            embedded
          />
        </TabsContent>
      </Tabs>
    </div>
  )
}
