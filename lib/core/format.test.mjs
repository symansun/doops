import assert from "node:assert/strict"
import test from "node:test"
import { buildCsvContent, csvCell, formatDate, formatDateTime, formatMiB, formatNumber } from "./format.ts"

// 这些断言锁住"全站只有一处时间格式"的契约：区域、24 小时制、单位声明和兜底文本。
// 改动前 15 个文件各写一份 toLocaleString，区域和单位都不一致（有的把秒当毫秒，有的没有 1000 换算）。

const zh = (date) => date.toLocaleString("zh-CN", { hour12: false })

test("Given an ISO string, When formatted, Then it uses the shared zh-CN 24-hour form", () => {
  const iso = "2026-11-21T08:30:00Z"
  assert.equal(formatDateTime(iso), zh(new Date(iso)))
  assert.doesNotMatch(formatDateTime(iso), /上午|下午/)
})

test("Given unix seconds, When the caller declares unit s, Then the value is not read as milliseconds", () => {
  const seconds = 1_763_712_600
  assert.equal(formatDateTime(seconds, { unit: "s" }), zh(new Date(seconds * 1000)))
  assert.notEqual(formatDateTime(seconds, { unit: "s" }), formatDateTime(seconds, { unit: "ms" }))
})

test("Given unparsable or missing values, Then the raw string or the fallback is shown, never Invalid Date", () => {
  assert.equal(formatDateTime(null), "—")
  assert.equal(formatDateTime(undefined), "—")
  assert.equal(formatDateTime(""), "—")
  assert.equal(formatDateTime("not-a-date"), "not-a-date")
  assert.equal(formatDateTime(null, { fallback: "-" }), "-")
  assert.doesNotMatch(formatDateTime("not-a-date"), /Invalid Date|NaN/)
})

test("Given an explicit timeZone, Then the same instant renders in that zone", () => {
  const iso = "2026-11-21T00:30:00Z"
  const shanghai = formatDateTime(iso, { timeZone: "Asia/Shanghai" })
  const utc = formatDateTime(iso, { timeZone: "UTC" })
  assert.notEqual(shanghai, utc)
  assert.equal(utc, new Date(iso).toLocaleString("zh-CN", { hour12: false, timeZone: "UTC" }))
})

test("Given an ISO string with a wrong unit hint, Then the string is still parsed as a date", () => {
  // fetchedAt 这类字段是 ISO 字符串；即使调用方多写了 unit，也不能把它当成数字时间戳。
  const iso = "2026-11-21T08:30:00Z"
  assert.equal(formatDateTime(iso, { unit: "ms" }), formatDateTime(iso))
})

test("Given dates only, Then the date part has no clock time", () => {
  assert.doesNotMatch(formatDate("2026-11-21T08:30:00Z"), /:/)
  assert.equal(formatDate(null), "—")
})

test("Given non-finite numbers, Then formatting falls back instead of printing NaN", () => {
  assert.equal(formatNumber(1234.5), "1,234.5")
  assert.equal(formatNumber(3.14159, { digits: 2 }), "3.14")
  assert.equal(formatNumber(Number.NaN), "—")
  assert.equal(formatNumber(null), "—")
  assert.equal(formatMiB(1048576), "1")
  assert.equal(formatMiB(1572864), "1.5")
  assert.equal(formatMiB(undefined), "—")
})

// Consolidated from lib/csv-export.test.mjs
{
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
}
