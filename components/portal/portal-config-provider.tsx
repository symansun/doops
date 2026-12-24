"use client"

import { createContext, useContext } from "react"
import { DEFAULT_PORTAL_PUBLIC_CONFIG, type PortalPublicConfig } from "@/lib/portal/portal-config"

const PortalConfigContext = createContext<PortalPublicConfig>(DEFAULT_PORTAL_PUBLIC_CONFIG)

export function PortalConfigProvider({
  config,
  children,
}: {
  config: PortalPublicConfig
  children: React.ReactNode
}) {
  return (
    <PortalConfigContext.Provider value={config}>
      {children}
    </PortalConfigContext.Provider>
  )
}

export function usePortalConfig(): PortalPublicConfig {
  return useContext(PortalConfigContext)
}
