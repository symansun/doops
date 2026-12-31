#!/usr/bin/env python3
"""Unit tests for the standalone system-health-digest plugin."""

import json
import os
import subprocess
import tempfile
import time
import unittest


SCRIPT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "scripts", "inspect.sh")


def run_plugin(digest_obj=None, extra_env=None, digest_raw=None, path_override=None):
    env = os.environ.copy()
    env["DOOPS_TARGET_CLUSTER"] = "prod-east"
    env["DOOPS_TARGET_INSTANCE"] = "admin"
    for key in (
        "CPU_WARN_PCT",
        "MEM_WARN_PCT",
        "DISK_WARN_PCT",
        "GPU_WARN_PCT",
        "LOOKBACK_HOURS",
        "INCLUDE_SECURITY_RUNS",
        "INCLUDE_OFFLINE_HOSTS",
        "DOOPS_INPUT_CPU_WARN_PCT",
        "DOOPS_INPUT_MEM_WARN_PCT",
        "DOOPS_INPUT_DISK_WARN_PCT",
        "DOOPS_INPUT_GPU_WARN_PCT",
        "DOOPS_INPUT_LOOKBACK_HOURS",
        "DOOPS_INPUT_INCLUDE_SECURITY_RUNS",
        "DOOPS_INPUT_INCLUDE_OFFLINE_HOSTS",
        "DOOPS_NOW_EPOCH",
        "DOOPS_CATALOG_FLEET_HEALTH_DIGEST",
        "DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS",
        "DOOPS_PLUGIN_HEALTH_IGNORE_ASSETS_JSON",
    ):
        env.pop(key, None)
    if digest_raw is not None:
        env["DOOPS_CATALOG_FLEET_HEALTH_DIGEST"] = digest_raw
    elif digest_obj is not None:
        env["DOOPS_CATALOG_FLEET_HEALTH_DIGEST"] = json.dumps(digest_obj, ensure_ascii=False)
    if extra_env:
        env.update(extra_env)
    if path_override is not None:
        env["PATH"] = path_override

    proc = subprocess.run(
        ["/bin/sh", SCRIPT_PATH],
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


def make_no_python_bin_dir(tmp_dir):
    bin_dir = os.path.join(tmp_dir, "no_py_bin")
    os.makedirs(bin_dir, exist_ok=True)
    for tool in ("sh", "cat", "date", "sed", "tr", "printf"):
        for candidate in (f"/bin/{tool}", f"/usr/bin/{tool}"):
            if os.path.exists(candidate):
                dst = os.path.join(bin_dir, tool)
                if not os.path.exists(dst):
                    os.symlink(candidate, dst)
                break
    return bin_dir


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
            extra_env={"DOOPS_INPUT_INCLUDE_SECURITY_RUNS": "true"},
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
                "DOOPS_INPUT_INCLUDE_SECURITY_RUNS": "false",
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

    def test_doops_input_env_vars_all_seven_inputs_and_bare_fallback(self):
        now_ms = int(time.time() * 1000)
        digest = {
            "cluster": "prod-east",
            "agents": {"online": 4, "offline": 0},
            "overview": {"total_assets": 20, "max_cpu_pct": 72.0, "max_mem_pct": 78.0, "max_disk_pct": 77.0},
            "hot_resources": [
                {"asset_name": "cpu-node", "asset_id": "10.0.1.1", "instance": "w1", "cpu_pct": 72.0, "mem_pct": 40.0, "disk_pct": 40.0},
                {"asset_name": "mem-node", "asset_id": "10.0.1.2", "instance": "w1", "cpu_pct": 20.0, "mem_pct": 78.0, "disk_pct": 40.0},
                {"asset_name": "disk-node", "asset_id": "10.0.1.3", "instance": "w1", "cpu_pct": 20.0, "mem_pct": 40.0, "disk_pct": 77.0},
                {"asset_name": "gpu-node", "asset_id": "10.0.1.4", "instance": "w1", "cpu_pct": 20.0, "mem_pct": 40.0, "disk_pct": 40.0, "gpu_pct": 82.0},
            ],
            "abnormal_runs": [
                {
                    "run_id": "run_sec_12h",
                    "schedule_name": "主机安全巡检",
                    "skills": ["host-security"],
                    "category": "security",
                    "status": "warning",
                    "finished_at_ms": now_ms - 12 * 3600 * 1000,
                    "top_issues": ["待更新安全补丁"],
                }
            ],
            "recent_offline_hosts": [
                {"asset_name": "edge-09", "asset_id": "10.0.1.9", "collected_at_ms": now_ms - 1800 * 1000}
            ],
        }
        payload, _ = run_plugin(
            digest,
            extra_env={
                "DOOPS_INPUT_CPU_WARN_PCT": "70",
                "DOOPS_INPUT_MEM_WARN_PCT": "75",
                "DOOPS_INPUT_DISK_WARN_PCT": "75",
                "DOOPS_INPUT_GPU_WARN_PCT": "80",
                "DOOPS_INPUT_LOOKBACK_HOURS": "24",
                "DOOPS_INPUT_INCLUDE_SECURITY_RUNS": "true",
                "DOOPS_INPUT_INCLUDE_OFFLINE_HOSTS": "true",
                # Conflicting bare values must be ignored when DOOPS_INPUT_* is present
                "CPU_WARN_PCT": "95",
                "MEM_WARN_PCT": "95",
                "DISK_WARN_PCT": "95",
                "GPU_WARN_PCT": "95",
                "LOOKBACK_HOURS": "2",
                "INCLUDE_SECURITY_RUNS": "false",
                "INCLUDE_OFFLINE_HOSTS": "false",
            },
        )
        self.assertEqual(
            payload["applied_inputs"],
            {
                "cpu_warn_pct": 70.0,
                "mem_warn_pct": 75.0,
                "disk_warn_pct": 75.0,
                "gpu_warn_pct": 80.0,
                "lookback_hours": 24,
                "include_security_runs": True,
                "include_offline_hosts": True,
            },
        )
        self.assertEqual(payload["status"], "warning")
        self.assertTrue(payload["has_meaningful_activity"])
        self.assertEqual(len(payload["hot_resources"]), 4)
        self.assertEqual(len(payload["abnormal_issues"]), 2)
        check_ids = {c["id"] for c in payload["checks"]}
        self.assertIn("health.offline_hosts", check_ids)
        self.assertTrue(all(f.get("asset") for f in payload["findings"]))

        # Bare env fallback still works when DOOPS_INPUT_* is absent
        payload_bare, _ = run_plugin(digest, extra_env={"MEM_WARN_PCT": "75", "INCLUDE_OFFLINE_HOSTS": "true"})
        self.assertEqual(payload_bare["applied_inputs"]["mem_warn_pct"], 75.0)
        self.assertTrue(payload_bare["applied_inputs"]["include_offline_hosts"])
        self.assertEqual(len(payload_bare["hot_resources"]), 1)

    def test_missing_or_corrupt_snapshot_degrades_honestly_without_masked_pass(self):
        for label, raw_val, expected_code in (
            ("unset", None, "snapshot_missing"),
            ("empty", "", "snapshot_missing"),
            ("corrupt_json", "{corrupt", "snapshot_invalid"),
            ("non_object_json", "[]", "snapshot_invalid"),
        ):
            with self.subTest(case=label):
                payload, raw_out = run_plugin(digest_obj=None, digest_raw=raw_val)
                self.assertEqual(payload["status"], "info")
                self.assertNotEqual(payload["status"], "pass")
                self.assertTrue(payload["has_meaningful_activity"])
                self.assertEqual(payload["metrics"], [])
                self.assertEqual(len(payload["checks"]), 1)
                snap_chk = payload["checks"][0]
                self.assertEqual(snap_chk["id"], "fleet.snapshot")
                self.assertEqual(snap_chk["status"], "info")
                self.assertEqual(snap_chk["signal_class"], "coverage_gap")
                self.assertEqual(snap_chk["value"], expected_code)
                self.assertEqual(len(payload["coverage_gaps"]), 1)
                gap = payload["coverage_gaps"][0]
                self.assertIsInstance(gap, dict)
                self.assertEqual(gap["module"], "fleet_health_digest")
                self.assertTrue(gap["reason"])
                self.assertTrue(gap["impact"])
                self.assertNotIn("全部 0 个在线", raw_out)
                self.assertNotIn("0.0%", raw_out)
                self.assertNotIn("系统整体运行平稳", payload["summary"])

    def test_offline_agent_count_respects_truncated_total_and_posix_fallback(self):
        payload, _ = run_plugin(
            {
                "cluster": "prod-east",
                "agents": {
                    "online": 3,
                    "offline": 20,
                    "offline_list": [{"cluster": "prod-east", "instance": f"node-{i}"} for i in range(15)],
                },
                "overview": {"total_assets": 50},
            }
        )
        metrics = {m["key"]: m["value"] for m in payload["metrics"]}
        self.assertEqual(metrics["offline_agents_total"], 20)

        with tempfile.TemporaryDirectory() as tmp:
            no_py = make_no_python_bin_dir(tmp)
            fb_payload, _ = run_plugin(
                digest_obj=None,
                extra_env={"DOOPS_TARGET_CLUSTER": 'prod-"quoted"'},
                path_override=no_py,
            )
            self.assertEqual(fb_payload["status"], "info")
            self.assertTrue(fb_payload["has_meaningful_activity"])
            self.assertEqual(fb_payload["metrics"], [])
            self.assertEqual(fb_payload["cluster"], 'prod-"quoted"')
            self.assertEqual(len(fb_payload["coverage_gaps"]), 1)
            self.assertIsInstance(fb_payload["coverage_gaps"][0], dict)
            self.assertEqual(fb_payload["coverage_gaps"][0]["module"], "runtime")


if __name__ == "__main__":
    unittest.main()
