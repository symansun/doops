---
name: docodesec-review-policy
version: 1
---

# 报告与复核规则

由平台管理员安装系统级 `docodesec` 包并同步至独占目标；`plugin.yaml` 显式声明 `access: target_member`，一个 Agent 仅挂载一个授权域，目标的全部获授权用户都可读该域的全部证据。多个权限域须使用独立目标、文件系统和历史，不复用目标切换仓库。仓库资产仍由资产目录维护。受信任的外部发布方核对目录 ID、修订和发布线，把已脱敏报告复制到 Agent 技能根目录同级的只读 `docodesec-inbox`。禁止把报告或清单放入技能包。MCP 需由独占 Agent 进程提供与目标一致的两个目标环境变量，缺失即拒绝查询。工具仅接收 `vuln_id` 和本次 `sha256`，不接受目标或路径。

## docodesec/v1

固定 `binding.json` 由授权方独立发布，包含 `scope`、批准的 `run_id`、`baseline_id`（初次无基线用 null）、`commit`、`valid_until` 和 `report.json` 原始字节的 `sha256`。先发布完整单文件报告，再原子替换清单，交接期间不一致会报错。发布方负责身份、内容脱敏、提交关系证明、单调批次和防回滚。摘要仅校验完整性，不能替代来源认证。目录和两文件不能组写或全局写，文件须为非链接普通文件。输入单文件及 JSON 投影各限 512 KiB，超限整批拒绝。插件不访问远端目录、Git 或凭据。

报告字段固定为 `schema`、`scope`、`current`、`baseline`、`review_revision`、`reviewed_at` 和 `reviews`。`scope` 固定 `cluster/instance/tenant/repo/branch/revision/producer/policy/stack/source`，其中 `repo` 为目录 ID，`revision` 为正整数，`source` 区分 `redacted` 和 `synthetic`。所有时间为 UTC 整秒，格式 `YYYY-MM-DDTHH:MM:SSZ`。同一授权快照包含本次及可选的历史完整批次，每批提供 `run_id/commit/generated_at/valid_until/rules/coverage/checks/count/findings`。检查维度固定为 `dependency`、`config` 和 `secret`，状态为 `complete/partial/failed`。每个观察提供完整 64 位小写十六进制 `id`、`kind/group` 整改键、`evidence` 脱敏引用、`location` 模块别名及行号、`severity` 原始级别、`reachability` 和 `identity`。不允许原始位置、秘密片段、自由说明或额外字段。

`reviews` 以完整 ID 为键，记录 `state/version/based_on/expires_at/fix/proof`。未复核不写入键。确认待修 `confirmed`，误报 `false_positive` 与风险接受 `risk_accepted` 只在有效期内排除，到期恢复待复核。`awaiting` 仍计入确认待修。仅在范围和规则可比、观察完整、身份稳定、时间有效、关联基线、修复及验证提交均匹配、包含证明 `included` 为真、复核版本匹配且问题未出现时展示候选。`closed` 在新批次再现时重开。预览永不生成复核事件、回执或已核销计数。

## 使用与回退

安装后在「技能包 → 挂载 Agent」选择「仅指定 Agent」，勾选独占目标并保存，核对挂载回执。控制台和 Gateway 均需支持 `repository_version` 输入。通过「场景装配」启用看板。

1. 在已获授权的目标维护仓库目录。已安装 CNB 同步插件时，在「策略与报告」选择「立即同步 CNB 组织仓库」，确认二次同步后目录 ID 保持不变。
2. 从「插件中心 → 应用看板」打开「代码安全报告」，选择同一目标、仓库路径和分支。默认选中来源的实际默认分支。点击「发起任务」时宿主重新读取所选分支，固定当时的提交。没有分支或无权读取时不能发起。同一标签页刷新可恢复最近的任务。
3. 受信发布方预先挂载 `docodesec-inbox`。用目标授权账号从 `GET /v1/monitor/runs?cluster=<集群>&instance=<实例>&status=running` 的 `active_version_ids` 发现任务，再读 `GET /v1/monitor/runs/<任务ID>`。只处理仍为 `running`、技能为 `docodesec` 且 `target` 和 `repository_version` 与批准报告一致的请求。核对来源、批次、有效期、授权范围、提交和原始文件摘要后，在原授权清单上增加必填字段 `delivery_id`，值为本次任务 ID。保留 `run_id` 为独立的原始批次，与报告 `current.run_id` 一致。将该 `binding.json` 与原字节 `report.json` 原子发布到 `docodesec-inbox/<任务ID>/`。插件只等候本次目录至多 10 秒，须查询受理任务的同一 Gateway。未配置发布方、缺少覆盖、错批或内容不一致都会导致交付失败。独立 MCP 根目录快照不能充当本次任务来源。
4. 「交付成功」表示核验和保存成功，风险级别见报告。点击「下载 MD」或「下载 JSON」重新验权并获取完整脱敏投影。`synthetic` 仅供展示样例。从「代码仓库 → 扫描报告」按分支和批次查看报告概览、展开漏洞明细，或再次下载。历史查看只需当前目标与仓库授权，遵循巡检留存策略。

交付 JSON 的 `run_id` 为平台任务，`source_run_id`、`generated_at` 和 `sha256` 为原报告批次、生成时间和原始字节摘要。任务清单缺少 `delivery_id` 时会拒绝，发布方与插件须同步更新。核验不触发外部扫描。

发布方同时核对运行详情的 `repository_branch` 与原始报告、授权清单的 `scope.branch`。仓库和提交相同但分支不同也须拒绝。交付期间分支前移不改变请求的提交，不允许用分支最新报告代替已固定版本。

私有仓库需在资产上显式绑定同仓库 HTTPS 地址的 `gitToken` 名称。凭据使用 `gitCheckout`，在同一目标完成授权、验证、激活与物化。CNB 只授予该仓库 `repo-basic-info:r` 和 `repo-code:r`。组织同步计划的凭据不自动赋予分支读取权限。没有显式引用时只允许读取已标为公开的仓库。

卸载前保留外部交接快照和上一版 ZIP，确认目标在线且使用「仅指定 Agent」挂载。停用界面后卸载系统技能，核对 Agent 副本和伴生 MCP 已移除。当前宿主对「全部 Agent」挂载执行卸载时会保留 Agent 本地副本。外部报告不随卸载删除，历史报告遵循平台留存规则。回退时重新安装已验证版本并核对绑定。
