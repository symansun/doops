"use client"

import { useEffect, useRef, useState } from "react"
import type { Session } from "@/lib/core/client"
import { fetchMonitorRunDetail, fetchRepositoryReports, type MonitorRunDetailData, type MonitorTargetRef, type RepositoryTask } from "@/lib/monitor/monitor-engine"
import type { CatalogRow } from "../assets/resource-catalog-panel"
import { Badge, Button, Modal, SegmentedControl, Select, StatusBanner } from "../ui"

export function repositoryItem(detail: MonitorRunDetailData, task: RepositoryTask, target: MonitorTargetRef) {
  const [item] = detail.items
  if (detail.run.id !== task.id || detail.items.length !== 1 || item.run_id !== task.id || item.cluster !== target.cluster || item.instance !== target.instance ||
      item.evidence?.repository_version !== task.version || item.evidence?.repository_branch !== task.branch) throw new Error("无法核对任务、仓库或分支")
  if (!["success", "warning", "critical"].includes(detail.run.status) || !item.evidence.delivery_sha256 || !item.artifact_markdown || !item.artifact_json) {
    throw new Error(item.reason || "本次报告不可用，请检查报告来源和授权范围")
  }
  return item
}

export function RepositoryDownloads({ session, task, target, skill, viewed }: {
  session: Session; task: RepositoryTask; target: MonitorTargetRef; skill: string
  viewed?: { batch: string; digest: unknown; invalidate: (message: string) => void }
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const active = useRef<AbortController | null>(null)
  useEffect(() => () => active.current?.abort(), [task])
  async function download(format: "md" | "json") {
    const controller = new AbortController()
    active.current = controller
    setBusy(true)
    setError("")
    try {
      const detail = await fetchMonitorRunDetail(session, task.id, controller.signal, task)
      if (controller.signal.aborted) return
      const item = repositoryItem(detail, task, target)
      const data = item.artifact_json as { source_run_id?: string }
      if (viewed && (item.evidence?.delivery_sha256 !== viewed.digest || data.source_run_id !== viewed.batch)) {
        throw new Error("报告与当前批次不一致，已停止下载，请重新打开报告。")
      }
      const body = format === "md" ? item.artifact_markdown! : JSON.stringify(item.artifact_json, null, 2)
      const link = document.createElement("a")
      link.href = URL.createObjectURL(new Blob([body], { type: format === "md" ? "text/markdown" : "application/json" }))
      link.download = `${skill}-${task.id}.${format}`
      link.click()
      URL.revokeObjectURL(link.href)
    } catch (failure) {
      if (controller.signal.aborted) return
      const message = failure instanceof Error ? failure.message : "下载失败"
      if (viewed) viewed.invalidate(message)
      else setError(message)
    } finally {
      setBusy(false)
    }
  }
  return <>
    {(["md", "json"] as const).map((format) => <Button key={format} variant="outline" disabled={busy} onClick={() => void download(format)}>下载 {format.toUpperCase()}</Button>)}
    {error && <StatusBanner tone="error">{error}</StatusBanner>}
  </>
}

type Report = Awaited<ReturnType<typeof fetchRepositoryReports>>["reports"][number]
type Observation = { vuln_id: string; plain_title: string; severity_badge: string; review_status: string; repo_and_loc: string; fix_action: string; 证据引用: string; 观察: string }

export function RepositoryReports({ session, row, onClose }: { session: Session; row: CatalogRow; onClose: () => void }) {
  const [reports, setReports] = useState<Report[]>()
  const [selected, setSelected] = useState<Report>()
  const [error, setError] = useState("")
  useEffect(() => {
    const controller = new AbortController()
    fetchRepositoryReports(session, row, row.id, controller.signal).then(({ reports }) => {
      if (controller.signal.aborted) return
      setReports(reports)
      setSelected(reports[0])
    }).catch((failure) => { if (!controller.signal.aborted) setError(failure.message) })
    return () => controller.abort()
  }, [session, row])
  return <Modal open title="扫描报告" size="xl" description={row.details.repo_path || row.name} onClose={onClose} bodyClassName="space-y-4 break-words">
    {error ? <StatusBanner tone="error">{error}</StatusBanner> : !reports ? <p role="status">正在读取已授权报告…</p> : !selected ?
      <p>暂无可查看的授权报告。未交付、失败或缺少来源时无法判断漏洞数量。</p> : <>
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="flex min-w-0 flex-col gap-1 text-sm">报告分支
            <Select className="w-full" aria-label="报告分支" value={selected.branch} onChange={(event) => setSelected(reports.find((report) => report.branch === event.target.value))}>
              {[...new Set(reports.map((report) => report.branch))].map((branch) => <option key={branch} value={branch}>{branch}</option>)}
            </Select>
          </label>
          <label className="flex min-w-0 flex-col gap-1 text-sm">报告时间与批次
            <Select className="w-full" aria-label="报告时间与批次" value={selected.id} onChange={(event) => setSelected(reports.find((report) => report.id === event.target.value))}>
              {reports.filter((report) => report.branch === selected.branch).map((report) => <option key={report.id} value={report.id}>{new Date(report.generated_at).toLocaleString()} · {report.batch}</option>)}
            </Select>
          </label>
        </div>
        <RepositoryReport key={selected.id} session={session} row={row} task={selected} invalidate={setError} />
      </>}
  </Modal>
}

function RepositoryReport({ session, row, task, invalidate }: { session: Session; row: CatalogRow; task: Report; invalidate: (message: string) => void }) {
  const [item, setItem] = useState<ReturnType<typeof repositoryItem>>()
  const [tab, setTab] = useState("overview")
  const [error, setError] = useState("")
  useEffect(() => {
    const controller = new AbortController()
    fetchMonitorRunDetail(session, task.id, controller.signal, task).then((detail) => {
      if (controller.signal.aborted) return
      const selected = repositoryItem(detail, task, row)
      const data = selected.artifact_json as { source_run_id: string; resources: unknown; scope: { repo: string; branch: string } }
      if (data.source_run_id !== task.batch || data.scope?.repo !== row.id || data.scope.branch !== task.branch || !Array.isArray(data.resources)) throw new Error("报告与所选仓库或批次不一致")
      setItem(selected)
    }).catch((failure) => { if (!controller.signal.aborted) setError(failure.message) })
    return () => controller.abort()
  }, [session, row, task])
  if (error) return <StatusBanner tone="error">{error}</StatusBanner>
  if (!item) return <p role="status">正在核对报告…</p>
  const data = item.artifact_json as { summary: string; resources: Observation[]; observed_count: number | null; scope: { producer: string }; status: string; commit: string }
  return <>
    <div className="flex flex-wrap items-center gap-2">
      <SegmentedControl ariaLabel="报告内容" options={[{ value: "overview", label: "报告概览" }, { value: "issues", label: "漏洞清单" }]} value={tab} onChange={setTab} />
      <RepositoryDownloads session={session} task={task} target={row} skill={item.strategy} viewed={{ batch: task.batch, digest: item.evidence?.delivery_sha256, invalidate }} />
    </div>
    <p className="text-sm">{data.summary}</p>
    {tab === "overview" ? <dl className="grid grid-cols-2 gap-3 text-sm">
      <div><dt className="text-muted-foreground">报告状态</dt><dd>{data.status === "critical" ? "严重" : data.status === "warning" ? "需关注" : "已核验"}</dd></div>
      <div><dt className="text-muted-foreground">本批次记录</dt><dd>{data.observed_count == null ? "覆盖不完整" : `${data.observed_count} 项`}</dd></div>
      <div><dt className="text-muted-foreground">报告来源</dt><dd className="break-all">{data.scope.producer}</dd></div>
      <div><dt className="text-muted-foreground">提交版本</dt><dd className="font-mono" title={data.commit}>{data.commit.slice(0, 12)}</dd></div>
    </dl> : <div className="divide-y">
      {!data.resources.length && <p>{data.observed_count === 0 ? "本批次未记录漏洞。" : "清单缺少完整覆盖，无法判断数量。"}</p>}
      {data.resources.map((issue) => <details key={issue.vuln_id} className="py-3 text-sm">
        <summary className="cursor-pointer space-x-2"><Badge variant="outline">{issue.severity_badge}</Badge><span>{issue.plain_title}</span><span>{issue.review_status}</span></summary>
        <div className="mt-2 space-y-1 break-all text-muted-foreground">
          <p>{issue.vuln_id} · {issue.观察} · {issue.repo_and_loc}</p>
          <p>证据引用 {issue.证据引用}</p><p>{issue.fix_action}</p>
        </div>
      </details>)}
    </div>}
  </>
}
