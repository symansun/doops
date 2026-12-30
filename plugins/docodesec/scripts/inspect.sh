#!/bin/sh
set -eu
test "$#" -eq 0 || exit 2
if ! command -v python3 >/dev/null 2>&1; then
  printf '%s\n' '无法读取报告，目标缺少 Python 3。' '```json' '{"status":"critical","summary":"缺少 Python 3，证据未知","can_report_pass":false,"metrics":[],"checks":[{"id":"report","name":"报告读取","category":"security","status":"critical","signal_class":"coverage_gap","detail":"缺少 Python 3"}],"evidence":[{"batch":"未知","conclusion":"缺少 Python 3，证据未知"}],"resources":[],"coverage_gaps":[{"module":"报告","reason":"缺少 Python 3","impact":"全部未知"}]}' '```'
  exit 0
fi
exec python3 -I "${DOOPS_SKILL_DIR:?}/mcp/server.py" --inspect
