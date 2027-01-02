"use client"

import { copyToClipboard } from "@/lib/core/clipboard"
import {
  Badge,
  Button,
  buttonVariants,
  SegmentedControl,
} from "../ui"
import { cn } from "@/lib/core/cn"
import { SessionInput } from "../console/session-input"
import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from "react"
import { Cloud, HardDrive } from "lucide-react"
import type { EditorCursorStats } from "./files-markdown-editor"
import { callTool, extractText, sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { TOOLS } from "@/lib/core/gateway"
import type { AiFollowUpRequest } from "@/lib/console/console-navigation"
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
} from "@/lib/files/file-library"
import {
  buildFileLibraryDownloadUrl,
  fetchFileLibraryBinding,
  listFileLibraryObjects,
  presignFileLibraryGet,
  runFileLibraryObjectAction,
  syncFileLibraryObjectToAgent,
  uploadFileToOSS,
  type FileLibraryBindingResponse,
} from "@/lib/files/file-library-oss"
import { buildVulnReportImportPrompt } from "@/lib/security/vulnerabilities-core"
import { workspaceRootPath } from "@/lib/files/file-library"
import { listDirectoryCommand, parseDirectoryListing } from "@/lib/files/file-library-transfer"
import {
  assembleStatCommand,
  MAX_TRANSFER_BYTES,
  parseStatBlock,
  shq,
} from "@/lib/files/file-library-transfer"
import {
  executeRemoteShell,
  fetchRemoteFileBytes,
  mkdirRemoteDir,
  uploadChunkedRemoteFile,
  writeRemoteFileText,
} from "@/lib/files/file-library-remote"
import {
  cleanResultText,
  cleanWorkspaceRequest,
  EMPTY_MAINTENANCE_LOG,
  maintenanceFailure,
  maintenanceOutput,
  type MaintenanceLog,
} from "@/lib/files/file-library-transfer"
import { formatBytes, friendlyFileError } from "@/lib/files/file-library-errors"
import {
  CopyIcon,
  FolderUpIcon,
  TrashIcon,
  UploadIcon,
} from "../shared/icons"
import { useAppDialog } from "../extensions/app-dialog"
import { FilesOssBindingDialog, ONE_GIB } from "./files-oss-binding-dialog"
import {
  FilesDirectorySidebar,
  FilesDragOverlay,
  FilesEditorPane,
  FilesStatusPanels,
  type Entry,
  type MarkdownViewMode,
  type OpenBinaryMeta,
  type UploadItem,
  type UploadProgress,
} from "./files-workspace-panes"

const MAX_INLINE_BYTES = 256 * 1024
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

  const [bindDialogOpen, setBindDialogOpen] = useState(false)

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
    (command: string, signal?: AbortSignal) =>
      executeRemoteShell({ session, target, sessionId }, command, signal),
    [session, target, sessionId],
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

  const fetchRemoteBytes = useCallback(
    (path: string, maxBytes: number) =>
      fetchRemoteFileBytes({ session, target, sessionId }, path, maxBytes),
    [session, target, sessionId],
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
    (path: string, text: string, signal?: AbortSignal) =>
      writeRemoteFileText({ session, target, sessionId, activeRoot, isOssMode, scope }, path, text, signal),
    [activeRoot, isOssMode, scope, session, target, sessionId],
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

  const mkdirRemote = (dir: string, signal?: AbortSignal) =>
    mkdirRemoteDir({ session, target, sessionId, activeRoot, isOssMode }, dir, signal)

  const uploadChunkedLocal = (file: File, dest: string, signal?: AbortSignal) =>
    uploadChunkedRemoteFile(
      { session, target, sessionId },
      file,
      dest,
      (detail, percent) =>
        setUpload((p) => (p ? { ...p, detail, ...(typeof percent === "number" ? { percent } : {}) } : p)),
      signal,
    )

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

  function hasFiles(e: DragEvent) {
    return Array.from(e.dataTransfer.types).includes("Files")
  }
  function onDragEnter(e: DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragDepth.current += 1
    setDragging(true)
  }
  function onDragOver(e: DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    e.dataTransfer.dropEffect = locked ? "none" : "copy"
  }
  function onDragLeave() {
    if (dragDepth.current === 0) return
    dragDepth.current = Math.max(0, dragDepth.current - 1)
    if (dragDepth.current === 0) setDragging(false)
  }
  function onDrop(e: DragEvent) {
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
              <Button size="sm" variant="ghost" disabled={locked} onClick={() => setBindDialogOpen(true)}>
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

      <FilesStatusPanels
        scope={scope}
        bindingLoading={bindingLoading}
        isOssMode={isOssMode}
        libraryStatus={libraryStatus}
        target={target}
        maint={maint}
        onClearMaint={() => setMaint(null)}
        showCmd={showCmd}
        sandboxRoot={sandboxRoot || ""}
        pushCommand={pushCommand}
        copied={copied}
        onCopyCommand={() => void copyCommand()}
        upload={upload}
        retryCount={retryItems.length}
        locked={locked}
        onStopUpload={stopUpload}
        onRetryUpload={() => void retryUpload()}
      />

      <div className="flex min-h-0 flex-1 flex-col md:flex-row">
        <FilesDirectorySidebar
          scope={scope}
          isOssMode={isOssMode}
          ossBinding={ossBinding}
          target={target}
          sessionId={sessionId}
          activeRoot={activeRoot}
          cwd={cwd}
          crumbs={crumbs}
          entries={entries}
          draftRows={draftRows}
          openPath={openPath}
          listBusy={listBusy}
          listErr={listErr}
          locked={locked}
          onList={(dir) => void list(dir)}
          onOpenFile={(path) => void openFile(path)}
          onNewFile={(tpl) => void newFile(tpl)}
          onNewFolder={() => void newFolder()}
          onDiscardDraft={discardDraft}
          onDownloadFile={(path, name) => void downloadFile(path, name)}
          onRenameEntry={(path, name, isDir) => void renameEntry(path, name, isDir)}
          onDeleteEntry={(path, name, isDir) => void deleteEntry(path, name, isDir)}
        />

        <FilesEditorPane
          scope={scope}
          isOssMode={isOssMode}
          ossBinding={ossBinding}
          activeRoot={activeRoot}
          maxUploadBytes={maxUploadBytes}
          openPath={openPath}
          content={content}
          dirty={dirty}
          binaryMeta={binaryMeta}
          isMarkdown={isMarkdown}
          mdMode={mdMode}
          onMdModeChange={setMdMode}
          showToc={showToc}
          onToggleToc={() => setShowToc((v) => !v)}
          cursorStats={cursorStats}
          onCursorStatsChange={setCursorStats}
          status={status}
          busy={busy}
          locked={locked}
          syncingAgent={syncingAgent}
          hasAskAiFollowUp={Boolean(onAskAiFollowUp)}
          canAnalyzeVuln={canAnalyzeVuln}
          onSyncToAgent={() => void syncOpenFileToAgent(false)}
          onAskAi={() => void askAiAboutOpenFile()}
          onAnalyzeVuln={() => void analyzeOpenFileAsVulnReport()}
          onDownloadFile={(path, name) => void downloadFile(path, name)}
          onSave={() => void save()}
          onContentChange={(path, next) => {
            drafts.current.set(path, next)
            setContent(next)
            setDirty(true)
          }}
        />
      </div>

      <FilesOssBindingDialog
        open={bindDialogOpen}
        onOpenChange={setBindDialogOpen}
        target={target}
        ossBinding={ossBinding}
        isOssMode={isOssMode}
        confirm={confirm}
        onBound={async (saved) => {
          setOssBinding(saved)
          setStatus({
            kind: "ok",
            text: `已将 ${target.cluster}/${target.instance} 绑定至对象存储 Bucket「${saved.binding?.bucket}」（单文件上限 ${formatBytes(saved.max_upload_bytes)}）`,
          })
          await list(DEFAULT_FILE_LIBRARY_ROOT, DEFAULT_FILE_LIBRARY_ROOT, true)
        }}
        onUnbound={async (res) => {
          setOssBinding(res)
          setStatus({ kind: "ok", text: "已解除对象存储绑定，切换回 Agent 本地持久化文件库" })
          await loadBindingAndInit()
        }}
      />

      <FilesDragOverlay
        dragging={dragging}
        locked={locked}
        isOssMode={isOssMode}
        bucket={ossBinding?.binding?.bucket}
        cwd={cwd}
        maxUploadBytes={maxUploadBytes}
      />
      {dialog}
    </div>
  )
}
