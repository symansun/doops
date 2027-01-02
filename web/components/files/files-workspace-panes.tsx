"use client"

import dynamic from "next/dynamic"
import { useMemo, useRef } from "react"
import { BookOpen, FileText, ListTree, RefreshCw, ShieldAlert, Sparkles } from "lucide-react"
import type { Target } from "@/lib/core/client"
import { cn } from "@/lib/core/cn"
import {
  joinPathUnderRoot,
  parentPathUnderRoot,
  relativePathUnderRoot,
  type FileBrowserScope,
  type FileLibraryStatus,
} from "@/lib/files/file-library"
import type { FileLibraryBindingResponse } from "@/lib/files/file-library-oss"
import { formatBytes } from "@/lib/files/file-library-errors"
import type { MaintenanceLog } from "@/lib/files/file-library-transfer"
import { extractMarkdownToc } from "@/lib/core/markdown-render"
import type { EditorCursorStats } from "./files-markdown-editor"
import {
  CheckIcon,
  ChevronRightIcon,
  CopyIcon,
  DownloadIcon,
  FileIcon,
  FolderIcon,
  FolderPlusIcon,
  PencilIcon,
  PlusIcon,
  RefreshIcon,
  SaveIcon,
  TrashIcon,
  UploadIcon,
} from "../shared/icons"
import { Markdown } from "../shared/markdown"
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  SegmentedControl,
  StatusBanner,
} from "../ui"

export interface Entry {
  name: string
  isDir: boolean
  size?: number
  etag?: string
}

export interface UploadProgress {
  total: number
  done: number
  current: string
  detail: string
  percent?: number
  failed: number
  active: boolean
  stopping: boolean
}

export interface UploadItem {
  file: File
  rel: string
  path: string
}

export type MarkdownViewMode = "preview" | "edit" | "split"

export interface OpenBinaryMeta {
  path: string
  size: number
  kind: "image" | "pdf" | "binary"
  blobUrl?: string
  presignedUrl?: string
  loading?: boolean
  error?: string
}

export interface OpsDocTemplate {
  id: string
  label: string
  suggestedName: string
  body: string
}

const FileMarkdownEditor = dynamic(
  () => import("./files-markdown-editor").then((m) => m.FileMarkdownEditor),
  {
    ssr: false,
    loading: () => (
      <div className="flex h-full items-center justify-center bg-background text-xs text-muted-foreground">
        正在加载编辑器…
      </div>
    ),
  },
)

export const OPS_DOC_TEMPLATES: ReadonlyArray<{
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

export function FileMarkdownPreview({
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

export function FilesStatusPanels({
  scope,
  bindingLoading,
  isOssMode,
  libraryStatus,
  target,
  maint,
  onClearMaint,
  showCmd,
  sandboxRoot,
  pushCommand,
  copied,
  onCopyCommand,
  upload,
  retryCount,
  locked,
  onStopUpload,
  onRetryUpload,
}: {
  scope: FileBrowserScope
  bindingLoading: boolean
  isOssMode: boolean
  libraryStatus: FileLibraryStatus
  target: Target
  maint: ({ running: boolean } & MaintenanceLog) | null
  onClearMaint: () => void
  showCmd: boolean
  sandboxRoot: string
  pushCommand: string
  copied: boolean
  onCopyCommand: () => void
  upload: UploadProgress | null
  retryCount: number
  locked: boolean
  onStopUpload: () => void
  onRetryUpload: () => void
}) {
  return (
    <>
      {scope === "library" && !bindingLoading && !isOssMode && libraryStatus.probed && !libraryStatus.persistent && (
        <StatusBanner tone="warning" className="mx-4 mt-2 shrink-0">
          当前 Agent（{target.cluster}/{target.instance}）未绑定 OSS 且 <code className="font-mono">{libraryStatus.root}</code> 位于容器临时层，重建后文件将丢失。建议绑定对象存储 Bucket（支持 1 GiB 直传）或挂载持久卷（PVC）。
        </StatusBanner>
      )}

      {maint && (
        <div className="shrink-0 border-b bg-muted/30 px-3 py-3">
          <div className="mb-1.5 flex items-center justify-between">
            <p className="flex items-center gap-1.5 text-xs font-medium text-foreground">
              <TrashIcon width={13} height={13} className="text-primary" />
              会话沙箱清理
              {maint.running && <span className="text-muted-foreground">· 执行中…</span>}
            </p>
            {!maint.running && (
              <Button onClick={onClearMaint} size="sm">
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

      {showCmd && !isOssMode && (
        <div className="shrink-0 border-b bg-muted/30 px-3 py-3">
          <div className="mb-1.5 flex items-center justify-between">
            <p className="text-xs text-muted-foreground">
              本地 PVC 模式下超大目录可用 CLI 推送到会话沙箱 <code className="font-mono">{sandboxRoot || "—"}</code>，或为当前 Agent 绑定 OSS Bucket 以启用 1 GiB 网页分片直传
            </p>
            <Button onClick={onCopyCommand} variant="primary" size="sm">
              {copied ? <CheckIcon width={13} height={13} /> : <CopyIcon width={13} height={13} />}
              {copied ? "已复制" : "复制命令"}
            </Button>
          </div>
          <pre className="overflow-x-auto rounded-lg border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">
            {pushCommand}
          </pre>
        </div>
      )}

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
                <Button onClick={onStopUpload} disabled={upload.stopping} variant="ghost" size="sm">
                  {upload.stopping ? "停止中…" : "停止"}
                </Button>
              )}
              {!upload.active && retryCount > 0 && (
                <Button onClick={onRetryUpload} disabled={locked} variant="ghost" size="sm">
                  继续上传 {retryCount} 个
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
    </>
  )
}

export function FilesDirectorySidebar({
  scope,
  isOssMode,
  ossBinding,
  target,
  sessionId,
  activeRoot,
  cwd,
  crumbs,
  entries,
  draftRows,
  openPath,
  listBusy,
  listErr,
  locked,
  onList,
  onOpenFile,
  onNewFile,
  onNewFolder,
  onDiscardDraft,
  onDownloadFile,
  onRenameEntry,
  onDeleteEntry,
}: {
  scope: FileBrowserScope
  isOssMode: boolean
  ossBinding: FileLibraryBindingResponse | null
  target: Target
  sessionId: string
  activeRoot: string
  cwd: string
  crumbs: string[]
  entries: Entry[]
  draftRows: { name: string; path: string }[]
  openPath: string | null
  listBusy: boolean
  listErr: string
  locked: boolean
  onList: (dir: string) => void
  onOpenFile: (path: string) => void
  onNewFile: (template?: OpsDocTemplate) => void
  onNewFolder: () => void
  onDiscardDraft: (path: string, name: string) => void
  onDownloadFile: (path: string, name: string) => void
  onRenameEntry: (path: string, name: string, isDir: boolean) => void
  onDeleteEntry: (path: string, name: string, isDir: boolean) => void
}) {
  return (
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
              <DropdownMenuItem onSelect={() => onNewFile()}>
                <FileText aria-hidden="true" className="size-3.5 text-muted-foreground" />
                <span>新建空白文件…</span>
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuLabel>运维文档模板（Markdown）</DropdownMenuLabel>
              {OPS_DOC_TEMPLATES.map((tpl) => (
                <DropdownMenuItem key={tpl.id} onSelect={() => onNewFile(tpl)}>
                  <BookOpen aria-hidden="true" className="size-3.5 text-primary" />
                  <span>{tpl.label}</span>
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
          <Button
            onClick={onNewFolder}
            title="新建目录"
            aria-label="新建目录"
            variant="ghost"
            size="sm"
            icon
            disabled={locked}
          >
            <FolderPlusIcon width={15} height={15} />
          </Button>
          <Button onClick={() => onList(cwd)} title="刷新" aria-label="刷新" variant="ghost" size="sm" icon>
            <RefreshIcon width={15} height={15} className={listBusy ? "animate-spin" : ""} />
          </Button>
        </div>
      </div>

      <div className="flex items-center gap-0.5 overflow-x-auto border-b px-2 py-1.5 text-xs text-muted-foreground">
        <button onClick={() => onList(activeRoot)} className="shrink-0 font-medium hover:text-foreground">
          {scope === "library" ? (isOssMode ? ossBinding?.binding?.bucket || "bucket" : "files") : sessionId}
        </button>
        {crumbs.map((c, i) => {
          const path = `${activeRoot}/${crumbs.slice(0, i + 1).join("/")}`
          return (
            <span key={path} className="flex shrink-0 items-center">
              <span className="px-0.5">/</span>
              <button onClick={() => onList(path)} className="hover:text-foreground">
                {c}
              </button>
            </span>
          )
        })}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto p-1">
        {activeRoot && cwd !== activeRoot && (
          <button
            onClick={() => onList(parentPathUnderRoot(activeRoot, cwd))}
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
              onClick={() => onOpenFile(d.path)}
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
                onClick={() => onDiscardDraft(d.path, d.name)}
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
                onClick={() => (e.isDir ? onList(full) : onOpenFile(full))}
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
                    onClick={() => onDownloadFile(full, e.name)}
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
                  onClick={() => onRenameEntry(full, e.name, e.isDir)}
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
                  onClick={() => onDeleteEntry(full, e.name, e.isDir)}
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
  )
}

export function FilesEditorPane({
  scope,
  isOssMode,
  ossBinding,
  activeRoot,
  maxUploadBytes,
  openPath,
  content,
  dirty,
  binaryMeta,
  isMarkdown,
  mdMode,
  onMdModeChange,
  showToc,
  onToggleToc,
  cursorStats,
  onCursorStatsChange,
  status,
  busy,
  locked,
  syncingAgent,
  hasAskAiFollowUp,
  canAnalyzeVuln,
  onSyncToAgent,
  onAskAi,
  onAnalyzeVuln,
  onDownloadFile,
  onSave,
  onContentChange,
}: {
  scope: FileBrowserScope
  isOssMode: boolean
  ossBinding: FileLibraryBindingResponse | null
  activeRoot: string
  maxUploadBytes: number
  openPath: string | null
  content: string
  dirty: boolean
  binaryMeta: OpenBinaryMeta | null
  isMarkdown: boolean
  mdMode: MarkdownViewMode
  onMdModeChange: (next: MarkdownViewMode) => void
  showToc: boolean
  onToggleToc: () => void
  cursorStats: EditorCursorStats | null
  onCursorStatsChange: (stats: EditorCursorStats | null) => void
  status: { kind: "ok" | "err"; text: string } | null
  busy: boolean
  locked: boolean
  syncingAgent: boolean
  hasAskAiFollowUp: boolean
  canAnalyzeVuln: boolean
  onSyncToAgent: () => void
  onAskAi: () => void
  onAnalyzeVuln: () => void
  onDownloadFile: (path: string, name: string) => void
  onSave: () => void
  onContentChange: (path: string, next: string) => void
}) {
  const previewUrl = binaryMeta?.presignedUrl || binaryMeta?.blobUrl

  return (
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
              onClick={onSyncToAgent}
              disabled={locked}
              size="sm"
              variant="default"
              title="将此文件高速同步到 Agent 本地 /data/doops/files/ 目录供脚本或部署直接使用"
            >
              <RefreshCw className={cn("size-3.5", syncingAgent && "animate-spin")} aria-hidden="true" />
              {syncingAgent ? "同步中…" : "同步到 Agent"}
            </Button>
          )}
          {openPath && hasAskAiFollowUp && (
            <Button onClick={onAskAi} disabled={locked} size="sm" variant="default" title="自动同步到 Agent 并携带文件路径向 AI 提问">
              <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI
            </Button>
          )}
          {canAnalyzeVuln && (
            <Button
              onClick={onAnalyzeVuln}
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
              onClick={onToggleToc}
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
              onChange={(next) => onMdModeChange(next as MarkdownViewMode)}
              ariaLabel="Markdown 查看方式"
            />
          )}
          {openPath && (
            <Button
              onClick={() => onDownloadFile(openPath, openPath.split("/").pop() || "file")}
              disabled={locked}
              size="sm"
              title="下载原件"
            >
              <DownloadIcon width={15} height={15} />
            </Button>
          )}
          {!binaryMeta && (
            <Button onClick={onSave} disabled={!openPath || busy || !dirty} variant="primary" size="sm">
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
                  <Button size="sm" onClick={() => onDownloadFile(openPath, openPath.split("/").pop() || "file")}>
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
                    <Button size="sm" onClick={() => onDownloadFile(openPath, openPath.split("/").pop() || "file")}>
                      <DownloadIcon width={14} height={14} /> 下载原件
                    </Button>
                    {isOssMode && (
                      <Button size="sm" disabled={locked} onClick={onSyncToAgent}>
                        <RefreshCw className={cn("size-3.5", syncingAgent && "animate-spin")} aria-hidden="true" />
                        同步到 Agent（/data/doops/files）
                      </Button>
                    )}
                    {hasAskAiFollowUp && (
                      <Button size="sm" variant="primary" disabled={locked} onClick={onAskAi}>
                        <Sparkles className="size-3.5" aria-hidden="true" /> 问 AI（本地直读）
                      </Button>
                    )}
                    {canAnalyzeVuln && (
                      <Button size="sm" variant="default" disabled={locked} onClick={onAnalyzeVuln}>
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
                  onSave={onSave}
                  onStatsChange={onCursorStatsChange}
                  onChange={(next) => onContentChange(openPath, next)}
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
                onSave={onSave}
                onStatsChange={onCursorStatsChange}
                onChange={(next) => onContentChange(openPath, next)}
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
  )
}

export function FilesDragOverlay({
  dragging,
  locked,
  isOssMode,
  bucket,
  cwd,
  maxUploadBytes,
}: {
  dragging: boolean
  locked: boolean
  isOssMode: boolean
  bucket?: string
  cwd: string
  maxUploadBytes: number
}) {
  if (!dragging) return null
  return (
    <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-background/80">
      <div className="rounded-xl border-2 border-dashed border-primary/60 bg-card px-6 py-4 text-center shadow-sm">
        <UploadIcon width={22} height={22} className="mx-auto text-primary" />
        <p className="mt-2 text-sm font-medium">
          {locked ? "正在执行其他操作，稍后再拖入" : "松开鼠标，上传到当前目录"}
        </p>
        <p className="mt-0.5 font-mono text-xs text-muted-foreground">
          {isOssMode
            ? `直传对象存储 s3://${bucket} · 单文件上限 ${formatBytes(maxUploadBytes)}`
            : `${cwd} · ≤${formatBytes(maxUploadBytes)} 自动分块`}
        </p>
      </div>
    </div>
  )
}
