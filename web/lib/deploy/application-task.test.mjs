import test from "node:test"
import assert from "node:assert/strict"
import { applicationHistory, applyApplication, hasExecutionReceipt, newPlan, reviewApplication } from "./application-task.ts"

const target = { key: "campus/node0", cluster: "campus", instance: "node0", mode: "kubernetes", status: "online" }
const session = { gateway: "http://127.0.0.1:49314" }
const fields = { namespace: "teaching", release: "courses", chart: "https://charts.test/courses.tgz", version: "registry.test/api:2.4.1", workload: "course-api" }
const plan = { ...newPlan(target), ...fields, credentials: "registry, chart" }
const receipt = { structuredContent: { kind: "doops.verified-mutation", outcome: "succeeded", verified: true,
  mutations: [{ tool: "doops_helm", tool_call_id: "helm-1", verified: true, status: "completed",
    result: { isError: false, structuredContent: { executionStarted: true, phase: "execution" } } }] } }

test("an explicit application plan sends only reviewed facts and separates credential references", async t => {
  const payload = { application_plan: { runtime: "helm", action: "deploy", ...fields }, credential_refs: ["registry", "chart"] }
  assert.deepEqual(reviewApplication(target, plan), payload)
  const rpc = t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/api/rpc")
    const body = JSON.parse(init.body)
    assert.equal(body.persistOnDisconnect, true)
    assert.equal(body.tool, "doops_agent_prompt")
    assert.deepEqual(body.arguments, { ...payload, session_id: "deploy-test", operation: "apply" })
    return new Response(JSON.stringify({ type: "result", result: receipt }) + "\n")
  })
  assert.equal(await applyApplication(session, target, plan, "deploy-test", new AbortController().signal), true)
  assert.equal(rpc.mock.callCount(), 1)
})

test("partial, crossed, unversioned and unsupported plans never dispatch", async t => {
  t.mock.method(globalThis, "fetch", () => assert.fail("unexpected RPC"))
  for (const bad of [{ version: "" }, { chart: "oci://repo.test/chart" }, { chart: "charts/app" }, { values: "https://u:p@charts.test/v" },
    { directory: "/srv/app" }, { action: "rollback", revision: "6" }, { credentials: "abc abc" }, { version: "api:latest" }]) {
    await assert.rejects(applyApplication(session, target, { ...plan, ...bad }, "test", new AbortController().signal))
  }
  const linux = { ...target, mode: "linux" }
  const rollback = { ...newPlan(linux), action: "rollback", directory: "/srv/app", namespace: "teaching", workload: "api", version: "repo.test/api:1" }
  assert.equal(reviewApplication(linux, rollback).application_plan.action, "rollback")
  assert.throws(() => reviewApplication(target, rollback))
  assert.throws(() => reviewApplication(linux, { ...rollback, directory: "/srv/../home" }))
  assert.throws(() => reviewApplication(linux, { ...rollback, version: "" }))
})

test("text, wrong tools and unconfirmed runs do not constitute execution receipts", () => {
  assert.equal(hasExecutionReceipt("成功", "helm"), false)
  assert.equal(hasExecutionReceipt(receipt, "helm"), true)
  assert.equal(hasExecutionReceipt(receipt, "compose"), false)
  const invalid = structuredClone(receipt)
  invalid.structuredContent.mutations[0].result.structuredContent.executionStarted = false
  assert.equal(hasExecutionReceipt(invalid, "helm"), false)
  invalid.structuredContent.mutations = [{ tool: "Bash", tool_call_id: "run", verified: true, status: "completed", exit_code: 0 }]
  assert.equal(hasExecutionReceipt(invalid, "compose"), true)
  invalid.structuredContent.outcome = "unknown"
  assert.equal(hasExecutionReceipt(invalid, "compose"), false)
})

test("deployment history selects only this target and exact deployment audit summaries", async t => {
  const event = { id: 81, action: "exec", ...target, session: "deploy-x",
    command_summary: "doops_agent_prompt operation=apply skill=k8s deployment=helm action=deploy namespace=teaching release=courses workload=course-api version=registry.test/api:2.4.1" }
  t.mock.method(globalThis, "fetch", async () => Response.json({ events: [event, { ...event, instance: "other" },
    { ...event, command_summary: "doops_agent_prompt operation=apply skill=k8s" }, { ...event, action: "ask" }] }))
  const result = await applicationHistory(session, target)
  assert.equal(result.length, 1)
  assert.equal(result[0].plan.version, fields.version)
  assert.equal(result[0].plan.credentials, "")
  assert.equal(result[0].plan.chart, "")
})

import { deploymentReply, matchCandidate, nextQuestion, runtimeFor, versionChoices } from "./application-dialogue.ts"

test("short answers use the pending question, and ambiguous assets are never selected", () => {
  const item = { name: "教学选课", deployment: { namespace: "teaching", application: "course" } }
  const other = { ...item, deployment: { ...item.deployment, namespace: "archive" } }
  assert.equal(matchCandidate([item, other], "帮我部署教学选课", {}), undefined)
  assert.equal(matchCandidate([item, other], "帮我部署教学选课", { namespace: "teaching" }), item)
  assert.equal(matchCandidate([item], "帮我部署", {}), undefined)
  assert.equal(runtimeFor({ ...target, mode: "linux", kubernetes_available: true }), undefined)
  const facts = { action: "deploy", runtime: "helm" }
  assert.equal(deploymentReply(facts, "teaching"), "命名空间 teaching")
  facts.namespace = "teaching"
  assert.equal(deploymentReply(facts, "courses"), "Release courses")
  facts.release = "courses"
  assert.match(nextQuestion(target, facts).question, /Chart/)
  assert.equal(deploymentReply(facts, fields.chart), "Chart " + fields.chart)
  assert.equal(deploymentReply({ ...facts, action: "rollback" }, "6"), "修订号 6")
  assert.equal(nextQuestion(target, { ...facts, ...fields }).plan.version, fields.version)
  assert.equal(nextQuestion(target, { ...facts, action: "rollback" }).plan, undefined)
})

test("version choices require one active repository on the selected target with one observed image", async t => {
  const repo = { ...target, id: "r", registry: "registry.test", repository: "api", stale: false,
    tags: ["latest", "2.4.1", "2.3.8", "2.3.8"].map(name => ({ name })) }
  const repositories = [repo, { ...repo, instance: "other" }, { ...repo, stale: true }]
  const mock = t.mock.method(globalThis, "fetch", async () => Response.json({ repositories }))
  const select = refs => versionChoices(target, refs, new AbortController().signal)
  assert.deepEqual(await select([fields.version, "other:1"]), [])
  assert.equal(mock.mock.callCount(), 0)
  assert.deepEqual(await select([fields.version]), [{ tag: "2.3.8", version: "registry.test/api:2.3.8" }])
  repositories.push({ ...repo, id: "duplicate" })
  assert.deepEqual(await select([fields.version]), [])
})
