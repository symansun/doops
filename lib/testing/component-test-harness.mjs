import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { setImmediate } from "node:timers/promises"
import TypeScript from "typescript"

const require = createRequire(import.meta.url)
export const componentStubs = new Proxy({}, { get: (_target, name) => name })

// Exercise the source component's callbacks and render props without a browser.
// Hooks keep their state/ref identities; browser layout and effects of child widgets are tested separately.
export function componentHarness(file, name, props, dependencies) {
  const slots = []
  let cursor = 0
  let changed = true
  let tree
  const effects = []
  function memo(factory, deps) {
    const index = cursor++
    const previous = slots[index]
    if (!previous || !deps || deps.some((value, i) => !Object.is(value, previous.deps[i]))) {
      slots[index] = { value: factory(), deps }
    }
    return slots[index].value
  }
  const hooks = {
    useState(initial) {
      const index = cursor++
      if (!(index in slots)) slots[index] = typeof initial === "function" ? initial() : initial
      return [slots[index], (next) => {
        const value = typeof next === "function" ? next(slots[index]) : next
        if (!Object.is(value, slots[index])) changed = true
        slots[index] = value
      }]
    },
    useRef: (initial) => memo(() => ({ current: initial }), []),
    useId: () => "test-id",
    useMemo: memo,
    useCallback: (callback, deps) => memo(() => callback, deps),
    useEffect: (effect, deps) => memo(() => { effects.push(effect) }, deps),
    useSyncExternalStore: (_subscribe, snapshot) => snapshot(),
  }
  const win = {
    setTimeout: () => 0,
    addEventListener: () => {},
    removeEventListener: () => {},
  }
  const moduleCache = new Map()
  const existsUrl = (u) => {
    try {
      readFileSync(u)
      return true
    } catch {
      return false
    }
  }
  const resolveLocalUrl = (specifier, parentUrl) => {
    for (const ext of ["", ".tsx", ".ts", ".mjs", ".js"]) {
      const candidate = new URL(`${specifier}${ext}`, parentUrl)
      if (existsUrl(candidate)) return candidate
    }
    return null
  }
  const makeRequire = (parentUrl) => (specifier) => {
    if (specifier === "react") return hooks
    if (specifier === "react/jsx-runtime") return require(specifier)
    if (specifier in dependencies) return dependencies[specifier]
    if (specifier.startsWith("./") || specifier.startsWith("../")) {
      const resolved = resolveLocalUrl(specifier, parentUrl)
      if (resolved) {
        if (moduleCache.has(resolved.href)) return moduleCache.get(resolved.href)
        const subExports = {}
        moduleCache.set(resolved.href, subExports)
        const subCode = TypeScript.transpile(readFileSync(resolved, "utf8"), {
          module: TypeScript.ModuleKind.CommonJS,
          target: TypeScript.ScriptTarget.ES2022,
          jsx: TypeScript.JsxEmit.ReactJSX,
        }, resolved.pathname)
        new Function("require", "exports", "window", subCode)(makeRequire(resolved), subExports, win)
        return subExports
      }
    }
    assert.fail(`Unmocked dependency: ${specifier}`)
  }
  const filename = new URL(file, import.meta.url)
  const code = TypeScript.transpile(readFileSync(filename, "utf8"), {
    module: TypeScript.ModuleKind.CommonJS,
    target: TypeScript.ScriptTarget.ES2022,
    jsx: TypeScript.JsxEmit.ReactJSX,
  }, filename.pathname)
  const rootExports = {}
  const component = new Function(
    "require",
    "exports",
    "window",
    `${code}\nreturn typeof ${name} !== "undefined" ? ${name} : exports[${JSON.stringify(name)}]`,
  )(makeRequire(filename), rootExports, win)
  const view = {
    render() {
      cursor = 0
      changed = false
      tree = component(props)
      return tree
    },
    async flush() {
      for (let attempt = 0; attempt < 20; attempt++) {
        view.render()
        for (const effect of effects.splice(0)) effect()
        await setImmediate()
        if (!changed && !effects.length) return
      }
      assert.fail("Component did not settle")
    },
    nodes(predicate) {
      return findElements(tree, predicate)
    },
    one(predicate) {
      const found = view.nodes(predicate)
      assert.equal(found.length, 1, "Expected exactly one matching element")
      return found[0]
    },
  }
  return view
}

function expandStubNode(node) {
  if (!node || typeof node !== "object") return []
  if (node.type === "DataTable") {
    const props = node.props ?? {}
    const columns = Array.isArray(props.columns) ? props.columns : []
    const data = Array.isArray(props.data) ? props.data : []
    const out = []
    const headerCells = []
    for (const col of columns) {
      if (typeof col?.header === "function") {
        const fakeColumn = {
          id: col.id ?? col.accessorKey ?? "",
          getCanSort: () => false,
          getIsSorted: () => false,
          toggleSorting: () => {},
        }
        headerCells.push(col.header({ column: fakeColumn }))
      } else if (col?.header !== undefined) {
        headerCells.push(col.header)
      }
    }
    if (headerCells.length > 0) {
      out.push({ type: "TableRow", props: { children: headerCells } })
    }
    if (data.length === 0) {
      if (props.empty !== undefined) out.push(props.empty)
      return out
    }
    data.forEach((item, index) => {
      const rowId = typeof props.getRowId === "function" ? props.getRowId(item, index) : String(index)
      const row = {
        id: rowId,
        index,
        original: item,
        getValue: (key) => item?.[key],
        getIsSelected: () => false,
      }
      const rowCells = []
      for (const col of columns) {
        const value =
          typeof col?.accessorFn === "function"
            ? col.accessorFn(item, index)
            : typeof col?.accessorKey === "string"
              ? item?.[col.accessorKey]
              : undefined
        if (typeof col?.cell === "function") {
          rowCells.push(col.cell({ row, getValue: () => value, renderValue: () => value }))
        } else if (value !== undefined && value !== null) {
          rowCells.push(String(value))
        }
      }
      out.push({ type: "TableRow", props: { children: rowCells } })
      if (typeof props.renderSubRow === "function" && (!props.isRowExpanded || props.isRowExpanded(item))) {
        out.push(props.renderSubRow(item))
      }
    })
    return out
  }
  if (node.type === "DataTableRowActions") {
    const props = node.props ?? {}
    const list = [
      ...(Array.isArray(props.primary) ? props.primary : []),
      ...(Array.isArray(props.items) ? props.items : []),
    ]
    return list
      .filter((item) => item && !item.hidden)
      .map((item) => ({
        type: "Button",
        props: {
          onClick: item.onClick,
          disabled: Boolean(item.disabled),
          title: item.title ?? item.label,
          children: item.label,
        },
      }))
  }
  if (node.type === "DataTableColumnHeader") {
    return node.props?.title !== undefined ? [node.props.title] : []
  }
  return []
}

export function findElements(tree, predicate) {
  const found = []
  function visit(node) {
    if (Array.isArray(node)) return node.forEach(visit)
    if (!node || typeof node !== "object") return
    if (predicate(node)) found.push(node)
    visit(node.props?.children)
    const expanded = expandStubNode(node)
    if (expanded.length > 0) visit(expanded)
  }
  visit(tree)
  return found
}

export function elementText(node) {
  if (Array.isArray(node)) return node.map(elementText).join("")
  if (node === null || node === undefined || typeof node === "boolean") return ""
  if (typeof node !== "object") return String(node)
  const own = elementText(node.props?.children)
  const expanded = expandStubNode(node)
  if (expanded.length === 0) return own
  return own + expanded.map(elementText).join("")
}

export function buttonNamed(name) {
  return (node) => (node.type === "button" || node.type === "Button") &&
    (elementText(node).trim() === name || node.props.title === name)
}
