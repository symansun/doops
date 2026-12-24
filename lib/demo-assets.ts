"use client"

import type { AssetEndpoint } from "./assets.ts"
import {
  buildDemoCoverage,
  buildDemoTopology,
  buildTargetManifestResponse,
  type DemoCatalogRecord,
  demoCatalogRows,
  demoClusterProfiles,
  demoClusters,
  type DemoMachine,
  demoMachines,
  demoNodeLinks,
  type DemoSystem,
  demoSystems,
  type DemoWebsite,
  ensureTargetManifest,
} from "./demo/assets-fixtures.ts"
import { demoAssetMonitorRead, demoAssetMonitorWrite } from "./demo/platform-monitor.ts"

const isoAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

export async function demoAssetRequest(
  kind: AssetEndpoint,
  body?: Record<string, unknown>,
  query?: URLSearchParams,
): Promise<unknown> {
  await new Promise((r) => setTimeout(r, 45))
  switch (kind) {
    case "machines": {
      const b = body as Record<string, unknown> | undefined
      const ids = Array.isArray(b?.asset_ids) ? (b?.asset_ids as unknown[]).map(String) : []
      if (b?.action === "verify_ssh") {
        const results = ids.map((id) => {
          const found = demoMachines.find((m) => m.asset_id === id)
          const ok = Boolean(found?.ssh_credential?.credential_id)
          return {
            asset_id: id,
            name: found?.name || id,
            ok,
            latency_ms: ok ? 18 : 0,
            banner: ok ? "SSH-2.0-OpenSSH_9.6" : "",
            error: ok ? "" : "尚未绑定受管 SSH 凭据",
          }
        })
        const okCount = results.filter((r) => r.ok).length
        return { total: results.length, ok: okCount, failed: results.length - okCount, results }
      }
      if (b?.action === "bind_credential") {
        const credId = String(b.credential_id || "cred_demo_ssh_prod")
        const credName = credId === "cred_demo_ssh_prod" ? "ssh-prod-ops" : credId
        const sshPort = Number(b.ssh_port || 22)
        const username = String(b.username || "ops")
        let bound = 0
        for (const m of demoMachines) {
          if (ids.includes(m.asset_id)) {
            m.ssh_credential = {
              credential_id: credId,
              credential_name: credName,
              credential_state: "active",
              username,
              ssh_port: sshPort,
            }
            if (b.cluster) m.cluster = String(b.cluster)
            if (b.instance) m.instance = String(b.instance)
            m.revision += 1
            bound += 1
          }
        }
        return {
          bound,
          credential: credName,
          ssh_port: sshPort,
          active_version: true,
          grant_ready: true,
        }
      }
      if (b?.action === "unbind_credential") {
        let unbound = 0
        for (const m of demoMachines) {
          if (ids.includes(m.asset_id) && m.ssh_credential) {
            m.ssh_credential = null
            m.revision += 1
            unbound += 1
          }
        }
        return { unbound }
      }
      if (b?.action === "set_lifecycle") {
        const active = b.lifecycle_state !== "inactive"
        let updated = 0
        let unchanged = 0
        for (const m of demoMachines) {
          if (ids.includes(m.asset_id)) {
            if ((m.active !== false) === active) unchanged += 1
            else {
              m.active = active
              m.revision += 1
              updated += 1
            }
          }
        }
        return { updated, unchanged }
      }
      if (b?.action === "set_tags") {
        const addTags = Array.isArray(b.add_tags) ? (b.add_tags as unknown[]).map(String) : []
        const removeSet = new Set(Array.isArray(b.remove_tags) ? (b.remove_tags as unknown[]).map(String) : [])
        let updated = 0
        let unchanged = 0
        for (const m of demoMachines) {
          if (ids.includes(m.asset_id)) {
            const next = Array.from(new Set([...m.tags.filter((t) => !removeSet.has(t)), ...addTags]))
            if (next.length === m.tags.length && next.every((t, idx) => t === m.tags[idx])) unchanged += 1
            else {
              m.tags = next
              m.revision += 1
              updated += 1
            }
          }
        }
        return { updated, unchanged }
      }
      if (b?.action === "delete" && ids.length > 0) {
        let deleted = 0
        for (const id of ids) {
          const idx = demoMachines.findIndex((m) => m.asset_id === id)
          if (idx >= 0) {
            demoMachines.splice(idx, 1)
            deleted += 1
          }
        }
        return { deleted, asset_ids: ids }
      }
      if (b?.action === "create" && b.machine && typeof b.machine === "object") {
        const m = b.machine as Partial<DemoMachine>
        const created: DemoMachine = {
          asset_id: String(m.asset_id || `vm-demo-${Date.now()}`),
          name: String(m.name || "新建演示主机"),
          kind: m.kind === "physical" ? "physical" : "vm",
          address: String(m.address || "10.0.9.99"),
          os: m.os ? String(m.os) : "Ubuntu 24.04.1 LTS",
          environment: m.environment ? String(m.environment) : "生产",
          owner: m.owner ? String(m.owner) : "张敏",
          active: m.active !== false,
          cpu_count: Number(m.cpu_count || 8),
          memory_gib: Number(m.memory_gib || 16),
          disk_gib: Number(m.disk_gib || 100),
          cluster: m.cluster ? String(m.cluster) : undefined,
          instance: m.instance ? String(m.instance) : undefined,
          target_status: "online",
          created_at: m.created_at ? String(m.created_at) : new Date().toISOString(),
          tags: Array.isArray(m.tags) ? m.tags.map(String) : ["env=demo"],
          revision: 1,
        }
        demoMachines.push(created)
        return { machine: created }
      }
      if (b?.action === "update" && b.machine && typeof b.machine === "object") {
        const m = b.machine as Partial<DemoMachine>
        const idx = demoMachines.findIndex((x) => x.asset_id === m.asset_id)
        if (idx >= 0) {
          demoMachines[idx] = {
            ...demoMachines[idx],
            ...m,
            tags: Array.isArray(m.tags) ? m.tags.map(String) : demoMachines[idx].tags,
            created_at: m.created_at ? String(m.created_at) : demoMachines[idx].created_at,
            revision: demoMachines[idx].revision + 1,
          }
          return { machine: demoMachines[idx] }
        }
      }
      return {
        machines: demoMachines.map((m) => ({
          ...m,
          created_at: m.created_at || "2026-01-15T00:00:00Z",
          tags: [...m.tags],
          ssh_credential: m.ssh_credential ? { ...m.ssh_credential } : null,
        })),
      }
    }
    case "clusters":
      return { clusters: demoClusters }
    case "cluster-profiles":
      return { profiles: demoClusterProfiles }
    case "node-links":
      return { links: demoNodeLinks }
    case "systems": {
      const b = body as Record<string, unknown> | undefined
      const isUserRole =
        typeof window !== "undefined" &&
        new URLSearchParams(window.location.search).get("role") === "user"
      if (b?.action) {
        if (isUserRole) {
          throw new Error("仅平台管理员可编辑或删除业务系统")
        }
        if (b.action === "delete") {
          const assetId = String(b.asset_id || "")
          const idx = demoSystems.findIndex((s) => s.asset_id === assetId)
          if (idx < 0) throw new Error("未找到对应业务系统")
          demoSystems.splice(idx, 1)
          return { asset_id: assetId, deleted: true }
        }
        if (b.action === "set_lifecycle" && Array.isArray(b.asset_ids)) {
          const active = b.lifecycle_state !== "inactive"
          let updated = 0
          let unchanged = 0
          for (const id of (b.asset_ids as unknown[]).map(String)) {
            const found = demoSystems.find((s) => s.asset_id === id)
            if (found) {
              if (found.active === active) unchanged += 1
              else {
                found.active = active
                found.revision += 1
                updated += 1
              }
            }
          }
          return { updated, unchanged }
        }
        const sysInput = (b.system ?? {}) as Partial<DemoSystem>
        const nextWebsites: DemoWebsite[] = Array.isArray(sysInput.websites)
          ? sysInput.websites.map((w) => ({
              name: String(w.name || ""),
              environment: w.environment ? String(w.environment) : "",
              scheme: w.scheme === "http" ? "http" : "https",
              domain: String(w.domain || ""),
              path: String(w.path || "/"),
              cluster: w.cluster ? String(w.cluster) : "",
              instance: w.instance ? String(w.instance) : "",
            }))
          : []
        const nextDeployments = Array.isArray(sysInput.deployments)
          ? sysInput.deployments.map((d) => ({
              cluster: String(d.cluster || ""),
              instance: String(d.instance || ""),
              namespace: String(d.namespace || ""),
              application: String(d.application || ""),
              database: String(d.database || ""),
              verified_at: isoAgo(0),
            }))
          : []
        if (b.action === "create") {
          const created: DemoSystem = {
            asset_id: String(sysInput.asset_id || `sys-demo-${Date.now()}`),
            name: String(sysInput.name || "新建业务系统"),
            owner: String(sysInput.owner || "演示负责人"),
            active: sysInput.active !== false,
            revision: 1,
            deployments: nextDeployments,
            websites: nextWebsites,
          }
          demoSystems.push(created)
          return { asset_id: created.asset_id, revision: created.revision }
        }
        if (b.action === "update") {
          const idx = demoSystems.findIndex((s) => s.asset_id === sysInput.asset_id)
          if (idx >= 0) {
            demoSystems[idx] = {
              ...demoSystems[idx],
              name: String(sysInput.name ?? demoSystems[idx].name),
              owner: String(sysInput.owner ?? demoSystems[idx].owner),
              active: sysInput.active ?? demoSystems[idx].active,
              deployments: nextDeployments,
              websites: nextWebsites,
              revision: demoSystems[idx].revision + 1,
            }
            return { asset_id: demoSystems[idx].asset_id, revision: demoSystems[idx].revision }
          }
        }
      }
      if (isUserRole) {
        const permitted = (cluster?: string, instance?: string) =>
          Boolean(cluster && instance && !(cluster === "staging" && instance === "db-01"))
        return {
          systems: demoSystems
            .map((s) => ({
              ...s,
              deployments: s.deployments.filter((d) => permitted(d.cluster, d.instance)),
              websites: s.websites.filter((w) => permitted(w.cluster, w.instance)),
            }))
            .filter((s) => s.deployments.length > 0 || s.websites.length > 0),
        }
      }
      return { systems: demoSystems }
    }
    case "dashboard":
      return {
        machines: demoMachines.length,
        systems: demoSystems.filter((s) => s.active).length,
        websites: demoSystems
          .filter((s) => s.active)
          .reduce((sum, s) => sum + s.websites.length, 0),
        clusters: demoClusters.map((c) => ({
          asset_id: c.asset_id,
          name: c.name,
          sources: 1,
          online: 1,
          namespaces: c.namespaces.length,
          machines: demoMachines.filter((m) => m.cluster === c.cluster && m.instance === c.instance).length,
          systems: demoSystems.filter((s) => s.active && s.deployments.some((d) => d.cluster === c.cluster && d.instance === c.instance)).length,
          verified_at: c.verified_at,
        })),
        unassigned: demoMachines.filter((m) => !m.cluster).map((m) => ({ asset_id: m.asset_id, name: m.name })),
      }
    case "topology":
      return buildDemoTopology()
    case "coverage":
      return buildDemoCoverage(query)
    case "catalog": {
      const b = body as Record<string, unknown> | undefined
      const reqKind = String((b?.kind ?? query?.get("kind")) || "")
      if (reqKind === "website") {
        throw new Error("catalog_website_retired: 网站资产已并入业务系统，请前往业务系统管理")
      }
      if (b?.op === "create") {
        const created: DemoCatalogRecord = {
          id: String(b.id || `cat-demo-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`),
          kind: String(b.kind || "database"),
          name: String(b.name || "新建资产"),
          environment: String(b.environment || ""),
          cluster: String(b.cluster || ""),
          instance: String(b.instance || ""),
          details:
            b.details && typeof b.details === "object"
              ? { ...(b.details as Record<string, string>) }
              : {},
          ...(b.attributes && typeof b.attributes === "object"
            ? { attributes: { ...(b.attributes as Record<string, unknown>) } }
            : {}),
          revision: 1,
        }
        demoCatalogRows.push(created)
        return { id: created.id, revision: created.revision, record: created }
      }
      if (b?.op === "update" && b.id) {
        const idx = demoCatalogRows.findIndex((r) => r.id === String(b.id))
        if (idx >= 0) {
          demoCatalogRows[idx] = {
            ...demoCatalogRows[idx],
            name: String(b.name ?? demoCatalogRows[idx].name),
            environment: String(b.environment ?? demoCatalogRows[idx].environment),
            cluster: String(b.cluster ?? demoCatalogRows[idx].cluster),
            instance: String(b.instance ?? demoCatalogRows[idx].instance),
            details:
              b.details && typeof b.details === "object"
                ? { ...(b.details as Record<string, string>) }
                : demoCatalogRows[idx].details,
            attributes:
              b.attributes && typeof b.attributes === "object"
                ? {
                    ...(demoCatalogRows[idx].attributes ?? {}),
                    ...(b.attributes as Record<string, unknown>),
                  }
                : demoCatalogRows[idx].attributes,
            revision: demoCatalogRows[idx].revision + 1,
          }
          return {
            id: demoCatalogRows[idx].id,
            revision: demoCatalogRows[idx].revision,
            record: demoCatalogRows[idx],
          }
        }
      }
      if (b?.op === "delete" && b.id) {
        const idx = demoCatalogRows.findIndex((r) => r.id === String(b.id))
        if (idx >= 0) demoCatalogRows.splice(idx, 1)
        return { ok: true }
      }
      const k = query?.get("kind") || ""
      return {
        records: demoCatalogRows
          .filter((r) => !k || r.kind === k)
          .map((r) => ({
            ...r,
            details: { ...r.details },
            ...(r.attributes ? { attributes: { ...r.attributes } } : {}),
          })),
      }
    }
    case "target-manifest": {
      const b = body as Record<string, unknown> | undefined
      const cluster = String(b?.cluster ?? query?.get("cluster") ?? "prod-cn")
      const instance = String(b?.instance ?? query?.get("instance") ?? "web-01")
      const state = ensureTargetManifest(cluster, instance)
      if (b?.action === "refresh") {
        state.revision += 1
        state.applied_revision = state.revision
        state.last_observed_at = new Date().toISOString()
      } else if (b?.action === "register" && typeof b.ref === "string") {
        const targetRes = state.resources.find((r) => r.ref === b.ref)
        if (targetRes) {
          targetRes.state = "verified"
          targetRes.source = ["declared", "observed"]
          targetRes.can_register = false
          targetRes.reason = undefined
          targetRes.observed_at = new Date().toISOString()
          state.revision += 1
          state.applied_revision = state.revision
          state.last_observed_at = targetRes.observed_at
        }
      }
      return buildTargetManifestResponse(cluster, instance)
    }
    case "monitor": {
      if (body && Object.keys(body).length > 0) {
        return demoAssetMonitorWrite(body)
      }
      return demoAssetMonitorRead(query?.toString() ?? "")
    }
    case "workspace": {
      const view = query?.get("view") || ""
      if (view === "directory" || view === "targets") {
        return {
          targets: [
            { cluster: "prod-cn", instance: "web-01" },
            { cluster: "prod-cn", instance: "web-02" },
            { cluster: "staging", instance: "db-01" },
          ],
        }
      }
      const cluster = query?.get("cluster") || ""
      const instance = query?.get("instance") || ""
      const rows = [
        ...demoMachines
          .filter((m) => (!cluster || m.cluster === cluster) && (!instance || m.instance === instance))
          .map((m) => ({ kind: "machine" as const, asset_id: m.asset_id, name: m.name, address: m.address, linked: true, assigned: true })),
        ...demoClusters
          .filter((c) => (!cluster || c.cluster === cluster) && (!instance || c.instance === instance))
          .map((c) => ({ kind: "cluster" as const, asset_id: c.asset_id, name: c.name, address: `${c.cluster}/${c.instance}`, linked: true, assigned: true })),
        ...demoSystems
          .filter((s) => s.deployments.some((d) => (!cluster || d.cluster === cluster) && (!instance || d.instance === instance)))
          .map((s) => ({ kind: "system" as const, asset_id: s.asset_id, name: s.name, address: s.owner, linked: true, assigned: true })),
      ]
      return { assets: rows }
    }
    case "images": {
      const b = body as Record<string, unknown> | undefined
      const demoImageRepos = [
        {
          id: "imgp_demo_portal",
          cluster: "prod-cn",
          instance: "web-02",
          registry_id: "imgr_demo_harbor",
          registry: "harbor.acme.example",
          project: "apps",
          repository: "apps/cloud-portal",
          image_name: "cloud-portal",
          project_public: true,
          source_kind: "harbor",
          latest_tag: "2.4.1",
          latest_digest: "sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01",
          latest_pushed_at: isoAgo(120),
          tag_count: 3,
          artifact_count: 3,
          pull_count: 428,
          total_size_bytes: 184 * 1024 * 1024,
          running_count: 1,
          vuln_critical: 0,
          vuln_high: 1,
          vuln_medium: 4,
          vuln_low: 9,
          vuln_status: "scanned",
          tags: [
            { name: "2.4.1", digest: "sha256:88a1c390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab01", size_bytes: 64 * 1024 * 1024, pushed_at: isoAgo(120), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 1, vuln_medium: 4, vuln_low: 9, scan_status: "scanned" },
            { name: "2.4.0", digest: "sha256:77b2d190f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab02", size_bytes: 62 * 1024 * 1024, pushed_at: isoAgo(1440), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 2, vuln_medium: 5, vuln_low: 11, scan_status: "scanned" },
            { name: "2.3.9", digest: "sha256:66c3e290f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab03", size_bytes: 58 * 1024 * 1024, pushed_at: isoAgo(4320), arch: "amd64", os: "linux", vuln_critical: 1, vuln_high: 4, vuln_medium: 7, vuln_low: 14, scan_status: "scanned" },
          ],
          workloads: [{ namespace: "apps", kind: "Deployment", name: "cloud-portal", tag: "2.4.1" }],
          first_seen_at: isoAgo(10080),
          last_seen_at: isoAgo(15),
          stale: false,
          updated_at: isoAgo(15),
        },
        {
          id: "imgp_demo_sso",
          cluster: "prod-cn",
          instance: "web-02",
          registry_id: "imgr_demo_harbor",
          registry: "harbor.acme.example",
          project: "auth",
          repository: "auth/sso-gateway",
          image_name: "sso-gateway",
          project_public: false,
          source_kind: "harbor",
          latest_tag: "1.9.0",
          latest_digest: "sha256:99d4f390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab04",
          latest_pushed_at: isoAgo(360),
          tag_count: 2,
          artifact_count: 2,
          pull_count: 312,
          total_size_bytes: 96 * 1024 * 1024,
          running_count: 1,
          vuln_critical: 0,
          vuln_high: 0,
          vuln_medium: 2,
          vuln_low: 5,
          vuln_status: "scanned",
          tags: [
            { name: "1.9.0", digest: "sha256:99d4f390f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab04", size_bytes: 49 * 1024 * 1024, pushed_at: isoAgo(360), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 0, vuln_medium: 2, vuln_low: 5, scan_status: "scanned" },
            { name: "1.8.8", digest: "sha256:55e5a490f2b0d4816c3e2b6b0f1b908b22c4a3d10c7e9821f30d62a51209ab05", size_bytes: 47 * 1024 * 1024, pushed_at: isoAgo(2880), arch: "amd64", os: "linux", vuln_critical: 0, vuln_high: 0, vuln_medium: 3, vuln_low: 6, scan_status: "scanned" },
          ],
          workloads: [{ namespace: "auth", kind: "Deployment", name: "sso-gateway", tag: "1.8.8" }],
          first_seen_at: isoAgo(10080),
          last_seen_at: isoAgo(15),
          stale: false,
          updated_at: isoAgo(15),
        },
      ]
      const repoId = query?.get("repo_id")
      if (repoId) {
        const found = demoImageRepos.find((r) => r.id === repoId) ?? demoImageRepos[0]
        return { repository: found }
      }
      if (b?.action === "scan") {
        return {
          run: { id: "run_demo_img", status: "pass", summary: "演示模式：同步 1 个 Harbor 源、2 个镜像仓库" },
          synced_registries: 1,
          synced_repositories: 2,
        }
      }
      if (b?.action) return { ok: true }
      return {
        registries: [
          {
            id: "imgr_demo_harbor",
            cluster: "prod-cn",
            instance: "web-02",
            registry: "harbor.acme.example",
            name: "企业内网 Harbor (harbor.acme.example)",
            endpoint_url: "http://harbor-core.harbor-system.svc",
            provider: "harbor",
            harbor_version: "v2.11.1",
            credential_name: "registry-production",
            tls_insecure: true,
            auto_discovered: true,
            enabled: true,
            scan_status: "ok",
            last_scanned_at: isoAgo(15),
            last_scan_run_id: "run_demo_img",
            last_scan_error: "",
            project_count: 2,
            repository_count: 2,
            tag_count: 5,
            created_by: "system",
            created_at: isoAgo(10080),
            updated_at: isoAgo(15),
            revision: 1,
          },
        ],
        projects: [
          { cluster: "prod-cn", instance: "web-02", registry: "harbor.acme.example", project: "apps", public: true, source_kind: "harbor", repository_count: 1, tag_count: 3, running_count: 1, vuln_critical: 0, vuln_high: 1, latest_pushed_at: isoAgo(120) },
          { cluster: "prod-cn", instance: "web-02", registry: "harbor.acme.example", project: "auth", public: false, source_kind: "harbor", repository_count: 1, tag_count: 2, running_count: 1, vuln_critical: 0, vuln_high: 0, latest_pushed_at: isoAgo(360) },
        ],
        repositories: demoImageRepos.map(({ tags: _t, workloads: _w, ...rest }) => rest),
        summary: {
          registries_total: 1,
          projects_total: 2,
          repositories_total: 2,
          tags_total: 5,
          running_repos_total: 2,
          vuln_critical_total: 0,
          vuln_high_total: 1,
          stale_repos_total: 0,
          total_size_bytes: 280 * 1024 * 1024,
        },
        schedules: [
          {
            id: "sched_demo_harbor",
            name: "Harbor 镜像台账自动扫描",
            enabled: true,
            scope_mode: "all_online",
            skills: ["image-registry-discovery"],
            interval_seconds: 21600,
            last_run_at_ms: Date.now() - 15 * 60_000,
            last_run_status: "pass",
            last_run_summary: "同步 1 个 Harbor 源、2 个镜像仓库",
          },
        ],
      }
    }
    default:
      return {}
  }
}
