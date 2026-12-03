"use client"

import { useEffect, useState, type FormEvent } from "react"
import type { Session, Target } from "@/lib/client"
import { assetRequest } from "@/lib/assets"
import { listCredentials, type CredentialResource } from "@/lib/credentials"
import { Badge, Button, Input, Modal, Select, StatusBanner } from "./ui"

export type MachineCredentialBindTarget = {
  asset_id: string
  name: string
  address?: string
  cluster?: string
  instance?: string
  ssh_credential?: {
    credential_id: string
    credential_name: string
    credential_state: string
    ssh_port: number
    username?: string
  }
}

type BindResponse = {
  bound: number
  credential_id: string
  credential: string
  ssh_port: number
  username?: string
  active_version: boolean
  grant_ready: boolean
  cluster?: string
  instance?: string
}

export function MachineCredentialBindModal({
  open,
  session,
  machines,
  targets,
  onClose,
  onBound,
}: {
  open: boolean
  session: Session
  machines: MachineCredentialBindTarget[]
  targets: Target[]
  onClose: () => void
  onBound: (notice?: string) => void
}) {
  const [credentials, setCredentials] = useState<CredentialResource[] | null>(null)
  const [loadError, setLoadError] = useState("")
  const [credentialId, setCredentialId] = useState("")
  const [targetKey, setTargetKey] = useState("")
  const [sshPort, setSshPort] = useState("22")
  const [username, setUsername] = useState("")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  useEffect(() => {
    if (!open) return
    let active = true
    setError("")
    setLoadError("")
    const first = machines[0]
    setCredentialId(first?.ssh_credential?.credential_id ?? "")
    setSshPort(String(first?.ssh_credential?.ssh_port ?? 22))
    setUsername(first?.ssh_credential?.username ?? "")
    const existingTarget = first?.cluster && first?.instance ? `${first.cluster}/${first.instance}` : ""
    const sameTarget = machines.every((m) => (m.cluster && m.instance ? `${m.cluster}/${m.instance}` : "") === existingTarget)
    setTargetKey(sameTarget ? existingTarget : "")

    async function load() {
      try {
        const list = await listCredentials(session, undefined, "managed")
        if (!active) return
        const eligible = list.filter((c) => c.type === "opaque" && c.state === "active")
        setCredentials(eligible)
        if (!first?.ssh_credential?.credential_id && eligible.length === 1) {
          setCredentialId(eligible[0].id)
        }
      } catch (cause) {
        if (active) {
          setLoadError(cause instanceof Error ? cause.message : String(cause))
          setCredentials([])
        }
      }
    }
    void load()
    return () => {
      active = false
    }
  }, [open, session, machines])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || !machines.length) return
    if (!credentialId) {
      setError("请选择一条有效的受管通用密钥（opaque）凭据。")
      return
    }
    const parsedPort = Number(sshPort)
    if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      setError("SSH 端口必须为 1–65535 之间的整数。")
      return
    }
    let cluster: string | undefined
    let instance: string | undefined
    if (targetKey) {
      const idx = targetKey.indexOf("/")
      if (idx > 0) {
        cluster = targetKey.slice(0, idx)
        instance = targetKey.slice(idx + 1)
      }
    }
    setBusy(true)
    setError("")
    try {
      const res = await assetRequest<BindResponse>("machines", {
        action: "bind_credential",
        asset_ids: machines.map((m) => m.asset_id),
        credential_id: credentialId,
        ssh_port: parsedPort,
        username: username.trim(),
        ...(cluster && instance ? { cluster, instance } : {}),
      })
      const warnings: string[] = []
      if (!res.active_version) {
        warnings.push("该凭据尚无已发布（active）版本，请先在「凭据中心」录入并发布版本")
      } else if (cluster && instance && !res.grant_ready) {
        warnings.push(`该凭据尚未授权给执行目标 ${cluster}/${instance}（用途 opaqueSecret），请先在「凭据中心」完成授权与验真`)
      }
      const notice =
        warnings.length > 0
          ? `已绑定 ${res.bound} 台机器到凭据 ${res.credential}（端口 ${res.ssh_port}）。提示：${warnings.join("；")}。`
          : `已成功将 ${res.bound} 台机器绑定到受管凭据 ${res.credential}（端口 ${res.ssh_port}）。`
      onBound(notice)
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
      title={machines.length > 1 ? `批量绑定受管 SSH 凭据（${machines.length} 台机器）` : `绑定受管 SSH 凭据 · ${machines[0]?.name ?? ""}`}
      description="绑定凭据中心的受管通用密钥（opaque）与执行/跳板 Agent 后，支持 1 对 N 复用、统一轮换、连通性验真与免密 SSH 终端，密码全程不落地、不回显。"
      size="lg"
    >
      <form onSubmit={submit} className="space-y-4">
        <div className="flex flex-wrap items-center gap-1.5 rounded-lg border bg-muted/30 p-2.5 text-xs">
          <span className="font-medium text-muted-foreground">待绑定机器：</span>
          {machines.slice(0, 8).map((m) => (
            <Badge key={m.asset_id} variant="outline" className="font-mono">
              {m.name} ({m.address || m.asset_id})
            </Badge>
          ))}
          {machines.length > 8 && <Badge variant="default">+{machines.length - 8} 台</Badge>}
        </div>

        {loadError && <StatusBanner tone="error">加载受管凭据列表失败：{loadError}</StatusBanner>}
        {error && <StatusBanner tone="error">{error}</StatusBanner>}

        <div className="grid gap-3 text-xs text-muted-foreground sm:grid-cols-2">
          <label className="grid gap-1.5 sm:col-span-2">
            <span>受管凭据（通用密钥 opaque，支持 1 对 N 复用）</span>
            <Select
              value={credentialId}
              disabled={busy || credentials === null}
              onChange={(e) => setCredentialId(e.target.value)}
            >
              <option value="">
                {credentials === null ? "正在加载凭据…" : credentials.length ? "请选择受管 SSH 凭据" : "暂无可用通用密钥，请先前往「凭据」创建"}
              </option>
              {(credentials ?? []).map((cred) => (
                <option key={cred.id} value={cred.id}>
                  {cred.name} ({cred.scope === "platform" ? "平台凭据" : "个人凭据"} · {cred.id})
                </option>
              ))}
            </Select>
          </label>

          <label className="grid gap-1.5 sm:col-span-2">
            <span>执行 / 跳板 Agent 目标（可选，一并设置 SSH 中转目标）</span>
            <Select value={targetKey} disabled={busy} onChange={(e) => setTargetKey(e.target.value)}>
              <option value="">保持各机器当前绑定目标不变</option>
              {targets.map((t) => {
                const key = `${t.cluster}/${t.instance}`
                return (
                  <option key={key} value={key}>
                    {key} {t.status === "offline" ? "（离线）" : "（在线）"}
                  </option>
                )
              })}
            </Select>
          </label>

          <label className="grid gap-1.5">
            <span>SSH 端口</span>
            <Input
              type="number"
              min={1}
              max={65535}
              value={sshPort}
              disabled={busy}
              onChange={(e) => setSshPort(e.target.value)}
            />
          </label>

          <label className="grid gap-1.5">
            <span>覆盖用户名（可选，留空沿用凭据内 username）</span>
            <Input
              value={username}
              disabled={busy}
              placeholder="留空默认取凭据内 username"
              onChange={(e) => setUsername(e.target.value)}
            />
          </label>
        </div>

        <div className="flex justify-end gap-2 pt-2">
          <Button type="button" size="sm" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button type="submit" size="sm" variant="primary" disabled={busy || !credentialId}>
            {busy ? "正在保存绑定…" : `确认绑定（${machines.length} 台）`}
          </Button>
        </div>
      </form>
    </Modal>
  )
}
