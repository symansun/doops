"use client"

import { useEffect, useState } from "react"
import { apiRequest } from "@/lib/core/api-client"
import type { Target } from "@/lib/core/client"
import {
  mutateFileLibraryBinding,
  type FileLibraryBindingResponse,
} from "@/lib/files/file-library-oss"
import {
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Select,
  StatusBanner,
} from "../ui"

export const ONE_GIB = 1024 * 1024 * 1024

interface OpaqueCredentialOption {
  name: string
  scope: string
  state: string
}

export function FilesOssBindingDialog({
  open,
  onOpenChange,
  target,
  ossBinding,
  isOssMode,
  confirm,
  onBound,
  onUnbound,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  target: Target
  ossBinding: FileLibraryBindingResponse | null
  isOssMode: boolean
  confirm: (opts: {
    title: string
    message: string
    confirmLabel?: string
    danger?: boolean
  }) => Promise<boolean>
  onBound: (saved: FileLibraryBindingResponse) => Promise<void>
  onUnbound: (res: FileLibraryBindingResponse) => Promise<void>
}) {
  const [bindBucket, setBindBucket] = useState("")
  const [bindPrefix, setBindPrefix] = useState("")
  const [bindCredRef, setBindCredRef] = useState("")
  const [bindMaxBytes, setBindMaxBytes] = useState(String(ONE_GIB))
  const [bindPathStyle, setBindPathStyle] = useState("true")
  const [bindAutoCreate, setBindAutoCreate] = useState("true")
  const [bindBusy, setBindBusy] = useState(false)
  const [bindError, setBindError] = useState("")
  const [opaqueCreds, setOpaqueCreds] = useState<OpaqueCredentialOption[]>([])

  useEffect(() => {
    if (!open) return
    const cur = ossBinding?.binding
    const defaultBucket = `doops-${target.cluster}-${target.instance}`.toLowerCase().replace(/[^a-z0-9-]+/g, "-")
    setBindBucket(cur?.bucket || defaultBucket)
    setBindPrefix(cur?.prefix || "")
    setBindCredRef(cur?.credential_ref || "")
    setBindMaxBytes(String(cur?.max_upload_bytes || ONE_GIB))
    setBindPathStyle(cur ? String(cur.path_style) : "true")
    setBindAutoCreate(cur ? String(cur.auto_create_bucket) : "true")
    setBindError("")

    let active = true
    ;(async () => {
      const { isDemoRuntimeActive } = await import("@/lib/demo/world")
      if (isDemoRuntimeActive()) {
        const { demoListCredentials } = await import("@/lib/demo/credentials-store")
        const rows = demoListCredentials(
          { gateway: "demo://local", demo: true, isAdmin: true },
          target,
          "managed",
        )
        return { credentials: rows }
      }
      return apiRequest<{ credentials?: { name?: string; type?: string; scope?: string; state?: string }[] }>(
        "/api/credentials",
        { method: "GET" },
      )
    })()
      .then((res) => {
        if (!active) return
        const list = (res.credentials || [])
          .filter((c) => c.type === "opaque" && c.name)
          .map((c) => ({
            name: c.name || "",
            scope: c.scope || "platform",
            state: c.state || "",
          }))
        setOpaqueCreds(list)
        if (!cur?.credential_ref && list.length > 0) {
          setBindCredRef((prev) => prev || list[0].name)
        }
      })
      .catch(() => {
        if (active) setOpaqueCreds([])
      })

    return () => {
      active = false
    }
  }, [open, ossBinding, target])

  async function handleSaveOssBinding() {
    if (!bindBucket.trim() || !bindCredRef.trim()) {
      setBindError("请填写 Bucket 名称并选择对象存储通用密钥凭据")
      return
    }
    setBindBusy(true)
    setBindError("")
    try {
      const saved = await mutateFileLibraryBinding({
        op: "bind",
        cluster: target.cluster,
        instance: target.instance,
        bucket: bindBucket.trim(),
        prefix: bindPrefix.trim(),
        credential_ref: bindCredRef.trim(),
        path_style: bindPathStyle === "true",
        auto_create_bucket: bindAutoCreate === "true",
        max_upload_bytes: Number(bindMaxBytes) || ONE_GIB,
      })
      onOpenChange(false)
      await onBound(saved)
    } catch (err) {
      setBindError(err instanceof Error ? err.message : String(err))
    } finally {
      setBindBusy(false)
    }
  }

  async function handleUnbindOss() {
    const ok = await confirm({
      title: "解除对象存储绑定？",
      message: "解除后仅切换回 Agent 本地持久化目录（PVC），不会删除 Bucket 内的任何文件。",
      confirmLabel: "解除绑定",
      danger: true,
    })
    if (!ok) return
    setBindBusy(true)
    setBindError("")
    try {
      const res = await mutateFileLibraryBinding({
        op: "unbind",
        cluster: target.cluster,
        instance: target.instance,
      })
      onOpenChange(false)
      await onUnbound(res)
    } catch (err) {
      setBindError(err instanceof Error ? err.message : String(err))
    } finally {
      setBindBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !bindBusy && onOpenChange(next)}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>配置 Agent 对象存储（OSS / S3）绑定</DialogTitle>
          <DialogDescription>
            为 {target.cluster}/{target.instance} 关联一个专属 Bucket（或共享桶前缀），开启最高 1 GiB～5 GiB 浏览器并发分片直传与跨重建永久存储。
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-3">
          {bindError && <StatusBanner tone="error">{bindError}</StatusBanner>}
          <div className="space-y-1">
            <label className="text-xs font-medium text-foreground">对象存储托管凭据（通用密钥）</label>
            {opaqueCreds.length > 0 ? (
              <Select scale="sm" value={bindCredRef} onChange={(e) => setBindCredRef(e.target.value)} disabled={bindBusy}>
                <option value="">请选择已授权给当前 Agent 的通用密钥凭据…</option>
                {opaqueCreds.map((c) => (
                  <option key={c.name} value={c.name}>
                    {c.name}（{c.scope} · {c.state || "active"}）
                  </option>
                ))}
              </Select>
            ) : (
              <Input
                scale="sm"
                value={bindCredRef}
                onChange={(e) => setBindCredRef(e.target.value)}
                disabled={bindBusy}
                placeholder="例如：cluster-oss-s3"
              />
            )}
            <p className="text-2xs text-muted-foreground">
              凭据数据键需包含 endpoint、access_key_id、secret_access_key（可选 internal_endpoint、region、path_style），并在「凭据」页授权并激活至当前目标。
            </p>
          </div>
          <div className="grid grid-cols-2 gap-2.5">
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">Bucket 名称</label>
              <Input
                scale="sm"
                value={bindBucket}
                onChange={(e) => setBindBucket(e.target.value)}
                disabled={bindBusy}
                placeholder="doops-prod-admin"
              />
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">对象前缀（可选）</label>
              <Input
                scale="sm"
                value={bindPrefix}
                onChange={(e) => setBindPrefix(e.target.value)}
                disabled={bindBusy}
                placeholder="留空表示独占整桶"
              />
            </div>
          </div>
          <div className="grid grid-cols-3 gap-2.5">
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">单文件上传上限</label>
              <Select scale="sm" value={bindMaxBytes} onChange={(e) => setBindMaxBytes(e.target.value)} disabled={bindBusy}>
                <option value={String(ONE_GIB)}>1 GiB（推荐）</option>
                <option value={String(2 * ONE_GIB)}>2 GiB</option>
                <option value={String(5 * ONE_GIB)}>5 GiB</option>
              </Select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">URL 风格</label>
              <Select scale="sm" value={bindPathStyle} onChange={(e) => setBindPathStyle(e.target.value)} disabled={bindBusy}>
                <option value="true">Path-Style（MinIO / RustFS）</option>
                <option value="false">Virtual-Host（OSS / COS）</option>
              </Select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-foreground">桶不存在时</label>
              <Select scale="sm" value={bindAutoCreate} onChange={(e) => setBindAutoCreate(e.target.value)} disabled={bindBusy}>
                <option value="true">自动创建 Bucket</option>
                <option value="false">仅校验已有 Bucket</option>
              </Select>
            </div>
          </div>
        </DialogBody>
        <DialogFooter className="flex-wrap justify-between gap-2">
          <div>
            {isOssMode && (
              <Button size="sm" variant="danger" disabled={bindBusy} onClick={() => void handleUnbindOss()}>
                解除 OSS 绑定
              </Button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button size="sm" variant="ghost" disabled={bindBusy} onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button size="sm" variant="primary" disabled={bindBusy} onClick={() => void handleSaveOssBinding()}>
              {bindBusy ? "正在校验连通性…" : "校验并保存绑定"}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
