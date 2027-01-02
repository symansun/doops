#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

cat <<'MD'
## 应用服务与 Web 巡检

- **采集盲区**：缺少 python3，未能采集

MD
cat <<'MD'
```json
MD
printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少 python3，未采集应用与 Web 指标","metrics":[],"checks":[{"id":"app.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未检测到 python3，监听端口与 HTTP 探活均未执行"}],"coverage_gaps":[{"module":"runtime","reason":"缺少 python3","impact":"监听端口与 HTTP 探活均未执行"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
cat <<'MD'
```
MD
exit 0
