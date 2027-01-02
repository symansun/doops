"use client"

import { useEffect, useRef, useState } from "react"
import { Badge, Button, Card, CardContent, Select, StatusBanner } from "@/components/ui"
import { assetGet } from "@/lib/assets/assets"
import type { Session, Target } from "@/lib/core/client"
import { consoleScopeKey } from "@/lib/console/console-persistence"
import { fetchMonitorRunDetail, fetchRepositoryBranches, triggerMonitorRun, type MonitorRunItemRecord, type RepositoryTask } from "@/lib/monitor/monitor-engine"
import type { SkillPluginInput } from "@/lib/plugins/types"
import { RepositoryDownloads, repositoryItem } from "./repository-reports"

interface Repository {
  id: string
  cluster: string
  instance: string
  details: Record<string, string>
}

export function RepositoryVersionInput({ session, target, skill, input, onItems }: {
  session: Session
  target?: Target
  skill: string
  input: SkillPluginInput
  onItems: (items: MonitorRunItemRecord[]) => void
}) {
  const key = `branch-task:${consoleScopeKey(session)}:${skill}`
  const [repositories, setRepositories] = useState<Repository[]>()
  const [repository, setRepository] = useState("")
  const [branches, setBranches] = useState<string[]>()
  const [branch, setBranch] = useState("")
  const [reload, setReload] = useState(0)
  const [task, setTask] = useState<RepositoryTask>()
  const [viewed, setViewed] = useState<{ batch: string; digest: unknown }>()
  const [status, setStatus] = useState("")
  const [error, setError] = useState("")
  const [sourceError, setSourceError] = useState("")
  const pending = useRef(false)
  const busy = ["提交中", "已受理", "执行中"].includes(status)

  useEffect(() => {
    let live = true
    onItems([])
    if (!target) {
      sessionStorage.removeItem(key)
      return
    }
    assetGet<{ records: Repository[] }>("catalog", new URLSearchParams({ kind: "repository" })).then(({ records }) => {
      if (!live) return
      const rows = records.filter((row) => row.cluster === target.cluster && row.instance === target.instance && row.details.provider === "CNB")
      setRepositories(rows)
      const saved = sessionStorage.getItem(key)
      if (!saved) return
      const current = JSON.parse(saved) as RepositoryTask
      const matched = rows.find((row) => current.version?.startsWith(`${row.id}@`))
      if (matched && current.branch && current.id) {
        restoredBranch.current = current.branch
        setRepository(matched.id)
        setTask(current)
        setStatus("执行中")
      } else sessionStorage.removeItem(key)
    }).catch((failure) => {
      if (live) {
        setRepositories([])
        setError(failure.message)
      }
    })
    return () => { live = false; pending.current = false }
  }, [key, onItems, target?.cluster, target?.instance])

  const restoredBranch = useRef("")
  useEffect(() => {
    if (!target || !repository) return
    const controller = new AbortController()
    fetchRepositoryBranches(session, target, repository, controller.signal).then((source) => {
      if (controller.signal.aborted) return
      setBranches(source.branches)
      setBranch(restoredBranch.current && !source.branches.includes(restoredBranch.current) ? "" : restoredBranch.current || source.default_branch)
      if (!source.branches.length) setSourceError("该仓库尚无包含提交的分支。")
      else if (restoredBranch.current && !source.branches.includes(restoredBranch.current)) setSourceError("原分支已删除，请重新选择。")
      restoredBranch.current = ""
    }).catch((failure) => {
      if (!controller.signal.aborted) { setBranches([]); setSourceError(failure.message) }
    })
    return () => controller.abort()
  }, [session, repository, reload, target?.cluster, target?.instance])

  useEffect(() => {
    if (!task || !target) return
    const controller = new AbortController()
    let timer: ReturnType<typeof setTimeout>
    async function refresh(current: RepositoryTask, scope: Target) {
      try {
        const detail = await fetchMonitorRunDetail(session, current.id, controller.signal)
        if (controller.signal.aborted) return
        if (detail.run.status === "running" && detail.run.id === current.id) {
          setStatus("执行中")
          timer = setTimeout(() => void refresh(current, scope), 1000)
          return
        }
        const item = repositoryItem(detail, current, scope)
        const report = item.artifact_json as { source_run_id: string }
        setViewed({ batch: report.source_run_id, digest: item.evidence?.delivery_sha256 })
        setStatus("交付成功")
        onItems(detail.items)
      } catch (failure) {
        if (controller.signal.aborted) return
        setStatus("交付失败")
        setError(failure instanceof Error ? failure.message : "读取任务失败")
      }
    }
    timer = setTimeout(() => void refresh(task, target), 450)
    return () => { controller.abort(); clearTimeout(timer) }
  }, [session, task, onItems, target?.cluster, target?.instance])

  function reset() {
    pending.current = false
    restoredBranch.current = ""
    onItems([])
    setTask(undefined)
    setViewed(undefined)
    setStatus("")
    setError("")
    setSourceError("")
    sessionStorage.removeItem(key)
  }

  function selectRepository(id: string) {
    reset()
    setBranch("")
    setBranches(undefined)
    setRepository(id)
    setReload((value) => value + 1)
  }

  async function submit() {
    if (!target || !repository || !branches?.includes(branch) || busy || pending.current) return
    reset()
    pending.current = true
    setStatus("提交中")
    try {
      const result = await triggerMonitorRun(session, {
        scope_mode: "targets", targets: [{ cluster: target.cluster, instance: target.instance }],
        skills: [skill], inputs: { [input.key]: { repository_id: repository, branch } },
      })
      if (!pending.current) return
      if (!result.repository_version?.startsWith(`${repository}@`) || result.repository_branch !== branch) throw new Error("任务与所选分支不匹配")
      const current = { id: result.run.id, version: result.repository_version, branch }
      sessionStorage.setItem(key, JSON.stringify(current))
      setTask(current)
      setStatus("已受理")
    } catch (failure) {
      if (!pending.current) return
      setStatus("提交失败")
      setBranch("")
      setBranches([])
      setSourceError(failure instanceof Error ? failure.message : "任务未受理，请刷新分支")
    } finally {
      pending.current = false
    }
  }

  return (
    <Card>
      <CardContent className="space-y-4 pt-4">
        {input.description && <p className="text-sm text-muted-foreground">{input.description}</p>}
        <div className="grid min-w-0 items-end gap-3 md:grid-cols-2">
          <label className="flex min-w-0 flex-col gap-1 text-sm">仓库
            <Select className="w-full" aria-label="仓库" value={repository} disabled={!repositories?.length || status === "提交中"} onChange={(event) => selectRepository(event.target.value)}>
              <option disabled value="">{!target ? "请先选择目标" : !repositories ? "正在读取仓库…" : repositories.length ? "选择已纳管仓库" : error ? "仓库读取失败" : "当前目标没有已纳管的 CNB 仓库"}</option>
              {repositories?.map((row) => <option key={row.id} value={row.id}>{row.details.repo_path}</option>)}
            </Select>
          </label>
          <label className="flex min-w-0 flex-col gap-1 text-sm">分支
            <Select className="w-full" aria-label="分支" value={branch} disabled={!branches?.length || status === "提交中"} onChange={(event) => { reset(); setBranch(event.target.value) }}>
              <option value="" disabled>{!repository ? "请先选择仓库" : !branches ? "正在读取分支…" : branches.length ? "请选择分支" : "无可用分支"}</option>
              {branches?.map((name) => <option key={name} value={name}>{name}</option>)}
            </Select>
          </label>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button disabled={busy || !branches?.includes(branch)} onClick={() => void submit()}>发起任务</Button>
          <Button variant="outline" disabled={!repository || !branches || busy} onClick={() => selectRepository(repository)}>刷新分支</Button>
          {status && <Badge variant="outline" role="status">{status}</Badge>}
          {status === "交付成功" && task && target && viewed && <RepositoryDownloads session={session} task={task} target={target} skill={skill}
            viewed={{ ...viewed, invalidate: (message) => { reset(); setError(message) } }} />}
        </div>
        {sourceError && <StatusBanner tone="error">{sourceError}</StatusBanner>}
        {error && <StatusBanner tone="error">{error}</StatusBanner>}
      </CardContent>
    </Card>
  )
}
