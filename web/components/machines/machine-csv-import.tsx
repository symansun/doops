"use client"

import { useMemo, useRef, useState } from "react"
import { MachineTextFields } from "./machine-text-fields"
import { machineTextPlan, type MachineKind, type TextInventoryMachine } from "@/lib/machines/machine-text-import"
import { assetGet } from "@/lib/assets/assets"
import { consoleFetch } from "@/lib/core/network-error"
import { Button, Input, StatusBanner, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../ui"

const metadata = "machine_metadata"
const legacyWithLogins = "machine_and_credentials"
const header = "asset_id,name,kind,address,cpu_count,memory_gib,disk_gib,host_asset_id,created_at"
const statusLabel = { new: "可新增", imported: "已新增", duplicate: "已有", error: "行错误" }
const loginStatusLabel: Record<string, string> = { pending: "待保存", saved: "已保存", existing: "已保存过", duplicate: "批内重复", error: "需修正" }
const loginErrorLabel: Record<string, string> = {
  machine_not_registered: "资产编号尚未登记，请先登记机器或填写新机器的名称和类型。",
  invalid_machine_username: "登录账号为空或首尾有空格，请核对。",
  machine_login_required: "缺少登录密码。",
  machine_login_conflict: "同一机器、同一账号的密码有冲突，本批不会覆盖已有密码。",
}
type CsvResult = {
  scope: string
  credential_result: { status: string; saved: number; expected?: number; existing?: number }
  rows: { line: number; asset_id: string; status: keyof typeof statusLabel; code: string; message: string; credential_status?: string }[]
  batch_id: string
  preview_token?: string
}
type Receipt = { action: "preview" | "import"; result: CsvResult; sourceLines?: number[] }
type Machine = TextInventoryMachine

function checkReceipt(result: CsvResult, action: Receipt["action"], scope?: string) {
  const cred = result.credential_result
  if (!Array.isArray(result.rows) || !result.batch_id || !cred || (scope && result.scope !== scope)) throw new Error("批次回执不完整，请重新查询。")
  if (result.scope === metadata && cred.status === "not_imported" && cred.saved === 0) return
  if (result.scope === legacyWithLogins && cred.status === (action === "preview" ? "preview" : "saved") &&
      [cred.saved, cred.expected, cred.existing].every(n => typeof n === "number" && Number.isSafeInteger(n) && n >= 0) &&
      (action === "preview" ? cred.saved === 0 : cred.saved === cred.expected)) return
  throw new Error("凭据保存结果与本批次不一致，请核对批次回执。")
}

export function MachineCsvImport({ machines, machine, textMode = false, onClose, onReadback }: {
  machines: Machine[]; machine?: Machine; textMode?: boolean; onClose: () => void; onReadback: () => void
}) {
  const [source, setSource] = useState("")
  const [kind, setKind] = useState<MachineKind>("vm")
  const plan = useMemo(() => textMode ? machineTextPlan(source, machines, kind, false) : null, [textMode, source, machines, kind])
  const [file, setFile] = useState<File | null>(null)
  const fileInput = useRef<HTMLInputElement>(null)
  const [receipt, setReceipt] = useState<Receipt | null>(null)
  const [error, setError] = useState("")
  const [busy, setBusy] = useState<Receipt["action"] | "lookup" | null>(null)
  const [batchId, setBatchId] = useState("")
  const rows = receipt?.result.rows ?? []
  const counts = { new: 0, imported: 0, duplicate: 0, error: 0 }
  for (const row of rows) counts[row.status]++
  const credentials = receipt?.result.credential_result
  const changed = new Set(rows.filter(row => row.status === "new" || row.status === "imported").map(row => row.asset_id))
  const existingMachines = new Set(rows.filter(row => row.status === "duplicate" && !changed.has(row.asset_id)).map(row => row.asset_id))
  const pending = receipt?.action === "preview" && counts.new > 0

  function resetResult() { setReceipt(null); setError("") }
  async function readCsv() {
    if (textMode) {
      if (!plan?.csv) throw new Error("请先修正文本中的行错误。")
      return plan.csv
    }
    if (!file) throw new Error("请选择要导入的文件。")
    if (file.size > 1024 * 1024 + 3) throw new Error("单个 CSV 文件最大为 1 MiB。")
    return new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer())
  }

  async function run(action: Receipt["action"]) {
    if (busy || machine || (action === "import" && !pending)) return
    const token = receipt?.result.preview_token
    setBusy(action); setError(""); setReceipt(null)
    try {
      const csv = await readCsv()
      const response = await consoleFetch("/api/assets/machines", { method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action, scope: metadata, csv, preview_token: action === "import" ? token : undefined }) })
      const result = await response.json()
      if (!response.ok) throw new Error(result.message || result.error || `请求失败（HTTP ${response.status}）`)
      checkReceipt(result, action, metadata)
      if (action === "preview" && !/^[a-f0-9]{64}$/.test(result.preview_token ?? "")) throw new Error("预览凭证无效，请重新预览。")
      setReceipt({ action, result, sourceLines: plan?.rows.map(row => row.line) }); setBatchId(result.batch_id)
      if (action === "import") {
        if (fileInput.current) fileInput.current.value = ""
        setFile(null)
        setSource("")
      }
    } catch (cause) { setError(cause instanceof Error ? cause.message : "导入请求失败") }
    finally { if (action === "import") onReadback(); setBusy(null) }
  }
  async function lookup() {
    if (busy) return
    setBusy("lookup"); resetResult()
    try {
      const result = await assetGet<CsvResult>("machines", new URLSearchParams({ batch_id: batchId.trim() }))
      checkReceipt(result, "import"); setReceipt({ action: "import", result }); onReadback()
    } catch (cause) { setError(cause instanceof Error ? cause.message : "获取批次回执失败") }
    finally { setBusy(null) }
  }

  return <div className="space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="font-semibold">{machine ? `SSH 凭据管理 · ${machine.name}` : textMode ? "文本导入" : "机器资产 CSV 导入"}</h3>
      {!machine && !textMode && (
        <Button asChild size="sm">
          <a
            download="machine-assets.csv"
            href={`data:text/csv;charset=utf-8,${encodeURIComponent(header + "\r\n")}`}
          >
            下载 CSV 模板
          </a>
        </Button>
      )}
    </div>
    {plan ? <MachineTextFields source={source} onSource={value=>{setSource(value); resetResult()}} plan={plan} busy={!!busy}
      kind={kind} onKind={value=>{setKind(value); resetResult()}} /> : machine ? (
      <StatusBanner tone="info">
        旧版单机私有口令导入已退役（既有历史凭据仍兼容只读回退）。请在左侧「凭据」中创建并激活通用密钥凭据后，在机器台账中通过「绑定受管凭据」完成 1 对 N 安全绑定。
      </StatusBanner>
    ) : (
      <label className="grid max-w-xl gap-1.5 text-sm">选择 UTF-8 CSV 文件（仅机器资产元数据；SSH 登录凭据请导入后通过「绑定受管凭据」统一关联）
        <input ref={fileInput} type="file" accept=".csv" disabled={!!busy} onChange={e => { setFile(e.target.files?.[0] ?? null); resetResult() }} />
      </label>
    )}
    {error && <StatusBanner tone="error">{error}</StatusBanner>}
    {receipt && credentials && <div className="space-y-2"><div role="status" className="flex flex-wrap items-baseline gap-x-4 gap-y-1 text-sm">
      <h4 className="font-semibold">{receipt.action === "preview" ? "导入预览" : "导入结果"}</h4>
      {receipt.result.scope === legacyWithLogins ? <span>机器{receipt.action === "preview" ? "可新增" : "已新增"} {changed.size} 台 · 已登记 {existingMachines.size} 台 · 行错误 {counts.error}</span>
        : <span>{receipt.action === "preview" ? `可新增 ${counts.new}` : `已新增 ${counts.imported}`} · 重复跳过 {counts.duplicate} · 行错误 {counts.error}</span>}
      {receipt.result.scope === legacyWithLogins ? <span>{receipt.action === "preview" ? `待保存登录凭据 ${credentials.expected}` : `已保存登录凭据 ${credentials.saved}`} 条 · 已有 {credentials.existing} 条</span> : <span>本批保存登录凭据 0 条</span>}
      <span className="break-all font-mono text-xs text-muted-foreground">批次号 {receipt.result.batch_id}</span>
    </div>
    <Table wrapperClassName="max-h-72 overflow-auto rounded-md border">
      <TableHeader className="bg-muted"><TableRow className="hover:bg-transparent">{[receipt.sourceLines ? "文本行号" : "导入行号","资产编号","机器状态",...(receipt.result.scope === legacyWithLogins ? ["凭据状态"] : []),"说明"].map(label=><TableHead key={label}>{label}</TableHead>)}</TableRow></TableHeader>
      <TableBody>{rows.map(row=><TableRow key={row.line}><TableCell>{receipt.sourceLines?.[row.line - 2] ?? row.line}</TableCell><TableCell className="font-mono">{row.asset_id || "—"}</TableCell><TableCell>{statusLabel[row.status]}</TableCell>{receipt.result.scope === legacyWithLogins && <TableCell>{loginStatusLabel[row.credential_status ?? ""] ?? "—"}</TableCell>}<TableCell>{loginErrorLabel[row.code] ?? row.message}</TableCell></TableRow>)}</TableBody>
    </Table></div>}
    {!machine && <div className="flex flex-wrap gap-2"><Button size="sm" disabled={!!busy || (textMode ? !plan?.csv : !file)} onClick={() => void run("preview")}>{busy === "preview" ? "正在预览…" : textMode ? "预览导入" : receipt || error ? "重新预览" : "预览 CSV"}</Button>
      {receipt?.action === "preview" && <Button size="sm" variant="primary" disabled={!!busy || !pending} onClick={() => void run("import")}>{`仅导入可新增的 ${counts.new} 行`}</Button>}
      <Button size="sm" variant="ghost" disabled={!!busy} onClick={onClose}>返回台账</Button></div>}
    {machine && <div className="flex flex-wrap gap-2"><Button size="sm" variant="ghost" onClick={onClose}>返回机器详情</Button></div>}
    {!machine && <details className="border-t pt-2 text-sm"><summary className="cursor-pointer">按批次号查导入回执</summary>
      <form className="mt-2 flex flex-wrap gap-2" onSubmit={e=>{e.preventDefault();void lookup()}}><Input aria-label="导入批次号" className="min-w-60 flex-1 max-w-lg" value={batchId} required pattern="[a-f0-9]{64}" disabled={!!busy} onChange={e=>setBatchId(e.target.value)} /><Button type="submit" size="sm" disabled={!!busy || !batchId.trim()}>查询回执</Button></form>
    </details>}
  </div>
}
