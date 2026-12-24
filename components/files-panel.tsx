"use client"

import { copyToClipboard } from "@/lib/clipboard"
import {
  Badge,
  Button,
  buttonVariants,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Input,
  SegmentedControl,
  Select,
  StatusBanner,
} from "./ui"
import { Markdown } from "./markdown"
import { cn } from "@/lib/cn"
import { SessionInput } from "./session-input"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import dynamic from "next/dynamic"
import { BookOpen, Cloud, FileText, HardDrive, ListTree, RefreshCw, ShieldAlert, Sparkles } from "lucide-react"
import { extractMarkdownToc } from "@/lib/markdown-render"
import type { EditorCursorStats } from "./file-markdown-editor"
import { apiRequest } from "@/lib/api-client"
import { callTool, extractText, sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { TOOLS } from "@/lib/gateway"
import type { AiFollowUpRequest } from "@/lib/console-navigation"
import {
  DEFAULT_FILE_LIBRARY_ROOT,
  FILE_LIBRARY_QUICK_DIRS,
  absolutePathUnderRoot,
  buildAskAiWithFilePrompt,
  buildFileLibraryProbeCommand,
  isImageFile,
  isMarkdownFile,
  isPdfFile,
  isTextEditableFile,
  isVulnReportCandidate,
  joinPathUnderRoot,
  mimeTypeForPath,
  parentPathUnderRoot,
  parseFileLibraryProbeOutput,
  relativePathUnderRoot,
  type FileBrowserScope,
  type FileLibraryStatus,
} from "@/lib/file-library"
import {
  buildFileLibraryDownloadUrl,
  fetchFileLibraryBinding,
  listFileLibraryObjects,
  mutateFileLibraryBinding,
  presignFileLibraryGet,
  runFileLibraryObjectAction,
  syncFileLibraryObjectToAgent,
  uploadFileToOSS,
  type FileLibraryBindingResponse,
} from "@/lib/file-library-oss"
import { buildVulnReportImportPrompt } from "@/lib/security/vulnerabilities-core"
import { workspaceRootPath } from "@/lib/workspace-path"
import { listDirectoryCommand, parseDirectoryListing } from "@/lib/files-listing"
import {
  assembleReadChunkCommand,
  assembleStatCommand,
  assembleUploadCommand,
  decodeBase64,
  encodeBase64Chunk,
  MAX_TRANSFER_BYTES,
  parseSentinelBlock,
  parseStatBlock,
  parseUploadReceipt,
  partFileName,
  planUploadParts,
  randomUploadId,
  sha256Hex,
  shq,
  TRANSFER_CHUNK_BYTES,
  UPLOAD_PARTS_DIR,
  B64_BEGIN,
  B64_END,
} from "@/lib/files-transfer"
import { appendShellOutput, shellResultOutcome } from "@/lib/shell-blocks"
import {
  cleanResultText,
  cleanWorkspaceRequest,
  EMPTY_MAINTENANCE_LOG,
  maintenanceFailure,
  maintenanceOutput,
  type MaintenanceLog,
} from "@/lib/files-maintenance"
import { formatBytes, friendlyFileError } from "@/lib/files-errors"
import {
  FileIcon,
  FolderIcon,
  SaveIcon,
  RefreshIcon,
  PlusIcon,
  ChevronRightIcon,
  UploadIcon,
  FolderUpIcon,
  CopyIcon,
  CheckIcon,
  TrashIcon,
  DownloadIcon,
  PencilIcon,
  FolderPlusIcon,
} from "./icons"
import { useAppDialog } from "./app-dialog"

interface Entry {
  name: string
  isDir: boolean
  size?: number
  etag?: string
}

interface UploadProgress {
  total: number
  done: number
  current: string
  detail: string
  percent?: number
  failed: number
  active: boolean
  stopping: boolean
}

interface UploadItem {
  file: File
  rel: string
  path: string
}

type MarkdownViewMode = "preview" | "edit" | "split"

interface OpenBinaryMeta {
  path: string
  size: number
  kind: "image" | "pdf" | "binary"
  blobUrl?: string
  presignedUrl?: string
  loading?: boolean
  error?: string
}

interface OpaqueCredentialOption {
  name: string
  scope: string
  state: string
}

const MAX_INLINE_BYTES = 256 * 1024
const MAX_PREVIEW_BYTES = 16 * 1024 * 1024
const ONE_GIB = 1024 * 1024 * 1024
const TEXT_EXT =
  /\.(txt|md|markdown|mdx|json|ya?ml|toml|ini|conf|cfg|env|sh|bash|zsh|py|js|ts|tsx|jsx|go|rs|java|c|h|cpp|cs|rb|php|sql|html?|css|scss|xml|csv|log|gitignore|dockerfile|properties|lock)$/i

function looksTextual(file: File) {
  if (file.size > MAX_INLINE_BYTES) return false
  if (TEXT_EXT.test(file.name)) return true
  return !/\.[a-z0-9]+$/i.test(file.name) || file.type.startsWith("text/") || file.type === "application/json"
}

function parentDir(dir: string) {
  const trimmed = dir.replace(/\/+$/, "")
  const idx = trimmed.lastIndexOf("/")
  return idx <= 0 ? "/" : trimmed.slice(0, idx)
}

const FileMarkdownEditor = dynamic(
  () => import("./file-markdown-editor").then((m) => m.FileMarkdownEditor),
  {
    ssr: false,
    loading: () => (
      <div className="flex h-full items-center justify-center bg-background text-xs text-muted-foreground">
        正在加载编辑器…
      </div>
    ),
  },
)

const OPS_DOC_TEMPLATES: ReadonlyArray<{
  id: string
  label: string
  suggestedName: string
  body: string
}> = [
  {
    id: "runbook",
    label: "应急预案（Runbook）",
    suggestedName: "knowledge/runbooks/service-runbook.md",
    body: `# 服务应急处置预案

> [!IMPORTANT]
> 执行任何变更操作前，请确认当前目标集群、命名空间与回滚基线。

## 1. 适用场景与触发告警
- **关联系统**：填写业务系统或微服务名称
- **触发条件**：例如 5xx 比例升高、Pod CrashLoopBackOff 或探活超时

## 2. 快速止血与排查步骤
1. 核查工作负载状态与最近事件：
\`\`\`bash
kubectl get pods -n prod
kubectl get events -n prod --sort-by=.lastTimestamp | tail -n 20
\`\`\`
2. 检查上游依赖与资源水位，定位近期变更版本。

## 3. 恢复与回滚验证
- [ ] 核心接口探活恢复 200
- [ ] 错误率与延迟回归基线
`,
  },
  {
    id: "postmortem",
    label: "事故复盘（Postmortem）",
    suggestedName: "knowledge/postmortems/incident-postmortem.md",
    body: `# 线上故障复盘报告

## 1. 故障摘要
- **影响时间**：YYYY-MM-DD HH:MM ~ HH:MM
- **影响范围**：受影响业务系统与用户面表现
- **根因结论**：一句话概括直接触发因素与深层根因

## 2. 处置时间线
| 时间点 | 关键事件与操作 |
| :--- | :--- |
| HH:MM | 监控告警触发并介入排查 |
| HH:MM | 完成止血恢复与业务验证 |

## 3. 改进项（Action Items）
- [ ] 补齐巡检告警覆盖与自动化自愈预案
- [ ] 收敛变更发布门禁与容量余量
`,
  },
  {
    id: "baseline",
    label: "安全与配置基线（Baseline）",
    suggestedName: "knowledge/baselines/security-baseline.md",
    body: `# 主机与集群安全基线清单

> [!NOTE]
> 本文档供日常运维核查与 AI 助手（mcp_doops_kb_read）在安全巡检时只读对照。

## 1. 访问与凭据规范
- 严禁在脚本、环境变量或文档中硬编码明文密码与私钥，统一绑定托管凭据。
- 生产节点 SSH 仅放行受控跳板或 Agent 隧道访问。

## 2. 例行核查项
| 检查维度 | 基线要求 | 核查命令 / 方式 |
| :--- | :--- | :--- |
| 特权容器 | 禁止非必要 privileged 容器 | 集群安全巡检 |
| 证书有效期 | 剩余有效期不少于 15 天 | 网站探活监控 |
`,
  },
  {
    id: "architecture",
    label: "架构与拓扑说明（Architecture）",
    suggestedName: "knowledge/architecture/system-topology.md",
    body: `# 业务系统架构与依赖拓扑

## 1. 核心链路拓扑
\`\`\`mermaid
flowchart LR
  Ingress[入口网关] --> App[核心业务服务]
  App --> Cache[(缓存集群)]
  App --> Store[(持久化存储)]
\`\`\`

## 2. 关键依赖与容量说明
- **核心入口域名**：填写正式域名与证书托管位置
- **下游外部依赖**：列出关键第三方接口与降级策略
`,
  },
]

function FileMarkdownPreview({
  content,
  fullWidth,
  showToc,
}: {
  content: string
  fullWidth: boolean
  showToc: boolean
}) {
  const scrollRef = useRef<HTMLDivElement>(null)
  const toc = useMemo(() => extractMarkdownToc(content), [content])

  function jumpToHeading(id: string) {
    const container = scrollRef.current
    if (!container) return
    const targetEl = container.querySelector<HTMLElement>(`#${CSS.escape(id)}`)
    if (targetEl) {
      targetEl.scrollIntoView({ behavior: "smooth", block: "start" })
    }
  }

  return (
    <div className="flex h-full min-h-0 min-w-0 bg-background">
      <div ref={scrollRef} className="min-h-0 min-w-0 flex-1 overflow-y-auto px-5 py-4 sm:px-6">
        <div className={cn(fullWidth && "mx-auto max-w-4xl")}>
          {content.trim() ? (
            <Markdown content={content} variant="document" allowImages={false} />
          ) : (
            <div className="flex min-h-40 items-center justify-center rounded-lg bg-muted/30 px-4 py-10 text-center text-sm text-muted-foreground">
              预览区：输入 Markdown、代码块或 Mermaid 图表即可实时渲染
            </div>
          )}
        </div>
      </div>

      {showToc && toc.length > 0 && (
        <aside
          aria-label="文档目录大纲"
          className="hidden w-52 shrink-0 flex-col border-l bg-card/35 lg:flex"
        >
          <div className="flex items-center justify-between border-b px-3 py-2">
            <span className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
              <ListTree aria-hidden="true" className="size-3.5 text-primary" />
              目录大纲
            </span>
            <Badge variant="outline">{toc.length}</Badge>
          </div>
          <nav className="min-h-0 flex-1 space-y-0.5 overflow-y-auto p-2">
            {toc.map((item) => (
              <button
                key={item.id}
                type="button"
                onClick={() => jumpToHeading(item.id)}
                title={item.text}
                className={cn(
                  "block w-full truncate rounded-md py-1 pr-2 text-left text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground",
                  item.level === 1 && "pl-2 font-medium text-foreground/95",
                  item.level === 2 && "pl-3.5",
                  item.level === 3 && "pl-5 text-2xs",
                  item.level >= 4 && "pl-6.5 text-2xs",
                )}
              >
                {item.text}
              </button>
            ))}
          </nav>
        </aside>
      )}
    </div>
  )
}

interface FilesWorkspaceCache {
  scope: FileBrowserScope
  libraryCwd: string
  sandboxCwd: string
  openPath: string | null
  content: string
  dirty: boolean
  drafts: Map<string, string>
}

const filesCacheBySession = new WeakMap<object, Map<string, FilesWorkspaceCache>>()

function getFilesWorkspaceCache(session: Session, targetKey: string): FilesWorkspaceCache {
  let byScope = filesCacheBySession.get(session)
  if (!byScope) {
    byScope = new Map()
    filesCacheBySession.set(session, byScope)
  }
  let cache = byScope.get(targetKey)
  if (!cache) {
    cache = {
      scope: "library",
      libraryCwd: DEFAULT_FILE_LIBRARY_ROOT,
      sandboxCwd: "",
      openPath: null,
      content: "",
      dirty: false,
      drafts: new Map(),
    }
    byScope.set(targetKey, cache)
  }
  return cache
}

export function FilesPanel({
  session,
  target,
  sessionId,
  initialFilePath,
  onInitialFileConsumed,
  onAskAiFollowUp,
  onSessionChange,
  onRunningChange,
}: {
  session: Session
  target: Target
  sessionId: string
  initialFilePath?: string | null
  onInitialFileConsumed?: () => void
  onAskAiFollowUp?: (request: AiFollowUpRequest) => void
  onSessionChange?: (id: string) => void
  onRunningChange?: (running: boolean) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const cache = useMemo(() => getFilesWorkspaceCache(session, target.key), [session, target.key])
  const [scope, setScope] = useState<FileBrowserScope>(() => cache.scope)
  const [ossBinding, setOssBinding] = useState<FileLibraryBindingResponse | null>(null)
  const [bindingLoading, setBindingLoading] = useState(true)
  const [libraryStatus, setLibraryStatus] = useState<FileLibraryStatus>({
    root: DEFAULT_FILE_LIBRARY_ROOT,
    persistent: false,
    fstype: "",
    freeBytes: 0,
    totalBytes: 0,
    mountPoint: "",
    probed: false,
  })

  const isOssMode = scope === "library" && ossBinding?.mode === "oss" && Boolean(ossBinding.binding)
  const maxUploadBytes = isOssMode
    ? ossBinding?.max_upload_bytes || ONE_GIB
    : MAX_TRANSFER_BYTES
  const sandboxRoot = workspaceRootPath(sessionId)
  const activeRoot = scope === "library" ? (isOssMode ? DEFAULT_FILE_LIBRARY_ROOT : libraryStatus.root) : sandboxRoot || ""

  const [cwd, setCwd] = useState(() =>
    cache.scope === "library" ? cache.libraryCwd || DEFAULT_FILE_LIBRARY_ROOT : cache.sandboxCwd || sandboxRoot || "",
  )
  const [entries, setEntries] = useState<Entry[]>([])
  const [listBusy, setListBusy] = useState(false)
  const [listErr, setListErr] = useState("")

  const [openPath, setOpenPath] = useState<string | null>(() => cache.openPath)
  const [content, setContent] = useState(() => cache.content)
  const [dirty, setDirty] = useState(() => cache.dirty)
  const [binaryMeta, setBinaryMeta] = useState<OpenBinaryMeta | null>(null)
  const [mdMode, setMdMode] = useState<MarkdownViewMode>("preview")
  const [showToc, setShowToc] = useState(true)
  const [cursorStats, setCursorStats] = useState<EditorCursorStats | null>(null)
  const drafts = useRef(cache.drafts)
  drafts.current = cache.drafts
  const [busy, setBusy] = useState(false)
  const [syncingAgent, setSyncingAgent] = useState(false)
  const [status, setStatus] = useState<{ kind: "ok" | "err"; text: string } | null>(null)

  const [upload, setUpload] = useState<UploadProgress | null>(null)
  const [showCmd, setShowCmd] = useState(false)
  const [copied, setCopied] = useState(false)
  const [maint, setMaint] = useState<({ running: boolean } & MaintenanceLog) | null>(null)
  const [dragging, setDragging] = useState(false)
  const dragDepth = useRef(0)
  const [retryItems, setRetryItems] = useState<UploadItem[]>([])

  // 管理员 OSS Bucket 绑定配置对话框
  const [bindDialogOpen, setBindDialogOpen] = useState(false)
  const [bindBucket, setBindBucket] = useState("")
  const [bindPrefix, setBindPrefix] = useState("")
  const [bindCredRef, setBindCredRef] = useState("")
  const [bindMaxBytes, setBindMaxBytes] = useState(String(ONE_GIB))
  const [bindPathStyle, setBindPathStyle] = useState("true")
  const [bindAutoCreate, setBindAutoCreate] = useState("true")
  const [bindBusy, setBindBusy] = useState(false)
  const [bindError, setBindError] = useState("")
  const [opaqueCreds, setOpaqueCreds] = useState<OpaqueCredentialOption[]>([])

  const uploadAbort = useRef<AbortController | null>(null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const dirInputRef = useRef<HTMLInputElement>(null)
  const blobUrlRef = useRef<string | null>(null)
  const { prompt, confirm, dialog } = useAppDialog()

  const revokePreviewBlob = useCallback(() => {
    if (blobUrlRef.current) {
      URL.revokeObjectURL(blobUrlRef.current)
      blobUrlRef.current = null
    }
  }, [])

  useEffect(() => () => revokePreviewBlob(), [revokePreviewBlob])

  useEffect(() => {
    cache.scope = scope
    if (scope === "library") cache.libraryCwd = cwd
    else cache.sandboxCwd = cwd
    cache.openPath = openPath
    cache.content = content
    cache.dirty = dirty
  }, [cache, scope, cwd, openPath, content, dirty])

  const activeOp = Boolean(busy || upload?.active || maint?.running || syncingAgent)
  const locked = busy || Boolean(upload?.active) || Boolean(maint?.running) || syncingAgent
  const [draftTick, setDraftTick] = useState(0)
  const touchDrafts = useCallback(() => setDraftTick((tick) => tick + 1), [])
  const editor = useRef({ openPath, content })
  editor.current = { openPath, content }
  const listRequest = useRef(0)

  useEffect(() => {
    onRunningChange?.(activeOp)
    return () => onRunningChange?.(false)
  }, [activeOp, onRunningChange])

  const runShell = useCallback(
    async (command: string, signal?: AbortSignal): Promise<{ output: string; error: string }> => {
      const state = { output: "", progress: "" }
      let error = ""
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.shell,
          arguments: { session_id: sessionId, command },
          signal,
        },
        (ev) => {
          if (ev.type === "output") {
            const next = appendShellOutput(state, ev.data)
            state.output = next.output
            state.progress = next.progress
          } else if (ev.type === "result") {
            const outcome = shellResultOutcome(extractText(ev.result))
            if (!outcome.ok) error = outcome.text
          } else if (ev.type === "error") {
            error = ev.error
          }
        },
      )
      return { output: state.output, error }
    },
    [session, target.cluster, target.instance, sessionId],
  )

  const list = useCallback(
    async (dir: string, overrideRoot?: string, forceOss?: boolean) => {
      const request = ++listRequest.current
      const stale = () => request !== listRequest.current
      const useOss = forceOss ?? isOssMode
      const rootToUse = overrideRoot || (useOss ? DEFAULT_FILE_LIBRARY_ROOT : activeRoot)
      setListBusy(true)
      setListErr("")
      try {
        const safeRel = relativePathUnderRoot(rootToUse, dir)
        if (safeRel === null || !rootToUse) {
          setEntries([])
          setListErr("目录路径无效")
          return
        }
        const remoteDir = safeRel ? `${rootToUse}/${safeRel}` : rootToUse
        if (useOss) {
          const res = await listFileLibraryObjects(target.cluster, target.instance, safeRel)
          if (stale()) return
          setEntries(
            (res.entries || []).map((e) => ({
              name: e.name,
              isDir: e.is_dir,
              size: e.size,
              etag: e.etag,
            })),
          )
          setCwd(remoteDir)
          return
        }
        let buf = ""
        await callTool(
          session,
          {
            cluster: target.cluster,
            instance: target.instance,
            tool: TOOLS.shell,
            arguments: { session_id: sessionId, command: listDirectoryCommand(rootToUse, remoteDir) },
          },
          (ev) => {
            if (ev.type === "output") buf += ev.data
            else if (ev.type === "error" && !stale()) setListErr(ev.error)
          },
        )
        if (stale()) return
        const parsed = parseDirectoryListing(buf)
        if (parsed.error) setListErr(parsed.error)
        setEntries(parsed.entries)
        setCwd(remoteDir)
      } catch (err) {
        if (!stale()) setListErr(friendlyFileError((err as Error).message))
      } finally {
        if (!stale()) setListBusy(false)
      }
    },
    [session, target.cluster, target.instance, sessionId, activeRoot, isOssMode],
  )

  // 初始化：优先查询该 Agent 是否绑定 OSS Bucket；未绑定则探测本地 PVC 根目录
  const loadBindingAndInit = useCallback(async () => {
    if (scope === "sandbox") {
      const root = workspaceRootPath(sessionId) || ""
      const startDir = root && relativePathUnderRoot(root, cache.sandboxCwd) !== null ? cache.sandboxCwd : root
      if (root) await list(startDir, root, false)
      return
    }
    setBindingLoading(true)
    try {
      const b = await fetchFileLibraryBinding(target.cluster, target.instance)
      setOssBinding(b)
      if (b.mode === "oss" && b.binding) {
        const startDir =
          relativePathUnderRoot(DEFAULT_FILE_LIBRARY_ROOT, cache.libraryCwd) !== null
            ? cache.libraryCwd
            : DEFAULT_FILE_LIBRARY_ROOT
        await list(startDir, DEFAULT_FILE_LIBRARY_ROOT, true)
        return
      }
    } catch {
      setOssBinding({
        mode: "local_pvc",
        cluster: target.cluster,
        instance: target.instance,
        max_upload_bytes: MAX_TRANSFER_BYTES,
      })
    } finally {
      setBindingLoading(false)
    }
    try {
      const res = await runShell(buildFileLibraryProbeCommand())
      const probed = parseFileLibraryProbeOutput(res.output)
      setLibraryStatus(probed)
      const startDir =
        relativePathUnderRoot(probed.root, cache.libraryCwd) !== null ? cache.libraryCwd : probed.root
      await list(startDir, probed.root, false)
    } catch {
      await list(DEFAULT_FILE_LIBRARY_ROOT, DEFAULT_FILE_LIBRARY_ROOT, false)
    }
  }, [scope, sessionId, target.cluster, target.instance, cache.libraryCwd, cache.sandboxCwd, list, runShell])

  useEffect(() => {
    void loadBindingAndInit()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target.key, scope, sessionId])

  // 打开存储绑定对话框时加载可用 opaqueSecret 凭据列表
  const openBindDialog = useCallback(() => {
    const cur = ossBinding?.binding
    const defaultBucket = `doops-${target.cluster}-${target.instance}`.toLowerCase().replace(/[^a-z0-9-]+/g, "-")
    setBindBucket(cur?.bucket || defaultBucket)
    setBindPrefix(cur?.prefix || "")
    setBindCredRef(cur?.credential_ref || "")
    setBindMaxBytes(String(cur?.max_upload_bytes || ONE_GIB))
    setBindPathStyle(cur ? String(cur.path_style) : "true")
    setBindAutoCreate(cur ? String(cur.auto_create_bucket) : "true")
    setBindError("")
    setBindDialogOpen(true)

    apiRequest<{ credentials?: { name?: string; type?: string; scope?: string; state?: string }[] }>("/api/credentials", {
      method: "GET",
    })
      .then((res) => {
        const list = (res.credentials || [])
          .filter((c) => c.type === "opaque" && c.name)
          .map((c) => ({
            name: c.name || "",
            scope: c.scope || "platform",
            state: c.state || "",
          }))
        setOpaqueCreds(list)
        if (!cur?.credential_ref && list.length > 0) {
          setBindCredRef((prev) => prev || list[0].name)
        }
      })
      .catch(() => setOpaqueCreds([]))
  }, [ossBinding, target.cluster, target.instance])

  async function handleSaveOssBinding() {
    if (!bindBucket.trim() || !bindCredRef.trim()) {
      setBindError("请填写 Bucket 名称并选择对象存储通用密钥凭据")
      return
    }
    setBindBusy(true)
    setBindError("")
    try {
      const saved = await mutateFileLibraryBinding({
        op: "bind",
        cluster: target.cluster,
        instance: target.instance,
        bucket: bindBucket.trim(),
        prefix: bindPrefix.trim(),
        credential_ref: bindCredRef.trim(),
        path_style: bindPathStyle === "true",
        auto_create_bucket: bindAutoCreate === "true",
        max_upload_bytes: Number(bindMaxBytes) || ONE_GIB,
      })
      setOssBinding(saved)
      setBindDialogOpen(false)
      setStatus({
        kind: "ok",
        text: `已将 ${target.cluster}/${target.instance} 绑定至对象存储 Bucket「${saved.binding?.bucket}」（单文件上限 ${formatBytes(saved.max_upload_bytes)}）`,
      })
      await list(DEFAULT_FILE_LIBRARY_ROOT, DEFAULT_FILE_LIBRARY_ROOT, true)
    } catch (err) {
      setBindError(err instanceof Error ? err.message : String(err))
    } finally {
      setBindBusy(false)
    }
  }

  async function handleUnbindOss() {
    const ok = await confirm({
      title: "解除对象存储绑定？",
      message: "解除后仅切换回 Agent 本地持久化目录（PVC），不会删除 Bucket 内的任何文件。",
      confirmLabel: "解除绑定",
      danger: true,
    })
    if (!ok) return
    setBindBusy(true)
    setBindError("")
    try {
      const res = await mutateFileLibraryBinding({
        op: "unbind",
        cluster: target.cluster,
        instance: target.instance,
      })
      setOssBinding(res)
      setBindDialogOpen(false)
      setStatus({ kind: "ok", text: "已解除对象存储绑定，切换回 Agent 本地持久化文件库" })
      await loadBindingAndInit()
    } catch (err) {
      setBindError(err instanceof Error ? err.message : String(err))
    } finally {
      setBindBusy(false)
    }
  }

  const fetchRemoteBytes = useCallback(
    async (path: string, maxBytes: number): Promise<{ bytes: Uint8Array; size: number }> => {
      const statRes = await runShell(assembleStatCommand(path))
      if (statRes.error) throw new Error(statRes.error)
      const stat = parseStatBlock(statRes.output)
      if (!stat) throw new Error("无法读取远端文件信息")
      if (stat.size > maxBytes) {
        throw new Error(`文件大小 ${formatBytes(stat.size)} 超过限制 ${formatBytes(maxBytes)}`)
      }
      const bytes = new Uint8Array(stat.size)
      for (let offset = 0; offset < stat.size; offset += TRANSFER_CHUNK_BYTES) {
        const length = Math.min(TRANSFER_CHUNK_BYTES, stat.size - offset)
        const res = await runShell(assembleReadChunkCommand(path, offset, length))
        if (res.error) throw new Error(res.error)
        const block = parseSentinelBlock(res.output, B64_BEGIN, B64_END)
        if (block === null) throw new Error("数据块缺失")
        const chunk = decodeBase64(block)
        if (chunk.length !== length) throw new Error("数据块长度不一致")
        bytes.set(chunk, offset)
      }
      const sha256 = await sha256Hex(bytes)
      if (sha256 !== stat.sha256) throw new Error("内容与远端 SHA-256 校验不一致")
      return { bytes, size: stat.size }
    },
    [runShell],
  )

  const openFile = useCallback(
    async (path: string, rootOverride?: string, scopeOverride?: FileBrowserScope, forceOss?: boolean) => {
      const currentScope = scopeOverride ?? scope
      const useOss = forceOss ?? (currentScope === "library" && ossBinding?.mode === "oss" && Boolean(ossBinding.binding))
      const currentRoot = rootOverride ?? (useOss ? DEFAULT_FILE_LIBRARY_ROOT : activeRoot)
      const savedDraft = drafts.current.get(path)
      if (savedDraft !== undefined) {
        revokePreviewBlob()
        setBinaryMeta(null)
        setOpenPath(path)
        setContent(savedDraft)
        setDirty(true)
        setMdMode("edit")
        setStatus(null)
        return
      }
      if (locked) return
      const rel = relativePathUnderRoot(currentRoot, path)
      if (rel === null || !rel) {
        setStatus({ kind: "err", text: "文件路径必须位于当前根目录内" })
        return
      }

      const previous = editor.current
      if (previous.openPath !== path && drafts.current.get(path) === undefined && dirty && previous.openPath) {
        drafts.current.set(previous.openPath, previous.content)
        touchDrafts()
      }

      revokePreviewBlob()
      setStatus(null)

      // OSS 对象存储直读 / 预签名预览
      if (useOss) {
        if (!isTextEditableFile(path)) {
          const kind: "image" | "pdf" | "binary" = isImageFile(path) ? "image" : isPdfFile(path) ? "pdf" : "binary"
          setOpenPath(path)
          setContent("")
          setDirty(false)
          setBinaryMeta({ path, size: 0, kind, loading: true })
          setBusy(true)
          try {
            const info = await presignFileLibraryGet({
              cluster: target.cluster,
              instance: target.instance,
              path: rel,
            })
            setBinaryMeta({
              path,
              size: info.size,
              kind,
              presignedUrl:
                kind === "image" || kind === "pdf"
                  ? buildFileLibraryDownloadUrl({ cluster: target.cluster, instance: target.instance, path: rel })
                  : undefined,
              loading: false,
            })
          } catch (err) {
            setBinaryMeta({
              path,
              size: 0,
              kind,
              loading: false,
              error: friendlyFileError((err as Error).message),
            })
          } finally {
            setBusy(false)
          }
          return
        }
        setBusy(true)
        setBinaryMeta(null)
        try {
          const info = await presignFileLibraryGet({
            cluster: target.cluster,
            instance: target.instance,
            path: rel,
            inline_text: true,
          })
          setOpenPath(path)
          setContent(info.text ?? "")
          setDirty(false)
          setMdMode(isMarkdownFile(path) ? "preview" : "edit")
        } catch (err) {
          setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
        } finally {
          setBusy(false)
        }
        return
      }

      // 本地 PVC / 会话沙箱模式
      if (!isTextEditableFile(path)) {
        const kind: "image" | "pdf" | "binary" = isImageFile(path) ? "image" : isPdfFile(path) ? "pdf" : "binary"
        setOpenPath(path)
        setContent("")
        setDirty(false)
        setBinaryMeta({ path, size: 0, kind, loading: true })
        setBusy(true)
        try {
          const statRes = await runShell(assembleStatCommand(path))
          if (statRes.error) throw new Error(statRes.error)
          const stat = parseStatBlock(statRes.output)
          const size = stat?.size ?? 0
          if ((kind === "image" || kind === "pdf") && size > 0 && size <= MAX_PREVIEW_BYTES) {
            const { bytes } = await fetchRemoteBytes(path, MAX_PREVIEW_BYTES)
            const blob = new Blob([bytes.buffer as ArrayBuffer], { type: mimeTypeForPath(path) })
            const url = URL.createObjectURL(blob)
            blobUrlRef.current = url
            setBinaryMeta({ path, size, kind, blobUrl: url, loading: false })
          } else {
            setBinaryMeta({ path, size, kind, loading: false })
          }
        } catch (err) {
          setBinaryMeta({
            path,
            size: 0,
            kind,
            loading: false,
            error: friendlyFileError((err as Error).message),
          })
        } finally {
          setBusy(false)
        }
        return
      }

      setBusy(true)
      setBinaryMeta(null)
      let buf = ""
      let readError = ""
      try {
        const toolPath = currentScope === "library" ? path : rel
        await callTool(
          session,
          {
            cluster: target.cluster,
            instance: target.instance,
            tool: TOOLS.fileRead,
            arguments: { session_id: sessionId, path: toolPath },
          },
          (ev) => {
            if (ev.type === "output") buf += ev.data
            else if (ev.type === "result") buf += extractText(ev.result)
            else if (ev.type === "error") readError = ev.error
          },
        )
        if (readError && currentScope === "library" && readError.includes("unsafe workspace path")) {
          const { bytes } = await fetchRemoteBytes(path, 1024 * 1024)
          buf = new TextDecoder("utf-8").decode(bytes)
          readError = ""
        }
        if (readError) {
          setStatus({ kind: "err", text: friendlyFileError(readError) })
          return
        }
        setOpenPath(path)
        setContent(buf)
        setDirty(false)
        setMdMode(isMarkdownFile(path) ? "preview" : "edit")
      } catch (err) {
        setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
      } finally {
        setBusy(false)
      }
    },
    [
      scope,
      ossBinding,
      activeRoot,
      locked,
      dirty,
      revokePreviewBlob,
      touchDrafts,
      runShell,
      fetchRemoteBytes,
      session,
      target.cluster,
      target.instance,
      sessionId,
    ],
  )

  useEffect(() => {
    const rawTargetPath = initialFilePath?.trim()
    if (!rawTargetPath) return
    const targetPath: string = rawTargetPath
    let cancelled = false
    async function jump() {
      const isSandboxPath = Boolean(sandboxRoot && relativePathUnderRoot(sandboxRoot, targetPath) !== null)
      const nextScope: FileBrowserScope = isSandboxPath ? "sandbox" : "library"
      let useOss = false
      let rootToUse = isSandboxPath ? sandboxRoot || "" : libraryStatus.root
      if (!isSandboxPath) {
        try {
          const b = ossBinding ?? (await fetchFileLibraryBinding(target.cluster, target.instance))
          if (cancelled) return
          if (!ossBinding) setOssBinding(b)
          if (b.mode === "oss" && b.binding) {
            useOss = true
            rootToUse = DEFAULT_FILE_LIBRARY_ROOT
          } else if (!libraryStatus.probed) {
            const res = await runShell(buildFileLibraryProbeCommand())
            if (cancelled) return
            const probed = parseFileLibraryProbeOutput(res.output)
            setLibraryStatus(probed)
            rootToUse = probed.root
          }
        } catch {
          // ignore
        }
      }
      if (cancelled) return
      setScope(nextScope)
      const rel = relativePathUnderRoot(rootToUse, targetPath)
      if (rel !== null) {
        const dir = parentPathUnderRoot(rootToUse, targetPath)
        await list(dir, rootToUse, useOss)
        if (!cancelled && rel) {
          await openFile(targetPath, rootToUse, nextScope, useOss)
        }
      } else {
        setStatus({ kind: "err", text: `文件不在当前文件库根目录（${rootToUse}）内：${targetPath}` })
      }
      onInitialFileConsumed?.()
    }
    void jump()
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialFilePath])

  const writeRemoteText = useCallback(
    async (path: string, text: string, signal?: AbortSignal) => {
      const rel = relativePathUnderRoot(activeRoot, path)
      if (rel === null || !rel) throw new Error("写入路径必须位于当前根目录内")
      if (isOssMode) {
        await runFileLibraryObjectAction({
          cluster: target.cluster,
          instance: target.instance,
          op: "write_text",
          path: rel,
          content: text,
        })
        return
      }
      const toolPath = scope === "library" ? path : rel
      let err = ""
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.fileWrite,
          arguments: { session_id: sessionId, path: toolPath, content: text },
          signal,
        },
        (ev) => {
          if (ev.type === "error") err = ev.error
        },
      )
      if (err && scope === "library" && err.includes("unsafe workspace path")) {
        const bytes = new TextEncoder().encode(text)
        const sha256 = await sha256Hex(bytes)
        const safeSandbox = workspaceRootPath(sessionId)
        if (!safeSandbox) throw new Error("工作区路径无效")
        const uploadId = randomUploadId()
        const partsDir = `${safeSandbox}/${UPLOAD_PARTS_DIR}/${uploadId}`
        const partRel = `${UPLOAD_PARTS_DIR}/${uploadId}/${partFileName(0)}`
        let stageErr = ""
        await callTool(
          session,
          {
            cluster: target.cluster,
            instance: target.instance,
            tool: TOOLS.fileWrite,
            arguments: { session_id: sessionId, path: partRel, content: encodeBase64Chunk(bytes) },
            signal,
          },
          (ev) => {
            if (ev.type === "error") stageErr = ev.error
          },
        )
        if (stageErr) throw new Error(stageErr)
        const res = await runShell(
          assembleUploadCommand({ root: safeSandbox, partsDir, target: path, sha256 }),
          signal,
        )
        if (res.error) throw new Error(res.error)
        const receipt = parseUploadReceipt(res.output, sha256)
        if (!receipt.ok) throw new Error(receipt.error)
        return
      }
      if (err) throw new Error(err)
    },
    [activeRoot, isOssMode, scope, session, target.cluster, target.instance, sessionId, runShell],
  )

  async function save() {
    if (!openPath || locked || binaryMeta) return
    const savedPath = openPath
    const saved = content
    setBusy(true)
    setStatus(null)
    try {
      await writeRemoteText(savedPath, saved)
      const current = editor.current
      const unchanged = current.openPath !== savedPath || current.content === saved
      if (drafts.current.get(savedPath) === saved) drafts.current.delete(savedPath)
      if (current.openPath === savedPath && unchanged) setDirty(false)
      touchDrafts()
      setStatus({ kind: "ok", text: unchanged ? (isOssMode ? "已保存到对象存储" : "已保存到文件库") : "已写入保存时的内容，之后的修改尚未保存" })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  async function newFile(template?: { label: string; suggestedName: string; body: string }) {
    if (locked) return
    const defaultName = template
      ? scope === "library" && cwd === activeRoot
        ? template.suggestedName
        : template.suggestedName.split("/").pop() || "doc.md"
      : ""
    const name = await prompt({
      title: template ? `新建${template.label}` : "新建文件",
      message: template
        ? "支持含子目录的相对路径（保存时自动落盘至对应目录），可直接供 AI 助手只读检索。"
        : "支持 Markdown（.md）、配置或脚本，保存后写入当前目录。",
      label: "文件名或相对路径",
      defaultValue: defaultName,
      placeholder: defaultName || "runbook.md",
      confirmLabel: "创建",
    })
    if (!name) return
    const path = joinPathUnderRoot(activeRoot, cwd, name.trim())
    if (!path) {
      setStatus({ kind: "err", text: "文件名必须位于当前根目录内" })
      return
    }
    const initialBody = template?.body ?? ""
    revokePreviewBlob()
    setBinaryMeta(null)
    drafts.current.set(path, initialBody)
    touchDrafts()
    setOpenPath(path)
    setContent(initialBody)
    setDirty(true)
    setMdMode(isMarkdownFile(path) && template ? "split" : "edit")
    setStatus({ kind: "ok", text: "草稿已创建，编辑后按 ⌘S 或点击保存即可落盘" })
  }


  async function runClean(args: Record<string, string>): Promise<boolean> {
    setMaint({ ...EMPTY_MAINTENANCE_LOG, running: true })
    let failed = false
    const fail = (raw: string) => {
      failed = true
      setMaint((p) => (p ? { ...p, ...maintenanceFailure(p, raw) } : p))
    }
    try {
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.cleanWorkspace,
          arguments: args,
        },
        (ev) => {
          if (ev.type === "output") {
            setMaint((p) => (p ? { ...p, ...maintenanceOutput(p, ev.data) } : p))
          } else if (ev.type === "result") {
            const text = cleanResultText(extractText(ev.result))
            setMaint((p) => (p ? { ...p, ...maintenanceOutput(p, text) } : p))
          } else if (ev.type === "error") {
            fail(ev.error)
          }
        },
      )
    } catch (err) {
      fail((err as Error).message)
    } finally {
      setMaint((p) => (p ? { ...p, running: false } : p))
    }
    return !failed
  }

  async function cleanWorkspace() {
    if (locked || scope !== "sandbox") return
    const confirmed = await confirm({
      title: "清理当前会话沙箱？",
      message: `会永久删除临时目录 ${sandboxRoot || "当前会话沙箱"} 下的全部文件与未保存草稿（不会影响持久化文件库）。`,
      confirmLabel: "清理沙箱",
      danger: true,
    })
    if (!confirmed) return
    let args: Record<string, string>
    try {
      args = cleanWorkspaceRequest(sessionId)
    } catch (err) {
      setMaint({ lines: [], errors: [(err as Error).message], running: false })
      return
    }
    if (await runClean(args)) {
      drafts.current.clear()
      setEntries([])
      setListErr("")
      setCwd(sandboxRoot || "")
      setOpenPath(null)
      setContent("")
      setDirty(false)
      setBinaryMeta(null)
      setStatus(null)
    } else {
      await list(cwd)
    }
  }

  async function mkdirRemote(dir: string, signal?: AbortSignal) {
    const safeRel = relativePathUnderRoot(activeRoot, dir)
    if (safeRel === null || !activeRoot) throw new Error("上传目录必须位于当前根目录内")
    if (isOssMode) {
      if (!safeRel) return
      await runFileLibraryObjectAction({
        cluster: target.cluster,
        instance: target.instance,
        op: "mkdir",
        path: safeRel,
      })
      return
    }
    const remoteDir = safeRel ? `${activeRoot}/${safeRel}` : activeRoot
    const res = await runShell(`mkdir -p ${shq(remoteDir)}`, signal)
    if (res.error) throw new Error(res.error)
  }

  async function uploadChunkedLocal(file: File, dest: string, signal?: AbortSignal) {
    const safeSandbox = workspaceRootPath(sessionId)
    if (!safeSandbox) throw new Error("临时分片工作区路径无效")
    const buffer = await file.arrayBuffer()
    const sha256 = await sha256Hex(buffer)
    const bytes = new Uint8Array(buffer)
    const uploadId = randomUploadId()
    const partsDir = `${safeSandbox}/${UPLOAD_PARTS_DIR}/${uploadId}`
    const total = planUploadParts(file.size)
    for (let i = 0; i < total; i++) {
      if (signal?.aborted) throw new Error("已取消")
      setUpload((p) => (p ? { ...p, detail: `分片 ${i + 1}/${total}`, percent: Math.round(((i + 1) / total) * 100) } : p))
      const chunk = encodeBase64Chunk(
        bytes.subarray(i * TRANSFER_CHUNK_BYTES, Math.min((i + 1) * TRANSFER_CHUNK_BYTES, bytes.length)),
      )
      const partRel = `${UPLOAD_PARTS_DIR}/${uploadId}/${partFileName(i)}`
      let stageErr = ""
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.fileWrite,
          arguments: { session_id: sessionId, path: partRel, content: chunk },
          signal,
        },
        (ev) => {
          if (ev.type === "error") stageErr = ev.error
        },
      )
      if (stageErr) throw new Error(stageErr)
    }
    if (signal?.aborted) throw new Error("已取消")
    setUpload((p) => (p ? { ...p, detail: "校验中…" } : p))
    const res = await runShell(assembleUploadCommand({ root: safeSandbox, partsDir, target: dest, sha256 }), signal)
    if (res.error) throw new Error(res.error)
    const receipt = parseUploadReceipt(res.output, sha256)
    if (!receipt.ok) throw new Error(receipt.error)
  }

  async function handleUpload(fileList: FileList | null) {
    if (!fileList || fileList.length === 0) return
    const picked = Array.from(fileList)
    if (fileInputRef.current) fileInputRef.current.value = ""
    if (dirInputRef.current) dirInputRef.current.value = ""
    if (locked) return
    const items: UploadItem[] = []
    for (const file of picked) {
      const rel = (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name
      const path = joinPathUnderRoot(activeRoot, cwd, rel)
      if (!path) {
        setStatus({ kind: "err", text: "上传路径必须位于当前根目录内" })
        return
      }
      items.push({ file, rel, path })
    }
    setRetryItems([])
    await uploadBatch(items)
  }

  function stopUpload() {
    uploadAbort.current?.abort()
    setUpload((p) => (p ? { ...p, stopping: true, detail: "正在停止…" } : p))
  }

  async function retryUpload() {
    if (locked || retryItems.length === 0) return
    const items = retryItems
    setRetryItems([])
    await uploadBatch(items)
  }

  async function uploadBatch(items: UploadItem[]) {
    const controller = new AbortController()
    uploadAbort.current = controller
    const signal = controller.signal
    setStatus(null)
    setUpload({ total: items.length, done: 0, current: "", detail: "", percent: 0, failed: 0, active: true, stopping: false })

    if (!isOssMode) {
      const dirsToMake = new Set<string>()
      for (const item of items) {
        const slash = item.rel.lastIndexOf("/")
        if (slash > 0) {
          const dir = joinPathUnderRoot(activeRoot, cwd, item.rel.slice(0, slash))
          if (dir) dirsToMake.add(dir)
        }
      }
      for (const dir of Array.from(dirsToMake).sort((a, b) => a.length - b.length)) {
        if (signal.aborted) break
        try {
          await mkdirRemote(dir, signal)
        } catch {
          /* ignore */
        }
      }
    }

    let done = 0
    let ok = 0
    let failed = 0
    const reasons: string[] = []
    const pending: UploadItem[] = []
    for (const item of items) {
      if (signal.aborted) {
        pending.push(item)
        continue
      }
      setUpload((p) => (p ? { ...p, current: item.rel, detail: "", percent: 0 } : p))
      if (item.file.size > maxUploadBytes) {
        pending.push(item)
        failed++
        done++
        reasons.push(`${item.rel}：超过单文件上限 ${formatBytes(maxUploadBytes)}`)
        setUpload((p) => (p ? { ...p, done, failed } : p))
        continue
      }
      try {
        if (isOssMode) {
          const relKey = relativePathUnderRoot(activeRoot, item.path)
          if (!relKey) throw new Error("无效的对象路径")
          await uploadFileToOSS({
            cluster: target.cluster,
            instance: target.instance,
            path: relKey,
            file: item.file,
            signal,
            onProgress: (p) => {
              const pct = p.totalBytes > 0 ? Math.min(100, Math.round((p.uploadedBytes / p.totalBytes) * 100)) : 100
              const speed = p.speedBps > 0 ? `${formatBytes(p.speedBps)}/s` : ""
              setUpload((prev) =>
                prev
                  ? {
                      ...prev,
                      percent: pct,
                      detail: `${pct}% · ${formatBytes(p.uploadedBytes)}/${formatBytes(p.totalBytes)}${speed ? ` · ${speed}` : ""}`,
                    }
                  : prev,
              )
            },
          })
        } else if (looksTextual(item.file)) {
          await writeRemoteText(item.path, await item.file.text(), signal)
        } else {
          await uploadChunkedLocal(item.file, item.path, signal)
        }
        ok++
      } catch (err) {
        pending.push(item)
        if (!signal.aborted) {
          failed++
          reasons.push(`${item.rel}：${friendlyFileError((err as Error).message)}`)
        }
      }
      done++
      setUpload((p) => (p ? { ...p, done, failed } : p))
    }

    uploadAbort.current = null
    setRetryItems(pending)
    setUpload((p) => (p ? { ...p, active: false, stopping: false, current: "", detail: "" } : p))
    const summary = reasons.slice(0, 3).join("；") + (reasons.length > 3 ? ` 等 ${reasons.length} 个` : "")
    if (signal.aborted) {
      setStatus({
        kind: pending.length === 0 ? "ok" : "err",
        text: `已停止上传：成功 ${ok}，未完成 ${pending.length}。${pending.length > 0 ? "可点「继续上传」重试。" : ""}`,
      })
    } else if (pending.length > 0) {
      setStatus({
        kind: ok > 0 ? "ok" : "err",
        text: `上传结束：成功 ${ok}，失败 ${failed}。${summary}`,
      })
    } else {
      setStatus({ kind: "ok", text: `上传完成：成功 ${ok} 个文件${isOssMode ? "（已直传至对象存储）" : ""}。` })
    }
    await list(cwd)
  }

  async function downloadFile(path: string, name: string) {
    if (locked) return
    setBusy(true)
    setStatus(null)
    try {
      if (isOssMode) {
        const rel = relativePathUnderRoot(activeRoot, path)
        if (!rel) throw new Error("文件路径无效")
        const anchor = document.createElement("a")
        anchor.href = buildFileLibraryDownloadUrl({
          cluster: target.cluster,
          instance: target.instance,
          path: rel,
          download: true,
        })
        anchor.download = name
        anchor.rel = "noopener"
        anchor.click()
        setStatus({ kind: "ok", text: `已开始下载 ${name}` })
        return
      }
      const { bytes } = await fetchRemoteBytes(path, MAX_TRANSFER_BYTES)
      const url = URL.createObjectURL(new Blob([bytes.buffer as ArrayBuffer], { type: mimeTypeForPath(path) }))
      const anchor = document.createElement("a")
      anchor.href = url
      anchor.download = name
      anchor.click()
      setTimeout(() => URL.revokeObjectURL(url), 1000)
      setStatus({ kind: "ok", text: `已下载 ${name}` })
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  async function syncOpenFileToAgent(silent = false): Promise<string | null> {
    if (!openPath) return null
    if (!isOssMode) return openPath
    const rel = relativePathUnderRoot(activeRoot, openPath)
    if (!rel) return null
    setSyncingAgent(true)
    if (!silent) setStatus(null)
    try {
      const res = await syncFileLibraryObjectToAgent({
        cluster: target.cluster,
        instance: target.instance,
        path: rel,
        session_id: sessionId,
      })
      if (!silent) {
        setStatus({
          kind: "ok",
          text: res.cached
            ? `Agent 本地缓存已命中（免重复下载）：${res.local_path}（${formatBytes(res.size)}）`
            : `已高速同步至 Agent：${res.local_path}（${formatBytes(res.size)}，耗时 ${(res.elapsed_ms / 1000).toFixed(2)}s）`,
        })
      }
      return res.local_path
    } catch (err) {
      setStatus({ kind: "err", text: `同步到 Agent 失败：${friendlyFileError((err as Error).message)}` })
      return null
    } finally {
      setSyncingAgent(false)
    }
  }

  function closeIfUnder(path: string) {
    if (openPath === path || openPath?.startsWith(`${path}/`)) {
      revokePreviewBlob()
      setOpenPath(null)
      setContent("")
      setDirty(false)
      setBinaryMeta(null)
    }
  }

  function moveDraftKey(from: string, to: string) {
    for (const key of Array.from(drafts.current.keys())) {
      if (key === from || key.startsWith(`${from}/`)) {
        drafts.current.set(to + key.slice(from.length), drafts.current.get(key)!)
        drafts.current.delete(key)
      }
    }
  }

  async function deleteEntry(path: string, name: string, isDir: boolean) {
    if (locked) return
    const relative = relativePathUnderRoot(activeRoot, path)
    if (relative === null || !relative) {
      setStatus({ kind: "err", text: "只能删除当前根目录内的文件或目录" })
      return
    }
    const confirmed = await confirm({
      title: isDir ? `删除目录 ${name}？` : `删除文件 ${name}？`,
      message: isDir ? "目录及其全部内容会被永久删除，不能撤销。" : "文件会被永久删除，不能撤销。",
      confirmLabel: "删除",
      danger: true,
    })
    if (!confirmed) return
    setBusy(true)
    setStatus(null)
    try {
      if (isOssMode) {
        await runFileLibraryObjectAction({
          cluster: target.cluster,
          instance: target.instance,
          op: "delete",
          path: relative,
          is_dir: isDir,
        })
      } else {
        const res = await runShell(`rm -rf -- ${shq(path)}`)
        if (res.error) throw new Error(res.error)
      }
      for (const key of Array.from(drafts.current.keys())) {
        if (key === path || key.startsWith(`${path}/`)) drafts.current.delete(key)
      }
      touchDrafts()
      closeIfUnder(path)
      setStatus({ kind: "ok", text: `已删除 ${name}` })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  function discardDraft(path: string, name: string) {
    drafts.current.delete(path)
    touchDrafts()
    closeIfUnder(path)
    setStatus({ kind: "ok", text: `已丢弃草稿 ${name}` })
  }

  async function renameEntry(path: string, name: string, isDir: boolean) {
    if (locked) return
    const input = await prompt({
      title: "重命名",
      message: "输入新的名称（单个路径段，不含 /）。",
      label: "新名称",
      defaultValue: name,
      confirmLabel: "重命名",
    })
    const newName = input?.trim()
    if (!newName || newName === name) return
    const newPath = joinPathUnderRoot(activeRoot, cwd, newName)
    if (!newPath || newName.includes("/")) {
      setStatus({ kind: "err", text: "名称必须是当前目录下的单个路径段" })
      return
    }
    setBusy(true)
    setStatus(null)
    try {
      if (isOssMode) {
        const srcRel = relativePathUnderRoot(activeRoot, path)
        const dstRel = relativePathUnderRoot(activeRoot, newPath)
        if (!srcRel || !dstRel) throw new Error("路径无效")
        await runFileLibraryObjectAction({
          cluster: target.cluster,
          instance: target.instance,
          op: "rename",
          path: srcRel,
          new_path: dstRel,
          is_dir: isDir,
        })
      } else {
        const res = await runShell(
          `if [ -e ${shq(newPath)} ]; then echo "rename failed: target exists"; exit 1; fi; mv -n -- ${shq(path)} ${shq(newPath)}`,
        )
        if (res.output.includes("rename failed: target exists")) throw new Error(`目标 ${newName} 已存在`)
        if (res.error) throw new Error(friendlyFileError(res.error))
      }
      if (openPath === path || openPath?.startsWith(`${path}/`)) {
        setOpenPath(newPath + (openPath === path ? "" : openPath.slice(path.length)))
      }
      moveDraftKey(path, newPath)
      touchDrafts()
      setStatus({ kind: "ok", text: `已重命名为 ${newName}` })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  async function newFolder() {
    if (locked) return
    const input = await prompt({
      title: "新建目录",
      message: "目录名相对于当前目录。",
      label: "目录名",
      placeholder: "releases",
      confirmLabel: "创建",
    })
    const name = input?.trim()
    if (!name) return
    const path = joinPathUnderRoot(activeRoot, cwd, name)
    if (!path || name.includes("/")) {
      setStatus({ kind: "err", text: "目录名必须是当前目录下的单个路径段" })
      return
    }
    setBusy(true)
    setStatus(null)
    try {
      await mkdirRemote(path)
      setStatus({ kind: "ok", text: `已创建目录 ${name}` })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  async function askAiAboutOpenFile() {
    if (!openPath || !onAskAiFollowUp) return
    const localPath = isOssMode ? await syncOpenFileToAgent(true) : openPath
    if (!localPath) return
    const rel = relativePathUnderRoot(activeRoot, openPath) ?? openPath
    onAskAiFollowUp({
      target,
      autoSend: false,
      origin: { view: "files", path: openPath, label: "返回文件库" },
      prompt: buildAskAiWithFilePrompt({
        filePath: localPath,
        relativePath: rel,
        target,
        scope,
      }),
    })
  }

  async function analyzeOpenFileAsVulnReport() {
    if (!openPath || !onAskAiFollowUp) return
    const localPath = isOssMode ? await syncOpenFileToAgent(true) : openPath
    if (!localPath) return
    const filename = openPath.split("/").pop() || "report"
    const rel = relativePathUnderRoot(activeRoot, openPath) ?? filename
    onAskAiFollowUp({
      target,
      dedicatedSessionId: `vuln-import-${Date.now().toString(36)}`,
      autoSend: true,
      origin: { view: "files", path: openPath, label: "返回文件库" },
      prompt: buildVulnReportImportPrompt({
        filename,
        relativePath: rel,
        workspacePath: localPath,
        target,
      }),
    })
  }

  const pushCommand = `doops -session ${sessionId} push --target <configured-target> --src ./your-folder`

  async function copyCommand() {
    if (await copyToClipboard(pushCommand)) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1800)
    } else {
      setStatus({ kind: "err", text: "复制失败，请手动选择命令复制" })
    }
  }

  const isMarkdown = Boolean(openPath && isMarkdownFile(openPath))
  const canAnalyzeVuln = Boolean(openPath && onAskAiFollowUp && isVulnReportCandidate(openPath))

  function hasFiles(e: React.DragEvent) {
    return Array.from(e.dataTransfer.types).includes("Files")
  }
  function onDragEnter(e: React.DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragDepth.current += 1
    setDragging(true)
  }
  function onDragOver(e: React.DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    e.dataTransfer.dropEffect = locked ? "none" : "copy"
  }
  function onDragLeave() {
    if (dragDepth.current === 0) return
    dragDepth.current = Math.max(0, dragDepth.current - 1)
    if (dragDepth.current === 0) setDragging(false)
  }
  function onDrop(e: React.DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragDepth.current = 0
    setDragging(false)
    if (locked) {
      setStatus({ kind: "err", text: "正在执行其他操作，完成后再拖入文件" })
      return
    }
    void handleUpload(e.dataTransfer.files)
  }

  const currentRel = relativePathUnderRoot(activeRoot, cwd) || ""
  const crumbs = currentRel.split("/").filter(Boolean)
  const normalizedCwd = cwd.replace(/\/+$/, "") || "/"
  const listingNames = useMemo(() => new Set(entries.map((e) => e.name)), [entries])
  const draftRows = useMemo(() => {
    void draftTick
    const rows: { name: string; path: string }[] = []
    for (const path of drafts.current.keys()) {
      if (parentDir(path) !== normalizedCwd) continue
      const name = path.slice(path.lastIndexOf("/") + 1)
      if (!name || listingNames.has(name)) continue
      rows.push({ name, path })
    }
    return rows.sort((a, b) => a.name.localeCompare(b.name))
  }, [draftTick, drafts, normalizedCwd, listingNames])

  const previewUrl = binaryMeta?.presignedUrl || binaryMeta?.blobUrl

  return (
    <div
      className="relative flex h-full min-h-0 flex-col"
      onDragEnter={onDragEnter}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      {/* 顶部工具栏 */}
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b bg-card/60 px-4 py-2">
        <SegmentedControl
          value={scope}
          options={[
            { value: "library", label: "持久化文件库" },
            { value: "sandbox", label: "当前会话沙箱" },
          ]}
          onChange={(next) => {
            if (locked) return
            setScope(next as FileBrowserScope)
          }}
          ariaLabel="文件库作用域"
        />

        {scope === "library" ? (
          <div className="flex flex-wrap items-center gap-1.5">
            {bindingLoading ? (
              <Badge variant="outline">正在检查存储引擎…</Badge>
            ) : isOssMode && ossBinding?.binding ? (
              <Badge variant="success">
                OSS · {ossBinding.binding.bucket} · 上限 {formatBytes(maxUploadBytes)}
              </Badge>
            ) : libraryStatus.probed ? (
              libraryStatus.persistent ? (
                <Badge variant="success">
                  本地 PVC 已就绪 · 剩余 {formatBytes(libraryStatus.freeBytes)}
                </Badge>
              ) : (
                <Badge variant="warning">
                  容器临时层（{libraryStatus.fstype || "overlay"}）· 重建将丢失
                </Badge>
              )
            ) : (
              <Badge variant="outline">正在检查持久卷…</Badge>
            )}
            {isAdmin && (
              <Button size="sm" variant="ghost" disabled={locked} onClick={openBindDialog}>
                {isOssMode ? <Cloud className="size-3.5" aria-hidden="true" /> : <HardDrive className="size-3.5" aria-hidden="true" />}
                {isOssMode ? "OSS 绑定" : "绑定 OSS"}
              </Button>
            )}
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            {onSessionChange ? (
              <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
                <span>会话</span>
                <SessionInput value={sessionId} disabled={activeOp} onCommit={onSessionChange} className="w-36 font-mono" />
              </label>
            ) : null}
            <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground sm:inline">
              {cwd}
            </code>
          </div>
        )}

        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          <label
            className={cn(
              buttonVariants({ size: "sm" }),
              "relative focus-within:ring-2 focus-within:ring-ring",
              locked && "pointer-events-none opacity-50",
            )}
            aria-disabled={locked ? "true" : undefined}
            title={`选择文件上传（单文件上限 ${formatBytes(maxUploadBytes)}），也支持拖拽到本页`}
          >
            <UploadIcon width={14} height={14} /> 上传文件
            <input
              ref={fileInputRef}
              type="file"
              multiple
              aria-label="上传文件"
              className="sr-only"
              disabled={locked}
              onChange={(e) => void handleUpload(e.target.files)}
            />
          </label>
          <label
            className={cn(
              buttonVariants({ size: "sm" }),
              "relative focus-within:ring-2 focus-within:ring-ring",
              locked && "pointer-events-none opacity-50",
            )}
            aria-disabled={locked ? "true" : undefined}
            title="选择一个文件夹，按原有目录结构上传"
          >
            <FolderUpIcon width={14} height={14} /> 上传文件夹
            <input
              ref={dirInputRef}
              type="file"
              aria-label="上传文件夹"
              className="sr-only"
              // @ts-expect-error 非标准但被主流浏览器支持
              webkitdirectory=""
              directory=""
              multiple
              disabled={locked}
              onChange={(e) => void handleUpload(e.target.files)}
            />
          </label>
          {!isOssMode && (
            <Button onClick={() => setShowCmd((v) => !v)} size="sm" className={showCmd ? "border-primary/50" : ""}>
              <CopyIcon width={14} height={14} /> CLI 同步
            </Button>
          )}
          {scope === "sandbox" && (
            <>
              <span className="mx-1 h-4 w-px bg-border" aria-hidden />
              <Button
                onClick={() => void cleanWorkspace()}
                disabled={maint?.running}
                title="删除本会话的整个临时沙箱目录"
                size="sm"
              >
                <TrashIcon width={14} height={14} /> 清理沙箱
              </Button>
            </>
          )}
        </div>
      </div>

      {/* 持久化文件库快捷目录栏 */}
      {scope === "library" && (
        <div className="flex shrink-0 flex-wrap items-center gap-1.5 border-b bg-muted/20 px-4 py-1.5 text-xs">
          <span className="text-muted-foreground">快捷目录：</span>
          {FILE_LIBRARY_QUICK_DIRS.map((q) => {
            const targetDir = absolutePathUnderRoot(activeRoot, q.rel) || activeRoot
            const active =
              q.rel === ""
                ? currentRel === ""
                : currentRel === q.rel || currentRel.startsWith(`${q.rel}/`)
            return (
              <Button
                key={q.id}
                size="sm"
                variant={active ? "primary" : "ghost"}
                disabled={locked}
                onClick={() => void list(targetDir, activeRoot)}
              >
                {q.label}
              </Button>
            )
          })}
        </div>
      )}

      {/* 仅在未绑 OSS 且探测到容器临时层时给出诚实警告 */}
      {scope === "library" && !bindingLoading && !isOssMode && libraryStatus.probed && !libraryStatus.persistent && (
        <StatusBanner tone="warning" className="mx-4 mt-2 shrink-0">
          当前 Agent（{target.cluster}/{target.instance}）未绑定 OSS 且 <code className="font-mono">{libraryStatus.root}</code> 位于容器临时层，重建后文件将丢失。建议绑定对象存储 Bucket（支持 1 GiB 直传）或挂载持久卷（PVC）。
        </StatusBanner>
      )}

      {/* 维护动作结果 */}
      {maint && (
        <div className="shrink-0 border-b bg-muted/30 px-3 py-3">
          <div className="mb-1.5 flex items-center justify-between">
            <p className="flex items-center gap-1.5 text-xs font-medium text-foreground">
              <TrashIcon width={13} height={13} className="text-primary" />
              会话沙箱清理
              {maint.running && <span className="text-muted-foreground">· 执行中…</span>}
            </p>
            {!maint.running && (
              <Button onClick={() => setMaint(null)} size="sm">
                关闭
              </Button>
            )}
          </div>
          <pre className="max-h-44 overflow-y-auto whitespace-pre-wrap rounded-lg border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">
            {maint.lines.join("") || (maint.running ? "正在执行…" : maint.errors.length ? "" : "已完成，无输出")}
            {maint.errors.map((e, i) => (
              <span key={i} className="block text-destructive">
                错误：{e}
              </span>
            ))}
          </pre>
        </div>
      )}

      {/* CLI 同步命令面板 */}
      {showCmd && !isOssMode && (
        <div className="shrink-0 border-b bg-muted/30 px-3 py-3">
          <div className="mb-1.5 flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              本地 PVC 模式下超大目录可用 CLI 推送到会话沙箱 <code className="font-mono">{sandboxRoot || "—"}</code>，或为当前 Agent 绑定 OSS Bucket 以启用 1 GiB 网页分片直传
            </p>
            <Button onClick={() => void copyCommand()} variant="primary" size="sm">
              {copied ? <CheckIcon width={13} height={13} /> : <CopyIcon width={13} height={13} />}
              {copied ? "已复制" : "复制命令"}
            </Button>
          </div>
          <pre className="overflow-x-auto rounded-lg border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">
            {pushCommand}
          </pre>
        </div>
      )}

      {/* 上传进度 */}
      {upload && (
        <div className="shrink-0 border-b bg-card px-3 py-2">
          <div className="flex items-center justify-between gap-2 text-xs">
            <span className="text-foreground">
              {upload.active ? (upload.stopping ? "正在停止…" : isOssMode ? "直传对象存储中…" : "上传中…") : "上传结束"} {upload.done}/{upload.total}
              {upload.failed > 0 && <span className="ml-1 text-destructive">（{upload.failed} 失败/跳过）</span>}
            </span>
            <span className="flex min-w-0 items-center gap-2">
              <span className="truncate font-mono text-muted-foreground">
                {upload.current}
                {upload.detail && ` · ${upload.detail}`}
              </span>
              {upload.active && (
                <Button onClick={stopUpload} disabled={upload.stopping} variant="ghost" size="sm">
                  {upload.stopping ? "停止中…" : "停止"}
                </Button>
              )}
              {!upload.active && retryItems.length > 0 && (
                <Button onClick={() => void retryUpload()} disabled={locked} variant="ghost" size="sm">
                  继续上传 {retryItems.length} 个
                </Button>
              )}
            </span>
          </div>
          <div className="progress-track mt-1.5 h-1.5">
            <div
              className="progress-fill"
              style={{
                width: `${
                  upload.active && upload.total === 1 && typeof upload.percent === "number"
                    ? upload.percent
                    : upload.total
                      ? (upload.done / upload.total) * 100
                      : 0
                }%`,
              }}
            />
          </div>
        </div>
      )}

      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        {/* 左侧文件浏览器 */}
        <aside className="flex max-h-56 w-full shrink-0 flex-col border-b bg-card/40 md:max-h-none md:w-72 md:border-r md:border-b-0">
          <div className="flex items-center justify-between gap-1 border-b px-3 py-2">
            <span className="truncate text-xs font-medium text-muted-foreground">
              {scope === "library"
                ? isOssMode && ossBinding?.binding
                  ? `s3://${ossBinding.binding.bucket}`
                  : `${target.cluster}/${target.instance} 文件库`
                : "会话沙箱目录"}
            </span>
            <div className="flex items-center gap-1">
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button title="新建文件或运维文档模板" aria-label="新建文件" variant="ghost" size="sm" icon disabled={locked}>
                    <PlusIcon width={15} height={15} />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="min-w-48">
                  <DropdownMenuItem onSelect={() => void newFile()}>
                    <FileText aria-hidden="true" className="size-3.5 text-muted-foreground" />
                    <span>新建空白文件…</span>
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuLabel>运维文档模板（Markdown）</DropdownMenuLabel>
                  {OPS_DOC_TEMPLATES.map((tpl) => (
                    <DropdownMenuItem key={tpl.id} onSelect={() => void newFile(tpl)}>
                      <BookOpen aria-hidden="true" className="size-3.5 text-primary" />
                      <span>{tpl.label}</span>
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
              <Button
                onClick={() => void newFolder()}
                title="新建目录"
                aria-label="新建目录"
                variant="ghost"
                size="sm"
                icon
                disabled={locked}
              >
                <FolderPlusIcon width={15} height={15} />
              </Button>
              <Button onClick={() => void list(cwd)} title="刷新" aria-label="刷新" variant="ghost" size="sm" icon>
                <RefreshIcon width={15} height={15} className={listBusy ? "animate-spin" : ""} />
              </Button>
            </div>
          </div>

          <div className="flex items-center gap-0.5 overflow-x-auto border-b px-2 py-1.5 text-xs text-muted-foreground">
            <button onClick={() => void list(activeRoot)} className="shrink-0 font-medium hover:text-foreground">
              {scope === "library" ? (isOssMode ? ossBinding?.binding?.bucket || "bucket" : "files") : sessionId}
            </button>
            {crumbs.map((c, i) => {
              const path = `${activeRoot}/${crumbs.slice(0, i + 1).join("/")}`
              return (
                <span key={path} className="flex shrink-0 items-center">
                  <span className="px-0.5">/</span>
                  <button onClick={() => void list(path)} className="hover:text-foreground">
                    {c}
                  </button>
                </span>
              )
            })}
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto p-1">
            {activeRoot && cwd !== activeRoot && (
              <button
                onClick={() => void list(parentPathUnderRoot(activeRoot, cwd))}
                className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-sm text-muted-foreground transition-colors hover:bg-muted"
              >
                <FolderIcon width={15} height={15} /> ..
              </button>
            )}
            {listErr && <p className="px-2 py-2 text-xs text-destructive">{listErr}</p>}
            {!listErr && entries.length === 0 && !listBusy && (
              <p className="px-2 py-2 text-xs text-muted-foreground">空目录（可直接拖拽部署包或文档上传至此）</p>
            )}
            {draftRows.map((d) => (
              <div key={`draft:${d.path}`} className="group flex items-center">
                <button
                  onClick={() => void openFile(d.path)}
                  className={`flex min-w-0 flex-1 items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm transition-colors ${
                    openPath === d.path ? "bg-primary/15 text-foreground" : "text-foreground/90 hover:bg-muted"
                  }`}
                >
                  <FileIcon width={15} height={15} className="shrink-0 text-muted-foreground" />
                  <span className="truncate">{d.name}</span>
                  <span className="ml-auto shrink-0 rounded bg-warning/15 px-1.5 py-0.5 text-2xs text-warning">未保存</span>
                </button>
                <span className="flex shrink-0 items-center opacity-0 transition-opacity focus-within:opacity-100 group-hover:opacity-100">
                  <Button
                    type="button"
                    size="icon-xs"
                    variant="ghost"
                    onClick={() => discardDraft(d.path, d.name)}
                    className="text-muted-foreground hover:text-destructive"
                    title="丢弃草稿"
                    aria-label={`丢弃草稿 ${d.name}`}
                  >
                    <TrashIcon width={13} height={13} />
                  </Button>
                </span>
              </div>
            ))}
            {entries.map((e) => {
              const full = joinPathUnderRoot(activeRoot, cwd, e.name)
              if (!full) return null
              const active = openPath === full
              return (
                <div key={e.name} className="group flex items-center">
                  <button
                    onClick={() => (e.isDir ? void list(full) : void openFile(full))}
                    className={`flex min-w-0 flex-1 items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm transition-colors ${
                      active ? "bg-primary/15 text-foreground" : "text-foreground/90 hover:bg-muted"
                    }`}
                  >
                    {e.isDir ? (
                      <FolderIcon width={15} height={15} className="shrink-0 text-primary" />
                    ) : (
                      <FileIcon width={15} height={15} className="shrink-0 text-muted-foreground" />
                    )}
                    <span className="truncate">{e.name}</span>
                    {!e.isDir && typeof e.size === "number" && (
                      <span className="ml-auto shrink-0 font-mono text-2xs text-muted-foreground group-hover:hidden">
                        {formatBytes(e.size)}
                      </span>
                    )}
                    {e.isDir && <ChevronRightIcon width={13} height={13} className="ml-auto shrink-0 text-muted-foreground" />}
                  </button>
                  <span className="flex shrink-0 items-center opacity-0 transition-opacity focus-within:opacity-100 group-hover:opacity-100">
                    {!e.isDir && (
                      <Button
                        type="button"
                        size="icon-xs"
                        variant="ghost"
                        onClick={() => void downloadFile(full, e.name)}
                        disabled={locked}
                        className="text-muted-foreground"
                        title="下载"
                        aria-label={`下载 ${e.name}`}
                      >
                        <DownloadIcon width={13} height={13} />
                      </Button>
                    )}
                    <Button
                      type="button"
                      size="icon-xs"
                      variant="ghost"
                      onClick={() => void renameEntry(full, e.name, e.isDir)}
                      disabled={locked}
                      className="text-muted-foreground"
                      title="重命名"
                      aria-label={`重命名 ${e.name}`}
                    >
                      <PencilIcon width={13} height={13} />
                    </Button>
                    <Button
                      type="button"
                      size="icon-xs"
                      variant="ghost"
                      onClick={() => void deleteEntry(full, e.name, e.isDir)}
                      disabled={locked}
                      className="text-muted-foreground hover:text-destructive"
                      title="删除"
                      aria-label={`删除 ${e.name}`}
                    >
                      <TrashIcon width={13} height={13} />
                    </Button>
                  </span>
                </div>
              )
            })}
          </div>
        </aside>

        {/* 右侧预览 / 编辑器 */}
        <section className="flex min-h-0 min-w-0 flex-1 flex-col">
          <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b bg-card px-3 py-2">
            <span className="min-w-0 truncate font-mono text-xs text-muted-foreground">
              {openPath
                ? isOssMode && ossBinding?.binding
                  ? `s3://${ossBinding.binding.bucket}/${relativePathUnderRoot(activeRoot, openPath) || ""}`
                  : openPath
                : "未选择文件"}
              {dirty && <span className="ml-1 text-warning">●</span>}
            </span>
            <span className="flex shrink-0 flex-wrap items-center gap-1.5">
              {openPath && isOssMode && (
                <Button
                  onClick={() => void syncOpenFileToAgent(false)}
                  disabled={locked}
                  size="sm"
                  variant="default"
                  title="将此文件高速同步到 Agent 本地 /data/doops/files/ 目录供脚本或部署直接使用"
                >
                  <RefreshCw className={cn("size-3.5", syncingAgent && "animate-spin")} aria-hidden="true" />
                  {syncingAgent ? "同步中…" : "同步到 Agent"}
                </Button>
              )}
              {openPath && onAskAiFollowUp && (
                <Button onClick={() => void askAiAboutOpenFile()} disabled={locked} size="sm" variant="default" title="自动同步到 Agent 并携带文件路径向 AI 提问">
                  <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI
                </Button>
              )}
              {canAnalyzeVuln && (
                <Button
                  onClick={() => void analyzeOpenFileAsVulnReport()}
                  disabled={locked}
                  size="sm"
                  variant="default"
                  title="交由 AI 解析此报告，按主机/代码/网站三分类归档至安全中心漏洞管理"
                >
                  <ShieldAlert className="size-3.5" aria-hidden="true" /> AI 解析漏洞
                </Button>
              )}
              {!binaryMeta && openPath && (!isMarkdown || mdMode !== "preview") && cursorStats && (
                <span className="hidden font-mono text-2xs text-muted-foreground xl:inline">
                  行 {cursorStats.line}, 列 {cursorStats.col} · {cursorStats.lines} 行
                </span>
              )}
              {isMarkdown && !binaryMeta && (mdMode === "preview" || mdMode === "split") && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  aria-pressed={showToc}
                  title={showToc ? "隐藏目录大纲" : "显示目录大纲"}
                  className={cn("hidden lg:inline-flex", showToc && "bg-primary/10 text-primary")}
                  onClick={() => setShowToc((v) => !v)}
                >
                  <ListTree aria-hidden="true" className="size-3.5" />
                  <span>大纲</span>
                </Button>
              )}
              {isMarkdown && !binaryMeta && (
                <SegmentedControl
                  value={mdMode}
                  options={[
                    { value: "preview", label: "预览" },
                    { value: "edit", label: "编辑" },
                    { value: "split", label: "分屏" },
                  ]}
                  onChange={(next) => setMdMode(next as MarkdownViewMode)}
                  ariaLabel="Markdown 查看方式"
                />
              )}
              {openPath && (
                <Button
                  onClick={() => void downloadFile(openPath, openPath.split("/").pop() || "file")}
                  disabled={locked}
                  size="sm"
                  title="下载原件"
                >
                  <DownloadIcon width={15} height={15} />
                </Button>
              )}
              {!binaryMeta && (
                <Button onClick={() => void save()} disabled={!openPath || busy || !dirty} variant="primary" size="sm">
                  <SaveIcon width={15} height={15} /> 保存
                </Button>
              )}
            </span>
          </div>

          {status && (
            <StatusBanner tone={status.kind === "ok" ? "success" : "error"} className="mx-3 mt-2">
              {status.text}
            </StatusBanner>
          )}

          <div className="relative min-h-0 flex-1 p-3">
            {openPath ? (
              binaryMeta ? (
                <div className="flex h-full min-h-0 flex-col rounded-lg border bg-background">
                  {binaryMeta.loading ? (
                    <div className="flex flex-1 items-center justify-center text-sm text-muted-foreground">
                      正在加载文件预览…
                    </div>
                  ) : binaryMeta.error ? (
                    <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
                      <p className="text-sm text-destructive">{binaryMeta.error}</p>
                      <Button size="sm" onClick={() => void downloadFile(openPath, openPath.split("/").pop() || "file")}>
                        <DownloadIcon width={14} height={14} /> 直接下载原件
                      </Button>
                    </div>
                  ) : binaryMeta.kind === "image" && previewUrl ? (
                    <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto p-4">
                      {/* eslint-disable-next-line @next/next/no-img-element */}
                      <img src={previewUrl} alt={openPath.split("/").pop() || "image"} className="max-h-full max-w-full rounded object-contain" />
                    </div>
                  ) : binaryMeta.kind === "pdf" && previewUrl ? (
                    <iframe
                      src={previewUrl}
                      title={openPath.split("/").pop() || "PDF 预览"}
                      className="h-full w-full flex-1 rounded-lg border-0"
                    />
                  ) : (
                    <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
                      <FileIcon width={32} height={32} className="text-primary" />
                      <div className="space-y-1">
                        <p className="text-sm font-medium text-foreground">{openPath.split("/").pop()}</p>
                        <p className="font-mono text-xs text-muted-foreground">
                          {isOssMode && ossBinding?.binding
                            ? `s3://${ossBinding.binding.bucket}/${relativePathUnderRoot(activeRoot, openPath) || ""}`
                            : openPath}
                          {binaryMeta.size > 0 ? ` · ${formatBytes(binaryMeta.size)}` : ""}
                        </p>
                        <p className="text-xs text-muted-foreground">
                          {isOssMode
                            ? "大部署包 / 二进制文档已持久保存于对象存储，可直接下载、高速同步至 Agent 本地目录，或交由 AI 部署/解析。"
                            : "此文件为二进制文档或部署包，可下载原件或直接交由 AI 本地处理。"}
                        </p>
                      </div>
                      <div className="flex flex-wrap items-center justify-center gap-2">
                        <Button size="sm" onClick={() => void downloadFile(openPath, openPath.split("/").pop() || "file")}>
                          <DownloadIcon width={14} height={14} /> 下载原件
                        </Button>
                        {isOssMode && (
                          <Button size="sm" disabled={locked} onClick={() => void syncOpenFileToAgent(false)}>
                            <RefreshCw className={cn("size-3.5", syncingAgent && "animate-spin")} aria-hidden="true" />
                            同步到 Agent（/data/doops/files）
                          </Button>
                        )}
                        {onAskAiFollowUp && (
                          <Button size="sm" variant="primary" disabled={locked} onClick={() => void askAiAboutOpenFile()}>
                            <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI（本地直读）
                          </Button>
                        )}
                        {canAnalyzeVuln && (
                          <Button size="sm" variant="default" disabled={locked} onClick={() => void analyzeOpenFileAsVulnReport()}>
                            <ShieldAlert className="size-3.5" aria-hidden="true" /> AI 解析并归档漏洞
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              ) : isMarkdown && mdMode === "preview" ? (
                <div className="h-full overflow-hidden rounded-lg border bg-background">
                  <FileMarkdownPreview content={content} fullWidth showToc={showToc} />
                </div>
              ) : isMarkdown && mdMode === "split" ? (
                <div className="grid h-full min-h-0 grid-cols-1 overflow-hidden rounded-lg border bg-background lg:grid-cols-2">
                  <div className="min-h-0 min-w-0 border-b lg:border-r lg:border-b-0">
                    <FileMarkdownEditor
                      value={content}
                      disabled={locked}
                      markdownToolbar
                      onSave={() => void save()}
                      onStatsChange={setCursorStats}
                      onChange={(next) => {
                        drafts.current.set(openPath, next)
                        setContent(next)
                        setDirty(true)
                      }}
                    />
                  </div>
                  <div className="min-h-0 min-w-0">
                    <FileMarkdownPreview content={content} fullWidth={false} showToc={showToc} />
                  </div>
                </div>
              ) : (
                <div className="h-full overflow-hidden rounded-lg border bg-background">
                  <FileMarkdownEditor
                    value={content}
                    disabled={locked}
                    markdownToolbar={isMarkdown}
                    onSave={() => void save()}
                    onStatsChange={setCursorStats}
                    onChange={(next) => {
                      drafts.current.set(openPath, next)
                      setContent(next)
                      setDirty(true)
                    }}
                  />
                </div>
              )
            ) : (
              <div className="flex h-full flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-border text-muted-foreground">
                <FileIcon width={28} height={28} />
                <p className="text-pretty px-6 text-center text-sm">
                  {scope === "library"
                    ? isOssMode
                      ? `对象存储文件库（s3://${ossBinding?.binding?.bucket}）：直接拖拽上传 ≤${formatBytes(maxUploadBytes)} 的部署包、报告与运维文档`
                      : "当前 Agent 持久化文件库：存放部署包、运维 Markdown、扫描报告与备份"
                    : "当前会话沙箱用于临时排障与脚本草稿，长期文件与部署包请存入「持久化文件库」"}
                </p>
                <p className="px-6 text-center text-xs">
                  {isOssMode
                    ? "支持 16 MiB 并发分片直传对象存储（不经 Gateway 内存），点击「同步到 Agent」或「问 AI」可内网秒级拉取到 Agent 执行"
                    : `支持拖拽上传（单文件上限 ${formatBytes(maxUploadBytes)}）；管理员可点击顶部「绑定 OSS」升级为 1 GiB 对象存储直传`}
                </p>
              </div>
            )}
          </div>
        </section>
      </div>

      {/* 管理员 OSS Bucket 绑定弹窗 */}
      <Dialog open={bindDialogOpen} onOpenChange={(open) => !bindBusy && setBindDialogOpen(open)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>配置 Agent 对象存储（OSS / S3）绑定</DialogTitle>
            <DialogDescription>
              为 {target.cluster}/{target.instance} 关联一个专属 Bucket（或共享桶前缀），开启最高 1 GiB～5 GiB 浏览器并发分片直传与跨重建永久存储。
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            {bindError && <StatusBanner tone="error">{bindError}</StatusBanner>}
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">对象存储托管凭据（通用密钥）</label>
              {opaqueCreds.length > 0 ? (
                <Select scale="sm" value={bindCredRef} onChange={(e) => setBindCredRef(e.target.value)} disabled={bindBusy}>
                  <option value="">请选择已授权给当前 Agent 的通用密钥凭据…</option>
                  {opaqueCreds.map((c) => (
                    <option key={c.name} value={c.name}>
                      {c.name}（{c.scope} · {c.state || "active"}）
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  scale="sm"
                  value={bindCredRef}
                  onChange={(e) => setBindCredRef(e.target.value)}
                  disabled={bindBusy}
                  placeholder="例如：cluster-oss-s3"
                />
              )}
              <p className="text-2xs text-muted-foreground">
                凭据数据键需包含 endpoint、access_key_id、secret_access_key（可选 internal_endpoint、region、path_style），并在「凭据」页授权并激活至当前目标。
              </p>
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div className="space-y-1">
                <label className="text-xs font-medium text-foreground">Bucket 名称</label>
                <Input
                  scale="sm"
                  value={bindBucket}
                  onChange={(e) => setBindBucket(e.target.value)}
                  disabled={bindBusy}
                  placeholder="doops-prod-admin"
                />
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium text-foreground">对象前缀（可选）</label>
                <Input
                  scale="sm"
                  value={bindPrefix}
                  onChange={(e) => setBindPrefix(e.target.value)}
                  disabled={bindBusy}
                  placeholder="留空表示独占整桶"
                />
              </div>
            </div>
            <div className="grid grid-cols-3 gap-2.5">
              <div className="space-y-1">
                <label className="text-xs font-medium text-foreground">单文件上传上限</label>
                <Select scale="sm" value={bindMaxBytes} onChange={(e) => setBindMaxBytes(e.target.value)} disabled={bindBusy}>
                  <option value={String(ONE_GIB)}>1 GiB（推荐）</option>
                  <option value={String(2 * ONE_GIB)}>2 GiB</option>
                  <option value={String(5 * ONE_GIB)}>5 GiB</option>
                </Select>
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium text-foreground">URL 风格</label>
                <Select scale="sm" value={bindPathStyle} onChange={(e) => setBindPathStyle(e.target.value)} disabled={bindBusy}>
                  <option value="true">Path-Style（MinIO / RustFS）</option>
                  <option value="false">Virtual-Host（OSS / COS）</option>
                </Select>
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium text-foreground">桶不存在时</label>
                <Select scale="sm" value={bindAutoCreate} onChange={(e) => setBindAutoCreate(e.target.value)} disabled={bindBusy}>
                  <option value="true">自动创建 Bucket</option>
                  <option value="false">仅校验已有 Bucket</option>
                </Select>
              </div>
            </div>
          </DialogBody>
          <DialogFooter className="flex-wrap justify-between gap-2">
            <div>
              {isOssMode && (
                <Button size="sm" variant="danger" disabled={bindBusy} onClick={() => void handleUnbindOss()}>
                  解除 OSS 绑定
                </Button>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button size="sm" variant="ghost" disabled={bindBusy} onClick={() => setBindDialogOpen(false)}>
                取消
              </Button>
              <Button size="sm" variant="primary" disabled={bindBusy} onClick={() => void handleSaveOssBinding()}>
                {bindBusy ? "正在校验连通性…" : "校验并保存绑定"}
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {dragging && (
        <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-background/80">
          <div className="rounded-xl border-2 border-dashed border-primary/60 bg-card px-6 py-4 text-center shadow-sm">
            <UploadIcon width={22} height={22} className="mx-auto text-primary" />
            <p className="mt-2 text-sm font-medium">
              {locked ? "正在执行其他操作，稍后再拖入" : "松开鼠标，上传到当前目录"}
            </p>
            <p className="mt-0.5 font-mono text-xs text-muted-foreground">
              {isOssMode
                ? `直传对象存储 s3://${ossBinding?.binding?.bucket} · 单文件上限 ${formatBytes(maxUploadBytes)}`
                : `${cwd} · ≤${formatBytes(maxUploadBytes)} 自动分块`}
            </p>
          </div>
        </div>
      )}
      {dialog}
    </div>
  )
}
