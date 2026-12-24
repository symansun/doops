"use client"

import { useState } from "react"
import Link from "next/link"
import { Button, Dialog, DialogContent, DialogDescription, DialogTitle } from "../ui"
import { ServerIcon, SparkIcon, TerminalIcon } from "../shared/icons"

function buildSteps(isAdmin: boolean) {
  return [
    {
      icon: ServerIcon,
      title: "从首页查看运行总览",
      body: "登录后的「首页」集中展示在线 Agent 状态、待处理异常与告警、集群与节点负载水位，以及最近巡检动态；点击任意节点或异常项即可直接进入排障。",
    },
    {
      icon: TerminalIcon,
      title: "从顶栏选择目标 Agent",
      body: isAdmin
        ? "顶栏工作区切换器显示当前目标节点，可随时切换；回到全部节点总览点击左侧「首页」。选定节点后可在「Agent 概览」查看运行摘要。机器、集群与业务系统在「资产台账」，Agent 可管理范围在「平台管理 → Agent 资产范围」设置，新 Agent 接入步骤见「平台管理 → 首次接入」。"
        : "顶栏工作区切换器显示当前有权限的目标节点，可随时切换；回到全部节点总览点击左侧「首页」。选定节点后可在「Agent 概览」查看状态摘要；如需接入新节点或调整目标权限，请联系平台管理员处理。",
    },
    {
      icon: SparkIcon,
      title: "查看资源或执行运维操作",
      body: "左侧菜单按运维场景分组：在「监控中心」查看业务态势与机器资源，在「资源与凭据」直接管理数据库、镜像、代码仓库与凭据；在「运维工作台」打开「AI 助手」、「终端」与「文件工作区」完成排障与操作。",
    },
  ]
}

export function OnboardingGuide({ onClose, isAdmin = false }: { onClose: () => void; isAdmin?: boolean }) {
  const [step, setStep] = useState(0)
  const steps = buildSteps(isAdmin)
  const cur = steps[step]
  const Icon = cur.icon
  const last = step === steps.length - 1

  return (
    <Dialog open onOpenChange={(next) => { if (!next) onClose() }}>
      <DialogContent size="md" className="p-6">
        <div className="mb-4 flex h-12 w-12 items-center justify-center rounded-xl bg-primary/15 text-primary">
          <Icon width={24} height={24} />
        </div>
        <DialogTitle className="text-xl font-semibold tracking-tight text-card-foreground">
          {cur.title}
        </DialogTitle>
        <DialogDescription className="mt-2 text-sm leading-relaxed text-muted-foreground">
          {cur.body}
        </DialogDescription>

        <div className="mt-6 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3">
            <div className="flex items-center gap-1.5" aria-hidden="true">
              {steps.map((_, i) => (
                <span
                  key={i}
                  className={`h-1.5 rounded-full transition-all ${
                    i === step ? "brand-gradient w-5" : "w-1.5 bg-muted"
                  }`}
                />
              ))}
            </div>
            <Link
              href="/docs/user-manual"
              target="_blank"
              rel="noreferrer"
              className="text-xs text-accent hover:underline"
            >
              查看用户手册 ↗
            </Link>
          </div>
          <div className="flex items-center gap-2">
            <Button onClick={onClose} variant="ghost">
              跳过
            </Button>
            {step > 0 && (
              <Button onClick={() => setStep((s) => s - 1)}>
                上一步
              </Button>
            )}
            <Button
              onClick={() => (last ? onClose() : setStep((s) => s + 1))}
              variant="primary"
            >
              {last ? "开始使用" : "下一步"}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
