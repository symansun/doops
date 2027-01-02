"use client"

import Link from "next/link"
import { useEffect, useState } from "react"
import { AuthzLoginView } from "@cn.l8ai/amp-auth-react"
import "@cn.l8ai/amp-auth-react/login/style.css"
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
import { Button, Card, Input, Label, SegmentedControl, StatusBanner, Textarea } from "../ui"

const AMP_SESSION_TOKEN_KEY = "authzAppSessionToken"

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
  const [ampConfig, setAmpConfig] = useState<AMPAuthConfig | null>(null)
  const [ampChecked, setAmpChecked] = useState(false)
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
      setAmpChecked(true)
      return
    }
    let cancelled = false
    void fetchAMPAuthConfig(trimmed).then((cfg) => {
      if (cancelled) return
      setAmpConfig(cfg)
      setAmpChecked(true)
      if (!cfg.enabled) {
        setShowEmergencyLocal(false)
      }
    }).catch(() => {
      if (!cancelled) {
        setAmpConfig(null)
        setAmpChecked(true)
      }
    })
    return () => {
      cancelled = true
    }
  }, [gateway])

  const ampEnabled = ampConfig?.enabled === true
  const localLoginMode = ampConfig?.local_login_mode || "all"

  async function exchangeAMPSession() {
    setError("")
    const ampToken = typeof window !== "undefined"
      ? (window.localStorage.getItem(AMP_SESSION_TOKEN_KEY) || "").trim()
      : ""
    if (!ampToken) {
      setError("AMP 会话令牌缺失，请重新登录")
      return
    }
    setBusy(true)
    try {
      const session = await loginWithAMP(gateway.trim(), { session_token: ampToken })
      await fetchTargets(session)
      onConnected(session)
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function connectLocal() {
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
      await fetchTargets(session)
      onConnected(session)
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  // Official AMP SDK takeover view when AMP auth plugin is enabled.
  if (ampEnabled && !showEmergencyLocal) {
    return (
      <div className="relative min-h-dvh bg-background text-foreground">
        {error && (
          <div className="mx-auto max-w-md px-4 pt-4">
            <StatusBanner tone="error">{error}</StatusBanner>
          </div>
        )}
        <AuthzLoginView
          appCode={ampConfig?.app_code || "DOOPS"}
          apiBaseUrl="/api/v1"
          tenantId={ampConfig?.tenant_id}
          returnTo="/console"
          loginVariant="INNER"
          locale="zh-CN"
          autoNavigate={false}
          onSuccess={() => {
            void exchangeAMPSession()
          }}
          onError={(err) => {
            setError(err instanceof Error ? err.message : "AMP 登录失败")
          }}
        />
        {localLoginMode !== "disabled" && (
          <div className="pb-6 text-center">
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                setError("")
                setShowEmergencyLocal(true)
              }}
              className="text-xs text-muted-foreground underline underline-offset-4 transition-colors hover:text-foreground"
            >
              {localLoginMode === "admin_only" ? "应急管理员本地登录 / 访问令牌" : "切换本地账号 / 访问令牌"}
            </button>
          </div>
        )}
      </div>
    )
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
              void connectLocal()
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
                { value: "password", label: ampEnabled && localLoginMode === "admin_only" ? "应急管理员" : "账号密码" },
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
              disabled={busy || !ampChecked}
              variant="primary"
              className="mt-4 w-full"
            >
              <PlugIcon width={16} height={16} />
              {busy ? "登录中…" : "登录"}
            </Button>

            {ampEnabled && (
              <div className="mt-3 text-center">
                <button
                  type="button"
                  onClick={() => {
                    setError("")
                    setShowEmergencyLocal(false)
                  }}
                  className="text-xs text-primary underline underline-offset-4 transition-colors hover:text-foreground"
                >
                  返回 AMP 统一登录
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
