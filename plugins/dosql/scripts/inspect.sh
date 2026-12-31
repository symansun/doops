#!/usr/bin/env sh
set -eu
tgtj() { case "${1:-}" in ''|*[!A-Za-z0-9_.:@/-]*) printf 'null';; *) printf '"%s"' "$1";; esac; }

if ! command -v python3 >/dev/null 2>&1; then
  cat <<'MD'
## DoSql 数据库健康巡检

- **综合结论**：info — 缺少 python3，未能执行 DoSql 数据库巡检（覆盖缺口）

```json
MD
  printf '{"target":{"cluster":%s,"instance":%s},"status":"info","summary":"缺少 python3，未执行 DoSql 数据库巡检","metrics":[],"checks":[{"id":"dosql.python3","name":"采集依赖","category":"runtime","status":"info","signal_class":"coverage_gap","value":"missing","detail":"目标环境未检测到 python3"}],"findings":[],"resources":[],"coverage_gaps":[{"module":"dosql-runtime","reason":"python3 不可用","impact":"未执行数据库健康巡检"}]}\n' "$(tgtj "${DOOPS_TARGET_CLUSTER:-}")" "$(tgtj "${DOOPS_TARGET_INSTANCE:-}")"
  cat <<'MD'
```
MD
  exit 0
fi

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
exec python3 "${SCRIPT_DIR}/dosql_exec.py" --mode inspect "$@"
