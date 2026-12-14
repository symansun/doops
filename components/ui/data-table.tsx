"use client"

import {
  flexRender,
  getCoreRowModel,
  getFilteredRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  useReactTable,
  type Column,
  type ColumnDef,
  type ColumnFiltersState,
  type PaginationState,
  type RowData,
  type SortingState,
  type Table as TanStackTable,
} from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ArrowUpDown, ChevronLeft, ChevronRight, MoreHorizontal } from "lucide-react"
import { Fragment, useState, type ReactNode } from "react"
import { cn } from "@/lib/cn"
import { Button, type ButtonVariant } from "./button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "./menu"
import { Select } from "./select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "./table"

export type { ColumnDef }

export type DataTableDensity = "default" | "compact"

export interface DataTableColumnMeta {
  headerClassName?: string
  cellClassName?: string
  align?: "left" | "center" | "right"
  sticky?: "right"
}

declare module "@tanstack/react-table" {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface ColumnMeta<TData extends RowData, TValue> extends DataTableColumnMeta {}
}

export type DataTableEllipsisWidth = "xs" | "sm" | "md" | "lg" | "xl"

const ELLIPSIS_WIDTH_CLASS: Record<DataTableEllipsisWidth, string> = {
  xs: "max-w-28",
  sm: "max-w-40",
  md: "max-w-56",
  lg: "max-w-72",
  xl: "max-w-96",
}

export function DataTableEllipsis({
  children,
  title,
  maxWidth = "md",
  mono = false,
  className,
}: {
  children: ReactNode
  title?: string
  maxWidth?: DataTableEllipsisWidth
  mono?: boolean
  className?: string
}) {
  const resolvedTitle = title ?? (typeof children === "string" ? children : undefined)
  return (
    <span
      title={resolvedTitle}
      className={cn("block truncate", ELLIPSIS_WIDTH_CLASS[maxWidth], mono && "font-mono", className)}
    >
      {children}
    </span>
  )
}

export interface DataTableRowAction {
  key?: string
  label: string
  onClick: () => void
  disabled?: boolean
  destructive?: boolean
  variant?: ButtonVariant
  title?: string
  icon?: ReactNode
  hidden?: boolean
  separatorBefore?: boolean
}

export interface DataTableRowActionsProps {
  primary?: DataTableRowAction[]
  items?: DataTableRowAction[]
  menuLabel?: string
  className?: string
}

export function DataTableRowActions({
  primary = [],
  items = [],
  menuLabel = "更多操作",
  className,
}: DataTableRowActionsProps) {
  const visiblePrimary = primary.filter((item) => !item.hidden)
  const visibleItems = items.filter((item) => !item.hidden)
  if (visiblePrimary.length === 0 && visibleItems.length === 0) return null

  return (
    <div
      data-slot="data-table-row-actions"
      className={cn("inline-flex items-center justify-end gap-1 whitespace-nowrap", className)}
      onClick={(e) => e.stopPropagation()}
    >
      {visiblePrimary.map((action, index) => (
        <Button
          key={action.key ?? `${action.label}-${index}`}
          type="button"
          size="sm"
          variant={action.variant ?? (action.destructive ? "danger" : "default")}
          disabled={action.disabled}
          title={action.title}
          className="whitespace-nowrap"
          onClick={action.onClick}
        >
          {action.icon}
          {action.label}
        </Button>
      ))}
      {visibleItems.length > 0 && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              icon
              aria-label={menuLabel}
              title={menuLabel}
            >
              <MoreHorizontal className="size-4" aria-hidden="true" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {visibleItems.map((action, index) => (
              <Fragment key={action.key ?? `${action.label}-${index}`}>
                {action.separatorBefore && index > 0 && <DropdownMenuSeparator />}
                <DropdownMenuItem
                  disabled={action.disabled}
                  title={action.title}
                  className={cn(
                    action.destructive && "text-destructive data-[highlighted]:text-destructive",
                  )}
                  onSelect={() => {
                    if (!action.disabled) action.onClick()
                  }}
                >
                  {action.icon}
                  <span>{action.label}</span>
                </DropdownMenuItem>
              </Fragment>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}

export function DataTableColumnHeader<TData, TValue>({
  column,
  title,
  className,
}: {
  column: Column<TData, TValue>
  title: string
  className?: string
}) {
  if (!column.getCanSort()) {
    return <span className={cn("whitespace-nowrap", className)}>{title}</span>
  }
  const sorted = column.getIsSorted()
  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className={cn("-ml-2 h-7 whitespace-nowrap px-2 text-xs font-medium text-muted-foreground hover:text-foreground", className)}
      onClick={() => column.toggleSorting(sorted === "asc")}
    >
      <span>{title}</span>
      {sorted === "desc" ? (
        <ArrowDown className="size-3" aria-hidden="true" />
      ) : sorted === "asc" ? (
        <ArrowUp className="size-3" aria-hidden="true" />
      ) : (
        <ArrowUpDown className="size-3 opacity-60" aria-hidden="true" />
      )}
    </Button>
  )
}

export function DataTablePagination<TData>({
  table,
  pageSizeOptions = [20, 50, 100, 200],
  className,
}: {
  table: TanStackTable<TData>
  pageSizeOptions?: readonly number[]
  className?: string
}) {
  const totalRows = table.getFilteredRowModel().rows.length
  const pageIndex = table.getState().pagination.pageIndex
  const pageSize = table.getState().pagination.pageSize
  const pageCount = Math.max(1, table.getPageCount())
  const start = totalRows === 0 ? 0 : pageIndex * pageSize + 1
  const end = Math.min(totalRows, (pageIndex + 1) * pageSize)

  return (
    <div
      data-slot="data-table-pagination"
      className={cn("flex flex-wrap items-center justify-between gap-3 pt-3 text-xs text-muted-foreground", className)}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span>
          显示 <strong className="font-mono text-foreground">{start}–{end}</strong> / 共{" "}
          <strong className="font-mono text-foreground">{totalRows}</strong> 条
        </span>
        <Select
          aria-label="每页显示条数"
          scale="sm"
          className="w-28"
          value={String(pageSize)}
          onChange={(e) => table.setPageSize(Number(e.target.value))}
        >
          {pageSizeOptions.map((size) => (
            <option key={size} value={String(size)}>
              {size} 条/页
            </option>
          ))}
        </Select>
      </div>
      <div className="flex items-center gap-1.5">
        <span className="font-mono text-xs">
          第 {pageIndex + 1} / {pageCount} 页
        </span>
        <Button
          type="button"
          size="sm"
          icon
          aria-label="上一页"
          disabled={!table.getCanPreviousPage()}
          onClick={() => table.previousPage()}
        >
          <ChevronLeft className="size-3.5" aria-hidden="true" />
        </Button>
        <Button
          type="button"
          size="sm"
          icon
          aria-label="下一页"
          disabled={!table.getCanNextPage()}
          onClick={() => table.nextPage()}
        >
          <ChevronRight className="size-3.5" aria-hidden="true" />
        </Button>
      </div>
    </div>
  )
}

export interface DataTableProps<TData, TValue> {
  columns: ColumnDef<TData, TValue>[]
  data: TData[]
  empty?: ReactNode
  paginate?: boolean
  initialPageSize?: number
  pageSizeOptions?: readonly number[]
  initialSorting?: SortingState
  globalFilter?: string
  toolbar?: (table: TanStackTable<TData>) => ReactNode
  density?: DataTableDensity
  bordered?: boolean
  className?: string
  tableClassName?: string
  headerClassName?: string
  getRowId?: (originalRow: TData, index: number) => string
  onRowClick?: (row: TData) => void
  rowClassName?: (row: TData) => string | undefined
  isRowExpanded?: (row: TData) => boolean
  renderSubRow?: (row: TData) => ReactNode
}

function alignClass(align?: DataTableColumnMeta["align"]): string | undefined {
  if (align === "right") return "text-right"
  if (align === "center") return "text-center"
  return undefined
}

export function DataTable<TData, TValue>({
  columns,
  data,
  empty = "暂无数据",
  paginate = false,
  initialPageSize = 50,
  pageSizeOptions = [20, 50, 100, 200],
  initialSorting = [],
  globalFilter,
  toolbar,
  density = "default",
  bordered = true,
  className,
  tableClassName,
  headerClassName,
  getRowId,
  onRowClick,
  rowClassName,
  isRowExpanded,
  renderSubRow,
}: DataTableProps<TData, TValue>) {
  const [sorting, setSorting] = useState<SortingState>(initialSorting)
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([])
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: initialPageSize,
  })

  const table = useReactTable({
    data,
    columns,
    getRowId,
    state: {
      sorting,
      columnFilters,
      ...(globalFilter !== undefined ? { globalFilter } : {}),
      ...(paginate ? { pagination } : {}),
    },
    onSortingChange: setSorting,
    onColumnFiltersChange: setColumnFilters,
    ...(paginate ? { onPaginationChange: setPagination } : {}),
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    ...(paginate ? { getPaginationRowModel: getPaginationRowModel() } : {}),
  })

  const rows = table.getRowModel().rows
  const visibleColumnCount = Math.max(1, table.getVisibleLeafColumns().length)
  const densityHeadClass = density === "compact" ? "px-2.5 py-2" : undefined
  const densityCellClass = density === "compact" ? "px-2.5 py-2" : undefined

  const tableEl = (
    <Table className={tableClassName}>
      <TableHeader className={headerClassName}>
        {table.getHeaderGroups().map((headerGroup) => (
          <TableRow key={headerGroup.id} className="hover:bg-transparent">
            {headerGroup.headers.map((header) => {
              const meta = header.column.columnDef.meta
              const stickyRight = meta?.sticky === "right"
              return (
                <TableHead
                  key={header.id}
                  className={cn(
                    densityHeadClass,
                    alignClass(meta?.align),
                    stickyRight && "sticky right-0 z-10 border-l border-border/60 bg-card",
                    meta?.headerClassName,
                  )}
                >
                  {header.isPlaceholder
                    ? null
                    : flexRender(header.column.columnDef.header, header.getContext())}
                </TableHead>
              )
            })}
          </TableRow>
        ))}
      </TableHeader>
      <TableBody>
        {rows.length > 0 ? (
          rows.map((row) => {
            const expanded = Boolean(renderSubRow && isRowExpanded?.(row.original))
            return (
              <Fragment key={row.id}>
                <TableRow
                  data-state={row.getIsSelected() ? "selected" : undefined}
                  className={cn(
                    onRowClick && "cursor-pointer",
                    rowClassName?.(row.original),
                  )}
                  onClick={onRowClick ? () => onRowClick(row.original) : undefined}
                >
                  {row.getVisibleCells().map((cell) => {
                    const meta = cell.column.columnDef.meta
                    const stickyRight = meta?.sticky === "right"
                    return (
                      <TableCell
                        key={cell.id}
                        className={cn(
                          densityCellClass,
                          alignClass(meta?.align),
                          stickyRight && "sticky right-0 z-10 border-l border-border/60 bg-card group-hover:bg-muted",
                          meta?.cellClassName,
                        )}
                      >
                        {flexRender(cell.column.columnDef.cell, cell.getContext())}
                      </TableCell>
                    )
                  })}
                </TableRow>
                {expanded && renderSubRow && (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={visibleColumnCount} className="p-0">
                      {renderSubRow(row.original)}
                    </TableCell>
                  </TableRow>
                )}
              </Fragment>
            )
          })
        ) : (
          <TableRow className="hover:bg-transparent">
            <TableCell colSpan={visibleColumnCount} className="h-24 text-center text-sm text-muted-foreground">
              {empty}
            </TableCell>
          </TableRow>
        )}
      </TableBody>
    </Table>
  )

  return (
    <div data-slot="data-table" data-density={density} className={cn("min-w-0 space-y-2", className)}>
      {toolbar ? toolbar(table) : null}
      {bordered ? (
        <div className="overflow-hidden rounded-lg border border-border bg-card">
          {tableEl}
        </div>
      ) : (
        tableEl
      )}
      {paginate && <DataTablePagination table={table} pageSizeOptions={pageSizeOptions} />}
    </div>
  )
}
