import assert from "node:assert/strict"
import test from "node:test"
import { normalizePdfWorkerSrc, wrapGlobalWorkerOptions } from "./pdf-worker-url.ts"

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

test("wrapGlobalWorkerOptions normalizes file:///_next assignments on pdfjs-dist GlobalWorkerOptions", async () => {
  const pdfjs = await import("pdfjs-dist/legacy/build/pdf.mjs")
  const options = pdfjs.GlobalWorkerOptions
  const installed = wrapGlobalWorkerOptions(options, () => "https://console.example.test")
  assert.equal(installed, true)
  // Idempotent on second call
  assert.equal(wrapGlobalWorkerOptions(options, () => "https://console.example.test"), false)

  options.workerSrc = "file:///_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs"
  assert.equal(
    options.workerSrc,
    "https://console.example.test/_next/static/media/pdf.worker.min-B5Yc7dP4.0eszirmnk0nq3.mjs",
  )
})
