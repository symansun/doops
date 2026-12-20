"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { Session } from "@/lib/client"
import {
  fetchAdminModelPolicy,
  listInstances,
  setPlatformSharedModel,
  setTargetModelPolicy,
  type AdminInstance,
  type PlatformModelPolicy,
} from "@/lib/admin"
import { groupInstances } from "@/lib/admin-views"
import { listCredentials, type CredentialResource } from "@/lib/credentials"
import { formatDateTime } from "@/lib/format"
import { targetModeLabel } from "@/lib/gateway"
import { RefreshIcon } from "./icons"
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  DataTable,
  DataTableColumnHeader,
  Select,
  StatusBanner,
  Switch,
} from "./ui"

export function AdminModelPolicyPanel({
  session,
  onOpenCredentials,
}: {
  session: Session
  onOpenCredentials?: () => void
}) {
  const [policy, setPolicy] = useState<PlatformModelPolicy | null>(null)
  const [credentials, setCredentials] = useState<CredentialResource[]>([])
  const [instances, setInstances] = useState<AdminInstance[]>([])
  const [selectedCredentialId, setSelectedCredentialId] = useState("")
  const [loading, setLoading] = useState(false)
  const [savingShared, setSavingShared] = useState(false)
  const [busyKey, setBusyKey] = useState("")
  const [selectedKeys, setSelectedKeys] = useState<string[]>([])
  const [policyFilter, setPolicyFilter] = useState<"all" | "shared" | "dedicated">("all")
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const busyRef = useRef(false)

  const load = useCallback(async () => {
    setLoading(true)
    setError("")
    try {
      const [policyData, credData, instData] = await Promise.all([
        fetchAdminModelPolicy(session),
        listCredentials(session, undefined, "managed").catch(() => [] as CredentialResource[]),
        listInstances(session, { includeHistory: true }),
      ])
      setPolicy(policyData)
      setSelectedCredentialId(policyData.shared_credential_id || "")
      setCredentials(credData)
      setInstances(instData)
    } catch (err) {
      setError(err instanceof Error ? err.message : "读取模型策略失败")
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    void load()
  }, [load])

  const eligibleCredentials = useMemo(
    () =>
      credentials.filter(
        (c) =>
          c.type === "modelProvider" &&
          c.state === "active" &&
          (c.scope === "platform" || !c.scope),
      ),
    [credentials],
  )

  const activeInstances = useMemo(() => groupInstances(instances, Date.now(), "").active, [instances])

  async function saveSharedModel(nextId: string) {
    if (busyRef.current) return
    busyRef.current = true
    setSavingShared(true)
    setError("")
    setNotice("")
    try {
      const updated = await setPlatformSharedModel(session, nextId)
      setPolicy(updated)
      setSelectedCredentialId(updated.shared_credential_id || "")
      setNotice(
        updated.shared_credential_id
          ? `已将「${updated.shared_credential_name || updated.shared_credential_id}」设为平台公共模型`
          : "已取消平台公共模型设置",
      )
    } catch (err) {
      setError(err instanceof Error ? err.message : "保存平台公共模型失败")
    } finally {
      busyRef.current = false
      setSavingShared(false)
    }
  }

  async function toggleTarget(row: AdminInstance, nextValue: boolean) {
    if (busyRef.current) return
    busyRef.current = true
    const key = `${row.cluster}/${row.instance}`
    setBusyKey(key)
    setError("")
    setNotice("")
    try {
      const res = await setTargetModelPolicy(session, {
        cluster: row.cluster,
        instance: row.instance,
        use_platform_model: nextValue,
      })
      setPolicy((prev) => ({
        ...(prev ?? { shared_credential_id: "", shared_model_configured: false }),
        target_overrides: { ...(prev?.target_overrides ?? {}), [key]: nextValue },
      }))
      setNotice(
        res.sync_error
          ? `${key} 公共模型开关已保存（当前下发同步提示：${res.sync_error}）`
          : `${key} 已${nextValue ? "开启" : "关闭"}使用平台公共模型`,
      )
    } catch (err) {
      setError(err instanceof Error ? err.message : "更新节点模型策略失败")
    } finally {
      busyRef.current = false
      setBusyKey("")
    }
  }

  async function batchToggleTargets(keys: string[], nextValue: boolean) {
    if (busyRef.current || keys.length === 0) return
    busyRef.current = true
    setBusyKey("__batch__")
    setError("")
    setNotice("")
    let ok = 0
    const failedKeys: string[] = []
    for (const key of keys) {
      const [cluster, instance] = key.split("/", 2)
      if (!cluster || !instance) continue
      try {
        await setTargetModelPolicy(session, { cluster, instance, use_platform_model: nextValue })
        setPolicy((prev) => ({
          ...(prev ?? { shared_credential_id: "", shared_model_configured: false }),
          target_overrides: { ...(prev?.target_overrides ?? {}), [key]: nextValue },
        }))
        ok++
      } catch {
        failedKeys.push(key)
      }
    }
    setSelectedKeys(failedKeys)
    if (failedKeys.length > 0) setError(`批量切换部分失败（成功 ${ok}，失败 ${failedKeys.length}）`)
    else setNotice(`已批量将 ${ok} 个 Agent 设为「${nextValue ? "使用公共模型" : "仅自带 / 专属模型"}」`)
    busyRef.current = false
    setBusyKey("")
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/60 px-4 py-3 sm:px-6">
        <div className="min-w-0 flex-1">
          <h2 className="text-base font-semibold tracking-tight text-foreground">模型策略</h2>
          <p className="text-xs text-muted-foreground">
            统一指定平台公共大模型凭据，并按 Agent 开关是否继承（优先级：个人模型 &gt; 目标专属模型 &gt; 平台公共模型）
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {onOpenCredentials && (
            <Button size="sm" variant="outline" onClick={onOpenCredentials}>
              管理模型凭据
            </Button>
          )}
          <Button size="sm" onClick={() => void load()} disabled={loading}>
            <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
          </Button>
        </div>
      </div>

      {error && (
        <StatusBanner tone="error" compact className="mx-4">
          {error}
        </StatusBanner>
      )}
      {notice && (
        <StatusBanner tone="success" compact className="mx-4">
          {notice}
        </StatusBanner>
      )}

      <div className="space-y-4 px-4 pb-6">
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">平台公共模型</CardTitle>
            <CardDescription>
              选择一条已激活的平台级模型服务凭据，开启公共模型的 Agent 将自动继承该模型。
            </CardDescription>
          </CardHeader>
          <CardContent className="space-y-3">
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
              <span>当前状态：</span>
              {policy?.shared_model_configured ? (
                <Badge variant="success">{policy.shared_credential_name || policy.shared_credential_id}</Badge>
              ) : (
                <Badge variant="outline">尚未指定</Badge>
              )}
              {policy?.updated_at && <span>最近更新：{formatDateTime(policy.updated_at)}</span>}
            </div>

            <div className="flex flex-wrap items-end gap-2">
              <label className="flex min-w-60 flex-col gap-1 text-xs text-muted-foreground">
                选择平台公共模型凭据
                <Select
                  aria-label="选择平台公共模型凭据"
                  value={selectedCredentialId}
                  onChange={(e) => setSelectedCredentialId(e.target.value)}
                  disabled={savingShared || Boolean(session.demo)}
                >
                  <option value="">不使用平台公共模型</option>
                  {eligibleCredentials.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}（{c.id}）
                    </option>
                  ))}
                </Select>
              </label>
              <Button
                size="sm"
                variant="primary"
                disabled={
                  savingShared ||
                  Boolean(session.demo) ||
                  selectedCredentialId === (policy?.shared_credential_id || "")
                }
                onClick={() => void saveSharedModel(selectedCredentialId)}
              >
                {savingShared ? "保存中…" : "保存公共模型"}
              </Button>
              {policy?.shared_credential_id && (
                <Button
                  size="sm"
                  variant="outline"
                  disabled={savingShared || Boolean(session.demo)}
                  onClick={() => void saveSharedModel("")}
                >
                  取消公共模型
                </Button>
              )}
            </div>

            {eligibleCredentials.length === 0 && !loading && (
              <p className="text-xs text-muted-foreground">
                暂无已激活的平台级模型服务凭据；请先前往「凭据」创建、绑定验证并激活一条模型服务凭据。
              </p>
            )}
          </CardContent>
        </Card>

        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-foreground">各 Agent 继承策略</h3>
            <div className="flex items-center gap-2">
              <Select scale="sm" aria-label="按模型策略筛选" value={policyFilter} onChange={(e) => setPolicyFilter(e.target.value as "all" | "shared" | "dedicated")} className="w-40">
                <option value="all">全部策略</option>
                <option value="shared">使用公共模型</option>
                <option value="dedicated">仅自带 / 专属</option>
              </Select>
              <span className="text-xs text-muted-foreground">共 {activeInstances.length} 台活跃实例</span>
            </div>
          </div>
          <DataTable<AdminInstance, unknown>
            density="compact"
            columnToggle
            stickyHeader
            data={activeInstances.filter((r) => {
              const useShared = policy?.target_overrides?.[`${r.cluster}/${r.instance}`] ?? true
              if (policyFilter === "shared") return useShared
              if (policyFilter === "dedicated") return !useShared
              return true
            })}
            getRowId={(row) => `${row.cluster}/${row.instance}`}
            selectedIds={selectedKeys}
            onSelectedIdsChange={setSelectedKeys}
            isRowSelectable={(row) => !row.archived && !session.demo}
            selectionUnit="个实例"
            batchBar={({ selectedIds: keys }) => (
              <>
                <Button size="sm" className="h-7 px-2 text-xs" disabled={!!busyKey || Boolean(session.demo)} onClick={() => void batchToggleTargets(keys, true)}>
                  批量启用公共模型
                </Button>
                <Button size="sm" variant="outline" className="h-7 px-2 text-xs" disabled={!!busyKey || Boolean(session.demo)} onClick={() => void batchToggleTargets(keys, false)}>
                  批量设为专属模型
                </Button>
              </>
            )}
            empty={loading ? "加载中…" : "暂无活跃 Agent 实例"}
            columns={[
              {
                id: "status",
                accessorKey: "status",
                header: "状态",
                meta: { cellClassName: "whitespace-nowrap" },
                cell: ({ row }) => (
                  <Badge variant={row.original.status === "online" ? "success" : "outline"}>
                    {row.original.status === "online" ? "在线" : "离线"}
                  </Badge>
                ),
              },
              {
                id: "target",
                accessorFn: (row) => `${row.cluster}/${row.instance}`,
                header: ({ column }) => <DataTableColumnHeader column={column} title="集群 / 实例" />,
                meta: { cellClassName: "font-mono text-xs text-foreground whitespace-nowrap" },
              },
              {
                id: "mode",
                header: "运行形态",
                meta: { cellClassName: "text-xs text-muted-foreground whitespace-nowrap" },
                cell: ({ row }) => (row.original.mode ? targetModeLabel(row.original.mode) : "—"),
              },
              {
                id: "sharedModel",
                header: "公共模型策略",
                cell: ({ row }) => {
                  const key = `${row.original.cluster}/${row.original.instance}`
                  const useShared = policy?.target_overrides?.[key] ?? true
                  return (
                    <label className="inline-flex items-center gap-2 text-xs text-muted-foreground">
                      <Switch
                        aria-label={`${key} 使用平台公共模型`}
                        checked={useShared}
                        disabled={!!busyKey || row.original.archived || Boolean(session.demo)}
                        onCheckedChange={(checked) => void toggleTarget(row.original, checked)}
                      />
                      <span>{useShared ? "使用公共模型" : "仅自带 / 专属模型"}</span>
                    </label>
                  )
                },
              },
            ]}
          />
        </div>
      </div>
    </div>
  )
}
