"use client"

import { useEffect } from "react"
import {
  CONSOLE_HOME,
  CONSOLE_NAV_GROUPS,
  consoleNavGroupOf,
  type AssetArea,
  type CatalogKind,
  type ConsoleNavEntry,
  type ConsoleView,
  type DeploySection,
  type ExtensionArea,
  type ObservabilityArea,
  type TargetTab,
} from "@/lib/console/console-views"
import { resolveConsoleNavItems } from "@/lib/plugins/resolver"
import type { PluginStateResponse } from "@/lib/plugins/types"
import { ActivityIcon } from "../shared/icons"
import { CONSOLE_NAV_ICONS } from "../plugins/registry"
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  Skeleton,
} from "../ui"

export interface ConsoleNavBadge {
  count: number
  tone: "danger" | "warning"
  label: string
}

export function ConsoleNav({
  view,
  tab,
  assetArea,
  observabilityArea,
  extensionArea,
  deploySection,
  catalogKind,
  pluginId,
  isAdmin,
  hasTarget,
  kubernetesAvailable,
  pluginState,
  pluginsReady = true,
  navBadges,
  onNavigate,
  mobileOpen,
  onDismiss,
}: {
  view: ConsoleView
  tab: TargetTab
  assetArea: AssetArea
  observabilityArea: ObservabilityArea
  extensionArea: ExtensionArea
  deploySection: DeploySection
  catalogKind: CatalogKind
  pluginId?: string
  isAdmin: boolean
  hasTarget: boolean
  kubernetesAvailable?: boolean
  pluginState?: PluginStateResponse | null
  pluginsReady?: boolean
  navBadges?: Partial<Record<string, ConsoleNavBadge>>
  onNavigate: (entry: ConsoleNavEntry) => void
  mobileOpen: boolean
  onDismiss: () => void
}) {
  const resolvedItems = resolveConsoleNavItems({
    isAdmin,
    hasTarget,
    kubernetesAvailable,
    pluginState,
    pluginsReady,
  })

  // Auto-dismiss mobile drawer if viewport expands past md breakpoint.
  useEffect(() => {
    if (!mobileOpen || typeof window === "undefined") return
    const desktop = window.matchMedia("(min-width: 768px)")
    const handleWidth = () => {
      if (desktop.matches) onDismiss()
    }
    handleWidth()
    desktop.addEventListener("change", handleWidth)
    return () => desktop.removeEventListener("change", handleWidth)
  }, [mobileOpen, onDismiss])

  function isActive(entry: ConsoleNavEntry) {
    const { destination } = entry
    if (entry.id === "plugin-center" && view === "plugin") return true
    if (entry.id === "overview" && view === "console" && tab.startsWith("plugin:")) return true
    if (view === "console" && destination.view === "assets" && destination.area === "clusters" && tab === "k8s") return true
    if (view === "console" && destination.view === "catalog") return destination.kind === tab
    if (destination.view !== view) return false
    switch (destination.view) {
      case "home": return true
      case "console": return destination.tab === tab
      case "assets": return destination.area === assetArea
      case "observability": return destination.area === observabilityArea
      case "security": return true
      case "extensions": return destination.area === extensionArea
      case "deploy": return destination.section === deploySection
      case "catalog": return destination.kind === catalogKind
      case "plugin": return destination.pluginId === pluginId
      case "admin": return true
    }
  }

  function renderNavItem(
    { entry, icon, disabled, disabledReason }: (typeof resolvedItems)[number],
    mobile: boolean,
  ) {
    const Icon = (icon && CONSOLE_NAV_ICONS[icon]) || CONSOLE_NAV_ICONS[entry.id] || ActivityIcon
    const title = disabled
      ? disabledReason
      : entry.id === "terminal"
        ? "高级：直接执行 shell 命令"
        : entry.id === "credentials"
          ? "平台级与个人凭据目录（目标工作台内可查看当前目标绑定凭据）"
          : undefined
    const badge = navBadges?.[entry.id]
    return (
      <SidebarMenuItem key={entry.id}>
        <SidebarMenuButton
          size={mobile ? "touch" : "default"}
          disabled={disabled}
          isActive={isActive(entry)}
          title={badge ? `${entry.label} · ${badge.label}` : title}
          onClick={() => {
            if (mobile) onDismiss()
            onNavigate(entry)
          }}
        >
          <Icon width={16} height={16} aria-hidden="true" className="shrink-0" />
          <span className="truncate">{entry.label}</span>
          {badge && badge.count > 0 && (
            <span
              aria-label={badge.label}
              className={`ml-auto inline-flex min-w-5 shrink-0 items-center justify-center rounded-full px-1.5 py-0.5 font-mono text-2xs font-semibold leading-none ${
                badge.tone === "danger"
                  ? "bg-destructive text-destructive-foreground"
                  : "bg-warning/20 text-warning"
              }`}
            >
              {badge.count > 99 ? "99+" : badge.count}
            </span>
          )}
        </SidebarMenuButton>
      </SidebarMenuItem>
    )
  }

  function menu(mobile: boolean) {
    const pinnedHome = resolvedItems.filter((item) => item.entry.destination.view === CONSOLE_HOME)
    return (
      <SidebarContent aria-label="主导航">
        {pinnedHome.length > 0 && (
          <SidebarGroup className="pb-1">
            <SidebarMenu>
              {pinnedHome.map((item) => renderNavItem(item, mobile))}
            </SidebarMenu>
          </SidebarGroup>
        )}
        {CONSOLE_NAV_GROUPS.map(([id, label]) => {
          const items = resolvedItems.filter((item) => consoleNavGroupOf(item.entry) === id)
          if (!items.length) return null
          return (
            <SidebarGroup aria-label={label} key={id}>
              <SidebarGroupLabel>{label}</SidebarGroupLabel>
              <SidebarMenu>
                {items.map((item) => renderNavItem(item, mobile))}
              </SidebarMenu>
            </SidebarGroup>
          )
        })}
        {!pluginsReady && (
          <SidebarGroup role="status" aria-label="正在加载功能插件导航" className="space-y-1.5 px-2 py-2">
            <Skeleton className="h-3 w-16" />
            <Skeleton className="h-7 w-full" />
            <Skeleton className="h-7 w-5/6" />
            <Skeleton className="h-7 w-4/5" />
          </SidebarGroup>
        )}
      </SidebarContent>
    )
  }

  return (
    <>
      <Sidebar>{menu(false)}</Sidebar>
      <Sheet open={mobileOpen} onOpenChange={(open) => { if (!open) onDismiss() }}>
        <SheetContent
          side="left"
          id="console-nav-drawer"
          aria-label="控制台菜单"
          className="border-sidebar-border bg-sidebar p-0 text-sidebar-foreground"
        >
          <SheetHeader className="border-sidebar-border">
            <SheetTitle className="text-sidebar-foreground">功能菜单</SheetTitle>
          </SheetHeader>
          {menu(true)}
        </SheetContent>
      </Sheet>
    </>
  )
}
