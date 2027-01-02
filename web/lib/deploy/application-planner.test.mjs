import assert from "node:assert/strict"
import test from "node:test"
import { planApplication } from "./application-planner.ts"

const target = { cluster: "campus", instance: "site", status: "online" }
const session = { gateway: "http://127.0.0.1" }
const intent = "用 Compose 部署项目 teaching，服务 courses，目录 /srv/courses，镜像 registry.test/courses:2.4.1"
const plan = { runtime: "compose", action: "deploy", namespace: "teaching", workload: "courses", directory: "/srv/courses", version: "registry.test/courses:2.4.1" }
const signal = new AbortController().signal

test("planApplication submits only the chosen target and user intent to the isolated model action", async t => {
  const mock = t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/terminal/ai")
    assert.equal(init.method, "POST")
    assert.equal(init.signal, signal)
    const { session_id, ...data } = JSON.parse(init.body)
    assert.match(session_id, /^app-deploy-[a-f0-9-]{36}$/)
    assert.deepEqual(data, { cluster: "campus", instance: "site", question: intent, action: "application-plan" })
    return Response.json({ ok: true, plan })
  })
  const result = await planApplication(session, target, intent, signal)
  assert.deepEqual(result, plan)
  result.workload = "manually-edited"
  assert.equal(mock.mock.callCount(), 1)
})

test("plans can remain partial without a default target, runtime, action or namespace", async t => {
  t.mock.method(globalThis, "fetch", async () => Response.json({ ok: true, plan: { release: "courses" } }))
  assert.deepEqual(await planApplication(session, target, "release courses", signal), { release: "courses" })
})

test("aborted, empty, demo, offline and sensitive intents do not reach the model", async t => {
  const mock = t.mock.method(globalThis, "fetch", async () => assert.fail("unexpected network request"))
  await assert.rejects(planApplication(session, target, intent, AbortSignal.abort()), { name: "AbortError" })
  await assert.rejects(planApplication({ demo: true }, target, intent, signal), /演示会话/)
  await assert.rejects(planApplication(session, undefined, intent, signal), /在线部署目标/)
  await assert.rejects(planApplication(session, { ...target, status: "offline" }, intent, signal), /在线部署目标/)
  await assert.rejects(planApplication(session, target, "   ", signal), /部署需求/)
  for (const text of ["密码为synthetic", "https://user:example@registry.test/app", "token=synthetic"]) {
    await assert.rejects(planApplication(session, target, text, signal), /敏感内容/)
  }
  assert.equal(mock.mock.callCount(), 0)
})

test("absent model, terminal commands, fabricated values and extra fields never trigger chat or apply", async t => {
  const requests = []
  const responses = [
    Response.json({ code: "model_provider_not_configured" }, { status: 412 }),
    ...[{ commands: ["ignored"], plan }, { plan: null }, {}, { plan: "" }, { plan: [] },
      { plan: {}, commands: [] }, { plan: { target: "site" } },
      { plan: { action: "apply" } }, { plan: { namespace: "production" } }, { plan: { workload: 1 } }]
      .map(data => Response.json({ ok: true, ...data })),
  ]
  const count = responses.length
  t.mock.method(globalThis, "fetch", async path => {
    requests.push(path)
    return responses.shift()
  })
  await assert.rejects(planApplication(session, target, intent, signal), /未配置可用模型/)
  for (let i = 1; i < count; i++) await assert.rejects(planApplication(session, target, intent, signal), /无法核实/)
  assert.deepEqual(requests, Array(count).fill("/api/terminal/ai"))
})

test("the assistant can ask for missing details and retain later corrections from the same user", async t => {
  const cases = [
    ["帮我部署选课", { action: "deploy" }],
    ["把选课系统更新到 2.4.1", { action: "deploy" }],
    ["选课系统", {}],
    ["选课系统\n用 Helm 部署，release courses\n更正，release 改为 courses-v2",
      { runtime: "helm", action: "deploy", release: "courses-v2" }],
  ]
  const sent = []
  t.mock.method(globalThis, "fetch", async (path, init) => {
    assert.equal(path, "/api/terminal/ai")
    const body = JSON.parse(init.body)
    assert.equal(body.action, "application-plan")
    const [, draft] = cases[sent.length]
    sent.push(body.question)
    return Response.json({ ok: true, plan: draft })
  })
  for (const [question, draft] of cases) {
    assert.deepEqual(await planApplication(session, target, question, signal), draft)
  }
  assert.deepEqual(sent, cases.map(([question]) => question))
})
