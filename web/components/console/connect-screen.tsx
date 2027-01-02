"use client"

import Link from "next/link"
import { useEffect, useState } from "react"
import { fetchTargets, login, persistTokenSession, type Session } from "@/lib/core/client"
import { PlugIcon } from "../shared/icons"
import { BrandStacked } from "../shared/brand"
import { Button, Card, Input, Label, SegmentedControl, StatusBanner, Textarea } from "../ui"

export function ConnectScreen({
  defaultGateway,
  initialError = "",
  onConnected,
}: {
  defaultGateway: string
  initialError?: string
  onConnected: (s: Session) => void
}) {
  const [gateway, setGateway] = useState(defaultGateway)
  const [mode, setMode] = useState<"password" | "token">("password")
  const [username, setUsername] = useState("")
  const [password, setPassword] = useState("")
  const [token, setToken] = useState("")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(initialError)
  const [gatewayPlaceholder, setGatewayPlaceholder] = useState("https://gateway.example.com")
  useEffect(() => { setGateway(defaultGateway) }, [defaultGateway])
  useEffect(() => { if (initialError) setError(initialError) }, [initialError])
  useEffect(() => {
    if (typeof window !== "undefined" && window.location?.origin?.startsWith("http")) {
      setGatewayPlaceholder(window.location.origin)
    }
  }, [])

  async function connect() {
    setError("")
    if (!gateway.trim()) {
      setError("请填写 Gateway 地址")
      return
    }
    setBusy(true)
    try {
      let session: Session
      if (mode === "password") {
        if (!username || !password) throw new Error("请填写用户名和密码")
        const r = await login(gateway, username, password)
        session = {
          gateway: r.gateway,
          username: r.username,
          isAdmin: r.isAdmin,
          tokenId: r.tokenId,
          issuedAt: r.issuedAt,
          expiresAt: r.expiresAt,
        }
      } else {
        if (!token.trim()) throw new Error("请粘贴 user token")
        session = await persistTokenSession(gateway, token.trim())
      }
      // 验证 token 有效性
      await fetchTargets(session)
      onConnected(session)
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="relative flex min-h-dvh items-center justify-center overflow-hidden bg-background p-4 text-foreground">
      <div aria-hidden className="hero-ambient pointer-events-none absolute inset-0 opacity-60" />
      <div className="relative w-full max-w-md">
        <div className="mb-8 flex flex-col items-center text-center">
          <h1 className="sr-only">DoOps Console</h1>
          <BrandStacked height={84} className="mb-5" />
          <p className="max-w-sm text-balance text-sm leading-relaxed text-muted-foreground">
            智能运维控制台 · 连接 doops-gateway 执行命令、自然语言运维与部署
          </p>
        </div>

        <Card className="card-surface p-6 sm:p-7">
          <form
            onSubmit={(e) => {
              e.preventDefault()
              void connect()
            }}
          >
            <Label htmlFor="login-gateway" className="mb-1.5 block">
              服务地址
            </Label>
            <Input
              id="login-gateway"
              aria-label="服务地址"
              value={gateway}
              onChange={(e) => setGateway(e.target.value)}
              placeholder={gatewayPlaceholder}
              className="mb-4 w-full font-mono"
            />

            <SegmentedControl
              value={mode}
              onChange={setMode}
              className="mb-4"
              ariaLabel="登录方式"
              options={[
                { value: "password", label: "账号密码" },
                { value: "token", label: "使用访问令牌" },
              ]}
            />

            {mode === "password" ? (
              <div className="flex flex-col gap-3">
                <Input
                  aria-label="用户名"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  placeholder="用户名"
                  autoComplete="username"
                  className="w-full"
                />
                <Input
                  aria-label="密码"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  type="password"
                  placeholder="密码"
                  autoComplete="current-password"
                  className="w-full"
                />
              </div>
            ) : (
              <Textarea
                aria-label="用户 Token"
                value={token}
                onChange={(e) => setToken(e.target.value)}
                placeholder="粘贴访问令牌"
                rows={3}
                className="min-h-24 w-full resize-none font-mono"
              />
            )}

            {error && (
              <StatusBanner tone="error" className="mt-3">
                {error}
              </StatusBanner>
            )}

            <Button
              type="submit"
              disabled={busy}
              variant="primary"
              className="mt-4 w-full"
            >
              <PlugIcon width={16} height={16} />
              {busy ? "登录中…" : "登录"}
            </Button>
          </form>
        </Card>

        <p className="mt-4 text-center text-xs">
          <Link href="/blog" className="text-primary underline underline-offset-4 transition-colors hover:text-foreground">
            查看博客 / Blog
          </Link>
        </p>
      </div>
    </main>
  )
}
