import test from "node:test"
import assert from "node:assert/strict"
import {
  extractPreviewCandidates,
  extractPreviewCandidatesFromTimeline,
  mergePreviewCandidates,
  mergePreviewPorts,
  normalizePreviewPath,
} from "./service-preview.ts"

test("extractPreviewCandidates parses local URLs and listening announcements", () => {
  const results = extractPreviewCandidates(
    [
      "Local:   http://localhost:5173/dashboard.",
      "API listening on 0.0.0.0:8080 and health check at http://127.0.0.1:8080/healthz)",
      "Serving HTTP on 0.0.0.0 port 8000 (http://0.0.0.0:8000/) ...",
      "Control plane http://127.0.0.1:42222 should be ignored",
      "SSH listening on port 22 should be ignored",
    ],
    "terminal",
  )

  assert.deepEqual(results, [
    { port: 5173, path: "/dashboard", source: "terminal" },
    { port: 8080, path: "/healthz", source: "terminal" },
    { port: 8000, path: "/", source: "terminal" },
  ])
})

test("extractPreviewCandidatesFromTimeline reads assistant text and tool outputs", () => {
  const results = extractPreviewCandidatesFromTimeline([
    { kind: "message", text: "服务已启动：http://127.0.0.1:3000/app" },
    { kind: "tool", results: [{ kind: "text", text: "Listening on :9090" }] },
  ])

  assert.deepEqual(results, [
    { port: 3000, path: "/app", source: "ai" },
    { port: 9090, path: "/", source: "ai" },
  ])
})

test("mergePreviewPorts merges live tunnel ports with detected paths", () => {
  const merged = mergePreviewPorts(
    [
      { port: 3000, process: "node", protocol: "http" },
      { port: 42222, process: "doops-agent" },
    ],
    [
      { port: 3000, path: "/docs", source: "ai" },
      { port: 8080, path: "/api", source: "terminal" },
    ],
  )

  assert.deepEqual(merged, [
    {
      port: 3000,
      path: "/docs",
      process: "node",
      protocol: "http",
      label: undefined,
      live: true,
      detectedFrom: "ai",
    },
    {
      port: 8080,
      path: "/api",
      live: false,
      detectedFrom: "terminal",
    },
  ])
})

test("normalizePreviewPath ensures leading slash and strips trailing punctuation", () => {
  assert.equal(normalizePreviewPath(""), "/")
  assert.equal(normalizePreviewPath("app/v1"), "/app/v1")
  assert.equal(normalizePreviewPath("/healthz)."), "/healthz")
})

test("extractPreviewCandidates strips ANSI escape codes from PTY output", () => {
  const colored = "  \x1b[32m➜\x1b[39m  \x1b[1mLocal\x1b[22m:   \x1b[36mhttp://localhost:\x1b[1m5173\x1b[22m/app\x1b[39m\r\n"
  assert.deepEqual(extractPreviewCandidates([colored], "terminal"), [
    { port: 5173, path: "/app", source: "terminal" },
  ])
})

test("mergePreviewCandidates preserves reference when unchanged and updates when new port arrives", () => {
  const initial = [{ port: 3000, path: "/", source: "terminal" }]
  assert.equal(mergePreviewCandidates(initial, [{ port: 3000, path: "/", source: "terminal" }]), initial)
  assert.deepEqual(mergePreviewCandidates(initial, [{ port: 3000, path: "/docs", source: "terminal" }, { port: 8080, path: "/", source: "terminal" }]), [
    { port: 3000, path: "/docs", source: "terminal" },
    { port: 8080, path: "/", source: "terminal" },
  ])
})
