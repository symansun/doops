"use client"

import type React from "react"
import { formatDateTime } from "@/lib/core/format"
import { RefreshIcon } from "../shared/icons"
import { Button, StatusBanner } from "../ui"

export const fmtTime = (v?: string) => formatDateTime(v)

export function Toolbar({
  title,
  desc,
  onRefresh,
  loading,
  children,
}: {
  title: string
  desc?: string
  onRefresh: () => void
  loading: boolean
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-card/60 px-4 py-3 sm:px-6">
      <div className="min-w-0 flex-1">
        <h2 className="text-base font-semibold tracking-tight text-foreground">{title}</h2>
        {desc ? <p className="text-xs text-muted-foreground">{desc}</p> : null}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-2">
        {children}
        <Button
          onClick={onRefresh}
          disabled={loading}
          size="sm"
        >
          <RefreshIcon width={14} height={14} className={loading ? "animate-spin" : ""} /> 刷新
        </Button>
      </div>
    </div>
  )
}

export function ErrorBar({ msg }: { msg: string }) {
  if (!msg) return null
  return (
    <StatusBanner tone="error" compact className="mx-4 mt-3">
      {msg}
    </StatusBanner>
  )
}

export function StatusDot({ status }: { status: string }) {
  const online = status === "online"
  return (
    <span
      className={`inline-block h-2 w-2 rounded-full ${online ? "bg-success" : "bg-muted-foreground/40"}`}
      aria-hidden
    />
  )
}
