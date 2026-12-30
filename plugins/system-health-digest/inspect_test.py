#!/usr/bin/env python3
"""Unit tests for the standalone system-health-digest plugin."""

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
    env["DOOPS_CATALOG_FLEET_HEALTH_DIGEST"] = json.dumps(digest_obj, ensure_ascii=False)
    for key in (
        "CPU_WARN_PCT",
        "MEM_WARN_PCT",
        "DISK_WARN_PCT",
        "GPU_WARN_PCT",
        "LOOKBACK_HOURS",
        "INCLUDE_SECURITY_RUNS",
        "INCLUDE_OFFLINE_HOSTS",
        "DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS",
        "DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS_JSON",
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


class SystemHealthDigestTests(unittest.TestCase):
    def test_all_healthy_is_quiet_idle(self):
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {"online": 7, "offline": 0, "online_names": ["admin", "worker-01"]},
                "overview": {
                    "total_assets": 120,
                    "healthy_assets": 120,
                    "avg_cpu_pct": 14.2,
                    "avg_mem_pct": 42.5,
                    "avg_disk_pct": 38.0,
                    "max_cpu_pct": 55.0,
                    "max_mem_pct": 72.1,
                    "max_disk_pct": 68.4,
                },
                "hot_resources": [
                    {
                        "asset_name": "普通业务主机 (10.0.0.10)",
                        "asset_id": "10.0.0.10",
                        "instance": "admin",
                        "cpu_pct": 55.0,
                        "mem_pct": 72.1,
                        "disk_pct": 68.4,
                        "status": "pass",
                    }
                ],
                "open_alerts": [],
                "abnormal_runs": [],
            }
        )
        self.assertEqual(payload["digest_kind"], "health")
        self.assertEqual(payload["status"], "pass")
        self.assertFalse(payload["has_meaningful_activity"])
        self.assertEqual(payload["hot_resources"], [])
        self.assertEqual(payload["abnormal_issues"], [])

    def test_resource_hotspots_and_recent_abnormal_runs(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {"online": 7, "offline": 0},
                "overview": {
                    "total_assets": 404,
                    "avg_cpu_pct": 18.0,
                    "avg_mem_pct": 52.0,
                    "avg_disk_pct": 41.0,
                    "max_cpu_pct": 69.9,
                    "max_mem_pct": 94.7,
                    "max_disk_pct": 86.2,
                },
                "hot_resources": [
                    {
                        "asset_name": "核心门户（WEB服务器）_centos7.9 (198.51.100.140)",
                        "asset_id": "198.51.100.140",
                        "instance": "admin",
                        "cpu_pct": 21.0,
                        "mem_pct": 94.7,
                        "disk_pct": 52.0,
                        "status": "warning",
                    },
                    {
                        "asset_name": "边缘业务节点 02 (198.51.100.184)",
                        "asset_id": "198.51.100.184",
                        "instance": "branch-node-02",
                        "cpu_pct": 15.0,
                        "mem_pct": 60.0,
                        "disk_pct": 86.2,
                        "status": "warning",
                    },
                ],
                "abnormal_runs": [
                    {
                        "run_id": "run_k8s_1",
                        "schedule_name": "K8s 集群日常巡检",
                        "skills": ["inspect-k8s-cluster"],
                        "status": "warning",
                        "finished_at_ms": now_ms - 1800 * 1000,
                        "warning_count": 3,
                        "top_issues": ["prod-east/admin · Pod 重启频繁：ns/app-web 近 1h 重启 6 次"],
                    },
                    {
                        "run_id": "run_old_1",
                        "schedule_name": "过期巡检",
                        "skills": ["inspect-host"],
                        "status": "critical",
                        "finished_at_ms": now_ms - 12 * 3600 * 1000,
                        "critical_count": 5,
                        "top_issues": ["应因超出 6 小时窗口被排除"],
                    },
                ],
            }
        )
        self.assertEqual(payload["digest_kind"], "health")
        self.assertEqual(payload["status"], "warning")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertEqual(len(payload["hot_resources"]), 2)
        self.assertEqual(len(payload["abnormal_issues"]), 1)
        self.assertIn("Pod 重启频繁", payload["abnormal_issues"][0]["summary"])
        self.assertGreaterEqual(len(payload["health_highlights"]), 4)

    def test_offline_agent_is_critical_and_secrets_redacted(self):
        now_ms = int(time.time() * 1000)
        payload, raw_out = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {
                    "online": 6,
                    "offline": 1,
                    "offline_list": [
                        {"cluster": "prod-east", "instance": "app-node", "last_seen": "2026-12-22T07:00:00Z"}
                    ],
                },
                "overview": {"total_assets": 40, "max_mem_pct": 96.2},
                "hot_resources": [
                    {
                        "asset_name": "核心数据库 (10.1.2.3)",
                        "asset_id": "10.1.2.3",
                        "instance": "admin",
                        "mem_pct": 96.2,
                        "issue_summary": "token=synthetic_secret_should_hide_9988",
                    }
                ],
                "abnormal_runs": [
                    {
                        "run_id": "run_sec",
                        "schedule_name": "主机安全基线巡检",
                        "skills": ["host-security"],
                        "status": "critical",
                        "finished_at_ms": now_ms - 600 * 1000,
                        "critical_count": 2,
                        "top_issues": ["发现弱口令 Bearer synthetic_tok_abc123456789"],
                    }
                ],
            },
            extra_env={"INCLUDE_SECURITY_RUNS": "true"},
        )
        self.assertEqual(payload["status"], "critical")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertNotIn("synthetic_secret_should_hide_9988", raw_out)
        self.assertNotIn("synthetic_tok_abc123456789", raw_out)
        self.assertTrue(any(h["kind"] == "agent_offline" for h in payload["health_highlights"]))

    def test_ignore_assets_and_security_toggle(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {"online": 7, "offline": 0},
                "overview": {"total_assets": 50},
                "hot_resources": [
                    {
                        "asset_name": "dev-sandbox-01",
                        "asset_id": "10.0.9.9",
                        "instance": "admin",
                        "mem_pct": 98.0,
                    }
                ],
                "abnormal_runs": [
                    {
                        "run_id": "run_sec_2",
                        "schedule_name": "主机安全巡检",
                        "skills": ["host-security"],
                        "status": "warning",
                        "finished_at_ms": now_ms - 300 * 1000,
                        "top_issues": ["SSH 暴力破解尝试"],
                    }
                ],
            },
            extra_env={
                "DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS_JSON": json.dumps(
                    [{"pattern": "dev-sandbox", "scope": "asset", "note": "test-box"}]
                ),
                "INCLUDE_SECURITY_RUNS": "false",
            },
        )
        self.assertEqual(payload["status"], "pass")
        self.assertFalse(payload["has_meaningful_activity"])

    def test_upstream_ai_verdict_healthy_suppresses_run_and_cleans_skill_suffix(self):
        now_ms = int(time.time() * 1000)
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {"online": 7, "offline": 0},
                "overview": {"total_assets": 50},
                "hot_resources": [
                    {
                        "asset_name": "食堂进销存系统 (10.0.0.18) · 主机网络安全与合规治理 Skill",
                        "asset_id": "10.0.0.18",
                        "instance": "admin",
                        "mem_pct": 92.0,
                    }
                ],
                "abnormal_runs": [
                    {
                        "run_id": "run_ai_ok",
                        "schedule_name": "主机基线巡检",
                        "skills": ["inspect-host"],
                        "status": "warning",
                        "finished_at_ms": now_ms - 300 * 1000,
                        "warning_count": 3,
                        "ai_verdict_level": "healthy",
                        "ai_headline": "核心门户数据库高内存为 Oracle SGA 共享内存正常预分配",
                        "ai_actionable_count": 0,
                        "ai_actionable": [],
                        "top_issues": ["核心门户数据库 内存 95.2%"],
                    }
                ],
            }
        )
        self.assertEqual(payload["status"], "warning")
        self.assertEqual(payload["abnormal_issues"], [])
        self.assertEqual(len(payload["hot_resources"]), 1)
        self.assertEqual(payload["hot_resources"][0]["asset_name"], "食堂进销存系统 (10.0.0.18)")


if __name__ == "__main__":
    unittest.main()
