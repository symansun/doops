import { apiRequest } from "./api-client"
import { mimeTypeForPath } from "./file-library"

export interface FileLibraryBucketBinding {
  id?: string
  cluster: string
  instance: string
  bucket: string
  prefix: string
  credential_ref: string
  endpoint: string
  path_style: boolean
  max_upload_bytes: number
  auto_create_bucket: boolean
  updated_at?: string
}

export interface FileLibraryBindingResponse {
  mode: "oss" | "local_pvc"
  cluster: string
  instance: string
  binding?: FileLibraryBucketBinding
  max_upload_bytes: number
}

export interface FileLibraryObjectEntry {
  name: string
  path: string
  is_dir: boolean
  size?: number
  last_modified?: string
  etag?: string
}

export interface FileLibraryUploadProgress {
  uploadedBytes: number
  totalBytes: number
  partDone: number
  partTotal: number
  speedBps: number
}

export interface FileLibrarySyncResult {
  local_path: string
  size: number
  etag?: string
  cached: boolean
  elapsed_ms: number
}

export async function fetchFileLibraryBinding(
  cluster: string,
  instance: string,
): Promise<FileLibraryBindingResponse> {
  const qs = new URLSearchParams({ cluster, instance }).toString()
  return apiRequest<FileLibraryBindingResponse>(`/api/file-library/binding?${qs}`, {
    method: "GET",
    fallbackError: "查询文件库存储绑定失败",
  })
}

export async function mutateFileLibraryBinding(payload: {
  op: "bind" | "unbind"
  cluster: string
  instance: string
  bucket?: string
  prefix?: string
  credential_ref?: string
  path_style?: boolean
  auto_create_bucket?: boolean
  max_upload_bytes?: number
}): Promise<FileLibraryBindingResponse> {
  return apiRequest<FileLibraryBindingResponse>("/api/file-library/binding", {
    method: "POST",
    body: payload,
    fallbackError: payload.op === "unbind" ? "解绑对象存储失败" : "绑定对象存储失败",
  })
}

export async function listFileLibraryObjects(
  cluster: string,
  instance: string,
  prefix: string,
): Promise<{ bucket: string; prefix: string; entries: FileLibraryObjectEntry[] }> {
  const qs = new URLSearchParams({ cluster, instance, prefix }).toString()
  return apiRequest<{ bucket: string; prefix: string; entries: FileLibraryObjectEntry[] }>(
    `/api/file-library/objects?${qs}`,
    {
      method: "GET",
      fallbackError: "列举对象存储目录失败",
    },
  )
}

export async function presignFileLibraryGet(payload: {
  cluster: string
  instance: string
  path: string
  download?: boolean
  inline_text?: boolean
}): Promise<{
  url: string
  bucket: string
  key: string
  path: string
  size: number
  etag: string
  content_type: string
  text?: string
}> {
  return apiRequest("/api/file-library/presign-get", {
    method: "POST",
    body: payload,
    fallbackError: "获取对象下载/预览地址失败",
  })
}

export async function runFileLibraryObjectAction(payload: {
  cluster: string
  instance: string
  op: "mkdir" | "write_text" | "rename" | "delete"
  path: string
  new_path?: string
  content?: string
  is_dir?: boolean
}): Promise<{ ok: boolean; path?: string; size?: number; etag?: string }> {
  return apiRequest("/api/file-library/object/action", {
    method: "POST",
    body: payload,
    fallbackError: "对象存储操作失败",
  })
}

export async function syncFileLibraryObjectToAgent(payload: {
  cluster: string
  instance: string
  path: string
  session_id?: string
}): Promise<FileLibrarySyncResult> {
  return apiRequest<FileLibrarySyncResult>("/api/file-library/sync-to-agent", {
    method: "POST",
    body: payload,
    fallbackError: "同步文件到 Agent 本地缓存失败",
  })
}

async function putBlobWithRetry(
  url: string,
  body: Blob,
  contentType: string | undefined,
  signal?: AbortSignal,
): Promise<string> {
  let lastErr: Error | null = null
  for (let attempt = 0; attempt < 3; attempt++) {
    if (signal?.aborted) throw new Error("已取消上传")
    try {
      const headers: Record<string, string> = {}
      if (contentType) headers["Content-Type"] = contentType
      const resp = await fetch(url, {
        method: "PUT",
        body,
        headers,
        signal,
      })
      if (!resp.ok) {
        throw new Error(`对象存储返回 HTTP ${resp.status}`)
      }
      return (resp.headers.get("etag") || "").trim()
    } catch (err) {
      lastErr = err instanceof Error ? err : new Error(String(err))
      if (signal?.aborted) throw new Error("已取消上传")
      if (attempt < 2) {
        await new Promise((r) => setTimeout(r, 600 * (attempt + 1)))
      }
    }
  }
  throw lastErr || new Error("分片上传失败")
}

/**
 * 浏览器直传文件到该 Agent 关联的 OSS/S3 Bucket：
 * - ≤16 MiB 单次预签名 PutObject
 * - >16 MiB（支持 1 GiB～5 GiB）按 16 MiB 切片 4 路并发 Multipart 直传，零 Gateway 内存开销
 * - 取消或异常自动调用 abort 清理对象存储碎片
 */
export async function uploadFileToOSS({
  cluster,
  instance,
  path,
  file,
  concurrency = 4,
  onProgress,
  signal,
}: {
  cluster: string
  instance: string
  path: string
  file: File
  concurrency?: number
  onProgress?: (progress: FileLibraryUploadProgress) => void
  signal?: AbortSignal
}): Promise<{ bucket: string; key: string; path: string; etag?: string }> {
  const contentType = file.type || mimeTypeForPath(file.name)
  const init = await apiRequest<{
    mode: "single" | "multipart"
    bucket: string
    key: string
    path: string
    upload_id?: string
    part_size: number
    parts: { part_number: number; url: string }[]
  }>("/api/file-library/upload/init", {
    method: "POST",
    body: {
      cluster,
      instance,
      path,
      size: file.size,
      content_type: contentType,
    },
    fallbackError: "初始化对象存储上传失败",
  })

  const startedAt = Date.now()
  if (init.mode === "single") {
    const part = init.parts[0]
    if (!part) throw new Error("未收到上传地址")
    const etag = await putBlobWithRetry(part.url, file, contentType, signal)
    const elapsedSec = Math.max(0.05, (Date.now() - startedAt) / 1000)
    onProgress?.({
      uploadedBytes: file.size,
      totalBytes: file.size,
      partDone: 1,
      partTotal: 1,
      speedBps: Math.round(file.size / elapsedSec),
    })
    return { bucket: init.bucket, key: init.key, path: init.path, etag: etag.replace(/^"|"$/g, "") }
  }

  const uploadId = init.upload_id || ""
  const partSize = init.part_size
  const totalParts = init.parts.length
  const completed: { part_number: number; etag: string }[] = new Array(totalParts)
  let nextIdx = 0
  let doneParts = 0
  let uploadedBytes = 0

  try {
    const workers = Array.from({ length: Math.min(concurrency, totalParts) }, async () => {
      while (true) {
        if (signal?.aborted) throw new Error("已取消上传")
        const idx = nextIdx++
        if (idx >= totalParts) break
        const part = init.parts[idx]
        const start = idx * partSize
        const end = Math.min(start + partSize, file.size)
        const slice = file.slice(start, end)
        const etag = await putBlobWithRetry(part.url, slice, undefined, signal)
        completed[idx] = { part_number: part.part_number, etag }
        doneParts++
        uploadedBytes += end - start
        const elapsedSec = Math.max(0.1, (Date.now() - startedAt) / 1000)
        onProgress?.({
          uploadedBytes,
          totalBytes: file.size,
          partDone: doneParts,
          partTotal: totalParts,
          speedBps: Math.round(uploadedBytes / elapsedSec),
        })
      }
    })
    await Promise.all(workers)

    const done = await apiRequest<{ ok: boolean; bucket: string; key: string; path: string; etag?: string }>(
      "/api/file-library/upload/complete",
      {
        method: "POST",
        body: {
          cluster,
          instance,
          path: init.path,
          upload_id: uploadId,
          parts: completed,
        },
        fallbackError: "合并对象存储分片失败",
      },
    )
    return { bucket: done.bucket, key: done.key, path: done.path, etag: done.etag }
  } catch (err) {
    if (uploadId) {
      void apiRequest("/api/file-library/upload/abort", {
        method: "POST",
        body: { cluster, instance, path: init.path, upload_id: uploadId },
      }).catch(() => {})
    }
    throw err
  }
}
