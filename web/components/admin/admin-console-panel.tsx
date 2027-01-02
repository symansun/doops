"use client"

import { useCallback, useEffect, useState } from "react"
import { assetGet } from "@/lib/assets/assets"
import type { AdminGrantFilterContext } from "@/lib/admin/authorization-links"
import type { Session, Target } from "@/lib/core/client"
import type { TargetRef } from "@/lib/console/console-refresh"
import { buildAdminSearch, parseAdminTab } from "@/lib/console/console-url"
import { ADMIN_TABS, ADMIN_TAB_GROUPS, type AdminTab } from "@/lib/console/console-views"
import { AdminConfigDispatch } from "./admin-config-dispatch"
import { GrantsView } from "./admin-grants-view"
import { InstancesView } from "./admin-instances-view"
import { AdminK8sRBACPanel } from "./admin-k8s-rbac-panel"
import { AdminModelPolicyPanel } from "./admin-model-policy-panel"
import { TokensView } from "./admin-tokens-view"
import { UsersView } from "./admin-users-view"
import AdminWebhooksPanel from "./admin-webhooks-panel"
import { PlatformAssetScope } from "../agent/agent-asset-scope"
import { AuditPanel } from "./audit-panel"
import { DeployGuideBody } from "../deploy/deploy-guide"
import { FleetUpgradeCenter } from "../deploy/fleet-upgrade-panel"
import { ProxyRoutesPanel } from "../deploy/proxy-routes-panel"
import { SensitiveFilterPanel } from "../agent/sensitive-filter-panel"
import { Select } from "../ui"

export { GrantsView, InstancesView, TokensView, UsersView }

export function AdminConsole({
  session,
  defaultTab = "instances",
  activeTab,
  onTabChange,
  targets = [],
  initialGrantContext,
  onEnterConsole,
  onOpenCredentials,
  onOpenTargetCredentials,
  onOpenTargetSkills,
}: {
  session: Session
  defaultTab?: AdminTab
  activeTab?: AdminTab
  onTabChange?: (next: AdminTab) => void
  targets?: Target[]
  initialGrantContext?: AdminGrantFilterContext | null
  onEnterConsole?: () => void
  onOpenCredentials?: () => void
  onOpenTargetCredentials?: (targetKey: string) => void
  onOpenTargetSkills?: (targetKey: string) => void
}) {
  const controlled = activeTab !== undefined && onTabChange !== undefined
  const [internalTab, setInternalTab] = useState<AdminTab>(() => {
    if (activeTab) return activeTab
    const search = typeof window !== "undefined" ? window.location?.search ?? "" : ""
    return search ? parseAdminTab(search) : defaultTab
  })
  const tab = controlled ? activeTab : internalTab

  // Cross-tab navigation context (e.g. from Instances -> Scope/Upgrade/Grants, Users -> Grants)
  const [scopeTargetKey, setScopeTargetKey] = useState("")
  const [upgradeTargetKey, setUpgradeTargetKey] = useState("")
  const [rbacTargetKey, setRbacTargetKey] = useState("")
  const [grantFilterUserId, setGrantFilterUserId] = useState(initialGrantContext?.userId ?? "")
  const [grantFilterCluster, setGrantFilterCluster] = useState(initialGrantContext?.cluster ?? "")
  const [grantFilterInstance, setGrantFilterInstance] = useState(initialGrantContext?.instance ?? "")
  const [grantAutoOpenCreate, setGrantAutoOpenCreate] = useState(Boolean(initialGrantContext?.autoOpenCreate))
  const [grantContextNonce, setGrantContextNonce] = useState(initialGrantContext?.nonce ?? 0)

  useEffect(() => {
    if (!initialGrantContext) return
    setGrantFilterUserId(initialGrantContext.userId ?? "")
    setGrantFilterCluster(initialGrantContext.cluster ?? "")
    setGrantFilterInstance(initialGrantContext.instance ?? "")
    setGrantAutoOpenCreate(Boolean(initialGrantContext.autoOpenCreate))
    setGrantContextNonce(initialGrantContext.nonce ?? Date.now())
  }, [initialGrantContext])

  // Standalone mode writes ?tab= to URL; embedded mode delegates to ConsoleShell.
  const changeTab = useCallback((next: AdminTab) => {
    if (controlled) {
      onTabChange(next)
      return
    }
    setInternalTab(next)
    if (typeof window === "undefined" || !window.location || !window.history) return
    const search = buildAdminSearch(window.location.search, next)
    if (search !== window.location.search) {
      window.history.pushState(null, "", `${window.location.pathname}${search}`)
    }
  }, [controlled, onTabChange])

  useEffect(() => {
    if (controlled || typeof window === "undefined" || !window.addEventListener) return
    function onPopState() {
      setInternalTab(parseAdminTab(window.location?.search ?? ""))
    }
    window.addEventListener("popstate", onPopState)
    return () => window.removeEventListener("popstate", onPopState)
  }, [controlled])

  return (
    <div className="flex min-h-0 flex-1 flex-col md:flex-row">
      {/* Narrow viewport switcher */}
      <div className="border-b bg-card/60 px-4 py-2.5 md:hidden">
        <label className="flex items-center gap-2 text-xs text-muted-foreground">
          <span className="shrink-0 font-medium">管理模块</span>
          <Select
            aria-label="平台管理功能"
            scale="sm"
            value={tab}
            onChange={(e) => changeTab(e.target.value as AdminTab)}
            className="flex-1"
          >
            {ADMIN_TAB_GROUPS.map(([groupId, groupLabel]) => (
              <optgroup key={groupId} label={groupLabel}>
                {ADMIN_TABS.filter((item) => item.group === groupId).map((item) => (
                  <option key={item.id} value={item.id}>{item.label}</option>
                ))}
              </optgroup>
            ))}
          </Select>
        </label>
      </div>

      {/* Desktop grouped sub-navigation */}
      <nav
        aria-label="平台管理功能"
        className="hidden w-52 shrink-0 overflow-y-auto border-r bg-card/40 p-3 md:flex md:flex-col md:gap-4"
      >
        {ADMIN_TAB_GROUPS.map(([groupId, groupLabel]) => {
          const items = ADMIN_TABS.filter((item) => item.group === groupId)
          if (!items.length) return null
          return (
            <div key={groupId} className="space-y-1">
              <p className="px-2.5 text-2xs font-semibold tracking-wider text-muted-foreground uppercase">
                {groupLabel}
              </p>
              <div className="flex flex-col gap-0.5">
                {items.map((item) => {
                  const active = item.id === tab
                  return (
                    <button
                      key={item.id}
                      type="button"
                      aria-current={active ? "page" : undefined}
                      onClick={() => changeTab(item.id)}
                      className={`flex w-full items-center rounded-md px-2.5 py-1.5 text-left text-sm transition-colors ${
                        active
                          ? "bg-primary/10 font-medium text-primary"
                          : "text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                      }`}
                    >
                      <span className="truncate">{item.label}</span>
                    </button>
                  )
                })}
              </div>
            </div>
          )
        })}
      </nav>

      <div className="min-h-0 min-w-0 flex-1 overflow-auto">
        {tab === "instances" && (
          <InstancesView
            session={session}
            onOpenScope={(key) => {
              setScopeTargetKey(key)
              changeTab("scope")
            }}
            onOpenGrants={({ cluster, instance }) => {
              setGrantFilterUserId("")
              setGrantFilterCluster(cluster)
              setGrantFilterInstance(instance)
              setGrantAutoOpenCreate(false)
              setGrantContextNonce(Date.now())
              changeTab("grants")
            }}
            onOpenUpgrade={(key) => {
              setUpgradeTargetKey(key)
              changeTab("upgrade")
            }}
            onOpenModelPolicy={() => changeTab("model-policy")}
            onOpenTargetCredentials={onOpenTargetCredentials}
            onOpenTargetSkills={onOpenTargetSkills}
            onOpenK8sRBAC={(key) => {
              setRbacTargetKey(key)
              changeTab("k8s-rbac")
            }}
          />
        )}
        {tab === "scope" && <AdminAssetScope initialTargetKey={scopeTargetKey} />}
        {tab === "onboard" && (
          <div className="min-h-0 flex-1">
            <DeployGuideBody onEnterConsole={onEnterConsole ?? (() => { window.location.assign("/console") })} />
          </div>
        )}
        {tab === "upgrade" && (
          <AdminAgentUpgrade session={session} initialTargetKey={upgradeTargetKey} />
        )}
        {tab === "users" && (
          <UsersView
            session={session}
            onInspectGrants={(uid, openCreate = false) => {
              setGrantFilterCluster("")
              setGrantFilterInstance("")
              setGrantFilterUserId(uid)
              setGrantAutoOpenCreate(openCreate)
              setGrantContextNonce(Date.now())
              changeTab("grants")
            }}
          />
        )}
        {tab === "grants" && (
          <GrantsView
            session={session}
            initialUserId={grantFilterUserId}
            initialCluster={grantFilterCluster}
            initialInstance={grantFilterInstance}
            autoOpenCreate={grantAutoOpenCreate}
            contextNonce={grantContextNonce}
            onOpenTargetCredentials={onOpenTargetCredentials}
            onOpenTargetSkills={onOpenTargetSkills}
            onOpenK8sRBAC={(key) => {
              setRbacTargetKey(key)
              changeTab("k8s-rbac")
            }}
          />
        )}
        {tab === "k8s-rbac" && (
          <AdminK8sRBACPanel
            session={session}
            targets={targets}
            initialTargetKey={rbacTargetKey}
            onOpenGrants={(ctx) => {
              setGrantFilterUserId(ctx.userId ?? "")
              setGrantFilterCluster(ctx.cluster ?? "")
              setGrantFilterInstance(ctx.instance ?? "")
              setGrantAutoOpenCreate(Boolean(ctx.autoOpenCreate))
              setGrantContextNonce(ctx.nonce ?? Date.now())
              changeTab("grants")
            }}
          />
        )}
        {tab === "tokens" && <TokensView session={session} />}
        {tab === "model-policy" && (
          <AdminModelPolicyPanel session={session} onOpenCredentials={onOpenCredentials} />
        )}
        {tab === "sensitive" && <SensitiveFilterPanel session={session} />}
        {tab === "config" && <AdminConfigDispatch session={session} />}
        {tab === "proxy" && <ProxyRoutesPanel session={session} />}
        {tab === "webhooks" && <AdminWebhooksPanel session={session} />}
        {tab === "audit" && <AuditPanel session={session} target={null} defaultScope="global" />}
      </div>
    </div>
  )
}

function AdminAssetScope({ initialTargetKey = "" }: { initialTargetKey?: string }) {
  const [targets, setTargets] = useState<TargetRef[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState("")
  useEffect(() => {
    let active = true
    assetGet<{targets: TargetRef[]}>("workspace", new URLSearchParams({view: "targets"}))
      .then(data => { if (active) setTargets(data.targets) })
      .catch(err => { if (active) setError(err.message) })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [])
  return (
    <section className="p-4">
      <PlatformAssetScope targets={targets} loading={loading} error={error} initialTargetKey={initialTargetKey} />
    </section>
  )
}

function AdminAgentUpgrade({
  session,
  initialTargetKey = "",
}: {
  session: Session
  initialTargetKey?: string
}) {
  return <FleetUpgradeCenter session={session} initialTargetKey={initialTargetKey} />
}
