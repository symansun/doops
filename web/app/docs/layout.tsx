import type { Metadata } from "next"
import { SiteFooter, SiteHeader } from "@/components/portal/site-chrome"
import { DocsShell } from "@/components/portal/docs-shell"
import { buildDocsSearchIndex } from "@/lib/portal/docs"

export const metadata: Metadata = {
  title: {
    default: "文档中心",
    template: "%s · DoOps 文档中心",
  },
  description:
    "DoOps 权威配套文档中心：用户手册、客户端与集群接入、CLI 使用手册、Gateway 反向隧道、受管凭据、DoSql 数据治理、插件架构与运维 SOP。",
}

export default async function DocsLayout({ children }: { children: React.ReactNode }) {
  const searchIndex = await buildDocsSearchIndex()
  return (
    <div className="flex min-h-dvh flex-col bg-background text-foreground">
      <SiteHeader sectionBadge="Docs" />
      <DocsShell searchIndex={searchIndex}>{children}</DocsShell>
      <SiteFooter />
    </div>
  )
}
