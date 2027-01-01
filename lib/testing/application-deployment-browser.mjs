// Local standalone console at :49312 with DOOPS_CONSOLE_ALLOWED_GATEWAYS including http://127.0.0.1:49314.
// node lib/testing/application-deployment-browser.mjs [playwright-core entrypoint] [screenshot directory]
// All data is synthetic. This server only models tool responses and never executes commands or contacts targets.
import assert from "node:assert/strict"
import { mkdir } from "node:fs/promises"
import { createServer } from "node:http"
import { WebSocketServer } from "ws"
import { buildDefaultPluginState } from "../plugins/resolver.ts"
import { resolveCoreTargetInspectionSkillMap } from "../plugins/types.ts"

const { chromium } = await import(process.argv[2] || "playwright-core")
const out = process.argv[3] || "outputs/application-deployment"
await mkdir(out, { recursive: true })
const web = "http://127.0.0.1:49312"
const gateway = "http://127.0.0.1:49314"
const now = Date.now()
const trendSkills = resolveCoreTargetInspectionSkillMap()
const targets = ["kubernetes", "linux"].map((mode, i) => ({
  cluster: "campus", instance: "node" + i, key: "campus/node" + i, status: "online", mode, kubernetes_available: i === 0,
}))
const pair = { targetRef: "campus-test", businessSystemRef: "courses", name: "教学选课", originId: "courses-web", domain: "courses.example.test" }
const origins = [pair, { ...pair, originId: "books-web", businessSystemRef: "books", name: "图书馆", domain: "books.example.test" }]
const system = {
  asset_id: pair.businessSystemRef, name: pair.name, owner: "教务处", active: true, revision: 1,
  deployments: targets.map(({ cluster, instance }) => ({ cluster, instance, namespace: "teaching", application: "courses" })),
  websites: [{ name: "课程入口", scheme: "https", domain: pair.domain, path: "/", cluster: "campus", instance: "node0" }],
}
const image = "registry.test/courses:2.4.1"
const chart = "https://charts.example.test/courses-2.4.1.tgz"
const digest = "sha256:" + "a".repeat(64)
const audit = [], calls = [], deliveries = [], plans = [], metrics = [], issues = []
const shortRequest = "帮我部署教学选课"
const details = "Chart " + chart + "，镜像 " + image + "，域名 " + pair.domain
const composeRequest = "用 Compose 部署项目 teaching，服务 courses，目录 /srv/courses，镜像 " + image
const composePlan = { runtime: "compose", action: "deploy", namespace: "teaching", workload: "courses", directory: "/srv/courses", version: image }
const helmPlan = { runtime: "helm", action: "deploy", namespace: "teaching", workload: "courses", version: image, release: "courses", chart, domain: pair.domain }
const rollbackPlan = { runtime: "helm", action: "rollback", namespace: "teaching", release: "courses", revision: "6" }
const rollbackRequest = "用 Helm 回滚 teaching 命名空间的 release courses 到 revision 6"
const helmRequest = "用 Helm 部署 teaching 命名空间，release 和工作负载均为 courses，Chart " + chart + "，镜像 " + image + "，域名 " + pair.domain
const applies = () => calls.filter(c => c.args.operation === "apply")
let scenario = "success"
let pendingApply, pendingMetrics
let overrides = {}
const visibleTargets = () => scenario === "ungranted" ? [] : targets

function resourceTrends(skill, instance) {
  const host = skill === trendSkills.host
  function series(key, latest, peak) {
    const points = Array.from({ length: 24 }, (_, i) => {
      const value = i === 19 ? peak : latest - ((23 - i) % 6)
      return { at_ms: now - 60000 - (23 - i) * 3600000, value, status: value >= 90 ? "critical" : "pass" }
    })
    return { key, unit: "%", point_count: points.length, points }
  }
  return {
    skill, cluster: "campus", instance, range: "24h", source: "direct", from_ms: now - 86400000, to_ms: now,
    series: scenario === "wrong-version" ? [] : [
      series(host ? "cpu_percent" : "node_cpu_pct", 36, 63),
      host ? series("memory_percent", 93, 96) : series("node_mem_pct", 57, 74),
      series(host ? "disk_percent" : "node_disk_max_pct", 65, 65),
    ],
  }
}
function auditResult(target, args, summary, status) {
  const stamp = new Date().toISOString()
  audit.unshift({ id: 801 + audit.length, ...target, username: "tester", user_id: "test", session: args.session_id,
    action: "exec", command_summary: summary, status, started_at: stamp, ended_at: stamp })
}
function helmReceipt() {
  return {
    kind: "doops.verified-mutation", outcome: "succeeded", verified: true, turn: { status: "completed", stopReason: "end_turn" },
    mutations: [{ tool: "doops_helm", tool_call_id: "helm-1", status: "completed", verified: true,
      result: { isError: false, structuredContent: { executionStarted: true, phase: "execution" },
        content: [{ type: "text", text: "Helm operation complete: release deployed: revision 7" }] } }],
  }
}
const server = createServer(async (req, res) => {
  const send = (data, status = 200) => {
    res.writeHead(status, { "Content-Type": "application/json" })
    res.end(JSON.stringify(data))
  }
  const { pathname: path, searchParams: params } = new URL(req.url, gateway)
  if (path === "/v1/auth/login") return send({ token: "synthetic-browser-deploy" })
  if (req.headers.authorization !== "Bearer synthetic-browser-deploy") return send({}, 401)
  if (req.method !== "GET") {
    let raw = ""
    for await (const chunk of req) raw += chunk
    const body = JSON.parse(raw || "{}")
    if (path === "/v1/terminal/ai" && body.action === "application-plan") {
      plans.push(body)
      if (scenario === "no-model") return send({ code: "model_provider_not_configured", message: "当前目标未绑定可用的模型服务凭据" }, 412)
      if (body.question === shortRequest) return send({ ok: true, plan: { action: "deploy" } })
      if (body.question === shortRequest + "\n" + details) return send({ ok: true, plan: { action: "deploy", chart, version: image, domain: pair.domain } })
      if (body.question === composeRequest) return send({ ok: true, plan: composePlan })
      if (body.question === helmRequest) return send({ ok: true, plan: helmPlan })
      if (body.question === rollbackRequest) return send({ ok: true, plan: rollbackPlan })
      issues.push("unexpected planning input")
      return send({}, 400)
    }
    if (path === "/v1/plugins/doapp" && origins.some(origin => origin.originId === body.originId)) {
      deliveries.push(body)
      if (body.action === "status") return send({ originId: body.originId, revision: 0, state: "unregistered", sites: [] })
      if (body.action === "requests") return send({ requests: [] })
    }
    issues.push("unexpected write " + path)
    return send({}, 400)
  }
  switch (path) {
    case "/v1/auth/me": return send({ user_id: "test", username: "tester", token_id: "browser", is_admin: false, issued_at: new Date(now).toISOString() })
    case "/v1/targets": case "/v1/assets/workspace": return send({ targets: visibleTargets() })
    case "/v1/plugins": return send(buildDefaultPluginState({ configured: true, isAdmin: false, overrides }))
    case "/v1/tunnels/status": return send({ configured: false, connected: false, ports: [] })
    case "/v1/plugins/doapp": {
      if (!visibleTargets().some(t => t.cluster === params.get("cluster") && t.instance === params.get("instance"))) return send({}, 403)
      return send({ enabled: true, origins })
    }
    case "/v1/assets/catalog": return send({ records: [] })
    case "/v1/assets/systems": return send({ systems: visibleTargets().length ? [system] : [] })
    case "/v1/assets/images": return send({ repositories: visibleTargets().map(({ cluster, instance }) => ({
      id: "repo-" + instance, cluster, instance, registry: "registry.test", repository: "courses", stale: false,
      tags: ["2.4.1", "2.4.0", "2.3.8"].map(name => ({ name })),
    })) })
    case "/v1/assets/topology": return send({ runtime: [{ cluster: "campus", instance: "node0", namespace: "teaching", status: "online",
      bindings: [{ application: "courses", uid: "workload-1" }], workloads: [{ name: "courses", kind: "Deployment", uid: "workload-1" }] }] })
    case "/v1/skills": return send({ skills: [] })
    case "/v1/monitor/metrics": {
      const target = visibleTargets().find(t => t.key === params.get("target"))
      const skill = params.get("skill")
      if (!target || skill !== (target.mode === "kubernetes" ? trendSkills.k8s : trendSkills.host) ||
          params.get("range") !== "24h" || params.get("source") !== "direct" || params.size !== 4) {
        issues.push(["unexpected monitoring request", params.toString()])
        return send({}, 400)
      }
      metrics.push({ instance: target.instance, scenario, applied: applies().length })
      if (pendingMetrics) await pendingMetrics.promise
      return send(resourceTrends(skill, target.instance))
    }
    case "/v1/monitor/overview": return send({
      scope: "self", range: "24h", from_ms: now - 86400000, to_ms: now,
      summary: { online_agents: visibleTargets().length, total_runs: 0, offline_agents: 0 },
      recent_runs: [], resources: [], top_cpu: [], top_memory: [], top_disk: [], trends: [], threshold_alerts: [], by_kind: {},
    })
    case "/v1/monitor/alert-governance": return send({ acks: [], silences: [] })
    case "/v1/audit": {
      const events = audit.filter(row => visibleTargets().some(t => t.cluster === row.cluster && t.instance === row.instance) &&
        ["cluster", "instance", "session", "action", "status"].every(key => !params.get(key) || params.get(key) === row[key]))
      return send({ events: events.slice(0, Number(params.get("limit")) || 50) })
    }
    default: issues.push("unexpected GET " + path); return send({}, 404)
  }
})
const ws = new WebSocketServer({ server, path: "/v1/rpc" })
ws.on("connection", (socket, req) => {
  if (req.headers.authorization !== "Bearer synthetic-browser-deploy") return socket.close()
  const params = new URL(req.url, gateway).searchParams
  const target = { cluster: params.get("cluster"), instance: params.get("instance") }
  socket.on("message", async raw => {
    const m = JSON.parse(String(raw))
    const send = data => socket.send(JSON.stringify({ jsonrpc: "2.0", ...data }))
    const result = (text, extra = {}) => send({ id: m.id, result: { isError: false, content: [{ type: "text", text }], ...extra } })
    if (m.method === "initialize") return send({ id: m.id, result: { capabilities: {} } })
    const { name, arguments: args } = m.params
    const output = (data, kind) => send({ method: "notifications/message", params: { sessionID: args.session_id, request_id: m.id, data, kind } })
    calls.push({ ...target, name, args })
    if (!visibleTargets().some(t => t.cluster === target.cluster && t.instance === target.instance)) {
      issues.push("ungranted RPC")
      return send({ id: m.id, error: { code: -32003, message: "target forbidden" } })
    }
    // A completed SDK chat turn reads changed workspace artifacts, even for a locally handled intent.
    if (name === "doops_workspace_read" && args.operation === "changes" && args.session_id &&
        Object.keys(args).length === 2 && calls.some(c => c.name === "doops_agent_prompt" && c.args.mode === "history" &&
          c.args.session_id === args.session_id && c.cluster === target.cluster && c.instance === target.instance)) {
      return result(JSON.stringify({ gitStatus: "no_repository", gitAvailable: false, changes: [] }))
    }
    if (name === "doops_agent_prompt") {
      if (args.mode === "metadata") return result(JSON.stringify({ status: "connected", event_formats: ["acp"], event_schema: "doops.sh/acp-events/v1",
        model: "synthetic/readonly", history_schema: "doops.sh/agent-history/v1" }))
      if (args.mode === "history") return result(JSON.stringify({ schema: "doops.sh/agent-history/v1", messages: [] }))
      if (args.mode === "sessions") return result(JSON.stringify({ schema: "doops.sh/agent-sessions/v1", sessions: [] }))
      if (args.operation === "apply") {
        const plan = args.application_plan
        const helm = plan.runtime === "helm"
        const summary = "doops_agent_prompt operation=apply skill=" + (helm ? "k8s" : "vm-deploy") +
          ["runtime", "action", "namespace", "release", "workload", "version", "revision"]
            .filter(k => plan[k]).map(k => " " + (k === "runtime" ? "deployment" : k) + "=" + plan[k]).join("")
        if (pendingApply) await pendingApply.promise
        const receipt = helmReceipt()
        if (!helm) receipt.mutations = [{ tool: "Bash", tool_call_id: "compose-1", status: "completed", verified: true, exit_code: 0 }]
        if (scenario === "unknown") {
          auditResult(target, args, summary, "outcome_unknown")
          receipt.outcome = "unknown"
          receipt.verified = false
          receipt.mutations = [{ tool: "doops_helm", tool_call_id: "helm-1", status: "in_progress", verified: false, reason: "missing_output" }]
          return send({ id: m.id, error: { code: -32008, message: "execution_outcome_unknown", data: { structuredContent: receipt } } })
        }
        auditResult(target, args, summary, "success")
        return result("Operation complete.", { structuredContent: receipt })
      }
    }
    const live = scenario === "wrong-version" || !applies().length ? "registry.test/courses:2.4.0" : image
    const isKube = name === "doops_k8s"
    let text, marker = "version"
    if (isKube && target.instance === "node0" && args.operation === "get" && args.namespace === "teaching" && args.output?.startsWith("jsonpath=")) {
      if (args.output.includes("capacity-begin") && args.output.includes("capacity-end")) {
        marker = "capacity"
        const used = scenario === "wrong-version" ? "1000m" : "1800m"
        if (args.kind === "deployments" && args.name === "courses") {
          text = ["courses", "teaching", "2", "RollingUpdate", "25%", "", "", "500m|512Mi|1|1Gi;"].join("\t")
        }
        if (args.kind === "resourcequotas" && !args.name) {
          text = ["team", "", "2", used, "4Gi", "2Gi", "", "", "", "", "10", "4", "", "", "", ""].join("\t")
        }
      } else if (args.output.includes("version-begin") && args.output.includes("version-end")) {
        if (args.kind === "deployments" && args.name === "courses") text = "workload-1\t7\t7\t2\t2\t2\tapi=" + live + ";\tcourses\tteaching"
        if (args.kind === "replicasets") text = "rs-1\tworkload-1"
        if (args.kind === "pods") text = ["pod-a", "pod-b"].map(pod =>
          [pod, "rs-1", "", "Running", "True", "api=" + live + "=" + digest + "=true=" + new Date(now).toISOString() + ";"].join("\t")).join("\n")
      }
    }
    if (name === "doops_shell" && target.instance === "node1" &&
        /container ls .*label=com.docker.compose.project=teaching.*label=com.docker.compose.service=courses/.test(args.command)) {
      const row = ["/courses-1", "teaching", "courses", "running", image, digest, new Date(now).toISOString(), "healthy"]
      if (args.command.includes("com.docker.compose.project.working_dir")) row.push("/srv/courses")
      text = row.join("\t")
    }
    if (text) {
      output(marker + "-begin\n" + text + "\n" + marker + "-end\n")
      return result(isKube ? "Kubernetes operation complete." : "Operation complete.")
    }
    issues.push(["unexpected RPC", name, args.operation, args.mode, args.session_id, Object.keys(args)])
    send({ id: m.id, error: { code: -32602, message: "unexpected tool" } })
  })
})
await new Promise(resolve => server.listen(49314, "127.0.0.1", resolve))
const browser = await chromium.launch({ channel: "chrome", headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
page.setDefaultTimeout(10000)
await page.route("**/*", route => {
  if (new URL(route.request().url()).origin === web) return route.continue()
  issues.push("unexpected request outside console")
  return route.abort()
})
const cancelled = [], completed = new Set(), modelErrors = []
page.on("pageerror", error => issues.push(error.stack?.slice(0, 800) || error.message))
page.on("console", msg => {
  if (!["warning", "error"].includes(msg.type())) return
  if (msg.location().url === web + "/api/terminal/ai" && /Failed to load resource.*412/.test(msg.text())) return
  issues.push(msg.text().slice(0, 500))
})
page.on("response", res => {
  if (res.status() === 412 && res.url() === web + "/api/terminal/ai") modelErrors.push(res.status())
  else if (res.status() >= 400) issues.push([new URL(res.url()).pathname, res.status()])
})
page.on("requestfinished", async req => {
  if (req.method() === "GET" && (await req.response())?.ok()) completed.add(req.url())
})
page.on("requestfailed", req => {
  if (req.method() === "GET" && req.failure()?.errorText === "net::ERR_ABORTED" && req.url().startsWith(web + "/api/")) {
    cancelled.push(req.url())
  } else issues.push([new URL(req.url()).pathname, req.failure()?.errorText])
})
const button = (name, scope = page) => scope.getByRole("button", { name, exact: true })
const see = text => page.getByText(text, { exact: true }).first().waitFor()
const choose = async (label, name) => {
  await page.getByRole("combobox", { name: label, exact: true }).click()
  await page.getByRole("option", { name }).click()
}
const shot = async name => {
  await page.screenshot({ path: out + "/" + name + ".png", animations: "disabled" })
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), name + " overflow")
}
const askURL = web + "/console?view=console&tab=ask"
const launch = button("AI 部署")
const dialog = page.getByRole("dialog", { name: "AI 部署", exact: true })
const intent = dialog.getByLabel("部署需求", { exact: true })
const generate = button("发送", dialog)
const giveToDoApp = button("交给 DoApp", dialog)
const composer = page.locator("textarea:visible, [contenteditable=true]:visible").first()
async function closeDialog() {
  await button("关闭", dialog).click()
  await dialog.waitFor({ state: "hidden" })
}
async function switchTo(node) {
  await page.locator('button[aria-haspopup="listbox"][title^="campus/"]').click()
  await page.getByRole("option", { name: new RegExp(node) }).click()
  await page.locator('button[title^="campus/' + node + '"]').waitFor()
  await launch.click()
  await intent.waitFor()
}
const kubeReads = (marker = "version-begin") => calls.filter(c => c.name === "doops_k8s" && c.args.output?.includes(marker)).map(c => c.args.kind)
const capacity = ["deployments", "resourcequotas"]
const cycle = ["deployments", "replicasets", "pods", "deployments"]
async function draft(question, instance, { fromChat = false, prefix = "" } = {}) {
  const count = applies().length
  const previous = plans.length
  const field = fromChat ? composer : intent
  await field.fill(question)
  await Promise.all([
    page.waitForResponse(res => res.url() === web + "/api/terminal/ai" && res.status() === 200),
    fromChat ? field.press("Enter") : generate.click(),
  ])
  await dialog.waitFor()
  assert.equal(plans.length, previous + 1)
  const { session_id, ...payload } = plans.at(-1)
  assert.match(session_id, /^app-deploy-[0-9a-f-]{36}$/)
  assert.deepEqual(payload, { action: "application-plan", cluster: "campus", instance, question: prefix + question })
  assert.equal(applies().length, count, "planning must not run a deployment")
}
async function deploy(expected, instance) {
  const before = applies().length
  const confirm = button(expected.action === "rollback" ? "确认回滚" : "确认部署", dialog)
  await confirm.and(page.locator(":enabled")).waitFor()
  const summary = await dialog.innerText()
  for (const value of ["campus/" + instance, expected.namespace, expected.workload || expected.release, expected.version || expected.revision]) {
    assert.ok(summary.includes(value), "confirmation missing " + value)
  }
  assert.ok(summary.includes("部署前资源评估"))
  assert.deepEqual(metrics.at(-1), { instance, scenario, applied: before })
  const checks = kubeReads("capacity-begin").sort()
  assert.deepEqual(checks, before === 0 ? capacity : [...capacity, ...capacity].sort())
  if (scenario === "wrong-version") {
    assert.ok(summary.includes("近 24 小时没有资源巡检数据，请检查巡检任务。"))
    assert.ok(!summary.includes("24 小时峰值"), "missing trends should never be presented as measurements")
  } else if (expected.runtime === "compose") {
    assert.ok(summary.includes("内存最新 93%，24 小时峰值 96%"))
    assert.ok(summary.includes("内存使用率高，建议先核对可用内存和应用需求。"))
  } else {
    assert.ok(summary.includes("内存最新 57%，24 小时峰值 74%"))
    if (expected.workload) {
      assert.ok(summary.includes("2 个副本按 maxSurge 25% 估算，滚动时最多新增 1 个 Pod"))
      assert.ok(summary.includes("CPU 请求需增加 500m，配额余量 200m。请先释放配额或复核滚动策略。"))
    } else {
      assert.ok(summary.includes("未指定 Deployment，无法估算滚动增量。"))
      assert.ok(!summary.includes("500m"), "rollback without a workload cannot inherit another plan's CPU request")
    }
  }
  assert.equal(applies().length, before, "review must not submit a deployment")
  if (!before) await shot("02-quota-pressure")
  await confirm.scrollIntoViewIfNeeded()
  await shot(scenario === "wrong-version" ? "06-missing-trends" : expected.runtime + "-" + expected.action + "-confirmation")
  pendingApply = Promise.withResolvers()
  await confirm.dblclick()
  for (let i = 0; i < 100 && applies().length === before; i++) await new Promise(resolve => setTimeout(resolve, 40))
  assert.equal(applies().length, before + 1, "expected a single dispatch on double click")
  const call = applies().at(-1)
  assert.equal(call.name, "doops_agent_prompt")
  assert.equal(call.cluster, "campus")
  assert.equal(call.instance, instance)
  assert.match(call.args.session_id, /^deploy-[0-9a-f-]{36}$/)
  assert.deepEqual(call.args.application_plan, expected)
  assert.ok(Object.keys(call.args).every(k => ["session_id", "operation", "application_plan", "credential_refs"].includes(k)))
  assert.ok(!call.args.credential_refs?.length)
  // The double click can select the text underneath the disappearing button.
  await dialog.getByRole("heading", { name: "AI 部署", exact: true }).click()
  assert.equal(await page.evaluate(() => window.getSelection()?.toString()), "")
  pendingApply.resolve()
  pendingApply = undefined
  return call.args.session_id
}
try {
  await page.addInitScript(() => localStorage.setItem("doops.onboarded", "1"))
  await page.goto(web + "/console")
  await page.getByLabel("服务地址").fill(gateway)
  await page.getByLabel("用户名").fill("tester")
  await page.getByLabel("密码", { exact: true }).fill("synthetic-browser-password")
  await button("登录").click()
  await see("运行总览")
  await page.waitForLoadState("networkidle")
  await page.getByText("AI 助手", { exact: true }).click()
  await launch.waitFor()
  await page.waitForURL(askURL)
  assert.equal(await page.getByText("应用部署", { exact: true }).count(), 0)
  await composer.fill("普通聊天内容不应带入部署")
  await launch.click()
  await intent.waitFor()
  assert.equal(page.url(), askURL)
  assert.deepEqual(plans, [])
  assert.ok(calls.every(c => ["metadata", "history", "sessions"].includes(c.args.mode)))
  assert.equal(await intent.inputValue(), "", "ordinary chat draft must stay private")
  await button("教学选课 · teaching/courses", dialog).waitFor()
  await shot("01-applications")
  await intent.fill("部署选课服务，密码：synthetic-fixture-only")
  await generate.click()
  await see("请移除敏感内容，只提供已登记的凭据资源名。")
  assert.deepEqual(plans, [])
  scenario = "no-model"
  await intent.fill(helmRequest)
  await generate.click()
  await see("当前目标未配置可用模型，请配置模型后继续。")
  assert.equal(applies().length, 0)
  assert.deepEqual(modelErrors, [412])
  await shot("02-no-model")
  scenario = "success"
  await closeDialog()
  await draft(shortRequest, "node0", { fromChat: true })
  await dialog.getByText(/请发新版 Chart/).first().waitFor()
  await dialog.getByText(/registry\.test\/courses:2\.4\.0/).first().waitFor()
  assert.deepEqual(kubeReads(), cycle)
  assert.equal(await button("确认部署", dialog).count(), 0)
  assert.equal(page.url(), askURL)
  await button("2.4.1", dialog).waitFor()
  assert.equal(await button("2.4.0", dialog).count(), 0, "current Helm version cannot be suggested as an update")
  await shot("02-follow-up")
  assert.deepEqual(metrics, [], "incomplete plans must not start the final evaluation")
  pendingMetrics = Promise.withResolvers()
  await Promise.all([
    page.waitForRequest(req => new URL(req.url()).pathname === "/api/monitor/metrics"),
    draft(details, "node0", { prefix: shortRequest + "\n" }),
  ])
  await dialog.getByText("正在评估部署资源…", { exact: true }).waitFor()
  assert.ok(await button("确认部署", dialog).isDisabled(), "confirmation enabled before resource checks completed")
  assert.equal(applies().length, 0)
  await button("确认部署", dialog).scrollIntoViewIfNeeded()
  await shot("02-resource-loading")
  pendingMetrics.resolve()
  pendingMetrics = undefined
  const helmSession = await deploy(helmPlan, "node0")
  await see("运行核验通过")
  await page.getByText(/pod-a · 就绪/).waitFor()
  await page.getByText(/pod-b · 就绪/).waitFor()
  await giveToDoApp.waitFor()
  assert.equal(audit[0].session, helmSession)
  assert.equal(audit[0].status, "success")
  assert.deepEqual(kubeReads(), [...cycle, ...cycle])
  assert.deepEqual(deliveries, [])
  await shot("03-helm-verified")
  await giveToDoApp.click()
  await see("DoApp 接入")
  await see("campus-test / courses-web")
  const entry = button("交给 DoApp", page.getByRole("region", { name: "DoApp 接入" }))
  const form = page.getByRole("dialog", { name: "交给 DoApp" })
  const evidence = form.locator('input[name="evidenceRef"]')
  const version = form.locator('input[name="version"]')
  assert.equal(await page.getByLabel("域名", { exact: true }).inputValue(), pair.domain)
  await entry.click()
  assert.equal(await evidence.inputValue(), "801")
  assert.equal(await version.inputValue(), image)
  assert.equal(await form.getByRole("checkbox").isChecked(), false)
  await shot("04-doapp")
  await button("取消", form).click()
  await choose("配对业务系统", /图书馆/)
  await see("campus-test / books-web")
  await entry.click()
  assert.equal(await evidence.inputValue(), "")
  assert.equal(await version.inputValue(), "")
  assert.equal(await form.getByRole("checkbox").isChecked(), false)
  await button("取消", form).click()
  await page.getByText("AI 助手", { exact: true }).first().click()
  await page.waitForURL(askURL)
  await page.reload()
  await launch.click()
  await button("部署记录", dialog).click()
  await page.getByText(/#801\b/).first().waitFor()
  await button("准备回滚").first().waitFor()
  assert.equal(applies().length, 1)
  assert.ok(deliveries.some(op => op.action === "status"))
  assert.ok(deliveries.every(op => ["status", "requests"].includes(op.action) && op.instance === "node0"))
  const history = dialog.getByRole("article").filter({ hasText: "#801" })
  const event = await history.innerText()
  for (const value of [helmSession, "teaching/courses", image, "tester"]) assert.ok(event.includes(value), "history missing " + value)
  await shot("05-history")
  await button("准备回滚").first().click()
  await dialog.getByText(/修订号/).first().waitFor()
  assert.match(await dialog.innerText(), /courses/)
  assert.equal(applies().length, 1)
  await closeDialog()
  await launch.click()
  console.log("PASS Helm 显式确认后仅提交一次，读取 Deployment、ReplicaSet 及 Pod，刷新可见 #801，DoApp 无交付写入。")

  scenario = "wrong-version"
  await draft(helmRequest, "node0")
  await deploy(helmPlan, "node0")
  await see("运行核验未通过")
  await see("Deployment 镜像与计划版本不符")
  await page.getByText(/registry\.test\/courses:2\.4\.0/).first().waitFor()
  assert.equal(audit[0].status, "success")
  assert.equal(await page.getByText("运行核验通过", { exact: true }).count(), 0)
  assert.equal(await giveToDoApp.and(page.locator(":enabled")).count(), 0)
  await shot("06-version-mismatch")
  console.log("PASS 工具成功、实际镜像为 2.4.0 时未予通过，无法交付。")

  scenario = "success"
  await closeDialog()
  await switchTo("node1")
  await page.setViewportSize({ width: 390, height: 844 })
  await draft(composeRequest, "node1")
  await dialog.getByText(/内存使用率高/).first().waitFor()
  await shot("07-mobile-compose")
  await deploy(composePlan, "node1")
  await see("运行核验通过")
  await page.getByText(/courses-1 · running \/ healthy/).waitFor()
  assert.equal(calls.filter(c => c.name === "doops_shell" && c.instance === "node1").length, 1)
  assert.equal(await page.getByText(/#801\b/).count(), 0, "another target's history appeared")
  await shot("08-mobile-verified")
  await button("部署记录", dialog).click()
  await dialog.getByText(/#803\b/).waitFor()
  assert.equal(await dialog.getByText(/#801\b/).count(), 0, "Kubernetes history must not appear on the Linux target")
  await button("返回对话", dialog).click()
  await button("新建计划", dialog).click()
  const prompts = plans.length
  await button("教学选课 · teaching/courses", dialog).click()
  await dialog.getByText("/srv/courses", { exact: true }).waitFor()
  await button("部署", dialog).click()
  await dialog.getByText(/要部署哪个镜像/).waitFor()
  assert.equal(plans.length, prompts, "choosing a known service should only read its runtime")
  assert.equal(applies().length, 3)
  assert.equal(calls.filter(c => c.name === "doops_shell" && c.instance === "node1" &&
    c.args.command.includes("com.docker.compose.project.working_dir")).length, 1)
  await button("2.3.8", dialog).waitFor()
  assert.equal(await button("2.4.1", dialog).count(), 0, "current Compose version cannot be suggested as an update")
  await shot("08-mobile-business")
  await button("2.3.8", dialog).click()
  await dialog.getByText("registry.test/courses:2.3.8", { exact: true }).waitFor()
  const selected = button("确认部署", dialog)
  await selected.and(page.locator(":enabled")).waitFor()
  assert.deepEqual(metrics.at(-1), { instance: "node1", scenario, applied: 3 })
  assert.ok((await dialog.innerText()).includes("内存最新 93%，24 小时峰值 96%"))
  assert.ok(await selected.isEnabled(), "choosing a valid tag should prepare a complete plan")
  assert.equal(plans.length, prompts, "selecting an exact image tag should not invoke the model")
  assert.equal(applies().length, 3, "choosing a version must not submit it")
  await shot("08-mobile-selection")
  console.log("PASS 移动端切换 Linux 后，Compose 仅核验本目标，历史按目标隔离。")

  scenario = "unknown"
  await page.setViewportSize({ width: 1440, height: 900 })
  await closeDialog()
  await switchTo("node0")
  await draft(rollbackRequest, "node0")
  await deploy(rollbackPlan, "node0")
  await see("执行结果未确认，请核对审计和现场状态，勿重复提交。")
  assert.equal(audit[0].status, "outcome_unknown")
  assert.equal(await page.getByText("运行核验通过", { exact: true }).count(), 0)
  await shot("09-unknown")
  await page.reload()
  await launch.click()
  await button("部署记录", dialog).click()
  await page.getByText(/#804\b/).first().waitFor()
  assert.equal(applies().length, 4)
  assert.equal(new Set(applies().map(c => c.args.session_id)).size, 4)
  assert.deepEqual(kubeReads(), [...cycle, ...cycle, ...cycle])
  assert.deepEqual(kubeReads("capacity-begin").sort(), [...capacity, ...capacity].sort())
  assert.deepEqual(metrics, [
    { instance: "node0", scenario: "success", applied: 0 },
    { instance: "node0", scenario: "wrong-version", applied: 1 },
    { instance: "node1", scenario: "success", applied: 2 },
    { instance: "node1", scenario: "success", applied: 3 },
    { instance: "node0", scenario: "unknown", applied: 3 },
  ])
  console.log("PASS 回滚需要独立确认，结果未知刷新后未重放。")

  scenario = "success"
  overrides = { "doops.website": false }
  await page.goto(askURL)
  await launch.click()
  await generate.waitFor()
  assert.equal(await giveToDoApp.count(), 0)

  await page.goto(web + "/console?view=deploy&section=cicd")
  await see("GitLab CI")
  await page.goto(web + "/console?view=deploy&section=workload")
  await launch.waitFor()
  await page.waitForLoadState("networkidle")
  assert.match(page.url(), /view=console&tab=ask/)
  overrides = { "doops.delivery": false }
  await page.goto(askURL)
  await composer.waitFor()
  await page.waitForLoadState("networkidle")
  assert.equal(await launch.count(), 0, "deployment plugin disabled, chat still available")
  const existingPlans = plans.length
  await composer.fill(shortRequest)
  await composer.press("Enter")
  await page.getByText(/当前会话无法打开 AI 部署/).first().waitFor()
  assert.equal(plans.length, existingPlans, "disabled plugin must not invoke the model")
  assert.equal(applies().length, 4)
  assert.equal(await dialog.count(), 0)
  await shot("10-disabled")
  scenario = "ungranted"
  overrides = {}
  await page.goto(askURL)
  await page.waitForLoadState("networkidle")
  await see("暂无可用 Agent 目标")
  assert.equal(await launch.count(), 0)
  assert.equal(await generate.count(), 0)
  assert.equal(await page.getByText(/#801\b/).count(), 0)
  await shot("10-ungranted")
  assert.equal(applies().length, 4)
  assert.ok(deliveries.every(op => ["status", "requests"].includes(op.action)))
  for (const url of cancelled) assert.ok(completed.has(url), "cancelled read never completed " + url)
  assert.deepEqual(issues, [])
  console.log("PASS 无非预期网络错误或控制台错误，取消的重复读取均有成功响应", cancelled.length)
} catch (err) {
  await page.screenshot({ path: out + "/failure.png" })
  console.error(page.url(), (await page.locator("body").innerText()).slice(-1300), issues.slice(-10), calls.slice(-3))
  throw err
} finally {
  pendingApply?.resolve()
  pendingMetrics?.resolve()
  await browser.close()
  ws.close()
  server.close()
}
