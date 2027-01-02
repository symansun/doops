#!/bin/sh
# shellcheck source=/dev/null
. /f/robust/_lib.sh
# 200000 字符的单行挂载路径，且它是使用率最高的挂载点：该超长串会进入 Markdown 正文与 JSON。
# 校验「采集到的长行完整保留、不因产物变大而裁剪」：产物必须超过 256 KiB 且包含哨兵前缀。
_long=$(python3 -c 'print("SB01_LONG_LINE_" + "x" * 199985)')
{
  printf '/dev/vda1 1000000 100 999900 1%% /\n'
  printf '/dev/vdb1 2000000 1999999 1 99%% /mnt/%s\n' "$_long"
} > /tmp/df.out
make_shim df <<'SH'
cat /tmp/df.out
SH
require_shim_path
run_pkg inspect-host
ok
