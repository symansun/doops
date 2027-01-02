import { GATEWAY_AUTH_MESSAGES } from "../core/gateway-auth.ts"

// Gateway 错误响应只用于服务端判断，原始响应体（英文 message、next_action、纯文本错误页）
// 不回给浏览器。浏览器只拿到中文说明和 Gateway 的稳定 code。

// 以 Gateway 源码为准：gateway_hub.go 的 HandleAuthLogin 与 writeGatewayAuthError。
// 登录失败不区分用户不存在、已停用和密码错误，避免枚举账号。
const CODE_MESSAGES: Record<string, string> = {
  gateway_login_invalid_credentials: "用户名或密码错误",
  ...GATEWAY_AUTH_MESSAGES,
}

const STABLE_CODE = /^[a-z][a-z0-9_]{0,63}$/

export interface GatewayErrorBody {
  error: string
  code?: string
}

// 只接受 lower_snake 形式的 code；其它形态（句子、HTML、超长值）都当作没有 code。
export function gatewayErrorCode(text: string): string | undefined {
  try {
    const parsed: unknown = JSON.parse(text)
    if (!parsed || typeof parsed !== "object") return undefined
    const code = (parsed as { code?: unknown }).code
    return typeof code === "string" && STABLE_CODE.test(code) ? code : undefined
  } catch {
    return undefined
  }
}

export function gatewayStatusMessage(status: number): string {
  if (status === 400) return "请求格式无效，请检查填写内容"
  if (status === 401) return "身份验证失败，请检查登录信息"
  if (status === 403) return "没有访问该 Gateway 的权限"
  if (status === 404) return "Gateway 没有这个接口，请检查 Gateway 地址或版本"
  if (status === 409) return "请求与当前状态冲突，请刷新后重试"
  if (status === 429) return "请求过于频繁，请稍后再试"
  if (status >= 500) return "Gateway 暂时不可用，请稍后再试"
  return `Gateway 请求失败（HTTP ${status}）`
}

export function gatewayErrorBody(status: number, text: string): GatewayErrorBody {
  const code = gatewayErrorCode(text)
  const error = (code && CODE_MESSAGES[code]) || gatewayStatusMessage(status)
  return code ? { error, code } : { error }
}

// 状态码保持 Gateway 的原值；超出 Response 允许范围时按 502 处理。
export async function gatewayErrorResponse(response: Response): Promise<Response> {
  const text = await response.text().catch(() => "")
  const status = responseStatus(response.status)
  const headers = new Headers()
  const delay = response.headers.get("Retry-After")
  if (status === 429 && delay && /^\d+$/.test(delay)) headers.set("Retry-After", delay)
  return Response.json(gatewayErrorBody(status, text), { status, headers })
}

function responseStatus(status: number): number {
  return status >= 200 && status <= 599 ? status : 502
}

/* ============================ 代理路由 ============================ */

// lib/credentials.ts、lib/proxy-routes.ts 和凭据组按 error 里的类别原文判断错误，
// 所以代理只保留 Gateway 的 lower_snake 类别和下面列出的固定短语（以 Gateway 源码的
// http.Error 为准）。JSON 错误只保留 code。其它文本（Go/SQLite 错误、HTML 错误页、空响应）
// 可能带内部细节，换成按状态码的中文说明。message 始终是中文，给直接展示错误的页面用。
const GATEWAY_PHRASES: Record<string, string> = {
  "Forbidden": "没有权限执行该操作",
  "Method Not Allowed": "Gateway 不支持该请求方法，请确认控制台与 Gateway 版本一致",
  "404 page not found": "Gateway 没有这个接口，请确认控制台与 Gateway 版本一致",
  "invalid request": "请求格式无效，请检查填写内容",
  "invalid request body": "请求格式无效，请检查填写内容",
  "invalid id": "ID 无效，请刷新后重试",
  "missing id": "缺少 ID，请刷新后重试",
  "invalid include": "查询参数无效，请刷新页面后重试",
  "operation canceled": "操作已取消，请刷新后核对状态再重试",
  "operation_canceled": "上次查询或操作已取消，请刷新后重试",
  // 用户
  "user not found": "用户不存在，请刷新用户列表",
  "name is required": "请填写用户名",
  "user name is required": "请填写用户名",
  "user id is required": "缺少用户 ID，请刷新后重试",
  "password is required": "请填写密码",
  "current password is incorrect": "当前密码不正确",
  "new password does not meet policy": "新密码不符合密码策略",
  "new passwords do not match": "两次输入的新密码不一致",
  "failed to change password": "Gateway 修改密码失败，请稍后重试",
  "failed to disable account": "Gateway 停用账号失败，请稍后重试",
  "failed to delete account": "Gateway 删除账号失败，请稍后重试",
  "cannot disable current user": "不能停用当前登录的管理员账号",
  "cannot disable the last active admin": "不能停用最后一位活跃的平台管理员",
  "cannot delete current user": "不能删除当前登录的管理员账号",
  "cannot delete the last active admin": "不能删除最后一位活跃的平台管理员",
  "user owns active credentials": "该用户仍持有未吊销的托管凭据或凭据组，请先吊销或转移后再删除",
  "user is referenced by existing credentials or platform resources": "该用户仍被凭据、巡检计划或其他平台资源引用，无法直接删除，建议改为停用账号",
  "failed to update user status": "Gateway 更新用户状态失败，请稍后重试",
  "failed to delete user": "Gateway 删除用户失败，请稍后重试",
  // 授权
  "grant not found": "授权不存在，可能已被删除，请刷新列表",
  "per-action grants were removed; a grant covers the whole target": "授权按集群/实例整体生效，不再支持按操作授权",
  // 令牌
  "token not found": "令牌不存在，可能已被撤销，请刷新列表",
  "invalid token request": "签发令牌的请求无效，请检查所属用户和备注名",
  "invalid expires duration": "有效期格式无效",
  "expires duration must be positive": "有效期必须大于 0",
  "failed to create token": "Gateway 签发令牌失败，请稍后重试",
  // 实例
  "instance not found": "实例不存在，请刷新实例列表",
  "instance is online": "实例在线，不能归档或退役删除",
  "cluster and instance are required": "请指定集群和实例",
  "failed to archive instance": "Gateway 归档实例失败，请稍后重试",
  "failed to unarchive instance": "Gateway 取消归档失败，请稍后重试",
  "failed to delete instance": "Gateway 删除离线实例失败，请稍后重试",
  // 审计
  "missing before": "缺少清理时间点",
  "invalid before; use RFC3339": "清理时间点格式无效，请使用 RFC3339 格式",
  "audit_completion_failed; mutation outcome requires verification": "Gateway 审计未写完，修改可能已经生效，请刷新后核对",
  // 凭据
  "invalid credential request": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "credential request must contain exactly one JSON object": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "invalid credential verify request": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "invalid credential grant revoke request": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "invalid credential revoke request": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "invalid credential list view": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "credential target list requires cluster and instance": "Gateway 拒绝了请求格式，请刷新页面并确认控制台与 Gateway 版本一致",
  "credential payload must be valid JSON": "凭据内容必须是合法 JSON",
  "credential versions must be verified before promotion": "版本需要先验证才能激活",
  "failed to list managed credentials": "Gateway 暂时无法列出凭据，请稍后刷新",
  "failed to list target credentials": "Gateway 暂时无法列出凭据，请稍后刷新",
  // 凭据组
  "credential bundle name is required": "请填写凭据组名称",
  "credential bundle metadata and items are required": "凭据组名称、归属和凭据列表都必须填写",
  "credential bundle contains a duplicate item": "凭据组里有重复的凭据",
  // 代理路由
  "proxy route not found": "代理路由不存在，可能已被删除，请刷新列表",
  "proxy host already in use": "该域名已被其它路由使用",
  "proxy route changed since it was read": "该路由刚被其他管理员修改，请刷新后重试",
  "proxy host is required": "请填写域名",
  "proxy host must be a hostname without scheme or path": "域名只填主机名，不要带协议或路径",
  "proxy host port is invalid": "域名中的端口无效",
  "proxy host must not contain a port": "域名不能带端口",
  "proxy host is invalid": "域名格式无效",
  "proxy upstream must be an http(s) URL without credentials, query, or fragment": "上游地址必须是不带账号密码、查询参数和片段的 http(s) 地址",
  "proxy route cluster and instance are required": "请指定集群和实例",
  "proxy route id is required": "缺少路由 ID",
  "invalid proxy route request": "请求格式无效",
  "invalid proxy route updated_at": "路由版本（updated_at）格式无效，请刷新列表后重试",
}

// 有中文说明的 lower_snake 类别；其它类别由调用方自己的映射解释，message 按状态码给。
const CATEGORY_MESSAGES: Record<string, string> = {
  doapp_forbidden: "无权操作当前目标或业务系统，请检查授权和配对",
  doapp_unavailable: "DoApp 连接不可用，请检查私网配对和证书",
  doapp_not_found: "未找到对应源站或部署申请，请刷新回执",
  doapp_conflict: "源站版本或申请状态已变化，请刷新回执后重新核对",
  doapp_invalid_request: "请检查源站参数、版本和申请信息",
  doapp_evidence_required: "请使用自己最近 15 分钟在此目标成功执行的运维审计编号",
  doapp_outcome_unknown: "操作结果待核实，请刷新回执，勿重复提交",
  doapp_audit_unavailable: "审计服务不可用，请联系运维核对操作结果",
  repository_unavailable: "仓库不存在或不属于当前授权目标",
  repository_identity: "缺少可核对的 CNB 仓库身份或路径，请检查受管来源",
  repository_grant: "当前目标没有可用的仓库 Git 读取授权，请联系管理员检查绑定",
  repository_credential_missing: "仓库未绑定分支读取凭据，请联系管理员在仓库资产中绑定已授权的 Git 凭据",
  repository_changed: "仓库身份已变化，请重新同步后再选择",
  branch_agent_unavailable: "目标 Agent 未能查询仓库分支，请检查连接和宿主版本",
  branch_forbidden: "无权读取仓库分支，请检查该仓库的 Git 凭据、地址和 CNB 只读权限",
  branch_deleted: "所选分支已删除或没有提交，请刷新分支后重新选择",
  branches_unavailable: "分支或默认分支读取失败，请检查仓库来源后刷新",
  report_mismatch: "报告归属或完整性校验失败",
  delivery_mismatch: "任务未成功、版本不匹配或产物不完整，禁止下载",
  ...CODE_MESSAGES,
  audit_unavailable: "Gateway 审计存储不可用，本次操作未执行，请稍后重试",
  invalid_inventory_request: "资产编号、来源 Agent 或命名空间格式无效，请检查输入",
  asset_dashboard_unavailable: "无法读取平台资产看板。请检查 Gateway 数据库连接及资产表迁移记录。",
  asset_monitor_unavailable: "监控数据暂不可用，请检查 Gateway 监控存储或查看服务日志",
  container_runtime_unavailable: "目标节点未检测到可用的容器运行时（Docker / containerd）",
  monitor_window_too_dense: "当前时间窗口内采样点过多，请缩短时间范围后重试",
  platform_monitor_unavailable: "无法读取平台监控数据，请检查 Gateway 数据库状态。",
  invalid_platform_monitor_range: "时间范围无效，仅支持 1h、24h、7d、30d。",
  invalid_platform_monitor_cluster: "集群筛选参数格式无效。",
  business_inventory_unavailable: "无法读取业务系统资产。请检查 Gateway 数据库连接及业务系统表迁移记录。",
  cluster_inventory_unavailable: "Gateway 无法读取集群资产，请检查数据库和资产表迁移状态",
  target_offline: "来源 Agent 已离线，恢复连接后可重新验证",
  target_connection_changed: "来源 Agent 连接已变化，请重新预览",
  inventory_forbidden: "当前账号无权执行此资产操作",
  kubernetes_read_forbidden: "来源 Agent 的 Kubernetes 身份无权读取该范围，可填写已授权的命名空间",
  inventory_read_timeout: "来源 Agent 验证超时，请检查连接后重新验证",
  inventory_read_failed: "来源 Agent 无法读取 Kubernetes 资源，请检查目标及其 Kubernetes 配置",
  invalid_inventory_evidence: "Agent 的读取结果不完整，请检查 Agent 版本后重新验证",
  cluster_identity_conflict: "集群编号、名称或集群身份与已登记来源冲突，请核对选中的 Agent",
  asset_catalog_unavailable: "资源目录无法读取或保存，请核对 Gateway 数据库和业务资产迁移。",
  invalid_asset_details: "请检查资源地址、端口、路径或版本；不要填写认证参数。",
  asset_identity_exists: "同一范围已有相同资源，请编辑已有记录。",
  cluster_source_in_use: "该集群仍有 Node、部署或分配关系，请先处理这些关联。",
  asset_has_sources: "该集群仍有已纳管来源，不能作为待接入登记移除。",
  asset_target_immutable: "已共享的登记不能直接转移到另一个目标。",
  record_conflict: "编号已存在或登记已变更，请刷新后重试。",
  invalid_label: "名称与环境仅接受基本信息，请勿填写凭据或连接串。",
  machine_inventory_unavailable: "机器资产不可用，请检查 Gateway 数据库和迁移状态",
  invalid_asset_id: "资产编号格式无效",
  invalid_name: "请填写有效的机器名称",
  invalid_kind: "请选择物理机或虚拟机",
  invalid_address: "管理地址需要填写 IP 或主机名",
  invalid_cpu_count: "CPU 核心数需要填写正整数",
  invalid_memory_gib: "内存容量需要大于零",
  invalid_disk_gib: "磁盘容量需要大于零",
  invalid_host_asset_id: "请选择已登记的物理机作为宿主",
  invalid_target: "请选择完整的 Agent 目标",
  invalid_revision: "缺少有效的资产版本，请重新读取",
  target_not_registered: "所选 Agent 未注册或已归档",
  asset_id_exists: "该资产编号已经存在",
  machine_not_found: "未找到该机器",
  revision_conflict: "其他管理员已修改此记录，请重新读取后再编辑",
  host_in_use: "已有虚拟机关联该宿主，需先调整宿主关系",
  batch_not_found: "未查到该批次的导入回执，请核对批次号",
  invalid_csv_header: "CSV 表头无效，请对照模板检查列名和必填列",
  machine_login_credentials_not_supported: "文件含有登录凭据列，请选择「机器和登录凭据」后重新预览。",
  machine_login_key_unavailable: "Gateway 的凭据加密密钥不可用，请联系管理员。",
  machine_login_unavailable: "无法安全读取或保存机器凭据，请检查凭据存储。",
  machine_login_batch_rejected: "此批次含有错误行，请修正后重新预览。",
  machine_login_required: "凭据导入需要 username 和 password 两列。",
  asset_ids_required: "请至少选择一台机器",
  too_many_asset_ids: "单次批量操作的机器数量超出上限，请分批处理",
  invalid_credential_id: "所选凭据标识无效",
  invalid_ssh_port: "SSH 端口需为 1–65535 之间的整数",
  invalid_username: "用户名格式无效或包含敏感字段",
  credential_type_unsupported: "主机 SSH 绑定仅支持通用密钥（opaque）类型的受管凭据",
  machine_address_missing: "机器尚未登记管理地址，无法发起 SSH 验证",
  target_not_bound: "机器尚未绑定执行/跳板 Agent 目标",
  ssh_probe_failed: "SSH 连通性或登录认证失败",
  invalid_machine_id: "所选机器资产编号格式无效",
  too_many_machine_ids: "单次最多支持 200 台托管 SSH 主机",
  ssh_script_too_large: "Skill 脚本压缩后超出受管 SSH 单次传输上限（28 KiB）",
  invalid_csv: "CSV 内容无法解析，请检查文件格式",
  request_too_large: "导入请求超过大小限制",
  csv_too_large: "CSV 文件超过 1 MiB，请拆分后导入",
  too_many_csv_rows: "单次最多导入 2000 行，请拆分文件",
  node_link_conflict: "该 Node 已有关联，刷新列表后核对",
  node_link_not_found: "该关联已不存在，请刷新列表",
  node_links_unavailable: "无法读取节点关联，请检查 Gateway 和迁移状态",
  unknown_scenario: "未找到指定的场景包，请刷新页面后重试",
  invalid_plugin_id: "插件标识无效，或该内核模块不可关闭",
  invalid_plugin_request: "插件配置请求格式无效，请刷新页面后重试",
  plugin_revision_conflict: "插件配置已被其他管理员修改，请刷新后重试",
  plugin_config_read_failed: "Gateway 暂时无法读取插件配置，请稍后重试",
  plugin_config_write_failed: "Gateway 保存插件配置失败，请稍后重试",
  invalid_plugin_manifest: "plugin.yaml 校验未通过，请检查字段名、输入类型与长度限制",
  inputs_require_single_skill: "传入插件参数 inputs 时必须且仅能指定 1 个 Skill",
  unknown_plugin_input: "存在未在 plugin.yaml 中声明的输入参数",
  invalid_plugin_input: "插件输入参数值超出允许范围或类型不匹配",
  plugin_credential_ref_invalid: "凭据引用必须为合法的小写资源名，不可填写凭据明文",
  plugin_credential_ref_unbound: "引用的凭据未激活、未发布版本或未授权给目标 Agent",
  // 数据库差异检查（POST /v1/sql/compare）
  target_forbidden: "当前账号缺少其中一个目标节点的访问授权，无法执行跨环境对比",
  gateway_draining: "Gateway 正在重启中，请稍后重试",
  agent_datadiff_unsupported: "目标节点 Agent 版本较旧，暂不支持跨环境行级数据对比，请升级该节点 Agent 至 v0.3.85 或更高版本",
  database_ambiguous: "目标节点绑定了多个数据库，请明确填写要对比的数据库名或凭据名",
  data_diff_requires_online_targets: "行级数据对比需要两端目标均在线，离线快照文件仅支持表结构与迁移版本对比",
  invalid_bundle: "上传的离线快照格式无效或缺少 schema 字段，请确认文件由 doops sql --mode inspect --out 导出",
  endpoint_required: "请为基准环境与待核对环境各自选择在线目标节点，或上传离线快照文件",
  invalid_scope: "对比范围参数无效（仅支持 migrations、schema、data）",
  empty_scopes: "请至少选择一项对比范围",
  data_tables_required: "已勾选数据对比，但尚未填写需要比对的数据表清单",
  too_many_data_tables: "单次请求最多同时对比 50 张配置表，请拆分后再试",
  invalid_data_table: "数据对比配置中存在未填写表名的条目，请补充后再试",
  sql_compare_incompatible: "两个环境的数据库引擎类型不同，无法直接执行结构对比",
  sql_inspect_parse_failed: "目标节点返回的数据库结构数据格式异常，请稍后重试",
  sql_compare_agent_error: "目标节点执行数据库结构或数据检查失败，请检查库名、表名与连接状态",
  sql_datadiff_failed: "配置表数据对比失败，请核对表名、主键列名和筛选条件是否正确",
  dosql_connect_failed: "目标节点连接数据库失败，请检查数据库连通性、库名和凭据配置",
  dosql_database_binding_missing: "目标节点尚未绑定已发布的数据库凭据，请先在「凭据」中完成绑定并发布",
  dosql_credential_not_bound: "目标节点未找到指定的数据库凭据绑定，请核对凭据名称或留空自动匹配",
  credential_version_not_found: "目标节点的数据库凭据尚未完成验证与发布（promote），请先发布后再试",
  credential_authorization_changed: "凭据授权状态已变更，本次对比已安全中止，请刷新后重试",
  // 控制面 AI / 终端 AI（面向用户绝不回显模型上游地址或内部环境变量名）
  terminal_ai_blocked_destination: "平台模型服务暂不可用，请联系平台管理员处理",
  terminal_ai_timeout: "单次模型调用超时，请重试",
  terminal_ai_canceled: "已取消模型调用",
  terminal_ai_upstream_failed: "Gateway 连接模型服务失败，请稍后重试",
  terminal_ai_rate_limited: "模型请求过于频繁，请稍后重试",
  control_plane_ai_rate_limited: "控制面 AI 请求过于频繁，请稍后重试",
  sensitive_prompt_blocked: "请求内容命中敏感词策略，已拦截",
}

// 旧版 Gateway 把 SQLite 唯一约束错误原样返回；只保留约束名，丢掉其余文本。
const UNIQUE_CONSTRAINTS: { category: string; message: string }[] = [
  { category: "UNIQUE constraint failed: proxy_routes.host", message: "该域名已被其它路由使用" },
  { category: "UNIQUE constraint failed: users.name", message: "用户名已存在" },
]

const CATEGORY = /^[a-z][a-z0-9_]{0,79}$/

// 资源吊销清理失败时 Gateway 返回「类别: cluster/instance, cluster/instance」
// （credential_http.go 的 strings.Join(unfinished, ", ")）。目标部分只接受标识符字符，
// 有任何其它文本就整体按未知文本处理。
const TARGET = "[A-Za-z0-9_.:-]{1,253}/[A-Za-z0-9_.:-]{1,253}"
const CATEGORY_WITH_TARGETS = new RegExp(`^([a-z][a-z0-9_]{0,79}): (${TARGET}(?:, ${TARGET})*)$`)

export interface GatewayProxyErrorBody {
  // 给调用方解析：Gateway 类别原文、JSON code，或未知文本时的中文说明。
  error: string
  // 给页面展示：中文说明。
  message: string
  status: number
  code?: string
  // 类别后面带的目标（cluster/instance），按 Gateway 返回的顺序。
  targets?: string[]
}

// label 是调用方的操作名（如「管理请求」），只用在按状态码给出的说明里。
export function gatewayProxyErrorBody(status: number, raw: string, label = ""): GatewayProxyErrorBody {
  const text = raw.trim()
  const statusMessage = gatewayStatusMessage(status)
  const byStatus = label ? `${label}失败：${statusMessage}` : statusMessage
  const code = gatewayErrorCode(text)
  // 调用方按 JSON 解析 code；只留 code，丢掉英文 message 和 next_action。
  if (code) return { error: JSON.stringify({ code }), message: CATEGORY_MESSAGES[code] || byStatus, status, code }
  const withTargets = CATEGORY_WITH_TARGETS.exec(text)
  if (withTargets) {
    const category = withTargets[1]
    return { error: category, message: CATEGORY_MESSAGES[category] || byStatus, status, targets: withTargets[2].split(", ") }
  }
  if (CATEGORY.test(text)) return { error: text, message: CATEGORY_MESSAGES[text] || byStatus, status }
  if (Object.hasOwn(GATEWAY_PHRASES, text)) return { error: text, message: GATEWAY_PHRASES[text], status }
  const unique = UNIQUE_CONSTRAINTS.find((item) => text.includes(item.category))
  if (unique) return { error: unique.category, message: unique.message, status }
  // error 不带 label：调用方（如代理路由页）会加上自己的操作名。
  return { error: statusMessage, message: byStatus, status }
}

export async function gatewayProxyErrorResponse(response: Response, label = ""): Promise<Response> {
  const text = await response.text().catch(() => "")
  const status = responseStatus(response.status)
  return Response.json(gatewayProxyErrorBody(status, text, label), { status })
}

// 网络层错误信息是英文且可能带内部地址。error 保留「无法连接 gateway:」前缀给调用方识别。
export function gatewayUnreachableResponse(): Response {
  return Response.json(
    { error: "无法连接 gateway: 请检查 Gateway 地址或网络", message: "无法连接 Gateway，请检查地址或网络", status: 502 },
    { status: 502 },
  )
}
