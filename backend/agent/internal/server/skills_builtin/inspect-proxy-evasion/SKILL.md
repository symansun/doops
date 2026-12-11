---
name: 主机违规代理与内网穿透巡检 Skill
description: 只读检查主机违规代理、内网穿透进程、常见代理端口与环境变量
entrypoint: scripts/inspect.sh
---

# 主机违规代理与内网穿透巡检 Skill

## 目的与边界
- 查什么：是否运行 `clash`、`mihomo`、`v2ray`、`xray`、`sing-box`、`frpc`、`frps`、`nps`、`trojan`、`ss-local`、`shadowsocks`、`ngrok` 等代理 / 穿透进程；`1080`、`3128`、`7890`、`7891`、`8118`、`10808`、`20170`、`20171` 等常见代理端口是否在监听；`http_proxy` / `https_proxy` / `all_proxy` 是否被设置。
- 不做什么：只读；不终止进程、不关闭端口；环境变量中的认证信息必须脱敏后再输出。综合安全体检请用 `host-security`。

## 执行方式与输入
- 通道 `script`：`scripts/inspect.sh`。无输入参数。

## 检查项

| id | 名称 | 通过 | 告警 | 严重 | 无法采集时 |
|---|---|---|---|---|---|
| `proxy.python3` | 采集依赖 | 不出现 | 缺少 `python3` | — | `metrics[]` 为空 |
| `proxy.processes` | 疑似代理/穿透进程 | 无命中 | `ps` 不可用 | 命中任一已知进程名 | 值「不可得」 |
| `proxy.ports` | 常见代理监听端口 | 无监听 | 有端口在监听，或无法读取监听表 | — | 值「不可得」 |
| `proxy.env` | 代理环境变量 | 未设置 | 已设置（只列变量名，不列值） | — | — |

## 指标

| key | 单位 | 含义 | 页面位置 |
|---|---|---|---|
| `proxy_suspect_procs` | 个 | 疑似代理进程数（≥ 1 严重） | KPI、趋势 |
| `proxy_open_ports` | 个 | 常见代理监听端口数（≥ 1 告警） | KPI、趋势 |
| `proxy_env_count` | 个 | 代理环境变量数（≥ 1 告警） | KPI、趋势 |

## 输出契约
先 Markdown 摘要，再**一个** ```json 代码块。顶层字段：`target`、`status`、`summary`、`collected_at`、`metrics[]`、`checks[]`、`suspect_procs[]`（`pid`、`comm`、`matched`、`status`，完整列表）、`open_proxy_ports[]`、`proxy_envs[]`（只含变量名）。

## 失败与降级
缺 `python3` 只输出 `proxy.python3`；`ps` 不可用时 `proxy.processes` 为 `warning`；读不到监听表时 `proxy.ports` 为 `warning`；均不补 0。

## 页面呈现
「代理穿透态势」KPI；「疑似代理与穿透进程」`suspect_procs[]`；「进程、端口与环境检查」`checks[]`；「代理风险趋势」；「完整代理检测报告」。

## AI 分析规则
只引用 `suspect_procs[]` 与端口列表；合法使用场景（如运维主机的正常代理）需人工确认，不据此下结论；禁止终止进程。
