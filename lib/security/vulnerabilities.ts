import { apiRequest } from "@/lib/api-client"
import type { Session } from "@/lib/client"
import { fetchVulnerabilityCMDBCatalog } from "./asset-context"
import {
  buildVulnerabilityFingerprint,
  extractVulnerabilityEndpointPath,
  inferVulnerabilityAssetKind,
  normalizeVulnSeverity,
  normalizeVulnSource,
  normalizeVulnStatus,
  parseCatalogVulnerabilityRow,
  type RawCatalogVulnerabilityRow,
  type VulnerabilityDraftInput,
  type VulnerabilityRecord,
  type VulnerabilityTimelineEntry,
} from "./vulnerabilities-core"

export { fetchVulnerabilityCMDBCatalog }
export * from "./vulnerabilities-core"

export async function fetchVulnerabilities(_session: Session): Promise<VulnerabilityRecord[]> {
  const data = await apiRequest<{ records?: RawCatalogVulnerabilityRow[] }>(
    "/api/assets/catalog?kind=vulnerability",
    { method: "GET", fallbackError: "加载漏洞台账失败" },
  )
  const rows = Array.isArray(data.records) ? data.records : []
  return rows.map(parseCatalogVulnerabilityRow)
}

function trimAttr(v: string, max: number): string {
  const s = v.trim()
  return s.length > max ? `${s.slice(0, max - 1)}…` : s
}

export async function upsertVulnerability(
  session: Session,
  draft: VulnerabilityDraftInput,
  opts?: {
    existing?: VulnerabilityRecord
    actor?: string
    action?: string
    note?: string
  },
): Promise<{ id: string; mode: "created" | "updated" }> {
  const now = new Date().toISOString()
  const title = trimAttr(draft.title || "未命名漏洞", 190)
  const severity = normalizeVulnSeverity(draft.severity ?? opts?.existing?.severity)
  const status = normalizeVulnStatus(draft.status ?? opts?.existing?.status)
  const sourceType = normalizeVulnSource(draft.source_type ?? opts?.existing?.source_type)
  const assetName = trimAttr(draft.asset_name ?? opts?.existing?.asset_name ?? "", 200)
  const summaryText = trimAttr(draft.summary ?? opts?.existing?.summary ?? "", 1200)
  const endpointPath = trimAttr(
    extractVulnerabilityEndpointPath({
      endpoint_path: draft.endpoint_path ?? opts?.existing?.endpoint_path,
      asset_name: assetName,
      summary: summaryText,
    }),
    200,
  )
  const rawKind = draft.asset_kind ?? opts?.existing?.asset_kind
  const assetKind = trimAttr(
    rawKind && rawKind !== "other"
      ? rawKind
      : inferVulnerabilityAssetKind({
          asset_kind: rawKind,
          asset_name: assetName,
          title,
          summary: summaryText,
          source_report: draft.source_report ?? opts?.existing?.source_report,
        }),
    40,
  )
  const cveId = trimAttr(draft.cve_id ?? opts?.existing?.cve_id ?? "", 80)
  const owner = trimAttr(draft.owner ?? opts?.existing?.owner ?? "", 60)
  const dueDate = trimAttr(draft.due_date ?? opts?.existing?.due_date ?? "", 20)
  const fingerprint =
    opts?.existing?.fingerprint ||
    buildVulnerabilityFingerprint({ title, cve_id: cveId, asset_name: assetName, endpoint_path: endpointPath })

  const prevTimeline = opts?.existing?.timeline ?? []
  const nextTimeline: VulnerabilityTimelineEntry[] = [
    ...prevTimeline.slice(-14),
    {
      at: now,
      actor: opts?.actor || session.username || "admin",
      action: opts?.action || (opts?.existing ? "updated" : "created"),
      ...(opts?.note ? { note: trimAttr(opts.note, 200) } : {}),
    },
  ]

  const payload = {
    op: opts?.existing ? "update" : "create",
    ...(opts?.existing ? { id: opts.existing.id, revision: opts.existing.revision } : {}),
    kind: "vulnerability",
    name: title,
    environment: "",
    cluster: draft.cluster ?? opts?.existing?.cluster ?? "",
    instance: draft.instance ?? opts?.existing?.instance ?? "",
    details: {
      fingerprint,
      severity,
      status,
      asset_name: assetName,
      asset_kind: assetKind,
      source_type: sourceType,
      cve_id: cveId,
      owner,
      due_date: dueDate,
    },
    attributes: {
      business_system: trimAttr(draft.business_system ?? opts?.existing?.business_system ?? "", 100),
      business_system_id: trimAttr(draft.business_system_id ?? opts?.existing?.business_system_id ?? "", 100),
      endpoint_path: endpointPath,
      machine_id: trimAttr(draft.machine_id ?? opts?.existing?.machine_id ?? "", 100),
      machine_name: trimAttr(draft.machine_name ?? opts?.existing?.machine_name ?? "", 120),
      summary: summaryText,
      remediation: trimAttr(draft.remediation ?? opts?.existing?.remediation ?? "", 1200),
      source_report: trimAttr(draft.source_report ?? opts?.existing?.source_report ?? "", 160),
      workspace_path: trimAttr(draft.workspace_path ?? opts?.existing?.workspace_path ?? "", 220),
      import_session_id: trimAttr(draft.import_session_id ?? opts?.existing?.import_session_id ?? "", 80),
      verified_run_id: trimAttr(draft.verified_run_id ?? opts?.existing?.verified_run_id ?? "", 80),
      waive_reason: trimAttr(draft.waive_reason ?? opts?.existing?.waive_reason ?? "", 300),
      first_seen_at: opts?.existing?.first_seen_at || now,
      updated_at: now,
      timeline: nextTimeline,
    },
  }

  const data = await apiRequest<{ id?: string }>("/api/assets/catalog", {
    method: "POST",
    body: payload,
    fallbackError: "保存漏洞记录失败",
  })
  return { id: data.id || opts?.existing?.id || "", mode: opts?.existing ? "updated" : "created" }
}

export async function deleteVulnerability(_session: Session, record: VulnerabilityRecord): Promise<void> {
  await apiRequest("/api/assets/catalog", {
    method: "POST",
    body: {
      op: "delete",
      id: record.id,
      revision: record.revision,
      kind: "vulnerability",
    },
    fallbackError: "删除漏洞记录失败",
  })
}
