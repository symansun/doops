import assert from "node:assert/strict"
import test from "node:test"
import {
  extractSecurityDeviceCards,
  formatWebsiteKpiBadge,
  formatWebsitePanelBadge,
  selectLatestSecurityRuns,
} from "./situational-dashboard.ts"

test("website KPI and panel badges share consistent critical and warning counts", () => {
  const stats = { probedCount: 150, warnCount: 32, critCount: 5 }
  assert.deepEqual(formatWebsiteKpiBadge(stats), { label: "严重 5 · 告警 32", variant: "danger" })
  assert.deepEqual(formatWebsitePanelBadge(stats), { label: "严重 5 · 告警 32 / 已测 150", variant: "danger" })

  const partial = { probedCount: 3, unprobedCount: 1, critCount: 0, warnCount: 0 }
  assert.deepEqual(formatWebsiteKpiBadge(partial), { label: "待核实 1", variant: "outline" })
  assert.deepEqual(formatWebsitePanelBadge(partial), { label: "待核实 1", variant: "outline" })

  const warnOnly = { probedCount: 40, warnCount: 3, critCount: 0 }
  assert.deepEqual(formatWebsiteKpiBadge(warnOnly), { label: "告警 3", variant: "warning" })
  assert.deepEqual(formatWebsitePanelBadge(warnOnly), { label: "告警 3 / 已测 40", variant: "warning" })

  assert.deepEqual(formatWebsiteKpiBadge({ probedCount: 0, warnCount: 0, critCount: 0 }), { label: "待探活", variant: "outline" })
  assert.deepEqual(formatWebsitePanelBadge({ probedCount: 10, warnCount: 0, critCount: 0 }), { label: "全部正常 / 已测 10", variant: "success" })
})

test("selectLatestSecurityRuns excludes non-security ops runs and keeps latest per skill and target", () => {
  const securitySlugs = new Set(["host-security", "firewall-check"])
  const runs = [
    { id: "run-repo", metrics_written: 12, skills: ["repo-sync"], targets: [{ cluster: "c1", instance: "a1" }], finished_at_ms: 5000 },
    { id: "run-sec-1-new", metrics_written: 4, skills: ["host-security"], targets: [{ cluster: "c1", instance: "a1" }], finished_at_ms: 4000 },
    { id: "run-sec-1-old", metrics_written: 4, skills: ["host-security"], targets: [{ cluster: "c1", instance: "a1" }], finished_at_ms: 2000 },
    { id: "run-fw", metrics_written: 6, skills: ["firewall-check"], targets: [{ cluster: "c1", instance: "a1" }], finished_at_ms: 3000 },
    { id: "run-sec-empty", metrics_written: 0, skills: ["host-security"], targets: [{ cluster: "c1", instance: "a2" }], finished_at_ms: 6000 },
  ]
  const picked = selectLatestSecurityRuns(runs, securitySlugs)
  assert.deepEqual(picked.map((r) => r.id), ["run-sec-1-new", "run-fw"])
  assert.deepEqual(selectLatestSecurityRuns(runs, new Set()), [])
})

test("extractSecurityDeviceCards filters mixed-skill runs strictly by security category", () => {
  const securitySlugs = new Set(["host-security"])
  const details = [
    {
      run: { id: "r-mix", schedule_name: "综合巡检", skills: ["repo-sync", "host-security"], finished_at_ms: 5000 },
      items: [
        {
          run_id: "r-mix",
          cluster: "c1",
          instance: "a1",
          asset_id: "repo-1",
          asset_name: "仓库同步 · CNB",
          status: "pass",
          evidence: { skill_slug: "repo-sync" },
          artifact_json: { summary: "同步完成", metrics: [{ key: "repos", label: "仓库", value: 12 }] },
        },
        {
          run_id: "r-mix",
          cluster: "c1",
          instance: "a1",
          asset_id: "node-1",
          asset_name: "主机基线 · node-1",
          status: "warning",
          evidence: { skill_slug: "host-security" },
          artifact_json: { summary: "发现 1 项 SSH 弱配置", metrics: [{ key: "ssh_issues", label: "SSH 缺口", value: 1 }] },
        },
      ],
    },
  ]
  const cards = extractSecurityDeviceCards(details, securitySlugs)
  assert.equal(cards.length, 1)
  assert.equal(cards[0].skillSlug, "host-security")
  assert.equal(cards[0].title, "主机基线")
  assert.equal(cards[0].status, "warning")
})
