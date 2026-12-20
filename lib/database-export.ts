import { TextReader, Uint8ArrayWriter, ZipWriter } from "@zip.js/zip.js"

export type ExportCellValue = string | number | boolean | null

export interface ExportableTable {
  name: string
  columns: string[]
  rows: string[][]
  /** Optional typed raw values where SQL NULL is `null`, empty string is `""`, and literal "NULL" is `"NULL"`. */
  values?: ExportCellValue[][]
  /** Optional provenance source: structured DoSql result vs parsed Markdown fallback. */
  source?: "structured" | "markdown"
}

const FORMULA_PREFIX = /^[=+\-@\t\r]/
const INVALID_XML_CHARS = /[\u0000-\u0008\u000B\u000C\u000E-\u001F\uFFFE\uFFFF]/g

export function unwrapAssistantText(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ""
  const jsonStart = trimmed.indexOf('{"kind":"doops.verified-mutation"')
  if (jsonStart >= 0) {
    try {
      const parsed = JSON.parse(trimmed.slice(jsonStart)) as { summary?: unknown }
      if (typeof parsed?.summary === "string" && parsed.summary.trim()) {
        return parsed.summary
      }
    } catch {
      // Fall through to raw text
    }
  }
  return trimmed
}

export function extractMarkdownTables(rawText: string): ExportableTable[] {
  const text = unwrapAssistantText(rawText)
  if (!text) return []
  const lines = text.replace(/\r\n/g, "\n").replace(/\r/g, "\n").split("\n")
  const tables: ExportableTable[] = []

  for (let i = 0; i < lines.length - 1; i++) {
    const headerLine = lines[i].trim()
    const sepLine = lines[i + 1].trim()
    if (!isTableRowLine(headerLine) || !isSeparatorLine(sepLine)) continue

    const columns = splitMarkdownRow(headerLine)
    const sepCells = splitMarkdownRow(sepLine)
    if (columns.length === 0 || columns.length !== sepCells.length) continue

    const rows: string[][] = []
    let j = i + 2
    while (j < lines.length) {
      const rowLine = lines[j].trim()
      if (!rowLine || !isTableRowLine(rowLine)) break
      const cells = splitMarkdownRow(rowLine)
      while (cells.length < columns.length) cells.push("")
      rows.push(cells.slice(0, columns.length))
      j++
    }

    if (rows.length > 0) {
      tables.push({
        name: `结果表${tables.length + 1}`,
        columns,
        rows,
        source: "markdown",
      })
    }
    i = j - 1
  }

  return tables
}

function extractStructuredStatementsFromObject(parsed: unknown): ExportableTable[] {
  const out: ExportableTable[] = []
  if (!parsed || typeof parsed !== "object") return out
  const obj = parsed as {
    result?: { statements?: Array<{ columns?: unknown; rows?: unknown; values?: unknown }> }
    statements?: Array<{ columns?: unknown; rows?: unknown; values?: unknown }>
    mutations?: Array<{ result?: { content?: Array<{ text?: unknown }> } }>
  }
  const collectStatements = (list: Array<{ columns?: unknown; rows?: unknown; values?: unknown }>) => {
    for (const stmt of list) {
      if (!Array.isArray(stmt?.columns)) continue
      const columns = stmt.columns.map((c) => String(c ?? ""))
      if (columns.length === 0) continue
      const hasValues = Array.isArray(stmt.values)
      const rawSource = hasValues ? stmt.values : stmt.rows
      if (!Array.isArray(rawSource)) continue
      const values: ExportCellValue[][] | undefined = hasValues
        ? (stmt.values as unknown[]).map((r) =>
            Array.isArray(r)
              ? columns.map((_, idx) => {
                  const cell = r[idx]
                  if (cell === null || cell === undefined) return null
                  if (typeof cell === "string" || typeof cell === "number" || typeof cell === "boolean") return cell
                  return String(cell)
                })
              : columns.map(() => null),
          )
        : undefined
      const rows = (rawSource as unknown[]).map((r) =>
        Array.isArray(r)
          ? columns.map((_, idx) => {
              const cell = r[idx]
              return cell === null || cell === undefined ? "" : String(cell)
            })
          : columns.map(() => ""),
      )
      out.push({
        name: `结果表${out.length + 1}`,
        columns,
        rows,
        ...(values ? { values } : {}),
        source: "structured",
      })
    }
  }
  if (Array.isArray(obj.result?.statements)) collectStatements(obj.result.statements)
  else if (Array.isArray(obj.statements)) collectStatements(obj.statements)
  if (Array.isArray(obj.mutations)) {
    for (const mut of obj.mutations) {
      for (const item of mut?.result?.content ?? []) {
        if (typeof item?.text !== "string") continue
        try {
          const inner = JSON.parse(item.text)
          out.push(...extractStructuredStatementsFromObject(inner))
        } catch {
          // ignore non-JSON content part
        }
      }
    }
  }
  return out
}

export function extractTablesFromAgentText(rawText: string): ExportableTable[] {
  const trimmed = rawText.trim()
  if (!trimmed) return []

  // Prefer raw structured DoSql statement data (including inside verified-mutation
  // envelopes or direct JSON receipts) before falling back to Markdown parsing.
  const candidates = [trimmed]
  const jsonStart = trimmed.indexOf('{"kind":"doops.verified-mutation"')
  if (jsonStart > 0) candidates.unshift(trimmed.slice(jsonStart))
  const unwrapped = unwrapAssistantText(trimmed)
  if (unwrapped && unwrapped !== trimmed) candidates.push(unwrapped)

  for (const candidate of candidates) {
    try {
      const parsed = JSON.parse(candidate)
      const structured = extractStructuredStatementsFromObject(parsed)
      if (structured.length > 0) return structured
    } catch {
      // Not raw JSON; try next candidate
    }
  }

  return extractMarkdownTables(unwrapped || trimmed)
}

function isTableRowLine(line: string): boolean {
  return line.includes("|") && !line.startsWith("```")
}

function isSeparatorLine(line: string): boolean {
  if (!line.includes("|") || !line.includes("-")) return false
  const cells = splitMarkdownRow(line)
  return cells.length > 0 && cells.every((c) => /^:?-{2,}:?$/.test(c.trim()))
}

function splitMarkdownRow(line: string): string[] {
  let inner = line.trim()
  if (inner.startsWith("|")) inner = inner.slice(1)
  // Strip trailing pipe only when it is NOT backslash-escaped.
  if (inner.endsWith("|")) {
    let slashCount = 0
    for (let k = inner.length - 2; k >= 0 && inner[k] === "\\"; k--) slashCount++
    if (slashCount % 2 === 0) inner = inner.slice(0, -1)
  }
  const cells: string[] = []
  let current = ""
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i]
    if (ch === "\\" && i + 1 < inner.length && (inner[i + 1] === "|" || inner[i + 1] === "\\")) {
      current += inner[i + 1]
      i++
      continue
    }
    if (ch === "|") {
      cells.push(current.trim())
      current = ""
      continue
    }
    current += ch
  }
  cells.push(current.trim())
  return cells
}

function escapeXml(value: string): string {
  return value
    .replace(INVALID_XML_CHARS, "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&apos;")
}

function sanitizeSheetName(name: string, index: number, used: Set<string>): string {
  const cleaned = (name || `Sheet${index + 1}`).replace(/[\\/?*[\]:]/g, "_").trim().slice(0, 31) || `Sheet${index + 1}`
  if (!used.has(cleaned)) {
    used.add(cleaned)
    return cleaned
  }
  const suffix = `_${index + 1}`
  const candidate = `${cleaned.slice(0, Math.max(1, 31 - suffix.length))}${suffix}`
  used.add(candidate)
  return candidate
}

function columnRef(zeroBased: number): string {
  let n = zeroBased + 1
  let out = ""
  while (n > 0) {
    const rem = (n - 1) % 26
    out = String.fromCharCode(65 + rem) + out
    n = Math.floor((n - 1) / 26)
  }
  return out
}

function safeCellText(raw: string | number | boolean | null | undefined): string {
  if (raw === null || raw === undefined) return ""
  const text = typeof raw === "boolean" ? (raw ? "true" : "false") : String(raw)
  return FORMULA_PREFIX.test(text) ? `'${text}` : text
}

function estimateWidth(values: string[]): number {
  let max = 10
  for (const v of values) {
    let width = 0
    for (const ch of v) {
      width += ch.charCodeAt(0) > 127 ? 2 : 1
    }
    if (width + 3 > max) max = width + 3
  }
  return Math.min(max, 60)
}

function buildWorksheetXml(sheet: ExportableTable): string {
  const colsXml = sheet.columns
    .map((header, i) => {
      const colValues = [header, ...sheet.rows.slice(0, 200).map((r) => r[i] ?? "")]
      const w = estimateWidth(colValues)
      return `<col min="${i + 1}" max="${i + 1}" width="${w}" customWidth="1"/>`
    })
    .join("")

  const buildCell = (colIdx: number, rowNum: number, value: ExportCellValue | undefined, styleIdx: number, isHeader = false) => {
    const ref = `${columnRef(colIdx)}${rowNum}`
    if (!isHeader && value === null) {
      // Truly empty OOXML cell distinguishes SQL NULL from empty string "" and literal "NULL".
      return `<c r="${ref}" s="${styleIdx}"/>`
    }
    const escaped = escapeXml(safeCellText(value ?? ""))
    return `<c r="${ref}" t="inlineStr" s="${styleIdx}"><is><t xml:space="preserve">${escaped}</t></is></c>`
  }

  const headerCells = sheet.columns.map((h, c) => buildCell(c, 1, h, 1, true)).join("")
  const rowsXml = [
    `<row r="1">${headerCells}</row>`,
    ...sheet.rows.map((row, rIdx) => {
      const rowNum = rIdx + 2
      const typedRow = sheet.values?.[rIdx]
      const cells = sheet.columns
        .map((_, c) => buildCell(c, rowNum, typedRow ? typedRow[c] : (row[c] ?? ""), 0))
        .join("")
      return `<row r="${rowNum}">${cells}</row>`
    }),
  ].join("")

  return [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">',
    '<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>',
    colsXml ? `<cols>${colsXml}</cols>` : "",
    `<sheetData>${rowsXml}</sheetData>`,
    "</worksheet>",
  ].join("")
}

export async function buildXlsxBytes(sheets: readonly ExportableTable[]): Promise<Uint8Array> {
  if (sheets.length === 0) throw new Error("没有可导出的表格数据")

  const usedNames = new Set<string>()
  const normalized = sheets.map((s, i) => ({
    ...s,
    name: sanitizeSheetName(s.name, i, usedNames),
  }))

  const writer = new Uint8ArrayWriter()
  const zip = new ZipWriter(writer)

  const contentTypeOverrides = normalized
    .map(
      (_, i) =>
        `<Override PartName="/xl/worksheets/sheet${i + 1}.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`,
    )
    .join("")
  const contentTypesXml = [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">',
    '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>',
    '<Default Extension="xml" ContentType="application/xml"/>',
    '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>',
    '<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>',
    contentTypeOverrides,
    "</Types>",
  ].join("")

  const rootRelsXml = [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">',
    '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>',
    "</Relationships>",
  ].join("")

  const sheetTags = normalized
    .map((s, i) => `<sheet name="${escapeXml(s.name)}" sheetId="${i + 1}" r:id="rId${i + 1}"/>`)
    .join("")
  const workbookXml = [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">',
    `<sheets>${sheetTags}</sheets>`,
    "</workbook>",
  ].join("")

  const wbRels = [
    ...normalized.map(
      (_, i) =>
        `<Relationship Id="rId${i + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet${i + 1}.xml"/>`,
    ),
    `<Relationship Id="rId${normalized.length + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`,
  ].join("")
  const workbookRelsXml = [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">',
    wbRels,
    "</Relationships>",
  ].join("")

  const stylesXml = [
    '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
    '<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">',
    '<fonts count="2">',
    '<font><sz val="11"/><name val="Calibri"/></font>',
    '<font><b/><sz val="11"/><name val="Calibri"/></font>',
    "</fonts>",
    '<fills count="3">',
    '<fill><patternFill patternType="none"/></fill>',
    '<fill><patternFill patternType="gray125"/></fill>',
    '<fill><patternFill patternType="solid"><fgColor rgb="FFF1F5F9"/></patternFill></fill>',
    "</fills>",
    '<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>',
    '<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>',
    '<cellXfs count="2">',
    '<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>',
    '<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1"/>',
    "</cellXfs>",
    "</styleSheet>",
  ].join("")

  await zip.add("[Content_Types].xml", new TextReader(contentTypesXml))
  await zip.add("_rels/.rels", new TextReader(rootRelsXml))
  await zip.add("xl/workbook.xml", new TextReader(workbookXml))
  await zip.add("xl/_rels/workbook.xml.rels", new TextReader(workbookRelsXml))
  await zip.add("xl/styles.xml", new TextReader(stylesXml))

  for (let i = 0; i < normalized.length; i++) {
    await zip.add(`xl/worksheets/sheet${i + 1}.xml`, new TextReader(buildWorksheetXml(normalized[i])))
  }

  await zip.close()
  return writer.getData()
}

export async function downloadXlsx(filename: string, sheets: readonly ExportableTable[]): Promise<void> {
  const safeName = filename.trim().endsWith(".xlsx") ? filename.trim() : `${filename.trim() || "export"}.xlsx`
  const bytes = await buildXlsxBytes(sheets)
  const buffer = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer
  const blob = new Blob([buffer], {
    type: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  })
  const url = URL.createObjectURL(blob)
  const link = document.createElement("a")
  link.href = url
  link.download = safeName
  link.style.display = "none"
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function buildTableCsv(table: ExportableTable): string {
  const csvStringCell = (raw: string, forceQuote = false) => {
    const normalized = raw.replace(/\r\n/g, "\n").replace(/\r/g, "\n")
    const guarded = FORMULA_PREFIX.test(normalized) ? `'${normalized}` : normalized
    return forceQuote || /[",\n]/.test(guarded) ? `"${guarded.replace(/"/g, '""')}"` : guarded
  }
  const csvTypedCell = (raw: ExportCellValue | undefined, fallbackText: string): string => {
    if (raw === null) return "" // Unquoted empty = SQL NULL
    if (raw === undefined) return csvStringCell(fallbackText)
    const str = typeof raw === "boolean" ? (raw ? "true" : "false") : String(raw)
    // Explicitly quote empty string "" and literal "NULL" when typed values exist so
    // SQL NULL (empty unquoted), empty string (""), and literal "NULL" remain distinct on round-trip.
    return csvStringCell(str, str === "" || str.toUpperCase() === "NULL")
  }
  const lines = [
    table.columns.map((c) => csvStringCell(c)).join(","),
    ...table.rows.map((row, rIdx) => {
      const typedRow = table.values?.[rIdx]
      return table.columns
        .map((_, idx) => (typedRow ? csvTypedCell(typedRow[idx], row[idx] ?? "") : csvStringCell(row[idx] ?? "")))
        .join(",")
    }),
  ]
  return `\uFEFF${lines.join("\r\n")}\r\n`
}

export function downloadTableCsv(filename: string, table: ExportableTable): void {
  const safeName = filename.trim().endsWith(".csv") ? filename.trim() : `${filename.trim() || "export"}.csv`
  const blob = new Blob([buildTableCsv(table)], { type: "text/csv;charset=utf-8;" })
  const url = URL.createObjectURL(blob)
  const link = document.createElement("a")
  link.href = url
  link.download = safeName
  link.style.display = "none"
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
