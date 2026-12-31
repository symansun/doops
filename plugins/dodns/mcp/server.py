#!/usr/bin/env python3
"""Standalone zero-dependency stdio MCP Server packaged inside the DoDNS plugin.

Runs completely outside the DoOps Agent binary: synced with the plugin package
under <skills_root>/dodns/mcp/server.py and invoked via platform_mcp_servers.
Enforces path confinement, zero plaintext secret inputs, timestamped backups,
SOA bumping, named-checkzone / rndc reload validation, and automatic rollback.
"""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent.parent / "scripts"
sys.path.insert(0, str(SCRIPT_DIR))
import dodns  # noqa: E402

SECRET_KEYS = {
    "password", "passwd", "secret", "token", "api_key", "apikey",
    "access_key", "access_key_secret", "private_key", "authorization",
}
ALLOWED_BIND_ROOTS = ("/etc/bind", "/var/named", "/etc/named", "/var/cache/bind")

TOOLS = [
    {
        "name": "query",
        "description": "Send a read-only raw UDP DNS wire query (zero dig dependency).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["server", "name"],
            "properties": {
                "server": {"type": "string"},
                "port": {"type": "integer", "minimum": 1, "maximum": 65535},
                "name": {"type": "string"},
                "type": {"type": "string", "enum": sorted(dodns.QTYPE)},
                "norecurse": {"type": "boolean"},
            },
        },
    },
    {
        "name": "check_recursion",
        "description": "Probe whether this query was granted recursion (recursion_granted from RA and rcode). RA=1 alone does not assert open recursion. Optional named_conf is classified with the same BIND rules as open, restricted, disabled, or unknown.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["server"],
            "properties": {
                "server": {"type": "string"},
                "port": {"type": "integer", "minimum": 1, "maximum": 65535},
                "probe_name": {"type": "string"},
                "named_conf": {"type": "string"},
            },
        },
    },
    {
        "name": "zone_render",
        "description": "Render a minimal authoritative BIND zone template without writing files.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["zone", "ns_host", "ns_ip"],
            "properties": {
                "zone": {"type": "string"},
                "ns_host": {"type": "string"},
                "ns_ip": {"type": "string"},
            },
        },
    },
    {
        "name": "zone_check",
        "description": "Read-only syntax check of a confined BIND zone file using named-checkzone when installed.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["zone", "zone_file"],
            "properties": {
                "zone": {"type": "string"},
                "zone_file": {"type": "string"},
            },
        },
    },
    {
        "name": "record_add",
        "description": "Add a DNS record to a BIND zone file with backup, SOA bump, named-checkzone, optional rndc reload, and automatic rollback on failure.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["zone_file", "name", "type", "value"],
            "properties": {
                "zone": {"type": "string"},
                "zone_file": {"type": "string"},
                "name": {"type": "string"},
                "type": {"type": "string", "enum": sorted(dodns.SUPPORTED_RECORD_TYPES)},
                "value": {"type": "string"},
                "ttl": {"type": "integer", "minimum": 1, "maximum": 604800},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "record_replace",
        "description": "Replace a DNS record in a BIND zone file with backup, SOA bump, validation, and automatic rollback on failure.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["zone_file", "name", "type", "value"],
            "properties": {
                "zone": {"type": "string"},
                "zone_file": {"type": "string"},
                "name": {"type": "string"},
                "type": {"type": "string", "enum": sorted(dodns.SUPPORTED_RECORD_TYPES)},
                "value": {"type": "string"},
                "ttl": {"type": "integer", "minimum": 1, "maximum": 604800},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "record_delete",
        "description": "Delete a DNS record from a BIND zone file with backup, SOA bump, validation, and automatic rollback on failure.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["zone_file", "name", "type"],
            "properties": {
                "zone": {"type": "string"},
                "zone_file": {"type": "string"},
                "name": {"type": "string"},
                "type": {"type": "string", "enum": sorted(dodns.SUPPORTED_RECORD_TYPES)},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "alidns_ensure",
        "description": "Idempotently ensure an AliDNS record using DoOps runtime-opaque credential file (never accepts secrets in arguments).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["domain", "rr", "value"],
            "properties": {
                "domain": {"type": "string"},
                "rr": {"type": "string"},
                "type": {"type": "string", "enum": ["A", "AAAA", "CNAME", "TXT", "MX"]},
                "value": {"type": "string"},
                "ttl": {"type": "integer", "minimum": 1, "maximum": 86400},
                "dry_run": {"type": "boolean"},
                "wait_public_seconds": {"type": "integer", "minimum": 0, "maximum": 300},
            },
        },
    },
    {
        "name": "policy_status",
        "description": "Inspect BIND named.conf RPZ/ACL/RRL blocking policy status and rule counts (read-only).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "named_conf": {"type": "string"},
                "rpz_file": {"type": "string"},
                "acl_file": {"type": "string"},
                "acl_name": {"type": "string"},
            },
        },
    },
    {
        "name": "blocklist_list",
        "description": "List active domain and IP blocking rules from BIND RPZ and ACL files (read-only).",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "rpz_file": {"type": "string"},
                "acl_file": {"type": "string"},
                "acl_name": {"type": "string"},
                "filter_kind": {"type": "string", "enum": ["all", "domain", "answer_ip", "client_ip", "acl_deny"]},
            },
        },
    },
    {
        "name": "rpz_init",
        "description": "Initialize a BIND 9 RPZ zone file with SOA/NS, named-checkzone validation, and named.conf integration snippets.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["rpz_file"],
            "properties": {
                "rpz_file": {"type": "string"},
                "rpz_zone": {"type": "string"},
                "ttl": {"type": "integer", "minimum": 1, "maximum": 604800},
                "overwrite": {"type": "boolean"},
                "dry_run": {"type": "boolean"},
                "view": {"type": "string"},
                "acl_file": {"type": "string"},
                "acl_name": {"type": "string"},
                "allow_query_clients": {"type": "string"},
            },
        },
    },
    {
        "name": "block_domain",
        "description": "Idempotently block or passthru a domain (and optionally subdomains) in a BIND 9 RPZ zone with backup, named-checkzone, optional rndc reload, and rollback on failure.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["rpz_file", "domain"],
            "properties": {
                "rpz_file": {"type": "string"},
                "rpz_zone": {"type": "string"},
                "domain": {"type": "string"},
                "action": {"type": "string", "enum": sorted(dodns.RPZ_ACTIONS)},
                "include_subdomains": {"type": "boolean"},
                "sinkhole_ip": {"type": "string"},
                "reason": {"type": "string"},
                "expires": {"type": "string"},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "unblock_domain",
        "description": "Remove a domain block from a BIND 9 RPZ zone with backup, named-checkzone, optional rndc reload, and rollback on failure.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["rpz_file", "domain"],
            "properties": {
                "rpz_file": {"type": "string"},
                "rpz_zone": {"type": "string"},
                "domain": {"type": "string"},
                "include_subdomains": {"type": "boolean"},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "block_ip",
        "description": "Block an IP/CIDR via RPZ (answer_ip/client_ip) or BIND ACL deny-list (acl_deny) with infrastructure IP safety guards, backup, validation, and automatic rollback.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["ip"],
            "properties": {
                "scope": {"type": "string", "enum": sorted(dodns.IP_BLOCK_SCOPES)},
                "ip": {"type": "string"},
                "rpz_file": {"type": "string"},
                "rpz_zone": {"type": "string"},
                "acl_file": {"type": "string"},
                "acl_name": {"type": "string"},
                "named_conf": {"type": "string"},
                "action": {"type": "string", "enum": sorted(dodns.RPZ_ACTIONS)},
                "sinkhole_ip": {"type": "string"},
                "reason": {"type": "string"},
                "expires": {"type": "string"},
                "protected_ips": {"type": "array", "items": {"type": "string"}},
                "force_protected": {"type": "boolean"},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
    {
        "name": "unblock_ip",
        "description": "Remove an IP/CIDR block from RPZ (answer_ip/client_ip) or BIND ACL deny-list (acl_deny) with backup, validation, and automatic rollback.",
        "inputSchema": {
            "type": "object",
            "additionalProperties": False,
            "required": ["ip"],
            "properties": {
                "scope": {"type": "string", "enum": sorted(dodns.IP_BLOCK_SCOPES)},
                "ip": {"type": "string"},
                "rpz_file": {"type": "string"},
                "rpz_zone": {"type": "string"},
                "acl_file": {"type": "string"},
                "acl_name": {"type": "string"},
                "named_conf": {"type": "string"},
                "dry_run": {"type": "boolean"},
                "reload": {"type": "boolean"},
            },
        },
    },
]


def reject_secrets(obj, path=""):
    if isinstance(obj, dict):
        for k, v in obj.items():
            kl = str(k).lower()
            if kl in SECRET_KEYS or "password" in kl or "secret" in kl or "private_key" in kl:
                raise ValueError(f"forbidden sensitive argument {path + k!r}")
            reject_secrets(v, f"{path}{k}.")
    elif isinstance(obj, list):
        for i, item in enumerate(obj):
            reject_secrets(item, f"{path}[{i}].")


def resolve_zone_file(raw: str) -> Path:
    val = (raw or "").strip()
    if not val or "\x00" in val or ".." in Path(val).parts:
        raise ValueError("zone_file contains disallowed path traversal")
    p = Path(val)
    if not p.is_absolute():
        cwd = Path.cwd().resolve()
        resolved = (cwd / p).resolve()
        if cwd not in resolved.parents:
            raise ValueError("relative zone_file escapes working directory")
        return resolved
    resolved = p.resolve()
    roots = list(ALLOWED_BIND_ROOTS)
    extra = os.environ.get("DODNS_ALLOWED_ZONE_ROOT", "").strip()
    if extra and Path(extra).is_absolute() and ".." not in Path(extra).parts:
        roots.append(extra)
    for root in roots:
        root_p = Path(root).resolve() if Path(root).exists() else Path(root)
        if root_p in resolved.parents:
            return resolved
    raise ValueError("zone_file must be relative to workspace or under /etc/bind, /var/named, /etc/named, /var/cache/bind")


def resolve_bin(env_name: str, default_name: str) -> str | None:
    custom = os.environ.get(env_name, "").strip()
    if custom:
        return custom
    return shutil.which(default_name)


def run_zone_mutation(op: str, args: dict) -> dict:
    zone_path = resolve_zone_file(args["zone_file"])
    text = zone_path.read_text(encoding="utf-8")
    name = str(args["name"]).strip()
    rtype = str(args["type"]).strip().upper()
    dry_run = bool(args.get("dry_run", False))

    if op == "record_add":
        updated, serial = dodns.append_record(text, dodns.Record(name, rtype, str(args["value"]).strip(), args.get("ttl")))
        changed = 1
    elif op == "record_replace":
        updated, serial, changed = dodns.replace_record(text, dodns.Record(name, rtype, str(args["value"]).strip(), args.get("ttl")))
    elif op == "record_delete":
        updated, serial, changed = dodns.delete_record(text, name, rtype)
    else:
        raise ValueError(f"unsupported mutation {op}")

    if dry_run:
        return {"operation": op, "dry_run": True, "zone_file": str(zone_path), "serial": serial, "changed": changed}

    backup = dodns._write_with_backup(str(zone_path), updated)
    result = {"operation": op, "dry_run": False, "zone_file": str(zone_path), "backup": backup, "serial": serial, "changed": changed}

    def rollback(stage: str, msg: str):
        shutil.copy2(backup, zone_path)
        raise RuntimeError(f"{stage} failed ({msg}); zone file automatically restored from backup {Path(backup).name}")

    zone = str(args.get("zone") or "").strip()
    if zone:
        check_bin = resolve_bin("DODNS_CHECKZONE_BIN", "named-checkzone")
        if check_bin:
            proc = subprocess.run([check_bin, zone, str(zone_path)], capture_output=True, text=True, timeout=30)
            if proc.returncode != 0:
                rollback("named-checkzone", (proc.stderr or proc.stdout).strip())
            result["checkzone"] = "ok"
        else:
            result["checkzone"] = "binary_not_installed"

    if args.get("reload"):
        rndc_bin = resolve_bin("DODNS_RNDC_BIN", "rndc")
        if not rndc_bin:
            rollback("rndc_reload", "rndc binary not installed")
        cmd = [rndc_bin, "reload"] + ([zone] if zone else [])
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
        if proc.returncode != 0:
            rollback("rndc_reload", (proc.stderr or proc.stdout).strip())
        result["reload"] = "ok"

    return result


def _write_or_backup(target_path: Path, content: str) -> tuple[bool, str]:
    existed = target_path.exists()
    if existed:
        return True, dodns._write_with_backup(str(target_path), content)
    target_path.parent.mkdir(parents=True, exist_ok=True)
    target_path.write_text(content, encoding="utf-8")
    return False, ""


def _rollback_file(target_path: Path, existed: bool, backup: str, stage: str, msg: str):
    if existed and backup:
        shutil.copy2(backup, target_path)
        raise RuntimeError(f"{stage} failed ({msg}); file automatically restored from backup {Path(backup).name}")
    target_path.unlink(missing_ok=True)
    raise RuntimeError(f"{stage} failed ({msg}); newly created file automatically removed")


def _validate_and_reload_rpz(rpz_path: Path, rpz_zone: str, reload_flag: bool, existed: bool, backup: str) -> dict:
    meta: dict[str, str] = {}
    if rpz_zone:
        check_bin = resolve_bin("DODNS_CHECKZONE_BIN", "named-checkzone")
        if check_bin:
            proc = subprocess.run([check_bin, rpz_zone, str(rpz_path)], capture_output=True, text=True, timeout=30)
            if proc.returncode != 0:
                _rollback_file(rpz_path, existed, backup, "named-checkzone", (proc.stderr or proc.stdout).strip())
            meta["checkzone"] = "ok"
        else:
            meta["checkzone"] = "binary_not_installed"
    if reload_flag:
        rndc_bin = resolve_bin("DODNS_RNDC_BIN", "rndc")
        if not rndc_bin:
            _rollback_file(rpz_path, existed, backup, "rndc_reload", "rndc binary not installed")
        cmd = [rndc_bin, "reload"] + ([rpz_zone] if rpz_zone else [])
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=30)
        if proc.returncode != 0:
            _rollback_file(rpz_path, existed, backup, "rndc_reload", (proc.stderr or proc.stdout).strip())
        meta["reload"] = "ok"
    return meta


def run_rpz_init(args: dict) -> dict:
    rpz_path = resolve_zone_file(str(args["rpz_file"]))
    rpz_zone = dodns.normalize_block_domain(str(args.get("rpz_zone") or "rpz.local"))
    ttl = int(args.get("ttl") or 300)
    overwrite = bool(args.get("overwrite", False))
    dry_run = bool(args.get("dry_run", False))
    content = dodns.render_rpz_zone(rpz_zone, ttl=ttl)
    existed = rpz_path.exists()
    if existed and not overwrite:
        raise FileExistsError(f"RPZ file already exists (pass overwrite=true to replace): {rpz_path}")
    snippet = dodns.render_rpz_named_conf_snippet(
        rpz_zone,
        str(rpz_path),
        acl_file=str(args["acl_file"]) if str(args.get("acl_file") or "").strip() else None,
        acl_name=str(args.get("acl_name") or "dodns_blocked_clients"),
        view=str(args.get("view") or "") or None,
        allow_query_clients=str(args.get("allow_query_clients") or "internal_clients"),
    )
    if dry_run:
        return {"operation": "rpz_init", "dry_run": True, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "named_conf_snippet": snippet}
    was_existing, backup = _write_or_backup(rpz_path, content)
    meta = _validate_and_reload_rpz(rpz_path, rpz_zone, False, was_existing, backup)
    return {"operation": "rpz_init", "dry_run": False, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "backup": backup, "named_conf_snippet": snippet, **meta}


def run_domain_block_mutation(op: str, args: dict) -> dict:
    rpz_path = resolve_zone_file(str(args["rpz_file"]))
    rpz_zone = dodns.normalize_block_domain(str(args.get("rpz_zone") or "rpz.local"))
    text = rpz_path.read_text(encoding="utf-8")
    domain = str(args["domain"])
    include_subdomains = bool(args.get("include_subdomains", True))
    dry_run = bool(args.get("dry_run", False))
    if op == "block_domain":
        action = str(args.get("action") or "nxdomain")
        updated, serial, changed = dodns.upsert_rpz_domain_block(
            text,
            domain,
            action,
            include_subdomains=include_subdomains,
            sinkhole_ip=args.get("sinkhole_ip"),
            reason=str(args.get("reason") or ""),
            expires=str(args.get("expires") or ""),
        )
    else:
        updated, serial, changed = dodns.remove_rpz_domain_block(
            text, domain, include_subdomains=include_subdomains,
        )
    if dry_run:
        return {"operation": op, "dry_run": True, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "serial": serial, "changed": changed}
    backup = dodns._write_with_backup(str(rpz_path), updated)
    meta = _validate_and_reload_rpz(rpz_path, rpz_zone, bool(args.get("reload", False)), True, backup)
    return {"operation": op, "dry_run": False, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "backup": backup, "serial": serial, "changed": changed, **meta}


def run_ip_block_mutation(op: str, args: dict) -> dict:
    scope = str(args.get("scope") or "answer_ip").strip()
    if scope not in dodns.IP_BLOCK_SCOPES:
        raise ValueError(f"unsupported IP block scope: {scope!r}")
    ip_val = str(args["ip"])
    dry_run = bool(args.get("dry_run", False))
    reload_flag = bool(args.get("reload", False))

    if scope == "acl_deny":
        raw_acl = str(args.get("acl_file") or "").strip()
        if not raw_acl:
            raise ValueError("acl_file is required when scope is 'acl_deny'")
        acl_path = resolve_zone_file(raw_acl)
        acl_name = str(args.get("acl_name") or "dodns_blocked_clients")
        existed = acl_path.exists()
        text = acl_path.read_text(encoding="utf-8") if existed else ""
        if op == "block_ip":
            protected = [str(p) for p in (args.get("protected_ips") or [])]
            updated, target, changed = dodns.upsert_acl_ip_block(
                text,
                ip_val,
                acl_name=acl_name,
                reason=str(args.get("reason") or ""),
                expires=str(args.get("expires") or ""),
                protected_ips=protected,
                force_protected=bool(args.get("force_protected", False)),
            )
        else:
            if not existed:
                raise FileNotFoundError(f"ACL file not found: {acl_path}")
            updated, target, changed = dodns.remove_acl_ip_block(text, ip_val, acl_name=acl_name)
        if dry_run:
            return {"operation": op, "scope": scope, "dry_run": True, "acl_file": str(acl_path), "acl_name": acl_name, "target": target, "changed": changed}
        was_existing, backup = _write_or_backup(acl_path, updated)
        result: dict = {"operation": op, "scope": scope, "dry_run": False, "acl_file": str(acl_path), "acl_name": acl_name, "target": target, "backup": backup, "changed": changed}
        named_conf_raw = str(args.get("named_conf") or "").strip()
        if named_conf_raw:
            conf_path = resolve_zone_file(named_conf_raw)
            checkconf_bin = resolve_bin("DODNS_CHECKCONF_BIN", "named-checkconf")
            if checkconf_bin:
                proc = subprocess.run([checkconf_bin, str(conf_path)], capture_output=True, text=True, timeout=30)
                if proc.returncode != 0:
                    _rollback_file(acl_path, was_existing, backup, "named-checkconf", (proc.stderr or proc.stdout).strip())
                result["checkconf"] = "ok"
            else:
                result["checkconf"] = "binary_not_installed"
        if reload_flag:
            rndc_bin = resolve_bin("DODNS_RNDC_BIN", "rndc")
            if not rndc_bin:
                _rollback_file(acl_path, was_existing, backup, "rndc_reconfig", "rndc binary not installed")
            proc = subprocess.run([rndc_bin, "reconfig"], capture_output=True, text=True, timeout=30)
            if proc.returncode != 0:
                _rollback_file(acl_path, was_existing, backup, "rndc_reconfig", (proc.stderr or proc.stdout).strip())
            result["reload"] = "ok"
        return result

    raw_rpz = str(args.get("rpz_file") or "").strip()
    if not raw_rpz:
        raise ValueError("rpz_file is required for 'answer_ip' and 'client_ip' scopes")
    rpz_path = resolve_zone_file(raw_rpz)
    rpz_zone = dodns.normalize_block_domain(str(args.get("rpz_zone") or "rpz.local"))
    text = rpz_path.read_text(encoding="utf-8")
    if op == "block_ip":
        protected = [str(p) for p in (args.get("protected_ips") or [])]
        updated, serial, owner, changed = dodns.upsert_rpz_ip_block(
            text,
            ip_val,
            scope=scope,
            action=str(args.get("action") or "nxdomain"),
            sinkhole_ip=args.get("sinkhole_ip"),
            reason=str(args.get("reason") or ""),
            expires=str(args.get("expires") or ""),
            protected_ips=protected,
            force_protected=bool(args.get("force_protected", False)),
        )
    else:
        updated, serial, owner, changed = dodns.remove_rpz_ip_block(text, ip_val, scope=scope)
    if dry_run:
        return {"operation": op, "scope": scope, "dry_run": True, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "owner": owner, "serial": serial, "changed": changed}
    backup = dodns._write_with_backup(str(rpz_path), updated)
    meta = _validate_and_reload_rpz(rpz_path, rpz_zone, reload_flag, True, backup)
    return {"operation": op, "scope": scope, "dry_run": False, "rpz_file": str(rpz_path), "rpz_zone": rpz_zone, "owner": owner, "backup": backup, "serial": serial, "changed": changed, **meta}


def run_blocklist_list(args: dict) -> dict:
    acl_name = str(args.get("acl_name") or "dodns_blocked_clients")
    filter_kind = str(args.get("filter_kind") or "all").strip()
    rpz_files: list[Path] = []
    acl_files: list[Path] = []
    if str(args.get("rpz_file") or "").strip():
        rpz_files.append(resolve_zone_file(str(args["rpz_file"])))
    if str(args.get("acl_file") or "").strip():
        acl_files.append(resolve_zone_file(str(args["acl_file"])))
    if not rpz_files and not acl_files:
        pol = dodns.inspect_bind_blocking_policy("/etc/bind/named.conf", acl_name=acl_name)
        rpz_files = [Path(p) for p in pol.get("rpz_files", [])]
        acl_files = [Path(p) for p in pol.get("acl_files", [])]

    rules: list[dict] = []
    for rf in rpz_files:
        if rf.is_file():
            rules.extend(dodns.parse_rpz_rules(rf.read_text(encoding="utf-8", errors="replace"), source_file=str(rf)))
    for af in acl_files:
        if af.is_file():
            rules.extend(dodns.parse_acl_blocklist(af.read_text(encoding="utf-8", errors="replace"), acl_name=acl_name, source_file=str(af)))

    counts = {
        "total": len(rules),
        "domain": sum(1 for r in rules if r["kind"] == "domain"),
        "answer_ip": sum(1 for r in rules if r["kind"] == "answer_ip"),
        "client_ip": sum(1 for r in rules if r["kind"] == "client_ip"),
        "acl_deny": sum(1 for r in rules if r["kind"] == "acl_deny"),
        "expired": sum(1 for r in rules if r.get("expired")),
    }
    if filter_kind != "all":
        rules = [r for r in rules if r["kind"] == filter_kind]
    return {"count": len(rules), "counts": counts, "rules": rules}


def _alidns_timeout_seconds(args: dict) -> int:
    """Compute subprocess timeout aligned with ensure-alidns-record.mjs (default 180s, max 300s + buffer)."""
    raw_wait = args.get("wait_public_seconds")
    if raw_wait is None:
        wait_secs = 180
    else:
        wait_secs = max(0, min(300, int(raw_wait)))
    return max(210, wait_secs + 30)


def dispatch_tool(name: str, args: dict) -> str:
    if not isinstance(args, dict):
        raise ValueError("arguments must be an object")
    reject_secrets(args)
    if name == "query":
        res = dodns.raw_udp_query(
            str(args["server"]).strip(),
            str(args["name"]).strip(),
            str(args.get("type") or "A").upper(),
            int(args.get("port") or 53),
            rd=not bool(args.get("norecurse", False)),
        )
        return json.dumps(res, ensure_ascii=False)
    if name == "check_recursion":
        res = dodns.raw_udp_query(
            str(args["server"]).strip(),
            str(args.get("probe_name") or "example.com").strip(),
            "A",
            int(args.get("port") or 53),
            rd=True,
        )
        out = {
            "server": res["server"],
            "recursion_granted": bool(res["ra"] and res["rcode"] == 0),
            "ra": res["ra"],
            "rcode": res["rcode"],
        }
        named_raw = str(args.get("named_conf") or "").strip()
        if named_raw:
            conf_path = resolve_zone_file(named_raw)
            detail = dodns.classify_bind_recursion_detail(
                conf_path.read_text(encoding="utf-8", errors="replace"),
                base_dir=str(conf_path.parent),
            )
            out["recursion_policy"] = detail["policy"]
            out["policy_evidence"] = detail["evidence"]
            out["open_recursion"] = detail["policy"] == "open"
        return json.dumps(out, ensure_ascii=False)
    if name == "zone_render":
        return dodns.render_minimal_zone(str(args["zone"]), str(args["ns_host"]), str(args["ns_ip"]))
    if name == "zone_check":
        zone_path = resolve_zone_file(str(args["zone_file"]))
        zone = str(args["zone"]).strip()
        check_bin = resolve_bin("DODNS_CHECKZONE_BIN", "named-checkzone")
        if check_bin:
            proc = subprocess.run([check_bin, zone, str(zone_path)], capture_output=True, text=True, timeout=30)
            if proc.returncode != 0:
                raise RuntimeError(f"named-checkzone failed: {(proc.stderr or proc.stdout).strip()}")
            return json.dumps({"zone": zone, "zone_file": str(zone_path), "checkzone": "ok", "output": proc.stdout.strip()}, ensure_ascii=False)
        raw = zone_path.read_text(encoding="utf-8")
        return json.dumps({"zone": zone, "zone_file": str(zone_path), "checkzone": "binary_not_installed", "has_soa": "SOA" in raw.upper()}, ensure_ascii=False)
    if name in ("record_add", "record_replace", "record_delete"):
        return json.dumps(run_zone_mutation(name, args), ensure_ascii=False)
    if name == "alidns_ensure":
        node_bin = os.environ.get("DODNS_NODE", "node")
        script = str(SCRIPT_DIR / "ensure-alidns-record.mjs")
        cmd = [
            node_bin, script,
            "--domain", str(args["domain"]).strip(),
            "--rr", str(args["rr"]).strip(),
            "--value", str(args["value"]).strip(),
        ]
        if args.get("type"):
            cmd += ["--type", str(args["type"]).upper()]
        if args.get("ttl"):
            cmd += ["--ttl", str(int(args["ttl"]))]
        if args.get("dry_run"):
            cmd.append("--dry-run")
        if "wait_public_seconds" in args and args["wait_public_seconds"] is not None:
            cmd += ["--wait-public-seconds", str(max(0, min(300, int(args["wait_public_seconds"]))))]
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=_alidns_timeout_seconds(args))
        if proc.returncode != 0:
            raise RuntimeError((proc.stderr or proc.stdout or "alidns_ensure failed").strip())
        return proc.stdout.strip()
    if name == "policy_status":
        named_conf = str(resolve_zone_file(str(args["named_conf"]))) if str(args.get("named_conf") or "").strip() else "/etc/bind/named.conf"
        rpz_file = str(resolve_zone_file(str(args["rpz_file"]))) if str(args.get("rpz_file") or "").strip() else ""
        acl_file = str(resolve_zone_file(str(args["acl_file"]))) if str(args.get("acl_file") or "").strip() else ""
        acl_name = str(args.get("acl_name") or "dodns_blocked_clients")
        return json.dumps(dodns.inspect_bind_blocking_policy(named_conf, rpz_file, acl_file, acl_name=acl_name), ensure_ascii=False)
    if name == "blocklist_list":
        return json.dumps(run_blocklist_list(args), ensure_ascii=False)
    if name == "rpz_init":
        return json.dumps(run_rpz_init(args), ensure_ascii=False)
    if name in ("block_domain", "unblock_domain"):
        return json.dumps(run_domain_block_mutation(name, args), ensure_ascii=False)
    if name in ("block_ip", "unblock_ip"):
        return json.dumps(run_ip_block_mutation(name, args), ensure_ascii=False)
    raise KeyError(f"unknown tool: {name}")


def main() -> int:
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError:
            sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": None, "error": {"code": -32700, "message": "parse error"}}) + "\n")
            sys.stdout.flush()
            continue
        req_id = req.get("id")
        method = req.get("method")
        if method == "notifications/initialized":
            continue
        if method == "initialize":
            resp = {
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "protocolVersion": "2025-03-26",
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "dodns-plugin-mcp", "version": "1.0.0"},
                },
            }
        elif method == "tools/list":
            resp = {"jsonrpc": "2.0", "id": req_id, "result": {"tools": TOOLS}}
        elif method == "tools/call":
            params = req.get("params") or {}
            tname = params.get("name", "")
            targs = params.get("arguments") or {}
            try:
                text = dispatch_tool(tname, targs)
                resp = {"jsonrpc": "2.0", "id": req_id, "result": {"content": [{"type": "text", "text": text}], "isError": False}}
            except KeyError as exc:
                resp = {"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": str(exc)}}
            except Exception as exc:
                resp = {"jsonrpc": "2.0", "id": req_id, "result": {"content": [{"type": "text", "text": str(exc)}], "isError": True}}
        else:
            resp = {"jsonrpc": "2.0", "id": req_id, "error": {"code": -32601, "message": "method not found"}}
        sys.stdout.write(json.dumps(resp, ensure_ascii=False) + "\n")
        sys.stdout.flush()
    return 0


if __name__ == "__main__":
    sys.exit(main())
