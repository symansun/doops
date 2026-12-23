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

## 2. 按三大类严格归类并关联 DoOps 资产
每条漏洞必须归入以下三类之一（通过 `asset_kind` 字段落库）：
- **主机漏洞**：`asset_kind = "machine"`（操作系统、中间件端口、内网 IP、网络设备、SSH/DNS/TLS 等）
- **代码漏洞**：`asset_kind = "repository"`（源码静态审计、依赖漏洞、硬编码凭据、CI/部署脚本风险等）
- **网站漏洞**：`asset_kind = "website"`（Web 应用、域名、SQL 注入、XSS、越权、Swagger/Actuator 等）

同时调用 `mcp_doops_inventory_search` 核对 DoOps 现有资产台账，补全 `asset_name` 与 `business_system`；如需初筛（确认站点是否在线/已下线），仅执行**只读核查**。

## 3. 对话展示预览清单并等待用户确认
- 先用清晰中文表格列出提取到的全部漏洞（序号、分类、标题、等级、CVE/编号、关联资产、建议状态、整改建议摘要）。
- 在回复末尾附带一个标准的 ` ```doops-vuln-import ` JSON 代码块（控制台会自动识别该代码块并展示「确认写入漏洞库」按钮）：

```doops-vuln-import
[
  {
    "title": "jw.example.edu Spring Actuator 未授权访问",
    "severity": "high",
    "status": "open",
    "cve_id": "CVE-2024-0000",
    "asset_name": "jw.example.edu",
    "asset_kind": "website",
    "business_system": "教务管理系统",
    "owner": "",
    "due_date": "2026-12-30",
    "summary": "公网可访问 /actuator/env 端点，存在配置信息泄露风险。",
    "remediation": "在反代或应用侧关闭非必要 Actuator 端点，仅允许内网健康检查访问。",
    "source_report": "2026Q4渗透测试报告.pdf",
    "workspace_path": "/data/doops/files/security-reports/web/20261223-2026Q4渗透测试报告.pdf"
  }
]
```

### 字段约束
- `asset_kind`：`machine`（主机漏洞）| `repository`（代码漏洞）| `website`（网站漏洞）
- `severity`：`critical` | `high` | `medium` | `low` | `info`
- `status`：`open`（待确认）| `triaged`（待修复）| `in_progress`（修复中）| `pending_verify`（待复测）| `closed`（已关闭）| `waived`（已豁免）
- `due_date`：`YYYY-MM-DD` 或留空
- `waive_reason`：当 `status = "waived"` 时填写豁免/误报理由
