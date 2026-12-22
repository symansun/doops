"use client"

import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react"
import { Terminal } from "@xterm/xterm"
import { FitAddon } from "@xterm/addon-fit"
import { Unicode11Addon } from "@xterm/addon-unicode11"
import "@xterm/xterm/css/xterm.css"
import type { Session } from "@/lib/client"
import { randomSession } from "@/lib/gateway"
import { clipTerminalTextForAi } from "@/lib/terminal-ai"
import { installTerminalImeGuard, isImeKeyEvent } from "@/lib/terminal-ime"
import { formatBracketedPaste } from "@/lib/terminal-intent"
import { destructiveCommandReason } from "@/lib/shell-blocks"
import {
  requestTerminalAi,
  streamTerminalOutput,
  supportsTerminalLongPoll,
  TerminalAiError,
  terminalRequest,
  TerminalTransportError,
  type TerminalAiCommand,
} from "@/lib/terminal-transport"
import {
  canOpenMachineSSH,
  decodeBase64ToUint8Array,
  encodeTerminalBytesBase64,
  listJumpHostCandidates,
  mapMachineSSHError,
  openMachineSSHTerminal,
  resolveMachineId,
  resolveMachineRelayTarget,
  resolveMachineSSHHost,
  resolveMachineSSHPort,
  resolveMachineSSHUser,
  type MachineHostKeyMode,
  type MachineSSHRecord,
} from "@/lib/machine-ssh"
import {
  Badge,
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Input,
  ScrollArea,
  SegmentedControl,
  Select,
  StatusBanner,
} from "./ui"

type ModalTerminalStatus = "idle" | "connecting" | "ready" | "closed" | "error"

type InlineAiState =
  | { status: "idle" }
  | { status: "loading"; question: string }
  | {
      status: "ready"
      question: string
      model: string
      explanation: string
      commands: TerminalAiCommand[]
    }
  | { status: "error"; question: string; message: string }

const HOST_KEY_OPTIONS = [
  { value: "warn", label: "Warn-First 默认" },
  { value: "strict", label: "Strict" },
] as const

export function MachineSSHTerminalModal({
  open,
  session,
  machine,
  machines,
  onClose,
}: {
  open: boolean
  session: Session
  machine: MachineSSHRecord | null
  machines: readonly MachineSSHRecord[]
  onClose: () => void
}) {
  const [jumpMachineId, setJumpMachineId] = useState("")
  const [hostKeyMode, setHostKeyMode] = useState<MachineHostKeyMode>("warn")
  const [status, setStatus] = useState<ModalTerminalStatus>("idle")
  const [detail, setDetail] = useState("")
  const [errorMessage, setErrorMessage] = useState("")
  const [actionNotice, setActionNotice] = useState("")
  const [reconnectTick, setReconnectTick] = useState(0)
  const [aiQuestion, setAiQuestion] = useState("")
  const [aiState, setAiState] = useState<InlineAiState>({ status: "idle" })

  const [hostEl, setHostEl] = useState<HTMLDivElement | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const runRef = useRef(0)
  const termIdRef = useRef("")
  const sessionIdRef = useRef("")
  const cursorRef = useRef(0)
  const aliveRef = useRef(false)
  const pendingRef = useRef<string[]>([])
  const flushingRef = useRef(false)
  const inputTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const resizeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const readTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const noticeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const streamAbortRef = useRef<AbortController | null>(null)
  const openAbortRef = useRef<AbortController | null>(null)
  const aiAbortRef = useRef<AbortController | null>(null)

  const machineId = resolveMachineId(machine)
  const relay = useMemo(() => resolveMachineRelayTarget(machine), [machine])
  const availability = useMemo(() => canOpenMachineSSH(machine), [machine])
  const jumpCandidates = useMemo(
    () => (machine ? listJumpHostCandidates(machine, machines) : []),
    [machine, machines],
  )
  const selectedJumpMachine = useMemo(
    () => jumpCandidates.find((item) => resolveMachineId(item) === jumpMachineId) ?? null,
    [jumpCandidates, jumpMachineId],
  )

  const flashNotice = useCallback((text: string) => {
    setActionNotice(text)
    if (noticeTimerRef.current) clearTimeout(noticeTimerRef.current)
    noticeTimerRef.current = setTimeout(() => {
      noticeTimerRef.current = null
      setActionNotice("")
    }, 2600)
  }, [])

  const stopLoops = useCallback(() => {
    aliveRef.current = false
    if (openAbortRef.current) {
      openAbortRef.current.abort()
      openAbortRef.current = null
    }
    if (streamAbortRef.current) {
      streamAbortRef.current.abort()
      streamAbortRef.current = null
    }
    if (readTimerRef.current) {
      clearTimeout(readTimerRef.current)
      readTimerRef.current = null
    }
    if (inputTimerRef.current) {
      clearTimeout(inputTimerRef.current)
      inputTimerRef.current = null
    }
    if (resizeTimerRef.current) {
      clearTimeout(resizeTimerRef.current)
      resizeTimerRef.current = null
    }
    pendingRef.current = []
  }, [])

  const closeRemoteTerm = useCallback((targetRelay: { cluster: string; instance: string } | null) => {
    const term = termIdRef.current
    const sid = sessionIdRef.current
    termIdRef.current = ""
    if (!term || !sid || !targetRelay) return
    void terminalRequest(targetRelay, sid, { op: "close", term }).catch(() => undefined)
  }, [])

  // Reset jump host and AI state whenever switching target machine or closing modal.
  useEffect(() => {
    if (!open) {
      aiAbortRef.current?.abort()
      aiAbortRef.current = null
      setAiState({ status: "idle" })
      setAiQuestion("")
      setActionNotice("")
      setErrorMessage("")
      return
    }
    setJumpMachineId("")
    setHostKeyMode("warn")
    setAiState({ status: "idle" })
    setAiQuestion("")
    setErrorMessage("")
    setDetail("")
  }, [open, machineId])

  useEffect(() => () => {
    if (noticeTimerRef.current) clearTimeout(noticeTimerRef.current)
    aiAbortRef.current?.abort()
  }, [])

  useEffect(() => {
    if (!open || !machine) return
    const currentRelay = resolveMachineRelayTarget(machine)
    const run = ++runRef.current
    stopLoops()
    setErrorMessage("")
    setDetail("")

    if (session.demo) {
      setStatus("error")
      setErrorMessage("演示模式不连接真实主机的交互式 SSH 终端。")
      return
    }
    if (!availability.ok || !currentRelay) {
      setStatus("error")
      setErrorMessage(availability.reason || "该机器暂不具备发起 SSH 会话的条件。")
      return
    }

    const host = hostEl
    if (!host) return

    const sid = randomSession("ssh")
    sessionIdRef.current = sid
    cursorRef.current = 0
    termIdRef.current = ""

    const term = new Terminal({
      allowProposedApi: true,
      convertEol: true,
      cursorBlink: true,
      fontSize: 13,
      fontFamily:
        '"Geist Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Noto Sans Mono CJK SC", monospace',
      scrollback: 6000,
      theme: {
        background: "#090d16",
        foreground: "#e2e5e8",
        cursor: "#3c6afa",
        selectionBackground: "#292e37",
      },
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    try {
      const unicode11 = new Unicode11Addon()
      term.loadAddon(unicode11)
      term.unicode.activeVersion = "11"
    } catch {
      /* fallback to default unicode version */
    }
    term.open(host)
    try {
      fit.fit()
    } catch {
      /* noop */
    }
    termRef.current = term
    fitRef.current = fit

    const flushInput = async () => {
      if (flushingRef.current || !aliveRef.current || !termIdRef.current || runRef.current !== run) return
      if (pendingRef.current.length === 0) return
      flushingRef.current = true
      const chunk = pendingRef.current.join("")
      pendingRef.current = []
      try {
        await terminalRequest(currentRelay, sid, {
          op: "input",
          term: termIdRef.current,
          data: encodeTerminalBytesBase64(chunk),
        })
      } catch (err) {
        if (runRef.current === run && aliveRef.current) {
          const mapped = mapMachineSSHError(err, "ssh")
          stopLoops()
          setStatus("error")
          setErrorMessage(mapped.hint)
          term.write(`\r\n[终端输入中断：${mapped.hint}]\r\n`)
        }
      } finally {
        flushingRef.current = false
        if (aliveRef.current && runRef.current === run && pendingRef.current.length > 0) {
          void flushInput()
        }
      }
    }

    const queueInput = (data: string) => {
      if (!aliveRef.current || !termIdRef.current || !data || runRef.current !== run) return
      pendingRef.current.push(data)
      if (inputTimerRef.current) return
      inputTimerRef.current = setTimeout(() => {
        inputTimerRef.current = null
        void flushInput()
      }, 25)
    }

    const scheduleResize = () => {
      if (!aliveRef.current || !termIdRef.current || runRef.current !== run) return
      if (resizeTimerRef.current) clearTimeout(resizeTimerRef.current)
      resizeTimerRef.current = setTimeout(() => {
        if (!aliveRef.current || !termIdRef.current || runRef.current !== run) return
        void terminalRequest(currentRelay, sid, {
          op: "resize",
          term: termIdRef.current,
          cols: term.cols,
          rows: term.rows,
        }).catch(() => undefined)
      }, 200)
    }

    term.attachCustomKeyEventHandler((event) => {
      if (event.type !== "keydown") return true
      if (isImeKeyEvent(event)) return true
      const isCopy = (event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "c"
      if (isCopy && term.hasSelection()) {
        const selected = term.getSelection()
        if (selected && typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
          void navigator.clipboard.writeText(selected).then(() => flashNotice("已复制选中文本")).catch(() => undefined)
          return false
        }
      }
      return true
    })

    const imeGuard = installTerminalImeGuard({
      textarea: term.textarea,
      onFallbackData: queueInput,
      onAfterCommit: () => {
        if (typeof requestAnimationFrame !== "undefined") {
          requestAnimationFrame(() => {
            if (termRef.current === term) term.refresh(0, term.rows - 1)
          })
        }
      },
    })
    const onDataDisposable = term.onData((data) => {
      imeGuard.notifyXtermData(data)
      queueInput(data)
    })
    const onResizeDisposable = term.onResize(() => scheduleResize())

    const refit = () => {
      if (!host.clientWidth || !host.clientHeight) return
      try {
        fit.fit()
      } catch {
        /* noop */
      }
    }
    window.addEventListener("resize", refit)
    const resizeObserver = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => refit()) : null
    resizeObserver?.observe(host)

    const startPollLoop = async () => {
      if (!aliveRef.current || !termIdRef.current || runRef.current !== run) return
      try {
        const payload = await terminalRequest(currentRelay, sid, {
          op: "read",
          term: termIdRef.current,
          cursor: cursorRef.current,
        })
        if (!aliveRef.current || runRef.current !== run) return
        if (payload.truncated) {
          term.write("\r\n[输出过快，较早的部分已被丢弃]\r\n")
        }
        if (payload.data) {
          term.write(decodeBase64ToUint8Array(payload.data))
        }
        if (typeof payload.cursor === "number") cursorRef.current = payload.cursor
        if (payload.alive === false) {
          stopLoops()
          termIdRef.current = ""
          setStatus("closed")
          setDetail(`退出码 ${payload.exit ?? 0}`)
          term.write(`\r\n[远端 SSH 会话已结束，退出码 ${payload.exit ?? 0}]\r\n`)
          return
        }
      } catch (err) {
        if (!aliveRef.current || runRef.current !== run) return
        const mapped = mapMachineSSHError(err, "ssh")
        stopLoops()
        setStatus("error")
        setErrorMessage(mapped.hint)
        term.write(`\r\n[连接中断：${mapped.hint}]\r\n`)
        return
      }
      if (aliveRef.current && runRef.current === run) {
        readTimerRef.current = setTimeout(() => void startPollLoop(), 250)
      }
    }

    const startStreamLoop = async () => {
      if (!aliveRef.current || !termIdRef.current || runRef.current !== run) return
      const controller = new AbortController()
      streamAbortRef.current = controller
      let streamError: TerminalTransportError | null = null
      try {
        await streamTerminalOutput(
          {
            target: currentRelay,
            sessionId: sid,
            term: termIdRef.current,
            cursor: cursorRef.current,
            waitMs: 8000,
            signal: controller.signal,
          },
          (ev) => {
            if (!aliveRef.current || runRef.current !== run) return
            if (ev.type === "truncated") {
              term.write("\r\n[输出过快，较早的部分已被丢弃]\r\n")
            } else if (ev.type === "data") {
              if (ev.data) {
                term.write(decodeBase64ToUint8Array(ev.data))
              }
              if (typeof ev.cursor === "number") cursorRef.current = ev.cursor
            } else if (ev.type === "exit") {
              if (typeof ev.cursor === "number") cursorRef.current = ev.cursor
              stopLoops()
              termIdRef.current = ""
              setStatus("closed")
              setDetail(`退出码 ${ev.exit ?? 0}`)
              term.write(`\r\n[远端 SSH 会话已结束，退出码 ${ev.exit ?? 0}]\r\n`)
            } else if (ev.type === "error") {
              streamError = new TerminalTransportError(ev.error || "终端流已断开", ev.status, ev.code)
            }
          },
        )
        if (streamError && aliveRef.current && runRef.current === run) {
          throw streamError
        }
        if (aliveRef.current && runRef.current === run && !controller.signal.aborted) {
          readTimerRef.current = setTimeout(() => void startStreamLoop(), 250)
        }
      } catch (err) {
        if (controller.signal.aborted || !aliveRef.current || runRef.current !== run) return
        const mapped = mapMachineSSHError(err, "ssh")
        stopLoops()
        setStatus("error")
        setErrorMessage(mapped.hint)
        term.write(`\r\n[终端连接已断开：${mapped.hint}]\r\n`)
      } finally {
        if (streamAbortRef.current === controller) streamAbortRef.current = null
      }
    }

    const openController = new AbortController()
    openAbortRef.current = openController
    setStatus("connecting")
    const hostLabel = resolveMachineSSHHost(machine) || resolveMachineId(machine)
    const portLabel = resolveMachineSSHPort(machine)
    const jumpLabel = selectedJumpMachine
      ? ` 经跳板机 ${selectedJumpMachine.name || resolveMachineSSHHost(selectedJumpMachine)}`
      : ""
    term.write(`正在通过中转 Agent ${currentRelay.cluster}/${currentRelay.instance}${jumpLabel} 连接 ${hostLabel}:${portLabel}…\r\n`)

    void openMachineSSHTerminal({
      cluster: currentRelay.cluster,
      instance: currentRelay.instance,
      sessionId: sid,
      machine,
      cols: term.cols,
      rows: term.rows,
      jumpMachine: selectedJumpMachine,
      hostKeyMode,
      signal: openController.signal,
    })
      .then((opened) => {
        if (openAbortRef.current === openController) openAbortRef.current = null
        if (runRef.current !== run) {
          if (opened.term) {
            void terminalRequest(currentRelay, sid, { op: "close", term: opened.term }).catch(() => undefined)
          }
          return
        }
        if (!opened.term) {
          throw new Error("中转 Agent 未返回有效的 SSH 终端句柄")
        }
        termIdRef.current = opened.term
        cursorRef.current = opened.cursor ?? 0
        aliveRef.current = true
        setStatus("ready")
        setDetail(selectedJumpMachine ? `跳板机：${selectedJumpMachine.name || resolveMachineSSHHost(selectedJumpMachine)}` : "直连")
        term.focus()
        if (supportsTerminalLongPoll(opened)) {
          void startStreamLoop()
        } else {
          void startPollLoop()
        }
      })
      .catch((err) => {
        if (openAbortRef.current === openController) openAbortRef.current = null
        if (openController.signal.aborted || runRef.current !== run) return
        const mapped = mapMachineSSHError(err, "ssh")
        setStatus("error")
        setErrorMessage(mapped.hint)
        term.write(`\r\n[SSH 连接失败：${mapped.hint}]\r\n`)
      })

    return () => {
      onDataDisposable.dispose()
      onResizeDisposable.dispose()
      imeGuard.dispose()
      resizeObserver?.disconnect()
      window.removeEventListener("resize", refit)
      stopLoops()
      closeRemoteTerm(currentRelay)
      fitRef.current = null
      termRef.current = null
      term.dispose()
    }
  }, [
    availability.ok,
    availability.reason,
    closeRemoteTerm,
    flashNotice,
    hostEl,
    hostKeyMode,
    machine,
    open,
    reconnectTick,
    selectedJumpMachine,
    session.demo,
    stopLoops,
  ])

  const handleDisconnect = useCallback(() => {
    stopLoops()
    closeRemoteTerm(relay)
    setStatus("closed")
    setDetail("已手动断开")
    termRef.current?.write("\r\n[已手动断开 SSH 会话]\r\n")
  }, [closeRemoteTerm, relay, stopLoops])

  const handleReconnect = useCallback(() => {
    stopLoops()
    closeRemoteTerm(relay)
    setReconnectTick((n) => n + 1)
  }, [closeRemoteTerm, relay, stopLoops])

  const handleCopySelection = useCallback(async () => {
    const selected = termRef.current?.getSelection() ?? ""
    if (!selected) {
      flashNotice("请先在终端内拖选需要复制的内容")
      return
    }
    try {
      await navigator.clipboard.writeText(selected)
      flashNotice("已复制选中内容")
    } catch {
      flashNotice("浏览器未授权剪贴板写入，请使用快捷键复制")
    }
  }, [flashNotice])

  const handlePaste = useCallback(async () => {
    if (!aliveRef.current || !termIdRef.current || !relay || !sessionIdRef.current) {
      flashNotice("当前终端未连接，无法粘贴")
      return
    }
    try {
      const text = await navigator.clipboard.readText()
      if (!text) {
        flashNotice("剪贴板为空")
        return
      }
      await terminalRequest(relay, sessionIdRef.current, {
        op: "input",
        term: termIdRef.current,
        data: encodeTerminalBytesBase64(text),
      })
      termRef.current?.focus()
      flashNotice("已粘贴到终端")
    } catch {
      flashNotice("无法读取剪贴板，请在终端内直接使用 Ctrl+V / ⌘V")
    }
  }, [flashNotice, relay])

  const collectRecentTerminalOutput = useCallback((): string => {
    const buf = termRef.current?.buffer?.active
    if (!buf || buf.length === 0) return ""
    const end = Math.min(buf.length, buf.baseY + buf.cursorY + 1)
    const start = Math.max(0, end - 40)
    const lines: string[] = []
    for (let i = start; i < end; i += 1) {
      const line = buf.getLine(i)?.translateToString(true)
      if (line !== undefined) lines.push(line)
    }
    const joined = lines.join("\n").trim()
    if (!joined) return ""
    return clipTerminalTextForAi(joined, 6000).text
  }, [])

  const handleAskAi = useCallback(
    async (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      const question = aiQuestion.trim()
      if (!question || !relay || session.demo) return
      aiAbortRef.current?.abort()
      const controller = new AbortController()
      aiAbortRef.current = controller
      setAiState({ status: "loading", question })

      const recentOutput = collectRecentTerminalOutput()
      const hostLabel = resolveMachineSSHHost(machine) || machineId
      const contextLines = [
        `当前通过中转 Agent ${relay.cluster}/${relay.instance} 连接到受管 SSH 主机 ${machine?.name || machineId}（${hostLabel}:${resolveMachineSSHPort(machine)}）。`,
        recentOutput ? `最近终端输出如下：\n\`\`\`console\n${recentOutput}\n\`\`\`` : "当前尚无终端输出。",
        `运维问题：${question}`,
      ]

      try {
        const res = await requestTerminalAi({
          target: relay,
          sessionId: sessionIdRef.current || randomSession("ssh-ai"),
          question,
          action: "ask",
          contextPrompt: contextLines.join("\n\n"),
          signal: controller.signal,
        })
        if (controller.signal.aborted) return
        setAiState({
          status: "ready",
          question,
          model: res.model,
          explanation: res.explanation,
          commands: res.commands,
        })
        setAiQuestion("")
      } catch (err) {
        if (controller.signal.aborted) return
        const message =
          err instanceof TerminalAiError || err instanceof Error ? err.message : "单次 AI 调用失败"
        setAiState({ status: "error", question, message })
      } finally {
        if (aiAbortRef.current === controller) aiAbortRef.current = null
      }
    },
    [aiQuestion, collectRecentTerminalOutput, machine, machineId, relay, session.demo],
  )

  const handleInsertCommand = useCallback(
    async (command: string) => {
      if (!aliveRef.current || !termIdRef.current || !relay || !sessionIdRef.current) {
        flashNotice("终端未连接，无法填入命令")
        return
      }
      const payload = formatBracketedPaste(command, { run: false, clearLine: false })
      if (!payload) return
      try {
        await terminalRequest(relay, sessionIdRef.current, {
          op: "input",
          term: termIdRef.current,
          data: encodeTerminalBytesBase64(payload),
        })
        termRef.current?.focus()
        flashNotice("已填入终端输入行，请核对后按 Enter 执行")
      } catch (err) {
        flashNotice(`填入命令失败：${mapMachineSSHError(err, "ssh").hint}`)
      }
    },
    [flashNotice, relay],
  )

  const statusBadge = useMemo(() => {
    switch (status) {
      case "ready":
        return { variant: "success" as const, label: "已连接" }
      case "connecting":
        return { variant: "warning" as const, label: "连接中…" }
      case "closed":
        return { variant: "outline" as const, label: "已断开" }
      case "error":
        return { variant: "danger" as const, label: "连接失败" }
      default:
        return { variant: "outline" as const, label: "未连接" }
    }
  }, [status])

  const hostDisplay = resolveMachineSSHHost(machine)
  const portDisplay = resolveMachineSSHPort(machine)
  const userDisplay = resolveMachineSSHUser(machine)

  return (
    <Dialog
      open={open && Boolean(machine)}
      onOpenChange={(next) => {
        if (!next) onClose()
      }}
    >
      <DialogContent
        size="xl"
        className="max-w-5xl"
        onInteractOutside={(event) => event.preventDefault()}
      >
        <DialogHeader>
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <DialogTitle className="truncate">
                SSH 终端 · {machine?.name || machineId || "未命名主机"}
              </DialogTitle>
              <Badge variant={statusBadge.variant}>{statusBadge.label}</Badge>
              {detail ? <span className="text-xs text-muted-foreground">{detail}</span> : null}
            </div>
            <DialogDescription className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="font-mono">
                {userDisplay ? `${userDisplay}@` : ""}
                {hostDisplay || machineId}:{portDisplay}
              </span>
              {relay ? (
                <span className="font-mono">
                  中转 Agent：{relay.cluster}/{relay.instance}
                </span>
              ) : (
                <span>未绑定中转 Agent</span>
              )}
              {machine?.ssh_credential?.credential_name ? (
                <span className="font-mono">凭据：{machine.ssh_credential.credential_name}</span>
              ) : null}
            </DialogDescription>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button type="button" size="sm" variant="ghost" onClick={onClose}>
              关闭
            </Button>
          </div>
        </DialogHeader>

        <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted/20 px-4 py-2 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            <label className="inline-flex items-center gap-1.5">
              <span className="whitespace-nowrap text-muted-foreground">跳板机</span>
              <Select
                scale="sm"
                aria-label="选择跳板机"
                className="w-48"
                value={jumpMachineId}
                onChange={(e) => setJumpMachineId(e.target.value)}
              >
                <option value="">直连（不使用跳板机）</option>
                {jumpCandidates.map((cand) => {
                  const id = resolveMachineId(cand)
                  const addr = resolveMachineSSHHost(cand)
                  return (
                    <option key={id} value={id}>
                      {cand.name || id} ({addr})
                    </option>
                  )
                })}
              </Select>
            </label>
            <div className="inline-flex items-center gap-1.5">
              <span className="whitespace-nowrap text-muted-foreground">HostKey</span>
              <SegmentedControl
                ariaLabel="HostKey 校验模式"
                value={hostKeyMode}
                options={HOST_KEY_OPTIONS}
                onChange={(next) => setHostKeyMode(next)}
              />
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Button type="button" size="sm" variant="ghost" onClick={() => void handleCopySelection()}>
              复制
            </Button>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              disabled={status !== "ready"}
              onClick={() => void handlePaste()}
            >
              粘贴
            </Button>
            <Button type="button" size="sm" variant="outline" onClick={handleReconnect}>
              重连
            </Button>
            <Button
              type="button"
              size="sm"
              variant="danger-outline"
              disabled={status !== "ready" && status !== "connecting"}
              onClick={handleDisconnect}
            >
              断开
            </Button>
          </div>
        </div>

        <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-hidden p-4">
          {errorMessage ? (
            <StatusBanner tone="error" className="flex flex-wrap items-center justify-between gap-2">
              <span className="break-words">{errorMessage}</span>
              <Button type="button" size="sm" variant="outline" onClick={handleReconnect}>
                重试连接
              </Button>
            </StatusBanner>
          ) : null}

          {actionNotice ? (
            <StatusBanner tone="info" compact>
              {actionNotice}
            </StatusBanner>
          ) : null}

          <div
            className="min-h-80 h-96 w-full flex-1 overflow-hidden rounded-lg bg-background p-2"
            aria-label="交互式 SSH 终端画布"
          >
            <div ref={setHostEl} className="h-full w-full" />
          </div>

          <div className="space-y-2 border-t pt-2">
            <form
              onSubmit={(e) => void handleAskAi(e)}
              className="flex flex-wrap items-center gap-2"
            >
              <Input
                scale="sm"
                className="min-w-0 flex-1"
                aria-label="终端单次 AI 提问"
                placeholder="输入运维问题向单次 AI 求助（自动附带最近终端输出）…"
                value={aiQuestion}
                disabled={session.demo || !relay || aiState.status === "loading"}
                onChange={(e) => setAiQuestion(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229)) {
                    e.preventDefault()
                  }
                }}
              />
              {aiState.status === "loading" ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    aiAbortRef.current?.abort()
                    setAiState({ status: "idle" })
                  }}
                >
                  取消提问
                </Button>
              ) : (
                <Button
                  type="submit"
                  size="sm"
                  variant="primary"
                  disabled={!aiQuestion.trim() || session.demo || !relay}
                >
                  AI 建议
                </Button>
              )}
            </form>

            {aiState.status === "loading" ? (
              <p role="status" className="text-xs text-muted-foreground">
                正在结合最近终端输出生成单次建议…
              </p>
            ) : null}

            {aiState.status === "error" ? (
              <StatusBanner tone="error" compact>
                单次 AI 调用失败：{aiState.message}
              </StatusBanner>
            ) : null}

            {aiState.status === "ready" ? (
              <div className="space-y-2 border-t pt-2.5 text-xs">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-medium text-foreground">
                    AI 建议{aiState.model ? ` · ${aiState.model}` : ""}
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => setAiState({ status: "idle" })}
                  >
                    收起
                  </Button>
                </div>
                {aiState.explanation ? (
                  <p className="whitespace-pre-wrap text-muted-foreground">{aiState.explanation}</p>
                ) : null}
                {aiState.commands.length > 0 ? (
                  <ScrollArea className="max-h-36">
                    <div className="space-y-1.5 pr-2">
                      {aiState.commands.map((item, idx) => {
                        const risk = destructiveCommandReason(item.command)
                        return (
                          <div
                            key={`${idx}-${item.command}`}
                            className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/30 px-2.5 py-1.5"
                          >
                            <div className="min-w-0 flex-1 space-y-0.5">
                              <code className="block break-all font-mono text-xs text-foreground">
                                {item.command}
                              </code>
                              {item.description ? (
                                <span className="block text-muted-foreground">{item.description}</span>
                              ) : null}
                              {risk ? (
                                <Badge variant="warning">高风险：{risk}</Badge>
                              ) : null}
                            </div>
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              disabled={status !== "ready"}
                              onClick={() => void handleInsertCommand(item.command)}
                            >
                              填入终端
                            </Button>
                          </div>
                        )
                      })}
                    </div>
                  </ScrollArea>
                ) : null}
              </div>
            ) : null}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
