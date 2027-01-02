"use client"

import { createElement, useEffect, useState } from "react"
import { useRouter } from "next/navigation"

const AMP_SESSION_TOKEN_KEY = "authzAppSessionToken"

export default function WorkspacePage() {
  const router = useRouter()
  const [ready, setReady] = useState(false)
  const [sessionToken, setSessionToken] = useState("")

  useEffect(() => {
    const token = (window.localStorage.getItem(AMP_SESSION_TOKEN_KEY) || "").trim()
    if (!token) {
      router.replace("/console")
      return
    }
    setSessionToken(token)
    let active = true
    void Promise.all([
      // @ts-expect-error untyped custom-element bundle from @cn.l8ai/amp-auth-vue
      import("@cn.l8ai/amp-auth-vue/workspace/element"),
      import("@cn.l8ai/amp-auth-vue/workspace/style.strict.css"),
    ]).then(() => {
      if (active) setReady(true)
    })
    return () => {
      active = false
    }
  }, [router])

  if (!ready || !sessionToken) {
    return (
      <main className="flex min-h-dvh items-center justify-center bg-background text-sm text-muted-foreground">
        正在加载 AMP 权限工作区…
      </main>
    )
  }

  return createElement("authz-workspace-body", {
    "app-code": "DOOPS",
    "api-base-url": "/api/v1",
    "session-token": sessionToken,
    locale: "zh-CN",
    "style-scope-mode": "strict",
    "no-permission-path": "/no-permission",
  })
}
