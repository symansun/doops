import type { Target } from "../core/client.ts"

export const DEFAULT_FILE_LIBRARY_ROOT = "/data/doops/files"
export const FL_PROBE_BEGIN = "__DOOPS_FL_PROBE_BEGIN__"
export const FL_PROBE_END = "__DOOPS_FL_PROBE_END__"

export type FileBrowserScope = "library" | "sandbox"

export interface FileLibraryStatus {
  root: string
  persistent: boolean
  fstype: string
  freeBytes: number
  totalBytes: number
  mountPoint: string
  probed: boolean
}

export interface FileLibraryQuickDir {
  id: string
  label: string
  rel: string
}

export const FILE_LIBRARY_QUICK_DIRS: readonly FileLibraryQuickDir[] = [
  { id: "root", label: "全部文件", rel: "" },
  { id: "releases", label: "部署包", rel: "releases" },
  { id: "knowledge", label: "运维文档", rel: "knowledge" },
  { id: "security-reports", label: "安全报告", rel: "security-reports" },
  { id: "exports", label: "导出备份", rel: "exports" },
  { id: "shared", label: "共享资料", rel: "shared" },
] as const

const EPHEMERAL_FS_TYPES = new Set(["overlay", "overlayfs", "tmpfs", "ramfs", "rootfs", "devtmpfs"])

const TEXT_FILE_EXT =
  /\.(txt|md|markdown|mdx|json|ya?ml|toml|ini|conf|cfg|env|sh|bash|zsh|py|js|ts|tsx|jsx|go|rs|java|c|h|cpp|cs|rb|php|sql|html?|css|scss|xml|csv|log|gitignore|dockerfile|properties|lock)$/i
const MARKDOWN_EXT = /\.(md|markdown|mdx)$/i
const IMAGE_EXT = /\.(png|jpe?g|gif|webp)$/i
const PDF_EXT = /\.pdf$/i
const VULN_REPORT_EXT = /\.(pdf|docx?|xlsx?|csv|html?|md|markdown|txt|json|png|jpe?g)$/i

export function normalizeRootPath(root: string): string | null {
  const trimmed = root.trim().replace(/\/+$/, "")
  if (!trimmed.startsWith("/") || trimmed === "/" || trimmed.includes("\0")) return null
  const parts = trimmed.split("/").filter(Boolean)
  if (parts.length === 0 || parts.some((p) => p === "." || p === "..")) return null
  return `/${parts.join("/")}`
}

export function normalizeRelativePath(path: string): string | null {
  if (!path || path === ".") return ""
  if (path !== path.trim() || path.startsWith("/") || path.includes("\0")) return null
  const parts = path.split("/")
  if (parts.some((part) => !part || part === "." || part === "..")) return null
  return parts.join("/")
}

export function relativePathUnderRoot(root: string, absolutePath: string): string | null {
  const cleanRoot = normalizeRootPath(root)
  if (!cleanRoot) return null
  const cleanAbs = absolutePath.trim().replace(/\/+$/, "")
  if (cleanAbs === cleanRoot) return ""
  if (!cleanAbs.startsWith(`${cleanRoot}/`)) return null
  return normalizeRelativePath(cleanAbs.slice(cleanRoot.length + 1))
}

export function absolutePathUnderRoot(root: string, relativePath: string): string | null {
  const cleanRoot = normalizeRootPath(root)
  const rel = normalizeRelativePath(relativePath)
  if (!cleanRoot || rel === null) return null
  return rel ? `${cleanRoot}/${rel}` : cleanRoot
}

export function joinPathUnderRoot(root: string, directory: string, name: string): string | null {
  const base = relativePathUnderRoot(root, directory)
  const child = normalizeRelativePath(name)
  if (base === null || child === null) return null
  return absolutePathUnderRoot(root, base ? `${base}/${child}` : child)
}

export function parentPathUnderRoot(root: string, currentDir: string): string {
  const cleanRoot = normalizeRootPath(root) || DEFAULT_FILE_LIBRARY_ROOT
  const rel = relativePathUnderRoot(cleanRoot, currentDir)
  if (!rel) return cleanRoot
  const idx = rel.lastIndexOf("/")
  return idx <= 0 ? cleanRoot : `${cleanRoot}/${rel.slice(0, idx)}`
}

export function isMarkdownFile(path: string): boolean {
  return MARKDOWN_EXT.test(path)
}

export function isImageFile(path: string): boolean {
  return IMAGE_EXT.test(path)
}

export function isPdfFile(path: string): boolean {
  return PDF_EXT.test(path)
}

export function isTextEditableFile(path: string): boolean {
  const name = path.split("/").pop() || ""
  if (!name) return false
  if (TEXT_FILE_EXT.test(name)) return true
  return !/\.[a-z0-9]+$/i.test(name)
}

export function isVulnReportCandidate(path: string): boolean {
  const lower = path.toLowerCase()
  return lower.includes("/security-reports/") || VULN_REPORT_EXT.test(lower)
}

export function mimeTypeForPath(path: string): string {
  const lower = path.toLowerCase()
  if (lower.endsWith(".pdf")) return "application/pdf"
  if (lower.endsWith(".png")) return "image/png"
  if (lower.endsWith(".jpg") || lower.endsWith(".jpeg")) return "image/jpeg"
  if (lower.endsWith(".gif")) return "image/gif"
  if (lower.endsWith(".webp")) return "image/webp"
  if (lower.endsWith(".md") || lower.endsWith(".markdown")) return "text/markdown;charset=utf-8"
  if (lower.endsWith(".json")) return "application/json;charset=utf-8"
  if (lower.endsWith(".csv")) return "text/csv;charset=utf-8"
  if (lower.endsWith(".html") || lower.endsWith(".htm")) return "text/html;charset=utf-8"
  return "application/octet-stream"
}

export function buildFileLibraryProbeCommand(): string {
  return [
    'ROOT="${DOOPS_FILE_LIBRARY_ROOT:-${DOOPS_DATA_DIR:-/data/doops}/files}"',
    'mkdir -p "$ROOT/knowledge/runbooks" "$ROOT/knowledge/postmortems" "$ROOT/knowledge/baselines" "$ROOT/security-reports/host" "$ROOT/security-reports/code" "$ROOT/security-reports/web" "$ROOT/exports" "$ROOT/shared" 2>/dev/null || true',
    `echo "${FL_PROBE_BEGIN}"`,
    'printf "ROOT=%s\\n" "$ROOT"',
    'df -PT -B1 "$ROOT" 2>/dev/null | awk \'NR==2 {printf "FSTYPE=%s\\nTOTAL=%s\\nFREE=%s\\nMOUNT=%s\\n", $2, $3, $5, $7}\'',
    `echo "${FL_PROBE_END}"`,
  ].join("\n")
}

export function parseFileLibraryProbeOutput(output: string): FileLibraryStatus {
  const fallback: FileLibraryStatus = {
    root: DEFAULT_FILE_LIBRARY_ROOT,
    persistent: false,
    fstype: "",
    freeBytes: 0,
    totalBytes: 0,
    mountPoint: "",
    probed: false,
  }
  const start = output.indexOf(FL_PROBE_BEGIN)
  if (start < 0) return fallback
  const rest = output.slice(start + FL_PROBE_BEGIN.length)
  const stop = rest.indexOf(FL_PROBE_END)
  if (stop < 0) return fallback
  const block = rest.slice(0, stop).trim()
  const kv = new Map<string, string>()
  for (const line of block.split("\n")) {
    const eq = line.indexOf("=")
    if (eq <= 0) continue
    kv.set(line.slice(0, eq).trim(), line.slice(eq + 1).trim())
  }
  const root = normalizeRootPath(kv.get("ROOT") || "") || DEFAULT_FILE_LIBRARY_ROOT
  const fstype = kv.get("FSTYPE") || ""
  const totalBytes = Number(kv.get("TOTAL") || "0")
  const freeBytes = Number(kv.get("FREE") || "0")
  const mountPoint = kv.get("MOUNT") || ""
  const persistent = Boolean(fstype && !EPHEMERAL_FS_TYPES.has(fstype.toLowerCase()))
  return {
    root,
    persistent,
    fstype,
    freeBytes: Number.isFinite(freeBytes) && freeBytes > 0 ? freeBytes : 0,
    totalBytes: Number.isFinite(totalBytes) && totalBytes > 0 ? totalBytes : 0,
    mountPoint,
    probed: true,
  }
}

export function buildAskAiWithFilePrompt({
  filePath,
  relativePath,
  target,
  scope,
}: {
  filePath: string
  relativePath: string
  target: Target
  scope: FileBrowserScope
}): string {
  const scopeLabel = scope === "library" ? "持久化文件库" : "当前会话沙箱"
  return [
    `请帮我查看并分析${scopeLabel}中的文件 \`${filePath}\`（相对路径 \`${relativePath || filePath}\`，目标 ${target.cluster}/${target.instance}）。`,
    "",
    "请先以只读方式读取文件内容，总结要点并等待我的后续指示（不要擅自执行变更，也不要输出任何凭据明文）。",
  ].join("\n")
}

const WORKSPACE_ROOT = "/root/ws"
const SESSION_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/

export function workspaceRootPath(sessionId: string) {
  const id = sessionId.trim()
  if (!SESSION_ID_PATTERN.test(id) || id.includes("..")) return null
  return `${WORKSPACE_ROOT}/${id}`
}

export function workspaceRelativePath(sessionId: string, absolutePath: string) {
  const root = workspaceRootPath(sessionId)
  if (!root) return null
  if (absolutePath === root) return ""
  if (!absolutePath.startsWith(`${root}/`)) return null
  return normalizeRelativePath(absolutePath.slice(root.length + 1))
}

export function workspaceAbsolutePath(sessionId: string, relativePath: string) {
  const root = workspaceRootPath(sessionId)
  const relative = normalizeRelativePath(relativePath)
  if (!root || relative === null) return null
  return relative ? `${root}/${relative}` : root
}

export function joinWorkspacePath(sessionId: string, directory: string, name: string) {
  const base = workspaceRelativePath(sessionId, directory)
  const child = normalizeRelativePath(name)
  if (base === null || child === null) return null
  return workspaceAbsolutePath(sessionId, base ? `${base}/${child}` : child)
}
