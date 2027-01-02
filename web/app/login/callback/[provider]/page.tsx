"use client"

import { useEffect, useState } from "react"
import { useParams, useRouter, useSearchParams } from "next/navigation"
import { loginWithAMP } from "@/lib/core/client"
import { StatusBanner } from "@/components/ui"

const AMP_SESSION_TOKEN_KEY = "authzAppSessionToken"

export default function LoginCallbackPage() {
  const params = useParams<{ provider: string }>()
  const searchParams = useSearchParams()
  const router = useRouter()
  const [error, setError] = useState("")

  useEffect(() => {
    const provider = String(params?.provider || "").toLowerCase()
    if (!["feishu", "dingtalk", "cas"].includes(provider)) {
      setError(`不支持的登录回调渠道：${provider || "unknown"}`)
      return
    }
    const tokenFromQuery = (searchParams.get("sessionToken") || searchParams.get("token") || "").trim()
    const token = tokenFromQuery || (window.localStorage.getItem(AMP_SESSION_TOKEN_KEY) || "").trim()
    if (!token) {
      router.replace("/console")
      return
    }
    window.localStorage.setItem(AMP_SESSION_TOKEN_KEY, token)
    const gateway = window.location.origin
    void loginWithAMP(gateway, { session_token: token })
      .then(() => {
        router.replace("/console")
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : "第三方登录回调验证失败")
      })
  }, [params, router, searchParams])

  return (
    <main className="flex min-h-dvh items-center justify-center bg-background p-4 text-foreground">
      {error ? (
        <div className="w-full max-w-md">
          <StatusBanner tone="error">{error}</StatusBanner>
        </div>
      ) : (
        <p className="text-sm text-muted-foreground">正在完成 AMP 登录回调验证…</p>
      )}
    </main>
  )
}
