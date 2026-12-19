"use client"

import { useEffect, useState } from "react"
import { callTool, type Session, type Target } from "@/lib/client"
import { TOOLS } from "@/lib/gateway"
import {
  buildIncidentPostmortemDraft,
  type PostmortemTimelineItem,
} from "@/lib/incident-postmortem"
import { Button, Input, Modal, Stack, StatusBanner, Textarea } from "./ui"

export function IncidentPostmortemDialog({
  open,
  onClose,
  session,
  target,
  sessionId,
  items,
}: {
  open: boolean
  onClose: () => void
  session: Session
  target: Target
  sessionId: string
  items: readonly PostmortemTimelineItem[]
}) {
  const [docName, setDocName] = useState("")
  const [content, setContent] = useState("")
  const [saving, setSaving] = useState(false)
  const [status, setStatus] = useState<{ kind: "ok" | "err"; text: string } | null>(null)

  useEffect(() => {
    if (!open) return
    const draft = buildIncidentPostmortemDraft({
      cluster: target.cluster,
      instance: target.instance,
      sessionId,
      items,
    })
    setDocName(draft.name)
    setContent(draft.content)
    setStatus(null)
  }, [open, target.cluster, target.instance, sessionId, items])

  async function handleSave() {
    const cleanName = docName.trim()
    if (!cleanName || !content.trim()) {
      setStatus({ kind: "err", text: "文档路径与复盘内容不能为空" })
      return
    }
    setSaving(true)
    setStatus(null)
    try {
      let writeError = ""
      await callTool(
        session,
        {
          cluster: target.cluster,
          instance: target.instance,
          tool: TOOLS.kb,
          arguments: {
            session_id: sessionId,
            operation: "write",
            name: cleanName,
            content,
          },
        },
        (ev) => {
          if (ev.type === "error") writeError = ev.error
        },
      )
      if (writeError) {
        setStatus({ kind: "err", text: writeError })
      } else {
        setStatus({ kind: "ok", text: `已沉淀至知识库：${cleanName}` })
      }
    } catch (err) {
      setStatus({ kind: "err", text: err instanceof Error ? err.message : "写入知识库失败" })
    } finally {
      setSaving(false)
    }
  }

  if (!open) return null

  return (
    <Modal
      open={open}
      size="lg"
      title="沉淀故障复盘至知识库"
      description="自动从当前排障对话提炼结构化复盘草稿，并已对常见密钥与口令模式脱敏。保存前可自由修订。"
      hideCloseButton
      onClose={onClose}
      footer={
        <>
          <Button type="button" variant="ghost" size="sm" onClick={onClose}>
            关闭
          </Button>
          <Button type="button" size="sm" disabled={saving} onClick={() => void handleSave()}>
            {saving ? "写入中..." : "写入知识库"}
          </Button>
        </>
      }
    >
      <Stack gap={3}>
        {status && (
          <StatusBanner tone={status.kind === "ok" ? "success" : "error"}>
            {status.text}
          </StatusBanner>
        )}
        <div className="space-y-1.5">
          <div className="text-xs font-medium text-foreground">知识库路径</div>
          <Input
            value={docName}
            onChange={(e) => setDocName(e.target.value)}
            placeholder="postmortems/2026-12-12-incident.md"
          />
        </div>
        <div className="space-y-1.5">
          <div className="text-xs font-medium text-foreground">复盘内容（Markdown）</div>
          <Textarea
            rows={14}
            value={content}
            onChange={(e) => setContent(e.target.value)}
            className="font-mono text-xs"
          />
        </div>
      </Stack>
    </Modal>
  )
}
