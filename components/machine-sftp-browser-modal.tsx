"use client"

import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react"
import type { Session } from "@/lib/client"
import { randomSession } from "@/lib/gateway"
import {
  canOpenMachineSSH,
  decodeBase64ToUint8Array,
  DEFAULT_SFTP_MAX_BYTES,
  formatFileSize,
  listMachineSFTP,
  mapMachineSSHError,
  normalizeSFTPPath,
  parentSFTPPath,
  readMachineSFTPFile,
  resolveMachineId,
  resolveMachineRelayTarget,
  resolveMachineSSHHost,
  resolveMachineSSHPort,
  resolveMachineSSHUser,
  splitSFTPBreadcrumbs,
  type SFTPEntry,
  type SFTPReadResult,
  type MachineSSHRecord,
} from "@/lib/machine-ssh"
import {
  Badge,
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  ScrollArea,
  Skeleton,
  StatusBanner,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui"

type PreviewState =
  | { status: "idle" }
  | { status: "loading"; path: string; name: string }
  | { status: "ready"; name: string; file: SFTPReadResult }
  | { status: "error"; path: string; name: string; message: string }

function formatModTime(raw: string): string {
  if (!raw) return "-"
  const parsed = Date.parse(raw)
  if (Number.isNaN(parsed)) return raw
  return new Date(parsed).toLocaleString("zh-CN", { hour12: false })
}

function triggerFileDownload(file: SFTPReadResult, fallbackName: string): void {
  const filename = file.path.split("/").filter(Boolean).pop() || fallbackName || "download.bin"
  let blob: Blob
  if (file.content_base64) {
    const bytes = decodeBase64ToUint8Array(file.content_base64)
    const buffer = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer
    blob = new Blob([buffer], { type: "application/octet-stream" })
  } else {
    blob = new Blob([file.text], { type: "text/plain;charset=utf-8" })
  }
  const url = URL.createObjectURL(blob)
  const link = document.createElement("a")
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function MachineSFTPBrowserModal({
  open,
  session,
  machine,
  onClose,
}: {
  open: boolean
  session: Session
  machine: MachineSSHRecord | null
  onClose: () => void
}) {
  const [currentPath, setCurrentPath] = useState("/")
  const [pathInput, setPathInput] = useState("/")
  const [entries, setEntries] = useState<SFTPEntry[]>([])
  const [truncated, setTruncated] = useState(false)
  const [loading, setLoading] = useState(false)
  const [listError, setListError] = useState("")
  const [downloadingPath, setDownloadingPath] = useState("")
  const [notice, setNotice] = useState("")
  const [preview, setPreview] = useState<PreviewState>({ status: "idle" })

  const sessionIdRef = useRef("")
  const listAbortRef = useRef<AbortController | null>(null)
  const readAbortRef = useRef<AbortController | null>(null)

  const machineId = resolveMachineId(machine)
  const relay = useMemo(() => resolveMachineRelayTarget(machine), [machine])
  const availability = useMemo(() => canOpenMachineSSH(machine), [machine])
  const breadcrumbs = useMemo(() => splitSFTPBreadcrumbs(currentPath), [currentPath])

  const loadDirectory = useCallback(
    async (targetPath: string) => {
      if (!machine) return
      listAbortRef.current?.abort()
      setListError("")
      setNotice("")

      if (session.demo) {
        setEntries([])
        setTruncated(false)
        setLoading(false)
        setListError("演示模式不连接真实主机的只读 SFTP 文件系统。")
        return
      }
      if (!availability.ok || !relay) {
        setEntries([])
        setTruncated(false)
        setLoading(false)
        setListError(availability.reason || "该机器暂不具备发起 SFTP 浏览的条件。")
        return
      }

      let normalized: string
      try {
        normalized = normalizeSFTPPath(targetPath)
      } catch (err) {
        setListError(err instanceof Error ? err.message : "路径格式无效")
        return
      }

      const controller = new AbortController()
      listAbortRef.current = controller
      setLoading(true)
      try {
        const result = await listMachineSFTP({
          cluster: relay.cluster,
          instance: relay.instance,
          sessionId: sessionIdRef.current || randomSession("sftp"),
          machine,
          path: normalized,
          signal: controller.signal,
        })
        if (controller.signal.aborted) return
        setCurrentPath(result.path)
        setPathInput(result.path)
        setEntries(result.entries)
        setTruncated(result.truncated)
      } catch (err) {
        if (controller.signal.aborted) return
        setListError(mapMachineSSHError(err, "sftp").hint)
      } finally {
        if (listAbortRef.current === controller) listAbortRef.current = null
        if (!controller.signal.aborted) setLoading(false)
      }
    },
    [availability.ok, availability.reason, machine, relay, session.demo],
  )

  useEffect(() => {
    if (!open || !machine) {
      listAbortRef.current?.abort()
      readAbortRef.current?.abort()
      return
    }
    sessionIdRef.current = randomSession("sftp")
    setCurrentPath("/")
    setPathInput("/")
    setEntries([])
    setTruncated(false)
    setListError("")
    setNotice("")
    setPreview({ status: "idle" })
    void loadDirectory("/")
    return () => {
      listAbortRef.current?.abort()
      readAbortRef.current?.abort()
    }
  }, [open, machine, machineId, loadDirectory])

  const handleSubmitPath = useCallback(
    (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      void loadDirectory(pathInput)
    },
    [loadDirectory, pathInput],
  )

  const handlePreviewFile = useCallback(
    async (entry: SFTPEntry) => {
      if (!machine || !relay || entry.is_dir || entry.is_symlink) return
      readAbortRef.current?.abort()
      const controller = new AbortController()
      readAbortRef.current = controller
      setNotice("")
      setPreview({ status: "loading", path: entry.path, name: entry.name })
      try {
        const file = await readMachineSFTPFile({
          cluster: relay.cluster,
          instance: relay.instance,
          sessionId: sessionIdRef.current || randomSession("sftp"),
          machine,
          path: entry.path,
          maxBytes: DEFAULT_SFTP_MAX_BYTES,
          signal: controller.signal,
        })
        if (controller.signal.aborted) return
        setPreview({ status: "ready", name: entry.name, file })
      } catch (err) {
        if (controller.signal.aborted) return
        setPreview({
          status: "error",
          path: entry.path,
          name: entry.name,
          message: mapMachineSSHError(err, "sftp").hint,
        })
      } finally {
        if (readAbortRef.current === controller) readAbortRef.current = null
      }
    },
    [machine, relay],
  )

  const handleDownloadEntry = useCallback(
    async (entry: SFTPEntry) => {
      if (!machine || !relay || entry.is_dir || entry.is_symlink) return
      if (preview.status === "ready" && preview.file.path === entry.path) {
        triggerFileDownload(preview.file, entry.name)
        setNotice(`已开始下载 ${entry.name}${preview.file.truncated ? "（已按单次上限截断）" : ""}`)
        return
      }
      setDownloadingPath(entry.path)
      setNotice("")
      try {
        const file = await readMachineSFTPFile({
          cluster: relay.cluster,
          instance: relay.instance,
          sessionId: sessionIdRef.current || randomSession("sftp"),
          machine,
          path: entry.path,
          maxBytes: DEFAULT_SFTP_MAX_BYTES,
        })
        triggerFileDownload(file, entry.name)
        setNotice(`已开始下载 ${entry.name}${file.truncated ? "（文件超过 512 KiB，已截断下载）" : ""}`)
      } catch (err) {
        setListError(mapMachineSSHError(err, "sftp").hint)
      } finally {
        setDownloadingPath("")
      }
    },
    [machine, preview, relay],
  )

  const handleCopyPreview = useCallback(async () => {
    if (preview.status !== "ready" || preview.file.is_binary) return
    try {
      await navigator.clipboard.writeText(preview.file.text)
      setNotice(`已复制 ${preview.name} 的文本内容`)
    } catch {
      setNotice("无法写入剪贴板，请手动选中复制")
    }
  }, [preview])

  const hostDisplay = resolveMachineSSHHost(machine)
  const portDisplay = resolveMachineSSHPort(machine)
  const userDisplay = resolveMachineSSHUser(machine)

  return (
    <Dialog
      open={open && Boolean(machine)}
      onOpenChange={(next) => {
        if (!next) onClose()
      }}
    >
      <DialogContent size="xl" className="max-w-5xl">
        <DialogHeader>
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <DialogTitle className="truncate">
                只读文件浏览 · {machine?.name || machineId || "未命名主机"}
              </DialogTitle>
              <Badge variant="outline">只读 SFTP</Badge>
            </div>
            <DialogDescription className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="font-mono">
                {userDisplay ? `${userDisplay}@` : ""}
                {hostDisplay || machineId}:{portDisplay}
              </span>
              {relay ? (
                <span className="font-mono">
                  中转 Agent：{relay.cluster}/{relay.instance}
                </span>
              ) : (
                <span>未绑定中转 Agent</span>
              )}
              <span>单次读取上限 {formatFileSize(DEFAULT_SFTP_MAX_BYTES)}，符号链接禁止穿透</span>
            </DialogDescription>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" size="sm" variant="ghost" onClick={onClose}>
              关闭
            </Button>
          </div>
        </DialogHeader>

        <div className="space-y-2 border-b bg-muted/20 px-4 py-2.5">
          <form onSubmit={handleSubmitPath} className="flex flex-wrap items-center gap-2">
            <Input
              scale="sm"
              className="min-w-0 flex-1 font-mono"
              aria-label="远端目录路径"
              placeholder="/etc"
              value={pathInput}
              disabled={loading || session.demo || !relay}
              onChange={(e) => setPathInput(e.target.value)}
            />
            <Button type="submit" size="sm" variant="primary" disabled={loading || session.demo || !relay}>
              前往
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={loading || currentPath === "/" || session.demo || !relay}
              onClick={() => void loadDirectory(parentSFTPPath(currentPath))}
            >
              上一级
            </Button>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              disabled={loading || session.demo || !relay}
              onClick={() => void loadDirectory(currentPath)}
            >
              {loading ? "加载中…" : "刷新"}
            </Button>
          </form>

          <nav aria-label="目录面包屑" className="flex flex-wrap items-center gap-1 text-xs">
            {breadcrumbs.map((crumb, index) => {
              const isLast = index === breadcrumbs.length - 1
              return (
                <span key={crumb.path} className="inline-flex items-center gap-1">
                  {index > 0 ? <span className="text-muted-foreground">/</span> : null}
                  <Button
                    type="button"
                    size="sm"
                    variant={isLast ? "secondary" : "ghost"}
                    className="h-6 px-1.5 font-mono text-xs"
                    disabled={loading || isLast}
                    onClick={() => void loadDirectory(crumb.path)}
                  >
                    {crumb.label}
                  </Button>
                </span>
              )
            })}
          </nav>
        </div>

        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4">
          {listError ? (
            <StatusBanner tone="error" className="flex flex-wrap items-center justify-between gap-2">
              <span className="break-words">{listError}</span>
              <Button type="button" size="sm" variant="outline" onClick={() => void loadDirectory(currentPath)}>
                重试
              </Button>
            </StatusBanner>
          ) : null}

          {notice ? (
            <StatusBanner tone="info" compact>
              {notice}
            </StatusBanner>
          ) : null}

          {truncated ? (
            <StatusBanner tone="warning" compact>
              当前目录条目较多，列表已按服务端安全上限截断；可直接输入子路径精准定位。
            </StatusBanner>
          ) : null}

          {loading ? (
            <div role="status" className="space-y-2">
              <span className="sr-only">正在读取远端目录…</span>
              <Skeleton className="h-9 w-full" />
              <Skeleton className="h-9 w-full" />
              <Skeleton className="h-9 w-full" />
              <Skeleton className="h-9 w-full" />
            </div>
          ) : entries.length > 0 ? (
            <Table wrapperClassName="rounded-lg border">
              <TableHeader className="bg-muted/40">
                <TableRow className="hover:bg-transparent">
                  <TableHead>名称</TableHead>
                  <TableHead className="whitespace-nowrap">类型</TableHead>
                  <TableHead className="whitespace-nowrap">权限</TableHead>
                  <TableHead className="whitespace-nowrap">大小</TableHead>
                  <TableHead className="whitespace-nowrap">修改时间</TableHead>
                  <TableHead className="whitespace-nowrap text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {entries.map((entry) => {
                  const isDownloading = downloadingPath === entry.path
                  const isSelected =
                    (preview.status === "loading" && preview.path === entry.path) ||
                    (preview.status === "ready" && preview.file.path === entry.path)
                  return (
                    <TableRow key={entry.path} className={isSelected ? "bg-muted/30" : undefined}>
                      <TableCell className="font-mono text-xs">
                        {entry.is_symlink ? (
                          <span className="break-all text-muted-foreground">{entry.name}</span>
                        ) : entry.is_dir ? (
                          <Button
                            type="button"
                            size="sm"
                            variant="link"
                            className="h-auto p-0 font-mono text-xs"
                            onClick={() => void loadDirectory(entry.path)}
                          >
                            {entry.name}/
                          </Button>
                        ) : (
                          <Button
                            type="button"
                            size="sm"
                            variant="link"
                            className="h-auto p-0 font-mono text-xs text-foreground"
                            onClick={() => void handlePreviewFile(entry)}
                          >
                            {entry.name}
                          </Button>
                        )}
                      </TableCell>
                      <TableCell className="whitespace-nowrap">
                        {entry.is_symlink ? (
                          <Badge variant="warning">符号链接（只读禁止穿透）</Badge>
                        ) : entry.is_dir ? (
                          <Badge variant="primary">目录</Badge>
                        ) : (
                          <Badge variant="outline">文件</Badge>
                        )}
                      </TableCell>
                      <TableCell className="whitespace-nowrap font-mono text-xs text-muted-foreground">
                        {entry.mode || "-"}
                      </TableCell>
                      <TableCell className="whitespace-nowrap font-mono text-xs text-muted-foreground">
                        {entry.is_dir ? "-" : formatFileSize(entry.size)}
                      </TableCell>
                      <TableCell className="whitespace-nowrap font-mono text-xs text-muted-foreground">
                        {formatModTime(entry.mod_time)}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-right">
                        <div className="inline-flex items-center justify-end gap-1.5">
                          {entry.is_symlink ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              disabled
                              title="符号链接只读禁止穿透"
                            >
                              禁止读取
                            </Button>
                          ) : entry.is_dir ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              onClick={() => void loadDirectory(entry.path)}
                            >
                              进入
                            </Button>
                          ) : (
                            <>
                              <Button
                                type="button"
                                size="sm"
                                variant="outline"
                                onClick={() => void handlePreviewFile(entry)}
                              >
                                预览
                              </Button>
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                disabled={isDownloading}
                                onClick={() => void handleDownloadEntry(entry)}
                              >
                                {isDownloading ? "下载中…" : "下载"}
                              </Button>
                            </>
                          )}
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          ) : !listError ? (
            <EmptyState
              role="status"
              title="当前目录为空"
              description={`目录 ${currentPath} 下没有可见的文件或子目录。`}
              action={
                currentPath !== "/" ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void loadDirectory(parentSFTPPath(currentPath))}
                  >
                    返回上一级
                  </Button>
                ) : undefined
              }
            />
          ) : null}

          {preview.status !== "idle" ? (
            <section aria-label="文件预览" className="space-y-2 rounded-lg border bg-muted/20 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h4 className="truncate font-mono text-xs font-semibold text-foreground">
                      {preview.status === "ready" ? preview.file.path : preview.path}
                    </h4>
                    {preview.status === "ready" ? (
                      <>
                        <Badge variant="outline" className="font-mono">
                          {formatFileSize(preview.file.size)}
                        </Badge>
                        {preview.file.is_binary ? (
                          <Badge variant="warning">二进制文件</Badge>
                        ) : null}
                        {preview.file.truncated ? (
                          <Badge variant="warning">已截断（超过 {formatFileSize(DEFAULT_SFTP_MAX_BYTES)}）</Badge>
                        ) : null}
                      </>
                    ) : null}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-1.5">
                  {preview.status === "ready" && !preview.file.is_binary ? (
                    <Button type="button" size="sm" variant="ghost" onClick={() => void handleCopyPreview()}>
                      复制文本
                    </Button>
                  ) : null}
                  {preview.status === "ready" ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="primary"
                      onClick={() => triggerFileDownload(preview.file, preview.name)}
                    >
                      下载文件
                    </Button>
                  ) : null}
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      readAbortRef.current?.abort()
                      setPreview({ status: "idle" })
                    }}
                  >
                    关闭预览
                  </Button>
                </div>
              </div>

              {preview.status === "loading" ? (
                <div role="status" className="space-y-2">
                  <span className="sr-only">正在读取文件内容…</span>
                  <Skeleton className="h-5 w-2/3" />
                  <Skeleton className="h-24 w-full" />
                </div>
              ) : preview.status === "error" ? (
                <StatusBanner tone="error">{preview.message}</StatusBanner>
              ) : preview.file.is_binary ? (
                <StatusBanner tone="warning">
                  该文件包含二进制数据，无法按 UTF-8 文本预览；可点击右上角「下载文件」取回本地查看。
                </StatusBanner>
              ) : (
                <ScrollArea className="max-h-64 rounded-md border bg-background p-3">
                  <pre className="whitespace-pre-wrap break-all font-mono text-xs text-foreground">
                    {preview.file.text || "（空文件）"}
                  </pre>
                </ScrollArea>
              )}
            </section>
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  )
}
