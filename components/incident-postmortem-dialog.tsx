"use client"

import { useEffect, useState } from "react"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import {
  buildIncidentPostmortemDraft,
  type PostmortemTimelineItem,
} from "@/lib/incident-postmortem"
import {
  createKnowledgeDoc,
  KB_SCOPE_LABELS,
  normalizeKBPathInput,
  parseTagsInput,
  type KBDocument,
  type KBScope,
} from "@/lib/kb-client"
import { Button, Input, Modal, Select, Stack, StatusBanner, Textarea } from "./ui"

export function IncidentPostmortemDialog({
  open,
  onClose,
  session,
  target,
  sessionId,
  items,
  onOpenInKB,
}: {
  open: boolean
  onClose: () => void
  session: Session
  target: Target
  sessionId: string
  items: readonly PostmortemTimelineItem[]
  onOpenInKB?: (docId: string) => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const [docName, setDocName] = useState("")
  const [scope, setScope] = useState<KBScope>("target")
  const [tagsText, setTagsText] = useState("复盘")
  const [content, setContent] = useState("")
  const [saving, setSaving] = useState(false)
  const [savedDoc, setSavedDoc] = useState<KBDocument | null>(null)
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
    setScope("target")
    setTagsText("复盘")
    setContent(draft.content)
    setSavedDoc(null)
    setStatus(null)
  }, [open, target.cluster, target.instance, sessionId, items])

  async function handleSave() {
    const checked = normalizeKBPathInput(docName)
    if (checked.error || !checked.path) {
      setStatus({ kind: "err", text: checked.error ?? "文档路径不合法" })
      return
    }
    if (!content.trim()) {
      setStatus({ kind: "err", text: "复盘内容不能为空" })
      return
    }
    setSaving(true)
    setStatus(null)
    try {
      const effectiveScope: KBScope = scope === "global" && !isAdmin ? "target" : scope
      const created = await createKnowledgeDoc({
        scope: effectiveScope,
        cluster: effectiveScope === "global" ? undefined : target.cluster,
        instance: effectiveScope === "target" ? target.instance : undefined,
        path: checked.path,
        category: "postmortem",
        tags: parseTagsInput(tagsText),
        content,
        source_session_id: sessionId,
        upsert: true,
      })
      setSavedDoc(created)
      setStatus({
        kind: "ok",
        text: `已持久化沉淀至控制面知识库（${KB_SCOPE_LABELS[created.scope]} · v${created.revision}）：${created.path}`,
      })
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
      description="自动从当前排障对话提炼结构化复盘草稿，已对常见密钥与口令模式脱敏，写入控制面知识库后跨升级持久保存且支持 AI 与巡检自动检索。"
      hideCloseButton
      onClose={onClose}
      footer={
        <>
          <Button type="button" variant="ghost" size="sm" onClick={onClose}>
            关闭
          </Button>
          {savedDoc && onOpenInKB && (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => {
                onClose()
                onOpenInKB(savedDoc.id)
              }}
            >
              在知识库中打开
            </Button>
          )}
          <Button type="button" variant="primary" size="sm" disabled={saving} onClick={() => void handleSave()}>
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
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
          <div className="space-y-1.5 sm:col-span-2">
            <div className="text-xs font-medium text-foreground">知识库路径</div>
            <Input
              value={docName}
              onChange={(e) => setDocName(e.target.value)}
              placeholder="postmortems/2026-12-23-incident.md"
            />
          </div>
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-foreground">沉淀作用域</div>
            <Select
              aria-label="复盘沉淀作用域"
              value={scope}
              onChange={(e) => setScope(e.target.value as KBScope)}
            >
              <option value="target">当前目标（{target.instance}）</option>
              <option value="cluster">当前集群（{target.cluster}）</option>
              {isAdmin && <option value="global">全局共享</option>}
            </Select>
          </div>
        </div>
        <div className="space-y-1.5">
          <div className="text-xs font-medium text-foreground">标签（逗号分隔）</div>
          <Input
            value={tagsText}
            onChange={(e) => setTagsText(e.target.value)}
            placeholder="复盘, redis, 磁盘告警"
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
