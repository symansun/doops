// Next at 127.0.0.1:49312, DOOPS_CONSOLE_ALLOWED_GATEWAYS including http://127.0.0.1:49313.
// node lib/testing/home-followup-browser.mjs [playwright-core entrypoint] [screenshot directory]
// Real login and WebSocket transport with a loopback-only synthetic Gateway. No model or operational calls.
import assert from "node:assert/strict"
import { createServer } from "node:http"
import { mkdir } from "node:fs/promises"
import { WebSocketServer } from "ws"
import { buildDefaultPluginState } from "../plugins/resolver.ts"
import { resolveCoreTargetInspectionSkillMap } from "../plugins/types.ts"

const { chromium } = await import(process.argv[2] || "playwright-core")
const out = process.argv[3] || "outputs/home-followup"
await mkdir(out, { recursive: true })
const web = "http://127.0.0.1:49312"
const gateway = "http://127.0.0.1:49313"
const targets = ["teaching", "library"].map(instance => ({
  cluster: "campus", instance, key: "campus/" + instance, status: "online", mode: "linux",
}))
const now = Date.now()
const websiteSkill = resolveCoreTargetInspectionSkillMap().apps
let scenario = "school"
let retested = false
const delayedDetail = Promise.withResolvers()
const governance = { silences: [], acks: [], now_ms: now }
const governancePath = "/v1/monitor/alert-governance"
const schoolScope = { alert_key: "run:run-school", cluster: "campus", instance: "teaching" }
const schoolSystem = {
  asset_id: "sys-school", name: "教学选课平台", active: true, revision: 1, deployments: [],
  websites: [{ scheme: "https", domain: "course.example", path: "/mobile", name: "移动选课", cluster: "campus", instance: "teaching" }],
}
const writes = []
const issues = []
const cancelledReads = []
const completedReads = new Set()
const rpc = []
function report(passed = false, name = scenario) {
  const id = passed ? "run-retest" : "run-" + name
  const status = passed ? "pass" : "critical"
  const n = name === "both" ? 2 : 1
  const times = { started_at_ms: now - (passed ? 1200 : 61200), finished_at_ms: now - (passed ? 0 : 60000), duration_ms: 1200 }
  const run = {
    id, status, ...times, schedule_name: passed ? "异常项复检" : "教学系统巡检",
    trigger_kind: passed ? "retest" : "manual", skills: [websiteSkill], total_targets: n, total_assets: n,
    passed_checks: passed ? n : 0, failed_checks: passed ? 0 : n, warning_checks: 0, skipped_checks: 0,
    offline_targets: 0, metrics_written: n, summary: passed ? "移动入口复检返回 12 门课程" : "移动列表检查未通过",
  }
  const items = targets.slice(0, n).map(({cluster, instance}, i) => ({
    id: i + 1, run_id: id, cluster, instance, ...times, status,
    asset_id: i ? "books" : "courses", asset_name: i ? "图书检索" : "教学选课",
    asset_kind: "app", strategy: websiteSkill, collector_method: "app_probe", metrics: {},
    checks: [{ id: i ? "catalog" : "mobile", category: "app", name: i ? "馆藏列表" : "移动入口",
      status, detail: i ? "馆藏应为 37 本" : passed ? "已读回 12 门课程" : "列表返回 0 门，预期 12 门" }],
  }))
  if (name === "school" && !passed) {
    items[0].artifact_json = { endpoints: [{ url: "https://course.example/mobile", status: "critical", status_code: 503 }] }
  }
  if (name === "mismatch") items[0].run_id = "run-unrelated"
  if (name === "unavailable") items[0].instance = "retired"
  return { run, items }
}

const server = createServer(async (req, res) => {
  const send = (body, status = 200) => { res.writeHead(status, { "Content-Type": "application/json" }); res.end(JSON.stringify(body)) }
  const path = new URL(req.url, gateway).pathname
  if (path === "/v1/auth/login") return send({ token: "home-browser-synthetic" })
  if (req.headers.authorization !== "Bearer home-browser-synthetic") return send({}, 401)
  if (req.method !== "GET") {
    let raw = ""
    for await (const chunk of req) raw += chunk
    writes.push({ method: req.method, path, body: JSON.parse(raw || "{}") })
    if (path === governancePath) {
      const { action, alert_key, cluster, instance, note, duration_minutes } = writes.at(-1).body
      if (alert_key !== "run:run-school" || cluster !== "campus" || instance !== "teaching") return send({}, 403)
      if (action === "ack_alert") {
        governance.acks = [{ alert_key, cluster, instance, note, acked_by: "tester", acked_at_ms: now, expires_at_ms: now + duration_minutes * 60000 }]
      } else if (action === "unack_alert") governance.acks = []
      else return send({}, 400)
      return send({ snapshot: governance })
    }
    if (path !== "/v1/monitor/runs" || writes.at(-1).body.retest_run_id !== "run-school") return send({}, 400)
    retested = true
    return send(report(true))
  }
  const threshold = scenario === "threshold"
  const runs = threshold ? [] : retested ? [report(true).run, report().run] : [report().run]
  switch (path) {
    case "/v1/auth/me": return send({ user_id: "user", username: "tester", is_admin: false, token_id: "browser", issued_at: new Date(now).toISOString() })
    case "/v1/assets/workspace": case "/v1/targets": return send({ targets })
    case "/v1/assets/catalog": return send({ records: [] })
    case "/v1/assets/systems": return send({ systems: [schoolSystem] })
    case "/v1/audit": return send({ events: [], total: 0 })
    case "/v1/monitor/runs": return send({ runs })
    case "/v1/monitor/runs/run-school": return send(report(false, "school"))
    case "/v1/monitor/runs/run-both": return send(report(false, "both"))
    case "/v1/monitor/runs/run-unavailable": return send(report(false, "unavailable"))
    case "/v1/monitor/runs/run-mismatch": await delayedDetail.promise; return send(report(false, "mismatch"))
    case "/v1/monitor/runs/run-retest": return retested ? send(report(true)) : send({}, 404)
    case "/v1/monitor/schedules": return send({ schedules: [], defaults: {} })
    case "/v1/monitor/overview": return send({
      scope: "self", range: "24h", from_ms: now - 86400000, to_ms: now,
      summary: { online_agents: targets.length, offline_agents: 0, total_runs: runs.length,
        total_assets: targets.length, covered_assets: report().items.length, critical_assets: retested ? 0 : report().items.length },
      by_kind: {}, recent_runs: runs, resources: [], top_cpu: [], top_memory: [], top_disk: [], trends: [], threshold_alerts: threshold
        ? [{ cluster: "campus", instance: "teaching", metric: "cpu_percent", threshold: 80, opened_ms: now }] : [],
    })
    case governancePath: return send(governance)
    case "/v1/plugins": return send(buildDefaultPluginState({ isAdmin: false, configured: true }))
    case "/v1/skills": return send({ skills: [] })
    case "/v1/background-tasks": return send({ tasks: [] })
    default: issues.push("unexpected GET " + path); return send({}, 404)
  }
})

const ws = new WebSocketServer({ server, path: "/v1/rpc" })
ws.on("connection", (socket, req) => {
  const params = new URL(req.url, gateway).searchParams
  if (req.headers.authorization !== "Bearer home-browser-synthetic") return socket.close()
  socket.on("message", raw => {
    const msg = JSON.parse(String(raw))
    const result = body => socket.send(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: body }))
    if (msg.method === "initialize") return result({ capabilities: {} })
    const { mode, session_id } = msg.params.arguments
    const target = params.get("cluster") + "/" + params.get("instance")
    rpc.push({ mode, target, session_id })
    const payload = {
      metadata: { status: "connected", event_formats: ["acp"], event_schema: "doops.sh/acp-events/v1", model: "synthetic/readonly", history_schema: "doops.sh/agent-history/v1" },
      history: { schema: "doops.sh/agent-history/v1", messages: [] },
      sessions: { schema: "doops.sh/agent-sessions/v1", sessions: [] },
    }
    if (msg.params.name !== "doops_agent_prompt" || !Object.hasOwn(payload, mode)) {
      issues.push("unexpected RPC " + msg.params.name + " " + mode)
      return result({ isError: true, content: [{type:"text",text:"No execution allowed in this scenario"}] })
    }
    result({ content: [{ type: "text", text: JSON.stringify(payload[mode]) }] })
  })
})
await new Promise(resolve => server.listen(49313, "127.0.0.1", resolve))
const browser = await chromium.launch({ channel: "chrome", headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
page.setDefaultTimeout(12000)
await page.route("**/*", route => {
  const url = new URL(route.request().url())
  if (url.origin === web) return route.continue()
  issues.push("unexpected request " + url.origin)
  return route.abort()
})
page.on("pageerror", e => issues.push(e.stack?.slice(0, 1300) || e.message))
page.on("console", msg => { if (["warning","error"].includes(msg.type())) issues.push(msg.text().slice(0, 500)) })
page.on("response", res => { if (res.status() >= 400) issues.push([new URL(res.url()).pathname, res.status()]) })
// StrictMode unmounts and refetches in development. Every cancelled GET must have a completed read of the same URL.
page.on("requestfinished", async req => {
  if (req.method() === "GET" && (await req.response())?.ok()) completedReads.add(req.url())
})
page.on("requestfailed", req => {
  if (req.method() === "GET" && req.failure()?.errorText === "net::ERR_ABORTED" && req.url().startsWith(web + "/api/")) {
    cancelledReads.push(req.url())
  } else issues.push([new URL(req.url()).pathname, req.failure()?.errorText])
})
const button = (name, scope = page) => scope.getByRole("button", { name, exact: true })
const attention = page.getByRole("region", { name: "待处理异常" })
const shot = async name => {
  await page.screenshot({ path: out + "/" + name + ".png", animations: "disabled" })
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, name + " overflow")
}
async function checkDraft(id, target, detail) {
  await button(id ? "返回执行报告 #" + id : "返回首页").waitFor()
  await page.waitForFunction(phrase => [...document.querySelectorAll("textarea, [contenteditable=true]")].some(el =>
    (el.value || el.textContent).includes(phrase)), detail)
  const text = await page.locator("textarea:visible, [contenteditable=true]:visible").evaluateAll(nodes =>
    nodes.map(el => el.value || el.textContent).join("\n"))
  const expected = id ? "执行报告 #" + id : "告警编号：threshold:" + target + ":cpu_percent"
  for (const field of [expected, target, detail, "观测时间", "只读排查"]) assert.ok(text.includes(field), "missing draft field " + field)
  if (id === "run-both") assert.doesNotMatch(text, /campus\/teaching|移动入口|预期 12 门/)
  if (!id) assert.doesNotMatch(text, /执行报告|预期 12 门|馆藏/)
  const opened = () => rpc.some(call => call.target === target && call.mode === "history" &&
    (id ? call.session_id === "run-ai-" + id : call.session_id.startsWith("console-")))
  for (let i = 0; i < 100 && !opened(); i++) await new Promise(resolve => setTimeout(resolve, 50))
  assert.ok(opened(), "wrong agent or AI session for report " + id)
}
try {
  await page.addInitScript(() => localStorage.setItem("doops.onboarded", "1"))
  await page.goto(web + "/console", { timeout: 60000 })
  await page.getByLabel("服务地址").fill(gateway)
  await page.getByLabel("用户名").fill("tester")
  await page.getByLabel("密码", { exact: true }).fill("synthetic-browser-password")
  await button("登录").click()
  await attention.getByText("教学系统巡检", { exact: true }).waitFor()
  await page.waitForLoadState("networkidle")
  await attention.scrollIntoViewIfNeeded()
  await button("定位业务", attention).waitFor()
  await shot("01-home")
  await button("定位业务", attention).click()
  const detail = page.getByRole("dialog", { name: "教学选课平台" })
  await detail.getByText("当前入口", { exact: true }).waitFor()
  const row = detail.getByRole("row").filter({ hasText: "当前入口" })
  assert.match(await row.innerText(), /移动选课/)
  assert.match(await row.innerText(), /https:\/\/course\.example\/mobile/)
  await row.getByText("异常 · HTTP 503", { exact: true }).waitFor()
  await shot("01-business")
  await page.keyboard.press("Escape")
  await detail.waitFor({ state: "hidden" })
  await page.getByText("首页", { exact: true }).click()
  await button("认领", attention).waitFor()
  console.log("PASS 通过异常网站定位到教学选课平台和移动选课入口。")
  assert.deepEqual(writes, [])
  await button("认领", attention).click()
  const ack = attention.getByText("已认领 · tester", { exact: true })
  await ack.waitFor()
  await page.reload()
  await ack.waitFor()
  await shot("01-claimed")
  await button("取消认领", attention).click()
  await button("认领", attention).waitFor()
  await page.reload()
  await button("认领", attention).waitFor()
  await page.waitForLoadState("networkidle")
  assert.equal(await ack.count(), 0)
  const ackWrites = [
    { method: "POST", path: governancePath, body: { action: "ack_alert", ...schoolScope, note: "教学系统巡检 已认领排查", duration_minutes: 1440 } },
    { method: "POST", path: governancePath, body: { action: "unack_alert", ...schoolScope } },
  ]
  assert.deepEqual(writes, ackWrites)
  console.log("PASS 普通用户认领和取消认领，刷新后对应巡检编号、目标、操作者均正确。")
  await button("AI 排查", attention).click()
  await checkDraft("run-school", "campus/teaching", "预期 12 门")
  assert.deepEqual(writes, ackWrites)
  await shot("02-draft")
  await button("返回执行报告 #run-school").click()
  await page.getByRole("heading", { name: /#run-school/ }).waitFor()
  await page.getByText("移动列表检查未通过", { exact: true }).first().waitFor()
  await shot("03-report")
  await button("复检异常项").click()
  await page.getByRole("heading", { name: /#run-retest/ }).waitFor()
  await page.getByText("移动入口复检返回 12 门课程", { exact: true }).first().waitFor()
  await page.reload()
  await page.getByRole("heading", { name: /#run-retest/ }).waitFor()
  await page.getByText("移动入口复检返回 12 门课程", { exact: true }).first().waitFor()
  await page.getByText("已读回 12 门课程", { exact: true }).first().waitFor()
  assert.equal(await button("复检异常项").count(), 0)
  await shot("04-retest")
  console.log("PASS 原报告编号、受影响目标与移动端异常已写入草稿，未自动发送。复检回读 12 门课程，刷新后报告仍可查。")
  scenario = "both"
  retested = false
  await page.getByText("首页", { exact: true }).click()
  await button("刷新").click()
  await page.setViewportSize({ width: 390, height: 844 })
  const select = attention.getByRole("combobox", { name: "选择排查目标" })
  await select.waitFor()
  assert.ok(await button("AI 排查", attention).isDisabled())
  assert.equal(await button("认领", attention).count(), 0)
  await select.scrollIntoViewIfNeeded()
  assert.equal(await button("定位业务", attention).count(), 0)
  await shot("05-mobile-selection")
  await select.click()
  await page.getByRole("option", { name: /campus\/library/ }).click()
  await button("AI 排查", attention).click()
  await checkDraft("run-both", "campus/library", "馆藏应为 37 本")
  await shot("06-mobile-draft")
  console.log("PASS 多目标未选择前禁止排查，选定馆藏后只包含该目标证据。")
  scenario = "threshold"
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.getByText("首页", { exact: true }).click()
  await button("刷新").click()
  await attention.getByText(/超过预设阈值 80/).waitFor()
  await button("AI 排查", attention).click()
  await checkDraft(null, "campus/teaching", "超过预设阈值 80")
  await shot("07-threshold")
  await button("返回首页").click()
  await attention.getByText(/超过预设阈值 80/).waitFor()
  await page.waitForLoadState("networkidle")
  await shot("08-home-return")
  console.log("PASS 无报告阈值告警带入普通会话，返回首页。")
  const previousRpcCount = rpc.length
  scenario = "mismatch"
  await page.reload()
  await attention.getByText("读取异常明细…").waitFor()
  assert.equal(await button("AI 排查", attention).count(), 0)
  delayedDetail.resolve()
  await attention.getByText("报告读取失败").waitFor()
  assert.equal(await button("AI 排查", attention).count(), 0)
  await shot("09-rejected-detail")
  scenario = "unavailable"
  await page.reload()
  await attention.getByText("无可用的异常目标").waitFor()
  assert.equal(await button("AI 排查", attention).count(), 0)
  await page.waitForLoadState("networkidle")
  await shot("10-unavailable-target")
  assert.equal(await button("认领", attention).count(), 0)
  assert.equal(await button("定位业务", attention).count(), 0)
  assert.equal(rpc.length, previousRpcCount)
  for (const url of cancelledReads) assert.ok(completedReads.has(url), "cancelled GET never completed " + url)
  console.log("Cancelled duplicate GETs with completed matching read:", cancelledReads.length)
  assert.deepEqual(writes, [...ackWrites, { method: "POST", path: "/v1/monitor/runs", body: { retest_run_id: "run-school" } }])
  assert.deepEqual(issues, [])
  console.log("PASS 明细加载中、报告编号错配及无可用目标时均不允许发起排查。无真实模型调用、额外写入或浏览器错误。")
} catch (err) {
  await page.screenshot({ path: out + "/failure.png" })
  console.error(page.url(), (await page.locator("body").innerText()).slice(-500), issues.slice(-15), rpc.slice(-6))
  throw err
} finally {
  delayedDetail.resolve()
  await browser.close()
  ws.close()
  server.close()
}
