"use client"

import { useMemo } from "react"
import type { Target } from "@/lib/client"
import {
  agentExecBarDisplayMode,
  destructiveCommandReason,
  latestAssistantShellBlocks,
  type AssistantMessageLike,
} from "@/lib/shell-blocks"
import { Button } from "./ui"

// AgentExecBar 仅在助手回复包含可执行 Shell 建议块时，提供一键「填入终端」或
// 「终端运行」的终端交接入口；不再在 AI 助手底部保留手动命令行输入框。
export function AgentExecBar({
  target,
  items,
  onRunInTerminal,
}: {
  target: Target
  items: readonly AssistantMessageLike[]
  onRunInTerminal?: (command: string, options?: { run?: boolean }) => void
}) {
  const blocks = useMemo(
    () => latestAssistantShellBlocks(items).map((block) => ({ ...block, risk: destructiveCommandReason(block.command) })),
    [items],
  )
  const where = `${target.cluster}/${target.instance}`
  const displayMode = agentExecBarDisplayMode({ blockCount: blocks.length })
  if (displayMode === "hidden" || !onRunInTerminal) {
    return null
  }

  return (
    <div className="mx-4 mt-2 flex max-h-64 shrink-0 flex-col gap-2 overflow-y-auto rounded-md border border-border bg-muted/30 p-2 text-xs">
      <div className="flex flex-col gap-1">
        <div className="text-muted-foreground">助手建议的命令 · {where}</div>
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
    </div>
  )
}
