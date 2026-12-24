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
  addEventListener: (type: string, listener: EventListener, options?: boolean | AddEventListenerOptions) => void
  removeEventListener: (type: string, listener: EventListener, options?: boolean | EventListenerOptions) => void
}

export interface TerminalImeGuardOptions {
  textarea: TerminalImeTextareaLike | null | undefined
  onFallbackData: (data: string) => void
  /** 可选回调：在组合结束或兜底补发后触发，用于通知 xterm 强制重绘（规避 Edge DOM 漏刷）。 */
  onAfterCommit?: () => void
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
const IME_KEYDOWN_WINDOW_MS = 250

export function shouldGuardImeInput(
  inputType: string,
  data: string,
  opts: { imeKeyDown?: boolean } = {},
): boolean {
  if (!data) return false
  if (!GUARDED_INPUT_TYPES.has(inputType)) return false
  if (inputType === "insertFromComposition" || inputType === "insertReplacementText") {
    return true
  }
  // Windows Edge 在中文输入法切回半角英文态时，单字节 ASCII 仍可能触发 keydown(229/Process) +
  // input(insertText, composed=true)，此时 xterm._inputEvent 会跳过且 _handleAnyTextareaChanges
  // 易因 textarea.value 差异丢失字符；仅在刚经历 IME keydown 时才纳管单字节 ASCII，普通英文直通。
  if (opts.imeKeyDown) {
    return true
  }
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
  let lastImeKeyDownAt = -Infinity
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
      opts.onAfterCommit?.()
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

  const onKeyDown: EventListener = (event) => {
    const ke = event as KeyboardEvent
    if (isImeKeyEvent(ke)) {
      lastImeKeyDownAt = now()
    } else {
      lastImeKeyDownAt = -Infinity
      // 若浏览器已切回普通非 IME 按键但漏发了 compositionend，自动解除卡死的 composing 态。
      if (composing && !ke.isComposing && ke.key !== "Shift" && ke.key !== "Control" && ke.key !== "Alt" && ke.key !== "Meta") {
        composing = false
      }
    }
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
    } else {
      opts.onAfterCommit?.()
    }
  }

  const onInput: EventListener = (event) => {
    const ie = event as InputEvent
    const inputType = typeof ie.inputType === "string" ? ie.inputType : ""
    // Edge 在全角/半角切换时可能漏发 compositionend，导致 composing 卡死为 true；
    // 若浏览器明确报告 isComposing === false 且非 insertCompositionText，立即自愈复位。
    if (composing) {
      if (ie.isComposing === false && inputType !== "insertCompositionText") {
        composing = false
      } else {
        return
      }
    }
    if (inputType === "insertFromPaste" || inputType === "insertCompositionText") return
    const data = typeof ie.data === "string" ? ie.data : ""
    const imeKeyDown = now() - lastImeKeyDownAt <= IME_KEYDOWN_WINDOW_MS
    if (!shouldGuardImeInput(inputType, data, { imeKeyDown })) return
    // 若 xterm._inputEvent 已在本次 input 事件的 capture 阶段发出同一段文本，直接单次消费且不再补发。
    if (consumeRecentXtermEmit(data)) {
      opts.onAfterCommit?.()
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

  textarea.addEventListener("keydown", onKeyDown, true)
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
      textarea.removeEventListener("keydown", onKeyDown, true)
      textarea.removeEventListener("compositionstart", onCompositionStart)
      textarea.removeEventListener("compositionend", onCompositionEnd)
      textarea.removeEventListener("input", onInput)
    },
  }
}
