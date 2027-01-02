"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  createUser,
  deleteUser,
  listUsers,
  setUserAdmin,
  setUserDisabled,
  setUserPassword,
  type AdminUser,
} from "@/lib/admin/admin"
import { sortUsersForDisplay, summarizeUsers } from "@/lib/admin/admin-views"
import type { Session } from "@/lib/core/client"
import { ErrorBar, Toolbar, fmtTime } from "./admin-shared"
import { useAppDialog } from "../extensions/app-dialog"
import { BanIcon, CheckIcon, PlusIcon, TrashIcon } from "../shared/icons"
import {
  Badge,
  Button,
  Checkbox,
  DataTable,
  DataTableColumnHeader,
  DataTableRowActions,
  Input,
  Select,
  StatusBanner,
} from "../ui"

export function UsersView({
  session,
  onInspectGrants,
}: {
  session: Session
  onInspectGrants?: (userId: string, openCreate?: boolean) => void
}) {
  const [rows, setRows] = useState<AdminUser[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [createdHint, setCreatedHint] = useState<{ id?: string; name: string; isAdmin: boolean } | null>(null)
  const [showCreate, setShowCreate] = useState(false)
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const [admin, setAdmin] = useState(false)
  const [busy, setBusy] = useState(false)
  const [busyUserId, setBusyUserId] = useState("")
  const [busyAction, setBusyAction] = useState<"" | "toggle" | "role" | "delete">("")
  const [userQuery, setUserQuery] = useState("")
  const [userFilter, setUserFilter] = useState<"all" | "active" | "disabled" | "admin">("all")
  const [selectedUserIds, setSelectedUserIds] = useState<string[]>([])
  const [batchUserBusy, setBatchUserBusy] = useState(false)
  const actionRef = useRef(false)
  const { prompt, confirm, dialog } = useAppDialog()

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      setRows(await listUsers(session))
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
    const createdName = name.trim()
    const createdAdmin = admin
    if (!createdName || !password.trim()) return
    setBusy(true)
    setError("")
    try {
      await createUser(session, { name: createdName, password, admin: createdAdmin })
      setName("")
      setPassword("")
      setAdmin(false)
      setShowCreate(false)
      const nextUsers = await listUsers(session)
      setRows(nextUsers)
      const matched = nextUsers.find((u) => u.name === createdName)
      setCreatedHint({ id: matched?.id, name: createdName, isAdmin: createdAdmin })
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function toggleDisabled(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    setBusyUserId(u.id)
    setBusyAction("toggle")
    setError("")
    try {
      await setUserDisabled(session, { user_id: u.id, disabled: !u.disabled })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function toggleAdminRole(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    try {
      const nextAdmin = !u.is_admin
      const ok = await confirm({
        title: nextAdmin ? "授予平台管理员角色" : "取消平台管理员角色",
        message: nextAdmin
          ? `确定将用户「${u.name}」设为平台管理员吗？该用户将获得平台管理、用户授权、全局审计以及安全中心/CMDB/安全类插件等 platform_admin 能力。`
          : `确定取消用户「${u.name}」的平台管理员角色吗？取消后将不再访问安全中心等 platform_admin 能力，仅保留其显式授权的 Agent 目标访问权。`,
        confirmLabel: nextAdmin ? "确认授予" : "确认取消",
        danger: !nextAdmin,
      })
      if (!ok) return
      setBusyUserId(u.id)
      setBusyAction("role")
      setError("")
      await setUserAdmin(session, { user_id: u.id, is_admin: nextAdmin })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function removeUser(u: AdminUser) {
    if (actionRef.current) return
    actionRef.current = true
    try {
      const ok = await confirm({
        title: "删除用户",
        message: `确定永久删除用户「${u.name}」吗？该用户的令牌与目标授权将一并清理，历史审计记录会保留；若该用户仍持有未吊销凭据或关联资源，删除会被拒绝。`,
        confirmLabel: "确认删除",
        danger: true,
      })
      if (!ok) return
      setBusyUserId(u.id)
      setBusyAction("delete")
      setError("")
      await deleteUser(session, { user_id: u.id })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
      setBusyUserId("")
      setBusyAction("")
    }
  }

  async function resetPassword(u: AdminUser) {
    if (actionRef.current) return
    const pw = await prompt({
      title: "设置新密码",
      message: `为用户「${u.name}」设置新密码。`,
      label: "新密码",
      inputType: "password",
      confirmLabel: "保存",
    })
    if (!pw || actionRef.current) return
    actionRef.current = true
    setError("")
    try {
      await setUserPassword(session, { user_id: u.id, password: pw })
      await load()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      actionRef.current = false
    }
  }

  const userSummary = useMemo(() => summarizeUsers(rows), [rows])
  // 已停用用户排到最后并淡化显示。
  const displayRows = useMemo(() => {
    const q = userQuery.trim().toLowerCase()
    return sortUsersForDisplay(rows).filter((u) => {
      if (userFilter === "active" && u.disabled) return false
      if (userFilter === "disabled" && !u.disabled) return false
      if (userFilter === "admin" && !u.is_admin) return false
      if (q && !`${u.name} ${u.id}`.toLowerCase().includes(q)) return false
      return true
    })
  }, [rows, userQuery, userFilter])

  async function batchSetUsersDisabled(ids: string[], disabled: boolean) {
    if (batchUserBusy || !ids.length) return
    setBatchUserBusy(true)
    setError("")
    let ok = 0
    let skipped = 0
    const failed: string[] = []
    try {
      for (const id of ids) {
        const u = rows.find((item) => item.id === id)
        if (!u || Boolean(u.disabled) === disabled) { skipped++; continue }
        const isSelf = Boolean((session.userId && session.userId === u.id) || (!session.userId && session.username && session.username === u.name))
        if (disabled && isSelf) { skipped++; continue }
        try {
          await setUserDisabled(session, { user_id: u.id, disabled })
          ok++
        } catch (e) {
          failed.push(`${u.name}: ${(e as Error).message}`)
        }
      }
      setSelectedUserIds([])
      await load()
      if (failed.length) {
        setError(`已处理 ${ok} 人${skipped ? `（跳过 ${skipped} 人）` : ""}，失败 ${failed.length} 人：${failed.slice(0, 3).join("；")}`)
      }
    } finally {
      setBatchUserBusy(false)
    }
  }

  return (
    <div>
      <Toolbar
        title={`用户（共 ${userSummary.total} · admin ${userSummary.admins}${userSummary.disabled ? ` · 已停用 ${userSummary.disabled}` : ""}）`}
        onRefresh={load}
        loading={loading}
      >
        <Select
          scale="sm"
          aria-label="筛选用户状态"
          value={userFilter}
          onChange={(e) => setUserFilter(e.target.value as "all" | "active" | "disabled" | "admin")}
          className="w-32 text-xs"
        >
          <option value="all">全部用户</option>
          <option value="active">正常</option>
          <option value="disabled">已停用</option>
          <option value="admin">管理员</option>
        </Select>
        <Input
          type="search"
          scale="sm"
          aria-label="搜索用户"
          placeholder="搜索用户名"
          value={userQuery}
          onChange={(e) => setUserQuery(e.target.value)}
          className="w-40"
        />
        <Button
          onClick={() => setShowCreate((v) => !v)}
          variant="primary" size="sm"
        >
          <PlusIcon width={14} height={14} /> 新建用户
        </Button>
      </Toolbar>
      <ErrorBar msg={error} />
      {createdHint && (
        <StatusBanner
          tone="success"
          compact
          className="mx-4 mt-3 flex flex-wrap items-center justify-between gap-2"
        >
          <span className="text-xs">
            {createdHint.isAdmin
              ? `已创建平台管理员「${createdHint.name}」，已具备平台管理与安全中心等 platform_admin 能力；如需在具体目标执行运维，可补充目标授权。`
              : `已创建普通用户「${createdHint.name}」，请为其授予目标 Agent 权限以开启日常运维、目标插件与已绑凭据引用。`}
          </span>
          <div className="flex items-center gap-1.5">
            {createdHint.id && onInspectGrants && (
              <Button
                type="button"
                size="sm"
                variant="primary"
                onClick={() => {
                  const uid = createdHint.id!
                  setCreatedHint(null)
                  onInspectGrants(uid, true)
                }}
              >
                立即授予目标权限
              </Button>
            )}
            <Button type="button" size="sm" variant="ghost" onClick={() => setCreatedHint(null)}>
              关闭
            </Button>
          </div>
        </StatusBanner>
      )}

      {showCreate && (
        <div className="mx-4 mt-3 flex flex-wrap items-end gap-3 rounded-lg border bg-muted/40 p-3">
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            用户名
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              className="w-40"
              placeholder="ops-wang"
            />
          </label>
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            初始密码
            <Input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="w-40"
              placeholder="••••••••"
            />
          </label>
          <label className="flex items-center gap-1.5 py-2 text-xs text-foreground">
            <Checkbox checked={admin} onChange={(e) => setAdmin(e.target.checked)} />
            授予 admin
          </label>
          <Button
            onClick={submit}
            disabled={busy || !name.trim() || !password.trim()}
            variant="primary" size="sm"
          >
            {busy ? "创建中…" : "创建"}
          </Button>
        </div>
      )}

      <div className="p-4">
        <DataTable<AdminUser, unknown>
          density="compact"
          paginate
          initialPageSize={20}
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-18rem)]"
          columnToggle
          data={displayRows}
          getRowId={(u) => u.id}
          selectedIds={selectedUserIds}
          onSelectedIdsChange={setSelectedUserIds}
          selectionUnit="名用户"
          exportCsv={{
            filename: "doops-users.csv",
            columns: [
              { header: "用户名", value: (u) => u.name },
              { header: "角色", value: (u) => (u.is_admin ? "管理员" : "普通用户") },
              { header: "状态", value: (u) => (u.disabled ? "已停用" : "正常") },
              { header: "创建时间", value: (u) => u.created_at ?? "" },
            ],
          }}
          batchBar={({ selectedIds: ids }) => (
            <>
              <Button size="sm" className="h-7 px-2 text-xs" disabled={batchUserBusy} onClick={() => void batchSetUsersDisabled(ids, false)}>
                批量启用
              </Button>
              <Button size="sm" variant="danger" className="h-7 px-2 text-xs" disabled={batchUserBusy} onClick={() => void batchSetUsersDisabled(ids, true)}>
                批量停用
              </Button>
            </>
          )}
          rowClassName={(u) => (u.disabled ? "opacity-50" : undefined)}
          empty={loading ? "加载中…" : "暂无用户"}
          columns={[
            {
              id: "name",
              accessorKey: "name",
              header: ({ column }) => <DataTableColumnHeader column={column} title="用户名" />,
              meta: { cellClassName: "font-medium text-foreground whitespace-nowrap" },
              cell: ({ row }) => {
                const u = row.original
                const isSelf = Boolean(
                  (session.userId && session.userId === u.id) ||
                    (!session.userId && session.username && session.username === u.name),
                )
                return (
                  <span className="inline-flex items-center gap-1.5">
                    <span>{u.name}</span>
                    {isSelf && <Badge variant="outline">当前账号</Badge>}
                  </span>
                )
              },
            },
            {
              id: "role",
              accessorFn: (u) => (u.is_admin ? 1 : 0),
              header: "角色",
              meta: { cellClassName: "whitespace-nowrap" },
              cell: ({ row }) =>
                row.original.is_admin ? (
                  <Badge variant="primary">admin</Badge>
                ) : (
                  <span className="text-xs text-muted-foreground">user</span>
                ),
            },
            {
              id: "grants",
              accessorKey: "grant_count",
              header: ({ column }) => <DataTableColumnHeader column={column} title="授权数" />,
              meta: { cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
              cell: ({ row }) => {
                const u = row.original
                return onInspectGrants ? (
                  <button
                    type="button"
                    onClick={() => onInspectGrants(u.id)}
                    className="font-mono text-primary underline-offset-4 hover:underline"
                    title={`查看「${u.name}」的授权明细`}
                  >
                    {u.grant_count}
                  </button>
                ) : (
                  u.grant_count
                )
              },
            },
            {
              id: "disabled",
              accessorFn: (u) => (u.disabled ? 0 : 1),
              header: "状态",
              meta: { cellClassName: "whitespace-nowrap" },
              cell: ({ row }) => (
                <Badge variant={row.original.disabled ? "danger" : "success"}>
                  {row.original.disabled ? "已停用" : "正常"}
                </Badge>
              ),
            },
            {
              id: "created_at",
              accessorKey: "created_at",
              header: ({ column }) => <DataTableColumnHeader column={column} title="创建时间" />,
              meta: { cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
              cell: ({ row }) => fmtTime(row.original.created_at),
            },
            {
              id: "actions",
              header: "操作",
              enableSorting: false,
              meta: { align: "right", sticky: "right" },
              cell: ({ row }) => {
                const u = row.original
                const isSelf = Boolean(
                  (session.userId && session.userId === u.id) ||
                    (!session.userId && session.username && session.username === u.name),
                )
                const isLastActiveAdmin = u.is_admin && !u.disabled && userSummary.admins <= 1
                const disableBlocked = !u.disabled && (isSelf || isLastActiveAdmin)
                const demoteBlocked = u.is_admin && (isSelf || isLastActiveAdmin)
                const deleteBlocked = isSelf || isLastActiveAdmin
                const rowToggling = busyUserId === u.id && busyAction === "toggle"
                const rowRoleBusy = busyUserId === u.id && busyAction === "role"
                const rowDeleting = busyUserId === u.id && busyAction === "delete"
                return (
                  <DataTableRowActions
                    primary={[
                      ...(onInspectGrants
                        ? [
                            {
                              key: "grants",
                              label: "目标授权",
                              variant: "outline" as const,
                              disabled: !!busyUserId,
                              onClick: () => onInspectGrants(u.id, false),
                            },
                          ]
                        : []),
                      {
                        key: "password",
                        label: "改密码",
                        disabled: !!busyUserId,
                        onClick: () => resetPassword(u),
                      },
                    ]}
                    items={[
                      {
                        key: "role",
                        label: rowRoleBusy ? "处理中…" : u.is_admin ? "撤管理员" : "设管理员",
                        disabled: !!busyUserId || demoteBlocked,
                        title:
                          u.is_admin && isSelf
                            ? "不能取消当前登录账号的管理员角色"
                            : u.is_admin && isLastActiveAdmin
                              ? "不能取消最后一位活跃管理员的角色"
                              : undefined,
                        onClick: () => toggleAdminRole(u),
                      },
                      {
                        key: "toggle",
                        label: rowToggling ? "处理中…" : u.disabled ? "启用" : "停用",
                        disabled: !!busyUserId || disableBlocked,
                        destructive: !u.disabled,
                        icon: u.disabled ? <CheckIcon width={12} height={12} /> : <BanIcon width={12} height={12} />,
                        title:
                          !u.disabled && isSelf
                            ? "不能停用当前登录账号"
                            : !u.disabled && isLastActiveAdmin
                              ? "不能停用最后一位活跃管理员"
                              : undefined,
                        onClick: () => toggleDisabled(u),
                      },
                      {
                        key: "delete",
                        label: rowDeleting ? "处理中…" : "删除",
                        destructive: true,
                        separatorBefore: true,
                        disabled: !!busyUserId || deleteBlocked,
                        icon: <TrashIcon width={12} height={12} />,
                        title: isSelf
                          ? "不能删除当前登录账号"
                          : isLastActiveAdmin
                            ? "不能删除最后一位活跃管理员"
                            : undefined,
                        onClick: () => removeUser(u),
                      },
                    ]}
                  />
                )
              },
            },
          ]}
        />
      </div>
      {dialog}
    </div>
  )
}
