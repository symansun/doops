// 中文输入法 / 语音输入 / 非 ASCII 文本上屏兜底守卫（适配 @xterm/xterm 6.x）。
//
// xterm.js 6.0.0 在以下真实场景会静默丢字或误切分：
// 1. 语音输入（macOS 听写、豆包/微信语音等）或部分浏览器 IME 仅触发
//    InputEvent(insertFromComposition / insertReplacementText)，xterm._inputEvent 只认 insertText；
// 2. 搜狗/豆包/中文标点触发 keydown(keyCode=229) + InputEvent(insertText, composed=true) 时，
//    xterm._inputEvent 因 _keyDownSeen=true && composed=true 跳过，而 CompositionHelper 的
//    textarea.value.replace(prev, "") 在重复字符或历史缓冲未清空时会算空或丢字；
// 3. 部分输入法在 compositionend 时已清空或替换 textarea.value，导致 xterm 切片读空。
//
// 策略：监听 xterm.onData 通知序列号；对非 ASCII / 组合提交 / 替换提交延迟一个极短窗口
// （晚于 xterm 自身的 setTimeout(..., 0)），仅当 xterm 未发出对应文本时才补发，保证零丢字、零重复，
// 并在非组合态安全清空未再变化的 textarea.value 防止后续字符污染。

export interface TerminalImeTextareaLike {
  value: string
  addEventListener: (type: string, listener: EventListener) => void
  removeEventListener: (type: string, listener: EventListener) => void
}

export interface TerminalImeGuardOptions {
  textarea: TerminalImeTextareaLike | null | undefined
  onFallbackData: (data: string) => void
  delayMs?: number
  now?: () => number
  schedule?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  cancelSchedule?: (id: ReturnType<typeof setTimeout>) => void
}

export interface TerminalImeGuardHandle {
  notifyXtermData: (data: string) => void
  dispose: () => void
}

const NON_ASCII_RE = /[^\x00-\x7f]/
const GUARDED_INPUT_TYPES = new Set([
  "insertFromComposition",
  "insertReplacementText",
  "insertText",
  "",
])
const MAX_EMIT_LOG = 48

export function shouldGuardImeInput(inputType: string, data: string): boolean {
  if (!data) return false
  if (!GUARDED_INPUT_TYPES.has(inputType)) return false
  if (inputType === "insertFromComposition" || inputType === "insertReplacementText") {
    return true
  }
  // 单字节纯 ASCII 键盘敲击始终交由 xterm 原生路径处理，不介入。
  return NON_ASCII_RE.test(data) || data.length > 1
}

export function isImeKeyEvent(event: { isComposing?: boolean; keyCode?: number; key?: string }): boolean {
  return Boolean(event.isComposing) || event.keyCode === 229 || event.key === "Process"
}

export function installTerminalImeGuard(opts: TerminalImeGuardOptions): TerminalImeGuardHandle {
  const textarea = opts.textarea
  if (!textarea) {
    return {
      notifyXtermData: () => {},
      dispose: () => {},
    }
  }

  const delayMs = opts.delayMs ?? 20
  const now = opts.now ?? (() => (typeof performance !== "undefined" ? performance.now() : Date.now()))
  const schedule = opts.schedule ?? ((fn, ms) => setTimeout(fn, ms))
  const cancelSchedule = opts.cancelSchedule ?? ((id) => clearTimeout(id))

  let disposed = false
  let composing = false
  let emittedSeq = 0
  // Chromium 在处理真实可信事件（如语音上屏/insertText）时，会在 capture 监听器（xterm._inputEvent）
  // 返回后立刻执行一次 microtask checkpoint 再进入 bubble 监听器（onInput），因此绝不能用
  // queueMicrotask 清空同步标记；改用短时间窗（<= 16ms）+ 单次消费标记精确去重。
  const recentXtermEmits: Array<{ data: string; at: number; consumed: boolean }> = []
  const emitLog: Array<{ seq: number; data: string }> = []
  let activePending: {
    data: string
    baseSeq: number
    expectedValue: string
    timer: ReturnType<typeof setTimeout>
  } | null = null
  const extraTimers = new Set<ReturnType<typeof setTimeout>>()

  const consumeRecentXtermEmit = (target: string): boolean => {
    if (!target || recentXtermEmits.length === 0) return false
    const ts = now()
    for (let i = recentXtermEmits.length - 1; i >= 0; i -= 1) {
      const item = recentXtermEmits[i]
      if (ts - item.at > 16) break
      if (!item.consumed && item.data === target) {
        item.consumed = true
        return true
      }
    }
    return false
  }

  const recordEmit = (data: string, fromXterm = false) => {
    if (!data) return
    emittedSeq += 1
    emitLog.push({ seq: emittedSeq, data })
    if (emitLog.length > MAX_EMIT_LOG) {
      emitLog.splice(0, emitLog.length - MAX_EMIT_LOG)
    }
    if (fromXterm) {
      recentXtermEmits.push({ data, at: now(), consumed: false })
      if (recentXtermEmits.length > MAX_EMIT_LOG) {
        recentXtermEmits.splice(0, recentXtermEmits.length - MAX_EMIT_LOG)
      }
    }
  }

  const wasEmittedSince = (baseSeq: number, target: string): boolean => {
    let combined = ""
    for (const item of emitLog) {
      if (item.seq > baseSeq) combined += item.data
    }
    return combined.includes(target)
  }

  const queueFallbackCheck = (data: string) => {
    if (disposed || !data) return
    // 同一次上屏同时触发 compositionend 与 input(insertFromComposition/insertText) 时合并去重，
    // 保留更早的 baseSeq，避免重复发送同一段中文。
    if (activePending && activePending.data === data) {
      activePending.expectedValue = textarea.value
      return
    }
    const baseSeq = emittedSeq
    const expectedValue = textarea.value
    const pending = {
      data,
      baseSeq,
      expectedValue,
      timer: null as unknown as ReturnType<typeof setTimeout>,
    }
    const timer = schedule(() => {
      extraTimers.delete(timer)
      if (activePending === pending) activePending = null
      if (disposed) return
      if (!wasEmittedSince(pending.baseSeq, pending.data)) {
        recordEmit(pending.data)
        opts.onFallbackData(pending.data)
      }
      // 仅在非组合态且 textarea.value 未被后续按键改写时清空，
      // 防止历史中文残留在 textarea 中破坏 xterm 下一次 t.replace(prev, "") 计算。
      if (!composing && textarea.value === pending.expectedValue && textarea.value !== "") {
        textarea.value = ""
      }
    }, delayMs)
    pending.timer = timer
    activePending = pending
    extraTimers.add(timer)
  }

  const onCompositionStart: EventListener = () => {
    composing = true
  }

  const onCompositionEnd: EventListener = (event) => {
    composing = false
    const ce = event as CompositionEvent
    const committed = typeof ce.data === "string" ? ce.data : ""
    if (committed) {
      queueFallbackCheck(committed)
    }
  }

  const onInput: EventListener = (event) => {
    if (composing) return
    const ie = event as InputEvent
    const inputType = typeof ie.inputType === "string" ? ie.inputType : ""
    if (inputType === "insertFromPaste" || inputType === "insertCompositionText") return
    const data = typeof ie.data === "string" ? ie.data : ""
    if (!shouldGuardImeInput(inputType, data)) return
    // 若 xterm._inputEvent 已在本次 input 事件的 capture 阶段发出同一段文本，直接单次消费且不再补发。
    if (consumeRecentXtermEmit(data)) {
      const expectedValue = textarea.value
      const timer = schedule(() => {
        extraTimers.delete(timer)
        if (!disposed && !composing && textarea.value === expectedValue && textarea.value !== "") {
          textarea.value = ""
        }
      }, delayMs)
      extraTimers.add(timer)
      return
    }
    queueFallbackCheck(data)
  }

  textarea.addEventListener("compositionstart", onCompositionStart)
  textarea.addEventListener("compositionend", onCompositionEnd)
  textarea.addEventListener("input", onInput)

  return {
    notifyXtermData(data: string) {
      recordEmit(data, true)
    },
    dispose() {
      disposed = true
      activePending = null
      for (const timer of extraTimers) {
        cancelSchedule(timer)
      }
      extraTimers.clear()
      textarea.removeEventListener("compositionstart", onCompositionStart)
      textarea.removeEventListener("compositionend", onCompositionEnd)
      textarea.removeEventListener("input", onInput)
    },
  }
}
