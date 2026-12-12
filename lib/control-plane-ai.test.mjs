import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import test from "node:test"
import {
  buildFindingContextFromCheck,
  controlPlaneRiskLabel,
  defaultDisposalPromptForFinding,
  extractFindingUrls,
} from "./control-plane-ai.ts"

test("extractFindingUrls normalizes HTTP/HTTPS URLs and rejects embedded credentials or query strings", () => {
  assert.deepEqual(
    extractFindingUrls(
      "HTTP 探活 HTTPS://LEGACY.EXAMPLE.EDU",
      "HTTP 探活 https://legacy.example.edu/（失败），原始明细：HTTP Error 488",
      "skip secret https://user:pass@secret.example/ and query https://a.test/?token=1",
    ),
    ["https://legacy.example.edu/"],
  )
})

test("buildFindingContextFromCheck extracts URLs and builds a concrete disposal prompt", () => {
  const ctx = buildFindingContextFromCheck({
    source: "inspection_check",
    runId: "run-9",
    skillSlug: "inspect-app-web",
    cluster: "cluster-a",
    instance: "admin",
    checkId: "app.http.2",
    checkName: "HTTP 探活 https://legacy.example.edu/",
    status: "critical",
    detail: "HTTP Error 488",
  })
  assert.deepEqual(ctx.extracted_urls, ["https://legacy.example.edu/"])
  assert.equal(ctx.cluster, "cluster-a")
  assert.equal(ctx.instance, "admin")
  assert.match(defaultDisposalPromptForFinding(ctx), /https:\/\/legacy\.example\.edu\//)
  assert.deepEqual(controlPlaneRiskLabel("high"), { label: "高风险", variant: "danger" })
  assert.deepEqual(controlPlaneRiskLabel("medium"), { label: "需确认", variant: "warning" })
  assert.deepEqual(controlPlaneRiskLabel("low"), { label: "低风险", variant: "default" })
})

test("control-plane AI BFF routes protect mutations with rejectCrossOriginMutation and match Gateway paths", () => {
  const planRoute = readFileSync(new URL("../app/api/control-plane/ai/plan/route.ts", import.meta.url), "utf8")
  const execRoute = readFileSync(new URL("../app/api/control-plane/ai/execute/route.ts", import.meta.url), "utf8")
  assert.match(planRoute, /rejectCrossOriginMutation/)
  assert.match(planRoute, /\/v1\/control-plane\/ai\/plan/)
  assert.match(execRoute, /rejectCrossOriginMutation/)
  assert.match(execRoute, /\/v1\/control-plane\/ai\/execute/)
})
