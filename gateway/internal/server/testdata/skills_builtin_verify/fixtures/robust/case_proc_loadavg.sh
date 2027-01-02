#!/bin/sh
# shellcheck source=/dev/null
. /f/robust/_lib.sh
# /proc/loadavg 置空：负载不可得必须降级并说明（bind 源必须是文件，不能是目录）
: > /tmp/empty
mount --bind /tmp/empty /proc/loadavg 2>/dev/null || { echo "ROBUST_FAIL $CASE mount-proc-loadavg"; exit 1; }
# Linux 的 os.getloadavg 还可能直接调用 sysinfo，确保两个来源都不可用。
cat > "$SHIM/sitecustomize.py" <<'PYTHON'
import os

def no_loadavg():
    raise OSError("loadavg unavailable")

os.getloadavg = no_loadavg
PYTHON
run_pkg inspect-host PYTHONPATH="$SHIM"
ok
