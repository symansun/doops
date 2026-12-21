"use client"

import { useState } from "react"
import { AlertTriangle, FileSearch, ShieldAlert, Sparkles, Zap } from "lucide-react"
import {
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  SegmentedControl,
  StatusBanner,
  Textarea,
} from "@/components/ui"
import {
  buildSecurityAiPlaybookPrompt,
  type SecurityAiPlaybookKind,
  type SecurityPostureSummary,
} from "@/lib/security/security-center"

const PLAYBOOK_META: Record<
  SecurityAiPlaybookKind,
  { label: string; summary: string; guardrail: string }
> = {
  vuln_hunt: {
    label: "漏洞挖掘核验",
    summary: "结合资产台账与当前暴露面规则，对重点资产与外网可见站点做深度只读排查与误报核验。",
    guardrail: "默认严格只读：仅验证暴露面与配置边界，绝不发送破坏性载荷或回显敏感正文。",
  },
  report_triage: {
    label: "安全通报解析",
    summary: "粘贴上级网信/第三方渗透报告或漏洞通报，AI 自动关联校内系统与主机、现场复核并生成分部门整改单。",
    guardrail: "严禁粘贴真实口令或私钥；AI 仅在当前账号授权的目标范围内核对资产与只读复验。",
  },
  incident_diagnose: {
    label: "故障入侵诊断",
    summary: "跨主机异常进程/持久化/外联、防火墙命中、上网行为审计日志与反代异常流量联合排查攻击链或故障根因。",
    guardrail: "只读取证分析：先输出时间线与根因证据，不会未经确认直接终止进程或改动策略。",
  },
  emergency_response: {
    label: "应急受控止血",
    summary: "针对高危暴露或活跃攻击生成分步止血方案（反代切仅内网、出口防火墙封禁攻击源 IP、凭据轮换与复验）。",
    guardrail: "强制审批门禁：先 dry-run 展示影响面与回滚命令，须管理员显式确认 --apply 后才经审计通道执行。",
  },
}

export function SecurityAiPlaybookDialog({
  open,
  onOpenChange,
  initialKind = "vuln_hunt",
  initialAssetContext = "",
  targetLabel,
  posture,
  onLaunchPrompt,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialKind?: SecurityAiPlaybookKind
  initialAssetContext?: string
  targetLabel?: string
  posture: SecurityPostureSummary
  onLaunchPrompt: (prompt: string) => void
}) {
  const [kind, setKind] = useState<SecurityAiPlaybookKind>(initialKind)
  const [reportText, setReportText] = useState("")
  const [assetContext, setAssetContext] = useState(initialAssetContext)

  const meta = PLAYBOOK_META[kind]

  function handleLaunch() {
    const prompt = buildSecurityAiPlaybookPrompt({
      kind,
      targetLabel,
      posture,
      reportText: kind === "report_triage" ? reportText : undefined,
      assetContext: assetContext.trim() || undefined,
    })
    onOpenChange(false)
    onLaunchPrompt(prompt)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Sparkles className="size-4 text-primary" aria-hidden="true" />
            AI 安全副驾 · 交互式安全剧本
          </DialogTitle>
          <DialogDescription>
            选择高频安全作战场景，自动携带当前安全态势与授权范围上下文进入 AI 安全会话。
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <SegmentedControl<SecurityAiPlaybookKind>
            ariaLabel="选择 AI 安全剧本"
            value={kind}
            onChange={setKind}
            className="flex-wrap"
            options={[
              { value: "vuln_hunt", label: "漏洞挖掘", icon: <FileSearch className="size-3.5" aria-hidden="true" /> },
              { value: "report_triage", label: "通报解析", icon: <AlertTriangle className="size-3.5" aria-hidden="true" /> },
              { value: "incident_diagnose", label: "入侵诊断", icon: <ShieldAlert className="size-3.5" aria-hidden="true" /> },
              { value: "emergency_response", label: "应急止血", icon: <Zap className="size-3.5" aria-hidden="true" /> },
            ]}
          />

          <div className="space-y-2 rounded-md bg-muted/40 p-3 text-xs">
            <div className="font-medium text-foreground">{meta.label}</div>
            <p className="text-muted-foreground">{meta.summary}</p>
          </div>

          {(kind === "incident_diagnose" || kind === "emergency_response") && (
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-foreground">指定涉事资产 / 域名 / IP（可选）</span>
              <Input
                scale="sm"
                placeholder="例如：统一门户 (portal.example.edu) 或 10.0.0.21"
                value={assetContext}
                onChange={(e) => setAssetContext(e.target.value)}
              />
            </label>
          )}

          {kind === "report_triage" && (
            <label className="block space-y-1 text-xs">
              <span className="font-medium text-foreground">粘贴外部安全通报 / 漏洞报告摘录（脱敏，不含口令）</span>
              <Textarea
                rows={5}
                placeholder="粘贴通报中的受影响域名、IP、漏洞类型与排查要求，AI 将自动匹配校内业务系统与主机并核验是否仍可复现…"
                value={reportText}
                onChange={(e) => setReportText(e.target.value)}
              />
            </label>
          )}

          <StatusBanner tone={kind === "emergency_response" ? "warning" : "info"}>
            {meta.guardrail}
          </StatusBanner>
        </DialogBody>
        <DialogFooter>
          <Button type="button" variant="default" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button type="button" variant="primary" size="sm" onClick={handleLaunch}>
            <Sparkles className="size-3.5" aria-hidden="true" />
            带上下文启动 AI 安全会话
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
