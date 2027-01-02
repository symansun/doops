"use client"

import type {
  ControlPlaneAIExecuteResponse,
  ControlPlaneAIPlan,
  ControlPlaneAIPlanResponse,
  ControlPlaneFindingContext,
  ControlPlaneRetestHint,
} from "../console/control-plane-ai.ts"
import { BUILTIN_L2_MANIFESTS, builtinSkillSlugFromManifest } from "../plugins/types.ts"
import {
  buildDemoMonitorFixtures,
  DEMO_HOST_OBSERVABILITY_SKILL,
  DEMO_RUNTIME_SECURITY_SKILLS,
} from "./monitor-fixtures.ts"
import { demoSkillsStore, ensureDemoSkillsSeeded, type DemoPlatformSkill } from "./skills-mcp.ts"
import { sleep } from "./world.ts"

const demoMonitorSchedulesStore: Array<Record<string, unknown>> = []
const demoMonitorRunsStore: Array<Record<string, unknown>> = []
const demoMonitorRunItemsMap = new Map<string, Array<Record<string, unknown>>>()
let demoInspectionWave = 0
let demoLastCollectedMs = 0

export async function demoMonitorEngineRequest(path: string, body?: Record<string, unknown>): Promise<unknown> {
  await sleep(60)
  const now = Date.now()
  if (demoLastCollectedMs === 0) demoLastCollectedMs = now - 25_000
  const jitter = (base: number, amp: number, phase = 0) =>
    Number((base + Math.sin(demoInspectionWave * 1.15 + phase) * amp).toFixed(1))
  const parsed = new URL(`http://console.local/${path.replace(/^\/+/, "")}`)
  const route = parsed.pathname.replace(/^\/+/, "")
  const clusterFilter = parsed.searchParams.get("cluster") || ""
  const kindFilter = parsed.searchParams.get("kind") || ""
  const tagFilter = parsed.searchParams.get("tag") || ""
  const statusFilter = parsed.searchParams.get("status") || ""

  const {
    allResources,
    sampleResources,
    thresholdAlerts,
    defaultThresholds,
    seedSchedules,
    buildStandardItems,
    seedRuns,
  } = buildDemoMonitorFixtures(now, demoLastCollectedMs, jitter, {
    clusterFilter,
    kindFilter,
    tagFilter,
  }, demoMonitorRunsStore, demoInspectionWave)

  if (demoMonitorSchedulesStore.length === 0) {
    demoMonitorSchedulesStore.push(...seedSchedules)
  }
  if (demoMonitorRunsStore.length === 0) {
    demoMonitorRunsStore.push(...seedRuns)
    demoMonitorRunItemsMap.set("run_demo04", buildStandardItems("run_demo04", now - 65_000, false, false))
    demoMonitorRunItemsMap.set("run_demo03", buildStandardItems("run_demo03", now - 25 * 60_000, true, false))
    demoMonitorRunItemsMap.set("run_demo02", buildStandardItems("run_demo02", now - 6 * 60_000, false, false).slice(4, 6))
    demoMonitorRunItemsMap.set("run_demo01", buildStandardItems("run_demo01", now - 90 * 60_000, false, true))
  }

  if (route === "overview") {
    const byKind: Record<string, number> = {}
    for (const r of sampleResources) {
      byKind[r.asset_kind] = (byKind[r.asset_kind] || 0) + 1
    }
    const cpuItems = sampleResources.filter((r) => typeof r.cpu_percent === "number")
    const memItems = sampleResources.filter((r) => typeof r.memory_percent === "number")
    const diskItems = sampleResources.filter((r) => typeof r.disk_percent === "number")
    const hostItems = sampleResources.filter((r) => r.asset_kind === "vm" || r.asset_kind === "physical")
    const rangeParam = parsed.searchParams.get("range") || "1h"
    const spanMap: Record<string, { ms: number; buckets: number }> = {
      "1h": { ms: 3600_000, buckets: 12 },
      "6h": { ms: 6 * 3600_000, buckets: 18 },
      "24h": { ms: 24 * 3600_000, buckets: 24 },
      "7d": { ms: 7 * 86400_000, buckets: 21 },
    }
    const sp = spanMap[rangeParam] || spanMap["1h"]
    return {
      scope: "global",
      range: rangeParam,
      from_ms: now - sp.ms,
      to_ms: now,
      summary: {
        total_assets: sampleResources.length,
        online_agents: clusterFilter === "staging" ? 1 : clusterFilter === "prod-cn" ? 2 : 3,
        offline_agents: 0,
        covered_assets: sampleResources.length,
        probe_coverage_pct: sampleResources.length ? 100 : 0,
        healthy_assets: sampleResources.filter((r) => r.status === "ok").length,
        warning_assets: sampleResources.filter((r) => r.status === "warning").length,
        critical_assets: sampleResources.filter((r) => r.status === "critical").length,
        offline_assets: 0,
        open_threshold_alerts: thresholdAlerts.length,
        avg_cpu_percent: cpuItems.length ? Number((cpuItems.reduce((s, r) => s + (r.cpu_percent || 0), 0) / cpuItems.length).toFixed(1)) : 0,
        avg_memory_percent: memItems.length ? Number((memItems.reduce((s, r) => s + (r.memory_percent || 0), 0) / memItems.length).toFixed(1)) : 0,
        avg_disk_percent: diskItems.length ? Number((diskItems.reduce((s, r) => s + (r.disk_percent || 0), 0) / diskItems.length).toFixed(1)) : 0,
        max_cpu_percent: cpuItems.length ? Math.max(...cpuItems.map((r) => r.cpu_percent || 0)) : 0,
        max_memory_percent: memItems.length ? Math.max(...memItems.map((r) => r.memory_percent || 0)) : 0,
        max_disk_percent: diskItems.length ? Math.max(...diskItems.map((r) => r.disk_percent || 0)) : 0,
        peak_disk_asset: [...diskItems].sort((a, b) => (b.disk_percent || 0) - (a.disk_percent || 0))[0]?.asset_name || "",
        disk_sample_count: diskItems.length,
        host_coverage_samples: hostItems.length,
        k8s_pod_only_samples: 0,
        k8s_node_disk_samples: 0,
        total_cpu_cores: hostItems.reduce((s, r) => s + (r.cpu_total_cores || 0), 0),
        used_cpu_cores: Number(hostItems.reduce((s, r) => s + (r.cpu_cores || 0), 0).toFixed(2)),
        total_memory_bytes: hostItems.reduce((s, r) => s + (r.memory_total_bytes || 0), 0),
        used_memory_bytes: hostItems.reduce((s, r) => s + (r.memory_used_bytes || 0), 0),
        total_disk_bytes: hostItems.reduce((s, r) => s + (r.disk_total_bytes || 0), 0),
        used_disk_bytes: hostItems.reduce((s, r) => s + (r.disk_used_bytes || 0), 0),
        active_schedules: demoMonitorSchedulesStore.filter((s) => s.enabled).length,
        total_runs: demoMonitorRunsStore.length,
        last_collected_at_ms: demoLastCollectedMs,
      },
      by_kind: byKind,
      resources: sampleResources,
      top_cpu: [...cpuItems].sort((a, b) => (b.cpu_percent || 0) - (a.cpu_percent || 0)).slice(0, 5),
      top_memory: [...memItems].sort((a, b) => (b.memory_percent || 0) - (a.memory_percent || 0)).slice(0, 5),
      top_disk: [...diskItems].sort((a, b) => (b.disk_percent || 0) - (a.disk_percent || 0)).slice(0, 5),
      trends: Array.from({ length: sp.buckets }, (_, i) => {
        const wave = Math.sin((i + demoInspectionWave) * 0.55)
        return {
          start_ms: Math.round(now - sp.ms + (sp.ms * i) / sp.buckets),
          end_ms: Math.round(now - sp.ms + (sp.ms * (i + 1)) / sp.buckets),
          samples: sampleResources.length,
          avg_cpu_percent: Number((33.8 + wave * 6.2).toFixed(1)),
          avg_memory_percent: Number((58.4 + Math.cos((i + demoInspectionWave) * 0.4) * 4.1).toFixed(1)),
          avg_disk_percent: Number((63.9 + i * 0.08).toFixed(1)),
        }
      }),
      recent_runs: demoMonitorRunsStore.slice(0, 8),
      threshold_alerts: thresholdAlerts,
    }
  }

  if (route === "resources/history") {
    const assetId = parsed.searchParams.get("asset_id") || "vm-web-01"
    const rangeParam = parsed.searchParams.get("range") || "1h"
    const spanMs = ({ "1h": 3600_000, "6h": 6 * 3600_000, "24h": 24 * 3600_000, "7d": 7 * 86400_000 } as Record<string, number>)[rangeParam] || 3600_000
    const match = allResources.find((r) => r.asset_id === assetId) || allResources[0]
    const points = Array.from({ length: 20 }, (_, idx) => {
      const wave = 0.86 + 0.16 * Math.sin(idx * 0.6 + assetId.length)
      return {
        ...match,
        collected_at_ms: Math.round(now - spanMs + (spanMs * (idx + 1)) / 20),
        cpu_percent: typeof match.cpu_percent === "number" ? Number(Math.min(99, match.cpu_percent * wave).toFixed(1)) : undefined,
        memory_percent: typeof match.memory_percent === "number" ? Number(Math.min(99, match.memory_percent * (0.95 + 0.06 * Math.cos(idx * 0.4))).toFixed(1)) : undefined,
        disk_percent: typeof match.disk_percent === "number" ? Number(match.disk_percent.toFixed(1)) : undefined,
        net_bytes_per_sec: typeof match.net_bytes_per_sec === "number" ? Math.round(match.net_bytes_per_sec * wave) : undefined,
      }
    })
    return {
      cluster: match.cluster,
      instance: match.instance,
      asset_kind: match.asset_kind,
      asset_id: match.asset_id,
      range: rangeParam,
      from_ms: now - spanMs,
      to_ms: now,
      latest: match,
      points,
    }
  }

  if (route === "schedules") {
    if (body) {
      const action = String(body.action || "create")
      if (action === "delete") {
        const idx = demoMonitorSchedulesStore.findIndex((s) => s.id === body.id)
        if (idx >= 0) demoMonitorSchedulesStore.splice(idx, 1)
        return { deleted: true }
      }
      if (action === "toggle") {
        const found = demoMonitorSchedulesStore.find((s) => s.id === body.id)
        if (found) {
          found.enabled = Boolean(body.enabled)
          found.updated_at = new Date(now).toISOString()
        }
        return { schedule: found || demoMonitorSchedulesStore[0] }
      }
      const nextSkills = Array.isArray(body.skills) ? (body.skills as string[]).filter(Boolean) : []
      ensureDemoSkillsSeeded()
      const next = {
        ...seedSchedules[0],
        id: String(body.id || `sched_demo_${Math.floor(now / 1000)}`),
        name: String(body.name || "新建自动巡检计划"),
        description: String(body.description || ""),
        enabled: body.enabled !== false,
        scope_mode: String(body.scope_mode || "all_online"),
        targets: Array.isArray(body.targets) ? body.targets : [],
        tags: Array.isArray(body.tags) ? body.tags : [],
        interval_seconds: Number(body.interval_seconds || 300),
        skills: nextSkills,
        prompt: String(body.prompt || ""),
        command: String(body.command || ""),
        thresholds: body.thresholds && typeof body.thresholds === "object" ? { ...defaultThresholds, ...(body.thresholds as Record<string, unknown>) } : defaultThresholds,
        updated_at: new Date(now).toISOString(),
      }
      const idx = demoMonitorSchedulesStore.findIndex((s) => s.id === next.id)
      if (idx >= 0) demoMonitorSchedulesStore[idx] = next
      else demoMonitorSchedulesStore.unshift(next)
      return { schedule: next }
    }
    return {
      schedules: [...demoMonitorSchedulesStore],
      defaults: defaultThresholds,
    }
  }

  if (route === "metrics") {
    const skill = parsed.searchParams.get("skill") || DEMO_HOST_OBSERVABILITY_SKILL
    const target = parsed.searchParams.get("target") || "prod-cn/web-01"
    const [cluster, instance] = target.split("/")
    const range = parsed.searchParams.get("range") || "24h"
    const spanMs =
      ({ "1h": 3_600_000, "6h": 6 * 3_600_000, "24h": 24 * 3_600_000, "7d": 7 * 86_400_000, "30d": 30 * 86_400_000 } as Record<string, number>)[range] || 3_600_000
    const count = 24
    const toMs = now
    const fromMs = toMs - spanMs
    const makeSeries = (key: string, label: string, unit: string, base: number, amp: number, phase: number) => ({
      key,
      label,
      unit,
      points: Array.from({ length: count }, (_, i) => {
        const at = Math.round(fromMs + (spanMs * i) / (count - 1))
        const value = Number((base + Math.sin((i / count) * Math.PI * 2 + phase) * amp).toFixed(2))
        return { at_ms: at, value, status: value > base + amp * 0.9 ? "warning" : "pass", run_id: `run_demo_hist_${i}` }
      }),
    })
    return {
      skill,
      cluster,
      instance,
      range,
      from_ms: fromMs,
      to_ms: toMs,
      series: [
        makeSeries("cpu_percent", "CPU 使用率", "%", 28, 14, 0),
        makeSeries("memory_percent", "内存使用率", "%", 52, 9, 0.8),
        makeSeries("load_1m", "1 分钟负载", "", 1.2, 0.6, 1.6),
        makeSeries("error_rate", "错误率", "%", 0.4, 0.3, 2.2),
      ],
    }
  }

  if (route.startsWith("runs/")) {
    const runId = route.slice("runs/".length)
    const run = demoMonitorRunsStore.find((r) => r.id === runId) || demoMonitorRunsStore[0]
    const items = demoMonitorRunItemsMap.get(String(run.id)) || buildStandardItems(String(run.id), now - 60_000)
    const prevRun = demoMonitorRunsStore
      .filter((r) => r.id !== run.id && r.status !== "running" && Number(r.started_at_ms) < Number(run.started_at_ms))
      .sort((a, b) => Number(b.started_at_ms) - Number(a.started_at_ms))[0]
    const prevItems: Array<Record<string, unknown>> = prevRun ? demoMonitorRunItemsMap.get(String(prevRun.id)) || [] : []
    const unitFor = (key: string) =>
      key.endsWith("_percent") || key === "error_rate" ? "%" : key.endsWith("_bytes") ? "B" : key.endsWith("_ms") ? "ms" : key.endsWith("_seconds") ? "s" : ""
    const checkId = (c: Record<string, unknown>) => String(c.id || c.name || "")
    const withDiff = items.map((item) => {
      const prev = prevItems.find(
        (p) => p.cluster === item.cluster && p.instance === item.instance && String(p.strategy) === String(item.strategy),
      )
      if (!prev) return { ...item, diff: null }
      const prevMetrics = (prev.metrics || {}) as Record<string, unknown>
      const currMetrics = (item.metrics || {}) as Record<string, unknown>
      const metricDeltas = Object.keys(currMetrics)
        .filter((key) => typeof currMetrics[key] === "number" && typeof prevMetrics[key] === "number")
        .map((key) => {
          const previous = Number(prevMetrics[key])
          const current = Number(currMetrics[key])
          const delta = Number((current - previous).toFixed(4))
          return {
            key,
            label: key,
            unit: unitFor(key),
            previous,
            current,
            delta,
            delta_pct: previous !== 0 ? Number(((delta / previous) * 100).toFixed(2)) : null,
          }
        })
        .filter((d) => Math.abs(d.delta) > 1e-9)
        .sort((a, b) => a.key.localeCompare(b.key))
      const prevChecks = (prev.checks || []) as Array<Record<string, unknown>>
      const currChecks = (item.checks || []) as Array<Record<string, unknown>>
      const prevMap = new Map(prevChecks.map((c) => [checkId(c), c]))
      const currMap = new Map(currChecks.map((c) => [checkId(c), c]))
      return {
        ...item,
        diff: {
          previous_run_id: String(prevRun?.id || ""),
          previous_at_ms: Number(prevRun?.started_at_ms || 0),
          previous_status: String(prevRun?.status || ""),
          status_changed: Boolean(prevRun && String(prevRun.status) !== String(run.status)),
          metric_deltas: metricDeltas,
          added_checks: currChecks.filter((c) => !prevMap.has(checkId(c))),
          resolved_checks: prevChecks.filter((c) => !currMap.has(checkId(c))),
          changed_checks: currChecks
            .filter((c) => prevMap.has(checkId(c)) && String(prevMap.get(checkId(c))?.status) !== String(c.status))
            .map((c) => ({
              id: c.id,
              name: c.name,
              category: c.category,
              previous_status: prevMap.get(checkId(c))?.status,
              current_status: c.status,
            })),
        },
      }
    })
    return { run, items: withDiff }
  }

  if (body) {
    demoInspectionWave += 1
    demoLastCollectedMs = now
    const newId = `run_demo_${Math.floor(now / 1000)}_${demoInspectionWave}`
    const sched = body.schedule_id ? demoMonitorSchedulesStore.find((s) => s.id === body.schedule_id) : null
    const reqSkills =
      Array.isArray(body.skills) && body.skills.length
        ? (body.skills as string[])
        : sched && Array.isArray(sched.skills) && sched.skills.length
          ? (sched.skills as string[])
          : null
    const reqTargets = Array.isArray(body.targets) ? (body.targets as Array<{ cluster: string; instance: string }>) : []
    const reqPrompt = String(body.prompt || (sched?.prompt ?? "")).trim()
    const reqCommand = String(body.command || (sched?.command ?? "")).trim()

    let generatedItems = buildStandardItems(newId, now - 2200, false, demoInspectionWave % 4 === 1)
    if (body.retest_run_id) {
      const prevItems = demoMonitorRunItemsMap.get(String(body.retest_run_id)) || []
      const flagged = prevItems.filter((i) => ["warning", "critical", "error", "offline"].includes(String(i.status)))
      generatedItems = (flagged.length ? flagged : generatedItems.slice(0, 2)).map((it, idx) => ({
        ...it,
        id: idx + 1,
        run_id: newId,
        status: it.status === "offline" ? "offline" : "pass",
        started_at_ms: now - 1400,
        finished_at_ms: now - 200,
      }))
    } else if (reqSkills && reqSkills.length > 0) {
      ensureDemoSkillsSeeded()
      const promptSkills: DemoPlatformSkill[] = []
      for (const slug of reqSkills) {
        const sk = demoSkillsStore.find((item) => item.slug === slug)
        if (!sk) continue
        sk.run_count += 1
        sk.last_run_at_ms = now
        promptSkills.push(sk)
      }
      const targetCluster = reqTargets[0]?.cluster || "prod-cn"
      const targetInstance = reqTargets[0]?.instance || "web-01"
      const skillItems: Array<Record<string, unknown>> = []
      const runPhase = demoMonitorRunsStore.length
      for (const sk of promptSkills) {
        if (sk.slug === DEMO_HOST_OBSERVABILITY_SKILL) {
          const baseHost = generatedItems.find((it) => it.strategy === DEMO_HOST_OBSERVABILITY_SKILL)
          const baseArtifact =
            baseHost?.artifact_json && typeof baseHost.artifact_json === "object" && !Array.isArray(baseHost.artifact_json)
              ? {
                  ...(baseHost.artifact_json as Record<string, unknown>),
                  target: `${targetCluster}/${targetInstance}`,
                }
              : undefined
          skillItems.push({
            ...(baseHost || {}),
            id: skillItems.length + 1,
            run_id: newId,
            cluster: targetCluster,
            instance: targetInstance,
            asset_id: `skill-${sk.slug}`,
            asset_name: `${sk.name} (${sk.slug})`,
            asset_kind: "skill",
            strategy: `skill:${sk.slug}`,
            collector_method: "agent_skill",
            status: String(baseHost?.status || "pass"),
            started_at_ms: now - 1200,
            finished_at_ms: now - 420,
            duration_ms: 780,
            ...(baseArtifact ? { artifact_json: baseArtifact } : {}),
            evidence: {
              ...((baseHost?.evidence as Record<string, unknown>) || {}),
              skill_slug: sk.slug,
              skill_scope: sk.scope,
              synced_path: `/root/.agent/skills/${sk.slug}/SKILL.md`,
              entrypoint: "scripts/inspect.sh",
            },
          })
        } else {
          const headings = sk.skill_md
            .split(/\r?\n/)
            .map((line) => line.trim())
            .filter((line) => /^##+\s+/.test(line))
            .map((line) => line.replace(/^##+\s+/, "").trim())
            .slice(0, 3)
          const checkNames = headings.length > 0 ? headings : ["Skill 规则基线核验", "只读证据采集"]
          skillItems.push({
            id: skillItems.length + 1,
            run_id: newId,
            cluster: targetCluster,
            instance: targetInstance,
            asset_id: `skill-${sk.slug}`,
            asset_name: `${sk.name} (${sk.slug})`,
            asset_kind: "skill",
            strategy: `skill:${sk.slug}`,
            collector_method: "agent_skill",
            status: "pass",
            started_at_ms: now - 980,
            finished_at_ms: now - 420,
            duration_ms: 560,
            metrics: {
              cpu_percent: Number((28 + (runPhase % 5) * 3.5).toFixed(1)),
              memory_percent: Number((54 + (runPhase % 4) * 2.5).toFixed(1)),
              load_1m: Number((1.1 + (runPhase % 3) * 0.4).toFixed(2)),
            },
            checks: [
              {
                id: `${sk.slug}.sync`,
                name: "Skill 下发与校验",
                category: "availability",
                status: "pass",
                value: `已同步至 /root/.agent/skills/${sk.slug}/ (${sk.files.length + 1} 个文件)`,
                threshold: "SHA256 校验通过",
                detail: `已通过内部控制面同步并加载 ${sk.scope === "system" ? "系统" : "自定义"} Skill`,
              },
              ...checkNames.map((title, idx) => ({
                id: `${sk.slug}.step_${idx + 1}`,
                name: title,
                category: sk.category === "security" ? "security" : "compliance",
                status: "pass",
                value: "只读核查通过",
                threshold: "符合 Skill 约定基线",
                detail: `Agent 已按 ${sk.slug}/SKILL.md 定义的检查项完成只读验证`,
              })),
            ],
            evidence: {
              skill_slug: sk.slug,
              skill_scope: sk.scope,
              synced_path: `/root/.agent/skills/${sk.slug}/SKILL.md`,
              attached_files: sk.files.map((f) => f.path),
              sha256: sk.sha256,
            },
          })
        }
      }
      generatedItems = skillItems.map((it, idx) => ({ ...it, id: idx + 1 }))
      if (generatedItems.length === 0) {
        generatedItems = buildStandardItems(newId, now - 1800, false, false).slice(0, 2)
      }
    } else if (reqCommand || reqPrompt) {
      const dispatchTargets = reqTargets.length > 0 ? reqTargets : [{ cluster: "prod-cn", instance: "web-01" }]
      generatedItems = dispatchTargets.map((t, idx) => {
        const targetCluster = t.cluster || "prod-cn"
        const targetInstance = t.instance || "web-01"
        const sampleJson = {
          status: "pass",
          summary: reqCommand ? "自定义命令采集完成并生成结构化产物" : "已按 @资源 任务提示词完成只读执行并输出结构化产物",
          target: `${targetCluster}/${targetInstance}`,
          cpu_percent: Number((22.4 + idx * 4.1).toFixed(1)),
          memory_percent: Number((39.8 + idx * 5.3).toFixed(1)),
          open_ports: [
            { port: 80, proto: "tcp", process: "nginx", status: "running" },
            { port: 443, proto: "tcp", process: "nginx", status: "running" },
            { port: 5432, proto: "tcp", process: "postgres", status: "running" },
          ],
        }
        const sampleMd = `### 巡检产物摘要\n\n- **目标**：\`${targetCluster}/${targetInstance}\`\n${reqPrompt ? `- **任务指令**：${reqPrompt}\n` : ""}${reqCommand ? `- **执行命令**：\`${reqCommand}\`\n` : ""}\n核心服务状态正常，已完成 @资源 上下文核对。\n\n\`\`\`json\n${JSON.stringify(sampleJson, null, 2)}\n\`\`\``
        return {
          id: idx + 1,
          run_id: newId,
          cluster: targetCluster,
          instance: targetInstance,
          asset_id: reqCommand ? "shell-command" : "custom-prompt",
          asset_name: reqPrompt ? reqPrompt.slice(0, 48) : "自定义命令巡检",
          asset_kind: reqCommand ? "command" : "prompt",
          strategy: reqCommand ? "command" : "custom_prompt",
          collector_method: reqCommand ? "shell_command" : "agent_prompt",
          status: "pass",
          started_at_ms: now - 900,
          finished_at_ms: now - 120,
          duration_ms: 780,
          metrics: {},
          checks: [
            {
              id: "artifact.result",
              name: reqPrompt ? reqPrompt.slice(0, 48) : "自定义命令巡检",
              category: reqCommand ? "command" : "prompt",
              status: "pass",
              value: "markdown+json",
              detail: sampleJson.summary,
            },
          ],
          evidence: { ...(reqPrompt ? { prompt: reqPrompt } : {}), ...(reqCommand ? { command: reqCommand } : {}) },
          artifact_format: "markdown+json",
          artifact_markdown: sampleMd,
          artifact_json: sampleJson,
          raw_output: sampleMd,
        }
      })
    } else if (reqTargets.length > 0) {
      generatedItems = generatedItems.filter((it) => reqTargets.some((t) => t.cluster === it.cluster && t.instance === it.instance))
      if (generatedItems.length === 0) {
        generatedItems = buildStandardItems(newId, now - 1800, false, false).slice(0, 2)
      }
    }

    const passedChecks = generatedItems.reduce(
      (sum, it) => sum + (it.checks as Array<{ status: string }>).filter((c) => c.status === "pass").length,
      0,
    )
    const warnChecks = generatedItems.reduce(
      (sum, it) => sum + (it.checks as Array<{ status: string }>).filter((c) => c.status === "warning").length,
      0,
    )
    const failChecks = generatedItems.reduce(
      (sum, it) => sum + (it.checks as Array<{ status: string }>).filter((c) => ["critical", "error"].includes(c.status)).length,
      0,
    )
    const offlineCount = generatedItems.filter((it) => it.status === "offline").length
    const runStatus = failChecks > 0 ? "critical" : offlineCount > 0 ? "partial" : warnChecks > 0 ? "warning" : "pass"
    const singleSkillObj = reqSkills && reqSkills.length === 1 ? demoSkillsStore.find((sk) => sk.slug === reqSkills[0]) : null
    const newRun = {
      id: newId,
      schedule_id: String(body.schedule_id || ""),
      schedule_name: sched
        ? String(sched.name)
        : body.retest_run_id
          ? "异常项一键复检"
          : singleSkillObj
            ? `Skill 巡检：${singleSkillObj.name}`
            : reqSkills
              ? `Skill 驱动巡检（${reqSkills.length} 个 Skill）`
              : "手动立即巡检",
      trigger_kind: body.retest_run_id ? "retest" : "manual",
      triggered_by: "admin",
      status: runStatus,
      skills: reqSkills || [],
      prompt: reqPrompt,
      command: reqCommand,
      total_targets: new Set(generatedItems.map((i) => `${i.cluster}/${i.instance}`)).size || 1,
      total_assets: generatedItems.length,
      passed_checks: passedChecks,
      warning_checks: warnChecks,
      failed_checks: failChecks,
      skipped_checks: 0,
      offline_targets: offlineCount,
      metrics_written: generatedItems.length * 16,
      started_at_ms: now - 2200,
      finished_at_ms: now,
      duration_ms: 2200,
      summary: `本次完成 ${generatedItems.length} 项巡检：通过 ${passedChecks}，告警 ${warnChecks}${failChecks ? `，严重 ${failChecks}` : ""}${offlineCount ? `，离线 ${offlineCount}` : ""}；指标已同步。`,
    }
    demoMonitorRunItemsMap.set(newId, generatedItems)
    demoMonitorRunsStore.unshift(newRun)
    if (sched) {
      sched.last_run_id = newId
      sched.last_run_at_ms = newRun.started_at_ms
      sched.last_status = runStatus
      sched.updated_at = new Date(now).toISOString()
    }
    return { run: newRun, items: generatedItems }
  }

  const scheduleIdFilter = parsed.searchParams.get("schedule_id") || ""
  const instanceFilter = parsed.searchParams.get("instance") || ""
  const targetFiltered = Boolean(clusterFilter && instanceFilter)
  let filteredRuns = [...demoMonitorRunsStore]
  if (scheduleIdFilter) {
    filteredRuns = filteredRuns.filter((r) => String(r.schedule_id || "") === scheduleIdFilter)
  }
  if (statusFilter) {
    filteredRuns = filteredRuns.filter((r) => r.status === statusFilter)
  }
  if (targetFiltered) {
    filteredRuns = filteredRuns.filter((r) => {
      const items = demoMonitorRunItemsMap.get(String(r.id)) || []
      return items.some((it) => it.cluster === clusterFilter && it.instance === instanceFilter)
    })
  }
  return targetFiltered ? { runs: filteredRuns, target_filtered: true } : { runs: filteredRuns }
}

// ===================== 控制面 AI 资产变更计划与一键复检 =====================

export async function demoControlPlaneAIPlan(
  message: string,
  finding?: ControlPlaneFindingContext | null,
): Promise<ControlPlaneAIPlanResponse> {
  await sleep(110)
  const cluster = finding?.cluster || "prod-cn"
  const instance = finding?.instance || "web-01"
  const skill = finding?.skill_slug || DEMO_HOST_OBSERVABILITY_SKILL
  const checkTitle = finding?.check_name || "巡检阈值与资产台账治理"

  const plans: ControlPlaneAIPlan[] = [
    {
      action: "monitor.schedule.update_thresholds",
      title: `校准「${checkTitle}」关联巡检阈值与告警静默策略`,
      summary: `针对 ${cluster}/${instance} 当前业务水位校准磁盘/内存告警阈值，保留乐观锁版本并支持一键复测验证。`,
      risk: "low",
      permitted: true,
      expected_revision: 3,
      params: {
        schedule_id: "sched_demo01",
        cluster,
        instance,
        disk_warn_percent: 90,
        mem_warn_percent: 85,
      },
      diff: {
        disk_warn_percent: { before: 85, after: 90 },
        mem_warn_percent: { before: 80, after: 85 },
      },
      impact: [
        `更新定时巡检计划 sched_demo01 的告警评估阈值（不影响 Agent 运行态工作负载）`,
        `执行完成后可立即对 ${cluster}/${instance} 触发 ${skill} 单点复测`,
      ],
      retest_hint: {
        skill,
        cluster,
        instance,
        label: `复测 ${cluster}/${instance} (${skill})`,
      },
    },
  ]

  return {
    ok: true,
    planner: "llm",
    model: "demo/ops-llm-72b",
    explanation: `已结合控制面资产台账与巡检上下文解析请求「${message.slice(0, 60)}」，生成受控变更计划（演示模式内存执行，不触达外部网络）。`,
    plans,
  }
}

export async function demoControlPlaneAIExecute(
  plan: Pick<ControlPlaneAIPlan, "action" | "expected_revision" | "params">,
): Promise<ControlPlaneAIExecuteResponse> {
  await sleep(100)
  const cluster = String(plan.params.cluster || "prod-cn")
  const instance = String(plan.params.instance || "web-01")
  const prevRev = plan.expected_revision ?? 3
  return {
    ok: true,
    action: plan.action,
    summary: `已在演示控制面完成 ${plan.action} 变更并回读乐观锁版本（revision ${prevRev} → ${prevRev + 1}）`,
    previous_revision: prevRev,
    revision: prevRev + 1,
    verified: true,
    details: { ...plan.params },
    retest_hint: {
      skill: DEMO_HOST_OBSERVABILITY_SKILL,
      cluster,
      instance,
      label: `复测 ${cluster}/${instance}`,
    },
  }
}

export async function demoControlPlaneRetest(hint: ControlPlaneRetestHint): Promise<{ runId?: string }> {
  const res = (await demoMonitorEngineRequest("runs", {
    scope_mode: "targets",
    targets: [{ cluster: hint.cluster, instance: hint.instance }],
    skills: [hint.skill],
  })) as { run?: { id?: string } }
  return { runId: res.run?.id }
}
