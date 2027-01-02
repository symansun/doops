import assert from "node:assert/strict"
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"
import test, { after } from "node:test"
import { fileURLToPath, pathToFileURL } from "node:url"
import TypeScript from "typescript"

const root = fileURLToPath(new URL("../../", import.meta.url))
const fixture = mkdtempSync(join(root, ".agent-session-transport-test-"))
const compiled = new Map()
after(() => rmSync(fixture, { recursive: true, force: true }))

function sourceModule(filename) {
  filename = resolve(filename)
  if (compiled.has(filename)) return compiled.get(filename)
  const output = join(fixture, `${compiled.size}.mjs`)
  const url = pathToFileURL(output).href
  compiled.set(filename, url)
  let javascript = TypeScript.transpile(readFileSync(filename, "utf8"), {
    module: TypeScript.ModuleKind.ESNext,
    target: TypeScript.ScriptTarget.ES2022,
  })
  const parsed = TypeScript.createSourceFile(output, javascript, TypeScript.ScriptTarget.ES2022, true)
  const specifiers = []
  const visit = (node) => {
    if ((TypeScript.isImportDeclaration(node) || TypeScript.isExportDeclaration(node)) && node.moduleSpecifier && TypeScript.isStringLiteral(node.moduleSpecifier)) {
      specifiers.push(node.moduleSpecifier)
    } else if (TypeScript.isCallExpression(node) && node.expression.kind === TypeScript.SyntaxKind.ImportKeyword && node.arguments[0] && TypeScript.isStringLiteral(node.arguments[0])) {
      specifiers.push(node.arguments[0])
    }
    TypeScript.forEachChild(node, visit)
  }
  visit(parsed)
  for (const specifier of specifiers.sort((a, b) => b.pos - a.pos)) {
    const raw = specifier.text
    if (!raw.startsWith(".")) continue
    const target = resolve(dirname(filename), raw)
    const replacement = raw.endsWith(".json")
      ? pathToFileURL(target).href
      : sourceModule(target.endsWith(".ts") ? target : `${target}.ts`)
    javascript = javascript.slice(0, specifier.getStart(parsed)) + JSON.stringify(replacement) + javascript.slice(specifier.end)
  }
  writeFileSync(output, javascript)
  return url
}

const {
  metadataSessionId,
  reconcileHistoryForAttach,
  resolveMetadataModel,
} = await import(sourceModule(join(root, "lib/agent/doops-acp-transport.ts")))
const { createDoopsAgentUiRuntime, deploymentIntentFromText, isDoopsAgentSessionBusy } = await import(sourceModule(join(root, "lib/agent/agent-ui-runtime.ts")))

function ndjsonResponse(frames) {
  const body = `${frames.map((frame) => JSON.stringify(frame)).join("\n")}\n`
  return new Response(body, { status: 200, headers: { "Content-Type": "application/x-ndjson; charset=utf-8" } })
}

test("resolveMetadataModel validates ACP protocol and handles legacy unconfigured sentinel", () => {
  assert.equal(
    resolveMetadataModel({
      event_schema: "doops.sh/acp-events/v1",
      event_formats: ["acp"],
      status: "connected",
      model: "openai/qwen4:35b-a3b",
    }),
    "openai/qwen4:35b-a3b",
  )
  assert.equal(
    resolveMetadataModel({
      event_schema: "doops.sh/acp-events/v1",
      event_formats: ["acp"],
      status: "connected",
      provider: "openai",
      model: "openai/unconfigured",
      metadata: { model: "unconfigured" },
      channel_status: { settings: { status: "ok" }, api_key: { status: "ok" }, acp: { status: "ok" } },
      models: ["openai/gpt-5"],
    }),
    "openai/gpt-5",
  )
  assert.throws(
    () => resolveMetadataModel({ event_schema: "legacy", event_formats: [] }),
    /不支持结构化 ACP 事件协议/,
  )
  assert.throws(
    () => resolveMetadataModel({
      event_schema: "doops.sh/acp-events/v1",
      event_formats: ["acp"],
      status: "awaiting_model_provider",
      model: "unconfigured",
    }),
    /Gateway 还没有可下发到该节点的模型/,
  )
})

test("createDoopsAgentUiRuntime streams ACP updates directly over /api/rpc and hydrates history without Next.js HostedSession", { timeout: 10_000 }, async (t) => {
  const rpcBodies = []
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(String(url), "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))
    rpcBodies.push(body)
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                history_schema: "doops.sh/agent-history/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "history") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                schema: "doops.sh/agent-history/v1",
                messages: [
                  { role: "user", content: "历史问题" },
                  { role: "assistant", content: "历史回答" },
                ],
                truncated: false,
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    return ndjsonResponse([
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-1", status: "inProgress" }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "doops_notice",
          turnId: "t-1",
          content: { type: "text", text: "发现主机巡检 Skill，加载其说明。" },
        }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "agent_message_chunk",
          turnId: "t-1",
          content: [{ type: "text", text: "实时 ACP 回复" }],
        }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-1", status: "completed", stopReason: "end_turn" }),
      },
      { type: "result", result: { content: [{ type: "text", text: "实时 ACP 回复" }] } },
      { type: "done" },
    ])
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "prod-east", instance: "admin", key: "prod-east/admin" },
    sessionId: "console-live-1",
  })
  try {
    await runtime.open("console-live-1")
    const opened = runtime.getSnapshot("console-live-1")
    assert.equal(opened.connection, "connected")
    assert.equal(opened.status, "idle")
    assert.equal(opened.configuration.find((c) => c.id === "model")?.value, "openai/qwen4:35b-a3b")
    assert.equal(opened.items.some((item) => item.kind === "message" && item.text.includes("历史回答")), true)

    await runtime.sendMessage("console-live-1", "cmd-1", { text: "检查集群" })
    const after = runtime.getSnapshot("console-live-1")
    assert.equal(after.status, "idle")
    assert.equal(isDoopsAgentSessionBusy(after), false)
    assert.equal(after.items.some((item) => item.kind === "message" && item.role === "assistant" && item.text.includes("实时 ACP 回复")), true)
    assert.equal(after.items.some((item) => item.kind === "system" && `${item.title ?? ""}${item.detail ?? ""}`.includes("Skill")), false)
    assert.equal(rpcBodies.some((b) => b.arguments?.instruction === "检查集群" && b.arguments?.event_format === "acp"), true)
  } finally {
    runtime.close("console-live-1")
  }
})

test("createDoopsAgentUiRuntime routes control-plane asset cleanup prompts to /api/control-plane/ai/plan without stalling the node agent", { timeout: 10_000 }, async (t) => {
  const requestedPaths = []
  let receivedPlanPayload = null
  t.mock.method(globalThis, "fetch", async (input, init) => {
    const url = String(input)
    requestedPaths.push(url)
    if (url.endsWith("/api/control-plane/ai/plan")) {
      const body = JSON.parse(String(init?.body || "{}"))
      assert.match(body.message, /https:\/\/git\.example\.edu/)
      return new Response(
        JSON.stringify({
          ok: true,
          planner: "deterministic",
          explanation: "已定位到对应网站探活资产",
          plans: [
            {
              action: "business_system.remove_website",
              title: "移除网站探活入口：https://git.example.edu/",
              summary: "从业务系统「代码仓库」移除网站 https://git.example.edu/",
              risk: "medium",
              permitted: true,
              expected_revision: 1,
              params: { asset_id: "site-git.example.edu", url: "https://git.example.edu/" },
              impact: ["不再对该站点发起探活"],
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      )
    }
    const body = JSON.parse(String(init?.body || "{}"))
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [
              {
                type: "text",
                text: JSON.stringify({
                  status: "connected",
                  provider: "openai",
                  model: "openai/qwen4:35b-a3b",
                  event_schema: "doops.sh/acp-events/v1",
                  event_formats: ["acp"],
                }),
              },
            ],
          },
        },
        { type: "done" },
      ])
    }
    return ndjsonResponse([
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-2", status: "inProgress" }) },
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "agent_message_chunk", turnId: "t-2", content: [{ type: "text", text: "节点 Agent 已接手" }] }) },
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-2", status: "completed", stopReason: "end_turn" }) },
      { type: "result", result: { content: [{ type: "text", text: "节点 Agent 已接手" }] } },
      { type: "done" },
    ])
  })

  let bypassOnce = false
  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-cp-1",
    onControlPlanePlan: (payload) => {
      receivedPlanPayload = payload
    },
    shouldBypassControlPlane: () => {
      if (bypassOnce) {
        bypassOnce = false
        return true
      }
      return false
    },
  })
  try {
    await runtime.open("console-cp-1")
    await runtime.sendMessage("console-cp-1", "cmd-cp-1", { text: "https://git.example.edu 清理这个资产" })
    assert.equal(requestedPaths.includes("/api/control-plane/ai/plan"), true)
    assert.equal(receivedPlanPayload?.result.plans.length, 1)
    const afterPlan = runtime.getSnapshot("console-cp-1")
    assert.equal(afterPlan.status, "idle")
    assert.equal(
      afterPlan.items.some((item) => item.kind === "message" && item.role === "assistant" && item.text.includes("受控变更计划")),
      true,
    )

    // Escape hatch: forwarding the same prompt with bypass reaches the node Agent.
    bypassOnce = true
    await runtime.sendMessage("console-cp-1", "cmd-cp-2", { text: "https://git.example.edu 清理这个资产" })
    const afterBypass = runtime.getSnapshot("console-cp-1")
    assert.equal(
      afterBypass.items.some((item) => item.kind === "message" && item.role === "assistant" && item.text.includes("节点 Agent 已接手")),
      true,
    )
  } finally {
    runtime.close("console-cp-1")
  }
})

test("demo mode queued follow-up auto-drains, apply extension settles to completed, and read-only refuses mutations", { timeout: 10_000 }, async (t) => {
  t.mock.method(globalThis, "fetch", () => assert.fail("demo mode must not reach the Gateway"))
  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "demo://local", demo: true, username: "synthetic-user" },
    target: { cluster: "test", instance: "node", key: "test/node" },
    sessionId: "demo-queue-drain",
  })
  try {
    await runtime.open("demo-queue-drain")
    const sendPromise = runtime.sendMessage("demo-queue-drain", "turn-1", { text: "先查一下集群状态" })
    runtime.enqueueMessage?.("demo-queue-drain", "turn-2", { text: "顺便检查 cloud-portal" })
    await sendPromise
    for (let attempt = 0; attempt < 200; attempt++) {
      const snap = runtime.getSnapshot("demo-queue-drain")
      const messages = snap.items.filter((item) => item.kind === "message")
      if (messages.length >= 4 && snap.status === "idle" && (snap.queue?.items.length ?? 0) === 0) break
      await new Promise((resolve) => setTimeout(resolve, 20))
    }
    const final = runtime.getSnapshot("demo-queue-drain")
    assert.equal(final.status, "idle")
    assert.equal(final.queue?.items.length ?? 0, 0)
    const messages = final.items.filter((item) => item.kind === "message")
    assert.equal(messages.some((item) => item.role === "user" && item.text.includes("cloud-portal")), true)
    assert.equal(messages.filter((item) => item.role === "assistant" && item.status === "completed").length >= 2, true)

    await runtime.executeExtension("demo-queue-drain", "apply-1", {
      namespace: "doops.operations",
      semanticType: "apply",
      schemaVersion: "1",
      payload: { input: {} },
    })
    const applied = runtime.getSnapshot("demo-queue-drain")
    assert.equal(applied.status, "completed")
  } finally {
    runtime.close("demo-queue-drain")
  }

  const roRuntime = createDoopsAgentUiRuntime({
    session: { gateway: "demo://local", demo: true, username: "synthetic-user" },
    target: { cluster: "test", instance: "node", key: "test/node" },
    sessionId: "deploy-old1",
    readOnly: true,
  })
  try {
    await roRuntime.open("deploy-old1")
    const snap = roRuntime.getSnapshot("deploy-old1")
    assert.equal(snap.capabilities.sendMessage, false)
    assert.equal(snap.capabilities.extensions.length, 0)
  } finally {
    roRuntime.close("deploy-old1")
  }
})

test("completed interactive ask turn with assistant answer does not flash doagent_tool_failed error", async () => {
  const { shouldTreatCompletedAskToolFailureAsSuccess } = await import("./agent-error.ts")
  assert.equal(
    shouldTreatCompletedAskToolFailureAsSuccess({
      failure: "doagent_tool_failed: mcp_doops_k8s_read: mcp_tool_error",
      isExtension: false,
      turnFinished: true,
      assistantTextReceived: true,
      uncertain: false,
      canceled: false,
    }),
    true,
  )
  // Apply extension, timeout, missing answer, or uncertain outcome must NEVER be downgraded.
  assert.equal(
    shouldTreatCompletedAskToolFailureAsSuccess({
      failure: "doagent_tool_failed: mcp_doops_k8s_read: mcp_tool_error",
      isExtension: true,
      turnFinished: true,
      assistantTextReceived: true,
      uncertain: false,
      canceled: false,
    }),
    false,
  )
  assert.equal(
    shouldTreatCompletedAskToolFailureAsSuccess({
      failure: "doagent_tool_timeout: Bash: tool_timeout",
      isExtension: false,
      turnFinished: true,
      assistantTextReceived: true,
      uncertain: false,
      canceled: false,
    }),
    false,
  )
  assert.equal(
    shouldTreatCompletedAskToolFailureAsSuccess({
      failure: "doagent_tool_failed: mcp_doops_k8s_read: mcp_tool_error",
      isExtension: false,
      turnFinished: true,
      assistantTextReceived: false,
      uncertain: false,
      canceled: false,
    }),
    false,
  )
})

test("metadataSessionId isolates metadata probes from the active session lock and reconcileHistoryForAttach prevents duplicates", () => {
  assert.equal(metadataSessionId("console-o98yuy38"), "console-o98yuy38-meta")
  assert.equal(metadataSessionId("console-o98yuy38-meta"), "console-o98yuy38-meta")
  assert.equal(metadataSessionId("a".repeat(140)).length, 128)
  assert.equal(metadataSessionId("a".repeat(140)).endsWith("-meta"), true)

  const baseProbe = {
    request_id: "ask-active-1",
    execution_id: "ask-active-1",
    instruction: "全集群巡检",
    is_extension: false,
    buffer_truncated: false,
    has_output_events: true,
    started_at: Date.now(),
  }

  // Case 1: active turn user + partial tools already in history -> keep prior turns + active user, drop partial tools so replay has zero duplicates.
  const trimmed = reconcileHistoryForAttach(
    [
      { id: "h-1", kind: "message", role: "user", text: "上一轮问题", status: "completed", occurredAt: "2026-12-14T00:00:00Z" },
      { id: "h-2", kind: "message", role: "assistant", text: "上一轮回答", status: "completed", occurredAt: "2026-12-14T00:00:01Z" },
      { id: "h-3", kind: "message", role: "user", text: "全集群巡检", status: "completed", occurredAt: "2026-12-14T00:01:00Z" },
      { id: "h-4", kind: "tool", toolCallId: "tc-1", toolName: "Bash", title: "Bash", status: "completed", occurredAt: "2026-12-14T00:01:02Z" },
    ],
    baseProbe,
  )
  assert.equal(trimmed.skipReplay, false)
  assert.deepEqual(trimmed.items.map((item) => item.id), ["h-1", "h-2", "h-3"])

  // Case 2: active turn not yet flushed to history -> preserve prior turn and synthesize one user bubble.
  const synthesized = reconcileHistoryForAttach(
    [
      { id: "h-1", kind: "message", role: "user", text: "上一轮问题", status: "completed", occurredAt: "2026-12-14T00:00:00Z" },
      { id: "h-2", kind: "message", role: "assistant", text: "上一轮回答", status: "completed", occurredAt: "2026-12-14T00:00:01Z" },
    ],
    { ...baseProbe, has_output_events: false },
  )
  assert.equal(synthesized.skipReplay, false)
  assert.equal(synthesized.items.length, 3)
  assert.equal(synthesized.items[2].kind, "message")
  assert.equal(synthesized.items[2].role, "user")
  assert.equal(synthesized.items[2].text, "全集群巡检")

  // Case 3: buffer truncated -> preserve history as-is and stream only new live events.
  const truncated = reconcileHistoryForAttach(
    [
      { id: "h-3", kind: "message", role: "user", text: "全集群巡检", status: "completed", occurredAt: "2026-12-14T00:01:00Z" },
      { id: "h-4", kind: "tool", toolCallId: "tc-1", toolName: "Bash", title: "Bash", status: "completed", occurredAt: "2026-12-14T00:01:02Z" },
    ],
    { ...baseProbe, buffer_truncated: true },
  )
  assert.equal(truncated.skipReplay, true)
  assert.deepEqual(truncated.items.map((item) => item.id), ["h-3", "h-4"])
})

test("createDoopsAgentUiRuntime re-attaches via Agent status/attach after refresh without duplicates and stops via Agent cancel", { timeout: 10_000 }, async (t) => {
  const seenBodies = []
  const encoder = new TextEncoder()
  let pushLiveFrames = () => {}
  let finishAttachStream = () => {}
  let canceledTurnId = null

  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(String(url), "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))
    seenBodies.push(body)

    if (body.arguments?.mode === "metadata") {
      assert.equal(body.arguments.session_id, "console-refresh-1-meta")
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                history_schema: "doops.sh/agent-history/v1",
                live_turn_schema: "doops.sh/agent-live-turn/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }

    if (body.arguments?.mode === "status") {
      assert.equal(body.arguments.session_id, "console-refresh-1")
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                active: true,
                turn_id: "ask-bg-1",
                execution_id: "ask-bg-1",
                instruction: "全集群巡检",
                is_extension: false,
                buffer_truncated: false,
                has_output_events: true,
                latest_seq: 2,
                started_at: Date.now(),
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }

    if (body.arguments?.mode === "history") {
      assert.equal(body.arguments.session_id, "console-refresh-1")
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                schema: "doops.sh/agent-history/v1",
                messages: [
                  { role: "user", content: "先看下节点" },
                  { role: "assistant", content: "节点全部 Ready" },
                  { role: "user", content: "全集群巡检" },
                  {
                    role: "assistant",
                    tool_calls: [{ id: "tc-1", name: "Bash", arguments: "{\"command\":\"kubectl get nodes\"}" }],
                  },
                  { role: "tool", tool_call_id: "tc-1", name: "Bash", content: "node-1 Ready" },
                ],
                truncated: false,
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }

    if (body.arguments?.mode === "attach") {
      assert.equal(body.arguments.turn_id, "ask-bg-1")
      assert.equal(body.arguments.skip_replay, undefined)
      const stream = new ReadableStream({
        start(controller) {
          const enqueue = (frame) => controller.enqueue(encoder.encode(`${JSON.stringify(frame)}\n`))
          enqueue({ type: "heartbeat" })
          enqueue({
            type: "output",
            kind: "turn_attached",
            data: JSON.stringify({ turn_id: "ask-bg-1", execution_id: "ask-bg-1", latest_seq: 2 }),
          })
          enqueue({
            type: "output",
            kind: "acp_update",
            seq: 1,
            data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-bg", status: "inProgress" }),
          })
          enqueue({
            type: "output",
            kind: "acp_update",
            seq: 2,
            data: JSON.stringify({
              sessionUpdate: "tool_call",
              turnId: "t-bg",
              toolCallId: "tc-1",
              title: "Bash",
              status: "completed",
              content: [{ type: "text", text: "node-1 Ready" }],
              _meta: { toolName: "Bash", displayCommand: "kubectl get nodes" },
            }),
          })
          pushLiveFrames = (frames) => {
            for (const frame of frames) enqueue(frame)
          }
          finishAttachStream = () => controller.close()
        },
      })
      return new Response(stream, { status: 200, headers: { "Content-Type": "application/x-ndjson; charset=utf-8" } })
    }

    if (body.arguments?.mode === "cancel") {
      canceledTurnId = body.arguments.turn_id
      pushLiveFrames([
        { type: "error", code: -32007, error: "operation canceled" },
        { type: "done" },
      ])
      finishAttachStream()
      return ndjsonResponse([
        {
          type: "result",
          result: { content: [{ type: "text", text: JSON.stringify({ canceled: true, turn_id: canceledTurnId }) }] },
        },
        { type: "done" },
      ])
    }

    assert.fail(`unexpected RPC body: ${JSON.stringify(body)}`)
  })

  // 1. Refresh & live completion flow.
  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-refresh-1",
    reconnectDelaysMs: [10, 20],
  })
  try {
    await runtime.open("console-refresh-1")
    const during = runtime.getSnapshot("console-refresh-1")
    assert.equal(during.connection, "connected")
    assert.equal(during.status, "running")
    assert.equal(isDoopsAgentSessionBusy(during), true)

    // Wait briefly for replayed frame to land.
    for (let i = 0; i < 40; i += 1) {
      const snap = runtime.getSnapshot("console-refresh-1")
      if (snap.items.some((item) => item.kind === "tool" && item.id === "tc-1")) break
      await new Promise((resolve) => setTimeout(resolve, 10))
    }

    // Stream live completion after refresh.
    pushLiveFrames([
      {
        type: "output",
        kind: "acp_update",
        seq: 3,
        data: JSON.stringify({
          sessionUpdate: "agent_message_chunk",
          turnId: "t-bg",
          content: [{ type: "text", text: "巡检已完成，26/26 节点正常。" }],
        }),
      },
      {
        type: "output",
        kind: "acp_update",
        seq: 4,
        data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-bg", status: "completed", stopReason: "end_turn" }),
      },
      { type: "result", result: { content: [{ type: "text", text: "巡检已完成，26/26 节点正常。" }] } },
      { type: "done" },
    ])
    finishAttachStream()

    for (let i = 0; i < 40; i += 1) {
      if (runtime.getSnapshot("console-refresh-1").status === "idle") break
      await new Promise((resolve) => setTimeout(resolve, 10))
    }
    const after = runtime.getSnapshot("console-refresh-1")
    assert.equal(after.status, "idle")
    assert.equal(isDoopsAgentSessionBusy(after), false)
    assert.equal(after.error, null)
    const activeUsers = after.items.filter((item) => item.kind === "message" && item.role === "user" && item.text.includes("全集群巡检"))
    assert.equal(activeUsers.length, 1, "active user prompt must not be duplicated on refresh")
    const toolItems = after.items.filter((item) => item.kind === "tool")
    assert.equal(toolItems.length, 1, "replayed tool call must not duplicate history tool item")
    assert.equal(toolItems[0].id, "tc-1")
    assert.equal(
      after.items.some((item) => item.kind === "message" && item.role === "assistant" && item.text.includes("26/26 节点正常")),
      true,
    )
  } finally {
    runtime.close("console-refresh-1")
  }

  // 2. Refresh & explicit Stop button (interrupt) via Agent mode="cancel".
  const runtimeStop = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-refresh-1",
    reconnectDelaysMs: [10, 20],
  })
  try {
    await runtimeStop.open("console-refresh-1")
    assert.equal(runtimeStop.getSnapshot("console-refresh-1").status, "running")
    await runtimeStop.interrupt("console-refresh-1", "stop-after-refresh")
    assert.equal(canceledTurnId, "ask-bg-1")
    const stopped = runtimeStop.getSnapshot("console-refresh-1")
    assert.equal(stopped.status, "idle")
    assert.equal(isDoopsAgentSessionBusy(stopped), false)
    assert.equal(stopped.error, null)
  } finally {
    runtimeStop.close("console-refresh-1")
  }
})

test("mid-turn stream disconnect automatically reconnects via Agent mode=attach with after_seq and deduplicates frames", { timeout: 10_000 }, async (t) => {
  const attachCalls = []
  let startedRequestId = null
  let attachAttempt = 0

  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(String(url), "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))

    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                history_schema: "doops.sh/agent-history/v1",
                live_turn_schema: "doops.sh/agent-live-turn/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "status") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ active: false }) }] } },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "history") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ schema: "doops.sh/agent-history/v1", messages: [] }) }] } },
        { type: "done" },
      ])
    }
    if (!body.arguments?.mode) {
      // Initial prompt stream drops abruptly right after seq=2 (simulating doops-web / Gateway restart).
      startedRequestId = body.requestId
      assert.equal(body.persistOnDisconnect, true)
      return ndjsonResponse([
        { type: "open", request_id: startedRequestId },
        {
          type: "output",
          kind: "acp_update",
          seq: 1,
          data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-mid", status: "inProgress" }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 2,
          data: JSON.stringify({
            sessionUpdate: "tool_call",
            turnId: "t-mid",
            toolCallId: "tc-mid-1",
            title: "Bash",
            status: "completed",
            content: [{ type: "text", text: "pod-ok" }],
            _meta: { toolName: "Bash", displayCommand: "kubectl get pods" },
          }),
        },
        { type: "error", error: "Gateway 连接已结束，未收到执行结果" },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "attach") {
      attachAttempt += 1
      attachCalls.push(body.arguments)
      if (attachAttempt === 1) {
        // First reconnect attempt hits transient 503 while doops-web / Gateway is still starting up.
        return new Response(JSON.stringify({ error: "Gateway 拒绝连接（HTTP 503）" }), {
          status: 503,
          headers: { "Content-Type": "application/json" },
        })
      }
      // Second reconnect succeeds, echoes a duplicate seq=2 (must be ignored) and streams seq=3..4 + result.
      return ndjsonResponse([
        {
          type: "output",
          kind: "turn_attached",
          data: JSON.stringify({ turn_id: startedRequestId, execution_id: startedRequestId, latest_seq: 4 }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 2,
          data: JSON.stringify({
            sessionUpdate: "tool_call",
            turnId: "t-mid",
            toolCallId: "tc-mid-1",
            title: "Bash",
            status: "completed",
            content: [{ type: "text", text: "pod-ok" }],
            _meta: { toolName: "Bash", displayCommand: "kubectl get pods" },
          }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 3,
          data: JSON.stringify({
            sessionUpdate: "agent_message_chunk",
            turnId: "t-mid",
            content: [{ type: "text", text: "断线续传成功，所有 Pod 正常。" }],
          }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 4,
          data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-mid", status: "completed", stopReason: "end_turn" }),
        },
        { type: "result", result: { content: [{ type: "text", text: "断线续传成功，所有 Pod 正常。" }] } },
        { type: "done" },
      ])
    }

    assert.fail(`unexpected RPC body: ${JSON.stringify(body)}`)
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-reconnect-1",
    reconnectDelaysMs: [5, 5, 5],
  })
  try {
    await runtime.open("console-reconnect-1")
    await runtime.sendMessage("console-reconnect-1", "cmd-mid-1", { text: "检查全部 Pod" })
    const snap = runtime.getSnapshot("console-reconnect-1")
    assert.equal(snap.status, "idle")
    assert.equal(snap.error, null)
    assert.equal(attachCalls.length, 2)
    assert.equal(attachCalls[0].turn_id, startedRequestId)
    assert.equal(attachCalls[0].after_seq, 2)
    assert.equal(attachCalls[1].after_seq, 2)
    assert.equal(snap.items.filter((item) => item.kind === "tool").length, 1, "duplicate seq=2 must be skipped")
    assert.equal(
      snap.items.some((item) => item.kind === "message" && item.role === "assistant" && item.text.includes("断线续传成功")),
      true,
    )
  } finally {
    runtime.close("console-reconnect-1")
  }
})

test("apply extension fails closed on not_active and legacy Agent without live_turn_schema skips status probe", { timeout: 10_000 }, async (t) => {
  // Part 1: Legacy Agent without live_turn_schema never calls mode=status and does not set persistOnDisconnect.
  const legacyCalls = []
  t.mock.method(globalThis, "fetch", async (_url, init) => {
    const body = JSON.parse(String(init?.body || "{}"))
    legacyCalls.push(body)
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    return ndjsonResponse([
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-old", status: "inProgress" }) },
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "agent_message_chunk", turnId: "t-old", content: [{ type: "text", text: "旧版 Agent 回复" }] }) },
      { type: "output", kind: "acp_update", data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-old", status: "completed", stopReason: "end_turn" }) },
      { type: "result", result: { content: [{ type: "text", text: "旧版 Agent 回复" }] } },
      { type: "done" },
    ])
  })

  const legacyRuntime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "legacy", key: "ops/legacy" },
    sessionId: "console-legacy-1",
  })
  try {
    await legacyRuntime.open("console-legacy-1")
    await legacyRuntime.sendMessage("console-legacy-1", "cmd-old-1", { text: "你好" })
    assert.equal(legacyCalls.some((c) => c.arguments?.mode === "status"), false)
    const promptCall = legacyCalls.find((c) => c.arguments?.instruction === "你好")
    assert.equal(promptCall?.persistOnDisconnect, undefined)
  } finally {
    legacyRuntime.close("console-legacy-1")
  }

  // Part 2: Apply extension (is_extension=true) must fail closed if Agent returns not_active on attach.
  t.mock.method(globalThis, "fetch", async (_url, init) => {
    const body = JSON.parse(String(init?.body || "{}"))
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                live_turn_schema: "doops.sh/agent-live-turn/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "status") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                active: true,
                turn_id: "apply-bg-1",
                execution_id: "apply-bg-1",
                instruction: "部署服务",
                is_extension: true,
                buffer_truncated: false,
                has_output_events: true,
                latest_seq: 1,
                started_at: Date.now(),
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "attach") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ attached: false, not_active: true }) }] } },
        { type: "done" },
      ])
    }
    assert.fail(`unexpected RPC body: ${JSON.stringify(body)}`)
  })

  const applyRuntime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-apply-lost",
  })
  try {
    await applyRuntime.open("console-apply-lost")
    for (let i = 0; i < 40; i += 1) {
      if (applyRuntime.getSnapshot("console-apply-lost").status === "failed") break
      await new Promise((resolve) => setTimeout(resolve, 10))
    }
    const snap = applyRuntime.getSnapshot("console-apply-lost")
    assert.equal(snap.status, "failed", "apply extension must fail closed when live turn is not_active")
    assert.match(snap.error || "", /无法确认最终回执/)
  } finally {
    applyRuntime.close("console-apply-lost")
  }
})

test("D-01 & D-02: multi-turn ACP replies keep distinct message IDs in order and attachments send base64_data", async (t) => {
  const promptCalls = []
  let turnIndex = 0
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(url, "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                status: "connected",
                model: "gpt-test",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    promptCalls.push(body.arguments)
    turnIndex += 1
    const idx = turnIndex
    return ndjsonResponse([
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({ sessionUpdate: "turn_started", turnId: `t-${idx}`, status: "inProgress" }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "agent_message",
          turnId: `t-${idx}`,
          content: [{ type: "text", text: `第 ${idx} 轮回复内容` }],
        }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "turn_finished",
          turnId: `t-${idx}`,
          status: "completed",
          stopReason: "end_turn",
        }),
      },
      { type: "result", result: { content: [{ type: "text", text: `第 ${idx} 轮回复内容` }] } },
      { type: "done" },
    ])
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "node-1", key: "ops/node-1" },
    sessionId: "console-multi-turn",
  })
  try {
    await runtime.open("console-multi-turn")
    const uploaded = await runtime.uploadAttachment?.("console-multi-turn", new File(["crash log line 1\n"], "crash.log", { type: "text/plain" }))
    assert.ok(uploaded?.id)
    await runtime.sendMessage("console-multi-turn", "cmd-1", { text: "第 1 轮问题", attachments: [uploaded] })
    await runtime.sendMessage("console-multi-turn", "cmd-2", { text: "第 2 轮问题" })

    // D-02: verify wire payload uses base64_data (not content_base64)
    assert.equal(promptCalls.length, 2)
    assert.equal(promptCalls[0].attachments?.length, 1)
    assert.equal(promptCalls[0].attachments[0].filename, "crash.log")
    assert.equal(typeof promptCalls[0].attachments[0].base64_data, "string")
    assert.ok(promptCalls[0].attachments[0].base64_data.length > 0)
    assert.equal("content_base64" in promptCalls[0].attachments[0], false)

    // D-01: verify both assistant turns remain preserved and ordered after their respective user bubbles
    const snap = runtime.getSnapshot("console-multi-turn")
    const messages = snap.items.filter((it) => it.kind === "message")
    const assistantMsgs = messages.filter((it) => it.role === "assistant")
    assert.equal(assistantMsgs.length, 2)
    assert.notEqual(assistantMsgs[0].id, assistantMsgs[1].id)
    assert.match(assistantMsgs[0].text || "", /第 1 轮回复内容/)
    assert.match(assistantMsgs[1].text || "", /第 2 轮回复内容/)
    const idxUser1 = messages.findIndex((m) => m.role === "user" && (m.text || "").includes("第 1 轮问题"))
    const idxAsst1 = messages.findIndex((m) => m.role === "assistant" && (m.text || "").includes("第 1 轮回复内容"))
    const idxUser2 = messages.findIndex((m) => m.role === "user" && (m.text || "").includes("第 2 轮问题"))
    const idxAsst2 = messages.findIndex((m) => m.role === "assistant" && (m.text || "").includes("第 2 轮回复内容"))
    assert.ok(idxUser1 >= 0 && idxAsst1 > idxUser1 && idxUser2 > idxAsst1 && idxAsst2 > idxUser2)
  } finally {
    runtime.close("console-multi-turn")
  }
})

test("multi-model metadata enables Web model switching and passes selected model on subsequent turns", async (t) => {
  const promptCalls = []
  t.mock.method(globalThis, "fetch", async (_url, init) => {
    const body = JSON.parse(String(init?.body || "{}"))
    const mode = body?.arguments?.mode
    if (mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [
              {
                type: "text",
                text: JSON.stringify({
                  source: "doagent",
                  event_formats: ["acp"],
                  event_schema: "doops.sh/acp-events/v1",
                  history_schema: "doops.sh/acp-history/v1",
                  live_turn_schema: "doops.sh/acp-live-turn/v1",
                  status: "connected",
                  provider: "openai",
                  model: "openai/ollama/qwen4:35b-a3b",
                  models: ["ollama/qwen4:35b-a3b", "deepseek-v4.1-flash", "openai/minimax-m3.1"],
                }),
              },
            ],
          },
        },
        { type: "done" },
      ])
    }
    if (mode === "status") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ active: false }) }] } },
        { type: "done" },
      ])
    }
    if (mode === "history") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ messages: [] }) }] } },
        { type: "done" },
      ])
    }
    promptCalls.push(body.arguments)
    return ndjsonResponse([
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "agent_message",
          turnId: "t-model-1",
          content: [{ type: "text", text: "已使用新模型响应" }],
        }),
      },
      {
        type: "output",
        kind: "acp_update",
        data: JSON.stringify({
          sessionUpdate: "turn_finished",
          turnId: "t-model-1",
          status: "completed",
          stopReason: "end_turn",
        }),
      },
      { type: "result", result: { content: [{ type: "text", text: "已使用新模型响应" }] } },
      { type: "done" },
    ])
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "node-1", key: "ops/node-1" },
    sessionId: "console-model-switch",
  })
  try {
    await runtime.open("console-model-switch")
    const opened = runtime.getSnapshot("console-model-switch")
    const modelControl = opened.configuration.find((c) => c.id === "model")
    assert.equal(opened.capabilities.updateConfiguration, true)
    assert.equal(modelControl?.readOnly, false)
    assert.equal(modelControl?.value, "openai/ollama/qwen4:35b-a3b")
    assert.deepEqual(
      modelControl?.options.map((o) => o.value),
      ["openai/ollama/qwen4:35b-a3b", "openai/deepseek-v4.1-flash", "openai/minimax-m3.1"],
    )

    await runtime.updateConfiguration("console-model-switch", "cfg-1", { model: "openai/deepseek-v4.1-flash" })
    const updated = runtime.getSnapshot("console-model-switch")
    assert.equal(updated.configuration.find((c) => c.id === "model")?.value, "openai/deepseek-v4.1-flash")

    await runtime.sendMessage("console-model-switch", "cmd-1", { text: "生成分析报告" })
    assert.equal(promptCalls.length, 1)
    assert.equal(promptCalls[0].model, "openai/deepseek-v4.1-flash")

    await assert.rejects(
      () => runtime.updateConfiguration("console-model-switch", "cfg-2", { model: "openai/not-allowed" }),
      /可用模型列表/,
    )
  } finally {
    runtime.close("console-model-switch")
  }
})

test("mid-turn disconnect across Gateway 503 then -32004 target offline recovers seamlessly once Agent reconnects", { timeout: 10_000 }, async (t) => {
  let startedRequestId = null
  let attachAttempt = 0

  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(String(url), "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                history_schema: "doops.sh/agent-history/v1",
                live_turn_schema: "doops.sh/agent-live-turn/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "status") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ active: false }) }] } },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "history") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ schema: "doops.sh/agent-history/v1", messages: [] }) }] } },
        { type: "done" },
      ])
    }
    if (!body.arguments?.mode) {
      startedRequestId = body.requestId
      return ndjsonResponse([
        { type: "open", request_id: startedRequestId },
        {
          type: "output",
          kind: "acp_update",
          seq: 1,
          data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-gw", status: "inProgress" }),
        },
        { type: "error", error: "Gateway 拒绝连接（HTTP 503）" },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "attach") {
      attachAttempt += 1
      if (attachAttempt === 1) {
        return new Response(JSON.stringify({ error: "Gateway 拒绝连接（HTTP 503）" }), {
          status: 503,
          headers: { "Content-Type": "application/json" },
        })
      }
      if (attachAttempt === 2) {
        // Gateway is back up, but target Agent has not reconnected its WS tunnel yet (-32004 target offline with space).
        return ndjsonResponse([
          { type: "error", code: -32004, error: "target offline: ops/admin" },
          { type: "done" },
        ])
      }
      return ndjsonResponse([
        {
          type: "output",
          kind: "turn_attached",
          data: JSON.stringify({ turn_id: startedRequestId, execution_id: startedRequestId, latest_seq: 3 }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 2,
          data: JSON.stringify({
            sessionUpdate: "agent_message_chunk",
            turnId: "t-gw",
            content: [{ type: "text", text: "跨 Gateway 重启与 Agent 重连自动恢复完成。" }],
          }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 3,
          data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-gw", status: "completed", stopReason: "end_turn" }),
        },
        { type: "result", result: { content: [{ type: "text", text: "跨 Gateway 重启与 Agent 重连自动恢复完成。" }] } },
        { type: "done" },
      ])
    }
    assert.fail(`unexpected RPC body: ${JSON.stringify(body)}`)
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-reconnect-offline",
    reconnectDelaysMs: [5, 5, 5, 5],
  })
  try {
    await runtime.open("console-reconnect-offline")
    await runtime.sendMessage("console-reconnect-offline", "cmd-1", { text: "继续排查" })
    const snap = runtime.getSnapshot("console-reconnect-offline")
    assert.equal(attachAttempt, 3)
    assert.equal(snap.status, "idle")
    assert.equal(snap.error, null)
    const reply = snap.items.find((it) => it.kind === "message" && it.role === "assistant")
    assert.match(reply?.text || "", /自动恢复完成/)
  } finally {
    runtime.close("console-reconnect-offline")
  }
})

test("pre-delivery 503 on initial ask auto-recovers by confirming not_active and resending once", { timeout: 10_000 }, async (t) => {
  let sendAttempts = 0
  let attachAttempts = 0

  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(String(url), "/api/rpc")
    const body = JSON.parse(String(init?.body || "{}"))
    if (body.arguments?.mode === "metadata") {
      return ndjsonResponse([
        {
          type: "result",
          result: {
            content: [{
              type: "text",
              text: JSON.stringify({
                event_schema: "doops.sh/acp-events/v1",
                event_formats: ["acp"],
                history_schema: "doops.sh/agent-history/v1",
                live_turn_schema: "doops.sh/agent-live-turn/v1",
                status: "connected",
                model: "openai/qwen4:35b-a3b",
              }),
            }],
          },
        },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "status") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ active: false }) }] } },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "history") {
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ schema: "doops.sh/agent-history/v1", messages: [] }) }] } },
        { type: "done" },
      ])
    }
    if (!body.arguments?.mode) {
      sendAttempts += 1
      if (sendAttempts === 1) {
        return new Response(JSON.stringify({ error: "Gateway 拒绝连接（HTTP 503）" }), {
          status: 503,
          headers: { "Content-Type": "application/json" },
        })
      }
      return ndjsonResponse([
        { type: "open", request_id: body.requestId },
        {
          type: "output",
          kind: "acp_update",
          seq: 1,
          data: JSON.stringify({ sessionUpdate: "turn_started", turnId: "t-resend", status: "inProgress" }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 2,
          data: JSON.stringify({
            sessionUpdate: "agent_message_chunk",
            turnId: "t-resend",
            content: [{ type: "text", text: "未送达消息已自动补发并完成排查。" }],
          }),
        },
        {
          type: "output",
          kind: "acp_update",
          seq: 3,
          data: JSON.stringify({ sessionUpdate: "turn_finished", turnId: "t-resend", status: "completed", stopReason: "end_turn" }),
        },
        { type: "result", result: { content: [{ type: "text", text: "未送达消息已自动补发并完成排查。" }] } },
        { type: "done" },
      ])
    }
    if (body.arguments?.mode === "attach") {
      attachAttempts += 1
      return ndjsonResponse([
        { type: "result", result: { content: [{ type: "text", text: JSON.stringify({ attached: false, not_active: true }) }] } },
        { type: "done" },
      ])
    }
    assert.fail(`unexpected RPC body: ${JSON.stringify(body)}`)
  })

  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-resend-503",
    reconnectDelaysMs: [5, 5, 5],
  })
  try {
    await runtime.open("console-resend-503")
    await runtime.sendMessage("console-resend-503", "cmd-1", { text: "帮我排查一下报告" })
    const snap = runtime.getSnapshot("console-resend-503")
    assert.equal(attachAttempts, 1)
    assert.equal(sendAttempts, 2)
    assert.equal(snap.status, "idle")
    assert.equal(snap.error, null)
    const reply = snap.items.find((it) => it.kind === "message" && it.role === "assistant")
    assert.match(reply?.text || "", /自动补发并完成排查/)
  } finally {
    runtime.close("console-resend-503")
  }
})

test("uploadAttachment enforces 40 MiB cumulative inline attachment ceiling aligned with 64 MiB WebSocket frame", async () => {
  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "https://gw.example.test", token: "tok", username: "admin" },
    target: { cluster: "ops", instance: "admin", key: "ops/admin" },
    sessionId: "console-attachment-cap",
  })
  try {
    const fileA = new File([new Uint8Array(21 * 1024 * 1024)], "part-a.bin", { type: "application/octet-stream" })
    const fileB = new File([new Uint8Array(20 * 1024 * 1024)], "part-b.bin", { type: "application/octet-stream" })
    const refA = await runtime.uploadAttachment?.("console-attachment-cap", fileA)
    assert.ok(refA?.id)
    await assert.rejects(
      () => runtime.uploadAttachment?.("console-attachment-cap", fileB),
      /40 MiB/,
    )
  } finally {
    runtime.close("console-attachment-cap")
  }
})

test("deployment requests open an unsubmitted, target-scoped draft through SDK chat or slash commands", async (t) => {
  const network = t.mock.method(globalThis, "fetch", () => assert.fail("draft intent must not call a gateway"))
  const drafts = []
  let enabled = true
  const sessionId = "draft-request"
  const runtime = createDoopsAgentUiRuntime({
    session: { gateway: "demo://local", demo: true, username: "synthetic-user" },
    target: { cluster: "campus", instance: "node0", key: "campus/node0" }, sessionId,
    onDeploymentIntent: text => {
      if (!enabled) throw new Error("交付插件已停用")
      drafts.push(text)
    },
  })
  const requests = ["部署选课系统", "发布教务", "把选课系统更新到 2.4.1", "帮我把选课系统升级到 2.4.1",
    "给选课系统回滚到上一个版本", "帮我部署选课", "请帮我部署教务", "帮我回滚选课", "请帮我回滚选课"]
  try {
    await runtime.open(sessionId)
    for (const [i, text] of requests.entries()) await runtime.sendMessage(sessionId, "deploy-" + i, { text })
    await runtime.sendSlashCommand(sessionId, "slash-1", { name: "deploy", arguments: "把选课上线" })
    assert.deepEqual(drafts, [...requests, "把选课上线"])
    const snap = runtime.getSnapshot(sessionId)
    assert.equal(snap.status, "idle")
    assert.equal(snap.confirmedCommandIds.includes("slash-1"), true)
    assert.equal(snap.items.filter(i => i.role === "assistant" && i.text.includes("尚未执行")).length, drafts.length)
    await runtime.sendMessage(sessionId, "chat", { text: "帮我检查部署状态" })
    assert.equal(drafts.length, requests.length + 1)
    assert.equal(runtime.getSnapshot(sessionId).confirmedCommandIds.includes("chat"), true)
    enabled = false
    await runtime.sendMessage(sessionId, "disabled", { text: "帮我部署选课" })
    assert.match(runtime.getSnapshot(sessionId).error, /交付插件已停用/)
    assert.equal(drafts.length, requests.length + 1)
    assert.equal(network.mock.callCount(), 0)
  } finally {
    runtime.close(sessionId)
  }
})

test("consultation, inspection, negation, publishing notices and updating DoOps remain ordinary chat", () => {
  for (const text of ["怎么部署教务", "部署选课系统需要什么条件", "帮我部署选课系统吗？", "不要部署教务", "帮我检查部署状态",
    "部署失败了", "发布公告", "请帮我发布通知", "给 DoOps 更新到最新版", "把管理系统自身升级到 2.4.1", "/deployment 查询"]) {
    assert.equal(deploymentIntentFromText(text), undefined, text)
  }
})
