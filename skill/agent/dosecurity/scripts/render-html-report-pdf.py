#!/usr/bin/env python3
"""Render a structured security analysis JSON spec into a print-ready A4 HTML/PDF report.

Supports two strictly separated modes:
  --mode technical  Internal technical dossier (SVG charts, KPI cards, risk matrix, blind spots)
  --mode notice     Sanitized executive/department notice (redaction gate blocks technical leaks)

Supports --html-only for environments without Chromium, and degrades gracefully to HTML with
structured JSON + coverage_gaps when Chrome/Chromium is unavailable.

Runs an automated QA gate:
  - pre-render leak/redaction scan on raw spec keys/values AND unescaped HTML (blocks before writing)
  - strict #RRGGBB accent validation (blocks CSS injection / headless SSRF)
  - pdfinfo page check, pdftotext leak/placeholder scan, pdffonts CJK font check (fails closed
    with qa_status="qa_skipped" and ok=false when required poppler tools are missing)
  - optional pdftoppm preview PNG generation (--preview-dir)
"""
import argparse
import html
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

CHROME_CANDIDATES = [
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "google-chrome",
    "chromium",
    "chromium-browser",
]

HEX_COLOR_RE = re.compile(r"^#[0-9A-Fa-f]{6}$")
CJK_PATTERN = re.compile(r"[\u4e00-\u9fff]")

SENSITIVE_KEY_RE = re.compile(
    r"(?:^|[._-])(?:"
    r"plain[_-]?password|password(?:[_-]?hash)?|passwd|db[_-]?password|root[_-]?password|admin[_-]?password|"
    r"api[_-]?key|access[_-]?key(?:[_-]?secret)?|private[_-]?key|"
    r"client[_-]?secret|jwt[_-]?secret|secret(?:[_-]?key)?|"
    r"access[_-]?token|refresh[_-]?token|auth[_-]?token|bearer[_-]?token|enrollment[_-]?token|id[_-]?token|token|"
    r"cookie|authorization(?:[_-]?header)?"
    r")$",
    re.IGNORECASE,
)

SECRET_LEAK_PATTERNS = [
    (r"ssh-rsa\s+[A-Za-z0-9+/=]{24,}", "raw RSA public/key body"),
    (r"ssh-ed25519\s+[A-Za-z0-9+/=]{24,}", "raw ED25519 key body"),
    (r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----", "private key header"),
    (r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b", "AWS access key ID"),
    (r"\bgh[pousr]_[A-Za-z0-9]{20,255}\b", "GitHub token"),
    (r"\bgithub_pat_[A-Za-z0-9_]{20,255}\b", "GitHub fine-grained PAT"),
    (r"\b(?:sk|rk)_live_[A-Za-z0-9]{16,255}\b", "Stripe live key"),
    (r"\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b", "JWT token"),
    (r"(?i)\bAuthorization\s*:\s*Bearer\s+(?!\[?REDACTED\]?\b)[^\s'\",;]{8,}", "Bearer authorization header"),
    (r"(?i)\bBearer\s+(?!\[?REDACTED\]?\b|authentication\b|authorization\b|token\b|header\b|scheme\b|credentials?\b)[A-Za-z0-9._~+/=-]{12,}", "Bearer token"),
    (r"(?i)\bAuthorization\s*:\s*Basic\s+(?!\[?REDACTED\]?\b)[A-Za-z0-9+/=]{8,}", "Basic authorization header"),
    (r"\bBasic\s+(?=[A-Za-z0-9+/]*[0-9+/=])[A-Za-z0-9+/]{12,}={0,2}\b", "Basic auth credential"),
    (r"(?i)[a-z][a-z0-9+.-]*://[^\s/:@]+:[^\s/@]+@[^\s/]+", "URL with embedded credentials"),
    (
        r"""(?i)(?:^|[\s{,(\[;])["']?(?:[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret|enrollment[_-]?token))["']?\s*[:=]\s*["']?(?!\[?REDACTED\]?(?:["'\s,;}\]`]|$)|\*{3,})[^\s'",;}\]`]{6,}""",
        "inline credential assignment",
    ),
    (r"(?i)\b(?:appid|nonce|sign)\s*[:=]\s*['\"]?[A-Za-z0-9_-]{8,}", "inline signed API parameter"),
    (r"\*注：[^*\n]+\*", "unrendered markdown emphasis"),
    (r"\{\{[^}]+\}\}", "unreplaced template placeholder"),
]

NOTICE_FORBIDDEN_PATTERNS = [
    (r"\b(?:10|127)\.\d{1,3}\.\d{1,3}\.\d{1,3}\b|\b172\.(?:1[6-9]|2\d|3[0-1])\.\d{1,3}\.\d{1,3}\b|\b192\.168\.\d{1,3}\.\d{1,3}\b", "internal IP address in notice mode"),
    (r"\b(?:10|127)\.\d{1,3}\.\d{1,3}\.[x*X]+\b|\b172\.(?:1[6-9]|2\d|3[0-1])\.\d{1,3}\.[x*X]+\b|\b192\.168\.\d{1,3}\.[x*X]+\b", "masked internal subnet in notice mode"),
    (r"(?i)\bCVE-\d{4}-\d{4,}\b", "CVE identifier in notice mode"),
    (r"\.(?:php|py|go|js|ts|sh):\d+", "source code file:line reference in notice mode"),
    (r"(?i)\b(?:frpc|frps|docker\.sock|whereRaw|REQUIREPASS)\b", "low-level technical token in notice mode"),
]


def esc(v):
    return html.escape(str(v if v is not None else ""), quote=True)


def validate_accent(value):
    if value is None or value == "":
        return "#7A232E"
    if not isinstance(value, str) or not HEX_COLOR_RE.fullmatch(value):
        raise ValueError("invalid accent color: expected #RRGGBB hex string")
    return value


def find_chrome(override=None):
    if override:
        if os.path.isfile(override) or shutil.which(override):
            return override
        raise FileNotFoundError(f"Chrome binary not found: {override}")
    for cand in CHROME_CANDIDATES:
        if cand.startswith("/") and os.path.isfile(cand):
            return cand
        resolved = shutil.which(cand)
        if resolved:
            return resolved
    raise FileNotFoundError("No Chrome/Chromium executable found for HTML-to-PDF rendering.")


def _append_unique(items, message):
    if message not in items:
        items.append(message)


def scan_text_for_leaks(text, mode, prefix="pre-render leak blocked"):
    errors = []
    if not text:
        return errors
    for pat, label in SECRET_LEAK_PATTERNS:
        if re.search(pat, text):
            _append_unique(errors, f"{prefix}: {label}")
    if mode == "notice":
        for pat, label in NOTICE_FORBIDDEN_PATTERNS:
            if re.search(pat, text):
                _append_unique(errors, f"notice redaction gate blocked: {label}")
    return errors


def scan_spec_for_leaks(value, mode, path="spec"):
    errors = []
    if value is None:
        return errors
    if isinstance(value, str):
        for err in scan_text_for_leaks(value, mode):
            _append_unique(errors, err)
        return errors
    if isinstance(value, list):
        for idx, item in enumerate(value):
            for err in scan_spec_for_leaks(item, mode, f"{path}[{idx}]"):
                _append_unique(errors, err)
        return errors
    if isinstance(value, dict):
        for key, nested in value.items():
            key_str = str(key)
            next_path = f"{path}.{key_str}"
            if SENSITIVE_KEY_RE.search(key_str):
                _append_unique(errors, f"pre-render leak blocked: forbidden sensitive key ({next_path})")
            for err in scan_spec_for_leaks(nested, mode, next_path):
                _append_unique(errors, err)
    return errors


def extract_plain_text_from_html(html_content):
    no_style = re.sub(r"<style[^>]*>.*?</style>", " ", html_content, flags=re.S | re.I)
    no_script = re.sub(r"<script[^>]*>.*?</script>", " ", no_style, flags=re.S | re.I)
    stripped = re.sub(r"<[^>]+>", " ", no_script)
    return html.unescape(stripped)


def render_bar_svg(chart):
    series = chart.get("series") or []
    if not series:
        return ""
    max_val = max((float(x.get("value", 0)) for x in series), default=1.0)
    if max_val <= 0:
        max_val = 1.0
    nice_max = max_val * 1.12
    n = len(series)
    left, right, top, bottom = 46, 20, 20, 32
    vb_w, vb_h = 740, 165
    plot_w = vb_w - left - right
    plot_h = vb_h - top - bottom
    step = plot_w / max(n, 1)
    bar_w = min(28.0, step * 0.68)

    tone_fill = {"critical": "#7A232E", "warning": "#9A4A2E", "pass": "#2C5E49", "info": "#475569"}
    parts = [
        f'<svg viewBox="0 0 {vb_w} {vb_h}" width="100%" style="max-height:118pt;display:block;margin:0 auto;" xmlns="http://www.w3.org/2000/svg" font-family="Noto Sans CJK SC, PingFang SC, Hiragino Sans GB, Microsoft YaHei, sans-serif">'
    ]
    for i in range(5):
        y = top + (plot_h * i / 4.0)
        val = int(round(nice_max * (4 - i) / 4.0))
        stroke = "#2A303B" if i == 4 else "#E6E0D8"
        dash = "" if i == 4 else ' stroke-dasharray="3 2"'
        parts.append(f'<line x1="{left}" y1="{y:.1f}" x2="{vb_w - right}" y2="{y:.1f}" stroke="{stroke}" stroke-width="0.8"{dash}/>')
        parts.append(f'<text x="{left - 6}" y="{y + 3:.1f}" text-anchor="end" font-size="6.8" fill="#6B7280">{val:,}</text>')

    for idx, item in enumerate(series):
        v = float(item.get("value", 0))
        h = (v / nice_max) * plot_h
        cx = left + step * idx + step / 2.0
        x = cx - bar_w / 2.0
        y = top + plot_h - h
        fill = tone_fill.get(str(item.get("status", "")).lower(), "#475569")
        parts.append(f'<rect x="{x:.1f}" y="{y:.1f}" width="{bar_w:.1f}" height="{max(h, 0.5):.1f}" rx="1" fill="{fill}"/>')
        if v == max_val or n <= 12:
            parts.append(f'<text x="{cx:.1f}" y="{max(y - 3, 10):.1f}" text-anchor="middle" font-size="6.5" font-weight="600" fill="{fill}">{int(v) if v.is_integer() else v:,}</text>')
        parts.append(f'<text x="{cx:.1f}" y="{top + plot_h + 12}" text-anchor="middle" font-size="6.6" fill="#4B5563">{esc(item.get("label", ""))}</text>')

    caption = chart.get("caption") or chart.get("title") or ""
    if caption:
        parts.append(f'<text x="{vb_w / 2:.1f}" y="{vb_h - 5}" text-anchor="middle" font-size="6.8" fill="#6B7280">{esc(caption)}</text>')
    parts.append("</svg>")
    return f'<div class="diagram-box">{"".join(parts)}</div>'


def render_table(tbl):
    headers = tbl.get("headers") or []
    rows = tbl.get("rows") or []
    cls = "crimson" if tbl.get("accent") else ""
    out = ["<table>"]
    if headers:
        out.append(f'<thead class="{cls}"><tr>' + "".join(f"<th>{esc(h)}</th>" for h in headers) + "</tr></thead>")
    out.append("<tbody>")
    for r in rows:
        out.append("<tr>" + "".join(f"<td>{esc(c)}</td>" for c in r) + "</tr>")
    out.append("</tbody></table>")
    return "".join(out)


def render_section(sec):
    parts = [f'<h2 class="sec-title"><span>{esc(sec.get("title", ""))}</span><span class="sec-tag">{esc(sec.get("tag", ""))}</span></h2>']
    for block in sec.get("blocks") or []:
        btype = block.get("type", "body")
        if btype == "body":
            parts.append(f'<p>{esc(block.get("text", ""))}</p>')
        elif btype == "callout":
            tone = block.get("tone", "")
            cls = f"callout {tone}".strip()
            title = f'<strong>{esc(block["title"])}：</strong>' if block.get("title") else ""
            parts.append(f'<div class="{cls}">{title}{esc(block.get("text", ""))}</div>')
        elif btype == "list":
            items = "".join(f"<li>{esc(x)}</li>" for x in (block.get("items") or []))
            parts.append(f'<ul class="clean">{items}</ul>')
        elif btype == "checklist":
            items = "".join(f'<li class="chk"><span class="chk-box">&#9744;</span><span>{esc(x)}</span></li>' for x in (block.get("items") or []))
            parts.append(f'<ul class="checklist">{items}</ul>')
        elif btype == "table":
            parts.append(render_table(block))
        elif btype == "chart":
            parts.append(render_bar_svg(block))
        elif btype == "h3":
            parts.append(f'<h3 class="sub-title">{esc(block.get("text", ""))}</h3>')
        elif btype == "code_note":
            parts.append(f'<div class="code-note">{esc(block.get("text", ""))}</div>')
        elif btype == "excluded_grid":
            cards = "".join(
                f'<div class="ex-item"><strong>{esc(x.get("title", ""))}：</strong>{esc(x.get("detail", ""))}</div>'
                for x in (block.get("items") or [])
            )
            parts.append(f'<div class="excluded-grid">{cards}</div>')
        elif btype == "pagebreak":
            parts.append('<div class="page-break"></div>')
    return "\n".join(parts)


def build_html(spec, mode):
    accent = validate_accent(spec.get("accent"))
    org = spec.get("organization", "安全运营中心")
    title = spec.get("title", "安全风险分析报告")
    subtitle = spec.get("subtitle", "")
    doc_id = spec.get("doc_id", "SEC-REPORT")
    date = spec.get("date", "")
    risk_badge = spec.get("risk_label", "P0 严重" if mode == "technical" else "风险提示")
    notice_text = spec.get("notice") or (
        "本报告仅面向内部技术复核与整改使用；不含口令、Token、原始公钥正文、员工隐私或攻击载荷。"
        if mode == "technical"
        else "本通报已执行脱敏处理，仅用于跨部门风险告知与协同整改，不含底层技术细节与敏感凭据。"
    )

    kpis = spec.get("kpis") or []
    kpi_html = ""
    if kpis:
        cards = []
        for idx, k in enumerate(kpis[:4]):
            cls = "kpi-card" if idx < 2 else "kpi-card neutral"
            ncls = "kpi-num crimson" if idx < 2 else "kpi-num"
            cards.append(f'<div class="{cls}"><div class="{ncls}">{esc(k.get("value", ""))}</div><div class="kpi-label">{esc(k.get("label", ""))}</div></div>')
        kpi_html = f'<div class="kpi-row">{"".join(cards)}</div>'

    meta = spec.get("meta") or []
    meta_html = ""
    if meta:
        items = "".join(
            f'<div class="meta-item"><div class="meta-k">{esc(m.get("key", ""))}</div><div class="meta-v">{esc(m.get("value", ""))}</div></div>'
            for m in meta
        )
        meta_html = f'<div class="meta-box">{items}</div>'

    sections_html = "\n".join(
        '<div class="page-break"></div>' if s.get("type") == "pagebreak" else render_section(s)
        for s in (spec.get("sections") or [])
    )
    footer_tag = "内部技术复核版" if mode == "technical" else "脱敏通报版"
    title_html = "<br>".join(esc(part) for part in str(title).splitlines())

    return f"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<title>{esc(title)}</title>
<style>
  @page {{ size: A4; margin: 11mm 13mm 11mm 13mm; }}
  * {{ box-sizing: border-box; }}
  html, body {{ margin: 0; padding: 0; background: #FFF; color: #1C2026; font-family: "WenQuanYi Micro Hei", "Noto Sans CJK SC", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Heiti SC", sans-serif; font-size: 8.2pt; line-height: 1.46; -webkit-print-color-adjust: exact; print-color-adjust: exact; }}
  .page-break {{ page-break-before: always; break-before: page; }}
  .cover-wrap {{ border: 0.75pt solid #E3DFDA; min-height: 268mm; position: relative; display: flex; flex-direction: column; }}
  .cover-stripe {{ position: absolute; left: 0; top: 0; bottom: 0; width: 7mm; background: {accent}; }}
  .cover-inner {{ margin-left: 7mm; padding: 14mm 13mm 10mm 13mm; display: flex; flex-direction: column; flex: 1; }}
  .cover-kicker {{ display: flex; justify-content: space-between; align-items: center; padding-bottom: 8pt; border-bottom: 1pt solid #DCD7D0; margin-bottom: 16mm; }}
  .cover-org {{ font-size: 9pt; font-weight: 600; color: {accent}; letter-spacing: 0.14em; }}
  .cover-class {{ font-size: 7.4pt; font-weight: 600; color: #FFF; background: {accent}; padding: 2pt 8pt; border-radius: 2pt; }}
  .cover-eyebrow {{ font-size: 8pt; font-weight: 600; color: #6B7280; letter-spacing: 0.12em; margin-bottom: 6pt; }}
  .cover-title {{ font-family: "Noto Serif CJK SC", "Source Han Serif SC", "Songti SC", "STSong", serif; font-size: 22pt; font-weight: 700; color: #15181C; line-height: 1.3; margin: 0 0 8pt 0; text-wrap: balance; word-break: keep-all; overflow-wrap: break-word; }}
  .cover-rule {{ width: 48pt; height: 3pt; background: {accent}; margin: 4pt 0 10pt 0; }}
  .cover-subtitle {{ font-size: 9.8pt; color: #4A5260; line-height: 1.55; margin: 0 0 12mm 0; }}
  .kpi-row {{ display: grid; grid-template-columns: repeat(4, 1fr); gap: 8pt; margin-bottom: 11mm; }}
  .kpi-card {{ border: 0.75pt solid #E3DFDA; border-top: 2.5pt solid {accent}; background: #FAF9F7; padding: 8pt 9pt; }}
  .kpi-card.neutral {{ border-top-color: #3D4A5A; }}
  .kpi-num {{ font-family: "Noto Serif CJK SC", "Songti SC", "STSong", serif; font-size: 15.5pt; font-weight: 700; color: #16191D; margin-bottom: 2pt; }}
  .kpi-num.crimson {{ color: {accent}; }}
  .kpi-label {{ font-size: 7pt; color: #5E6673; line-height: 1.35; white-space: pre-line; }}
  .meta-box {{ border: 0.75pt solid #DCD7D0; background: #FAF9F7; display: grid; grid-template-columns: 1fr 1fr; margin-bottom: 12mm; }}
  .meta-item {{ padding: 6.5pt 10pt; border-bottom: 0.5pt solid #E6E1DB; border-right: 0.5pt solid #E6E1DB; }}
  .meta-item:nth-child(2n) {{ border-right: none; }}
  .meta-item:nth-last-child(-n+2) {{ border-bottom: none; }}
  .meta-k {{ font-size: 6.7pt; color: {accent}; font-weight: 600; margin-bottom: 1.5pt; }}
  .meta-v {{ font-size: 7.7pt; color: #1E242B; line-height: 1.4; }}
  .cover-notice {{ border-left: 2.5pt solid {accent}; background: #FBF7F7; padding: 6pt 9pt; font-size: 7.3pt; color: #3E4550; line-height: 1.48; }}
  .cover-foot {{ margin-top: auto; padding-top: 8pt; border-top: 0.75pt solid #E3DFDA; display: flex; justify-content: space-between; font-size: 7.2pt; color: #6B7280; }}
  h2.sec-title {{ font-family: "Noto Serif CJK SC", "Songti SC", "STSong", serif; font-size: 12pt; font-weight: 700; color: #15181C; margin: 10pt 0 5pt 0; padding-bottom: 3pt; border-bottom: 1.2pt solid {accent}; display: flex; justify-content: space-between; align-items: baseline; break-after: avoid; }}
  h2.sec-title .sec-tag {{ font-family: "Noto Sans CJK SC", "PingFang SC", sans-serif; font-size: 6.7pt; font-weight: 600; color: {accent}; letter-spacing: 0.08em; }}
  h3.sub-title {{ font-size: 9pt; font-weight: 700; color: #1F2630; margin: 6pt 0 3pt 0; padding-left: 6pt; border-left: 2.5pt solid {accent}; break-after: avoid; }}
  p {{ margin: 0 0 4pt 0; text-align: justify; }}
  .callout {{ border-left: 2.8pt solid {accent}; background: #FAF9F7; padding: 5.5pt 8.5pt; margin: 4pt 0 6pt 0; font-size: 7.7pt; break-inside: avoid; }}
  .callout.ok {{ border-left-color: #2C5E49; background: #F4F8F6; }}
  .callout.dark {{ border-left-color: #2E3642; background: #F5F6F8; }}
  table {{ width: 100%; border-collapse: collapse; margin: 3.5pt 0 6pt 0; font-size: 7.3pt; line-height: 1.38; table-layout: auto; word-break: break-word; }}
  thead {{ display: table-header-group; }}
  tr {{ break-inside: avoid; }}
  thead th {{ background: #2A303B; color: #FFF; font-weight: 600; text-align: left; padding: 3.5pt 5pt; border: 0.5pt solid #2A303B; white-space: nowrap; }}
  thead.crimson th {{ background: {accent}; border-color: {accent}; }}
  tbody td {{ padding: 3.2pt 5pt; border: 0.5pt solid #DDD8D1; vertical-align: top; }}
  tbody tr:nth-child(even) td {{ background: #FAF9F7; }}
  ul.clean {{ margin: 2pt 0 5pt 0; padding-left: 13pt; }}
  ul.clean li {{ margin-bottom: 2.2pt; font-size: 7.5pt; }}
  ul.checklist {{ list-style: none; margin: 2pt 0 5pt 0; padding: 0; }}
  ul.checklist li.chk {{ display: flex; gap: 5pt; align-items: flex-start; font-size: 7.5pt; padding: 2pt 0; border-bottom: 0.4pt dashed #E3DFDA; break-inside: avoid; }}
  .chk-box {{ color: {accent}; font-size: 8.5pt; line-height: 1.1; }}
  .code-note {{ font-family: "DejaVu Sans Mono", "SF Mono", "Menlo", monospace; font-size: 6.8pt; background: #F7F5F2; border: 0.6pt solid #DED8D0; border-left: 2.2pt solid {accent}; padding: 4pt 6pt; margin: 3pt 0 5pt 0; white-space: pre-wrap; break-inside: avoid; }}
  .diagram-box {{ border: 0.75pt solid #DED8D0; background: #FCFBF9; padding: 5pt 6pt; margin: 4pt 0 6pt 0; break-inside: avoid; }}
  .excluded-grid {{ display: grid; grid-template-columns: 1fr 1fr; gap: 5pt; margin: 4pt 0 6pt 0; }}
  .ex-item {{ border: 0.6pt solid #D4DFD9; border-left: 2.2pt solid #2C5E49; background: #F6FAF8; padding: 4pt 6.5pt; font-size: 7.1pt; break-inside: avoid; }}
  .signoff {{ display: flex; justify-content: space-between; align-items: flex-end; border-top: 1pt solid #1C2026; padding-top: 7pt; margin-top: 10pt; font-size: 7.5pt; break-inside: avoid; }}
  .signoff-org {{ font-family: "Noto Serif CJK SC", "Songti SC", "STSong", serif; font-size: 10pt; font-weight: 700; color: {accent}; }}
  @media screen {{
    body {{ max-width: 100%; overflow-x: hidden; padding: 14px 16px; }}
    .cover-wrap {{ min-height: auto; }}
    .cover-inner {{ padding: 16px 18px; }}
    .kpi-row {{ grid-template-columns: repeat(auto-fit, minmax(130px, 1fr)); }}
    .meta-box, .excluded-grid {{ grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); }}
    table {{ display: block; overflow-x: auto; max-width: 100%; }}
  }}
</style>
</head>
<body>
<div class="cover-wrap">
  <div class="cover-stripe"></div>
  <div class="cover-inner">
    <div class="cover-kicker">
      <span class="cover-org">{esc(org)} · {esc(footer_tag)}</span>
      <span class="cover-class">{esc(risk_badge)}</span>
    </div>
    <div class="cover-eyebrow">{esc(doc_id)} · {esc(date)}</div>
    <h1 class="cover-title">{title_html}</h1>
    <div class="cover-rule"></div>
    <p class="cover-subtitle">{esc(subtitle)}</p>
    {kpi_html}
    {meta_html}
    <div class="cover-notice"><strong>口径与脱敏声明：</strong>{esc(notice_text)}</div>
    <div class="cover-foot"><span>{esc(org)}</span><span>{esc(doc_id)} · {esc(footer_tag)}</span></div>
  </div>
</div>
<div class="page-break"></div>
{sections_html}
<div class="signoff">
  <div style="font-size:7pt;color:#6B7280;">文档编号：{esc(doc_id)} · {esc(footer_tag)}</div>
  <div style="text-align:right;"><div class="signoff-org">{esc(org)}</div><div>{esc(date)}</div></div>
</div>
</body>
</html>
"""


def _run_tool(cmd, timeout=30):
    proc = subprocess.run(cmd, capture_output=True, timeout=timeout)
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", "replace").strip()
        raise RuntimeError(f"{cmd[0]} exited {proc.returncode}{': ' + err if err else ''}")
    return proc.stdout.decode("utf-8", "ignore")


def run_qa_gate(pdf_path, mode, has_cjk):
    errors = []
    info = {}
    missing_tools = []
    coverage_gaps = []

    if shutil.which("pdfinfo"):
        try:
            out = _run_tool(["pdfinfo", str(pdf_path)], timeout=30)
            for ln in out.splitlines():
                if ":" in ln:
                    k, v = ln.split(":", 1)
                    info[k.strip()] = v.strip()
        except (subprocess.SubprocessError, OSError, RuntimeError) as exc:
            errors.append(f"pdfinfo failed: {exc}")
    else:
        missing_tools.append("pdfinfo")

    if has_cjk:
        if shutil.which("pdffonts"):
            try:
                fonts_out = _run_tool(["pdffonts", str(pdf_path)], timeout=30)
                info["fonts_checked"] = True
                has_embedded_cjk = bool(
                    re.search(
                        r"(?i)(noto|cjk|han|pingfang|songti|hiragino|heiti|wqy|droidsansfallback|yahei|simsun|simhei|cid)",
                        fonts_out,
                    )
                )
                info["cjk_font_embedded"] = has_embedded_cjk
                if not has_embedded_cjk:
                    errors.append("missing embedded CJK font: install fonts-noto-cjk to avoid tofu boxes in Chinese PDF")
            except (subprocess.SubprocessError, OSError, RuntimeError) as exc:
                errors.append(f"pdffonts failed: {exc}")
        else:
            missing_tools.append("pdffonts")

    if shutil.which("pdftotext"):
        try:
            txt = _run_tool(["pdftotext", str(pdf_path), "-"], timeout=30)
            info["text_chars"] = len(txt)
            for err in scan_text_for_leaks(txt, mode, prefix="secret/format leak detected"):
                _append_unique(errors, err)
        except (subprocess.SubprocessError, OSError, RuntimeError) as exc:
            info["text_chars"] = -1
            errors.append(f"pdftotext failed: {exc}")
    else:
        info["text_chars"] = -1
        missing_tools.append("pdftotext")

    if missing_tools:
        tools_str = ", ".join(missing_tools)
        info["qa_status"] = "qa_skipped"
        info["missing_qa_tools"] = missing_tools
        errors.append(f"qa_skipped: missing required poppler tool(s): {tools_str}")
        coverage_gaps.append({
            "module": "pdf-qa-gate",
            "reason": f"missing poppler tool(s): {tools_str}",
            "impact": "post-render PDF text, page, or CJK font QA verification could not complete",
        })
    else:
        info["qa_status"] = "passed" if not errors else "failed"

    info["coverage_gaps"] = coverage_gaps
    return info, errors


def main():
    parser = argparse.ArgumentParser(description="Render JSON security report spec to print-ready A4 HTML/PDF.")
    parser.add_argument("--input", required=True, help="Input JSON specification path (or '-' for stdin)")
    parser.add_argument("--output", help="Output PDF path (required unless --html-only is set)")
    parser.add_argument("--mode", choices=["technical", "notice"], default="technical")
    parser.add_argument("--html-out", help="Path to write generated HTML report")
    parser.add_argument("--html-only", action="store_true", help="Render sanitized HTML only without invoking Chromium")
    parser.add_argument("--preview-dir", help="Optional directory to render preview PNGs via pdftoppm")
    parser.add_argument("--chrome", help="Explicit Chrome/Chromium binary path")
    args = parser.parse_args()

    if not args.html_only and not args.output:
        parser.error("--output is required unless --html-only is set")
    if args.html_only and not args.html_out and not args.output:
        parser.error("--html-out (or --output to derive .html path) is required with --html-only")

    try:
        raw = sys.stdin.read() if args.input == "-" else Path(args.input).read_text(encoding="utf-8")
        spec = json.loads(raw)
        if not isinstance(spec, dict):
            raise ValueError("input spec must be a JSON object")
    except (OSError, ValueError) as exc:
        print(json.dumps({"ok": False, "stage": "input", "errors": [str(exc)]}, ensure_ascii=False, indent=2), file=sys.stderr)
        return 2

    # 1. Validate accent and scan raw spec BEFORE html.escape so quoted/snake_case secrets cannot bypass QA.
    try:
        validate_accent(spec.get("accent"))
    except ValueError as exc:
        print(json.dumps({"ok": False, "stage": "validation", "errors": [str(exc)]}, ensure_ascii=False, indent=2), file=sys.stderr)
        return 2

    pre_errors = scan_spec_for_leaks(spec, args.mode)
    html_content = build_html(spec, args.mode)
    plain_check = extract_plain_text_from_html(html_content)
    for err in scan_text_for_leaks(plain_check, args.mode):
        _append_unique(pre_errors, err)

    if pre_errors:
        print(json.dumps({"ok": False, "stage": "pre_render_qa", "errors": pre_errors}, ensure_ascii=False, indent=2), file=sys.stderr)
        return 2

    out_pdf = Path(args.output).resolve() if args.output else None
    if out_pdf:
        out_pdf.parent.mkdir(parents=True, exist_ok=True)

    if args.html_only:
        html_path = Path(args.html_out).resolve() if args.html_out else out_pdf.with_suffix(".html")
        html_path.parent.mkdir(parents=True, exist_ok=True)
        html_path.write_text(html_content, encoding="utf-8")
        result = {
            "ok": True,
            "mode": args.mode,
            "output": None,
            "html_output": str(html_path),
            "pdf_generated": False,
            "qa_status": "html_only",
            "coverage_gaps": [
                {
                    "module": "pdf-render",
                    "reason": "--html-only requested",
                    "impact": "PDF not generated; sanitized HTML report delivered",
                }
            ],
            "errors": [],
        }
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0

    try:
        chrome = find_chrome(args.chrome)
    except FileNotFoundError as exc:
        # Graceful degradation: write sanitized HTML and emit structured coverage_gaps instead of crashing.
        fallback_html = Path(args.html_out).resolve() if args.html_out else out_pdf.with_suffix(".html")
        fallback_html.parent.mkdir(parents=True, exist_ok=True)
        fallback_html.write_text(html_content, encoding="utf-8")
        result = {
            "ok": False,
            "mode": args.mode,
            "output": None,
            "html_output": str(fallback_html),
            "pdf_generated": False,
            "degraded_to_html": True,
            "qa_status": "degraded_html_only",
            "coverage_gaps": [
                {
                    "module": "pdf-render",
                    "reason": str(exc),
                    "impact": f"PDF not generated; sanitized HTML written to {fallback_html} (print A4 PDF in browser or pass --html-only)",
                }
            ],
            "errors": [f"chromium_missing: {exc}"],
        }
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 4

    html_path = Path(args.html_out).resolve() if args.html_out else out_pdf.with_suffix(".rendered.html")
    html_path.parent.mkdir(parents=True, exist_ok=True)
    html_path.write_text(html_content, encoding="utf-8")

    cmd = [
        chrome,
        "--headless=new",
        "--no-sandbox",
        "--disable-gpu",
        "--hide-scrollbars",
        "--virtual-time-budget=8000",
        "--no-pdf-header-footer",
        f"--print-to-pdf={out_pdf}",
        html_path.as_uri(),
    ]
    try:
        proc = subprocess.run(cmd, capture_output=True, timeout=60)
        if proc.returncode != 0:
            err = proc.stderr.decode("utf-8", "replace").strip()[:400]
            print(
                json.dumps(
                    {
                        "ok": False,
                        "stage": "pdf_render",
                        "html_output": str(html_path) if args.html_out else None,
                        "pdf_generated": False,
                        "errors": [f"chromium exited {proc.returncode}{': ' + err if err else ''}"],
                    },
                    ensure_ascii=False,
                    indent=2,
                ),
                file=sys.stderr,
            )
            return 4
    except (subprocess.SubprocessError, OSError) as exc:
        print(
            json.dumps(
                {
                    "ok": False,
                    "stage": "pdf_render",
                    "html_output": str(html_path) if args.html_out else None,
                    "pdf_generated": False,
                    "errors": [f"chromium failed: {exc}"],
                },
                ensure_ascii=False,
                indent=2,
            ),
            file=sys.stderr,
        )
        return 4
    finally:
        if not args.html_out:
            html_path.unlink(missing_ok=True)

    has_cjk = bool(CJK_PATTERN.search(plain_check))
    info, qa_errors = run_qa_gate(out_pdf, args.mode, has_cjk)
    if args.preview_dir and shutil.which("pdftoppm"):
        pdir = Path(args.preview_dir).resolve()
        pdir.mkdir(parents=True, exist_ok=True)
        try:
            _run_tool(["pdftoppm", "-png", "-r", "120", str(out_pdf), str(pdir / "page")], timeout=60)
        except (subprocess.SubprocessError, OSError, RuntimeError) as exc:
            qa_errors.append(f"pdftoppm preview failed: {exc}")

    qa_ok = (len(qa_errors) == 0) and (info.get("qa_status") == "passed")
    result = {
        "ok": qa_ok,
        "output": str(out_pdf),
        "html_output": str(html_path) if args.html_out else None,
        "pdf_generated": True,
        "mode": args.mode,
        "qa_status": info.get("qa_status"),
        "missing_qa_tools": info.get("missing_qa_tools", []),
        "pages": info.get("Pages"),
        "text_chars": info.get("text_chars"),
        "cjk_font_embedded": info.get("cjk_font_embedded"),
        "coverage_gaps": info.get("coverage_gaps", []),
        "errors": qa_errors,
    }
    print(json.dumps(result, ensure_ascii=False, indent=2))
    return 0 if qa_ok else 3


if __name__ == "__main__":
    raise SystemExit(main())
