import assert from "node:assert/strict"
import test from "node:test"
import { installPdfWorkerUrlNormalizer, normalizePdfWorkerSrc, wrapGlobalWorkerOptions } from "./pdf-worker-url.ts"

test("normalizePdfWorkerSrc rewrites Next.js file:///_next worker URLs to the active origin while leaving valid URLs untouched", () => {
  assert.equal(
    normalizePdfWorkerSrc(
      "file:///_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs",
      "https://console.example.test",
    ),
    "https://console.example.test/_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs",
  )
  assert.equal(
    normalizePdfWorkerSrc(
      "https://console.example.test/_next/static/media/pdf.worker.min.mjs",
      "https://console.example.test",
    ),
    "https://console.example.test/_next/static/media/pdf.worker.min.mjs",
  )
  assert.equal(
    normalizePdfWorkerSrc("blob:https://console.example.test/abc", "https://console.example.test"),
    "blob:https://console.example.test/abc",
  )
  assert.equal(
    normalizePdfWorkerSrc("file:///etc/passwd", "https://console.example.test"),
    "file:///etc/passwd",
  )
})

test("installPdfWorkerUrlNormalizer handles ES6 class GlobalWorkerOptions (typeof === function) and normalizes file:///_next assignments", async () => {
  const prevWindow = globalThis.window
  globalThis.window = { location: { origin: "https://console.example.test" } }
  try {
    await installPdfWorkerUrlNormalizer()
    const pdfjs = await import("pdfjs-dist/legacy/build/pdf.mjs")
    const options = pdfjs.GlobalWorkerOptions
    assert.equal(typeof options, "function")
    // Already installed by installPdfWorkerUrlNormalizer; second wrap must be idempotent
    assert.equal(wrapGlobalWorkerOptions(options, () => "https://console.example.test"), false)

    options.workerSrc = "file:///_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs"
    assert.equal(
      options.workerSrc,
      "https://console.example.test/_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs",
    )
  } finally {
    if (prevWindow === undefined) delete globalThis.window
    else globalThis.window = prevWindow
  }
})
