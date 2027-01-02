#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

cat <<'MD'
## DoSecurity 关注漏洞与暴露面安全扫描

- **采集盲区**：缺少 python3，未执行暴露面与关注漏洞扫描

MD
cat <<'MD'
```json
MD
printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少 python3，未执行关注漏洞与暴露面安全扫描","metrics":[],"checks":[{"id":"surface.python3","name":"安全扫描运行依赖","category":"security","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，规则包与自定义关注清单扫描均未执行"}],"findings":[],"coverage_gaps":[{"module":"dosecurity-surface","reason":"目标环境缺少 python3 运行时","impact":"本次未执行任何暴露面探测，结果不代表无风险"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
cat <<'MD'
```
MD
exit 0
