#!/bin/sh
# shellcheck source=/dev/null
. /f/robust/_lib.sh
# 移除 python3：6 包必须走 sh 降级分支，缺失依赖必须逐项报告 info/coverage_gap
path_without python3
all_pkgs
ok
