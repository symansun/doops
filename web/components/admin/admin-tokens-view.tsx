"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  createToken,
  listTokens,
  listUsers,
  revokeToken,
  type AdminToken,
  type AdminUser,
} from "@/lib/admin/admin"
import {
  TOKEN_STATE_LABELS,
  gatewayTime,
  groupTokensByUser,
  isTokenGroupCollapsed,
  type TokenState,
} from "@/lib/admin/admin-views"
import type { Session } from "@/lib/core/client"
import { formatDate } from "@/lib/core/format"
import { ErrorBar, Toolbar, fmtTime } from "./admin-shared"
import { BanIcon, CopyIcon, PlusIcon } from "../shared/icons"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  DataTableRowActions,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  SegmentedControl,
  Select,
  type ColumnDef,
} from "../ui"

const TOKEN_EXPIRES_OPTIONS = [
  { value: "", label: "永不过期" },
  { value: "24h", label: "24 小时" },
  { value: "168h", label: "7 天" },
  { value: "720h", label: "30 天" },
  { value: "2160h", label: "90 天" },
] as const

export function TokensView({ session }: { session: Session }) {
  const [rows, setRows] = useState<AdminToken[]>([])
  const [users, setUsers] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [showCreate, setShowCreate] = useState(false)
  const [userName, setUserName] = useState("")
  const [name, setName] = useState("")
  const [expires, setExpires] = useState("720h")
  const [query, setQuery] = useState("")
  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  const [created, setCreated] = useState("")
  const [viewMode, setViewMode] = useState<"flat" | "grouped">("flat")
  const [stateFilter, setStateFilter] = useState<"all" | "active" | "expiring" | "expired" | "revoked">("all")
  const [userFilter, setUserFilter] = useState("")
  const [selectedTokenIds, setSelectedTokenIds] = useState<string[]>([])
  const [batchRevokeOpen, setBatchRevokeOpen] = useState(false)
  const [batchNotice, setBatchNotice] = useState("")
  const [now, setNow] = useState(() => Date.now())
  const [toggled, setToggled] = useState<ReadonlySet<string>>(() => new Set())

  const classifyState = useCallback((t: AdminToken): TokenState => {
    if (t.revoked) return "revoked"
    const u = users.find((x) => x.id === t.user_id || x.name === t.user_name)
    if (!u && t.user_id) return "user_missing"
    if (u?.disabled) return "user_disabled"
    const exp = gatewayTime(t.expires_at)
    if (exp !== null && exp <= now) return "expired"
    return "active"
  }, [now, users])

  const allTokenItems = useMemo(() => {
    const q = query.trim().toLowerCase()
    const sevenDaysMs = 7 * 24 * 3600 * 1000
    return rows
      .map((token) => ({
        token,
        state: classifyState(token),
        userName: token.user_name || users.find((u) => u.id === token.user_id)?.name || "未知用户",
      }))
      .filter((item) => {
        if (userFilter && item.userName !== userFilter) return false
        if (stateFilter === "active" && item.state !== "active") return false
        if (stateFilter === "revoked" && item.state !== "revoked") return false
        if (stateFilter === "expired" && item.state !== "expired") return false
        if (stateFilter === "expiring") {
          const exp = gatewayTime(item.token.expires_at)
          if (item.state !== "active" || exp === null || exp - now > sevenDaysMs) return false
        }
        if (q && !`${item.userName} ${item.token.name ?? ""} ${item.token.prefix ?? ""} ${item.token.last_used_ip ?? ""}`.toLowerCase().includes(q)) {
          return false
        }
        return true
      })
  }, [classifyState, now, query, rows, stateFilter, userFilter, users])

  const filteredRows = useMemo(() => allTokenItems.map((i) => i.token), [allTokenItems])

  const groups = useMemo(
    () => groupTokensByUser(filteredRows, users, { now, showRevoked: stateFilter === "all" || stateFilter === "revoked" }),
    [filteredRows, users, now, stateFilter],
  )
  const revokedTotal = rows.filter((t) => t.revoked).length
  const tokenUserOptions = useMemo(
    () => [...new Set(rows.map((t) => t.user_name || users.find((u) => u.id === t.user_id)?.name || "").filter(Boolean))].sort(),
    [rows, users],
  )

  function toggleGroup(key: string) {
    setToggled((current) => {
      const next = new Set(current)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      const [t, u] = await Promise.all([listTokens(session), listUsers(session)])
      setRows(t)
      setUsers(u)
      setNow(Date.now())
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    load()
  }, [load])

  async function submit() {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    setCreated("")
    try {
      const res = await createToken(session, {
        user: userName,
        name: name.trim() || undefined,
        expires: expires || undefined,
      })
      setCreated(res.token)
      setName("")
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function revoke(id: string) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError("")
    setBatchNotice("")
    try {
      await revokeToken(session, id)
      setSelectedTokenIds((prev) => prev.filter((x) => x !== id))
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function confirmBatchRevoke() {
    if (busyRef.current || selectedTokenIds.length === 0) return
    const eligibleIds = selectedTokenIds.filter((id) => {
      if (id === session.tokenId) return false
      const found = rows.find((r) => r.id === id)
      return found && !found.revoked
    })
    if (eligibleIds.length === 0) {
      setBatchRevokeOpen(false)
      setSelectedTokenIds([])
      return
    }
    busyRef.current = true
    setBusy(true)
    setError("")
    setBatchNotice("")
    let ok = 0
    const failedIds: string[] = []
    const failures: string[] = []
    for (const id of eligibleIds) {
      try {
        await revokeToken(session, id)
        ok++
      } catch (e) {
        failedIds.push(id)
        const tok = rows.find((r) => r.id === id)
        failures.push(`${tok?.prefix ?? id}…：${(e as Error).message}`)
      }
    }
    setBatchRevokeOpen(false)
    setSelectedTokenIds(failedIds)
    if (failures.length > 0) {
      setError(`批量撤销部分失败（成功 ${ok}，失败 ${failures.length}）：${failures.join("；")}`)
    } else {
      setBatchNotice(`已撤销 ${ok} 个令牌（已自动跳过当前登录令牌与已撤销令牌）。`)
    }
    try {
      await load()
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  const tokenColumns = useMemo<ColumnDef<{ token: AdminToken; state: TokenState; userName?: string }, unknown>[]>(
    () => {
      type TokenRow = { token: AdminToken; state: TokenState; userName?: string }
      const cols: ColumnDef<TokenRow, unknown>[] = []
      if (viewMode === "flat") {
        cols.push({
          id: "userName",
          accessorFn: (row) => row.userName || row.token.user_name || "",
          header: ({ column }) => <DataTableColumnHeader column={column} title="用户" />,
          meta: { label: "用户", cellClassName: "text-xs font-medium text-foreground whitespace-nowrap" },
        })
      }
      cols.push(
        {
          id: "name",
          accessorFn: ({ token }) => token.name || "",
          header: "备注名",
          meta: { label: "备注名", cellClassName: "text-xs text-foreground whitespace-nowrap" },
          cell: ({ row }) => {
            const { token: t } = row.original
            return (
              <>
                {t.name || "—"}
                {t.id === session.tokenId && (
                  <Badge variant="primary" className="ml-1.5">当前登录</Badge>
                )}
              </>
            )
          },
        },
        {
          id: "prefix",
          header: "前缀",
          meta: { label: "前缀", cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
          cell: ({ row }) => `${row.original.token.prefix}…`,
        },
        {
          id: "state",
          accessorKey: "state",
          header: "状态",
          meta: { label: "状态", cellClassName: "whitespace-nowrap" },
          cell: ({ row }) => (
            <span className={`whitespace-nowrap text-xs ${TOKEN_STATE_TONE[row.original.state]}`}>
              {TOKEN_STATE_LABELS[row.original.state]}
            </span>
          ),
        },
        {
          id: "created_at",
          accessorFn: ({ token }) => token.created_at || "",
          header: ({ column }) => <DataTableColumnHeader column={column} title="创建时间" />,
          meta: { label: "创建时间", cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
          cell: ({ row }) => {
            const raw = row.original.token.created_at
            return <span title={fmtTime(raw)}>{formatDate(raw)}</span>
          },
        },
        {
          id: "last_used_at",
          header: "最近使用",
          meta: { label: "最近使用", cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
          cell: ({ row }) => {
            const { token: t } = row.original
            if (gatewayTime(t.last_used_at) === null && !t.last_used_ip) return "未使用"
            return (
              <span title={t.last_used_ip || undefined}>
                {gatewayTime(t.last_used_at) === null ? "—" : fmtTime(t.last_used_at)}
              </span>
            )
          },
        },
        {
          id: "last_used_ip",
          accessorFn: ({ token }) => token.last_used_ip || "",
          header: "最近 IP",
          meta: { label: "最近 IP", defaultHidden: true, cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
          cell: ({ row }) => row.original.token.last_used_ip || "—",
        },
        {
          id: "expires_at",
          header: "过期时间",
          meta: { label: "过期时间", cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
          cell: ({ row }) => {
            const { token: t } = row.original
            if (gatewayTime(t.expires_at) === null) return "不过期"
            return <span title={fmtTime(t.expires_at)}>{formatDate(t.expires_at)}</span>
          },
        },
        {
          id: "actions",
          header: "操作",
          enableSorting: false,
          meta: { align: "right", sticky: "right", hideable: false },
          cell: ({ row }) => {
            const { token: t } = row.original
            if (t.revoked) return null
            return (
              <DataTableRowActions
                primary={[
                  {
                    key: "revoke",
                    label: "撤销",
                    variant: "danger-outline",
                    disabled: busy || t.id === session.tokenId,
                    title: t.id === session.tokenId ? "当前登录令牌不可撤销" : undefined,
                    icon: <BanIcon width={12} height={12} />,
                    onClick: () => revoke(t.id),
                  },
                ]}
              />
            )
          },
        },
      )
      return cols
    },
    [busy, session.tokenId, viewMode],
  )

  return (
    <div>
      <Toolbar
        title="令牌"
        desc={`用户访问令牌 · 共 ${rows.length} 个（已撤销 ${revokedTotal} 个）`}
        onRefresh={load}
        loading={loading}
      >
        <SegmentedControl
          ariaLabel="令牌视图模式"
          value={viewMode}
          onChange={(v) => {
            setViewMode(v)
            setSelectedTokenIds([])
          }}
          options={[
            { value: "flat" as const, label: "全部平铺" },
            { value: "grouped" as const, label: "按用户分组" },
          ]}
        />
        <Select
          scale="sm"
          aria-label="按令牌状态筛选"
          value={stateFilter}
          onChange={(e) => setStateFilter(e.target.value as typeof stateFilter)}
          className="w-32 text-xs"
        >
          <option value="all">全部状态</option>
          <option value="active">可用</option>
          <option value="expiring">即将过期 (≤7天)</option>
          <option value="expired">已过期</option>
          <option value="revoked">已撤销 ({revokedTotal})</option>
        </Select>
        <Select
          scale="sm"
          aria-label="按用户筛选"
          value={userFilter}
          onChange={(e) => setUserFilter(e.target.value)}
          className="w-36 text-xs"
        >
          <option value="">全部用户</option>
          {tokenUserOptions.map((u) => (
            <option key={u} value={u}>{u}</option>
          ))}
        </Select>
        <Input
          type="search"
          scale="sm"
          aria-label="搜索令牌"
          placeholder="搜索用户、备注或前缀"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          className="w-44"
        />
        <Button
          onClick={() => {
            setShowCreate((v) => !v)
            setCreated("")
          }}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 签发令牌
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />
      {batchNotice && (
        <div className="mx-4 mt-3 rounded-md border border-border bg-muted/40 px-3 py-2 text-xs text-foreground">
          {batchNotice}
        </div>
      )}

      {showCreate && (
        <div className="mx-4 mt-3 flex flex-col gap-3 rounded-lg border bg-muted/40 p-3">
          <div className="flex flex-wrap items-end gap-3">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              所属用户
              <Select value={userName} onChange={(e) => setUserName(e.target.value)} className="w-40">
                <option value="">选择用户…</option>
                {users.map((u) => (
                  <option key={u.id} value={u.name}>
                    {u.name}
                  </option>
                ))}
              </Select>
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              备注名
              <Input value={name} onChange={(e) => setName(e.target.value)} className="w-36" placeholder="可选" />
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              有效期
              <Select aria-label="令牌有效期" value={expires} onChange={(e) => setExpires(e.target.value)} className="w-32">
                {TOKEN_EXPIRES_OPTIONS.map((opt) => (
                  <option key={opt.value || "never"} value={opt.value}>{opt.label}</option>
                ))}
              </Select>
            </label>
            <Button
              onClick={submit}
              disabled={busy || !userName}
              variant="primary" size="sm"
            >
              {busy ? "签发中…" : "签发"}
            </Button>
          </div>
          {created && (
            <div className="flex items-center gap-2 rounded-md bg-success/10 p-2.5">
              <span className="text-xs text-muted-foreground">请立即复制（仅显示一次）：</span>
              <code className="flex-1 truncate font-mono text-xs text-foreground">{created}</code>
              <Button
                onClick={() => navigator.clipboard?.writeText(created)}
                size="sm"
              >
                <CopyIcon width={12} height={12} /> 复制
              </Button>
            </div>
          )}
        </div>
      )}

      <div className="space-y-3 p-4">
        {viewMode === "flat" ? (
          allTokenItems.length > 0 ? (
            <DataTable
              density="compact"
              paginate
              initialPageSize={20}
              stickyHeader
              maxHeightClassName="max-h-[calc(100dvh-18rem)]"
              columnToggle
              data={allTokenItems}
              getRowId={({ token }) => token.id}
              selectedIds={selectedTokenIds}
              onSelectedIdsChange={setSelectedTokenIds}
              isRowSelectable={({ token, state }) => state !== "revoked" && token.id !== session.tokenId}
              selectionUnit="个令牌"
              rowClassName={({ state }) => (state === "active" ? undefined : "opacity-70")}
              exportCsv={{
                filename: "doops-tokens.csv",
                columns: [
                  { header: "用户", value: (r) => r.userName },
                  { header: "备注名", value: (r) => r.token.name || "" },
                  { header: "前缀(脱敏)", value: (r) => `${r.token.prefix}…` },
                  { header: "状态", value: (r) => TOKEN_STATE_LABELS[r.state] },
                  { header: "创建时间", value: (r) => r.token.created_at || "" },
                  { header: "最近使用", value: (r) => r.token.last_used_at || "" },
                  { header: "过期时间", value: (r) => r.token.expires_at || "不过期" },
                ],
              }}
              toolbarMeta={
                <span>
                  匹配 <strong className="font-mono text-foreground">{allTokenItems.length}</strong> / {rows.length} 个令牌（仅导出脱敏前缀，不含明文）
                </span>
              }
              batchBar={() => (
                <Button
                  size="sm"
                  variant="danger-outline"
                  className="h-7 px-2 text-xs"
                  disabled={busy}
                  onClick={() => setBatchRevokeOpen(true)}
                >
                  批量撤销
                </Button>
              )}
              columns={tokenColumns}
            />
          ) : !loading ? (
            <EmptyState title={rows.length ? "当前筛选条件下没有匹配的令牌" : "暂无令牌"} />
          ) : null
        ) : groups.length > 0 ? (
          groups.map((group) => {
            const collapsed = isTokenGroupCollapsed(group, toggled)
            return (
              <section key={group.key || "unknown"} className="space-y-1.5">
                <button
                  type="button"
                  aria-expanded={!collapsed}
                  onClick={() => toggleGroup(group.key)}
                  className={`flex w-full items-center gap-2 rounded-md bg-muted/40 px-3 py-2 text-left text-xs transition-colors hover:bg-muted/60 ${group.userDisabled ? "opacity-60" : ""}`}
                >
                  <span aria-hidden className="text-muted-foreground">{collapsed ? "▸" : "▾"}</span>
                  <span className="font-medium text-foreground">{group.userName}</span>
                  {group.userDisabled && <span className="text-warning">用户已停用</span>}
                  <span className="text-muted-foreground">
                    令牌 {group.total} 个 · 可用 {group.usable}
                    {group.revoked > 0 ? ` · 已撤销 ${group.revoked}` : ""}
                  </span>
                </button>
                {!collapsed && (
                  <DataTable
                    density="compact"
                    data={group.rows}
                    getRowId={({ token }) => token.id}
                    selectedIds={selectedTokenIds}
                    onSelectedIdsChange={setSelectedTokenIds}
                    isRowSelectable={({ token, state }) => state !== "revoked" && token.id !== session.tokenId}
                    selectionUnit="个令牌"
                    rowClassName={({ state }) => (state === "active" ? undefined : "opacity-70")}
                    batchBar={() => (
                      <Button
                        size="sm"
                        variant="danger-outline"
                        className="h-7 px-2 text-xs"
                        disabled={busy}
                        onClick={() => setBatchRevokeOpen(true)}
                      >
                        批量撤销
                      </Button>
                    )}
                    columns={tokenColumns}
                  />
                )}
              </section>
            )
          })
        ) : !loading ? (
          <EmptyState
            title={rows.length ? "当前筛选条件下没有匹配的令牌" : "暂无令牌"}
          />
        ) : null}
      </div>
      <Dialog open={batchRevokeOpen} onOpenChange={(open) => { if (!open && !busy) setBatchRevokeOpen(false) }}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>确认批量撤销令牌？</DialogTitle>
            <DialogDescription>
              将立即撤销所选 <strong>{selectedTokenIds.filter((id) => id !== session.tokenId).length}</strong> 个令牌，撤销后立即失效且不可恢复（当前登录令牌已自动排除）。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button size="sm" disabled={busy} onClick={() => setBatchRevokeOpen(false)}>取消</Button>
            <Button size="sm" variant="danger" disabled={busy} onClick={() => void confirmBatchRevoke()}>
              {busy ? "撤销中…" : "确认撤销"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

const TOKEN_STATE_TONE: Record<TokenState, string> = {
  active: "text-success",
  revoked: "text-destructive",
  user_disabled: "text-warning",
  user_missing: "text-warning",
  expired: "text-muted-foreground",
}
