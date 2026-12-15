import hashlib
import json
import os
import re
import stat
import sys
import time
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path


INBOX = Path(__file__).resolve().parents[3] / "docodesec-inbox"
KINDS = {
    "dependency": ("依赖版本需复核", "由组件负责人核对修复版本，更新锁文件并回归验证"),
    "secret": ("疑似凭据暴露", "由凭据负责人核对引用，确认后轮换并复查访问记录"),
    "config": ("配置偏离基线", "由应用负责人核对批准基线，调整配置后复验"),
}
LEVELS = {"critical": "严重", "high": "高", "medium": "中", "low": "低"}
REACH = {"unknown": "未知", "reachable": "可达", "unreachable": "不可达"}
METRICS = {"blocking_open": "阻断", "pending_review": "待复核", "confirmed_open": "确认待修",
           "excluded_active": "有效排除", "verified_closed": "本轮已核销", "secret_open": "疑似凭据", "repo_count": "授权仓库"}
SHA = r"[0-9a-f]{40}"
IDENTIFIER = r"[A-Za-z0-9][A-Za-z0-9_.-]{0,47}"


class Invalid(Exception):
    pass


def require(condition, reason="报告字段、类型或枚举无效"):
    if not condition:
        raise Invalid(reason)


def fields(obj, names):
    require(type(obj) is dict and set(obj) == set(names.split()), "报告字段缺失或含未授权字段")


def match(value, pattern=IDENTIFIER):
    require(type(value) is str and re.fullmatch(pattern, value) and ".." not in value)
    return value


def integer(value, minimum=1):
    require(type(value) is int and minimum <= value < 2**53)
    return value


def date(value):
    return datetime.strptime(match(value, r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ"), "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)


def unique(pairs):
    require(len(pairs) == len(dict(pairs)), "存在重复 JSON 字段")
    return dict(pairs)


def decode(raw):
    return json.loads(raw.decode("utf-8"), object_pairs_hook=unique)


def read_file(directory, name):
    with os.fdopen(os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory), "rb") as stream:
        info = os.fstat(stream.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and not info.st_mode & 0o022, "报告文件权限或类型不符合约定")
        data = stream.read(524289)
        require(len(data) <= 524288, "输入超过 512 KiB，拒绝截断")
        return data


def load(target, now, run_id=None):
    require(all(target.values()), "缺少可信目标，禁止读取")
    directory = os.open(INBOX, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        require(not os.fstat(directory).st_mode & 0o022, "交接目录权限不符合约定")
        if run_id:
            match(run_id, r"run_[a-f0-9]{16}")
            batch = os.open(run_id, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=directory)
            os.close(directory)
            directory = batch
            require(not os.fstat(directory).st_mode & 0o022, "批次目录权限不符合约定")
        binding = decode(read_file(directory, "binding.json"))
        fields(binding, "scope run_id baseline_id commit sha256 valid_until" + (" delivery_id" if run_id else ""))
        if run_id:
            require(binding["delivery_id"] == run_id and binding["run_id"] != run_id, "交付回执与任务或原始批次不符")
        scope = binding["scope"]
        fields(scope, "cluster instance tenant repo branch revision producer policy stack source")
        require(all(scope[key] == value for key, value in target.items()), "绑定与授权目标不一致")
        for key in ("cluster", "instance", "tenant", "repo", "producer", "policy", "stack"):
            match(scope[key])
        match(scope["branch"], r"[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+){0,4}")
        require(len(scope["branch"]) <= 96 and scope["source"] in ("synthetic", "redacted"))
        integer(scope["revision"])
        require(now < date(binding["valid_until"]), "授权清单已过期")
        if binding["baseline_id"] is not None:
            match(binding["baseline_id"])
        data = read_file(directory, "report.json")
        require(hashlib.sha256(data).hexdigest() == binding["sha256"], "报告摘要与授权清单不一致")
    finally:
        os.close(directory)
    report = decode(data)
    fields(report, "schema scope current baseline review_revision reviewed_at reviews")
    require(report["schema"] == "docodesec/v1" and report["scope"] == scope, "协议、来源或授权范围不匹配")
    integer(report["scope"]["revision"])
    require(all(report["current"][key] == binding[key] for key in ("run_id", "commit")), "批次或提交未获授权")
    baseline_id = report["baseline"]["run_id"] if report["baseline"] is not None else None
    require(binding["baseline_id"] == baseline_id, "历史基线缺失或不匹配")
    require(date(report["current"]["generated_at"]) <= date(report["reviewed_at"]) <= now, "复核快照时间不匹配")
    integer(report["review_revision"])
    return report, binding["sha256"]


def records(run, now):
    fields(run, "run_id commit generated_at valid_until rules coverage checks count findings")
    match(run["run_id"])
    match(run["commit"], SHA)
    match(run["rules"])
    generated = date(run["generated_at"])
    require(generated <= now and generated < date(run["valid_until"]), "报告时间无效")
    checks = run["checks"]
    require(type(checks) is dict and set(checks) <= set(KINDS))
    require(all(value in ("complete", "failed", "partial") for value in checks.values()))
    require(run["coverage"] in ("complete", "failed", "partial"))
    require(type(run["findings"]) is list and integer(run["count"], 0) == len(run["findings"]), "明细数量不一致")
    require(run["coverage"] != "failed" or not run["findings"], "失败批次不能包含已确认观察")
    rows = {}
    for item in run["findings"]:
        fields(item, "id kind group evidence location severity reachability identity")
        key = match(item["id"], r"[a-f0-9]{64}")
        require(key not in rows, "问题 ID 重复，无法确认身份")
        match(item["group"], r"[a-z0-9-]{1,32}")
        match(item["evidence"], r"EV-[0-9]{1,12}")
        match(item["location"], r"[A-Za-z0-9_.-]{1,48}:[1-9][0-9]{0,7}")
        require(item["kind"] in KINDS and checks.get(item["kind"]) in ("complete", "partial"))
        require(item["severity"] in LEVELS and item["identity"] in ("stable", "ambiguous"))
        require(item["reachability"] in REACH)
        rows[key] = item
    return rows


def complete(run):
    return run["coverage"] == "complete" and all(run["checks"].get(kind) == "complete" for kind in KINDS)


def review_state(review, current, previous, seen, as_of, reviewed_at):
    if review is None:
        return "待复核", "无复核记录", False
    fields(review, "state version based_on expires_at fix proof")
    integer(review["version"])
    state = review["state"]
    require(state in ("confirmed", "false_positive", "risk_accepted", "awaiting", "closed"))
    require(review["based_on"] in (current["run_id"], previous["run_id"]) and (seen or review["based_on"] == previous["run_id"]), "复核依据不匹配")
    if state in ("false_positive", "risk_accepted"):
        require(review["fix"] is None and review["proof"] is None)
        expires = date(review["expires_at"])
        require((expires - reviewed_at).total_seconds() <= 90 * 86400, "排除有效期超出范围")
        if expires <= as_of:
            return "待复核", "排除已到期", False
        return ("风险接受" if state == "risk_accepted" else "误报"), "有效至 " + review["expires_at"], False
    require(review["expires_at"] is None)
    if state == "confirmed":
        require(review["fix"] is None and review["proof"] is None)
        return "确认待修", "尚无修复记录", False
    match(review["fix"], SHA)
    proof = review["proof"]
    if state == "closed":
        require(seen and proof is None and review["based_on"] == previous["run_id"] and previous["run_id"] != current["run_id"], "关闭记录与观察冲突")
        return "待复核", "历史关闭后再次出现", False
    require(review["based_on"] == previous["run_id"], "待验证问题缺少对应基线")
    if seen:
        return "确认待修", "当前报告仍有观察", False
    if proof is None:
        return "待验证", "缺少验证证据", False
    fields(proof, "base_commit fix_commit head_commit version included")
    require(type(proof["included"]) is bool)
    if integer(proof["version"]) != review["version"]:
        return "待验证", "复核版本已变化", False
    if (not proof["included"] or proof["head_commit"] != current["commit"] or proof["base_commit"] != previous["commit"]
            or proof["fix_commit"] != review["fix"] or previous["commit"] in (review["fix"], current["commit"])):
        return "待验证", "无法证明修复提交已包含", False
    return "待验证", "核销候选（只读，未核销）", True


def check(key, name, status, detail):
    return {"id": key, "name": name, "category": "security", "status": status, "detail": detail}


def envelope(target, now, gaps):
    return {"target": target, "collected_at": now.isoformat(), "status": "critical", "summary": "；".join(gaps),
            "evidence": [{"batch": "未知", "conclusion": "；".join(gaps)}],
            "coverage_gaps": [{"module": "授权报告", "reason": reason, "impact": "不可判定通过或核销"} for reason in gaps],
            "checks": [check("report", "授权报告", "critical", "；".join(gaps))], "metrics": [], "series": [],
            "charts": [], "findings": [], "resources": [], "can_report_pass": False, "observed_count": None}


def project(report, digest, target, now):
    scope, current, baseline = report["scope"], report["current"], report["baseline"]
    observed = records(current, now)
    known = {} if baseline is None else records(baseline, now)
    gaps = []
    if baseline is not None:
        require(complete(baseline), "历史基线不完整")
        require(baseline["run_id"] != current["run_id"] and date(baseline["generated_at"]) < date(current["generated_at"]), "批次冲突或时间倒序")
        if baseline["rules"] != current["rules"]:
            gaps.append("规则版本不可比")
    missing = [kind for kind in KINDS if current["checks"].get(kind) != "complete"]
    if not complete(current):
        labels = {"dependency": "依赖", "secret": "凭据", "config": "配置"}
        gaps.append("覆盖不完整" + ("，缺少有效检查：" + "、".join(labels[kind] for kind in missing) if missing else ""))
    if date(current["valid_until"]) <= now:
        gaps.append("当前报告已过期")
    combined = {**known, **observed}
    prefixes = Counter(key[:8] for key in combined)
    reviews = report["reviews"]
    require(type(reviews) is dict and set(reviews) <= set(combined), "复核对象不在本批授权范围")
    ambiguous = {key for key, item in combined.items() if item["identity"] != "stable" or
                 (key in known and (known[key]["identity"] != "stable" or item["kind"] != known[key]["kind"]))}
    if ambiguous:
        gaps.append("问题身份待判定")
    result = envelope(target, now, gaps)
    sample = "合成验收 · " if scope["source"] == "synthetic" else ""
    context = f"{sample}{scope['repo']} / {scope['branch']} · {current['run_id']} · {current['commit']} · {current['generated_at']}"
    result.update(scope=scope, run_id=current["run_id"], commit=current["commit"], generated_at=current["generated_at"],
                  rules=current["rules"], sha256=digest, reviewed_at=report["reviewed_at"], review_revision=report["review_revision"],
                  coverage=current["coverage"], source_checks=current["checks"], context=context,
                  last_complete={key: baseline[key] for key in ("run_id", "commit", "generated_at", "rules")} if baseline else None)
    blocking_open = 0
    pending_review = 0
    confirmed_open = 0
    excluded_active = 0
    verified_closed = 0
    cred_finding_open = 0
    candidates = 0
    groups = {}
    for key, item in combined.items():
        seen = key in observed
        review = reviews.get(key)
        if key in reviews:
            require(type(review) is dict and (review.get("based_on") == current["run_id"] or key in known or review.get("state") == "closed"))
        state, reason, candidate = review_state(review, current, baseline or current, seen, now, date(report["reviewed_at"]))
        if key in ambiguous or (gaps and state in ("风险接受", "误报")):
            state = "待复核"
        if gaps:
            candidate = False
            reason = "；".join(gaps) + ("；排除已到期" if reason == "排除已到期" else "")
        candidates += candidate
        active = state not in ("风险接受", "误报")
        pending_review += int(state == "待复核")
        confirmed_open += int(state in ("确认待修", "待验证"))
        excluded_active += int(not active)
        blocking_open += int(active and item["severity"] == "critical")
        cred_finding_open += int(active and item["kind"] == "secret")
        title, action = KINDS[item["kind"]]
        group = item["kind"] + "-" + item["group"]
        observation = "存在" if seen else ("未知" if gaps else "未再出现")
        display = "VF-" + (key[:8] if prefixes[key[:8]] == 1 else key).upper()
        row = {"vuln_id": display, "severity_badge": LEVELS[item["severity"]], "review_status": state,
               "repo_and_loc": scope["repo"] + " / " + item["location"], "tech_stack": scope["stack"],
               "plain_title": title, "fix_action": action, "reachability": REACH[item["reachability"]],
               "观察": observation, "核销预览": reason, "证据引用": item["evidence"], "整改组": group,
               "观察批次": (current if seen else baseline)["run_id"], "finding_id": key,
               "复核版本": review["version"] if review else "无", "closure_candidate": candidate}
        result["resources"].append(row)
        if active:
            groups.setdefault(group, []).append(item)
    for group, members in groups.items():
        severity = min((item["severity"] for item in members), key=list(LEVELS).index)
        title, action = KINDS[members[0]["kind"]]
        result["findings"].append({"id": group, "root_cause": group, "root_cause_label": title, "severity": severity,
                                   "title": f"{title} · {len(members)} 项", "evidence": group, "recommendation": action})
    metric_values = (blocking_open, pending_review, confirmed_open, excluded_active, verified_closed, cred_finding_open, 1)
    counts = dict(zip(METRICS, metric_values))
    active_count = pending_review + confirmed_open
    status = "critical" if blocking_open or cred_finding_open else "warning" if gaps or combined else "pass"
    result.update(status=status, can_report_pass=status == "pass", observed_count=None if gaps else len(observed))
    summary = f"{sample}已知 {len(combined)} 项，待处理 {active_count} 项，整改组 {len(groups)} 个，核销候选 {candidates} 项。"
    if gaps:
        summary = (summary if combined else sample) + "本次总数未知，不能判定通过或核销。" + "、".join(gaps)
    else:
        summary += "覆盖完整。"
    result["summary"] = summary + " 在线复核未开通。"
    condition = current["coverage"] if not missing else ("failed" if current["coverage"] == "failed" else "partial")
    result["repo_counts"] = {key: int(condition == key) for key in ("complete", "partial", "failed")}
    result["exclusions"] = {key: sum(row["review_status"] == key for row in result["resources"]) for key in ("误报", "风险接受")}
    location = f"{scope['repo']} / {scope['branch']} · {current['commit'][:12]}"
    result["evidence"] = [{"batch": current["run_id"], "conclusion": location + " · " + summary, "完整提交": current["commit"],
                           "报告时间": current["generated_at"], "复核快照": report["reviewed_at"], "报告摘要": digest,
                           "历史基线": result["last_complete"], "仓库覆盖": result["repo_counts"], "排除明细": result["exclusions"]}]
    result["checks"] = [check("report", "授权报告", status, context), check("coverage", "覆盖与判定", status, result["summary"])]
    if baseline:
        result["checks"].append(check("baseline", "历史基线", "pass", baseline["run_id"] + " · " + baseline["generated_at"]))
    if gaps and not combined:
        return result
    for key, value in counts.items():
        unit = "个" if key == "repo_count" else "项"
        level = "warning" if gaps else "pass"
        if value and key in ("blocking_open", "secret_open"):
            level = "critical"
        if value and key in ("pending_review", "confirmed_open"):
            level = "warning"
        result["metrics"].append({"key": key, "label": METRICS[key], "value": value, "unit": unit, "status": level})
        result["checks"].append(check(key, METRICS[key], level, f"已知 {value} {unit}"))
    result["charts"] = [{"type": "bar", "title": "已知处置分布", "unit": "项", "series": [
        {"label": METRICS[key], "value": counts[key]} for key in ("pending_review", "confirmed_open", "excluded_active")]}]
    return result


def snapshot(run_id=None, version=None, branch=None):
    target = {key: os.environ.get("DOOPS_TARGET_" + key.upper()) for key in ("cluster", "instance")}
    now = datetime.now(timezone.utc).replace(microsecond=0)
    try:
        if run_id is not None:
            match(run_id, r"run_[a-f0-9]{16}")
            match(version, IDENTIFIER + r"@[0-9a-f]{40}")
            for attempt in range(40):
                if not INBOX.is_dir() or (INBOX / run_id).exists():
                    break
                time.sleep(0.25)
            now = datetime.now(timezone.utc).replace(microsecond=0)
        report, digest = load(target, now, run_id)
        if run_id:
            require(report["scope"]["repo"] + "@" + report["current"]["commit"] == version, "仓库或提交与任务不一致")
            require(report["scope"]["branch"] == branch, "报告分支与任务不一致")
        result = project(report, digest, target, now)
        if run_id:
            require(not result["coverage_gaps"], "本次报告存在覆盖缺口，无法交付")
            result.update(source_run_id=result["run_id"], run_id=run_id, delivery_complete=True, repository_version=version, repository_branch=branch)
            result["summary"] = f"既有授权报告 · 原始批次 {result['source_run_id']} · {result['generated_at']} · " + result["summary"]
            if report["scope"]["source"] == "synthetic":
                result["summary"] = "合成样例，非真实安全扫描。" + result["summary"]
        require(len(encode(result).encode()) <= 524288, "投影超过 512 KiB，未发布截断结果")
        return result
    except Invalid as error:
        reason = str(error)
    except FileNotFoundError:
        reason = "本次授权报告不可用，请检查正式报告来源是否接入及交接批次" if run_id else "无授权清单或报告，请检查只读交接目录"
    except OSError:
        reason = "无法安全读取授权清单或报告"
    except (KeyError, TypeError, ValueError, RecursionError, OverflowError):
        reason = "报告格式或字段值无效"
    failure = envelope(target, now, [reason])
    if run_id and re.fullmatch(r"run_[a-f0-9]{16}", run_id) and isinstance(version, str) and re.fullmatch(IDENTIFIER + r"@[0-9a-f]{40}", version):
        failure.update(run_id=run_id, repository_version=version, repository_branch=branch, delivery_complete=False)
    return failure


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"), allow_nan=False)


def write_stdout(*parts, flush=False):
    sys.stdout.write(" ".join(str(part) for part in parts) + "\n")
    if flush:
        sys.stdout.flush()


def inspect():
    data = snapshot(os.environ.get("DOOPS_RUN_ID", ""), os.environ.get("DOOPS_INPUT_REPOSITORY_VERSION"), os.environ.get("DOOPS_INPUT_REPOSITORY_BRANCH"))
    write_stdout("## 代码安全报告 · 只读\n")
    write_stdout(data["summary"], "\n")
    if "context" in data:
        write_stdout("- 交付任务", data["run_id"], "· 目标", data["target"]["cluster"] + "/" + data["target"]["instance"])
        write_stdout("-", data["context"])
        write_stdout("- 授权来源", data["scope"]["producer"], "· 原始报告 SHA-256", data["sha256"])
        write_stdout("- 复核快照", data["reviewed_at"], "· 策略", data["scope"]["policy"])
        if data["last_complete"]:
            write_stdout("- 完整基线", data["last_complete"]["run_id"], data["last_complete"]["generated_at"])
        for group in data["findings"]:
            write_stdout("-", group["id"], group["title"], group["recommendation"])
        for row in data["resources"]:
            write_stdout("\n###", row["vuln_id"], row["plain_title"])
            for key, value in row.items():
                write_stdout(f"- {key} · {value}")
    write_stdout("\n```json\n" + encode(data) + "\n```")


TOOLS = [{"name": name, "description": description, "inputSchema": {"type": "object", "additionalProperties": False,
          "required": ["sha256", "vuln_id"], "properties": {key: {"type": "string", "pattern": "^[a-f0-9]{64}$"}
          for key in ("sha256", "vuln_id")}}} for name, description in (
              ("finding_detail", "查看已绑定批次的问题详情"), ("closure_preview", "只读核销条件预览，不执行核销"))]


def dispatch(request):
    method = request["method"]
    if method == "initialize":
        return {"protocolVersion": "2024-11-05", "capabilities": {"tools": {}}, "serverInfo": {"name": "docodesec", "version": "1.0.0"}}
    if method == "tools/list":
        return {"tools": TOOLS}
    if method == "ping":
        return {}
    require(method == "tools/call")
    params = request["params"]
    fields(params, "name arguments")
    require(params["name"] in [tool["name"] for tool in TOOLS])
    args = params["arguments"]
    fields(args, "sha256 vuln_id")
    for value in args.values():
        match(value, r"[a-f0-9]{64}")
    data = snapshot()
    require(data.get("sha256") == args["sha256"])
    row = next((entry for entry in data["resources"] if entry["finding_id"] == args["vuln_id"]), None)
    require(row is not None)
    if params["name"] == "closure_preview":
        row = {key: row[key] for key in ("finding_id", "复核版本", "核销预览", "closure_candidate")}
    payload = {key: data[key] for key in ("target", "context", "sha256", "review_revision", "collected_at")}
    return {"content": [{"type": "text", "text": encode({**payload, "detail": row})}]}


def serve():
    for line in sys.stdin.buffer:
        response = {"jsonrpc": "2.0", "id": None}
        try:
            require(len(line) <= 16384)
            request = decode(line)
            require(type(request) is dict and request.get("jsonrpc") == "2.0")
            if "id" not in request:
                continue
            require(type(request["id"]) in (str, int))
            response["id"] = request["id"]
            response["result"] = dispatch(request)
        except (Invalid, KeyError, TypeError, ValueError, RecursionError):
            response["error"] = {"code": -32602, "message": "只读请求无效或无对应授权证据"}
        write_stdout(encode(response), flush=True)


if __name__ == "__main__":
    if sys.argv[1:] == ["--inspect"]:
        inspect()
    elif len(sys.argv) == 1:
        serve()
    else:
        sys.exit(2)
