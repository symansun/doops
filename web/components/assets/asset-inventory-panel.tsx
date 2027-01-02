"use client"

import dynamic from "next/dynamic"
import { useRef, useState, type ReactNode } from "react"
import { buildBusinessDeploymentPrompt, buildBusinessWebsitePrompt, buildK8sNamespacePrompt, buildMachineAssetPrompt } from "@/lib/assets/asset-agent-link"
import { assetGet } from "@/lib/assets/assets"
import { ASSET_LEDGER_SECTIONS } from "@/lib/console/console-views"
import { fetchTargets, sessionIsAdmin, type Session, type Target } from "@/lib/core/client"
import { canNavigateDestination } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { Button, ConsolePage } from "../ui"

const assetPluginLoading = (label: string) => () => (
  <div role="status" className="flex min-h-48 items-center justify-center p-6 text-sm text-muted-foreground">
    正在加载{label}…
  </div>
)

const MachineAssetsPanel = dynamic(() => import("../machines/machine-assets-panel").then((m) => m.MachineAssetsPanel), { loading: assetPluginLoading("机器资产") })
const ClusterAssetsPanel = dynamic(() => import("./cluster-assets-panel").then((m) => m.ClusterAssetsPanel), { loading: assetPluginLoading("集群资产") })
const BusinessAssetsPanel = dynamic(() => import("./business-assets-panel").then((m) => m.BusinessAssetsPanel), { loading: assetPluginLoading("业务系统") })

type TargetTab = "overview" | "credentials" | "k8s" | "monitor" | "terminal" | "ask"
export type MachinePage = {
  section: "machines"; machineId: string; query?: string; tags?: string[]; kind?: "all" | "physical" | "vm"; nodesOpen?: boolean; page?: number; pageSize?: number
}
export type ClusterSourcePage = {
  section: "clusters"; source: { assetId: string; cluster: string; instance: string; namespace?: string }
  query: string; expanded: string[]
}
type TargetOrigin = (MachinePage | ClusterSourcePage) & { returnTab?: TargetTab }
type LedgerSection = "machines" | "clusters" | "systems"
export type ClusterListState = Pick<ClusterSourcePage, "query" | "expanded">
export type SystemFocus =
  | { systemId: string; siteUrl?: string; siteTarget?: Pick<Target, "cluster" | "instance">; target?: never }
  | { target: Pick<Target, "cluster" | "instance">; systemId?: never; siteUrl?: never; siteTarget?: never }
export type AssetPage = { section: LedgerSection } | { section: "systems"; focusSystem: SystemFocus } | ({ section: "clusters" } & ClusterListState) | TargetOrigin

export function assetReturnLabel(page: AssetPage): string {
  if ("machineId" in page) return `返回机器 ${page.machineId}`
  if ("source" in page) {
    const { assetId, cluster, instance, namespace } = page.source
    return `返回集群 ${assetId} · ${cluster}/${instance}${namespace ? ` · ${namespace}` : ""}`
  }
  return `返回${ASSET_LEDGER_SECTIONS.find(item => item.id === page.section)!.label}`
}

type TargetAction = { target?: Target; tab: TargetTab; origin: TargetOrigin; label: string }
export type RenderAssetTargetAction = (action: TargetAction) => ReactNode
type OpenTarget = (target: Target, tab: TargetTab, namespace: string | undefined, origin: AssetPage) => void

function actionKey(origin: TargetOrigin, tab: TargetTab) {
  return JSON.stringify(origin.section === "machines" ? [tab, "machines", origin.machineId]
    : [tab, "clusters", origin.source.assetId, origin.source.cluster, origin.source.instance, origin.source.namespace])
}

async function verifyTarget(
  session: Session,
  target: Target,
  origin: TargetOrigin,
  options?: { allowOffline?: boolean; directory?: Target[] },
) {
  const matchesTarget = (item: { cluster?: string; instance?: string }) => item.cluster === target.cluster && item.instance === target.instance
  const binding = origin.section === "machines"
    ? assetGet<{ machines: { asset_id: string; cluster?: string; instance?: string }[] }>("machines")
      .then(({ machines }) => machines.some(row => row.asset_id === origin.machineId && matchesTarget(row)))
    : assetGet<{ clusters: { asset_id: string; cluster: string; instance: string; namespaces: { name: string }[] }[] }>("clusters")
      .then(({ clusters }) => clusters.some(row => row.asset_id === origin.source.assetId && matchesTarget(row) &&
        (!origin.source.namespace || row.namespaces.some(ns => ns.name === origin.source.namespace))))
  const [visible, bound] = await Promise.all([fetchTargets(session), binding])
  if (!bound) throw new Error("资产关联或可见范围已变化。请刷新资产列表。")
  const online = visible.find(item => matchesTarget(item) && item.status !== "offline")
  if (online) return online
  if (options?.allowOffline) {
    return options.directory?.find(matchesTarget) ?? { ...target, status: "offline" }
  }
  throw new Error("目标已离线或当前账号无权访问。请刷新资产列表。")
}

function TargetActionButton({ target, label, disabledReason, restoreFocus, enter }: {
  target?: Target; label: string; disabledReason?: string; restoreFocus: (button: HTMLButtonElement) => void
  enter: (button: HTMLButtonElement) => Promise<void>
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const blocked = !target || busy || Boolean(disabledReason)
  return <span className="inline-flex flex-col items-start gap-1">
    <Button ref={button => { if (button) restoreFocus(button) }} size="sm" disabled={blocked} title={disabledReason} onClick={async event => {
      setBusy(true)
      setError("")
      try { await enter(event.currentTarget) } catch (reason) { setError(reason instanceof Error ? reason.message : String(reason)) }
      finally { setBusy(false) }
    }}>{busy ? "正在核验…" : label}</Button>
    {error && <span role="alert" className="text-xs text-destructive">{error}</span>}
  </span>
}

export function AssetInventory({
  session,
  targets,
  directory,
  selectedTarget,
  page,
  onOpenTarget,
  onOpenWebsite,
  onAskAsset,
  onOpenDirectK8s,
  pluginState,
  onOpenAutomation,
}: {
  session: Session
  targets: Target[]
  directory: Target[]
  selectedTarget?: Target | null
  page: AssetPage
  onOpenTarget: OpenTarget
  onOpenWebsite?: (target: Target, domain: string, origin: AssetPage) => void
  onAskAsset?: (target: Target, prompt: string, origin: AssetPage) => void
  onOpenDirectK8s?: (target: Target) => void
  pluginState?: PluginStateResponse | null
  onOpenAutomation?: (opts?: { sub?: "schedules" | "runs" | "bg"; runId?: string; scheduleId?: string }) => void
}) {
  const [initialAction] = useState(() => "returnTab" in page && page.returnTab
    ? actionKey(page, page.returnTab) : undefined)
  const returnFocus = useRef(initialAction)
  const attempt = useRef(0)
  const renderTargetAction: RenderAssetTargetAction = ({ target, tab, origin, label }) => {
    const key = actionKey(origin, tab)
    const navCheck = canNavigateDestination({ view: "console", tab }, pluginState, {
      kubernetesAvailable: target?.kubernetes_available,
    })
    return <TargetActionButton key={key} target={target} label={label} disabledReason={navCheck.ok ? undefined : navCheck.reason} restoreFocus={button => {
      if (returnFocus.current === key) {
        returnFocus.current = undefined
        button.scrollIntoView({ block: "nearest" })
        button.focus({ preventScroll: true })
      }
    }} enter={async trigger => {
      if (!target || !navCheck.ok) return
      const current = ++attempt.current
      const verified = await verifyTarget(session, target, origin, {
        allowOffline: tab === "monitor",
        directory,
      })
      if (current === attempt.current && trigger.isConnected) {
        onOpenTarget(verified, tab, origin.section === "clusters" ? origin.source.namespace : undefined, { ...origin, returnTab: tab })
      }
    }} />
  }
  const isAdmin = sessionIsAdmin(session)
  const automationAllowed = canNavigateDestination({ view: "console", tab: "tasks" }, pluginState, { isAdmin }).ok
  const openAutomationRun = automationAllowed && onOpenAutomation
    ? (runId?: string) => {
        onOpenAutomation(runId ? { sub: "runs", runId } : { sub: "schedules" })
      }
    : undefined

  // A changed online set invalidates previous reads. Gateway may still return authorized offline assets.
  const scope = isAdmin ? "admin" : JSON.stringify(targets
    .filter((target) => target.status !== "offline")
    .map(({ cluster, instance }) => JSON.stringify([cluster, instance])).sort())

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <ConsolePage key={JSON.stringify([scope, page.section, page])}>
        {page.section === "machines" && (
          <MachineAssetsPanel
            initialPage={"machineId" in page ? page : undefined}
            session={session}
            targets={targets}
            directory={directory}
            renderTargetAction={renderTargetAction}
            onOpenInspection={openAutomationRun}
            onAskMachine={onAskAsset ? (machine, target) => onAskAsset(target, buildMachineAssetPrompt(machine), page) : undefined}
          />
        )}
        {page.section === "clusters" && (
          <ClusterAssetsPanel
            session={session}
            targets={targets}
            selectedTarget={selectedTarget}
            onOpenTargetK8s={onOpenDirectK8s}
            onOpenNamespaceK8s={(target, namespace, origin) => onOpenTarget(target, "k8s", namespace, origin)}
            onAskNamespace={
              onAskAsset
                ? (target, clusterName, namespace, systemNames, origin) =>
                    onAskAsset(target, buildK8sNamespacePrompt(clusterName, namespace, systemNames), origin)
                : undefined
            }
            onOpenInspection={openAutomationRun}
            initialPage={"query" in page ? page : undefined}
            renderTargetAction={renderTargetAction}
          />
        )}
        {page.section === "systems" && (
          <BusinessAssetsPanel
            focusSystem={"focusSystem" in page ? page.focusSystem : undefined}
            directory={directory}
            onOpenInspection={openAutomationRun}
            session={session}
            targets={targets}
            onOpenWorkspace={selectedTarget && selectedTarget.status !== "offline" && onOpenWebsite
              ? () => onOpenWebsite(selectedTarget, "", page)
              : undefined}
            onOpenDeployment={(system, dep, target, tab) => {
              if (tab === "ask" && onAskAsset) {
                onAskAsset(target, buildBusinessDeploymentPrompt(system, dep), page)
                return
              }
              onOpenTarget(target, tab, tab === "k8s" ? dep.namespace : undefined, page)
            }}
            onOpenWebsite={(system, website, target, mode) => {
              if (mode === "ask" && onAskAsset) {
                onAskAsset(target, buildBusinessWebsitePrompt(system, website), page)
                return
              }
              onOpenWebsite?.(target, website.domain, page)
            }}
          />
        )}
      </ConsolePage>
    </div>
  )
}
