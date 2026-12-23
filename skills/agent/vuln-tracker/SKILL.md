---
name: vuln-tracker
description: 从 DoOps 持久化文件库读取外部渗透测试、上级安全通报或第三方漏扫报告（PDF/Word/Excel/HTML/Markdown/截图），关联 DoOps 资产台账、按「主机漏洞 / 代码漏洞 / 网站漏洞」三大类归类去重，并输出标准 doops-vuln-import 结构化清单供用户在对话中确认入库。
---

# 漏洞报告解析与入库助手（vuln-tracker）

当用户将漏洞报告上传到目标 Agent 的持久化文件库（默认 `/data/doops/files/security-reports/`，按 `host/`、`code/`、`web/` 或根目录归档）并要求分析归档至 DoOps「安全中心 → 漏洞管理」时，严格按以下步骤执行：

## 1. 从文件库本地直读报告原文
- 报告统一保存在目标 Agent 持久化文件库目录 `$DOOPS_FILE_LIBRARY_ROOT/security-reports/`（默认 `/data/doops/files/security-reports/`）：
  - Markdown / TXT / CSV / JSON / HTML：直接用 `Read` 或 `python3` 解析；
  - PDF：优先使用 `pdftotext` 或 `python3`（`pypdf` / `pdfplumber` / `fitz`）提取；
  - DOCX / XLSX：使用 `python3`（`zipfile` + `xml.etree.ElementTree` 或 `python-docx` / `openpyxl`）提取；
- **严禁编造或遗漏报告中的漏洞条目**，严禁输出任何凭据明文。
- **严重等级一致性红线**：`severity` 必须严格与报告原文中该漏洞的实际定级一致；如果标题中包含 `(高危)`/`(中危)`/`(低危)`/`(严重)`，必须与 `severity` 完全匹配，绝不允许出现标题写「高危」但 `severity` 填 `medium` 的矛盾。
- **同资产多接口区分与跨报告去重**：
  - 同一主机/域名下存在多条同类型漏洞（如两个不同接口的 SQL 注入或垂直越权）时，必须提取具体 `endpoint_path`（如 `/api/audit-logs`、`/api/machines`）并在标题中附简短接口路径以便区分；
  - 同一主机 + 同一 `endpoint_path` + 同类漏洞在多份报告中重复出现时，归并保留一条，不要重复入库。

## 2. 按三大类严格归类并关联 DoOps CMDB 资产台账
每条漏洞必须按漏洞本质归入以下三类之一（通过 `asset_kind` 字段落库）：
- **网站漏洞**：`asset_kind = "website"` — **所有 HTTP/HTTPS Web 应用与接口漏洞**（无论目标是域名还是内网 `IP:Port`，只要漏洞位于 Web 服务/HTTP 接口，如 SQL 注入、XSS、越权、文件上传、Swagger/Actuator/api-docs、Web 弱口令、配置/报错/备份文件泄露等，一律归 `website`，**严禁因目标是 IP 而错归为主机漏洞**）。
- **主机漏洞**：`asset_kind = "machine"` — 操作系统、主机与基础设施服务层漏洞（RDP/SSH 弱口令、OpenSSH 版本漏洞、TLS 1.0/1.1 协议缺陷、DNS 递归放大、数据库/中间件弱口令或内核补丁等）。
- **代码漏洞**：`asset_kind = "repository"` — 源码静态审计、开源依赖漏洞、硬编码凭据、Dockerfile/CI 构建脚本风险等。

### CMDB 业务系统强绑定规范（禁止汇总报告名）
- 必须对每个不同的目标域名、IP、端口与代码仓库调用 `mcp_doops_inventory_search` 核对 DoOps 现有业务系统、机器与代码仓库台账，填入**规范的 CMDB `business_system` 名称与 `business_system_id`**。
- **严禁**将多系统/汇总报告文件名（例如「19套业务系统」「智慧后勤等6套在网业务系统」「演练期重点系统（XX等4系统）」「XX及内网业务系统」）填入 `business_system` 或 `asset_name`。
- 若台账中确实查无对应业务系统，将 `business_system` 和 `business_system_id` 留空，并在预览表格中标注「待手动关联业务系统」。
- 如需初筛（确认站点是否在线/已下线），仅执行**只读核查**。

## 3. 对话展示预览清单并等待用户确认
- 先用清晰中文表格列出提取到的全部漏洞（序号、分类、标题、等级、CVE/编号、关联资产与接口路径、CMDB 业务系统、建议状态、整改建议摘要）。
- 在回复末尾附带一个标准的 ` ```doops-vuln-import ` JSON 代码块（控制台会自动识别该代码块、执行 CMDB 资产自动校验并展示「确认写入漏洞库」按钮）：

```doops-vuln-import
[
  {
    "title": "jw.example.edu · Spring Actuator 未授权访问 (/actuator/env)",
    "severity": "high",
    "status": "open",
    "cve_id": "CVE-2024-0000",
    "asset_name": "jw.example.edu",
    "endpoint_path": "/actuator/env",
    "asset_kind": "website",
    "business_system": "核心教务系统",
    "business_system_id": "site-jw.example.edu",
    "owner": "",
    "due_date": "2026-12-30",
    "summary": "公网可访问 https://jw.example.edu/actuator/env 端点，存在配置信息泄露风险。",
    "remediation": "在反代或应用侧关闭非必要 Actuator 端点，仅允许内网健康检查访问。",
    "source_report": "2026Q4渗透测试报告.pdf",
    "workspace_path": "/data/doops/files/security-reports/web/20261223-2026Q4渗透测试报告.pdf"
  }
]
```

### 字段约束
- `asset_kind`：`machine`（主机漏洞）| `repository`（代码漏洞）| `website`（网站漏洞）
- `severity`：`critical` | `high` | `medium` | `low` | `info`（严禁与标题中括号等级矛盾）
- `status`：`open`（待确认）| `triaged`（待修复）| `in_progress`（修复中）| `pending_verify`（待复测）| `closed`（已关闭）| `waived`（已豁免）
- `business_system` / `business_system_id`：必须对应 DoOps CMDB 真实业务系统，严禁填汇总报告名；未命中台账时留空
- `endpoint_path`：Web/接口漏洞的规范路径（不含查询参数，如 `/api/v1/export`），非 Web 漏洞留空
- `due_date`：`YYYY-MM-DD` 或留空
- `waive_reason`：当 `status = "waived"` 时填写豁免/误报理由
