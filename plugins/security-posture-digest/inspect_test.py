#!/usr/bin/env python3
"""Unit tests for the standalone security-posture-digest plugin."""

import json
import os
import subprocess
import time
import unittest


SCRIPT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "scripts", "inspect.sh")


def run_plugin(digest_obj, extra_env=None):
    env = os.environ.copy()
    env["DOOPS_TARGET_CLUSTER"] = "prod-east"
    env["DOOPS_TARGET_INSTANCE"] = "admin"
    env["DOOPS_CATALOG_SECURITY_POSTURE_DIGEST"] = json.dumps(digest_obj, ensure_ascii=False)
    for key in (
        "LOOKBACK_HOURS",
        "MIN_SEVERITY",
        "INCLUDE_AUTH_EVENTS",
        "AUTH_FAIL_THRESHOLD",
        "DOOPS_PLUGIN_SECURITY_IGNORE_FINDINGS",
        "DOOPS_PLUGIN_SECURITY_IGNORE_FINDINGS_JSON",
    ):
        env.pop(key, None)
    if extra_env:
        env.update(extra_env)

    proc = subprocess.run(
        ["sh", SCRIPT_PATH],
        env=env,
        capture_output=True,
        text=True,
        check=True,
    )
    out = proc.stdout
    marker = "```json\n"
    idx = out.rfind(marker)
    assert idx >= 0, f"missing json block:\n{out}"
    end = out.find("\n```", idx + len(marker))
    assert end > idx, f"unterminated json block:\n{out}"
    return json.loads(out[idx + len(marker) : end]), out


class SecurityPostureDigestTests(unittest.TestCase):
    def test_clean_posture_is_quiet_idle(self):
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "security_skills_total": 6,
                "pillars": [
                    {"pillar": "surface", "label": "暴露面与关注漏洞", "enabled_skills": 1},
                    {"pillar": "runtime", "label": "主机与云原生运行态", "enabled_skills": 1},
                    {"pillar": "code", "label": "代码与供应链安全", "enabled_skills": 0},
                    {"pillar": "defense", "label": "边界防线与数据安全", "enabled_skills": 4},
                ],
                "security_runs": [],
                "auth_events": {"login_failed_count": 1, "rate_limited_count": 0, "forbidden_count": 0},
            }
        )
        self.assertEqual(payload["digest_kind"], "security")
        self.assertEqual(payload["status"], "pass")
        self.assertFalse(payload["has_meaningful_activity"])
        self.assertEqual(payload["security_issues"], [])

    def test_routine_patch_and_chmod_hygiene_stays_warning_without_false_critical(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "security_skills_total": 6,
                "pillars": [],
                "security_runs": [
                    {
                        "run_id": "run_sec_patch",
                        "schedule_name": "全校活跃 Linux 业务机每日网络安全巡检",
                        "skills": ["host-security"],
                        "category": "security",
                        "pillar": "runtime",
                        "status": "critical",
                        "finished_at_ms": now_ms - 3600 * 1000,
                        "critical_count": 2,
                        "warning_count": 16,
                        "top_issues": [
                            "核心组件与待更新补丁（16 项，例：edge-nginx-02 (198.51.100.211) 待更新软件包 283 个）",
                            "文件与容器安全基线（2 项，例：数据安全平台-DSC (172.16.70.5) 文件存在全局可写权限（0o777））",
                        ],
                    }
                ],
                "auth_events": {},
            }
        )
        self.assertEqual(payload["digest_kind"], "security")
        self.assertEqual(payload["status"], "warning")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertEqual(len(payload["security_issues"]), 1)

    def test_active_threat_and_auth_bruteforce_escalate_to_critical_and_redact(self):
        now_ms = int(time.time() * 1000)
        payload, raw_out = run_plugin(
            {
                "cluster": "prod-east",
                "security_skills_total": 6,
                "pillars": [],
                "security_runs": [
                    {
                        "run_id": "run_sec_vuln",
                        "schedule_name": "关注漏洞与暴露面每日快扫",
                        "skills": ["dosecurity-surface"],
                        "category": "security",
                        "pillar": "surface",
                        "status": "critical",
                        "finished_at_ms": now_ms - 600 * 1000,
                        "top_issues": ["发现高危漏洞未授权访问 Bearer synthetic_sec_tok_987654321"],
                    }
                ],
                "auth_events": {
                    "login_failed_count": 14,
                    "rate_limited_count": 2,
                    "forbidden_count": 1,
                    "top_source_ips": ["198.51.100.25(14次)"],
                    "top_actors": ["admin(14次)"],
                },
            }
        )
        self.assertEqual(payload["status"], "critical")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertNotIn("synthetic_sec_tok_987654321", raw_out)
        self.assertEqual(len(payload["security_issues"]), 2)
        self.assertTrue(any(h["kind"] == "auth_anomaly" for h in payload["security_highlights"]))

    def test_ignore_findings_and_critical_only_filter(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "security_skills_total": 4,
                "pillars": [],
                "security_runs": [
                    {
                        "run_id": "run_sec_ign",
                        "schedule_name": "测试环境漏洞快扫",
                        "skills": ["dosecurity-surface"],
                        "category": "security",
                        "pillar": "surface",
                        "status": "critical",
                        "finished_at_ms": now_ms - 300 * 1000,
                        "top_issues": ["发现高危漏洞 RCE"],
                    },
                    {
                        "run_id": "run_sec_warn",
                        "schedule_name": "主机基线巡检",
                        "skills": ["host-security"],
                        "category": "security",
                        "pillar": "runtime",
                        "status": "warning",
                        "finished_at_ms": now_ms - 300 * 1000,
                        "top_issues": ["待更新软件包 12 个"],
                    },
                ],
                "auth_events": {},
            },
            extra_env={
                "DOOPS_PLUGIN_SECURITY_IGNORE_FINDINGS_JSON": json.dumps(
                    [{"pattern": "测试环境", "scope": "schedule", "note": "dev"}]
                ),
                "MIN_SEVERITY": "critical",
            },
        )
        self.assertEqual(payload["status"], "pass")
        self.assertFalse(payload["has_meaningful_activity"])

    def test_upstream_ai_verdict_healthy_suppresses_false_positive_and_incident_uses_ai_actionable(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "security_skills_total": 6,
                "pillars": [],
                "security_runs": [
                    {
                        "run_id": "run_ai_healthy",
                        "schedule_name": "全校活跃 Linux 业务机每日网络安全巡检",
                        "skills": ["host-security"],
                        "category": "security",
                        "pillar": "runtime",
                        "status": "critical",
                        "finished_at_ms": now_ms - 600 * 1000,
                        "critical_count": 2,
                        "warning_count": 4,
                        "ai_verdict_level": "healthy",
                        "ai_headline": "候选信号均为已知厂商组件或静态基线欠账，无真实入侵",
                        "ai_actionable_count": 0,
                        "ai_actionable": [],
                        "top_issues": ["历史误报条目"],
                    },
                    {
                        "run_id": "run_ai_incident",
                        "schedule_name": "主机运行态排查",
                        "skills": ["host-security"],
                        "category": "security",
                        "pillar": "runtime",
                        "status": "warning",
                        "finished_at_ms": now_ms - 300 * 1000,
                        "warning_count": 1,
                        "ai_verdict_level": "incident",
                        "ai_headline": "业务机检测到 /etc/ld.so.preload 劫持文件",
                        "ai_actionable_count": 1,
                        "ai_actionable": ["[严重] app-01 (10.0.0.8)：/etc/ld.so.preload 非空"],
                        "top_issues": ["原始弱摘要"],
                    },
                ],
                "auth_events": {},
            }
        )
        self.assertEqual(payload["status"], "critical")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertEqual(len(payload["security_issues"]), 1)
        self.assertEqual(payload["security_issues"][0]["source"], "主机运行态排查")
        self.assertIn("ld.so.preload", payload["security_issues"][0]["summary"])


if __name__ == "__main__":
    unittest.main()
