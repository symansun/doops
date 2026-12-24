"use client"

import {
  Badge,
  Button,
  DataTable,
  DataTableRowActions,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Select,
  StatusBanner,
  Textarea,
  type ColumnDef,
} from "./ui"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { Session } from "@/lib/client"
import {
  addSensitiveRules,
  addSensitiveWhitelist,
  deleteSensitiveRule,
  deleteSensitiveWhitelist,
  listInstances,
  listSensitiveFilter,
  listUsers,
  setGuardToggles,
  setSensitiveFilterEnabled,
  setSensitiveRuleEnabled,
  type AdminInstance,
  type AdminUser,
  type SensitiveFilterView,
  type SensitiveRule,
  type SensitiveWhitelistEntry,
} from "@/lib/admin"
import {
  SENSITIVE_SCOPE_OPTIONS,
  describeSensitiveFilterError,
  filterSensitiveRules,
  filterSensitiveWhitelist,
  guardRecommendationBadge,
  parseSensitiveRules,
  parseSensitiveWhitelist,
  sensitiveScopeLabel,
  sensitiveWhitelistLabel,
  type SensitiveFilterOp,
  type SensitiveScope,
  type SensitiveWhitelistKind,
} from "@/lib/sensitive-filter"
import { BanIcon, CheckIcon, PlusIcon, RefreshIcon, TrashIcon } from "./icons"

function fmtTime(v?: string): string {
  if (!v) return "—"
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  return d.toLocaleString()
}

// 敏感词与白名单：对应 Gateway /v1/admin/sensitive-filter，仅平台管理员可用。
// 提示词和原始命令共用一个过滤器；白名单按用户或目标整体放行。
export function SensitiveFilterPanel({ session }: { session: Session }) {
  const [view, setView] = useState<SensitiveFilterView>({ enabled: false, rules: [], whitelist: [] })
  const [users, setUsers] = useState<AdminUser[]>([])
  const [instances, setInstances] = useState<AdminInstance[]>([])
  const [loaded, setLoaded] = useState(false)
  const [loading, setLoading] = useState(false)
  const [failed, setFailed] = useState(false)
  const [blocked, setBlocked] = useState<{ message: string; kind: string } | null>(null)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  // 只采用最后一次列表请求的结果，避免慢的旧响应覆盖新数据。
  const seq = useRef(0)

  const [ruleText, setRuleText] = useState("")
  const [ruleScope, setRuleScope] = useState<SensitiveScope>("all")
  const [ruleQuery, setRuleQuery] = useState("")
  const [ruleScopeFilter, setRuleScopeFilter] = useState<"all" | SensitiveScope>("all")
  const [ruleStatusFilter, setRuleStatusFilter] = useState<"all" | "enabled" | "disabled">("all")
  const [selectedRuleIds, setSelectedRuleIds] = useState<string[]>([])
  const [batchRuleDeleteOpen, setBatchRuleDeleteOpen] = useState(false)
  const [whitelistQuery, setWhitelistQuery] = useState("")
  const [whitelistKindFilter, setWhitelistKindFilter] = useState<"all" | SensitiveWhitelistKind>("all")
  const [selectedWhitelistIds, setSelectedWhitelistIds] = useState<string[]>([])
  const [kind, setKind] = useState<SensitiveWhitelistKind>("user")
  const [userID, setUserID] = useState("")
  const [cluster, setCluster] = useState("")
  const [instance, setInstance] = useState("")

  const showError = useCallback((e: unknown, op: SensitiveFilterOp) => {
    const view = describeSensitiveFilterError(e, op)
    if (view.kind === "error") setError(view.message)
    else setBlocked({ message: view.message, kind: view.kind })
    return view
  }, [])

  const refresh = useCallback(async (): Promise<boolean> => {
    const id = ++seq.current
    try {
      const next = await listSensitiveFilter(session)
      if (id !== seq.current) return true
      setView(next)
      setLoaded(true)
      setFailed(false)
      setBlocked(null)
      return true
    } catch (e) {
      if (id === seq.current) {
        setFailed(true)
        showError(e, "load")
      }
      return false
    }
  }, [session, showError])

  const load = useCallback(async () => {
    setLoading(true)
    try {
      await refresh()
    } finally {
      if (seq.current) setLoading(false)
    }
    // 用户与实例列表用于白名单选择，失败不影响规则管理。
    listUsers(session).then(setUsers, () => setUsers([]))
    listInstances(session).then(setInstances, () => setInstances([]))
  }, [session, refresh])

  useEffect(() => {
    load()
  }, [load])

  async function run(op: SensitiveFilterOp, action: () => Promise<void>) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    setNotice("")
    try {
      await action()
    } catch (e) {
      const view = showError(e, op)
      if (view.reload) await refresh()
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function toggleGuard(ruleId: string, label: string, current: boolean) {
    await run("toggleFilter", async () => {
      await setGuardToggles(session, { [ruleId]: !current })
      setNotice((!current ? "已开启拦截：" : "已放行（关闭拦截）：") + label)
      await refresh()
    })
  }

  async function toggleFilter() {
    const next = !view.enabled
    await run("toggleFilter", async () => {
      const enabled = await setSensitiveFilterEnabled(session, next)
      setNotice(enabled
        ? "敏感词过滤已启用，新的提示词和命令会立即被检查"
        : "敏感词过滤已停用，规则将不再拦截任何请求")
      await refresh()
    })
  }

  async function addRules() {
    const parsed = parseSensitiveRules(ruleText, ruleScope)
    if (!parsed.ok) {
      setError(parsed.error)
      setNotice("")
      return
    }
    await run("addRules", async () => {
      const result = await addSensitiveRules(session, parsed.rules)
      const added = result.rules.length
      const skipped = result.skipped.length
      if (added === 0) setNotice("这些规则都已存在，没有新增")
      else if (skipped > 0) setNotice("已添加 " + added + " 条规则，跳过 " + skipped + " 条重复项")
      else setNotice("已添加 " + added + " 条规则")
      setRuleText("")
      await refresh()
    })
  }

  async function toggle(rule: SensitiveRule) {
    await run("toggleRule", async () => {
      await setSensitiveRuleEnabled(session, rule.id, !rule.enabled)
      setNotice((rule.enabled ? "已停用规则 " : "已启用规则 ") + rule.text)
      await refresh()
    })
  }

  async function removeRule(rule: SensitiveRule) {
    await run("deleteRule", async () => {
      await deleteSensitiveRule(session, rule.id)
      setNotice("已删除规则 " + rule.text)
      await refresh()
    })
  }

  async function addWhitelist() {
    const parsed = parseSensitiveWhitelist(kind, { userID, cluster, instance })
    if (!parsed.ok) {
      setError(parsed.error)
      setNotice("")
      return
    }
    await run("addWhitelist", async () => {
      const entry = await addSensitiveWhitelist(session, parsed.value)
      setNotice("已添加白名单：" + sensitiveWhitelistLabel(entry))
      if (kind === "user") setUserID("")
      else {
        setCluster("")
        setInstance("")
      }
      await refresh()
    })
  }

  async function removeWhitelist(entry: SensitiveWhitelistEntry) {
    await run("deleteWhitelist", async () => {
      await deleteSensitiveWhitelist(session, {
        kind: entry.kind,
        user_id: entry.user_id,
        cluster: entry.cluster,
        instance: entry.instance,
      })
      setNotice("已删除白名单：" + sensitiveWhitelistLabel(entry))
      await refresh()
    })
  }

  async function batchToggleRules(ids: string[], enabled: boolean) {
    if (ids.length === 0) return
    await run("toggleRule", async () => {
      let ok = 0
      const failedIds: string[] = []
      const failures: string[] = []
      for (const id of ids) {
        try {
          await setSensitiveRuleEnabled(session, id, enabled)
          ok++
        } catch (e) {
          failedIds.push(id)
          failures.push((e as Error).message)
        }
      }
      setSelectedRuleIds(failedIds)
      if (failures.length) setError(`批量${enabled ? "启用" : "停用"}部分失败（成功 ${ok}，失败 ${failures.length}）`)
      else setNotice(`已批量${enabled ? "启用" : "停用"} ${ok} 条规则`)
      await refresh()
    })
  }

  async function confirmBatchDeleteRules() {
    if (selectedRuleIds.length === 0) return
    await run("deleteRule", async () => {
      let ok = 0
      const failedIds: string[] = []
      for (const id of selectedRuleIds) {
        try {
          await deleteSensitiveRule(session, id)
          ok++
        } catch {
          failedIds.push(id)
        }
      }
      setBatchRuleDeleteOpen(false)
      setSelectedRuleIds(failedIds)
      if (failedIds.length) setError(`批量删除部分失败（成功 ${ok}，失败 ${failedIds.length}）`)
      else setNotice(`已批量删除 ${ok} 条规则`)
      await refresh()
    })
  }

  async function batchRemoveWhitelist(ids: string[]) {
    if (ids.length === 0) return
    await run("deleteWhitelist", async () => {
      const keyed = new Map(whitelist.map((entry, idx) => [`${entry.kind}:${entry.user_id || `${entry.cluster}/${entry.instance || "*"}`}:${idx}`, entry]))
      let ok = 0
      const failedIds: string[] = []
      for (const id of ids) {
        const entry = keyed.get(id)
        if (!entry) continue
        try {
          await deleteSensitiveWhitelist(session, {
            kind: entry.kind,
            user_id: entry.user_id,
            cluster: entry.cluster,
            instance: entry.instance,
          })
          ok++
        } catch {
          failedIds.push(id)
        }
      }
      setSelectedWhitelistIds(failedIds)
      if (failedIds.length) setError(`批量移除白名单部分失败（成功 ${ok}，失败 ${failedIds.length}）`)
      else setNotice(`已批量移除 ${ok} 条白名单`)
      await refresh()
    })
  }

  const rules = useMemo(() => {
    const base = filterSensitiveRules(view.rules, ruleQuery)
    return base.filter((r) => {
      if (ruleScopeFilter !== "all" && r.scope !== ruleScopeFilter) return false
      if (ruleStatusFilter === "enabled" && !r.enabled) return false
      if (ruleStatusFilter === "disabled" && r.enabled) return false
      return true
    })
  }, [ruleQuery, ruleScopeFilter, ruleStatusFilter, view.rules])

  const whitelist = useMemo(() => {
    const base = filterSensitiveWhitelist(view.whitelist, whitelistQuery)
    return base.filter((entry) => (whitelistKindFilter === "all" ? true : entry.kind === whitelistKindFilter))
  }, [view.whitelist, whitelistKindFilter, whitelistQuery])

  const ruleColumns = useMemo<ColumnDef<SensitiveRule, unknown>[]>(
    () => [
      { id: "text", accessorKey: "text", header: "敏感词", meta: { label: "敏感词", cellClassName: "font-mono text-xs" } },
      { id: "scope", accessorKey: "scope", header: "适用范围", meta: { label: "适用范围", cellClassName: "whitespace-nowrap" }, cell: ({ row }) => <Badge variant="outline">{sensitiveScopeLabel(row.original.scope)}</Badge> },
      { id: "enabled", accessorKey: "enabled", header: "状态", meta: { label: "状态", cellClassName: "whitespace-nowrap" }, cell: ({ row }) => <Badge variant={row.original.enabled ? "success" : "default"}>{row.original.enabled ? "已启用" : "已停用"}</Badge> },
      { id: "updated_at", header: "更新时间", meta: { label: "更新时间", cellClassName: "whitespace-nowrap text-xs text-muted-foreground" }, cell: ({ row }) => fmtTime(row.original.updated_at || row.original.created_at) },
      {
        id: "actions",
        header: "操作",
        enableSorting: false,
        meta: { align: "right", sticky: "right", hideable: false },
        cell: ({ row }) => {
          const rule = row.original
          return (
            <DataTableRowActions
              primary={[
                { key: "toggle", label: rule.enabled ? "停用" : "启用", variant: "ghost", disabled: busy, onClick: () => toggle(rule) },
                { key: "delete", label: "删除", variant: "danger-outline", disabled: busy, onClick: () => removeRule(rule) },
              ]}
            />
          )
        },
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [busy],
  )
  const clusters = useMemo(() => Array.from(new Set(instances.map((item) => item.cluster))).sort(), [instances])
  const instanceOptions = useMemo(
    () => instances.filter((item) => !cluster.trim() || item.cluster === cluster.trim()),
    [instances, cluster],
  )
  const enabledCount = view.rules.filter((rule) => rule.enabled).length
  const empty = loaded && !failed && view.rules.length === 0 && view.whitelist.length === 0

  if (blocked) {
    return (
      <div className="p-4">
        <StatusBanner tone={blocked.kind === "auth" ? "warning" : "error"}>{blocked.message}</StatusBanner>
      </div>
    )
  }

  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/50 px-4 py-3">
        <div>
          <h2 className="text-sm font-semibold text-foreground">敏感词</h2>
          <p className="text-xs text-muted-foreground">
            Gateway 在鉴权后统一检查用户提交的提示词、终端和 Shell 原始命令；命中即拦截，且不会把命中词回显给用户
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Badge variant={view.enabled ? "success" : "default"}>
            {view.enabled ? "过滤已开启" : "过滤已关闭"}
          </Badge>
          <Button
            onClick={() => toggleFilter()}
            disabled={!loaded || loading || busy}
            variant={view.enabled ? "default" : "primary"}
            size="sm"
          >
            {view.enabled ? <BanIcon className="size-4" /> : <CheckIcon className="size-4" />}
            {view.enabled ? "停用过滤" : "启用过滤"}
          </Button>
          <Button onClick={() => load()} disabled={loading || busy} variant="default" size="sm">
            <RefreshIcon className="size-4" />
            刷新
          </Button>
        </div>
      </div>

      <div className="space-y-4 p-4">
        {loaded && !failed && !view.enabled && (
          <StatusBanner tone="warning">
            敏感词过滤当前已关闭（默认状态）。规则和白名单会保留，但不会拦截任何提示词或命令；启用后对新的请求立即生效。
          </StatusBanner>
        )}

        <StatusBanner tone="info" compact>
          白名单按用户或 Agent 节点整体放行网关过滤；节点侧仍保留独立的安全命令拦截策略。
          Gateway 看不到目标侧 AI 助手内部的工具调用，两层规则互补而非替代。
        </StatusBanner>

        {error && <StatusBanner tone="error">{error}</StatusBanner>}
        {notice && <StatusBanner tone="success">{notice}</StatusBanner>}
        {failed && !error && <StatusBanner tone="error">敏感词配置加载失败，请稍后重试。</StatusBanner>}
        {loading && !loaded && <StatusBanner tone="info">正在加载敏感词配置…</StatusBanner>}

        {(view.guard_rules ?? []).length > 0 && (
          <section className="rounded-lg border bg-card">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
              <div>
                <h3 className="text-sm font-semibold">内置安全拦截策略（默认全部放行，按需开启）</h3>
                <p className="text-xs text-muted-foreground">
                  平台仅提供推荐建议，不强制写死拦截；开启后由 Gateway 对新提交的命令立即生效并记入审计。
                </p>
              </div>
              <Badge variant="outline">
                已开启 {(view.guard_rules ?? []).filter((r) => view.guard_toggles?.[r.id]).length}/{(view.guard_rules ?? []).length}
              </Badge>
            </div>
            <div className="divide-y divide-border/60">
              {(view.guard_rules ?? []).map((rule) => {
                const enabled = Boolean(view.guard_toggles?.[rule.id])
                const rec = guardRecommendationBadge(rule.recommendation)
                return (
                  <div key={rule.id} className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-medium text-foreground">{rule.label}</span>
                        <Badge variant={rec.variant}>{rec.label}</Badge>
                        <Badge variant={enabled ? "success" : "outline"}>{enabled ? "已开启拦截" : "已放行"}</Badge>
                      </div>
                      <p className="text-xs text-muted-foreground">{rule.description}</p>
                      {!enabled && rule.risk_note && (
                        <p className="text-xs text-warning">{rule.risk_note}</p>
                      )}
                    </div>
                    <Button
                      type="button"
                      size="sm"
                      variant={enabled ? "default" : "primary"}
                      disabled={!loaded || loading || busy}
                      onClick={() => void toggleGuard(rule.id, rule.label, enabled)}
                    >
                      {enabled ? "改为放行" : "开启拦截"}
                    </Button>
                  </div>
                )
              })}
            </div>
          </section>
        )}

        <section className="rounded-lg border bg-card">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
            <div>
              <h3 className="text-sm font-semibold">规则</h3>
              <p className="text-xs text-muted-foreground">
                共 {view.rules.length} 条，启用 {enabledCount} 条；{view.enabled ? "总开关已开启" : "总开关已关闭，规则暂不生效"}；匹配忽略大小写并折叠连续空白
              </p>
            </div>
            <Input
              value={ruleQuery}
              onChange={(e) => setRuleQuery(e.target.value)}
              placeholder="搜索敏感词"
              scale="sm"
              className="w-48"
              aria-label="搜索敏感词规则"
            />
          </div>

          <div className="flex flex-col gap-2 border-b px-4 py-3 md:flex-row md:items-start">
            <Textarea
              value={ruleText}
              onChange={(e) => setRuleText(e.target.value)}
              placeholder="每行一条，例如：rm -rf /"
              rows={3}
              className="min-h-20 flex-1 font-mono"
              aria-label="批量输入敏感词"
            />
            <div className="flex shrink-0 flex-col gap-2 md:w-56">
              <Select
                value={ruleScope}
                onChange={(e) => setRuleScope(e.target.value as SensitiveScope)}
                scale="sm"
                aria-label="规则适用范围"
              >
                {SENSITIVE_SCOPE_OPTIONS.map((item) => (
                  <option key={item.value} value={item.value}>{item.label}</option>
                ))}
              </Select>
              <Button onClick={() => addRules()} disabled={busy || !ruleText.trim()} variant="primary" size="sm">
                <PlusIcon className="size-4" />
                添加规则
              </Button>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2">
            <Select scale="sm" aria-label="按适用范围筛选" value={ruleScopeFilter} onChange={(e) => setRuleScopeFilter(e.target.value as "all" | SensitiveScope)} className="w-32">
              <option value="all">全部范围</option>
              {SENSITIVE_SCOPE_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>{opt.label}</option>
              ))}
            </Select>
            <Select scale="sm" aria-label="按规则状态筛选" value={ruleStatusFilter} onChange={(e) => setRuleStatusFilter(e.target.value as "all" | "enabled" | "disabled")} className="w-28">
              <option value="all">全部状态</option>
              <option value="enabled">已启用</option>
              <option value="disabled">已停用</option>
            </Select>
          </div>
          <div className="p-2">
            <DataTable
              bordered={false}
              density="compact"
              stickyHeader
              maxHeightClassName="max-h-96"
              columnToggle
              paginate={rules.length > 20}
              initialPageSize={20}
              data={rules}
              getRowId={(r) => r.id}
              selectedIds={selectedRuleIds}
              onSelectedIdsChange={setSelectedRuleIds}
              selectionUnit="条规则"
              empty={view.rules.length === 0 ? "还没有敏感词规则" : "没有匹配的规则"}
              exportCsv={{
                filename: "doops-sensitive-rules.csv",
                columns: [
                  { header: "敏感词", value: (r) => r.text },
                  { header: "适用范围", value: (r) => sensitiveScopeLabel(r.scope) },
                  { header: "状态", value: (r) => (r.enabled ? "已启用" : "已停用") },
                ],
              }}
              batchBar={({ selectedIds: ids }) => (
                <>
                  <Button size="sm" className="h-7 px-2 text-xs" disabled={busy} onClick={() => void batchToggleRules(ids, true)}>批量启用</Button>
                  <Button size="sm" className="h-7 px-2 text-xs" disabled={busy} onClick={() => void batchToggleRules(ids, false)}>批量停用</Button>
                  <Button size="sm" variant="danger-outline" className="h-7 px-2 text-xs" disabled={busy} onClick={() => setBatchRuleDeleteOpen(true)}>批量删除</Button>
                </>
              )}
              columns={ruleColumns}
            />
          </div>
        </section>

        <Dialog open={batchRuleDeleteOpen} onOpenChange={(open) => { if (!open && !busy) setBatchRuleDeleteOpen(false) }}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>确认批量删除敏感词规则？</DialogTitle>
              <DialogDescription>将删除所选 {selectedRuleIds.length} 条规则，操作立即生效且不可恢复。</DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button size="sm" disabled={busy} onClick={() => setBatchRuleDeleteOpen(false)}>取消</Button>
              <Button size="sm" variant="danger" disabled={busy} onClick={() => void confirmBatchDeleteRules()}>确认删除</Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        <section className="rounded-lg border bg-card">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-3">
            <div>
              <h3 className="text-sm font-semibold">白名单</h3>
              <p className="text-xs text-muted-foreground">命中的用户或目标跳过全部规则；实例留空表示该集群下所有 Agent</p>
            </div>
            <Input
              value={whitelistQuery}
              onChange={(e) => setWhitelistQuery(e.target.value)}
              placeholder="搜索用户或目标"
              scale="sm"
              className="w-48"
              aria-label="搜索白名单"
            />
          </div>

          <div className="grid gap-2 border-b px-4 py-3 md:grid-cols-[8rem_1fr_1fr_auto] md:items-end">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              类型
              <Select
                value={kind}
                onChange={(e) => {
                  setKind(e.target.value as SensitiveWhitelistKind)
                  setError("")
                }}
                scale="sm"
                aria-label="白名单类型"
              >
                <option value="user">用户</option>
                <option value="target">Agent 目标</option>
              </Select>
            </label>
            {kind === "user" ? (
              <label className="flex flex-col gap-1 text-xs text-muted-foreground md:col-span-2">
                用户
                <Select value={userID} onChange={(e) => setUserID(e.target.value)} scale="sm" aria-label="选择用户">
                  <option value="">{users.length === 0 ? "暂无可选用户" : "请选择用户"}</option>
                  {users.map((user) => (
                    <option key={user.id} value={user.id}>{user.name + "（" + user.id + "）"}</option>
                  ))}
                </Select>
              </label>
            ) : (
              <>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  集群
                  <Input
                    value={cluster}
                    onChange={(e) => setCluster(e.target.value)}
                    list="sensitive-cluster-options"
                    placeholder="例如 prod-cn"
                    scale="sm"
                    aria-label="集群"
                  />
                  <datalist id="sensitive-cluster-options">
                    {clusters.map((item) => <option key={item} value={item} />)}
                  </datalist>
                </label>
                <label className="flex flex-col gap-1 text-xs text-muted-foreground">
                  实例（可留空）
                  <Input
                    value={instance}
                    onChange={(e) => setInstance(e.target.value)}
                    list="sensitive-instance-options"
                    placeholder="留空表示整个集群"
                    scale="sm"
                    aria-label="实例"
                  />
                  <datalist id="sensitive-instance-options">
                    {instanceOptions.map((item) => <option key={item.cluster + "/" + item.instance} value={item.instance} />)}
                  </datalist>
                </label>
              </>
            )}
            <Button onClick={() => addWhitelist()} disabled={busy} variant="primary" size="sm" className="md:mb-0.5">
              <PlusIcon className="size-4" />
              添加白名单
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2">
            <Select scale="sm" aria-label="按白名单类型筛选" value={whitelistKindFilter} onChange={(e) => setWhitelistKindFilter(e.target.value as "all" | SensitiveWhitelistKind)} className="w-32">
              <option value="all">全部类型</option>
              <option value="user">用户</option>
              <option value="target">Agent 目标</option>
            </Select>
          </div>
          <div className="p-2">
            <DataTable
              bordered={false}
              density="compact"
              stickyHeader
              maxHeightClassName="max-h-96"
              columnToggle
              data={whitelist}
              getRowId={(entry, idx) => `${entry.kind}:${entry.user_id || `${entry.cluster}/${entry.instance || "*"}`}:${idx}`}
              selectedIds={selectedWhitelistIds}
              onSelectedIdsChange={setSelectedWhitelistIds}
              selectionUnit="条白名单"
              empty={view.whitelist.length === 0 ? "还没有白名单" : "没有匹配的白名单"}
              batchBar={({ selectedIds: ids }) => (
                <Button size="sm" variant="danger-outline" className="h-7 px-2 text-xs" disabled={busy} onClick={() => void batchRemoveWhitelist(ids)}>
                  批量移除
                </Button>
              )}
              columns={[
                { id: "kind", accessorKey: "kind", header: "类型", meta: { label: "类型", cellClassName: "whitespace-nowrap" }, cell: ({ row }) => <Badge variant={row.original.kind === "user" ? "primary" : "outline"}>{row.original.kind === "user" ? "用户" : "目标"}</Badge> },
                { id: "label", accessorFn: (entry) => sensitiveWhitelistLabel(entry), header: "对象", meta: { label: "对象", cellClassName: "text-xs" } },
                { id: "created_at", header: "创建时间", meta: { label: "创建时间", cellClassName: "whitespace-nowrap text-xs text-muted-foreground" }, cell: ({ row }) => fmtTime(row.original.created_at) },
                {
                  id: "actions",
                  header: "操作",
                  enableSorting: false,
                  meta: { align: "right", sticky: "right", hideable: false },
                  cell: ({ row }) => (
                    <DataTableRowActions
                      primary={[
                        { key: "delete", label: "删除", variant: "danger-outline", disabled: busy, onClick: () => removeWhitelist(row.original) },
                      ]}
                    />
                  ),
                },
              ]}
            />
          </div>
        </section>

        {empty && (
          <p className="text-xs text-muted-foreground">
            尚未配置任何规则或白名单。
          </p>
        )}
      </div>
    </div>
  )
}
