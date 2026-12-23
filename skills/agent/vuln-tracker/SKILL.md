---
name: vuln-tracker
description: 解析外部渗透测试、上级安全通报或第三方漏扫报告（PDF/Word/Excel/HTML/Markdown/截图），关联 DoOps 资产台账、去重核验，并输出标准 doops-vuln-import 结构化清单供用户在对话中确认写入漏洞管理库。
---

# 漏洞报告解析与入库助手（vuln-tracker）

当用户上传漏洞报告或要求将漏洞整理进入 DoOps「安全中心 → 漏洞管理」时，严格按以下步骤执行：

## 1. 读取并解析报告原文
- 若报告位于工作区 `.doops/vuln-reports/`，按文件类型只读提取完整文本与表格：
  - Markdown / TXT / CSV / JSON / HTML：直接用 `Read` 或 `python3` 解析；
  - PDF：优先使用 `pdftotext` 或 `python3`（`pypdf` / `pdfplumber` / `fitz`）提取；
  - DOCX / XLSX：使用 `python3`（`zipfile` + `xml.etree.ElementTree` 或 `python-docx` / `openpyxl`）提取；
- **严禁编造或遗漏报告中的漏洞条目**，严禁输出任何凭据明文。

## 2. 关联 DoOps 真实资产与去重
- 调用 `mcp_doops_inventory_search` 按域名、IP、系统名或仓库名核对每条漏洞对应的 DoOps 资产（网站、主机、K8s 工作负载、镜像、代码库），补全 `asset_name`、`asset_kind` 与 `business_system`。
- 若用户要求初筛（例如确认站点是否仍在线、是否已下线或为测试环境），仅执行**只读核查**，不要擅自执行任何变更。

## 3. 对话展示预览清单并等待用户微调
- 先用清晰的中文表格列出所有提取到的漏洞（序号、标题、等级、CVE/通报号、关联资产、建议状态、整改建议摘要），标注疑似误报或已下线项。
- 在回复末尾附带一个标准的 ` ```doops-vuln-import ` JSON 代码块（控制台会自动识别该代码块并展示「一键确认写入漏洞库」按钮；若用户在后续对话中提出调整如“第 3 条豁免、第 1 条指派给张工”，请重新输出更新后的完整 ` ```doops-vuln-import ` JSON 代码块）：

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
    "workspace_path": ".doops/vuln-reports/20261222-2026Q4渗透测试报告.pdf"
  }
]
```

### 字段约束
- `severity`：`critical` | `high` | `medium` | `low` | `info`
- `status`：`open`（待确认）| `triaged`（待修复）| `in_progress`（修复中）| `pending_verify`（待复测）| `closed`（已关闭）| `waived`（已豁免）
- `asset_kind`：`website` | `machine` | `cluster` | `image` | `repository` | `other`
- `due_date`：`YYYY-MM-DD` 或留空
- `waive_reason`：当 `status = "waived"` 时填写豁免/误报理由
