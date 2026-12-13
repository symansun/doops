"use client"

import { useEffect } from "react"
import {
  isChartTimeTickText,
  isPureTimeColumnHeader,
  isPureTimeValueText,
  isTimeFieldLabel,
  stripInlineTimeText,
  stripTimeHeaderPart,
} from "@/lib/hide-time-fields"

const HIDDEN_ATTR = "data-time-field-hidden"
const SKIP_TAGS = new Set(["SCRIPT", "STYLE", "NOSCRIPT", "INPUT", "TEXTAREA", "SELECT", "OPTION", "PRE"])

function isExempt(node: Node | null): boolean {
  let el: Element | null = node instanceof Element ? node : node?.parentElement ?? null
  while (el) {
    if (SKIP_TAGS.has(el.tagName)) return true
    if (el.hasAttribute("data-hide-time-exempt")) return true
    if (el.classList?.contains("xterm")) return true
    el = el.parentElement
  }
  return false
}

function hideElement(el: Element) {
  if (el.getAttribute(HIDDEN_ATTR) !== "true") {
    el.setAttribute(HIDDEN_ATTR, "true")
  }
}

function unhideElement(el: Element) {
  if (el.hasAttribute(HIDDEN_ATTR)) {
    el.removeAttribute(HIDDEN_ATTR)
  }
}

function processTables(root: ParentNode) {
  const tables = root.querySelectorAll("table")
  for (const table of tables) {
    if (isExempt(table)) continue
    const headerRows = table.querySelectorAll("thead tr")
    if (headerRows.length === 0) continue

    const hiddenCols = new Set<number>()
    for (const row of headerRows) {
      const cells = Array.from(row.children).filter(
        (child) => child.tagName === "TH" || child.tagName === "TD",
      )
      cells.forEach((cell, idx) => {
        const text = (cell.textContent ?? "").trim()
        if (isPureTimeColumnHeader(text)) {
          hiddenCols.add(idx)
          hideElement(cell)
        } else {
          const rewritten = stripTimeHeaderPart(text)
          if (rewritten && cell.childElementCount === 0 && cell.textContent !== rewritten) {
            cell.textContent = rewritten
          }
        }
      })
    }

    if (hiddenCols.size === 0) continue
    const bodyRows = table.querySelectorAll("tbody tr")
    for (const row of bodyRows) {
      const cells = Array.from(row.children).filter(
        (child) => child.tagName === "TD" || child.tagName === "TH",
      )
      // Skip full-width empty-state / colSpan rows so empty messages remain visible.
      if (cells.length === 1 && cells[0].hasAttribute("colspan")) continue
      cells.forEach((cell, idx) => {
        if (hiddenCols.has(idx)) {
          hideElement(cell)
        }
      })
    }
  }
}

function processDefinitionLists(root: ParentNode) {
  const dts = root.querySelectorAll("dt")
  for (const dt of dts) {
    if (isExempt(dt)) continue
    const label = (dt.textContent ?? "").trim()
    if (!isTimeFieldLabel(label)) continue
    hideElement(dt)
    const next = dt.nextElementSibling
    if (next && next.tagName === "DD") {
      hideElement(next)
      const parent = dt.parentElement
      if (parent && parent.tagName === "DIV" && parent.children.length === 2) {
        hideElement(parent)
      }
    }
  }
}

function processKeyValueRows(root: ParentNode) {
  const candidates = root.querySelectorAll("div, li")
  for (const el of candidates) {
    if (isExempt(el) || el.getAttribute(HIDDEN_ATTR) === "true") continue
    if (el.children.length !== 2) continue
    const [first, second] = [el.children[0], el.children[1]]
    if (first.childElementCount > 1 || second.childElementCount > 1) continue
    const label = (first.textContent ?? "").trim()
    if (!label || !isTimeFieldLabel(label)) continue
    const val = (second.textContent ?? "").trim()
    if (!val || val === "—" || val === "-" || val === "暂无" || val === "尚未发布" || isPureTimeValueText(val)) {
      hideElement(el)
    }
  }
}

function processLeafTimeElements(root: ParentNode) {
  const leafCandidates = root.querySelectorAll("span, p, small, dd, li, div, td, code, strong, em, b, label")
  for (const el of leafCandidates) {
    if (isExempt(el) || el.getAttribute(HIDDEN_ATTR) === "true") continue
    // Only consider leaf elements or icon+text elements (single SVG icon child).
    if (el.childElementCount > 1) continue
    if (el.childElementCount === 1 && el.firstElementChild?.tagName.toLowerCase() !== "svg") {
      continue
    }
    const text = (el.textContent ?? "").trim()
    if (!text) continue
    if (isPureTimeValueText(text)) {
      // Never hide a <td> directly (that shifts table columns); clear its text instead.
      if (el.tagName === "TD") {
        if (el.textContent !== "") el.textContent = ""
      } else {
        hideElement(el)
      }
    }
  }

  // Hide SVG chart time ticks (e.g. 14:30, 12/14, 2026-12-14).
  const svgTexts = root.querySelectorAll("svg text")
  for (const el of svgTexts) {
    if (isExempt(el)) continue
    const text = (el.textContent ?? "").trim()
    if (isChartTimeTickText(text)) {
      hideElement(el)
    }
  }
}

function processTitlesAndTextNodes(root: ParentNode) {
  const titled = root.querySelectorAll("[title]")
  for (const el of titled) {
    if (isExempt(el)) continue
    const title = el.getAttribute("title")
    if (!title) continue
    const cleaned = stripInlineTimeText(title)
    if (cleaned !== title) {
      if (cleaned) {
        el.setAttribute("title", cleaned)
      } else {
        el.removeAttribute("title")
      }
    }
  }

  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
  let current = walker.nextNode()
  while (current) {
    const parent = current.parentElement
    if (parent && parent.getAttribute(HIDDEN_ATTR) !== "true" && !isExempt(parent)) {
      const raw = current.nodeValue ?? ""
      if (raw.trim()) {
        const cleaned = stripInlineTimeText(raw)
        if (cleaned !== raw) {
          current.nodeValue = cleaned
        }
      }
    }
    current = walker.nextNode()
  }
}

function sweepDocument() {
  if (typeof document === "undefined" || !document.body) return
  processTables(document.body)
  processDefinitionLists(document.body)
  processKeyValueRows(document.body)
  processLeafTimeElements(document.body)
  processTitlesAndTextNodes(document.body)
}

/**
 * Runtime DOM guard enabled only when `DOOPS_HIDE_TIME_FIELDS=true`.
 * Uses attribute-based hiding (`data-time-field-hidden="true"`) rather than removing
 * nodes so React reconciliation stays intact, and requires zero rebuild to turn off.
 */
export function HideTimeFieldsGuard() {
  useEffect(() => {
    let rafId = 0
    let running = false

    const run = () => {
      rafId = 0
      if (running) return
      running = true
      try {
        sweepDocument()
      } finally {
        running = false
      }
    }

    const schedule = () => {
      if (rafId || running) return
      rafId = window.requestAnimationFrame(run)
    }

    run()

    const observer = new MutationObserver(() => {
      schedule()
    })

    observer.observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
    })

    return () => {
      observer.disconnect()
      if (rafId) window.cancelAnimationFrame(rafId)
      for (const el of document.querySelectorAll(`[${HIDDEN_ATTR}="true"]`)) {
        unhideElement(el)
      }
    }
  }, [])

  return null
}
