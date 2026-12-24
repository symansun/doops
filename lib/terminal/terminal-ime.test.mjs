import assert from "node:assert/strict"
import test from "node:test"
import { installTerminalImeGuard, isImeKeyEvent, shouldGuardImeInput } from "./terminal-ime.ts"

function createFakeTextarea() {
  const listeners = new Map()
  return {
    value: "",
    addEventListener(type, fn) {
      const list = listeners.get(type) ?? []
      list.push(fn)
      listeners.set(type, list)
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type) ?? []
      listeners.set(type, list.filter((item) => item !== fn))
    },
    emit(type, ev) {
      for (const fn of [...(listeners.get(type) ?? [])]) {
        fn(ev)
      }
    },
    listenerCount(type) {
      return (listeners.get(type) ?? []).length
    },
  }
}

function createFakeScheduler() {
  let nextId = 1
  const tasks = new Map()
  return {
    schedule(fn) {
      const id = nextId++
      tasks.set(id, fn)
      return id
    },
    cancel(id) {
      tasks.delete(id)
    },
    flushAll() {
      const entries = [...tasks.entries()]
      tasks.clear()
      for (const [, fn] of entries) fn()
    },
  }
}

test("shouldGuardImeInput guards CJK/voice/composition commits and skips plain single ASCII", () => {
  assert.equal(shouldGuardImeInput("insertText", "a"), false)
  assert.equal(shouldGuardImeInput("insertText", "a", { imeKeyDown: true }), true)
  assert.equal(shouldGuardImeInput("insertText", " "), false)
  assert.equal(shouldGuardImeInput("insertText", " ", { imeKeyDown: true }), true)
  assert.equal(shouldGuardImeInput("insertFromPaste", "中文粘贴"), false)
  assert.equal(shouldGuardImeInput("deleteContentBackward", ""), false)
  assert.equal(shouldGuardImeInput("insertText", "中"), true)
  assert.equal(shouldGuardImeInput("insertText", "，"), true)
  assert.equal(shouldGuardImeInput("insertText", "查看磁盘"), true)
  assert.equal(shouldGuardImeInput("insertFromComposition", "abc"), true)
  assert.equal(shouldGuardImeInput("insertReplacementText", "你好世界"), true)
})

test("isImeKeyEvent identifies composing, keyCode 229, and Process keys", () => {
  assert.equal(isImeKeyEvent({ isComposing: true, key: "Enter", keyCode: 13 }), true)
  assert.equal(isImeKeyEvent({ isComposing: false, key: "Process", keyCode: 229 }), true)
  assert.equal(isImeKeyEvent({ isComposing: false, key: "Process", keyCode: 0 }), true)
  assert.equal(isImeKeyEvent({ isComposing: false, key: "Enter", keyCode: 13 }), false)
})

test("recovers dropped insertFromComposition and insertReplacementText voice/IME commits", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  ta.value = "语音输入测试"
  ta.emit("input", { inputType: "insertFromComposition", data: "语音输入测试" })
  sched.flushAll()
  assert.deepEqual(sent, ["语音输入测试"])
  assert.equal(ta.value, "")

  ta.value = "豆包替换上屏"
  ta.emit("input", { inputType: "insertReplacementText", data: "豆包替换上屏" })
  sched.flushAll()
  assert.deepEqual(sent, ["语音输入测试", "豆包替换上屏"])
  assert.equal(ta.value, "")

  guard.dispose()
  assert.equal(ta.listenerCount("input"), 0)
})

test("does not duplicate when xterm already emits the composition data", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  ta.emit("compositionstart", { data: "" })
  ta.value = "你好"
  // Chrome fires insertCompositionText while composing -> ignored
  ta.emit("input", { inputType: "insertCompositionText", data: "你好" })
  ta.emit("compositionend", { data: "你好" })
  // Safari/Chrome may also emit insertFromComposition right after compositionend -> coalesced
  ta.emit("input", { inputType: "insertFromComposition", data: "你好" })
  // xterm handles it via setTimeout(0) and notifies onData
  guard.notifyXtermData("你好")
  sched.flushAll()

  assert.deepEqual(sent, [])
  assert.equal(ta.value, "")
  guard.dispose()
})

test("recovers compositionend when xterm drops it and coalesces paired input event", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  ta.emit("compositionstart", { data: "" })
  ta.value = ""
  ta.emit("compositionend", { data: "中文上屏" })
  ta.emit("input", { inputType: "insertFromComposition", data: "中文上屏" })
  sched.flushAll()

  assert.deepEqual(sent, ["中文上屏"])
  guard.dispose()
})

test("allows intentional repeated identical Chinese characters without swallowing", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  ta.value = "哈"
  ta.emit("input", { inputType: "insertText", data: "哈" })
  sched.flushAll()

  ta.value = "哈"
  ta.emit("input", { inputType: "insertText", data: "哈" })
  sched.flushAll()

  assert.deepEqual(sent, ["哈", "哈"])
  guard.dispose()
})

test("does not clear textarea.value if a new composition or input started before timer fires", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  ta.value = "甲"
  ta.emit("input", { inputType: "insertText", data: "甲" })
  // Before timer fires, user begins composing next word
  ta.emit("compositionstart", { data: "" })
  ta.value = "甲yi"
  sched.flushAll()

  assert.deepEqual(sent, ["甲"])
  assert.equal(ta.value, "甲yi")
  guard.dispose()
})

test("does not duplicate when xterm capture-phase _inputEvent emits before Chromium microtask checkpoint", async () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  let clock = 1000
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    now: () => clock,
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  // Simulate real Chromium trusted InputEvent: xterm._inputEvent runs in capture phase,
  // then Chromium runs a microtask checkpoint BEFORE invoking our bubble-phase input listener.
  ta.value = "中文回车测试"
  guard.notifyXtermData("中文回车测试")
  await Promise.resolve()
  clock += 1
  ta.emit("input", { inputType: "insertText", data: "中文回车测试" })
  sched.flushAll()

  assert.deepEqual(sent, [])
  assert.equal(ta.value, "")

  // A subsequent dropped identical input (even 5ms later) is NOT swallowed because the prior emit was already consumed.
  clock += 5
  ta.value = "中文回车测试"
  ta.emit("input", { inputType: "insertFromComposition", data: "中文回车测试" })
  sched.flushAll()

  assert.deepEqual(sent, ["中文回车测试"])
  guard.dispose()
})

test("recovers Edge half-width ASCII dropped after keydown(229/Process) and deduplicates when xterm emits", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  let clock = 2000
  const sent = []
  let commits = 0
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    onAfterCommit: () => { commits += 1 },
    now: () => clock,
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  // Edge IME in half-width mode fires keydown(229, Process) + input(insertText, "l") while xterm drops it.
  ta.emit("keydown", { keyCode: 229, key: "Process", isComposing: false })
  ta.value = "l"
  ta.emit("input", { inputType: "insertText", data: "l", isComposing: false })
  sched.flushAll()
  assert.deepEqual(sent, ["l"])
  assert.equal(ta.value, "")
  assert.equal(commits, 1)

  // If xterm DOES emit the half-width ASCII character, guard must not duplicate it.
  clock += 30
  ta.emit("keydown", { keyCode: 229, key: "Process", isComposing: false })
  ta.value = "s"
  guard.notifyXtermData("s")
  ta.emit("input", { inputType: "insertText", data: "s", isComposing: false })
  sched.flushAll()
  assert.deepEqual(sent, ["l"])
  assert.equal(ta.value, "")
  guard.dispose()
})

test("self-heals stuck composing state when Edge toggles full-width to half-width without compositionend", () => {
  const ta = createFakeTextarea()
  const sched = createFakeScheduler()
  let clock = 3000
  const sent = []
  const guard = installTerminalImeGuard({
    textarea: ta,
    onFallbackData: (d) => sent.push(d),
    now: () => clock,
    schedule: sched.schedule,
    cancelSchedule: sched.cancel,
  })

  // Full-width composition starts, then user switches to half-width and Edge omits compositionend.
  ta.emit("compositionstart", { data: "" })
  clock += 50
  ta.emit("keydown", { keyCode: 229, key: "Process", isComposing: false })
  ta.value = "a"
  ta.emit("input", { inputType: "insertText", data: "a", isComposing: false })
  sched.flushAll()

  assert.deepEqual(sent, ["a"])
  assert.equal(ta.value, "")
  guard.dispose()
})
