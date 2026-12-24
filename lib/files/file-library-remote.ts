import { callTool, extractText, type Session, type Target } from "../core/client.ts"
import { relativePathUnderRoot, type FileBrowserScope } from "./file-library.ts"
import { runFileLibraryObjectAction } from "./file-library-oss.ts"
import { formatBytes } from "./file-library-errors.ts"
import {
  assembleReadChunkCommand,
  assembleStatCommand,
  assembleUploadCommand,
  B64_BEGIN,
  B64_END,
  decodeBase64,
  encodeBase64Chunk,
  parseSentinelBlock,
  parseStatBlock,
  parseUploadReceipt,
  partFileName,
  planUploadParts,
  randomUploadId,
  sha256Hex,
  shq,
  TRANSFER_CHUNK_BYTES,
  UPLOAD_PARTS_DIR,
} from "./file-library-transfer.ts"
import { TOOLS } from "../core/gateway.ts"
import { appendShellOutput, shellResultOutcome } from "../agent/shell-blocks.ts"
import { workspaceRootPath } from "./file-library.ts"

export interface FilesRemoteTargetContext {
  session: Session
  target: Pick<Target, "cluster" | "instance">
  sessionId: string
}

export async function executeRemoteShell(
  ctx: FilesRemoteTargetContext,
  command: string,
  signal?: AbortSignal,
): Promise<{ output: string; error: string }> {
  const state = { output: "", progress: "" }
  let error = ""
  await callTool(
    ctx.session,
    {
      cluster: ctx.target.cluster,
      instance: ctx.target.instance,
      tool: TOOLS.shell,
      arguments: { session_id: ctx.sessionId, command },
      signal,
    },
    (ev) => {
      if (ev.type === "output") {
        const next = appendShellOutput(state, ev.data)
        state.output = next.output
        state.progress = next.progress
      } else if (ev.type === "result") {
        const outcome = shellResultOutcome(extractText(ev.result))
        if (!outcome.ok) error = outcome.text
      } else if (ev.type === "error") {
        error = ev.error
      }
    },
  )
  return { output: state.output, error }
}

export async function fetchRemoteFileBytes(
  ctx: FilesRemoteTargetContext,
  path: string,
  maxBytes: number,
): Promise<{ bytes: Uint8Array; size: number }> {
  const statRes = await executeRemoteShell(ctx, assembleStatCommand(path))
  if (statRes.error) throw new Error(statRes.error)
  const stat = parseStatBlock(statRes.output)
  if (!stat) throw new Error("无法读取远端文件信息")
  if (stat.size > maxBytes) {
    throw new Error(`文件大小 ${formatBytes(stat.size)} 超过限制 ${formatBytes(maxBytes)}`)
  }
  const bytes = new Uint8Array(stat.size)
  for (let offset = 0; offset < stat.size; offset += TRANSFER_CHUNK_BYTES) {
    const length = Math.min(TRANSFER_CHUNK_BYTES, stat.size - offset)
    const res = await executeRemoteShell(ctx, assembleReadChunkCommand(path, offset, length))
    if (res.error) throw new Error(res.error)
    const block = parseSentinelBlock(res.output, B64_BEGIN, B64_END)
    if (block === null) throw new Error("数据块缺失")
    const chunk = decodeBase64(block)
    if (chunk.length !== length) throw new Error("数据块长度不一致")
    bytes.set(chunk, offset)
  }
  const sha256 = await sha256Hex(bytes)
  if (sha256 !== stat.sha256) throw new Error("内容与远端 SHA-256 校验不一致")
  return { bytes, size: stat.size }
}

export async function writeRemoteFileText(
  ctx: FilesRemoteTargetContext & {
    activeRoot: string
    isOssMode: boolean
    scope: FileBrowserScope
  },
  path: string,
  text: string,
  signal?: AbortSignal,
): Promise<void> {
  const rel = relativePathUnderRoot(ctx.activeRoot, path)
  if (rel === null || !rel) throw new Error("写入路径必须位于当前根目录内")
  if (ctx.isOssMode) {
    await runFileLibraryObjectAction({
      cluster: ctx.target.cluster,
      instance: ctx.target.instance,
      op: "write_text",
      path: rel,
      content: text,
    })
    return
  }
  const toolPath = ctx.scope === "library" ? path : rel
  let err = ""
  await callTool(
    ctx.session,
    {
      cluster: ctx.target.cluster,
      instance: ctx.target.instance,
      tool: TOOLS.fileWrite,
      arguments: { session_id: ctx.sessionId, path: toolPath, content: text },
      signal,
    },
    (ev) => {
      if (ev.type === "error") err = ev.error
    },
  )
  if (err && ctx.scope === "library" && err.includes("unsafe workspace path")) {
    const bytes = new TextEncoder().encode(text)
    const sha256 = await sha256Hex(bytes)
    const safeSandbox = workspaceRootPath(ctx.sessionId)
    if (!safeSandbox) throw new Error("工作区路径无效")
    const uploadId = randomUploadId()
    const partsDir = `${safeSandbox}/${UPLOAD_PARTS_DIR}/${uploadId}`
    const partRel = `${UPLOAD_PARTS_DIR}/${uploadId}/${partFileName(0)}`
    let stageErr = ""
    await callTool(
      ctx.session,
      {
        cluster: ctx.target.cluster,
        instance: ctx.target.instance,
        tool: TOOLS.fileWrite,
        arguments: { session_id: ctx.sessionId, path: partRel, content: encodeBase64Chunk(bytes) },
        signal,
      },
      (ev) => {
        if (ev.type === "error") stageErr = ev.error
      },
    )
    if (stageErr) throw new Error(stageErr)
    const res = await executeRemoteShell(
      ctx,
      assembleUploadCommand({ root: safeSandbox, partsDir, target: path, sha256 }),
      signal,
    )
    if (res.error) throw new Error(res.error)
    const receipt = parseUploadReceipt(res.output, sha256)
    if (!receipt.ok) throw new Error(receipt.error)
    return
  }
  if (err) throw new Error(err)
}

export async function mkdirRemoteDir(
  ctx: FilesRemoteTargetContext & { activeRoot: string; isOssMode: boolean },
  dir: string,
  signal?: AbortSignal,
): Promise<void> {
  const safeRel = relativePathUnderRoot(ctx.activeRoot, dir)
  if (safeRel === null || !ctx.activeRoot) throw new Error("上传目录必须位于当前根目录内")
  if (ctx.isOssMode) {
    if (!safeRel) return
    await runFileLibraryObjectAction({
      cluster: ctx.target.cluster,
      instance: ctx.target.instance,
      op: "mkdir",
      path: safeRel,
    })
    return
  }
  const remoteDir = safeRel ? `${ctx.activeRoot}/${safeRel}` : ctx.activeRoot
  const res = await executeRemoteShell(ctx, `mkdir -p ${shq(remoteDir)}`, signal)
  if (res.error) throw new Error(res.error)
}

export async function uploadChunkedRemoteFile(
  ctx: FilesRemoteTargetContext,
  file: File,
  dest: string,
  onChunkProgress: (detail: string, percent?: number) => void,
  signal?: AbortSignal,
): Promise<void> {
  const safeSandbox = workspaceRootPath(ctx.sessionId)
  if (!safeSandbox) throw new Error("临时分片工作区路径无效")
  const buffer = await file.arrayBuffer()
  const sha256 = await sha256Hex(buffer)
  const bytes = new Uint8Array(buffer)
  const uploadId = randomUploadId()
  const partsDir = `${safeSandbox}/${UPLOAD_PARTS_DIR}/${uploadId}`
  const total = planUploadParts(file.size)
  for (let i = 0; i < total; i++) {
    if (signal?.aborted) throw new Error("已取消")
    onChunkProgress(`分片 ${i + 1}/${total}`, Math.round(((i + 1) / total) * 100))
    const chunk = encodeBase64Chunk(
      bytes.subarray(i * TRANSFER_CHUNK_BYTES, Math.min((i + 1) * TRANSFER_CHUNK_BYTES, bytes.length)),
    )
    const partRel = `${UPLOAD_PARTS_DIR}/${uploadId}/${partFileName(i)}`
    let stageErr = ""
    await callTool(
      ctx.session,
      {
        cluster: ctx.target.cluster,
        instance: ctx.target.instance,
        tool: TOOLS.fileWrite,
        arguments: { session_id: ctx.sessionId, path: partRel, content: chunk },
        signal,
      },
      (ev) => {
        if (ev.type === "error") stageErr = ev.error
      },
    )
    if (stageErr) throw new Error(stageErr)
  }
  if (signal?.aborted) throw new Error("已取消")
  onChunkProgress("校验中…")
  const res = await executeRemoteShell(
    ctx,
    assembleUploadCommand({ root: safeSandbox, partsDir, target: dest, sha256 }),
    signal,
  )
  if (res.error) throw new Error(res.error)
  const receipt = parseUploadReceipt(res.output, sha256)
  if (!receipt.ok) throw new Error(receipt.error)
}
