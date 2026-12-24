import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import test from "node:test"
import {
  buildFindingContextFromCheck,
  controlPlaneRiskLabel,
  defaultDisposalPromptForFinding,
  extractFindingUrls,
  formatControlPlanePlanReply,
  shouldRoutePromptToControlPlaneAI,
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
  const planRoute = readFileSync(new URL("../../app/api/control-plane/ai/plan/route.ts", import.meta.url), "utf8")
  const execRoute = readFileSync(new URL("../../app/api/control-plane/ai/execute/route.ts", import.meta.url), "utf8")
  assert.match(planRoute, /rejectCrossOriginMutation/)
  assert.match(planRoute, /\/v1\/control-plane\/ai\/plan/)
  assert.match(execRoute, /rejectCrossOriginMutation/)
  assert.match(execRoute, /\/v1\/control-plane\/ai\/execute/)
})

test("shouldRoutePromptToControlPlaneAI matches control-plane asset mutations without hijacking node runtime ops", () => {
  assert.equal(shouldRoutePromptToControlPlaneAI("https://git.example.edu 清理这个资产"), true)
  assert.equal(shouldRoutePromptToControlPlaneAI("这个站点不要了，删除 https://legacy.example.edu/ 这个资产"), true)
  assert.equal(shouldRoutePromptToControlPlaneAI("删除业务系统 site-legacy.example.edu"), true)
  assert.equal(shouldRoutePromptToControlPlaneAI("从机器资产删除 node-01"), true)
  assert.equal(shouldRoutePromptToControlPlaneAI("暂停定时巡检 每日站点巡检"), true)

  // Node runtime / read-only diagnostics must stay with target Agent
  assert.equal(shouldRoutePromptToControlPlaneAI("https://git.example.edu 怎么打不开了，帮我查一下"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("帮我清理一下 /tmp 下的临时日志"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("删除 kube-system 里异常的 pod"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("清理一下 docker 镜像缓存释放磁盘"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("检查集群节点负载"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("轻应用 这个网站来自哪里，停用"), false)
  assert.equal(shouldRoutePromptToControlPlaneAI("这个网站部署在哪台机器上，帮我停用"), false)
})

test("formatControlPlanePlanReply renders actionable summary for matched plans and empty fallback", () => {
  const withPlans = formatControlPlanePlanReply({
    ok: true,
    planner: "deterministic",
    explanation: "已定位到对应网站探活资产",
    plans: [
      {
        action: "business_system.remove_website",
        title: "移除网站探活入口：https://git.example.edu/",
        summary: "从业务系统「代码仓库」移除网站 https://git.example.edu/",
        risk: "medium",
        permitted: true,
        params: {},
        impact: [],
      },
    ],
  })
  assert.match(withPlans, /受控变更计划/)
  assert.match(withPlans, /移除网站探活入口：https:\/\/git\.example\.edu\//)

  const empty = formatControlPlanePlanReply({
    ok: true,
    planner: "deterministic",
    explanation: "未在当前账号可见的业务系统台账中找到站点 https://missing.example.edu/",
    plans: [],
  })
  assert.match(empty, /未在当前账号可见的业务系统台账中找到站点/)
})
