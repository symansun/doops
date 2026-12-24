import { normalizeRelativePath } from "./file-library.ts"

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
