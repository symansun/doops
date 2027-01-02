"use client"

import { useEffect, useMemo, useRef, useState } from "react"
import Link from "next/link"
import { usePathname, useRouter } from "next/navigation"
import { BookOpen, ChevronRight, ListTree, Search, X } from "lucide-react"
import {
  Badge,
  Button,
  Input,
  PortalContainer,
  Sheet,
  SheetBody,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "../ui"
import {
  DOC_CATEGORIES,
  DOCS_CATALOG,
  docHref,
  type DocEntry,
  type DocSearchEntry,
} from "@/lib/portal/docs-catalog"
import type { MarkdownTocItem } from "@/lib/core/markdown-render"

interface FilteredDocMatch {
  doc: DocEntry
  matchedHeading?: string
}

function filterDocs(query: string, searchIndex?: DocSearchEntry[]): FilteredDocMatch[] {
  const normalized = query.trim().toLowerCase()
  if (!normalized) return DOCS_CATALOG.map((doc) => ({ doc }))

  const bySlug = new Map<string, DocSearchEntry>(
    (searchIndex ?? []).map((item) => [item.slug, item]),
  )

  const out: FilteredDocMatch[] = []
  for (const doc of DOCS_CATALOG) {
    const metaHaystack = `${doc.title} ${doc.shortTitle} ${doc.description} ${doc.slug} ${doc.keywords.join(" ")}`.toLowerCase()
    const indexed = bySlug.get(doc.slug)
    const matchedHeading = indexed?.headings.find((h) => h.toLowerCase().includes(normalized))
    if (metaHaystack.includes(normalized)) {
      out.push({ doc, matchedHeading })
      continue
    }
    if (matchedHeading) {
      out.push({ doc, matchedHeading })
      continue
    }
    if (indexed && indexed.bodyText.toLowerCase().includes(normalized)) {
      out.push({ doc })
    }
  }
  return out
}

function SidebarList({
  query,
  pathname,
  searchIndex,
  onSelect,
}: {
  query: string
  pathname: string
  searchIndex?: DocSearchEntry[]
  onSelect?: () => void
}) {
  const matched = useMemo(() => filterDocs(query, searchIndex), [query, searchIndex])

  const grouped = useMemo(() => {
    const matchBySlug = new Map(matched.map((item) => [item.doc.slug, item]))
    return DOC_CATEGORIES.map((cat) => ({
      cat,
      items: DOCS_CATALOG.filter((doc) => doc.category === cat.id && matchBySlug.has(doc.slug)).map(
        (doc) => matchBySlug.get(doc.slug)!,
      ),
    })).filter((g) => g.items.length > 0)
  }, [matched])

  if (grouped.length === 0) {
    return (
      <div className="rounded-lg border border-dashed border-border/70 px-3 py-6 text-center text-xs text-muted-foreground">
        未找到匹配「{query}」的文档
      </div>
    )
  }

  const trimmedQuery = query.trim()

  return (
    <div className="space-y-5">
      <div>
        <Link
          href="/docs"
          onClick={onSelect}
          aria-current={pathname === "/docs" ? "page" : undefined}
          className={
            pathname === "/docs"
              ? "flex items-center gap-2 rounded-lg bg-primary/15 px-3 py-2 text-xs font-medium text-foreground ring-1 ring-inset ring-primary/35"
              : "flex items-center gap-2 rounded-lg px-3 py-2 text-xs text-muted-foreground transition-colors hover:bg-muted/60 hover:text-foreground"
          }
        >
          <BookOpen className="size-3.5 text-accent" aria-hidden="true" />
          文档中心总览
        </Link>
      </div>

      {grouped.map(({ cat, items }) => (
        <div key={cat.id}>
          <div className="mb-1.5 px-3 font-mono text-2xs font-semibold uppercase tracking-wider text-muted-foreground/75">
            {cat.title}
          </div>
          <ul className="space-y-0.5">
            {items.map(({ doc, matchedHeading }) => {
              const href = docHref(doc.slug)
              const active = pathname === href
              return (
                <li key={doc.slug}>
                  <Link
                    href={href}
                    onClick={onSelect}
                    aria-current={active ? "page" : undefined}
                    className={
                      active
                        ? "flex flex-col gap-0.5 rounded-lg border-l-2 border-accent bg-primary/14 px-3 py-1.5 text-xs font-medium text-foreground"
                        : "flex flex-col gap-0.5 rounded-lg px-3 py-1.5 text-xs text-muted-foreground transition-colors hover:bg-muted/55 hover:text-foreground"
                    }
                  >
                    <span className="flex items-center justify-between gap-2">
                      <span className="truncate">{doc.shortTitle}</span>
                      {doc.status === "design" ? (
                        <Badge variant="warning" className="font-mono">
                          设计
                        </Badge>
                      ) : null}
                    </span>
                    {trimmedQuery && matchedHeading ? (
                      <span className="truncate text-2xs font-normal text-accent/90">
                        § {matchedHeading}
                      </span>
                    ) : null}
                  </Link>
                </li>
              )
            })}
          </ul>
        </div>
      ))}
    </div>
  )
}

export function DocsShell({
  children,
  searchIndex,
}: {
  children: React.ReactNode
  searchIndex?: DocSearchEntry[]
}) {
  const pathname = usePathname() || "/docs"
  const router = useRouter()
  const [query, setQuery] = useState("")
  const [drawerOpen, setDrawerOpen] = useState(false)
  const searchRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    setDrawerOpen(false)
  }, [pathname])

  useEffect(() => {
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault()
        searchRef.current?.focus()
      }
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [])

  function handleSearchKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if (e.key === "Enter" && query.trim()) {
      const first = filterDocs(query, searchIndex)[0]
      if (first) {
        router.push(docHref(first.doc.slug))
        setDrawerOpen(false)
      }
    }
  }

  const currentEntry = DOCS_CATALOG.find((d) => docHref(d.slug) === pathname)

  return (
    <PortalContainer className="flex-1">
      {/* Mobile Docs Sub-bar with Radix Sheet drawer */}
      <div className="flex items-center justify-between gap-2 border-b border-border/55 py-3 lg:hidden">
        <Sheet open={drawerOpen} onOpenChange={setDrawerOpen}>
          <SheetTrigger asChild>
            <Button type="button" size="sm" variant="secondary">
              <ListTree className="size-3.5 text-accent" aria-hidden="true" />
              文档目录
              <ChevronRight className="size-3.5 text-muted-foreground" aria-hidden="true" />
            </Button>
          </SheetTrigger>
          <SheetContent side="left" className="w-4/5 max-w-xs">
            <SheetHeader>
              <SheetTitle>文档导航目录</SheetTitle>
            </SheetHeader>
            <SheetBody>
              <div className="relative mb-4">
                <Search
                  className="pointer-events-none absolute left-3 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground"
                  aria-hidden="true"
                />
                <Input
                  type="search"
                  scale="sm"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  onKeyDown={handleSearchKeyDown}
                  placeholder="搜索标题、章节或正文关键词…"
                  className="w-full pl-9 pr-8"
                />
                {query ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    onClick={() => setQuery("")}
                    aria-label="清空搜索"
                    className="absolute right-1 top-1/2 size-6 -translate-y-1/2"
                  >
                    <X className="size-3.5" aria-hidden="true" />
                  </Button>
                ) : null}
              </div>
              <SidebarList
                query={query}
                pathname={pathname}
                searchIndex={searchIndex}
                onSelect={() => setDrawerOpen(false)}
              />
            </SheetBody>
          </SheetContent>
        </Sheet>
        <span className="truncate font-mono text-2xs text-muted-foreground">
          {currentEntry ? currentEntry.shortTitle : "文档中心"}
        </span>
      </div>

      <div className="flex items-start gap-6 py-8 lg:gap-8 lg:py-10">
        {/* Desktop Sticky Left Sidebar */}
        <aside
          aria-label="文档导航目录"
          className="docs-scroll sticky top-24 hidden max-h-[calc(100dvh-7rem)] w-56 shrink-0 flex-col overflow-y-auto border-r border-border/45 pr-4 lg:flex"
        >
          <div className="relative mb-4">
            <Search
              className="pointer-events-none absolute left-3 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground"
              aria-hidden="true"
            />
            <Input
              ref={searchRef}
              type="search"
              scale="sm"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={handleSearchKeyDown}
              placeholder="搜索文档或章节…"
              aria-label="搜索文档"
              className="w-full pl-9 pr-12"
            />
            {query ? (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                onClick={() => setQuery("")}
                aria-label="清空搜索"
                className="absolute right-1 top-1/2 size-6 -translate-y-1/2"
              >
                <X className="size-3.5" aria-hidden="true" />
              </Button>
            ) : (
              <kbd className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 rounded border border-border/80 bg-card px-1.5 py-0.5 font-mono text-2xs text-muted-foreground">
                ⌘K
              </kbd>
            )}
          </div>
          <SidebarList query={query} pathname={pathname} searchIndex={searchIndex} />
        </aside>

        {/* Main Document Content */}
        <div className="min-w-0 flex-1">{children}</div>
      </div>
    </PortalContainer>
  )
}

export function DocsToc({ items }: { items: MarkdownTocItem[] }) {
  const [activeId, setActiveId] = useState<string>(items[0]?.id ?? "")

  useEffect(() => {
    if (items.length === 0) return
    const elements = items
      .map((item) => document.getElementById(item.id))
      .filter((el): el is HTMLElement => el !== null)
    if (elements.length === 0) return

    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries
          .filter((e) => e.isIntersecting)
          .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top)
        if (visible[0]?.target.id) {
          setActiveId(visible[0].target.id)
        }
      },
      { rootMargin: "-88px 0px -65% 0px", threshold: 0 },
    )
    for (const el of elements) observer.observe(el)
    return () => observer.disconnect()
  }, [items])

  if (items.length === 0) return null

  return (
    <aside
      aria-label="本页目录"
      className="docs-scroll sticky top-24 hidden max-h-[calc(100dvh-7rem)] w-48 shrink-0 overflow-y-auto border-l border-border/50 pl-4 xl:block"
    >
      <div className="mb-3 font-mono text-2xs font-semibold uppercase tracking-wider text-muted-foreground/80">
        本页目录
      </div>
      <ul className="space-y-1.5 text-xs">
        {items.map((item) => {
          const isActive = item.id === activeId
          return (
            <li key={item.id} className={item.level >= 3 ? "pl-3" : ""}>
              <a
                href={`#${item.id}`}
                onClick={() => setActiveId(item.id)}
                className={
                  isActive
                    ? "block font-medium text-accent transition-colors"
                    : "block text-muted-foreground transition-colors hover:text-foreground"
                }
              >
                {item.text}
              </a>
            </li>
          )
        })}
      </ul>
    </aside>
  )
}
