"use client"

import { useEffect, useState } from "react"
import { callTool, extractText, type Session, type Target } from "@/lib/client"
import {
  DEFAULT_FILE_LIBRARY_ROOT,
  buildFileLibraryProbeCommand,
  normalizeRelativePath,
  parseFileLibraryProbeOutput,
} from "@/lib/file-library"
import {
  fetchFileLibraryBinding,
  runFileLibraryObjectAction,
  syncFileLibraryObjectToAgent,
} from "@/lib/file-library-oss"
import { TOOLS } from "@/lib/gateway"
import {
  buildIncidentPostmortemDraft,
  type PostmortemTimelineItem,
} from "@/lib/incident-postmortem"
import { Button, Input, Modal, Stack, StatusBanner, Textarea } from "./ui"

function normalizePostmortemLibraryPath(raw: string): { path?: string; error?: string } {
  const trimmed = raw.trim().replace(/^\/+/, "")
  if (!trimmed) {
    return { error: "文件库路径不能为空" }
  }
  const withExt = /\.md$/i.test(trimmed) ? trimmed : `${trimmed}.md`
  const normalized = normalizeRelativePath(withExt)
  if (!normalized) {
    return { error: "文件路径不合法（禁止包含 .. 或空路径段）" }
  }
  if (normalized.length > 240) {
    return { error: "文件路径过长（最多 240 字符）" }
  }
  return { path: normalized }
}

export function IncidentPostmortemDialog({
  open,
  onClose,
  session,
  target,
  sessionId,
  items,
  onOpenInFiles,
}: {
  open: boolean
  onClose: () => void
  session: Session
  target: Target
  sessionId: string
  items: readonly PostmortemTimelineItem[]
  onOpenInFiles?: (filePath: string) => void
}) {
  const [docName, setDocName] = useState("")
  const [content, setContent] = useState("")
  const [saving, setSaving] = useState(false)
  const [savedPath, setSavedPath] = useState<string | null>(null)
  const [status, setStatus] = useState<{ kind: "ok" | "err"; text: string } | null>(null)

  useEffect(() => {
    if (!open) return
    const draft = buildIncidentPostmortemDraft({
      cluster: target.cluster,
      instance: target.instance,
      sessionId,
      items,
    })
    const defaultRel = draft.name.startsWith("knowledge/") ? draft.name : `knowledge/${draft.name}`
    setDocName(defaultRel)
    setContent(draft.content)
    setSavedPath(null)
    setStatus(null)
  }, [open, target.cluster, target.instance, sessionId, items])

  async function handleSave() {
    const checked = normalizePostmortemLibraryPath(docName)
    if (checked.error || !checked.path) {
      setStatus({ kind: "err", text: checked.error ?? "文件库路径不合法" })
      return
    }
    if (!content.trim()) {
      setStatus({ kind: "err", text: "复盘内容不能为空" })
      return
    }
    const relPath = checked.path
    setSaving(true)
    setStatus(null)
    try {
      let ossSaved = false
      if (!session.demo) {
        try {
          const binding = await fetchFileLibraryBinding(target.cluster, target.instance)
          if (binding.mode === "oss" && binding.binding) {
            await runFileLibraryObjectAction({
              cluster: target.cluster,
              instance: target.instance,
              op: "write_text",
              path: relPath,
              content,
            })
            void syncFileLibraryObjectToAgent({
              cluster: target.cluster,
              instance: target.instance,
              path: relPath,
              session_id: sessionId,
            }).catch(() => {})
            const fullOssPath = `${DEFAULT_FILE_LIBRARY_ROOT}/${relPath}`
            setSavedPath(fullOssPath)
            setStatus({
              kind: "ok",
              text: `已沉淀至对象存储文件库（s3://${binding.binding.bucket}/${relPath}）`,
            })
            ossSaved = true
          }
        } catch (err) {
          if (err instanceof Error && !err.message.includes("查询文件库存储绑定失败")) {
            throw err
          }
        }
      }

      if (!ossSaved) {
        let probeOut = ""
        await callTool(
          session,
          {
            cluster: target.cluster,
            instance: target.instance,
            tool: TOOLS.shell,
            arguments: { session_id: sessionId, command: buildFileLibraryProbeCommand() },
          },
          (ev) => {
            if (ev.type === "output" && ev.data) probeOut += ev.data
            else if (ev.type === "result" && !probeOut) probeOut = extractText(ev.result)
          },
        )
        const probe = parseFileLibraryProbeOutput(probeOut)
        const libRoot = probe.root || DEFAULT_FILE_LIBRARY_ROOT
        const fullPath = `${libRoot}/${relPath}`
        let writeErr = ""
        await callTool(
          session,
          {
            cluster: target.cluster,
            instance: target.instance,
            tool: TOOLS.fileWrite,
            arguments: { session_id: sessionId, path: fullPath, content },
          },
          (ev) => {
            if (ev.type === "error") writeErr = ev.error
          },
        )
        if (writeErr) throw new Error(writeErr)
        setSavedPath(fullPath)
        setStatus({
          kind: "ok",
          text: `已持久化沉淀至文件库：${fullPath}`,
        })
      }
    } catch (err) {
      setStatus({ kind: "err", text: err instanceof Error ? err.message : "写入文件库失败" })
    } finally {
      setSaving(false)
    }
  }

  if (!open) return null

  return (
    <Modal
      open={open}
      size="lg"
      title="沉淀故障复盘至文件库"
      description="自动从当前排障对话提炼结构化复盘草稿，已对常见密钥与口令模式脱敏，写入目标持久化文件库后可随时在文件库中预览、编辑或交由 AI 直读。"
      hideCloseButton
      onClose={onClose}
      footer={
        <>
          <Button type="button" variant="ghost" size="sm" onClick={onClose}>
            关闭
          </Button>
          {savedPath && onOpenInFiles && (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => {
                onClose()
                onOpenInFiles(savedPath)
              }}
            >
              在文件库中打开
            </Button>
          )}
          <Button type="button" variant="primary" size="sm" disabled={saving} onClick={() => void handleSave()}>
            {saving ? "写入中..." : "写入文件库"}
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
          <div className="text-xs font-medium text-foreground">文件库相对路径</div>
          <Input
            value={docName}
            onChange={(e) => setDocName(e.target.value)}
            placeholder="knowledge/postmortems/2026-12-23-incident.md"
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
