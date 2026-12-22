"use client"

import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import type { Session, Target } from "@/lib/client"
import { fetchMachines } from "@/lib/assets"
import { mapWithConcurrency } from "@/lib/console-refresh"
import { fetchAdminModelPolicy, setPlatformSharedModel, type PlatformModelPolicy } from "@/lib/admin"
import { randomSession } from "@/lib/gateway"
import {
  createCredential,
  bindCredentialToTarget,
  buildBindingScope,
  listCredentialBindings,
  listCredentialVersions,
  listCredentials,
  promoteCredentialVersion,
  putCredentialPayload,
  revokeCredentialBinding,
  revokeCredential,
  updateCredentialDescription,
  verifyCredentialVersion,
  canImportFromSecret,
  type CredentialBinding,
  type CredentialBindingScope,
  type CredentialResource,
  type CredentialScope,
  type CredentialType,
  type CredentialUse,
  type CredentialVerificationResponse,
  type CredentialVersion,
} from "@/lib/credentials"
import {
  MAX_CREDENTIAL_DESCRIPTION_LENGTH,
  MODEL_PROVIDER_PRESETS,
  bindingNeedsExplicitNamespace,
  buildStructuredCredentialPayload,
  credentialPayloadPlaceholder,
  defaultBindingNamespace,
  matchesCredentialQuery,
  resolveCredentialStage,
  validateCredentialDescriptionInput,
  type OpaquePayloadEntry,
  type StructuredCredentialPayloadInput,
} from "@/lib/credential-workflow"
import {
  resolveBindableTargets,
  type AdminGrantFilterContext,
} from "@/lib/authorization-links"
import {
  Badge,
  Button,
  DataTable,
  DataTableColumnHeader,
  DataTableEllipsis,
  DataTableRowActions,
  Input,
  Modal,
  SegmentedControl,
  Select,
  StatusBanner,
  Textarea,
  type ColumnDef,
  type DataTableRowAction,
  ConsolePage,
} from "./ui"
import {
  BanIcon,
  CheckIcon,
  KeyIcon,
  PencilIcon,
  PlusIcon,
  RefreshIcon,
  SaveIcon,
  ShieldIcon,
} from "./icons"
import { SecretImportDialog } from "./credential-secret-import"
import { CredentialBundleButton } from "./credential-bundle-dialog"

const TYPE_ORDER: readonly CredentialType[] = [
  "modelProvider",
  "registry",
  "opaque",
  "helmRepository",
  "gitToken",
  "tls",
]

const TYPE_LABELS: Record<CredentialType, string> = {
  registry: "镜像仓库",
  tls: "TLS 证书",
  opaque: "通用密钥",
  helmRepository: "Helm 仓库",
  gitToken: "Git 令牌",
  modelProvider: "模型服务",
}

const TYPE_NAME_PLACEHOLDERS: Record<CredentialType, string> = {
  modelProvider: "model-openai",
  registry: "registry-prod",
  opaque: "db-prod",
  helmRepository: "helm-charts",
  gitToken: "git-repo",
  tls: "tls-ingress",
}

const USE_LABELS: Record<CredentialUse, string> = {
  imagePull: "拉取镜像", gitCheckout: "读取代码", helmPull: "拉取 Helm 包", tls: "TLS 证书",
  opaqueSecret: "通用密钥", database: "数据库连接", modelProvider: "调用模型",
}
const VERSION_LABELS: Record<CredentialVersion["state"], string> = {
  staged: "待激活", active: "使用中", superseded: "已替换", revoked: "已吊销",
}
function stateLabel(state: string, binding = false) {
  switch (state) {
    case "active": return binding ? "已绑定" : "已启用"
    case "revoking": return binding ? "解除中" : "吊销中"
    case "revoked": return binding ? "已解除" : "已吊销"
    default: return "状态未知"
  }
}

const TYPE_USES: Record<CredentialType, CredentialUse> = {
  registry: "imagePull",
  tls: "tls",
  opaque: "opaqueSecret",
  helmRepository: "helmPull",
  gitToken: "gitCheckout",
  modelProvider: "modelProvider",
}

// Fallback concurrency when connected to a Gateway without inline include_details.
const MANAGED_DETAIL_CONCURRENCY = 6

export interface CredentialReturnContext {
  label: string
  description?: string
  focusType?: CredentialType
}

interface BoundMachineRef {
  asset_id: string
  name: string
  address?: string
  cluster?: string
  instance?: string
  username?: string
  ssh_port?: number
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

interface VerificationStatus {
  status: string
  evidence: number
}

function fmtTime(value?: string) {
  if (!value) return "-"
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString("zh-CN", { hour12: false })
}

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
  const [machineQuery, setMachineQuery] = useState("")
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
                              setMachineQuery("")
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
        <Modal
          title={`使用凭据「${action.credential.name}」的机器（${action.machines.length} 台）`}
          description="以下机器已绑定此受管 SSH 凭据；轮换或吊销该凭据会直接影响这些机器的巡检与连接。"
          size="lg"
          onClose={() => setAction(null)}
          footer={
            <div className="flex justify-end">
              <Button type="button" onClick={() => setAction(null)}>关闭</Button>
            </div>
          }
        >
          <div className="space-y-3">
            {action.machines.length > 5 && (
              <Input
                value={machineQuery}
                onChange={(e) => setMachineQuery(e.target.value)}
                placeholder="按机器名称、IP 或用户名筛选..."
              />
            )}
            <DataTable<BoundMachineRef, unknown>
              bordered={false}
              density="compact"
              getRowId={(m) => m.asset_id}
              empty="没有匹配的关联机器"
              data={action.machines.filter((m) => {
                const q = machineQuery.trim().toLowerCase()
                if (!q) return true
                return [m.name, m.asset_id, m.address, m.username, m.cluster, m.instance].some((v) =>
                  (v || "").toLowerCase().includes(q),
                )
              })}
              columns={[
                {
                  id: "name",
                  accessorKey: "name",
                  header: "机器名称",
                  cell: ({ row }) => (
                    <>
                      <div className="text-xs font-medium text-foreground">{row.original.name}</div>
                      <div className="font-mono text-2xs text-muted-foreground">{row.original.asset_id}</div>
                    </>
                  ),
                },
                {
                  id: "address",
                  accessorKey: "address",
                  header: "IP 地址",
                  meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                  cell: ({ row }) => row.original.address || "—",
                },
                {
                  id: "ssh",
                  header: "SSH 用户 / 端口",
                  meta: { cellClassName: "font-mono text-xs whitespace-nowrap" },
                  cell: ({ row }) => `${row.original.username || "默认"}:${row.original.ssh_port || 22}`,
                },
                {
                  id: "agent",
                  header: "管理 Agent",
                  meta: { cellClassName: "font-mono text-xs text-muted-foreground whitespace-nowrap" },
                  cell: ({ row }) =>
                    row.original.cluster && row.original.instance
                      ? `${row.original.cluster}/${row.original.instance}`
                      : "未绑定",
                },
              ]}
            />
          </div>
        </Modal>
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

function DescriptionDialog({
  session,
  credential,
  onClose,
  onDone,
  onError,
}: {
  session: Session
  credential: CredentialResource
  onClose: () => void
  onDone: (updated: CredentialResource) => void
  onError: (message: string) => void
}) {
  const [description, setDescription] = useState(credential.description ?? "")
  const [formError, setFormError] = useState("")
  const [busy, setBusy] = useState(false)
  const runeCount = Array.from(description.trim()).length

  async function submit() {
    const checked = validateCredentialDescriptionInput(description)
    if (checked.error) {
      setFormError(checked.error)
      return
    }
    setBusy(true)
    setFormError("")
    onError("")
    try {
      const updated = await updateCredentialDescription(session, credential.id, checked.value)
      onDone(updated)
    } catch (err) {
      const message = (err as Error).message
      setFormError(message)
      onError(message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <DialogFrame title={`编辑备注 · ${credential.name}`} onClose={onClose}>
      <div className="space-y-3 p-4 text-xs">
        <label className="flex flex-col gap-1.5 text-muted-foreground">
          <div className="flex items-center justify-between gap-2">
            <span>备注（用途、所属系统、机器或维护说明）</span>
            <span className="font-mono text-2xs">{runeCount} / {MAX_CREDENTIAL_DESCRIPTION_LENGTH}</span>
          </div>
          <Input
            value={description}
            onChange={(event) => {
              setDescription(event.target.value)
              if (formError) setFormError("")
            }}
            maxLength={MAX_CREDENTIAL_DESCRIPTION_LENGTH}
            placeholder="例如：浙音网瑞达反代访问凭据、教务主库只读账号（请勿填写密码明文）"
          />
        </label>
        <p className="text-muted-foreground">
          备注会展示在凭据列表名称下方并参与全文检索，支持清空。请勿在备注中填写密码、私钥或 Token 明文。
        </p>
        {formError && <StatusBanner tone="error" compact>{formError}</StatusBanner>}
        <div className="flex justify-end gap-2">
          <Button type="button" onClick={onClose} size="sm">取消</Button>
          <Button type="button" onClick={submit} disabled={busy} variant="primary" size="sm">
            <SaveIcon width={12} height={12} /> {busy ? "保存中" : "保存备注"}
          </Button>
        </div>
      </div>
    </DialogFrame>
  )
}

function VersionDialog({
  credential,
  versions = [],
  version,
  busy,
  verification,
  onSelectVersion,
  onEditDescription,
  onClose,
  onPromote,
}: {
  credential: CredentialResource
  versions?: CredentialVersion[]
  version?: CredentialVersion
  busy: boolean
  verification?: VerificationStatus
  onSelectVersion?: (versionID: string) => void
  onEditDescription?: () => void
  onClose: () => void
  onPromote?: (version: CredentialVersion) => void
}) {
  return (
    <DialogFrame title={`凭据详情 · ${credential.name}`} onClose={onClose}>
      <div className="space-y-3 p-4 text-xs">
        <div className="flex flex-wrap items-start justify-between gap-2 border-b pb-3">
          <div className="min-w-0 flex-1 space-y-0.5">
            <div className="text-2xs text-muted-foreground">备注</div>
            <div className="break-words text-foreground">
              {credential.description || "未填写备注"}
            </div>
          </div>
          {onEditDescription && (
            <Button type="button" size="sm" onClick={onEditDescription}>
              <PencilIcon width={12} height={12} /> 编辑备注
            </Button>
          )}
        </div>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <ReadOnlyField label="凭据编号" value={credential.id} />
          <ReadOnlyField label="更新时间" value={fmtTime(credential.updated_at)} />
          {credential.bindings?.map(binding => <ReadOnlyField key={binding.id} label={`绑定编号 · ${binding.scope.cluster}/${binding.scope.instance}`} value={binding.id} />)}
        </div>
        {versions.length > 0 && onSelectVersion && (
          <div className="space-y-2 border-t pt-3">
            <VersionSummary
              versions={versions}
              selectedVersion={version}
              verification={verification}
              onSelect={onSelectVersion}
            />
            <p className="text-muted-foreground">
              版本用于安全轮换密钥：更新密钥时会先生成待激活版本并验证连通性，确认无误后再无缝切换生效，不影响当前在线业务；日常使用无需关心版本号。
            </p>
          </div>
        )}
        {version && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <ReadOnlyField label="所选版本" value={VERSION_LABELS[version.state]} />
            <ReadOnlyField label="版本编号" value={version.id} />
            <ReadOnlyField label="内容摘要（校验值）" value={version.payload_digest} />
            <ReadOnlyField label="创建时间" value={fmtTime(version.created_at)} />
            {version.promoted_at && <ReadOnlyField label="激活时间" value={fmtTime(version.promoted_at)} />}
          </div>
        )}
        {verification && (
          <div className="rounded-md border-l-2 border-success bg-success/10 px-3 py-2 text-success">
            验证记录：{verification.evidence} 条
          </div>
        )}
        <p className="text-muted-foreground">
          这里只显示凭据元数据与摘要，不显示密钥内容。
        </p>
        <div className="flex justify-end gap-2">
          <Button
            onClick={onClose}
            size="sm"
          >
            关闭
          </Button>
          {version?.state === "staged" && onPromote && (
            <Button
              onClick={() => onPromote(version)}
              disabled={busy}
              variant="primary" size="sm"
            >
              激活版本
            </Button>
          )}
        </div>
      </div>
    </DialogFrame>
  )
}

function VerifyDialog({
  session,
  credential,
  version,
  binding,
  onClose,
  onDone,
  onError,
}: {
  session: Session
  credential: CredentialResource
  version: CredentialVersion
  binding: CredentialBinding
  onClose: () => void
  onDone: (result: CredentialVerificationResponse) => void
  onError: (message: string) => void
}) {
  const [busy, setBusy] = useState(false)
  const [sessionID] = useState(() => randomSession("credential-verify"))
  const scope = binding.scope

  async function submit() {
    setBusy(true)
    onError("")
    try {
      const result = await verifyCredentialVersion(session, credential.id, {
        version_id: version.id,
        session_id: sessionID,
        scope,
      })
      onDone(result)
    } catch (err) {
      onError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <DialogFrame title={`验证暂存版本 · ${credential.name}`} onClose={onClose}>
      <div className="space-y-3 p-4">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <ReadOnlyField label="待验证版本" value={fmtTime(version.created_at)} />
          <ReadOnlyField label="目标 Agent" value={`${scope.cluster}/${scope.instance}`} />
          <ReadOnlyField label="用途" value={USE_LABELS[scope.use] || "按凭据类型推断"} />
        </div>
        <p className="text-xs text-muted-foreground">
          {credential.type === "modelProvider"
            ? "将在目标 Agent 上发起一次真实模型探测，验证通过后再点击「激活」才会下发并替换运行中的模型配置。"
            : "将在此目标验证所选版本，不会激活或替换当前版本。"}
        </p>
        <div className="flex justify-end gap-2">
          <Button
            onClick={onClose}
            size="sm"
          >
            取消
          </Button>
          <Button
            onClick={submit}
            disabled={busy || version.state !== "staged" || binding.state !== "active"}
            variant="primary" size="sm"
          >
            {busy ? "验证中" : "验证版本"}
          </Button>
        </div>
      </div>
    </DialogFrame>
  )
}

function BindingSummary({
  resource,
  version,
  disabled,
  busy = false,
  onVerify,
  onRevoke,
  onManageTargetUsers,
}: {
  resource: CredentialResource
  version?: CredentialVersion
  disabled: boolean
  busy?: boolean
  onVerify: (binding: CredentialBinding) => void
  onRevoke: (binding: CredentialBinding) => void
  onManageTargetUsers?: (binding: CredentialBinding) => void
}) {
  if (!resource.bindings?.length) return <span>暂无目标绑定</span>
  return (
    <div className="flex flex-col gap-1">
      {resource.bindings.map((binding) => (
        <div key={binding.id} className="flex flex-col gap-1.5">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span className="text-foreground">{binding.scope.cluster}/{binding.scope.instance}</span>
            <Badge variant={binding.state === "active" ? "success" : "default"}>
              {stateLabel(binding.state, true)}
            </Badge>
            {binding.scope.use && <span>{USE_LABELS[binding.scope.use]}</span>}
            {binding.scope.namespace && bindingNeedsExplicitNamespace(binding.scope.use) && (
              <span className="font-mono text-2xs">ns:{binding.scope.namespace}</span>
            )}
            {binding.state === "active" && onManageTargetUsers && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-6 px-1.5 text-2xs"
                onClick={() => onManageTargetUsers(binding)}
                title={`查看或添加有权访问 ${binding.scope.cluster}/${binding.scope.instance} 的用户`}
              >
                授权用户
              </Button>
            )}
            {binding.state === "active" && !disabled && version?.state === "staged" && (
              <Button
                onClick={() => onVerify(binding)}
                disabled={busy}
                size="sm"
              >
                验证暂存
              </Button>
            )}
            {binding.state === "active" && !disabled && (
              <Button
                onClick={() => onRevoke(binding)}
                disabled={busy}
                title="解除绑定"
                aria-label="解除绑定"
                variant="danger-outline"
                size="sm"
                icon
              >
                <BanIcon width={12} height={12} />
              </Button>
            )}
          </div>
        </div>
      ))}
    </div>
  )
}

function VersionSummary({ versions, selectedVersion, verification, onSelect }: {
  versions: CredentialVersion[]
  selectedVersion?: CredentialVersion
  verification?: VerificationStatus
  onSelect: (versionID: string) => void
}) {
  if (!versions.length) return <span>暂无可见版本</span>
  return (
    <div className="flex flex-wrap items-center gap-2">
      <label className="inline-flex max-w-full items-center gap-2">
        版本
        <Select aria-label="选择版本" className="min-w-0 py-1 text-sm" value={selectedVersion?.id ?? ""} onChange={e => onSelect(e.target.value)}>
          {versions.map((version, i) => (
            <option key={version.id} value={version.id}>
              第 {versions.length - i} 版 · {VERSION_LABELS[version.state]}
            </option>
          ))}
        </Select>
      </label>
      {verification && <span>验证记录：{verification.evidence} 条</span>}
    </div>
  )
}

function CreateCredentialForm({
  session,
  defaultType = "registry",
  isAdmin = false,
  onCancel,
  onCreated,
  onError,
}: {
  session: Session
  defaultType?: CredentialType
  isAdmin?: boolean
  onCancel: () => void
  onCreated: (resource: CredentialResource) => void
  onError: (message: string) => void
}) {
  const [name, setName] = useState("")
  const [description, setDescription] = useState("")
  const [type, setType] = useState<CredentialType>(defaultType)
  const [scope, setScope] = useState<CredentialScope>(
    defaultType === "modelProvider" && isAdmin ? "platform" : "personal",
  )
  const scopeTouched = useRef(false)
  const [busy, setBusy] = useState(false)

  function handleTypeChange(nextType: CredentialType) {
    setType(nextType)
    if (!scopeTouched.current) {
      setScope(nextType === "modelProvider" && isAdmin ? "platform" : "personal")
    }
  }

  async function submit() {
    if (!name.trim()) return
    const checkedDesc = validateCredentialDescriptionInput(description)
    if (checkedDesc.error) {
      onError(checkedDesc.error)
      return
    }
    setBusy(true)
    onError("")
    try {
      onCreated(
        await createCredential(session, {
          name: name.trim(),
          ...(checkedDesc.value ? { description: checkedDesc.value } : {}),
          scope,
          type,
        }),
      )
    } catch (err) {
      onError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-2 border-b bg-muted/30 px-4 py-3">
      <div className="flex flex-wrap items-end gap-3">
        <label className="flex min-w-44 flex-1 flex-col gap-1 text-xs text-muted-foreground">
          资源名称
          <Input
            value={name}
            onChange={(event) => setName(event.target.value)}
            placeholder={TYPE_NAME_PLACEHOLDERS[type]}
          />
        </label>
        <label className="flex min-w-56 flex-1 flex-col gap-1 text-xs text-muted-foreground">
          备注（可选）
          <Input
            value={description}
            onChange={(event) => setDescription(event.target.value)}
            maxLength={MAX_CREDENTIAL_DESCRIPTION_LENGTH}
            placeholder="用途、所属系统或机器说明（便于检索）"
          />
        </label>
        <label className="flex flex-col gap-1 text-xs text-muted-foreground">
          类型
          <Select
            className="min-w-44"
            value={type}
            onChange={(event) => handleTypeChange(event.target.value as CredentialType)}
          >
            {TYPE_ORDER.map((value) => (
              <option key={value} value={value}>
                {TYPE_LABELS[value]}
              </option>
            ))}
          </Select>
        </label>
        <label className="flex flex-col gap-1 text-xs text-muted-foreground">
          归属
          <Select
            className="min-w-32"
            value={scope}
            onChange={(event) => {
              scopeTouched.current = true
              setScope(event.target.value as CredentialScope)
            }}
          >
            <option value="personal">个人</option>
            <option value="platform">平台</option>
          </Select>
        </label>
        <Button
          onClick={onCancel}
          size="sm"
        >
          取消
        </Button>
        <Button
          onClick={submit}
          disabled={busy || !name.trim()}
          variant="primary" size="sm"
        >
          {busy ? "创建中" : "创建并继续"}
        </Button>
      </div>
      {type === "modelProvider" && (
        <p className="text-xs text-muted-foreground">
          模型服务凭据用于向目标 Agent 下发 AI 助手模型；创建后将自动打开结构化表单填写服务商、模型与 API Key。
        </p>
      )}
    </div>
  )
}

function DialogFrame({
  title,
  children,
  onClose,
}: {
  title: string
  children: React.ReactNode
  onClose: () => void
}) {
  return (
    <Modal title={title} size="lg" onClose={onClose} bodyClassName="p-0">
      {children}
    </Modal>
  )
}

function PayloadDialog({
  session,
  credential,
  onClose,
  onDone,
  onError,
}: {
  session: Session
  credential: CredentialResource
  onClose: () => void
  onDone: (version: CredentialVersion) => void
  onError: (message: string) => void
}) {
  const [mode, setMode] = useState<"form" | "json">("form")
  const [formError, setFormError] = useState("")
  const [rawJson, setRawJson] = useState("")
  const [busy, setBusy] = useState(false)

  // modelProvider fields
  const [providerPreset, setProviderPreset] = useState(MODEL_PROVIDER_PRESETS[0].id)
  const [customProviderId, setCustomProviderId] = useState("")
  const [modelName, setModelName] = useState("")
  const [apiKey, setApiKey] = useState("")
  const [baseURL, setBaseURL] = useState("")

  // registry / git / helm fields
  const [endpoint, setEndpoint] = useState("")
  const [username, setUsername] = useState("")
  const [secretValue, setSecretValue] = useState("")
  const [email, setEmail] = useState("")

  // tls fields
  const [certificate, setCertificate] = useState("")
  const [privateKey, setPrivateKey] = useState("")

  // opaque fields
  const [opaqueEntries, setOpaqueEntries] = useState<OpaquePayloadEntry[]>([{ key: "", value: "" }])

  const activePreset = MODEL_PROVIDER_PRESETS.find((item) => item.id === providerPreset) ?? MODEL_PROVIDER_PRESETS[0]

  function clearSecrets() {
    setRawJson("")
    setApiKey("")
    setSecretValue("")
    setCertificate("")
    setPrivateKey("")
    setOpaqueEntries([{ key: "", value: "" }])
  }

  function buildFormInput(): StructuredCredentialPayloadInput {
    switch (credential.type) {
      case "modelProvider":
        return {
          type: "modelProvider",
          values: {
            providerId: providerPreset === "custom" ? customProviderId : providerPreset,
            modelName,
            apiKey,
            baseURL,
          },
        }
      case "registry":
        return {
          type: "registry",
          values: { server: endpoint, username, password: secretValue, email },
        }
      case "gitToken":
        return {
          type: "gitToken",
          values: { url: endpoint, username, token: secretValue },
        }
      case "helmRepository":
        return {
          type: "helmRepository",
          values: { url: endpoint, username, password: secretValue },
        }
      case "tls":
        return {
          type: "tls",
          values: { certificate, privateKey },
        }
      case "opaque":
        return {
          type: "opaque",
          values: { entries: opaqueEntries },
        }
    }
  }

  async function submit() {
    setFormError("")
    let serialized: string
    if (mode === "json") {
      try {
        JSON.parse(rawJson)
        serialized = rawJson
      } catch {
        setFormError("凭据内容必须是合法 JSON")
        return
      }
    } else {
      try {
        serialized = buildStructuredCredentialPayload(buildFormInput())
      } catch (err) {
        setFormError((err as Error).message)
        return
      }
    }

    setBusy(true)
    onError("")
    try {
      const version = await putCredentialPayload(session, credential.id, serialized)
      clearSecrets()
      onDone(version)
    } catch (err) {
      const message = (err as Error).message
      setFormError(message)
      onError(message)
    } finally {
      clearSecrets()
      setBusy(false)
    }
  }

  function handleClose() {
    clearSecrets()
    onClose()
  }

  return (
    <DialogFrame
      title={`写入新版本 · ${credential.name}（${TYPE_LABELS[credential.type]}）`}
      onClose={handleClose}
    >
      <div className="space-y-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-xs text-muted-foreground">
            内容只发送一次并加密持久化，提交后不会在页面或 API 中回显。
          </p>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            disabled={busy}
            onClick={() => {
              setFormError("")
              setMode((current) => (current === "form" ? "json" : "form"))
            }}
          >
            {mode === "form" ? "切换到高级 JSON" : "返回结构化表单"}
          </Button>
        </div>

        {formError && (
          <StatusBanner tone="error" compact>
            {formError}
          </StatusBanner>
        )}

        {mode === "json" ? (
          <Textarea
            value={rawJson}
            onChange={(event) => setRawJson(event.target.value)}
            rows={10}
            spellCheck={false}
            autoComplete="off"
            className="w-full resize-y font-mono text-xs"
            placeholder={credentialPayloadPlaceholder(credential.type)}
          />
        ) : credential.type === "modelProvider" ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              模型服务商
              <Select
                value={providerPreset}
                onChange={(event) => setProviderPreset(event.target.value)}
              >
                {MODEL_PROVIDER_PRESETS.map((preset) => (
                  <option key={preset.id} value={preset.id}>
                    {preset.label}
                  </option>
                ))}
              </Select>
            </label>
            {providerPreset === "custom" ? (
              <TextField
                label="自定义服务商标识"
                value={customProviderId}
                onChange={setCustomProviderId}
                placeholder="例如 volcengine / moonshot"
              />
            ) : (
              <TextField
                label="模型名称"
                value={modelName}
                onChange={setModelName}
                placeholder={activePreset.modelPlaceholder}
              />
            )}
            {providerPreset === "custom" && (
              <TextField
                label="模型名称"
                value={modelName}
                onChange={setModelName}
                placeholder={activePreset.modelPlaceholder}
              />
            )}
            <label className="flex flex-col gap-1 text-xs text-muted-foreground sm:col-span-2">
              API Key
              <Input
                type="password"
                autoComplete="new-password"
                spellCheck={false}
                value={apiKey}
                onChange={(event) => setApiKey(event.target.value)}
                placeholder="直接填写密钥值，不要使用 {env:...} 等占位符"
              />
            </label>
            <div className="flex flex-col gap-1 sm:col-span-2">
              <TextField
                label="Base URL（可选）"
                value={baseURL}
                onChange={setBaseURL}
                placeholder={activePreset.baseURLPlaceholder}
              />
              <p className="text-2xs text-muted-foreground">
                留空使用服务商默认接口；如使用兼容代理或自定义端点请填写完整 https:// 地址，高级字段（如 image_model）可切换高级 JSON。
              </p>
            </div>
          </div>
        ) : credential.type === "registry" ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <TextField
              label="镜像仓库地址"
              value={endpoint}
              onChange={setEndpoint}
              placeholder="registry.example.com"
            />
            <TextField
              label="用户名"
              value={username}
              onChange={setUsername}
              placeholder="deploy"
            />
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              密码
              <Input
                type="password"
                autoComplete="new-password"
                value={secretValue}
                onChange={(event) => setSecretValue(event.target.value)}
                placeholder="输入仓库密码或访问令牌"
              />
            </label>
            <TextField
              label="邮箱（可选）"
              value={email}
              onChange={setEmail}
              placeholder="ops@example.com"
            />
          </div>
        ) : credential.type === "gitToken" ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <TextField
                label="Git 仓库地址"
                value={endpoint}
                onChange={setEndpoint}
                placeholder="https://git.example.com/org/repo.git"
              />
            </div>
            <TextField
              label="用户名"
              value={username}
              onChange={setUsername}
              placeholder="git-bot"
            />
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              访问令牌（Token）
              <Input
                type="password"
                autoComplete="new-password"
                value={secretValue}
                onChange={(event) => setSecretValue(event.target.value)}
                placeholder="输入 Personal Access Token"
              />
            </label>
          </div>
        ) : credential.type === "helmRepository" ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <TextField
                label="Helm 仓库地址"
                value={endpoint}
                onChange={setEndpoint}
                placeholder="https://charts.example.com"
              />
            </div>
            <TextField
              label="用户名"
              value={username}
              onChange={setUsername}
              placeholder="helm-bot"
            />
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              密码
              <Input
                type="password"
                autoComplete="new-password"
                value={secretValue}
                onChange={(event) => setSecretValue(event.target.value)}
                placeholder="输入仓库密码"
              />
            </label>
          </div>
        ) : credential.type === "tls" ? (
          <div className="space-y-3">
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              TLS 证书（PEM）
              <Textarea
                value={certificate}
                onChange={(event) => setCertificate(event.target.value)}
                rows={4}
                spellCheck={false}
                autoComplete="off"
                className="w-full resize-y font-mono text-xs"
                placeholder="-----BEGIN CERTIFICATE-----"
              />
            </label>
            <label className="flex flex-col gap-1 text-xs text-muted-foreground">
              TLS 私钥（PEM）
              <Textarea
                value={privateKey}
                onChange={(event) => setPrivateKey(event.target.value)}
                rows={4}
                spellCheck={false}
                autoComplete="off"
                className="w-full resize-y font-mono text-xs"
                placeholder="-----BEGIN PRIVATE KEY-----"
              />
            </label>
          </div>
        ) : (
          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <span>键值对（数据库可填 connection_uri，主机 SSH 可使用下方模板）</span>
              <div className="flex flex-wrap items-center gap-1.5">
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    setOpaqueEntries([
                      { key: "username", value: "root" },
                      { key: "password", value: "" },
                    ])
                  }
                >
                  主机 SSH（密码）
                </Button>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    setOpaqueEntries([
                      { key: "username", value: "root" },
                      { key: "private_key", value: "" },
                      { key: "passphrase", value: "" },
                    ])
                  }
                >
                  主机 SSH（私钥）
                </Button>
                <Button
                  type="button"
                  size="sm"
                  onClick={() => setOpaqueEntries((current) => [...current, { key: "", value: "" }])}
                >
                  <PlusIcon width={12} height={12} /> 添加键值
                </Button>
              </div>
            </div>
            {opaqueEntries.map((entry, index) => {
              const isPrivateKey = /private[_-]?key/i.test(entry.key)
              const isPlainField = /^username$/i.test(entry.key.trim())
              return (
                <div key={index} className="grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.4fr)_auto]">
                  <Input
                    value={entry.key}
                    onChange={(event) =>
                      setOpaqueEntries((current) =>
                        current.map((item, idx) => (idx === index ? { ...item, key: event.target.value } : item)),
                      )
                    }
                    placeholder="键名，例如 username / password / connection_uri"
                  />
                  {isPrivateKey ? (
                    <Textarea
                      rows={4}
                      className="w-full resize-y font-mono text-xs"
                      value={entry.value}
                      onChange={(event) =>
                        setOpaqueEntries((current) =>
                          current.map((item, idx) => (idx === index ? { ...item, value: event.target.value } : item)),
                        )
                      }
                      placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                    />
                  ) : (
                    <Input
                      type={isPlainField ? "text" : "password"}
                      autoComplete="new-password"
                      value={entry.value}
                      onChange={(event) =>
                        setOpaqueEntries((current) =>
                          current.map((item, idx) => (idx === index ? { ...item, value: event.target.value } : item)),
                        )
                      }
                      placeholder={isPlainField ? "登录用户名，例如 root" : "密钥值（提交后不回显）"}
                    />
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    disabled={opaqueEntries.length <= 1}
                    onClick={() =>
                      setOpaqueEntries((current) => current.filter((_, idx) => idx !== index))
                    }
                  >
                    移除
                  </Button>
                </div>
              )
            })}
          </div>
        )}

        <div className="flex justify-end gap-2">
          <Button type="button" onClick={handleClose} size="sm">
            取消
          </Button>
          <Button
            type="button"
            onClick={submit}
            disabled={busy || (mode === "json" && !rawJson.trim())}
            variant="primary"
            size="sm"
          >
            <SaveIcon width={14} height={14} /> {busy ? "写入中" : "写入暂存版本"}
          </Button>
        </div>
      </div>
    </DialogFrame>
  )
}

function BindingDialog({
  session,
  targets,
  initialTarget,
  credential,
  onClose,
  onDone,
  onError,
}: {
  session: Session
  targets: Target[]
  initialTarget?: Target
  credential: CredentialResource
  onClose: () => void
  onDone: (binding: CredentialBinding, message: string) => void
  onError: (message: string) => void
}) {
  const activeBoundKeys = useMemo(
    () =>
      new Set(
        (credential.bindings ?? [])
          .filter((b) => b.state === "active")
          .map((b) => `${b.scope.cluster}/${b.scope.instance}`),
      ),
    [credential.bindings],
  )
  const [selectedTargetKey, setSelectedTargetKey] = useState<string>(() => {
    if (initialTarget?.key && targets.some((t) => t.key === initialTarget.key)) {
      return initialTarget.key
    }
    const unbound = targets.find((t) => !activeBoundKeys.has(t.key))
    return unbound?.key ?? targets[0]?.key ?? ""
  })
  const selectedTarget = useMemo(
    () => targets.find((t) => t.key === selectedTargetKey) ?? initialTarget ?? targets[0],
    [targets, selectedTargetKey, initialTarget],
  )
  const [selectedUse, setSelectedUse] = useState<CredentialUse>(TYPE_USES[credential.type])
  const use = selectedUse
  const needsExplicitNamespace = bindingNeedsExplicitNamespace(use)
  const [namespace, setNamespace] = useState(() => defaultBindingNamespace(TYPE_USES[credential.type]))
  const [requiredKeys, setRequiredKeys] = useState("")
  const [busy, setBusy] = useState(false)

  async function submit() {
    if (!selectedTarget) {
      onError("请先选择目标 Agent")
      return
    }
    let scope: CredentialBindingScope
    try {
      scope = buildBindingScope(selectedTarget, {
        use,
        namespace: needsExplicitNamespace ? namespace : defaultBindingNamespace(use),
        requiredKeys,
      })
    } catch (err) {
      onError((err as Error).message)
      return
    }
    setBusy(true)
    onError("")
    try {
      const binding = await bindCredentialToTarget(session, credential.id, scope)
      onDone(binding, `已绑定 ${credential.name} 到 ${selectedTarget.cluster}/${selectedTarget.instance}`)
    } catch (err) {
      onError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <DialogFrame title={`绑定目标 Agent · ${credential.name}`} onClose={onClose}>
      <div className="grid grid-cols-1 gap-3 p-4 sm:grid-cols-2">
        {targets.length > 1 ? (
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            目标 Agent
            <Select
              aria-label="绑定目标 Agent"
              value={selectedTargetKey}
              onChange={(event) => setSelectedTargetKey(event.target.value)}
            >
              {targets.map((item) => (
                <option key={item.key} value={item.key}>
                  {item.cluster}/{item.instance}
                  {item.status === "offline" ? "（离线）" : ""}
                  {activeBoundKeys.has(item.key) ? " · 已绑定" : ""}
                </option>
              ))}
            </Select>
          </label>
        ) : (
          <ReadOnlyField
            label="目标 Agent"
            value={selectedTarget ? `${selectedTarget.cluster}/${selectedTarget.instance}` : "-"}
          />
        )}
        {credential.type === "opaque" ? (
          <label className="flex flex-col gap-1 text-xs text-muted-foreground">
            用途
            <Select value={use} onChange={(event) => setSelectedUse(event.target.value as CredentialUse)}>
              <option value="opaqueSecret">Opaque Secret</option>
              <option value="database">数据库连接</option>
            </Select>
          </label>
        ) : <ReadOnlyField label="用途" value={USE_LABELS[use]} />}
        {needsExplicitNamespace ? (
          <>
            <TextField
              label="Secret namespace"
              value={namespace}
              onChange={setNamespace}
              placeholder="例如 agents-test"
            />
            <p className="text-xs text-muted-foreground sm:col-span-2">
              请填写目标 Agent 已获 Kubernetes RBAC 授权、可创建临时 Secret 的 namespace。绑定并激活后，拥有该目标权限的用户即可在运行期安全引用（不暴露明文）。
            </p>
          </>
        ) : (
          <p className="rounded-md bg-muted/30 px-3 py-2 text-xs text-muted-foreground sm:col-span-2">
            模型服务凭据会直接加密下发到目标 Agent 的运行时模型配置（settings.json），不创建 Kubernetes Secret；激活后拥有该目标权限的用户即可使用 AI 助手。
          </p>
        )}
        {use === "opaqueSecret" && (
          <div className="flex flex-col gap-1 sm:col-span-2">
            <TextField
              label="required keys（可选，逗号分隔）"
              value={requiredKeys}
              onChange={setRequiredKeys}
              placeholder="例如 DB_URL,DB_PASSWORD"
            />
            <p className="text-xs text-muted-foreground">
              填写后，验证要求版本内容的键集合与之完全相等；不填则按版本内容推断。只填键名，不要填值。
            </p>
          </div>
        )}
        <div className="flex justify-end gap-2 sm:col-span-2">
          <Button type="button" onClick={onClose} size="sm">
            取消
          </Button>
          <Button
            type="button"
            onClick={submit}
            disabled={busy || !selectedTarget || (needsExplicitNamespace && !namespace.trim())}
            variant="primary" size="sm"
          >
            <ShieldIcon width={14} height={14} /> {busy ? "绑定中" : "确认绑定"}
          </Button>
        </div>
      </div>
    </DialogFrame>
  )
}

function TextField({
  label,
  value,
  onChange,
  placeholder,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  placeholder?: string
}) {
  return (
    <label className="flex flex-col gap-1 text-xs text-muted-foreground">
      {label}
      <Input
        value={value}
        onChange={(event) => onChange(event.target.value)}
        placeholder={placeholder}
      />
    </label>
  )
}

function ReadOnlyField({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex flex-col gap-1 text-xs text-muted-foreground">
      {label}
      <div className="min-h-9 rounded-md border border-input bg-muted/40 px-3 py-2 break-all text-sm text-foreground">{value}</div>
    </div>
  )
}
