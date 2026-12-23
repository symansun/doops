import { callTool, extractText, type Session, type Target } from "@/lib/client"
import { TOOLS } from "@/lib/gateway"
import { workspaceRootPath } from "@/lib/workspace-path"
import {
  assembleUploadCommand,
  encodeBase64Chunk,
  parseUploadReceipt,
  partFileName,
  planUploadParts,
  randomUploadId,
  sha256Hex,
  shq,
  TRANSFER_CHUNK_BYTES,
  UPLOAD_PARTS_DIR,
} from "@/lib/files-transfer"

export function sanitizeReportFilename(name: string): string {
  const base = name.split(/[\\/]/).pop() || "report.txt"
  const cleaned = base.replace(/[^\p{L}\p{N}._-]+/gu, "_").replace(/^_+|_+$/g, "")
  return cleaned.slice(0, 96) || "report.txt"
}

export async function uploadFileToAgentWorkspace({
  session,
  target,
  sessionId,
  relativeDir,
  file,
  onProgress,
  signal,
}: {
  session: Session
  target: Target
  sessionId: string
  relativeDir: string
  file: File
  onProgress?: (detail: string) => void
  signal?: AbortSignal
}): Promise<{ workspacePath: string; relativePath: string; filename: string }> {
  const safeRoot = workspaceRootPath(sessionId)
  if (!safeRoot) throw new Error("工作区路径无效")
  if (file.size > 64 * 1024 * 1024) throw new Error("单个报告文件不能超过 64 MiB")

  const stamp = new Date().toISOString().slice(0, 10).replace(/-/g, "")
  const safeName = `${stamp}-${sanitizeReportFilename(file.name)}`
  const cleanDir = relativeDir.replace(/^\/+|\/+$/g, "")
  const relativePath = cleanDir ? `${cleanDir}/${safeName}` : safeName
  const dest = `${safeRoot}/${relativePath}`

  const runShell = async (command: string): Promise<{ output: string; error?: string }> => {
    let output = ""
    let error: string | undefined
    await callTool(
      session,
      { cluster: target.cluster, instance: target.instance, tool: TOOLS.shell, arguments: { session_id: sessionId, command }, signal },
      (ev) => {
        if (ev.type === "output" && ev.data) output += ev.data
        else if (ev.type === "result" && !output) output = extractText(ev.result)
        else if (ev.type === "error") error = ev.error
      },
    )
    return { output, error }
  }

  const writeRemote = async (path: string, content: string) => {
    let error: string | undefined
    await callTool(
      session,
      { cluster: target.cluster, instance: target.instance, tool: TOOLS.fileWrite, arguments: { session_id: sessionId, path, content }, signal },
      (ev) => {
        if (ev.type === "error") error = ev.error
      },
    )
    if (error) throw new Error(error)
  }

  onProgress?.("正在准备上传目录…")
  const mkdirRes = await runShell(`mkdir -p ${shq(`${safeRoot}/${cleanDir}`)}`)
  if (mkdirRes.error) throw new Error(mkdirRes.error)

  const buffer = await file.arrayBuffer()
  const sha256 = await sha256Hex(buffer)
  const bytes = new Uint8Array(buffer)
  const uploadId = randomUploadId()
  const partsDir = `${safeRoot}/${UPLOAD_PARTS_DIR}/${uploadId}`
  const total = planUploadParts(file.size)

  for (let i = 0; i < total; i++) {
    if (signal?.aborted) throw new Error("已取消上传")
    onProgress?.(`正在上传分片 ${i + 1}/${total}…`)
    const chunk = encodeBase64Chunk(
      bytes.subarray(i * TRANSFER_CHUNK_BYTES, Math.min((i + 1) * TRANSFER_CHUNK_BYTES, bytes.length)),
    )
    await writeRemote(`${partsDir}/${partFileName(i)}`, chunk)
  }

  onProgress?.("正在校验文件完整性…")
  const assembleRes = await runShell(
    assembleUploadCommand({ root: safeRoot, partsDir, target: dest, sha256 }),
  )
  if (assembleRes.error) throw new Error(assembleRes.error)
  const receipt = parseUploadReceipt(assembleRes.output, sha256)
  if (!receipt.ok) throw new Error(receipt.error)

  return { workspacePath: dest, relativePath, filename: file.name }
}
