"use client"

import Link from "next/link"
import { useEffect, useState } from "react"
import {
  fetchAMPAuthConfig,
  fetchTargets,
  login,
  loginWithAMP,
  persistTokenSession,
  type AMPAuthConfig,
  type Session,
} from "@/lib/core/client"
import { PlugIcon } from "../shared/icons"
import { BrandStacked } from "../shared/brand"
import { Badge, Button, Card, Input, Label, SegmentedControl, StatusBanner, Textarea } from "../ui"

type LoginMode = "amp" | "password" | "token"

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
  const [mode, setMode] = useState<LoginMode>("password")
  const [ampConfig, setAmpConfig] = useState<AMPAuthConfig | null>(null)
  const [ampSessionToken, setAmpSessionToken] = useState("")
  const [ampUseTokenExchange, setAmpUseTokenExchange] = useState(false)
  const [showEmergencyLocal, setShowEmergencyLocal] = useState(false)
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

  useEffect(() => {
    const trimmed = gateway.trim()
    if (!trimmed) {
      setAmpConfig(null)
      return
    }
    let cancelled = false
    const timer = window.setTimeout(() => {
      void fetchAMPAuthConfig(trimmed).then((cfg) => {
        if (cancelled) return
        setAmpConfig(cfg)
        if (cfg.enabled) {
          setMode("amp")
          setShowEmergencyLocal(false)
        } else {
          setMode((prev) => (prev === "amp" ? "password" : prev))
        }
      }).catch(() => {
        if (!cancelled) setAmpConfig(null)
      })
    }, 150)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [gateway])

  const ampEnabled = ampConfig?.enabled === true
  const localLoginMode = ampConfig?.local_login_mode || "all"

  const modeOptions: { value: LoginMode; label: string }[] = ampEnabled
    ? (localLoginMode === "all"
      ? [
          { value: "amp", label: ampConfig?.display_name || "AMP 登录" },
          { value: "password", label: "本地账号" },
          { value: "token", label: "访问令牌" },
        ]
      : [
          { value: "amp", label: ampConfig?.display_name || "AMP 登录" },
          { value: "token", label: "访问令牌" },
        ])
    : [
        { value: "password", label: "账号密码" },
        { value: "token", label: "使用访问令牌" },
      ]

  async function connect() {
    setError("")
    if (!gateway.trim()) {
      setError("请填写 Gateway 地址")
      return
    }
    setBusy(true)
    try {
      let session: Session
      if (mode === "amp" && ampEnabled) {
        if (ampUseTokenExchange) {
          if (!ampSessionToken.trim()) throw new Error("请粘贴 AMP 会话令牌")
          session = await loginWithAMP(gateway, { session_token: ampSessionToken.trim() })
        } else {
          if (!username || !password) throw new Error("请填写 AMP 用户名和密码")
          session = await loginWithAMP(gateway, { username, password })
        }
      } else if (mode === "password") {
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
              value={mode === "password" && ampEnabled && localLoginMode === "admin_only" ? "amp" : mode}
              onChange={(next) => {
                setShowEmergencyLocal(false)
                setMode(next)
              }}
              className="mb-4"
              ariaLabel="登录方式"
              options={modeOptions}
            />

            {mode === "amp" && ampEnabled ? (
              <div className="flex flex-col gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                  <div className="flex items-center gap-1.5">
                    <Badge variant="primary">AMP · {ampConfig?.app_code || "DOOPS"}</Badge>
                    {ampConfig?.target_grant_mode === "amp_sync" ? (
                      <Badge variant="outline">角色与目标同步</Badge>
                    ) : (
                      <Badge variant="outline">角色同步</Badge>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => setAmpUseTokenExchange((v) => !v)}
                    className="text-xs text-primary underline underline-offset-4 hover:text-foreground"
                  >
                    {ampUseTokenExchange ? "改用 AMP 账号密码" : "使用 AMP 会话令牌"}
                  </button>
                </div>

                {ampUseTokenExchange ? (
                  <Textarea
                    aria-label="AMP 会话令牌"
                    value={ampSessionToken}
                    onChange={(e) => setAmpSessionToken(e.target.value)}
                    placeholder="粘贴 AMP sessionToken"
                    rows={3}
                    className="min-h-24 w-full resize-none font-mono"
                  />
                ) : (
                  <>
                    <Input
                      aria-label="AMP 用户名"
                      value={username}
                      onChange={(e) => setUsername(e.target.value)}
                      placeholder="AMP 账号"
                      autoComplete="username"
                      className="w-full"
                    />
                    <Input
                      aria-label="AMP 密码"
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      type="password"
                      placeholder="AMP 密码"
                      autoComplete="current-password"
                      className="w-full"
                    />
                  </>
                )}
              </div>
            ) : mode === "password" ? (
              <div className="flex flex-col gap-3">
                {ampEnabled && localLoginMode === "admin_only" && (
                  <p className="text-xs text-muted-foreground">
                    应急本地登录仅限 DoOps 平台管理员账号使用
                  </p>
                )}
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
              {busy ? "登录中…" : mode === "amp" && ampEnabled ? `使用 ${ampConfig?.display_name || "AMP"} 登录` : "登录"}
            </Button>

            {ampEnabled && localLoginMode === "admin_only" && (
              <div className="mt-3 text-center">
                <button
                  type="button"
                  onClick={() => {
                    const next = !showEmergencyLocal
                    setShowEmergencyLocal(next)
                    setMode(next ? "password" : "amp")
                    setError("")
                  }}
                  className="text-xs text-muted-foreground underline underline-offset-4 transition-colors hover:text-foreground"
                >
                  {showEmergencyLocal ? "返回 AMP 统一登录" : "应急管理员本地登录"}
                </button>
              </div>
            )}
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
