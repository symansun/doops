import { forwardRef, type ElementType, type HTMLAttributes } from "react"
import { cn } from "@/lib/core/cn"

// Layout primitives. These are the style framework's building blocks: a page
// composes Stack / Inline / Grid / Container instead of repeating flex and gap
// utility strings, so spacing and responsive behaviour stay consistent.
export type Space = 0 | 1 | 2 | 3 | 4 | 5 | 6 | 8

const gapClass: Record<Space, string> = {
  0: "gap-0",
  1: "gap-1",
  2: "gap-2",
  3: "gap-3",
  4: "gap-4",
  5: "gap-5",
  6: "gap-6",
  8: "gap-8",
}

export interface StackProps extends HTMLAttributes<HTMLDivElement> {
  gap?: Space
  as?: ElementType
}

// Vertical rhythm: the default for grouped content.
export const Stack = forwardRef<HTMLDivElement, StackProps>(function Stack(
  { gap = 3, as: Tag = "div", className, ...props }, ref,
) {
  return <Tag ref={ref} className={cn("flex min-w-0 flex-col", gapClass[gap], className)} {...props} />
})

export interface InlineProps extends HTMLAttributes<HTMLDivElement> {
  gap?: Space
  wrap?: boolean
  align?: "start" | "center" | "end" | "baseline" | "stretch"
  justify?: "start" | "center" | "end" | "between"
  as?: ElementType
}

const alignClass = { start: "items-start", center: "items-center", end: "items-end", baseline: "items-baseline", stretch: "items-stretch" } as const
const justifyClass = { start: "justify-start", center: "justify-center", end: "justify-end", between: "justify-between" } as const

// Horizontal grouping: toolbars, metadata rows, form actions.
export const Inline = forwardRef<HTMLDivElement, InlineProps>(function Inline(
  { gap = 2, wrap = false, align = "center", justify = "start", as: Tag = "div", className, ...props }, ref,
) {
  return (
    <Tag
      ref={ref}
      className={cn("flex min-w-0", gapClass[gap], alignClass[align], justifyClass[justify], wrap && "flex-wrap", className)}
      {...props}
    />
  )
})

export interface GridProps extends HTMLAttributes<HTMLDivElement> {
  gap?: Space
  // Column count per breakpoint. "auto" fits as many as the width allows.
  cols?: 1 | 2 | 3 | 4
  smCols?: 1 | 2 | 3 | 4
  lgCols?: 1 | 2 | 3 | 4
  auto?: boolean
  as?: ElementType
}

const colClass = { 1: "grid-cols-1", 2: "grid-cols-2", 3: "grid-cols-3", 4: "grid-cols-4" } as const
const smColClass = { 1: "sm:grid-cols-1", 2: "sm:grid-cols-2", 3: "sm:grid-cols-3", 4: "sm:grid-cols-4" } as const
const lgColClass = { 1: "lg:grid-cols-1", 2: "lg:grid-cols-2", 3: "lg:grid-cols-3", 4: "lg:grid-cols-4" } as const

// Card walls. Prefer this over hand-written grid-cols-* so a page keeps one
// rhythm when the window narrows.
export const Grid = forwardRef<HTMLDivElement, GridProps>(function Grid(
  { gap = 3, cols = 1, smCols, lgCols, auto = false, as: Tag = "div", className, ...props }, ref,
) {
  return (
    <Tag
      ref={ref}
      className={cn(
        "grid min-w-0",
        gapClass[gap],
        auto ? "grid-cols-[repeat(auto-fill,minmax(14rem,1fr))]" : colClass[cols],
        !auto && smCols && smColClass[smCols],
        !auto && lgCols && lgColClass[lgCols],
        className,
      )}
      {...props}
    />
  )
})

export interface ContainerProps extends HTMLAttributes<HTMLDivElement> {
  width?: "full" | "wide" | "prose"
  padded?: boolean
  as?: ElementType
}

const widthClass = { full: "max-w-none", wide: "max-w-7xl", prose: "max-w-3xl" } as const

export const Container = forwardRef<HTMLDivElement, ContainerProps>(function Container(
  { width = "full", padded = true, as: Tag = "div", className, ...props }, ref,
) {
  return (
    <Tag
      ref={ref}
      className={cn("mx-auto w-full min-w-0", widthClass[width], padded && "px-4 py-4", className)}
      {...props}
    />
  )
})

// Pushes the following sibling to the far edge of an Inline.
export function Spacer({ className }: { className?: string }) {
  return <span aria-hidden="true" className={cn("flex-1", className)} />
}

export type ConsolePageVariant = "standard" | "wide" | "prose" | "immersive"

const consolePageRailClass: Record<Exclude<ConsolePageVariant, "immersive">, string> = {
  standard: "w-full min-w-0 max-w-none",
  wide: "w-full min-w-0 max-w-none",
  prose: "mx-auto w-full min-w-0 max-w-4xl",
}

export interface ConsolePageProps extends HTMLAttributes<HTMLDivElement> {
  /**
   * Unified console page frame:
   * - `standard` (default): full-width fluid workspace with consistent scroll viewport padding
   *   (`px-4 py-4 sm:px-6 sm:py-5`) and stable scrollbar gutter so every page aligns flush with
   *   the sidebar and top header on wide displays without horizontal tab-switch shift.
   * - `wide`: alias for full-width fluid viewport (kept for explicit dense multi-column tables).
   * - `prose`: same outer padding with a reading/form-focused rail (`max-w-4xl`).
   * - `immersive`: full-viewport zero-padding workspace (`overflow-hidden`) for AI chat, terminal, or file browser.
   */
  variant?: ConsolePageVariant
  /** When true, omits the outer scroll container and padding so nested/tabbed panels never double-pad. */
  embedded?: boolean
  /** Extra classes applied to the width-constrained inner content rail (e.g. `space-y-4`). */
  contentClassName?: string
  as?: ElementType
}

// Single Padding Owner for every console viewport. Top-level views wrap their
// scroll area in <ConsolePage>; ConsoleShell must never add ad-hoc p-4/p-6.
export const ConsolePage = forwardRef<HTMLDivElement, ConsolePageProps>(function ConsolePage(
  { variant = "standard", embedded = false, contentClassName, as: Tag = "section", className, children, ...props },
  ref,
) {
  if (embedded) {
    return (
      <Tag ref={ref} className={cn("min-w-0", contentClassName, className)} {...props}>
        {children}
      </Tag>
    )
  }
  if (variant === "immersive") {
    return (
      <Tag ref={ref} className={cn("flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden", className)} {...props}>
        {children}
      </Tag>
    )
  }
  return (
    <Tag
      ref={ref}
      className={cn("min-h-0 min-w-0 flex-1 overflow-auto [scrollbar-gutter:stable] px-4 py-4 sm:px-6 sm:py-5", className)}
      {...props}
    >
      <div className={cn(consolePageRailClass[variant], contentClassName)}>
        {children}
      </div>
    </Tag>
  )
})

export interface ConsoleSubBarProps extends HTMLAttributes<HTMLDivElement> {
  variant?: Exclude<ConsolePageVariant, "immersive">
  as?: ElementType
}

// Sticky sub-header bar (e.g., PageTabs / context strip) aligned to the exact
// same horizontal padding and max-width rail as <ConsolePage>.
export const ConsoleSubBar = forwardRef<HTMLDivElement, ConsoleSubBarProps>(function ConsoleSubBar(
  { variant = "standard", as: Tag = "div", className, children, ...props },
  ref,
) {
  return (
    <Tag ref={ref} className={cn("shrink-0 border-b bg-card px-4 py-2 sm:px-6", className)} {...props}>
      <div className={consolePageRailClass[variant]}>
        {children}
      </div>
    </Tag>
  )
})
