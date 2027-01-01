import assert from "node:assert/strict"
import test from "node:test"
import { buildWebsiteHealth } from "../assets/website-health.ts"
import { readFileSync } from "node:fs"
import {
  buildAttentionItems,
  buildAttentionFollowUp,
  findAlertWebsite,
  groupRunAnomalies,
  buildClusterGroups,
  buildNodeRows,
  buildTargetModeBreakdown,
  formatDashboardStatusLine,
  formatResourceSnapshotAttentionDetail,
  formatTagChipLabel,
  indexHostTelemetry,
  indexMachineTags,
  partitionHomeWidgets,
  resolveDefaultActivityTab,
  resolveFleetWaterlineState,
  resolveNodeLoadTone,
  summarizeNodeIssueBadge,
  summarizeRunAnomalies,
} from "./dashboard-summary.ts"
import { buildDefaultPluginState, resolveHomeWidgetPlugins } from "../plugins/resolver.ts"

function makeTarget(overrides = {}) {
  return {
    key: "prod-cn/web-01",
    cluster: "prod-cn",
    instance: "web-01",
    mode: "kubernetes",
    kubernetes_available: true,
    status: "online",
    sessions: [],
    active_ops: 0,
    queued_ops: 0,
    busy: false,
    ...overrides,
  }
}

function makeWidgetPlugin(slug, opts = {}) {
  return {
    id: `skill.${slug}`,
    tier: "declarative",
    skill_slug: slug,
    scope: "system",
    owner_is_me: false,
    skill_enabled: true,
    name: opts.name ?? slug,
    description: "desc",
    category: opts.category ?? "observability",
    effective: true,
    scenario_default: true,
    override: null,
    dependencies: { skills: [], mcp: [] },
    manifest: {
      api_version: "doops.sh/v1alpha1",
      kind: "SkillPlugin",
      plugin: { id: `skill.${slug}`, name: opts.name ?? slug, category: opts.category ?? "observability", icon: "cpu", scenarios: [] },
      capabilities: { target_modes: ["kubernetes", "linux"] },
      ui: {
        slots: {
          sidebar: { enabled: true, label: opts.name ?? slug, group: "extensions", order: opts.order ?? 10 },
          home_widget: {
            enabled: true,
            title: opts.name ?? slug,
            span: 1,
            metrics: opts.metrics ?? [{ key: "m1", label: "指标 1", unit: "%", aggregate: "max" }],
          },
        },
        inputs: [],
        presets: [],
        views: [],
      },
    },
  }
}

test("Given online targets across modes, When computing mode breakdown, Then K8s/Linux/Docker counts stay distinct from Agent cluster grouping", () => {
  const breakdown = buildTargetModeBreakdown([
    makeTarget({ key: "a/1", mode: "kubernetes", kubernetes_available: true }),
    makeTarget({ key: "b/1", mode: "linux", kubernetes_available: false }),
    makeTarget({ key: "c/1", mode: "linux", kubernetes_available: false }),
    makeTarget({ key: "d/1", mode: "docker", kubernetes_available: false }),
  ])
  assert.equal(breakdown.k8s, 1)
  assert.equal(breakdown.linux, 2)
  assert.equal(breakdown.docker, 1)
  assert.equal(breakdown.label, "K8s 1 · Linux 2 · Docker 1")
  assert.equal(buildTargetModeBreakdown([]).label, "暂无在线节点")

  // D-09: a Docker Agent with kubeconfig access (kubernetes_available=true) must stay counted under Docker
  const dockerWithKube = buildTargetModeBreakdown([
    makeTarget({ key: "u/1", mode: "docker", kubernetes_available: true }),
    makeTarget({ key: "u/2", mode: "kubernetes", kubernetes_available: true }),
  ])
  assert.equal(dockerWithKube.docker, 1)
  assert.equal(dockerWithKube.k8s, 1)
  assert.equal(dockerWithKube.label, "K8s 1 · Docker 1")
})

test("Given CMDB machines with tags, When indexing tags, Then workload/app/db tags sort ahead of env/rack metadata and coverage counts stay exact", () => {
  const summary = indexMachineTags([
    { asset_id: "m1", cluster: "prod", instance: "web-01", tags: ["env=prod", "rack=A1", "app=教务门户", "runtime=java-17"] },
    { asset_id: "m2", cluster: "prod", instance: "web-01", tags: ["db=mysql-8.0", "app=教务门户"] },
    { asset_id: "m3", cluster: "edge", instance: "gw-01", tags: [] },
  ])
  assert.equal(summary.totalMachines, 3)
  assert.equal(summary.taggedMachines, 2)
  assert.equal(summary.untaggedMachines, 1)
  const webTags = summary.byTarget.get("prod/web-01") || []
  assert.deepEqual(webTags.slice(0, 3), ["app=教务门户", "db=mysql-8.0", "runtime=java-17"])
  assert.equal(formatTagChipLabel("app=教务门户"), "教务门户")
  assert.equal(formatTagChipLabel("env=prod"), "env=prod")
})

test("Given monitor snapshots, When indexing host telemetry, Then vm/physical snapshots win over app rows and critical wins ties", () => {
  const map = indexHostTelemetry([
    {
      cluster: "prod",
      instance: "node-1",
      asset_id: "app-1",
      asset_name: "app",
      asset_kind: "app",
      strategy: "app_service",
      collector_method: "app_probe",
      collected_at_ms: 2000,
      status: "ok",
      online: true,
      stale: false,
      cpu_percent: 5,
      tags: [],
    },
    {
      cluster: "prod",
      instance: "node-1",
      asset_id: "vm-1",
      asset_name: "host",
      asset_kind: "vm",
      strategy: "inspect-host",
      collector_method: "agent_local",
      collected_at_ms: 1000,
      status: "warning",
      online: true,
      stale: false,
      cpu_percent: 88.4,
      memory_percent: 76.2,
      disk_percent: 61.0,
      tags: [],
    },
  ])
  const hit = map.get("prod/node-1")
  assert.ok(hit)
  assert.equal(hit.status, "warning")
  assert.equal(hit.cpuPercent, 88.4)
  assert.equal(hit.memoryPercent, 76.2)
  assert.equal(hit.diskPercent, 61.0)
})

test("Given online targets, telemetry, and machine tags, When building dense node rows and cluster groups, Then critical/busy nodes surface first and tag search matches", () => {
  const targets = [
    makeTarget({ key: "alpha/n1", cluster: "alpha", instance: "n1", mode: "linux", kubernetes_available: false }),
    makeTarget({ key: "zeta/k1", cluster: "zeta", instance: "k1", mode: "kubernetes", kubernetes_available: true, active_ops: 2 }),
    makeTarget({ key: "mid/h1", cluster: "mid", instance: "h1", mode: "docker", kubernetes_available: false }),
  ]
  const telemetry = indexHostTelemetry([
    {
      cluster: "mid",
      instance: "h1",
      asset_id: "m1",
      asset_name: "mid-host",
      asset_kind: "physical",
      strategy: "inspect-host",
      collector_method: "agent_local",
      collected_at_ms: 5000,
      status: "critical",
      online: true,
      stale: false,
      cpu_percent: 96,
      tags: [],
    },
  ])
  const tags = indexMachineTags([
    { asset_id: "m-alpha", cluster: "alpha", instance: "n1", tags: ["db=mysql-8.0"] },
  ]).byTarget

  const rows = buildNodeRows(targets, telemetry, tags, "all", "")
  assert.deepEqual(rows.map((r) => r.target.key), ["mid/h1", "zeta/k1", "alpha/n1"])
  assert.deepEqual(rows[2].tags, ["db=mysql-8.0"])

  const tagSearchRows = buildNodeRows(targets, telemetry, tags, "all", "mysql-8.0")
  assert.deepEqual(tagSearchRows.map((r) => r.target.key), ["alpha/n1"])

  const busyRows = buildNodeRows(targets, telemetry, tags, "busy", "")
  assert.deepEqual(busyRows.map((r) => r.target.key), ["mid/h1", "zeta/k1"])

  const groups = buildClusterGroups(targets, telemetry, "all", "", tags)
  assert.deepEqual(groups.map((g) => g.name), ["mid", "zeta", "alpha"])
  assert.equal(groups[0].criticalCount, 1)

  const k8sOnly = buildClusterGroups(targets, telemetry, "k8s", "", tags)
  assert.deepEqual(k8sOnly.map((g) => g.name), ["zeta"])
})

test("Given threshold alerts, unhealthy snapshots, failed runs, and offline targets, When building attention items, Then critical alerts merge live telemetry and deduplicate same-target rows", () => {
  const healthy = buildAttentionItems({
    onlineTargets: [makeTarget()],
    directoryTargets: [makeTarget()],
    monitorOverview: null,
  })
  assert.equal(healthy.total, 0)
  assert.deepEqual(healthy.items, [])

  const tOnline = makeTarget({ key: "prod/web-01", cluster: "prod", instance: "web-01" })
  const tOffline = makeTarget({ key: "edge/box-09", cluster: "edge", instance: "box-09", status: "offline" })
  const out = buildAttentionItems({
    onlineTargets: [tOnline],
    directoryTargets: [tOnline, tOffline],
    monitorOverview: {
      scope: "global",
      range: "24h",
      from_ms: 0,
      to_ms: 1,
      summary: {
        total_assets: 2,
        online_agents: 1,
        offline_agents: 1,
        covered_assets: 1,
        probe_coverage_pct: 50,
        healthy_assets: 0,
        warning_assets: 0,
        critical_assets: 1,
        offline_assets: 1,
        avg_cpu_percent: 50,
        avg_memory_percent: 60,
        avg_disk_percent: 40,
        total_cpu_cores: 8,
        used_cpu_cores: 4,
        total_memory_bytes: 1,
        used_memory_bytes: 1,
        total_disk_bytes: 1,
        used_disk_bytes: 1,
        active_schedules: 1,
        total_runs: 2,
        open_threshold_alerts: 1,
        last_collected_at_ms: 1000,
      },
      by_kind: {},
      resources: [
        {
          cluster: "prod",
          instance: "web-01",
          asset_id: "vm-1",
          asset_name: "web-01",
          asset_kind: "vm",
          strategy: "inspect-host",
          collector_method: "agent_local",
          collected_at_ms: 1000,
          status: "critical",
          online: true,
          stale: false,
          cpu_percent: 93.2,
          memory_percent: 84.5,
          tags: [],
        },
      ],
      top_cpu: [],
      top_memory: [],
      top_disk: [],
      trends: [],
      threshold_alerts: [
        {
          cluster: "prod",
          instance: "web-01",
          type: "host",
          asset_id: "vm-1",
          origin: "rule",
          metric: "cpu_percent",
          threshold: 85,
          duration_seconds: 300,
          opened_ms: 1000,
        },
      ],
      recent_runs: [
        {
          id: "run_fail_1",
          schedule_name: "主机安全巡检",
          trigger_kind: "scheduled",
          status: "failed",
          total_targets: 1,
          total_assets: 1,
          passed_checks: 0,
          warning_checks: 0,
          failed_checks: 2,
          skipped_checks: 0,
          offline_targets: 0,
          metrics_written: 0,
          started_at_ms: 1000,
          finished_at_ms: 2000,
          duration_ms: 1000,
        },
      ],
    },
  })

  // Threshold alert merges live telemetry and suppresses duplicate resource snapshot row on same target.
  assert.equal(out.total, 3)
  assert.equal(out.items[0].kind, "threshold_alert")
  assert.equal(out.items[0].severity, "critical")
  assert.match(out.items[0].detail, /CPU 93\.2%/)
  assert.ok(out.items[0].target, "online target should attach for one-click AI/terminal jump")
  assert.equal(out.items[1].kind, "failed_run")
  assert.equal(out.items[1].runId, "run_fail_1")
  assert.equal(out.items[2].kind, "offline_target")
  assert.equal(out.items[2].severity, "offline")
})

test("Given home widgets with mixed telemetry, When partitioning widgets, Then uncollected widgets collapse to pending and active widgets sort by severity without truncation", () => {
  const state = buildDefaultPluginState({
    scenarioId: "all-in-one",
    extraPlugins: [
      makeWidgetPlugin("vm-ok", { name: "主机体检", order: 1 }),
      makeWidgetPlugin("gpu-empty", { name: "GPU 算力", order: 2 }),
      makeWidgetPlugin("sec-crit", { name: "主机安全", order: 3 }),
      makeWidgetPlugin("web-warn", { name: "Web 巡检", order: 4 }),
      makeWidgetPlugin("db-empty", { name: "数据库巡检", order: 5 }),
    ],
  })
  const all = resolveHomeWidgetPlugins(state)
  assert.equal(all.length, 5)

  const emptyPart = partitionHomeWidgets(all, new Map())
  assert.equal(emptyPart.active.length, 0)
  assert.equal(emptyPart.pending.length, 5)

  const bySkillKey = new Map([
    ["vm-ok:m1", { skill: "vm-ok", key: "m1", max: 32, avg: 28, latest: 30, latest_at_ms: 1, status: "ok", reporting_targets: 3 }],
    ["sec-crit:m1", { skill: "sec-crit", key: "m1", max: 4, avg: 2, latest: 4, latest_at_ms: 1, status: "critical", reporting_targets: 2 }],
    ["web-warn:m1", { skill: "web-warn", key: "m1", max: 1, avg: 1, latest: 1, latest_at_ms: 1, status: "warning", reporting_targets: 1 }],
  ])
  const mixed = partitionHomeWidgets(all, bySkillKey)
  assert.deepEqual(
    mixed.active.map((w) => [w.plugin.skill_slug, w.severity]),
    [
      ["sec-crit", "critical"],
      ["web-warn", "warning"],
      ["vm-ok", "ok"],
    ],
  )
  assert.deepEqual(
    mixed.pending.map((w) => w.plugin.skill_slug),
    ["gpu-empty", "db-empty"],
  )
})

test("Given non-admin audit restriction and status formatting, When resolving home defaults, Then non-admins land on inspection runs and status pill stays concise", () => {
  assert.equal(resolveDefaultActivityTab({ auditDenied: true, hasInspectionRuns: true }), "runs")
  assert.equal(resolveDefaultActivityTab({ auditDenied: true, hasInspectionRuns: false }), "audit")
  assert.equal(resolveDefaultActivityTab({ auditDenied: false, hasInspectionRuns: true }), "audit")

  assert.equal(
    formatDashboardStatusLine({ onlineAgents: 11, activeOps: 1, issueCount: 0 }),
    "11 台在线 · 运行正常 · 1 项执行中",
  )
  assert.equal(
    formatDashboardStatusLine({ onlineAgents: 11, activeOps: 0, issueCount: 3 }),
    "11 台在线 · 3 项异常待处理",
  )
  assert.equal(
    formatDashboardStatusLine({ onlineAgents: 0, activeOps: 0, issueCount: 0 }),
    "暂无在线 Agent",
  )
})

test("Given the refined Console Home source, When inspecting components, Then onboarding noise and duplicate right-rail sidebar links stay permanently absent", () => {
  const dashboardSrc = readFileSync(new URL("../../components/console/dashboard-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(dashboardSrc, /按使用场景精简你的工作台/, "scenario onboarding nag banner must be removed")
  assert.doesNotMatch(dashboardSrc, /默认兼容态/, "compatibility-mode marketing copy must be removed")
  assert.doesNotMatch(dashboardSrc, /选择场景包/, "scenario picker nag CTA must be removed from Home")
  assert.doesNotMatch(dashboardSrc, /ActivePluginsHomeStrip/, "duplicate plugin shortcut strip must be removed from Home")
  assert.doesNotMatch(dashboardSrc, /FIRST_GUIDE_DISMISSED_KEY/, "obsolete dismissed-guide storage key must not be used in Home")
  assert.ok(dashboardSrc.includes("buildNodeRows"), "Home must use high-density node table by default")
  assert.ok(dashboardSrc.includes("runFleetHealthInspection"), "Home must support direct one-click fleet health check")
  const fleetHelperSrc = readFileSync(new URL("../monitor/monitor-engine.ts", import.meta.url), "utf8")
  assert.ok(fleetHelperSrc.includes("triggerMonitorRun"), "Shared fleet health helper must invoke triggerMonitorRun")
  assert.ok(dashboardSrc.includes("buildTargetModeBreakdown"), "KPI #1 must show runtime mode breakdown without conflating Agent grouping with K8s clusters")

  const widgetSrc = readFileSync(new URL("../../components/plugins/home-widget-grid.tsx", import.meta.url), "utf8")
  assert.ok(widgetSrc.includes("partitionHomeWidgets"), "HomePluginWidgetGrid must partition active vs pending widgets")
})

test("Given compliance vs resource inspection warnings, When formatting attention items and node load cues, Then compliance drift never falsely claims resource failure and stale waterlines still render", () => {
  const complianceSnap = {
    cluster: "doops-scu",
    instance: "scu",
    asset_id: "inspect-host",
    asset_name: "主机资源与安全基线巡检 Skill",
    asset_kind: "skill",
    strategy: "skill:inspect-host",
    collector_method: "agent_skill",
    collected_at_ms: 1000,
    run_id: "run_comp_1",
    status: "warning",
    online: true,
    stale: true,
    cpu_percent: 0.6,
    memory_percent: 12.3,
    disk_percent: 72.9,
    tags: [],
    issues: [
      {
        id: "host.sysctl",
        name: "内核参数合规 (M4)",
        category: "compliance",
        status: "warning",
        value: "5/6 合规",
        detail: "偏离项：kernel.kptr_restrict=0(期望>=1)",
      },
    ],
    issue_summary: "内核参数合规 (M4)：偏离项：kernel.kptr_restrict=0(期望>=1)",
  }
  const diskSnap = {
    cluster: "doops-prod-east",
    instance: "node-239",
    asset_id: "inspect-host",
    asset_name: "主机资源与安全基线巡检 Skill",
    asset_kind: "skill",
    strategy: "skill:inspect-host",
    collector_method: "agent_skill",
    collected_at_ms: 1000,
    run_id: "run_comp_1",
    status: "warning",
    online: true,
    stale: true,
    cpu_percent: 6.0,
    memory_percent: 31.1,
    disk_percent: 94.98,
    tags: [],
    issues: [
      {
        id: "host.disk",
        name: "磁盘容量（按卷去重）",
        category: "resource",
        status: "warning",
        value: "/host/raid5 94.98%",
        detail: "去重总容量 29399.45 GiB",
      },
    ],
    issue_summary: "磁盘容量（按卷去重）：去重总容量 29399.45 GiB",
  }
  const legacyHealthyMetricsSnap = {
    ...complianceSnap,
    instance: "legacy-node",
    issues: undefined,
    issue_summary: undefined,
  }

  const compDetail = formatResourceSnapshotAttentionDetail(complianceSnap)
  assert.match(compDetail, /^安全加固建议 · 普通用户可查看内核内存地址/)
  assert.doesNotMatch(compDetail, /资源异常|M4|kptr_restrict/)

  const diskDetail = formatResourceSnapshotAttentionDetail(diskSnap)
  assert.match(diskDetail, /^磁盘空间告急 · \/host\/raid5 使用率已达 95\.0%/)
  assert.doesNotMatch(diskDetail, /按卷去重/)

  const legacyDetail = formatResourceSnapshotAttentionDetail(legacyHealthyMetricsSnap)
  assert.doesNotMatch(legacyDetail, /资源异常/, "healthy CPU/mem/disk from older Gateway must not be labeled 资源异常")
  assert.match(legacyDetail, /巡检存在提醒项/)

  const attn = buildAttentionItems({
    onlineTargets: [
      makeTarget({ key: "doops-scu/scu", cluster: "doops-scu", instance: "scu" }),
      makeTarget({ key: "doops-prod-east/node-239", cluster: "doops-prod-east", instance: "node-239" }),
    ],
    monitorOverview: {
      scope: "global",
      range: "24h",
      from_ms: 0,
      to_ms: 2000,
      summary: {
        total_assets: 2,
        online_agents: 2,
        offline_agents: 0,
        covered_assets: 0,
        probe_coverage_pct: 0,
        healthy_assets: 0,
        warning_assets: 2,
        critical_assets: 0,
        offline_assets: 0,
        avg_cpu_percent: 3.3,
        avg_memory_percent: 21.7,
        avg_disk_percent: 83.9,
        total_cpu_cores: 160,
        used_cpu_cores: 10,
        total_memory_bytes: 1,
        used_memory_bytes: 1,
        total_disk_bytes: 1,
        used_disk_bytes: 1,
        active_schedules: 2,
        total_runs: 10,
        last_collected_at_ms: 1000,
      },
      by_kind: { skill: 2 },
      resources: [complianceSnap, diskSnap],
      top_cpu: [],
      top_memory: [],
      top_disk: [],
      trends: [],
      recent_runs: [],
    },
  })
  assert.equal(attn.total, 2)
  assert.equal(attn.items[0].runId, "run_comp_1")
  const compAttn = attn.items.find((i) => i.title === "doops-scu/scu")
  assert.match(compAttn?.detail || "", /^安全加固建议 · 普通用户可查看内核内存地址/)
  assert.match(compAttn?.tooltip || "", /kernel\.kptr_restrict=0/, "hover tooltip preserves raw technical detail for engineers")
  assert.match(attn.items.find((i) => i.title === "doops-prod-east/node-239")?.detail || "", /^磁盘空间告急 · \/host\/raid5/)

  const telemetry = indexHostTelemetry([complianceSnap, diskSnap])
  assert.equal(resolveNodeLoadTone(telemetry.get("doops-scu/scu")), "text-muted-foreground")
  const compBadge = summarizeNodeIssueBadge(telemetry.get("doops-scu/scu"))
  assert.equal(compBadge?.label, "安全建议")
  assert.equal(compBadge?.variant, "warning")
  assert.match(compBadge?.title || "", /普通用户可查看内核内存地址/)
  assert.match(compBadge?.title || "", /kernel\.kptr_restrict=0/)
  assert.equal(summarizeNodeIssueBadge(telemetry.get("doops-prod-east/node-239"))?.label, "磁盘 95%")

  const waterline = resolveFleetWaterlineState(
    {
      total_assets: 2,
      online_agents: 2,
      offline_agents: 0,
      covered_assets: 0,
      probe_coverage_pct: 0,
      healthy_assets: 0,
      warning_assets: 2,
      critical_assets: 0,
      offline_assets: 0,
      avg_cpu_percent: 3.3,
      avg_memory_percent: 21.7,
      avg_disk_percent: 83.9,
      total_cpu_cores: 160,
      used_cpu_cores: 10,
      total_memory_bytes: 1,
      used_memory_bytes: 1,
      total_disk_bytes: 1,
      used_disk_bytes: 1,
      active_schedules: 2,
      total_runs: 10,
      last_collected_at_ms: 1000,
    },
    telemetry,
  )
  assert.deepEqual(waterline, {
    hasSample: true,
    isStale: true,
    sampledNodes: 2,
    isK8sSinglePodOnly: false,
    k8sNodeDiskSamples: 0,
    hostCoverageSamples: 0,
  })
})

test("resolveFleetWaterlineState distinguishes K8s single-Pod sampling from multi-node disk coverage", () => {
  const baseSummary = {
    total_assets: 1,
    online_agents: 1,
    offline_agents: 0,
    covered_assets: 1,
    probe_coverage_pct: 100,
    healthy_assets: 1,
    warning_assets: 0,
    critical_assets: 0,
    offline_assets: 0,
    avg_cpu_percent: 4,
    avg_memory_percent: 20,
    avg_disk_percent: 43,
    max_disk_percent: 43,
    total_cpu_cores: 32,
    used_cpu_cores: 1.3,
    total_memory_bytes: 1,
    used_memory_bytes: 1,
    total_disk_bytes: 1,
    used_disk_bytes: 1,
    active_schedules: 1,
    total_runs: 1,
    last_collected_at_ms: 2000,
  }
  const singlePodOnly = resolveFleetWaterlineState(
    { ...baseSummary, host_coverage_samples: 0, k8s_pod_only_samples: 1, k8s_node_disk_samples: 0 },
    new Map(),
  )
  assert.equal(singlePodOnly.isK8sSinglePodOnly, true)
  assert.equal(singlePodOnly.k8sNodeDiskSamples, 0)

  const multiNodeCovered = resolveFleetWaterlineState(
    { ...baseSummary, max_disk_percent: 66.6, peak_disk_asset: "app · worker-05", host_coverage_samples: 0, k8s_pod_only_samples: 1, k8s_node_disk_samples: 5 },
    new Map(),
  )
  assert.equal(multiNodeCovered.isK8sSinglePodOnly, false)
  assert.equal(multiNodeCovered.k8sNodeDiskSamples, 5)
})

test("summarizeRunAnomalies extracts concrete critical/warning/offline findings sorted by severity", () => {
  const out = summarizeRunAnomalies(
    [
      {
        id: 1,
        run_id: "run_1",
        cluster: "doops-prod-east",
        instance: "node-239",
        asset_id: "node-239",
        asset_name: "node-239",
        asset_kind: "skill",
        strategy: "skill:inspect-app-web",
        collector_method: "skill",
        status: "critical",
        started_at_ms: 0,
        finished_at_ms: 100,
        duration_ms: 100,
        metrics: {},
        checks: [
          { id: "app.http.a", name: "HTTP 探活 https://a.edu.cn", category: "availability", status: "warning", value: "证书剩余 7 天", detail: "即将过期" },
          { id: "app.http.b", name: "HTTP 探活 https://b.edu.cn", category: "availability", status: "critical", value: "失败", detail: "连接超时" },
          { id: "app.http.c", name: "HTTP 探活 https://c.edu.cn", category: "availability", status: "pass", value: "HTTP 200", detail: "正常" },
        ],
      },
      {
        id: 2,
        run_id: "run_1",
        cluster: "doops-unicom",
        instance: "unicom-1",
        asset_id: "unicom-1",
        asset_name: "unicom-1",
        asset_kind: "skill",
        strategy: "skill:inspect-app-web",
        collector_method: "skill",
        status: "offline",
        started_at_ms: 0,
        finished_at_ms: 0,
        duration_ms: 0,
        metrics: {},
        checks: [],
      },
    ],
    2,
  )
  assert.equal(out.totalCount, 3)
  assert.equal(out.highlights.length, 2)
  assert.equal(out.remainingCount, 1)
  assert.equal(out.highlights[0].severity, "critical")
  assert.equal(out.highlights[0].target, "node-239")
  assert.match(out.highlights[0].text, /https:\/\/b\.edu\.cn/)
  assert.match(out.highlights[0].text, /连接超时/)
  assert.equal(out.highlights[1].severity, "warning")
  assert.match(out.highlights[1].text, /证书剩余 7 天/)
})

test("buildAttentionItems and summarizeRunAnomalies honor AI verdict, skip digest meta-runs, and show real host labels", () => {
  const attention = buildAttentionItems({
    onlineTargets: [],
    monitorOverview: {
      recent_runs: [
        {
          id: "run_digest_dup",
          schedule_name: "系统运维监控（1小时）",
          trigger_kind: "scheduled",
          status: "critical",
          skills: ["system-health-digest"],
          total_targets: 1,
          total_assets: 1,
          passed_checks: 2,
          warning_checks: 0,
          failed_checks: 2,
          skipped_checks: 0,
          offline_targets: 0,
          metrics_written: 1,
          started_at_ms: 0,
          finished_at_ms: 100,
          duration_ms: 100,
        },
        {
          id: "run_ai_ok",
          schedule_name: "全校活跃 Linux 业务机每日网络安全巡检",
          trigger_kind: "scheduled",
          status: "critical",
          skills: ["host-security"],
          total_targets: 1,
          total_assets: 110,
          passed_checks: 500,
          warning_checks: 0,
          failed_checks: 19,
          skipped_checks: 0,
          offline_targets: 0,
          metrics_written: 10,
          started_at_ms: 0,
          finished_at_ms: 200,
          duration_ms: 200,
          ai_analysis: {
            status: "completed",
            verdict_level: "healthy",
            headline: "全校未发现活跃入侵，全部为常规补丁与厂商常态",
            actionable_items: [],
          },
        },
        {
          id: "run_ai_inc",
          schedule_name: "全量业务网站群定时巡检",
          trigger_kind: "scheduled",
          status: "critical",
          skills: ["site-fleet-inspect"],
          total_targets: 1,
          total_assets: 150,
          passed_checks: 145,
          warning_checks: 0,
          failed_checks: 1,
          skipped_checks: 0,
          offline_targets: 0,
          metrics_written: 10,
          started_at_ms: 0,
          finished_at_ms: 300,
          duration_ms: 300,
          ai_analysis: {
            status: "completed",
            verdict_level: "incident",
            headline: "data.example.edu 返回 502 Bad Gateway",
            actionable_items: [
              {
                severity: "incident",
                asset: "data.example.edu",
                title: "数据管理站点 502",
                detail: "nginx 返回 502 Bad Gateway（今日 PV 113）",
              },
            ],
          },
        },
      ],
    },
  })
  assert.equal(attention.items.length, 1)
  assert.equal(attention.items[0].id, "run:run_ai_inc")
  assert.equal(attention.items[0].detail, "data.example.edu 返回 502 Bad Gateway")

  // summarizeRunAnomalies uses AI actionable items first
  const aiSummary = summarizeRunAnomalies([], 3, {
    status: "completed",
    verdict_level: "incident",
    actionable_items: [
      { severity: "incident", asset: "data.example.edu", title: "数据管理站点 502", detail: "nginx 502" },
    ],
  })
  assert.equal(aiSummary.highlights.length, 1)
  assert.equal(aiSummary.highlights[0].target, "data.example.edu")

  // Fallback strips redundant Skill suffix and skips baseline/coverage_gap checks
  const fallback = summarizeRunAnomalies([
    {
      id: 1,
      run_id: "run_fb",
      cluster: "prod-east",
      instance: "admin",
      asset_id: "host-198-51-100-211",
      asset_name: "Nginx02 (198.51.100.211) · 主机网络安全与合规治理 Skill",
      asset_kind: "vm",
      strategy: "skill:host-security",
      collector_method: "ssh",
      status: "warning",
      started_at_ms: 0,
      finished_at_ms: 10,
      duration_ms: 10,
      metrics: {},
      checks: [
        { id: "sec.updates", name: "待更新补丁", category: "security", status: "info", signal_class: "baseline", detail: "待更新 283 个" },
        { id: "sec.runtime", name: "运行环境", category: "security", status: "info", signal_class: "coverage_gap", detail: "无 python3" },
        { id: "sec.auth", name: "SSH 暴破", category: "security", status: "warning", value: "300 次", detail: "近 24h 失败 300 次" },
      ],
    },
  ])
  assert.equal(fallback.totalCount, 1)
  assert.equal(fallback.highlights[0].target, "Nginx02 (198.51.100.211)")
})

test("Home investigations use the selected affected target, preserve time and check evidence, and leave the request unsent", () => {
  const observed = Date.UTC(2026, 8, 1, 0, 15)
  const { items } = buildAttentionItems({
    onlineTargets: [],
    monitorOverview: { recent_runs: [{ id: "r01", status: "critical", failed_checks: 4, finished_at_ms: observed }] },
  })
  const grouped = groupRunAnomalies([
    ...[1, 2, 3].map(id => ({
      id, cluster: "alpha", instance: "one", status: "critical", asset_name: "其他系统", checks: [],
    })),
    { id: 4, cluster: "beta", instance: "two", status: "critical", asset_name: "选课",
      checks: [{ id: "mobile", name: "移动入口", status: "failed", detail: "期望 12 门，实际 0 门 token=DEMO_VALUE" }] },
    { id: 5, cluster: "alpha", instance: "ok", status: "pass", checks: [] },
    { id: 6, asset_name: "assistant/agent", status: "critical", checks: [] },
  ])
  assert.deepEqual([...grouped.keys()], ["alpha/one", "beta/two"])
  const target = makeTarget({ cluster: "beta", instance: "two", key: "beta/two" })
  const req = buildAttentionFollowUp(items[0], target, true, grouped.get(target.key))
  assert.equal(req.target.key, "beta/two")
  assert.equal(req.autoSend, false)
  assert.equal(req.dedicatedSessionId, "run-ai-r01")
  assert.deepEqual(req.origin, { view: "tasks", sub: "runs", runId: "r01" })
  assert.match(req.prompt, /2026/)
  assert.match(req.prompt, /选课.*移动入口.*期望 12 门，实际 0 门/)
  assert.doesNotMatch(req.prompt, /其他系统|DEMO_VALUE/)
})

test("Home threshold investigations without a report return to the dashboard", () => {
  const target = makeTarget()
  const { items } = buildAttentionItems({
    onlineTargets: [target],
    monitorOverview: { threshold_alerts: [{ cluster: target.cluster, instance: target.instance, metric: "cpu_percent", threshold: 80, opened_ms: 1750000000000 }] },
  })
  const req = buildAttentionFollowUp(items[0], target, true)
  assert.match(req.prompt, /80/)
  assert.match(req.prompt, /2025/)
  assert.deepEqual(req.origin, { view: "home" })
  assert.equal(req.autoSend, false)
})

test("Home links a failed website to one visible business only for an exact endpoint and target", () => {
  const target = makeTarget({ cluster: "campus", instance: "teaching", key: "campus/teaching" })
  const site = { cluster: "campus", instance: "teaching", scheme: "https", domain: "school.example", path: "/mobile" }
  const system = { asset_id: "sys01", active: true, websites: [site] }
  const readings = buildWebsiteHealth([{
    run: { id: "r01", finished_at_ms: 1000 },
    items: [{ cluster: "campus", instance: "teaching", status: "critical", artifact_json: { endpoints: [
      { url: "https://school.example/mobile", status: "critical", status_code: 503 },
      { url: "https://school.example/desktop", status: "pass", status_code: 200 },
    ] } }],
  }])
  assert.deepEqual(findAlertWebsite([system], target, readings), { systemId: "sys01", siteUrl: "https://school.example/mobile", siteTarget: { cluster: "campus", instance: "teaching" } })
  assert.equal(findAlertWebsite([system, { ...system, asset_id: "sys02" }], target, readings), undefined)
  for (const patch of [{ instance: "library" }, { cluster: "" }, { path: "/desktop" }, { scheme: "http" }, { environment: "已停用" }]) {
    assert.equal(findAlertWebsite([{ ...system, websites: [{ ...site, ...patch }] }], target, readings), undefined)
  }
  assert.equal(findAlertWebsite([{ ...system, active: false }], target, readings), undefined)
})
