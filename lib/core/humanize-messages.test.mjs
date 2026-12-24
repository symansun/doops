import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import test from "node:test"
import {
  cleanCheckDisplayName,
  formatMonitorIssuesForDisplay,
  formatThresholdMetricLabel,
  formatThresholdValue,
  humanizeAuditAction,
  humanizeAuditActor,
  humanizeAuditCommand,
  humanizeAuditStatus,
  humanizeInspectionCheckRow,
  humanizeInspectionFieldLabel,
  humanizeInspectionStatusLabel,
  humanizeMonitorIssue,
} from "./humanize-messages.ts"
import { targetModeLabel } from "./gateway.ts"

test("Given sysctl compliance deviations, When humanizing monitor issues, Then everyday Chinese explains the risk while preserving raw sysctl keys in technicalDetail", () => {
  const dmesg = humanizeMonitorIssue({
    id: "host.sysctl",
    name: "内核参数合规 (M4)",
    category: "compliance",
    status: "warning",
    value: "4/5 合规",
    detail: "偏离项：kernel.dmesg_restrict=0(期望>=1)",
  })
  assert.equal(dmesg.categoryLabel, "安全加固建议")
  assert.equal(dmesg.badgeLabel, "安全建议")
  assert.match(dmesg.headline, /普通用户可查看系统内核日志/)
  assert.doesNotMatch(dmesg.headline, /M4|dmesg_restrict/)
  assert.match(dmesg.technicalDetail, /kernel\.dmesg_restrict=0/)

  const kptr = humanizeMonitorIssue({
    id: "host.sysctl",
    name: "内核参数合规 (M4)",
    category: "compliance",
    status: "warning",
    value: "5/6 合规",
    detail: "偏离项：kernel.kptr_restrict=0(期望>=1)",
  })
  assert.equal(kptr.categoryLabel, "安全加固建议")
  assert.match(kptr.headline, /普通用户可查看内核内存地址/)
  assert.doesNotMatch(kptr.headline, /kptr_restrict/)

  const multi = humanizeMonitorIssue({
    id: "host.sysctl",
    name: "内核参数合规 (M4)",
    category: "compliance",
    status: "warning",
    value: "4/6 合规",
    detail: "偏离项：kernel.kptr_restrict=0(期望>=1), kernel.dmesg_restrict=0(期望>=1)",
  })
  assert.match(multi.headline, /2 项安全配置建议加固/)
})

test("Given disk warnings (full disk vs container mount dedup uncertainty), When formatting issues, Then real full disks warn urgently while healthy disks with dedup notes collapse into one friendly notice", () => {
  const fullDisk = humanizeMonitorIssue(
    {
      id: "host.disk",
      name: "磁盘容量（按卷去重）",
      category: "resource",
      status: "warning",
      value: "/host/raid5 94.98%",
      detail: "共 5 个挂载点（去重后 4 块独立卷），去重总容量 29399.45 GiB，已用 27559.88 GiB",
    },
    { diskPercent: 94.98 },
  )
  assert.equal(fullDisk.categoryLabel, "磁盘空间告急")
  assert.equal(fullDisk.badgeLabel, "磁盘 95%")
  assert.match(fullDisk.headline, /\/host\/raid5.*95\.0%/)
  assert.doesNotMatch(fullDisk.headline, /按卷去重/)

  const dedupPair = formatMonitorIssuesForDisplay(
    [
      {
        id: "host.disk",
        name: "磁盘容量（按卷去重）",
        category: "resource",
        status: "warning",
        value: "/host 71.09%",
        detail:
          "共 3 个挂载点（去重后 2 块独立卷），去重总容量 1006.75 GiB，已用 580.28 GiB；近似去重 1 对：/host/data(t=987.17GiB)≈/(t=987.17GiB)（容器内无法证明为同一底层设备，已按较大者计一次，不虚增容量）",
      },
      {
        id: "host.disk_dedup",
        name: "磁盘去重不确定性",
        category: "resource",
        status: "warning",
        value: "1 对",
        detail:
          "以下挂载点容量/用量近似但无法证明为同一底层设备，已按较大者计一次：/host/data(t=987.17GiB)≈/(t=987.17GiB)",
      },
    ],
    { diskPercent: 71.09 },
  )
  assert.ok(dedupPair)
  assert.equal(dedupPair.effectiveCount, 1, "paired disk + disk_dedup advisory must collapse into one user-facing notice")
  assert.equal(dedupPair.primary.badgeLabel, "挂载提示")
  assert.match(dedupPair.summary, /^磁盘统计提示 · \/host 空间充足（已用 71\.1%）/)
  assert.doesNotMatch(dedupPair.summary, /另有.*项提醒/)
  assert.match(dedupPair.tooltip, /原始巡检明细/)
})

test("Given container/runtime/host/app checks, When humanizing issues, Then rubric tags disappear and every check produces clear Chinese copy", () => {
  assert.equal(cleanCheckDisplayName("内核参数合规 (M4)"), "内核参数合规")
  assert.equal(cleanCheckDisplayName("磁盘容量（按卷去重）"), "磁盘容量")
  assert.equal(cleanCheckDisplayName("进程健康 (M3)"), "进程健康")

  const diskIo = humanizeMonitorIssue({
    id: "host.disk_io",
    name: "磁盘 I/O 与延迟 (M6)",
    category: "resource",
    status: "warning",
    value: "未采集",
    detail: "/proc/diskstats 只含虚拟设备或分区计数器，容器内看不到物理块设备",
  })
  assert.equal(diskIo.badgeLabel, "I/O 未采集")
  assert.match(diskIo.headline, /容器环境中，无法读取宿主机物理磁盘读写延迟/)

  const uptime = humanizeMonitorIssue({
    id: "host.uptime",
    name: "运行与重启 (M1)",
    category: "availability",
    status: "warning",
    value: "180s",
    detail: "运行时长 180 秒",
  })
  assert.equal(uptime.badgeLabel, "刚重启")
  assert.match(uptime.headline, /已运行 3 分钟/)

  const pyMissing = humanizeMonitorIssue({
    id: "runtime.python3",
    name: "采集依赖",
    category: "runtime",
    status: "warning",
    value: "missing",
    detail: "未检测到 python3",
  })
  assert.equal(pyMissing.badgeLabel, "缺少依赖")
  assert.match(pyMissing.headline, /缺少 Python3/)

  assert.equal(formatThresholdMetricLabel("cpu_percent"), "CPU 使用率")
  assert.equal(formatThresholdValue("cpu_percent", 85), "85%")
  assert.equal(formatThresholdValue("disk_latency_ms", 50), "50 ms")
  assert.equal(formatThresholdValue("gpu_temp_max_c", 82), "82°C")
})

test("Given internal and user audit events, When humanizing audit copy, Then internal RPC names and actors become plain Chinese while raw identifiers remain accessible", () => {
  const shellEvent = { action: "exec", user_id: "internal", command_summary: "internal doops_shell" }
  assert.equal(humanizeAuditActor(shellEvent.user_id), "系统自动")
  assert.equal(humanizeAuditActor("system"), "系统自动")
  assert.equal(humanizeAuditActor("admin"), "admin")
  assert.equal(humanizeAuditActor("usr_123", "alice"), "alice")
  assert.equal(humanizeAuditAction("auth:login"), "密码登录")
  assert.equal(humanizeAuditAction("auth:login_failed"), "登录失败")
  assert.equal(humanizeAuditAction("auth:login_rate_limited"), "登录限流")
  assert.equal(humanizeAuditAction("auth:token_rejected"), "令牌认证拒绝")
  assert.equal(humanizeAuditAction("auth:forbidden"), "越权访问拦截")
  assert.equal(humanizeAuditAction("agent:connect_rejected"), "节点接入拒绝")
  assert.equal(humanizeAuditAction("background:cancel"), "停止后台任务")
  assert.equal(humanizeAuditAction(shellEvent.action, { compact: true, commandSummary: shellEvent.command_summary }), "巡检")
  assert.deepEqual(humanizeAuditCommand(shellEvent), {
    label: "系统自动巡检采集",
    raw: "internal doops_shell",
    isInternal: true,
  })

  const syncEvent = { action: "write", user_id: "internal", command_summary: "internal doops_skill_sync" }
  assert.equal(humanizeAuditAction(syncEvent.action, { compact: true, commandSummary: syncEvent.command_summary }), "同步")
  assert.deepEqual(humanizeAuditCommand(syncEvent), {
    label: "同步巡检工具包到节点",
    raw: "internal doops_skill_sync",
    isInternal: true,
  })

  const userEvent = { action: "exec", user_id: "ops", command_summary: "kubectl get pods -A" }
  assert.deepEqual(humanizeAuditCommand(userEvent), {
    label: "kubectl get pods -A",
    raw: "kubectl get pods -A",
    isInternal: false,
  })

  assert.equal(humanizeAuditStatus("success"), "成功")
  assert.equal(humanizeAuditStatus("outcome_unknown"), "结果未知")
  assert.equal(humanizeAuditStatus("rate_limited"), "触发限流")
  assert.equal(humanizeAuditStatus("blocked"), "已拦截")
  assert.equal(targetModeLabel(undefined), "常规主机")
  assert.equal(targetModeLabel("kubernetes"), "K8s")
})

test("Given inspection report JSON rows and fields, When humanizing viewer labels, Then statuses and check rows read in plain Chinese", () => {
  assert.equal(humanizeInspectionStatusLabel("pass"), "正常")
  assert.equal(humanizeInspectionStatusLabel("warning"), "告警")
  assert.equal(humanizeInspectionStatusLabel("critical"), "严重")
  assert.equal(humanizeInspectionFieldLabel("checks"), "巡检检查项")
  assert.equal(humanizeInspectionFieldLabel("detail"), "说明")

  const row = humanizeInspectionCheckRow({
    id: "host.sysctl",
    name: "内核参数合规 (M4)",
    category: "compliance",
    status: "warning",
    value: "4/5 合规",
    detail: "偏离项：kernel.dmesg_restrict=0(期望>=1)",
  })
  assert.equal(row.name, "内核参数合规")
  assert.equal(row.category, "安全加固建议")
  assert.match(String(row.detail), /普通用户可查看系统内核日志/)
  assert.match(String(row.detail), /原始明细：偏离项：kernel\.dmesg_restrict=0/)
})

test("Given core console UI components, When scanning user-facing templates, Then raw internal RPC and status strings stay humanized", () => {
  const auditPanelSrc = readFileSync(new URL("../../components/admin/audit-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(auditPanelSrc, /status=\{e\.status/, "AuditPanel must render Chinese status labels instead of raw status=...")
  assert.ok(auditPanelSrc.includes("humanizeAuditCommand"), "AuditPanel must humanize internal doops_* commands")

  const dashboardSrc = readFileSync(new URL("../../components/console/dashboard-panel.tsx", import.meta.url), "utf8")
  assert.ok(dashboardSrc.includes("humanizeAuditCommand"), "Dashboard recent activity must humanize internal doops_* commands")
  assert.doesNotMatch(dashboardSrc, /控制台与终端 RPC 会话/, "Dashboard must not expose internal RPC jargon to users")

  const terminalSrc = readFileSync(new URL("../../components/terminal/terminal-panel.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(terminalSrc, /确定性 Shell 命令（doops_shell）/, "Terminal empty state must not expose internal doops_shell tool name")

  const execBarSrc = readFileSync(new URL("../../components/agent/agent-exec-bar.tsx", import.meta.url), "utf8")
  assert.doesNotMatch(execBarSrc, /（doops_shell，需要该目标的授权）/, "Exec bar placeholder must not expose internal doops_shell tool name")
})
