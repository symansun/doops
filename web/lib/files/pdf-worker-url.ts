"use client"

const WRAPPED_FLAG = Symbol.for("doops.pdfWorkerSrcNormalizerInstalled")

/**
 * Next.js Turbopack/Webpack rewrites double `new URL(new URL(..., import.meta.url), import.meta.url)`
 * inside pre-bundled libraries into `file:///_next/static/media/...`, which browsers refuse to load
 * as a module worker. Rewriting `file:///_next/...` to the active page origin restores same-origin
 * worker loading without patching third-party packages.
 */
export function normalizePdfWorkerSrc(raw: unknown, origin: string): unknown {
  if (typeof raw !== "string") return raw
  const trimmed = raw.trim()
  const cleanOrigin = origin.trim().replace(/\/+$/, "")
  if (!trimmed || !cleanOrigin) return raw
  const match = /^file:\/\/+(\/_next\/.+)$/.exec(trimmed)
  if (!match) return raw
  return `${cleanOrigin}${match[1]}`
}

export function wrapGlobalWorkerOptions(
  target: Record<PropertyKey, unknown>,
  getOrigin: () => string,
): boolean {
  if (!target || target[WRAPPED_FLAG]) return false
  const desc = Object.getOwnPropertyDescriptor(target, "workerSrc")
  if (desc && desc.configurable === false) return false

  let fallbackValue = typeof target.workerSrc === "string" ? target.workerSrc : ""
  const originalGet = desc?.get
  const originalSet = desc?.set

  Object.defineProperty(target, "workerSrc", {
    configurable: true,
    enumerable: desc?.enumerable ?? false,
    get() {
      const current = originalGet ? originalGet.call(this) : fallbackValue
      return normalizePdfWorkerSrc(current, getOrigin())
    },
    set(value: unknown) {
      const normalized = normalizePdfWorkerSrc(value, getOrigin())
      if (originalSet) {
        originalSet.call(this, normalized)
      } else {
        fallbackValue = typeof normalized === "string" ? normalized : ""
      }
    },
  })
  target[WRAPPED_FLAG] = true
  return true
}

let installPromise: Promise<void> | null = null

export function installPdfWorkerUrlNormalizer(): Promise<void> {
  if (typeof window === "undefined") return Promise.resolve()
  if (installPromise) return installPromise
  installPromise = import("pdfjs-dist/legacy/build/pdf.mjs")
    .then((pdfjs) => {
      const opts = pdfjs?.GlobalWorkerOptions as unknown
      if (opts && (typeof opts === "object" || typeof opts === "function")) {
        wrapGlobalWorkerOptions(
          opts as Record<PropertyKey, unknown>,
          () => window.location.origin,
        )
      }
    })
    .catch(() => {
      installPromise = null
    })
  return installPromise
}
