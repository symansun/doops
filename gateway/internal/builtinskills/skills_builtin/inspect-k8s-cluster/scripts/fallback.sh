#!/usr/bin/env sh
set -eu
# 目标身份安全编码：cluster/instance 名仅允许常见字符集，其余一律 null（不编造）
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

MISSING=""
if ! command -v kubectl >/dev/null 2>&1; then
  MISSING="kubectl"
fi
if ! command -v python3 >/dev/null 2>&1; then
  if [ -n "$MISSING" ]; then
    MISSING="$MISSING, python3"
  else
    MISSING="python3"
  fi
fi

if [ -n "$MISSING" ]; then
  printf '## Kubernetes 集群巡检\n\n- **采集盲区**：缺少依赖（%s），未直采集群\n\n' "$MISSING"
  cat <<'MD'
```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"pass","summary":"缺少依赖（%s），未直采 Kubernetes 集群","metrics":[],"checks":[{"id":"k8s.client","name":"采集依赖","category":"availability","status":"info","signal_class":"coverage_gap","value":"missing","detail":"未找到 %s，无法执行 kubectl 采集"}],"coverage_gaps":[{"module":"k8s.client","reason":"缺少 %s","impact":"无法直采 Kubernetes 集群"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")" "$MISSING" "$MISSING" "$MISSING"
  cat <<'MD'
```
MD
  exit 0
fi
