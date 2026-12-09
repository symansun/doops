"use client"

import dynamic from "next/dynamic"
import { sessionIsAdmin, type Session, type Target } from "@/lib/client"
import { DEPLOY_SECTIONS, type DeploySection } from "@/lib/console-views"
import { AgentUpgradePanel } from "./agent-upgrade-panel"
import { DeployGuideBody } from "./deploy-guide"
import { Badge, PageHeader, StatusBanner } from "./ui"

const CicdGuide = dynamic(() => import("./cicd-guide").then((m) => m.CicdGuide), {
  loading: () => <div role="status" className="p-6 text-sm text-muted-foreground">正在加载 CI/CD 接入指引…</div>,
})
const WorkloadDeployPanel = dynamic(() => import("./workload-deploy-panel").then((m) => m.WorkloadDeployPanel), {
  loading: () => <div role="status" className="p-6 text-sm text-muted-foreground">正在加载发布工作负载…</div>,
})

// The list lives in lib/console-views.ts because the header navigation renders
// the same sections; the view only needs to know which ones require a target.

export function DeployView({ section, onSection, session, target, kubernetesAvailable, sessionId, onEnterConsole, onOpenCredentials }: {
  section: DeploySection
  onSection: (section: DeploySection) => void
  session: Session
  target: Target | null
  kubernetesAvailable?: boolean
  sessionId: string
  onEnterConsole: () => void
  // Only passed for platform admins: where the target's modelProvider binding is configured.
  onOpenCredentials?: () => void
}) {
  const isAdmin = sessionIsAdmin(session)
  const fallbackSection: DeploySection = isAdmin ? "onboard" : "cicd"
  const active = !target && DEPLOY_SECTIONS.find((item) => item.id === section)?.needsTarget ? fallbackSection : section

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PageHeader
        title="交付中心"
        description={isAdmin ? "首次接入和升级 Agent，发布 Kubernetes 工作负载，或配置外部 CI/CD 连接。" : "发布 Kubernetes 工作负载或查看外部 CI/CD 接入方式。"}
        className="shrink-0 border-b bg-card/60 px-4 py-3 sm:px-6"
        badge={
          target ? (
            <Badge variant="outline" className="font-mono">
              {target.cluster}/{target.instance}
            </Badge>
          ) : (
            <Badge variant="outline">{isAdmin ? "平台级流程" : "交付流程"}</Badge>
          )
        }
      />
      {!isAdmin && (active === "upgrade" || active === "onboard") ? (
        <div className="p-4"><StatusBanner tone="warning">仅平台管理员可访问该页面。</StatusBanner></div>
      ) : section === "workload" && kubernetesAvailable === false ? (
        <div className="p-4"><StatusBanner tone="warning">当前目标没有可用的 Kubernetes 集群，无法通过 Helm 发布工作负载。</StatusBanner></div>
      ) : active === "workload" && target ? (
        <WorkloadDeployPanel key={`workload-${target.key}`} session={session} target={target}
          onOpenCredentials={onOpenCredentials} onOpenUpgrade={isAdmin ? () => onSection("upgrade") : undefined} />
      ) : active === "upgrade" && target ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <AgentUpgradePanel key={target.key} session={session} target={target} sessionId={sessionId} />
        </div>
      ) : active === "cicd" ? (
        <div className="min-h-0 flex-1 overflow-y-auto"><CicdGuide session={session} embedded /></div>
      ) : (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <DeployGuideBody onEnterConsole={onEnterConsole} />
        </div>
      )}
    </div>
  )
}
