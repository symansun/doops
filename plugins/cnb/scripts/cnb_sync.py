#!/usr/bin/env python3
"""Read-only CNB organization & repository discovery and catalog sync emitter.

Zero external dependencies (Python 3 stdlib only).
Never prints, logs, or persists credential payloads.
"""
from __future__ import annotations

import base64
import gzip
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from typing import Any

CATALOG_SYNC_GZ_PREFIX = "<!--DOOPS_CATALOG_SYNC_GZ:"
CATALOG_SYNC_GZ_SUFFIX = "-->"
MAX_RESOURCES_IN_ARTIFACT = 200
MAX_RESPONSE_BYTES = 4 * 1024 * 1024
ORG_SLUG_RE = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}$")
HOST_RE = re.compile(r"^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$")


def _env_bool(name: str, default: bool) -> bool:
    raw = os.environ.get(name, "").strip().lower()
    if not raw:
        return default
    return raw in ("1", "true", "yes", "on")


def _env_int(name: str, default: int, lo: int, hi: int) -> int:
    try:
        v = int(os.environ.get(name, "").strip() or default)
        return max(lo, min(hi, v))
    except Exception:
        return default


def redact_secret(text: str, secret: str) -> str:
    if not text:
        return ""
    if secret and len(secret) >= 4:
        text = text.replace(secret, "***REDACTED***")
    return text


def load_cnb_token() -> tuple[str, str]:
    """Load CNB token from DoOps runtime-opaque 0600 file if present."""
    cred_file = os.environ.get("DOOPS_CRED_FILE_CNB_CREDENTIAL", "").strip()
    if not cred_file:
        return "", "not_configured"
    try:
        with open(cred_file, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except Exception as exc:
        return "", f"cred_file_unreadable:{type(exc).__name__}"
    if isinstance(data, dict):
        for key in ("token", "CNB_TOKEN", "cnb_token", "api_token", "access_token", "password", "secret"):
            val = data.get(key)
            if isinstance(val, str) and val.strip():
                return val.strip(), "ok"
        for val in data.values():
            if isinstance(val, str) and val.strip():
                return val.strip(), "ok"
    return "", "cred_file_empty"


def parse_org_configs() -> list[dict[str, str]]:
    """Parse configured CNB orgs from DOOPS_PLUGIN_CNB_ORGS_JSON or CSV."""
    raw_json = os.environ.get("DOOPS_PLUGIN_CNB_ORGS_JSON", "").strip()
    orgs: list[dict[str, str]] = []
    if raw_json:
        try:
            decoded = json.loads(raw_json)
            if isinstance(decoded, list):
                for item in decoded:
                    if not isinstance(item, dict):
                        continue
                    slug = str(item.get("org_slug", "")).strip().strip("/")
                    if not slug:
                        continue
                    orgs.append(
                        {
                            "org_slug": slug,
                            "base_url": str(item.get("base_url", "cnb.cool")).strip() or "cnb.cool",
                            "include_sub_orgs": str(item.get("include_sub_orgs", "true")).strip().lower() or "true",
                            "include_archived": str(item.get("include_archived", "true")).strip().lower() or "true",
                            "enabled": str(item.get("enabled", "true")).strip().lower() or "true",
                        }
                    )
        except Exception:
            pass
    if orgs:
        return orgs

    raw_csv = os.environ.get("DOOPS_PLUGIN_CNB_ORGS", "").strip()
    if raw_csv:
        for part in raw_csv.split(","):
            slug = part.strip().strip("/")
            if slug:
                orgs.append(
                    {
                        "org_slug": slug,
                        "base_url": "cnb.cool",
                        "include_sub_orgs": "true",
                        "include_archived": "true",
                        "enabled": "true",
                    }
                )
    return orgs


def validate_org_slug(raw: str) -> str:
    """Strictly validate a CNB org_slug to prevent path traversal, query, or fragment injection."""
    slug = (raw or "").strip().strip("/")
    if not slug:
        raise ValueError("invalid_org_slug: org_slug is required")
    if any(ch in slug for ch in ("?", "#", "\\", "\r", "\n", "\t", " ")):
        raise ValueError(f"invalid_org_slug: disallowed characters in {slug!r}")
    if not ORG_SLUG_RE.match(slug):
        raise ValueError(f"invalid_org_slug: {slug!r} does not match ^[a-zA-Z0-9][a-zA-Z0-9._/-]{{0,127}}$")
    segments = slug.split("/")
    for seg in segments:
        if not seg or seg in (".", "..") or ".." in seg:
            raise ValueError(f"invalid_org_slug: disallowed path segment {seg!r}")
    return slug


def encode_org_slug_path(raw: str) -> str:
    """Validate and URL-encode each path segment of org_slug."""
    slug = validate_org_slug(raw)
    return "/".join(urllib.parse.quote(seg, safe="") for seg in slug.split("/"))


def normalize_cnb_host(base_host_or_url: str) -> str:
    """Validate an HTTPS-only CNB host or URL (rejecting http://, userinfo, ports, paths, queries)."""
    raw = (base_host_or_url or "cnb.cool").strip()
    if not raw:
        raw = "cnb.cool"
    if any(ch in raw for ch in ("@", "?", "#", "\\", " ", "\t", "\r", "\n")):
        raise ValueError(f"invalid_base_url: disallowed URL component in {raw!r}")
    if "://" in raw:
        parsed = urllib.parse.urlparse(raw)
        if parsed.scheme.lower() != "https":
            raise ValueError(f"invalid_base_url: only https:// is allowed, got {parsed.scheme!r}")
        if parsed.username or parsed.password or parsed.port is not None:
            raise ValueError("invalid_base_url: userinfo and custom ports are forbidden")
        if parsed.path not in ("", "/") or parsed.params or parsed.query or parsed.fragment:
            raise ValueError("invalid_base_url: path, query, and fragment are forbidden")
        host = (parsed.hostname or "").lower()
    else:
        if ":" in raw or "/" in raw.strip("/"):
            raise ValueError(f"invalid_base_url: host must not contain port or path ({raw!r})")
        host = raw.strip("/").lower()
    if not host or len(host) > 253 or not HOST_RE.match(host):
        raise ValueError(f"invalid_base_url: invalid hostname {host!r}")
    return host


def allowed_cnb_hosts(org_configs: list[dict[str, str]] | None = None) -> set[str]:
    """Return the strict allowlist of CNB hosts: cnb.cool plus hosts declared in DOOPS_PLUGIN_CNB_ORGS_JSON."""
    allowed = {"cnb.cool"}
    configs = org_configs if org_configs is not None else parse_org_configs()
    for item in configs:
        raw_base = str(item.get("base_url") or "").strip()
        if not raw_base:
            continue
        try:
            host = normalize_cnb_host(raw_base)
        except ValueError:
            continue
        allowed.add(host)
        if host.startswith("api.") and len(host) > 4:
            allowed.add(host[4:])
    return allowed


def resolve_urls(
    base_host_or_url: str,
    api_override: str = "",
    allowed_hosts: set[str] | None = None,
) -> tuple[str, str, str]:
    """Return (host, web_base, api_base) for an allowlisted HTTPS CNB instance."""
    host = normalize_cnb_host(base_host_or_url)
    allow = allowed_hosts if allowed_hosts is not None else allowed_cnb_hosts()
    canonical = host[4:] if host.startswith("api.") and len(host) > 4 else host
    if host not in allow and canonical not in allow:
        raise ValueError(f"disallowed_base_url: host {host!r} is not in allowed CNB hosts")
    web_base = f"https://{host}"
    override = (api_override or os.environ.get("DOOPS_CNB_API_BASE_URL", "")).strip().rstrip("/")
    if override:
        api_base = override
    elif host.startswith("api."):
        api_base = f"https://{host}"
    else:
        api_base = f"https://api.{host}"
    return host, web_base, api_base


def cnb_get_json(api_base: str, path: str, query: dict[str, Any] | None, token: str, timeout: int = 15) -> tuple[int, Any, dict[str, str], str]:
    """Perform a read-only GET request against CNB OpenAPI."""
    url = api_base.rstrip("/") + "/" + path.lstrip("/")
    if query:
        filtered = {k: str(v) for k, v in query.items() if v is not None and v != ""}
        if filtered:
            url += "?" + urllib.parse.urlencode(filtered)
    headers = {
        "Accept": "application/vnd.cnb.api+json, application/json",
        "User-Agent": "doops-cnb-plugin/1.0",
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read(MAX_RESPONSE_BYTES).decode("utf-8", errors="replace")
            resp_headers = {k.lower(): v for k, v in resp.headers.items()}
            data = json.loads(raw) if raw.strip() else None
            return resp.status, data, resp_headers, ""
    except urllib.error.HTTPError as exc:
        body = ""
        try:
            body = exc.read(MAX_RESPONSE_BYTES).decode("utf-8", errors="replace")[:300]
        except Exception:
            pass
        finally:
            try:
                exc.close()
            except Exception:
                pass
        return exc.code, None, {k.lower(): v for k, v in (exc.headers.items() if exc.headers else [])}, redact_secret(body or str(exc), token)
    except Exception as exc:
        return 0, None, {}, redact_secret(str(exc), token)


def fetch_paginated_list(
    api_base: str,
    path: str,
    base_query: dict[str, Any],
    token: str,
    page_size: int,
    max_pages: int = 50,
) -> tuple[list[dict[str, Any]], int, str]:
    """Paginate a CNB list endpoint. Returns (items, http_status, err_msg)."""
    collected: list[dict[str, Any]] = []
    for page in range(1, max_pages + 1):
        q = dict(base_query)
        q["page"] = page
        q["page_size"] = page_size
        status, data, headers, err = cnb_get_json(api_base, path, q, token)
        if status != 200:
            return collected, status, err
        if not isinstance(data, list) or len(data) == 0:
            break
        for item in data:
            if isinstance(item, dict):
                collected.append(item)
        total_hdr = headers.get("x-cnb-total", "").strip()
        if total_hdr.isdigit():
            if len(collected) >= int(total_hdr) or page * page_size >= int(total_hdr):
                break
            continue
        if len(data) < page_size:
            break
    return collected, 200, ""


def discover_cnb_orgs(
    org_configs: list[dict[str, str]],
    token: str,
    global_include_archived: bool,
    page_size: int,
    git_cred_ref: str,
    dry_run: bool,
    api_override: str = "",
    token_state: str = "ok",
) -> dict[str, Any]:
    now_iso = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    enabled_orgs = [o for o in org_configs if o.get("enabled", "true") != "false"]
    disabled_orgs = [o for o in org_configs if o.get("enabled", "true") == "false"]
    allow_hosts = allowed_cnb_hosts(org_configs)

    dedup_repos: dict[str, dict[str, Any]] = {}
    checks: list[dict[str, Any]] = []
    findings: list[dict[str, Any]] = []
    coverage_gaps: list[dict[str, Any]] = []
    failed_orgs: list[str] = []
    restricted_orgs: list[str] = []
    subgroups_seen: set[str] = set()
    cred_error = False

    if token_state.startswith("cred_file_"):
        if token_state == "cred_file_empty":
            coverage_gaps.append(
                {
                    "module": "cnb-credential",
                    "reason": "CNB 凭据文件为空",
                    "impact": "仅能访问公开组织与仓库，私有仓库可能不可见",
                }
            )
        else:
            cred_error = True
            findings.append(
                {
                    "id": "cnb-cred-file-error",
                    "title": "CNB 凭据文件读取异常",
                    "severity": "high",
                    "category": "credential",
                    "detail": token_state,
                }
            )
            checks.append(
                {
                    "id": "cnb.credential",
                    "name": "CNB 托管凭据读取",
                    "category": "credential",
                    "status": "critical",
                    "signal_class": "incident",
                    "value": "读取失败",
                    "detail": token_state,
                }
            )

    if not enabled_orgs:
        checks.append(
            {
                "id": "cnb.orgs.config",
                "name": "CNB 同步组织配置",
                "category": "config",
                "status": "info",
                "signal_class": "coverage_gap",
                "value": f"0 已启用（共 {len(org_configs)} 条）",
                "detail": "尚未启用任何 CNB 同步组织，请在插件工作台「CNB 同步组织配置」中登记组织路径（如 example-org）。",
            }
        )
        coverage_gaps.append(
            {
                "module": "cnb-orgs",
                "reason": "未配置已启用的 CNB 组织",
                "impact": "未执行仓库发现与同步",
            }
        )

    for org in enabled_orgs:
        raw_slug = str(org.get("org_slug") or "")
        try:
            slug = validate_org_slug(raw_slug)
            encoded_slug = encode_org_slug_path(slug)
            host, web_base, api_base = resolve_urls(
                org.get("base_url", "cnb.cool"),
                api_override,
                allowed_hosts=allow_hosts,
            )
        except ValueError as exc:
            bad_label = raw_slug.strip() or "invalid-org"
            failed_orgs.append(bad_label)
            checks.append(
                {
                    "id": f"cnb.org.invalid.{len(checks)+1}",
                    "name": f"组织配置校验 ({bad_label})",
                    "category": "config",
                    "status": "critical",
                    "signal_class": "incident",
                    "value": "配置无效",
                    "detail": str(exc),
                }
            )
            findings.append(
                {
                    "id": f"cnb-org-invalid-{len(findings)+1}",
                    "title": f"CNB 组织配置非法：{bad_label}",
                    "severity": "high",
                    "category": "config",
                    "detail": str(exc),
                }
            )
            continue
        include_sub = org.get("include_sub_orgs", "true") != "false"
        include_arch = global_include_archived and (org.get("include_archived", "true") != "false")

        org_status, org_data, _, org_err = cnb_get_json(api_base, f"/{encoded_slug}", None, token)
        if org_status in (401, 403):
            restricted_orgs.append(slug)
            checks.append(
                {
                    "id": f"cnb.org.{slug}",
                    "name": f"组织 {slug}",
                    "category": "permission",
                    "status": "critical",
                    "value": f"HTTP {org_status}",
                    "detail": f"无权访问 CNB 组织 {slug}（HTTP {org_status}）：{org_err}",
                }
            )
            findings.append(
                {
                    "id": f"cnb-restricted-{slug}",
                    "title": f"CNB 组织 {slug} 访问受限（HTTP {org_status}）",
                    "severity": "high",
                    "category": "permission",
                    "detail": f"当前凭据对 {slug} 权限不足或未授权，已跳过删除保护原有目录项。",
                    "evidence": org_err,
                }
            )
            coverage_gaps.append(
                {
                    "module": f"cnb:{slug}",
                    "reason": f"HTTP {org_status} 权限不足或未认证",
                    "impact": f"组织 {slug} 下私有仓库未被同步",
                }
            )
            continue
        if org_status != 200 or not isinstance(org_data, dict):
            failed_orgs.append(slug)
            checks.append(
                {
                    "id": f"cnb.org.{slug}",
                    "name": f"组织 {slug}",
                    "category": "availability",
                    "status": "critical",
                    "value": f"HTTP {org_status}",
                    "detail": f"查询 CNB 组织 {slug} 失败：{org_err}",
                }
            )
            findings.append(
                {
                    "id": f"cnb-org-failed-{slug}",
                    "title": f"CNB 组织 {slug} 查询失败",
                    "severity": "high",
                    "category": "availability",
                    "detail": f"接口返回 HTTP {org_status}，已保留已有目录项不做删除。",
                    "evidence": org_err,
                }
            )
            continue

        org_subgroups: list[dict[str, Any]] = []
        if include_sub:
            subs, sub_status, sub_err = fetch_paginated_list(
                api_base, f"/{encoded_slug}/-/sub-groups", {}, token, page_size
            )
            if sub_status == 200:
                org_subgroups = subs
                for sg in subs:
                    sg_path = str(sg.get("path") or sg.get("name") or "").strip()
                    if sg_path:
                        subgroups_seen.add(f"{host}:{sg_path}")
            else:
                coverage_gaps.append(
                    {
                        "module": f"cnb:{slug}:subgroups",
                        "reason": f"子组织列表查询返回 HTTP {sub_status}",
                        "impact": sub_err or "子组织统计可能不完整",
                    }
                )

        descendant_mode = "all" if include_sub else "sub"
        statuses_to_query = ["active", "archived"] if include_arch else ["active"]
        org_repos: list[dict[str, Any]] = []
        org_partial = False
        org_fetch_error = False

        for repo_state in statuses_to_query:
            items, rep_status, rep_err = fetch_paginated_list(
                api_base,
                f"/{encoded_slug}/-/repos",
                {"descendant": descendant_mode, "status": repo_state},
                token,
                page_size,
            )
            if rep_status in (401, 403):
                org_partial = True
                restricted_orgs.append(slug)
                findings.append(
                    {
                        "id": f"cnb-repos-restricted-{slug}-{repo_state}",
                        "title": f"组织 {slug}（{repo_state}）仓库列表受限",
                        "severity": "high",
                        "category": "permission",
                        "detail": f"HTTP {rep_status}：{rep_err}",
                    }
                )
                continue
            if rep_status != 200:
                org_fetch_error = True
                failed_orgs.append(slug)
                findings.append(
                    {
                        "id": f"cnb-repos-failed-{slug}-{repo_state}",
                        "title": f"组织 {slug}（{repo_state}）仓库分页拉取失败",
                        "severity": "medium",
                        "category": "availability",
                        "detail": f"HTTP {rep_status}：{rep_err}",
                    }
                )
                continue
            for r in items:
                r["_discovered_status"] = repo_state
                org_repos.append(r)

        expected_total = org_data.get("all_sub_repo_count") if include_sub else org_data.get("sub_repo_count")
        if isinstance(expected_total, int) and include_arch and len(org_repos) < expected_total:
            org_partial = True
            coverage_gaps.append(
                {
                    "module": f"cnb:{slug}:repos",
                    "reason": f"可见仓库 {len(org_repos)} 少于组织统计 {expected_total}",
                    "impact": "部分私有/受限仓库对当前凭据不可见，已按最小可见范围保留",
                }
            )

        for r in org_repos:
            repo_id = str(r.get("id") or "").strip()
            repo_path = str(r.get("path") or "").strip().strip("/")
            web_url = str(r.get("web_url") or "").strip()
            if not web_url and repo_path:
                web_url = f"{web_base}/{repo_path}"
            if not web_url:
                continue
            ext_id = f"cnb:{host}:{repo_id}" if repo_id else f"cnb:{host}:{repo_path}"
            is_archived = r.get("_discovered_status") == "archived" or bool(r.get("freeze")) or str(r.get("status", "")).lower() == "archived"
            repo_status_str = "archived" if is_archived else "active"
            visibility = str(r.get("visibility_level") or "Private").strip().lower()
            lang = ""
            if isinstance(r.get("languages"), dict):
                lang = str(r["languages"].get("language") or "").strip()
            desc = str(r.get("description") or "").strip()[:200]
            default_branch = str(r.get("default_branch") or "main").strip() or "main"

            dedup_repos[ext_id] = {
                "external_id": ext_id,
                "repo_id": repo_id,
                "provider": "CNB",
                "url": web_url,
                "default_branch": default_branch,
                "credential_ref": git_cred_ref,
                "name": repo_path or str(r.get("name") or "").strip(),
                "org_slug": slug,
                "repo_path": repo_path,
                "repo_status": repo_status_str,
                "visibility": visibility,
                "language": lang,
                "description": desc,
            }

        org_chk_status = "warning" if org_fetch_error else ("info" if org_partial else "pass")
        org_chk_extra: dict[str, str] = {}
        if org_fetch_error:
            org_chk_extra["signal_class"] = "warning"
        elif org_partial:
            org_chk_extra["signal_class"] = "coverage_gap"
        checks.append(
            {
                "id": f"cnb.org.{slug}",
                "name": f"组织 {slug}",
                "category": "discovery",
                "status": org_chk_status,
                **org_chk_extra,
                "value": f"{len(org_repos)} 仓库 / {len(org_subgroups)} 子组织",
                "detail": f"角色 {org_data.get('access_role', 'unknown')}，发现 {len(org_repos)} 个仓库（含子组织={include_sub}，含归档={include_arch}）。"
                + ("仓库列表接口部分请求失败。" if org_fetch_error else ("部分私有/受限仓库不可见（采样盲区）。" if org_partial else "")),
            }
        )

    repos_list = sorted(dedup_repos.values(), key=lambda x: (x["repo_path"], x["external_id"]))
    active_count = sum(1 for r in repos_list if r["repo_status"] == "active")
    archived_count = sum(1 for r in repos_list if r["repo_status"] == "archived")
    fail_total = len(set(failed_orgs)) + len(set(restricted_orgs)) + (1 if cred_error else 0)

    overall_status = "pass"
    if fail_total > 0:
        overall_status = "critical" if (cred_error or (len(enabled_orgs) > 0 and len(repos_list) == 0)) else "warning"

    resources_table = [
        {
            "path": r["repo_path"] or r["name"],
            "org": r["org_slug"],
            "visibility": r["visibility"],
            "status": r["repo_status"],
            "language": r["language"] or "-",
            "web_url": r["url"],
        }
        for r in repos_list[:MAX_RESOURCES_IN_ARTIFACT]
    ]

    metrics = [
        {"key": "cnb_orgs_total", "label": "已启用组织", "value": len(enabled_orgs), "unit": "个"},
        {"key": "cnb_subgroups_total", "label": "子组织数", "value": len(subgroups_seen), "unit": "个"},
        {"key": "cnb_repos_discovered", "label": "发现仓库总数", "value": len(repos_list), "unit": "个"},
        {"key": "cnb_repos_active", "label": "活跃仓库", "value": active_count, "unit": "个"},
        {"key": "cnb_repos_archived", "label": "已归档仓库", "value": archived_count, "unit": "个"},
        {"key": "cnb_sync_failed", "label": "失败/受限项", "value": fail_total, "unit": "项"},
    ]
    series = [
        {
            "asset_type": "cnb",
            "asset_id": "cnb-sync",
            "namespace": "",
            "origin": "cnb",
            "metric": m["key"],
            "device_id": "",
            "value": float(m["value"]),
        }
        for m in metrics
    ]

    summary = (
        f"扫描 {len(enabled_orgs)} 个 CNB 组织（停用 {len(disabled_orgs)} 个）、{len(subgroups_seen)} 个子组织，"
        f"共发现 {len(repos_list)} 个唯一仓库（活跃 {active_count}、归档 {archived_count}），"
        f"失败/受限 {fail_total} 项" + ("（预演模式未落库）" if dry_run else "")
    )

    artifact = {
        "target": {
            "cluster": os.environ.get("DOOPS_TARGET_CLUSTER") or None,
            "instance": os.environ.get("DOOPS_TARGET_INSTANCE") or None,
        },
        "status": overall_status,
        "summary": summary,
        "collected_at": now_iso,
        "metrics": metrics,
        "series": series,
        "checks": checks,
        "findings": findings,
        "resources": resources_table,
        "coverage_gaps": coverage_gaps,
    }
    sync_payload = {
        "source_plugin": "cnb",
        "dry_run": dry_run,
        "synced_at": now_iso,
        "orgs_scanned": len(enabled_orgs),
        "subgroups_scanned": len(subgroups_seen),
        "failed_orgs": sorted(set(failed_orgs)),
        "restricted_orgs": sorted(set(restricted_orgs)),
        "items": repos_list,
    }
    return {"artifact": artifact, "sync_payload": sync_payload}


def main() -> int:
    token, token_state = load_cnb_token()
    org_configs = parse_org_configs()
    include_archived = _env_bool("DOOPS_INPUT_INCLUDE_ARCHIVED", True)
    page_size = _env_int("DOOPS_INPUT_PAGE_SIZE", 50, 1, 100)
    dry_run = _env_bool("DOOPS_INPUT_DRY_RUN", False)
    git_cred_ref = os.environ.get("DOOPS_INPUT_GIT_CREDENTIAL_REF", "").strip()

    res = discover_cnb_orgs(
        org_configs=org_configs,
        token=token,
        global_include_archived=include_archived,
        page_size=page_size,
        git_cred_ref=git_cred_ref,
        dry_run=dry_run,
        token_state=token_state,
    )
    artifact = res["artifact"]

    art_json = redact_secret(json.dumps(artifact, ensure_ascii=False, separators=(",", ":")), token)
    sync_raw = redact_secret(json.dumps(res["sync_payload"], ensure_ascii=False, separators=(",", ":")), token)
    gz_b64 = base64.b64encode(gzip.compress(sync_raw.encode("utf-8"))).decode("ascii")

    md = (
        "## CNB 组织仓库资产同步\n\n"
        f"- **综合结论**：{artifact['status']} — {artifact['summary']}\n\n"
        "```json\n"
        f"{art_json}\n"
        "```\n"
        f"{CATALOG_SYNC_GZ_PREFIX}{gz_b64}{CATALOG_SYNC_GZ_SUFFIX}\n"
    )
    sys.stdout.write(md)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
