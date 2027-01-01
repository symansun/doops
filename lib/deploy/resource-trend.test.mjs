import assert from "node:assert/strict"
import test from "node:test"
import { deploymentTrend } from "./resource-trend.ts"

const now = Date.now(), minute = 60_000, day = 86_400_000
const target = { cluster: "campus", instance: "node0", status: "online" }
const signal = new AbortController().signal
const point = (minutes, value) => ({ at_ms: now - minutes * minute, value })
const row = (key, ...points) => ({ key, unit: "%", points, point_count: points.length })
const response = (series, overrides) => ({
  cluster: target.cluster, instance: target.instance, skill: "inspect-k8s-cluster",
  range: "24h", source: "direct", from_ms: now - day, to_ms: now, series, ...overrides,
})
const read = (runtime = "helm") => deploymentTrend({}, target, runtime, signal)

test("reads just the chosen cluster's 24h series, using actual utilization and worst node disk", async t => {
  const data = response([
    row("node_cpu_pct", point(1, 36.1), point(2, 63), point(3, 16)),
    row("node_mem_pct", point(20, 80), point(15, 57)),
    row("node_disk_max_pct", point(2, 90), point(1, 90)),
    row("disk_percent", point(1, 9)), row("cpu_percent", point(1, 99)),
  ])
  const request = t.mock.method(globalThis, "fetch", async () => Response.json(data))
  const result = await read()
  assert.deepEqual(request.mock.calls.map(c => c.arguments), [[
    "/api/monitor/metrics?skill=inspect-k8s-cluster&target=campus%2Fnode0&range=24h&source=direct", { cache: "no-store", signal },
  ]])
  assert.match(result.lines[0], /集群.*非 requests.*节点最高/)
  assert.deepEqual(result.lines.slice(1), ["CPU 最新 36.1%，24 小时峰值 63%", "内存最新 57%，24 小时峰值 80%", "磁盘最新 90%，24 小时峰值 90%"])
  assert.deepEqual(result.gaps, [])
  assert.deepEqual(result.warnings, ["内存峰值偏高，建议先核对可用内存和应用需求。", "磁盘使用率高，建议先确认拉取镜像和回滚所需空间。"])
})

test("Compose uses host percentages, including critical current memory and zero CPU", async t => {
  const data = response([
    row("cpu_percent", point(2, 79.9), point(1, 0)),
    row("memory_percent", point(2, 96), point(1, 93)),
    row("disk_percent", point(2, 20), point(1, 35)),
  ], { skill: "inspect-host" })
  const request = t.mock.method(globalThis, "fetch", async () => Response.json(data))
  const result = await read("compose")
  assert.equal(request.mock.calls[0].arguments[0], "/api/monitor/metrics?skill=inspect-host&target=campus%2Fnode0&range=24h&source=direct")
  assert.deepEqual(result.lines.slice(1), ["CPU 最新 0%，24 小时峰值 79.9%", "内存最新 93%，24 小时峰值 96%", "磁盘最新 35%，24 小时峰值 35%"])
  assert.deepEqual(result.warnings, ["内存使用率高，建议先核对可用内存和应用需求。"])
  assert.deepEqual(result.gaps, [])
})

test("stale, invalid and bucketed data cannot masquerade as current readings", async t => {
  const data = response([
    row("node_cpu_pct", point(30, 101), point(16, 83)),
    { ...row("node_mem_pct", point(1, 70), point(2, 89)), downsampled: true, point_count: 4 },
    row("node_disk_max_pct", point(1, 99.9), point(0, null), point(-1, 100), point(1441, 100), point(0, 110), { ...point(0, 100), status: "error" }),
  ])
  t.mock.method(globalThis, "fetch", async () => Response.json(data))
  const result = await read()
  assert.doesNotMatch(result.lines.join(), /最新/)
  assert.match(result.lines.join(), /CPU 最近有效样本 83%，24 小时峰值 101%.*内存最近保留样本 70%.*磁盘最近有效样本 99.9%，24 小时峰值 99.9%/)
  assert.match(result.gaps.join(), /CPU 样本已超过 15 分钟.*内存已抽样.*磁盘已排除无效样本.*磁盘仅有一个样本/)
  assert.match(result.warnings.join(), /CPU 峰值高.*内存峰值偏高.*磁盘峰值高/)
})

test("rejects mismatched targets, skills, stale windows, absent data, incorrect units and duplicate series", async t => {
  const cpu = row("node_cpu_pct", point(1, 42))
  let data
  t.mock.method(globalThis, "fetch", async () => Response.json(data))
  for (const override of [{ cluster: "other" }, { instance: "node1" }, { skill: "inspect-host" }, { range: "7d" },
    { from_ms: now - 1 }, { from_ms: now - 2 * day, to_ms: now - day }, { series: null }]) {
    data = response([cpu], override)
    const result = await read()
    assert.deepEqual(result.lines, [])
    assert.match(result.gaps.join(), /时间窗/)
  }
  data = response([cpu], { source: undefined })
  assert.match((await read()).gaps.join(), /未确认巡检来源/)
  data = response([])
  assert.deepEqual(await read(), { lines: [], warnings: [], gaps: ["近 24 小时没有资源巡检数据，请检查巡检任务。"] })
  data = response([cpu, cpu, { ...row("node_mem_pct", point(1, 99)), unit: "B" }, row("disk_percent", point(1, 90))])
  const result = await read()
  assert.match(result.gaps.join(), /CPU.*内存.*磁盘/)
  assert.deepEqual(result.lines, [])
  assert.deepEqual(result.warnings, [])
})

test("reports permission and transport failures without exposing server content, honors cancellation", async t => {
  const request = t.mock.method(globalThis, "fetch", async () => Response.json({ message: "无权查看该目标的指标时序" }, { status: 403 }))
  assert.deepEqual((await read()).gaps, ["无权查看资源趋势，请确认目标监控权限。"])
  request.mock.mockImplementation(async () => Response.json({ message: "private_details" }, { status: 503 }))
  assert.deepEqual((await read()).gaps, ["无法读取资源趋势，请检查巡检服务和网络。"])
  assert.match((await deploymentTrend({ demo: true }, target, "helm", signal)).gaps.join(), /演示/)
  assert.match((await deploymentTrend({}, { ...target, status: "offline" }, "helm", signal)).gaps.join(), /在线目标/)
  await assert.rejects(deploymentTrend({}, target, "helm", AbortSignal.abort()), { name: "AbortError" })
  assert.equal(request.mock.callCount(), 2)
  const controller = new AbortController()
  request.mock.mockImplementation(async () => { controller.abort(); return Response.json(response([])) })
  await assert.rejects(deploymentTrend({}, target, "helm", controller.signal), { name: "AbortError" })
})
