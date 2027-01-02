// 统一剪贴板写入工具：优先使用异步 Clipboard API，
// 在非 HTTPS 内网环境或浏览器权限受限时自动回退离线 textarea 复制。
export async function copyToClipboard(text: string): Promise<boolean> {
  if (!text) return false
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 非 HTTPS 内网地址或浏览器权限受限时走离线 textarea 复制兜底。
  }
  if (typeof document === "undefined") return false
  const active = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const textarea = document.createElement("textarea")
  textarea.value = text
  textarea.setAttribute("readonly", "true")
  textarea.style.position = "fixed"
  textarea.style.top = "-9999px"
  textarea.style.left = "-9999px"
  textarea.style.opacity = "0"
  document.body.appendChild(textarea)
  try {
    textarea.focus()
    textarea.select()
    return document.execCommand("copy")
  } catch {
    return false
  } finally {
    textarea.remove()
    active?.focus?.()
  }
}
