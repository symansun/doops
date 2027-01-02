"use client"

import { useMemo, useState } from "react"
import { ChevronDown, ChevronUp, X } from "lucide-react"
import type { Target } from "@/lib/core/client"
import {
  agentExecBarDisplayMode,
  destructiveCommandReason,
  latestAssistantShellBatch,
  type AssistantMessageLike,
} from "@/lib/agent/shell-blocks"
import { Button } from "../ui"

// AgentExecBar 仅在助手回复包含可执行 Shell 建议块时，提供一键「填入终端」或
// 「终端运行」的终端交接入口，并支持按需收起或关闭当前批次；不再在 AI 助手底部保留手动命令行输入框。
export function AgentExecBar({
  target,
  items,
  onRunInTerminal,
}: {
  target: Target
  items: readonly AssistantMessageLike[]
  onRunInTerminal?: (command: string, options?: { run?: boolean }) => void
}) {
  const where = `${target.cluster}/${target.instance}`
  const batch = useMemo(() => latestAssistantShellBatch(items, where), [items, where])
  const blocks = useMemo(
    () => batch.blocks.map((block) => ({ ...block, risk: destructiveCommandReason(block.command) })),
    [batch.blocks],
  )
  const [collapsed, setCollapsed] = useState(false)
  const [dismissedKey, setDismissedKey] = useState<string | null>(null)
  const dismissed = Boolean(batch.key) && dismissedKey === batch.key
  const displayMode = agentExecBarDisplayMode({
    blockCount: blocks.length,
    collapsed,
    dismissed,
  })
  if (displayMode === "hidden" || !onRunInTerminal) {
    return null
  }

  const isCollapsed = displayMode === "collapsed"

  return (
    <div
      data-testid="agent-exec-bar"
      className={
        isCollapsed
          ? "mx-4 my-2 flex shrink-0 flex-col rounded-md border border-border bg-muted/30 px-2 py-1.5 text-xs"
          : "mx-4 my-2 flex max-h-64 shrink-0 flex-col gap-1.5 rounded-md border border-border bg-muted/30 p-2 text-xs"
      }
    >
      <div className="flex items-center justify-between gap-2">
        <div className="min-w-0 truncate text-muted-foreground">
          助手建议的命令 · {where}
          <span className="ml-1.5 text-muted-foreground/80">（{blocks.length} 条）</span>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button
            type="button"
            size="sm"
            variant="ghost"
            aria-expanded={!isCollapsed}
            data-testid="agent-exec-bar-toggle"
            className="h-6 min-h-0 px-2 text-xs text-muted-foreground"
            title={isCollapsed ? "展开建议命令" : "收起建议命令"}
            onClick={() => setCollapsed((prev) => !prev)}
          >
            {isCollapsed ? (
              <>
                <ChevronDown aria-hidden="true" className="size-3.5" />
                <span>展开</span>
              </>
            ) : (
              <>
                <ChevronUp aria-hidden="true" className="size-3.5" />
                <span>收起</span>
              </>
            )}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            aria-label="关闭建议命令"
            data-testid="agent-exec-bar-close"
            className="h-6 min-h-0 px-2 text-xs text-muted-foreground"
            title="关闭当前建议命令"
            onClick={() => {
              setDismissedKey(batch.key)
              setCollapsed(false)
            }}
          >
            <X aria-hidden="true" className="size-3.5" />
            <span>关闭</span>
          </Button>
        </div>
      </div>
      {!isCollapsed && (
        <div className="flex min-h-0 flex-col gap-1.5 overflow-y-auto">
          {blocks.map((block) => (
            <div key={block.command} className="flex items-start gap-2">
              <div className="min-w-0 flex-1">
                <pre className="overflow-x-auto whitespace-pre-wrap break-all rounded bg-background/70 px-2 py-1 font-mono">{block.command}</pre>
                {block.risk && <div className="mt-0.5 text-destructive">高风险：{block.risk}</div>}
              </div>
              <Button
                type="button"
                size="sm"
                variant="primary"
                onClick={() => onRunInTerminal(block.command, { run: false })}
              >
                填入终端
              </Button>
              {!block.risk && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  title="经安全过滤后直接在同屏交互终端运行"
                  onClick={() => onRunInTerminal(block.command, { run: true })}
                >
                  终端运行
                </Button>
              )}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
