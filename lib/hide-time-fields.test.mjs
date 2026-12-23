import assert from "node:assert/strict"
import test from "node:test"
import {
  isChartTimeTickText,
  isPureTimeColumnHeader,
  isPureTimeValueText,
  isTimeFieldLabel,
  stripInlineTimeText,
  stripTimeHeaderPart,
} from "./hide-time-fields.ts"

test("isPureTimeColumnHeader detects Chinese and English time headers without false positives", () => {
  for (const h of [
    "时间",
    "创建时间",
    "更新时间",
    "修改时间",
    "最后心跳",
    "最近使用",
    "过期时间",
    "执行时间",
    "启动时间",
    "核验时间",
    "基准执行时间",
    "宿主采集时间",
    "最近执行",
    "Created At",
    "Last Seen",
    "Timestamp",
  ]) {
    assert.equal(isPureTimeColumnHeader(h), true, `expected time header: ${h}`)
  }
  for (const nonTime of ["状态", "名称", "耗时", "在线状态", "扫描范围", "PID", "内存已用 / 总量（MiB）"]) {
    assert.equal(isPureTimeColumnHeader(nonTime), false, `unexpected time header: ${nonTime}`)
  }
})

test("stripTimeHeaderPart removes only time segments from composite table headers", () => {
  assert.equal(stripTimeHeaderPart("操作 ID / 时间"), "操作 ID")
  assert.equal(stripTimeHeaderPart("耗时 / 时间"), "耗时")
  assert.equal(stripTimeHeaderPart("时间 / 耗时"), "耗时")
  assert.equal(stripTimeHeaderPart("执行时间 / 耗时"), "耗时")
  assert.equal(stripTimeHeaderPart("连通与健康 / 采集时间"), "连通与健康")
  assert.equal(stripTimeHeaderPart("状态 / 最近扫描"), "状态")
  assert.equal(stripTimeHeaderPart("体积 / 推送时间"), "体积")
  assert.equal(stripTimeHeaderPart("类型 / 采集方式"), null)
  assert.equal(stripTimeHeaderPart("创建时间"), null)
})

test("isTimeFieldLabel detects key-value time labels", () => {
  assert.equal(isTimeFieldLabel("最近采集："), true)
  assert.equal(isTimeFieldLabel("更新于"), true)
  assert.equal(isTimeFieldLabel("开始"), true)
  assert.equal(isTimeFieldLabel("集群名称"), false)
})

test("isPureTimeValueText matches formatted dates, clocks, and relative times while preserving non-time text", () => {
  for (const val of [
    "2026/12/14 00:36:49",
    "2026-12-14 00:36:49",
    "2026-12-14T16:40:30Z",
    "2026-12-14",
    "2026年12月14日",
    "00:36:49",
    "14:30",
    "刚刚",
    "5 分钟前",
    "2 小时前",
    "3 天前",
    "10 秒前",
    "最近更新：2026/12/14 00:36:49",
    "核验于 2026/12/14 00:36:49",
    "2026/12/14 00:36:49 更新",
    "开始：2026/12/14 00:36:49",
    "· 结束 2026/12/14 00:37:10",
    "已连接 不足 1 小时",
    "已连接 3 小时",
    "已连接 2 天",
    "已连接 2h 15m",
    "最近心跳 刚刚",
    "最近联系 5 分钟前",
    "心跳 12 秒前",
    "运行时长 120h",
    "触发于 2026/12/14 00:36:49",
  ]) {
    assert.equal(isPureTimeValueText(val), true, `expected pure time value: ${val}`)
  }

  for (const nonTime of [
    "1/2",
    "198.51.100.239:3000",
    "v0.3.192",
    "320ms",
    "运行中",
    "doops-web",
    "CPU 25%",
  ]) {
    assert.equal(isPureTimeValueText(nonTime), false, `unexpected pure time value: ${nonTime}`)
  }
})

test("isChartTimeTickText matches SVG chart axis time ticks", () => {
  assert.equal(isChartTimeTickText("14:30"), true)
  assert.equal(isChartTimeTickText("00:36:49"), true)
  assert.equal(isChartTimeTickText("12/14"), true)
  assert.equal(isChartTimeTickText("2026-12-14"), true)
  assert.equal(isChartTimeTickText("100%"), false)
  assert.equal(isChartTimeTickText("512 MiB"), false)
})

test("stripInlineTimeText strips embedded timestamps and cleans orphaned separators", () => {
  assert.equal(
    stripInlineTimeText("最近成功快照 2026/12/14 00:36:49 · 5 个工作负载"),
    "5 个工作负载",
  )
  assert.equal(stripInlineTimeText("v0.3.192 — 2026-12-13"), "v0.3.192")
  assert.equal(
    stripInlineTimeText("开始 2026/12/14 00:36:49 · 结束 2026/12/14 00:37:10"),
    "",
  )
  assert.equal(stripInlineTimeText("5 分钟前 · 正常"), "正常")
  assert.equal(stripInlineTimeText("运行正常 · 3 个节点"), "运行正常 · 3 个节点")
})
