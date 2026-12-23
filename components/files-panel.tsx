"use client"

import { Badge, Button, buttonVariants, SegmentedControl, StatusBanner, Textarea } from "./ui"
import { Markdown } from "./markdown"
import { cn } from "@/lib/cn"
import { SessionInput } from "./session-input"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { Sparkles, ShieldAlert } from "lucide-react"
import { apiRequest } from "@/lib/api-client"
import { callTool, extractText, type Session, type Target } from "@/lib/client"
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
}

interface UploadProgress {
  total: number
  done: number
  current: string
  detail: string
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
  loading?: boolean
  error?: string
}

interface LegacyKbDocSummary {
  id: string
  path: string
  title: string
}

interface LegacyKbDocDetail extends LegacyKbDocSummary {
  content: string
}

// 256 KiB 以内的文本文件直接 file_write 一次写入
const MAX_INLINE_BYTES = 256 * 1024
// 在线 PDF/图片预览上限 16 MiB，避免浏览器内存暴涨
const MAX_PREVIEW_BYTES = 16 * 1024 * 1024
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
  const cache = useMemo(() => getFilesWorkspaceCache(session, target.key), [session, target.key])
  const [scope, setScope] = useState<FileBrowserScope>(() => cache.scope)
  const [libraryStatus, setLibraryStatus] = useState<FileLibraryStatus>({
    root: DEFAULT_FILE_LIBRARY_ROOT,
    persistent: false,
    fstype: "",
    freeBytes: 0,
    totalBytes: 0,
    mountPoint: "",
    probed: false,
  })

  const sandboxRoot = workspaceRootPath(sessionId)
  const activeRoot = scope === "library" ? libraryStatus.root : sandboxRoot || ""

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
  const drafts = useRef(cache.drafts)
  drafts.current = cache.drafts
  const [busy, setBusy] = useState(false)
  const [status, setStatus] = useState<{ kind: "ok" | "err"; text: string } | null>(null)

  const [upload, setUpload] = useState<UploadProgress | null>(null)
  const [showCmd, setShowCmd] = useState(false)
  const [copied, setCopied] = useState(false)
  const [maint, setMaint] = useState<({ running: boolean } & MaintenanceLog) | null>(null)
  const [dragging, setDragging] = useState(false)
  const dragDepth = useRef(0)
  const [retryItems, setRetryItems] = useState<UploadItem[]>([])
  const [legacyKbCount, setLegacyKbCount] = useState(0)
  const [migratingLegacy, setMigratingLegacy] = useState(false)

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

  const activeOp = Boolean(busy || upload?.active || maint?.running || migratingLegacy)
  const locked = busy || Boolean(upload?.active) || Boolean(maint?.running) || migratingLegacy
  const [draftTick, setDraftTick] = useState(0)
  const touchDrafts = useCallback(() => setDraftTick((tick) => tick + 1), [])
  const editor = useRef({ openPath, content })
  editor.current = { openPath, content }
  const listRequest = useRef(0)

  useEffect(() => {
    onRunningChange?.(activeOp)
    return () => onRunningChange?.(false)
  }, [activeOp, onRunningChange])

  // 收集一次 doops_shell 调用的 stdout 与错误；result 里的启动失败也算失败。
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
    async (dir: string, overrideRoot?: string) => {
      const request = ++listRequest.current
      const stale = () => request !== listRequest.current
      const rootToUse = overrideRoot || activeRoot
      setListBusy(true)
      setListErr("")
      let buf = ""
      try {
        const safeRel = relativePathUnderRoot(rootToUse, dir)
        if (safeRel === null || !rootToUse) {
          setEntries([])
          setListErr("目录路径无效")
          return
        }
        const remoteDir = safeRel ? `${rootToUse}/${safeRel}` : rootToUse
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
    [session, target.cluster, target.instance, sessionId, activeRoot],
  )

  // 探测 Agent 文件库根目录与持久卷状态，并自动列出默认目录
  useEffect(() => {
    let cancelled = false
    async function init() {
      if (scope === "library") {
        try {
          const res = await runShell(buildFileLibraryProbeCommand())
          if (cancelled) return
          const probed = parseFileLibraryProbeOutput(res.output)
          setLibraryStatus(probed)
          const startDir =
            relativePathUnderRoot(probed.root, cache.libraryCwd) !== null ? cache.libraryCwd : probed.root
          await list(startDir, probed.root)
        } catch {
          if (!cancelled) await list(DEFAULT_FILE_LIBRARY_ROOT, DEFAULT_FILE_LIBRARY_ROOT)
        }
      } else {
        const root = workspaceRootPath(sessionId) || ""
        const startDir = root && relativePathUnderRoot(root, cache.sandboxCwd) !== null ? cache.sandboxCwd : root
        if (root) await list(startDir, root)
      }
    }
    void init()
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target.key, scope, sessionId])

  // 静默检查旧版 MongoDB 知识库是否仍有残留文档（若有，才显示一次性导出提示）
  useEffect(() => {
    if (scope !== "library") return
    let cancelled = false
    apiRequest<{ total?: number; documents?: LegacyKbDocSummary[] }>("/api/kb?limit=1", { method: "GET" })
      .then((res) => {
        if (cancelled) return
        const count = typeof res.total === "number" ? res.total : Array.isArray(res.documents) ? res.documents.length : 0
        setLegacyKbCount(count)
      })
      .catch(() => {
        if (!cancelled) setLegacyKbCount(0)
      })
    return () => {
      cancelled = true
    }
  }, [scope, target.key])

  // 分块读取二进制字节（用于下载与图片/PDF 在线预览）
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
    async (path: string, rootOverride?: string, scopeOverride?: FileBrowserScope) => {
      const currentScope = scopeOverride ?? scope
      const currentRoot = rootOverride ?? activeRoot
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

      // 二进制 / PDF / 图片文件走专用预览或元信息卡片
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

      // 文本 / Markdown 文件读取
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
        // 兼容旧版 Agent（尚不支持绝对路径文件库直读时回退到受控分块读取）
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

  // 支持从漏洞详情页等位置深链直达并打开指定文件
  useEffect(() => {
    const rawTargetPath = initialFilePath?.trim()
    if (!rawTargetPath) return
    const targetPath: string = rawTargetPath
    let cancelled = false
    async function jump() {
      const isSandboxPath = Boolean(sandboxRoot && relativePathUnderRoot(sandboxRoot, targetPath) !== null)
      const nextScope: FileBrowserScope = isSandboxPath ? "sandbox" : "library"
      let rootToUse = isSandboxPath ? sandboxRoot || "" : libraryStatus.root
      if (!isSandboxPath && !libraryStatus.probed) {
        const res = await runShell(buildFileLibraryProbeCommand())
        if (cancelled) return
        const probed = parseFileLibraryProbeOutput(res.output)
        setLibraryStatus(probed)
        rootToUse = probed.root
      }
      if (cancelled) return
      setScope(nextScope)
      const rel = relativePathUnderRoot(rootToUse, targetPath)
      if (rel !== null) {
        const dir = parentPathUnderRoot(rootToUse, targetPath)
        await list(dir, rootToUse)
        if (!cancelled && rel) {
          await openFile(targetPath, rootToUse, nextScope)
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

  // 写入文本文件：优先 file_write，旧 Agent 写文件库时自动走安全分片写入
  const writeRemoteText = useCallback(
    async (path: string, text: string, signal?: AbortSignal) => {
      const rel = relativePathUnderRoot(activeRoot, path)
      if (rel === null || !rel) throw new Error("写入路径必须位于当前根目录内")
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
        let stageErr: string | null = null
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
    [activeRoot, scope, session, target.cluster, target.instance, sessionId, runShell],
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
      setStatus({ kind: "ok", text: unchanged ? "已保存到文件库" : "已写入保存时的内容，之后的修改尚未保存" })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  async function newFile() {
    if (locked) return
    const name = await prompt({
      title: "新建文件",
      message: "支持 Markdown（.md）、配置或脚本，保存后写入当前目录。",
      label: "文件名",
      placeholder: "runbook.md",
      confirmLabel: "创建",
    })
    if (!name) return
    const path = joinPathUnderRoot(activeRoot, cwd, name)
    if (!path) {
      setStatus({ kind: "err", text: "文件名必须位于当前根目录内" })
      return
    }
    revokePreviewBlob()
    setBinaryMeta(null)
    drafts.current.set(path, "")
    touchDrafts()
    setOpenPath(path)
    setContent("")
    setDirty(true)
    setMdMode("edit")
    setStatus({ kind: "ok", text: "草稿已创建，输入内容后点击保存即可落盘" })
  }

  async function migrateLegacyKnowledgeBase() {
    if (locked || legacyKbCount <= 0) return
    const ok = await confirm({
      title: `导出旧版数据库中的 ${legacyKbCount} 篇文档到文件库？`,
      message: `所有文档将以真实 Markdown 文件导出到 ${libraryStatus.root}/knowledge/migrated/，不会删除旧数据。`,
      confirmLabel: "开始导出",
    })
    if (!ok) return
    setMigratingLegacy(true)
    setStatus(null)
    try {
      const listRes = await apiRequest<{ documents?: LegacyKbDocSummary[] }>("/api/kb?limit=200", { method: "GET" })
      const docs = Array.isArray(listRes.documents) ? listRes.documents : []
      let exported = 0
      for (const item of docs) {
        const detail = await apiRequest<LegacyKbDocDetail>(`/api/kb/${encodeURIComponent(item.id)}`, { method: "GET" })
        const rawRel = (detail.path || `${detail.title || detail.id}.md`).replace(/^\/+/, "")
        const safeRel = rawRel
          .split("/")
          .map((seg) => seg.replace(/[^A-Za-z0-9\u4e00-\u9fa5._-]+/g, "_"))
          .filter((seg) => seg && seg !== "." && seg !== "..")
          .join("/")
        const finalRel = safeRel.endsWith(".md") ? safeRel : `${safeRel || item.id}.md`
        const dest = `${libraryStatus.root}/knowledge/migrated/${finalRel}`
        await writeRemoteText(dest, detail.content || `# ${detail.title || item.id}\n`)
        exported++
      }
      setLegacyKbCount(0)
      setStatus({ kind: "ok", text: `已将 ${exported} 篇旧文档导出至 ${libraryStatus.root}/knowledge/migrated/` })
      await list(`${libraryStatus.root}/knowledge/migrated`, libraryStatus.root)
    } catch (err) {
      setStatus({ kind: "err", text: `导出旧文档失败：${friendlyFileError((err as Error).message)}` })
    } finally {
      setMigratingLegacy(false)
    }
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
    const remoteDir = safeRel ? `${activeRoot}/${safeRel}` : activeRoot
    const res = await runShell(`mkdir -p ${shq(remoteDir)}`, signal)
    if (res.error) throw new Error(res.error)
  }

  async function uploadChunked(file: File, dest: string, signal?: AbortSignal) {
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
      setUpload((p) => (p ? { ...p, detail: `分片 ${i + 1}/${total}` } : p))
      const chunk = encodeBase64Chunk(
        bytes.subarray(i * TRANSFER_CHUNK_BYTES, Math.min((i + 1) * TRANSFER_CHUNK_BYTES, bytes.length)),
      )
      const partRel = `${UPLOAD_PARTS_DIR}/${uploadId}/${partFileName(i)}`
      let stageErr: string | null = null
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
    setUpload({ total: items.length, done: 0, current: "", detail: "", failed: 0, active: true, stopping: false })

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
        /* 写文件时若目录仍然缺失会再报一次 */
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
      setUpload((p) => (p ? { ...p, current: item.rel, detail: "" } : p))
      if (!looksTextual(item.file) && item.file.size > MAX_TRANSFER_BYTES) {
        pending.push(item)
        failed++
        done++
        reasons.push(`${item.rel}：超过 ${formatBytes(MAX_TRANSFER_BYTES)}`)
        setUpload((p) => (p ? { ...p, done, failed } : p))
        continue
      }
      try {
        if (looksTextual(item.file)) {
          await writeRemoteText(item.path, await item.file.text(), signal)
        } else {
          await uploadChunked(item.file, item.path, signal)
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
      setStatus({ kind: "ok", text: `上传完成：成功 ${ok} 个文件。` })
    }
    await list(cwd)
  }

  async function downloadFile(path: string, name: string) {
    if (locked) return
    setBusy(true)
    setStatus(null)
    try {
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
      const res = await runShell(`rm -rf -- ${shq(path)}`)
      if (res.error) throw new Error(res.error)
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

  async function renameEntry(path: string, name: string) {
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
      const res = await runShell(
        `if [ -e ${shq(newPath)} ]; then echo "rename failed: target exists"; exit 1; fi; mv -n -- ${shq(path)} ${shq(newPath)}`,
      )
      if (res.output.includes("rename failed: target exists")) throw new Error(`目标 ${newName} 已存在`)
      if (res.error) throw new Error(friendlyFileError(res.error))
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
      placeholder: "runbooks",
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
      const res = await runShell(`mkdir -p -- ${shq(path)}`)
      if (res.error) throw new Error(friendlyFileError(res.error))
      setStatus({ kind: "ok", text: `已创建目录 ${name}` })
      await list(cwd)
    } catch (err) {
      setStatus({ kind: "err", text: friendlyFileError((err as Error).message) })
    } finally {
      setBusy(false)
    }
  }

  function askAiAboutOpenFile() {
    if (!openPath || !onAskAiFollowUp) return
    const rel = relativePathUnderRoot(activeRoot, openPath) ?? openPath
    onAskAiFollowUp({
      target,
      autoSend: false,
      origin: { view: "files", path: openPath, label: "返回文件库" },
      prompt: buildAskAiWithFilePrompt({
        filePath: openPath,
        relativePath: rel,
        target,
        scope,
      }),
    })
  }

  function analyzeOpenFileAsVulnReport() {
    if (!openPath || !onAskAiFollowUp) return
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
        workspacePath: openPath,
        target,
      }),
    })
  }

  const pushCommand =
    scope === "library"
      ? `doops -session ${sessionId} push --target <configured-target> --src ./your-folder`
      : `doops -session ${sessionId} push \\\n  --target <configured-target> \\\n  --src ./your-folder`

  async function copyCommand() {
    try {
      await navigator.clipboard.writeText(pushCommand.replace(/\\\n\s*/g, " "))
      setCopied(true)
      setTimeout(() => setCopied(false), 1800)
    } catch {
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

  return (
    <div
      className="relative flex h-full min-h-0 flex-col"
      onDragEnter={onDragEnter}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      {/* 顶部工具栏：持久化文件库 / 当前会话沙箱 切换 + 持久卷状态 + 上传 */}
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
            {libraryStatus.probed ? (
              libraryStatus.persistent ? (
                <Badge variant="success">
                  持久化已就绪 · 剩余 {formatBytes(libraryStatus.freeBytes)}
                </Badge>
              ) : (
                <Badge variant="warning">
                  容器临时层（{libraryStatus.fstype || "overlay"}）· 重建将丢失
                </Badge>
              )
            ) : (
              <Badge variant="outline">正在检查持久卷…</Badge>
            )}
            <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground lg:inline">
              {cwd}
            </code>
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
            title="选择文件上传，也可以把文件直接拖进本页"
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
          <Button onClick={() => setShowCmd((v) => !v)} size="sm" className={showCmd ? "border-primary/50" : ""}>
            <CopyIcon width={14} height={14} /> CLI 同步
          </Button>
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
            const targetDir = absolutePathUnderRoot(libraryStatus.root, q.rel) || libraryStatus.root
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
                onClick={() => void list(targetDir, libraryStatus.root)}
              >
                {q.label}
              </Button>
            )
          })}
          {legacyKbCount > 0 && (
            <Button
              size="sm"
              variant="outline"
              disabled={locked}
              className="ml-auto"
              onClick={() => void migrateLegacyKnowledgeBase()}
            >
              {migratingLegacy ? "正在导出…" : `迁出旧版数据库文档（${legacyKbCount}）`}
            </Button>
          )}
        </div>
      )}

      {/* 诚实持久态警告：仅在探测确认未挂持久卷时提示 */}
      {scope === "library" && libraryStatus.probed && !libraryStatus.persistent && (
        <StatusBanner tone="warning" className="mx-4 mt-2 shrink-0">
          当前 Agent（{target.cluster}/{target.instance}）的文件库目录 <code className="font-mono">{libraryStatus.root}</code> 位于容器临时文件系统，Agent 升级重建后文件将丢失。建议在 Helm 中启用 <code className="font-mono">persistence.enabled=true</code> 挂载持久卷（PVC）。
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
      {showCmd && (
        <div className="shrink-0 border-b bg-muted/30 px-3 py-3">
          <div className="mb-1.5 flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              大文件 / 整个目录可通过 CLI 极速推送到会话沙箱 <code className="font-mono">{sandboxRoot || "—"}</code>，再按需移入文件库 <code className="font-mono">{libraryStatus.root}</code>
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
              {upload.active ? (upload.stopping ? "正在停止…" : "上传中…") : "上传结束"} {upload.done}/{upload.total}
              {upload.failed > 0 && <span className="ml-1 text-destructive">（{upload.failed} 失败/跳过）</span>}
            </span>
            <span className="flex min-w-0 items-center gap-2">
              <span className="truncate font-mono text-muted-foreground">
                {upload.current}
                {upload.detail && ` ${upload.detail}`}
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
            <div className="progress-fill" style={{ width: `${upload.total ? (upload.done / upload.total) * 100 : 0}%` }} />
          </div>
        </div>
      )}

      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        {/* 左侧文件浏览器 */}
        <aside className="flex max-h-56 w-full shrink-0 flex-col border-b bg-card/40 md:max-h-none md:w-72 md:border-r md:border-b-0">
          <div className="flex items-center justify-between gap-1 border-b px-3 py-2">
            <span className="text-xs font-medium text-muted-foreground">
              {scope === "library" ? `${target.cluster}/${target.instance} 文件库` : "会话沙箱目录"}
            </span>
            <div className="flex items-center gap-1">
              <Button onClick={() => void newFile()} title="新建文件" aria-label="新建文件" variant="ghost" size="sm" icon>
                <PlusIcon width={15} height={15} />
              </Button>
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
              {scope === "library" ? "files" : sessionId}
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
              <p className="px-2 py-2 text-xs text-muted-foreground">空目录（可直接拖拽文件上传至此）</p>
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
                      onClick={() => void renameEntry(full, e.name)}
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
              {openPath || "未选择文件"}
              {dirty && <span className="ml-1 text-warning">●</span>}
            </span>
            <span className="flex shrink-0 flex-wrap items-center gap-1.5">
              {openPath && onAskAiFollowUp && (
                <Button onClick={askAiAboutOpenFile} size="sm" variant="default" title="携带此文件路径向 AI 提问">
                  <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI
                </Button>
              )}
              {canAnalyzeVuln && (
                <Button
                  onClick={analyzeOpenFileAsVulnReport}
                  size="sm"
                  variant="default"
                  title="交由 AI 解析此报告，按主机/代码/网站三分类归档至安全中心漏洞管理"
                >
                  <ShieldAlert className="size-3.5" aria-hidden="true" /> AI 解析漏洞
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
                  ) : binaryMeta.kind === "image" && binaryMeta.blobUrl ? (
                    <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto p-4">
                      {/* eslint-disable-next-line @next/next/no-img-element */}
                      <img src={binaryMeta.blobUrl} alt={openPath.split("/").pop() || "image"} className="max-h-full max-w-full rounded object-contain" />
                    </div>
                  ) : binaryMeta.kind === "pdf" && binaryMeta.blobUrl ? (
                    <iframe
                      src={binaryMeta.blobUrl}
                      title={openPath.split("/").pop() || "PDF 预览"}
                      className="h-full w-full flex-1 rounded-lg border-0"
                    />
                  ) : (
                    <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
                      <FileIcon width={32} height={32} className="text-primary" />
                      <div className="space-y-1">
                        <p className="text-sm font-medium text-foreground">{openPath.split("/").pop()}</p>
                        <p className="font-mono text-xs text-muted-foreground">
                          {openPath}
                          {binaryMeta.size > 0 ? ` · ${formatBytes(binaryMeta.size)}` : ""}
                        </p>
                        <p className="text-xs text-muted-foreground">
                          此文件为二进制文档（如 Word / Excel / 压缩包），可下载原件或直接交由 AI 本地解析。
                        </p>
                      </div>
                      <div className="flex flex-wrap items-center justify-center gap-2">
                        <Button size="sm" onClick={() => void downloadFile(openPath, openPath.split("/").pop() || "file")}>
                          <DownloadIcon width={14} height={14} /> 下载原件
                        </Button>
                        {onAskAiFollowUp && (
                          <Button size="sm" variant="primary" onClick={askAiAboutOpenFile}>
                            <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI（本地直读）
                          </Button>
                        )}
                        {canAnalyzeVuln && (
                          <Button size="sm" variant="default" onClick={analyzeOpenFileAsVulnReport}>
                            <ShieldAlert className="size-3.5" aria-hidden="true" /> AI 解析并归档漏洞
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              ) : isMarkdown && mdMode === "preview" ? (
                <div className="h-full overflow-auto rounded-lg border bg-background px-5 py-4">
                  {content.trim() ? (
                    <Markdown content={content} variant="document" allowImages={false} />
                  ) : (
                    <p className="text-xs text-muted-foreground">空文档</p>
                  )}
                </div>
              ) : isMarkdown && mdMode === "split" ? (
                <div className="grid h-full min-h-0 grid-cols-1 gap-3 lg:grid-cols-2">
                  <Textarea
                    value={content}
                    onChange={(e) => {
                      const next = e.target.value
                      drafts.current.set(openPath, next)
                      setContent(next)
                      setDirty(true)
                    }}
                    spellCheck={false}
                    className="h-full w-full resize-none p-3 font-mono leading-relaxed"
                  />
                  <div className="h-full overflow-auto rounded-lg border bg-background px-5 py-4">
                    {content.trim() ? (
                      <Markdown content={content} variant="document" allowImages={false} />
                    ) : (
                      <p className="text-xs text-muted-foreground">预览区</p>
                    )}
                  </div>
                </div>
              ) : (
                <Textarea
                  value={content}
                  onChange={(e) => {
                    const next = e.target.value
                    drafts.current.set(openPath, next)
                    setContent(next)
                    setDirty(true)
                  }}
                  spellCheck={false}
                  className="h-full w-full resize-none p-3 font-mono leading-relaxed"
                />
              )
            ) : (
              <div className="flex h-full flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-border text-muted-foreground">
                <FileIcon width={28} height={28} />
                <p className="text-pretty px-6 text-center text-sm">
                  {scope === "library"
                    ? "这是当前 Agent 的持久化文件库：直接存放运维 Markdown、扫描报告（PDF/Word/Excel）、脚本与备份"
                    : "当前会话沙箱用于临时排障与脚本草稿，长期文件请存入「持久化文件库」"}
                </p>
                <p className="px-6 text-center text-xs">
                  拖拽文件或文件夹到本页即可上传（单文件 ≤ 64 MiB，自动 SHA-256 校验），选中文件可一键交由 AI 分析
                </p>
              </div>
            )}
          </div>
        </section>
      </div>

      {dragging && (
        <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-background/80">
          <div className="rounded-xl border-2 border-dashed border-primary/60 bg-card px-6 py-4 text-center shadow-sm">
            <UploadIcon width={22} height={22} className="mx-auto text-primary" />
            <p className="mt-2 text-sm font-medium">
              {locked ? "正在执行其他操作，稍后再拖入" : "松开鼠标，上传到当前目录"}
            </p>
            <p className="mt-0.5 font-mono text-xs text-muted-foreground">
              {cwd} · 小文本直接写入 · ≤64 MiB 自动分片
            </p>
          </div>
        </div>
      )}
      {dialog}
    </div>
  )
}
