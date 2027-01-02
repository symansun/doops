"""Offline behavioral tests for render-html-report-pdf.py redlines."""

import importlib.util
import json
from pathlib import Path
import subprocess
import sys

import pytest

SCRIPT = Path(__file__).resolve().parent / "render-html-report-pdf.py"


def _load_module():
    spec = importlib.util.spec_from_file_location("render_html_report_pdf", SCRIPT)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _base_spec(**overrides):
    doc = {
        "organization": "安全运营中心",
        "doc_id": "SEC-TEST-001",
        "date": "2026-12-31",
        "title": "安全评估测试报告",
        "subtitle": "自动化离线验证",
        "sections": [
            {
                "title": "一、摘要",
                "tag": "SUMMARY",
                "blocks": [{"type": "body", "text": "本次巡检已完成，无敏感凭据输出。"}],
            }
        ],
    }
    doc.update(overrides)
    return doc


def _run_cli(tmp_path, spec_obj, extra_args, env=None):
    inp = tmp_path / "spec.json"
    inp.write_text(json.dumps(spec_obj, ensure_ascii=False), encoding="utf-8")
    return subprocess.run(
        [sys.executable, "-B", str(SCRIPT), "--input", str(inp), *extra_args],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        timeout=15,
    )


@pytest.mark.parametrize(
    "leak_text",
    [
        'password="MySuperSecretPassword123"',
        "api_key='SuperSecretApiKey999999'",
        'token: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456"',
        '{"password": "MySuperSecretPassword123"}',
        "db_password=SyntheticDbPassword123",
        "access_token=synthetic_access_token_999999",
        "AKIAIOSFODNN7EXAMPLE",
        "ghp_1234567890abcdefghijklmnopqrstuvwx",
        "Authorization: Bearer synthetic-bearer-token-12345",
        "-----BEGIN PKCS8 PRIVATE KEY-----",
        "https://admin:SyntheticPass123@internal.example.com/api",
    ],
)
def test_prereq_secret_gate_blocks_quoted_and_comprehensive_secrets_before_writing(tmp_path, leak_text):
    spec = _base_spec(
        sections=[{"title": "Leak", "tag": "T", "blocks": [{"type": "body", "text": leak_text}]}]
    )
    html_out = tmp_path / "out.html"
    res = _run_cli(tmp_path, spec, ["--mode", "technical", "--html-only", "--html-out", str(html_out)])
    assert res.returncode == 2
    assert not html_out.exists(), "HTML must never be written to disk when secret leak gate trips"
    err = json.loads(res.stderr)
    assert err["ok"] is False
    assert err["stage"] == "pre_render_qa"
    assert err["errors"]


def test_prereq_secret_gate_blocks_sensitive_snake_case_keys_in_spec(tmp_path):
    spec = _base_spec(api_key="not-even-inline-assigned")
    html_out = tmp_path / "out.html"
    res = _run_cli(tmp_path, spec, ["--mode", "technical", "--html-only", "--html-out", str(html_out)])
    assert res.returncode == 2
    assert not html_out.exists()
    err = json.loads(res.stderr)
    assert any("forbidden sensitive key" in e for e in err["errors"])


@pytest.mark.parametrize(
    "bad_accent",
    [
        "#000; } body { background-image: url(http://169.254.169.254/exfil); } .x { color: #000",
        "url(http://169.254.169.254/ssrf)",
        "#12345",
        "#GGGGGG",
        "red",
        123456,
    ],
)
def test_accent_strict_hex_validation_blocks_css_injection_ssrf(tmp_path, bad_accent):
    spec = _base_spec(accent=bad_accent)
    html_out = tmp_path / "out.html"
    res = _run_cli(tmp_path, spec, ["--mode", "technical", "--html-only", "--html-out", str(html_out)])
    assert res.returncode == 2
    assert not html_out.exists()
    err = json.loads(res.stderr)
    assert err["stage"] == "validation"
    assert any("accent" in e for e in err["errors"])


def test_html_only_succeeds_cleanly_without_chromium(tmp_path):
    spec = _base_spec(accent="#2C5E49")
    html_out = tmp_path / "report.html"
    res = _run_cli(tmp_path, spec, ["--mode", "technical", "--html-only", "--html-out", str(html_out)])
    assert res.returncode == 0, res.stderr
    assert html_out.exists() and html_out.stat().st_size > 100
    payload = json.loads(res.stdout)
    assert payload["ok"] is True
    assert payload["pdf_generated"] is False
    assert payload["qa_status"] == "html_only"
    assert payload["html_output"] == str(html_out.resolve())


def test_missing_chromium_degrades_gracefully_without_raw_crash(tmp_path):
    spec = _base_spec()
    html_out = tmp_path / "fallback.html"
    pdf_out = tmp_path / "report.pdf"
    res = _run_cli(
        tmp_path,
        spec,
        ["--mode", "technical", "--chrome", str(tmp_path / "nonexistent-chrome"), "--html-out", str(html_out), "--output", str(pdf_out)],
    )
    assert res.returncode == 4
    assert "Traceback" not in res.stderr
    assert html_out.exists(), "Sanitized HTML should still be written on graceful degradation"
    assert not pdf_out.exists()
    payload = json.loads(res.stdout)
    assert payload["ok"] is False
    assert payload["pdf_generated"] is False
    assert payload["degraded_to_html"] is True
    assert payload["qa_status"] == "degraded_html_only"
    assert any(g["module"] == "pdf-render" for g in payload["coverage_gaps"])


def test_run_qa_gate_does_not_return_ok_when_poppler_missing(tmp_path, monkeypatch):
    mod = _load_module()
    fake_pdf = tmp_path / "dummy.pdf"
    fake_pdf.write_bytes(b"%PDF-1.4\n%%EOF\n")
    monkeypatch.setattr(mod.shutil, "which", lambda _name: None)
    info, errors = mod.run_qa_gate(fake_pdf, "technical", has_cjk=True)
    assert info["qa_status"] == "qa_skipped"
    assert set(info["missing_qa_tools"]) == {"pdfinfo", "pdffonts", "pdftotext"}
    assert errors and any("qa_skipped" in e for e in errors)
    assert any(g["module"] == "pdf-qa-gate" for g in info["coverage_gaps"])


def test_cli_returns_non_ok_qa_skipped_when_poppler_missing_after_pdf_render(tmp_path):
    fake_chrome = tmp_path / "fake-chrome"
    fake_chrome.write_text(
        f"#!{sys.executable}\n"
        "import sys\n"
        "from pathlib import Path\n"
        "for a in sys.argv[1:]:\n"
        "    if a.startswith('--print-to-pdf='):\n"
        "        Path(a.split('=', 1)[1]).write_bytes(b'%PDF-1.4\\n%%EOF\\n')\n",
        encoding="utf-8",
    )
    fake_chrome.chmod(0o755)
    # Use empty PATH so pdfinfo/pdffonts/pdftotext cannot be found.
    spec = _base_spec()
    pdf_out = tmp_path / "report.pdf"
    res = _run_cli(
        tmp_path,
        spec,
        ["--mode", "technical", "--chrome", str(fake_chrome), "--output", str(pdf_out)],
        env={"PATH": str(tmp_path)},
    )
    assert res.returncode == 3
    payload = json.loads(res.stdout)
    assert payload["ok"] is False
    assert payload["pdf_generated"] is True
    assert payload["qa_status"] == "qa_skipped"
    assert set(payload["missing_qa_tools"]) == {"pdfinfo", "pdffonts", "pdftotext"}
    assert any("qa_skipped" in e for e in payload["errors"])


def test_notice_mode_blocks_internal_ip_and_cve_unconditionally(tmp_path):
    spec = _base_spec(
        sections=[{"title": "内部细节", "tag": "S", "blocks": [{"type": "body", "text": "主机 10.10.2.5 存在 CVE-2024-12345 漏洞"}]}]
    )
    html_out = tmp_path / "notice.html"
    res = _run_cli(tmp_path, spec, ["--mode", "notice", "--html-only", "--html-out", str(html_out)])
    assert res.returncode == 2
    assert not html_out.exists()
    err = json.loads(res.stderr)
    assert any("internal IP" in e for e in err["errors"])
    assert any("CVE" in e for e in err["errors"])
