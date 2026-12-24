import { assetGet, assetPost } from "../assets/assets.ts"
import type { Session } from "../core/client.ts"
import { fetchVulnerabilityCMDBCatalog } from "./asset-context.ts"
import {
  buildVulnerabilityFingerprint,
  extractVulnerabilityEndpointPath,
  inferVulnerabilityAssetKind,
  normalizeVulnSeverity,
  normalizeVulnSource,
  normalizeVulnStatus,
  parseCatalogVulnerabilityRow,
  trimCatalogAttrBytes,
  type RawCatalogVulnerabilityRow,
  type VulnerabilityDraftInput,
  type VulnerabilityRecord,
  type VulnerabilityTimelineEntry,
} from "./vulnerabilities-core.ts"

export { fetchVulnerabilityCMDBCatalog }
export * from "./vulnerabilities-core.ts"

export async function fetchVulnerabilities(_session: Session): Promise<VulnerabilityRecord[]> {
  const data = await assetGet<{ records?: RawCatalogVulnerabilityRow[] }>(
    "catalog",
    new URLSearchParams({ kind: "vulnerability" }),
  )
  const rows = Array.isArray(data.records) ? data.records : []
  return rows.map(parseCatalogVulnerabilityRow)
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
  const title = trimCatalogAttrBytes(draft.title || "未命名漏洞", 195)
  const severity = normalizeVulnSeverity(draft.severity ?? opts?.existing?.severity)
  const status = normalizeVulnStatus(draft.status ?? opts?.existing?.status)
  const sourceType = normalizeVulnSource(draft.source_type ?? opts?.existing?.source_type)
  const assetName = trimCatalogAttrBytes(draft.asset_name ?? opts?.existing?.asset_name ?? "", 240)
  const summaryText = trimCatalogAttrBytes(draft.summary ?? opts?.existing?.summary ?? "", 1600, { allowNewline: true })
  const endpointPath = trimCatalogAttrBytes(
    extractVulnerabilityEndpointPath({
      endpoint_path: draft.endpoint_path ?? opts?.existing?.endpoint_path,
      asset_name: assetName,
      summary: summaryText,
    }),
    240,
  )
  const rawKind = draft.asset_kind ?? opts?.existing?.asset_kind
  const assetKind = trimCatalogAttrBytes(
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
  const cveId = trimCatalogAttrBytes(draft.cve_id ?? opts?.existing?.cve_id ?? "", 120)
  const owner = trimCatalogAttrBytes(draft.owner ?? opts?.existing?.owner ?? "", 120)
  const dueDate = trimCatalogAttrBytes(draft.due_date ?? opts?.existing?.due_date ?? "", 32)
  const fingerprint =
    opts?.existing?.fingerprint ||
    buildVulnerabilityFingerprint({ title, cve_id: cveId, asset_name: assetName, endpoint_path: endpointPath })

  const prevTimeline = (opts?.existing?.timeline ?? []).slice(-10).map((entry) => ({
    at: trimCatalogAttrBytes(entry.at || now, 64),
    actor: trimCatalogAttrBytes(entry.actor || "admin", 64),
    action: trimCatalogAttrBytes(entry.action || "updated", 64),
    ...(entry.note ? { note: trimCatalogAttrBytes(entry.note, 240) } : {}),
  }))
  const nextTimeline: VulnerabilityTimelineEntry[] = [
    ...prevTimeline,
    {
      at: now,
      actor: trimCatalogAttrBytes(opts?.actor || session.username || "admin", 64),
      action: trimCatalogAttrBytes(opts?.action || (opts?.existing ? "updated" : "created"), 64),
      ...(opts?.note ? { note: trimCatalogAttrBytes(opts.note, 240) } : {}),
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
      business_system: trimCatalogAttrBytes(draft.business_system ?? opts?.existing?.business_system ?? "", 240),
      business_system_id: trimCatalogAttrBytes(draft.business_system_id ?? opts?.existing?.business_system_id ?? "", 120),
      endpoint_path: endpointPath,
      machine_id: trimCatalogAttrBytes(draft.machine_id ?? opts?.existing?.machine_id ?? "", 120),
      machine_name: trimCatalogAttrBytes(draft.machine_name ?? opts?.existing?.machine_name ?? "", 200),
      summary: summaryText,
      remediation: trimCatalogAttrBytes(draft.remediation ?? opts?.existing?.remediation ?? "", 1600, { allowNewline: true }),
      source_report: trimCatalogAttrBytes(draft.source_report ?? opts?.existing?.source_report ?? "", 240),
      workspace_path: trimCatalogAttrBytes(draft.workspace_path ?? opts?.existing?.workspace_path ?? "", 512),
      import_session_id: trimCatalogAttrBytes(draft.import_session_id ?? opts?.existing?.import_session_id ?? "", 120),
      verified_run_id: trimCatalogAttrBytes(draft.verified_run_id ?? opts?.existing?.verified_run_id ?? "", 120),
      waive_reason: trimCatalogAttrBytes(draft.waive_reason ?? opts?.existing?.waive_reason ?? "", 512, { allowNewline: true }),
      first_seen_at: opts?.existing?.first_seen_at || now,
      updated_at: now,
      timeline: nextTimeline,
    },
  }

  const data = await assetPost<{ id?: string; record?: { id?: string } }>("catalog", payload)
  return {
    id: data.id || data.record?.id || opts?.existing?.id || "",
    mode: opts?.existing ? "updated" : "created",
  }
}

export async function deleteVulnerability(_session: Session, record: VulnerabilityRecord): Promise<void> {
  await assetPost("catalog", {
    op: "delete",
    id: record.id,
    revision: record.revision,
    kind: "vulnerability",
  })
}
