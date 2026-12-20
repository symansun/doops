import assert from "node:assert/strict"
import test from "node:test"
import { Uint8ArrayReader, TextWriter, ZipReader } from "@zip.js/zip.js"
import {
  buildTableCsv,
  buildXlsxBytes,
  extractMarkdownTables,
  extractTablesFromAgentText,
  unwrapAssistantText,
} from "./database-export.ts"

test("unwrapAssistantText extracts summary from verified-mutation envelope", () => {
  const raw =
    'prefix {"kind":"doops.verified-mutation","mutations":[],"outcome":"failed","summary":"| 编号 | 姓名 |\\n|---|---|\\n| 1 | 张三 |","verified":false}'
  assert.equal(unwrapAssistantText(raw), "| 编号 | 姓名 |\n|---|---|\n| 1 | 张三 |")
})

test("extractMarkdownTables parses multiple Chinese markdown tables", () => {
  const reply = [
    "第 3 步查询结果：",
    "| 编号 | 姓名 | 状态 |",
    "|---|---|---|",
    "| 1 | 张三 | 报到 |",
    "",
    "第 4 步修改后：",
    "| 编号 | 姓名 | 状态 |",
    "|---|---|---|",
    "| 1 | 张三 | 结业 |",
  ].join("\n")
  const tables = extractMarkdownTables(reply)
  assert.equal(tables.length, 2)
  assert.deepEqual(tables[0].columns, ["编号", "姓名", "状态"])
  assert.deepEqual(tables[0].rows, [["1", "张三", "报到"]])
  assert.deepEqual(tables[1].rows, [["1", "张三", "结业"]])
})

test("extractTablesFromAgentText supports structured DoSql JSON", () => {
  const json = JSON.stringify({
    result: {
      statements: [
        { columns: ["id", "name"], rows: [[1, "alice"], [2, "bob"]] },
      ],
    },
  })
  const tables = extractTablesFromAgentText(json)
  assert.equal(tables.length, 1)
  assert.deepEqual(tables[0].columns, ["id", "name"])
  assert.deepEqual(tables[0].rows, [["1", "alice"], ["2", "bob"]])
})

test("buildXlsxBytes produces valid OOXML workbook with formula safety and Chinese UTF-8", async () => {
  const bytes = await buildXlsxBytes([
    {
      name: "学员名单:测试",
      columns: ["编号", "姓名", "备注"],
      rows: [["1", "张三", "=HYPERLINK(\"http://evil\")"]],
    },
  ])
  assert.ok(bytes.byteLength > 200)
  const zip = new ZipReader(new Uint8ArrayReader(bytes))
  const entries = await zip.getEntries()
  const names = entries.map((e) => e.filename)
  assert.ok(names.includes("[Content_Types].xml"))
  assert.ok(names.includes("xl/workbook.xml"))
  assert.ok(names.includes("xl/worksheets/sheet1.xml"))
  assert.ok(names.includes("xl/styles.xml"))
  const sheetEntry = entries.find((e) => e.filename === "xl/worksheets/sheet1.xml")
  const sheetXml = await sheetEntry.getData(new TextWriter())
  await zip.close()
  assert.ok(sheetXml.includes("张三"))
  assert.ok(sheetXml.includes("&apos;=HYPERLINK") || sheetXml.includes("'=HYPERLINK"))
  assert.ok(sheetXml.includes('state="frozen"'))
})

test("EXP-01: escaped pipe in Markdown cell stays intact and structured JSON takes precedence", () => {
  const md = [
    "| 编号 | 备注 | 分数 |",
    "| --- | --- | --- |",
    "| 00001 | A\\|B | 98 |",
  ].join("\n")
  const tables = extractMarkdownTables(md)
  assert.equal(tables.length, 1)
  assert.deepEqual(tables[0].rows, [["00001", "A|B", "98"]])
  const csv = buildTableCsv(tables[0])
  assert.ok(csv.includes("00001,A|B,98"))

  // Structured DoSql data inside verified-mutation envelope is preferred over Markdown summary.
  const envelope = JSON.stringify({
    kind: "doops.verified-mutation",
    summary: "| 编号 | 备注 | 分数 |\n|---|---|---|\n| 00001 | truncated | 0 |",
    mutations: [{
      result: {
        content: [{
          text: JSON.stringify({
            result: {
              statements: [{
                columns: ["编号", "备注", "分数"],
                rows: [["00001", "A|B", "98"]],
                values: [["00001", "A|B", 98]],
              }],
            },
          }),
        }],
      },
    }],
  })
  const extracted = extractTablesFromAgentText(envelope)
  assert.equal(extracted.length, 1)
  assert.equal(extracted[0].source, "structured")
  assert.deepEqual(extracted[0].rows, [["00001", "A|B", "98"]])
})

test("DAT-03: XLSX and CSV exports preserve distinction between SQL NULL, empty string, and literal NULL", async () => {
  const table = {
    name: "空值测试",
    columns: ["id", "val"],
    rows: [["1", "NULL"], ["2", ""], ["3", "NULL"]],
    values: [[1, null], [2, ""], [3, "NULL"]],
  }
  const csv = buildTableCsv(table)
  const lines = csv.replace(/^\uFEFF/, "").trim().split("\r\n")
  assert.equal(lines[1], "1,")         // SQL NULL -> unquoted empty
  assert.equal(lines[2], '2,""')       // empty string -> quoted empty ""
  assert.equal(lines[3], '3,"NULL"')   // literal "NULL" -> quoted "NULL"

  const bytes = await buildXlsxBytes([table])
  const zip = new ZipReader(new Uint8ArrayReader(bytes))
  const entries = await zip.getEntries()
  const sheetXml = await entries.find((e) => e.filename === "xl/worksheets/sheet1.xml").getData(new TextWriter())
  await zip.close()
  assert.ok(sheetXml.includes('<c r="B2" s="0"/>'))
  assert.ok(sheetXml.includes('<c r="B3" t="inlineStr" s="0"><is><t xml:space="preserve"></t></is></c>'))
  assert.ok(sheetXml.includes('<c r="B4" t="inlineStr" s="0"><is><t xml:space="preserve">NULL</t></is></c>'))
})
