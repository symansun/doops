"use client"

import dynamic from "next/dynamic"
import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  Archive,
  BookOpenText,
  Check,
  Database,
  FileText,
  Globe,
  Layers,
  ListTree,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  Search,
  Server,
  Tag,
  Trash2,
} from "lucide-react"
import type { Session, Target } from "@/lib/client"
import { cn } from "@/lib/cn"
import {
  createKnowledgeDoc,
  deleteKnowledgeDoc,
  formatKBScopeTag,
  getKnowledgeDoc,
  KB_CATEGORY_LABELS,
  KB_MAX_BYTES,
  KB_SCOPE_LABELS,
  KBAPIError,
  listKnowledgeDocs,
  normalizeKBPathInput,
  parseTagsInput,
  restoreKnowledgeDoc,
  updateKnowledgeDoc,
  type KBCategory,
  type KBDocument,
  type KBScope,
} from "@/lib/kb-client"
import { extractMarkdownToc, kbSessionStore } from "@/lib/markdown-render"
import type { EditorCursorStats } from "./kb-markdown-editor"
import { Markdown } from "./markdown"
import {
  Badge,
  Button,
  Input,
  ResizableHandle,
  ResizablePanel,
  ResizablePanelGroup,
  SegmentedControl,
  Select,
} from "./ui"

const KbMarkdownEditor = dynamic(() => import("./kb-markdown-editor").then((m) => m.KbMarkdownEditor), {
  ssr: false,
  loading: () => (
    <div className="flex h-full items-center justify-center bg-background text-xs text-muted-foreground">
      正在加载 Markdown 编辑器…
    </div>
  ),
})

function formatDocSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < KB_MAX_BYTES) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / KB_MAX_BYTES).toFixed(2)} MB`
}

type Mode = "edit" | "split" | "preview"
type ScopeFilter = "all" | KBScope

interface DraftMeta {
  scope: KBScope
  cluster?: string
  instance?: string
  path: string
  category: KBCategory
  tags: string[]
}

const NEW_DRAFT_PREFIX = "draft:"

function DocumentPreviewPane({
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
      <div ref={scrollRef} className="min-h-0 min-w-0 flex-1 overflow-y-auto px-5 py-5 sm:px-7">
        <div className={cn(fullWidth && "mx-auto max-w-4xl")}>
          {content.trim() ? (
            <Markdown content={content} variant="document" allowImages={false} />
          ) : (
            <div className="flex min-h-40 items-center justify-center rounded-lg border border-dashed border-border/70 bg-card/30 px-4 py-10 text-center text-sm text-muted-foreground">
              预览区：在左侧输入 Markdown、代码块或 Mermaid 图表即可实时渲染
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

function ScopeIcon({ scope }: { scope: KBScope }) {
  if (scope === "global") return <Globe aria-hidden="true" className="size-3 shrink-0 text-primary" />
  if (scope === "cluster") return <Layers aria-hidden="true" className="size-3 shrink-0 text-muted-foreground" />
  return <Server aria-hidden="true" className="size-3 shrink-0 text-muted-foreground" />
}

export function KnowledgeBase({
  session,
  target,
  initialDocId,
  onInitialDocConsumed,
  onRunningChange,
}: {
  session: Session
  target: Target
  sessionId?: string
  initialDocId?: string | null
  onInitialDocConsumed?: () => void
  onRunningChange?: (running: boolean) => void
}) {
  const cache = useMemo(() => kbSessionStore.get(session, target.key), [session, target.key])
  const [docs, setDocs] = useState<KBDocument[]>([])
  const [canWriteGlobal, setCanWriteGlobal] = useState(false)
  const [trashedCount, setTrashedCount] = useState(0)
  const [listBusy, setListBusy] = useState(false)
  const [listErr, setListErr] = useState("")

  const [scopeFilter, setScopeFilter] = useState<ScopeFilter>("all")
  const [categoryFilter, setCategoryFilter] = useState<"" | KBCategory>("")
  const [statusView, setStatusView] = useState<"active" | "trashed">("active")
  const [searchInput, setSearchInput] = useState("")
  const [activeQuery, setActiveQuery] = useState("")

  const [openKey, setOpenKey] = useState<string | null>(() => cache.openDoc)
  const [openRecord, setOpenRecord] = useState<KBDocument | null>(null)
  const [content, setContent] = useState(() => cache.content)
  const [dirty, setDirty] = useState(() => cache.dirty)
  const [editCategory, setEditCategory] = useState<KBCategory>("general")
  const [editTagsText, setEditTagsText] = useState("")
  const drafts = useRef(cache.drafts)
  drafts.current = cache.drafts
  const draftMetas = useRef<Map<string, DraftMeta>>(new Map())

  const [busy, setBusy] = useState(false)
  const busyRef = useRef(false)
  const [mode, setMode] = useState<Mode>(() => cache.mode)
  const [showToc, setShowToc] = useState(true)
  const [status, setStatus] = useState<{ kind: "ok" | "warn" | "err"; text: string } | null>(null)
  const [stats, setStats] = useState<EditorCursorStats | null>(null)
  const [conflictRevision, setConflictRevision] = useState<number | null>(null)
  const loadedRevisionRef = useRef<number>(0)

  useEffect(() => {
    cache.docs = docs.map((d) => d.id)
    cache.openDoc = openKey
    cache.content = content
    cache.dirty = dirty
    cache.mode = mode
  }, [cache, docs, openKey, content, dirty, mode])

  useEffect(() => {
    onRunningChange?.(busy)
    return () => onRunningChange?.(false)
  }, [busy, onRunningChange])

  useEffect(() => {
    if (!dirty) return
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = ""
    }
    window.addEventListener("beforeunload", warn)
    return () => window.removeEventListener("beforeunload", warn)
  }, [dirty])

  // Debounce server-side full-text search
  useEffect(() => {
    const timer = setTimeout(() => {
      setActiveQuery(searchInput.trim())
    }, 250)
    return () => clearTimeout(timer)
  }, [searchInput])

  const nameRef = useRef<HTMLInputElement>(null)
  const [draftName, setDraftName] = useState("")
  const [newScope, setNewScope] = useState<KBScope>("target")
  const [newCategory, setNewCategory] = useState<KBCategory>("runbook")
  const [naming, setNaming] = useState(false)
  const [nameErr, setNameErr] = useState("")
  const [autoFocusEditor, setAutoFocusEditor] = useState(false)

  const tocCount = useMemo(() => extractMarkdownToc(content).length, [content])
  const lineCount = useMemo(() => (content ? content.split("\n").length : 0), [content])
  const byteLength = useMemo(() => new TextEncoder().encode(content).length, [content])
  const overLimit = byteLength > KB_MAX_BYTES

  const refresh = useCallback(async () => {
    setListBusy(true)
    setListErr("")
    try {
      const resp = await listKnowledgeDocs({
        scope: scopeFilter,
        cluster: target.cluster,
        instance: target.instance,
        category: categoryFilter,
        q: activeQuery,
        status: statusView,
        limit: 200,
      })
      setDocs(resp.documents ?? [])
      setCanWriteGlobal(Boolean(resp.can_write_global))
      setTrashedCount(resp.usage?.trashed ?? 0)
    } catch (err) {
      setListErr((err as Error).message)
    } finally {
      setListBusy(false)
    }
  }, [scopeFilter, target.cluster, target.instance, categoryFilter, activeQuery, statusView])

  useEffect(() => {
    void refresh()
  }, [refresh])

  const openDocumentById = useCallback(
    async (docId: string, knownDoc?: KBDocument) => {
      if (busyRef.current) return
      setAutoFocusEditor(false)
      const draft = drafts.current.get(docId)
      if (draft !== undefined) {
        setOpenKey(docId)
        if (knownDoc) {
          setOpenRecord(knownDoc)
          setEditCategory(knownDoc.category)
          setEditTagsText((knownDoc.tags ?? []).join(", "))
          loadedRevisionRef.current = knownDoc.revision
        }
        setContent(draft)
        setDirty(true)
        setStatus(null)
        setConflictRevision(null)
        return
      }
      busyRef.current = true
      setBusy(true)
      setStatus(null)
      setListErr("")
      try {
        const fetched = await getKnowledgeDoc(docId)
        loadedRevisionRef.current = fetched.revision
        setOpenKey(fetched.id)
        setOpenRecord(fetched)
        setEditCategory(fetched.category)
        setEditTagsText((fetched.tags ?? []).join(", "))
        setContent(fetched.content ?? "")
        setDirty(false)
        setConflictRevision(null)
      } catch (err) {
        const text = (err as Error).message
        setStatus({ kind: "err", text })
        setListErr(text)
      } finally {
        busyRef.current = false
        setBusy(false)
      }
    },
    [],
  )

  // Support deep-linking from "沉淀复盘 -> 在知识库中打开"
  useEffect(() => {
    if (!initialDocId) return
    setStatusView("active")
    setScopeFilter("all")
    void openDocumentById(initialDocId)
    onInitialDocConsumed?.()
  }, [initialDocId, openDocumentById, onInitialDocConsumed])

  // Sync openRecord metadata when remounted with cached openKey
  useEffect(() => {
    if (!openKey || openRecord?.id === openKey || openKey.startsWith(NEW_DRAFT_PREFIX)) return
    const match = docs.find((d) => d.id === openKey)
    if (match) {
      setOpenRecord(match)
      setEditCategory(match.category)
      setEditTagsText((match.tags ?? []).join(", "))
      loadedRevisionRef.current = match.revision
    }
  }, [docs, openKey, openRecord?.id])

  const isOpenNewDraft = Boolean(openKey && openKey.startsWith(NEW_DRAFT_PREFIX))
  const openDraftMeta = isOpenNewDraft && openKey ? draftMetas.current.get(openKey) ?? null : null
  const activeDocScope: KBScope = openRecord?.scope ?? openDraftMeta?.scope ?? "target"
  const activeDocPath = openRecord?.path ?? openDraftMeta?.path ?? (openKey?.replace(NEW_DRAFT_PREFIX, "") ?? "")
  const isReadOnlyDoc =
    Boolean(openRecord && openRecord.status === "trashed") ||
    (activeDocScope === "global" && !canWriteGlobal)

  const save = useCallback(
    async (force = false) => {
      if (!openKey || busyRef.current || !dirty || isReadOnlyDoc) return
      const bytes = new TextEncoder().encode(content).length
      if (bytes > KB_MAX_BYTES) {
        setStatus({
          kind: "err",
          text: `文档 ${formatDocSize(bytes)}，超过单篇上限 ${formatDocSize(KB_MAX_BYTES)}，请拆分后再保存`,
        })
        return
      }
      busyRef.current = true
      setBusy(true)
      setStatus(null)
      try {
        const parsedTags = parseTagsInput(editTagsText)
        if (openKey.startsWith(NEW_DRAFT_PREFIX)) {
          const meta = draftMetas.current.get(openKey)
          const docPath = meta?.path ?? openKey.slice(NEW_DRAFT_PREFIX.length)
          const scope = meta?.scope ?? "target"
          const created = await createKnowledgeDoc({
            scope,
            cluster: scope === "global" ? undefined : (meta?.cluster ?? target.cluster),
            instance: scope === "target" ? (meta?.instance ?? target.instance) : undefined,
            path: docPath,
            category: editCategory,
            tags: parsedTags,
            content,
            upsert: false,
          })
          drafts.current.delete(openKey)
          draftMetas.current.delete(openKey)
          loadedRevisionRef.current = created.revision
          setOpenKey(created.id)
          setOpenRecord(created)
          setEditCategory(created.category)
          setEditTagsText((created.tags ?? []).join(", "))
          setDirty(false)
          setConflictRevision(null)
          setStatus({ kind: "ok", text: `已保存到控制面（v${created.revision}）` })
          await refresh()
          return
        }

        const updated = await updateKnowledgeDoc(openKey, {
          category: editCategory,
          tags: parsedTags,
          content,
          expected_revision: force ? undefined : (loadedRevisionRef.current || undefined),
        })
        loadedRevisionRef.current = updated.revision
        drafts.current.delete(openKey)
        setOpenRecord(updated)
        setEditCategory(updated.category)
        setEditTagsText((updated.tags ?? []).join(", "))
        setDirty(false)
        setConflictRevision(null)
        setStatus({ kind: "ok", text: `已保存（v${updated.revision}）` })
        await refresh()
      } catch (err) {
        if (err instanceof KBAPIError && err.status === 409 && err.code === "kb_revision_conflict") {
          setConflictRevision(err.currentRevision ?? loadedRevisionRef.current + 1)
          setStatus({ kind: "warn", text: err.message })
        } else {
          setStatus({ kind: "err", text: (err as Error).message })
        }
      } finally {
        busyRef.current = false
        setBusy(false)
      }
    },
    [openKey, dirty, isReadOnlyDoc, content, editTagsText, editCategory, target.cluster, target.instance, refresh],
  )

  async function reloadDoc(docId: string) {
    drafts.current.delete(docId)
    setConflictRevision(null)
    await openDocumentById(docId)
  }

  function beginNewDoc() {
    if (busyRef.current) return
    setNameErr("")
    setNewScope(scopeFilter === "global" && canWriteGlobal ? "global" : scopeFilter === "cluster" ? "cluster" : "target")
    setNewCategory(categoryFilter || "runbook")
    setNaming(true)
    setTimeout(() => nameRef.current?.focus(), 0)
  }

  function cancelNewDoc() {
    setNaming(false)
    setDraftName("")
    setNameErr("")
  }

  function createNamedDoc(raw: string) {
    if (busyRef.current) return
    const checked = normalizeKBPathInput(raw)
    if (checked.error || !checked.path) {
      setNameErr(checked.error ?? "文档路径不合法")
      return
    }
    const normalizedPath = checked.path
    const effectiveScope: KBScope = newScope === "global" && !canWriteGlobal ? "target" : newScope
    cancelNewDoc()

    const existing = docs.find(
      (d) =>
        d.status === "active" &&
        d.scope === effectiveScope &&
        d.path.toLowerCase() === normalizedPath.toLowerCase(),
    )
    if (existing) {
      void openDocumentById(existing.id, existing)
      return
    }

    const draftKey = `${NEW_DRAFT_PREFIX}${normalizedPath}`
    const titleStem = normalizedPath.split("/").pop()?.replace(/\.md$/i, "") ?? normalizedPath
    const initialContent = `# ${titleStem}\n\n`
    draftMetas.current.set(draftKey, {
      scope: effectiveScope,
      cluster: effectiveScope === "global" ? undefined : target.cluster,
      instance: effectiveScope === "target" ? target.instance : undefined,
      path: normalizedPath,
      category: newCategory,
      tags: [],
    })
    drafts.current.set(draftKey, initialContent)
    loadedRevisionRef.current = 0
    setStatusView("active")
    setOpenKey(draftKey)
    setOpenRecord(null)
    setEditCategory(newCategory)
    setEditTagsText("")
    setContent(initialContent)
    setDirty(true)
    setConflictRevision(null)
    setMode("split")
    setAutoFocusEditor(true)
    setStatus({ kind: "ok", text: "编辑后点击保存（或按 ⌘S）即可持久化到控制面" })
  }

  const handleEditorChange = useCallback(
    (next: string) => {
      if (!openKey || isReadOnlyDoc) return
      drafts.current.set(openKey, next)
      setContent(next)
      setDirty(true)
    },
    [openKey, isReadOnlyDoc],
  )

  async function deleteDoc(doc: KBDocument, permanent = false) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setStatus(null)
    try {
      await deleteKnowledgeDoc(doc.id, permanent)
      drafts.current.delete(doc.id)
      if (openKey === doc.id) {
        loadedRevisionRef.current = 0
        setConflictRevision(null)
        setOpenKey(null)
        setOpenRecord(null)
        setContent("")
        setDirty(false)
        setStats(null)
      }
      setStatus({
        kind: "ok",
        text: permanent ? `已彻底删除 ${doc.path}` : `已移入回收站：${doc.path}`,
      })
      await refresh()
    } catch (err) {
      setStatus({ kind: "err", text: (err as Error).message })
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  async function restoreDoc(doc: KBDocument) {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setStatus(null)
    try {
      const restored = await restoreKnowledgeDoc(doc.id)
      setStatus({ kind: "ok", text: `已恢复文档：${restored.path}` })
      if (openKey === doc.id) {
        setOpenRecord(restored)
        loadedRevisionRef.current = restored.revision
      }
      await refresh()
    } catch (err) {
      setStatus({ kind: "err", text: (err as Error).message })
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  const pendingNewDraftKeys = useMemo(() => {
    const out: string[] = []
    for (const key of drafts.current.keys()) {
      if (key.startsWith(NEW_DRAFT_PREFIX)) out.push(key)
    }
    return out
  }, [openKey, content, dirty])

  const newDocForm = (compact: boolean) => (
    <form
      className={compact ? "space-y-2 border-b bg-card/50 p-2.5" : "flex w-full max-w-sm flex-col gap-2.5 text-left"}
      onSubmit={(event) => {
        event.preventDefault()
        createNamedDoc(draftName)
      }}
    >
      <div className="space-y-1">
        <label htmlFor="kb-new-doc" className="block text-xs text-muted-foreground">
          文档路径（支持一级目录，自动补全 .md）
        </label>
        <Input
          id="kb-new-doc"
          ref={nameRef}
          scale={compact ? "sm" : "default"}
          value={draftName}
          aria-invalid={Boolean(nameErr)}
          onChange={(event) => {
            setDraftName(event.target.value)
            setNameErr("")
          }}
          onKeyDown={(event) => {
            if (event.key === "Escape" && openKey) {
              event.preventDefault()
              cancelNewDoc()
            }
          }}
          placeholder="例如 runbooks/nginx-reload.md"
          className="w-full"
        />
      </div>
      <div className="grid grid-cols-2 gap-2">
        <div className="space-y-1">
          <span className="block text-2xs text-muted-foreground">作用域</span>
          <Select
            scale="sm"
            aria-label="新建文档作用域"
            value={newScope}
            onChange={(e) => setNewScope(e.target.value as KBScope)}
          >
            <option value="target">{KB_SCOPE_LABELS.target}</option>
            <option value="cluster">{KB_SCOPE_LABELS.cluster}</option>
            {canWriteGlobal && <option value="global">{KB_SCOPE_LABELS.global}</option>}
          </Select>
        </div>
        <div className="space-y-1">
          <span className="block text-2xs text-muted-foreground">分类</span>
          <Select
            scale="sm"
            aria-label="新建文档分类"
            value={newCategory}
            onChange={(e) => setNewCategory(e.target.value as KBCategory)}
          >
            {(Object.keys(KB_CATEGORY_LABELS) as KBCategory[]).map((cat) => (
              <option key={cat} value={cat}>
                {KB_CATEGORY_LABELS[cat]}
              </option>
            ))}
          </Select>
        </div>
      </div>
      {nameErr && <p className="text-xs text-destructive">{nameErr}</p>}
      <div className="flex justify-end gap-1.5">
        {openKey && (
          <Button type="button" size="sm" onClick={cancelNewDoc}>
            取消
          </Button>
        )}
        <Button type="submit" variant="primary" size="sm" disabled={busy}>
          <Plus aria-hidden="true" className="size-3.5" /> 创建
        </Button>
      </div>
    </form>
  )

  return (
    <div className="flex h-full min-h-0">
      {/* 左侧文档目录与检索栏 */}
      <aside className="flex w-64 shrink-0 flex-col border-r bg-card/40 sm:w-72">
        <div className="flex items-center justify-between gap-1 border-b px-3 py-2">
          <span className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
            <BookOpenText aria-hidden="true" className="size-3.5 text-primary" />
            知识库
            {docs.length > 0 && <Badge variant="outline">{docs.length}</Badge>}
          </span>
          <div className="flex items-center gap-0.5">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              icon
              onClick={beginNewDoc}
              disabled={busy}
              title="新建文档"
              aria-label="新建文档"
            >
              <Plus aria-hidden="true" className="size-3.5" />
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              icon
              onClick={() => void refresh()}
              disabled={listBusy}
              title="刷新文档列表"
              aria-label="刷新文档列表"
            >
              <RefreshCw aria-hidden="true" className={cn("size-3.5", listBusy && "animate-spin")} />
            </Button>
          </div>
        </div>

        {/* 持久化状态提示 + 作用域/回收站切换 */}
        <div className="space-y-2 border-b px-2.5 py-2">
          <div className="flex items-center justify-between gap-1.5 text-2xs text-muted-foreground">
            <span className="inline-flex items-center gap-1 truncate">
              <Database aria-hidden="true" className="size-3 text-success" />
              控制面持久化 · 跨升级不丢失
            </span>
            <button
              type="button"
              onClick={() => setStatusView((v) => (v === "active" ? "trashed" : "active"))}
              className={cn(
                "inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-2xs transition-colors",
                statusView === "trashed"
                  ? "bg-warning/15 text-warning"
                  : "text-muted-foreground hover:bg-muted hover:text-foreground",
              )}
              title="切换回收站视图"
            >
              <Archive aria-hidden="true" className="size-3" />
              回收站{trashedCount > 0 ? ` (${trashedCount})` : ""}
            </button>
          </div>

          <div className="grid grid-cols-2 gap-1.5">
            <Select
              scale="sm"
              aria-label="按作用域筛选知识库"
              value={scopeFilter}
              onChange={(e) => setScopeFilter(e.target.value as ScopeFilter)}
            >
              <option value="all">全部作用域</option>
              <option value="global">{KB_SCOPE_LABELS.global}</option>
              <option value="cluster">{KB_SCOPE_LABELS.cluster}</option>
              <option value="target">{KB_SCOPE_LABELS.target}</option>
            </Select>
            <Select
              scale="sm"
              aria-label="按分类筛选知识库"
              value={categoryFilter}
              onChange={(e) => setCategoryFilter(e.target.value as "" | KBCategory)}
            >
              <option value="">全部分类</option>
              {(Object.keys(KB_CATEGORY_LABELS) as KBCategory[]).map((cat) => (
                <option key={cat} value={cat}>
                  {KB_CATEGORY_LABELS[cat]}
                </option>
              ))}
            </Select>
          </div>

          <div className="relative flex items-center">
            <Search aria-hidden="true" className="pointer-events-none absolute left-2.5 size-3.5 text-muted-foreground" />
            <Input
              scale="sm"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  setActiveQuery(searchInput.trim())
                }
              }}
              placeholder="全文搜索标题、路径、标签或正文…"
              aria-label="全文搜索知识库"
              className="w-full pl-8"
            />
          </div>
        </div>

        {openKey && naming && newDocForm(true)}

        <div className="min-h-0 flex-1 space-y-1 overflow-y-auto p-1.5">
          {statusView === "active" &&
            pendingNewDraftKeys.map((draftKey) => {
              const meta = draftMetas.current.get(draftKey)
              const active = openKey === draftKey
              return (
                <div
                  key={draftKey}
                  className={cn(
                    "group flex items-center gap-1.5 rounded-md px-2 py-1.5 text-sm transition-colors",
                    active ? "bg-primary/12 text-foreground" : "text-muted-foreground hover:bg-muted/70 hover:text-foreground",
                  )}
                >
                  <button
                    type="button"
                    onClick={() => {
                      setOpenKey(draftKey)
                      setOpenRecord(null)
                      setContent(drafts.current.get(draftKey) ?? "")
                      setDirty(true)
                    }}
                    className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                  >
                    <FileText aria-hidden="true" className="size-3.5 shrink-0 text-warning" />
                    <span className="truncate">{meta?.path ?? draftKey.replace(NEW_DRAFT_PREFIX, "")}</span>
                    <Badge variant="warning">草稿</Badge>
                  </button>
                </div>
              )
            })}

          {listErr ? (
            <p role="alert" className="px-2 py-3 text-xs text-destructive">
              {listErr}
            </p>
          ) : docs.length === 0 && pendingNewDraftKeys.length === 0 ? (
            <p className="px-2 py-4 text-center text-xs text-muted-foreground">
              {listBusy
                ? "加载中…"
                : statusView === "trashed"
                  ? "回收站为空"
                  : activeQuery
                    ? "未检索到匹配的知识库文档"
                    : "暂无文档，点击右上角 + 新建"}
            </p>
          ) : (
            docs.map((doc) => {
              const hasDraft = drafts.current.has(doc.id)
              const active = openKey === doc.id
              const canDelete = doc.scope !== "global" || canWriteGlobal
              return (
                <div
                  key={doc.id}
                  className={cn(
                    "group flex flex-col gap-1 rounded-md px-2 py-1.5 transition-colors",
                    active ? "bg-primary/12 text-foreground" : "text-muted-foreground hover:bg-muted/70 hover:text-foreground",
                  )}
                >
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => void openDocumentById(doc.id, doc)}
                      disabled={busy}
                      className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-sm"
                    >
                      <ScopeIcon scope={doc.scope} />
                      <span className="truncate font-medium">{doc.title || doc.path.replace(/\.md$/i, "")}</span>
                      {hasDraft && (
                        <span
                          className="size-1.5 shrink-0 rounded-full bg-warning"
                          title="存在未保存修改"
                          aria-label="存在未保存修改"
                        />
                      )}
                    </button>
                    {statusView === "trashed" ? (
                      canDelete && (
                        <div className="flex shrink-0 items-center gap-0.5">
                          <button
                            type="button"
                            onClick={() => void restoreDoc(doc)}
                            disabled={busy}
                            className="rounded p-0.5 text-muted-foreground hover:text-success disabled:opacity-50"
                            title={`恢复 ${doc.path}`}
                            aria-label={`恢复 ${doc.path}`}
                          >
                            <RotateCcw aria-hidden="true" className="size-3.5" />
                          </button>
                          <button
                            type="button"
                            onClick={() => void deleteDoc(doc, true)}
                            disabled={busy}
                            className="rounded p-0.5 text-muted-foreground hover:text-destructive disabled:opacity-50"
                            title={`彻底删除 ${doc.path}`}
                            aria-label={`彻底删除 ${doc.path}`}
                          >
                            <Trash2 aria-hidden="true" className="size-3.5" />
                          </button>
                        </div>
                      )
                    ) : (
                      canDelete && (
                        <button
                          type="button"
                          onClick={() => void deleteDoc(doc, false)}
                          disabled={busy}
                          className="shrink-0 rounded p-0.5 text-muted-foreground opacity-0 transition-opacity hover:text-destructive focus-visible:opacity-100 group-hover:opacity-100 disabled:opacity-50"
                          title={`删除 ${doc.path}`}
                          aria-label={`删除 ${doc.path}`}
                        >
                          <Trash2 aria-hidden="true" className="size-3.5" />
                        </button>
                      )
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-1 pl-4 text-2xs text-muted-foreground">
                    <span className="truncate font-mono">{doc.path}</span>
                    <span>·</span>
                    <span>{KB_CATEGORY_LABELS[doc.category] ?? doc.category}</span>
                    <span>·</span>
                    <span>{formatKBScopeTag(doc)}</span>
                  </div>
                  {doc.snippet && (
                    <p className="line-clamp-2 pl-4 text-2xs text-muted-foreground/90">
                      {doc.snippet}
                    </p>
                  )}
                </div>
              )
            })
          )}
        </div>
      </aside>

      {/* 右侧主工作区 */}
      <div className="flex min-w-0 flex-1 flex-col">
        {openKey ? (
          <>
            {/* 顶部文档操作条 */}
            <div className="flex shrink-0 flex-wrap items-center gap-2 border-b bg-card px-3 py-2">
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <span className="truncate text-sm font-semibold text-foreground">
                  {openRecord?.title || activeDocPath.replace(/\.md$/i, "")}
                </span>
                <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-2xs text-muted-foreground md:inline">
                  {activeDocPath}
                </code>
                <Badge variant="outline">{formatKBScopeTag({ scope: activeDocScope, cluster: openRecord?.cluster ?? target.cluster, instance: openRecord?.instance ?? target.instance })}</Badge>
                {openRecord && <Badge variant="outline">v{openRecord.revision}</Badge>}
                {openRecord?.status === "trashed" ? (
                  <Badge variant="warning">回收站</Badge>
                ) : isReadOnlyDoc ? (
                  <Badge variant="outline">只读</Badge>
                ) : dirty ? (
                  <Badge variant="warning">未保存</Badge>
                ) : (
                  <Badge variant="success">已持久化</Badge>
                )}
              </div>

              <div className="ml-auto flex flex-wrap items-center gap-2">
                <SegmentedControl
                  value={mode}
                  onChange={setMode}
                  ariaLabel="知识库编辑模式"
                  options={[
                    { value: "edit", label: "编辑" },
                    { value: "split", label: "分屏" },
                    { value: "preview", label: "预览" },
                  ]}
                />

                {mode !== "edit" && tocCount > 0 && (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    aria-pressed={showToc}
                    onClick={() => setShowToc((v) => !v)}
                    title={showToc ? "收起目录大纲" : "显示目录大纲"}
                    className={cn("hidden lg:inline-flex", showToc && "bg-primary/15 text-primary")}
                  >
                    <ListTree aria-hidden="true" className="size-3.5" />
                    <span>大纲</span>
                  </Button>
                )}

                {openRecord?.status === "trashed" ? (
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    onClick={() => void restoreDoc(openRecord)}
                    disabled={busy}
                  >
                    <RotateCcw aria-hidden="true" className="size-3.5" />
                    <span>恢复文档</span>
                  </Button>
                ) : conflictRevision !== null && dirty ? (
                  <>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => void reloadDoc(openKey)}
                      disabled={busy}
                      title="放弃本地修改，重新读取最新版本"
                    >
                      <RefreshCw aria-hidden="true" className="size-3.5" />
                      <span>重新加载</span>
                    </Button>
                    <Button
                      type="button"
                      variant="danger"
                      size="sm"
                      onClick={() => void save(true)}
                      disabled={busy || overLimit || isReadOnlyDoc}
                      title={`忽略版本冲突（服务端 v${conflictRevision}），覆盖保存`}
                    >
                      <Save aria-hidden="true" className="size-3.5" />
                      <span>{busy ? "保存中…" : "覆盖保存"}</span>
                    </Button>
                  </>
                ) : (
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    onClick={() => void save()}
                    disabled={busy || !dirty || overLimit || isReadOnlyDoc}
                    title={`保存到控制面知识库 (⌘S)，单篇上限 ${formatDocSize(KB_MAX_BYTES)}`}
                  >
                    <Save aria-hidden="true" className="size-3.5" />
                    <span>{busy ? "保存中…" : "保存"}</span>
                  </Button>
                )}
              </div>
            </div>

            {/* 文档分类与标签元数据条 */}
            <div className="flex shrink-0 flex-wrap items-center gap-2 border-b bg-card/40 px-3 py-1.5 text-xs">
              <div className="flex items-center gap-1.5">
                <span className="text-muted-foreground">分类</span>
                <Select
                  scale="sm"
                  aria-label="文档分类"
                  value={editCategory}
                  disabled={busy || isReadOnlyDoc}
                  onChange={(e) => {
                    setEditCategory(e.target.value as KBCategory)
                    setDirty(true)
                  }}
                  className="w-28"
                >
                  {(Object.keys(KB_CATEGORY_LABELS) as KBCategory[]).map((cat) => (
                    <option key={cat} value={cat}>
                      {KB_CATEGORY_LABELS[cat]}
                    </option>
                  ))}
                </Select>
              </div>
              <div className="flex min-w-0 flex-1 items-center gap-1.5">
                <Tag aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
                <Input
                  scale="sm"
                  value={editTagsText}
                  disabled={busy || isReadOnlyDoc}
                  onChange={(e) => {
                    setEditTagsText(e.target.value)
                    setDirty(true)
                  }}
                  placeholder="标签（逗号分隔，如 redis, 安全基线, 复盘）"
                  aria-label="文档标签"
                  className="max-w-md"
                />
              </div>
              {openRecord?.updated_by_name && (
                <span className="hidden text-2xs text-muted-foreground xl:inline">
                  最近更新：{openRecord.updated_by_name}
                </span>
              )}
            </div>

            {/* 编辑 / 可拖拽分栏 / 预览画布 */}
            <div className="min-h-0 flex-1 overflow-hidden">
              {mode === "edit" && (
                <KbMarkdownEditor
                  value={content}
                  disabled={busy || isReadOnlyDoc}
                  autoFocus={autoFocusEditor}
                  onChange={handleEditorChange}
                  onSave={() => void save()}
                  onStatsChange={setStats}
                />
              )}

              {mode === "split" && (
                <ResizablePanelGroup id="doops-kb-split" className="h-full w-full">
                  <ResizablePanel defaultSize={50} minSize={25} className="min-h-0 min-w-0">
                    <KbMarkdownEditor
                      value={content}
                      disabled={busy || isReadOnlyDoc}
                      autoFocus={autoFocusEditor}
                      onChange={handleEditorChange}
                      onSave={save}
                      onStatsChange={setStats}
                    />
                  </ResizablePanel>
                  <ResizableHandle />
                  <ResizablePanel defaultSize={50} minSize={25} className="min-h-0 min-w-0">
                    <DocumentPreviewPane content={content} fullWidth={false} showToc={showToc} />
                  </ResizablePanel>
                </ResizablePanelGroup>
              )}

              {mode === "preview" && <DocumentPreviewPane content={content} fullWidth showToc={showToc} />}
            </div>

            {/* 底部状态与统计栏 */}
            <footer className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t bg-card/60 px-3 py-1.5 text-xs text-muted-foreground">
              <div className="flex items-center gap-3 font-mono text-2xs tabular-nums">
                {mode !== "preview" && stats ? (
                  <span>
                    行 {stats.line}, 列 {stats.col}
                  </span>
                ) : null}
                <span>{lineCount} 行</span>
                <span>{content.length} 字符</span>
                <span
                  className={cn(overLimit && "text-destructive")}
                  title={`单篇上限 ${formatDocSize(KB_MAX_BYTES)}`}
                >
                  {formatDocSize(byteLength)} / {formatDocSize(KB_MAX_BYTES)}
                </span>
              </div>

              <div className="flex items-center gap-3">
                {status && (
                  <span
                    role={status.kind === "err" ? "alert" : "status"}
                    className={cn(
                      "flex items-center gap-1 text-xs",
                      status.kind === "ok" && "text-success",
                      status.kind === "warn" && "text-warning",
                      status.kind === "err" && "text-destructive",
                    )}
                  >
                    {status.kind === "ok" && <Check aria-hidden="true" className="size-3" />}
                    {status.text}
                  </span>
                )}
                <span className="hidden font-mono text-2xs text-muted-foreground/75 sm:inline">⌘S 保存</span>
              </div>
            </footer>
          </>
        ) : (
          <div className="flex flex-1 flex-col items-center justify-center gap-3.5 px-4 text-center text-muted-foreground">
            <div className="flex size-12 items-center justify-center rounded-xl bg-primary/10 text-primary">
              <BookOpenText aria-hidden="true" className="size-6" />
            </div>
            <div className="space-y-1">
              <h2 className="text-base font-semibold text-foreground">控制面运维知识库</h2>
              <p className="max-w-md text-pretty text-sm text-muted-foreground">
                统一持久化存储全局、集群与 <code className="font-mono text-foreground">{target.instance}</code> 的运行手册、故障复盘与安全基线，支持全文检索、AI 助手与巡检自动召回，Agent 升级重建不丢失。
              </p>
            </div>
            {newDocForm(false)}
          </div>
        )}
      </div>
    </div>
  )
}
