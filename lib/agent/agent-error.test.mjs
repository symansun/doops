import assert from "node:assert/strict"
import test from "node:test"
import { AGENT_BUSY_TEXT, AGENT_MODEL_MISSING_HINT, agentBusyView, agentErrorMessage, agentTurnRunning, classifyAgentAdmission, createErrorMaskedRuntime, createVisibilityScopedRuntime } from "./agent-error.ts"

test("agentErrorMessage drops the transport code and explains a missing model", () => {
  const cases = [
    { name: "missing model with connect prefix", raw: "[unavailable] Gateway 还没有可下发到该节点的模型", want: AGENT_MODEL_MISSING_HINT },
    { name: "missing model without prefix", raw: "Gateway 还没有可下发到该节点的模型", want: AGENT_MODEL_MISSING_HINT },
    { name: "other prefixed error keeps its text", raw: "[failed_precondition] 目标 Agent 不支持结构化 ACP 事件协议，必须升级 Agent", want: "目标 Agent 不支持结构化 ACP 事件协议，必须升级 Agent" },
    { name: "model connection down", raw: "[unavailable] DoAgent 模型连接不可用", want: "DoAgent 模型连接不可用" },
    { name: "sensitive prompt category", raw: "-32003 sensitive_prompt_blocked", want: "提示词包含敏感内容，已被 Gateway 拦截。请修改提示词，或联系管理员调整敏感词规则或白名单" },
    { name: "sensitive prompt category without the RPC code", raw: "sensitive_prompt_blocked", want: "提示词包含敏感内容，已被 Gateway 拦截。请修改提示词，或联系管理员调整敏感词规则或白名单" },
    { name: "plain message unchanged", raw: "智能体请求失败 (500)", want: "智能体请求失败 (500)" },
    { name: "bracket inside text is kept", raw: "请求 [abc] 失败", want: "请求 [abc] 失败" },
    { name: "prefix only", raw: "[unavailable]", want: "智能体连接失败" },
    { name: "null", raw: null, want: null },
    { name: "empty", raw: "  ", want: null },
  ]
  for (const c of cases) {
    assert.equal(agentErrorMessage(c.raw), c.want, c.name)
  }
  // DoAgent models come only from the Gateway-materialized modelProvider credential,
  // so the hint points at credentials, never at the config center's settings.json writer.
  assert.match(AGENT_MODEL_MISSING_HINT, /该目标还没有绑定 DoAgent 模型/)
  assert.match(AGENT_MODEL_MISSING_HINT, /「凭据」.*绑定并激活 modelProvider 凭据/)
  assert.doesNotMatch(AGENT_MODEL_MISSING_HINT, /配置中心/)
  assert.doesNotMatch(AGENT_MODEL_MISSING_HINT, /\[unavailable\]/)

  // Deduplicate repeated doagent_tool_failed entries instead of repeating the same code 11 times.
  assert.equal(
    agentErrorMessage(
      "doagent_tool_failed: mcp_doops_k8s_read: mcp_tool_error; mcp_doops_k8s_read: mcp_tool_error; mcp_doops_web_read: mcp_tool_error; mcp_doops_k8s_read: mcp_tool_error",
    ),
    "Agent 工具执行失败：mcp_doops_k8s_read: mcp_tool_error (×3)；mcp_doops_web_read: mcp_tool_error",
  )
})

// One classifier for every page: a page never parses protocol text itself, and the retry policy is
// part of that classifier rather than something each page guesses.
test("the admission classifier maps every wire category and its retry policy", () => {
  const cases = [
    { name: "queued, no transport prefix", raw: "doagent_prompt_queued", want: { kind: "queued", retryable: true, needsMutationRecheck: false } },
    { name: "queued after a transport prefix", raw: "[unavailable] doagent_prompt_queued", want: { kind: "queued", retryable: true, needsMutationRecheck: false } },
    { name: "queued as the CLI relays it", raw: "remote error: doagent_prompt_queued", want: { kind: "queued", retryable: true, needsMutationRecheck: false } },
    // An older Gateway wraps a pre-admission answer in the unknown outcome. That fail-closed
    // mutation gate wins over the inner token: never retry, always recheck the target.
    { name: "unknown wrapper beats queued", raw: "-32008 execution_outcome_unknown: remote error: doagent_prompt_queued", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "unknown wrapper beats queued without the RPC code", raw: "execution_outcome_unknown: remote error: doagent_prompt_queued", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "queue cleanup was never confirmed", raw: "doagent_prompt_queue_cleanup_unknown", want: { kind: "queue_cleanup_unknown", retryable: false, needsMutationRecheck: true } },
    { name: "queue cleanup relayed by the CLI", raw: "remote error: doagent_prompt_queue_cleanup_unknown: queue entry may still run", want: { kind: "queue_cleanup_unknown", retryable: false, needsMutationRecheck: true } },
    { name: "unknown wrapper beats cleanup", raw: "execution_outcome_unknown: doagent_prompt_queue_cleanup_unknown", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "empty prompt", raw: "doagent_prompt_no_prompt", want: { kind: "no_prompt", retryable: false, needsMutationRecheck: false } },
    { name: "empty prompt rejected before admission", raw: "-32602 doagent_prompt_no_prompt", want: { kind: "no_prompt", retryable: false, needsMutationRecheck: false } },
    { name: "pre-admission rejection", raw: "doagent_prompt_rejected", want: { kind: "rejected", retryable: false, needsMutationRecheck: false } },
    { name: "rejection relayed as a remote error", raw: "remote error: doagent_prompt_rejected", want: { kind: "rejected", retryable: false, needsMutationRecheck: false } },
    { name: "outcome unknown", raw: "execution_outcome_unknown", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "missing prompt turn id", raw: "-32008 execution_outcome_unknown: prompt_turn_id_missing", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "apply outcome unknown from the receipt code", raw: "Gateway 已断开，远端终态未确认", code: "doops_apply_outcome_unknown", want: { kind: "unknown", retryable: false, needsMutationRecheck: true } },
    { name: "Gateway busy answer is not an admission category", raw: "target busy: dev/node", want: { kind: "other", retryable: false, needsMutationRecheck: false } },
    { name: "Chinese legacy wording is not a wire category", raw: "缺少 DoAgent turn_finished 终态，执行结果未确认", want: { kind: "other", retryable: false, needsMutationRecheck: false } },
    { name: "another failure", raw: "doagent_execution_failed", want: { kind: "other", retryable: false, needsMutationRecheck: false } },
    { name: "a longer token does not match a shorter category", raw: "doagent_prompt_queued_extra", want: { kind: "other", retryable: false, needsMutationRecheck: false } },
    { name: "empty", raw: "", want: { kind: "other", retryable: false, needsMutationRecheck: false } },
    { name: "null", raw: null, want: { kind: "other", retryable: false, needsMutationRecheck: false } },
  ]
  for (const c of cases) {
    assert.deepEqual(classifyAgentAdmission(c.raw, c.code), c.want, c.name)
  }
  // The two policies a page must never confuse: queued may retry (new session), unknown may not.
  assert.equal(classifyAgentAdmission("doagent_prompt_queued").retryable, true)
  assert.equal(classifyAgentAdmission("execution_outcome_unknown: remote error: doagent_prompt_queued").retryable, false)
  assert.equal(classifyAgentAdmission("execution_outcome_unknown: remote error: doagent_prompt_queued").needsMutationRecheck, true)
  // The exact wire categories the Gateway emits (backend/agent/internal/server/doagent_prompt_admission.go).
  for (const category of ["doagent_prompt_queued", "doagent_prompt_queue_cleanup_unknown", "doagent_prompt_no_prompt", "doagent_prompt_rejected"]) {
    assert.notEqual(classifyAgentAdmission(category).kind, "other", category)
  }
})

function fakeRuntime(initial) {
  const listeners = new Set()
  let snapshot = initial
  return {
    calls: [],
    getSnapshot() { return snapshot },
    subscribe(_sessionId, listener) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    open(sessionId) { this.calls.push(["open", sessionId]); return Promise.resolve() },
    close(sessionId) { this.calls.push(["close", sessionId]) },
    set(next) {
      snapshot = next
      for (const listener of [...listeners]) listener()
    },
    listenerCount() { return listeners.size },
  }
}

test("a hidden assistant does not report its connection error", () => {
  const failed = { sessionId: "s", connection: "disconnected", status: "launching", error: AGENT_MODEL_MISSING_HINT }
  const healthy = { sessionId: "s", connection: "connected", status: "idle", error: null }
  const cases = [
    { name: "hidden failed session shows no error", visible: false, snapshot: failed, want: null },
    { name: "visible failed session shows the error", visible: true, snapshot: failed, want: AGENT_MODEL_MISSING_HINT },
    { name: "hidden healthy session unchanged", visible: false, snapshot: healthy, want: null },
    { name: "visible healthy session unchanged", visible: true, snapshot: healthy, want: null },
  ]
  for (const c of cases) {
    const source = fakeRuntime(c.snapshot)
    const { runtime } = createVisibilityScopedRuntime(source, c.visible)
    const got = runtime.getSnapshot("s")
    assert.equal(got.error, c.want, c.name)
    assert.equal(got.connection, c.snapshot.connection, c.name)
    if (!c.snapshot.error || c.visible) assert.equal(got, c.snapshot, `${c.name}: passes the source snapshot through`)
  }
})

test("visibility changes notify subscribers and keep snapshots stable", () => {
  const failed = { sessionId: "s", connection: "disconnected", error: "该目标还没有绑定模型" }
  const source = fakeRuntime(failed)
  const scoped = createVisibilityScopedRuntime(source, false)
  let notified = 0
  const unsubscribe = scoped.runtime.subscribe("s", () => { notified += 1 })

  const first = scoped.runtime.getSnapshot("s")
  assert.equal(first.error, null)
  assert.equal(scoped.runtime.getSnapshot("s"), first, "same object until the source changes")

  scoped.setVisible(false)
  assert.equal(notified, 0, "no-op visibility change does not notify")
  scoped.setVisible(true)
  assert.equal(notified, 1)
  assert.equal(scoped.runtime.getSnapshot("s").error, "该目标还没有绑定模型")

  scoped.setVisible(false)
  assert.equal(notified, 2)
  source.set({ ...failed, error: "另一条错误" })
  assert.equal(notified, 3, "source updates still reach subscribers")
  assert.equal(scoped.runtime.getSnapshot("s").error, null)

  unsubscribe()
  assert.equal(source.listenerCount(), 0)
  scoped.setVisible(true)
  assert.equal(notified, 3, "unsubscribed listener is not called")
})

test("the scoped runtime forwards lifecycle calls with stable bound methods", async () => {
  const source = fakeRuntime({ sessionId: "s", connection: "connecting", error: null })
  const { runtime } = createVisibilityScopedRuntime(source, false)
  assert.equal(runtime.open, runtime.open, "bound method identity is stable")
  await runtime.open("s")
  runtime.close("s")
  assert.deepEqual(source.calls, [["open", "s"], ["close", "s"]])
})

test("createErrorMaskedRuntime preserves class prototype methods through Proxy and masks matching errors", async () => {
  class ClassBackedRuntime {
    constructor(initial) {
      this.current = initial
      this.calls = []
    }
    getSnapshot() {
      return this.current
    }
    subscribe() {
      return () => {}
    }
    open(sessionId) {
      this.calls.push(["open", sessionId])
      return Promise.resolve()
    }
    close(sessionId) {
      this.calls.push(["close", sessionId])
    }
  }

  const rawMissing = { sessionId: "s1", connection: "disconnected", error: AGENT_MODEL_MISSING_HINT }
  const instance = new ClassBackedRuntime(rawMissing)
  const { runtime: scoped } = createVisibilityScopedRuntime(instance, true)
  const masked = createErrorMaskedRuntime(scoped, (err) => err === AGENT_MODEL_MISSING_HINT)

  // Regression guard: object spread ({ ...runtime }) drops class prototype methods
  // such as open/close and crashes AgentWorkspace with "runtime.open is not a function".
  assert.equal(typeof masked.open, "function")
  assert.equal(masked.open, masked.open, "bound prototype method identity stays stable")
  await masked.open("s1")
  masked.close("s1")
  assert.deepEqual(instance.calls, [["open", "s1"], ["close", "s1"]])

  const snap1 = masked.getSnapshot("s1")
  assert.equal(snap1.error, null)
  assert.equal(masked.getSnapshot("s1"), snap1, "referential stability for useSyncExternalStore")

  const otherErr = { sessionId: "s1", connection: "disconnected", error: "网络超时" }
  instance.current = otherErr
  assert.equal(masked.getSnapshot("s1"), otherErr, "non-matching errors pass through untouched")
})

// Consolidated from lib/agent-busy-banner.test.mjs
{
  const running = { status: "running", items: [], interactions: [] }
  const idle = { status: "idle", items: [{ kind: "message", role: "assistant", status: "complete" }], interactions: [] }

  test("运行中的回合在其他标签页给出停止入口", () => {
    assert.deepEqual(agentBusyView(running, "terminal"), {
      text: AGENT_BUSY_TEXT,
      stopLabel: "停止 AI 任务",
      openLabel: "查看",
    })
  })

  test("停在 AI 助手或终端已展开同屏 AI 侧栏时不重复提示：输入框自带停止按钮", () => {
    assert.equal(agentBusyView(running, "ask"), null)
    assert.equal(agentBusyView(running, "terminal", true), null)
    assert.ok(agentBusyView(running, "terminal", false))
  })

  test("待处理的用户消息也算运行中", () => {
    const pending = { status: "ready", items: [{ kind: "message", role: "user", status: "pending" }], interactions: [] }
    assert.equal(agentTurnRunning(pending), true)
    assert.ok(agentBusyView(pending, "overview"))
  })

  test("等待用户处理的交互也会挡住其他页面", () => {
    const needsInput = {
      status: "ready",
      items: [],
      interactions: [{ status: "pending" }, { status: "complete" }],
    }
    assert.equal(agentTurnRunning(needsInput), true)
    assert.equal(agentTurnRunning({ ...needsInput, interactions: [{ status: "running" }] }), true)
  })

  test("空闲会话不显示提示", () => {
    assert.equal(agentTurnRunning(idle), false)
    assert.equal(agentBusyView(idle, "terminal"), null)
    assert.equal(agentBusyView(null, "terminal"), null)
    assert.equal(agentBusyView(undefined, "overview"), null)
  })
}
