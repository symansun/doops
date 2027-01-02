"use client"

import { useEffect, useState, type FormEvent } from "react"
import type { Session } from "@/lib/core/client"
import {
  INTERVAL_PRESETS,
  mutateMonitorSchedule,
  triggerMonitorRun,
  type MonitorRunRecord,
} from "@/lib/monitor/monitor-engine"
import { BUILTIN_L2_MANIFESTS, builtinSkillSlugFromManifest } from "@/lib/plugins/types"
import { Badge, Button, Checkbox, Input, Modal, Select, StatusBanner } from "../ui"

export type MachineSSHInspectTarget = {
  asset_id: string
  name: string
  address?: string
  cluster?: string
  instance?: string
}

const SSH_SKILL_OPTIONS = BUILTIN_L2_MANIFESTS
  .filter((manifest) => {
    if (manifest.plugin.opt_in) return false
    const modes = manifest.capabilities?.target_modes ?? []
    if (!modes.includes("linux")) return false
    if ((manifest.capabilities?.catalog_inputs?.length ?? 0) > 0) return false
    if ((manifest.capabilities?.requires_mcp ?? []).includes("dosql")) return false
    return (manifest.ui.presets ?? []).some((preset) => preset.mode === "script")
  })
  .map((manifest) => ({
    slug: builtinSkillSlugFromManifest(manifest),
    label: manifest.plugin.name,
    description: manifest.plugin.description ?? "",
  }))

const DEFAULT_SSH_SKILL_SLUGS = (() => {
  const primary = SSH_SKILL_OPTIONS.find((opt) => opt.slug.endsWith("-host")) ?? SSH_SKILL_OPTIONS[0]
  return primary ? [primary.slug] : []
})()

export function MachineSSHInspectModal({
  open,
  session,
  machines,
  onClose,
  onCompleted,
}: {
  open: boolean
  session: Session
  machines: MachineSSHInspectTarget[]
  onClose: () => void
  onCompleted: (notice: string, run?: MonitorRunRecord) => void
}) {
  const [selectedSkills, setSelectedSkills] = useState<string[]>(DEFAULT_SSH_SKILL_SLUGS)
  const [createSchedule, setCreateSchedule] = useState(false)
  const [scheduleName, setScheduleName] = useState("")
  const [intervalSeconds, setIntervalSeconds] = useState(86400)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  useEffect(() => {
    if (!open) return
    setSelectedSkills(DEFAULT_SSH_SKILL_SLUGS)
    setCreateSchedule(false)
    setScheduleName(
      machines.length === 1
        ? `${machines[0].name} 每日 SSH 巡检`
        : `${machines.length} 台托管主机每日 SSH 巡检`,
    )
    setIntervalSeconds(86400)
    setError("")
  }, [open, machines])

  function toggleSkill(slug: string) {
    setSelectedSkills((cur) =>
      cur.includes(slug) ? cur.filter((item) => item !== slug) : [...cur, slug],
    )
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || !machines.length) return
    if (selectedSkills.length === 0) {
      setError("请至少勾选一项受管 SSH 巡检 Skill。")
      return
    }
    if (createSchedule && !scheduleName.trim()) {
      setError("请填写定时巡检计划名称。")
      return
    }
    setBusy(true)
    setError("")
    const machineIds = machines.map((m) => m.asset_id)
    try {
      if (createSchedule) {
        await mutateMonitorSchedule(session, {
          action: "create",
          name: scheduleName.trim(),
          description: `通过受管 SSH 凭据自动巡检 ${machineIds.length} 台主机`,
          enabled: true,
          scope_mode: "ssh_machines",
          machine_ids: machineIds,
          skills: selectedSkills,
          interval_seconds: intervalSeconds,
        })
        onCompleted(`已为 ${machineIds.length} 台主机创建受管 SSH 定时巡检计划「${scheduleName.trim()}」。`)
        onClose()
        return
      }
      const res = await triggerMonitorRun(session, {
        scope_mode: "ssh_machines",
        machine_ids: machineIds,
        skills: selectedSkills,
      })
      onCompleted(
        `受管 SSH 巡检已完成（${res.run.id}）：${res.run.summary || `覆盖 ${res.run.total_targets} 台主机`}`,
        res.run,
      )
      onClose()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={machines.length > 1 ? `批量受管 SSH 巡检（${machines.length} 台主机）` : "受管 SSH 巡检"}
      description="通过各主机绑定的受管 SSH 凭据与中转 Agent 执行零 Token 只读脚本采集，密文仅经私有控制通道临时下发并立即销毁。"
    >
      <form onSubmit={(e) => void submit(e)} className="space-y-4">
        <div className="flex flex-wrap gap-1.5">
          {machines.slice(0, 8).map((m) => (
            <Badge key={m.asset_id} variant="outline" className="font-mono">
              {m.name}{m.address ? ` (${m.address})` : ""}
            </Badge>
          ))}
          {machines.length > 8 && <Badge variant="default">+{machines.length - 8} 台</Badge>}
        </div>

        <div className="space-y-2">
          <p className="text-xs font-medium text-muted-foreground">选择巡检 Skill（支持多选，零大模型 Token 消耗）</p>
          <div className="space-y-2">
            {SSH_SKILL_OPTIONS.map((opt) => (
              <label
                key={opt.slug}
                className="flex cursor-pointer items-start gap-2 rounded-md bg-muted/25 p-2.5 text-xs hover:bg-muted/45"
              >
                <Checkbox
                  checked={selectedSkills.includes(opt.slug)}
                  onChange={() => toggleSkill(opt.slug)}
                />
                <span className="space-y-0.5">
                  <span className="block font-medium text-foreground">{opt.label}</span>
                  <span className="block text-muted-foreground">{opt.description}</span>
                </span>
              </label>
            ))}
          </div>
        </div>

        <label className="flex cursor-pointer items-center gap-2 text-xs">
          <Checkbox
            checked={createSchedule}
            onChange={(e) => setCreateSchedule(e.target.checked)}
          />
          <span className="font-medium text-foreground">保存为周期定时巡检计划（由 Gateway 自动调度）</span>
        </label>

        {createSchedule && (
          <div className="space-y-3 border-l-2 border-border/70 pl-3">
            <label className="block space-y-1 text-xs">
              <span className="text-muted-foreground">定时计划名称</span>
              <Input
                scale="sm"
                required
                value={scheduleName}
                onChange={(e) => setScheduleName(e.target.value)}
                placeholder="例如：核心业务主机每日 SSH 巡检"
              />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="text-muted-foreground">执行周期</span>
              <Select
                scale="sm"
                value={String(intervalSeconds)}
                onChange={(e) => setIntervalSeconds(Number(e.target.value))}
              >
                {INTERVAL_PRESETS.map((p) => (
                  <option key={p.value} value={p.value}>
                    {p.label}
                  </option>
                ))}
              </Select>
            </label>
          </div>
        )}

        {error && <StatusBanner tone="error">{error}</StatusBanner>}

        <div className="flex flex-wrap items-center justify-end gap-2 border-t pt-3">
          <Button type="button" size="sm" variant="ghost" disabled={busy} onClick={onClose}>
            取消
          </Button>
          <Button type="submit" size="sm" variant="primary" disabled={busy}>
            {busy
              ? createSchedule
                ? "正在创建计划…"
                : "正在并发执行受管 SSH 巡检…"
              : createSchedule
                ? "创建定时巡检计划"
                : "立即执行 SSH 巡检"}
          </Button>
        </div>
      </form>
    </Modal>
  )
}
