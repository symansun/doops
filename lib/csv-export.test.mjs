import assert from "node:assert/strict"
import test from "node:test"
import { buildCsvContent, csvCell } from "./csv-export.ts"

test("csvCell escapes quotes, commas, newlines, and neutralizes spreadsheet formulas", () => {
  assert.equal(csvCell(null), "")
  assert.equal(csvCell(undefined), "")
  assert.equal(csvCell(42), "42")
  assert.equal(csvCell(true), "true")
  assert.equal(csvCell("plain"), "plain")
  assert.equal(csvCell('a,"b"\nc'), '"a,""b""\nc"')
  assert.equal(csvCell("=CMD|' /C calc'!A0"), "'=CMD|' /C calc'!A0")
  assert.equal(csvCell("+1+2"), "'+1+2")
  assert.equal(csvCell("-1+2"), "'-1+2")
  assert.equal(csvCell("@SUM(A1)"), "'@SUM(A1)")
})

test("buildCsvContent emits UTF-8 BOM, CRLF lines, and header plus rows", () => {
  const rows = [
    { name: "核心交换机", ip: "10.0.0.1", note: "line1\nline2" },
    { name: "=evil", ip: "10.0.0.2", note: null },
  ]
  const out = buildCsvContent(rows, [
    { header: "名称", value: (r) => r.name },
    { header: "IP", value: (r) => r.ip },
    { header: "备注", value: (r) => r.note },
  ])
  assert.ok(out.startsWith("\uFEFF名称,IP,备注\r\n"))
  assert.ok(out.includes('核心交换机,10.0.0.1,"line1\nline2"\r\n'))
  assert.ok(out.includes("'=evil,10.0.0.2,\r\n"))
})
