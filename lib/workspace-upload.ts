import { callTool, extractText, type Session, type Target } from "@/lib/client"
import { TOOLS } from "@/lib/gateway"
import { buildFileLibraryProbeCommand, DEFAULT_FILE_LIBRARY_ROOT, parseFileLibraryProbeOutput } from "@/lib/file-library"
import { fetchFileLibraryBinding, syncFileLibraryObjectToAgent, uploadFileToOSS } from "@/lib/file-library-oss"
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

/**
 * 上传文件到目标 Agent 的持久化文件库目录（默认 `/data/doops/files/<subdir>/`），
 * 避免会话沙箱清理后原始报告丢失，同时在控制台「文件库」中即时可见、可供 AI 本地直读。
 */
export async function uploadFileToFileLibrary({
  session,
  target,
  sessionId,
  subdir = "security-reports",
  file,
  onProgress,
  signal,
}: {
  session: Session
  target: Target
  sessionId: string
  subdir?: string
  file: File
  onProgress?: (detail: string) => void
  signal?: AbortSignal
}): Promise<{ workspacePath: string; relativePath: string; filename: string; fileLibraryRoot: string }> {
  const cleanSub = subdir
    .split("/")
    .map((s) => s.trim())
    .filter((s) => s && s !== "." && s !== "..")
    .join("/")

  // 优先走该 Agent 绑定的 OSS 对象存储（支持 1 GiB 直传 + 集群内网高速同步至 Agent 本地）
  try {
    const binding = await fetchFileLibraryBinding(target.cluster, target.instance)
    if (binding.mode === "oss" && binding.binding) {
      const stamp = new Date().toISOString().slice(0, 10).replace(/-/g, "")
      const safeName = `${stamp}-${sanitizeReportFilename(file.name)}`
      const relPath = cleanSub ? `${cleanSub}/${safeName}` : safeName
      onProgress?.(`正在直传到对象存储（${binding.binding.bucket}）…`)
      await uploadFileToOSS({
        cluster: target.cluster,
        instance: target.instance,
        path: relPath,
        file,
        signal,
        onProgress: (p) => {
          const pct = p.totalBytes > 0 ? Math.min(100, Math.round((p.uploadedBytes / p.totalBytes) * 100)) : 100
          onProgress?.(`正在上传到对象存储 ${pct}%（分片 ${p.partDone}/${p.partTotal}）…`)
        },
      })
      onProgress?.("正在高速同步到 Agent 本地文件库…")
      const synced = await syncFileLibraryObjectToAgent({
        cluster: target.cluster,
        instance: target.instance,
        path: relPath,
        session_id: sessionId,
      })
      return {
        workspacePath: synced.local_path,
        relativePath: relPath,
        filename: file.name,
        fileLibraryRoot: DEFAULT_FILE_LIBRARY_ROOT,
      }
    }
  } catch (err) {
    // 仅在未绑定或查询不可用时静默回退本地 PVC；真正的上传错误直接抛出。
    if (err instanceof Error && !err.message.includes("查询文件库存储绑定失败")) {
      throw err
    }
  }

  onProgress?.("正在探测 Agent 文件库根目录…")
  let probeOut = ""
  await callTool(
    session,
    {
      cluster: target.cluster,
      instance: target.instance,
      tool: TOOLS.shell,
      arguments: { session_id: sessionId, command: buildFileLibraryProbeCommand() },
      signal,
    },
    (ev) => {
      if (ev.type === "output" && ev.data) probeOut += ev.data
    },
  )
  const probe = parseFileLibraryProbeOutput(probeOut)
  const libRoot = probe.root || DEFAULT_FILE_LIBRARY_ROOT

  const staged = await uploadFileToAgentWorkspace({
    session,
    target,
    sessionId,
    relativeDir: ".doops/file-library-staging",
    file,
    onProgress,
    signal,
  })
  const safeBase = staged.relativePath.split("/").pop() || sanitizeReportFilename(file.name)
  const relPath = cleanSub ? `${cleanSub}/${safeBase}` : safeBase
  const destDir = cleanSub ? `${libRoot}/${cleanSub}` : libRoot
  const destPath = `${libRoot}/${relPath}`

  onProgress?.("正在归档到持久化文件库…")
  let error: string | undefined
  await callTool(
    session,
    {
      cluster: target.cluster,
      instance: target.instance,
      tool: TOOLS.shell,
      arguments: {
        session_id: sessionId,
        command: `mkdir -p ${shq(destDir)} && mv -f ${shq(staged.workspacePath)} ${shq(destPath)} && ls -lh ${shq(destPath)}`,
      },
      signal,
    },
    (ev) => {
      if (ev.type === "error") error = ev.error
    },
  )
  if (error) throw new Error(`归档到文件库失败：${error}`)

  return { workspacePath: destPath, relativePath: relPath, filename: file.name, fileLibraryRoot: libRoot }
}

/** @deprecated 请使用 uploadFileToFileLibrary */
export const uploadFileToKnowledgeBase = uploadFileToFileLibrary
