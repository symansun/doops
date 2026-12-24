import assert from "node:assert/strict"
import test from "node:test"
import * as tanstackTable from "@tanstack/react-table"
import { buttonNamed, componentHarness, componentStubs, elementText, findElements } from "./component-test-harness.mjs"

const tableDeps = {
  "@tanstack/react-table": {
    ...tanstackTable,
    flexRender: (comp, props) => (typeof comp === "function" ? comp(props) : comp),
    useReactTable(options) {
      const table = tanstackTable.createTable({
        onStateChange: () => {},
        renderFallbackValue: null,
        ...options,
        state: options.state ?? {},
      })
      table.setOptions((prev) => ({
        ...prev,
        ...options,
        state: { ...table.initialState, ...(options.state ?? {}) },
      }))
      return table
    },
  },
  "lucide-react": componentStubs,
  "@/lib/core/cn": { cn: (...parts) => parts.filter(Boolean).join(" ") },
  "@/lib/core/format": { downloadCsv: () => {} },
  "./button": componentStubs,
  "./checkbox": componentStubs,
  "./menu": componentStubs,
  "./select": componentStubs,
  "./table": componentStubs,
}

test("DataTable renders sticky right column headers and cells with opaque surface classes and density compact padding", () => {
  const columns = [
    { id: "name", header: "名称", accessorKey: "name" },
    {
      id: "actions",
      header: "操作",
      meta: { align: "right", sticky: "right" },
      cell: ({ row }) => row.original.name + "-action",
    },
  ]
  const view = componentHarness("../../components/ui/data-table.tsx", "DataTable", {
    columns,
    data: [{ name: "alpha" }],
    density: "compact",
  }, tableDeps)
  const tree = view.render()
  const heads = findElements(tree, (n) => n.type === "TableHead")
  const cells = findElements(tree, (n) => n.type === "TableCell")
  assert.equal(heads.length, 2)
  assert.equal(cells.length, 2)
  assert.match(heads[1].props.className, /\bsticky\b/)
  assert.match(heads[1].props.className, /\bright-0\b/)
  assert.match(heads[1].props.className, /\bbg-card\b/)
  assert.match(heads[1].props.className, /\btext-right\b/)
  assert.match(heads[0].props.className, /\bpx-2\.5\b/)
  assert.match(cells[1].props.className, /\bsticky\b/)
  assert.match(cells[1].props.className, /\bright-0\b/)
  assert.match(cells[1].props.className, /\bbg-card\b/)
  assert.match(cells[1].props.className, /\bgroup-hover:bg-muted\b/)
})

test("DataTable supports bordered={false} without an outer card border box and expands sub-rows only when expanded", () => {
  const columns = [{ id: "name", header: "节点", accessorKey: "name" }]
  const rows = [
    { id: "n1", name: "node-1", open: true },
    { id: "n2", name: "node-2", open: false },
  ]
  const view = componentHarness("../../components/ui/data-table.tsx", "DataTable", {
    columns,
    data: rows,
    bordered: false,
    isRowExpanded: (row) => row.open,
    renderSubRow: (row) => `subrow-${row.id}`,
  }, tableDeps)
  const tree = view.render()
  const outerBox = findElements(tree, (n) => n.type === "div" && /\brounded-lg border\b/.test(String(n.props?.className ?? "")))
  assert.equal(outerBox.length, 0, "bordered={false} must omit outer rounded border box")
  const text = elementText(tree)
  assert.match(text, /subrow-n1/)
  assert.doesNotMatch(text, /subrow-n2/)
})

test("DataTableEllipsis bounds single-line text with max-w-* and preserves hover title", () => {
  const view = componentHarness("../../components/ui/data-table.tsx", "DataTableEllipsis", {
    children: "very-long-credential-binding-summary-text",
    maxWidth: "md",
    mono: true,
  }, tableDeps)
  const tree = view.render()
  assert.equal(tree.type, "span")
  assert.equal(tree.props.title, "very-long-credential-binding-summary-text")
  assert.match(tree.props.className, /\bblock\b/)
  assert.match(tree.props.className, /\btruncate\b/)
  assert.match(tree.props.className, /\bmax-w-56\b/)
  assert.match(tree.props.className, /\bfont-mono\b/)
})

test("DataTableRowActions renders primary buttons inline and overflow actions inside Radix DropdownMenu", () => {
  const clicked = []
  const view = componentHarness("../../components/ui/data-table.tsx", "DataTableRowActions", {
    primary: [
      { label: "详情", onClick: () => clicked.push("detail") },
      { label: "隐藏项", onClick: () => clicked.push("hidden"), hidden: true },
    ],
    items: [
      { label: "编辑", onClick: () => clicked.push("edit") },
      { label: "删除", onClick: () => clicked.push("delete"), destructive: true, separatorBefore: true },
    ],
  }, tableDeps)
  const tree = view.render()
  assert.equal(findElements(tree, buttonNamed("详情")).length, 1)
  assert.equal(findElements(tree, buttonNamed("隐藏项")).length, 0)
  const menuItems = findElements(tree, (n) => n.type === "DropdownMenuItem")
  assert.equal(menuItems.length, 2)
  assert.match(menuItems[1].props.className, /\btext-destructive\b/)
  menuItems[0].props.onSelect()
  menuItems[1].props.onSelect()
  findElements(tree, buttonNamed("详情"))[0].props.onClick()
  assert.deepEqual(clicked, ["edit", "delete", "detail"])
})

test("DataTable preserves both selections when two checkboxes fire in the same tick", () => {
  const columns = [{ id: "name", header: "名称", accessorKey: "name" }]
  const rows = [
    { id: "r1", name: "one" },
    { id: "r2", name: "two" },
  ]
  const calls = []
  const view = componentHarness("../../components/ui/data-table.tsx", "DataTable", {
    columns,
    data: rows,
    getRowId: (r) => r.id,
    selectedIds: [],
    onSelectedIdsChange: (next) => calls.push(next),
  }, tableDeps)
  const tree = view.render()
  const boxes = findElements(tree, (n) => n.type === "Checkbox")
  assert.equal(boxes.length, 2)
  boxes[0].props.onChange({ target: { checked: true } })
  boxes[1].props.onChange({ target: { checked: true } })
  assert.deepEqual(calls, [["r1"], ["r1", "r2"]])
})
