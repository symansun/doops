"use client"

import type React from "react"
import { useMemo, useRef, useState } from "react"
import type { Session, Target } from "@/lib/core/client"
import {
  bindCredentialToTarget,
  buildBindingScope,
  createCredential,
  putCredentialPayload,
  updateCredentialDescription,
  verifyCredentialVersion,
  type CredentialBinding,
  type CredentialBindingScope,
  type CredentialResource,
  type CredentialScope,
  type CredentialType,
  type CredentialUse,
  type CredentialVerificationResponse,
  type CredentialVersion,
} from "@/lib/credentials/credentials"
import {
  MAX_CREDENTIAL_DESCRIPTION_LENGTH,
  MODEL_PROVIDER_PRESETS,
  bindingNeedsExplicitNamespace,
  buildStructuredCredentialPayload,
  credentialPayloadPlaceholder,
  defaultBindingNamespace,
  validateCredentialDescriptionInput,
  type OpaquePayloadEntry,
  type StructuredCredentialPayloadInput,
} from "@/lib/credentials/credential-workflow"
import { formatDateTime } from "@/lib/core/format"
import { randomSession } from "@/lib/core/gateway"
import { BanIcon, PencilIcon, PlusIcon, SaveIcon, ShieldIcon } from "../shared/icons"
import {
  Badge,
  Button,
  DataTable,
  Input,
  Modal,
  Select,
  StatusBanner,
  Textarea,
} from "../ui"

export const TYPE_ORDER: readonly CredentialType[] = [
  "modelProvider",
  "registry",
  "opaque",
  "helmRepository",
  "gitToken",
  "tls",
]

export const TYPE_LABELS: Record<CredentialType, string> = {
  registry: "镜像仓库",
  tls: "TLS 证书",
  opaque: "通用密钥",
  helmRepository: "Helm 仓库",
  gitToken: "Git 令牌",
  modelProvider: "模型服务",
}

export const TYPE_NAME_PLACEHOLDERS: Record<CredentialType, string> = {
  modelProvider: "model-openai",
  registry: "registry-prod",
  opaque: "db-prod",
  helmRepository: "helm-charts",
  gitToken: "git-repo",
  tls: "tls-ingress",
}

export const USE_LABELS: Record<CredentialUse, string> = {
  imagePull: "拉取镜像",
  gitCheckout: "读取代码",
  helmPull: "拉取 Helm 包",
  tls: "TLS 证书",
  opaqueSecret: "通用密钥",
  database: "数据库连接",
  modelProvider: "调用模型",
}

export const VERSION_LABELS: Record<CredentialVersion["state"], string> = {
  staged: "待激活",
  active: "使用中",
  superseded: "已替换",
  revoked: "已吊销",
}

export function stateLabel(state: string, binding = false) {
  switch (state) {
    case "active":
      return binding ? "已绑定" : "已启用"
    case "revoking":
      return binding ? "解除中" : "吊销中"
    case "revoked":
      return binding ? "已解除" : "已吊销"
    default:
      return "状态未知"
  }
}

export const TYPE_USES: Record<CredentialType, CredentialUse> = {
  registry: "imagePull",
  tls: "tls",
  opaque: "opaqueSecret",
  helmRepository: "helmPull",
  gitToken: "gitCheckout",
  modelProvider: "modelProvider",
}

export interface BoundMachineRef {
  asset_id: string
  name: string
  address?: string
  cluster?: string
  instance?: string
  username?: string
  ssh_port?: number
}

export interface VerificationStatus {
  status: string
  evidence: number
}

export const fmtTime = (value?: string) => formatDateTime(value, { fallback: "-" })

export function BoundMachinesModal({
  credential,
  machines,
  onClose,
}: {
  credential: CredentialResource
  machines: BoundMachineRef[]
  onClose: () => void
}) {
  const [machineQuery, setMachineQuery] = useState("")
  return (
    <Modal
      title={`使用凭据「${credential.name}」的机器（${machines.length} 台）`}
      description="以下机器已绑定此受管 SSH 凭据；轮换或吊销该凭据会直接影响这些机器的巡检与连接。"
      size="lg"
      onClose={onClose}
      footer={
        <div className="flex justify-end">
          <Button type="button" onClick={onClose}>关闭</Button>
        </div>
      }
    >
      <div className="space-y-3">
        {machines.length > 5 && (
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
          data={machines.filter((m) => {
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
  )
}

export function DescriptionDialog({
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
            placeholder="例如：入口反向代理访问凭据、业务主库只读账号（请勿填写密码明文）"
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

export function VersionDialog({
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

export function VerifyDialog({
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

export function BindingSummary({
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

export function VersionSummary({ versions, selectedVersion, verification, onSelect }: {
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

export function CreateCredentialForm({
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

export function DialogFrame({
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

export function PayloadDialog({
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

export function BindingDialog({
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

export function TextField({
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

export function ReadOnlyField({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex flex-col gap-1 text-xs text-muted-foreground">
      {label}
      <div className="min-h-9 rounded-md border border-input bg-muted/40 px-3 py-2 break-all text-sm text-foreground">{value}</div>
    </div>
  )
}
