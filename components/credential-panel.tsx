"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { fetchAdminModelPolicy, setPlatformSharedModel, type PlatformModelPolicy } from "@/lib/admin"
import { fetchMachines } from "@/lib/assets"
import {
  resolveBindableTargets,
  type AdminGrantFilterContext,
} from "@/lib/authorization-links"
import type { Session, Target } from "@/lib/client"
import { mapWithConcurrency } from "@/lib/console-refresh"
import {
  matchesCredentialQuery,
  resolveCredentialStage,
} from "@/lib/credential-workflow"
import {
  canImportFromSecret,
  listCredentialBindings,
  listCredentialVersions,
  listCredentials,
  promoteCredentialVersion,
  revokeCredential,
  revokeCredentialBinding,
  type CredentialBinding,
  type CredentialResource,
  type CredentialType,
  type CredentialVerificationResponse,
  type CredentialVersion,
} from "@/lib/credentials"
import {
  BindingDialog,
  BindingSummary,
  BoundMachinesModal,
  CreateCredentialForm,
  DescriptionDialog,
  PayloadDialog,
  TYPE_LABELS,
  TYPE_ORDER,
  VerifyDialog,
  VersionDialog,
  stateLabel,
  type BoundMachineRef,
  type VerificationStatus,
} from "./credential-dialogs"
import { SecretImportDialog } from "./credential-secret-import"
import {
  BanIcon,
  CheckIcon,
  KeyIcon,
  PencilIcon,
  PlusIcon,
  RefreshIcon,
  ShieldIcon,
} from "./icons"
import {
  Badge,
  Button,
  ConsolePage,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  Input,
  Modal,
  SegmentedControl,
  Select,
  StatusBanner,
  type ColumnDef,
  type DataTableRowAction,
} from "./ui"

// Fallback concurrency when connected to a Gateway without inline include_details.
const MANAGED_DETAIL_CONCURRENCY = 6

export interface CredentialReturnContext {
  label: string
  description?: string
  focusType?: CredentialType
}

type Action =
  | { kind: "revoke"; credential: CredentialResource }
  | { kind: "revokeBinding"; credential: CredentialResource; binding: CredentialBinding }
  | { kind: "payload"; credential: CredentialResource }
  | { kind: "binding"; credential: CredentialResource }
  | { kind: "import"; credential: CredentialResource }
  | { kind: "description"; credential: CredentialResource }
  | { kind: "version"; credential: CredentialResource; version?: CredentialVersion }
  | { kind: "machines"; credential: CredentialResource; machines: BoundMachineRef[] }
  | {
      kind: "verify"
      credential: CredentialResource
      version: CredentialVersion
      binding: CredentialBinding
    }
  | null

export function CredentialPanel({
  session,
  target,
  targets = [],
  initialView = "target",
  initialTypeFilter = "all",
  launchNonce,
  isAdmin,
  returnContext,
  onReturn,
  onModelCredentialActivated,
  onOpenAdminGrants,
  onOpenMachines,
}: {
  session: Session
  target?: Target
  targets?: Target[]
  initialView?: "target" | "managed"
  initialTypeFilter?: CredentialType | "all"
  launchNonce?: number
  isAdmin?: boolean
  returnContext?: CredentialReturnContext | null
  onReturn?: () => void
  onModelCredentialActivated?: () => void
  onOpenAdminGrants?: (ctx: AdminGrantFilterContext) => void
  onOpenMachines?: () => void
}) {
  const effectiveIsAdmin = isAdmin ?? (session.isAdmin === true || (session.demo === true && session.isAdmin !== false))
  const bindableTargets = useMemo(() => resolveBindableTargets(targets, target), [targets, target])
  const [view, setView] = useState<"target" | "managed">(target ? initialView : "managed")
  const [typeFilter, setTypeFilter] = useState<CredentialType | "all">(initialTypeFilter)
  const [stateFilter, setStateFilter] = useState<"all" | "active" | "pending" | "revoked">("all")
  const [selectedIds, setSelectedIds] = useState<string[]>([])
  const [confirmBatchRevokeIds, setConfirmBatchRevokeIds] = useState<string[] | null>(null)

  useEffect(() => {
    setView((current) => {
      if (!target) return "managed"
      return initialView || current
    })
  }, [launchNonce, target?.key, initialView])

  useEffect(() => {
    setAction((current) => {
      if (!current) return null
      if (current.kind === "binding" || current.kind === "import" || current.kind === "verify") {
        return null
      }
      return current
    })
  }, [target?.key])

  useEffect(() => {
    setTypeFilter(initialTypeFilter)
  }, [launchNonce, initialTypeFilter])
  const [rows, setRows] = useState<CredentialResource[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [notice, setNotice] = useState("")
  const [postActionHint, setPostActionHint] = useState<{
    message: string
    target?: { cluster: string; instance: string }
    showMachines?: boolean
  } | null>(null)
  const [modelActivated, setModelActivated] = useState(false)
  const [mutating, setMutating] = useState(false)
  const mutationRef = useRef(false)
  const [showCreate, setShowCreate] = useState(false)
  const [action, setAction] = useState<Action>(null)
  const [versionsByCredential, setVersionsByCredential] = useState<
    Record<string, CredentialVersion[]>
  >({})
  const [selectedVersionIDs, setSelectedVersionIDs] = useState<Record<string, string>>({})
  const [verificationStatuses, setVerificationStatuses] = useState<
    Record<string, VerificationStatus>
  >({})
  const [modelPolicy, setModelPolicy] = useState<PlatformModelPolicy | null>(null)
  const [machinesByCredential, setMachinesByCredential] = useState<Record<string, BoundMachineRef[]>>({})
  const [searchQuery, setSearchQuery] = useState("")

  const loadController = useRef<AbortController | null>(null)
  const loadTargetCluster = view === "target" ? target?.cluster ?? "" : ""
  const loadTargetInstance = view === "target" ? target?.instance ?? "" : ""

  // Loads run on a view or target change and on a user action, never on the
  // console's background target poll. A newer load aborts the older one.
  const load = useCallback(async () => {
    loadController.current?.abort()
    const controller = new AbortController()
    loadController.current = controller
    const { signal } = controller
    setLoading(true)
    setError("")
    const applySelectedVersions = (nextVersions: Record<string, CredentialVersion[]>) => {
      setSelectedVersionIDs((current) => {
        const next = { ...current }
        for (const [credentialID, versions] of Object.entries(nextVersions)) {
          if (!versions.some((version) => version.id === next[credentialID])) {
            next[credentialID] =
              versions.find((version) => version.state === "staged")?.id ??
              versions.find((version) => version.state === "active")?.id ??
              versions[0]?.id ??
              ""
          }
        }
        return next
      })
    }
    try {
      if (!session.demo) {
        fetchMachines(signal)
          .then((machines) => {
            if (signal.aborted) return
            const map: Record<string, BoundMachineRef[]> = {}
            for (const m of machines) {
              const cid = m.ssh_credential?.credential_id?.trim()
              const cname = m.ssh_credential?.credential_name?.trim()
              if (!cid && !cname) continue
              const ref: BoundMachineRef = {
                asset_id: m.asset_id,
                name: m.name || m.asset_id,
                address: m.address,
                cluster: m.cluster,
                instance: m.instance,
                username: m.ssh_credential?.username,
                ssh_port: m.ssh_credential?.ssh_port,
              }
              if (cid) {
                map[cid] = map[cid] ? [...map[cid], ref] : [ref]
              }
              if (cname && cname !== cid) {
                map[cname] = map[cname] ? [...map[cname], ref] : [ref]
              }
            }
            setMachinesByCredential(map)
          })
          .catch(() => {
            // Non-fatal: machines list may be unavailable in restricted/test contexts
          })
      }
      if (effectiveIsAdmin && !session.demo) {
        fetchAdminModelPolicy(session).then(
          (policy) => {
            if (!signal.aborted) setModelPolicy(policy)
          },
          () => {},
        )
      }

      if (session.demo) {
        const nextRows = await listCredentials(session, target, view)
        if (signal.aborted) return
        setRows(nextRows)
        setVersionsByCredential({})
      } else if (view === "managed") {
        // Prefer the Gateway's single-request batch payload (include_details=1);
        // paint the credential list immediately so the table never sits blank at
        // 全部 (0), and only fall back to per-credential fetches against older
        // Gateways that omit inline versions/grants.
        const managedRows = await listCredentials(session, target, "managed", signal, {
          includeDetails: true,
        })
        if (signal.aborted) return

        const versionsMap: Record<string, CredentialVersion[]> = {}
        const missingDetailIndices: number[] = []
        const workingRows: CredentialResource[] = managedRows.map((resource, index) => {
          const hasInlineVersions = Array.isArray(resource.versions)
          const hasInlineBindings = Array.isArray(resource.bindings)
          if (hasInlineVersions) {
            versionsMap[resource.id] = resource.versions!
          }
          if (!hasInlineVersions || !hasInlineBindings) {
            missingDetailIndices.push(index)
          }
          return resource
        })

        // Render all credentials immediately before any legacy fallback enrichment.
        setRows(workingRows)
        setVersionsByCredential({ ...versionsMap })
        applySelectedVersions(versionsMap)

        if (missingDetailIndices.length > 0) {
          let completed = 0
          await mapWithConcurrency(
            missingDetailIndices,
            MANAGED_DETAIL_CONCURRENCY,
            async (rowIndex) => {
              const resource = workingRows[rowIndex]
              try {
                const [versions, bindings] = await Promise.all([
                  Array.isArray(resource.versions)
                    ? Promise.resolve(resource.versions)
                    : listCredentialVersions(session, resource.id, signal),
                  Array.isArray(resource.bindings)
                    ? Promise.resolve(resource.bindings)
                    : listCredentialBindings(session, resource.id, signal),
                ])
                if (signal.aborted) return
                versionsMap[resource.id] = versions
                workingRows[rowIndex] = { ...resource, bindings, versions }
                completed += 1
                if (completed % 12 === 0) {
                  setRows([...workingRows])
                  setVersionsByCredential({ ...versionsMap })
                  applySelectedVersions(versionsMap)
                }
              } catch (detailErr) {
                if (signal.aborted) throw detailErr
                // Non-fatal per-item failure: keep the credential list visible.
              }
            },
            signal,
          )
          if (signal.aborted) return
          setRows([...workingRows])
          setVersionsByCredential({ ...versionsMap })
          applySelectedVersions(versionsMap)
        }
      } else {
        // Target visibility is authoritative for operators. Do not load the
        // management view here: its owner/admin boundary is independent and
        // must not erase a successful target credential response.
        const nextRows = await listCredentials(session, target, "target", signal)
        if (signal.aborted) return
        setRows(nextRows)
        setVersionsByCredential({})
      }
    } catch (err) {
      if (signal.aborted) return
      setRows([])
      setVersionsByCredential({})
      setSelectedVersionIDs({})
      setError((err as Error).message)
    } finally {
      if (loadController.current === controller) setLoading(false)
    }
    // The target poll replaces the object on every heartbeat; reload only when
    // the active view's scope actually changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session, loadTargetCluster, loadTargetInstance, view])

  useEffect(() => {
    load()
    return () => loadController.current?.abort()
  }, [load])

  async function toggleSharedPlatformModel(resource: CredentialResource) {
    if (mutationRef.current) return
    mutationRef.current = true
    setMutating(true)
    setError("")
    setNotice("")
    const isCurrentlyShared = modelPolicy?.shared_credential_id === resource.id
    try {
      const next = await setPlatformSharedModel(session, isCurrentlyShared ? "" : resource.id)
      setModelPolicy(next)
      setNotice(
        isCurrentlyShared
          ? `已取消「${resource.name}」的平台公共模型设置`
          : `已将「${resource.name}」设为平台公共模型（已开启公共模型的 Agent 将自动继承）`,
      )
    } catch (err) {
      setError((err as Error).message)
    } finally {
      mutationRef.current = false
      setMutating(false)
    }
  }

  const countsByType = useMemo(() => {
    const counts: Partial<Record<CredentialType, number>> = {}
    for (const row of rows) {
      counts[row.type] = (counts[row.type] ?? 0) + 1
    }
    return counts
  }, [rows])

  const visibleRows = useMemo(() => {
    const byType = typeFilter === "all" ? rows : rows.filter((row) => row.type === typeFilter)
    const byState = byType.filter((row) => {
      if (stateFilter === "all") return true
      if (stateFilter === "revoked") return row.state !== "active"
      if (stateFilter === "pending") {
        if (row.state !== "active") return false
        const ver = row.versions?.[0]
        return !ver || ver.state === "staged"
      }
      return row.state === "active"
    })
    if (!searchQuery.trim()) return byState
    return byState.filter((row) =>
      matchesCredentialQuery(
        row,
        searchQuery,
        machinesByCredential[row.id] ?? machinesByCredential[row.name] ?? [],
      ),
    )
  }, [rows, typeFilter, stateFilter, searchQuery, machinesByCredential])

  async function executeRevokeCredential(id: string) {
    return await revokeCredential(session, id)
  }

  async function batchRevoke(ids: string[]) {
    if (mutationRef.current || !ids.length) return
    mutationRef.current = true
    setMutating(true)
    setError("")
    let ok = 0
    const failed: string[] = []
    try {
      for (const id of ids) {
        try {
          await executeRevokeCredential(id)
          ok++
        } catch (cause) {
          failed.push(`${id}: ${cause instanceof Error ? cause.message : String(cause)}`)
        }
      }
      setConfirmBatchRevokeIds(null)
      setSelectedIds([])
      await load()
      if (failed.length) {
        setError(`已吊销 ${ok} 条，失败 ${failed.length} 条：${failed.slice(0, 3).join("；")}`)
      } else {
        completed(`已批量吊销 ${ok} 条凭据`)
      }
    } finally {
      mutationRef.current = false
      setMutating(false)
    }
  }

  function completed(message: string) {
    setNotice(message)
    window.setTimeout(() => setNotice(""), 5000)
  }

  function openCreateForm(preferredType?: CredentialType) {
    if (preferredType) setTypeFilter(preferredType)
    setView("managed")
    setShowCreate(true)
  }

  async function revoke(resource: CredentialResource) {
    if (mutationRef.current) return
    mutationRef.current = true
    setMutating(true)
    setError("")
    try {
      await executeRevokeCredential(resource.id)
      completed(`已吊销 ${resource.name}`)
      await load()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      mutationRef.current = false
      setMutating(false)
    }
  }

  async function revokeBinding(resource: CredentialResource, binding: CredentialBinding) {
    if (mutationRef.current) return
    mutationRef.current = true
    setMutating(true)
    setError("")
    try {
      await revokeCredentialBinding(session, resource.id, binding.id)
      completed(`已解除 ${resource.name} 的一条目标绑定`)
      await load()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      mutationRef.current = false
      setMutating(false)
    }
  }

  async function promote(resource: CredentialResource, version: CredentialVersion) {
    if (version.state !== "staged" || mutationRef.current) return
    mutationRef.current = true
    setMutating(true)
    setError("")
    try {
      await promoteCredentialVersion(session, resource.id, version.id)
      setAction(null)
      await load()
      const firstActiveBinding = (resource.bindings ?? []).find((b) => b.state === "active")
      const hintTarget = firstActiveBinding
        ? { cluster: firstActiveBinding.scope.cluster, instance: firstActiveBinding.scope.instance }
        : target
          ? { cluster: target.cluster, instance: target.instance }
          : undefined
      if (resource.type === "modelProvider") {
        setModelActivated(true)
        onModelCredentialActivated?.()
        completed(`已激活模型凭据「${resource.name}」，返回 AI 助手后将自动重连`)
        setPostActionHint({
          message: `模型凭据「${resource.name}」已生效。拥有该目标权限的用户即可直接调用模型。`,
          target: hintTarget,
        })
      } else {
        completed(`已激活「${resource.name}」的所选版本`)
        setPostActionHint({
          message: `凭据「${resource.name}」已激活生效。拥有对应目标授权的用户自动获得引用权限（不暴露明文）。`,
          target: hintTarget,
          showMachines: resource.type === "opaque",
        })
      }
    } catch (err) {
      setError((err as Error).message)
    } finally {
      mutationRef.current = false
      setMutating(false)
    }
  }

  function selectVersion(credentialID: string, versionID: string) {
    setSelectedVersionIDs((current) => ({ ...current, [credentialID]: versionID }))
  }

  function rememberVersion(credentialID: string, version: CredentialVersion) {
    setVersionsByCredential((current) => ({
      ...current,
      [credentialID]: [
        version,
        ...(current[credentialID] ?? []).filter((candidate) => candidate.id !== version.id),
      ],
    }))
    selectVersion(credentialID, version.id)
  }

  function rememberVerification(
    resource: CredentialResource,
    version: CredentialVersion,
    result: CredentialVerificationResponse,
  ) {
    setVerificationStatuses((current) => ({
      ...current,
      [`${resource.id}:${version.id}`]: {
        status: result.status,
        evidence: result.evidence.length,
      },
    }))
  }

  const defaultCreateType: CredentialType =
    typeFilter !== "all"
      ? typeFilter
      : returnContext?.focusType ?? "registry"

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b bg-card/60 px-4 py-3 sm:px-6">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <KeyIcon width={17} height={17} className="shrink-0 text-primary" />
            <h2 className="text-base font-semibold tracking-tight text-foreground">凭据资源</h2>
          </div>
          <p className="mt-0.5 text-xs text-muted-foreground">
            {target
              ? `${target.cluster}/${target.instance} · 凭据绑定到目标 Agent 并激活后，拥有该目标权限的用户自动可引用（不暴露明文）`
              : "我管理的凭据 · 可在任意凭据行点击「绑定目标」选择授权给指定 Agent"}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          {target && <SegmentedControl
            value={view}
            onChange={setView}
            ariaLabel="凭据范围"
            options={[
              { value: "target", label: "当前目标可用" },
              { value: "managed", label: "我管理的" },
            ]}
          />}
          {effectiveIsAdmin && target && onOpenAdminGrants && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() =>
                onOpenAdminGrants({
                  cluster: target.cluster,
                  instance: target.instance,
                  nonce: Date.now(),
                })
              }
            >
              目标授权用户
            </Button>
          )}
          <Button
            onClick={load}
            disabled={loading}
            title="刷新凭据"
            aria-label="刷新凭据"
            size="sm"
            icon
          >
            <RefreshIcon width={15} height={15} className={loading ? "animate-spin" : ""} />
          </Button>
          {/* CredentialBundleDialog hidden until list/edit/revoke lifecycle is complete */}
          <Button
            onClick={() => openCreateForm()}
            disabled={session.demo}
            title={session.demo ? "演示模式不执行凭据写操作" : "新建凭据"}
            variant="primary"
            size="sm"
          >
            <PlusIcon width={14} height={14} /> 新建凭据
          </Button>
        </div>
      </div>

      {returnContext && onReturn && (
        <StatusBanner
          tone={modelActivated ? "success" : "info"}
          compact
          className="flex flex-wrap items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4 sm:px-6"
        >
          <span className="min-w-0 flex-1 text-xs">
            {modelActivated
              ? (returnContext.label.includes("AI")
                  ? "模型凭据已激活并下发，可立即返回 AI 助手自动重连使用。"
                  : `模型凭据已激活并下发，点击「${returnContext.label}」继续操作。`)
              : (returnContext.description || "完成凭据配置与激活后，可一键返回继续操作。")}
          </span>
          <Button
            size="sm"
            variant={modelActivated ? "primary" : "default"}
            onClick={onReturn}
            type="button"
          >
            {modelActivated && returnContext.label.includes("AI") ? "返回 AI 助手并重连" : returnContext.label}
          </Button>
        </StatusBanner>
      )}

      <div
        role="group"
        aria-label="按凭据类型筛选与检索"
        className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/30 px-4 py-2 sm:px-6"
      >
        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            size="sm"
            variant={typeFilter === "all" ? "primary" : "ghost"}
            onClick={() => setTypeFilter("all")}
          >
            全部 ({rows.length})
          </Button>
          {TYPE_ORDER.map((type) => {
            const count = countsByType[type] ?? 0
            return (
              <Button
                key={type}
                type="button"
                size="sm"
                variant={typeFilter === type ? "primary" : "ghost"}
                onClick={() => setTypeFilter(type)}
              >
                {TYPE_LABELS[type]} ({count})
              </Button>
            )
          })}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Select
            scale="sm"
            aria-label="按状态筛选凭据"
            value={stateFilter}
            onChange={(event) => setStateFilter(event.target.value as "all" | "active" | "pending" | "revoked")}
          >
            <option value="all">全部状态</option>
            <option value="active">已启用</option>
            <option value="pending">待录入/待激活</option>
            <option value="revoked">已吊销</option>
          </Select>
          <Input
            value={searchQuery}
            onChange={(event) => setSearchQuery(event.target.value)}
            placeholder="检索名称、备注、目标、机器名或 IP..."
            aria-label="检索凭据"
            className="w-60"
          />
          {searchQuery.trim() && (
            <>
              <span className="text-xs text-muted-foreground">
                匹配 {visibleRows.length} / {rows.length}
              </span>
              <Button
                type="button"
                size="sm"
                variant="ghost"
                onClick={() => setSearchQuery("")}
              >
                清空
              </Button>
            </>
          )}
        </div>
      </div>

      {error && (
        <StatusBanner tone="error" compact className="rounded-none border-x-0 border-t-0 px-4 sm:px-6">
          {error}
        </StatusBanner>
      )}
      {notice && (
        <StatusBanner tone="success" compact className="flex items-center gap-2 rounded-none border-x-0 border-t-0 px-4 sm:px-6">
          <CheckIcon width={14} height={14} /> {notice}
        </StatusBanner>
      )}
      {postActionHint && effectiveIsAdmin && (onOpenAdminGrants || (postActionHint.showMachines && onOpenMachines)) && (
        <StatusBanner
          tone="info"
          compact
          className="flex flex-wrap items-center justify-between gap-2 rounded-none border-x-0 border-t-0 px-4 sm:px-6"
        >
          <span className="min-w-0 flex-1 text-xs">{postActionHint.message}</span>
          <div className="flex flex-wrap items-center gap-1.5">
            {postActionHint.target && onOpenAdminGrants && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() =>
                  onOpenAdminGrants({
                    cluster: postActionHint.target!.cluster,
                    instance: postActionHint.target!.instance,
                    nonce: Date.now(),
                  })
                }
              >
                管理目标授权用户
              </Button>
            )}
            {postActionHint.showMachines && onOpenMachines && (
              <Button type="button" size="sm" variant="primary" onClick={onOpenMachines}>
                去机器资产绑定 SSH 主机
              </Button>
            )}
            <Button type="button" size="sm" variant="ghost" onClick={() => setPostActionHint(null)}>
              关闭
            </Button>
          </div>
        </StatusBanner>
      )}
      {showCreate && (
        <CreateCredentialForm
          session={session}
          defaultType={defaultCreateType}
          isAdmin={effectiveIsAdmin}
          onCancel={() => setShowCreate(false)}
          onCreated={async (resource) => {
            setShowCreate(false)
            if (typeFilter !== "all" && typeFilter !== resource.type) {
              setTypeFilter(resource.type)
            }
            await load()
            completed(`已创建「${resource.name}」，请继续第 1/4 步：写入凭据内容`)
            setAction({ kind: "payload", credential: resource })
          }}
          onError={setError}
        />
      )}

      <ConsolePage>
        <DataTable<CredentialResource, unknown>
          density="compact"
          paginate
          initialPageSize={20}
          stickyHeader
          maxHeightClassName="max-h-[calc(100dvh-16rem)]"
          columnToggle
          headerClassName="bg-muted/30"
          data={loading && visibleRows.length === 0 ? [] : visibleRows}
          getRowId={(resource) => resource.id}
          selectedIds={view === "managed" && !session.demo ? selectedIds : undefined}
          onSelectedIdsChange={view === "managed" && !session.demo ? setSelectedIds : undefined}
          isRowSelectable={(resource) => resource.state === "active"}
          selectionUnit="条凭据"
          toolbarMeta={
            <span>
              匹配 <strong className="font-mono text-foreground">{visibleRows.length}</strong> / {rows.length} 条凭据
            </span>
          }
          exportCsv={{
            filename: "doops-credentials-metadata.csv",
            columns: [
              { header: "名称", value: (r) => r.name },
              { header: "类型", value: (r) => TYPE_LABELS[r.type] ?? r.type },
              { header: "归属", value: (r) => r.scope },
              { header: "状态", value: (r) => r.state },
              { header: "绑定数", value: (r) => (r.bindings ?? []).filter((b) => b.state === "active").length },
              { header: "备注", value: (r) => r.description ?? "" },
            ],
          }}
          batchBar={({ selectedIds: ids }) => (
            <Button
              type="button"
              size="sm"
              variant="danger"
              className="h-7 px-2 text-xs"
              disabled={mutating}
              onClick={() => setConfirmBatchRevokeIds(ids)}
            >
              批量吊销
            </Button>
          )}
          empty={
            loading ? (
              "正在加载凭据列表..."
            ) : error ? (
              "凭据加载失败，请查看错误并刷新"
            ) : searchQuery.trim() ? (
              <div className="flex flex-col items-center gap-2.5 py-6">
                <span>未找到匹配「{searchQuery.trim()}」的凭据</span>
                <div className="flex flex-wrap items-center justify-center gap-2">
                  <Button
                    size="sm"
                    onClick={() => {
                      setSearchQuery("")
                      setTypeFilter("all")
                    }}
                    type="button"
                  >
                    清空筛选 ({rows.length})
                  </Button>
                </div>
              </div>
            ) : typeFilter !== "all" ? (
              <div className="flex flex-col items-center gap-2.5 py-6">
                <span>
                  {view === "target"
                    ? `当前目标暂无可用的「${TYPE_LABELS[typeFilter]}」凭据`
                    : `当前筛选下暂无「${TYPE_LABELS[typeFilter]}」凭据`}
                </span>
                <div className="flex flex-wrap items-center justify-center gap-2">
                  {rows.length > 0 && (
                    <Button size="sm" onClick={() => setTypeFilter("all")} type="button">
                      显示全部 ({rows.length})
                    </Button>
                  )}
                  {!session.demo && (
                    <Button
                      size="sm"
                      variant="primary"
                      onClick={() => openCreateForm(typeFilter)}
                      type="button"
                    >
                      <PlusIcon width={14} height={14} /> 新建{TYPE_LABELS[typeFilter]}凭据
                    </Button>
                  )}
                </div>
              </div>
            ) : view === "target" ? (
              "当前目标没有已配置的可用凭据"
            ) : (
              "当前账号没有可管理的凭据"
            )
          }
          columns={
            [
              {
                id: "name",
                accessorKey: "name",
                header: ({ column }) => <DataTableColumnHeader column={column} title="名称 / 备注" />,
                meta: {
                  headerClassName: "w-60",
                  cellClassName: "max-w-64 align-top",
                },
                cell: ({ row }) => {
                  const resource = row.original
                  const versions = versionsByCredential[resource.id] ?? []
                  const version = versions.find(
                    (candidate) => candidate.id === selectedVersionIDs[resource.id],
                  )
                  const verification = version
                    ? verificationStatuses[`${resource.id}:${version.id}`]
                    : undefined
                  const stage =
                    view === "managed"
                      ? resolveCredentialStage({
                          resource,
                          versions,
                          selectedVersion: version,
                          target,
                          verified: Boolean(verification),
                        })
                      : null
                  const showStageCue = Boolean(
                    stage && (stage.key !== "active" || (target && !stage.targetBound)),
                  )
                  return (
                    <>
                      <div className="flex items-center gap-1.5">
                        <span className="min-w-0 break-all font-medium text-foreground">{resource.name}</span>
                        {view === "managed" && resource.state === "active" && !session.demo && (
                          <Button
                            type="button"
                            size="sm"
                            variant="ghost"
                            icon
                            disabled={mutating}
                            title={resource.description ? "编辑备注" : "添加备注"}
                            aria-label={resource.description ? "编辑备注" : "添加备注"}
                            onClick={() => setAction({ kind: "description", credential: resource })}
                          >
                            <PencilIcon width={12} height={12} />
                          </Button>
                        )}
                      </div>
                      {resource.description ? (
                        <div className="mt-0.5 break-words text-xs leading-snug text-muted-foreground">
                          {resource.description}
                        </div>
                      ) : view === "managed" && resource.state === "active" && !session.demo ? (
                        <div className="mt-0.5 text-2xs text-muted-foreground/70">未填写备注</div>
                      ) : null}
                      {showStageCue && stage && (
                        <div className="mt-1.5 space-y-0.5">
                          <Badge
                            variant={
                              stage.key === "revoked"
                                ? "default"
                                : stage.key === "ready_to_promote"
                                  ? "primary"
                                  : "warning"
                            }
                          >
                            {stage.label}
                          </Badge>
                          <div className="text-2xs leading-snug text-muted-foreground">{stage.hint}</div>
                        </div>
                      )}
                    </>
                  )
                },
              },
              {
                id: "type",
                accessorFn: (resource) => TYPE_LABELS[resource.type],
                header: ({ column }) => <DataTableColumnHeader column={column} title="类型" />,
                meta: {
                  headerClassName: "w-24",
                  cellClassName: "whitespace-nowrap align-top text-xs text-foreground",
                },
                cell: ({ row }) => TYPE_LABELS[row.original.type],
              },
              {
                id: "scope",
                accessorKey: "scope",
                header: "归属",
                meta: {
                  headerClassName: "w-20",
                  cellClassName: "whitespace-nowrap align-top text-xs text-muted-foreground",
                },
                cell: ({ row }) => {
                  const resource = row.original
                  return (
                    <div className="flex flex-col items-start gap-1">
                      <span>{resource.scope === "platform" ? "平台" : "个人"}</span>
                      {resource.type === "modelProvider" &&
                        resource.scope === "platform" &&
                        modelPolicy?.shared_credential_id === resource.id && (
                          <Badge variant="primary" title="可在「平台管理 → 模型策略」调整">
                            平台公共模型
                          </Badge>
                        )}
                    </div>
                  )
                },
              },
              {
                id: "state",
                accessorKey: "state",
                header: "状态",
                meta: {
                  headerClassName: "w-20",
                  cellClassName: "whitespace-nowrap align-top",
                },
                cell: ({ row }) => (
                  <Badge variant={row.original.state === "active" ? "success" : "default"}>
                    {stateLabel(row.original.state)}
                  </Badge>
                ),
              },
              {
                id: "bindings",
                header: "目标与关联资产",
                enableSorting: false,
                meta: {
                  headerClassName: "min-w-52",
                  cellClassName: "min-w-52 max-w-sm break-words align-top text-xs text-muted-foreground",
                },
                cell: ({ row }) => {
                  const resource = row.original
                  const versions = versionsByCredential[resource.id] ?? []
                  const version = versions.find(
                    (candidate) => candidate.id === selectedVersionIDs[resource.id],
                  )
                  const verification = version
                    ? verificationStatuses[`${resource.id}:${version.id}`]
                    : undefined
                  const boundMachines =
                    machinesByCredential[resource.id] ?? machinesByCredential[resource.name] ?? []
                  const hasStagedVersion = versions.some((candidate) => candidate.state === "staged")
                  const machineSummary =
                    boundMachines.length > 0
                      ? boundMachines
                          .slice(0, 2)
                          .map((m) => (m.address ? `${m.name} (${m.address})` : m.name))
                          .join("、") + (boundMachines.length > 2 ? ` 等 ${boundMachines.length} 台` : "")
                      : ""
                  return (
                    <div className="flex flex-col gap-2">
                      {view === "managed" && hasStagedVersion && (
                        <div className="flex flex-wrap items-center gap-2">
                          <Badge variant="warning">待激活新密钥</Badge>
                          {verification && <span>验证记录：{verification.evidence} 条</span>}
                        </div>
                      )}
                      <BindingSummary
                        resource={resource}
                        version={version}
                        disabled={view === "target" || Boolean(session.demo)}
                        busy={mutating}
                        onVerify={(binding) =>
                          version &&
                          setAction({ kind: "verify", credential: resource, version, binding })
                        }
                        onRevoke={(binding) =>
                          setAction({ kind: "revokeBinding", credential: resource, binding })
                        }
                        onManageTargetUsers={
                          effectiveIsAdmin && onOpenAdminGrants
                            ? (binding) =>
                                onOpenAdminGrants({
                                  cluster: binding.scope.cluster,
                                  instance: binding.scope.instance,
                                  nonce: Date.now(),
                                })
                            : undefined
                        }
                      />
                      {boundMachines.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                          <Button
                            size="sm"
                            variant="ghost"
                            className="shrink-0 whitespace-nowrap"
                            onClick={() => {
                              setAction({ kind: "machines", credential: resource, machines: boundMachines })
                            }}
                          >
                            关联 {boundMachines.length} 台机器
                          </Button>
                          <DataTableEllipsis
                            maxWidth="md"
                            title={machineSummary}
                            className="text-2xs text-muted-foreground"
                          >
                            {machineSummary}
                          </DataTableEllipsis>
                        </div>
                      )}
                    </div>
                  )
                },
              },
              {
                id: "actions",
                header: "操作",
                enableSorting: false,
                meta: {
                  align: "right",
                  sticky: "right",
                  cellClassName: "align-top",
                },
                cell: ({ row }) => {
                  const resource = row.original
                  const versions = versionsByCredential[resource.id] ?? []
                  const version = versions.find(
                    (candidate) => candidate.id === selectedVersionIDs[resource.id],
                  )
                  const verification = version
                    ? verificationStatuses[`${resource.id}:${version.id}`]
                    : undefined
                  const stage =
                    view === "managed"
                      ? resolveCredentialStage({
                          resource,
                          versions,
                          selectedVersion: version,
                          target,
                          verified: Boolean(verification),
                        })
                      : null
                  const canManage = view === "managed" && resource.state === "active" && !session.demo
                  const primaryActions: DataTableRowAction[] = [
                    {
                      key: "detail",
                      label: "详情",
                      onClick: () => setAction({ kind: "version", credential: resource, version }),
                    },
                  ]
                  const overflowActions: DataTableRowAction[] = []
                  if (canManage) {
                    if (stage?.primaryAction === "binding") {
                      primaryActions.push({
                        key: "binding",
                        label: "绑定目标",
                        variant: "primary",
                        disabled: bindableTargets.length === 0 || mutating,
                        icon: <ShieldIcon width={12} height={12} />,
                        onClick: () => setAction({ kind: "binding", credential: resource }),
                      })
                    }
                    if (stage?.primaryAction === "verify" && stage.verifyBinding && version?.state === "staged") {
                      primaryActions.push({
                        key: "verify",
                        label: "验证暂存",
                        variant: "primary",
                        disabled: mutating,
                        onClick: () =>
                          setAction({
                            kind: "verify",
                            credential: resource,
                            version,
                            binding: stage.verifyBinding!,
                          }),
                      })
                    }
                    if (version?.state === "staged") {
                      primaryActions.push({
                        key: "promote",
                        label: "激活",
                        variant: stage?.primaryAction === "promote" ? "primary" : "default",
                        disabled: mutating,
                        onClick: () => promote(resource, version),
                      })
                    } else {
                      primaryActions.push({
                        key: "payload",
                        label: stage?.primaryAction === "payload" ? "录入内容" : "更新密钥",
                        variant: stage?.primaryAction === "payload" ? "primary" : "default",
                        disabled: mutating,
                        onClick: () => setAction({ kind: "payload", credential: resource }),
                      })
                    }
                    if (version?.state === "staged") {
                      overflowActions.push({
                        key: "payload",
                        label: stage?.primaryAction === "payload" ? "录入内容" : "更新密钥",
                        disabled: mutating,
                        onClick: () => setAction({ kind: "payload", credential: resource }),
                      })
                    }
                    if (stage?.primaryAction !== "binding") {
                      overflowActions.push({
                        key: "binding",
                        label: "绑定目标",
                        disabled: bindableTargets.length === 0 || mutating,
                        icon: <ShieldIcon width={12} height={12} />,
                        onClick: () => setAction({ kind: "binding", credential: resource }),
                      })
                    }
                    if (target && canImportFromSecret(resource.type)) {
                      overflowActions.push({
                        key: "import",
                        label: "从 Secret 导入",
                        disabled: mutating,
                        onClick: () => setAction({ kind: "import", credential: resource }),
                      })
                    }
                    overflowActions.push({
                      key: "revoke",
                      label: "吊销凭据",
                      destructive: true,
                      separatorBefore: true,
                      disabled: mutating,
                      icon: <BanIcon width={13} height={13} />,
                      onClick: () => setAction({ kind: "revoke", credential: resource }),
                    })
                  } else if (target && view === "managed" && resource.state === "active" && canImportFromSecret(resource.type)) {
                    overflowActions.push({
                      key: "import",
                      label: "从 Secret 导入",
                      disabled: mutating,
                      onClick: () => setAction({ kind: "import", credential: resource }),
                    })
                  }
                  return <DataTableRowActions primary={primaryActions} items={overflowActions} />
                },
              },
            ] satisfies ColumnDef<CredentialResource, unknown>[]
          }
        />
      </ConsolePage>

      {action?.kind === "payload" && (
        <PayloadDialog
          session={session}
          credential={action.credential}
          onClose={() => setAction(null)}
          onDone={(version) => {
            const cred = action.credential
            rememberVersion(cred.id, version)
            const hasActiveBinding = (cred.bindings ?? []).some((binding) => binding.state === "active")
            if (bindableTargets.length > 0 && !hasActiveBinding) {
              setAction({ kind: "binding", credential: cred })
              completed(`已为「${cred.name}」写入待激活版本，请继续第 2/4 步：绑定目标`)
            } else {
              setAction(null)
              completed(`已为「${cred.name}」写入待激活版本，请点击「验证暂存」后再激活`)
            }
          }}
          onError={setError}
        />
      )}
      {target && action?.kind === "import" && (
        <SecretImportDialog
          session={session}
          target={target}
          credential={action.credential}
          onClose={() => setAction(null)}
          onDone={(version) => {
            const cred = action.credential
            rememberVersion(cred.id, version)
            const hasActiveBinding = (cred.bindings ?? []).some((binding) => binding.state === "active")
            if (!hasActiveBinding) {
              setAction({ kind: "binding", credential: cred })
              completed(`已为「${cred.name}」导入待激活版本，请继续绑定到当前目标`)
            } else {
              setAction(null)
              completed(`已为「${cred.name}」导入待激活版本，请点击「验证暂存」后再激活`)
            }
          }}
          onError={setError}
        />
      )}
      {bindableTargets.length > 0 && action?.kind === "binding" && (
        <BindingDialog
          session={session}
          targets={bindableTargets}
          initialTarget={target}
          credential={action.credential}
          onClose={() => setAction(null)}
          onDone={async (binding, message) => {
            const cred = action.credential
            const staged = (versionsByCredential[cred.id] ?? []).find(
              (candidate) => candidate.state === "staged",
            )
            setAction(null)
            await load()
            if (staged && binding?.id && binding.state === "active") {
              completed(`${message}，请继续第 3/4 步：验证暂存版本`)
              setAction({ kind: "verify", credential: cred, version: staged, binding })
            } else {
              completed(message)
              if (binding?.scope) {
                setPostActionHint({
                  message: `${message}。如需让其他成员在该目标使用此凭据，可前往授权对应目标用户。`,
                  target: { cluster: binding.scope.cluster, instance: binding.scope.instance },
                  showMachines: cred.type === "opaque",
                })
              }
            }
          }}
          onError={setError}
        />
      )}
      {action?.kind === "description" && (
        <DescriptionDialog
          session={session}
          credential={action.credential}
          onClose={() => setAction(null)}
          onDone={(updated) => {
            setRows((current) =>
              current.map((item) =>
                item.id === updated.id
                  ? { ...item, description: updated.description, updated_at: updated.updated_at }
                  : item,
              ),
            )
            setAction(null)
            completed(
              updated.description
                ? `已更新「${updated.name}」的备注`
                : `已清空「${updated.name}」的备注`,
            )
          }}
          onError={setError}
        />
      )}
      {action?.kind === "version" && (() => {
        const versions = versionsByCredential[action.credential.id] ?? []
        const activeVersion =
          versions.find((candidate) => candidate.id === selectedVersionIDs[action.credential.id]) ??
          action.version
        return (
          <VersionDialog
            credential={action.credential}
            versions={versions}
            version={activeVersion}
            busy={mutating}
            verification={activeVersion && verificationStatuses[`${action.credential.id}:${activeVersion.id}`]}
            onSelectVersion={(versionID) => selectVersion(action.credential.id, versionID)}
            onEditDescription={view === "managed" && !session.demo && action.credential.state === "active"
              ? () => setAction({ kind: "description", credential: action.credential })
              : undefined}
            onClose={() => setAction(null)}
            onPromote={view === "managed" && !session.demo && action.credential.state === "active"
              ? (version) => promote(action.credential, version) : undefined}
          />
        )
      })()}
      {action?.kind === "verify" && (
        <VerifyDialog
          session={session}
          credential={action.credential}
          version={action.version}
          binding={action.binding}
          onClose={() => setAction(null)}
          onDone={(result) => {
            rememberVerification(action.credential, action.version, result)
            setAction(null)
            completed(
              `「${action.credential.name}」已完成验证，请点击「激活」使其立即生效`,
            )
          }}
          onError={setError}
        />
      )}
      {confirmBatchRevokeIds && confirmBatchRevokeIds.length > 0 && (
        <Modal
          title={`批量吊销 ${confirmBatchRevokeIds.length} 条凭据？`}
          description="吊销后所选凭据将进入终态，已绑定目标上的物化内容会被清理，无法恢复。"
          size="md"
          onClose={() => !mutating && setConfirmBatchRevokeIds(null)}
          footer={
            <div className="flex justify-end gap-2">
              <Button type="button" disabled={mutating} onClick={() => setConfirmBatchRevokeIds(null)}>取消</Button>
              <Button
                type="button"
                variant="danger"
                disabled={mutating}
                onClick={() => void batchRevoke(confirmBatchRevokeIds)}
              >
                {mutating ? "吊销中…" : "确认批量吊销"}
              </Button>
            </div>
          }
        >
          <p className="text-xs text-muted-foreground">
            涉及凭据：
            {confirmBatchRevokeIds
              .slice(0, 8)
              .map((id) => rows.find((r) => r.id === id)?.name ?? id)
              .join("、")}
            {confirmBatchRevokeIds.length > 8 ? ` 等共 ${confirmBatchRevokeIds.length} 条` : ""}
          </p>
        </Modal>
      )}
      {action?.kind === "revoke" && (
        <Modal
          title={`吊销凭据「${action.credential.name}」？`}
          description="吊销后该凭据进入终态，已绑定目标上的物化内容会被清理，无法恢复。"
          size="md"
          onClose={() => setAction(null)}
          data-testid="credential-revoke-confirm"
          footer={
            <div className="flex justify-end gap-2">
              <Button type="button" onClick={() => setAction(null)}>取消</Button>
              <Button
                type="button"
                variant="danger"
                disabled={mutating}
                onClick={() => {
                  const resource = action.credential
                  setAction(null)
                  void revoke(resource)
                }}
              >
                确认吊销
              </Button>
            </div>
          }
        >
          <div className="space-y-2">
            <StatusBanner tone="warning" compact>
              依赖该凭据的发布、数据库连接、镜像拉取或模型调用会在吊销后失败。若只想让某个目标停用，请改用该目标的「解除绑定」。
            </StatusBanner>
            {(machinesByCredential[action.credential.id] ?? machinesByCredential[action.credential.name] ?? []).length > 0 && (
              <StatusBanner tone="error" compact>
                当前有 {(machinesByCredential[action.credential.id] ?? machinesByCredential[action.credential.name] ?? []).length} 台机器正在使用此凭据（
                {(machinesByCredential[action.credential.id] ?? machinesByCredential[action.credential.name] ?? [])
                  .slice(0, 3)
                  .map((m) => (m.address ? `${m.name}(${m.address})` : m.name))
                  .join("、")}
                ），吊销后这些机器的 SSH 巡检与连接将中断。
              </StatusBanner>
            )}
          </div>
        </Modal>
      )}
      {action?.kind === "machines" && (
        <BoundMachinesModal
          credential={action.credential}
          machines={action.machines}
          onClose={() => setAction(null)}
        />
      )}
      {action?.kind === "revokeBinding" && (
        <Modal
          title={`解除「${action.credential.name}」的目标绑定？`}
          description={`目标：${action.binding.scope.cluster}/${action.binding.scope.instance}（命名空间 ${action.binding.scope.namespace || "-"}）`}
          size="md"
          onClose={() => setAction(null)}
          data-testid="credential-binding-revoke-confirm"
          footer={
            <div className="flex justify-end gap-2">
              <Button type="button" onClick={() => setAction(null)}>取消</Button>
              <Button
                type="button"
                variant="danger"
                disabled={mutating}
                onClick={() => {
                  const { credential, binding } = action
                  setAction(null)
                  void revokeBinding(credential, binding)
                }}
              >
                确认解除
              </Button>
            </div>
          }
        >
          <StatusBanner tone="warning" compact>
            解除后该目标将无法再使用此凭据；凭据本身和其它目标的绑定不受影响。
          </StatusBanner>
        </Modal>
      )}
    </div>
  )
}
