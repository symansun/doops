#!/usr/bin/env sh
set -eu

tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

cat <<'MD'
## 机器部署分析与自动打标报告

- **采集盲区**：缺少 python3，未能执行部署挖掘

MD
cat <<'MD'
```json
MD
printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少 python3，未完成部署分析与标签挖掘","metrics":[],"checks":[{"id":"discovery.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，进程、容器与应用元数据均未采集"}],"workloads":[],"suggested_tags":[],"coverage_gaps":[{"module":"runtime","reason":"缺少 python3","impact":"进程、容器与应用元数据均未采集"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
cat <<'MD'
```
MD
exit 0
