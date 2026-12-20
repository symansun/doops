export interface CsvColumn<T> {
  header: string
  value: (row: T) => string | number | boolean | null | undefined
}

const FORMULA_PREFIX = /^[=+\-@\t\r]/

export function csvCell(raw: string | number | boolean | null | undefined): string {
  if (raw === null || raw === undefined) return ""
  let text = typeof raw === "boolean" ? (raw ? "true" : "false") : String(raw)
  text = text.replace(/\r\n/g, "\n").replace(/\r/g, "\n")
  if (FORMULA_PREFIX.test(text)) {
    text = `'${text}`
  }
  if (/[",\n]/.test(text)) {
    return `"${text.replace(/"/g, '""')}"`
  }
  return text
}

export function buildCsvContent<T>(rows: readonly T[], columns: readonly CsvColumn<T>[]): string {
  const lines: string[] = [columns.map((col) => csvCell(col.header)).join(",")]
  for (const row of rows) {
    lines.push(columns.map((col) => csvCell(col.value(row))).join(","))
  }
  return `\uFEFF${lines.join("\r\n")}\r\n`
}

export function downloadCsv<T>(filename: string, rows: readonly T[], columns: readonly CsvColumn<T>[]): void {
  const safeName = filename.trim().endsWith(".csv") ? filename.trim() : `${filename.trim() || "export"}.csv`
  const content = buildCsvContent(rows, columns)
  const blob = new Blob([content], { type: "text/csv;charset=utf-8;" })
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
