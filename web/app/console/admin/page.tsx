"use client"

import Link from "next/link"
import { useEffect, useState } from "react"
import { AdminConsole } from "@/components/admin/admin-console-panel"
import { Button, PageHeader } from "@/components/ui"
import { restoreServerSession, type Session } from "@/lib/core/client"
import { parseAdminReturnHref } from "@/lib/console/console-url"

export default function PlatformAdminPage() {
  const [admin, setAdmin] = useState<Session | null>(null)
  const [notice, setNotice] = useState("正在核对管理员身份…")
  const [returnHref, setReturnHref] = useState("/console")
  useEffect(() => {
    if (typeof window !== "undefined") {
      setReturnHref(parseAdminReturnHref(window.location.search))
    }
    let active = true
    restoreServerSession().then(session => {
      if (!active) return
      if (session?.isAdmin === true) setAdmin(session)
      else setNotice(session ? "当前账号不是平台管理员。" : "请先登录控制台。")
    }).catch(() => { if (active) setNotice("无法核对管理员身份，请重新连接 Gateway。") })
    return () => { active = false }
  }, [])
  return (
    <main className="flex h-dvh flex-col overflow-hidden bg-background">
      <PageHeader
        title="平台管理"
        className="items-center border-b bg-card px-4 py-3"
        actions={
          <Button asChild size="sm">
            <Link href={returnHref}>返回控制台</Link>
          </Button>
        }
      />
      {admin ? <AdminConsole session={admin} /> : <p role="status" className="p-4 text-sm text-muted-foreground">{notice}</p>}
    </main>
  )
}
