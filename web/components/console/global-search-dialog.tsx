"use client"

import { useEffect, useRef, useState } from "react"
import { ArrowRight, Search } from "lucide-react"
import type { Session } from "@/lib/core/client"
import { cn } from "@/lib/core/cn"
import {
  INVENTORY_SEARCH_KIND_OPTIONS,
  fetchInventorySearch,
  formatInventoryItemSubtitle,
  inventoryKindLabel,
  resolveInventorySearchNavigation,
  type InventorySearchItem,
  type InventorySearchKind,
  type InventorySearchNavigation,
  type InventorySearchResponse,
} from "@/lib/assets/inventory-search"
import { Badge, Button, EmptyState, Input, Modal, StatusBanner } from "../ui"

export function GlobalSearchDialog({
  open,
  onOpenChange,
  session,
  onNavigate,
}: {
  open: boolean
  onOpenChange: (next: boolean) => void
  session: Session
  onNavigate: (nav: InventorySearchNavigation, item: InventorySearchItem) => void
}) {
  const [query, setQuery] = useState("")
  const [kind, setKind] = useState<"" | InventorySearchKind>("")
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState("")
  const [data, setData] = useState<InventorySearchResponse | null>(null)
  const [activeIndex, setActiveIndex] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    if (!open) return
    const timer = setTimeout(() => inputRef.current?.focus(), 30)
    return () => clearTimeout(timer)
  }, [open])

  useEffect(() => {
    if (!open) return
    const ctrl = new AbortController()
    const timer = setTimeout(() => {
      setLoading(true)
      setError("")
      void fetchInventorySearch(session, { q: query, kind, limit: 30 }, ctrl.signal)
        .then((res) => {
          if (!ctrl.signal.aborted) {
            setData(res)
            setActiveIndex(0)
          }
        })
        .catch((err: unknown) => {
          if (!ctrl.signal.aborted) {
            setError(err instanceof Error ? err.message : String(err))
          }
        })
        .finally(() => {
          if (!ctrl.signal.aborted) setLoading(false)
        })
    }, 150)
    return () => {
      clearTimeout(timer)
      ctrl.abort()
    }
  }, [open, session, query, kind])

  const items = data?.items ?? []

  function handlePick(item: InventorySearchItem) {
    onOpenChange(false)
    onNavigate(resolveInventorySearchNavigation(item), item)
  }

  function handleKeyDown(e: React.KeyboardEvent) {
    if (items.length === 0) return
    if (e.key === "ArrowDown") {
      e.preventDefault()
      setActiveIndex((prev) => (prev + 1) % items.length)
    } else if (e.key === "ArrowUp") {
      e.preventDefault()
      setActiveIndex((prev) => (prev - 1 + items.length) % items.length)
    } else if (e.key === "Enter" && items[activeIndex]) {
      e.preventDefault()
      handlePick(items[activeIndex])
    }
  }

  return (
    <Modal
      open={open}
      onClose={() => onOpenChange(false)}
      size="lg"
      title="全局资产与凭据检索"
      description="在当前账号授权范围内跨集群检索机器、业务系统、网站、数据库、镜像、仓库与托管凭据元数据（绝不返回明文密钥）。"
    >
      <div className="space-y-3" onKeyDown={handleKeyDown}>
        <div className="relative">
          <Search aria-hidden="true" className="pointer-events-none absolute left-3 top-2.5 size-4 text-muted-foreground" />
          <Input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="输入名称、IP、域名、标签、集群或凭据备注…"
            aria-label="全局资产检索关键词"
            className="pl-9"
          />
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {INVENTORY_SEARCH_KIND_OPTIONS.map((opt) => {
            const count = opt.value ? data?.counts_by_kind?.[opt.value] : data?.total
            const selected = kind === opt.value
            return (
              <Button
                key={opt.value || "all"}
                type="button"
                size="sm"
                variant={selected ? "primary" : "ghost"}
                onClick={() => setKind(opt.value)}
              >
                <span>{opt.label}</span>
                {typeof count === "number" && count > 0 && (
                  <span className="ml-1 font-mono text-2xs opacity-80">{count}</span>
                )}
              </Button>
            )
          })}
        </div>

        {error && <StatusBanner tone="error">{error}</StatusBanner>}

        {loading && !data ? (
          <p role="status" className="py-8 text-center text-sm text-muted-foreground">
            正在检索授权范围内的资产…
          </p>
        ) : items.length === 0 ? (
          <EmptyState
            title={query.trim() ? "未找到匹配的资产或凭据" : "当前筛选条件下暂无已登记资产"}
            description="可尝试缩短关键词、切换类型筛选，或前往资产台账完成登记。"
          />
        ) : (
          <div role="listbox" aria-label="检索结果" className="max-h-96 divide-y divide-border/60 overflow-y-auto border-y border-border/60">
            {items.map((item, idx) => {
              const subtitle = formatInventoryItemSubtitle(item)
              const active = idx === activeIndex
              return (
                <button
                  key={`${item.kind}:${item.id}:${item.target ?? ""}`}
                  type="button"
                  role="option"
                  aria-selected={active}
                  onMouseEnter={() => setActiveIndex(idx)}
                  onClick={() => handlePick(item)}
                  className={cn(
                    "flex w-full items-center justify-between gap-3 px-3 py-2.5 text-left transition-colors",
                    active ? "bg-primary/10 text-foreground" : "hover:bg-muted/60",
                  )}
                >
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant="outline">{inventoryKindLabel(item.kind)}</Badge>
                      <span className="truncate text-sm font-medium text-foreground">{item.name || item.id}</span>
                      {item.state && (
                        <span className="font-mono text-2xs text-muted-foreground">{item.state}</span>
                      )}
                    </div>
                    {subtitle && (
                      <p className="truncate font-mono text-xs text-muted-foreground">{subtitle}</p>
                    )}
                  </div>
                  <ArrowRight aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
                </button>
              )
            })}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 text-2xs text-muted-foreground">
          <span>
            {data
              ? `共命中 ${data.total} 项${data.truncated ? `（展示前 ${data.returned} 项）` : ""}`
              : "输入关键词实时检索"}
          </span>
          <span>↑↓ 选择 · Enter 跳转 · Esc 关闭</span>
        </div>
      </div>
    </Modal>
  )
}
