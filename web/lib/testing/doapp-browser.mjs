// Build first. Start Next on loopback port 49262 with DOOPS_CONSOLE_ALLOWED_GATEWAYS=http://127.0.0.1:49261.
// node lib/testing/doapp-browser.mjs [playwright-core entrypoint] [screenshot directory]. All Gateway data below is synthetic.
import assert from "node:assert/strict"
import { createServer } from "node:http"
import { mkdir } from "node:fs/promises"
import { demoMonitorEngineRequest } from "../demo/monitor-engine.ts"
import { buildDefaultPluginState } from "../plugins/resolver.ts"

const { chromium } = await import(process.argv[2] || "playwright-core")
const out = process.argv[3] || "outputs/doapp"
await mkdir(out, { recursive: true })
const web = "http://127.0.0.1:49262"
const gateway = "http://127.0.0.1:49261"
const target = { cluster: "campus", instance: "demo", key: "campus/demo", status: "online", mode: "linux" }
const pair = { targetRef: "campus-test", businessSystemRef: "courses", domain: "courses.example.test", originId: "course-web", name: "课程服务" }
const issued = new Date().toISOString()
let receipt = { originId: pair.originId, state: "unregistered", revision: 0, sites: [] }
let requests = [{ id: "job-56", targetRef: pair.targetRef, businessSystemRef: pair.businessSystemRef, version: "v2", rollbackVersion: "v1", updatedAt: issued, state: "pending" }]
let mode = "enabled"
let offline = false
const writes = []
const server = createServer(async (req, res) => {
  const send = (body, code = 200) => { res.writeHead(code, { "Content-Type": "application/json" }); res.end(JSON.stringify(body)) }
  const url = new URL(req.url, gateway)
  if (url.pathname === "/v1/auth/login") return send({ token: "synthetic-browser-session" })
  if (req.headers.authorization !== "Bearer synthetic-browser-session") return send({}, 401)
  switch (url.pathname) {
    case "/v1/auth/me": return send({ user_id: "user", username: "tester", is_admin: false, token_id: "browser", issued_at: issued })
    case "/v1/assets/workspace": return send({ targets: [target] })
    case "/v1/assets/catalog": return send({ records: [] })
    case "/v1/assets/systems": return send({ systems: [{
      asset_id: pair.businessSystemRef, name: pair.name, owner: "教学中心", active: true, revision: 1, deployments: [],
      websites: [{ name: "课程入口", scheme: "https", domain: pair.domain, path: "/", cluster: target.cluster, instance: target.instance }],
    }] })
    case "/v1/audit": return send({ events: [], total: 0 })
    case "/v1/monitor/runs/run_demo04": return send(await demoMonitorEngineRequest("runs/run_demo04"))
    case "/v1/monitor/overview": return send({ ...await demoMonitorEngineRequest("overview"), recent_runs: [], threshold_alerts: [] })
    case "/v1/monitor/alert-governance": return send({ silences: [], acknowledgements: [], acks: [] })
    case "/v1/plugins": return send(buildDefaultPluginState({ isAdmin: false, configured: true }))
    case "/v1/targets": return send({ targets: [target] })
    case "/v1/tunnels/status": return send({ configured: true, connected: true, tunnelId: "campus-test", ports: [{ port: 8443, process: "nginx" }] })
    case "/v1/plugins/doapp": {
      if (mode === "forbidden") return send({ code: "doapp_forbidden", message: "private-detail" }, 403)
      if (req.method === "GET") {
        if (url.searchParams.get("cluster") !== target.cluster || url.searchParams.get("instance") !== target.instance) return send({}, 403)
        return send({ enabled: mode !== "disabled", origins: mode === "enabled" ? [pair] : [] })
      }
      let raw = ""
      for await (const chunk of req) raw += chunk
      const op = JSON.parse(raw)
      if (op.originId !== pair.originId || op.instance !== target.instance || op.cluster !== target.cluster) return send({}, 403)
      if (offline && op.action === "status") return send({ code: "doapp_unavailable", message: "private-detail" }, 503)
      if (op.action === "requests") return send({ requests })
      if (op.action === "status") return send(receipt)
      writes.push(op)
      if (op.action === "claim" || op.action === "reject") {
        const item = requests.find((item) => item.id === op.requestId)
        item.state = op.action + "ed"
        return send(item)
      }
      if (op.revision !== receipt.revision + 1) return send({ code: "doapp_conflict" }, 409)
      if (op.action === "deliver" && op.evidenceRef !== "803") return send({ code: "doapp_evidence_required" }, 400)
      if (op.requestId) requests[0].state = "delivered"
      receipt = { ...receipt, updatedAt: issued, revision: op.revision, state: op.action === "deliver" ? "ready" : "withdrawn" }
      return send(receipt)
    }
    default: return send({}, 404)
  }
})
await new Promise((resolve) => server.listen(49261, "127.0.0.1", resolve))
const browser = await chromium.launch({ channel: "chrome", headless: true })
const page = await browser.newPage({ viewport: { width: 1376, height: 905 } })
page.setDefaultTimeout(5500)
const issues = []
const notices = []
const responses = []
page.on("pageerror", (e) => issues.push(e.stack || e.message))
page.on("console", (msg) => {
  if (msg.type() !== "warning" && msg.type() !== "error") return
  if (msg.location().url.split("?")[0] === web + "/api/plugins/doapp" && /Failed to load resource.*(503|403|400)/.test(msg.text())) notices.push(msg.text())
  else issues.push(msg.text())
})
page.on("requestfailed", (req) => {
  const error = req.failure()?.errorText
  const path = new URL(req.url()).pathname
  if (error === "net::ERR_ABORTED" && ["/api/assets/catalog", "/api/assets/systems"].includes(path)) notices.push("dashboard unmounted " + path)
  else issues.push([path, error, req.postDataJSON()?.action])
})
page.on("response", (res) => {
  if (res.status() >= 400) responses.push([res.status(), new URL(res.url()).pathname])
})
const click = (name, scope = page) => scope.getByRole("button", { name, exact: true }).click()
const see = (name) => page.getByText(name, { exact: true }).first().waitFor({ state: "visible" })
const choose = async (name, value) => {
  await page.getByRole("combobox", { name, exact: true }).click()
  await page.getByRole("option", { name: value }).click()
}
const shot = async (name) => page.screenshot({ path: out + "/" + name + ".png", animations: "disabled" })
try {
  await page.addInitScript(() => localStorage.setItem("doops.onboarded", "1"))
  await page.goto(web + "/console")
  await page.getByLabel("服务地址").fill(gateway)
  await page.getByLabel("用户名").fill("tester")
  await page.getByLabel("密码", { exact: true }).fill("synthetic-browser-password")
  await click("登录")
  await page.locator("#login-gateway").waitFor({ state: "hidden" })
  await page.waitForLoadState("networkidle")
  await Promise.all([
    page.waitForResponse((response) => response.url().startsWith(web + "/api/monitor/runs/run_demo04") && response.status() === 200),
    page.getByText("业务系统", { exact: true }).first().click(),
  ])
  await see("详情")
  await shot("ledger")
  await click("站点运维")
  await see("DoApp 接入")
  await choose("配对业务系统", /课程服务/)
  await see("尚未交付")
  await Promise.all([
    page.waitForResponse((response) => response.url().startsWith(web + "/api/monitor/runs/run_demo04") && response.status() === 200),
    page.getByText("业务系统", { exact: true }).first().click(),
  ])
  await see("详情")
  await click("详情")
  await shot("ledger-detail")
  await click("站点运维", page.getByRole("dialog"))
  await see("DoApp 接入")
  await see("尚未交付")
  await click("领取申请")
  await click("确认操作")
  await click("交付部署回执")
  assert.equal(await page.locator('input[name="version"]').inputValue(), "v2")
  await page.locator('input[name="host"]').fill("course.internal")
  await page.locator('input[name="port"]').fill("8443")
  await page.locator('input[name="evidenceRef"]').fill("803")
  await click("确认交付")
  assert.equal(writes.length, 1, "a missing review must not reach the Gateway")
  await page.getByRole("checkbox").check()
  await shot("delivery")
  await click("确认交付")
  await see("源站已交付，待审核")
  assert.deepEqual(writes.map((entry) => entry.action), ["claim", "deliver"])
  assert.deepEqual(writes[1], {
    cluster: "campus", instance: "demo", originId: "course-web", action: "deliver", revision: 1,
    requestId: "job-56", evidenceRef: "803", reviewed: true, version: "v2", rollbackVersion: "v1",
    source: { scheme: "https", port: 8443, type: "host", host: "course.internal" },
  })
  await see("挂到域名")
  await see("部署反向代理站点")
  receipt.state = "pending_sync"
  receipt.sites = [{ slug: "teaching", revision: 1, state: "pending_sync", gatewaysTotal: 2 }]
  await click("刷新回执")
  await see("待网关同步")
  await see("网关已同步 0/2")
  await see("已接管入口")
  assert.equal(await page.getByText("挂到域名").count(), 0)
  assert.equal(await page.getByText("部署反向代理站点").count(), 0)
  receipt.sites[0].gatewaysApplied = 1
  await page.reload()
  await see("已接管入口")
  await see("网关已同步 1/2")
  await see("teaching")
  assert.equal(await page.getByLabel("域名", { exact: true }).inputValue(), pair.domain)
  await see("待网关同步")
  await shot("managed")
  receipt.state = "disabled"
  receipt.sites[0].state = "disabled"
  await click("刷新回执")
  await see("已停用")
  assert.equal(await page.getByText(/网关已同步/).count(), 0)
  receipt.state = "published"
  receipt.sites[0].state = "published"
  receipt.sites[0].gatewaysApplied = 2
  await click("刷新回执")
  await see("已发布，待业务验收")
  await see("网关已同步 2/2")
  receipt.state = "verified"
  receipt.sites[0].state = "verified"
  await click("刷新回执")
  await see("业务验收通过")
  await page.setViewportSize({ width: 393, height: 852 })
  await page.waitForLoadState("networkidle")
  await shot("mobile")
  await click("交给 DoApp", page.getByRole("region", { name: "在线端口与内部站点直达" }))
  assert.equal(await page.locator('input[name="port"]').inputValue(), "8443")
  assert.equal(await page.locator('input[name="host"]').inputValue(), "")
  await choose("源站类型", /Kubernetes Service/)
  const fill = (field, value) => page.locator('input[name="' + field + '"]').fill(value)
  await fill("namespace", "teaching")
  await fill("service", "courses")
  await fill("uid", "950e888b-8f94-4ca9-ac37-cb0f8d22f730")
  await fill("evidenceRef", "803")
  await page.getByRole("checkbox").check()
  await page.getByText(/我已逐项核对/).scrollIntoViewIfNeeded()
  await shot("mobile-service")
  await click("确认交付")
  await see("源站已交付，待审核")
  assert.deepEqual(writes.at(-1).source, {
    type: "kubernetes", namespace: "teaching", service: "courses", uid: "950e888b-8f94-4ca9-ac37-cb0f8d22f730",
    port: 8443, scheme: "https",
  })
  receipt.state = "expired"
  await click("刷新回执")
  await see("核验已过期")
  const managedOnly = async () => {
    assert.equal(await page.getByText("挂到域名").count(), 0)
    assert.equal(await page.getByText("部署反向代理站点").count(), 0)
    assert.equal(await page.getByRole("combobox", { name: "HTTPS 策略" }).count(), 0)
  }
  await managedOnly()
  await click("撤回候选")
  await click("确认操作")
  await see("已撤回候选")
  await see("已接管入口")
  assert.equal(writes.at(-1).revision, 3)
  await managedOnly()
  await page.setViewportSize({ width: 1376, height: 905 })
  await shot("withdrawn")
  requests = [{ ...requests[0], id: "job-57", state: "pending" }]
  await click("刷新回执")
  await click("拒绝申请")
  await click("确认操作")
  await see("已拒绝申请。")
  assert.equal(requests[0].state, "rejected")
  offline = true
  await click("刷新回执")
  await page.getByText(/DoApp 连接不可用/).waitFor()
  await managedOnly()
  await shot("disconnected")
  offline = false
  await click("刷新回执")
  await see("已撤回候选")
  await managedOnly()
  await page.getByLabel("域名", { exact: true }).fill("independent.example.test")
  await click("挂到域名")
  assert.equal(await page.getByLabel("静态路径或后端地址").inputValue(), "http://127.0.0.1:8443")
  await see("部署反向代理站点")
  await shot("independent")
  mode = "forbidden"
  await page.reload()
  await page.getByText(/无权操作当前目标或业务系统/).waitFor()
  assert(!((await page.locator("body").innerText()).includes("private-detail")))
  await managedOnly()
  mode = "empty"
  await click("重试配对")
  await page.getByText(/当前目标没有可用的业务系统配对/).waitFor()
  await see("挂到域名")
  mode = "disabled"
  await page.reload()
  await see("挂到域名")
  await see("部署反向代理站点")
  assert.equal(await page.getByText("DoApp 接入").count(), 0)
  assert.deepEqual(responses, [[503, "/api/plugins/doapp"], [403, "/api/plugins/doapp"]])
  assert.equal(notices.filter((s) => s.includes("Failed to load")).length, 2)
  assert.deepEqual(issues, [])
  console.log("OK", writes.map(({ action }) => action), "negative cases", responses, notices)
} catch (e) {
  await shot("failure")
  console.error((await page.locator("body").innerText()).slice(0, 1700))
  throw e
} finally {
  console.log("issues", issues)
  await browser.close()
  server.close()
}
