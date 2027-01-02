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
  type VisibilityState,
} from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ArrowUpDown, Check, ChevronLeft, ChevronRight, Download, MoreHorizontal, SlidersHorizontal } from "lucide-react"
import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react"
import { cn } from "@/lib/core/cn"
import { downloadCsv, type CsvColumn } from "@/lib/core/format"
import { Button, type ButtonVariant } from "./button"
import { Checkbox } from "./checkbox"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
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
  /** Display name used in the column visibility menu when header is a component. */
  label?: string
  /** Set false to prevent hiding this column in the column toggle menu. */
  hideable?: boolean
  /** Hide this column on initial render while keeping it toggleable. */
  defaultHidden?: boolean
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
          className="h-7 whitespace-nowrap px-2 text-xs"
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
              className="size-7"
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
      className={cn("flex flex-wrap items-center justify-between gap-3 pt-2 text-xs text-muted-foreground", className)}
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

export interface DataTableBatchContext<TData> {
  selectedIds: string[]
  selectedRows: TData[]
  clear: () => void
  allFilteredSelected: boolean
}

export interface DataTableExportCsvConfig<TData> {
  filename: string
  columns: readonly CsvColumn<TData>[]
  /** Optional explicit dataset; defaults to selected rows (if any) or filtered rows. */
  rows?: readonly TData[]
  label?: string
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
  /** Compact inline summary/actions rendered inside the table utility bar alongside column toggle & CSV export. */
  toolbarMeta?: ReactNode
  density?: DataTableDensity
  bordered?: boolean
  /** Keep header row pinned while scrolling vertically inside maxHeightClassName. */
  stickyHeader?: boolean
  /** Tailwind height constraint class for internal vertical scrolling (e.g. "max-h-96"). */
  maxHeightClassName?: string
  /** Show a column visibility dropdown menu for columns with hideable !== false. */
  columnToggle?: boolean
  /** Enable one-click CSV export (exports selected rows when checked, else filtered rows). */
  exportCsv?: DataTableExportCsvConfig<TData>
  /** Controlled selected row IDs (requires getRowId). Enables unified checkbox selection. */
  selectedIds?: string[]
  onSelectedIdsChange?: (ids: string[]) => void
  isRowSelectable?: (row: TData) => boolean
  /** Skip auto-injecting the checkbox column when caller renders its own. */
  hideSelectionColumn?: boolean
  /** Optional full list of filtered row IDs when pagination happens outside DataTable (enables cross-page select-all). */
  allFilteredIds?: string[]
  /** Unit label shown in the batch bar (e.g. "台机器", "条凭据"). Defaults to "项". */
  selectionUnit?: string
  /** Render batch action buttons when selectedIds.length > 0. */
  batchBar?: (ctx: DataTableBatchContext<TData>) => ReactNode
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

function resolveInitialVisibility<TData, TValue>(columns: ColumnDef<TData, TValue>[]): VisibilityState {
  const state: VisibilityState = {}
  for (const col of columns) {
    const id = col.id ?? ("accessorKey" in col && typeof col.accessorKey === "string" ? col.accessorKey : undefined)
    if (id && col.meta?.defaultHidden) {
      state[id] = false
    }
  }
  return state
}

function columnDisplayLabel<TData>(column: Column<TData, unknown>): string {
  const metaLabel = column.columnDef.meta?.label
  if (metaLabel) return metaLabel
  const header = column.columnDef.header
  if (typeof header === "string" && header.trim()) return header.trim()
  return column.id
}

function IndeterminateCheckbox({
  checked,
  indeterminate,
  onChange,
  ariaLabel,
}: {
  checked: boolean
  indeterminate: boolean
  onChange: (checked: boolean) => void
  ariaLabel: string
}) {
  const ref = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = indeterminate
  }, [indeterminate])
  return (
    <Checkbox
      ref={ref}
      aria-label={ariaLabel}
      checked={checked}
      onChange={(e) => onChange(e.target.checked)}
    />
  )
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
  toolbarMeta,
  density = "default",
  bordered = true,
  stickyHeader = false,
  maxHeightClassName,
  columnToggle = false,
  exportCsv,
  selectedIds,
  onSelectedIdsChange,
  isRowSelectable,
  hideSelectionColumn = false,
  allFilteredIds,
  selectionUnit = "项",
  batchBar,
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
  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>(() => resolveInitialVisibility(columns))
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: initialPageSize,
  })

  const selectionEnabled = Boolean(onSelectedIdsChange && getRowId)
  const selectedSet = useMemo(() => new Set(selectedIds ?? []), [selectedIds])
  const latestSelectedRef = useRef<string[]>(selectedIds ?? [])

  useEffect(() => {
    latestSelectedRef.current = selectedIds ?? []
  }, [selectedIds])

  const commitSelectedIds = useCallback(
    (next: string[]) => {
      latestSelectedRef.current = next
      onSelectedIdsChange?.(next)
    },
    [onSelectedIdsChange],
  )

  const rowIdByData = useMemo(() => {
    if (!getRowId) return new Map<TData, string>()
    const map = new Map<TData, string>()
    data.forEach((row, idx) => map.set(row, getRowId(row, idx)))
    return map
  }, [data, getRowId])

  const dataById = useMemo(() => {
    if (!getRowId) return new Map<string, TData>()
    const map = new Map<string, TData>()
    data.forEach((row, idx) => map.set(getRowId(row, idx), row))
    return map
  }, [data, getRowId])

  const mergedColumns = useMemo<ColumnDef<TData, TValue>[]>(() => {
    if (!selectionEnabled || hideSelectionColumn) return columns
    const selectCol: ColumnDef<TData, TValue> = {
      id: "__select__",
      enableSorting: false,
      enableHiding: false,
      meta: { headerClassName: "w-9 pr-1", cellClassName: "w-9 pr-1", hideable: false },
      header: ({ table: t }) => {
        const pageRows = t.getRowModel().rows.filter((r) => !isRowSelectable || isRowSelectable(r.original))
        const pageIds = pageRows.map((r) => r.id)
        const selectedOnPage = pageIds.filter((id) => selectedSet.has(id)).length
        const allPageChecked = pageIds.length > 0 && selectedOnPage === pageIds.length
        const somePageChecked = selectedOnPage > 0 && !allPageChecked
        return (
          <IndeterminateCheckbox
            ariaLabel="全选当前页"
            checked={allPageChecked}
            indeterminate={somePageChecked}
            onChange={(checked) => {
              if (!onSelectedIdsChange) return
              const current = new Set(latestSelectedRef.current)
              if (checked) {
                for (const id of pageIds) current.add(id)
              } else {
                for (const id of pageIds) current.delete(id)
              }
              commitSelectedIds([...current])
            }}
          />
        )
      },
      cell: ({ row }) => {
        const disabled = isRowSelectable ? !isRowSelectable(row.original) : false
        return (
          <div onClick={(e) => e.stopPropagation()} className="flex items-center">
            <Checkbox
              aria-label={`选择 ${row.id}`}
              checked={selectedSet.has(row.id)}
              disabled={disabled}
              onChange={(e) => {
                if (!onSelectedIdsChange) return
                const checked = e.target.checked
                const current = latestSelectedRef.current
                commitSelectedIds(
                  checked
                    ? current.includes(row.id)
                      ? current
                      : [...current, row.id]
                    : current.filter((id) => id !== row.id),
                )
              }}
            />
          </div>
        )
      },
    }
    return [selectCol, ...columns]
  }, [columns, commitSelectedIds, hideSelectionColumn, isRowSelectable, onSelectedIdsChange, selectedSet, selectionEnabled])

  const table = useReactTable({
    data,
    columns: mergedColumns,
    getRowId,
    state: {
      sorting,
      columnFilters,
      columnVisibility,
      ...(globalFilter !== undefined ? { globalFilter } : {}),
      ...(paginate ? { pagination } : {}),
    },
    onSortingChange: setSorting,
    onColumnFiltersChange: setColumnFilters,
    onColumnVisibilityChange: setColumnVisibility,
    ...(paginate ? { onPaginationChange: setPagination } : {}),
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    ...(paginate ? { getPaginationRowModel: getPaginationRowModel() } : {}),
  })

  const pageRows = table.getRowModel().rows
  const filteredRows = table.getFilteredRowModel().rows
  const selectableFilteredIds = useMemo(
    () =>
      allFilteredIds && allFilteredIds.length > 0
        ? allFilteredIds
        : filteredRows
            .filter((r) => !isRowSelectable || isRowSelectable(r.original))
            .map((r) => r.id),
    [allFilteredIds, filteredRows, isRowSelectable],
  )
  const selectedRows = useMemo(() => {
    if (!selectionEnabled) return [] as TData[]
    const out: TData[] = []
    for (const id of selectedIds ?? []) {
      const item = dataById.get(id)
      if (item !== undefined) out.push(item)
    }
    return out
  }, [dataById, selectedIds, selectionEnabled])
  const allFilteredSelected =
    selectionEnabled &&
    selectableFilteredIds.length > 0 &&
    selectableFilteredIds.every((id) => selectedSet.has(id))
  const allPageSelected = (() => {
    if (!selectionEnabled) return false
    const eligible = pageRows.filter((r) => !isRowSelectable || isRowSelectable(r.original))
    return eligible.length > 0 && eligible.every((r) => selectedSet.has(r.id))
  })()

  const visibleColumnCount = Math.max(1, table.getVisibleLeafColumns().length)
  const hideableColumns = table
    .getAllLeafColumns()
    .filter((col) => col.id !== "__select__" && col.columnDef.enableHiding !== false && col.columnDef.meta?.hideable !== false)
  const hiddenCount = hideableColumns.filter((col) => !col.getIsVisible()).length

  const hasUtilityBar = Boolean(toolbarMeta || (columnToggle && hideableColumns.length > 0) || exportCsv)
  const activeSelectedIds = selectionEnabled ? (selectedIds ?? []) : []
  const showBatchBar = selectionEnabled && activeSelectedIds.length > 0

  const densityHeadClass = density === "compact" ? "px-2.5 py-1.5 text-xs" : undefined
  const densityCellClass = density === "compact" ? "px-2.5 py-1.5 text-xs" : undefined

  const handleExport = () => {
    if (!exportCsv) return
    const targetRows = exportCsv.rows
      ? exportCsv.rows
      : selectedRows.length > 0
        ? selectedRows
        : filteredRows.map((r) => r.original)
    downloadCsv(exportCsv.filename, targetRows, exportCsv.columns)
  }

  const clearSelection = () => {
    commitSelectedIds([])
  }

  const filteredIdSet = useMemo(() => new Set(selectableFilteredIds), [selectableFilteredIds])
  const hiddenSelectedCount = useMemo(
    () => (selectionEnabled ? activeSelectedIds.filter((id) => !filteredIdSet.has(id)).length : 0),
    [activeSelectedIds, filteredIdSet, selectionEnabled],
  )

  const tableEl = (
    <Table className={tableClassName} wrapperClassName={maxHeightClassName ? cn("max-h-full overflow-y-auto", maxHeightClassName) : undefined}>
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
                    stickyHeader && "sticky top-0 z-20 bg-card/95 backdrop-blur-xs",
                    stickyRight && (stickyHeader ? "sticky right-0 top-0 z-30 border-l border-border/60 bg-card" : "sticky right-0 z-10 border-l border-border/60 bg-card"),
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
        {pageRows.length > 0 ? (
          pageRows.map((row) => {
            const expanded = Boolean(renderSubRow && isRowExpanded?.(row.original))
            const isSelected = selectionEnabled && selectedSet.has(rowIdByData.get(row.original) ?? row.id)
            return (
              <Fragment key={row.id}>
                <TableRow
                  data-state={isSelected ? "selected" : row.getIsSelected() ? "selected" : undefined}
                  className={cn(
                    onRowClick && "cursor-pointer",
                    isSelected && "bg-primary/5",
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
                          stickyRight && (isSelected
                            ? "sticky right-0 z-10 border-l border-border/60 bg-muted"
                            : "sticky right-0 z-10 border-l border-border/60 bg-card group-hover:bg-muted"),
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

  const utilityBar = hasUtilityBar ? (
    <div
      data-slot="data-table-utility-bar"
      className={cn(
        "flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 text-xs text-muted-foreground",
        bordered ? "border-b border-border/70 bg-muted/20" : "",
      )}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-2">{toolbarMeta}</div>
      <div className="ml-auto flex shrink-0 items-center gap-1.5">
        {columnToggle && hideableColumns.length > 0 && (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button type="button" size="sm" variant="ghost" className="h-7 gap-1 px-2 text-xs">
                <SlidersHorizontal className="size-3.5" aria-hidden="true" />
                <span>列设置{hiddenCount > 0 ? ` (${hiddenCount} 隐藏)` : ""}</span>
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuLabel>显示列</DropdownMenuLabel>
              {hideableColumns.map((col) => {
                const visible = col.getIsVisible()
                return (
                  <DropdownMenuItem
                    key={col.id}
                    onSelect={(e) => {
                      e.preventDefault()
                      col.toggleVisibility(!visible)
                    }}
                  >
                    <span className={cn("inline-flex size-4 items-center justify-center", !visible && "opacity-0")}>
                      <Check className="size-3.5 text-primary" aria-hidden="true" />
                    </span>
                    <span className="truncate">{columnDisplayLabel(col)}</span>
                  </DropdownMenuItem>
                )
              })}
              {hiddenCount > 0 && (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    onSelect={(e) => {
                      e.preventDefault()
                      table.resetColumnVisibility()
                    }}
                  >
                    <span className="pl-6 text-xs text-muted-foreground">恢复默认列</span>
                  </DropdownMenuItem>
                </>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
        {exportCsv && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="h-7 gap-1 px-2 text-xs"
            disabled={filteredRows.length === 0 && !exportCsv.rows?.length}
            onClick={handleExport}
          >
            <Download className="size-3.5" aria-hidden="true" />
            <span>
              {exportCsv.label ?? (selectedRows.length > 0 ? `导出已选 (${selectedRows.length})` : "导出 CSV")}
            </span>
          </Button>
        )}
      </div>
    </div>
  ) : null

  const selectionBar = showBatchBar ? (
    <div
      data-slot="data-table-batch-bar"
      className={cn(
        "flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs",
        bordered ? "border-b border-border bg-primary/5" : "border-b border-border/70 bg-primary/5",
      )}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium text-foreground">
          已选 <strong className="font-mono">{activeSelectedIds.length}</strong> {selectionUnit}
          {hiddenSelectedCount > 0 && (
            <span className="ml-1.5 font-normal text-muted-foreground">
              （含 <strong className="font-mono">{hiddenSelectedCount}</strong> 项在当前筛选外）
            </span>
          )}
        </span>
        {allPageSelected && !allFilteredSelected && selectableFilteredIds.length > activeSelectedIds.length && (
          <Button
            type="button"
            size="sm"
            variant="link"
            className="h-auto p-0 text-xs"
            onClick={() => commitSelectedIds(selectableFilteredIds)}
          >
            全选筛选结果全部 {selectableFilteredIds.length} {selectionUnit}
          </Button>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-1.5">
        {batchBar?.({
          selectedIds: activeSelectedIds,
          selectedRows,
          clear: clearSelection,
          allFilteredSelected,
        })}
        <Button type="button" size="sm" variant="ghost" className="h-7 px-2 text-xs" onClick={clearSelection}>
          清空选择
        </Button>
      </div>
    </div>
  ) : null

  return (
    <div data-slot="data-table" data-density={density} className={cn("min-w-0 space-y-2", className)}>
      {toolbar ? toolbar(table) : null}
      {bordered ? (
        <div className="overflow-hidden rounded-lg border border-border bg-card">
          {utilityBar}
          {selectionBar}
          {tableEl}
        </div>
      ) : (
        <>
          {utilityBar}
          {selectionBar}
          {tableEl}
        </>
      )}
      {paginate && <DataTablePagination table={table} pageSizeOptions={pageSizeOptions} />}
    </div>
  )
}
